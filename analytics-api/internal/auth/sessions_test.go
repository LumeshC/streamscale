package auth

import (
	"testing"
	"time"
)

func TestSessionsAreListedAndEndedElsewhere(t *testing.T) {
	e := newEnv(t)
	login := func(agent string) (resp, map[string]string) {
		r := e.do("POST", "/v1/auth/login", `{"email":"ada@example.com","password":"`+pw+`"}`, map[string]string{"User-Agent": agent})
		if r.code != 200 {
			t.Fatalf("login %d %v", r.code, r.body)
		}
		return r, map[string]string{CSRFHeader: r.body["csrf_token"].(string)}
	}
	phone, _ := login("Phone")
	e.now = e.now.Add(time.Hour)
	laptop, csrf := login("Laptop")
	own, other := cookie(laptop.cookies, SessionCookie), cookie(phone.cookies, SessionCookie)

	r := e.do("GET", "/v1/auth/sessions", "", nil, own)
	list, _ := r.body["data"].([]any)
	if r.code != 200 || len(list) != 2 {
		t.Fatalf("%d %v", r.code, r.body)
	}
	for _, x := range list {
		s := x.(map[string]any)
		if s["current"] != (s["user_agent"] == "Laptop") || s["last_active_at"] != s["created_at"] {
			t.Errorf("%v", s)
		}
		if len(s) != 5 {
			t.Errorf("more is told than needed: %v", s)
		}
	}

	if r := e.do("DELETE", "/v1/auth/sessions", "", nil, own); r.code != 403 {
		t.Fatalf("without a CSRF token: %d", r.code)
	}
	if r := e.do("DELETE", "/v1/auth/sessions", "", csrf, own); r.code != 200 || r.body["ended"] != 1.0 {
		t.Fatalf("%d %v", r.code, r.body)
	}
	if r := e.do("GET", "/v1/auth/me", "", nil, own); r.code != 200 {
		t.Fatalf("this session ended too: %d", r.code)
	}
	if r := e.do("GET", "/v1/auth/me", "", nil, other); r.code != 401 {
		t.Fatalf("the other session still works: %d", r.code)
	}
}

func TestSessionsNeedASession(t *testing.T) {
	e := newEnv(t)
	key := map[string]string{"Authorization": "Bearer env-service-key-123456"}
	for _, m := range []string{"GET", "DELETE"} {
		if r := e.do(m, "/v1/auth/sessions", "", nil); r.code != 401 {
			t.Errorf("%s signed out: %d", m, r.code)
		}
		if r := e.do(m, "/v1/auth/sessions", "", key); r.code != 403 {
			t.Errorf("%s with a key: %d", m, r.code)
		}
	}
}
