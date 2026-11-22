package extraction

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/LumeshC/streamscale/analytics-api/internal/httpx"
	"github.com/LumeshC/streamscale/pkg/extraction/contract"
	"github.com/LumeshC/streamscale/pkg/netguard"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

// Inline/limits for the result document (I3).
const (
	InlineTextLimit = 64 << 10
	excerptLimit    = 4096
)

// Handler serves /v1/extractions.
type Handler struct {
	Service         *Service
	Keys            *Keys
	Limiter         SubmitLimiter
	Objects         Objects // nil when S3 is not configured
	Policy          netguard.Policy
	MaxURLsPerJob   int
	ArtifactTimeout time.Duration
	Log             *slog.Logger
}

// Route is a method-qualified route (for the router and the OpenAPI sync test).
type Route struct {
	Method  string
	Path    string // OpenAPI-style path template
	Handler http.HandlerFunc
}

// Routes lists every extraction operation.
func (h *Handler) Routes() []Route {
	return []Route{
		{http.MethodPost, "/v1/extractions", h.Keys.RequireKey(h.submit)},
		{http.MethodGet, "/v1/extractions", h.Keys.RequireKey(h.list)},
		{http.MethodGet, "/v1/extractions/{job_id}", h.Keys.RequireKey(h.getJob)},
		{http.MethodGet, "/v1/extractions/{job_id}/sources/{source_id}/result", h.Keys.RequireKey(h.getResult)},
		{http.MethodGet, "/v1/extractions/{job_id}/sources/{source_id}/artifacts/{name}", h.Keys.RequireKey(h.getArtifact)},
	}
}

var artifactPath = regexp.MustCompile(`^/v1/extractions/[^/]+/sources/[^/]+/artifacts/[^/]+$`)

// IsArtifactRequest exempts downloads from the global request deadline; the
// artifact handler applies ArtifactTimeout itself.
func IsArtifactRequest(r *http.Request) bool { return artifactPath.MatchString(r.URL.Path) }

// Register mounts the routes on mux, plus a JSON fallback for wrong methods.
func (h *Handler) Register(mux *http.ServeMux) {
	methods := map[string][]string{}
	for _, rt := range h.Routes() {
		mux.Handle(rt.Method+" "+rt.Path, rt.Handler)
		if rt.Method == http.MethodGet {
			mux.Handle(http.MethodHead+" "+rt.Path, rt.Handler)
		}
		methods[rt.Path] = append(methods[rt.Path], rt.Method)
	}
	fallback := func(w http.ResponseWriter, r *http.Request) {
		for path, ms := range methods {
			if templateMatch(path, r.URL.Path) {
				w.Header().Set("Allow", strings.Join(ms, ", "))
				httpx.WriteError(w, r, httpx.NewError(http.StatusMethodNotAllowed, httpx.CodeMethodNotAllowed,
					r.Method+" is not allowed on this resource"))
				return
			}
		}
		httpx.WriteError(w, r, httpx.NotFound("no route for "+r.URL.Path))
	}
	mux.HandleFunc("/v1/extractions", fallback)
	mux.HandleFunc("/v1/extractions/", fallback)
}

func templateMatch(tmpl, path string) bool {
	ts, ps := strings.Split(tmpl, "/"), strings.Split(path, "/")
	if len(ts) != len(ps) {
		return false
	}
	for i := range ts {
		if strings.HasPrefix(ts[i], "{") {
			if ps[i] == "" {
				return false
			}
			continue
		}
		if ts[i] != ps[i] {
			return false
		}
	}
	return true
}

// ---- response shapes ----

type errorView struct {
	Code    string  `json:"code"`
	Class   *string `json:"class"`
	Message *string `json:"message"`
}

type sourceView struct {
	SourceID        string     `json:"source_id"`
	Position        int        `json:"position"`
	URL             string     `json:"url"`
	NormalizedURL   string     `json:"normalized_url"`
	Status          string     `json:"status"`
	Attempts        int        `json:"attempts"`
	MaxAttempts     int        `json:"max_attempts"`
	SourceType      *string    `json:"source_type"`
	ContentType     *string    `json:"content_type"`
	FinalURL        *string    `json:"final_url"`
	LastError       *errorView `json:"last_error"`
	NextAttemptAt   *time.Time `json:"next_attempt_at"`
	CompletedAt     *time.Time `json:"completed_at"`
	ResultAvailable bool       `json:"result_available"`
}

type jobView struct {
	JobID          string           `json:"job_id"`
	Status         string           `json:"status"`
	Profile        string           `json:"profile"`
	Render         string           `json:"render"`
	Options        contract.Options `json:"options"`
	SourceCount    int              `json:"source_count"`
	SucceededCount int              `json:"succeeded_count"`
	FailedCount    int              `json:"failed_count"`
	CreatedAt      time.Time        `json:"created_at"`
	UpdatedAt      time.Time        `json:"updated_at"`
	CompletedAt    *time.Time       `json:"completed_at"`
	Sources        []sourceView     `json:"sources,omitempty"`
}

func viewJob(j *Job, sources []Source) jobView {
	v := jobView{JobID: j.ID, Status: j.Status, Profile: j.Profile, Render: j.RenderMode, Options: j.Options,
		SourceCount: j.SourceCount, SucceededCount: j.Succeeded, FailedCount: j.Failed,
		CreatedAt: j.CreatedAt.UTC(), UpdatedAt: j.UpdatedAt.UTC(), CompletedAt: j.CompletedAt}
	if sources != nil {
		v.Sources = make([]sourceView, len(sources))
		for i, s := range sources {
			sv := sourceView{SourceID: s.ID, Position: s.Position, URL: s.SubmittedURL, NormalizedURL: s.NormalizedURL,
				Status: s.Status, Attempts: s.Attempts, MaxAttempts: s.MaxAttempts, SourceType: s.SourceType,
				ContentType: s.ContentType, FinalURL: s.FinalURL, NextAttemptAt: s.NextAttemptAt,
				CompletedAt: s.CompletedAt, ResultAvailable: s.HasResult}
			if s.LastErrorCode != nil {
				sv.LastError = &errorView{Code: *s.LastErrorCode, Class: s.LastErrorClass, Message: s.LastErrorMessage}
			}
			v.Sources[i] = sv
		}
	}
	return v
}

// ---- handlers ----

func (h *Handler) submit(w http.ResponseWriter, r *http.Request) {
	keyID := KeyID(r.Context())
	sub, err := ParseSubmission(r, h.Policy, h.MaxURLsPerJob)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if ok, wait := h.Limiter.Allow(r.Context(), keyID); !ok {
		w.Header().Set("Retry-After", itoa(int(wait.Seconds())+1))
		httpx.WriteError(w, r, httpx.NewError(http.StatusTooManyRequests, httpx.CodeRateLimited,
			"submission rate limit exceeded for this API key"))
		return
	}
	res, err := h.Service.Submit(r.Context(), keyID, httpx.RequestID(r.Context()), sub)
	if err != nil {
		httpx.WriteError(w, r, dbErr(err))
		return
	}
	if res.Conflict {
		httpx.WriteError(w, r, httpx.NewError(http.StatusConflict, httpx.CodeIdempotencyConflict,
			"Idempotency-Key was already used with a different request body"))
		return
	}
	w.Header().Set("Location", "/v1/extractions/"+res.Job.ID)
	status := http.StatusAccepted
	if res.Replayed {
		w.Header().Set("Idempotent-Replayed", "true")
		status = http.StatusOK
	}
	httpx.WriteJSON(w, status, viewJob(res.Job, res.Sources))
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	q := httpx.ParseQuery(r, "limit", "cursor")
	limit := q.Int("limit", 20, 1, 100)
	var cur JobCursor
	hasCursor := q.Cursor(&cur)
	if err := q.Err(); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var after *JobCursor
	if hasCursor {
		after = &cur
	}
	jobs, err := h.Service.Store.ListJobs(r.Context(), KeyID(r.Context()), after, limit+1)
	if err != nil {
		httpx.WriteError(w, r, dbErr(err))
		return
	}
	page := httpx.Page{Limit: limit}
	if len(jobs) > limit {
		jobs = jobs[:limit]
		last := jobs[len(jobs)-1]
		page.NextCursor = httpx.EncodeCursor(JobCursor{CreatedAt: last.CreatedAt, JobID: last.ID})
	}
	data := make([]jobView, len(jobs))
	for i := range jobs {
		data[i] = viewJob(&jobs[i], nil)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": data, "page": page})
}

func validIDs(r *http.Request, names ...string) bool {
	for _, n := range names {
		if _, err := uuid.Parse(r.PathValue(n)); err != nil {
			return false
		}
	}
	return true
}

func (h *Handler) getJob(w http.ResponseWriter, r *http.Request) {
	if !validIDs(r, "job_id") {
		httpx.WriteError(w, r, httpx.NotFound("extraction job not found"))
		return
	}
	j, srcs, err := h.Service.Store.GetJob(r.Context(), KeyID(r.Context()), r.PathValue("job_id"))
	if errors.Is(err, ErrNotFound) {
		httpx.WriteError(w, r, httpx.NotFound("extraction job not found"))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, dbErr(err))
		return
	}
	if srcs == nil {
		srcs = []Source{}
	}
	httpx.WriteJSON(w, http.StatusOK, viewJob(j, srcs))
}

type artifactView struct {
	Name      string `json:"name"`
	SizeBytes *int64 `json:"size_bytes"`
	Href      string `json:"href"`
}

func (h *Handler) getResult(w http.ResponseWriter, r *http.Request) {
	if !validIDs(r, "job_id", "source_id") {
		httpx.WriteError(w, r, httpx.NotFound("result not found"))
		return
	}
	jobID, sourceID := r.PathValue("job_id"), r.PathValue("source_id")
	keyID := KeyID(r.Context())
	res, links, err := h.Service.Store.GetResult(r.Context(), keyID, jobID, sourceID)
	if errors.Is(err, ErrNotFound) {
		httpx.WriteError(w, r, httpx.NotFound("result not found (the source may not have succeeded yet)"))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, dbErr(err))
		return
	}
	// Redirect chain, final URL and timings live in the stored result.json.
	stored := h.storedResult(r.Context(), res.ResultObjectKey)

	var text *string
	truncated := res.TextLength > InlineTextLimit
	switch {
	case res.TextLength == 0:
	case res.TextLength <= excerptLimit && res.TextExcerpt != nil:
		text = res.TextExcerpt
	case !truncated && res.TextObjectKey != nil && h.Objects != nil:
		if rc, _, err := h.Objects.Get(r.Context(), *res.TextObjectKey); err == nil {
			b, err := io.ReadAll(io.LimitReader(rc, InlineTextLimit*4+1))
			rc.Close()
			if err == nil {
				s := string(b)
				text = &s
			}
		}
		if text == nil {
			truncated = true // storage unavailable: point to the artifact instead
		}
	}

	var structured any
	if res.StructuredData != nil {
		structured = json.RawMessage(res.StructuredData)
	} else if v, ok := stored["structured_data"]; ok {
		structured = v
	}
	if links == nil {
		links = []Link{}
	}
	base := "/v1/extractions/" + jobID + "/sources/" + sourceID + "/artifacts/"
	arts := []artifactView{}
	add := func(name string, key *string) {
		if key == nil {
			return
		}
		av := artifactView{Name: name, Href: base + name}
		if h.Objects != nil {
			if n, err := h.Objects.Size(r.Context(), *key); err == nil {
				av.SizeBytes = &n
			}
		}
		arts = append(arts, av)
	}
	add("raw", &res.RawObjectKey)
	add("result", &res.ResultObjectKey)
	add("text", res.TextObjectKey)
	add("structured", res.StructuredObjectKey)

	doc := map[string]any{
		"schema_version":        res.SchemaVersion,
		"job_id":                res.JobID,
		"source_id":             res.SourceID,
		"attempt":               res.Attempt,
		"source_url":            stored["source_url"],
		"final_url":             stored["final_url"],
		"redirect_chain":        orEmpty(stored["redirect_chain"]),
		"source_type":           res.SourceType,
		"content_type":          res.ContentType,
		"declared_content_type": stored["declared_content_type"],
		"status":                res.Status,
		"profile":               res.Profile,
		"title":                 res.Title,
		"extracted_text":        text,
		"text_length":           res.TextLength,
		"text_truncated":        truncated,
		"structured_data":       structured,
		"metadata":              json.RawMessage(res.Metadata),
		"discovered_links":      links,
		"content_hash":          res.ContentHash,
		"bytes_fetched":         res.BytesFetched,
		"extraction_timestamp":  res.ExtractedAt.UTC(),
		"connector_name":        res.ConnectorName,
		"connector_version":     res.ConnectorVersion,
		"warnings":              json.RawMessage(res.Warnings),
		"error":                 nil,
		"timings":               stored["timings"],
		"artifacts":             arts,
	}
	httpx.WriteJSON(w, http.StatusOK, doc)
}

func orEmpty(v any) any {
	if v == nil {
		return []any{}
	}
	return v
}

// storedResult loads result.json (small) for fields not kept in PostgreSQL.
// Returns an empty map when storage is unavailable.
func (h *Handler) storedResult(ctx context.Context, key string) map[string]any {
	out := map[string]any{}
	if h.Objects == nil {
		return out
	}
	rc, _, err := h.Objects.Get(ctx, key)
	if err != nil {
		return out
	}
	defer rc.Close()
	_ = json.NewDecoder(io.LimitReader(rc, 32<<20)).Decode(&out)
	return out
}

var artifactTypes = map[string]string{
	"raw":        "application/octet-stream",
	"result":     "application/json",
	"structured": "application/json",
	"text":       "text/plain; charset=utf-8",
}

func (h *Handler) getArtifact(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), h.ArtifactTimeout)
	defer cancel()
	r = r.WithContext(ctx)
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(h.ArtifactTimeout + 5*time.Second))

	name := r.PathValue("name")
	ctype, known := artifactTypes[name]
	if !known || !validIDs(r, "job_id", "source_id") {
		httpx.WriteError(w, r, httpx.NotFound("artifact not found"))
		return
	}
	res, _, err := h.Service.Store.GetResult(ctx, KeyID(ctx), r.PathValue("job_id"), r.PathValue("source_id"))
	if errors.Is(err, ErrNotFound) {
		httpx.WriteError(w, r, httpx.NotFound("artifact not found"))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, dbErr(err))
		return
	}
	var key *string
	switch name {
	case "raw":
		key = &res.RawObjectKey
	case "result":
		key = &res.ResultObjectKey
	case "text":
		key = res.TextObjectKey
	case "structured":
		key = res.StructuredObjectKey
	}
	if key == nil {
		httpx.WriteError(w, r, httpx.NotFound("artifact not found"))
		return
	}
	if h.Objects == nil {
		httpx.WriteError(w, r, httpx.Unavailable("object storage is not configured", nil))
		return
	}
	rc, size, err := h.Objects.Get(ctx, *key)
	if errors.Is(err, ErrObjectNotFound) {
		httpx.WriteError(w, r, httpx.NotFound("artifact not found"))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, httpx.Unavailable("object storage unavailable", err))
		return
	}
	defer rc.Close()
	hd := w.Header()
	// Fetched content is untrusted: never let a browser render it.
	hd.Set("Content-Type", ctype)
	hd.Set("Content-Length", itoa64(size))
	hd.Set("Content-Disposition", `attachment; filename="`+r.PathValue("source_id")+"-"+name+`"`)
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	hd.Set("Cache-Control", "private, no-store")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	if _, err := io.Copy(w, rc); err != nil {
		h.Log.Warn("artifact stream interrupted", "request_id", httpx.RequestID(ctx), "artifact", name, "err", err)
	}
}

func dbErr(err error) error {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return err
	}
	var ae *httpx.APIError
	var pgErr *pgconn.PgError
	if errors.As(err, &ae) || errors.As(err, &pgErr) {
		return err // SQL errors are bugs: 500 via httpx.FromError, cause logged
	}
	return httpx.Unavailable("extraction storage is unavailable", err)
}

func itoa(n int) string     { return strconv.Itoa(n) }
func itoa64(n int64) string { return strconv.FormatInt(n, 10) }
