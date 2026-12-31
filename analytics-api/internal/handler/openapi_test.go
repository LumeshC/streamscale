package handler

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/LumeshC/streamscale/analytics-api/api"
	"github.com/LumeshC/streamscale/analytics-api/internal/auth"
	"github.com/LumeshC/streamscale/analytics-api/internal/extraction"
	"github.com/LumeshC/streamscale/analytics-api/internal/intelligence"
	"github.com/LumeshC/streamscale/analytics-api/internal/sites"
)

type specDoc struct {
	OpenAPI string `yaml:"openapi"`
	Paths   map[string]map[string]struct {
		OperationID string `yaml:"operationId"`
		Parameters  []struct {
			Ref  string `yaml:"$ref"`
			Name string `yaml:"name"`
		} `yaml:"parameters"`
		Responses map[string]any `yaml:"responses"`
	} `yaml:"paths"`
	Components struct {
		Parameters map[string]struct {
			Name string `yaml:"name"`
		} `yaml:"parameters"`
	} `yaml:"components"`
}

// sample values that pass validation, by parameter name.
var sampleParam = map[string]string{
	"from":        "2026-11-20T11:00:00Z",
	"to":          "2026-11-20T12:00:00Z",
	"interval":    "1m",
	"limit":       "10",
	"live_window": "30",
	"event_type":  "LOGIN",
	"kind":        "all",
	"severity":    "warning",
	"min_z":       "4",
	"class":       "permanent",
}

// signedOut are the /v1 operations made for people who are not signed in: no 401.
var signedOut = map[string]bool{"/v1/auth/login": true, "/v1/auth/options": true, "/v1/auth/signup": true,
	"/v1/auth/verify": true, "/v1/auth/verify/resend": true, "/v1/auth/password/forgot": true,
	"/v1/auth/password/reset": true}

// TestOpenAPIMatchesRouter keeps the spec honest: same paths as the router,
// every documented parameter is accepted, undocumented ones are rejected.
func TestOpenAPIMatchesRouter(t *testing.T) {
	var doc specDoc
	if err := yaml.Unmarshal(api.OpenAPI, &doc); err != nil {
		t.Fatalf("openapi.yaml is not valid YAML: %v", err)
	}
	if !strings.HasPrefix(doc.OpenAPI, "3.") {
		t.Fatalf("openapi version %q", doc.OpenAPI)
	}

	authSvc := &auth.Service{}
	mroutes := append((&extraction.Handler{Auth: authSvc}).Routes(), (&auth.Handler{Svc: authSvc}).Routes()...)
	mroutes = append(mroutes, (&intelligence.Handler{Auth: authSvc}).Routes()...)
	mroutes = append(mroutes, (&sites.Handler{Auth: authSvc}).Routes()...)
	a := New(Options{Repo: &fakeRepo{}, Live: fakeLive{}, Now: func() time.Time { return now }, OpenAPI: api.OpenAPI,
		MethodRoutes: mroutes})
	var routes, specPaths []string
	for _, r := range a.Routes() {
		routes = append(routes, r.Path)
	}

	// Extraction routes are method-qualified: compare (METHOD path) pairs and
	// require an operationId and a documented success response.
	var extRoutes, extSpec []string
	for _, r := range a.MethodRoutes() {
		extRoutes = append(extRoutes, r.Method+" "+r.Path)
	}
	for p, ops := range doc.Paths {
		if !strings.HasPrefix(p, "/v1/") || strings.HasPrefix(p, demoPrefix+"/") { // the demo routes are in Routes, compared below
			continue
		}
		for m, op := range ops {
			if m == "parameters" {
				continue
			}
			extSpec = append(extSpec, strings.ToUpper(m)+" "+p)
			if op.OperationID == "" {
				t.Errorf("%s %s: missing operationId", m, p)
			}
			success := false
			for _, code := range []string{"200", "201", "202", "204"} {
				if _, ok := op.Responses[code]; ok {
					success = true
				}
			}
			if !success {
				t.Errorf("%s %s: missing success response", m, p)
			}
			if _, ok := op.Responses["401"]; !ok && !signedOut[p] {
				t.Errorf("%s %s: missing 401 response", m, p)
			}
		}
	}
	sort.Strings(extRoutes)
	sort.Strings(extSpec)
	if strings.Join(extRoutes, ",") != strings.Join(extSpec, ",") {
		t.Fatalf("extraction router %v\nspec              %v", extRoutes, extSpec)
	}

	for p, ops := range doc.Paths {
		if strings.HasPrefix(p, "/v1/") && !strings.HasPrefix(p, demoPrefix+"/") {
			continue
		}
		if _, documented := ops["get"].Responses["401"]; documented == publicPaths[p] {
			t.Errorf("%s: public=%v but 401 documented=%v", p, publicPaths[p], documented)
		}
		specPaths = append(specPaths, p)
		if len(ops) != 1 || ops["get"].OperationID == "" {
			t.Errorf("%s: expected exactly one GET operation with operationId", p)
		}
		if _, ok := ops["get"].Responses["200"]; !ok {
			t.Errorf("%s: missing 200 response", p)
		}
	}
	sort.Strings(routes)
	sort.Strings(specPaths)
	if strings.Join(routes, ",") != strings.Join(specPaths, ",") {
		t.Fatalf("router %v\nspec   %v", routes, specPaths)
	}

	h := a.Router(slog.New(slog.NewTextHandler(io.Discard, nil)), 0)
	for p, ops := range doc.Paths {
		if strings.HasPrefix(p, "/v1/") && !strings.HasPrefix(p, demoPrefix+"/") {
			continue
		}
		var names []string
		for _, prm := range ops["get"].Parameters {
			name := prm.Name
			if prm.Ref != "" {
				name = doc.Components.Parameters[strings.TrimPrefix(prm.Ref, "#/components/parameters/")].Name
			}
			if name == "" {
				t.Fatalf("%s: unresolved parameter %+v", p, prm)
			}
			if name == "cursor" {
				continue // needs a real cursor; covered by pagination tests
			}
			names = append(names, name+"="+sampleParam[name])
		}
		target := p
		if len(names) > 0 {
			target += "?" + strings.Join(names, "&")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code == http.StatusBadRequest {
			t.Errorf("%s rejects documented parameters: %s", target, rec.Body.String())
		}
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p+"?undocumented=1", nil))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s accepts an undocumented parameter (status %d)", p, rec.Code)
		}
	}
}

// Analytics needs the same sign-in as everything else; only probes and the API description are
// public. Every route is checked, so a new one cannot be left open by accident.
func TestAnalyticsNeedsSignIn(t *testing.T) {
	sum := sha256.Sum256([]byte("service-key-for-tests-1234"))
	keys, err := auth.ParseEnvKeys("svc:" + hex.EncodeToString(sum[:]))
	if err != nil {
		t.Fatal(err)
	}
	a := New(Options{Repo: &fakeRepo{}, Live: fakeLive{}, Now: func() time.Time { return now }, OpenAPI: api.OpenAPI,
		Protect: (&auth.Service{Env: keys}).RequireOperator})
	h := a.Router(slog.New(slog.DiscardHandler), 0)
	get := func(path, key string) int {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		if key != "" {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec.Code
	}
	public := 0
	for _, rt := range a.Routes() {
		anon := get(rt.Path, "")
		if rt.Path == "/health" || rt.Path == "/openapi.yaml" {
			public++
			if anon == http.StatusUnauthorized {
				t.Errorf("%s must stay public", rt.Path)
			}
			continue
		}
		if anon != http.StatusUnauthorized || get(rt.Path, "wrong-key-wrong-key-12345") != http.StatusUnauthorized {
			t.Errorf("%s answers %d without a sign-in", rt.Path, anon)
		}
		if c := get(rt.Path, "service-key-for-tests-1234"); c == http.StatusUnauthorized || c == http.StatusForbidden {
			t.Errorf("%s refuses a valid key", rt.Path)
		}
	}
	if public != 2 {
		t.Fatalf("%d public routes, want 2", public)
	}
}

// P1-3: without DEMO_ANALYTICS the demo routes do not exist, also not for a valid key.
func TestHiddenDemoAnswersNotFound(t *testing.T) {
	all := New(Options{Repo: &fakeRepo{}, Live: fakeLive{}, OpenAPI: api.OpenAPI})
	h := New(Options{Repo: &fakeRepo{}, Live: fakeLive{}, OpenAPI: api.OpenAPI, HideDemo: true}).
		Router(slog.New(slog.DiscardHandler), 0)
	hidden := 0
	for _, rt := range all.Routes() {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, rt.Path, nil))
		if publicPaths[rt.Path] {
			if rec.Code != http.StatusOK {
				t.Errorf("%s answers %d", rt.Path, rec.Code)
			}
			continue
		}
		hidden++
		old := strings.TrimPrefix(rt.Path, demoPrefix)
		if old == rt.Path {
			t.Errorf("%s is not under %s", rt.Path, demoPrefix)
		}
		recOld := httptest.NewRecorder()
		h.ServeHTTP(recOld, httptest.NewRequest(http.MethodGet, old, nil))
		if recOld.Code != http.StatusNotFound {
			t.Errorf("the old address %s answers %d", old, recOld.Code)
		}
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"not_found"`) {
			t.Errorf("%s answers %d %s", rt.Path, rec.Code, rec.Body)
		}
	}
	if hidden != 10 {
		t.Fatalf("%d demo routes, want 10", hidden)
	}
}

// P2-2: where the demo is on, an address from before /v1/demo leads to the new one, with its query and without an answer of its own.
func TestOldDemoAddressesRedirect(t *testing.T) {
	a := New(Options{Repo: &fakeRepo{}, Live: fakeLive{}, OpenAPI: api.OpenAPI})
	h := a.Router(slog.New(slog.DiscardHandler), 0)
	n := 0
	for _, rt := range a.Routes() {
		old, ok := strings.CutPrefix(rt.Path, demoPrefix)
		if !ok {
			continue
		}
		n++
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, old+"?limit=5&cursor=a%2Bb", nil))
		if want := rt.Path + "?limit=5&cursor=a%2Bb"; rec.Code != http.StatusPermanentRedirect || rec.Header().Get("Location") != want {
			t.Errorf("%s: %d to %q, want 308 to %q", old, rec.Code, rec.Header().Get("Location"), want)
		}
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, old, nil))
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("POST %s: %d, want 405", old, rec.Code)
		}
	}
	if n != 10 {
		t.Fatalf("%d demo routes, want 10", n)
	}
}
