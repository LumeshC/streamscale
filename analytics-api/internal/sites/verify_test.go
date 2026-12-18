package sites

import (
	"context"
	"errors"
	"net"
	"net/url"
	"testing"
	"time"
)

const tok = "0123456789abcdef0123456789abcdef"

// fakeSite answers like a website: pages by address, TXT records by name.
type fakeSite struct {
	pages  map[string]string // address -> body (status 200)
	moved  map[string]string // address -> final address
	txt    map[string][]string
	dnsErr error
}

func (f fakeSite) verifier() *Verifier {
	return &Verifier{
		Get: func(_ context.Context, address string, limit int64) (int, *url.URL, []byte, error) {
			final := address
			if m, ok := f.moved[address]; ok {
				final = m
			}
			u, _ := url.Parse(final)
			body, ok := f.pages[final]
			if !ok {
				return 404, u, nil, nil
			}
			if int64(len(body)) > limit {
				body = body[:limit]
			}
			return 200, u, []byte(body), nil
		},
		LookupTXT: func(_ context.Context, name string) ([]string, error) {
			if f.dnsErr != nil {
				return nil, f.dnsErr
			}
			r, ok := f.txt[name]
			if !ok {
				return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
			}
			return r, nil
		},
	}
}

func reasons(tries []attempt) map[string]string {
	m := map[string]string{}
	for _, t := range tries {
		m[t.Method] = t.Reason
	}
	return m
}

func TestVerifierWays(t *testing.T) {
	const start, file = "https://www.shop.example/", "https://www.shop.example/.well-known/streamscale-verify.txt"
	cases := []struct {
		name   string
		site   fakeSite
		method string
		want   map[string]string
	}{
		{"nothing", fakeSite{}, "", map[string]string{"dns": "missing", "meta": "http_404", "file": "http_404"}},
		{"dns", fakeSite{txt: map[string][]string{"shop.example": {"v=spf1 -all", " streamscale-verify=" + tok + " "}}},
			"dns", map[string]string{"dns": "found"}},
		{"dns of someone else", fakeSite{txt: map[string][]string{"shop.example": {"streamscale-verify=ffff"}}},
			"", map[string]string{"dns": "wrong_value"}},
		{"meta in head", fakeSite{pages: map[string]string{start: `<!doctype html><html><head><title>x</title>
			<META NAME="StreamScale-Verify" CONTENT=" ` + tok + ` "></head><body>hi</body></html>`}},
			"meta", map[string]string{"meta": "found"}},
		{"meta in body does not count", fakeSite{pages: map[string]string{start: `<html><head></head><body>
			<p>A review:</p><meta name="streamscale-verify" content="` + tok + `"></body></html>`}},
			"", map[string]string{"meta": "missing"}},
		{"meta of someone else", fakeSite{pages: map[string]string{start: `<head><meta name="streamscale-verify" content="abc"></head>`}},
			"", map[string]string{"meta": "wrong_value"}},
		{"file", fakeSite{pages: map[string]string{file: tok + "\n"}}, "file", map[string]string{"file": "found"}},
		{"file with prefix", fakeSite{pages: map[string]string{file: "streamscale-verify=" + tok}}, "file", map[string]string{"file": "found"}},
		{"file of someone else", fakeSite{pages: map[string]string{file: "ffff"}}, "", map[string]string{"file": "wrong_value"}},
		{"redirected to another website", fakeSite{
			pages: map[string]string{"https://attacker.example/x": tok, "https://attacker.example/": `<head><meta name="streamscale-verify" content="` + tok + `"></head>`},
			moved: map[string]string{file: "https://attacker.example/x", start: "https://attacker.example/"}},
			"", map[string]string{"meta": "other_host", "file": "other_host"}},
		{"dns down", fakeSite{dnsErr: errors.New("timeout")}, "", map[string]string{"dns": "dns_failed"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			method, tries := c.site.verifier().Check(context.Background(), start, "shop.example", tok)
			if method != c.method {
				t.Errorf("method %q, want %q (%v)", method, c.method, tries)
			}
			got := reasons(tries)
			for m, r := range c.want {
				if got[m] != r {
					t.Errorf("%s: %q, want %q", m, got[m], r)
				}
			}
		})
	}
}

func TestVerifierNeedsACode(t *testing.T) {
	f := fakeSite{txt: map[string][]string{"shop.example": {"streamscale-verify="}}, pages: map[string]string{
		"https://shop.example/.well-known/streamscale-verify.txt": "\n"}}
	for _, code := range []string{"", "abc"} {
		if method, tries := f.verifier().Check(context.Background(), "https://shop.example/", "shop.example", code); method != "" {
			t.Fatalf("code %q verified by %s: %v", code, method, tries)
		}
	}
}

func TestVerifierDNSWithoutPort(t *testing.T) {
	asked := ""
	vf := &Verifier{
		Get: func(context.Context, string, int64) (int, *url.URL, []byte, error) {
			return 0, nil, nil, errors.New("off")
		},
		LookupTXT: func(_ context.Context, name string) ([]string, error) {
			asked = name
			return []string{"streamscale-verify=" + tok}, nil
		},
	}
	if method, _ := vf.Check(context.Background(), "http://shop.example:8080/", "shop.example:8080", tok); method != "dns" || asked != "shop.example" {
		t.Fatalf("method %q, asked %q", method, asked)
	}
}

func TestVerificationView(t *testing.T) {
	h := &Handler{Settings: Settings{MaxPages: 500}}
	now := time.Now()
	later, before := now.Add(time.Hour), now.Add(-time.Hour)
	dns := "dns"
	site := func(v Verification) Site {
		v.Token = tok
		return Site{URL: "https://www.shop.example/start", Host: "shop.example", Verify: v}
	}
	cases := []struct {
		v      Verification
		status string
		pages  int
		full   bool
	}{
		{Verification{}, "pending", 25, false},
		{Verification{GraceUntil: &later}, "grace", 500, true},
		{Verification{GraceUntil: &before}, "pending", 25, false},
		{Verification{VerifiedAt: &before, Method: &dns}, "verified", 500, true},
	}
	for _, c := range cases {
		v := h.viewVerification(site(c.v), now)
		if v.Status != c.status || v.ReportPages != c.pages || c.v.Full(now) != c.full {
			t.Errorf("%+v: %s %d full=%v", c.v, v.Status, v.ReportPages, c.v.Full(now))
		}
		if v.DNSName != "shop.example" || v.DNSValue != "streamscale-verify="+tok ||
			v.FileURL != "https://www.shop.example/.well-known/streamscale-verify.txt" ||
			v.MetaTag != `<meta name="streamscale-verify" content="`+tok+`">` {
			t.Errorf("instructions: %+v", v)
		}
	}
}
