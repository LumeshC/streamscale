package sites

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/LumeshC/streamscale/analytics-api/internal/auth"
	"github.com/LumeshC/streamscale/analytics-api/internal/extraction"
	"github.com/LumeshC/streamscale/analytics-api/internal/httpx"
	"github.com/LumeshC/streamscale/pkg/netguard"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

// Handler serves /v1/sites and /v1/reports.
type Handler struct {
	Store    *Postgres
	Auth     *auth.Service
	Limiter  extraction.SubmitLimiter
	Policy   netguard.Policy
	Settings Settings
	Metrics  *Metrics
	Verifier *Verifier // P0-2
}

// Routes returns the routes of this package.
func (h *Handler) Routes() []httpx.MethodRoute {
	r := h.Auth.Require
	routes := []httpx.MethodRoute{
		{Method: http.MethodGet, Path: "/v1/sites", Handler: r(h.listSites)},
		{Method: http.MethodPost, Path: "/v1/sites", Handler: r(h.addSite)},
		{Method: http.MethodGet, Path: "/v1/sites/{site_id}", Handler: r(h.getSite)},
		{Method: http.MethodPatch, Path: "/v1/sites/{site_id}", Handler: r(h.changeSite)},
		{Method: http.MethodDelete, Path: "/v1/sites/{site_id}", Handler: r(h.deleteSite)},
		{Method: http.MethodGet, Path: "/v1/sites/{site_id}/installation", Handler: r(h.installation)},
		{Method: http.MethodPost, Path: "/v1/sites/{site_id}/verify", Handler: r(h.verify)},
		{Method: http.MethodGet, Path: "/v1/sites/{site_id}/stats", Handler: r(h.stats)},
		{Method: http.MethodDelete, Path: "/v1/sites/{site_id}/stats", Handler: r(h.deleteStats)},
		{Method: http.MethodGet, Path: "/v1/sites/{site_id}/stats/{dimension}", Handler: r(h.statsValues)},
		{Method: http.MethodGet, Path: "/v1/sites/{site_id}/reliability", Handler: r(h.reliability)},
		{Method: http.MethodGet, Path: "/v1/sites/{site_id}/weeks", Handler: r(h.listWeeks)},
		{Method: http.MethodGet, Path: "/v1/sites/{site_id}/reports", Handler: r(h.listReports)},
		{Method: http.MethodPost, Path: "/v1/sites/{site_id}/reports", Handler: r(h.startReport)},
		{Method: http.MethodGet, Path: "/v1/reports/{report_id}", Handler: r(h.getReport)},
		{Method: http.MethodGet, Path: "/v1/reports/{report_id}/pages", Handler: r(h.listPages)},
		{Method: http.MethodGet, Path: "/v1/reports/{report_id}/findings", Handler: r(h.listFindings)},
		{Method: http.MethodGet, Path: "/v1/reports/{report_id}/compare", Handler: r(h.compareReport)},
		{Method: http.MethodGet, Path: "/v1/reports/{report_id}/download", Handler: r(h.download)},
		{Method: http.MethodPost, Path: "/v1/reports/{report_id}/cancel", Handler: r(h.cancelReport)},
	}
	return append(routes, h.guideRoutes()...)
}

// ---- response shapes ----

type reportView struct {
	ReportID    string     `json:"report_id"`
	SiteID      string     `json:"site_id"`
	Status      string     `json:"status"`
	EndReason   *string    `json:"end_reason"`
	Host        string     `json:"host"`
	PageLimit   int        `json:"page_limit"`
	Truncated   bool       `json:"truncated"`
	Pages       Counts     `json:"pages"`
	Measuring   bool       `json:"measuring"` // all pages were read; load times are being measured
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	CompletedAt *time.Time `json:"completed_at"`
	Summary     *Summary   `json:"summary"`
}

type siteView struct {
	SiteID       string       `json:"site_id"`
	URL          string       `json:"url"`
	Host         string       `json:"host"`
	Name         string       `json:"name"`
	CreatedAt    time.Time    `json:"created_at"`
	LatestReport *reportView  `json:"latest_report"`
	PageLimit    pageLimits   `json:"page_limit"`
	Tracking     bool         `json:"tracking"`
	TimeZone     string       `json:"time_zone"`
	LastVisitAt  *time.Time   `json:"last_visit_at"`
	LimitedAt    *time.Time   `json:"visits_limited_at"`
	SpikeAt      *time.Time   `json:"visits_spike_at"`
	Expected     *string      `json:"expected_text"` // Phase 15.2
	Monitoring   MonitorState `json:"monitoring"`    // Phase 15.2
	Business     *string      `json:"business"`      // Phase 15.3
	Verification verifyView   `json:"verification"`  // P0-2
}

// pageLimits are the pages a report reads if nothing else is asked for, and the most that may be asked for.
type pageLimits struct {
	Default int `json:"default"`
	Max     int `json:"max"`
}

type pageView struct {
	URL         string     `json:"url"`
	Kind        string     `json:"kind"`
	Status      string     `json:"status"`
	Depth       *int       `json:"depth"`
	HTTPStatus  *int       `json:"http_status"`
	FinalURL    *string    `json:"final_url"`
	ContentType *string    `json:"content_type"`
	Title       *string    `json:"title"`
	FetchMS     *int       `json:"fetch_ms"`
	Bytes       *int64     `json:"bytes"`
	ErrorCode   *string    `json:"error_code"`
	ReadAt      *time.Time `json:"read_at"`
	Redirects   *int       `json:"redirects"`
	LinksIn     int        `json:"links_in"`
	Facts       *facts     `json:"facts"`
}

func viewPages(pages []Page) []pageView {
	views := make([]pageView, len(pages))
	for i, g := range pages {
		views[i] = pageView{URL: g.URL, Kind: g.Kind, Status: g.Status, Depth: g.Depth, HTTPStatus: g.HTTPStatus,
			FinalURL: g.FinalURL, ContentType: g.ContentType, Title: g.Title, FetchMS: g.FetchMS, Bytes: g.Bytes,
			ErrorCode: g.ErrorCode, ReadAt: g.ReadAt, Redirects: g.Redirects, LinksIn: g.LinksIn, Facts: g.Facts}
	}
	return views
}

type findingView struct {
	Check
	URL     *string        `json:"url"` // nil: the website as a whole
	Details map[string]any `json:"details"`
}

func viewFindings(fs []Finding) []findingView {
	views := make([]findingView, len(fs))
	for i, f := range fs {
		views[i] = findingView{Check: checkByID[f.Check], URL: f.URL, Details: f.Details}
	}
	return views
}

func viewReport(r Report) reportView {
	return reportView{ReportID: r.ID, SiteID: r.SiteID, Status: r.Status, EndReason: r.EndReason, Host: r.Host,
		PageLimit: r.PageLimit, Truncated: r.Truncated, Pages: r.Counts, Measuring: r.Measuring > 0, CreatedAt: r.CreatedAt.UTC(),
		UpdatedAt: r.UpdatedAt.UTC(), CompletedAt: r.CompletedAt, Summary: r.Summary}
}

func (h *Handler) viewSite(s Site) siteView {
	v := siteView{SiteID: s.ID, URL: s.URL, Host: s.Host, Name: s.Name, CreatedAt: s.CreatedAt.UTC(),
		PageLimit: pageLimits{h.Settings.DefaultPages, h.Settings.MaxPages},
		Tracking:  s.Tracking, TimeZone: s.TimeZone, LastVisitAt: s.LastVisit, LimitedAt: s.Limited, SpikeAt: s.Spike, Expected: s.Expected, Monitoring: s.Monitor, Business: s.Business}
	v.Monitoring.settle(time.Now(), missedChecks*h.Settings.CheckEvery)
	v.Verification = h.viewVerification(s, time.Now())
	if s.Latest != nil {
		r := viewReport(*s.Latest)
		v.LatestReport = &r
	}
	return v
}

// ---- requests ----

func owner(r *http.Request) string { return auth.FromContext(r.Context()).ID }

// operator reports whether the request comes from an admin or a service key, who need not verify websites.
func operator(r *http.Request) bool {
	p := auth.FromContext(r.Context())
	return p.Role == "admin" || p.Role == "service"
}

// withSiteID returns r with the path value site_id set.
func withSiteID(r *http.Request, id string) *http.Request {
	r2 := r.Clone(r.Context())
	r2.SetPathValue("site_id", id)
	return r2
}

// pathID returns a path value that must be an ID; anything else cannot exist.
func pathID(r *http.Request, name string) (string, error) {
	id, err := uuid.Parse(r.PathValue(name))
	if err != nil {
		return "", ErrNotFound
	}
	return id.String(), nil
}

func readJSON(r *http.Request, v any) error {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/json" {
		return httpx.NewError(http.StatusUnsupportedMediaType, httpx.CodeUnsupportedMediaType,
			"Content-Type must be application/json")
	}
	return decode(r, v)
}

func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil || dec.More() {
		return httpx.InvalidBody(httpx.FieldError{Field: "body", Reason: "invalid JSON or unknown field"})
	}
	return nil
}

func fail(w http.ResponseWriter, r *http.Request, err error) {
	var ae *httpx.APIError
	var pgErr *pgconn.PgError
	conflict := func(code, msg string) error { return httpx.NewError(http.StatusConflict, code, msg) }
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled),
		errors.As(err, &ae), errors.As(err, &pgErr): // SQL errors are bugs: 500, cause logged
	case errors.Is(err, ErrNotFound):
		err = httpx.NotFound("website or report not found")
	case errors.Is(err, extraction.ErrOwnerGone):
		err = httpx.NewError(http.StatusUnauthorized, httpx.CodeUnauthorized, err.Error())
	case errors.Is(err, ErrSiteExists):
		err = conflict("site_exists", "this website is already in your list")
	case errors.Is(err, ErrTooManySites):
		err = conflict("site_limit", fmt.Sprintf("at most %d websites per user", maxSites))
	case errors.Is(err, ErrNoChecks):
		err = conflict("checks_unavailable", "this StreamScale is not set up to check websites regularly")
	case errors.Is(err, ErrNoVerifier):
		err = conflict("verification_unavailable", "this StreamScale is not set up to verify websites")
	case errors.Is(err, ErrUnverified):
		err = httpx.NewError(http.StatusForbidden, httpx.CodeSiteUnverified, fmt.Sprintf(
			"verify that this is your website first: until then it gets one report of at most %d pages and no regular checks",
			unverifiedPages))
	case errors.Is(err, ErrFreeReportUsed):
		err = httpx.NewError(http.StatusForbidden, httpx.CodeSiteUnverified,
			"verify that this is your website to run more reports: an unverified website gets one")
	case errors.Is(err, ErrReportRunning):
		err = conflict("report_running", "a report for this website is already running")
	case errors.Is(err, ErrTooManyReports):
		err = conflict("report_limit", fmt.Sprintf("at most %d reports can run at once", maxRunning))
	default:
		err = httpx.Unavailable("report storage is unavailable", err)
	}
	httpx.WriteError(w, r, err)
}

func noStore(w http.ResponseWriter) { w.Header().Set("Cache-Control", "no-store") }

// ---- websites ----

func (h *Handler) listSites(w http.ResponseWriter, r *http.Request) {
	if err := httpx.ParseQuery(r).Err(); err != nil {
		fail(w, r, err)
		return
	}
	sites, err := h.Store.Sites(r.Context(), owner(r), "")
	if err != nil {
		fail(w, r, err)
		return
	}
	views := make([]siteView, len(sites))
	for i, s := range sites {
		views[i] = h.viewSite(s)
	}
	noStore(w)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"data": views,
		// Without a public collector address there is no line of code to offer.
		"counts_visitors": h.Settings.CollectorURL != "",
	})
}

func (h *Handler) addSite(w http.ResponseWriter, r *http.Request) {
	var body struct {
		URL        string `json:"url"`
		Name       string `json:"name"`
		Authorized bool   `json:"authorized"`
	}
	if err := readJSON(r, &body); err != nil {
		fail(w, r, err)
		return
	}
	site, err := h.newSite(body.URL, body.Name, body.Authorized)
	if err == nil {
		err = h.Store.AddSite(r.Context(), owner(r), site, operator(r))
	}
	if err == nil { // the stored row: its verification code, or that of the same website added before
		site, err = h.site(withSiteID(r, site.ID))
	}
	if err != nil {
		fail(w, r, err)
		return
	}
	w.Header().Set("Location", "/v1/sites/"+site.ID)
	httpx.WriteJSON(w, http.StatusCreated, h.viewSite(site))
}

// newSite validates a request to add a website. An address without a scheme gets https.
func (h *Handler) newSite(rawURL, name string, authorized bool) (Site, error) {
	var errs []httpx.FieldError
	rawURL = strings.TrimSpace(rawURL)
	if rawURL != "" && !strings.Contains(rawURL, "://") {
		rawURL = "https://" + rawURL
	}
	a, err := parseAddress(h.Policy, rawURL)
	switch {
	case rawURL == "":
		errs = append(errs, httpx.FieldError{Field: "url", Reason: "is required"})
	case err != nil:
		errs = append(errs, httpx.FieldError{Field: "url", Reason: extraction.URLReason(netguard.ReasonOf(err))})
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = httpx.CleanText(a.Host, 100)
	}
	if !httpx.ValidText(name) || utf8.RuneCountInString(name) > 100 {
		errs = append(errs, httpx.FieldError{Field: "name", Reason: "must be at most 100 characters of text"})
	}
	if !authorized {
		errs = append(errs, httpx.FieldError{Field: "authorized",
			Reason: "must be true: confirm that you may have this website scanned"})
	}
	if len(errs) > 0 {
		return Site{}, httpx.InvalidBody(errs...)
	}
	return Site{ID: uuid.NewString(), URL: a.URL, Host: a.Host, Name: name, CreatedAt: time.Now().UTC(),
		Tracking: true, TimeZone: "UTC"}, nil
}

// site returns the website of a request.
func (h *Handler) site(r *http.Request) (Site, error) {
	id, err := pathID(r, "site_id")
	if err != nil {
		return Site{}, err
	}
	sites, err := h.Store.Sites(r.Context(), owner(r), id)
	if err == nil && len(sites) == 0 {
		err = ErrNotFound
	}
	if err != nil {
		return Site{}, err
	}
	return sites[0], nil
}

func (h *Handler) getSite(w http.ResponseWriter, r *http.Request) {
	s, err := h.site(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	noStore(w)
	httpx.WriteJSON(w, http.StatusOK, h.viewSite(s))
}

func (h *Handler) changeSite(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name     *string `json:"name"`
		TimeZone *string `json:"time_zone"`
		Tracking *bool   `json:"tracking"`
		NewKey   bool    `json:"new_key"`
		Monitor  *bool   `json:"monitoring"`
		Expected *string `json:"expected_text"`
		Business *string `json:"business"`
	}
	id, err := pathID(r, "site_id")
	if err == nil {
		err = readJSON(r, &body)
	}
	c := SiteChange{Name: body.Name, TimeZone: body.TimeZone, Tracking: body.Tracking, NewKey: body.NewKey,
		Monitor: body.Monitor, Expected: body.Expected, Business: body.Business}
	if err == nil {
		err = c.check()
	}
	if err == nil && c.Monitor != nil && *c.Monitor && h.Settings.CheckEvery <= 0 {
		err = ErrNoChecks
	}
	if err == nil {
		err = h.Store.ChangeSite(r.Context(), owner(r), id, c, h.Settings.VisitDays)
	}
	if err != nil {
		fail(w, r, err)
		return
	}
	h.getSite(w, r)
}

var badZone = httpx.FieldError{Field: "time_zone", Reason: "must be a time zone name such as Europe/Berlin or UTC"}

// check validates a change and tidies the name.
func (c *SiteChange) check() error {
	var errs []httpx.FieldError
	if c.Name == nil && c.TimeZone == nil && c.Tracking == nil && c.Monitor == nil && c.Expected == nil && c.Business == nil && !c.NewKey {
		errs = append(errs, httpx.FieldError{Field: "body", Reason: "nothing to change"})
	}
	if c.Name != nil {
		name := strings.TrimSpace(*c.Name)
		c.Name = &name
		if name == "" || !httpx.ValidText(name) || utf8.RuneCountInString(name) > 100 {
			errs = append(errs, httpx.FieldError{Field: "name", Reason: "must be 1 to 100 characters of text"})
		}
	}
	if c.TimeZone != nil && !validZone(*c.TimeZone) {
		errs = append(errs, badZone)
	}
	if c.Expected != nil {
		text := strings.TrimSpace(*c.Expected)
		c.Expected = &text
		if text != "" && (!httpx.ValidText(text) || utf8.RuneCountInString(text) > 200 || utf8.RuneCountInString(plain(text)) < 2) {
			errs = append(errs, httpx.FieldError{Field: "expected_text", Reason: "must be 2 to 200 characters of text, or empty"})
		}
	}
	if c.Business != nil {
		text := strings.TrimSpace(*c.Business)
		c.Business = &text
		if text != "" && (!httpx.ValidText(text) || strings.ContainsAny(text, "\r\n\t") || utf8.RuneCountInString(text) > maxBusiness) {
			errs = append(errs, httpx.FieldError{Field: "business", Reason: fmt.Sprintf("must be one line of at most %d characters, or empty", maxBusiness)})
		}
	}
	if len(errs) > 0 {
		return httpx.InvalidBody(errs...)
	}
	return nil
}

// validZone accepts names of the IANA database. "" and "Local" would mean the server's own zone.
func validZone(name string) bool {
	if name == "" || name == "Local" || len(name) > 64 {
		return false
	}
	_, err := time.LoadLocation(name)
	return err == nil
}

// callSnippet keeps calls that a page makes before the script has loaded. Without it such a call would
// be an error, also when StreamScale cannot be reached.
const callSnippet = `<script>window.streamscale=window.streamscale||function(){(streamscale.q=streamscale.q||[]).push(arguments)};` +
	`streamscale.consent=streamscale.consent||function(y){streamscale("consent",y)}</script>`

type installationView struct {
	Tracking    bool       `json:"tracking"`
	Key         string     `json:"key"`
	Snippet     *string    `json:"snippet"` // nil: this StreamScale has no public collector address
	CallSnippet string     `json:"call_snippet"`
	LastVisitAt *time.Time `json:"last_visit_at"`
}

// installation returns the line the owner adds to the website.
func (h *Handler) installation(w http.ResponseWriter, r *http.Request) {
	s, err := h.site(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	v := installationView{Tracking: s.Tracking, Key: s.Key, LastVisitAt: s.LastVisit, CallSnippet: callSnippet}
	if h.Settings.CollectorURL != "" {
		line := fmt.Sprintf(`<script defer src="%s/s.js" data-site="%s"></script>`,
			html.EscapeString(h.Settings.CollectorURL), s.Key)
		v.Snippet = &line
	}
	noStore(w)
	httpx.WriteJSON(w, http.StatusOK, v)
}

func (h *Handler) deleteSite(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "site_id")
	if err == nil {
		err = h.Store.DeleteSite(r.Context(), owner(r), id)
	}
	if err != nil {
		fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- reports ----

func (h *Handler) listReports(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "site_id")
	var reps []Report
	if err == nil {
		reps, err = h.Store.Reports(r.Context(), owner(r), id)
	}
	if err != nil {
		fail(w, r, err)
		return
	}
	views := make([]reportView, len(reps))
	for i, rep := range reps {
		views[i] = viewReport(rep)
	}
	noStore(w)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": views})
}

func (h *Handler) startReport(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "site_id")
	if err != nil {
		fail(w, r, err)
		return
	}
	var body struct {
		PageLimit *int `json:"page_limit"`
	}
	if r.ContentLength != 0 { // the body is optional
		if err := readJSON(r, &body); err != nil {
			fail(w, r, err)
			return
		}
	}
	pages := 0 // the usual number: DefaultPages, or fewer for an unverified website
	if body.PageLimit != nil {
		pages = *body.PageLimit
	}
	if body.PageLimit != nil && (pages < 1 || pages > h.Settings.MaxPages) {
		fail(w, r, httpx.InvalidBody(httpx.FieldError{Field: "page_limit",
			Reason: fmt.Sprintf("must be an integer between 1 and %d", h.Settings.MaxPages)}))
		return
	}
	if ok, wait := h.Limiter.Allow(r.Context(), owner(r)); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		fail(w, r, httpx.NewError(http.StatusTooManyRequests, httpx.CodeRateLimited, "submission rate limit exceeded"))
		return
	}
	rep, err := h.Store.StartReport(r.Context(), owner(r), id, httpx.RequestID(r.Context()), h.Policy, pages,
		h.Settings.DefaultPages, time.Now().UTC(), h.Settings.Timeout)
	if err != nil {
		fail(w, r, err)
		return
	}
	h.Metrics.start()
	w.Header().Set("Location", "/v1/reports/"+rep)
	h.writeReport(w, r, http.StatusAccepted, rep)
}

func (h *Handler) writeReport(w http.ResponseWriter, r *http.Request, status int, id string) {
	rep, err := h.Store.GetReport(r.Context(), owner(r), id)
	if err != nil {
		fail(w, r, err)
		return
	}
	noStore(w)
	httpx.WriteJSON(w, status, viewReport(*rep))
}

func (h *Handler) getReport(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "report_id")
	if err != nil {
		fail(w, r, err)
		return
	}
	h.writeReport(w, r, http.StatusOK, id)
}

func (h *Handler) cancelReport(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "report_id")
	if err == nil {
		var ended bool
		if ended, err = h.Store.CancelReport(r.Context(), h.Policy, owner(r), id); ended {
			h.Metrics.ended(endCancelled)
		}
	}
	if err != nil {
		fail(w, r, err)
		return
	}
	h.writeReport(w, r, http.StatusOK, id)
}

type pageCursor struct {
	After int64 `json:"after"`
}

func (h *Handler) listPages(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "report_id")
	if err != nil {
		fail(w, r, err)
		return
	}
	q := httpx.ParseQuery(r, "kind", "status", "limit", "cursor")
	kind := q.Enum("kind", kindPage, kindPage, kindFile, kindSitemap)
	status := q.Enum("status", "", pagePending, pageReading, pageRead, pageRedirect, pageExternal, pageFailed, pageNotRead)
	limit := q.Int("limit", 100, 1, 500)
	var cur pageCursor
	q.Cursor(&cur)
	if err := q.Err(); err != nil {
		fail(w, r, err)
		return
	}
	pages, err := h.Store.Pages(r.Context(), owner(r), id, kind, status, cur.After, limit+1)
	if err != nil {
		fail(w, r, err)
		return
	}
	page := httpx.Page{Limit: limit}
	if len(pages) > limit {
		pages = pages[:limit]
		page.NextCursor = httpx.EncodeCursor(pageCursor{After: pages[limit-1].ID})
	}
	noStore(w)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": viewPages(pages), "page": page})
}

func (h *Handler) listFindings(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "report_id")
	if err != nil {
		fail(w, r, err)
		return
	}
	q := httpx.ParseQuery(r, "check", "severity", "limit", "cursor")
	check := q.String("check", "")
	if _, ok := checkByID[check]; check != "" && !ok {
		q.Fail("check", "is not a known check")
	}
	severity := q.Enum("severity", "", sevProblem, sevWarning, sevInfo)
	limit := q.Int("limit", 100, 1, 500)
	var cur pageCursor
	q.Cursor(&cur)
	if err := q.Err(); err != nil {
		fail(w, r, err)
		return
	}
	var found []Finding
	if _, err = h.Store.GetReport(r.Context(), owner(r), id); err == nil {
		found, err = h.Store.Findings(r.Context(), id, check, severity, cur.After, limit+1)
	}
	if err != nil {
		fail(w, r, err)
		return
	}
	page := httpx.Page{Limit: limit}
	if len(found) > limit {
		found = found[:limit]
		page.NextCursor = httpx.EncodeCursor(pageCursor{After: found[limit-1].ID})
	}
	noStore(w)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": viewFindings(found), "page": page})
}

type comparisonView struct {
	ReportID     string              `json:"report_id"`
	Previous     *reportView         `json:"previous"` // nil: nothing to compare with
	Findings     map[string]*Changes `json:"findings,omitempty"`
	Unchanged    int                 `json:"unchanged"`
	AddedPages   *PageChanges        `json:"added_pages"`
	RemovedPages *PageChanges        `json:"removed_pages"`
}

// compareReport returns what changed since the website's previous report.
func (h *Handler) compareReport(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "report_id")
	if err == nil {
		err = httpx.ParseQuery(r).Err()
	}
	if err != nil {
		fail(w, r, err)
		return
	}
	_, prev, c, err := h.Store.Compare(r.Context(), owner(r), id)
	if err != nil {
		fail(w, r, err)
		return
	}
	v := comparisonView{ReportID: id, Findings: c.Findings, Unchanged: c.Unchanged, AddedPages: c.AddedPages, RemovedPages: c.RemovedPages}
	if prev != nil {
		pv := viewReport(*prev)
		v.Previous = &pv
	}
	noStore(w)
	httpx.WriteJSON(w, http.StatusOK, v)
}

// download exports an ended report: everything as JSON, or its findings or pages as CSV.
func (h *Handler) download(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "report_id")
	if err != nil {
		fail(w, r, err)
		return
	}
	q := httpx.ParseQuery(r, "format", "table")
	format := q.Enum("format", "json", "json", "csv")
	table := q.Enum("table", "", "findings", "pages")
	if table != "" && format == "json" {
		q.Fail("table", "only applies to format=csv; JSON contains both")
	}
	if err := q.Err(); err != nil {
		fail(w, r, err)
		return
	}
	var found []Finding
	var pages []Page
	rep, err := h.Store.GetReport(r.Context(), owner(r), id)
	if err == nil && rep.Status == reportRunning {
		err = ErrReportRunning
	}
	if err == nil && table != "pages" {
		found, err = h.Store.Findings(r.Context(), id, "", "", 0, 0)
	}
	if err == nil && (table == "pages" || format == "json") {
		pages, err = h.Store.Pages(r.Context(), owner(r), id, "", "", 0, maxAddresses+1)
	}
	if err != nil {
		fail(w, r, err)
		return
	}
	name := "report-" + rep.Host
	if format == "csv" {
		name += map[bool]string{true: "-pages", false: "-findings"}[table == "pages"]
	}
	hd := w.Header()
	hd.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name + "." + format}))
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Cache-Control", "private, no-store")
	if format == "json" {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"report": viewReport(*rep), "findings": viewFindings(found),
			"pages": viewPages(pages)})
		return
	}
	hd.Set("Content-Type", "text/csv; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	rows := findingRows(found)
	if table == "pages" {
		rows = pageRows(pages)
	}
	// An error here means the client went away: the status line is already sent.
	_ = csv.NewWriter(w).WriteAll(rows)
}

func findingRows(found []Finding) [][]string {
	rows := [][]string{{"severity", "group", "check", "description", "url", "details"}}
	for _, f := range found {
		c := checkByID[f.Check]
		details := ""
		if len(f.Details) > 0 {
			b, _ := json.Marshal(f.Details) // came from JSON
			details = string(b)
		}
		rows = append(rows, []string{c.Severity, c.Group, c.ID, c.Title, extraction.CSVSafe(deref(f.URL, "")), details})
	}
	return rows
}

func pageRows(pages []Page) [][]string {
	num := func(n *int) string {
		if n == nil {
			return ""
		}
		return strconv.Itoa(*n)
	}
	rows := [][]string{{"url", "kind", "status", "depth", "http_status", "final_url", "title", "response_ms", "bytes",
		"links_in", "redirects", "error_code"}}
	for _, g := range pages {
		size := ""
		if g.Bytes != nil {
			size = strconv.FormatInt(*g.Bytes, 10)
		}
		rows = append(rows, []string{extraction.CSVSafe(g.URL), g.Kind, g.Status, num(g.Depth), num(g.HTTPStatus),
			extraction.CSVSafe(deref(g.FinalURL, "")), extraction.CSVSafe(deref(g.Title, "")), num(g.FetchMS), size,
			strconv.Itoa(g.LinksIn), num(g.Redirects), deref(g.ErrorCode, "")})
	}
	return rows
}
