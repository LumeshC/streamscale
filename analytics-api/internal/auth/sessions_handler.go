package auth

import (
	"bytes"
	"net/http"
	"time"

	"github.com/LumeshC/streamscale/analytics-api/internal/httpx"
)

// sessionView is one sign-in of the account (P1-3). It names no token, not even its hash.
type sessionView struct {
	Current   bool      `json:"current"`
	CreatedAt time.Time `json:"created_at"`
	// LastActiveAt is known to about a minute; nil near the end of the session, when its idle limit
	// no longer moves.
	LastActiveAt *time.Time `json:"last_active_at"`
	ExpiresAt    time.Time  `json:"expires_at"`
	UserAgent    string     `json:"user_agent"`
}

// ownSession returns the principal and the hash of the session of this request. Session only: a leaked API key
// must neither see where its owner is signed in nor sign them out.
func (h *Handler) ownSession(w http.ResponseWriter, r *http.Request) (*Principal, []byte) {
	p := FromContext(r.Context())
	c, err := r.Cookie(SessionCookie)
	if p.Via != "session" || err != nil {
		httpx.WriteError(w, r, httpx.NewError(http.StatusForbidden, httpx.CodeForbidden,
			"sign-ins can only be managed from a signed-in session"))
		return nil, nil
	}
	return p, hash(c.Value)
}

func (h *Handler) listSessions(w http.ResponseWriter, r *http.Request) {
	p, own := h.ownSession(w, r)
	if p == nil {
		return
	}
	list, err := h.Svc.Store.ListSessions(r.Context(), p.UserID, h.Svc.now())
	if err != nil {
		httpx.WriteError(w, r, httpx.Unavailable("sign-ins are unavailable", err))
		return
	}
	out := make([]sessionView, len(list))
	for i, s := range list {
		out[i] = sessionView{Current: bytes.Equal(s.TokenHash, own), CreatedAt: s.CreatedAt, ExpiresAt: s.ExpiresAt,
			UserAgent: s.UserAgent}
		if s.IdleExpiresAt.Before(s.ExpiresAt) {
			at := s.IdleExpiresAt.Add(-h.Svc.Settings.SessionIdle)
			out[i].LastActiveAt = &at
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": out})
}

// endOtherSessions signs the account out everywhere but here. API keys keep working.
func (h *Handler) endOtherSessions(w http.ResponseWriter, r *http.Request) {
	p, own := h.ownSession(w, r)
	if p == nil {
		return
	}
	n, err := h.Svc.Store.DeleteOtherSessions(r.Context(), p.UserID, own)
	if err != nil {
		httpx.WriteError(w, r, httpx.Unavailable("signing out elsewhere failed", err))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ended": n})
}
