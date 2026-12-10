package extraction

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/LumeshC/streamscale/analytics-api/internal/httpx"
	"github.com/LumeshC/streamscale/analytics-api/internal/intelligence"
	"github.com/LumeshC/streamscale/pkg/extraction/contract"
	"github.com/google/uuid"
)

// Phase 8 handlers: job result summary, retry, delete, export, search.

type summaryView struct {
	SourceID      string         `json:"source_id"`
	Position      int            `json:"position"`
	URL           string         `json:"url"`
	Status        string         `json:"status"`
	SourceType    *string        `json:"source_type"`
	ContentType   *string        `json:"content_type"`
	FinalURL      *string        `json:"final_url"`
	Attempts      int            `json:"attempts"`
	Title         *string        `json:"title"`
	TextExcerpt   *string        `json:"text_excerpt"`
	TextLength    int64          `json:"text_length"`
	LinkCount     int            `json:"link_count"`
	WarningsCount int            `json:"warnings_count"`
	Error         *errorView     `json:"error"`
	ResultHref    *string        `json:"result_href"`
	Artifacts     []artifactView `json:"artifacts"`
	versionView
}

func (h *Handler) jobResult(w http.ResponseWriter, r *http.Request) {
	if !validIDs(r, "job_id") {
		httpx.WriteError(w, r, httpx.NotFound("extraction job not found"))
		return
	}
	ownerID, _ := owner(r)
	jobID := r.PathValue("job_id")
	j, _, err := h.Service.Store.GetJob(r.Context(), ownerID, jobID)
	if errors.Is(err, ErrNotFound) {
		httpx.WriteError(w, r, httpx.NotFound("extraction job not found"))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, dbErr(err))
		return
	}
	sums, err := h.Service.Store.ResultSummaries(r.Context(), ownerID, jobID)
	if err != nil && !errors.Is(err, ErrNotFound) {
		httpx.WriteError(w, r, dbErr(err))
		return
	}
	out := make([]summaryView, len(sums))
	for i, ss := range sums {
		v := summaryView{SourceID: ss.ID, Position: ss.Position, URL: ss.SubmittedURL, Status: ss.Status,
			SourceType: ss.SourceType, ContentType: ss.ContentType, FinalURL: ss.FinalURL, Attempts: ss.Attempts,
			Title: ss.Title, TextExcerpt: ss.TextExcerpt, TextLength: ss.TextLength, LinkCount: ss.LinkCount,
			WarningsCount: ss.WarningsCount, Artifacts: []artifactView{}, versionView: viewVersion(ss.Source)}
		if ss.LastErrorCode != nil {
			v.Error = &errorView{Code: *ss.LastErrorCode, Class: ss.LastErrorClass, Message: ss.LastErrorMessage}
		}
		if ss.ResultAttempt != nil {
			base := "/v1/extractions/" + jobID + "/sources/" + ss.ID
			href := base + "/result"
			v.ResultHref = &href
			for _, a := range []struct {
				name string
				key  *string
			}{{"raw", ss.RawObjectKey}, {"result", ss.ResultObjectKey}, {"text", ss.TextObjectKey},
				{"structured", ss.StructObjectKey}} {
				if a.key != nil {
					v.Artifacts = append(v.Artifacts, artifactView{Name: a.name, Href: base + "/artifacts/" + a.name})
				}
			}
		}
		out[i] = v
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"job_id": j.ID, "status": j.Status, "sources": out})
}

func (h *Handler) retry(w http.ResponseWriter, r *http.Request) {
	if !validIDs(r, "job_id") {
		httpx.WriteError(w, r, httpx.NotFound("extraction job not found"))
		return
	}
	var body struct {
		SourceIDs []string `json:"source_ids"`
	}
	if r.ContentLength != 0 {
		dec := json.NewDecoder(io.LimitReader(r.Body, 64<<10))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			httpx.WriteError(w, r, httpx.InvalidBody(httpx.FieldError{Field: "body", Reason: "invalid JSON or unknown field"}))
			return
		}
	}
	if len(body.SourceIDs) > 100 {
		httpx.WriteError(w, r, httpx.InvalidBody(httpx.FieldError{Field: "source_ids", Reason: "at most 100 IDs"}))
		return
	}
	for i, id := range body.SourceIDs {
		if _, err := uuid.Parse(id); err != nil {
			httpx.WriteError(w, r, httpx.InvalidBody(httpx.FieldError{Field: fmt.Sprintf("source_ids[%d]", i),
				Reason: "must be a UUID"}))
			return
		}
	}
	ownerID, _ := owner(r)
	j, srcs, err := h.Service.Retry(r.Context(), ownerID, r.PathValue("job_id"), body.SourceIDs)
	switch {
	case errors.Is(err, ErrNotFound):
		httpx.WriteError(w, r, httpx.NotFound("extraction job not found"))
		return
	case errors.Is(err, ErrNothingToRetry):
		httpx.WriteError(w, r, httpx.NewError(http.StatusConflict, httpx.CodeNothingToRetry,
			"no failed sources to retry"))
		return
	case errors.Is(err, ErrRetryLimit):
		httpx.WriteError(w, r, httpx.NewError(http.StatusConflict, httpx.CodeRetryLimit,
			fmt.Sprintf("failed sources already used the maximum of %d attempts", MaxAttemptsCap)))
		return
	case err != nil:
		httpx.WriteError(w, r, dbErr(err))
		return
	}
	httpx.WriteJSON(w, http.StatusAccepted, viewJob(j, srcs))
}

func (h *Handler) deleteJob(w http.ResponseWriter, r *http.Request) {
	if !validIDs(r, "job_id") {
		httpx.WriteError(w, r, httpx.NotFound("extraction job not found"))
		return
	}
	ownerID, _ := owner(r)
	err := h.Service.Store.RequestDelete(r.Context(), ownerID, r.PathValue("job_id"), time.Now().UTC())
	if errors.Is(err, ErrNotFound) {
		httpx.WriteError(w, r, httpx.NotFound("extraction job not found"))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, dbErr(err))
		return
	}
	httpx.WriteJSON(w, http.StatusAccepted, map[string]any{"job_id": r.PathValue("job_id"), "status": "deleting",
		"message": "pending work was cancelled; the job's data and stored files are being permanently deleted"})
}

// csvSafe neutralizes spreadsheet formula injection (cells starting = + - @ tab CR).
func csvSafe(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func (h *Handler) download(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), h.ArtifactTimeout)
	defer cancel()
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(h.ArtifactTimeout + 5*time.Second))
	q := httpx.ParseQuery(r, "format")
	format := q.Enum("format", "json", "json", "csv")
	if err := q.Err(); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if !validIDs(r, "job_id") {
		httpx.WriteError(w, r, httpx.NotFound("extraction job not found"))
		return
	}
	ownerID, _ := owner(r)
	jobID := r.PathValue("job_id")
	sums, err := h.Service.Store.ResultSummaries(ctx, ownerID, jobID)
	if errors.Is(err, ErrNotFound) {
		httpx.WriteError(w, r, httpx.NotFound("extraction job not found"))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, dbErr(err))
		return
	}
	hd := w.Header()
	hd.Set("Content-Disposition", fmt.Sprintf(`attachment; filename="extraction-%s.%s"`, jobID, format))
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Cache-Control", "private, no-store")
	if format == "csv" {
		hd.Set("Content-Type", "text/csv; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		cw := csv.NewWriter(w)
		_ = cw.Write([]string{"url", "status", "source_type", "content_type", "title", "text_length", "error_code",
			"error_message"})
		for _, ss := range sums {
			_ = cw.Write([]string{csvSafe(ss.SubmittedURL), ss.Status, deref(ss.SourceType), deref(ss.ContentType),
				csvSafe(deref(ss.Title)), fmt.Sprint(ss.TextLength), deref(ss.LastErrorCode),
				csvSafe(deref(ss.LastErrorMessage))})
		}
		cw.Flush()
		return
	}
	hd.Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	enc := json.NewEncoder(w)
	_, _ = io.WriteString(w, `{"job_id":`+fmt.Sprintf("%q", jobID)+`,"schema_version":"`+contract.ResultSchemaVersion+`","sources":[`)
	for i, ss := range sums {
		if i > 0 {
			_, _ = io.WriteString(w, ",")
		}
		entry := map[string]any{"source_id": ss.ID, "url": ss.SubmittedURL, "status": ss.Status, "result": nil}
		if ss.LastErrorCode != nil {
			entry["error"] = errorView{Code: *ss.LastErrorCode, Class: ss.LastErrorClass, Message: ss.LastErrorMessage}
		}
		if ss.ResultAttempt != nil {
			if res, links, err := h.Service.Store.GetResult(ctx, ownerID, jobID, ss.ID); err == nil {
				entry["result"] = h.resultDoc(ctx, res, links)
			}
		}
		if err := enc.Encode(entry); err != nil {
			h.Log.Warn("export interrupted", "job_id", jobID, "err", err)
			return
		}
	}
	_, _ = io.WriteString(w, "]}\n")
}

type searchHitView struct {
	JobID       string     `json:"job_id"`
	SourceID    string     `json:"source_id"`
	URL         string     `json:"url"`
	Title       *string    `json:"title"`
	SourceType  string     `json:"source_type"`
	Snippet     string     `json:"snippet"`
	Rank        float32    `json:"rank"`
	ExtractedAt time.Time  `json:"extracted_at"`
	ResultHref  string     `json:"result_href"`
	Match       *matchView `json:"match,omitempty"` // semantic: the best-matching chunk
}

type matchView struct {
	CharStart int `json:"char_start"`
	CharEnd   int `json:"char_end"`
}

type searchCursor struct {
	Offset int `json:"o"`
}

// MaxSearchResults bounds how deep search pagination can go.
const MaxSearchResults = 500

func (h *Handler) search(w http.ResponseWriter, r *http.Request) {
	q := httpx.ParseQuery(r, "q", "source_type", "job_id", "limit", "cursor", "mode")
	mode := q.Enum("mode", "text", "text", "semantic")
	text := strings.TrimSpace(q.String("q", ""))
	if n := utf8.RuneCountInString(text); n < 2 || n > 200 {
		q.Fail("q", "must be 2-200 characters")
	}
	limit := q.Int("limit", 20, 1, 50)
	sourceType := q.Enum("source_type", "", "html", "html_rendered", "rest_api", "json", "xml", "pdf", "csv",
		"xlsx", "docx", "image", "zip")
	jobID := q.String("job_id", "")
	if jobID != "" {
		if _, err := uuid.Parse(jobID); err != nil {
			q.Fail("job_id", "must be a UUID")
		}
	}
	var cur searchCursor
	q.Cursor(&cur)
	if cur.Offset < 0 || cur.Offset >= MaxSearchResults {
		q.Fail("cursor", "invalid cursor; use next_cursor from a previous response")
	}
	if err := q.Err(); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ownerID, _ := owner(r)
	if mode == "semantic" {
		h.semanticSearch(w, r, ownerID, intelligence.SemanticQuery{Text: text, SourceType: sourceType, JobID: jobID,
			Limit: limit + 1, Offset: cur.Offset}, limit, cur.Offset)
		return
	}
	hits, err := h.Service.Store.Search(r.Context(), ownerID, SearchQuery{Text: text, SourceType: sourceType,
		JobID: jobID, Limit: limit + 1, Offset: cur.Offset})
	if err != nil {
		httpx.WriteError(w, r, dbErr(err))
		return
	}
	page := httpx.Page{Limit: limit}
	if len(hits) > limit {
		hits = hits[:limit]
		if next := cur.Offset + limit; next < MaxSearchResults {
			page.NextCursor = httpx.EncodeCursor(searchCursor{Offset: next})
		}
	}
	out := make([]searchHitView, len(hits))
	for i, h := range hits {
		out[i] = searchHitView{JobID: h.JobID, SourceID: h.SourceID, URL: h.URL, Title: h.Title,
			SourceType: h.SourceType, Snippet: h.Snippet, Rank: h.Rank, ExtractedAt: h.Extracted.UTC(),
			ResultHref: "/v1/extractions/" + h.JobID + "/sources/" + h.SourceID + "/result"}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"query": text, "mode": "text", "data": out, "page": page})
}

// SemanticSearcher answers mode=semantic searches (Phase 9). nil: not configured.
type SemanticSearcher interface {
	Search(ctx context.Context, owner string, q intelligence.SemanticQuery) ([]intelligence.SemanticHit, error)
}

func (h *Handler) semanticSearch(w http.ResponseWriter, r *http.Request, ownerID string, q intelligence.SemanticQuery,
	limit, offset int) {
	if h.Semantic == nil {
		httpx.WriteError(w, r, httpx.Unavailable("semantic search is not configured", nil))
		return
	}
	hits, err := h.Semantic.Search(r.Context(), ownerID, q)
	if errors.Is(err, intelligence.ErrEmbedUnavailable) {
		httpx.WriteError(w, r, httpx.Unavailable("semantic search is unavailable: the AI service could not embed the query", err))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, dbErr(err))
		return
	}
	page := httpx.Page{Limit: limit}
	if len(hits) > limit {
		hits = hits[:limit]
		if next := offset + limit; next < MaxSearchResults {
			page.NextCursor = httpx.EncodeCursor(searchCursor{Offset: next})
		}
	}
	out := make([]searchHitView, len(hits))
	for i, x := range hits {
		out[i] = searchHitView{JobID: x.JobID, SourceID: x.SourceID, URL: x.URL, Title: x.Title,
			SourceType: x.SourceType, Snippet: x.Snippet, Rank: float32(x.Score), ExtractedAt: x.Extracted.UTC(),
			ResultHref: "/v1/extractions/" + x.JobID + "/sources/" + x.SourceID + "/result",
			Match:      &matchView{CharStart: x.CharStart, CharEnd: x.CharEnd}}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"query": q.Text, "mode": "semantic", "data": out, "page": page})
}
