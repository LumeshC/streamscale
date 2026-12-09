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
	"time"

	"github.com/LumeshC/streamscale/analytics-api/internal/auth"
	"github.com/LumeshC/streamscale/analytics-api/internal/httpx"
	"github.com/LumeshC/streamscale/pkg/extraction/contract"
	intelcontract "github.com/LumeshC/streamscale/pkg/intelligence/contract"
	"github.com/LumeshC/streamscale/pkg/netguard"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

// Inline/limits for the result document (I3).
const (
	InlineTextLimit = 64 << 10
	excerptLimit    = 4096
)

// Authorizer authenticates requests (auth.Service) and puts the principal in the context.
type Authorizer interface {
	Require(h http.HandlerFunc) http.HandlerFunc
}

// Handler serves /v1/extractions and /v1/search.
type Handler struct {
	Service         *Service
	Auth            Authorizer
	Limiter         SubmitLimiter
	Objects         Objects // nil when S3 is not configured
	Policy          netguard.Policy
	MaxURLsPerJob   int
	ArtifactTimeout time.Duration
	Semantic        SemanticSearcher // Phase 9 semantic search; nil when not configured
	Log             *slog.Logger
}

// Routes lists every extraction operation (all require a principal).
func (h *Handler) Routes() []httpx.MethodRoute {
	r := h.Auth.Require
	return []httpx.MethodRoute{
		{Method: http.MethodPost, Path: "/v1/extractions", Handler: r(h.submit)},
		{Method: http.MethodGet, Path: "/v1/extractions", Handler: r(h.list)},
		{Method: http.MethodGet, Path: "/v1/extractions/{job_id}", Handler: r(h.getJob)},
		{Method: http.MethodDelete, Path: "/v1/extractions/{job_id}", Handler: r(h.deleteJob)},
		{Method: http.MethodGet, Path: "/v1/extractions/{job_id}/result", Handler: r(h.jobResult)},
		{Method: http.MethodPost, Path: "/v1/extractions/{job_id}/retry", Handler: r(h.retry)},
		{Method: http.MethodGet, Path: "/v1/extractions/{job_id}/download", Handler: r(h.download)},
		{Method: http.MethodGet, Path: "/v1/extractions/{job_id}/sources/{source_id}/result", Handler: r(h.getResult)},
		{Method: http.MethodGet, Path: "/v1/extractions/{job_id}/sources/{source_id}/artifacts/{name}", Handler: r(h.getArtifact)},
		{Method: http.MethodGet, Path: "/v1/search", Handler: r(h.search)},
		{Method: http.MethodGet, Path: "/v1/documents", Handler: r(h.listDocuments)},
		{Method: http.MethodGet, Path: "/v1/documents/{document_id}", Handler: r(h.getDocument)},
		{Method: http.MethodGet, Path: "/v1/documents/{document_id}/compare", Handler: r(h.compareVersions)},
		{Method: http.MethodGet, Path: "/v1/admin/storage", Handler: r(h.storage)},
		{Method: http.MethodPost, Path: "/v1/extractions/{job_id}/refresh", Handler: r(h.refresh)},
		{Method: http.MethodGet, Path: "/v1/admin/dead-letters", Handler: r(h.listDeadLetters)},
		{Method: http.MethodGet, Path: "/v1/admin/dead-letters/{id}", Handler: r(h.getDeadLetter)},
		{Method: http.MethodPost, Path: "/v1/admin/dead-letters/{id}/replay", Handler: r(h.replayDeadLetter)},
		{Method: http.MethodPost, Path: "/v1/admin/dead-letters/{id}/discard", Handler: r(h.discardDeadLetter)},
		{Method: http.MethodGet, Path: "/v1/admin/stale", Handler: r(h.staleJobs)},
	}
}

var longRunning = regexp.MustCompile(`^/v1/extractions/[^/]+/(sources/[^/]+/artifacts/[^/]+|download)$`)

// IsArtifactRequest exempts downloads (artifacts and job exports) and semantic searches
// from the global request deadline; those handlers apply their own timeouts
// (ArtifactTimeout; the embed client's timeout, which covers a model load).
func IsArtifactRequest(r *http.Request) bool {
	return longRunning.MatchString(r.URL.Path) || (r.URL.Path == "/v1/search" && r.URL.Query().Get("mode") == "semantic")
}

// owner returns the principal's ID (the data owner) and the credential used.
func owner(r *http.Request) (string, string) {
	p := auth.FromContext(r.Context())
	return p.ID, p.Credential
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
	versionView
}

// versionView is the Phase 10 document/version information of a source.
type versionView struct {
	DocumentID     *string `json:"document_id"`
	Version        *int    `json:"version"`
	ChangeKind     *string `json:"change_kind"` // first | changed | unchanged | reused
	ReusedFrom     *string `json:"reused_from_source_id"`
	JoinedSourceID *string `json:"joined_source_id"`
}

func viewVersion(s Source) versionView {
	return versionView{DocumentID: s.DocumentID, Version: s.Version, ChangeKind: s.ChangeKind,
		ReusedFrom: s.ReusedFrom, JoinedSourceID: s.JoinedSource}
}

type jobView struct {
	JobID          string                 `json:"job_id"`
	Status         string                 `json:"status"`
	Profile        string                 `json:"profile"`
	Render         string                 `json:"render"`
	Options        contract.Options       `json:"options"`
	AI             *intelcontract.Options `json:"ai"`
	SourceCount    int                    `json:"source_count"`
	SucceededCount int                    `json:"succeeded_count"`
	FailedCount    int                    `json:"failed_count"`
	CreatedAt      time.Time              `json:"created_at"`
	UpdatedAt      time.Time              `json:"updated_at"`
	CompletedAt    *time.Time             `json:"completed_at"`
	Sources        []sourceView           `json:"sources,omitempty"`
}

func viewJob(j *Job, sources []Source) jobView {
	v := jobView{JobID: j.ID, Status: j.Status, Profile: j.Profile, Render: j.RenderMode, Options: j.Options, AI: j.AI,
		SourceCount: j.SourceCount, SucceededCount: j.Succeeded, FailedCount: j.Failed,
		CreatedAt: j.CreatedAt.UTC(), UpdatedAt: j.UpdatedAt.UTC(), CompletedAt: j.CompletedAt}
	if sources != nil {
		v.Sources = make([]sourceView, len(sources))
		for i, s := range sources {
			sv := sourceView{SourceID: s.ID, Position: s.Position, URL: s.SubmittedURL, NormalizedURL: s.NormalizedURL,
				Status: s.Status, Attempts: s.Attempts, MaxAttempts: s.MaxAttempts, SourceType: s.SourceType,
				ContentType: s.ContentType, FinalURL: s.FinalURL, NextAttemptAt: s.NextAttemptAt,
				CompletedAt: s.CompletedAt, ResultAvailable: s.HasResult, versionView: viewVersion(s)}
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
	ownerID, credential := owner(r)
	sub, err := ParseSubmission(r, h.Policy, h.MaxURLsPerJob)
	if err != nil {
		h.Service.Metrics.rejected("rejected")
		httpx.WriteError(w, r, err)
		return
	}
	if ok, wait := h.Limiter.Allow(r.Context(), ownerID); !ok {
		w.Header().Set("Retry-After", itoa(int(wait.Seconds())+1))
		httpx.WriteError(w, r, httpx.NewError(http.StatusTooManyRequests, httpx.CodeRateLimited,
			"submission rate limit exceeded for this API key"))
		return
	}
	res, err := h.Service.Submit(r.Context(), ownerID, credential, httpx.RequestID(r.Context()), sub)
	if errors.Is(err, ErrOwnerGone) {
		httpx.WriteError(w, r, httpx.NewError(http.StatusUnauthorized, httpx.CodeUnauthorized, err.Error()))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, dbErr(err))
		return
	}
	if res.Conflict {
		h.Service.Metrics.rejected("conflict")
		httpx.WriteError(w, r, httpx.NewError(http.StatusConflict, httpx.CodeIdempotencyConflict,
			"Idempotency-Key was already used with a different request body"))
		return
	}
	w.Header().Set("Location", "/v1/extractions/"+res.Job.ID)
	status := http.StatusAccepted
	if res.Replayed {
		w.Header().Set("Idempotent-Replayed", "true")
		status = http.StatusOK
		h.Service.Metrics.rejected("replayed")
	} else {
		h.Service.Metrics.submitted("accepted", res.Sources)
	}
	httpx.WriteJSON(w, status, viewJob(res.Job, res.Sources))
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	q := httpx.ParseQuery(r, "limit", "cursor", "status", "created_from", "created_to")
	limit := q.Int("limit", 20, 1, 100)
	var f JobFilter
	f.Status = q.Enum("status", "", contract.JobQueued, contract.JobRunning, contract.JobSucceeded,
		contract.JobPartiallySucceeded, contract.JobFailed)
	if t, ok := q.Time("created_from"); ok {
		f.CreatedFrom = &t
	}
	if t, ok := q.Time("created_to"); ok {
		f.CreatedTo = &t
	}
	if f.CreatedFrom != nil && f.CreatedTo != nil && !f.CreatedFrom.Before(*f.CreatedTo) {
		q.Fail("created_to", "must be after created_from")
	}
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
	ownerID, _ := owner(r)
	jobs, err := h.Service.Store.ListJobs(r.Context(), ownerID, f, after, limit+1)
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
	ownerID, _ := owner(r)
	j, srcs, err := h.Service.Store.GetJob(r.Context(), ownerID, r.PathValue("job_id"))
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
	ownerID, _ := owner(r)
	res, links, err := h.Service.Store.GetResult(r.Context(), ownerID, jobID, sourceID)
	if errors.Is(err, ErrNotFound) {
		httpx.WriteError(w, r, httpx.NotFound("result not found (the source may not have succeeded yet)"))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, dbErr(err))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, h.resultDoc(r.Context(), res, links))
}

// resultDoc assembles the extraction-result/1 document (+ artifacts) for one
// stored result. Shared by the per-source result route and the job export.
func (h *Handler) resultDoc(ctx context.Context, res *ResultRow, links []Link) map[string]any {
	// Redirect chain, final URL and timings live in the stored result.json.
	stored := h.storedResult(ctx, res.ResultObjectKey)

	var text *string
	truncated := res.TextLength > InlineTextLimit
	switch {
	case res.TextLength == 0:
	case res.TextLength <= excerptLimit && res.TextExcerpt != nil:
		text = res.TextExcerpt
	case !truncated && res.TextObjectKey != nil && h.Objects != nil:
		if rc, _, err := h.Objects.Get(ctx, *res.TextObjectKey); err == nil {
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
	base := "/v1/extractions/" + res.JobID + "/sources/" + res.SourceID + "/artifacts/"
	arts := []artifactView{}
	add := func(name string, key *string) {
		if key == nil {
			return
		}
		av := artifactView{Name: name, Href: base + name}
		if h.Objects != nil {
			if n, err := h.Objects.Size(ctx, *key); err == nil {
				av.SizeBytes = &n
			}
		}
		arts = append(arts, av)
	}
	add("raw", res.RawObjectKey)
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
	return doc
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
	ownerID, _ := owner(r)
	res, _, err := h.Service.Store.GetResult(ctx, ownerID, r.PathValue("job_id"), r.PathValue("source_id"))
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
		key = res.RawObjectKey
		if key == nil && res.RawExpiredAt != nil {
			httpx.WriteError(w, r, httpx.NotFound("raw file expired (retention)"))
			return
		}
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
