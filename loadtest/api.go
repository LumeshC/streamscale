package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// session signs in like the dashboard does: a session cookie, and the CSRF token for changes.
type session struct {
	base string
	c    *http.Client
	csrf string
}

func login(base string) (*session, error) {
	email, pw := env("LOADTEST_EMAIL", ""), env("LOADTEST_PASSWORD", "")
	if email == "" || pw == "" {
		return nil, fmt.Errorf("LOADTEST_EMAIL and LOADTEST_PASSWORD must be set")
	}
	jar, _ := cookiejar.New(nil)
	s := &session{base: strings.TrimRight(base, "/"), c: &http.Client{Jar: jar, Timeout: 30 * time.Second,
		Transport: &http.Transport{MaxIdleConnsPerHost: 256}}}
	body, _ := json.Marshal(map[string]string{"email": email, "password": pw})
	resp, err := s.c.Post(s.base+"/v1/auth/login", "application/json", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("login: HTTP %d", resp.StatusCode)
	}
	u, _ := url.Parse(s.base)
	for _, ck := range jar.Cookies(u) {
		if ck.Name == "ss_csrf" {
			s.csrf = ck.Value
		}
	}
	return s, nil
}

func (s *session) do(method, path string, body any) (int, []byte, error) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, s.base+path, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if method != http.MethodGet {
		req.Header.Set("X-CSRF-Token", s.csrf)
	}
	resp, err := s.c.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, b, err
}

type pathResult struct {
	Path     string  `json:"path"`
	Requests int64   `json:"requests"`
	Errors   int64   `json:"errors"`
	PerSec   float64 `json:"per_s"`
	Latency  Dist    `json:"latency"`
}

type apiResult struct {
	Test        string       `json:"test"`
	Concurrency int          `json:"concurrency"`
	Seconds     float64      `json:"seconds"`
	Requests    int64        `json:"requests"`
	Errors      int64        `json:"errors"`
	ErrorRate   float64      `json:"error_rate"`
	PerSec      float64      `json:"per_s"`
	Latency     Dist         `json:"latency"`
	Paths       []pathResult `json:"paths"`
}

// runAPI sends GET requests to the dashboard's read endpoints from -concurrency clients for
// -duration, each client cycling through the paths. Non-2xx answers count as errors.
func runAPI(args []string) (any, error) {
	fs := flag.NewFlagSet("api", flag.ExitOnError)
	base := fs.String("base", env("API_URL", "http://localhost:8082"), "API base URL")
	paths := fs.String("paths", "/v1/demo/metrics/overview,/v1/demo/metrics/events?interval=1m,/v1/demo/metrics/regions,/v1/demo/metrics/revenue,/v1/demo/metrics/event-types,/v1/extractions", "paths")
	duration := fs.Duration("duration", 60*time.Second, "how long")
	conc := fs.Int("concurrency", 16, "concurrent clients")
	_ = fs.Parse(args)
	s, err := login(*base)
	if err != nil {
		return nil, err
	}
	ps := strings.Split(*paths, ",")
	type acc struct {
		mu   sync.Mutex
		lat  []time.Duration
		errs atomic.Int64
	}
	accs := make([]*acc, len(ps))
	for i := range accs {
		accs[i] = &acc{}
	}
	start := time.Now()
	end := start.Add(*duration)
	var wg sync.WaitGroup
	for c := 0; c < *conc; c++ {
		wg.Add(1)
		go func(c int) {
			defer wg.Done()
			for i := c; time.Now().Before(end); i++ {
				k := i % len(ps)
				t0 := time.Now()
				code, _, err := s.do(http.MethodGet, ps[k], nil)
				d := time.Since(t0)
				a := accs[k]
				if err != nil || code < 200 || code > 299 {
					a.errs.Add(1)
					continue
				}
				a.mu.Lock()
				a.lat = append(a.lat, d)
				a.mu.Unlock()
			}
		}(c)
	}
	wg.Wait()
	secs := time.Since(start).Seconds()
	res := apiResult{Test: "api", Concurrency: *conc, Seconds: round(secs)}
	var all []time.Duration
	for i, a := range accs {
		n := int64(len(a.lat)) + a.errs.Load()
		res.Paths = append(res.Paths, pathResult{Path: ps[i], Requests: n, Errors: a.errs.Load(),
			PerSec: round(float64(n) / secs), Latency: dist(a.lat)})
		res.Requests += n
		res.Errors += a.errs.Load()
		all = append(all, a.lat...)
	}
	res.PerSec = round(float64(res.Requests) / secs)
	res.Latency = dist(all)
	if res.Requests > 0 {
		res.ErrorRate = round(float64(res.Errors) / float64(res.Requests) * 100) // percent
	}
	return res, nil
}
