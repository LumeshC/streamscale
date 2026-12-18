// Package auth implements Phase 8 authentication: local user accounts
// (Argon2id), server-side sessions in an httpOnly cookie with a CSRF token,
// per-user API keys, and the Phase 7 environment service keys. Every request
// resolves to a Principal that owns extraction data.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/LumeshC/streamscale/analytics-api/internal/httpx"
	"github.com/google/uuid"
)

const (
	SessionCookie = "ss_session"
	CSRFCookie    = "ss_csrf"
	CSRFHeader    = "X-CSRF-Token"
	userKeyPrefix = "ssk_"
)

// Errors surfaced to handlers.
var (
	ErrInvalidCredentials = errors.New("invalid email or password")
	ErrThrottled          = errors.New("too many failed sign-in attempts")
	ErrUnauthenticated    = errors.New("authentication required")
	ErrBusy               = errors.New("too many sign-ins at once")
	ErrBadKeyName         = errors.New("name must be 1-100 characters without control characters")
)

// Principal is who a request acts as. ID owns extraction data.
type Principal struct {
	ID         string // "user:<uuid>" or "key:<env key id>"
	UserID     string // empty for env service keys
	Email      string
	Role       string
	Via        string // "session" | "api_key" | "env_key"
	Credential string // session | per-user key id | env key id (audit; stored as api_key_id)
	csrfHash   []byte
}

// IsUser reports whether the principal is a user account (not a service key).
func (p *Principal) IsUser() bool { return p.UserID != "" }

type ctxKey struct{}

// FromContext returns the request's principal (nil outside Require).
func FromContext(ctx context.Context) *Principal {
	p, _ := ctx.Value(ctxKey{}).(*Principal)
	return p
}

// WithPrincipal stores p in ctx (used by Require and by tests).
func WithPrincipal(ctx context.Context, p *Principal) context.Context {
	return context.WithValue(ctx, ctxKey{}, p)
}

// Settings configure sessions and cookies.
type Settings struct {
	CookieSecure bool
	SessionTTL   time.Duration
	SessionIdle  time.Duration
}

// Service authenticates requests and manages sessions and keys.
type Service struct {
	Store    Store    // nil: only env keys work (unit tests / no database)
	Env      *EnvKeys // Phase 7 service keys (may be empty)
	Throttle Throttle
	Settings Settings
	Life     *Lifecycle // P0-1: sign-up, verification, password reset (nil: off)
	Log      *slog.Logger
	Now      func() time.Time
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func hash(b string) []byte {
	h := sha256.Sum256([]byte(b))
	return h[:]
}

func randomToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// printable reports valid UTF-8 without control characters (PostgreSQL text rejects NUL).
func printable(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
}

// NormalizeEmail lower-cases and trims; returns "" if not plausibly an email.
func NormalizeEmail(email string) string {
	e := strings.ToLower(strings.TrimSpace(email))
	at := strings.LastIndexByte(e, '@')
	if at < 1 || at == len(e)-1 || utf8.RuneCountInString(e) > 254 || strings.Contains(e, " ") || !printable(e) {
		return ""
	}
	return e
}

// Authenticate resolves the request to a principal: Authorization: Bearer
// (per-user key or env key) takes precedence over the session cookie.
func (s *Service) Authenticate(r *http.Request) (*Principal, error) {
	if h := r.Header.Get("Authorization"); h != "" {
		scheme, token, ok := strings.Cut(h, " ")
		token = strings.TrimSpace(token)
		if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" || len(token) > 256 {
			return nil, ErrUnauthenticated
		}
		if strings.HasPrefix(token, userKeyPrefix) && s.Store != nil {
			k, u, err := s.Store.KeyByHash(r.Context(), hash(token))
			if errors.Is(err, ErrNotFound) {
				return nil, ErrUnauthenticated
			}
			if err != nil {
				return nil, err
			}
			if k.RevokedAt != nil || u.Disabled {
				return nil, ErrUnauthenticated
			}
			now := s.now()
			if k.LastUsedAt == nil || now.Sub(*k.LastUsedAt) > time.Minute {
				if err := s.Store.TouchKey(r.Context(), k.ID, now); err != nil && s.Log != nil {
					s.Log.Warn("api key last_used update failed", "key_id", k.ID, "err", err)
				}
			}
			return &Principal{ID: "user:" + u.ID, UserID: u.ID, Email: u.Email, Role: u.Role, Via: "api_key",
				Credential: k.ID}, nil
		}
		if id, ok := s.Env.Match(token); ok {
			return &Principal{ID: "key:" + id, Role: "service", Via: "env_key", Credential: id}, nil
		}
		return nil, ErrUnauthenticated
	}
	c, err := r.Cookie(SessionCookie)
	if err != nil || c.Value == "" || s.Store == nil || len(c.Value) > 128 {
		return nil, ErrUnauthenticated
	}
	th := hash(c.Value)
	sess, u, err := s.Store.SessionByHash(r.Context(), th)
	if errors.Is(err, ErrNotFound) {
		return nil, ErrUnauthenticated
	}
	if err != nil {
		return nil, err
	}
	now := s.now()
	if u.Disabled || !now.Before(sess.ExpiresAt) || !now.Before(sess.IdleExpiresAt) {
		_ = s.Store.DeleteSession(r.Context(), th)
		return nil, ErrUnauthenticated
	}
	// Slide the idle window, at most once a minute (avoids a write per request).
	if sess.IdleExpiresAt.Sub(now) < s.Settings.SessionIdle-time.Minute {
		if err := s.Store.ExtendSession(r.Context(), th, now.Add(s.Settings.SessionIdle)); err != nil && s.Log != nil {
			s.Log.Warn("session extend failed", "err", err)
		}
	}
	return &Principal{ID: "user:" + u.ID, UserID: u.ID, Email: u.Email, Role: u.Role, Via: "session",
		Credential: "session", csrfHash: sess.CSRFHash}, nil
}

func safeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

// Require wraps h: 401 without a principal; for cookie sessions, unsafe methods
// must carry X-CSRF-Token matching the session (403 csrf_failed). Bearer
// requests carry no ambient credentials and are exempt.
func (s *Service) Require(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, err := s.Authenticate(r)
		if err != nil {
			if errors.Is(err, ErrUnauthenticated) {
				w.Header().Set("WWW-Authenticate", `Bearer realm="streamscale"`)
				httpx.WriteError(w, r, httpx.NewError(http.StatusUnauthorized, httpx.CodeUnauthorized,
					"sign in or send a valid API key (Authorization: Bearer <key>)"))
				return
			}
			httpx.WriteError(w, r, httpx.Unavailable("authentication is unavailable", err))
			return
		}
		if p.Via == "session" && !safeMethod(r.Method) {
			got := r.Header.Get(CSRFHeader)
			if got == "" || subtle.ConstantTimeCompare(hash(got), p.csrfHash) != 1 {
				httpx.WriteError(w, r, httpx.NewError(http.StatusForbidden, httpx.CodeCSRFFailed,
					"missing or invalid CSRF token"))
				return
			}
		}
		h(w, r.WithContext(WithPrincipal(r.Context(), p)))
	}
}

// RequireOperator is Require for the demo analytics, which belong to nobody's website: admins and the service keys
// that the operator configured. Other users get 403 (Phase 14.3).
func (s *Service) RequireOperator(h http.HandlerFunc) http.HandlerFunc {
	return s.Require(func(w http.ResponseWriter, r *http.Request) {
		if p := FromContext(r.Context()); p.Role != "admin" && p.Role != "service" {
			httpx.WriteError(w, r, httpx.NewError(http.StatusForbidden, httpx.CodeForbidden, "admin role required"))
			return
		}
		h(w, r)
	})
}

// LoginResult is a new session.
type LoginResult struct {
	User      *User
	Token     string
	CSRF      string
	ExpiresAt time.Time
}

// Login verifies credentials and creates a session. Unknown users cost the same
// as wrong passwords; failures are throttled per email.
func (s *Service) Login(ctx context.Context, email, password, userAgent string) (*LoginResult, error) {
	if s.Store == nil {
		return nil, ErrInvalidCredentials
	}
	email = NormalizeEmail(email)
	throttleKey := hex.EncodeToString(hash("login:" + email))[:32]
	if s.Throttle != nil {
		if blocked, _ := s.Throttle.Blocked(ctx, throttleKey); blocked {
			return nil, ErrThrottled
		}
	}
	u, err := s.Store.UserByEmail(ctx, email)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	stored := dummyHash
	if u != nil {
		stored = u.PasswordHash
	}
	ok, verr := verifyLimited(ctx, password, stored)
	if errors.Is(verr, ErrBusy) { // nothing was checked: not a failed attempt
		return nil, ErrBusy
	}
	if u == nil || u.Disabled || !ok || verr != nil {
		if s.Throttle != nil {
			s.Throttle.Fail(ctx, throttleKey)
		}
		return nil, ErrInvalidCredentials
	}
	if s.Throttle != nil {
		s.Throttle.Reset(ctx, throttleKey)
	}
	if u.EmailVerifiedAt == nil { // told only after the right password: no hint about other addresses
		return nil, ErrNotVerified
	}
	token, err := randomToken(32)
	if err != nil {
		return nil, err
	}
	csrf, err := randomToken(32)
	if err != nil {
		return nil, err
	}
	now := s.now()
	userAgent = httpx.CleanText(userAgent, 200)
	sess := Session{TokenHash: hash(token), UserID: u.ID, CSRFHash: hash(csrf), CreatedAt: now,
		ExpiresAt: now.Add(s.Settings.SessionTTL), IdleExpiresAt: now.Add(s.Settings.SessionIdle), UserAgent: userAgent}
	if err := s.Store.CreateSession(ctx, sess); err != nil {
		return nil, err
	}
	_ = s.Store.TouchLogin(ctx, u.ID, now)
	return &LoginResult{User: u, Token: token, CSRF: csrf, ExpiresAt: sess.ExpiresAt}, nil
}

// Logout deletes the session behind the cookie (if any).
func (s *Service) Logout(r *http.Request) error {
	c, err := r.Cookie(SessionCookie)
	if err != nil || s.Store == nil {
		return nil
	}
	return s.Store.DeleteSession(r.Context(), hash(c.Value))
}

// CreateUser hashes the password and stores a new account (admin CLI).
func (s *Service) CreateUser(ctx context.Context, email, password, role string) (*User, error) {
	email = NormalizeEmail(email)
	if email == "" {
		return nil, errors.New("invalid email address")
	}
	if role != "admin" && role != "user" {
		return nil, errors.New("role must be admin or user")
	}
	h, err := HashPassword(password)
	if err != nil {
		return nil, err
	}
	now := s.now()
	// An admin creates the account for a known person: the address counts as verified.
	u := User{ID: uuid.NewString(), Email: email, PasswordHash: h, Role: role, CreatedAt: now, EmailVerifiedAt: &now}
	if err := s.Store.CreateUser(ctx, u); err != nil {
		return nil, err
	}
	return &u, nil
}

// ErrConfirmation means a destructive request lacked its typed confirmation.
var ErrConfirmation = errors.New("confirmation does not match")

// DeleteConfirmation is the text a user types to delete their account.
const DeleteConfirmation = "DELETE"

// DeleteAccount deletes the signed-in user's account and data after re-checking the
// password (failures count towards the sign-in throttle).
func (s *Service) DeleteAccount(ctx context.Context, p *Principal, password, confirm string) (*DeletedUser, error) {
	if s.Store == nil || p == nil || !p.IsUser() {
		return nil, ErrUnauthenticated
	}
	if confirm != DeleteConfirmation {
		return nil, ErrConfirmation
	}
	throttleKey := hex.EncodeToString(hash("login:" + NormalizeEmail(p.Email)))[:32]
	if s.Throttle != nil {
		if blocked, _ := s.Throttle.Blocked(ctx, throttleKey); blocked {
			return nil, ErrThrottled
		}
	}
	u, err := s.Store.UserByEmail(ctx, NormalizeEmail(p.Email))
	if err != nil {
		return nil, err
	}
	ok, verr := verifyLimited(ctx, password, u.PasswordHash)
	if errors.Is(verr, ErrBusy) {
		return nil, ErrBusy
	}
	if u.ID != p.UserID || !ok || verr != nil {
		if s.Throttle != nil {
			s.Throttle.Fail(ctx, throttleKey)
		}
		return nil, ErrInvalidCredentials
	}
	d, err := s.Store.DeleteUser(ctx, u.ID, "user_deleted")
	if err == nil && s.Log != nil {
		s.Log.Info("user deleted (self-service)", "user_id", d.UserID, "jobs", d.Jobs, "documents", d.Documents)
	}
	return d, err
}

// NewKey creates a per-user API key and returns its plaintext once.
func (s *Service) NewKey(ctx context.Context, userID, name string) (*APIKey, string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 100 || !printable(name) {
		return nil, "", ErrBadKeyName
	}
	secret, err := randomToken(32)
	if err != nil {
		return nil, "", err
	}
	token := userKeyPrefix + secret
	idb := make([]byte, 6)
	if _, err := rand.Read(idb); err != nil {
		return nil, "", err
	}
	k := APIKey{ID: "key_" + hex.EncodeToString(idb), UserID: userID, Name: name, Hash: hash(token),
		Prefix: token[:12], CreatedAt: s.now()}
	if err := s.Store.CreateKey(ctx, k); err != nil {
		return nil, "", err
	}
	return &k, token, nil
}

// SetSessionCookies writes the session and CSRF cookies.
func (s *Service) SetSessionCookies(w http.ResponseWriter, res *LoginResult) {
	maxAge := int(time.Until(res.ExpiresAt).Seconds())
	http.SetCookie(w, &http.Cookie{Name: SessionCookie, Value: res.Token, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: s.Settings.CookieSecure, SameSite: http.SameSiteLaxMode})
	// Readable by the dashboard so it can send X-CSRF-Token after a reload.
	http.SetCookie(w, &http.Cookie{Name: CSRFCookie, Value: res.CSRF, Path: "/", MaxAge: maxAge,
		HttpOnly: false, Secure: s.Settings.CookieSecure, SameSite: http.SameSiteStrictMode})
}

// ClearSessionCookies expires both cookies.
func (s *Service) ClearSessionCookies(w http.ResponseWriter) {
	for _, name := range []string{SessionCookie, CSRFCookie} {
		http.SetCookie(w, &http.Cookie{Name: name, Value: "", Path: "/", MaxAge: -1, HttpOnly: name == SessionCookie,
			Secure: s.Settings.CookieSecure, SameSite: http.SameSiteLaxMode})
	}
}
