package intelligence

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"time"

	"github.com/LumeshC/streamscale/analytics-api/internal/auth"
	"github.com/LumeshC/streamscale/analytics-api/internal/httpx"
	"github.com/LumeshC/streamscale/pkg/intelligence/contract"
	"github.com/google/uuid"
)

// MaxBodyBytes bounds POST …/ai bodies (the 9.2 schema option needs room).
const MaxBodyBytes = 64 << 10

// Message is one Kafka message to publish.
type Message struct {
	Topic   string
	Key     string
	Value   []byte
	Headers map[string]string
}

// Publisher sends messages (acks=all). nil when Kafka is disabled.
type Publisher interface {
	Publish(ctx context.Context, msgs []Message) error
}

// Authorizer authenticates requests and puts the principal in the context.
type Authorizer interface {
	Require(h http.HandlerFunc) http.HandlerFunc
}

// Handler serves the AI routes.
type Handler struct {
	Store     Store
	Publisher Publisher
	Auth      Authorizer
	Topic     string // intelligence.requests
	Log       *slog.Logger
	Now       func() time.Time
}

// Routes lists the AI operations (all require a principal).
func (h *Handler) Routes() []httpx.MethodRoute {
	r := h.Auth.Require
	return []httpx.MethodRoute{
		{Method: http.MethodPost, Path: "/v1/extractions/{job_id}/ai", Handler: r(h.request)},
		{Method: http.MethodGet, Path: "/v1/extractions/{job_id}/ai", Handler: r(h.jobStatus)},
		{Method: http.MethodGet, Path: "/v1/extractions/{job_id}/sources/{source_id}/ai", Handler: r(h.sourceStatus)},
		{Method: http.MethodGet, Path: "/v1/ai/usage", Handler: r(h.usage)},
	}
}

func (h *Handler) now() time.Time {
	if h.Now != nil {
		return h.Now().UTC()
	}
	return time.Now().UTC()
}

func validIDs(r *http.Request, names ...string) bool {
	for _, n := range names {
		if _, err := uuid.Parse(r.PathValue(n)); err != nil {
			return false
		}
	}
	return true
}

// ---- POST /v1/extractions/{job_id}/ai ----

func (h *Handler) request(w http.ResponseWriter, r *http.Request) {
	if !validIDs(r, "job_id") {
		httpx.WriteError(w, r, httpx.NotFound("extraction job not found"))
		return
	}
	req, err := decodeBody(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	opts, errs := Parse(req, "")
	if len(errs) > 0 {
		httpx.WriteError(w, r, httpx.InvalidBody(errs...))
		return
	}
	p := auth.FromContext(r.Context())
	merged, sources, err := h.Store.MergeOptions(r.Context(), p.ID, r.PathValue("job_id"), *opts)
	if errors.Is(err, ErrNotFound) {
		httpx.WriteError(w, r, httpx.NotFound("extraction job not found"))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, httpx.Unavailable("could not store the AI options", err))
		return
	}
	if len(sources) > 0 {
		if h.Publisher == nil {
			httpx.WriteError(w, r, httpx.Unavailable("AI requests cannot be queued: Kafka is disabled", nil))
			return
		}
		batch := uuid.NewString()
		rid := httpx.RequestID(r.Context())
		msgs := make([]Message, 0, len(sources))
		for _, s := range sources {
			m := contract.NewRequest(r.PathValue("job_id"), s.ID, batch, rid, h.now())
			b, _ := json.Marshal(m)
			msgs = append(msgs, Message{Topic: h.Topic, Key: s.ID, Value: b,
				Headers: map[string]string{"schema_version": "1", "message_type": contract.TypeRequest, "request_id": rid}})
		}
		if err := h.Publisher.Publish(r.Context(), msgs); err != nil {
			// The options are stored; repeating the request is safe (runs are idempotent).
			httpx.WriteError(w, r, httpx.Unavailable("AI requests could not be queued; try again", err))
			return
		}
	}
	httpx.WriteJSON(w, http.StatusAccepted, map[string]any{
		"job_id": r.PathValue("job_id"), "ai": merged, "requested_sources": len(sources),
		"message": "AI features run for every source that has a result, now and when more sources finish.",
	})
}

func decodeBody(r *http.Request) (*Request, error) {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/json" {
		return nil, httpx.NewError(http.StatusUnsupportedMediaType, httpx.CodeUnsupportedMediaType,
			"Content-Type must be application/json")
	}
	body, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, MaxBodyBytes))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return nil, httpx.NewError(http.StatusRequestEntityTooLarge, httpx.CodePayloadTooLarge,
				"request body exceeds "+strconv.Itoa(MaxBodyBytes)+" bytes")
		}
		return nil, httpx.InvalidBody(httpx.FieldError{Field: "body", Reason: "could not read request body"})
	}
	var req Request
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return nil, httpx.InvalidBody(httpx.FieldError{Field: "body", Reason: "must be a JSON object with \"features\""})
	}
	if dec.More() {
		return nil, httpx.InvalidBody(httpx.FieldError{Field: "body", Reason: "must contain a single JSON object"})
	}
	return &req, nil
}

// ---- views ----

type runError struct {
	Code    string  `json:"code"`
	Class   *string `json:"class"`
	Message *string `json:"message"`
}

type usageView struct {
	ModelCalls   int   `json:"model_calls"`
	InputTokens  int64 `json:"input_tokens"`
	OutputTokens int64 `json:"output_tokens"`
}

type runView struct {
	RunID         string          `json:"run_id"`
	Status        string          `json:"status"`
	Attempts      int             `json:"attempts"`
	MaxAttempts   int             `json:"max_attempts"`
	Provider      string          `json:"provider"`
	Model         string          `json:"model"`
	PromptVersion string          `json:"prompt_version"`
	Output        json.RawMessage `json:"output"`
	Error         *runError       `json:"error"`
	Usage         usageView       `json:"usage"`
	DurationMS    *int64          `json:"duration_ms"`
	NextAttemptAt *time.Time      `json:"next_attempt_at"`
	CreatedAt     time.Time       `json:"created_at"`
	CompletedAt   *time.Time      `json:"completed_at"`
}

type sourceView struct {
	SourceID string             `json:"source_id"`
	Position int                `json:"position"`
	URL      string             `json:"url"`
	Status   string             `json:"status"`
	Features map[string]runView `json:"features"`
}

func viewRun(x Run) runView {
	v := runView{RunID: x.RunID, Status: x.Status, Attempts: x.Attempts, MaxAttempts: x.MaxAttempts,
		Provider: x.Provider, Model: x.Model, PromptVersion: x.PromptVersion, Output: x.Output,
		Usage:      usageView{ModelCalls: x.ModelCalls, InputTokens: x.InputTokens, OutputTokens: x.OutputTokens},
		DurationMS: x.DurationMS, CreatedAt: x.CreatedAt.UTC(), CompletedAt: x.CompletedAt}
	if x.Status == contract.RunQueued {
		t := x.NextAttemptAt.UTC()
		v.NextAttemptAt = &t
	}
	if x.ErrorCode != nil && x.Status != contract.RunSucceeded {
		v.Error = &runError{Code: *x.ErrorCode, Class: x.ErrorClass, Message: x.ErrorMessage}
	}
	if len(v.Output) == 0 {
		v.Output = json.RawMessage("null")
	}
	return v
}

func buildSources(ai *JobAI) ([]sourceView, map[string]int) {
	totals := map[string]int{contract.RunQueued: 0, contract.RunRunning: 0, contract.RunSucceeded: 0,
		contract.RunFailed: 0, contract.RunSkipped: 0}
	byID := map[string]*sourceView{}
	out := make([]sourceView, len(ai.Sources))
	for i, s := range ai.Sources {
		out[i] = sourceView{SourceID: s.ID, Position: s.Position, URL: s.URL, Status: s.Status, Features: map[string]runView{}}
		byID[s.ID] = &out[i]
	}
	for _, x := range ai.Runs {
		if sv, ok := byID[x.SourceID]; ok {
			sv.Features[x.Feature] = viewRun(x)
			totals[x.Status]++
		}
	}
	return out, totals
}

// ---- GET /v1/extractions/{job_id}/ai and …/sources/{source_id}/ai ----

func (h *Handler) jobStatus(w http.ResponseWriter, r *http.Request) {
	if !validIDs(r, "job_id") {
		httpx.WriteError(w, r, httpx.NotFound("extraction job not found"))
		return
	}
	p := auth.FromContext(r.Context())
	ai, err := h.Store.JobAI(r.Context(), p.ID, r.PathValue("job_id"), "")
	if errors.Is(err, ErrNotFound) {
		httpx.WriteError(w, r, httpx.NotFound("extraction job not found"))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, httpx.Unavailable("could not load AI status", err))
		return
	}
	sources, totals := buildSources(ai)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"job_id": r.PathValue("job_id"), "ai": ai.Options, "totals": totals, "sources": sources,
	})
}

func (h *Handler) sourceStatus(w http.ResponseWriter, r *http.Request) {
	if !validIDs(r, "job_id", "source_id") {
		httpx.WriteError(w, r, httpx.NotFound("source not found"))
		return
	}
	p := auth.FromContext(r.Context())
	ai, err := h.Store.JobAI(r.Context(), p.ID, r.PathValue("job_id"), r.PathValue("source_id"))
	if errors.Is(err, ErrNotFound) {
		httpx.WriteError(w, r, httpx.NotFound("source not found"))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, httpx.Unavailable("could not load AI status", err))
		return
	}
	sources, _ := buildSources(ai)
	s := sources[0]
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"job_id": r.PathValue("job_id"), "source_id": s.SourceID, "url": s.URL, "status": s.Status,
		"ai": ai.Options, "features": s.Features,
	})
}

// ---- GET /v1/ai/usage?days=7[&scope=all] ----

func (h *Handler) usage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	days := 7
	var errs []httpx.FieldError
	if v := q.Get("days"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 90 {
			errs = append(errs, httpx.FieldError{Field: "days", Reason: "must be an integer from 1 to 90"})
		}
		days = n
	}
	scope := q.Get("scope")
	if scope != "" && scope != "mine" && scope != "all" {
		errs = append(errs, httpx.FieldError{Field: "scope", Reason: "must be mine or all"})
	}
	if len(errs) > 0 {
		httpx.WriteError(w, r, httpx.InvalidParams(errs...))
		return
	}
	p := auth.FromContext(r.Context())
	owner := p.ID
	if scope == "all" {
		if p.Role != "admin" {
			httpx.WriteError(w, r, httpx.NewError(http.StatusForbidden, httpx.CodeForbidden,
				"only administrators can see everyone's usage"))
			return
		}
		owner = ""
	} else {
		scope = "mine"
	}
	since := h.now().Truncate(24*time.Hour).AddDate(0, 0, -(days - 1))
	rows, err := h.Store.Usage(r.Context(), owner, since)
	if err != nil {
		httpx.WriteError(w, r, httpx.Unavailable("could not load AI usage", err))
		return
	}
	type dayView struct {
		Day          string `json:"day"`
		Provider     string `json:"provider"`
		Model        string `json:"model"`
		Runs         int64  `json:"runs"`
		Succeeded    int64  `json:"succeeded"`
		Failed       int64  `json:"failed"`
		ModelCalls   int64  `json:"model_calls"`
		InputTokens  int64  `json:"input_tokens"`
		OutputTokens int64  `json:"output_tokens"`
	}
	data := make([]dayView, len(rows))
	var tot dayView
	for i, u := range rows {
		data[i] = dayView{Day: u.Day.Format("2006-01-02"), Provider: u.Provider, Model: u.Model, Runs: u.Runs,
			Succeeded: u.Succeeded, Failed: u.Failed, ModelCalls: u.ModelCalls, InputTokens: u.InputTokens,
			OutputTokens: u.OutputTokens}
		tot.Runs += u.Runs
		tot.Succeeded += u.Succeeded
		tot.Failed += u.Failed
		tot.ModelCalls += u.ModelCalls
		tot.InputTokens += u.InputTokens
		tot.OutputTokens += u.OutputTokens
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"scope": scope, "since": since.Format("2006-01-02"), "data": data,
		"totals": map[string]int64{"runs": tot.Runs, "succeeded": tot.Succeeded, "failed": tot.Failed,
			"model_calls": tot.ModelCalls, "input_tokens": tot.InputTokens, "output_tokens": tot.OutputTokens},
	})
}
