package sites

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func readPage(key string) seen {
	return seen{URL: "https://x/" + key, Key: key, Kind: kindPage, Status: pageRead, Facts: true}
}

func failedPage(key string, http int, code string) seen {
	s := seen{URL: "https://x/" + key, Key: key, Kind: kindPage, Status: pageFailed, ErrorCode: &code}
	if http != 0 {
		s.HTTPStatus = &http
	}
	return s
}

func notRead(key string) seen {
	return seen{URL: "https://x/" + key, Key: key, Kind: kindPage, Status: pageNotRead}
}

// snap builds a report from its pages and findings given as check, key, check, key, …
func snap(all bool, rows []seen, findings ...string) snapshot {
	s := snapshot{AllRead: all, Rows: rows}
	for i := 0; i < len(findings); i += 2 {
		s.Findings = append(s.Findings, Finding{Check: findings[i]})
		s.Keys = append(s.Keys, findings[i+1])
	}
	return s
}

func TestCompareFindings(t *testing.T) {
	a, b := readPage("a"), readPage("b")
	robots := "robots_disallowed"
	blocked := notRead("a")
	blocked.ErrorCode = &robots
	moved := a
	moved.Status = pageRedirect
	rows := func(r ...seen) []seen { return r }
	for name, c := range map[string]struct {
		before, now snapshot
		want        string // the only change; "" = none
	}{
		"same finding":                   {snap(true, rows(a), "title_missing", "a"), snap(true, rows(a), "title_missing", "a"), ""},
		"fixed":                          {snap(true, rows(a), "title_missing", "a"), snap(true, rows(a)), changeFixed},
		"appeared":                       {snap(true, rows(a)), snap(true, rows(a), "title_missing", "a"), changeNew},
		"on a new page":                  {snap(true, rows(a)), snap(true, rows(a, b), "title_missing", "b"), changeNew},
		"on a page beyond the old limit": {snap(false, rows(a)), snap(true, rows(a, b), "title_missing", "b"), changeFirst},
		"page listed but not read before": {snap(false, rows(a, notRead("b"))), snap(true, rows(a, b), "title_missing", "b"),
			changeFirst},
		"page gone":                  {snap(true, rows(a, b), "title_missing", "b"), snap(true, rows(a)), changeFixed},
		"page beyond the new limit":  {snap(true, rows(a, b), "title_missing", "b"), snap(false, rows(a)), changeUnknown},
		"page not reachable now":     {snap(true, rows(a, b), "title_missing", "b"), snap(true, rows(a, failedPage("b", 0, "timeout"))), changeUnknown},
		"page broken now":            {snap(true, rows(b), "title_missing", "b"), snap(true, rows(failedPage("b", 404, "x"))), changeUnknown},
		"page redirects now":         {snap(true, rows(a), "title_missing", "a"), snap(true, rows(moved)), changeFixed},
		"broken page repaired":       {snap(true, rows(failedPage("a", 404, "x")), "broken_page", "a"), snap(true, rows(a)), changeFixed},
		"broken page refuses now":    {snap(true, rows(failedPage("a", 404, "x")), "broken_page", "a"), snap(true, rows(failedPage("a", 403, "x"))), changeUnknown},
		"page broke":                 {snap(true, rows(a)), snap(true, rows(failedPage("a", 500, "x")), "broken_page", "a"), changeNew},
		"broke, was not checked":     {snap(true, rows(failedPage("a", 0, "timeout"))), snap(true, rows(failedPage("a", 500, "x")), "broken_page", "a"), changeFirst},
		"loop ended":                 {snap(true, rows(failedPage("a", 0, "redirect_loop")), "redirect_loop", "a"), snap(true, rows(a)), changeFixed},
		"robots.txt blocks now":      {snap(true, rows(a)), snap(true, rows(blocked), "robots_blocked", "a"), changeNew},
		"robots.txt allows now":      {snap(true, rows(blocked), "robots_blocked", "a"), snap(true, rows(a)), changeFixed},
		"answers again":              {snap(true, rows(failedPage("a", 403, "x")), "not_checked", "a"), snap(true, rows(a)), changeFixed},
		"page behind an unread page": {snap(true, rows(a, b), "title_missing", "b"), snap(true, rows(failedPage("a", 0, "timeout"))), changeUnknown},
		"duplicate, other one unread": {snap(true, rows(a, b), "title_duplicate", "a"), snap(false, rows(a, notRead("b"))),
			changeUnknown},
		"duplicate fixed": {snap(true, rows(a, b), "title_duplicate", "a"), snap(true, rows(a, b)), changeFixed},
		"sitemap added":   {snap(true, rows(a), "sitemap_missing", ""), snap(true, rows(a)), changeFixed},
		"sitemap unknown": {snap(true, rows(a), "sitemap_missing", ""), snap(false, rows(a, seen{Kind: kindSitemap, Status: pageNotRead})), changeUnknown},
		"http unknown":    {snap(true, rows(a), "http_not_redirected", ""), snap(false, rows(a, seen{Kind: kindProbe, Status: pageNotRead})), changeUnknown},
		"http redirected": {snap(true, rows(a), "http_not_redirected", ""), snap(true, rows(a, seen{Kind: kindProbe, Status: pageRead})), changeFixed},
		"certificate renewed": {snap(true, rows(a), "certificate_expiring", ""),
			snap(true, rows(seen{Key: "a", Kind: kindPage, Status: pageRead, Facts: true, Certificate: true})), changeFixed},
		"certificate not seen": {snap(true, rows(a), "certificate_expiring", ""), snap(true, rows(a)), changeUnknown},
	} {
		got := compare(c.before, c.now)
		total := 0
		for k, v := range got.Findings {
			total += v.Count
			if len(v.Findings) != v.Count || (v.Count > 0 && k != c.want) {
				t.Errorf("%s: %s %+v, want %q", name, k, v.Findings, c.want)
			}
		}
		if want := map[bool]int{true: 0, false: 1}[c.want == ""]; total != want {
			t.Errorf("%s: %d changes, want %d", name, total, want)
		}
	}
	if c := compare(snap(true, rows(a), "title_missing", "a"), snap(true, rows(a), "title_missing", "a")); c.Unchanged != 1 {
		t.Errorf("unchanged: %d", c.Unchanged)
	}
}

func TestComparePages(t *testing.T) {
	a, b, c := readPage("a"), readPage("b"), readPage("c")
	got := compare(snap(true, []seen{a, b}), snap(true, []seen{a, c, notRead("d")}))
	if got.AddedPages.Count != 1 || got.AddedPages.URLs[0] != c.URL || got.RemovedPages.Count != 1 || got.RemovedPages.URLs[0] != b.URL {
		t.Errorf("pages: %+v %+v", got.AddedPages, got.RemovedPages)
	}
	// The old report stopped at its limit: which pages are new is unknown, which are gone is not.
	if got = compare(snap(false, []seen{a, b}), snap(true, []seen{a, c})); got.AddedPages != nil || got.RemovedPages == nil {
		t.Errorf("partial report: %+v %+v", got.AddedPages, got.RemovedPages)
	}
}

func TestCompareListsAreBounded(t *testing.T) {
	var rows []seen
	var fs []string
	for i := range maxListed + 5 {
		rows = append(rows, readPage(fmt.Sprint(i)))
		fs = append(fs, "title_missing", fmt.Sprint(i))
	}
	c := compare(snap(true, nil), snap(true, rows, fs...))
	if n := c.Findings[changeNew]; n.Count != maxListed+5 || len(n.Findings) != maxListed {
		t.Errorf("findings: %d listed, count %d", len(n.Findings), n.Count)
	}
	if c.AddedPages.Count != maxListed+5 || len(c.AddedPages.URLs) != maxListed {
		t.Errorf("pages: %d listed, count %d", len(c.AddedPages.URLs), c.AddedPages.Count)
	}
}

func TestMetrics(t *testing.T) {
	var none *Metrics
	none.start()
	none.ended(endAllRead)
	none.step(nil)
	none.took(time.Second)

	m := NewMetrics(prometheus.NewRegistry())
	m.start()
	m.ended(endCancelled)
	m.step(nil)
	m.step(errors.New("x"))
	m.step(errors.New("x"))
	for want, got := range map[float64]float64{
		1: testutil.ToFloat64(m.endedTotal.WithLabelValues(endCancelled)),
		2: testutil.ToFloat64(m.steps.WithLabelValues("error")),
		0: testutil.ToFloat64(m.endedTotal.WithLabelValues(endPageLimit)),
	} {
		if got != want {
			t.Errorf("got %v, want %v", got, want)
		}
	}
}
