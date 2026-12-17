package sites

import (
	"fmt"
	"testing"
	"time"
)

var now = time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

func goodFacts() *facts {
	return &facts{Title: p("T"), Description: p("D"), Lang: true, Viewport: true, H1: 1, Bytes: 100, Headers: map[string]string{
		"strict-transport-security": "max-age=1", "content-security-policy": "x", "x-content-type-options": "NoSniff", "referrer-policy": "x"}}
}

func auditPage(t *testing.T, id int64, raw string, f *facts) auditRow {
	a := addr(t, raw)
	return auditRow{ID: id, URL: a.URL, Key: a.Key, Kind: kindPage, Status: pageRead, FinalURL: p(a.URL), FetchMS: p(int(id * 10)), Facts: f}
}

func found4(fs []finding) map[string][]int64 {
	m := map[string][]int64{}
	for _, f := range fs {
		m[f.Check] = append(m[f.Check], f.PageID)
	}
	return m
}

func TestAuditWebsiteLevel(t *testing.T) {
	page := auditPage(t, 1, "https://example.com/", goodFacts())
	sm := func(status string, http *int) auditRow {
		return auditRow{ID: 2, Kind: kindSitemap, Status: status, HTTPStatus: http}
	}
	probe := func(status, final string) auditRow {
		return auditRow{ID: 3, Kind: kindProbe, Status: status, FinalURL: &final, URL: "http://example.com/"}
	}
	withCert := func(d time.Duration) auditRow {
		f := goodFacts()
		f.TLSExpiresAt = p(now.Add(d).Unix())
		return auditPage(t, 1, "https://example.com/", f)
	}
	ok := sm(pageRead, p(200))
	for name, c := range map[string]struct {
		rows []auditRow
		want string
	}{
		"nothing":                     {[]auditRow{page, ok, probe(pageRead, "https://example.com/")}, ""},
		"no sitemap":                  {[]auditRow{page, sm(pageFailed, p(404))}, "sitemap_missing"},
		"one of two sitemaps":         {[]auditRow{page, sm(pageFailed, p(404)), ok}, ""},
		"sitemap unreachable":         {[]auditRow{page, sm(pageFailed, nil)}, ""},
		"ended before the sitemap":    {[]auditRow{page, sm(pageNotRead, nil)}, ""},
		"http stays http":             {[]auditRow{page, ok, probe(pageRead, "http://example.com/")}, "http_not_redirected"},
		"http is switched off":        {[]auditRow{page, ok, probe(pageFailed, "")}, ""},
		"certificate ends soon":       {[]auditRow{withCert(29 * 24 * time.Hour), ok}, "certificate_expiring"},
		"certificate has enough time": {[]auditRow{withCert(31 * 24 * time.Hour), ok}, ""},
	} {
		fs, _ := audit(policy, c.rows, now)
		switch {
		case c.want == "" && len(fs) != 0:
			t.Errorf("%s: %+v", name, fs)
		case c.want != "" && (len(fs) != 1 || fs[0].Check != c.want || fs[0].PageID != 0):
			t.Errorf("%s: %+v, want %s", name, fs, c.want)
		}
	}
}

func TestAuditFailuresAreNotGuessed(t *testing.T) {
	for _, c := range []struct {
		status int
		code   string
		want   string
	}{{404, "not_found", "broken_page"}, {410, "http_410", "broken_page"}, {503, "http_503", "broken_page"},
		{401, "http_401", "not_checked"}, {403, "access_denied", "not_checked"}, {429, "http_429", "not_checked"},
		{0, "fetch_timeout", "not_checked"}, {200, "parse_error", "not_checked"},
		{0, "certificate_expired", "certificate_invalid"}, {0, "certificate_wrong_host", "certificate_invalid"},
		{0, "certificate_unknown", "not_checked"}, {0, "redirect_loop", "redirect_loop"}, {0, "too_many_redirects", "redirect_loop"}} {
		r := auditRow{ID: 1, Kind: kindPage, Status: pageFailed, ErrorCode: &c.code, LinksIn: 3, LinkedFrom: []int64{2, 99}}
		if c.status != 0 {
			r.HTTPStatus = &c.status
		}
		fs, sum := audit(policy, []auditRow{r, auditPage(t, 2, "https://example.com/a", nil)}, now)
		if len(fs) != 1 || fs[0].Check != c.want || fs[0].Details["links_in"] != 3 || len(fs[0].Details["linked_from"].([]string)) != 1 {
			t.Errorf("%d %s: %+v, want %s", c.status, c.code, fs, c.want)
		}
		if sum.CheckedPages != 0 || sum.ResponseMS != nil {
			t.Errorf("a page without facts counts as checked: %+v", sum)
		}
	}
}

func TestAuditDuplicatesAndSummary(t *testing.T) {
	rows := []auditRow{{ID: 100, Kind: kindSitemap, Status: pageRead}}
	for i := int64(1); i <= 20; i++ {
		f := goodFacts()
		f.Title, f.Description = p(fmt.Sprintf("T%d", i)), p(fmt.Sprintf("D%d", i))
		f.ExternalLinks = 2
		rows = append(rows, auditPage(t, i, fmt.Sprintf("https://example.com/%d", i), f))
	}
	same := p("Same")
	rows[1].Facts.Title, rows[2].Facts.Title = same, same
	rows[3].Facts.Title, rows[3].Facts.NoIndex = same, true                            // not compared
	rows[4].Facts.Title, rows[4].Facts.Canonical = same, p("https://example.com/1")    // not compared
	rows[5].Facts.Canonical = p("http://www.example.com/5?utm_source=x")               // the page itself
	rows[6].Facts.MetaCSP, rows[6].Facts.Headers["content-security-policy"] = true, "" // set by a tag
	fs, sum := audit(policy, rows, now)
	got := found4(fs)
	if len(got) != 3 || fmt.Sprint(got["title_duplicate"]) != "[1 2]" || fmt.Sprint(got["noindex"]) != "[3]" ||
		fmt.Sprint(got["canonical_elsewhere"]) != "[4]" {
		t.Fatalf("findings %v", got)
	}
	if sum.CheckedPages != 20 || sum.ExternalLinks != 40 || sum.Severities[sevWarning] != 3 || sum.Severities[sevInfo] != 1 ||
		len(sum.Checks) != 3 || sum.Checks[0].ID != "title_duplicate" || sum.Checks[0].Count != 2 {
		t.Fatalf("summary %+v", sum)
	}
	if s := sum.ResponseMS; s.Median != 100 || s.P95 != 190 || s.Max != 200 || s.MaxURL != "https://example.com/20" {
		t.Fatalf("response time %+v", s)
	}
	if s := stats([]measure{{7, "u"}}); s.Median != 7 || s.P95 != 7 || s.Max != 7 {
		t.Fatalf("one measurement %+v", s)
	}
}

func TestExportNeutralizesFormulas(t *testing.T) {
	rows := pageRows([]Page{{URL: "https://example.com/", Kind: kindPage, Status: pageRead, Title: p("=HYPERLINK(1)")}})
	if rows[1][6] != "'=HYPERLINK(1)" {
		t.Fatalf("title cell %q", rows[1][6])
	}
}
