package extraction

// Phase 10: documents (one per owner + canonical URL + profile + configuration), their
// content versions, and comparison of two versions. Comparison diffs the normalized
// snapshots the worker stored (volatile tokens already masked), so the API never
// re-implements the normalization rules.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/LumeshC/streamscale/analytics-api/internal/httpx"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Document is an extraction_documents row.
type Document struct {
	ID            string     `json:"document_id"`
	CanonicalURL  string     `json:"canonical_url"`
	Profile       string     `json:"profile"`
	Render        string     `json:"render"`
	OCR           bool       `json:"ocr"`
	ConfigVersion string     `json:"config_version"`
	LatestVersion int        `json:"latest_version"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
	LastCheckedAt *time.Time `json:"last_checked_at"`
}

// Version is an extraction_versions row with where its content lives.
type Version struct {
	Version           int             `json:"version"`
	NormalizedHash    string          `json:"normalized_hash"`
	RawHash           string          `json:"raw_hash"`
	ExtractedAt       time.Time       `json:"extracted_at"`
	ConnectorName     string          `json:"connector_name"`
	ConnectorVersion  string          `json:"connector_version"`
	ConfigVersion     string          `json:"config_version"`
	NormalizerVersion string          `json:"normalizer_version"`
	ChangeKind        string          `json:"change_kind"`
	ChangeSummary     json.RawMessage `json:"change_summary"`
	Checks            int             `json:"checks"`
	LastCheckedAt     time.Time       `json:"last_checked_at"`
	SourceID          *string         `json:"source_id"`
	JobID             *string         `json:"job_id"`
	ContentAvailable  bool            `json:"content_available"` // false once the job holding it was deleted
}

const documentCols = `d.document_id::text, d.canonical_url, d.profile, d.render_mode, d.ocr, d.config_version,
	d.latest_version, d.created_at, d.updated_at, d.last_checked_at`

func scanDocument(r pgx.Row) (Document, error) {
	var d Document
	err := r.Scan(&d.ID, &d.CanonicalURL, &d.Profile, &d.Render, &d.OCR, &d.ConfigVersion, &d.LatestVersion,
		&d.CreatedAt, &d.UpdatedAt, &d.LastCheckedAt)
	return d, err
}

// ListDocuments returns the owner's documents, most recently updated first.
func (p *Postgres) ListDocuments(ctx context.Context, owner, canonical string, limit, offset int) ([]Document, error) {
	var c any
	if canonical != "" {
		c = canonical
	}
	rows, err := p.pool.Query(ctx, `SELECT `+documentCols+` FROM extraction_documents d
		WHERE d.owner = $1 AND ($2::text IS NULL OR d.canonical_url = $2) AND d.latest_version > 0
		ORDER BY d.updated_at DESC, d.document_id LIMIT $3 OFFSET $4`, owner, c, limit, offset)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Document, error) { return scanDocument(r) })
}

// GetDocument returns one document with all its versions (newest first).
func (p *Postgres) GetDocument(ctx context.Context, owner, id string) (*Document, []Version, error) {
	d, err := scanDocument(p.pool.QueryRow(ctx, `SELECT `+documentCols+` FROM extraction_documents d
		WHERE d.document_id = $1 AND d.owner = $2`, id, owner))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, ErrNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	rows, err := p.pool.Query(ctx, `SELECT v.version, v.normalized_hash, v.raw_hash, v.extracted_at, v.connector_name,
			v.connector_version, v.config_version, v.normalizer_version, v.change_kind, v.change_summary, v.checks,
			v.last_checked_at, v.source_id::text, s.job_id::text,
			EXISTS (SELECT 1 FROM extraction_results r JOIN extraction_jobs j ON j.job_id = r.job_id
			        WHERE r.source_id = v.source_id AND j.status <> 'deleting')
		FROM extraction_versions v LEFT JOIN extraction_sources s ON s.source_id = v.source_id
		WHERE v.document_id = $1 ORDER BY v.version DESC`, id)
	if err != nil {
		return nil, nil, err
	}
	vs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Version, error) {
		var v Version
		err := r.Scan(&v.Version, &v.NormalizedHash, &v.RawHash, &v.ExtractedAt, &v.ConnectorName,
			&v.ConnectorVersion, &v.ConfigVersion, &v.NormalizerVersion, &v.ChangeKind, &v.ChangeSummary, &v.Checks,
			&v.LastCheckedAt, &v.SourceID, &v.JobID, &v.ContentAvailable)
		return v, err
	})
	return &d, vs, err
}

// Snapshot is the normalized content the worker stored for a version.
type Snapshot struct {
	Title      *string        `json:"title"`
	Paragraphs []string       `json:"paragraphs"`
	Metadata   map[string]any `json:"metadata"`
	Structured any            `json:"structured"`
	Links      []string       `json:"links"`
}

// ErrContentGone means a version's content is no longer stored (its job was deleted).
var ErrContentGone = errors.New("version content no longer stored")

// VersionSnapshot loads the stored snapshot of one version of an owner's document.
func (p *Postgres) VersionSnapshot(ctx context.Context, owner, id string, version int) (*Snapshot, error) {
	var raw []byte
	var exists bool
	err := p.pool.QueryRow(ctx, `SELECT true, r.normalized FROM extraction_versions v
		JOIN extraction_documents d ON d.document_id = v.document_id AND d.owner = $2
		LEFT JOIN extraction_results r ON r.source_id = v.source_id
		LEFT JOIN extraction_jobs j ON j.job_id = r.job_id AND j.status <> 'deleting'
		WHERE v.document_id = $1 AND v.version = $3`, id, owner, version).Scan(&exists, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, ErrContentGone
	}
	var s Snapshot
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("snapshot: %w", err)
	}
	return &s, nil
}

// ---- handlers ----

func (h *Handler) listDocuments(w http.ResponseWriter, r *http.Request) {
	q := httpx.ParseQuery(r, "url", "limit", "cursor")
	limit := q.Int("limit", 20, 1, 100)
	var cur searchCursor
	q.Cursor(&cur)
	canonical := ""
	if raw := q.String("url", ""); raw != "" {
		norm, err := h.Policy.NormalizeURL(raw)
		if err != nil {
			q.Fail("url", "is not a valid http(s) URL")
		} else {
			canonical = CanonicalURL(norm)
		}
	}
	if err := q.Err(); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ownerID, _ := owner(r)
	docs, err := h.store().ListDocuments(r.Context(), ownerID, canonical, limit+1, cur.Offset)
	if err != nil {
		httpx.WriteError(w, r, dbErr(err))
		return
	}
	page := httpx.Page{Limit: limit}
	if len(docs) > limit {
		docs = docs[:limit]
		page.NextCursor = httpx.EncodeCursor(searchCursor{Offset: cur.Offset + limit})
	}
	if docs == nil {
		docs = []Document{}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": docs, "page": page})
}

func (h *Handler) getDocument(w http.ResponseWriter, r *http.Request) {
	if _, err := uuid.Parse(r.PathValue("document_id")); err != nil {
		httpx.WriteError(w, r, httpx.NotFound("document not found"))
		return
	}
	ownerID, _ := owner(r)
	d, vs, err := h.store().GetDocument(r.Context(), ownerID, r.PathValue("document_id"))
	if errors.Is(err, ErrNotFound) {
		httpx.WriteError(w, r, httpx.NotFound("document not found"))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, dbErr(err))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"document": d, "versions": vs})
}

func (h *Handler) compareVersions(w http.ResponseWriter, r *http.Request) {
	if _, err := uuid.Parse(r.PathValue("document_id")); err != nil {
		httpx.WriteError(w, r, httpx.NotFound("document not found"))
		return
	}
	q := httpx.ParseQuery(r, "from", "to")
	from := q.Int("from", 0, 1, 1<<30)
	to := q.Int("to", 0, 1, 1<<30)
	if from == 0 {
		q.Fail("from", "is required (a version number)")
	}
	if to == 0 {
		q.Fail("to", "is required (a version number)")
	}
	if err := q.Err(); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ownerID, _ := owner(r)
	id := r.PathValue("document_id")
	a, err := h.store().VersionSnapshot(r.Context(), ownerID, id, from)
	if err == nil {
		var b *Snapshot
		b, err = h.store().VersionSnapshot(r.Context(), ownerID, id, to)
		if err == nil {
			httpx.WriteJSON(w, http.StatusOK, map[string]any{"document_id": id, "from": from, "to": to,
				"diff": DiffSnapshots(a, b)})
			return
		}
	}
	switch {
	case errors.Is(err, ErrNotFound):
		httpx.WriteError(w, r, httpx.NotFound("document or version not found"))
	case errors.Is(err, ErrContentGone):
		httpx.WriteError(w, r, httpx.NewError(http.StatusConflict, "content_deleted",
			"the content of one of these versions was deleted with its job; only its hash and change summary remain"))
	default:
		httpx.WriteError(w, r, dbErr(err))
	}
}

// documentStore is the part of the Postgres store the document handlers use.
type documentStore interface {
	ListDocuments(ctx context.Context, owner, canonical string, limit, offset int) ([]Document, error)
	GetDocument(ctx context.Context, owner, id string) (*Document, []Version, error)
	VersionSnapshot(ctx context.Context, owner, id string, version int) (*Snapshot, error)
}

func (h *Handler) store() documentStore {
	if ds, ok := h.Service.Store.(documentStore); ok {
		return ds
	}
	return noDocuments{}
}

type noDocuments struct{}

func (noDocuments) ListDocuments(context.Context, string, string, int, int) ([]Document, error) {
	return nil, nil
}
func (noDocuments) GetDocument(context.Context, string, string) (*Document, []Version, error) {
	return nil, nil, ErrNotFound
}
func (noDocuments) VersionSnapshot(context.Context, string, string, int) (*Snapshot, error) {
	return nil, ErrNotFound
}

// ---- diff ----

// Hunk is a run of paragraphs that are equal, removed (only in "from") or added (only in "to").
type Hunk struct {
	Op         string   `json:"op"` // equal | delete | insert
	FromStart  int      `json:"from_start"`
	ToStart    int      `json:"to_start"`
	Count      int      `json:"count"`
	Paragraphs []string `json:"paragraphs,omitempty"` // omitted for long equal runs
}

// SnapshotDiff is the comparison of two versions.
type SnapshotDiff struct {
	Title       *[2]*string   `json:"title"` // [from, to] when changed
	Text        TextDiff      `json:"text"`
	Metadata    KeyedDiff     `json:"metadata"`
	Structured  KeyedDiff     `json:"structured"`
	Links       LinksDiff     `json:"links"`
	Unchanged   bool          `json:"unchanged"`
	MetaChanges []KeyedChange `json:"metadata_changes,omitempty"`
	DataChanges []KeyedChange `json:"structured_changes,omitempty"`
}

// TextDiff summarizes and lists paragraph changes.
type TextDiff struct {
	Added     int    `json:"paragraphs_added"`
	Removed   int    `json:"paragraphs_removed"`
	Hunks     []Hunk `json:"hunks"`
	Truncated bool   `json:"truncated"` // more hunks than MaxHunks, or too large for a full diff
}

// KeyedDiff counts added, removed and changed keys (flattened paths for structured data).
type KeyedDiff struct {
	Added   int `json:"added"`
	Removed int `json:"removed"`
	Changed int `json:"changed"`
}

// KeyedChange is one changed key with its old and new values.
type KeyedChange struct {
	Key  string `json:"key"`
	From any    `json:"from"`
	To   any    `json:"to"`
}

// LinksDiff lists links added and removed (capped).
type LinksDiff struct {
	Added   []string `json:"added"`
	Removed []string `json:"removed"`
}

const (
	MaxHunks        = 200
	maxLCSCells     = 4_000_000
	contextKeep     = 2
	maxKeyedChanges = 50
	maxLinkChanges  = 100
)

// DiffSnapshots compares two normalized snapshots.
func DiffSnapshots(a, b *Snapshot) SnapshotDiff {
	var d SnapshotDiff
	if !equalStrPtr(a.Title, b.Title) {
		d.Title = &[2]*string{a.Title, b.Title}
	}
	d.Text = diffParagraphs(a.Paragraphs, b.Paragraphs)
	d.Metadata, d.MetaChanges = diffKeyed(a.Metadata, b.Metadata)
	fa, fb := map[string]any{}, map[string]any{}
	flatten(a.Structured, "", fa)
	flatten(b.Structured, "", fb)
	d.Structured, d.DataChanges = diffKeyed(fa, fb)
	d.Links = diffLinks(a.Links, b.Links)
	d.Unchanged = d.Title == nil && d.Text.Added == 0 && d.Text.Removed == 0 && d.Metadata == (KeyedDiff{}) &&
		d.Structured == (KeyedDiff{}) && len(d.Links.Added) == 0 && len(d.Links.Removed) == 0
	return d
}

func equalStrPtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// diffParagraphs is a longest-common-subsequence diff over paragraphs, emitted as hunks
// with long equal runs collapsed to their count.
func diffParagraphs(a, b []string) TextDiff {
	n, m := len(a), len(b)
	if n*m > maxLCSCells {
		// Too large for a full diff: count by multiset difference.
		ca := map[string]int{}
		for _, p := range a {
			ca[p]++
		}
		td := TextDiff{Truncated: true, Hunks: []Hunk{}}
		for _, p := range b {
			if ca[p] > 0 {
				ca[p]--
			} else {
				td.Added++
			}
		}
		for _, c := range ca {
			td.Removed += c
		}
		return td
	}
	lcs := make([][]int32, n+1)
	for i := range lcs {
		lcs[i] = make([]int32, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else if lcs[i+1][j] >= lcs[i][j+1] {
				lcs[i][j] = lcs[i+1][j]
			} else {
				lcs[i][j] = lcs[i][j+1]
			}
		}
	}
	var hunks []Hunk
	push := func(op string, i, j int, p string) {
		if k := len(hunks) - 1; k >= 0 && hunks[k].Op == op {
			hunks[k].Count++
			hunks[k].Paragraphs = append(hunks[k].Paragraphs, p)
			return
		}
		hunks = append(hunks, Hunk{Op: op, FromStart: i, ToStart: j, Count: 1, Paragraphs: []string{p}})
	}
	td := TextDiff{}
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case a[i] == b[j]:
			push("equal", i, j, a[i])
			i, j = i+1, j+1
		case lcs[i+1][j] >= lcs[i][j+1]:
			push("delete", i, j, a[i])
			td.Removed++
			i++
		default:
			push("insert", i, j, b[j])
			td.Added++
			j++
		}
	}
	for ; i < n; i++ {
		push("delete", i, j, a[i])
		td.Removed++
	}
	for ; j < m; j++ {
		push("insert", i, j, b[j])
		td.Added++
	}
	// Keep a little context around changes; collapse the rest of equal runs.
	for k := range hunks {
		h := &hunks[k]
		if h.Op == "equal" && h.Count > 2*contextKeep {
			h.Paragraphs = nil
		}
	}
	if len(hunks) > MaxHunks {
		hunks, td.Truncated = hunks[:MaxHunks], true
	}
	if hunks == nil {
		hunks = []Hunk{}
	}
	td.Hunks = hunks
	return td
}

func flatten(v any, prefix string, out map[string]any) {
	if len(out) >= 5000 {
		return
	}
	switch x := v.(type) {
	case map[string]any:
		for k, y := range x {
			p := k
			if prefix != "" {
				p = prefix + "." + k
			}
			flatten(y, p, out)
		}
	case []any:
		for i, y := range x {
			flatten(y, prefix+"["+strconv.Itoa(i)+"]", out)
		}
	case nil:
		if prefix != "" {
			out[prefix] = nil
		}
	default:
		if prefix == "" {
			prefix = "$"
		}
		out[prefix] = x
	}
}

func diffKeyed(a, b map[string]any) (KeyedDiff, []KeyedChange) {
	var kd KeyedDiff
	var changes []KeyedChange
	keys := make([]string, 0, len(a)+len(b))
	for k := range a {
		keys = append(keys, k)
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		av, inA := a[k]
		bv, inB := b[k]
		switch {
		case !inA:
			kd.Added++
		case !inB:
			kd.Removed++
		case fmt.Sprint(av) != fmt.Sprint(bv):
			kd.Changed++
		default:
			continue
		}
		if len(changes) < maxKeyedChanges {
			changes = append(changes, KeyedChange{Key: k, From: av, To: bv})
		}
	}
	return kd, changes
}

func diffLinks(a, b []string) LinksDiff {
	sa, sb := map[string]bool{}, map[string]bool{}
	for _, l := range a {
		sa[l] = true
	}
	for _, l := range b {
		sb[l] = true
	}
	ld := LinksDiff{Added: []string{}, Removed: []string{}}
	for _, l := range b {
		if !sa[l] && len(ld.Added) < maxLinkChanges {
			ld.Added = append(ld.Added, l)
		}
	}
	for _, l := range a {
		if !sb[l] && len(ld.Removed) < maxLinkChanges {
			ld.Removed = append(ld.Removed, l)
		}
	}
	return ld
}
