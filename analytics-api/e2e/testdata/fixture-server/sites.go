package main

import (
	"crypto/tls"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// watchState is how watch.test answers: an HTTP status, "private" or anything else for well.
var watchState atomic.Value

// Whole websites for the Phase 13 reports, told apart by host.
func siteFor(host string) http.HandlerFunc {
	if s, ok := guideSites[host]; ok {
		return s.serve
	}
	switch host {
	case "www.shop.test": // the start page redirects to the bare host
		return func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://shop.test"+strings.Replace(r.URL.RequestURI(), "/start", "/", 1), http.StatusMovedPermanently)
		}
	case "shop.test":
		return shop
	case "other.test":
		return func(w http.ResponseWriter, _ *http.Request) { page(w, "Other", "/never-follow-me") }
	case "big.test": // endless: every page links to the next two; slow enough to interrupt
		return func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/robots.txt" || r.URL.Path == "/sitemap.xml" {
				http.NotFound(w, r)
				return
			}
			time.Sleep(300 * time.Millisecond)
			n, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/p/"))
			page(w, fmt.Sprintf("Page %d", n), fmt.Sprintf("/p/%d", 2*n+1), fmt.Sprintf("/p/%d", 2*n+2))
		}
	case "speed.test": // 100 pages that each take 200 ms and link to 20 others (measurements)
		return func(w http.ResponseWriter, r *http.Request) {
			n, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/p/"))
			if r.URL.Path == "/" {
				n, err = 0, nil
			}
			if err != nil || n < 0 || n > 99 {
				http.NotFound(w, r)
				return
			}
			time.Sleep(200 * time.Millisecond)
			links := []string{"/"}
			for i := 1; i <= 20; i++ {
				if to := (n*5 + i) % 100; to != 0 {
					links = append(links, fmt.Sprintf("/p/%d", to))
				}
			}
			page(w, fmt.Sprintf("Page %d", n), links...)
		}
	case "faults.test":
		return faults
	case "busy.test": // 24 pages; the egress proxy allows few requests per second to this host
		return func(w http.ResponseWriter, r *http.Request) {
			if n, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/p/")); r.URL.Path != "/" && (err != nil || n > 23) {
				http.NotFound(w, r)
				return
			}
			var links []string
			for i := 1; i <= 23; i++ {
				links = append(links, fmt.Sprintf("/p/%d", i))
			}
			page(w, "Busy", links...)
		}
	case "visits.test": // Phase 14: pages with the line of the visit collector
		return visits
	case "traps.test": // redirects to where a report must not go
		return func(w http.ResponseWriter, r *http.Request) {
			to := map[string]string{"/a": "http://internal-db.test/", "/b": "http://169.254.169.254/latest/", "/c": "/secret/x"}[r.URL.Path]
			switch {
			case r.URL.Path == "/robots.txt":
				fmt.Fprint(w, "User-agent: *\nDisallow: /secret/\n")
			case r.URL.Path == "/":
				page(w, "Traps", "/a", "/b", "/c", "http://internal-db.test/linked")
			case to != "":
				http.Redirect(w, r, to, http.StatusFound)
			default:
				http.NotFound(w, r)
			}
		}
	case "watch.test": // Phase 15.2: a website that can break
		return func(w http.ResponseWriter, r *http.Request) {
			state, _ := watchState.Load().(string)
			code, err := strconv.Atoi(state)
			switch {
			case state == "sorry" && r.URL.Path == "/":
				page(w, "Sorry, out of order")
			case state == "private":
				http.Redirect(w, r, "http://internal-db.test/", http.StatusFound)
			case err == nil:
				w.WriteHeader(code)
			case r.URL.Path == "/":
				page(w, "Watched", "/a")
			case r.URL.Path == "/a":
				page(w, "Page", "/")
			default:
				http.NotFound(w, r)
			}
		}
	case "rules.test": // a robots.txt as real websites have it
		return func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/robots.txt":
				fmt.Fprint(w, "User-agent: *\n\nAllow: /\nDisallow: /*?print\nDisallow: /*.tmp$\nDisallow: /admin/\nAllow: /admin/help\n")
			case "/":
				page(w, "Rules", "/a", "/a?print=1", "/x.tmp", "/admin/users", "/admin/help")
			default:
				page(w, "Page")
			}
		}
	case "relaunch.test":
		return relaunch
	case "insight.test":
		return insight
	case "good.test":
		return good
	case "down.test":
		return func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "down", http.StatusServiceUnavailable) }
	}
	return nil
}

func page(w http.ResponseWriter, title string, links ...string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, "<html><head><title>%s</title></head><body><p>The %s page of this website describes the harbour, "+
		"its opening hours and the boats that leave every morning for the islands.</p><ul>", title, title)
	for _, l := range links {
		fmt.Fprintf(w, `<li><a href="%s">link</a></li>`, l)
	}
	fmt.Fprint(w, "</ul></body></html>")
}

func shop(w http.ResponseWriter, r *http.Request) {
	sitemap := func(root, entry string, locs ...string) {
		w.Header().Set("Content-Type", "application/xml")
		fmt.Fprintf(w, `<?xml version="1.0"?><%s xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">`, root)
		for _, l := range locs {
			fmt.Fprintf(w, "<%s><loc>http://shop.test%s</loc></%s>", entry, l, entry)
		}
		fmt.Fprintf(w, "</%s>", root)
	}
	switch r.URL.Path {
	case "/robots.txt":
		fmt.Fprint(w, "User-agent: *\nDisallow: /private/\nSitemap: http://shop.test/maps/index\n")
	case "/maps/index":
		sitemap("sitemapindex", "sitemap", "/maps/pages.xml")
	case "/maps/pages.xml":
		sitemap("urlset", "url", "/about", "/only-in-map")
	case "/":
		page(w, "Home", "/about", "http://www.shop.test/about?utm_source=home#team", "/missing", "/old", "/out", "/broken",
			"/private/x", "/brochure.pdf", "/calendar?day=0", "http://other.test/", "mailto:info@shop.test")
	case "/about":
		page(w, "About", "/", "/team")
	case "/team", "/new", "/only-in-map":
		page(w, strings.TrimPrefix(r.URL.Path, "/"), "/")
	case "/old":
		http.Redirect(w, r, "/new", http.StatusFound)
	case "/out":
		http.Redirect(w, r, "http://other.test/landing", http.StatusFound)
	case "/broken":
		http.Error(w, "broken", http.StatusInternalServerError)
	case "/calendar": // endless: each day links to the next ones
		day, _ := strconv.Atoi(r.URL.Query().Get("day"))
		var next []string
		for i := 1; i <= 5; i++ {
			next = append(next, fmt.Sprintf("/calendar?day=%d", day+i))
		}
		page(w, "Calendar", next...)
	default:
		http.NotFound(w, r)
	}
}

var launches atomic.Int64

// relaunch changes after the first time its start page was read: /a gets a title, /b goes, /c loses
// its title and /d is new.
func relaunch(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/" {
		if launches.Add(1) == 1 {
			page(w, "Home", "/a", "/b", "/c")
		} else {
			page(w, "Home", "/a", "/c", "/d")
		}
		return
	}
	title := map[string][2]string{"/a": {"", "A"}, "/b": {"B", "gone"}, "/c": {"C", ""}, "/d": {"gone", "D"}}[r.URL.Path]
	now := title[1]
	if launches.Load() == 1 {
		now = title[0]
	}
	if title == [2]string{} || now == "gone" {
		http.NotFound(w, r)
		return
	}
	page(w, now)
}

// serveTLS serves https for the hosts whose certificates the test put into /tls.
func serveTLS(h http.Handler) {
	if _, err := os.Stat("/tls"); err != nil {
		return
	}
	cfg := &tls.Config{GetCertificate: func(i *tls.ClientHelloInfo) (*tls.Certificate, error) {
		c, err := tls.LoadX509KeyPair("/tls/"+i.ServerName+".crt", "/tls/"+i.ServerName+".key")
		return &c, err
	}}
	log.Fatal((&http.Server{Addr: ":443", Handler: h, TLSConfig: cfg}).ListenAndServeTLS("", ""))
}

// faults has every fault a report looks for, on as few pages as possible.
func faults(w http.ResponseWriter, r *http.Request) {
	// write answers a page without faults except for the missing security headers.
	write := func(head, body string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<html lang="en"><head><meta name="viewport" content="width=device-width">%s</head><body>%s`+
			`<p>The harbour museum shows ships, maps and instruments from three centuries of seafaring in the north.</p></body></html>`,
			head, body)
	}
	const ok = `<title>%s</title><meta name="description" content="%s">`
	switch r.URL.Path {
	case "/robots.txt":
		fmt.Fprint(w, "User-agent: *\nDisallow: /blocked\n")
	case "/":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, "<html><head></head><body><p>No title, description, heading, language or viewport here.</p>"+
			`<img src="http://cdn.other.test/a.png?token=secret"><img src="/b.png" alt="">`)
		for _, l := range []string{"/gone", "/fail", "/loop", "/chain1", "/blocked", "/forbidden", "/dup1", "/dup2", "/long",
			"/noindex", "/header-noindex", "/canonical", "/two-headings", "http://faults.test/plain", "https://other.test/"} {
			fmt.Fprintf(w, `<a href="%s">link</a> `, l)
		}
		fmt.Fprint(w, "</body></html>")
	case "/fail":
		http.Error(w, "fail", http.StatusInternalServerError)
	case "/forbidden":
		http.Error(w, "no", http.StatusForbidden)
	case "/loop":
		http.Redirect(w, r, "/loop2", http.StatusFound)
	case "/loop2":
		http.Redirect(w, r, "/loop", http.StatusFound)
	case "/chain1":
		http.Redirect(w, r, "/chain2", http.StatusMovedPermanently)
	case "/chain2":
		http.Redirect(w, r, "/chain3", http.StatusMovedPermanently)
	case "/chain3":
		write(fmt.Sprintf(ok, "Chain", "End of the chain"), `<h1>Chain</h1><a href="/gone">gone</a>`)
	case "/dup1", "/dup2":
		write(fmt.Sprintf(ok, "Same title", "Same description"), "<h1>Twin</h1>")
	case "/long":
		write(fmt.Sprintf(ok, strings.Repeat("Long title ", 7), "A long title"), "<h1>Long</h1>")
	case "/noindex":
		write(fmt.Sprintf(ok, "Hidden", "Hidden by a tag")+`<meta name="robots" content="NOINDEX, follow">`, "<h1>Hidden</h1>")
	case "/header-noindex":
		w.Header().Set("X-Robots-Tag", "googlebot: noindex")
		write(fmt.Sprintf(ok, "Hidden too", "Hidden by a header"), "<h1>Hidden</h1>")
	case "/canonical":
		write(fmt.Sprintf(ok, "Copy", "A copy")+`<link rel="canonical" href="https://faults.test/long">`, "<h1>Copy</h1>")
	case "/two-headings":
		write(fmt.Sprintf(ok, "Two", "Two headings"), "<h1>One</h1><h1>Two</h1>")
	case "/plain":
		write(fmt.Sprintf(ok, "Plain", "Not encrypted"), "<h1>Plain</h1>")
	default:
		http.NotFound(w, r)
	}
}

// good has no fault at all.
func good(w http.ResponseWriter, r *http.Request) {
	if r.TLS == nil {
		http.Redirect(w, r, "https://good.test"+r.URL.RequestURI(), http.StatusMovedPermanently)
		return
	}
	for k, v := range map[string]string{"Strict-Transport-Security": "max-age=31536000", "X-Content-Type-Options": "nosniff",
		"Content-Security-Policy": "default-src 'self'", "Referrer-Policy": "no-referrer"} {
		w.Header().Set(k, v)
	}
	write := func(name, link string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<html lang="en"><head><title>%[1]s</title><meta name="description" content="About %[1]s">`+
			`<meta name="viewport" content="width=device-width"><meta property="og:image" content="https://good.test/a.png"><link rel="canonical" href="https://good.test%[2]s"></head>`+
			`<body><h1>%[1]s</h1><img src="/a.png" alt="A boat"><p>The harbour museum shows ships, maps and instruments from `+
			`three centuries of seafaring in the north. The rooms follow the coast from the first fishing boats to the ferries of today, `+
			`and children may ring the bell of the lighthouse. The café by the quay serves soup, bread and coffee all day long.</p>`+
			`<a href="tel:+441632960961">Call us</a> <a href="/visit">Privacy policy</a> <a href="%[3]s">next</a></body></html>`,
			name, r.URL.Path, link)
	}
	switch r.URL.Path {
	case "/":
		write("Museum", "/visit")
	case "/visit":
		write("Visit", "/")
	case "/sitemap.xml":
		w.Header().Set("Content-Type", "application/xml")
		fmt.Fprint(w, `<?xml version="1.0"?><urlset><url><loc>https://good.test/visit</loc></url></urlset>`)
	default:
		http.NotFound(w, r)
	}
}

// insight has what Phase 15.1 looks at: a start page with every fault that only a browser sees, a page without
// any, and one that browsers do not get.
func insight(w http.ResponseWriter, r *http.Request) {
	text := strings.Repeat("The harbour shop sells ropes, sails and paint to everyone who looks after a boat of their own. ", 4)
	write := func(name, head, body string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><html lang="en"><head><title>%s</title><meta name="viewport" content="width=device-width">%s</head>`+
			`<body><h1>%[1]s</h1><p>%[3]s</p>%[4]s</body></html>`, name, head, text, body)
	}
	switch r.URL.Path {
	case "/":
		write("Harbour shop", `<link rel="stylesheet" href="/slow.css"><meta name="description" content="Everything for boats">`+
			`<meta property="og:title" content="Shop by the sea"><script type="application/ld+json">{"@type": "Store", "telephone": "+49 30 5550199"}</script>`,
			`<a href="/fine">Contact</a> <a href="/unwell">Offers</a> <a href="https://www.instagram.com/harbourshop">Instagram</a>`+
				`<p>Opening hours: Mon to Fri 9 to 17. Write to captain@insight.test or call +49 30 5550199.</p>`+
				`<div id="late"></div><p>`+strings.Repeat(text, 5)+`</p><div style="width:900px">wide</div>`+
				`<img src="/gone.png?token=secret" alt=""><img src="http://169.254.169.254/latest" alt=""><script src="/fail.js"></script>`+
				`<script>setTimeout(() => { document.getElementById("late").style.height = "1500px" }, 400); null.x</script>`)
	case "/fine":
		write("Contact", `<meta name="description" content="How to reach us"><meta property="og:image" content="/fine.png">`, `<a href="/">Home</a>`)
	case "/unwell":
		if strings.HasPrefix(r.UserAgent(), "Mozilla") {
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		write("Offers", `<meta name="description" content="Offers"><meta property="og:image" content="/fine.png">`, `<a href="/">Home</a>`)
	case "/slow.css":
		time.Sleep(3 * time.Second)
		w.Header().Set("Content-Type", "text/css")
		fmt.Fprint(w, "body { color: #222 }")
	case "/fail.js":
		http.Error(w, "broken", http.StatusInternalServerError)
	default:
		http.NotFound(w, r)
	}
}

var trackingLine atomic.Value

// visits serves a page at every address. The test sets what its head contains.
func visits(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPut {
		b, _ := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<10))
		trackingLine.Store(string(b))
		return
	}
	line, _ := trackingLine.Load().(string)
	switch r.URL.Path {
	case "/no-referrer":
		w.Header().Set("Referrer-Policy", "no-referrer")
	case "/granted":
		line = strings.Replace(line, "<script defer", `<script defer data-consent="granted"`, 1)
	case "/unreachable":
		line = strings.Replace(line, "collector.test", "nowhere.test", 1)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, `<!doctype html><html lang="en"><head><title>Visits</title>%s</head><body><h1>Visits</h1>
<script>if (location.pathname !== "/") streamscale("early " + location.pathname)</script></body></html>`, line)
}
