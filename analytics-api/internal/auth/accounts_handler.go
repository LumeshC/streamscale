package auth

// P0-1: HTTP side of the account lifecycle. Answers never say whether an address has an account.

import (
	"errors"
	"net/http"

	"github.com/LumeshC/streamscale/analytics-api/internal/httpx"
)

// options tells the sign-in page what it may offer.
func (h *Handler) options(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"signup": h.Svc.SignupOpen(), "password_reset": h.Svc.MailReady()})
}

func emailField(email string) []httpx.FieldError {
	if NormalizeEmail(email) == "" {
		return []httpx.FieldError{{Field: "email", Reason: "must be an email address"}}
	}
	return nil
}

func passwordField(field, password string) []httpx.FieldError {
	if _, err := passwordOK(password); err != nil {
		return []httpx.FieldError{{Field: field, Reason: err.Error()}}
	}
	return nil
}

// lifecycleError writes the answer for the errors every lifecycle call shares; false if err is another.
func lifecycleError(w http.ResponseWriter, r *http.Request, err error) bool {
	switch {
	case errors.Is(err, ErrMailDisabled):
		httpx.WriteError(w, r, httpx.NewError(http.StatusServiceUnavailable, httpx.CodeUnavailable,
			"email is not set up on this server, so accounts can't be created or recovered here; ask an administrator"))
	case errors.Is(err, ErrSignupClosed):
		w.Header().Set("Retry-After", "3600")
		httpx.WriteError(w, r, httpx.NewError(http.StatusServiceUnavailable, httpx.CodeSignupClosed,
			"sign-up is not available right now; try again later"))
	case errors.Is(err, ErrBadToken):
		httpx.WriteError(w, r, httpx.NewError(http.StatusBadRequest, httpx.CodeInvalidToken,
			"this link is invalid, already used or expired; ask for a new one"))
	case errors.Is(err, ErrWeakPassword):
		httpx.WriteError(w, r, httpx.InvalidBody(httpx.FieldError{Field: "password", Reason: err.Error()}))
	case errors.Is(err, ErrBusy):
		writeBusy(w, r)
	default:
		return false
	}
	return true
}

// accepted is the one answer to requests that may send an email.
func accepted(w http.ResponseWriter, message string) {
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusAccepted, map[string]any{"message": message})
}

func (h *Handler) signup(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := readJSON(r, &body); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if errs := append(emailField(body.Email), passwordField("password", body.Password)...); len(errs) > 0 {
		httpx.WriteError(w, r, httpx.InvalidBody(errs...))
		return
	}
	err := h.Svc.Signup(r.Context(), body.Email, body.Password)
	if lifecycleError(w, r, err) {
		return
	}
	if err != nil {
		httpx.WriteError(w, r, httpx.Unavailable("sign-up failed", err))
		return
	}
	accepted(w, "check your email: we sent a link that confirms your address")
}

func (h *Handler) resend(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email string `json:"email"`
	}
	if err := readJSON(r, &body); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if errs := emailField(body.Email); len(errs) > 0 {
		httpx.WriteError(w, r, httpx.InvalidBody(errs...))
		return
	}
	err := h.Svc.ResendVerification(r.Context(), body.Email)
	if lifecycleError(w, r, err) {
		return
	}
	if err != nil {
		httpx.WriteError(w, r, httpx.Unavailable("sending failed", err))
		return
	}
	accepted(w, "if this address has an unconfirmed account, a new link is on its way")
}

func (h *Handler) verify(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Token string `json:"token"`
	}
	if err := readJSON(r, &body); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	u, err := h.Svc.VerifyEmail(r.Context(), body.Token)
	if lifecycleError(w, r, err) {
		return
	}
	if err != nil {
		httpx.WriteError(w, r, httpx.Unavailable("confirmation failed", err))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"verified": true, "email": u.Email})
}

func (h *Handler) forgot(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email string `json:"email"`
	}
	if err := readJSON(r, &body); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if errs := emailField(body.Email); len(errs) > 0 {
		httpx.WriteError(w, r, httpx.InvalidBody(errs...))
		return
	}
	err := h.Svc.ForgotPassword(r.Context(), body.Email)
	if lifecycleError(w, r, err) {
		return
	}
	if err != nil {
		httpx.WriteError(w, r, httpx.Unavailable("sending failed", err))
		return
	}
	accepted(w, "if this address has an account, a link to reset the password is on its way")
}

func (h *Handler) reset(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Token    string `json:"token"`
		Password string `json:"password"`
	}
	if err := readJSON(r, &body); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if errs := passwordField("password", body.Password); len(errs) > 0 {
		httpx.WriteError(w, r, httpx.InvalidBody(errs...))
		return
	}
	_, err := h.Svc.ResetPassword(r.Context(), body.Token, body.Password)
	if lifecycleError(w, r, err) {
		return
	}
	if err != nil {
		httpx.WriteError(w, r, httpx.Unavailable("password reset failed", err))
		return
	}
	// Every session ended, this browser's too.
	h.Svc.ClearSessionCookies(w)
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"reset": true})
}

// changePassword: session only, like account deletion; a leaked API key must not take the account.
func (h *Handler) changePassword(w http.ResponseWriter, r *http.Request) {
	p := FromContext(r.Context())
	if p.Via != "session" {
		httpx.WriteError(w, r, httpx.NewError(http.StatusForbidden, httpx.CodeForbidden,
			"passwords can only be changed from a signed-in session"))
		return
	}
	var body struct {
		Current string `json:"current_password"`
		New     string `json:"new_password"`
	}
	if err := readJSON(r, &body); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var errs []httpx.FieldError
	if body.Current == "" {
		errs = append(errs, httpx.FieldError{Field: "current_password", Reason: "is required"})
	}
	errs = append(errs, passwordField("new_password", body.New)...)
	if len(errs) > 0 {
		httpx.WriteError(w, r, httpx.InvalidBody(errs...))
		return
	}
	var keep []byte
	if c, err := r.Cookie(SessionCookie); err == nil {
		keep = hash(c.Value)
	}
	err := h.Svc.ChangePassword(r.Context(), p, body.Current, body.New, keep)
	switch {
	case errors.Is(err, ErrSamePassword):
		httpx.WriteError(w, r, httpx.InvalidBody(httpx.FieldError{Field: "new_password", Reason: err.Error()}))
		return
	case errors.Is(err, ErrThrottled):
		w.Header().Set("Retry-After", "900")
		httpx.WriteError(w, r, httpx.NewError(http.StatusTooManyRequests, httpx.CodeRateLimited,
			"too many failed attempts; try again later"))
		return
	case errors.Is(err, ErrInvalidCredentials):
		// 403, not 401: the session is still valid.
		httpx.WriteError(w, r, httpx.NewError(http.StatusForbidden, httpx.CodeForbidden, "wrong current password"))
		return
	case lifecycleError(w, r, err):
		return
	case err != nil:
		httpx.WriteError(w, r, httpx.Unavailable("password change failed", err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
