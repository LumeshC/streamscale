package auth

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LumeshC/streamscale/analytics-api/internal/httpx"
)

// ---------------- fake store ----------------

type fakeStore struct {
	mu       sync.Mutex
	users    map[string]*User // by email
	sessions map[string]*Session
	keys     map[string]*APIKey // by hash hex
	deleted  []string
}

func newFake() *fakeStore {
	return &fakeStore{users: map[string]*User{}, sessions: map[string]*Session{}, keys: map[string]*APIKey{}}
}

func (f *fakeStore) CreateUser(_ context.Context, u User) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.users[u.Email]; ok {
		return ErrConflict
	}
	f.users[u.Email] = &u
	return nil
}
func (f *fakeStore) UserByEmail(_ context.Context, email string) (*User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if u, ok := f.users[email]; ok {
		c := *u
		return &c, nil
	}
	return nil, ErrNotFound
}
func (f *fakeStore) byID(id string) *User {
	for _, u := range f.users {
		if u.ID == id {
			return u
		}
	}
	return nil
}
func (f *fakeStore) ListUsers(context.Context) ([]User, error) { return nil, nil }
func (f *fakeStore) SetUserDisabled(_ context.Context, email string, d bool) error {
	f.users[email].Disabled = d
	return nil
}
func (f *fakeStore) TouchLogin(context.Context, string, time.Time) error { return nil }
func (f *fakeStore) CreateSession(_ context.Context, s Session) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sessions[hex.EncodeToString(s.TokenHash)] = &s
	return nil
}
func (f *fakeStore) SessionByHash(_ context.Context, h []byte) (*Session, *User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.sessions[hex.EncodeToString(h)]
	if !ok {
		return nil, nil, ErrNotFound
	}
	c := *s
	u := *f.byID(s.UserID)
	return &c, &u, nil
}
func (f *fakeStore) ExtendSession(_ context.Context, h []byte, idle time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s, ok := f.sessions[hex.EncodeToString(h)]; ok {
		s.IdleExpiresAt = idle
	}
	return nil
}
func (f *fakeStore) DeleteSession(_ context.Context, h []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.sessions, hex.EncodeToString(h))
	return nil
}
func (f *fakeStore) DeleteUserSessions(context.Context, string) error { return nil }
func (f *fakeStore) ListSessions(_ context.Context, userID string, now time.Time) ([]Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Session
	for _, s := range f.sessions {
		if s.UserID == userID && s.ExpiresAt.After(now) && s.IdleExpiresAt.After(now) {
			out = append(out, *s)
		}
	}
	return out, nil
}
func (f *fakeStore) DeleteOtherSessions(_ context.Context, userID string, keep []byte) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := int64(0)
	for k, s := range f.sessions {
		if s.UserID == userID && k != hex.EncodeToString(keep) {
			delete(f.sessions, k)
			n++
		}
	}
	return n, nil
}
func (f *fakeStore) DeleteUser(_ context.Context, userID, _ string) (*DeletedUser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u := f.byID(userID)
	if u == nil {
		return nil, ErrNotFound
	}
	delete(f.users, u.Email)
	for k, s := range f.sessions {
		if s.UserID == userID {
			delete(f.sessions, k)
		}
	}
	for k, key := range f.keys {
		if key.UserID == userID {
			delete(f.keys, k)
		}
	}
	f.deleted = append(f.deleted, userID)
	return &DeletedUser{UserID: userID, Email: u.Email}, nil
}
func (f *fakeStore) DeleteExpiredSessions(context.Context, time.Time) (int64, error) { return 0, nil }
func (f *fakeStore) CreateKey(_ context.Context, k APIKey) error {
	f.keys[hex.EncodeToString(k.Hash)] = &k
	return nil
}
func (f *fakeStore) ListKeys(_ context.Context, userID string) ([]APIKey, error) {
	var out []APIKey
	for _, k := range f.keys {
		if k.UserID == userID {
			out = append(out, *k)
		}
	}
	return out, nil
}
func (f *fakeStore) RevokeKey(_ context.Context, userID, keyID string, at time.Time) (bool, error) {
	for _, k := range f.keys {
		if k.ID == keyID && k.UserID == userID {
			k.RevokedAt = &at
			return true, nil
		}
	}
	return false, nil
}
func (f *fakeStore) KeyByHash(_ context.Context, h []byte) (*APIKey, *User, error) {
	k, ok := f.keys[hex.EncodeToString(h)]
	if !ok {
		return nil, nil, ErrNotFound
	}
	c := *k
	u := *f.byID(k.UserID)
	return &c, &u, nil
}
func (f *fakeStore) TouchKey(context.Context, string, time.Time) error { return nil }

// ---------------- harness ----------------

const pw = "correct horse battery staple"

type env struct {
	store *fakeStore
	svc   *Service
	now   time.Time
	h     http.Handler
	logs  *lockedBuffer
}

// lockedBuffer collects logs from the request log and the mail queue's
// goroutine, so writes and reads are serialised.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{store: newFake(), now: time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC), logs: &lockedBuffer{}}
	sum := sha256.Sum256([]byte("env-service-key-123456"))
	envKeys, _ := ParseEnvKeys("svc:" + hex.EncodeToString(sum[:]))
	e.svc = &Service{Store: e.store, Env: envKeys,
		Throttle: &MemoryThrottle{MaxFailures: 3, Window: 15 * time.Minute, Now: func() time.Time { return e.now }},
		Settings: Settings{CookieSecure: true, SessionTTL: 12 * time.Hour, SessionIdle: 2 * time.Hour},
		Now:      func() time.Time { return e.now }}
	if _, err := e.svc.CreateUser(context.Background(), "Ada@Example.com", pw, "user"); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	for _, rt := range (&Handler{Svc: e.svc}).Routes() {
		mux.Handle(rt.Method+" "+rt.Path, rt.Handler)
	}
	// A protected mutation to exercise CSRF.
	mux.Handle("POST /v1/thing", e.svc.Require(func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteJSON(w, 200, map[string]string{"principal": FromContext(r.Context()).ID})
	}))
	mux.Handle("GET /demo", e.svc.RequireOperator(func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteJSON(w, 200, map[string]string{"principal": FromContext(r.Context()).ID})
	}))
	e.h = httpx.Chain(mux, slog.New(slog.NewJSONHandler(e.logs, nil)), 5*time.Second)
	return e
}

type resp struct {
	code    int
	body    map[string]any
	cookies []*http.Cookie
	header  http.Header
}

func (e *env) do(method, path, body string, hdr map[string]string, cookies ...*http.Cookie) resp {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	var m map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &m)
	return resp{rec.Code, m, rec.Result().Cookies(), rec.Header()}
}

func cookie(cs []*http.Cookie, name string) *http.Cookie {
	for _, c := range cs {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func (e *env) login(t *testing.T) (*http.Cookie, string) {
	t.Helper()
	r := e.do("POST", "/v1/auth/login", `{"email":"ada@example.com","password":"`+pw+`"}`, nil)
	if r.code != 200 {
		t.Fatalf("login %d %v", r.code, r.body)
	}
	return cookie(r.cookies, SessionCookie), r.body["csrf_token"].(string)
}

func errCode(r resp) string {
	e, _ := r.body["error"].(map[string]any)
	c, _ := e["code"].(string)
	return c
}

// ---------------- tests ----------------

func TestPasswordHashing(t *testing.T) {
	h, err := HashPassword(pw)
	if err != nil || !strings.HasPrefix(h, "$argon2id$v=19$m=19456,t=2,p=1$") {
		t.Fatalf("hash %q %v", h, err)
	}
	h2, _ := HashPassword(pw)
	if h == h2 {
		t.Fatal("salt not random")
	}
	if ok, err := VerifyPassword(pw, h); !ok || err != nil {
		t.Fatal("correct password rejected")
	}
	if ok, _ := VerifyPassword(pw+"x", h); ok {
		t.Fatal("wrong password accepted")
	}
	if _, err := HashPassword("short"); err != ErrWeakPassword {
		t.Fatal("weak password accepted")
	}
	for _, bad := range []string{"", "$bcrypt$x", "$argon2id$v=19$m=1,t=1,p=1$!!$!!", "$argon2id$v=19$m=99999999,t=1,p=1$AA$AA"} {
		if _, err := VerifyPassword(pw, bad); err == nil {
			t.Errorf("malformed hash %q accepted", bad)
		}
	}
}

func TestParseEnvKeys(t *testing.T) {
	sum := sha256.Sum256([]byte("x"))
	good := "a:" + hex.EncodeToString(sum[:])
	if k, err := ParseEnvKeys(good); err != nil || !k.Configured() {
		t.Fatal(err)
	}
	for _, bad := range []string{"nocolon", "a:zz", "bad id:" + hex.EncodeToString(sum[:]), good + "," + good} {
		if _, err := ParseEnvKeys(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	// Errors end up in the log: they give the position, never what was entered.
	for _, bad := range []string{good + ",mixed-up:service", good + ",,mixed-up", good + "," + good} {
		_, err := ParseEnvKeys(bad)
		if err == nil || !strings.Contains(err.Error(), "entry 2") || strings.Contains(err.Error(), "mixed-up") {
			t.Errorf("error for %q: %v", bad, err)
		}
	}
	if id, ok := (&EnvKeys{}).Match("x"); ok || id != "" {
		t.Fatal("empty key set matched")
	}
}

func TestLoginSessionAndCookies(t *testing.T) {
	e := newEnv(t)
	r := e.do("POST", "/v1/auth/login", `{"email":"  ADA@example.com ","password":"`+pw+`"}`, nil)
	if r.code != 200 || r.body["user"].(map[string]any)["email"] != "ada@example.com" || r.body["csrf_token"] == "" {
		t.Fatalf("login %d %v", r.code, r.body)
	}
	sc, cc := cookie(r.cookies, SessionCookie), cookie(r.cookies, CSRFCookie)
	if sc == nil || !sc.HttpOnly || !sc.Secure || sc.SameSite != http.SameSiteLaxMode || sc.Path != "/" {
		t.Fatalf("session cookie flags %+v", sc)
	}
	if cc == nil || cc.HttpOnly || cc.Value != r.body["csrf_token"] {
		t.Fatalf("csrf cookie %+v", cc)
	}
	if r.header.Get("Cache-Control") != "no-store" {
		t.Fatal("login response cacheable")
	}
	for k := range e.store.sessions { // only hashes are stored
		if strings.Contains(k, sc.Value) {
			t.Fatal("raw session token stored")
		}
	}
	me := e.do("GET", "/v1/auth/me", "", nil, sc)
	if me.code != 200 || me.body["via"] != "session" || !strings.HasPrefix(me.body["principal"].(string), "user:") {
		t.Fatalf("me %d %v", me.code, me.body)
	}
	if strings.Contains(e.logs.String(), pw) || strings.Contains(e.logs.String(), sc.Value) {
		t.Fatal("password or session token logged")
	}
}

func TestLoginFailuresAreGenericAndThrottled(t *testing.T) {
	e := newEnv(t)
	wrong := e.do("POST", "/v1/auth/login", `{"email":"ada@example.com","password":"wrong password!!"}`, nil)
	unknown := e.do("POST", "/v1/auth/login", `{"email":"nobody@example.com","password":"wrong password!!"}`, nil)
	if wrong.code != 401 || unknown.code != 401 {
		t.Fatalf("codes %d %d", wrong.code, unknown.code)
	}
	wm := wrong.body["error"].(map[string]any)["message"]
	um := unknown.body["error"].(map[string]any)["message"]
	if wm != um || wm != "invalid email or password" {
		t.Fatalf("messages differ (enumeration): %q vs %q", wm, um)
	}
	e.do("POST", "/v1/auth/login", `{"email":"ada@example.com","password":"wrong password!!"}`, nil)
	e.do("POST", "/v1/auth/login", `{"email":"ada@example.com","password":"wrong password!!"}`, nil)
	r := e.do("POST", "/v1/auth/login", `{"email":"ada@example.com","password":"`+pw+`"}`, nil)
	if r.code != 429 || r.header.Get("Retry-After") == "" || errCode(r) != httpx.CodeRateLimited {
		t.Fatalf("throttle: %d", r.code)
	}
	e.now = e.now.Add(16 * time.Minute) // window passes
	if r := e.do("POST", "/v1/auth/login", `{"email":"ada@example.com","password":"`+pw+`"}`, nil); r.code != 200 {
		t.Fatalf("after window: %d", r.code)
	}
	for _, body := range []string{`{"email":"nope","password":"x"}`, `{"email":"a@b.c"}`, `{"user":"x"}`, `not json`} {
		if r := e.do("POST", "/v1/auth/login", body, nil); r.code != 400 {
			t.Errorf("%s: %d", body, r.code)
		}
	}
}

func TestDisabledUserCannotLoginOrUseSession(t *testing.T) {
	e := newEnv(t)
	sc, _ := e.login(t)
	_ = e.store.SetUserDisabled(context.Background(), "ada@example.com", true)
	if r := e.do("GET", "/v1/auth/me", "", nil, sc); r.code != 401 {
		t.Fatalf("disabled session: %d", r.code)
	}
	if r := e.do("POST", "/v1/auth/login", `{"email":"ada@example.com","password":"`+pw+`"}`, nil); r.code != 401 {
		t.Fatalf("disabled login: %d", r.code)
	}
}

func TestSessionExpiry(t *testing.T) {
	e := newEnv(t)
	sc, _ := e.login(t)
	e.now = e.now.Add(90 * time.Minute) // within idle (2h): slides idle window
	if r := e.do("GET", "/v1/auth/me", "", nil, sc); r.code != 200 {
		t.Fatalf("active session: %d", r.code)
	}
	e.now = e.now.Add(110 * time.Minute) // 110 min since last use: still inside the slid window
	if r := e.do("GET", "/v1/auth/me", "", nil, sc); r.code != 200 {
		t.Fatalf("slid session: %d", r.code)
	}
	e.now = e.now.Add(121 * time.Minute) // idle timeout
	if r := e.do("GET", "/v1/auth/me", "", nil, sc); r.code != 401 {
		t.Fatalf("idle-expired session: %d", r.code)
	}
	if len(e.store.sessions) != 0 {
		t.Fatal("expired session not deleted")
	}
	sc, _ = e.login(t)
	for i := 0; i < 13; i++ { // keep it active, but pass the 12 h absolute limit
		e.now = e.now.Add(time.Hour)
		e.do("GET", "/v1/auth/me", "", nil, sc)
	}
	if r := e.do("GET", "/v1/auth/me", "", nil, sc); r.code != 401 {
		t.Fatalf("absolute expiry: %d", r.code)
	}
}

func TestCSRF(t *testing.T) {
	e := newEnv(t)
	sc, csrf := e.login(t)
	if r := e.do("POST", "/v1/thing", "", nil, sc); r.code != 403 || errCode(r) != httpx.CodeCSRFFailed {
		t.Fatalf("missing csrf: %d", r.code)
	}
	if r := e.do("POST", "/v1/thing", "", map[string]string{CSRFHeader: "forged"}, sc); r.code != 403 {
		t.Fatalf("wrong csrf: %d", r.code)
	}
	if r := e.do("POST", "/v1/thing", "", map[string]string{CSRFHeader: csrf}, sc); r.code != 200 {
		t.Fatalf("valid csrf: %d", r.code)
	}
	if r := e.do("GET", "/v1/auth/me", "", nil, sc); r.code != 200 {
		t.Fatalf("safe method needs no csrf: %d", r.code)
	}
	// Bearer requests carry no ambient credentials: exempt.
	if r := e.do("POST", "/v1/thing", "", map[string]string{"Authorization": "Bearer env-service-key-123456"}); r.code != 200 ||
		r.body["principal"] != "key:svc" {
		t.Fatalf("env key: %d %v", r.code, r.body)
	}
}

func TestPerUserAPIKeys(t *testing.T) {
	e := newEnv(t)
	sc, csrf := e.login(t)
	h := map[string]string{CSRFHeader: csrf}
	r := e.do("POST", "/v1/auth/keys", `{"name":"ci"}`, h, sc)
	if r.code != 201 {
		t.Fatalf("create %d %v", r.code, r.body)
	}
	token := r.body["token"].(string)
	key := r.body["key"].(map[string]any)
	if !strings.HasPrefix(token, "ssk_") || key["prefix"] != token[:12] {
		t.Fatalf("token/prefix %q %v", token, key)
	}
	list := e.do("GET", "/v1/auth/keys", "", nil, sc)
	raw, _ := json.Marshal(list.body)
	if list.code != 200 || strings.Contains(string(raw), token) || strings.Contains(string(raw), "hash") {
		t.Fatalf("list leaks secrets: %s", raw)
	}
	bearer := map[string]string{"Authorization": "Bearer " + token}
	me := e.do("GET", "/v1/auth/me", "", bearer)
	if me.code != 200 || me.body["via"] != "api_key" || me.body["email"] != "ada@example.com" {
		t.Fatalf("key auth %d %v", me.code, me.body)
	}
	if r := e.do("DELETE", "/v1/auth/keys/"+key["key_id"].(string), "", h, sc); r.code != 204 {
		t.Fatalf("revoke %d", r.code)
	}
	if r := e.do("GET", "/v1/auth/me", "", bearer); r.code != 401 {
		t.Fatalf("revoked key still works: %d", r.code)
	}
	if r := e.do("DELETE", "/v1/auth/keys/key_nope", "", h, sc); r.code != 404 {
		t.Fatalf("unknown key: %d", r.code)
	}
	if r := e.do("POST", "/v1/auth/keys", `{"name":""}`, h, sc); r.code != 400 {
		t.Fatalf("empty name: %d", r.code)
	}
	// Service keys are not user accounts: they cannot manage keys.
	if r := e.do("GET", "/v1/auth/keys", "", map[string]string{"Authorization": "Bearer env-service-key-123456"}); r.code != 403 {
		t.Fatalf("env key manages keys: %d", r.code)
	}
	if r := e.do("GET", "/v1/auth/me", "", map[string]string{"Authorization": "Bearer ssk_unknown"}); r.code != 401 {
		t.Fatalf("unknown user key: %d", r.code)
	}
	if strings.Contains(e.logs.String(), token) {
		t.Fatal("API key logged")
	}
}

func TestLogout(t *testing.T) {
	e := newEnv(t)
	sc, csrf := e.login(t)
	if r := e.do("POST", "/v1/auth/logout", "", nil, sc); r.code != 403 {
		t.Fatalf("logout without csrf: %d", r.code)
	}
	r := e.do("POST", "/v1/auth/logout", "", map[string]string{CSRFHeader: csrf}, sc)
	if r.code != 204 || cookie(r.cookies, SessionCookie).MaxAge >= 0 {
		t.Fatalf("logout %d %+v", r.code, r.cookies)
	}
	if r := e.do("GET", "/v1/auth/me", "", nil, sc); r.code != 401 {
		t.Fatalf("session survives logout: %d", r.code)
	}
	if r := e.do("GET", "/v1/auth/me", "", nil); r.code != 401 || r.header.Get("WWW-Authenticate") == "" {
		t.Fatalf("anonymous me: %d", r.code)
	}
}

func TestDeleteMe(t *testing.T) {
	e := newEnv(t)
	sc, csrf := e.login(t)
	h := map[string]string{CSRFHeader: csrf}
	kr := e.do("POST", "/v1/auth/keys", `{"name":"ci"}`, h, sc)
	bearer := map[string]string{"Authorization": "Bearer " + kr.body["token"].(string)}

	if r := e.do("DELETE", "/v1/me", `{"password":"`+pw+`","confirm":"DELETE"}`, nil, sc); r.code != 403 ||
		errCode(r) != "csrf_failed" {
		t.Fatalf("without csrf: %d %v", r.code, r.body)
	}
	// A leaked API key can never delete its owner.
	if r := e.do("DELETE", "/v1/me", `{"password":"`+pw+`","confirm":"DELETE"}`, bearer); r.code != 403 {
		t.Fatalf("api key deleted the account: %d", r.code)
	}
	if r := e.do("DELETE", "/v1/me", `{"password":"`+pw+`","confirm":"delete"}`, h, sc); r.code != 400 {
		t.Fatalf("wrong confirmation: %d", r.code)
	}
	// Wrong password: 403 (the session stays valid) and counted by the sign-in throttle.
	for i := 0; i < 3; i++ {
		if r := e.do("DELETE", "/v1/me", `{"password":"nope","confirm":"DELETE"}`, h, sc); r.code != 403 {
			t.Fatalf("wrong password: %d", r.code)
		}
	}
	if r := e.do("GET", "/v1/auth/me", "", nil, sc); r.code != 200 {
		t.Fatalf("session ended by a wrong password: %d", r.code)
	}
	if r := e.do("DELETE", "/v1/me", `{"password":"`+pw+`","confirm":"DELETE"}`, h, sc); r.code != 429 {
		t.Fatalf("throttle: %d", r.code)
	}
	if len(e.store.deleted) != 0 {
		t.Fatal("deleted before the password was accepted")
	}
	e.now = e.now.Add(16 * time.Minute)
	sc, csrf = e.login(t)
	r := e.do("DELETE", "/v1/me", `{"password":"`+pw+`","confirm":"DELETE"}`, map[string]string{CSRFHeader: csrf}, sc)
	if r.code != 200 || r.body["deleted"] != true || cookie(r.cookies, SessionCookie).MaxAge >= 0 {
		t.Fatalf("delete %d %v", r.code, r.body)
	}
	if len(e.store.deleted) != 1 {
		t.Fatalf("deleted %v", e.store.deleted)
	}
	if r := e.do("GET", "/v1/auth/me", "", nil, sc); r.code != 401 {
		t.Fatalf("session survives deletion: %d", r.code)
	}
	if r := e.do("GET", "/v1/auth/me", "", bearer); r.code != 401 {
		t.Fatalf("api key survives deletion: %d", r.code)
	}
	if strings.Contains(e.logs.String(), pw) {
		t.Fatal("password logged")
	}
}

// Phase 14.3: the demo analytics are for admins and the operator's service keys.
func TestDemoAnalyticsAreForOperators(t *testing.T) {
	e := newEnv(t)
	if _, err := e.svc.CreateUser(context.Background(), "root@example.com", pw, "admin"); err != nil {
		t.Fatal(err)
	}
	bearer := func(k string) map[string]string { return map[string]string{"Authorization": "Bearer " + k} }
	userKey := func(email string) string {
		u, err := e.store.UserByEmail(context.Background(), email)
		if err != nil {
			t.Fatal(err)
		}
		_, token, err := e.svc.NewKey(context.Background(), u.ID, "k")
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	session, _ := e.login(t)
	if r := e.do("GET", "/demo", "", nil, session); r.code != 403 || errCode(r) != "forbidden" {
		t.Errorf("a user's session: %d %v", r.code, r.body)
	}
	for who, c := range map[string]struct {
		hdr  map[string]string
		want int
	}{
		"nobody": {nil, 401}, "a user's key": {bearer(userKey("ada@example.com")), 403},
		"an admin's key": {bearer(userKey("root@example.com")), 200}, "a service key": {bearer("env-service-key-123456"), 200},
	} {
		if r := e.do("GET", "/demo", "", c.hdr); r.code != c.want {
			t.Errorf("%s: %d, want %d", who, r.code, c.want)
		}
	}
}
