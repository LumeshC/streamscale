package extraction

// Phase 10.3 routes: dead letters and stale jobs (admin users only) and job refresh.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/LumeshC/streamscale/analytics-api/internal/auth"
	"github.com/LumeshC/streamscale/analytics-api/internal/httpx"
)

// requireAdmin writes 403 unless the caller is an admin user and returns the actor name.
func requireAdmin(w http.ResponseWriter, r *http.Request) (string, bool) {
	p := auth.FromContext(r.Context())
	if p == nil || p.Role != "admin" {
		httpx.WriteError(w, r, httpx.NewError(http.StatusForbidden, httpx.CodeForbidden, "admin role required"))
		return "", false
	}
	if p.Email != "" {
		return p.Email, true
	}
	return p.ID, true
}

func (h *Handler) deadLetterAdmin(w http.ResponseWriter, r *http.Request) (DeadLetterAdmin, string, bool) {
	actor, ok := requireAdmin(w, r)
	if !ok {
		return nil, "", false
	}
	da, ok := h.Service.Store.(DeadLetterAdmin)
	if !ok {
		httpx.WriteError(w, r, httpx.Unavailable("dead letters are unavailable", nil))
		return nil, "", false
	}
	return da, actor, true
}

type deadLetterView struct {
	DeadLetter
	Payload any `json:"payload,omitempty"`
}

func (h *Handler) listDeadLetters(w http.ResponseWriter, r *http.Request) {
	da, _, ok := h.deadLetterAdmin(w, r)
	if !ok {
		return
	}
	q := httpx.ParseQuery(r, "status", "reason", "topic", "limit", "cursor")
	limit := q.Int("limit", 50, 1, 200)
	f := DeadLetterFilter{Status: q.Enum("status", DLOpen, DLOpen, DLReplayed, DLDiscarded, "all"),
		Reason: q.String("reason", ""), Topic: q.String("topic", "")}
	if c := q.String("cursor", ""); c != "" {
		n, err := strconv.ParseInt(c, 10, 64)
		if err != nil || n <= 0 {
			q.Fail("cursor", "must be a positive integer")
		}
		f.Before = n
	}
	if err := q.Err(); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if f.Status == "all" {
		f.Status = ""
	}
	items, err := da.ListDeadLetters(r.Context(), f, limit+1)
	if err != nil {
		httpx.WriteError(w, r, dbErr(err))
		return
	}
	counts, err := da.DeadLetterCounts(r.Context())
	if err != nil {
		httpx.WriteError(w, r, dbErr(err))
		return
	}
	var next *string
	if len(items) > limit {
		items = items[:limit]
		c := strconv.FormatInt(items[limit-1].ID, 10)
		next = &c
	}
	if items == nil {
		items = []DeadLetter{}
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"data": items, "counts": counts, "page": map[string]any{"limit": limit, "next_cursor": next},
	})
}

func deadLetterID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		httpx.WriteError(w, r, httpx.NotFound("dead letter not found"))
		return 0, false
	}
	return id, true
}

func (h *Handler) getDeadLetter(w http.ResponseWriter, r *http.Request) {
	da, _, ok := h.deadLetterAdmin(w, r)
	if !ok {
		return
	}
	id, ok := deadLetterID(w, r)
	if !ok {
		return
	}
	d, err := da.GetDeadLetter(r.Context(), id)
	if errors.Is(err, ErrNotFound) {
		httpx.WriteError(w, r, httpx.NotFound("dead letter not found"))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, dbErr(err))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, deadLetterView{DeadLetter: *d, Payload: PayloadView(d.Payload)})
}

func (h *Handler) resolveErr(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, ErrNotFound):
		httpx.WriteError(w, r, httpx.NotFound("dead letter not found"))
	case errors.Is(err, ErrDeadLetterResolved):
		httpx.WriteError(w, r, httpx.NewError(http.StatusConflict, httpx.CodeAlreadyResolved, "dead letter was already resolved"))
	case errors.Is(err, ErrNotReplayable):
		httpx.WriteError(w, r, httpx.NewError(http.StatusConflict, httpx.CodeNotReplayable,
			"nothing to replay: no failed source, and the payload is truncated or its original topic unknown"))
	case errors.Is(err, ErrRetryLimit):
		httpx.WriteError(w, r, httpx.NewError(http.StatusConflict, httpx.CodeRetryLimit,
			"the source already used the maximum number of attempts"))
	default:
		httpx.WriteError(w, r, httpx.Unavailable("could not resolve the dead letter", err))
	}
}

func (h *Handler) replayDeadLetter(w http.ResponseWriter, r *http.Request) {
	da, actor, ok := h.deadLetterAdmin(w, r)
	if !ok {
		return
	}
	id, ok := deadLetterID(w, r)
	if !ok {
		return
	}
	plan, err := h.Service.ReplayDeadLetter(r.Context(), da, id, actor)
	if err != nil {
		h.resolveErr(w, r, err)
		return
	}
	out := map[string]any{"id": id, "status": DLReplayed, "mode": plan.Mode, "resolution": plan.Resolution}
	if plan.Source != nil {
		out["job_id"], out["source_id"] = plan.Source.JobID, plan.Source.ID
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (h *Handler) discardDeadLetter(w http.ResponseWriter, r *http.Request) {
	da, actor, ok := h.deadLetterAdmin(w, r)
	if !ok {
		return
	}
	id, ok := deadLetterID(w, r)
	if !ok {
		return
	}
	var body struct {
		Note string `json:"note"`
	}
	if r.ContentLength != 0 {
		dec := json.NewDecoder(io.LimitReader(r.Body, 8<<10))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			httpx.WriteError(w, r, httpx.InvalidBody(httpx.FieldError{Field: "body", Reason: "invalid JSON or unknown field"}))
			return
		}
		if len(body.Note) > 500 {
			httpx.WriteError(w, r, httpx.InvalidBody(httpx.FieldError{Field: "note", Reason: "at most 500 characters"}))
			return
		}
	}
	if err := da.DiscardDeadLetter(r.Context(), id, actor, body.Note); err != nil {
		h.resolveErr(w, r, err)
		return
	}
	h.Service.Log.Info("dead letter discarded", "id", id, "actor", actor)
	h.Service.Metrics.resolved("discarded")
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"id": id, "status": DLDiscarded})
}

// StaleReporter is implemented by Postgres.
type StaleReporter interface {
	StaleReport(ctx context.Context, after time.Duration, limit int) ([]StaleJob, []ReliabilityEvent, error)
}

func (h *Handler) staleJobs(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireAdmin(w, r); !ok {
		return
	}
	sr, ok := h.Service.Store.(StaleReporter)
	if !ok {
		httpx.WriteError(w, r, httpx.Unavailable("stale report is unavailable", nil))
		return
	}
	after := h.Service.staleAfter()
	jobs, events, err := sr.StaleReport(r.Context(), after, 100)
	if err != nil {
		httpx.WriteError(w, r, dbErr(err))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"stale_after_s": int(after.Seconds()), "jobs": jobs, "events": events,
	})
}

// Refresher is implemented by Postgres.
type Refresher interface {
	JobURLs(ctx context.Context, owner, jobID string) (*Job, []string, error)
	SetRefreshOf(ctx context.Context, jobID, of string) error
}

// refresh serves POST /v1/extractions/{job_id}/refresh: a new job with the same URLs and
// settings and refresh semantics (always fetched; a new version only when content changed).
// The original job and every earlier version stay.
func (h *Handler) refresh(w http.ResponseWriter, r *http.Request) {
	if !validIDs(r, "job_id") {
		httpx.WriteError(w, r, httpx.NotFound("extraction job not found"))
		return
	}
	rf, ok := h.Service.Store.(Refresher)
	if !ok {
		httpx.WriteError(w, r, httpx.Unavailable("refresh is unavailable", nil))
		return
	}
	ownerID, credential := owner(r)
	idem := r.Header.Get("Idempotency-Key")
	if idem != "" && !idempotencyKeyPattern.MatchString(idem) {
		httpx.WriteError(w, r, httpx.InvalidBody(httpx.FieldError{Field: "Idempotency-Key",
			Reason: "must be 1-128 characters of [A-Za-z0-9._:-]"}))
		return
	}
	orig, urls, err := rf.JobURLs(r.Context(), ownerID, r.PathValue("job_id"))
	if errors.Is(err, ErrNotFound) {
		httpx.WriteError(w, r, httpx.NotFound("extraction job not found"))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, dbErr(err))
		return
	}
	sub := &Submission{Profile: orig.Profile, RenderMode: orig.RenderMode, Options: orig.Options, AI: orig.AI,
		Refresh: true, IdempotencyKey: idem}
	var errs []httpx.FieldError
	for i, u := range urls {
		norm, err := h.Policy.NormalizeURL(u)
		if err != nil { // the policy may have changed since the job was submitted
			errs = append(errs, httpx.FieldError{Field: "urls[" + strconv.Itoa(i) + "]", Reason: "no longer allowed"})
			continue
		}
		sub.URLs, sub.NormalizedURLs = append(sub.URLs, u), append(sub.NormalizedURLs, norm)
	}
	if len(errs) > 0 {
		httpx.WriteError(w, r, httpx.InvalidBody(errs...))
		return
	}
	sub.RequestHash = requestHash(sub)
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
		httpx.WriteError(w, r, httpx.NewError(http.StatusConflict, httpx.CodeIdempotencyConflict,
			"Idempotency-Key was already used with a different request body"))
		return
	}
	if res.Replayed {
		h.Service.Metrics.rejected("replayed")
	} else {
		h.Service.Metrics.submitted("refresh", res.Sources)
	}
	if !res.Replayed {
		if err := rf.SetRefreshOf(r.Context(), res.Job.ID, orig.ID); err != nil {
			h.Log.Warn("refresh: recording the original job failed", "job_id", res.Job.ID, "err", err)
		}
	}
	w.Header().Set("Location", "/v1/extractions/"+res.Job.ID)
	status := http.StatusAccepted
	if res.Replayed {
		w.Header().Set("Idempotent-Replayed", "true")
		status = http.StatusOK
	}
	v := viewJob(res.Job, res.Sources)
	httpx.WriteJSON(w, status, struct {
		jobView
		RefreshOf string `json:"refresh_of"`
	}{v, orig.ID})
}
