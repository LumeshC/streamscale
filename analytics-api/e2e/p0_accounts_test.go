// P0-1 end-to-end: sign-up, email confirmation, password change and reset against PostgreSQL, with the
// emails sent over SMTP to a small mail server in the test.
package e2e_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LumeshC/streamscale/analytics-api/internal/auth"
	"github.com/LumeshC/streamscale/analytics-api/internal/handler"
	"github.com/LumeshC/streamscale/analytics-api/internal/mail"
	"github.com/LumeshC/streamscale/analytics-api/internal/repo"
	"github.com/jackc/pgx/v5/pgxpool"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

// mailbox is an SMTP server that keeps every message.
type mailbox struct {
	ln   net.Listener
	mu   sync.Mutex
	msgs []string
	got  chan struct{}
}

func newMailbox(t *testing.T) *mailbox {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	m := &mailbox{ln: ln, got: make(chan struct{}, 100)}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go m.serve(c)
		}
	}()
	return m
}

func (m *mailbox) serve(c net.Conn) {
	defer c.Close()
	r := bufio.NewReader(c)
	say := func(s string) { _, _ = c.Write([]byte(s + "\r\n")) }
	say("220 mailbox")
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		switch cmd := strings.ToUpper(strings.TrimSpace(line)); {
		case strings.HasPrefix(cmd, "EHLO"), strings.HasPrefix(cmd, "MAIL"), strings.HasPrefix(cmd, "RCPT"):
			say("250 ok")
		case cmd == "DATA":
			say("354 go on")
			var b bytes.Buffer
			for {
				l, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				b.WriteString(l)
			}
			m.mu.Lock()
			m.msgs = append(m.msgs, b.String())
			m.mu.Unlock()
			m.got <- struct{}{}
			say("250 queued")
		case cmd == "QUIT":
			say("221 bye")
			return
		default:
			say("502 no")
		}
	}
}

// next waits for the next message to `to` and returns it.
func (m *mailbox) next(t *testing.T, to string) string {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		m.mu.Lock()
		for i, msg := range m.msgs {
			if strings.Contains(msg, "\r\nTo: "+to+"\r\n") {
				m.msgs = append(m.msgs[:i], m.msgs[i+1:]...)
				m.mu.Unlock()
				return msg
			}
		}
		m.mu.Unlock()
		select {
		case <-m.got:
		case <-deadline:
			t.Fatalf("no email to %s", to)
		}
	}
}

var emailLink = regexp.MustCompile(`http://app\.test(/[a-z]+)\?token=(\S+)`)

func linkToken(t *testing.T, msg, path string) string {
	t.Helper()
	g := emailLink.FindStringSubmatch(msg)
	if g == nil || g[1] != path {
		t.Fatalf("no %s link in:\n%s", path, msg)
	}
	tok, err := url.QueryUnescape(g[2])
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// browser is a client with its own cookies, sending the CSRF header like the dashboard.
type browser struct {
	base string
	c    *http.Client
}

func newBrowser(base string) *browser {
	jar, _ := cookiejar.New(nil)
	return &browser{base: base, c: &http.Client{Jar: jar, Timeout: 10 * time.Second}}
}

func (b *browser) call(t *testing.T, method, path string, body any) (int, map[string]any) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		j, _ := json.Marshal(body)
		rd = bytes.NewReader(j)
	}
	req, _ := http.NewRequest(method, b.base+path, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	u, _ := url.Parse(b.base)
	for _, c := range b.c.Jar.Cookies(u) {
		if c.Name == auth.CSRFCookie {
			req.Header.Set(auth.CSRFHeader, c.Value)
		}
	}
	resp, err := b.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var m map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&m)
	return resp.StatusCode, m
}

func codeOf(m map[string]any) string {
	e, _ := m["error"].(map[string]any)
	c, _ := e["code"].(string)
	return c
}

func TestAccountLifecycle(t *testing.T) {
	requireDocker(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	pgC, err := tcpostgres.Run(ctx, "streamscale-postgres:16-pgvector", tcpostgres.WithDatabase("streamscale"),
		tcpostgres.WithUsername("streamscale"), tcpostgres.WithPassword("streamscale"), tcpostgres.BasicWaitStrategies())
	if err != nil {
		t.Fatalf("postgres: %v", err)
	}
	t.Cleanup(func() { _ = pgC.Terminate(context.Background()) })
	pgURL, err := pgC.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	admin, err := pgxpool.New(ctx, pgURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)

	// The migration on a database with an account an admin made before P0-1: it counts as confirmed.
	files, _ := filepath.Glob(filepath.Join("..", "..", "stream-processor", "internal", "store", "migrations", "*.sql"))
	sort.Strings(files)
	for _, f := range files {
		if strings.Contains(f, "0023_") {
			if _, err := admin.Exec(ctx, `INSERT INTO users (user_id, email, password_hash, created_at)
				VALUES ('00000000-0000-4000-8000-000000000001', 'old@example.com', 'x', '2026-01-02T03:04:05Z')`); err != nil {
				t.Fatal(err)
			}
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := admin.Exec(ctx, string(b)); err != nil {
			t.Fatalf("%s: %v", filepath.Base(f), err)
		}
	}
	var verified time.Time
	if err := admin.QueryRow(ctx, `SELECT email_verified_at FROM users WHERE email = 'old@example.com'`).Scan(&verified); err != nil ||
		!verified.Equal(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)) {
		t.Fatalf("existing account after the migration: %v %v", verified, err)
	}

	rw := apiPool(t, ctx, pgURL, serviceRoles(t, ctx, admin), true) // the API's own database role (P0-3)
	box := newMailbox(t)
	q := mail.NewQueue(&mail.SMTP{Addr: box.ln.Addr().String(), From: "StreamScale <no-reply@app.test>", TLS: mail.TLSNone},
		quiet, 100)
	go q.Run(ctx)
	store := auth.NewPostgres(rw)
	svc := &auth.Service{Store: store, Log: quiet, Throttle: &auth.MemoryThrottle{MaxFailures: 5, Window: 15 * time.Minute},
		Settings: auth.Settings{SessionTTL: 12 * time.Hour, SessionIdle: 2 * time.Hour},
		Life: &auth.Lifecycle{Accounts: store, Mail: q, PublicURL: "http://app.test", SignupEnabled: true,
			Signups: &auth.MemoryThrottle{MaxFailures: 100, Window: time.Hour},
			Emails:  &auth.MemoryThrottle{MaxFailures: 5, Window: time.Hour}}}
	a := handler.New(handler.Options{Repo: repo.NewPostgres(rw), MethodRoutes: (&auth.Handler{Svc: svc}).Routes(),
		Protect: svc.RequireOperator, Log: quiet})
	srv := httptest.NewServer(a.Router(quiet, 5*time.Second))
	t.Cleanup(srv.Close)

	const first, second = "first long password", "second long password"

	t.Run("sign up, confirm the address, sign in", func(t *testing.T) {
		b := newBrowser(srv.URL)
		if code, m := b.call(t, "GET", "/v1/auth/options", nil); code != 200 || m["signup"] != true {
			t.Fatalf("options %d %v", code, m)
		}
		if code, m := b.call(t, "POST", "/v1/auth/signup", map[string]any{"email": "Rosa@Example.com", "password": first}); code != 202 {
			t.Fatalf("signup %d %v", code, m)
		}
		msg := box.next(t, "rosa@example.com")
		if !strings.Contains(msg, "Subject: Confirm your StreamScale account") || !strings.Contains(msg, "From: \"StreamScale\" <no-reply@app.test>") {
			t.Fatalf("email:\n%s", msg)
		}
		if code, m := b.call(t, "POST", "/v1/auth/login", map[string]any{"email": "rosa@example.com", "password": first}); code != 403 ||
			codeOf(m) != "email_not_verified" {
			t.Fatalf("before confirming %d %v", code, m)
		}
		// A new link replaces the first.
		if code, _ := b.call(t, "POST", "/v1/auth/verify/resend", map[string]any{"email": "rosa@example.com"}); code != 202 {
			t.Fatalf("resend %d", code)
		}
		old, tok := linkToken(t, msg, "/verify"), linkToken(t, box.next(t, "rosa@example.com"), "/verify")
		if code, m := b.call(t, "POST", "/v1/auth/verify", map[string]any{"token": old}); code != 400 || codeOf(m) != "invalid_token" {
			t.Fatalf("replaced link %d %v", code, m)
		}
		if code, m := b.call(t, "POST", "/v1/auth/verify", map[string]any{"token": tok}); code != 200 {
			t.Fatalf("verify %d %v", code, m)
		}
		if code, m := b.call(t, "POST", "/v1/auth/login", map[string]any{"email": "rosa@example.com", "password": first}); code != 200 {
			t.Fatalf("login %d %v", code, m)
		}
		if code, m := b.call(t, "GET", "/v1/auth/me", nil); code != 200 || m["email"] != "rosa@example.com" || m["role"] != "user" {
			t.Fatalf("me %d %v", code, m)
		}
	})

	t.Run("signing up with a used address changes nothing and tells its owner", func(t *testing.T) {
		b := newBrowser(srv.URL)
		if code, _ := b.call(t, "POST", "/v1/auth/signup", map[string]any{"email": "rosa@example.com", "password": second}); code != 202 {
			t.Fatalf("signup %d", code)
		}
		if msg := box.next(t, "rosa@example.com"); !strings.Contains(msg, "already have") || strings.Contains(msg, "token=") {
			t.Fatalf("email:\n%s", msg)
		}
		if code, _ := b.call(t, "POST", "/v1/auth/login", map[string]any{"email": "rosa@example.com", "password": first}); code != 200 {
			t.Fatalf("old password stopped working: %d", code)
		}
	})

	t.Run("changing the password ends the other sessions", func(t *testing.T) {
		laptop, phone := newBrowser(srv.URL), newBrowser(srv.URL)
		for _, b := range []*browser{laptop, phone} {
			if code, _ := b.call(t, "POST", "/v1/auth/login", map[string]any{"email": "rosa@example.com", "password": first}); code != 200 {
				t.Fatalf("login %d", code)
			}
		}
		if code, m := laptop.call(t, "POST", "/v1/auth/password", map[string]any{"current_password": first, "new_password": second}); code != 204 {
			t.Fatalf("change %d %v", code, m)
		}
		if msg := box.next(t, "rosa@example.com"); !strings.Contains(msg, "password was changed") {
			t.Fatalf("notice:\n%s", msg)
		}
		if code, _ := laptop.call(t, "GET", "/v1/auth/me", nil); code != 200 {
			t.Fatalf("this session %d", code)
		}
		if code, _ := phone.call(t, "GET", "/v1/auth/me", nil); code != 401 {
			t.Fatalf("other session %d", code)
		}
	})

	t.Run("signing out elsewhere keeps this session", func(t *testing.T) { // P1-3
		here, there := newBrowser(srv.URL), newBrowser(srv.URL)
		for _, b := range []*browser{there, here} {
			if code, _ := b.call(t, "POST", "/v1/auth/login", map[string]any{"email": "rosa@example.com", "password": second}); code != 200 {
				t.Fatalf("login %d", code)
			}
		}
		code, m := here.call(t, "GET", "/v1/auth/sessions", nil)
		list, _ := m["data"].([]any)
		if code != 200 || len(list) < 2 || list[0].(map[string]any)["current"] != true || list[1].(map[string]any)["current"] != false {
			t.Fatalf("sessions %d %v", code, m)
		}
		if code, m := here.call(t, "DELETE", "/v1/auth/sessions", nil); code != 200 || m["ended"] != float64(len(list)-1) {
			t.Fatalf("end others %d %v", code, m)
		}
		if code, _ := here.call(t, "GET", "/v1/auth/me", nil); code != 200 {
			t.Fatalf("this session %d", code)
		}
		if code, _ := there.call(t, "GET", "/v1/auth/me", nil); code != 401 {
			t.Fatalf("other session %d", code)
		}
	})

	t.Run("a reset link works once and ends every session", func(t *testing.T) {
		b, other := newBrowser(srv.URL), newBrowser(srv.URL)
		if code, _ := other.call(t, "POST", "/v1/auth/login", map[string]any{"email": "rosa@example.com", "password": second}); code != 200 {
			t.Fatalf("login %d", code)
		}
		if code, _ := b.call(t, "POST", "/v1/auth/password/forgot", map[string]any{"email": "rosa@example.com"}); code != 202 {
			t.Fatalf("forgot %d", code)
		}
		tok := linkToken(t, box.next(t, "rosa@example.com"), "/reset")
		if code, m := b.call(t, "POST", "/v1/auth/password/reset", map[string]any{"token": tok, "password": first}); code != 200 {
			t.Fatalf("reset %d %v", code, m)
		}
		box.next(t, "rosa@example.com") // the notice
		if code, m := b.call(t, "POST", "/v1/auth/password/reset", map[string]any{"token": tok, "password": second}); code != 400 ||
			codeOf(m) != "invalid_token" {
			t.Fatalf("second use %d %v", code, m)
		}
		if code, _ := other.call(t, "GET", "/v1/auth/me", nil); code != 401 {
			t.Fatalf("session after reset %d", code)
		}
		if code, _ := b.call(t, "POST", "/v1/auth/login", map[string]any{"email": "rosa@example.com", "password": first}); code != 200 {
			t.Fatalf("login with the new password %d", code)
		}
		var n int
		if err := admin.QueryRow(ctx, `SELECT count(*) FROM account_tokens`).Scan(&n); err != nil || n != 0 {
			t.Fatalf("links left: %d %v", n, err)
		}
	})

	t.Run("expired links and week-old unconfirmed accounts are removed", func(t *testing.T) {
		b := newBrowser(srv.URL)
		b.call(t, "POST", "/v1/auth/signup", map[string]any{"email": "late@example.com", "password": first})
		box.next(t, "late@example.com")
		if _, err := admin.Exec(ctx, `UPDATE users SET created_at = now() - interval '8 days' WHERE email = 'late@example.com'`); err != nil {
			t.Fatal(err)
		}
		if _, err := admin.Exec(ctx, `UPDATE account_tokens SET expires_at = now() - interval '1 second'`); err != nil {
			t.Fatal(err)
		}
		links, users, err := svc.CleanUp(ctx)
		if err != nil || links != 1 || users != 1 {
			t.Fatalf("cleanup: links %d users %d err %v", links, users, err)
		}
		var n int
		_ = admin.QueryRow(ctx, `SELECT count(*) FROM users WHERE email IN ('rosa@example.com', 'old@example.com')`).Scan(&n)
		if n != 2 {
			t.Fatalf("confirmed accounts removed: %d left", n)
		}
	})
}
