package sites

import (
	"slices"
	"strings"
	"time"

	"github.com/LumeshC/streamscale/pkg/netguard"
)

// Page states. pending and reading are open; the others are final.
const (
	pagePending  = "pending"
	pageReading  = "reading"
	pageRead     = "read"
	pageRedirect = "redirect" // leads to another page of the website, which is listed itself
	pageExternal = "external" // leads to another website
	pageFailed   = "failed"   // answered with an error, or could not be reached
	pageNotRead  = "not_read" // robots.txt forbids it, or the report ended first
)

// Report states and why a report ended.
const (
	reportRunning   = "running"
	reportCompleted = "completed"
	reportCancelled = "cancelled"
	reportFailed    = "failed"

	endAllRead   = "all_pages_read"
	endPageLimit = "page_limit"
	endTimeLimit = "time_limit"
	endCancelled = "cancelled"
	endStartPage = "start_page_failed"
)

// Limits of one report that nobody needs to change.
const (
	batchSize    = 20   // pages being read at once: other users' jobs wait behind at most this many
	refillAt     = 10   // a new batch starts when this many are left
	maxAddresses = 5000 // addresses remembered per report
	maxVariants  = 20   // addresses that differ only in their parameters (calendars, filters)
	maxSitemaps  = 10
	maxAttempts  = 2 // per page
)

// row is an address of a report as far as the scan needs it.
type row struct {
	ID     int64
	URL    string
	Key    string
	Path   string
	Kind   string
	Depth  *int // clicks from the start page; nil: only found in a sitemap
	Status string
	Source *string
}

// outcome is what the extraction pipeline found out about one address.
type outcome struct {
	Row         row
	Start       bool // the website's start page
	Succeeded   bool
	Failed      bool // neither: the source was cancelled or is gone
	HTML        bool
	HTTPStatus  *int
	FinalURL    *string
	ContentType *string
	Title       *string
	FetchMS     *int
	Bytes       *int64
	ErrorCode   *string
	Links       []string
	Sitemaps    []string // from robots.txt; only with the start page
	Facts       *facts
}

// found is an address to add to the report (or to move closer to the start page).
type found struct {
	address
	Depth *int
}

// verdict is what becomes of an outcome.
type verdict struct {
	Status string
	Kind   string
	// Target is the page a redirect leads to. Its content was just read, so it is marked as read
	// too and not fetched again.
	Target *address
	Found  []found
	// External counts the links to other websites (not read, only counted).
	External int
	// Host is set when the start page leads to another host: that is the website then.
	Host string
}

// judge decides what an outcome means for a report on host.
func judge(policy netguard.Policy, host string, o outcome) verdict {
	v := verdict{Kind: o.Row.Kind}
	switch {
	case o.Failed:
		v.Status = pageFailed
		if o.ErrorCode != nil && *o.ErrorCode == "robots_disallowed" {
			v.Status = pageNotRead
		}
		return v
	case !o.Succeeded:
		v.Status = pageNotRead
		return v
	}
	v.Status = pageRead
	if o.Row.Kind == kindProbe || o.Row.Kind == kindBrowser {
		return v
	}
	if o.Row.Kind == kindSitemap {
		if o.HTML { // an error page that claims success
			v.Status = pageFailed
			return v
		}
		for _, l := range o.Links {
			a, err := parseAddress(policy, l)
			if err != nil || a.Host != host {
				continue
			}
			if a.Kind == kindFile && isXML(a) { // a sitemap index lists more sitemaps
				a.Kind = kindSitemap
			}
			v.Found = append(v.Found, found{address: a})
		}
		return v
	}
	if o.FinalURL != nil {
		final, err := parseAddress(policy, *o.FinalURL)
		switch {
		case err != nil:
			v.Status = pageExternal
			return v
		case final.Host != host && !o.Start:
			v.Status = pageExternal
			return v
		case final.Key != o.Row.Key:
			if final.Host != host {
				host, v.Host = final.Host, final.Host
				if sm, err := sitemapOf(policy, final); err == nil {
					v.Found = append(v.Found, found{address: sm})
				}
			}
			final.Kind = kindPage
			if !o.HTML {
				final.Kind = kindFile
			}
			v.Status, v.Target = pageRedirect, &final
		}
		if o.Start && strings.HasPrefix(final.URL, "https://") && strings.HasPrefix(o.Row.URL, "https://") {
			if a, err := parseAddress(policy, "http://"+strings.TrimPrefix(final.URL, "https://")); err == nil {
				a.Kind = kindProbe
				v.Found = append(v.Found, found{address: a})
			}
		}
	}
	if !o.HTML {
		if v.Target == nil {
			v.Kind = kindFile
		}
		return v
	}
	depth := 1
	if o.Row.Depth != nil {
		depth = *o.Row.Depth + 1
	}
	for _, l := range o.Links {
		a, err := parseAddress(policy, l)
		if err == nil && a.Host == host {
			v.Found = append(v.Found, found{address: a, Depth: &depth})
		} else {
			v.External++
		}
	}
	for _, l := range o.Sitemaps {
		if a, err := parseAddress(policy, l); err == nil && a.Host == host {
			a.Kind = kindSitemap
			v.Found = append(v.Found, found{address: a})
		}
	}
	return v
}

func isXML(a address) bool { return len(a.Path) > 4 && a.Path[len(a.Path)-4:] == ".xml" }

// known is what a report already has, kept up to date while addresses are added.
type known struct {
	byKey    map[string]*row // pages and files, by address key
	sitemaps map[string]bool
	variants map[string]int // addresses with parameters, per path
	total    int
}

func newKnown(rows []row) *known {
	k := &known{byKey: map[string]*row{}, sitemaps: map[string]bool{}, variants: map[string]int{}, total: len(rows)}
	for i := range rows {
		r := &rows[i]
		switch r.Kind {
		case kindSitemap:
			k.sitemaps[r.Key] = true
			continue
		case kindProbe, kindBrowser:
			continue
		}
		k.byKey[r.Key] = r
		if r.Key != r.Path {
			k.variants[r.Path]++
		}
	}
	return k
}

// merge sorts newly found addresses into the report: which to insert, and which waiting pages turn
// out to be closer to the start page. truncated reports that a limit left addresses out.
func (k *known) merge(fs []found) (insert []found, closer map[int64]int, truncated bool) {
	closer = map[int64]int{}
	added := map[string]int{} // key -> index in insert
	for _, f := range fs {
		if f.Kind == kindProbe { // one, found with the start page
			insert = append(insert, f)
			continue
		}
		if f.Kind == kindSitemap {
			if k.sitemaps[f.Key] {
				continue
			}
			if len(k.sitemaps) >= maxSitemaps || k.total >= maxAddresses {
				truncated = true
				continue
			}
			k.sitemaps[f.Key] = true
			k.total++
			insert = append(insert, f)
			continue
		}
		if i, ok := added[f.Key]; ok {
			if nearer(f.Depth, insert[i].Depth) {
				insert[i].Depth = f.Depth
			}
			continue
		}
		if r, ok := k.byKey[f.Key]; ok {
			if r.Status == pagePending && nearer(f.Depth, r.Depth) {
				r.Depth = f.Depth
				closer[r.ID] = *f.Depth
			}
			continue
		}
		if k.total >= maxAddresses || (f.hasQuery() && k.variants[f.Path] >= maxVariants) {
			truncated = true
			continue
		}
		if f.hasQuery() {
			k.variants[f.Path]++
		}
		k.total++
		added[f.Key] = len(insert)
		insert = append(insert, f)
	}
	return insert, closer, truncated
}

func nearer(a, b *int) bool { return a != nil && (b == nil || *a < *b) }

// state is a report's progress after the latest outcomes were taken over.
type state struct {
	Reading int
	Used    int // pages that were fetched, or are being fetched, for this report
	Limit   int
	Pending []row // open addresses
}

// next decides how a report goes on: the addresses to read now, or why it has ended ("" = it goes on).
func next(s state) (read []row, end string) {
	slices.SortStableFunc(s.Pending, func(a, b row) int {
		if sa, sb := a.Kind != kindPage, b.Kind != kindPage; sa != sb {
			if sa {
				return -1
			}
			return 1
		}
		switch {
		case nearer(a.Depth, b.Depth):
			return -1
		case nearer(b.Depth, a.Depth):
			return 1
		}
		return int(a.ID - b.ID)
	})
	budget := s.Limit - s.Used
	for _, r := range s.Pending {
		if r.Kind == kindPage {
			if budget <= 0 {
				continue
			}
			budget--
		}
		read = append(read, r)
	}
	switch {
	case len(read) == 0 && s.Reading > 0:
		return nil, ""
	case len(read) == 0 && len(s.Pending) > 0:
		return nil, endPageLimit
	case len(read) == 0:
		return nil, endAllRead
	case s.Reading > refillAt:
		return nil, ""
	}
	return read[:min(len(read), batchSize-s.Reading)], ""
}

// isHTML reports whether a source type is a web page.
func isHTML(sourceType *string) bool {
	return sourceType != nil && (*sourceType == "html" || *sourceType == "html_rendered")
}

// Settings are the report limits an operator can change.
type Settings struct {
	DefaultPages int           // pages per report unless the request says otherwise
	MaxPages     int           // the most a request may ask for
	Timeout      time.Duration // a report ends after this long with what it has
	CollectorURL string        // public address of the visit collector (Phase 14); empty: none
	VisitDays    int           // single visits are kept this many days, today included
	CheckEvery   time.Duration // between two regular checks of a website (Phase 15.2); 0: there are none
	// QuestionsPerDay a user may ask the AI guide about their reports per UTC day (Phase 15.3); 0: none.
	QuestionsPerDay int
	// GuidesPerDay is how many plans and suggestions a user may have made per UTC day; 0: none.
	GuidesPerDay int
}

// Fixed limits per user and website.
const (
	maxSites       = 100
	maxRunning     = 3
	reportsPerSite = 10
)
