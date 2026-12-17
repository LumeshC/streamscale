// Fixture HTTP server for the Phase 7 extraction e2e tests. Serves local
// fixtures and adversarial routes; never contacts anything else.
package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var types = map[string]string{
	".html": "text/html; charset=utf-8",
	".json": "application/json",
	".xml":  "application/rss+xml",
	".csv":  "text/csv",
	".pdf":  "application/pdf",
	".docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	".xlsx": "application/octet-stream", // generic: classification must use the ZIP directory
	".jpg":  "image/jpeg",
	".png":  "image/png",
	".zip":  "application/zip",
	".js":   "application/javascript",
}

// mislabeled serves real PDF bytes as HTML: magic bytes must win.
var mislabeled = map[string]string{"mislabeled.pdf": "text/html"}

func main() {
	dir := os.Getenv("FIXTURE_DIR")
	var hits atomic.Int64
	mux := http.NewServeMux()

	mux.HandleFunc("/robots.txt", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "User-agent: *\nDisallow: /private/\n")
	})
	mux.HandleFunc("/fixtures/", func(w http.ResponseWriter, r *http.Request) {
		name := filepath.Base(r.URL.Path)
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		ct := types[filepath.Ext(name)]
		if m, ok := mislabeled[name]; ok {
			ct = m
		}
		w.Header().Set("Content-Type", ct)
		_, _ = w.Write(b)
	})
	// Content PostgreSQL cannot store as it is: NUL, NaN, a lone surrogate.
	mux.HandleFunc("/unstorable/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".csv") {
			w.Header().Set("Content-Type", "text/csv")
			_, _ = w.Write([]byte("id,name\n1,a\x00b\n2,c\n3,d\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"name": "a\u0000b", "v": NaN, "w": 1e999, "s": "\ud800"}`))
	})
	mux.HandleFunc("/private/", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "<html><body>robots.txt disallows this page</body></html>")
	})
	mux.HandleFunc("/api/items", func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if page < 1 {
			page = 1
		}
		body := map[string]any{"items": []map[string]int{{"id": page*10 + 1}, {"id": page*10 + 2}}}
		if page < 3 {
			body["next"] = fmt.Sprintf("/api/items?page=%d", page+1)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	})
	mux.HandleFunc("/redirect", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, r.URL.Query().Get("to"), http.StatusFound)
	})
	mux.HandleFunc("/loop", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/loop2", http.StatusFound)
	})
	mux.HandleFunc("/loop2", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/loop", http.StatusFound)
	})
	mux.HandleFunc("/slow", func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(60 * time.Second)
	})
	mux.HandleFunc("/huge", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		chunk := bytes.Repeat([]byte("a"), 1<<20)
		for i := 0; i < 30; i++ {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	})
	mux.HandleFunc("/gzip-bomb", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Content-Encoding", "gzip")
		zw := gzip.NewWriter(w)
		zero := make([]byte, 1<<20)
		for i := 0; i < 64; i++ { // 64 MiB decoded, a few KiB on the wire
			if _, err := zw.Write(zero); err != nil {
				return
			}
		}
		_ = zw.Close()
	})
	mux.HandleFunc("/status/", func(w http.ResponseWriter, r *http.Request) {
		code, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/status/"))
		if err != nil || code < 200 || code > 599 {
			code = 400
		}
		w.WriteHeader(code)
	})
	// /flaky/{token}: 404 on the first request for a token, then a real page
	// (lets the e2e test that a retried failed source succeeds).
	var flakyMu sync.Mutex
	flakySeen := map[string]bool{}
	mux.HandleFunc("/flaky/", func(w http.ResponseWriter, r *http.Request) {
		flakyMu.Lock()
		seen := flakySeen[r.URL.Path]
		flakySeen[r.URL.Path] = true
		flakyMu.Unlock()
		if !seen {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, "<html><head><title>Flaky Fixture</title></head><body><p>Recovered after a retry: "+
			"the glacier survey found thinning ice along the northern ridge.</p></body></html>")
	})
	// /evolving/{token} (Phase 10): the nth fetch of a path returns version n of a page.
	// Fetches 1 and 2 differ only in a clock time and tracking parameters (normalized: the
	// same content); fetch 3+ changes a paragraph, adds one, adds a link and changes the
	// description. /fetches?path=… returns how often a path was fetched.
	var evoMu sync.Mutex
	evoCount := map[string]int{}
	mux.HandleFunc("/evolving/", func(w http.ResponseWriter, r *http.Request) {
		evoMu.Lock()
		evoCount[r.URL.Path]++
		n := evoCount[r.URL.Path]
		evoMu.Unlock()
		clock, src, desc := "10:31", "a", "A survey of coastal birds."
		second := "<p>Terns arrived in April and nested on the gravel spit.</p>"
		extra, link := "", ""
		if n == 2 {
			clock, src = "11:47", "b"
		}
		if n >= 3 {
			clock, src, desc = "09:05", "c", "A survey of coastal birds, revised."
			second = "<p>Terns arrived in May and nested on the dunes.</p>"
			extra = "<p>A pair of ospreys was seen for the first time.</p>"
			link = `<a href="/fixtures/news.html">Related news</a>`
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<html><head><title>Coastal Birds</title><meta name="description" content="%s"></head><body>`+
			`<p>Updated %s UTC</p><p>The spring count covered twelve kilometres of shoreline.</p>%s%s`+
			`<p><a href="/fixtures/article.html?utm_source=%s">Methods</a> %s</p></body></html>`,
			desc, clock, second, extra, src, link)
	})
	// /broken/{token} (Phase 10.3): 503 until /heal?token=… is called, then a normal page.
	healed := map[string]bool{}
	mux.HandleFunc("/broken/", func(w http.ResponseWriter, r *http.Request) {
		evoMu.Lock()
		evoCount[r.URL.Path]++
		ok := healed[strings.TrimPrefix(r.URL.Path, "/broken/")]
		evoMu.Unlock()
		if !ok {
			http.Error(w, "temporarily broken", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, "<html><head><title>Healed Fixture</title></head><body><p>The tide gauge is working again "+
			"and reports normal levels along the harbour wall.</p></body></html>")
	})
	// /hang/{token} (Phase 10.3 crash test): the first fetch of a path hangs 25 s (the test
	// kills the worker meanwhile); later fetches answer at once.
	mux.HandleFunc("/hang/", func(w http.ResponseWriter, r *http.Request) {
		evoMu.Lock()
		evoCount[r.URL.Path]++
		n := evoCount[r.URL.Path]
		evoMu.Unlock()
		if n == 1 {
			select {
			case <-time.After(25 * time.Second):
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, "<html><head><title>Patient Fixture</title></head><body><p>This page answered after the "+
			"worker that first asked for it had crashed and another worker took over.</p></body></html>")
	})
	mux.HandleFunc("/heal", func(w http.ResponseWriter, r *http.Request) {
		evoMu.Lock()
		healed[r.URL.Query().Get("token")] = true
		evoMu.Unlock()
		fmt.Fprint(w, "ok")
	})
	mux.HandleFunc("/watch", func(w http.ResponseWriter, r *http.Request) { // how watch.test answers from now on
		watchState.Store(r.URL.Query().Get("state"))
		fmt.Fprint(w, "ok")
	})
	mux.HandleFunc("/fetches", func(w http.ResponseWriter, r *http.Request) {
		evoMu.Lock()
		defer evoMu.Unlock()
		fmt.Fprint(w, evoCount[r.URL.Query().Get("path")])
	})
	mux.HandleFunc("/hits", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, hits.Load())
	})

	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/hits" && r.URL.Path != "/fetches" {
			hits.Add(1)
		}
		log.Printf("%s %s%s", r.Method, r.Host, r.URL.Path)
		if site := siteFor(r.Host); site != nil {
			evoMu.Lock()
			evoCount[r.Host+r.URL.RequestURI()]++
			evoMu.Unlock()
			site(w, r)
			return
		}
		mux.ServeHTTP(w, r)
	})
	addr := ":80"
	if a := os.Getenv("FIXTURE_ADDR"); a != "" { // Kubernetes runs it as non-root on a high port
		addr = a
	}
	go serveTLS(h)
	log.Fatal(http.ListenAndServe(addr, h))
}
