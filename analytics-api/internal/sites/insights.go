package sites

import (
	"cmp"
	"slices"
	"strings"
)

// Phase 15.1: what a report tells beyond its findings. How fast the most important pages load, what
// customers find, and how the website introduces itself in search results and shared links.

// customerFacts are what customers look for on a page (worker: connectors/customer.py). They say whether
// something is there, never the telephone number or address itself.
type customerFacts struct {
	Has        []string          `json:"has"`   // on the page itself
	Links      map[string]string `json:"links"` // pages by topic
	Social     []string          `json:"social"`
	Types      []string          `json:"types"` // of structured data
	Language   *string           `json:"language"`
	WordsKnown bool              `json:"words_known"` // the page's language is one whose words are recognised
}

type shareFacts struct {
	Title       *string `json:"title"`
	Description *string `json:"description"`
	Image       bool    `json:"image"`
}

// Measurement is one simulated visit of a page (renderer: measure.py). Nil values could not be measured;
// with an ErrorCode nothing could.
type Measurement struct {
	ErrorCode      *string          `json:"error_code,omitempty"`
	TTFB           *int64           `json:"ttfb_ms"`
	FCP            *int64           `json:"fcp_ms"`
	LCP            *int64           `json:"lcp_ms"`
	LCPImage       *string          `json:"lcp_image"`
	CLS            *float64         `json:"cls"`
	Load           *int64           `json:"load_ms"`
	Bytes          *int64           `json:"bytes"`
	Requests       *int64           `json:"requests"`
	BytesByType    map[string]int64 `json:"bytes_by_type,omitempty"`
	LargestFiles   []largeFile      `json:"largest_files,omitempty"`
	MissingFiles   int              `json:"missing_files"`
	MissingExample []missingFile    `json:"missing_examples,omitempty"`
	ScriptErrors   int              `json:"script_errors"`
	ErrorExamples  []string         `json:"script_error_examples,omitempty"`
	ContentWidth   *int64           `json:"content_width"`
	ScreenWidth    *int64           `json:"screen_width"`
	Incomplete     bool             `json:"incomplete"` // StreamScale's own limits kept files away
}

type largeFile struct {
	URL   string `json:"url"`
	Type  string `json:"type"`
	Bytes int64  `json:"bytes"`
}

type missingFile struct {
	URL        string `json:"url"`
	HTTPStatus int    `json:"http_status"`
}

const (
	devicePhone   = "phone"
	deviceDesktop = "desktop"

	// Google's limits for "good".
	goodLCP = 2500 // ms
	goodCLS = 0.1
	// StreamScale's own limits.
	heavyPage = 5_000_000 // bytes
	thinText  = 50        // words
)

// SpeedPage is a page that was opened in a browser.
type SpeedPage struct {
	URL       string       `json:"url"`
	Title     *string      `json:"title"`
	Phone     *Measurement `json:"phone"`
	Desktop   *Measurement `json:"desktop"`
	ErrorCode *string      `json:"error_code"` // why nothing could be measured
}

// States of a customer item.
const (
	itemFound    = "found"
	itemNotFound = "not_found" // on the pages that were read
	itemUnknown  = "unknown"   // recognised by words, and the website's language is not known here
)

// CustomerItem says whether customers find something, and one place where they do.
type CustomerItem struct {
	Item  string  `json:"item"`
	State string  `json:"state"`
	URL   *string `json:"url"`
}

// customerItems in the order they are shown. byWords: only words tell, so the language matters.
var customerItems = []struct {
	id      string
	byWords bool
}{
	{"phone", false}, {"email", false}, {"form", false}, {"contact", true}, {"address", true}, {"map", false},
	{"hours", true}, {"prices", false}, {"about", true}, {"privacy", true}, {"terms", true}, {"legal", true},
}

// Profile is how the website introduces itself.
type Profile struct {
	URL              string   `json:"url"` // the start page, which the next five are about
	Title            *string  `json:"title"`
	Description      *string  `json:"description"`
	ShareTitle       *string  `json:"share_title"`
	ShareDescription *string  `json:"share_description"`
	ShareImage       bool     `json:"share_image"`
	Languages        []string `json:"languages"` // of all pages, most frequent first
	Social           []string `json:"social"`
	StructuredData   []string `json:"structured_data"`
}

// speedFindings judges one measured page. page is the row of the page itself.
func speedFindings(page auditRow, b map[string]*Measurement, add func(check string, page int64, details map[string]any)) {
	var shift, heavy, missing, errs *Measurement
	for _, device := range []string{devicePhone, deviceDesktop} {
		m := b[device]
		if m == nil || m.ErrorCode != nil {
			continue
		}
		if m.LCP != nil && *m.LCP > goodLCP && !m.Incomplete {
			add(device+"_slow", page.ID, map[string]any{"lcp_ms": *m.LCP, "good_ms": goodLCP, "lcp_image": m.LCPImage})
		}
		if m.CLS != nil && *m.CLS > goodCLS && (shift == nil || *m.CLS > *shift.CLS) {
			shift = m
		}
		if m.Bytes != nil && *m.Bytes > heavyPage && (heavy == nil || *m.Bytes > *heavy.Bytes) {
			heavy = m
		}
		if m.MissingFiles > 0 && (missing == nil || m.MissingFiles > missing.MissingFiles) {
			missing = m
		}
		if m.ScriptErrors > 0 && (errs == nil || m.ScriptErrors > errs.ScriptErrors) {
			errs = m
		}
	}
	if shift != nil {
		device := deviceDesktop
		if shift == b[devicePhone] {
			device = devicePhone
		}
		add("layout_shift", page.ID, map[string]any{"cls": *shift.CLS, "good": goodCLS, "device": device})
	}
	if heavy != nil {
		add("page_heavy", page.ID, map[string]any{"bytes": *heavy.Bytes, "largest_files": heavy.LargestFiles})
	}
	if missing != nil {
		add("files_missing", page.ID, map[string]any{"count": missing.MissingFiles, "files": missing.MissingExample})
	}
	if errs != nil {
		add("script_errors", page.ID, map[string]any{"count": errs.ScriptErrors, "examples": errs.ErrorExamples})
	}
	// Without a viewport tag every page is wider; that is a finding of its own.
	if m := b[devicePhone]; m != nil && m.ErrorCode == nil && m.ContentWidth != nil && m.ScreenWidth != nil &&
		*m.ContentWidth > *m.ScreenWidth+5 && page.Facts != nil && page.Facts.Viewport {
		add("phone_overflow", page.ID, map[string]any{"content_width": *m.ContentWidth, "screen_width": *m.ScreenWidth})
	}
}

// customers sums up what the read pages offer. Nil if none was looked at this way.
func customers(read []auditRow) []CustomerItem {
	at := map[string]string{}
	looked, words := false, false
	for _, r := range read {
		c := r.Facts.Customer
		if c == nil {
			continue
		}
		looked, words = true, words || c.WordsKnown
		for _, item := range c.Has {
			if at[item] == "" {
				at[item] = r.URL
			}
		}
		for topic, u := range c.Links {
			if at[topic] == "" {
				at[topic] = u
			}
		}
	}
	if !looked {
		return nil
	}
	out := make([]CustomerItem, len(customerItems))
	for i, it := range customerItems {
		out[i] = CustomerItem{Item: it.id, State: itemNotFound}
		if u := at[it.id]; u != "" {
			out[i].State, out[i].URL = itemFound, &u
		} else if it.byWords && !words {
			out[i].State = itemUnknown
		}
	}
	return out
}

// contactState and privacyState say what the two checks of the whole website go by.
func contactState(items []CustomerItem) string {
	state := itemNotFound
	for _, it := range items {
		switch it.Item {
		case "phone", "email", "form", "contact":
			if it.State == itemFound {
				return itemFound
			}
			if it.State == itemUnknown {
				state = itemUnknown
			}
		}
	}
	return state
}

func privacyState(items []CustomerItem) string {
	for _, it := range items {
		if it.Item == "privacy" {
			return it.State
		}
	}
	return itemUnknown
}

// profile describes the website by its start page and by what all read pages have in common.
func profile(read []auditRow) *Profile {
	p := &Profile{}
	langs, social, types := map[string]int{}, map[string]int{}, map[string]int{}
	found := false
	for _, r := range read {
		if c := r.Facts.Customer; c != nil {
			found = true
			if c.Language != nil {
				langs[*c.Language]++
			}
			for _, s := range c.Social {
				social[s]++
			}
			for _, t := range c.Types {
				types[t]++
			}
		}
		if r.Depth != nil && *r.Depth == 0 && p.URL == "" {
			p.URL, p.Title, p.Description = deref(r.FinalURL, r.URL), r.Facts.Title, r.Facts.Description
			if s := r.Facts.Share; s != nil {
				p.ShareTitle, p.ShareDescription, p.ShareImage = s.Title, s.Description, s.Image
			}
		}
	}
	if !found || p.URL == "" {
		return nil // an older worker read the pages
	}
	p.Languages, p.Social, p.StructuredData = frequent(langs), frequent(social), frequent(types)
	return p
}

// frequent returns at most 20 values, most frequent first.
func frequent(m map[string]int) []string {
	out := make([]string, 0, len(m))
	for v := range m {
		out = append(out, v)
	}
	slices.SortFunc(out, func(a, b string) int { return cmp.Or(cmp.Compare(m[b], m[a]), strings.Compare(a, b)) })
	return out[:min(len(out), 20)]
}
