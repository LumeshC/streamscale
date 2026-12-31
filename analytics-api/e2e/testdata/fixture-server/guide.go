package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"slices"
	"strings"
	"time"
)

// P1-4: 32 made-up businesses whose reports the AI guide is evaluated on (make guide-reports). Each has the
// faults that guide_sites.json names, and "expect" says which findings they must lead to.

//go:embed guide_sites.json
var guideSitesJSON []byte

type guideSite struct {
	Host           string         `json:"host"`
	Name           string         `json:"name"`
	HTTPS          bool           `json:"https"`
	HTTPOpen       bool           `json:"http_open"` // http does not lead to https
	Pages          []guidePage    `json:"pages"`
	Extra          map[string]any `json:"extra"` // address -> HTTP status, "loop" or "chain"
	Sitemap        bool           `json:"sitemap"`
	Contact        bool           `json:"contact"`
	Privacy        bool           `json:"privacy"`
	Hours          bool           `json:"hours"`
	Email          bool           `json:"email"`
	Form           bool           `json:"form"`
	Social         []string       `json:"social"`
	MissingHeaders []string       `json:"missing_headers"`
}

type guidePage struct {
	Path        string   `json:"path"`
	Title       *string  `json:"title"`
	Description *string  `json:"description"`
	Heading     string   `json:"heading"`
	Text        string   `json:"text"`
	Faults      []string `json:"faults"`
}

var guideSites = func() map[string]guideSite {
	var all []guideSite
	if err := json.Unmarshal(guideSitesJSON, &all); err != nil {
		panic(err)
	}
	m := map[string]guideSite{}
	for _, s := range all {
		m[s.Host] = s
	}
	return m
}()

func (s guideSite) serve(w http.ResponseWriter, r *http.Request) {
	scheme := "http"
	if s.HTTPS {
		scheme = "https"
		if r.TLS == nil && !s.HTTPOpen {
			http.Redirect(w, r, "https://"+s.Host+r.URL.RequestURI(), http.StatusMovedPermanently)
			return
		}
	}
	root := scheme + "://" + s.Host
	for name, h := range map[string][2]string{"hsts": {"Strict-Transport-Security", "max-age=31536000"},
		"nosniff": {"X-Content-Type-Options", "nosniff"}, "referrer": {"Referrer-Policy", "no-referrer"},
		"csp": {"Content-Security-Policy", "frame-ancestors 'self'"}} {
		if !slices.Contains(s.MissingHeaders, name) {
			w.Header().Set(h[0], h[1])
		}
	}
	switch r.URL.Path {
	case "/robots.txt":
		fmt.Fprint(w, "User-agent: *\nAllow: /\n")
		return
	case "/sitemap.xml":
		if !s.Sitemap {
			break
		}
		w.Header().Set("Content-Type", "application/xml")
		fmt.Fprint(w, `<?xml version="1.0"?><urlset>`)
		for _, p := range s.Pages {
			fmt.Fprintf(w, "<url><loc>%s%s</loc></url>", root, p.Path)
		}
		fmt.Fprint(w, "</urlset>")
		return
	case "/picture.svg":
		w.Header().Set("Content-Type", "image/svg+xml")
		fmt.Fprint(w, `<svg xmlns="http://www.w3.org/2000/svg" width="40" height="40"><rect width="40" height="40" fill="teal"/></svg>`)
		return
	case "/slow.css":
		time.Sleep(3 * time.Second)
		w.Header().Set("Content-Type", "text/css")
		return
	case "/loop-back": // of the address with "loop"
		for p, v := range s.Extra {
			if v == "loop" {
				http.Redirect(w, r, p, http.StatusFound)
				return
			}
		}
	case "/hop":
		http.Redirect(w, r, "/arrived", http.StatusFound)
		return
	case "/arrived":
		s.page(w, root, guidePage{Path: "/arrived", Title: ptr("Welcome from our old address"), Heading: "You have arrived",
			Description: ptr("This page replaced an older one."), Text: "This page moved to a new address."})
		return
	}
	switch v := s.Extra[r.URL.Path].(type) {
	case float64:
		http.Error(w, "error", int(v))
		return
	case string:
		http.Redirect(w, r, map[string]string{"loop": "/loop-back", "chain": "/hop"}[v], http.StatusFound)
		return
	}
	for _, p := range s.Pages {
		if p.Path == r.URL.Path {
			s.page(w, root, p)
			return
		}
	}
	http.NotFound(w, r)
}

func ptr(s string) *string { return &s }

func (s guideSite) page(w http.ResponseWriter, root string, p guidePage) {
	has := func(fault string) bool { return slices.Contains(p.Faults, fault) }
	var b strings.Builder
	add := func(ok bool, format string, args ...any) {
		if ok {
			fmt.Fprintf(&b, format, args...)
		}
	}
	add(has("no_lang"), "<!doctype html><html><head>")
	add(!has("no_lang"), `<!doctype html><html lang="en"><head>`)
	if p.Title != nil {
		add(true, "<title>%s</title>", html.EscapeString(*p.Title))
	}
	if p.Description != nil {
		add(true, `<meta name="description" content="%s">`, html.EscapeString(*p.Description))
	}
	add(!has("no_viewport"), `<meta name="viewport" content="width=device-width">`)
	add(!has("no_share"), `<meta property="og:image" content="%s/picture.svg">`, root)
	add(has("noindex"), `<meta name="robots" content="noindex">`)
	add(has("slow"), `<link rel="stylesheet" href="/slow.css">`)
	add(!has("shift"), "</head><body>")
	add(has("shift"), `</head><body style="font-size:36px">`) // enough text that its jump counts
	add(!has("no_heading"), "<h1>%s</h1>", html.EscapeString(p.Heading))
	add(has("two_headings"), "<h1>Welcome</h1>")
	add(has("shift"), `<div id="late"></div>`)
	add(true, "<p>%s</p>", html.EscapeString(p.Text))
	add(!has("thin"), "<p>%s is a small business that has looked after its customers for many years. We answer every question "+
		"ourselves, we say early what is possible and what is not, and we would rather do a thing slowly and well than "+
		"quickly and twice. Many people come to us because a neighbour or a friend told them about our work.</p>", html.EscapeString(s.Name))
	add(has("no_alt"), `<img src="/picture.svg" width="40" height="40">`)
	add(!has("no_alt"), `<img src="/picture.svg" width="40" height="40" alt="Our sign">`)
	add(has("insecure"), `<img src="http://%s/picture.svg?old" width="40" height="40" alt="Our door">`, s.Host)
	add(has("missing_file"), `<img src="/gone.svg" width="40" height="40" alt="Our team">`)
	add(has("wide"), `<div style="width:900px">Our price table</div>`)
	add(has("shift"), `<script>setTimeout(() => { document.getElementById("late").style.height = "1500px" }, 400)</script>`)
	add(has("script_error"), "<script>null.x</script>")
	if p.Path == "/" {
		add(s.Hours, "<p>Opening hours: Monday to Friday from nine to five.</p>")
		add(s.Email, "<p>Write to hello@%s.</p>", s.Host)
		add(s.Form, `<form action="/" method="post"><input name="email" type="email"><textarea name="message"></textarea><button>Send</button></form>`)
		for _, host := range s.Social {
			add(true, `<a href="https://www.%s/%s">Follow us</a> `, host, strings.TrimSuffix(s.Host, ".test"))
		}
		for path := range s.Extra {
			add(true, `<a href="%s">More</a> `, path)
		}
	}
	for _, o := range s.Pages {
		add(true, `<a href="%s">%s</a> `, o.Path, html.EscapeString(o.Heading))
	}
	add(s.Contact, `<a href="tel:+441632960961">Call us</a> `)
	add(s.Privacy, `<a href="/">Privacy policy</a>`)
	add(true, "</body></html>")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, b.String())
}
