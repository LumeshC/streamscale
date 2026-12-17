package sites

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// A comparison never claims more than both reports saw: a finding is only "resolved" if this report
// looked at the place where it was, and only "new" if the previous report had looked there too.
const (
	changeNew     = "new"               // was not there when the previous report looked
	changeFirst   = "first_checked"     // the previous report did not look there
	changeFixed   = "resolved"          // this report looked, and it is gone
	changeUnknown = "not_checked_again" // this report did not look there
)

// maxListed bounds each list of a comparison; the counts are always complete.
const maxListed = 200

// Change is a finding that only one of the two reports has.
type Change struct {
	Check
	URL *string `json:"url"` // nil: the website as a whole
}

// Changes are the findings of one kind of change.
type Changes struct {
	Count    int      `json:"count"`
	Findings []Change `json:"findings"` // the first maxListed
}

// PageChanges are pages only one of the two reports found. Nil: the other report did not see the
// whole website, so nothing can be said.
type PageChanges struct {
	Count int      `json:"count"`
	URLs  []string `json:"urls"` // the first maxListed
}

// Comparison is what changed since the previous report.
type Comparison struct {
	Findings     map[string]*Changes
	Unchanged    int
	AddedPages   *PageChanges
	RemovedPages *PageChanges
}

// seen is what a report knows about one address.
type seen struct {
	URL, Key, Kind, Status string
	HTTPStatus             *int
	ErrorCode              *string
	Facts, Certificate     bool
	Insights               bool // the facts of Phase 15.1 are there
	Phone, Desktop         bool // measured completely (rows of kind browser)
}

// snapshot is an ended report as the comparison needs it.
type snapshot struct {
	AllRead  bool // every address was read, none was left out
	Rows     []seen
	Findings []Finding // URL nil: the website as a whole
	Keys     []string  // the address of each finding; "" for the website
	Contact  string    // what is known about these, see contactState
	Privacy  string
}

// answered reports whether the report learned what visitors get at this address.
func (s seen) answered() bool {
	switch s.Status {
	case pageRead, pageRedirect, pageExternal:
		return true
	case pageFailed:
		return (s.HTTPStatus != nil && broken(*s.HTTPStatus)) || s.looped()
	}
	return false
}

func (s seen) looped() bool {
	return s.ErrorCode != nil && (*s.ErrorCode == "redirect_loop" || *s.ErrorCode == "too_many_redirects")
}

func (s seen) blocked() bool {
	return s.Status == pageNotRead && s.ErrorCode != nil && *s.ErrorCode == "robots_disallowed"
}

// looked reports whether the check had what it needs at this address.
func (s seen) looked(check string) bool {
	switch check {
	case "broken_page", "redirect_loop", "redirect_chain":
		return s.answered()
	case "not_checked", "robots_blocked", "certificate_invalid":
		return s.answered() || s.Status == pageFailed || s.blocked()
	case "text_thin", "share_image_missing":
		return s.Insights
	}
	return s.answered() && s.Status != pageFailed // a redirect has no content of its own to judge
}

// view answers questions about one of the two reports.
type view struct {
	pages    map[string]seen
	complete bool // an address that is missing here does not exist on the website
	website  map[string]bool
	measured map[string]seen // by the key of the page
}

func newView(s, other snapshot) view {
	v := view{pages: map[string]seen{}, website: map[string]bool{}, measured: map[string]seen{}}
	sitemapUnknown, checked := false, false
	for _, r := range s.Rows {
		switch r.Kind {
		case kindSitemap:
			sitemapUnknown = sitemapUnknown || r.Status == pageNotRead || (r.Status == pageFailed && r.HTTPStatus == nil)
		case kindProbe:
			v.website["http_not_redirected"] = r.Status != pageNotRead
		case kindBrowser:
			v.measured[r.Key] = r
		default:
			if old, ok := v.pages[r.Key]; !ok || old.Kind != kindPage {
				v.pages[r.Key] = r
			}
			checked = checked || r.Facts
			if r.Certificate {
				v.website["certificate_expiring"] = true
			}
		}
	}
	v.website["sitemap_missing"] = checked && !sitemapUnknown
	v.website["contact_missing"] = s.Contact != "" && s.Contact != itemUnknown
	v.website["privacy_missing"] = s.Privacy != "" && s.Privacy != itemUnknown
	// A page that the other report could read and this one could not may link to the missing ones.
	v.complete = s.AllRead
	for _, r := range other.Rows {
		if mine, ok := v.pages[r.Key]; ok && r.Kind == kindPage && r.answered() && !mine.answered() && mine.Kind == kindPage {
			v.complete = false
		}
	}
	return v
}

// looked reports whether the report would have made this finding, had there been a reason.
func (v view) looked(check, key string) bool {
	if key == "" {
		return v.website[check]
	}
	p, ok := v.pages[key]
	if !ok {
		return v.complete // the page does not exist there
	}
	switch m := v.measured[key]; check {
	case "phone_slow", "phone_overflow":
		return m.Phone
	case "desktop_slow":
		return m.Desktop
	case "layout_shift", "page_heavy", "files_missing", "script_errors":
		return m.Phone && m.Desktop
	}
	if check == "title_duplicate" || check == "description_duplicate" {
		return v.complete && p.looked(check) // the other page with the same text may be one that was not read
	}
	return p.looked(check)
}

// compare returns what changed from the report before to the report now.
func compare(before, now snapshot) Comparison {
	old, cur := newView(before, now), newView(now, before)
	c := Comparison{Findings: map[string]*Changes{}}
	for _, k := range []string{changeNew, changeFirst, changeFixed, changeUnknown} {
		c.Findings[k] = &Changes{Findings: []Change{}}
	}
	type place struct{ check, key string }
	places := func(s snapshot) map[place]bool {
		m := map[place]bool{}
		for i, f := range s.Findings {
			m[place{f.Check, s.Keys[i]}] = true
		}
		return m
	}
	was, is := places(before), places(now)
	note := func(change string, f Finding) {
		l := c.Findings[change]
		if l.Count++; len(l.Findings) < maxListed {
			l.Findings = append(l.Findings, Change{checkByID[f.Check], f.URL})
		}
	}
	for i, f := range now.Findings {
		key := now.Keys[i]
		switch {
		case was[place{f.Check, key}]:
			c.Unchanged++
		case old.looked(f.Check, key):
			note(changeNew, f)
		default:
			note(changeFirst, f)
		}
	}
	for i, f := range before.Findings {
		key := before.Keys[i]
		switch {
		case is[place{f.Check, key}]:
		case cur.looked(f.Check, key):
			note(changeFixed, f)
		default:
			note(changeUnknown, f)
		}
	}
	// Pages that visitors could open in one report and that the other does not know at all.
	only := func(a snapshot, b view) *PageChanges {
		if !b.complete {
			return nil
		}
		p := &PageChanges{URLs: []string{}}
		for _, r := range a.Rows {
			if _, ok := b.pages[r.Key]; ok || r.Kind != kindPage || r.Status != pageRead {
				continue
			}
			if p.Count++; len(p.URLs) < maxListed {
				p.URLs = append(p.URLs, r.URL)
			}
		}
		return p
	}
	c.AddedPages, c.RemovedPages = only(now, old), only(before, cur)
	return c
}

// Compare compares an ended report with the last completed one before it. Reports that were
// cancelled or failed are passed over, and so are those of another host (the website has moved:
// none of its addresses could be matched). previous is nil if there is none.
func (p *Postgres) Compare(ctx context.Context, owner, id string) (current, previous *Report, c Comparison, err error) {
	if current, err = p.GetReport(ctx, owner, id); err != nil {
		return nil, nil, c, err
	}
	if current.Status == reportRunning {
		return nil, nil, c, ErrReportRunning
	}
	var prev string
	err = p.pool.QueryRow(ctx, `SELECT report_id::text FROM site_reports
		WHERE site_id = $1 AND owner = $2 AND host = $3 AND status = 'completed' AND created_at < $4
		ORDER BY created_at DESC LIMIT 1`, current.SiteID, owner, current.Host, current.CreatedAt).Scan(&prev)
	if errors.Is(err, pgx.ErrNoRows) {
		return current, nil, c, nil
	}
	if err != nil {
		return nil, nil, c, err
	}
	// Ended reports never change, so reading them one after the other is safe.
	if previous, err = p.GetReport(ctx, owner, prev); errors.Is(err, ErrNotFound) {
		return current, nil, c, nil // replaced by a newer report just now
	} else if err != nil {
		return nil, nil, c, err
	}
	before, err := p.snapshot(ctx, previous)
	if err != nil {
		return nil, nil, c, err
	}
	now, err := p.snapshot(ctx, current)
	if err != nil {
		return nil, nil, c, err
	}
	return current, previous, compare(before, now), nil
}

func (p *Postgres) snapshot(ctx context.Context, r *Report) (snapshot, error) {
	s := snapshot{AllRead: r.EndReason != nil && *r.EndReason == endAllRead && !r.Truncated}
	if r.Summary != nil && r.Summary.Customers != nil {
		s.Contact, s.Privacy = contactState(r.Summary.Customers), privacyState(r.Summary.Customers)
	}
	rows, err := p.pool.Query(ctx, `SELECT url, url_key, kind, status, http_status, error_code, facts IS NOT NULL,
			COALESCE(facts ? 'tls_expires_at', false), COALESCE(facts ? 'customer', false),
			COALESCE(facts->'browser'->'phone' @> '{"incomplete": false}' AND NOT facts->'browser'->'phone' ? 'error_code', false),
			COALESCE(facts->'browser'->'desktop' @> '{"incomplete": false}' AND NOT facts->'browser'->'desktop' ? 'error_code', false)
		FROM site_report_pages WHERE report_id = $1 ORDER BY page_id`, r.ID)
	if err != nil {
		return s, err
	}
	s.Rows, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (seen, error) {
		var g seen
		err := row.Scan(&g.URL, &g.Key, &g.Kind, &g.Status, &g.HTTPStatus, &g.ErrorCode, &g.Facts, &g.Certificate,
			&g.Insights, &g.Phone, &g.Desktop)
		return g, err
	})
	if err != nil {
		return s, fmt.Errorf("load pages to compare: %w", err)
	}
	rows, err = p.pool.Query(ctx, `SELECT f.check_id, f.severity, g.url, COALESCE(g.url_key, '')
		FROM site_report_findings f LEFT JOIN site_report_pages g ON g.page_id = f.page_id
		WHERE f.report_id = $1
		ORDER BY array_position(ARRAY['problem', 'warning', 'info'], f.severity), f.finding_id`, r.ID) // a cut list keeps the problems
	if err != nil {
		return s, err
	}
	s.Findings, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (Finding, error) {
		var f Finding
		var key string
		err := row.Scan(&f.Check, &f.Severity, &f.URL, &key)
		s.Keys = append(s.Keys, key)
		return f, err
	})
	if err != nil {
		return s, fmt.Errorf("load findings to compare: %w", err)
	}
	return s, nil
}
