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
	mux.HandleFunc("/hits", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, hits.Load())
	})

	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/hits" {
			hits.Add(1)
		}
		log.Printf("%s %s", r.Method, r.URL.Path)
		mux.ServeHTTP(w, r)
	})
	log.Fatal(http.ListenAndServe(":80", h))
}
