package collect

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/LumeshC/streamscale/pkg/visit"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/segmentio/kafka-go"
)

const (
	key    = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	cookie = "ffffffffffffffffffffffffffffffff"
	chrome = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/143.0.0.0 Safari/537.36"
)

type fixture struct {
	h      *Handler
	m      *Metrics
	events []visit.Event
	full   bool
}

func setup(change func(*Options)) *fixture {
	f := &fixture{m: NewMetrics(prometheus.NewRegistry())}
	o := Options{Metrics: f.m, AddressRPS: 100, AddressBurst: 1000, SiteRPS: 100, SiteBurst: 1000,
		Country: func(a netip.Addr) string {
			if a.String() == "192.0.2.7" {
				return "DE"
			}
			return ""
		},
		Add: func(e visit.Event) bool {
			if f.full {
				return false
			}
			f.events = append(f.events, e)
			return true
		}}
	if change != nil {
		change(&o)
	}
	f.h = New(o)
	return f
}

// post sends a message and returns its outcome. hdr are pairs of header names and values.
func (f *fixture) post(t *testing.T, body, from string, hdr ...string) string {
	t.Helper()
	r := httptest.NewRequest("POST", "/collect", strings.NewReader(body))
	r.RemoteAddr = from
	r.Header.Set("Origin", "https://www.shop.example")
	r.Header.Set("User-Agent", chrome)
	for i := 0; i < len(hdr); i += 2 {
		r.Header.Set(hdr[i], hdr[i+1])
	}
	before := map[string]float64{}
	all := []string{accepted, invalid, bot, optedOut, addressLimited, siteLimited, queueFull}
	for _, o := range all {
		before[o] = testutil.ToFloat64(f.m.requests.WithLabelValues(o))
	}
	w := httptest.NewRecorder()
	f.h.Mux().ServeHTTP(w, r)
	if w.Code != 204 || w.Body.Len() != 0 {
		t.Errorf("answer %d %q", w.Code, w.Body)
	}
	for _, o := range all {
		if testutil.ToFloat64(f.m.requests.WithLabelValues(o)) > before[o] {
			return o
		}
	}
	return "none"
}

func msg(change map[string]string, flags ...string) string {
	m := map[string]any{"k": key, "t": "pageview", "u": "https://www.shop.example/a"}
	for k, v := range change {
		m[k] = v
	}
	for _, f := range flags {
		m[f] = 1
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func TestWhatIsKept(t *testing.T) {
	f := setup(nil)
	out := f.post(t, msg(map[string]string{
		"u": "https://www.shop.example/caf%C3%A9?token=secret&utm_source=news%0Aletter&utm_medium=email&utm_campaign=" + strings.Repeat("x", 200) + "#frag",
		"r": "www.Search.example", "v": cookie}, "n", "i"), "192.0.2.7:5000")
	if out != accepted || len(f.events) != 1 {
		t.Fatalf("%s, %d events", out, len(f.events))
	}
	e := f.events[0]
	if e.ID == "" || time.Since(e.Time) > time.Minute {
		t.Errorf("id %q, time %v", e.ID, e.Time)
	}
	e.ID, e.Time = "", time.Time{}
	want := visit.Event{Version: 1, Key: key, Type: "pageview", Host: "shop.example", Path: "/café", Referrer: "",
		Source: "newsletter", Medium: "email", Campaign: strings.Repeat("x", 100), Device: "desktop", Browser: "Chrome",
		Country: "DE", Visitor: visit.VisitorHash(key, cookie), New: true}
	if e != want {
		t.Errorf("got  %+v\nwant %+v", e, want)
	}
	b, _ := json.Marshal(f.events[0])
	for _, secret := range []string{"192.0.2.7", "secret", cookie, "Mozilla", "token", "frag"} {
		if strings.Contains(string(b), secret) {
			t.Errorf("the message contains %q: %s", secret, b)
		}
	}
	if visit.VisitorHash(key, cookie) == visit.VisitorHash(cookie, cookie) {
		t.Error("a person has the same hash on two websites")
	}
}

func TestMessages(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change map[string]string
		hdr    []string
		want   string
		check  func(visit.Event) bool
	}{
		{"no consent: no visitor", nil, nil, accepted, func(e visit.Event) bool { return e.Visitor == "" && e.Path == "/a" }},
		{"no path", map[string]string{"u": "https://www.shop.example"}, nil, accepted, func(e visit.Event) bool { return e.Path == "/" }},
		{"path that is not text", map[string]string{"u": "https://www.shop.example/a%00b%FF"}, nil, accepted,
			func(e visit.Event) bool { return e.Path == "/a%00b%FF" }},
		{"long path", map[string]string{"u": "https://www.shop.example/" + strings.Repeat("é", 600)}, nil, accepted,
			func(e visit.Event) bool { return len([]rune(e.Path)) == maxPath }},
		{"from outside", map[string]string{"r": "a.example"}, nil, accepted, func(e visit.Event) bool { return e.Entry && e.Referrer == "a.example" }},
		{"from nowhere", nil, nil, accepted, func(e visit.Event) bool { return e.Entry && e.Referrer == "" }},
		{"own referrer", map[string]string{"r": "www.shop.example"}, nil, accepted, func(e visit.Event) bool { return e.Referrer == "" && !e.Entry }},
		{"own referrer with a port", map[string]string{"r": "shop.example", "u": "http://shop.example:8080/"}, []string{"Origin", "http://shop.example:8080"},
			accepted, func(e visit.Event) bool { return !e.Entry }},
		{"referrer that is no host", map[string]string{"r": "a.example/x?y"}, nil, accepted, func(e visit.Event) bool { return e.Referrer == "" }},
		{"other port", map[string]string{"u": "http://shop.example:8080/"}, []string{"Origin", "http://shop.example:8080"}, accepted,
			func(e visit.Event) bool { return e.Host == "shop.example:8080" }},
		{"action", map[string]string{"t": "action", "a": " Signed up "}, nil, accepted, func(e visit.Event) bool { return e.Action == "Signed up" }},
		{"consent", map[string]string{"t": "consent", "v": cookie}, nil, accepted, func(e visit.Event) bool { return e.Visitor != "" }},
		{"consent without cookie", map[string]string{"t": "consent"}, nil, invalid, nil},
		{"action without name", map[string]string{"t": "action"}, nil, invalid, nil},
		{"action with a long name", map[string]string{"t": "action", "a": strings.Repeat("a", 51)}, nil, invalid, nil},
		{"other type", map[string]string{"t": "payment"}, nil, invalid, nil},
		{"wrong key", map[string]string{"k": "abc"}, nil, invalid, nil},
		{"wrong cookie", map[string]string{"v": "someone@example.com"}, nil, invalid, nil},
		{"page of another website", map[string]string{"u": "https://other.example/"}, nil, invalid, nil},
		{"no origin", nil, []string{"Origin", ""}, invalid, nil},
		{"sandboxed page", nil, []string{"Origin", "null"}, invalid, nil},
		{"file", map[string]string{"u": "file:///etc/passwd"}, []string{"Origin", "file://"}, invalid, nil},
		{"too large", map[string]string{"a": strings.Repeat("a", maxBody)}, nil, invalid, nil},
		{"do not track", nil, []string{"DNT", "1"}, optedOut, nil},
		{"global privacy control", nil, []string{"Sec-GPC", "1"}, optedOut, nil},
		{"bot", nil, []string{"User-Agent", "Mozilla/5.0 (compatible; Googlebot/2.1)"}, bot, nil},
		{"no browser string", nil, []string{"User-Agent", ""}, bot, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(nil)
			if got := f.post(t, msg(tc.change), "198.51.100.1:1", tc.hdr...); got != tc.want {
				t.Fatalf("%s, want %s", got, tc.want)
			}
			if (len(f.events) == 1) != (tc.want == accepted) {
				t.Fatalf("%d events", len(f.events))
			}
			if tc.check != nil && !tc.check(f.events[0]) {
				t.Errorf("%+v", f.events[0])
			}
		})
	}
	f := setup(nil)
	for _, body := range []string{"", "x", "[]", msg(nil) + "x", msg(nil) + msg(nil), `{"k":1}`} {
		if got := f.post(t, body, "198.51.100.1:1"); got != invalid {
			t.Errorf("%q: %s", body, got)
		}
	}
	f.full = true
	if got := f.post(t, msg(nil), "198.51.100.1:1"); got != queueFull {
		t.Errorf("full queue: %s", got)
	}
}

func TestLimits(t *testing.T) {
	f := setup(func(o *Options) { o.AddressRPS, o.AddressBurst, o.SiteRPS, o.SiteBurst = 1, 2, 1, 3 })
	for i, want := range []string{accepted, accepted, addressLimited} {
		if got := f.post(t, msg(nil), "[2001:db8::1]:1"); got != want {
			t.Errorf("request %d: %s, want %s", i, got, want)
		}
	}
	if got := f.post(t, msg(nil), "[2001:db8::ffff]:1"); got != addressLimited {
		t.Errorf("another address of the same customer: %s", got)
	}
	for i, want := range []string{accepted, siteLimited} {
		if got := f.post(t, msg(nil), "[2001:db8:0:1::1]:1"); got != want {
			t.Errorf("another customer, request %d: %s, want %s", i, got, want)
		}
	}
	if got := f.post(t, msg(map[string]string{"k": cookie}), "192.0.2.1:1"); got != accepted {
		t.Errorf("another website: %s", got)
	}
}

func TestLimiterMemory(t *testing.T) {
	l := newLimiter[int](1, 2, 10)
	now := time.Now()
	l.now = func() time.Time { return now }
	for i := range 1000 {
		l.allow(i)
	}
	if len(l.m) != 10 {
		t.Errorf("%d keys remembered", len(l.m))
	}
	if l.allow(5000) {
		t.Error("the shared allowance is not limited")
	}
	now = now.Add(time.Minute)
	if !l.allow(5000) || len(l.m) != 1 {
		t.Errorf("idle keys were not forgotten: %d", len(l.m))
	}
}

func TestVisitorAddress(t *testing.T) {
	f := setup(func(o *Options) { o.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")} })
	for _, tc := range []struct{ from, forwarded, want string }{
		{"192.0.2.1:1", "198.51.100.9", "192.0.2.1"}, // not a proxy: not believed
		{"10.0.0.1:1", "198.51.100.9", "198.51.100.9"},
		{"10.0.0.1:1", "1.1.1.1, 198.51.100.9, 10.0.0.2", "198.51.100.9"}, // the first could be invented
		{"10.0.0.1:1", "198.51.100.9:4711", "198.51.100.9"},
		{"10.0.0.1:1", "nonsense", "10.0.0.1"},
		{"10.0.0.1:1", "", "10.0.0.1"},
		{"[::ffff:192.0.2.1]:1", "", "192.0.2.1"},
	} {
		r := httptest.NewRequest("POST", "/collect", nil)
		r.RemoteAddr = tc.from
		r.Header.Set("X-Forwarded-For", tc.forwarded)
		if a, ok := f.h.visitor(r); !ok || a.String() != tc.want {
			t.Errorf("%s via %q: %s, want %s", tc.from, tc.forwarded, a, tc.want)
		}
	}
}

func TestAgent(t *testing.T) {
	for ua, want := range map[string]string{
		chrome: "desktop Chrome",
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/143.0.0.0 Safari/537.36 Edg/143.0.0.0":              "desktop Edge",
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/26.1 Safari/605.1.15":                      "desktop Safari",
		"Mozilla/5.0 (iPhone; CPU iPhone OS 18_7 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/26.1 Mobile/15E148 Safari/604.1":    "mobile Safari",
		"Mozilla/5.0 (iPhone; CPU iPhone OS 18_7 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) CriOS/143.0.0.0 Mobile/15E148 Safari/604.1": "mobile Chrome",
		"Mozilla/5.0 (Linux; Android 16; SM-X900) AppleWebKit/537.36 (KHTML, like Gecko) SamsungBrowser/29.0 Chrome/136.0.0.0 Safari/537.36":         "tablet Samsung Internet",
		"Mozilla/5.0 (Linux; Android 14; CUBOT KINGKONG) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/143.0.0.0 Mobile Safari/537.36":               "mobile Chrome",
		"Mozilla/5.0 (X11; Linux x86_64; rv:146.0) Gecko/20100101 Firefox/146.0":                                                                     "desktop Firefox",
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/142.0.0.0 Safari/537.36 OPR/126.0.0.0":              "desktop Opera",
		"Something else": "desktop Other",
		"curl/8.11.1":    "",
		"Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) HeadlessChrome/143.0.0.0 Safari/537.36": "",
	} {
		d, b, ok := agent(ua)
		if got := strings.TrimSpace(d + " " + b); got != want || ok != (want != "") {
			t.Errorf("%s: %q, want %q", ua, got, want)
		}
	}
}

func TestScript(t *testing.T) {
	f := setup(nil)
	get := func(etag string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/s.js", nil)
		r.Header.Set("If-None-Match", etag)
		w := httptest.NewRecorder()
		f.h.Mux().ServeHTTP(w, r)
		return w
	}
	w := get("")
	if w.Code != 200 || w.Body.Len() != len(script) || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/javascript") {
		t.Errorf("%d, %d bytes, %v", w.Code, w.Body.Len(), w.Header())
	}
	if w := get(w.Header().Get("ETag")); w.Code != 304 {
		t.Errorf("unchanged script: %d", w.Code)
	}
	if len(script) > 6<<10 {
		t.Errorf("the script has %d bytes", len(script))
	}
}

// kafkaStub fails until up is set.
type kafkaStub struct {
	mu   sync.Mutex
	up   bool
	msgs []kafka.Message
}

func (k *kafkaStub) WriteMessages(_ context.Context, m ...kafka.Message) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if !k.up {
		return errors.New("down")
	}
	k.msgs = append(k.msgs, m...)
	return nil
}

func (k *kafkaStub) set(up bool) { k.mu.Lock(); k.up = up; k.mu.Unlock() }

func TestQueueOutage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k, m := &kafkaStub{}, NewMetrics(prometheus.NewRegistry())
		q := NewQueue(k, 1000, time.Minute, m, slog.New(slog.DiscardHandler))
		ctx, stop := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { q.Run(ctx, 5*time.Second); close(done) }()
		add := func(n int) {
			for range n {
				if !q.Add(visit.Event{Key: key, Time: time.Now()}) {
					t.Error("queue full")
				}
			}
		}
		sent := func() float64 { return testutil.ToFloat64(m.sent) }
		lost := func() float64 { return testutil.ToFloat64(m.lost) }

		add(700)
		time.Sleep(30 * time.Second)
		k.set(true)
		time.Sleep(10 * time.Second)
		if sent() != 700 || lost() != 0 {
			t.Errorf("after a short outage: sent %v, lost %v", sent(), lost())
		}
		k.set(false)
		add(10)
		time.Sleep(2 * time.Minute)
		if sent() != 700 || lost() != 10 {
			t.Errorf("after a long outage: sent %v, lost %v", sent(), lost())
		}
		add(5)
		time.Sleep(time.Second)
		stop()
		k.set(true)
		<-done
		if sent() != 705 || lost() != 10 {
			t.Errorf("after the end: sent %v, lost %v", sent(), lost())
		}

		ctx, stop = context.WithCancel(t.Context())
		k.set(false)
		add(3)
		stop()
		start := time.Now()
		q.Run(ctx, 5*time.Second)
		if d := time.Since(start); d > 6*time.Second || lost() != 13 {
			t.Errorf("ending without kafka took %v, lost %v", d, lost())
		}
	})
}
