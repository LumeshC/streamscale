// Package collect receives visits from websites. It is open to everyone, so it trusts nothing it
// is sent, says nothing about what it did, and has no access to accounts or the database.
package collect

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/LumeshC/streamscale/pkg/visit"
	"github.com/google/uuid"
)

const (
	maxBody   = 4 << 10
	maxPath   = 512
	maxUTM    = 100
	maxAction = 50
	maxKeys   = 50_000 // addresses and websites the limits remember
)

//go:embed script.js
var script []byte

// Options of a Handler.
type Options struct {
	Country                  func(netip.Addr) string
	Add                      func(visit.Event) bool
	Metrics                  *Metrics
	TrustedProxies           []netip.Prefix
	AddressRPS, AddressBurst int
	SiteRPS, SiteBurst       int
	SpikeVisits              int // visits per hour from one network that are many for a website; 0: never
}

// Handler serves the script and takes visits.
type Handler struct {
	o         Options
	addresses *limiter[netip.Prefix]
	sites     *limiter[string]
	spikes    *spikes
	etag      string
	now       func() time.Time
}

func New(o Options) *Handler {
	sum := sha256.Sum256(script)
	return &Handler{o: o, now: time.Now, etag: `"` + hex.EncodeToString(sum[:8]) + `"`,
		addresses: newLimiter[netip.Prefix](o.AddressRPS, o.AddressBurst, maxKeys),
		sites:     newLimiter[string](o.SiteRPS, o.SiteBurst, maxKeys),
		spikes:    newSpikes(o.SpikeVisits, maxKeys)}
}

// Mux returns the public routes.
func (h *Handler) Mux() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /s.js", h.serveScript)
	mux.HandleFunc("POST /collect", h.collect)
	return mux
}

func (h *Handler) serveScript(w http.ResponseWriter, r *http.Request) {
	hd := w.Header()
	hd.Set("Content-Type", "text/javascript; charset=utf-8")
	hd.Set("Cache-Control", "public, max-age=3600")
	hd.Set("ETag", h.etag)
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Cross-Origin-Resource-Policy", "cross-origin") // websites embed it
	hd.Set("Access-Control-Allow-Origin", "*")             // for websites that use crossorigin or integrity
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(script))
}

// collect answers 204 whatever happens: a caller learns nothing about keys, websites or limits.
func (h *Handler) collect(w http.ResponseWriter, r *http.Request) {
	h.o.Metrics.requests.WithLabelValues(h.take(w, r)).Inc()
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Cross-Origin-Resource-Policy", "cross-origin")
	w.WriteHeader(http.StatusNoContent)
}

// message is what the script sends.
type message struct {
	Key      string `json:"k"`
	Type     string `json:"t"`
	URL      string `json:"u"`
	Referrer string `json:"r"`
	Action   string `json:"a"`
	Cookie   string `json:"v"`
	New      int    `json:"n"` // 1: the cookie was just set
	Inside   int    `json:"i"` // 1: not the first page view since the page was loaded
}

func (h *Handler) take(w http.ResponseWriter, r *http.Request) string {
	addr, ok := h.visitor(r)
	if !ok {
		return invalid
	}
	if !h.addresses.allow(network(addr)) {
		return addressLimited
	}
	if r.Header.Get("Sec-GPC") == "1" || r.Header.Get("DNT") == "1" {
		return optedOut
	}
	device, browser, ok := agent(r.UserAgent())
	if !ok {
		return bot
	}
	var m message
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	if err := dec.Decode(&m); err != nil {
		return invalid
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return invalid
	}
	e, ok := event(m, r.Header.Get("Origin"))
	if !ok {
		return invalid
	}
	if !h.sites.allow(e.Key) {
		return siteLimited
	}
	if e.Spike = h.spikes.seen(e.Key, addr); e.Spike {
		h.o.Metrics.spikes.Inc()
	}
	e.ID, e.Time = uuid.NewString(), h.now().UTC().Truncate(time.Millisecond)
	e.Device, e.Browser = device, browser
	if h.o.Country != nil {
		e.Country = h.o.Country(addr)
	}
	if !h.o.Add(e) {
		return queueFull
	}
	return accepted
}

// event checks a message and keeps only what may be stored.
func event(m message, origin string) (visit.Event, bool) {
	if !visit.ValidKey(m.Key) || m.Cookie != "" && !visit.ValidKey(m.Cookie) {
		return visit.Event{}, false
	}
	u, err := url.Parse(m.URL)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return visit.Event{}, false
	}
	// Browsers set Origin themselves, so a page cannot report visits of another website by mistake.
	if !strings.EqualFold(origin, u.Scheme+"://"+u.Host) {
		return visit.Event{}, false
	}
	e := visit.Event{Version: visit.SchemaVersion, Key: m.Key, Type: m.Type, Host: hostOf(u), Path: pathOf(u)}
	if !validHost(e.Host) {
		return visit.Event{}, false
	}
	if m.Type == visit.PageView || m.Type == visit.Consent {
		q := u.Query()
		e.Source, e.Medium, e.Campaign = clean(q.Get("utm_source"), maxUTM), clean(q.Get("utm_medium"), maxUTM),
			clean(q.Get("utm_campaign"), maxUTM)
		ref := strings.TrimPrefix(strings.ToLower(m.Referrer), "www.")
		e.Entry = m.Inside != 1 && ref != siteName(e.Host)
		if e.Entry && validHost(ref) {
			e.Referrer = ref
		}
	}
	switch m.Type {
	case visit.PageView:
	case visit.Action:
		e.Action = clean(m.Action, maxAction)
		if e.Action == "" || utf8.RuneCountInString(m.Action) > maxAction {
			return visit.Event{}, false
		}
	case visit.Consent:
		if m.Cookie == "" {
			return visit.Event{}, false
		}
	default:
		return visit.Event{}, false
	}
	if m.Cookie != "" {
		e.Visitor = visit.VisitorHash(m.Key, m.Cookie)
		e.New = m.New == 1 && m.Type != visit.Action
	}
	return e, true
}

// hostOf writes a host the way websites are stored: lower case, without "www." or a default port.
func hostOf(u *url.URL) string {
	h := strings.ToLower(u.Host)
	if p := u.Port(); p == "" || p == "80" && u.Scheme == "http" || p == "443" && u.Scheme == "https" {
		h = strings.ToLower(u.Hostname())
	}
	return strings.TrimPrefix(h, "www.")
}

// siteName is a host without its port: the script sends referring addresses that way.
func siteName(host string) string {
	if i := strings.LastIndexByte(host, ':'); i > 0 {
		return host[:i]
	}
	return host
}

func validHost(h string) bool {
	if h == "" || len(h) > 253 {
		return false
	}
	for _, c := range h {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '.' && c != '-' && c != '_' && c != ':' {
			return false
		}
	}
	return true
}

// pathOf returns a readable path. Bytes that are not text stay escaped.
func pathOf(u *url.URL) string {
	p := u.Path
	if clean(p, len(p)) != p {
		p = u.EscapedPath()
	}
	if p == "" {
		return "/"
	}
	return cut(p, maxPath)
}

// clean returns text without control characters and surrounding space, shortened to max characters.
func clean(s string, max int) string {
	s = strings.Map(func(c rune) rune {
		if c == utf8.RuneError || !unicode.IsPrint(c) {
			return -1
		}
		return c
	}, s)
	return strings.TrimSpace(cut(strings.TrimSpace(s), max))
}

func cut(s string, max int) string {
	n := 0
	for i := range s {
		if n == max {
			return s[:i]
		}
		n++
	}
	return s
}

// visitor returns the visitor's address: the sender's, or, behind a trusted proxy, the last one in
// X-Forwarded-For that is not such a proxy. It is used for the limits, spikes and the country, then forgotten.
func (h *Handler) visitor(r *http.Request) (netip.Addr, bool) {
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return netip.Addr{}, false
	}
	a := ap.Addr().Unmap().WithZone("")
	if !h.trusted(a) {
		return a, true
	}
	hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for i := len(hops) - 1; i >= 0; i-- {
		s := strings.TrimSpace(hops[i])
		if host, _, err := net.SplitHostPort(s); err == nil {
			s = host
		}
		next, err := netip.ParseAddr(s)
		if err != nil {
			break
		}
		a = next.Unmap().WithZone("")
		if !h.trusted(a) {
			break
		}
	}
	return a, true
}

func (h *Handler) trusted(a netip.Addr) bool {
	for _, p := range h.o.TrustedProxies {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// network is what one limit applies to: an IPv4 address, or an IPv6 /64, which one customer has to itself.
func network(a netip.Addr) netip.Prefix {
	bits := 32
	if a.Is6() {
		bits = 64
	}
	p, _ := a.Prefix(bits)
	return p
}
