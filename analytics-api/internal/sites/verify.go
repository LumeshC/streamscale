package sites

// P0-2: website ownership. Before StreamScale reads a whole website or watches it, its owner shows that they
// control it: a TXT record in its DNS, a meta tag on its start page, or a file at a fixed address. Until then a
// website gets one report of at most unverifiedPages pages and no regular checks. Websites added before P0-2 keep
// everything during a grace period. Admins and service keys are trusted operators.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LumeshC/streamscale/analytics-api/internal/httpx"
	"github.com/jackc/pgx/v5"
	"golang.org/x/net/html"
	"golang.org/x/net/html/charset"
)

const (
	unverifiedPages = 25 // pages of an unverified website's one report
	verifyTimeout   = 15 * time.Second
	verifyFilePath  = "/.well-known/streamscale-verify.txt"
	verifyMetaName  = "streamscale-verify"
	verifyTXTPrefix = "streamscale-verify="
	maxVerifyFile   = 4 << 10
	maxVerifyPage   = 2 << 20

	methodDNS      = "dns"
	methodMeta     = "meta"
	methodFile     = "file"
	methodOperator = "operator"
)

var (
	// ErrUnverified: the website has not been verified and its grace period is over (or it never had one).
	ErrUnverified = errors.New("website not verified")
	// ErrFreeReportUsed: the one report of an unverified website was already started.
	ErrFreeReportUsed = errors.New("the report of an unverified website was used")
	// ErrNoVerifier: this StreamScale cannot reach websites to verify them.
	ErrNoVerifier = errors.New("website verification is not set up")
)

// Verification is the site_verifications row of a website.
type Verification struct {
	Token      string
	VerifiedAt *time.Time
	Method     *string
	GraceUntil *time.Time
	FreeReport *time.Time
	CheckedAt  *time.Time
	CheckError *string
}

func (v *Verification) fields() []any {
	return []any{&v.Token, &v.VerifiedAt, &v.Method, &v.GraceUntil, &v.FreeReport, &v.CheckedAt, &v.CheckError}
}

// verificationCols are the columns of fields, of a site_verifications row joined as v.
const verificationCols = `COALESCE(v.token, ''), v.verified_at, v.method, v.grace_until, v.free_report_at, v.checked_at, v.check_error`

// joinVerification joins a website s with its verification v.
const joinVerification = ` LEFT JOIN site_verifications v ON v.owner = s.owner AND v.host = s.host`

// rightsSQL is true for a website v with every feature at time $now.
func rightsSQL(now string) string {
	return `(v.verified_at IS NOT NULL OR v.grace_until > ` + now + `)`
}

// Full reports whether the website has every feature at now.
func (v Verification) Full(now time.Time) bool {
	return v.VerifiedAt != nil || (v.GraceUntil != nil && v.GraceUntil.After(now))
}

// ---- the checks ----

// attempt is the outcome of one way of verifying.
type attempt struct {
	Method string `json:"method"`
	Found  bool   `json:"found"`
	Reason string `json:"reason"` // found, missing, wrong_value, other_host, http_404, unreachable, …
}

// Verifier asks a website whether it carries a code.
type Verifier struct {
	// Get fetches an address through the egress proxy: status, final address, at most limit bytes of the body.
	Get func(ctx context.Context, address string, limit int64) (status int, final *url.URL, body []byte, err error)
	// LookupTXT returns the TXT records of a name.
	LookupTXT func(ctx context.Context, name string) ([]string, error)
}

// Check tries the three ways at once. method is the first that found token, in the order dns, meta, file; "" if none.
func (vf *Verifier) Check(ctx context.Context, start, host, token string) (method string, tries []attempt) {
	if len(token) < 32 { // never an empty or short code: anything would match it
		return "", []attempt{{Method: methodDNS, Reason: "no_code"}, {Method: methodMeta, Reason: "no_code"},
			{Method: methodFile, Reason: "no_code"}}
	}
	tries = make([]attempt, 3)
	var wg sync.WaitGroup
	wg.Go(func() { tries[0] = vf.dns(ctx, host, token) })
	wg.Go(func() { tries[1] = vf.meta(ctx, start, host, token) })
	wg.Go(func() { tries[2] = vf.file(ctx, start, host, token) })
	wg.Wait()
	for _, t := range tries {
		if t.Found {
			return t.Method, tries
		}
	}
	return "", tries
}

func (vf *Verifier) dns(ctx context.Context, host, token string) attempt {
	a := attempt{Method: methodDNS}
	ctx, cancel := context.WithTimeout(ctx, verifyTimeout)
	defer cancel()
	name := host
	if h, _, err := net.SplitHostPort(host); err == nil {
		name = h
	}
	records, err := vf.LookupTXT(ctx, name)
	var dnsErr *net.DNSError
	switch {
	case errors.As(err, &dnsErr) && dnsErr.IsNotFound:
		a.Reason = "missing"
		return a
	case err != nil:
		a.Reason = "dns_failed"
		return a
	}
	a.Reason = "missing"
	for _, r := range records {
		r = strings.TrimSpace(r)
		if v, ok := strings.CutPrefix(r, verifyTXTPrefix); ok {
			if strings.TrimSpace(v) == token {
				a.Found, a.Reason = true, "found"
				return a
			}
			a.Reason = "wrong_value"
		}
	}
	return a
}

// fetch asks for address and checks that the answer came from the website itself.
func (vf *Verifier) fetch(ctx context.Context, a *attempt, address, host string, limit int64) []byte {
	ctx, cancel := context.WithTimeout(ctx, verifyTimeout)
	defer cancel()
	status, final, body, err := vf.Get(ctx, address, limit)
	switch {
	case err != nil:
		a.Reason = "unreachable"
		var egress *egressError
		if errors.As(err, &egress) {
			a.Reason = egress.code
		}
		return nil
	case final == nil || strings.TrimPrefix(strings.ToLower(final.Host), "www.") != host:
		a.Reason = "other_host" // a redirect to another website proves nothing about this one
		return nil
	case status != http.StatusOK:
		a.Reason = fmt.Sprintf("http_%d", status)
		return nil
	}
	return body
}

func (vf *Verifier) file(ctx context.Context, start, host, token string) attempt {
	a := attempt{Method: methodFile}
	u, err := url.Parse(start)
	if err != nil {
		a.Reason = "invalid_url"
		return a
	}
	body := vf.fetch(ctx, &a, u.Scheme+"://"+u.Host+verifyFilePath, host, maxVerifyFile)
	if body == nil {
		return a
	}
	a.Reason = "wrong_value"
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), verifyTXTPrefix))
		if line == token {
			a.Found, a.Reason = true, "found"
			break
		}
	}
	return a
}

func (vf *Verifier) meta(ctx context.Context, start, host, token string) attempt {
	a := attempt{Method: methodMeta}
	body := vf.fetch(ctx, &a, start, host, maxVerifyPage)
	if body == nil {
		return a
	}
	switch value, found := headMeta(body); {
	case !found:
		a.Reason = "missing"
	case value != token:
		a.Reason = "wrong_value"
	default:
		a.Found, a.Reason = true, "found"
	}
	return a
}

// headMeta returns the content of the verification meta tag in the head of a page. Tags in the body do not count:
// visitors may be able to put text there (comments, reviews).
func headMeta(page []byte) (content string, found bool) {
	r, err := charset.NewReader(bytes.NewReader(page), "text/html")
	if err != nil {
		return "", false
	}
	z := html.NewTokenizer(r)
	for {
		switch z.Next() {
		case html.ErrorToken:
			return content, found
		case html.StartTagToken, html.SelfClosingTagToken:
			name, more := z.TagName()
			switch string(name) {
			case "body":
				return content, found
			case "meta":
				var n, c string
				for more {
					var k, v []byte
					k, v, more = z.TagAttr()
					switch strings.ToLower(string(k)) {
					case "name":
						n = strings.ToLower(strings.TrimSpace(string(v)))
					case "content":
						c = strings.TrimSpace(string(v))
					}
				}
				if n == verifyMetaName {
					content, found = c, true
					if c != "" {
						return content, found
					}
				}
			}
		case html.EndTagToken:
			if name, _ := z.TagName(); string(name) == "head" {
				return content, found
			}
		}
	}
}

// Get fetches an address for a verification through the egress proxy, like a check.
func (p *Prober) Get(ctx context.Context, address string, limit int64) (int, *url.URL, []byte, error) {
	if _, err := p.policy.NormalizeURL(address); err != nil {
		return 0, nil, nil, &egressError{"blocked_destination"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("User-Agent", probeAgent)
	req.Header.Set("Accept", "text/html,text/plain;q=0.9,*/*;q=0.8")
	req.Header.Set("Cache-Control", "no-cache")
	client := *p.client
	client.Jar, _ = cookiejar.New(nil)
	res, err := client.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if code := res.Header.Get(egressHeader); code != "" {
		return 0, nil, nil, &egressError{code}
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, limit))
	if err != nil {
		return 0, nil, nil, err
	}
	return res.StatusCode, res.Request.URL, body, nil
}

// ---- storage ----

// addVerification makes sure the owner has a code for host. Operators' websites count as verified.
func addVerification(ctx context.Context, tx pgx.Tx, owner, host string, operator bool, now time.Time) error {
	_, err := tx.Exec(ctx, `INSERT INTO site_verifications (owner, host, verified_at, method)
		VALUES ($1, $2, CASE WHEN $3 THEN $4::timestamptz END, CASE WHEN $3 THEN 'operator' END)
		ON CONFLICT (owner, host) DO UPDATE SET
			method = COALESCE(site_verifications.method, EXCLUDED.method),
			verified_at = COALESCE(site_verifications.verified_at, EXCLUDED.verified_at)`, owner, host, operator, now)
	return err
}

// lockVerification returns the verification of a website of owner, locked until the transaction ends.
func lockVerification(ctx context.Context, tx pgx.Tx, owner, siteID string) (Verification, error) {
	var v Verification
	// Websites written by other means (the load tests) get their row now.
	if _, err := tx.Exec(ctx, `INSERT INTO site_verifications (owner, host) SELECT owner, host FROM sites
		WHERE site_id = $1 AND owner = $2 ON CONFLICT (owner, host) DO NOTHING`, siteID, owner); err != nil {
		return v, err
	}
	err := tx.QueryRow(ctx, `SELECT `+verificationCols+` FROM sites s JOIN site_verifications v
			ON v.owner = s.owner AND v.host = s.host
		WHERE s.site_id = $1 AND s.owner = $2 FOR UPDATE OF v`, siteID, owner).Scan(v.fields()...)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, ErrNotFound
	}
	return v, err
}

// EnsureVerification gives a website its code if it has none yet.
func (p *Postgres) EnsureVerification(ctx context.Context, owner, siteID string) error {
	return p.inTx(ctx, func(tx pgx.Tx) error {
		_, err := lockVerification(ctx, tx, owner, siteID)
		return err
	})
}

// VerifySite records the outcome of a check: method is "" if nothing was found.
func (p *Postgres) VerifySite(ctx context.Context, owner, siteID, method, problem string, now time.Time) error {
	return p.inTx(ctx, func(tx pgx.Tx) error {
		if _, err := lockVerification(ctx, tx, owner, siteID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE site_verifications v SET checked_at = $3,
				check_error = CASE WHEN $4 = '' THEN left(NULLIF($5, ''), 200) END,
				verified_at = CASE WHEN $4 = '' THEN v.verified_at ELSE COALESCE(v.verified_at, $3) END,
				method = CASE WHEN $4 = '' OR v.verified_at IS NOT NULL THEN v.method ELSE $4 END,
				grace_until = CASE WHEN $4 = '' THEN v.grace_until END
			FROM sites s WHERE s.site_id = $1 AND s.owner = $2 AND v.owner = s.owner AND v.host = s.host`,
			siteID, owner, now, method, problem)
		return err
	})
}

// StopUnverified switches the regular checks off where the grace period has ended without a verification.
func (p *Postgres) StopUnverified(ctx context.Context, now time.Time) (int, error) {
	rows, err := p.pool.Query(ctx, `SELECT s.site_id::text, s.time_zone FROM site_monitors m JOIN sites s USING (site_id)`+
		joinVerification+` WHERE m.enabled AND NOT COALESCE(`+rightsSQL("$1")+`, false)`, now)
	if err != nil {
		return 0, err
	}
	type due struct{ id, zone string }
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (d due, err error) { return d, r.Scan(&d.id, &d.zone) })
	if err != nil {
		return 0, err
	}
	stopped := 0
	for _, d := range list {
		err := p.inTx(ctx, func(tx pgx.Tx) error {
			var full bool // again, locked: the owner may have verified the website just now
			err := tx.QueryRow(ctx, `SELECT COALESCE(`+rightsSQL("$2")+`, false) FROM sites s`+joinVerification+`
				WHERE s.site_id = $1 FOR UPDATE OF s`, d.id, now).Scan(&full)
			if errors.Is(err, pgx.ErrNoRows) || (err == nil && full) {
				return nil
			}
			if err == nil {
				stopped++
				err = setMonitoring(ctx, tx, d.id, d.zone, false, now)
			}
			return err
		})
		if err != nil {
			return stopped, err
		}
	}
	return stopped, nil
}

// ---- API ----

// Verification states.
const (
	verifyVerified = "verified"
	verifyGrace    = "grace"   // added before P0-2: everything until grace_until
	verifyPending  = "pending" // limited until verified
)

type verifyView struct {
	Status     string     `json:"status"`
	Method     *string    `json:"method"`
	VerifiedAt *time.Time `json:"verified_at"`
	GraceUntil *time.Time `json:"grace_until"`
	CheckedAt  *time.Time `json:"checked_at"`
	CheckError *string    `json:"check_error"`
	// What an unverified website may still do.
	ReportPages    int  `json:"report_pages"`
	FreeReportUsed bool `json:"free_report_used"`
	// The three ways; the code is the same for all of them.
	Token       string `json:"token"`
	DNSName     string `json:"dns_name"`
	DNSValue    string `json:"dns_value"`
	MetaTag     string `json:"meta_tag"`
	FileURL     string `json:"file_url"`
	FileContent string `json:"file_content"`
}

func (h *Handler) viewVerification(s Site, now time.Time) verifyView {
	v := s.Verify
	out := verifyView{Status: verifyPending, Method: v.Method, VerifiedAt: v.VerifiedAt, CheckedAt: v.CheckedAt,
		CheckError: v.CheckError, ReportPages: unverifiedPages, FreeReportUsed: v.FreeReport != nil, Token: v.Token,
		DNSValue: verifyTXTPrefix + v.Token, FileContent: v.Token,
		MetaTag: `<meta name="` + verifyMetaName + `" content="` + v.Token + `">`}
	switch {
	case v.VerifiedAt != nil:
		out.Status, out.ReportPages = verifyVerified, h.Settings.MaxPages
	case v.Full(now):
		out.Status, out.GraceUntil, out.ReportPages = verifyGrace, v.GraceUntil, h.Settings.MaxPages
	}
	out.DNSName = s.Host
	if host, _, err := net.SplitHostPort(s.Host); err == nil {
		out.DNSName = host
	}
	if u, err := url.Parse(s.URL); err == nil {
		out.FileURL = u.Scheme + "://" + u.Host + verifyFilePath
	}
	return out
}

// verify looks for the website's code now. It answers with the website and what each way found.
func (h *Handler) verify(w http.ResponseWriter, r *http.Request) {
	s, err := h.site(r)
	if err == nil && h.Verifier == nil {
		err = ErrNoVerifier
	}
	if err != nil {
		fail(w, r, err)
		return
	}
	if s.Verify.VerifiedAt == nil {
		if ok, wait := h.Limiter.Allow(r.Context(), owner(r)); !ok {
			w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
			fail(w, r, httpx.NewError(http.StatusTooManyRequests, httpx.CodeRateLimited, "submission rate limit exceeded"))
			return
		}
	}
	if s.Verify.Token == "" { // written by other means: give it a code first
		if err := h.Store.EnsureVerification(r.Context(), owner(r), s.ID); err != nil {
			fail(w, r, err)
			return
		}
		if s, err = h.site(r); err != nil {
			fail(w, r, err)
			return
		}
	}
	var tries []attempt
	if s.Verify.VerifiedAt == nil { // once verified, it stays so
		var method string
		method, tries = h.Verifier.Check(r.Context(), s.URL, s.Host, s.Verify.Token)
		problem := ""
		if method == "" {
			problem = summarize(tries)
		}
		if r.Context().Err() != nil {
			fail(w, r, r.Context().Err())
			return
		}
		if err := h.Store.VerifySite(r.Context(), owner(r), s.ID, method, problem, time.Now().UTC()); err != nil {
			fail(w, r, err)
			return
		}
		if s, err = h.site(r); err != nil {
			fail(w, r, err)
			return
		}
		h.Metrics.verified(method != "")
	}
	noStore(w)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"site": h.viewSite(s), "attempts": tries})
}

// summarize says in one line what the ways found, for the website's list.
func summarize(tries []attempt) string {
	parts := make([]string, len(tries))
	for i, t := range tries {
		parts[i] = t.Method + ": " + t.Reason
	}
	return strings.Join(parts, ", ")
}
