package sites

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/LumeshC/streamscale/analytics-api/internal/httpx"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Phase 15.3: the AI guide. The API collects what the model may see (a run's input) and queues the run; the
// intelligence worker runs the model and checks its reply (features/guide.py). The model chooses, orders and
// explains; repair steps, severities, counts and pages come from StreamScale.

// Kinds of guidance.
const (
	guidePlan        = "plan"        // what to do first
	guideSuggestions = "suggestions" // titles and descriptions
	guideAnswer      = "answer"      // a question of the owner
)

const (
	maxBusiness       = 120 // characters
	maxQuestion       = 300 // characters
	guideAttempts     = 3
	guideExamples     = 3 // example addresses per check
	suggestionPages   = 5
	questionsListed   = 50
	guideInputVersion = 1
)

var (
	// ErrNothingToGuide: the report has nothing the asked guidance is about (no findings, no title to suggest).
	ErrNothingToGuide = errors.New("nothing to guide")
	// ErrReportNotEnded: guidance needs the findings of an ended report.
	ErrReportNotEnded = errors.New("report has not ended")
	// ErrQuestionOpen: the report's last question is not answered yet.
	ErrQuestionOpen = errors.New("question open")
	// ErrQuestionLimit: the user asked the most questions allowed today.
	ErrQuestionLimit = errors.New("question limit")
	// ErrGuideLimit: the user had the most plans and suggestions made that are allowed today.
	ErrGuideLimit = errors.New("guide limit")
)

// steps are StreamScale's repair steps, one per check. The model never writes them.
var steps = map[string]string{
	"broken_page":    "Open the listed pages. Restore each page, or redirect its address to the page that replaced it, and correct the links that point to it.",
	"redirect_loop":  "Check the redirect rules of the web server or content system for the listed addresses: one rule sends visitors back to where they came from. Make the address lead to one final page.",
	"redirect_chain": "Point links and redirects straight to the final address instead of through several redirects.",
	"not_checked":    "Open the listed pages yourself. If they work, nothing is wrong; if they fail, they need the same repair as a broken page.",

	"phone_slow":      "Make the largest picture or text block at the top of the page smaller and load it first: compress and resize images, and load scripts that are not needed at once later (defer).",
	"desktop_slow":    "Make the largest picture or text block at the top of the page smaller and load it first: compress and resize images, and load scripts that are not needed at once later (defer).",
	"layout_shift":    "Give images, videos, ads and embedded content a fixed width and height, and do not insert banners above content that is already shown.",
	"page_heavy":      "Look at the largest files of the page: compress images and serve them in modern formats (WebP, AVIF), and remove scripts and fonts the page does not use.",
	"files_missing":   "Restore the listed files of the website, or remove the references to them from the pages.",
	"script_errors":   "Open the page with the browser's developer tools (console) and fix the scripts that stop with an error, or remove them.",
	"contact_missing": "Add a contact page and link it from every page, with at least one of: telephone number, e-mail address or contact form.",
	"privacy_missing": "Publish a privacy policy that says which data the website collects and why, and link it from every page, usually in the footer.",

	"title_missing":         "Give every listed page a title (the <title> element in its head) that names what the page offers, in up to 60 characters.",
	"title_duplicate":       "Give each of the listed pages its own title that says how it differs from the others.",
	"title_long":            "Shorten the title to at most 60 characters, the important words first; search engines cut longer ones.",
	"description_missing":   "Add a description (<meta name=\"description\">) of up to 160 characters that tells searchers what they find on the page.",
	"description_duplicate": "Write a separate description for each of the listed pages.",
	"heading_missing":       "Add one main heading (h1) at the top of the page that says what the page is about.",
	"heading_multiple":      "Keep one main heading (h1) per page and turn the others into subheadings (h2, h3).",
	"text_thin":             "Add text that answers what visitors come for: what you offer, for whom, where and at what price.",
	"noindex":               "If the page should be found in search engines, remove noindex from its robots meta tag or X-Robots-Tag header.",
	"canonical_elsewhere":   "Check the canonical link of the page: it should name the page itself unless the page really is a copy of the other.",
	"share_image_missing":   "Add an og:image meta tag with a picture of at least 1200 × 630 pixels, used when the page is shared.",
	"robots_blocked":        "If search engines should read these pages, remove the rule in robots.txt that blocks them.",
	"sitemap_missing":       "Publish a sitemap (sitemap.xml) with the addresses of your pages and name it in robots.txt.",

	"image_alt_missing": "Give every image that shows content an alt text that describes it; give decorative images an empty alt attribute (alt=\"\").",
	"language_missing":  "Declare the language of the page in the html element, for example <html lang=\"en\">.",
	"viewport_missing":  "Add <meta name=\"viewport\" content=\"width=device-width, initial-scale=1\"> to the head of every page.",
	"phone_overflow":    "Find the element that is wider than the phone's screen (often a table, an image or a fixed width) and let it shrink or scroll inside the page.",

	"no_https":                "Get a certificate (free from Let's Encrypt, or from your host) and serve every page over HTTPS.",
	"http_not_redirected":     "Redirect every HTTP address permanently (301) to the same address with HTTPS.",
	"insecure_content":        "Load the listed files over HTTPS too, or from your own website.",
	"certificate_invalid":     "Renew or replace the certificate so that it is valid, issued for this host name and complete with its intermediate certificates.",
	"certificate_expiring":    "Renew the certificate now, and switch on automatic renewal if your host offers it.",
	"hsts_missing":            "Once every page works with HTTPS, send the header Strict-Transport-Security: max-age=31536000.",
	"csp_missing":             "Send a Content-Security-Policy header that names where scripts and other files may come from; start in report-only mode.",
	"nosniff_missing":         "Send the header X-Content-Type-Options: nosniff with every answer.",
	"referrer_policy_missing": "Send the header Referrer-Policy: strict-origin-when-cross-origin.",
}

// guideInput is everything the model may see. Website text in it is untrusted.
type guideInput struct {
	Version  int              `json:"version"`
	Kind     string           `json:"kind"`
	Website  guideWebsite     `json:"website"`
	Report   guideReport      `json:"report"`
	Findings []guideFinding   `json:"findings,omitempty"`
	Facts    *guideFacts      `json:"facts,omitempty"` // answers only
	Pages    []suggestionPage `json:"pages,omitempty"` // suggestions only
}

type guideWebsite struct {
	Name     string  `json:"name"`
	Host     string  `json:"host"`
	Business *string `json:"business"`
}

type guideReport struct {
	Ended       string `json:"ended"` // day
	EndReason   string `json:"end_reason"`
	PagesRead   int    `json:"pages_read"`
	PagesFailed int    `json:"pages_failed"`
}

type guideFinding struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	Severity string   `json:"severity"`
	Group    string   `json:"group"`
	Count    int      `json:"count"`    // pages, or 1 for the website as a whole
	Examples []string `json:"examples"` // paths
	How      string   `json:"how"`
}

// guideFacts are the report's numbers that answers may use, by name.
type guideFacts struct {
	ResponseMS    *Stats          `json:"response_ms,omitempty"`
	PageBytes     *Stats          `json:"page_bytes,omitempty"`
	ExternalLinks int             `json:"external_links"`
	Speed         []guideSpeed    `json:"speed,omitempty"`
	Customers     map[string]any  `json:"customers,omitempty"`
	StartPage     *guideStartPage `json:"start_page,omitempty"`
}

type guideSpeed struct {
	Page    string       `json:"page"`
	Phone   *guideDevice `json:"phone,omitempty"`
	Desktop *guideDevice `json:"desktop,omitempty"`
}

type guideDevice struct {
	LCP   *int64   `json:"largest_content_ms,omitempty"`
	Load  *int64   `json:"load_ms,omitempty"`
	CLS   *float64 `json:"layout_shift,omitempty"`
	Bytes *int64   `json:"bytes,omitempty"`
}

type guideStartPage struct {
	Title       *string  `json:"title"`
	Description *string  `json:"description"`
	ShareImage  bool     `json:"share_image"`
	Languages   []string `json:"languages"`
	Social      []string `json:"social"`
}

// suggestionPage is a page that needs a title or description.
type suggestionPage struct {
	Page        string   `json:"page"`
	Problems    []string `json:"problems"`
	Title       *string  `json:"title"`
	Description *string  `json:"description"`
	Heading     *string  `json:"heading"`
	Lead        *string  `json:"lead"`
}

// GuideRun is a site_guide_runs row as the owner sees it.
type GuideRun struct {
	RunID       string          `json:"run_id"`
	Kind        string          `json:"kind"`
	Question    *string         `json:"question"`
	Status      string          `json:"status"`
	Attempts    int             `json:"attempts"`
	Output      json.RawMessage `json:"output"`
	Error       *guideError     `json:"error"`
	Model       *string         `json:"model"`
	Business    *string         `json:"business"` // as it was when the run was asked for
	Stale       bool            `json:"stale"`    // the business line changed since
	CreatedAt   time.Time       `json:"created_at"`
	CompletedAt *time.Time      `json:"completed_at"`
}

type guideError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// path is an address without scheme and host: the website is known, and it saves the model's time.
func pagePath(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Path == "" {
		return "/"
	}
	p := u.EscapedPath()
	if u.RawQuery != "" {
		p += "?" + u.RawQuery
	}
	return p
}

// findingsInput sums findings up by check, most severe first, then by count.
func findingsInput(fs []Finding) []guideFinding {
	by := map[string]*guideFinding{}
	for _, f := range fs {
		g := by[f.Check]
		if g == nil {
			c := checkByID[f.Check]
			g = &guideFinding{ID: f.Check, Title: c.Title, Severity: c.Severity, Group: c.Group, How: steps[f.Check],
				Examples: []string{}}
			by[f.Check] = g
		}
		g.Count++
		if f.URL != nil && len(g.Examples) < guideExamples {
			g.Examples = append(g.Examples, pagePath(*f.URL))
		}
	}
	out := make([]guideFinding, 0, len(by))
	for _, g := range by {
		out = append(out, *g)
	}
	rank := map[string]int{sevProblem: 0, sevWarning: 1, sevInfo: 2}
	slices.SortFunc(out, func(a, b guideFinding) int {
		return cmp.Or(cmp.Compare(rank[a.Severity], rank[b.Severity]), cmp.Compare(b.Count, a.Count), cmp.Compare(a.ID, b.ID))
	})
	return out
}

func factsInput(s *Summary) *guideFacts {
	f := &guideFacts{ResponseMS: s.ResponseMS, PageBytes: s.PageBytes, ExternalLinks: s.ExternalLinks}
	device := func(m *Measurement) *guideDevice {
		if m == nil || m.ErrorCode != nil {
			return nil
		}
		return &guideDevice{LCP: m.LCP, Load: m.Load, CLS: m.CLS, Bytes: m.Bytes}
	}
	for _, p := range s.Speed {
		if p.ErrorCode == nil {
			f.Speed = append(f.Speed, guideSpeed{Page: pagePath(p.URL), Phone: device(p.Phone), Desktop: device(p.Desktop)})
		}
	}
	if s.Customers != nil {
		f.Customers = map[string]any{}
		for _, state := range []string{itemFound, itemNotFound, itemUnknown} {
			items := []string{}
			for _, c := range s.Customers {
				if c.State == state {
					items = append(items, c.Item)
				}
			}
			f.Customers[state] = items
		}
	}
	if p := s.Profile; p != nil {
		f.StartPage = &guideStartPage{Title: p.Title, Description: p.Description, ShareImage: p.ShareImage,
			Languages: p.Languages, Social: p.Social}
	}
	return f
}

var suggestionChecks = []string{"title_missing", "title_long", "title_duplicate", "description_missing", "description_duplicate"}

// hash identifies an input: the same input gets the same plan or suggestions.
func (in guideInput) hash() (string, []byte, error) {
	b, err := json.Marshal(in)
	if err != nil {
		return "", nil, err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), b, nil
}

// guideInputFor collects what the model may see for one kind of guidance.
func (p *Postgres) guideInputFor(ctx context.Context, owner string, rep *Report, kind string) (guideInput, error) {
	if rep.Summary == nil || rep.Status == "running" {
		return guideInput{}, ErrReportNotEnded
	}
	sites, err := p.Sites(ctx, owner, rep.SiteID)
	if err != nil {
		return guideInput{}, err
	}
	if len(sites) == 0 {
		return guideInput{}, ErrNotFound
	}
	s := sites[0]
	in := guideInput{Version: guideInputVersion, Kind: kind,
		Website: guideWebsite{Name: s.Name, Host: rep.Host, Business: s.Business},
		Report: guideReport{Ended: rep.CompletedAt.UTC().Format(time.DateOnly), EndReason: deref(rep.EndReason, ""),
			PagesRead: rep.Counts.Read, PagesFailed: rep.Counts.Failed}}
	switch kind {
	case guidePlan, guideAnswer:
		fs, err := p.Findings(ctx, rep.ID, "", "", 0, 0)
		if err != nil {
			return guideInput{}, err
		}
		in.Findings = findingsInput(fs)
		if kind == guideAnswer {
			in.Facts = factsInput(rep.Summary)
		} else if len(in.Findings) == 0 {
			return guideInput{}, ErrNothingToGuide
		}
	case guideSuggestions:
		pages, err := p.suggestionPages(ctx, rep.ID)
		if err != nil {
			return guideInput{}, err
		}
		if len(pages) == 0 {
			return guideInput{}, ErrNothingToGuide
		}
		in.Pages = pages
	}
	return in, nil
}

// suggestionPages are the pages with title or description findings, the most linked first.
func (p *Postgres) suggestionPages(ctx context.Context, reportID string) ([]suggestionPage, error) {
	rows, err := p.pool.Query(ctx, `SELECT g.url, array_agg(DISTINCT f.check_id ORDER BY f.check_id), g.facts
		FROM site_report_findings f JOIN site_report_pages g ON g.page_id = f.page_id
		WHERE f.report_id = $1 AND f.check_id = ANY($2)
		GROUP BY g.page_id, g.url, g.links_in, g.depth, g.facts
		ORDER BY g.depth NULLS LAST, g.links_in DESC, g.page_id LIMIT $3`, reportID, suggestionChecks, suggestionPages)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (suggestionPage, error) {
		var raw string
		var g suggestionPage
		var f *facts
		err := r.Scan(&raw, &g.Problems, &f)
		g.Page = pagePath(raw)
		if f != nil {
			g.Title, g.Description, g.Heading, g.Lead = f.Title, f.Description, f.Heading, f.Lead
		}
		return g, err
	})
}

// AskGuide queues a plan or suggestions for a report, or returns the one already made for the same input.
// A failed one is made again. Making or remaking one counts against perDay; returning one does not.
func (p *Postgres) AskGuide(ctx context.Context, owner, reportID, kind string, perDay int, now time.Time) (*GuideRun, bool, error) {
	rep, err := p.GetReport(ctx, owner, reportID)
	if err != nil {
		return nil, false, err
	}
	in, err := p.guideInputFor(ctx, owner, rep, kind)
	if err != nil {
		return nil, false, err
	}
	h, body, err := in.hash()
	if err != nil {
		return nil, false, err
	}
	var id string
	var queued bool
	err = p.inTx(ctx, func(tx pgx.Tx) error {
		if err := ownerLock(ctx, tx, owner); err != nil {
			return err
		}
		var status string
		err := tx.QueryRow(ctx, `SELECT run_id::text, status FROM site_guide_runs WHERE report_id = $1 AND kind = $2 AND input_hash = $3
			FOR UPDATE`, rep.ID, kind, h).Scan(&id, &status)
		switch {
		case err == nil && status != "failed":
			queued = status == "queued"
			return nil
		case err != nil && !errors.Is(err, pgx.ErrNoRows):
			return err
		}
		var asked int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM site_guide_runs WHERE owner = $1 AND kind <> 'answer'
				AND asked_at >= date_trunc('day', $2::timestamptz AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'`, owner, now).Scan(&asked); err != nil {
			return err
		}
		if asked >= perDay {
			return ErrGuideLimit
		}
		queued = true
		if id != "" { // failed: made again
			_, err := tx.Exec(ctx, `UPDATE site_guide_runs SET status = 'queued', attempts = 0, next_attempt_at = $2, completed_at = NULL,
				asked_at = $2, updated_at = $2 WHERE run_id = $1`, id, now)
			return err
		}
		id = uuid.NewString()
		_, err = tx.Exec(ctx, `INSERT INTO site_guide_runs (run_id, report_id, site_id, owner, kind, input, input_hash, max_attempts,
				created_at, updated_at, asked_at) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $9, $9)`,
			id, rep.ID, rep.SiteID, owner, kind, body, h, guideAttempts, now)
		return err
	})
	if err != nil {
		return nil, false, err
	}
	run, err := p.guideRun(ctx, owner, id)
	return run, queued, err
}

// Ask queues a question about a report.
func (p *Postgres) Ask(ctx context.Context, owner, reportID, question string, perDay int, now time.Time) (*GuideRun, error) {
	rep, err := p.GetReport(ctx, owner, reportID)
	if err != nil {
		return nil, err
	}
	in, err := p.guideInputFor(ctx, owner, rep, guideAnswer)
	if err != nil {
		return nil, err
	}
	h, body, err := in.hash()
	if err != nil {
		return nil, err
	}
	id := uuid.NewString()
	err = p.inTx(ctx, func(tx pgx.Tx) error {
		if err := ownerLock(ctx, tx, owner); err != nil {
			return err
		}
		var asked int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM site_guide_runs WHERE owner = $1 AND kind = 'answer'
				AND created_at >= date_trunc('day', $2::timestamptz AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'`, owner, now).Scan(&asked); err != nil {
			return err
		}
		if asked >= perDay {
			return ErrQuestionLimit
		}
		_, err := tx.Exec(ctx, `INSERT INTO site_guide_runs (run_id, report_id, site_id, owner, kind, question, input, input_hash,
				max_attempts, created_at, updated_at) VALUES ($1, $2, $3, $4, 'answer', $5, $6, $7, $8, $9, $9)`,
			id, rep.ID, rep.SiteID, owner, question, body, h, guideAttempts, now)
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return ErrQuestionOpen
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return p.guideRun(ctx, owner, id)
}

// QuestionsLeft is how many questions the owner may still ask today.
func (p *Postgres) QuestionsLeft(ctx context.Context, owner string, perDay int, now time.Time) (int, error) {
	var asked int
	err := p.pool.QueryRow(ctx, `SELECT count(*) FROM site_guide_runs WHERE owner = $1 AND kind = 'answer'
		AND created_at >= date_trunc('day', $2::timestamptz AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'`, owner, now).Scan(&asked)
	return max(0, perDay-asked), err
}

const guideCols = `g.run_id::text, g.kind, g.question, g.status, g.attempts, g.output, g.error_code, g.error_message, g.model,
	g.input->'website'->>'business', (g.input->'website'->>'business') IS DISTINCT FROM s.business, g.created_at, g.completed_at`

func scanGuide(r pgx.CollectableRow) (GuideRun, error) {
	var g GuideRun
	var code, msg *string
	err := r.Scan(&g.RunID, &g.Kind, &g.Question, &g.Status, &g.Attempts, &g.Output, &code, &msg, &g.Model,
		&g.Business, &g.Stale, &g.CreatedAt, &g.CompletedAt)
	if code != nil && g.Status == "failed" {
		g.Error = &guideError{Code: *code, Message: deref(msg, "")}
	}
	if g.Status != "succeeded" {
		g.Output = nil
	}
	if g.Kind == guideAnswer {
		g.Stale = false // an answer is about the report as it was asked
	}
	g.CreatedAt = g.CreatedAt.UTC()
	return g, err
}

func (p *Postgres) guideRun(ctx context.Context, owner, id string) (*GuideRun, error) {
	rows, err := p.pool.Query(ctx, `SELECT `+guideCols+` FROM site_guide_runs g JOIN sites s USING (site_id)
		WHERE g.run_id = $1 AND g.owner = $2`, id, owner)
	if err != nil {
		return nil, err
	}
	run, err := pgx.CollectExactlyOneRow(rows, scanGuide)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &run, err
}

// Guide is the guidance of a report: the newest plan and suggestions, and the newest questions.
type Guide struct {
	Plan          *GuideRun  `json:"plan"`
	Suggestions   *GuideRun  `json:"suggestions"`
	Questions     []GuideRun `json:"questions"`
	QuestionsLeft int        `json:"questions_left_today"`
}

func (p *Postgres) Guide(ctx context.Context, owner, reportID string) (Guide, error) {
	g := Guide{Questions: []GuideRun{}}
	if _, err := p.GetReport(ctx, owner, reportID); err != nil {
		return g, err
	}
	rows, err := p.pool.Query(ctx, `(SELECT `+guideCols+` FROM site_guide_runs g JOIN sites s USING (site_id)
			WHERE g.report_id = $1 AND g.owner = $2 AND g.kind = 'plan' ORDER BY g.updated_at DESC LIMIT 1)
		UNION ALL (SELECT `+guideCols+` FROM site_guide_runs g JOIN sites s USING (site_id)
			WHERE g.report_id = $1 AND g.owner = $2 AND g.kind = 'suggestions' ORDER BY g.updated_at DESC LIMIT 1)
		UNION ALL (SELECT `+guideCols+` FROM site_guide_runs g JOIN sites s USING (site_id)
			WHERE g.report_id = $1 AND g.owner = $2 AND g.kind = 'answer' ORDER BY g.created_at DESC LIMIT $3)`,
		reportID, owner, questionsListed)
	if err != nil {
		return g, err
	}
	runs, err := pgx.CollectRows(rows, scanGuide)
	if err != nil {
		return g, err
	}
	for i := range runs {
		switch runs[i].Kind {
		case guidePlan:
			g.Plan = &runs[i]
		case guideSuggestions:
			g.Suggestions = &runs[i]
		default:
			g.Questions = append(g.Questions, runs[i])
		}
	}
	return g, nil
}

// ---- handlers ----

func (h *Handler) guideRoutes() []httpx.MethodRoute {
	r := h.Auth.Require
	return []httpx.MethodRoute{
		{Method: http.MethodGet, Path: "/v1/reports/{report_id}/guide", Handler: r(h.getGuide)},
		{Method: http.MethodPost, Path: "/v1/reports/{report_id}/guide", Handler: r(h.askGuide)},
		{Method: http.MethodPost, Path: "/v1/reports/{report_id}/questions", Handler: r(h.askQuestion)},
	}
}

func guideFail(w http.ResponseWriter, r *http.Request, err error) {
	conflict := func(code, msg string) error { return httpx.NewError(http.StatusConflict, code, msg) }
	switch {
	case errors.Is(err, ErrReportNotEnded):
		err = conflict("report_not_ended", "guidance needs a report that has ended")
	case errors.Is(err, ErrNothingToGuide):
		err = conflict("nothing_to_guide", "the report has nothing this guidance is about")
	case errors.Is(err, ErrQuestionOpen):
		err = conflict("question_open", "the last question about this report is not answered yet")
	case errors.Is(err, ErrQuestionLimit):
		err = httpx.NewError(http.StatusTooManyRequests, "question_limit", "you asked the most questions allowed today; ask again tomorrow (UTC)")
	case errors.Is(err, ErrGuideLimit):
		err = httpx.NewError(http.StatusTooManyRequests, "guide_limit", "you had the most plans and suggestions made that are allowed today; ask again tomorrow (UTC)")
	}
	fail(w, r, err)
}

func (h *Handler) getGuide(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "report_id")
	var g Guide
	if err == nil {
		err = httpx.ParseQuery(r).Err()
	}
	if err == nil {
		g, err = h.Store.Guide(r.Context(), owner(r), id)
	}
	if err == nil {
		g.QuestionsLeft, err = h.Store.QuestionsLeft(r.Context(), owner(r), h.Settings.QuestionsPerDay, time.Now().UTC())
	}
	if err != nil {
		guideFail(w, r, err)
		return
	}
	noStore(w)
	httpx.WriteJSON(w, http.StatusOK, g)
}

func (h *Handler) askGuide(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Kind string `json:"kind"`
	}
	id, err := pathID(r, "report_id")
	if err == nil {
		err = readJSON(r, &body)
	}
	if err == nil && body.Kind != guidePlan && body.Kind != guideSuggestions {
		err = httpx.InvalidBody(httpx.FieldError{Field: "kind", Reason: "must be plan or suggestions"})
	}
	var run *GuideRun
	var queued bool
	if err == nil {
		run, queued, err = h.Store.AskGuide(r.Context(), owner(r), id, body.Kind, h.Settings.GuidesPerDay, time.Now().UTC())
	}
	if err != nil {
		guideFail(w, r, err)
		return
	}
	code := http.StatusOK
	if queued {
		code = http.StatusAccepted
	}
	httpx.WriteJSON(w, code, run)
}

func (h *Handler) askQuestion(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Question string `json:"question"`
	}
	id, err := pathID(r, "report_id")
	if err == nil {
		err = readJSON(r, &body)
	}
	q := strings.Join(strings.Fields(body.Question), " ")
	if err == nil && (q == "" || !httpx.ValidText(q) || utf8.RuneCountInString(q) > maxQuestion) {
		err = httpx.InvalidBody(httpx.FieldError{Field: "question", Reason: fmt.Sprintf("must be 1 to %d characters of text", maxQuestion)})
	}
	var run *GuideRun
	if err == nil {
		run, err = h.Store.Ask(r.Context(), owner(r), id, q, h.Settings.QuestionsPerDay, time.Now().UTC())
	}
	if err != nil {
		guideFail(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusAccepted, run)
}
