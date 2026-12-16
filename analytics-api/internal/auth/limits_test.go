package auth

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// 100 parallel sign-ins once used up the API's memory (2026-12-15 review): only
// maxParallelVerify checks run at once and the rest are told to come back.
func TestParallelSignInsAreLimited(t *testing.T) {
	e := newEnv(t)
	old := verifyWait
	verifyWait = 20 * time.Millisecond
	t.Cleanup(func() { verifyWait = old })
	for range maxParallelVerify {
		verifySlots <- struct{}{}
	}
	body := `{"email":"ada@example.com","password":"` + pw + `"}`
	for range 5 { // more than the throttle's 3 failures
		r := e.do("POST", "/v1/auth/login", body, nil)
		if r.code != 429 || errCode(r) != "busy" || r.header.Get("Retry-After") != "5" {
			t.Fatalf("busy: %d %v", r.code, r.body)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	verifyWait = time.Minute
	if _, err := verifyLimited(ctx, pw, dummyHash); !errors.Is(err, ErrBusy) {
		t.Fatalf("a client that left keeps waiting: %v", err)
	}
	for range maxParallelVerify {
		<-verifySlots
	}
	e.login(t) // not counted as failures, and the slots are free again
	if len(verifySlots) != 0 {
		t.Fatalf("%d slots leaked", len(verifySlots))
	}
}

func TestSignInTextIsChecked(t *testing.T) {
	e := newEnv(t)
	if r := e.do("POST", "/v1/auth/login", `{"email":"a\u0000@example.com","password":"x"}`, nil); r.code != 400 {
		t.Fatalf("NUL in email: %d %v", r.code, r.body)
	}
	ua := strings.Repeat("a", 199) + "é"
	r := e.do("POST", "/v1/auth/login", `{"email":"ada@example.com","password":"`+pw+`"}`,
		map[string]string{"User-Agent": ua})
	if r.code != 200 {
		t.Fatalf("login %d %v", r.code, r.body)
	}
	for _, s := range e.store.sessions {
		if !utf8.ValidString(s.UserAgent) || len(s.UserAgent) != 199 {
			t.Fatalf("user agent cut inside a character: %q", s.UserAgent)
		}
	}
	csrf := map[string]string{CSRFHeader: r.body["csrf_token"].(string)}
	if k := e.do("POST", "/v1/auth/keys", `{"name":"a\u0000b"}`, csrf, cookie(r.cookies, SessionCookie)); k.code != 400 {
		t.Fatalf("NUL in key name: %d %v", k.code, k.body)
	}
}
