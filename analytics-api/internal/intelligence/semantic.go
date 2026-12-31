package intelligence

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/LumeshC/streamscale/pkg/obs"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// ErrEmbedUnavailable means the query could not be embedded (the intelligence worker or
// its model server is down, or semantic search is not configured).
var ErrEmbedUnavailable = errors.New("query embedding unavailable")

// QueryVector is an embedded search query and what produced it.
type QueryVector struct {
	Model   string    `json:"model"`
	Version string    `json:"version"`
	Vector  []float32 `json:"vector"`
	// MinScore leaves out passages that are less similar (P1-4). Zero: the model has no measured cut-off.
	MinScore float64 `json:"min_score"`
}

// Embedder embeds search queries.
type Embedder interface {
	EmbedQuery(ctx context.Context, text string) (*QueryVector, error)
}

// EmbedClient calls the intelligence worker's POST /internal/embed.
type EmbedClient struct {
	URL     string // e.g. http://intelligence-worker:8086
	Timeout time.Duration
	Client  *http.Client
}

func (c *EmbedClient) EmbedQuery(ctx context.Context, text string) (*QueryVector, error) {
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second // the first query may wait for the model to load
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	body, _ := json.Marshal(map[string]string{"text": text})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.URL, "/")+"/internal/embed", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	hc := c.Client
	if hc == nil {
		hc = http.DefaultClient
	}
	obs.InjectHTTP(ctx, req) // Phase 11.3: the embed call joins the search request's trace
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrEmbedUnavailable, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: HTTP %d", ErrEmbedUnavailable, resp.StatusCode)
	}
	var qv QueryVector
	if err := json.Unmarshal(b, &qv); err != nil || len(qv.Vector) == 0 || qv.Model == "" || qv.Version == "" {
		return nil, fmt.Errorf("%w: bad response", ErrEmbedUnavailable)
	}
	return &qv, nil
}

// SemanticQuery is a validated semantic search.
type SemanticQuery struct {
	Text       string
	SourceType string
	JobID      string
	Limit      int
	Offset     int
}

// SemanticHit is the best-matching chunk of one source.
type SemanticHit struct {
	JobID      string
	SourceID   string
	URL        string
	Title      *string
	SourceType string
	Snippet    string
	Score      float64 // cosine similarity
	Extracted  time.Time
	CharStart  int
	CharEnd    int
}

// VectorStore finds the nearest chunks.
type VectorStore interface {
	NearestSources(ctx context.Context, owner string, qv *QueryVector, q SemanticQuery) ([]SemanticHit, error)
}

// Semantic answers semantic searches: embed the query, then search the owner's chunks.
type Semantic struct {
	Embedder Embedder
	Store    VectorStore
}

// Search returns the best chunk per source, most similar first.
func (s *Semantic) Search(ctx context.Context, owner string, q SemanticQuery) ([]SemanticHit, error) {
	if s == nil || s.Embedder == nil {
		return nil, ErrEmbedUnavailable
	}
	qv, err := s.Embedder.EmbedQuery(ctx, q.Text)
	if err != nil {
		return nil, err
	}
	hits, err := s.Store.NearestSources(ctx, owner, qv, q)
	if err != nil {
		return nil, err
	}
	for i := range hits {
		hits[i].Snippet = snippet(hits[i].Snippet, 300)
	}
	return hits, nil
}

// snippet shortens chunk text to about n characters on a word boundary.
func snippet(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)[:n]
	cut := string(r)
	if i := strings.LastIndexByte(cut, ' '); i > n/2 {
		cut = cut[:i]
	}
	return cut + "…"
}

// candidateChunks bounds how many nearest chunks the index returns before grouping by source.
const candidateChunks = 1000

func vectorLiteral(v []float32) string {
	var b strings.Builder
	b.Grow(len(v) * 10)
	b.WriteByte('[')
	for i, x := range v {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatFloat(float64(x), 'g', 7, 32))
	}
	b.WriteByte(']')
	return b.String()
}

func (p *Postgres) NearestSources(ctx context.Context, owner string, qv *QueryVector, q SemanticQuery) ([]SemanticHit, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// With filters, pgvector's HNSW scan may otherwise return fewer than LIMIT rows;
	// iterative scans keep reading the index until enough rows match (pgvector 0.8).
	if _, err := tx.Exec(ctx, `SET LOCAL hnsw.iterative_scan = 'relaxed_order'`); err != nil {
		return nil, err
	}
	var job, stype any
	if q.JobID != "" {
		job = q.JobID
	}
	if q.SourceType != "" {
		stype = q.SourceType
	}
	minScore := -1.0 // every cosine similarity
	if qv.MinScore > 0 {
		minScore = qv.MinScore
	}
	rows, err := tx.Query(ctx, `
		WITH near AS (
			SELECT c.source_id, c.job_id, c.text, c.char_start, c.char_end, c.embedding <=> $1::vector AS dist
			  FROM ai_chunks c
			 WHERE c.owner = $2 AND c.embedding_model = $3 AND c.embedding_version = $4
			   AND ($5::uuid IS NULL OR c.job_id = $5::uuid)
			 ORDER BY c.embedding <=> $1::vector
			 LIMIT `+strconv.Itoa(candidateChunks)+`
		), best AS (
			SELECT DISTINCT ON (source_id) * FROM near ORDER BY source_id, dist
		)
		SELECT b.job_id::text, b.source_id::text, s.submitted_url, r.title, r.source_type, b.text,
		       1 - b.dist, r.extracted_at, b.char_start, b.char_end
		  FROM best b
		  JOIN extraction_jobs j ON j.job_id = b.job_id AND j.status <> 'deleting'
		  JOIN extraction_sources s ON s.source_id = b.source_id
		  JOIN extraction_results r ON r.source_id = b.source_id
		 WHERE ($6::text IS NULL OR r.source_type = $6) AND 1 - b.dist >= $9
		 ORDER BY b.dist, b.source_id
		 LIMIT $7 OFFSET $8`,
		vectorLiteral(qv.Vector), owner, qv.Model, qv.Version, job, stype, q.Limit, q.Offset, minScore)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SemanticHit
	for rows.Next() {
		var h SemanticHit
		if err := rows.Scan(&h.JobID, &h.SourceID, &h.URL, &h.Title, &h.SourceType, &h.Snippet, &h.Score,
			&h.Extracted, &h.CharStart, &h.CharEnd); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}
