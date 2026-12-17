package sites

import (
	"encoding/json"
	"slices"
	"testing"
)

func insightFacts(words int, c customerFacts) *facts {
	f := goodFacts()
	f.Words, f.Customer, f.Share = &words, &c, &shareFacts{Image: true}
	return f
}

func measuredRow(t *testing.T, id int64, raw string, b map[string]*Measurement) auditRow {
	r := auditPage(t, id, raw, &facts{Browser: b})
	r.Kind = kindBrowser
	return r
}

func states(items []CustomerItem) map[string]string {
	m := map[string]string{}
	for _, it := range items {
		m[it.Item] = it.State
	}
	return m
}

func TestSpeedIsJudgedByDevice(t *testing.T) {
	page := auditPage(t, 1, "https://example.com/", goodFacts())
	sm := auditRow{ID: 2, Kind: kindSitemap, Status: pageRead}
	noViewport := page
	f := *page.Facts
	f.Viewport = false
	noViewport.Facts = &f
	good := &Measurement{LCP: p[int64](2500), CLS: p(0.1), Bytes: p[int64](5_000_000), ContentWidth: p[int64](412), ScreenWidth: p[int64](412)}
	failed := &Measurement{ErrorCode: p("render_timeout"), LCP: p[int64](9999)}
	for name, c := range map[string]struct {
		page           auditRow
		phone, desktop *Measurement
		want           []string
	}{
		"at the limits":      {page, good, good, nil},
		"phone slow":         {page, &Measurement{LCP: p[int64](2501)}, good, []string{"phone_slow"}},
		"desktop slow":       {page, good, &Measurement{LCP: p[int64](4000)}, []string{"desktop_slow"}},
		"our limits":         {page, &Measurement{LCP: p[int64](9000), Incomplete: true}, good, nil},
		"one device failed":  {page, failed, good, nil},
		"nothing measured":   {page, &Measurement{}, &Measurement{}, nil},
		"moves":              {page, good, &Measurement{CLS: p(0.3)}, []string{"layout_shift"}},
		"moves on both":      {page, &Measurement{CLS: p(0.3)}, &Measurement{CLS: p(0.2)}, []string{"layout_shift"}},
		"heavy":              {page, &Measurement{Bytes: p[int64](5_000_001)}, good, []string{"page_heavy"}},
		"files and scripts":  {page, &Measurement{MissingFiles: 1, ScriptErrors: 2}, good, []string{"files_missing", "script_errors"}},
		"too wide":           {page, &Measurement{ContentWidth: p[int64](900), ScreenWidth: p[int64](412)}, good, []string{"phone_overflow"}},
		"desktop is no risk": {page, good, &Measurement{ContentWidth: p[int64](9000), ScreenWidth: p[int64](1350)}, nil},
		"no viewport tag":    {noViewport, &Measurement{ContentWidth: p[int64](980), ScreenWidth: p[int64](412)}, good, []string{"viewport_missing"}},
	} {
		fs, sum := audit(policy, []auditRow{c.page, sm, measuredRow(t, 9, "https://example.com/",
			map[string]*Measurement{devicePhone: c.phone, deviceDesktop: c.desktop})}, now)
		var got []string
		for _, x := range fs {
			got = append(got, x.Check)
			if x.PageID != 1 {
				t.Errorf("%s: finding belongs to row %d, not to the page", name, x.PageID)
			}
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
		if len(sum.Speed) != 1 || sum.Speed[0].Phone != c.phone || *sum.Speed[0].Title != "T" || sum.CheckedPages != 1 {
			t.Errorf("%s: summary %+v", name, sum)
		}
	}
}

func TestFailedMeasurementIsListedNotFound(t *testing.T) {
	failed := measuredRow(t, 9, "https://example.com/", nil)
	failed.Status, failed.Facts, failed.ErrorCode = pageFailed, nil, p("render_failed")
	cancelled := measuredRow(t, 10, "https://example.com/a", nil)
	cancelled.Status, cancelled.Facts = pageNotRead, nil
	fs, sum := audit(policy, []auditRow{auditPage(t, 1, "https://example.com/", goodFacts()), auditPage(t, 3, "https://example.com/a", goodFacts()),
		{ID: 2, Kind: kindSitemap, Status: pageRead}, failed, cancelled}, now)
	if m := found4(fs); len(m["title_duplicate"]) != 2 || len(m) != 2 { // the two pages share title and description
		t.Errorf("findings %v", m)
	}
	if len(sum.Speed) != 1 || *sum.Speed[0].ErrorCode != "render_failed" || sum.Speed[0].Phone != nil {
		t.Errorf("speed %+v", sum.Speed)
	}
}

func TestCustomersAreNotGuessed(t *testing.T) {
	sm := auditRow{ID: 8, Kind: kindSitemap, Status: pageRead}
	start := func(f *facts) auditRow {
		r := auditPage(t, 1, "https://example.com/", f)
		r.Depth = p(0)
		return r
	}
	en, sv := p("en"), p("sv")
	for name, c := range map[string]struct {
		f                *facts
		phone, hours     string
		contact, privacy bool // missing
	}{
		"nothing there":        {insightFacts(99, customerFacts{WordsKnown: true, Language: en}), itemNotFound, itemNotFound, true, true},
		"unknown language":     {insightFacts(99, customerFacts{Language: sv}), itemNotFound, itemUnknown, false, false},
		"number, other tongue": {insightFacts(99, customerFacts{Language: sv, Has: []string{"phone"}}), itemFound, itemUnknown, false, false},
		"only a contact page": {insightFacts(99, customerFacts{WordsKnown: true, Links: map[string]string{"contact": "https://example.com/c",
			"privacy": "https://legal.example/p"}}), itemNotFound, itemNotFound, false, false},
	} {
		fs, sum := audit(policy, []auditRow{start(c.f), sm}, now)
		m, st := found4(fs), states(sum.Customers)
		if st["phone"] != c.phone || st["hours"] != c.hours || (m["contact_missing"] != nil) != c.contact || (m["privacy_missing"] != nil) != c.privacy {
			t.Errorf("%s: %v %v", name, st, m)
		}
		if sum.Profile == nil || sum.Profile.URL != "https://example.com/" || *sum.Profile.Title != "T" {
			t.Errorf("%s: profile %+v", name, sum.Profile)
		}
	}
	// Pages read by an older worker: nothing is claimed.
	fs, sum := audit(policy, []auditRow{start(goodFacts()), sm}, now)
	if len(fs) != 0 || sum.Customers != nil || sum.Profile != nil {
		t.Errorf("older worker: %v %+v", fs, sum)
	}
}

func TestThinTextAndShareImage(t *testing.T) {
	sm := auditRow{ID: 8, Kind: kindSitemap, Status: pageRead}
	ok := customerFacts{Has: []string{"phone"}, Links: map[string]string{"privacy": "https://example.com/p"}}
	for words, want := range map[int]int{49: 1, 50: 0} {
		fs, _ := audit(policy, []auditRow{auditPage(t, 1, "https://example.com/", insightFacts(words, ok)), sm}, now)
		if len(fs) != want {
			t.Errorf("%d words: %v", words, fs)
		}
	}
	hidden := insightFacts(1, ok)
	hidden.NoIndex, hidden.Share = true, &shareFacts{}
	fs, _ := audit(policy, []auditRow{auditPage(t, 1, "https://example.com/", hidden), sm}, now)
	if m := found4(fs); len(m) != 1 || m["noindex"] == nil {
		t.Errorf("page that wants to stay out: %v", m)
	}
}

func TestCompareWithAReportThatDidNotLook(t *testing.T) {
	a := readPage("example.com/")
	a.Insights = true
	m := seen{Key: "example.com/", Kind: kindBrowser, Status: pageRead, Phone: true, Desktop: true}
	half := m
	half.Desktop = false
	const key = "example.com/"
	checks := []string{"phone_slow", key, "desktop_slow", key, "layout_shift", key, "text_thin", key, "contact_missing", ""}
	now := snap(true, []seen{a, m}, checks...)
	now.Contact, now.Privacy = itemNotFound, itemFound
	old := snap(true, []seen{readPage("example.com/")})
	if c := compare(old, now); c.Findings[changeFirst].Count != 5 || c.Findings[changeNew].Count != 0 {
		t.Errorf("before Phase 15: %+v", c.Findings)
	}
	looked := snap(true, []seen{a, half})
	looked.Contact = itemFound
	c := compare(looked, now)
	if c.Findings[changeNew].Count != 3 || c.Findings[changeFirst].Count != 2 { // desktop and the shift need both devices
		t.Errorf("phone only: new %+v first %+v", c.Findings[changeNew], c.Findings[changeFirst])
	}
	if c := compare(now, looked); c.Findings[changeFixed].Count != 3 || c.Findings[changeUnknown].Count != 2 {
		t.Errorf("resolved: %+v unknown %+v", c.Findings[changeFixed], c.Findings[changeUnknown])
	}
}

func TestMeasurementDecodesWhatTheWorkerStores(t *testing.T) {
	var f facts
	raw := `{"browser":{"phone":{"lcp_ms":2400,"cls":0.0,"bytes":5,"incomplete":false,"bytes_by_type":{"image":5},
		"largest_files":[{"url":"https://a.b/c","type":"image","bytes":5}],"missing_examples":[{"url":"https://a.b/d","http_status":404}]},
		"desktop":{"error_code":"render_timeout"}}}`
	if err := json.Unmarshal([]byte(raw), &f); err != nil {
		t.Fatal(err)
	}
	if ph := f.Browser[devicePhone]; *ph.LCP != 2400 || ph.TTFB != nil || ph.LargestFiles[0].Bytes != 5 || *f.Browser[deviceDesktop].ErrorCode != "render_timeout" {
		t.Errorf("%+v", f.Browser)
	}
}
