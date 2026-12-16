package sites

import (
	"fmt"
	"strings"
	"testing"

	"github.com/LumeshC/streamscale/analytics-api/internal/httpx"
	"github.com/LumeshC/streamscale/pkg/netguard"
)

var policy = netguard.DefaultPolicy()

func addr(t *testing.T, raw string) address {
	t.Helper()
	a, err := parseAddress(policy, raw)
	if err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	return a
}

func p[T any](v T) *T { return &v }

func TestSamePageHasOneKey(t *testing.T) {
	want := addr(t, "https://example.com/shop?a=1&b=2").Key
	for _, u := range []string{"http://example.com/shop?b=2&a=1", "https://www.example.com/shop?a=1&b=2#top",
		"https://EXAMPLE.com:443/shop?a=1&b=2&utm_source=x"} {
		if got := addr(t, u).Key; got != want {
			t.Errorf("%s: key %q, want %q", u, got, want)
		}
	}
	for _, u := range []string{"https://example.com/shop/?a=1&b=2", "https://blog.example.com/shop?a=1&b=2",
		"https://example.com/shop?a=1"} {
		if addr(t, u).Key == want {
			t.Errorf("%s must be a different page", u)
		}
	}
	if a := addr(t, "https://example.com"); a.Key != addr(t, "https://example.com/").Key || a.hasQuery() {
		t.Errorf("root: %+v", a)
	}
	for u, kind := range map[string]string{"https://example.com/a.PDF": kindFile, "https://example.com/a.css?v=2": kindFile,
		"https://example.com/a.html": kindPage, "https://example.com/v1.2": kindPage, "https://example.com/?f=a.pdf": kindPage} {
		if got := addr(t, u).Kind; got != kind {
			t.Errorf("%s: kind %s, want %s", u, got, kind)
		}
	}
	for _, u := range []string{"http://127.0.0.1/", "http://localhost/", "ftp://example.com/", "https://u:p@example.com/", "mailto:a@example.com"} {
		if _, err := parseAddress(policy, u); err == nil {
			t.Errorf("%s accepted", u)
		}
	}
}

func pageRow(t *testing.T, raw string, depth int) row {
	a := addr(t, raw)
	return row{ID: 1, URL: a.URL, Key: a.Key, Path: a.Path, Kind: a.Kind, Depth: &depth, Status: pageReading}
}

func TestJudge(t *testing.T) {
	ok := func(raw, final string, links ...string) outcome {
		return outcome{Row: pageRow(t, raw, 1), Succeeded: true, HTML: true, FinalURL: &final, Links: links}
	}
	const host = "example.com"

	v := judge(policy, host, ok("https://example.com/a", "http://www.example.com/a",
		"https://example.com/b", "https://other.example/", "https://blog.example.com/", "mailto:x@example.com", "https://example.com/x.pdf"))
	if v.Status != pageRead || v.Target != nil || len(v.Found) != 2 || *v.Found[0].Depth != 2 || v.Found[1].Kind != kindFile {
		t.Errorf("read page: %+v", v)
	}
	v = judge(policy, host, ok("https://example.com/old", "https://example.com/new", "https://example.com/c"))
	if v.Status != pageRedirect || v.Target == nil || v.Target.Key != "example.com/new" || len(v.Found) != 1 {
		t.Errorf("redirect: %+v", v)
	}
	v = judge(policy, host, ok("https://example.com/out", "https://other.example/x", "https://example.com/c"))
	if v.Status != pageExternal || len(v.Found) != 0 || v.Host != "" {
		t.Errorf("a redirect to another website is not followed: %+v", v)
	}
	start := ok("https://example.com/", "https://shop.example.org/home", "https://shop.example.org/a", "https://example.com/b")
	start.Start, start.Sitemaps = true, []string{"https://shop.example.org/maps/all", "https://cdn.example.net/s.xml"}
	v = judge(policy, host, start)
	if v.Host != "shop.example.org" || v.Status != pageRedirect || v.Target.Key != "shop.example.org/home" || len(v.Found) != 4 ||
		v.Found[1].Kind != kindProbe || v.Found[1].URL != "http://shop.example.org/home" || v.External != 1 {
		t.Errorf("the start page decides the host: %+v", v)
	}
	file := ok("https://example.com/report", "https://example.com/report")
	file.HTML = false
	if v = judge(policy, host, file); v.Status != pageRead || v.Kind != kindFile {
		t.Errorf("not a web page: %+v", v)
	}

	sm := addr(t, "https://example.com/sitemap.xml")
	v = judge(policy, host, outcome{Row: row{Key: sm.Key, Kind: kindSitemap}, Succeeded: true,
		Links: []string{"https://www.example.com/p", "https://example.com/more.xml", "https://example.com/d.pdf", "https://other.example/"}})
	if len(v.Found) != 3 || v.Found[0].Depth != nil || v.Found[1].Kind != kindSitemap || v.Found[2].Kind != kindFile {
		t.Errorf("sitemap: %+v", v)
	}

	for code, want := range map[string]string{"not_found": pageFailed, "robots_disallowed": pageNotRead, "timeout": pageFailed} {
		if v = judge(policy, host, outcome{Row: pageRow(t, "https://example.com/x", 1), Failed: true, ErrorCode: &code}); v.Status != want {
			t.Errorf("%s: %s, want %s", code, v.Status, want)
		}
	}
	if v = judge(policy, host, outcome{Row: pageRow(t, "https://example.com/x", 1)}); v.Status != pageNotRead {
		t.Errorf("lost source: %+v", v)
	}
}

func TestMergeKeepsLimits(t *testing.T) {
	rows := []row{{ID: 1, Key: "example.com/", Path: "example.com/", Kind: kindPage, Depth: p(0), Status: pageRead},
		{ID: 2, Key: "example.com/deep", Path: "example.com/deep", Kind: kindPage, Status: pagePending}}
	f := func(raw string, d *int) found { return found{address: addr(t, raw), Depth: d} }

	ins, closer, cut := newKnown(rows).merge([]found{f("https://example.com/", p(3)), f("https://example.com/deep", p(2)),
		f("https://example.com/new", p(5)), f("https://www.example.com/new#x", p(2)), f("https://example.com/map-only", nil)})
	if len(ins) != 2 || *ins[0].Depth != 2 || ins[1].Depth != nil || len(closer) != 1 || closer[2] != 2 || cut {
		t.Fatalf("insert %+v closer %v truncated %v", ins, closer, cut)
	}

	// A calendar: endless addresses that differ only in a parameter.
	var cal []found
	for i := range 50 {
		cal = append(cal, f(fmt.Sprintf("https://example.com/cal?day=%d", i), p(1)))
	}
	k := newKnown(rows)
	ins, _, cut = k.merge(cal)
	if len(ins) != maxVariants || !cut {
		t.Fatalf("variants: %d, truncated %v", len(ins), cut)
	}
	if ins, _, _ = k.merge([]found{f("https://example.com/cal", p(1))}); len(ins) != 1 {
		t.Fatal("the path itself is not a variant")
	}

	var many []found
	for i := range maxAddresses + 10 {
		many = append(many, f(fmt.Sprintf("https://example.com/p/%d", i), p(1)))
	}
	if ins, _, cut = newKnown(rows).merge(many); len(ins) != maxAddresses-len(rows) || !cut {
		t.Fatalf("addresses: %d, truncated %v", len(ins), cut)
	}

	var maps []found
	for i := range maxSitemaps + 3 {
		a := addr(t, fmt.Sprintf("https://example.com/s%d.xml", i))
		a.Kind = kindSitemap
		maps = append(maps, found{address: a}, found{address: a})
	}
	if ins, _, cut = newKnown(nil).merge(maps); len(ins) != maxSitemaps || !cut {
		t.Fatalf("sitemaps: %d, truncated %v", len(ins), cut)
	}
}

func TestNext(t *testing.T) {
	pending := func(n int, depth *int, from int64) (out []row) {
		for i := range n {
			out = append(out, row{ID: from + int64(i), Kind: kindPage, Depth: depth, Status: pagePending})
		}
		return out
	}
	mixed := append(append(pending(1, nil, 1), pending(2, p(3), 10)...), pending(1, p(1), 20)...)
	mixed = append(mixed, row{ID: 30, Kind: kindSitemap})
	read, end := next(state{Limit: 3, Pending: mixed})
	if end != "" || len(read) != 4 || read[0].Kind != kindSitemap || read[1].ID != 20 || read[2].ID != 10 || read[3].ID != 11 {
		t.Fatalf("order: %+v %q", read, end)
	}
	for _, c := range []struct {
		name string
		s    state
		n    int
		end  string
	}{
		{"first batch", state{Limit: 100, Pending: pending(50, p(1), 1)}, batchSize, ""},
		{"enough in flight", state{Reading: refillAt + 1, Used: 20, Limit: 100, Pending: pending(50, p(1), 1)}, 0, ""},
		{"top up", state{Reading: refillAt, Used: 20, Limit: 100, Pending: pending(50, p(1), 1)}, batchSize - refillAt, ""},
		{"limit reached, still reading", state{Reading: 3, Used: 100, Limit: 100, Pending: pending(5, p(1), 1)}, 0, ""},
		{"limit reached", state{Used: 100, Limit: 100, Pending: pending(5, p(1), 1)}, 0, endPageLimit},
		{"last pages", state{Used: 98, Limit: 100, Pending: pending(5, p(1), 1)}, 2, ""},
		{"waiting for the last answers", state{Reading: 1, Used: 5, Limit: 100}, 0, ""},
		{"done", state{Used: 5, Limit: 100}, 0, endAllRead},
	} {
		if read, end := next(c.s); len(read) != c.n || end != c.end {
			t.Errorf("%s: %d pages, end %q; want %d, %q", c.name, len(read), end, c.n, c.end)
		}
	}
}

func TestNewSite(t *testing.T) {
	h := &Handler{Policy: policy}
	s, err := h.newSite(" www.Example.com/start?utm_source=x ", "", true)
	if err != nil || s.URL != "https://www.example.com/start" || s.Host != "example.com" || s.Name != "example.com" {
		t.Fatalf("%+v %v", s, err)
	}
	for _, c := range []struct {
		url, name string
		ok        bool
		field     string
	}{
		{"", "", true, "url"}, {"http://10.0.0.1/", "", true, "url"}, {"https://u:secret@example.com/", "", true, "url"},
		{"example.com", strings.Repeat("x", 101), true, "name"}, {"example.com", "a\x00b", true, "name"},
		{"example.com", "", false, "authorized"},
	} {
		_, err := h.newSite(c.url, c.name, c.ok)
		ae, _ := err.(*httpx.APIError)
		if ae == nil || len(ae.Details) != 1 || ae.Details[0].Field != c.field || strings.Contains(ae.Details[0].Reason, "secret") {
			t.Errorf("%+v: %v", c, err)
		}
	}
}
