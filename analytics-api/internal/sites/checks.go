package sites

import (
	"cmp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/LumeshC/streamscale/pkg/netguard"
)

// facts are what the worker recorded about a page (connectors/audit.py and worker.py), plus the
// links to other websites counted here. Pages expose them as they are.
type facts struct {
	Title            *string           `json:"title,omitempty"`
	Description      *string           `json:"description,omitempty"`
	Canonical        *string           `json:"canonical,omitempty"`
	NoIndex          bool              `json:"noindex"`
	Lang             bool              `json:"lang"`
	Viewport         bool              `json:"viewport"`
	H1               int               `json:"h1"`
	Images           int               `json:"images"`
	ImagesWithoutAlt int               `json:"images_without_alt"`
	InsecureContent  int               `json:"insecure_content"`
	InsecureExamples []string          `json:"insecure_examples,omitempty"`
	MetaCSP          bool              `json:"meta_csp,omitempty"`
	MetaReferrer     bool              `json:"meta_referrer,omitempty"`
	Headers          map[string]string `json:"headers,omitempty"`
	TLSExpiresAt     *int64            `json:"tls_expires_at,omitempty"`
	Redirects        int               `json:"redirects"`
	Bytes            int64             `json:"bytes"`
	ExternalLinks    int               `json:"external_links"`

	// Phase 15.1; nil if an older worker read the page.
	Words    *int                    `json:"words,omitempty"`
	Customer *customerFacts          `json:"customer,omitempty"`
	Share    *shareFacts             `json:"share,omitempty"`
	Browser  map[string]*Measurement `json:"browser,omitempty"` // by device; only in rows of kind browser

	// Phase 15.3: the first main heading and the first words of the text, e-mail addresses and telephone numbers masked.
	Heading *string `json:"heading,omitempty"`
	Lead    *string `json:"lead,omitempty"`
}

// Severities: a problem hurts visitors now; a warning should be fixed; info is worth knowing.
const (
	sevProblem = "problem"
	sevWarning = "warning"
	sevInfo    = "info"
)

// Check describes one kind of finding.
type Check struct {
	ID       string `json:"check"`
	Group    string `json:"group"`
	Severity string `json:"severity"`
	Title    string `json:"title"`
}

// checks are all kinds of findings, in the order they are reported.
var checks = []Check{
	{"broken_page", "links", sevProblem, "Page answers with an error"},
	{"redirect_loop", "links", sevProblem, "Redirects never end"},
	{"redirect_chain", "links", sevWarning, "Several redirects in a row"},
	{"not_checked", "links", sevInfo, "Page could not be read and was not checked"},

	{"phone_slow", "speed", sevWarning, "Main content appears late on a phone"},
	{"desktop_slow", "speed", sevWarning, "Main content appears late on a computer"},
	{"layout_shift", "speed", sevWarning, "Content moves while the page loads"},
	{"page_heavy", "speed", sevWarning, "Page loads more than 5 MB"},
	{"files_missing", "speed", sevWarning, "Files of the page are missing"},
	{"script_errors", "speed", sevInfo, "Scripts stop with an error"},

	{"contact_missing", "customers", sevWarning, "No way to get in touch found"},
	{"privacy_missing", "customers", sevWarning, "No privacy policy found"},

	{"title_missing", "search", sevProblem, "Title missing"},
	{"title_duplicate", "search", sevWarning, "Title used by several pages"},
	{"title_long", "search", sevInfo, "Title longer than 60 characters"},
	{"description_missing", "search", sevWarning, "Description missing"},
	{"description_duplicate", "search", sevWarning, "Description used by several pages"},
	{"heading_missing", "search", sevWarning, "No main heading (h1)"},
	{"heading_multiple", "search", sevInfo, "Several main headings (h1)"},
	{"text_thin", "search", sevInfo, "Fewer than 50 words of text"},
	{"noindex", "search", sevWarning, "Page asks search engines to leave it out"},
	{"canonical_elsewhere", "search", sevInfo, "Canonical address points to another page"},
	{"share_image_missing", "search", sevInfo, "No image for shared links"},
	{"robots_blocked", "search", sevInfo, "Page blocked by robots.txt"},
	{"sitemap_missing", "search", sevWarning, "No sitemap found"},

	{"image_alt_missing", "accessibility", sevWarning, "Images without an alt attribute"},
	{"language_missing", "accessibility", sevWarning, "Page language not declared"},
	{"viewport_missing", "mobile", sevWarning, "Viewport tag missing"},
	{"phone_overflow", "mobile", sevWarning, "Page is wider than a phone's screen"},

	{"no_https", "security", sevProblem, "Page is not encrypted (HTTP)"},
	{"http_not_redirected", "security", sevProblem, "HTTP address does not lead to HTTPS"},
	{"insecure_content", "security", sevProblem, "Encrypted page loads unencrypted content"},
	{"certificate_invalid", "security", sevProblem, "Browsers warn visitors: the certificate is not valid"},
	{"certificate_expiring", "security", sevProblem, "Certificate expires within 30 days"},
	{"hsts_missing", "security", sevWarning, "Strict-Transport-Security header missing"},
	{"csp_missing", "security", sevInfo, "Content-Security-Policy missing"},
	{"nosniff_missing", "security", sevWarning, "X-Content-Type-Options header missing"},
	{"referrer_policy_missing", "security", sevInfo, "Referrer-Policy missing"},
}

var checkByID = func() map[string]Check {
	m := map[string]Check{}
	for _, c := range checks {
		m[c.ID] = c
	}
	return m
}()

const (
	maxTitle       = 60 // characters
	certificateEnd = 30 * 24 * time.Hour
	maxExamples    = 5
	maxLinkedFrom  = 10
)

// auditRow is an address of an ended report as the checks need it.
type auditRow struct {
	ID         int64
	URL        string
	Key        string
	Kind       string
	Depth      *int
	Status     string
	HTTPStatus *int
	FinalURL   *string
	FetchMS    *int
	ErrorCode  *string
	Redirects  *int
	LinksIn    int
	LinkedFrom []int64
	Facts      *facts
}

// Title is the page's title as far as it was read.
func (r auditRow) Title() *string {
	if r.Facts == nil {
		return nil
	}
	return r.Facts.Title
}

// finding is one result of a check. PageID 0: the website as a whole.
type finding struct {
	Check   string
	PageID  int64
	Details map[string]any
}

// Summary is what a report says at a glance.
type Summary struct {
	CheckedPages  int            `json:"checked_pages"`
	Severities    map[string]int `json:"severities"` // findings by severity
	Checks        []CheckCount   `json:"checks"`     // only checks that found something
	ResponseMS    *Stats         `json:"response_ms"`
	PageBytes     *Stats         `json:"page_bytes"`
	ExternalLinks int            `json:"external_links"`

	// Phase 15.1; null in older reports.
	Speed     []SpeedPage    `json:"speed"`     // empty if nothing was measured
	Customers []CustomerItem `json:"customers"` // null if it was not looked for
	Profile   *Profile       `json:"profile"`
}

// CheckCount is a check with the number of its findings.
type CheckCount struct {
	Check
	Count int `json:"count"`
}

// Stats describe a measurement over the checked pages.
type Stats struct {
	Median int64  `json:"median"`
	P95    int64  `json:"p95"`
	Max    int64  `json:"max"`
	MaxURL string `json:"max_url"`
}

// audit runs all checks over an ended report. Only pages that were read are judged by their content;
// what could not be read is reported as not checked, never as fine or broken.
func audit(policy netguard.Policy, rows []auditRow, now time.Time) ([]finding, Summary) {
	var out []finding
	add := func(check string, page int64, details map[string]any) {
		out = append(out, finding{check, page, details})
	}
	urls, pages := map[int64]string{}, map[string]auditRow{}
	for _, r := range rows {
		urls[r.ID] = r.URL
		if r.Kind == kindPage {
			pages[r.Key] = r
		}
	}
	linked := func(r auditRow, d map[string]any) map[string]any {
		from := []string{}
		for _, id := range r.LinkedFrom {
			if u, ok := urls[id]; ok {
				from = append(from, u)
			}
		}
		d["links_in"], d["linked_from"] = r.LinksIn, from
		return d
	}

	sum := Summary{Severities: map[string]int{sevProblem: 0, sevWarning: 0, sevInfo: 0}, Checks: []CheckCount{}, Speed: []SpeedPage{}}
	var read []auditRow
	titles, descriptions := map[string][]auditRow{}, map[string][]auditRow{}
	var ms, size []measure
	var certificate *int64
	sitemapFound, sitemapUnknown := false, false
	for _, r := range rows {
		switch r.Kind {
		case kindSitemap:
			sitemapFound = sitemapFound || r.Status == pageRead
			sitemapUnknown = sitemapUnknown || r.Status == pageNotRead || (r.Status == pageFailed && r.HTTPStatus == nil)
			continue
		case kindProbe:
			if r.Status == pageRead && r.FinalURL != nil && strings.HasPrefix(*r.FinalURL, "http://") {
				add("http_not_redirected", 0, map[string]any{"url": r.URL})
			}
			continue
		case kindBrowser:
			if page, ok := pages[r.Key]; ok && (r.Status == pageRead || r.Status == pageFailed) {
				sp := SpeedPage{URL: r.URL, Title: page.Title(), ErrorCode: r.ErrorCode}
				if r.Facts != nil {
					sp.Phone, sp.Desktop = r.Facts.Browser[devicePhone], r.Facts.Browser[deviceDesktop]
					speedFindings(page, r.Facts.Browser, add)
				}
				sum.Speed = append(sum.Speed, sp)
			}
			continue
		case kindPage:
		default:
			continue
		}

		if r.Redirects != nil && *r.Redirects > 1 {
			add("redirect_chain", r.ID, linked(r, map[string]any{"redirects": *r.Redirects, "final_url": r.FinalURL}))
		}
		if r.Status == pageFailed {
			code := ""
			if r.ErrorCode != nil {
				code = *r.ErrorCode
			}
			switch {
			case code == "redirect_loop" || code == "too_many_redirects":
				add("redirect_loop", r.ID, linked(r, map[string]any{"error_code": code}))
			case code == "certificate_expired" || code == "certificate_wrong_host":
				add("certificate_invalid", r.ID, linked(r, map[string]any{"error_code": code}))
			case r.HTTPStatus != nil && broken(*r.HTTPStatus):
				add("broken_page", r.ID, linked(r, map[string]any{"http_status": *r.HTTPStatus}))
			default:
				add("not_checked", r.ID, linked(r, map[string]any{"error_code": code, "http_status": r.HTTPStatus}))
			}
			continue
		}
		if r.Status == pageNotRead && r.ErrorCode != nil && *r.ErrorCode == "robots_disallowed" {
			add("robots_blocked", r.ID, linked(r, map[string]any{}))
			continue
		}
		if r.Status != pageRead || r.Facts == nil {
			continue
		}

		f := r.Facts
		sum.CheckedPages++
		read = append(read, r)
		sum.ExternalLinks += f.ExternalLinks
		if r.FetchMS != nil {
			ms = append(ms, measure{int64(*r.FetchMS), r.URL})
		}
		size = append(size, measure{f.Bytes, r.URL})
		elsewhere := false
		if f.Canonical != nil {
			if c, err := parseAddress(policy, *f.Canonical); err == nil && c.Key != r.Key {
				elsewhere = true
				add("canonical_elsewhere", r.ID, map[string]any{"canonical": *f.Canonical})
			}
		}
		if f.NoIndex {
			add("noindex", r.ID, nil)
		}
		if f.Words != nil && *f.Words < thinText && !elsewhere && !f.NoIndex {
			add("text_thin", r.ID, map[string]any{"words": *f.Words})
		}
		if f.Share != nil && !f.Share.Image && !f.NoIndex {
			add("share_image_missing", r.ID, nil)
		}
		if f.Title == nil {
			add("title_missing", r.ID, nil)
		} else if n := utf8.RuneCountInString(*f.Title); n > maxTitle {
			add("title_long", r.ID, map[string]any{"title": *f.Title, "characters": n})
		}
		if f.Description == nil {
			add("description_missing", r.ID, nil)
		}
		if !elsewhere && !f.NoIndex { // search engines do not compare the others
			if f.Title != nil {
				titles[*f.Title] = append(titles[*f.Title], r)
			}
			if f.Description != nil {
				descriptions[*f.Description] = append(descriptions[*f.Description], r)
			}
		}
		switch {
		case f.H1 == 0:
			add("heading_missing", r.ID, nil)
		case f.H1 > 1:
			add("heading_multiple", r.ID, map[string]any{"headings": f.H1})
		}
		if f.ImagesWithoutAlt > 0 {
			add("image_alt_missing", r.ID, map[string]any{"images": f.Images, "without_alt": f.ImagesWithoutAlt})
		}
		if !f.Lang {
			add("language_missing", r.ID, nil)
		}
		if !f.Viewport {
			add("viewport_missing", r.ID, nil)
		}

		https := strings.HasPrefix(deref(r.FinalURL, r.URL), "https://")
		if !https {
			add("no_https", r.ID, nil)
		}
		if f.InsecureContent > 0 {
			add("insecure_content", r.ID, map[string]any{"count": f.InsecureContent, "examples": f.InsecureExamples})
		}
		if https && f.Headers["strict-transport-security"] == "" {
			add("hsts_missing", r.ID, nil)
		}
		if f.Headers["content-security-policy"] == "" && !f.MetaCSP {
			add("csp_missing", r.ID, nil)
		}
		if !strings.EqualFold(strings.TrimSpace(f.Headers["x-content-type-options"]), "nosniff") {
			add("nosniff_missing", r.ID, nil)
		}
		if f.Headers["referrer-policy"] == "" && !f.MetaReferrer {
			add("referrer_policy_missing", r.ID, nil)
		}
		if f.TLSExpiresAt != nil && (certificate == nil || *f.TLSExpiresAt < *certificate) {
			certificate = f.TLSExpiresAt
		}
	}

	for check, groups := range map[string]map[string][]auditRow{"title_duplicate": titles, "description_duplicate": descriptions} {
		for text, same := range groups {
			if len(same) < 2 {
				continue
			}
			for _, r := range same {
				others := []string{}
				for _, s := range same {
					if s.ID != r.ID && len(others) < maxExamples {
						others = append(others, s.URL)
					}
				}
				add(check, r.ID, map[string]any{"text": text, "pages": len(same), "also_on": others})
			}
		}
	}
	if sum.CheckedPages > 0 && !sitemapFound && !sitemapUnknown {
		add("sitemap_missing", 0, nil)
	}
	if certificate != nil {
		if end := time.Unix(*certificate, 0).UTC(); end.Sub(now) < certificateEnd {
			add("certificate_expiring", 0, map[string]any{"expires_at": end})
		}
	}

	sum.Customers, sum.Profile = customers(read), profile(read)
	if sum.Customers != nil {
		if contactState(sum.Customers) == itemNotFound {
			add("contact_missing", 0, map[string]any{"pages": sum.CheckedPages})
		}
		if privacyState(sum.Customers) == itemNotFound {
			add("privacy_missing", 0, map[string]any{"pages": sum.CheckedPages})
		}
	}

	order, count := map[string]int{}, map[string]int{}
	for i, c := range checks {
		order[c.ID] = i
	}
	slices.SortFunc(out, func(a, b finding) int {
		return cmp.Or(cmp.Compare(order[a.Check], order[b.Check]), cmp.Compare(a.PageID, b.PageID))
	})
	for _, f := range out {
		count[f.Check]++
		sum.Severities[checkByID[f.Check].Severity]++
	}
	for _, c := range checks {
		if n := count[c.ID]; n > 0 {
			sum.Checks = append(sum.Checks, CheckCount{c, n})
		}
	}
	sum.ResponseMS, sum.PageBytes = stats(ms), stats(size)
	return out, sum
}

// broken reports whether an HTTP status means that visitors do not get the page. A refusal (sign-in
// needed, forbidden, too many requests) may concern only StreamScale, so it proves nothing.
func broken(status int) bool {
	return status >= 400 && status != 401 && status != 403 && status != 407 && status != 429
}

func deref(p *string, def string) string {
	if p == nil {
		return def
	}
	return *p
}

type measure struct {
	value int64
	url   string
}

// stats returns nil without measurements; the 95th percentile is the nearest rank.
func stats(m []measure) *Stats {
	if len(m) == 0 {
		return nil
	}
	slices.SortFunc(m, func(a, b measure) int { return cmp.Or(cmp.Compare(a.value, b.value), cmp.Compare(a.url, b.url)) })
	rank := func(percent int) int64 { return m[(len(m)*percent+99)/100-1].value }
	last := m[len(m)-1]
	return &Stats{Median: rank(50), P95: rank(95), Max: last.value, MaxURL: last.url}
}
