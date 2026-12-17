package sites

// Phase 15.2: one check of a website: is its start page there?

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/LumeshC/streamscale/pkg/netguard"
	"golang.org/x/net/html"
	"golang.org/x/net/html/charset"
)

// What a check found. Unknown: the answer says nothing about what visitors get.
const (
	checkUp      = "up"
	checkDown    = "down"
	checkUnknown = "unknown"
)

const (
	probeTimeout   = 20 * time.Second // per attempt, redirects included
	probeRepeat    = 20 * time.Second // before a failed check is repeated
	probeRedirects = 5
	probeAgent     = "Mozilla/5.0 (compatible; StreamScaleBot/1.0; +https://github.com/LumeshC/streamscale)"
	egressHeader   = "X-StreamScale-Egress-Error"
	maxTextPage    = 2 << 20
	onlineFor      = 30 * time.Second // how long an answer of the reference addresses counts
)

// checkResult is the outcome of a check.
type checkResult struct {
	Result      string
	HTTPStatus  *int
	ErrorCode   *string
	ResponseMS  *int
	CertExpires *time.Time
	network     bool // no answer of the website: perhaps StreamScale's own connection is gone
}

func (r checkResult) failed(result, code string) checkResult {
	r.Result, r.ErrorCode = result, &code
	return r
}

// egressError is a refusal or failure that the egress proxy reports.
type egressError struct{ code string }

func (e *egressError) Error() string { return "egress proxy: " + e.code }

var errRedirects = errors.New("too many redirects")

// Prober asks websites through the egress proxy.
type Prober struct {
	client *http.Client
	policy netguard.Policy
	Repeat time.Duration // before a failed check is repeated (default 20 s)

	references []string // asked if a website does not answer at all

	mu       sync.Mutex
	onlineAt time.Time
	online   bool
}

// NewProber returns a Prober that reaches websites through the proxy at proxyURL.
func NewProber(proxyURL string, references []string, policy netguard.Policy) (*Prober, error) {
	u, err := url.Parse(proxyURL)
	if err != nil || u.Scheme != "http" || u.Host == "" {
		return nil, fmt.Errorf("the egress proxy's address must look like http://host:port")
	}
	p := &Prober{policy: policy, references: references, Repeat: probeRepeat}
	p.client = &http.Client{
		Timeout: probeTimeout,
		Transport: &http.Transport{
			Proxy:                  http.ProxyURL(u),
			DisableKeepAlives:      true, // every check is a new visitor
			MaxResponseHeaderBytes: 256 << 10,
			OnProxyConnectResponse: func(_ context.Context, _ *url.URL, _ *http.Request, res *http.Response) error {
				if code := res.Header.Get(egressHeader); code != "" {
					return &egressError{code}
				}
				return nil
			},
		},
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) > probeRedirects {
				return errRedirects
			}
			if _, err := policy.NormalizeURL(r.URL.String()); err != nil {
				return &egressError{"blocked_destination"}
			}
			return nil
		},
	}
	return p, nil
}

// Check asks for a website's start page. Only a second failure in a row counts as one, and only if
// StreamScale itself is connected. text must be on the page, unless it is empty.
func (p *Prober) Check(ctx context.Context, address, text string) checkResult {
	r := p.once(ctx, address, text)
	if r.Result == checkDown {
		select {
		case <-ctx.Done():
			return r
		case <-time.After(p.Repeat):
		}
		r = p.once(ctx, address, text)
	}
	if r.Result == checkDown && r.network && !p.connected(ctx) {
		r = r.failed(checkUnknown, "no_connection")
	}
	return r
}

func (p *Prober) once(ctx context.Context, address, text string) (r checkResult) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return r.failed(checkUnknown, "invalid_url")
	}
	req.Header.Set("User-Agent", probeAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,*/*;q=0.8")
	req.Header.Set("Cache-Control", "no-cache")
	client := *p.client
	client.Jar, _ = cookiejar.New(nil) // some websites redirect until their cookie comes back
	start := time.Now()
	res, err := client.Do(req)
	if err != nil {
		return judgeError(err)
	}
	ms := int(time.Since(start).Milliseconds())
	defer func() { _ = res.Body.Close() }()
	if text == "" || res.StatusCode >= 400 {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
	}
	if code := res.Header.Get(egressHeader); code != "" {
		return judgeError(&egressError{code})
	}
	r.HTTPStatus = &res.StatusCode
	if res.TLS != nil && len(res.TLS.PeerCertificates) > 0 {
		until := res.TLS.PeerCertificates[0].NotAfter.UTC()
		r.CertExpires = &until
	}
	switch s := res.StatusCode; {
	case s < 400:
		if text != "" {
			found, whole, err := hasText(res.Body, res.Header.Get("Content-Type"), text)
			switch {
			case err != nil:
				why := judgeError(err)
				r.network = why.network
				return r.failed(why.Result, *why.ErrorCode)
			case !found && whole:
				r.network = true // the sign-in page of a Wi-Fi does not have it either
				return r.failed(checkDown, "text_missing")
			case !found:
				return r.failed(checkUnknown, "response_too_large")
			}
		}
		r.Result, r.ResponseMS = checkUp, &ms
	case broken(s):
		return r.failed(checkDown, fmt.Sprintf("http_%d", s))
	default: // the website answers, but not to StreamScale
		return r.failed(checkUnknown, fmt.Sprintf("http_%d", s))
	}
	return r
}

// hasText looks for text among what a page says, its title included, without regard to case and spaces. whole is false if
// the page was too long to read to its end.
func hasText(body io.Reader, contentType, text string) (found, whole bool, err error) {
	limited := &io.LimitedReader{R: body, N: maxTextPage}
	utf8, err := charset.NewReader(limited, contentType)
	if errors.Is(err, io.EOF) {
		return false, true, nil // an empty page
	} else if err != nil {
		return false, false, err
	}
	var page strings.Builder
	z := html.NewTokenizer(utf8)
	for hidden := false; ; {
		switch z.Next() {
		case html.ErrorToken:
			if err := z.Err(); !errors.Is(err, io.EOF) {
				return false, false, err
			}
			return strings.Contains(page.String(), plain(text)), limited.N > 0, nil
		case html.StartTagToken:
			name, _ := z.TagName()
			hidden = string(name) == "script" || string(name) == "style"
		case html.EndTagToken:
			hidden = false
		case html.TextToken:
			if !hidden {
				page.WriteString(plain(string(z.Text())))
			}
		}
	}
}

// plain is text in small letters without spaces and invisible characters.
func plain(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return unicode.ToLower(r)
	}, s)
}

// judgeError tells what a request without an answer means.
func judgeError(err error) (r checkResult) {
	var (
		egress    *egressError
		invalid   x509.CertificateInvalidError
		host      x509.HostnameError
		authority x509.UnknownAuthorityError
		record    tls.RecordHeaderError
		alert     tls.AlertError
		op        *net.OpError
		timeout   net.Error
	)
	switch {
	case errors.As(err, &egress):
		switch egress.code {
		case "dns_not_found", "upstream_connect_failed", "upstream_timeout":
			r.network = true
			return r.failed(checkDown, egress.code)
		}
		return r.failed(checkUnknown, egress.code) // refused by StreamScale's own rules or limits
	case errors.Is(err, errRedirects):
		return r.failed(checkDown, "too_many_redirects")
	case errors.As(err, &invalid) && invalid.Reason == x509.Expired:
		r.network = true // the sign-in page of a Wi-Fi has another certificate, too
		return r.failed(checkDown, "certificate_expired")
	case errors.As(err, &host):
		r.network = true
		return r.failed(checkDown, "certificate_wrong_host")
	case errors.As(err, &authority), errors.As(err, &invalid):
		// Browsers fetch missing intermediate certificates themselves, so visitors may see nothing of it.
		return r.failed(checkUnknown, "certificate_unknown")
	case errors.As(err, &op) && (op.Op == "dial" || op.Op == "proxyconnect"):
		return r.failed(checkUnknown, "checker_unavailable") // only the proxy is ever dialed
	case errors.As(err, &timeout) && timeout.Timeout():
		r.network = true
		return r.failed(checkDown, "upstream_timeout")
	case errors.As(err, &record), errors.As(err, &alert):
		r.network = true
		return r.failed(checkDown, "tls_failed")
	}
	r.network = true
	return r.failed(checkDown, "connection_lost")
}

// connected tells whether one of the reference addresses answers, whatever it says.
func (p *Prober) connected(ctx context.Context) bool {
	if len(p.references) == 0 {
		return true
	}
	p.mu.Lock() // the checks of many websites wait for one answer
	defer p.mu.Unlock()
	if time.Since(p.onlineAt) < onlineFor {
		return p.online
	}
	p.online = false
	for _, a := range p.references {
		if r := p.once(ctx, a, ""); r.HTTPStatus != nil {
			p.online = true
			break
		}
	}
	p.onlineAt = time.Now()
	return p.online
}
