package auth

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"time"

	"github.com/LumeshC/streamscale/analytics-api/internal/httpx"
)

// Handler serves /v1/auth/*.
type Handler struct{ Svc *Service }

// Routes lists the auth operations.
func (h *Handler) Routes() []httpx.MethodRoute {
	return []httpx.MethodRoute{
		{Method: http.MethodPost, Path: "/v1/auth/login", Handler: h.login},
		{Method: http.MethodPost, Path: "/v1/auth/logout", Handler: h.Svc.Require(h.logout)},
		{Method: http.MethodGet, Path: "/v1/auth/me", Handler: h.Svc.Require(h.me)},
		{Method: http.MethodDelete, Path: "/v1/me", Handler: h.Svc.Require(h.deleteMe)},
		{Method: http.MethodGet, Path: "/v1/auth/keys", Handler: h.Svc.Require(h.listKeys)},
		{Method: http.MethodPost, Path: "/v1/auth/keys", Handler: h.Svc.Require(h.createKey)},
		{Method: http.MethodDelete, Path: "/v1/auth/keys/{key_id}", Handler: h.Svc.Require(h.revokeKey)},
		// P0-1: account lifecycle.
		{Method: http.MethodGet, Path: "/v1/auth/options", Handler: h.options},
		{Method: http.MethodPost, Path: "/v1/auth/signup", Handler: h.signup},
		{Method: http.MethodPost, Path: "/v1/auth/verify", Handler: h.verify},
		{Method: http.MethodPost, Path: "/v1/auth/verify/resend", Handler: h.resend},
		{Method: http.MethodPost, Path: "/v1/auth/password/forgot", Handler: h.forgot},
		{Method: http.MethodPost, Path: "/v1/auth/password/reset", Handler: h.reset},
		{Method: http.MethodPost, Path: "/v1/auth/password", Handler: h.Svc.Require(h.changePassword)},
		// P1-3: where the account is signed in.
		{Method: http.MethodGet, Path: "/v1/auth/sessions", Handler: h.Svc.Require(h.listSessions)},
		{Method: http.MethodDelete, Path: "/v1/auth/sessions", Handler: h.Svc.Require(h.endOtherSessions)},
	}
}

type userView struct {
	UserID string `json:"user_id"`
	Email  string `json:"email"`
	Role   string `json:"role"`
}

func readJSON(r *http.Request, v any) error {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/json" {
		return httpx.NewError(http.StatusUnsupportedMediaType, httpx.CodeUnsupportedMediaType,
			"Content-Type must be application/json")
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return httpx.InvalidBody(httpx.FieldError{Field: "body", Reason: "invalid JSON or unknown field"})
	}
	return nil
}

func writeBusy(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Retry-After", "5")
	httpx.WriteError(w, r, httpx.NewError(http.StatusTooManyRequests, httpx.CodeBusy,
		"too many sign-ins at once; try again in a few seconds"))
}

func (h *Handler) login(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := readJSON(r, &body); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var errs []httpx.FieldError
	if NormalizeEmail(body.Email) == "" {
		errs = append(errs, httpx.FieldError{Field: "email", Reason: "must be an email address"})
	}
	if body.Password == "" {
		errs = append(errs, httpx.FieldError{Field: "password", Reason: "is required"})
	}
	if len(errs) > 0 {
		httpx.WriteError(w, r, httpx.InvalidBody(errs...))
		return
	}
	res, err := h.Svc.Login(r.Context(), body.Email, body.Password, r.UserAgent())
	switch {
	case errors.Is(err, ErrThrottled):
		w.Header().Set("Retry-After", "900")
		httpx.WriteError(w, r, httpx.NewError(http.StatusTooManyRequests, httpx.CodeRateLimited,
			"too many failed sign-in attempts; try again later"))
		return
	case errors.Is(err, ErrBusy):
		writeBusy(w, r)
		return
	case errors.Is(err, ErrInvalidCredentials):
		httpx.WriteError(w, r, httpx.NewError(http.StatusUnauthorized, httpx.CodeUnauthorized,
			"invalid email or password"))
		return
	case errors.Is(err, ErrNotVerified):
		httpx.WriteError(w, r, httpx.NewError(http.StatusForbidden, httpx.CodeEmailNotVerified,
			"confirm your email address first: open the link we sent you"))
		return
	case err != nil:
		httpx.WriteError(w, r, httpx.Unavailable("sign-in is unavailable", err))
		return
	}
	h.Svc.SetSessionCookies(w, res)
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"user":       userView{res.User.ID, res.User.Email, res.User.Role},
		"csrf_token": res.CSRF,
		"expires_at": res.ExpiresAt,
	})
}

func (h *Handler) logout(w http.ResponseWriter, r *http.Request) {
	if err := h.Svc.Logout(r); err != nil {
		httpx.WriteError(w, r, httpx.Unavailable("sign-out failed", err))
		return
	}
	h.Svc.ClearSessionCookies(w)
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) me(w http.ResponseWriter, r *http.Request) {
	p := FromContext(r.Context())
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"principal": p.ID, "user_id": nilIfEmpty(p.UserID), "email": nilIfEmpty(p.Email), "role": p.Role, "via": p.Via,
	})
}

// deleteMe deletes the signed-in account (Phase 10.2). Session only: a leaked API key must
// never be able to delete its owner. Needs the password and the typed confirmation.
func (h *Handler) deleteMe(w http.ResponseWriter, r *http.Request) {
	p := FromContext(r.Context())
	if p.Via != "session" {
		httpx.WriteError(w, r, httpx.NewError(http.StatusForbidden, httpx.CodeForbidden,
			"accounts can only be deleted from a signed-in session"))
		return
	}
	var body struct {
		Password string `json:"password"`
		Confirm  string `json:"confirm"`
	}
	if err := readJSON(r, &body); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	d, err := h.Svc.DeleteAccount(r.Context(), p, body.Password, body.Confirm)
	switch {
	case errors.Is(err, ErrConfirmation):
		httpx.WriteError(w, r, httpx.InvalidBody(httpx.FieldError{Field: "confirm",
			Reason: "must be " + DeleteConfirmation}))
		return
	case errors.Is(err, ErrThrottled):
		w.Header().Set("Retry-After", "900")
		httpx.WriteError(w, r, httpx.NewError(http.StatusTooManyRequests, httpx.CodeRateLimited,
			"too many failed attempts; try again later"))
		return
	case errors.Is(err, ErrBusy):
		writeBusy(w, r)
		return
	case errors.Is(err, ErrInvalidCredentials):
		// 403, not 401: the session is still valid; a 401 would make clients sign out.
		httpx.WriteError(w, r, httpx.NewError(http.StatusForbidden, httpx.CodeForbidden, "wrong password"))
		return
	case errors.Is(err, ErrNotFound):
		httpx.WriteError(w, r, httpx.NotFound("account not found"))
		return
	case err != nil:
		httpx.WriteError(w, r, httpx.Unavailable("account deletion failed", err))
		return
	}
	h.Svc.ClearSessionCookies(w)
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "jobs_deleting": d.Jobs,
		"documents_deleted": d.Documents})
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

type keyView struct {
	KeyID      string     `json:"key_id"`
	Name       string     `json:"name"`
	Prefix     string     `json:"prefix"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
	RevokedAt  *time.Time `json:"revoked_at"`
}

func viewKey(k APIKey) keyView {
	return keyView{k.ID, k.Name, k.Prefix, k.CreatedAt, k.LastUsedAt, k.RevokedAt}
}

func (h *Handler) requireUser(w http.ResponseWriter, r *http.Request) *Principal {
	p := FromContext(r.Context())
	if !p.IsUser() {
		httpx.WriteError(w, r, httpx.NewError(http.StatusForbidden, httpx.CodeForbidden,
			"API keys belong to user accounts; service keys cannot manage them"))
		return nil
	}
	return p
}

func (h *Handler) listKeys(w http.ResponseWriter, r *http.Request) {
	p := h.requireUser(w, r)
	if p == nil {
		return
	}
	keys, err := h.Svc.Store.ListKeys(r.Context(), p.UserID)
	if err != nil {
		httpx.WriteError(w, r, httpx.Unavailable("keys are unavailable", err))
		return
	}
	out := make([]keyView, len(keys))
	for i, k := range keys {
		out[i] = viewKey(k)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": out})
}

func (h *Handler) createKey(w http.ResponseWriter, r *http.Request) {
	p := h.requireUser(w, r)
	if p == nil {
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	if err := readJSON(r, &body); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	k, token, err := h.Svc.NewKey(r.Context(), p.UserID, body.Name)
	if err != nil {
		if errors.Is(err, ErrBadKeyName) {
			httpx.WriteError(w, r, httpx.InvalidBody(httpx.FieldError{Field: "name", Reason: err.Error()}))
			return
		}
		httpx.WriteError(w, r, httpx.Unavailable("key creation failed", err))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"key": viewKey(*k), "token": token,
		"note": "store this token now; it cannot be shown again"})
}

func (h *Handler) revokeKey(w http.ResponseWriter, r *http.Request) {
	p := h.requireUser(w, r)
	if p == nil {
		return
	}
	if !httpx.ValidText(r.PathValue("key_id")) {
		httpx.WriteError(w, r, httpx.NotFound("API key not found"))
		return
	}
	ok, err := h.Svc.Store.RevokeKey(r.Context(), p.UserID, r.PathValue("key_id"), time.Now().UTC())
	if err != nil {
		httpx.WriteError(w, r, httpx.Unavailable("key revocation failed", err))
		return
	}
	if !ok {
		httpx.WriteError(w, r, httpx.NotFound("API key not found"))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
