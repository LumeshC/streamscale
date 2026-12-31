package handler

import (
	"github.com/LumeshC/streamscale/pkg/obs"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/LumeshC/streamscale/analytics-api/internal/httpx"
)

// Route is one public endpoint (also used to keep OpenAPI in sync in tests).
type Route struct {
	Path    string
	Handler http.HandlerFunc
}

// publicPaths need no sign-in: probes call /health, and the API description holds no data.
var publicPaths = map[string]bool{"/health": true, "/openapi.yaml": true}

// demoPrefix is where the demo analytics are since P2-2. Before, they were at the root of the API.
const demoPrefix = "/v1/demo"

// Routes lists every read-only (GET) endpoint: the demo analytics only where they are switched on (P1-3). Extraction routes are
// method-qualified and listed by ExtractionRoutes.
func (a *API) Routes() []Route {
	routes := []Route{{"/health", a.Health}, {"/openapi.yaml", a.OpenAPI}}
	if a.hideDemo {
		return routes
	}
	return append(routes, []Route{
		{demoPrefix + "/metrics/overview", a.Overview},
		{demoPrefix + "/metrics/events", a.Events},
		{demoPrefix + "/metrics/revenue", a.Revenue},
		{demoPrefix + "/metrics/payments", a.Payments},
		{demoPrefix + "/metrics/regions", a.Regions},
		{demoPrefix + "/metrics/event-types", a.EventTypes},
		{demoPrefix + "/metrics/consumer-lag", a.ConsumerLag},
		{demoPrefix + "/metrics/latency", a.Latency},
		{demoPrefix + "/anomalies", a.Anomalies},
		{demoPrefix + "/errors", a.Errors},
	}...)
}

// MethodRoutes lists the mounted method-qualified /v1 operations.
func (a *API) MethodRoutes() []httpx.MethodRoute { return a.methodRoutes }

// Router builds the full handler: routes + JSON 404/405 + middleware.
func (a *API) Router(log *slog.Logger, timeout time.Duration) http.Handler {
	mux := http.NewServeMux()
	for _, rt := range a.Routes() {
		h := rt.Handler
		if a.protect != nil && !publicPaths[rt.Path] {
			h = a.protect(h)
		}
		mux.Handle(rt.Path, getOnly(h))
		if old, ok := strings.CutPrefix(rt.Path, demoPrefix); ok {
			mux.Handle(old, getOnly(movedTo(rt.Path)))
		}
	}
	// Method-qualified /v1 routes (each wraps its own sign-in check).
	methods := map[string][]string{}
	for _, rt := range a.methodRoutes {
		mux.Handle(rt.Method+" "+rt.Path, rt.Handler)
		if rt.Method == http.MethodGet {
			mux.Handle(http.MethodHead+" "+rt.Path, rt.Handler)
		}
		methods[rt.Path] = append(methods[rt.Path], rt.Method)
	}
	if len(a.methodRoutes) > 0 {
		mux.HandleFunc("/v1/", func(w http.ResponseWriter, r *http.Request) {
			for path, ms := range methods {
				if templateMatch(path, r.URL.Path) {
					w.Header().Set("Allow", strings.Join(ms, ", "))
					httpx.WriteError(w, r, httpx.NewError(http.StatusMethodNotAllowed, httpx.CodeMethodNotAllowed,
						r.Method+" is not allowed on this resource"))
					return
				}
			}
			httpx.WriteError(w, r, httpx.NotFound("no route for "+r.URL.Path))
		})
	}
	// Exact-match fallback so unknown paths get the JSON error envelope
	// instead of net/http's plain-text 404.
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteError(w, r, httpx.NotFound("no route for "+r.URL.Path))
	})
	var inner http.Handler = mux
	if a.httpMetrics != nil {
		// Directly around the mux, so the matched pattern (route template) is visible.
		inner = a.httpMetrics.Wrap(mux)
	}
	// Outermost: the server span exists for the whole chain, so the access log has its trace ID.
	return obs.TraceHTTP(httpx.ChainSkipTimeout(inner, log, timeout, a.skipTimeout))
}

// movedTo sends callers of an old address to the new one, which checks who they are.
func movedTo(path string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		to := path
		if r.URL.RawQuery != "" {
			to += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, to, http.StatusPermanentRedirect)
	}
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

func getOnly(h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			httpx.WriteError(w, r, &httpx.APIError{
				Status: http.StatusMethodNotAllowed, Code: httpx.CodeMethodNotAllowed,
				Message: r.Method + " is not allowed; this API is read-only",
			})
			return
		}
		h(w, r)
	})
}
