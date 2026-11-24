package intelligence

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/LumeshC/streamscale/analytics-api/internal/auth"
	"github.com/LumeshC/streamscale/pkg/intelligence/contract"
)

const (
	jobID = "11111111-1111-4111-8111-111111111111"
	srcA  = "22222222-2222-4222-8222-222222222222"
	srcB  = "33333333-3333-4333-8333-333333333333"
)

type fakeStore struct {
	owner    string // the only owner whose job exists
	opts     *contract.Options
	sources  []SourceRef
	runs     []Run
	usage    []UsageRow
	usageFor *string
	err      error
}

func (f *fakeStore) MergeOptions(_ context.Context, owner, job string, add contract.Options) (*contract.Options, []SourceRef, error) {
	if f.err != nil {
		return nil, nil, f.err
	}
	if owner != f.owner || job != jobID {
		return nil, nil, ErrNotFound
	}
	m := add
	if f.opts != nil {
		m = f.opts.Merge(add)
	}
	f.opts = &m
	return &m, f.sources, nil
}

func (f *fakeStore) JobAI(_ context.Context, owner, job, source string) (*JobAI, error) {
	if owner != f.owner || job != jobID {
		return nil, ErrNotFound
	}
	out := &JobAI{Options: f.opts}
	for _, s := range f.sources {
		if source == "" || s.ID == source {
			out.Sources = append(out.Sources, s)
		}
	}
	if source != "" && len(out.Sources) == 0 {
		return nil, ErrNotFound
	}
	for _, r := range f.runs {
		if source == "" || r.SourceID == source {
			out.Runs = append(out.Runs, r)
		}
	}
	return out, nil
}

func (f *fakeStore) Usage(_ context.Context, owner string, _ time.Time) ([]UsageRow, error) {
	f.usageFor = &owner
	return f.usage, nil
}

type fakePub struct {
	msgs []Message
	err  error
}

func (p *fakePub) Publish(_ context.Context, msgs []Message) error {
	if p.err != nil {
		return p.err
	}
	p.msgs = append(p.msgs, msgs...)
	return nil
}

type passAuth struct{}

func (passAuth) Require(h http.HandlerFunc) http.HandlerFunc { return h }

func serve(t *testing.T, h *Handler, p *auth.Principal, method, target, body string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	mux := http.NewServeMux()
	for _, r := range h.Routes() {
		mux.HandleFunc(r.Method+" "+r.Path, r.Handler)
	}
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req = req.WithContext(auth.WithPrincipal(req.Context(), p))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out
}

var alice = &auth.Principal{ID: "user:alice", UserID: "alice", Role: "user"}

func newHandler(s *fakeStore, p Publisher) *Handler {
	return &Handler{Store: s, Publisher: p, Auth: passAuth{}, Topic: contract.TopicRequests,
		Now: func() time.Time { return time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC) }}
}

func TestParse(t *testing.T) {
	if o, errs := Parse(nil, "ai."); o != nil || errs != nil {
		t.Fatal("nil request must mean no AI")
	}
	o, errs := Parse(&Request{Features: []string{"summary", "keywords"}}, "ai.")
	if len(errs) != 0 || o.Version != 1 || len(o.Features) != 2 {
		t.Fatalf("valid: %v %v", o, errs)
	}
	cases := map[string]Request{
		"ai.features":    {},
		"ai.features[1]": {Features: []string{"summary", "summary"}},
		"ai.features[0]": {Features: []string{"translation"}},
	}
	for field, req := range cases {
		_, errs := Parse(&req, "ai.")
		if len(errs) != 1 || errs[0].Field != field {
			t.Errorf("%s: %v", field, errs)
		}
	}
	// structured needs a schema; a schema needs structured
	if _, errs := Parse(&Request{Features: []string{"structured"}}, ""); len(errs) != 1 || errs[0].Field != "schema" {
		t.Errorf("structured without schema: %v", errs)
	}
	if _, errs := Parse(&Request{Features: []string{"summary"}, Schema: json.RawMessage(`{"type":"object","properties":{"a":{"type":"string"}}}`)}, ""); len(errs) != 1 {
		t.Errorf("schema without structured: %v", errs)
	}
	o, errs = Parse(&Request{Features: []string{"structured", "embeddings"},
		Schema: json.RawMessage(`{ "properties": {"author": {"type": "string"}}, "type": "object" }`)}, "ai.")
	if len(errs) != 0 || string(o.Schema) != `{"properties":{"author":{"type":"string"}},"type":"object"}` ||
		!strings.HasPrefix(o.SchemaHash, "sha256:") {
		t.Errorf("valid structured: %+v %v", o, errs)
	}
	if _, errs := Parse(&Request{Features: []string{"structured"}, Schema: json.RawMessage(`{"type":"object","properties":{"a":{"$ref":"#/x"}}}`)}, "ai."); len(errs) == 0 || errs[0].Field != "ai.schema" {
		t.Errorf("bad schema: %v", errs)
	}
}

func TestRequestStoresOptionsAndPublishesPerFinishedSource(t *testing.T) {
	s := &fakeStore{owner: alice.ID, opts: &contract.Options{Version: 1, Features: []string{"summary"}},
		sources: []SourceRef{{ID: srcA}, {ID: srcB, Position: 1}}}
	pub := &fakePub{}
	rec, out := serve(t, newHandler(s, pub), alice, "POST", "/v1/extractions/"+jobID+"/ai", `{"features":["topics","summary"]}`)
	if rec.Code != 202 {
		t.Fatalf("status %d %s", rec.Code, rec.Body)
	}
	if got := out["ai"].(map[string]any)["features"]; len(got.([]any)) != 2 {
		t.Errorf("merged features %v", got)
	}
	if out["requested_sources"].(float64) != 2 || len(pub.msgs) != 2 {
		t.Fatalf("published %d", len(pub.msgs))
	}
	for i, m := range pub.msgs {
		if m.Topic != contract.TopicRequests || m.Headers["message_type"] != contract.TypeRequest {
			t.Errorf("message %d: %+v", i, m)
		}
		if err := contract.Validate(contract.SchemaRequest, m.Value); err != nil {
			t.Errorf("message %d invalid: %v", i, err)
		}
	}
	// a repeated call is a new batch (new message IDs); the worker deduplicates runs
	serve(t, newHandler(s, pub), alice, "POST", "/v1/extractions/"+jobID+"/ai", `{"features":["topics"]}`)
	var a, b struct {
		MessageID string `json:"message_id"`
	}
	_ = json.Unmarshal(pub.msgs[0].Value, &a)
	_ = json.Unmarshal(pub.msgs[2].Value, &b)
	if a.MessageID == b.MessageID {
		t.Error("repeated request reused a message ID")
	}
}

func TestRequestErrors(t *testing.T) {
	s := &fakeStore{owner: alice.ID, sources: []SourceRef{{ID: srcA}}}
	bob := &auth.Principal{ID: "user:bob", UserID: "bob"}
	for name, c := range map[string]struct {
		h      *Handler
		p      *auth.Principal
		target string
		body   string
		status int
		code   string
	}{
		"other owner":    {newHandler(s, &fakePub{}), bob, "/v1/extractions/" + jobID + "/ai", `{"features":["summary"]}`, 404, "not_found"},
		"bad job id":     {newHandler(s, &fakePub{}), alice, "/v1/extractions/nope/ai", `{"features":["summary"]}`, 404, "not_found"},
		"unknown field":  {newHandler(s, &fakePub{}), alice, "/v1/extractions/" + jobID + "/ai", `{"features":["summary"],"x":1}`, 400, "invalid_parameter"},
		"bad feature":    {newHandler(s, &fakePub{}), alice, "/v1/extractions/" + jobID + "/ai", `{"features":["poetry"]}`, 400, "invalid_parameter"},
		"kafka disabled": {newHandler(s, nil), alice, "/v1/extractions/" + jobID + "/ai", `{"features":["summary"]}`, 503, "unavailable"},
		"kafka down":     {newHandler(s, &fakePub{err: errors.New("down")}), alice, "/v1/extractions/" + jobID + "/ai", `{"features":["summary"]}`, 503, "unavailable"},
	} {
		rec, out := serve(t, c.h, c.p, "POST", c.target, c.body)
		code := ""
		if e, ok := out["error"].(map[string]any); ok {
			code, _ = e["code"].(string)
		}
		if rec.Code != c.status || code != c.code {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	// no finished sources yet: stored, nothing to publish, Kafka not needed
	rec, out := serve(t, newHandler(&fakeStore{owner: alice.ID}, nil), alice, "POST", "/v1/extractions/"+jobID+"/ai", `{"features":["summary"]}`)
	if rec.Code != 202 || out["requested_sources"].(float64) != 0 {
		t.Errorf("no sources: %d %s", rec.Code, rec.Body)
	}
}

func TestStatusViews(t *testing.T) {
	out := json.RawMessage(`{"summary":"x"}`)
	code, class, msg := "provider_unavailable", "transient", "cannot reach the model server"
	next := time.Date(2026, 11, 23, 12, 5, 0, 0, time.UTC)
	s := &fakeStore{owner: alice.ID, opts: &contract.Options{Version: 1, Features: []string{"summary", "keywords"}},
		sources: []SourceRef{{ID: srcA, URL: "https://a.example/", Status: "succeeded"}, {ID: srcB, Position: 1, Status: "running"}},
		runs: []Run{
			{RunID: "r1", SourceID: srcA, Feature: "summary", Status: "succeeded", Attempts: 1, MaxAttempts: 3, Output: out, ModelCalls: 1, InputTokens: 900},
			{RunID: "r2", SourceID: srcA, Feature: "keywords", Status: "queued", Attempts: 1, MaxAttempts: 3, NextAttemptAt: next,
				ErrorCode: &code, ErrorClass: &class, ErrorMessage: &msg},
		}}
	h := newHandler(s, nil)
	rec, body := serve(t, h, alice, "GET", "/v1/extractions/"+jobID+"/ai", "")
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	totals := body["totals"].(map[string]any)
	if totals["succeeded"].(float64) != 1 || totals["queued"].(float64) != 1 || totals["failed"].(float64) != 0 {
		t.Errorf("totals %v", totals)
	}
	srcs := body["sources"].([]any)
	feats := srcs[0].(map[string]any)["features"].(map[string]any)
	sum := feats["summary"].(map[string]any)
	if sum["output"].(map[string]any)["summary"] != "x" || sum["error"] != nil || sum["usage"].(map[string]any)["input_tokens"].(float64) != 900 {
		t.Errorf("summary run %v", sum)
	}
	kw := feats["keywords"].(map[string]any)
	if kw["error"].(map[string]any)["code"] != code || kw["next_attempt_at"] == nil || kw["output"] != nil {
		t.Errorf("queued run with last error %v", kw)
	}
	if len(srcs[1].(map[string]any)["features"].(map[string]any)) != 0 {
		t.Error("a running source has no runs yet")
	}

	rec, one := serve(t, h, alice, "GET", "/v1/extractions/"+jobID+"/sources/"+srcA+"/ai", "")
	if rec.Code != 200 || one["url"] != "https://a.example/" || len(one["features"].(map[string]any)) != 2 {
		t.Errorf("source view %d %v", rec.Code, one)
	}
	rec, _ = serve(t, h, alice, "GET", "/v1/extractions/"+jobID+"/sources/44444444-4444-4444-8444-444444444444/ai", "")
	if rec.Code != 404 {
		t.Errorf("unknown source: %d", rec.Code)
	}
	rec, _ = serve(t, h, &auth.Principal{ID: "user:bob"}, "GET", "/v1/extractions/"+jobID+"/ai", "")
	if rec.Code != 404 {
		t.Errorf("other owner: %d", rec.Code)
	}
}

func TestUsageScope(t *testing.T) {
	s := &fakeStore{owner: alice.ID, usage: []UsageRow{
		{Day: time.Date(2026, 11, 23, 0, 0, 0, 0, time.UTC), Provider: "ollama", Model: "llama3.2:3b", Runs: 3, Succeeded: 2, Failed: 1, ModelCalls: 4, InputTokens: 1000, OutputTokens: 200},
	}}
	h := newHandler(s, nil)
	rec, out := serve(t, h, alice, "GET", "/v1/ai/usage?days=3", "")
	if rec.Code != 200 || *s.usageFor != alice.ID || out["since"] != "2026-11-21" {
		t.Fatalf("mine: %d %v", rec.Code, out)
	}
	if out["totals"].(map[string]any)["input_tokens"].(float64) != 1000 {
		t.Errorf("totals %v", out["totals"])
	}
	if rec, _ := serve(t, h, alice, "GET", "/v1/ai/usage?scope=all", ""); rec.Code != 403 {
		t.Errorf("non-admin all: %d", rec.Code)
	}
	admin := &auth.Principal{ID: "user:root", UserID: "root", Role: "admin"}
	if rec, out := serve(t, h, admin, "GET", "/v1/ai/usage?scope=all", ""); rec.Code != 200 || *s.usageFor != "" || out["scope"] != "all" {
		t.Errorf("admin all: %d", rec.Code)
	}
	for _, q := range []string{"days=0", "days=91", "days=x", "scope=team"} {
		if rec, _ := serve(t, h, alice, "GET", "/v1/ai/usage?"+q, ""); rec.Code != 400 {
			t.Errorf("%s: %d", q, rec.Code)
		}
	}
}
