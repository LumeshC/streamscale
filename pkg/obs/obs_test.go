package obs

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/redis/go-redis/v9"
)

func TestRegistryAndHandler(t *testing.T) {
	reg := NewRegistry("test-svc")
	rec := httptest.NewRecorder()
	Handler(reg).ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	body := rec.Body.String()
	want := []string{`streamscale_build_info{service="test-svc"} 1`, "go_goroutines"}
	if runtime.GOOS == "linux" { // the process collector reports on Linux (where services run)
		want = append(want, "process_resident_memory_bytes", "process_cpu_seconds_total")
	}
	for _, want := range want {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
}

func TestHTTPMetricsUseRouteTemplates(t *testing.T) {
	reg := prometheus.NewRegistry()
	m := NewHTTPMetrics(reg)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/jobs/{id}", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(404) })
	mux.HandleFunc("POST /v1/jobs", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	// The route label comes from the pattern matched by the inner mux.
	h := m.Wrap(mux)
	for _, rq := range []struct{ m, p string }{{"GET", "/v1/jobs/2b1d0f3e-1111-4111-8111-111111111111"},
		{"GET", "/v1/jobs/other"}, {"POST", "/v1/jobs"}, {"GET", "/nope"}, {"BREW", "/v1/jobs"}} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(rq.m, rq.p, nil))
	}
	if got := testutil.ToFloat64(m.requests.WithLabelValues("/v1/jobs/{id}", "GET", "404")); got != 2 {
		t.Fatalf("templated route counted %v times", got)
	}
	if got := testutil.ToFloat64(m.requests.WithLabelValues("/v1/jobs", "POST", "200")); got != 1 {
		t.Fatalf("POST %v", got)
	}
	if v := LabelViolations(reg, 50); len(v) != 0 {
		t.Fatalf("violations: %v", v)
	}
}

func TestOperation(t *testing.T) {
	for sql, want := range map[string]string{
		"SELECT 1":                         "select",
		"\n  -- comment\ninsert into x":    "insert",
		"/* c */ UPDATE t SET a=1":         "update",
		"WITH c AS (SELECT 1) DELETE FROM": "with",
		"select(1)":                        "select",
		"VACUUM":                           "other",
		"":                                 "other",
	} {
		if got := Operation(sql); got != want {
			t.Errorf("%q: %q want %q", sql, got, want)
		}
	}
}

func TestLabelViolations(t *testing.T) {
	reg := prometheus.NewRegistry()
	c := prometheus.NewCounterVec(prometheus.CounterOpts{Name: "streamscale_bad_total", Help: "x"},
		[]string{"job_id", "status", "route"})
	reg.MustRegister(c)
	c.WithLabelValues("2b1d0f3e-1111-4111-8111-111111111111", "https://a.example/x", "/v1/x/{id}").Inc()
	v := strings.Join(LabelViolations(reg, 10), "\n")
	for _, want := range []string{`label "job_id" is not allowed`, "looks like an identifier", "looks like a URL"} {
		if !strings.Contains(v, want) {
			t.Errorf("missing violation %q in:\n%s", want, v)
		}
	}
	if strings.Contains(v, `route="/v1/x/{id}"`) {
		t.Error("route templates are allowed")
	}
	if Bounded("x", map[string]bool{"a": true}) != "other" || Bounded("a", map[string]bool{"a": true}) != "a" {
		t.Error("Bounded")
	}
}

func TestRedisHook(t *testing.T) {
	reg := prometheus.NewRegistry()
	m := NewRedisMetrics(reg)
	// Nothing listens on port 1: commands fail fast with a dial error.
	c := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", DialTimeout: 50 * time.Millisecond, MaxRetries: -1})
	defer c.Close()
	c.AddHook(m.Hook())
	_ = c.Get(context.Background(), "k").Err()
	_ = c.Do(context.Background(), "WEIRDCMD").Err()
	if testutil.ToFloat64(m.errs.WithLabelValues("get")) != 1 || testutil.ToFloat64(m.errs.WithLabelValues("other")) != 1 {
		t.Fatal("errors by command")
	}
	if testutil.ToFloat64(m.errs.WithLabelValues("dial")) < 1 {
		t.Fatal("dial errors")
	}
	if v := LabelViolations(reg, 50); len(v) != 0 {
		t.Fatal(v)
	}
}
