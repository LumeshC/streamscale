package auth

import (
	"bytes"
	"context"
	"encoding/hex"
	"log/slog"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LumeshC/streamscale/analytics-api/internal/mail"
)

// fakeAccounts implements Accounts on the fake store.
type fakeAccounts struct {
	f      *fakeStore
	mu     sync.Mutex
	tokens map[string]Token
}

func (a *fakeAccounts) SaveToken(_ context.Context, t Token) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	for k, o := range a.tokens {
		if o.UserID == t.UserID && o.Purpose == t.Purpose {
			delete(a.tokens, k)
		}
	}
	a.tokens[hex.EncodeToString(t.Hash)] = t
	return nil
}

func (a *fakeAccounts) use(h []byte, purpose string, now time.Time) (*User, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	t, ok := a.tokens[hex.EncodeToString(h)]
	if !ok || t.Purpose != purpose || !now.Before(t.ExpiresAt) {
		return nil, ErrNotFound
	}
	delete(a.tokens, hex.EncodeToString(h))
	u := a.f.byID(t.UserID)
	if u == nil || u.Disabled {
		return nil, ErrNotFound
	}
	return u, nil
}

func (a *fakeAccounts) VerifyEmail(_ context.Context, h []byte, now time.Time) (*User, error) {
	u, err := a.use(h, PurposeVerify, now)
	if err != nil {
		return nil, err
	}
	if u.EmailVerifiedAt == nil {
		u.EmailVerifiedAt = &now
	}
	c := *u
	return &c, nil
}

func (a *fakeAccounts) ResetPassword(_ context.Context, h []byte, ph string, now time.Time) (*User, error) {
	u, err := a.use(h, PurposeReset, now)
	if err != nil {
		return nil, err
	}
	u.PasswordHash = ph
	if u.EmailVerifiedAt == nil {
		u.EmailVerifiedAt = &now
	}
	a.dropSessions(u.ID, nil)
	c := *u
	return &c, nil
}

func (a *fakeAccounts) ChangePassword(_ context.Context, userID, ph string, keep []byte, _ time.Time) error {
	u := a.f.byID(userID)
	if u == nil {
		return ErrNotFound
	}
	u.PasswordHash = ph
	a.dropSessions(userID, keep)
	return nil
}

func (a *fakeAccounts) dropSessions(userID string, keep []byte) {
	a.f.mu.Lock()
	defer a.f.mu.Unlock()
	for k, s := range a.f.sessions {
		if s.UserID == userID && !bytes.Equal(s.TokenHash, keep) {
			delete(a.f.sessions, k)
		}
	}
}

func (a *fakeAccounts) CleanUp(context.Context, time.Time, time.Time) (int64, int64, error) {
	return 0, 0, nil
}

// inbox collects what the mail queue sends.
type inbox struct{ ch chan mail.Message }

func (i *inbox) Send(_ context.Context, m mail.Message) error { i.ch <- m; return nil }

func (i *inbox) next(t *testing.T) mail.Message {
	t.Helper()
	select {
	case m := <-i.ch:
		return m
	case <-time.After(2 * time.Second):
		t.Fatal("no email sent")
		return mail.Message{}
	}
}

func (i *inbox) none(t *testing.T) {
	t.Helper()
	select {
	case m := <-i.ch:
		t.Fatalf("unexpected email %q", m.Subject)
	case <-time.After(100 * time.Millisecond):
	}
}

var linkRe = regexp.MustCompile(`https://app\.example\.com(/[a-z]+)\?token=([^\s]+)`)

func tokenIn(t *testing.T, m mail.Message, path string) string {
	t.Helper()
	g := linkRe.FindStringSubmatch(m.Text)
	if g == nil || g[1] != path {
		t.Fatalf("no %s link in %q", path, m.Text)
	}
	tok, err := url.QueryUnescape(g[2])
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func newLifeEnv(t *testing.T) (*env, *inbox) {
	t.Helper()
	e := newEnv(t)
	box := &inbox{ch: make(chan mail.Message, 20)}
	q := mail.NewQueue(box, slog.New(slog.NewTextHandler(e.logs, nil)), 20)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go q.Run(ctx)
	e.svc.Life = &Lifecycle{Accounts: &fakeAccounts{f: e.store, tokens: map[string]Token{}}, Mail: q,
		PublicURL: "https://app.example.com/", SignupEnabled: true,
		Signups: &MemoryThrottle{MaxFailures: 3, Window: time.Hour, Now: func() time.Time { return e.now }},
		Emails:  &MemoryThrottle{MaxFailures: 3, Window: time.Hour, Now: func() time.Time { return e.now }}}
	return e, box
}

const newPW = "a different long password"

func TestSignupVerifyAndSignIn(t *testing.T) {
	e, box := newLifeEnv(t)
	if r := e.do("GET", "/v1/auth/options", "", nil); r.code != 200 || r.body["signup"] != true || r.body["password_reset"] != true {
		t.Fatalf("options %d %v", r.code, r.body)
	}
	r := e.do("POST", "/v1/auth/signup", `{"email":"New@Example.com","password":"`+pw+`"}`, nil)
	if r.code != 202 {
		t.Fatalf("signup %d %v", r.code, r.body)
	}
	m := box.next(t)
	if m.To != "new@example.com" || !strings.Contains(m.Subject, "Confirm") {
		t.Fatalf("email %+v", m)
	}
	tok := tokenIn(t, m, "/verify")

	// Not verified yet: the right password gets email_not_verified, a wrong one the usual answer.
	r = e.do("POST", "/v1/auth/login", `{"email":"new@example.com","password":"`+pw+`"}`, nil)
	if r.code != 403 || errCode(r) != "email_not_verified" || cookie(r.cookies, SessionCookie) != nil {
		t.Fatalf("unverified login %d %v", r.code, r.body)
	}
	r = e.do("POST", "/v1/auth/login", `{"email":"new@example.com","password":"wrong wrong wrong"}`, nil)
	if r.code != 401 {
		t.Fatalf("wrong password %d", r.code)
	}

	if r = e.do("POST", "/v1/auth/verify", `{"token":"`+tok+`"}`, nil); r.code != 200 || r.body["email"] != "new@example.com" {
		t.Fatalf("verify %d %v", r.code, r.body)
	}
	if r = e.do("POST", "/v1/auth/verify", `{"token":"`+tok+`"}`, nil); r.code != 400 || errCode(r) != "invalid_token" {
		t.Fatalf("second use %d %v", r.code, r.body)
	}
	r = e.do("POST", "/v1/auth/login", `{"email":"new@example.com","password":"`+pw+`"}`, nil)
	if r.code != 200 {
		t.Fatalf("login after verify %d %v", r.code, r.body)
	}
	u, _ := e.store.UserByEmail(context.Background(), "new@example.com")
	if u.Role != "user" {
		t.Fatalf("role %q", u.Role)
	}
}

func TestSignupNeverTellsWhetherAnAddressHasAnAccount(t *testing.T) {
	e, box := newLifeEnv(t)
	// ada@example.com exists (made by newEnv). Same answer as for a new address; her email says so.
	r := e.do("POST", "/v1/auth/signup", `{"email":"ada@example.com","password":"`+newPW+`"}`, nil)
	if r.code != 202 {
		t.Fatalf("existing %d %v", r.code, r.body)
	}
	m := box.next(t)
	if !strings.Contains(m.Subject, "already have") || strings.Contains(m.Text, "token=") {
		t.Fatalf("email %+v", m)
	}
	// Her password is unchanged.
	if r = e.do("POST", "/v1/auth/login", `{"email":"ada@example.com","password":"`+pw+`"}`, nil); r.code != 200 {
		t.Fatalf("login %d", r.code)
	}
	// Forgot and resend answer 202 for unknown addresses and send nothing.
	for _, p := range []string{"/v1/auth/password/forgot", "/v1/auth/verify/resend"} {
		if r = e.do("POST", p, `{"email":"nobody@example.com"}`, nil); r.code != 202 {
			t.Fatalf("%s %d", p, r.code)
		}
	}
	box.none(t)
}

func TestSignupChecksInputAndLimits(t *testing.T) {
	e, box := newLifeEnv(t)
	r := e.do("POST", "/v1/auth/signup", `{"email":"x","password":"short"}`, nil)
	if r.code != 400 || len(r.body["error"].(map[string]any)["details"].([]any)) != 2 {
		t.Fatalf("bad input %d %v", r.code, r.body)
	}
	for i := 0; i < 3; i++ {
		if r = e.do("POST", "/v1/auth/signup", `{"email":"u`+string(rune('a'+i))+`@example.com","password":"`+pw+`"}`, nil); r.code != 202 {
			t.Fatalf("signup %d: %d", i, r.code)
		}
		box.next(t)
	}
	if r = e.do("POST", "/v1/auth/signup", `{"email":"ud@example.com","password":"`+pw+`"}`, nil); r.code != 503 || errCode(r) != "signup_closed" {
		t.Fatalf("over the limit %d %v", r.code, r.body)
	}
	e.now = e.now.Add(61 * time.Minute)
	if r = e.do("POST", "/v1/auth/signup", `{"email":"ud@example.com","password":"`+pw+`"}`, nil); r.code != 202 {
		t.Fatalf("after the window %d", r.code)
	}
	box.next(t)

	e.svc.Life.SignupEnabled = false
	if r = e.do("POST", "/v1/auth/signup", `{"email":"ue@example.com","password":"`+pw+`"}`, nil); r.code != 503 || errCode(r) != "signup_closed" {
		t.Fatalf("closed %d %v", r.code, r.body)
	}
	if r = e.do("GET", "/v1/auth/options", "", nil); r.body["signup"] != false || r.body["password_reset"] != true {
		t.Fatalf("options %v", r.body)
	}
}

func TestEmailsPerAddressAreLimited(t *testing.T) {
	e, box := newLifeEnv(t)
	for i := 0; i < 5; i++ {
		if r := e.do("POST", "/v1/auth/password/forgot", `{"email":"ada@example.com"}`, nil); r.code != 202 {
			t.Fatalf("forgot %d", r.code)
		}
	}
	for i := 0; i < 3; i++ {
		box.next(t)
	}
	box.none(t)
}

func TestResetPasswordEndsEverySession(t *testing.T) {
	e, box := newLifeEnv(t)
	sess, csrf := e.login(t)
	if r := e.do("POST", "/v1/auth/password/forgot", `{"email":"ADA@example.com"}`, nil); r.code != 202 {
		t.Fatalf("forgot %d", r.code)
	}
	tok := tokenIn(t, box.next(t), "/reset")
	if r := e.do("POST", "/v1/auth/password/reset", `{"token":"`+tok+`","password":"short"}`, nil); r.code != 400 {
		t.Fatalf("weak %d", r.code)
	}
	r := e.do("POST", "/v1/auth/password/reset", `{"token":"`+tok+`","password":"`+newPW+`"}`, nil)
	if r.code != 200 {
		t.Fatalf("reset %d %v", r.code, r.body)
	}
	if notice := box.next(t); !strings.Contains(notice.Subject, "changed") {
		t.Fatalf("notice %+v", notice)
	}
	if r = e.do("POST", "/v1/auth/password/reset", `{"token":"`+tok+`","password":"`+newPW+`"}`, nil); errCode(r) != "invalid_token" {
		t.Fatalf("second use %d %v", r.code, r.body)
	}
	// The old session is gone; the old password fails; the new one works.
	if r = e.do("POST", "/v1/thing", "", map[string]string{CSRFHeader: csrf}, sess); r.code != 401 {
		t.Fatalf("old session %d", r.code)
	}
	if r = e.do("POST", "/v1/auth/login", `{"email":"ada@example.com","password":"`+pw+`"}`, nil); r.code != 401 {
		t.Fatalf("old password %d", r.code)
	}
	if r = e.do("POST", "/v1/auth/login", `{"email":"ada@example.com","password":"`+newPW+`"}`, nil); r.code != 200 {
		t.Fatalf("new password %d", r.code)
	}
}

func TestResetLinkExpires(t *testing.T) {
	e, box := newLifeEnv(t)
	e.do("POST", "/v1/auth/password/forgot", `{"email":"ada@example.com"}`, nil)
	tok := tokenIn(t, box.next(t), "/reset")
	e.now = e.now.Add(ResetTTL + time.Second)
	if r := e.do("POST", "/v1/auth/password/reset", `{"token":"`+tok+`","password":"`+newPW+`"}`, nil); errCode(r) != "invalid_token" {
		t.Fatalf("expired %d %v", r.code, r.body)
	}
	// A newer link replaces the older one.
	e.do("POST", "/v1/auth/password/forgot", `{"email":"ada@example.com"}`, nil)
	first := tokenIn(t, box.next(t), "/reset")
	e.do("POST", "/v1/auth/password/forgot", `{"email":"ada@example.com"}`, nil)
	second := tokenIn(t, box.next(t), "/reset")
	if r := e.do("POST", "/v1/auth/password/reset", `{"token":"`+first+`","password":"`+newPW+`"}`, nil); errCode(r) != "invalid_token" {
		t.Fatalf("replaced link %d", r.code)
	}
	if r := e.do("POST", "/v1/auth/password/reset", `{"token":"`+second+`","password":"`+newPW+`"}`, nil); r.code != 200 {
		t.Fatalf("newest link %d", r.code)
	}
}

func TestChangePasswordKeepsThisSessionOnly(t *testing.T) {
	e, box := newLifeEnv(t)
	other, otherCSRF := e.login(t)
	sess, csrf := e.login(t)
	h := map[string]string{CSRFHeader: csrf}
	r := e.do("POST", "/v1/auth/password", `{"current_password":"wrong wrong wrong","new_password":"`+newPW+`"}`, h, sess)
	if r.code != 403 {
		t.Fatalf("wrong current %d %v", r.code, r.body)
	}
	if r = e.do("POST", "/v1/auth/password", `{"current_password":"`+pw+`","new_password":"`+pw+`"}`, h, sess); r.code != 400 {
		t.Fatalf("same password %d", r.code)
	}
	if r = e.do("POST", "/v1/auth/password", `{"current_password":"`+pw+`","new_password":"`+newPW+`"}`, nil, sess); r.code != 403 || errCode(r) != "csrf_failed" {
		t.Fatalf("no csrf %d %v", r.code, r.body)
	}
	if r = e.do("POST", "/v1/auth/password", `{"current_password":"`+pw+`","new_password":"`+newPW+`"}`, h, sess); r.code != 204 {
		t.Fatalf("change %d %v", r.code, r.body)
	}
	if m := box.next(t); !strings.Contains(m.Subject, "changed") {
		t.Fatalf("notice %+v", m)
	}
	if r = e.do("POST", "/v1/thing", "", h, sess); r.code != 200 {
		t.Fatalf("this session %d", r.code)
	}
	if r = e.do("POST", "/v1/thing", "", map[string]string{CSRFHeader: otherCSRF}, other); r.code != 401 {
		t.Fatalf("other session %d", r.code)
	}
}

func TestChangePasswordNeedsASession(t *testing.T) {
	e, _ := newLifeEnv(t)
	sess, csrf := e.login(t)
	r := e.do("POST", "/v1/auth/keys", `{"name":"ci"}`, map[string]string{CSRFHeader: csrf}, sess)
	token := r.body["token"].(string)
	r = e.do("POST", "/v1/auth/password", `{"current_password":"`+pw+`","new_password":"`+newPW+`"}`,
		map[string]string{"Authorization": "Bearer " + token})
	if r.code != 403 || errCode(r) != "forbidden" {
		t.Fatalf("with an API key %d %v", r.code, r.body)
	}
}

func TestWithoutMailSignupAndResetAreOff(t *testing.T) {
	e := newEnv(t)
	e.svc.Life = &Lifecycle{Accounts: &fakeAccounts{f: e.store, tokens: map[string]Token{}}, PublicURL: "https://app.example.com",
		SignupEnabled: true}
	if r := e.do("GET", "/v1/auth/options", "", nil); r.body["signup"] != false || r.body["password_reset"] != false {
		t.Fatalf("options %v", r.body)
	}
	for _, c := range []struct{ path, body string }{
		{"/v1/auth/signup", `{"email":"n@example.com","password":"` + pw + `"}`},
		{"/v1/auth/password/forgot", `{"email":"ada@example.com"}`},
	} {
		if r := e.do("POST", c.path, c.body, nil); r.code != 503 || errCode(r) != "unavailable" {
			t.Fatalf("%s %d %v", c.path, r.code, r.body)
		}
	}
	// Changing a password needs no email.
	sess, csrf := e.login(t)
	if r := e.do("POST", "/v1/auth/password", `{"current_password":"`+pw+`","new_password":"`+newPW+`"}`,
		map[string]string{CSRFHeader: csrf}, sess); r.code != 204 {
		t.Fatalf("change %d %v", r.code, r.body)
	}
}

func TestAccountEmailsAreNotLogged(t *testing.T) {
	e, box := newLifeEnv(t)
	e.do("POST", "/v1/auth/password/forgot", `{"email":"ada@example.com"}`, nil)
	tok := tokenIn(t, box.next(t), "/reset")
	time.Sleep(50 * time.Millisecond)
	if strings.Contains(e.logs.String(), tok) || strings.Contains(e.logs.String(), "ada@example.com") {
		t.Fatalf("logs contain the link or the address:\n%s", e.logs.String())
	}
}

func TestPasswordChangeNoticeIsNeverHeldBack(t *testing.T) {
	e, box := newLifeEnv(t)
	for i := 0; i < 3; i++ { // the address's share of emails for the hour
		e.do("POST", "/v1/auth/password/forgot", `{"email":"ada@example.com"}`, nil)
		box.next(t)
	}
	sess, csrf := e.login(t)
	if r := e.do("POST", "/v1/auth/password", `{"current_password":"`+pw+`","new_password":"`+newPW+`"}`,
		map[string]string{CSRFHeader: csrf}, sess); r.code != 204 {
		t.Fatalf("change %d", r.code)
	}
	if m := box.next(t); !strings.Contains(m.Subject, "changed") {
		t.Fatalf("notice %+v", m)
	}
}
