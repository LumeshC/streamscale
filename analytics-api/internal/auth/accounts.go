package auth

// P0-1: the account lifecycle. People sign up and verify their address with an emailed link;
// everyone can change their password and reset a forgotten one by email.

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/LumeshC/streamscale/analytics-api/internal/mail"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Purposes of emailed links.
const (
	PurposeVerify = "verify"
	PurposeReset  = "reset"
)

// How long links work, and how long an account may stay unverified.
const (
	VerifyTTL      = 24 * time.Hour
	ResetTTL       = 30 * time.Minute
	UnverifiedKept = 7 * 24 * time.Hour
)

var (
	// ErrNotVerified: the password was right, but the address was never verified.
	ErrNotVerified = errors.New("email address not verified")
	// ErrBadToken: the link is unknown, used or expired.
	ErrBadToken = errors.New("link is invalid or expired")
	// ErrMailDisabled: no mail server is configured, so nothing can be sent.
	ErrMailDisabled = errors.New("email is not configured")
	// ErrSignupClosed: sign-up is turned off, or too many accounts were made recently.
	ErrSignupClosed = errors.New("sign-up is not available")
)

// Token is an emailed link's stored half: the SHA-256 of the secret.
type Token struct {
	Hash      []byte
	UserID    string
	Purpose   string
	CreatedAt time.Time
	ExpiresAt time.Time
}

// Accounts persists the lifecycle (Postgres; fakes in unit tests).
type Accounts interface {
	// SaveToken stores t and removes the user's other links of the same purpose.
	SaveToken(ctx context.Context, t Token) error
	// VerifyEmail uses a verify link: the address counts as verified from now.
	VerifyEmail(ctx context.Context, hash []byte, now time.Time) (*User, error)
	// ResetPassword uses a reset link: new password, every session ended, the address verified.
	ResetPassword(ctx context.Context, hash []byte, passwordHash string, now time.Time) (*User, error)
	// ChangePassword sets a new password and ends every session except keep.
	ChangePassword(ctx context.Context, userID, passwordHash string, keep []byte, now time.Time) error
	// CleanUp removes expired links and unverified accounts created before unverifiedBefore.
	CleanUp(ctx context.Context, now, unverifiedBefore time.Time) (tokens, users int64, err error)
}

// Lifecycle configures sign-up and emails.
type Lifecycle struct {
	Accounts      Accounts
	Mail          *mail.Queue // nil: no mail server, so no sign-up or reset
	PublicURL     string      // the dashboard's address, for links (e.g. https://app.example.com)
	SignupEnabled bool
	Signups       Throttle // all sign-ups together, per window (nil: no limit)
	Emails        Throttle // emails per address, per window (nil: no limit)
}

func (s *Service) lifecycle() (*Lifecycle, error) {
	if s.Store == nil || s.Life == nil || s.Life.Accounts == nil {
		return nil, ErrMailDisabled
	}
	return s.Life, nil
}

// MailReady reports whether emails can be sent (sign-up and reset need it).
func (s *Service) MailReady() bool {
	return s.Life != nil && s.Life.Mail != nil && s.Life.Accounts != nil
}

// SignupOpen reports whether people may sign up.
func (s *Service) SignupOpen() bool { return s.MailReady() && s.Life.SignupEnabled }

func (s *Service) link(path, token string) string {
	return strings.TrimRight(s.Life.PublicURL, "/") + path + "?token=" + url.QueryEscape(token)
}

// mailKey limits emails per address: a form can't be used to flood someone's inbox.
func mailKey(email string) string { return hex.EncodeToString(hash("mail:" + email))[:32] }

// send queues m unless the address already had its share of emails. Notices of a changed password
// are never held back: only a signed-in owner or a valid reset link causes them, so they can't flood
// an inbox, and a change the owner didn't make must not go unnoticed.
func (s *Service) send(ctx context.Context, email string, m mail.Message) {
	s.sendMail(ctx, email, m, true)
}

func (s *Service) sendMail(ctx context.Context, email string, m mail.Message, limited bool) {
	l := s.Life
	if limited && l.Emails != nil {
		if blocked, _ := l.Emails.Blocked(ctx, mailKey(email)); blocked {
			if s.Log != nil {
				s.Log.Warn("email not sent: too many for this address", "ref", m.Ref)
			}
			return
		}
		l.Emails.Fail(ctx, mailKey(email))
	}
	m.To = email
	l.Mail.Enqueue(m)
}

func (s *Service) newToken(ctx context.Context, userID, purpose string, ttl time.Duration) (string, error) {
	secret, err := randomToken(32)
	if err != nil {
		return "", err
	}
	now := s.now()
	return secret, s.Life.Accounts.SaveToken(ctx, Token{Hash: hash(secret), UserID: userID, Purpose: purpose,
		CreatedAt: now, ExpiresAt: now.Add(ttl)})
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// Signup creates an unverified account and emails the link that verifies it. The answer is the
// same whether or not the address already has an account: an existing owner gets an email that
// says so instead, so nobody can find out which addresses have accounts.
func (s *Service) Signup(ctx context.Context, email, password string) error {
	l, err := s.lifecycle()
	if err != nil || l.Mail == nil {
		return ErrMailDisabled
	}
	if !l.SignupEnabled {
		return ErrSignupClosed
	}
	email = NormalizeEmail(email)
	if email == "" {
		return errors.New("invalid email address")
	}
	h, err := HashPassword(password)
	if err != nil {
		return err
	}
	if l.Signups != nil {
		if blocked, _ := l.Signups.Blocked(ctx, "signup"); blocked {
			return ErrSignupClosed
		}
		l.Signups.Fail(ctx, "signup")
	}
	u := User{ID: uuid.NewString(), Email: email, PasswordHash: h, Role: "user", CreatedAt: s.now()}
	err = s.Store.CreateUser(ctx, u)
	if errors.Is(err, ErrConflict) {
		existing, gerr := s.Store.UserByEmail(ctx, email)
		if gerr != nil {
			return gerr
		}
		if existing.EmailVerifiedAt == nil { // signed up before and lost the email: send a new link
			return s.sendVerify(ctx, existing)
		}
		s.send(ctx, email, mail.Message{Ref: "signup-existing user " + shortID(existing.ID),
			Subject: "You already have a StreamScale account",
			Text: "Someone, probably you, tried to create a StreamScale account with this address.\n\n" +
				"You already have one. Sign in at " + strings.TrimRight(l.PublicURL, "/") + "/\n" +
				"Forgot your password? Reset it at " + strings.TrimRight(l.PublicURL, "/") + "/forgot\n\n" +
				"If it wasn't you, you can ignore this email."})
		return nil
	}
	if err != nil {
		return err
	}
	return s.sendVerify(ctx, &u)
}

func (s *Service) sendVerify(ctx context.Context, u *User) error {
	tok, err := s.newToken(ctx, u.ID, PurposeVerify, VerifyTTL)
	if err != nil {
		return err
	}
	s.send(ctx, u.Email, mail.Message{Ref: "verify user " + shortID(u.ID),
		Subject: "Confirm your StreamScale account",
		Text: "Welcome to StreamScale.\n\nOpen this link to confirm your email address. It works once, for 24 hours:\n\n" +
			s.link("/verify", tok) + "\n\nIf you didn't sign up, ignore this email; the account is removed after 7 days."})
	return nil
}

// ResendVerification emails a new link to an unverified account. Same answer for every address.
func (s *Service) ResendVerification(ctx context.Context, email string) error {
	l, err := s.lifecycle()
	if err != nil || l.Mail == nil {
		return ErrMailDisabled
	}
	u, err := s.Store.UserByEmail(ctx, NormalizeEmail(email))
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if u.EmailVerifiedAt != nil || u.Disabled {
		return nil
	}
	return s.sendVerify(ctx, u)
}

// VerifyEmail uses the link from the sign-up email.
func (s *Service) VerifyEmail(ctx context.Context, token string) (*User, error) {
	l, err := s.lifecycle()
	if err != nil {
		return nil, err
	}
	if token == "" || len(token) > 128 {
		return nil, ErrBadToken
	}
	u, err := l.Accounts.VerifyEmail(ctx, hash(token), s.now())
	if errors.Is(err, ErrNotFound) {
		return nil, ErrBadToken
	}
	return u, err
}

// ForgotPassword emails a reset link if the address has an active account. Same answer for every address.
func (s *Service) ForgotPassword(ctx context.Context, email string) error {
	l, err := s.lifecycle()
	if err != nil || l.Mail == nil {
		return ErrMailDisabled
	}
	u, err := s.Store.UserByEmail(ctx, NormalizeEmail(email))
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if u.Disabled {
		return nil
	}
	tok, err := s.newToken(ctx, u.ID, PurposeReset, ResetTTL)
	if err != nil {
		return err
	}
	s.send(ctx, u.Email, mail.Message{Ref: "reset user " + shortID(u.ID),
		Subject: "Reset your StreamScale password",
		Text: "Someone asked to reset the password of your StreamScale account.\n\n" +
			"Open this link to choose a new password. It works once, for 30 minutes:\n\n" + s.link("/reset", tok) +
			"\n\nIf it wasn't you, ignore this email: your password stays as it is."})
	return nil
}

// ResetPassword uses a reset link. Every session of the account ends.
func (s *Service) ResetPassword(ctx context.Context, token, password string) (*User, error) {
	l, err := s.lifecycle()
	if err != nil {
		return nil, err
	}
	if token == "" || len(token) > 128 {
		return nil, ErrBadToken
	}
	h, err := HashPassword(password)
	if err != nil {
		return nil, err
	}
	u, err := l.Accounts.ResetPassword(ctx, hash(token), h, s.now())
	if errors.Is(err, ErrNotFound) {
		return nil, ErrBadToken
	}
	if err != nil {
		return nil, err
	}
	s.changed(ctx, u)
	return u, nil
}

// ChangePassword checks the current password (failures count towards the sign-in limit), sets the
// new one and ends every other session of the account. API keys keep working: revoke them separately.
func (s *Service) ChangePassword(ctx context.Context, p *Principal, current, next string, keep []byte) error {
	l, err := s.lifecycle()
	if err != nil {
		return err
	}
	if p == nil || !p.IsUser() {
		return ErrUnauthenticated
	}
	throttleKey := hex.EncodeToString(hash("login:" + NormalizeEmail(p.Email)))[:32]
	if s.Throttle != nil {
		if blocked, _ := s.Throttle.Blocked(ctx, throttleKey); blocked {
			return ErrThrottled
		}
	}
	u, err := s.Store.UserByEmail(ctx, NormalizeEmail(p.Email))
	if err != nil {
		return err
	}
	ok, verr := verifyLimited(ctx, current, u.PasswordHash)
	if errors.Is(verr, ErrBusy) {
		return ErrBusy
	}
	if u.ID != p.UserID || !ok || verr != nil {
		if s.Throttle != nil {
			s.Throttle.Fail(ctx, throttleKey)
		}
		return ErrInvalidCredentials
	}
	if current == next {
		return ErrSamePassword
	}
	h, err := HashPassword(next)
	if err != nil {
		return err
	}
	if err := l.Accounts.ChangePassword(ctx, u.ID, h, keep, s.now()); err != nil {
		return err
	}
	s.changed(ctx, u)
	return nil
}

// ErrSamePassword: the new password is the current one.
var ErrSamePassword = errors.New("the new password must differ from the current one")

// changed tells the owner, so a change they didn't make doesn't go unnoticed.
func (s *Service) changed(ctx context.Context, u *User) {
	if s.Log != nil {
		s.Log.Info("password changed", "user_id", u.ID)
	}
	if s.Life == nil || s.Life.Mail == nil {
		return
	}
	s.sendMail(ctx, u.Email, mail.Message{Ref: "password-changed user " + shortID(u.ID),
		Subject: "Your StreamScale password was changed",
		Text: "The password of your StreamScale account was just changed, and every other sign-in was ended.\n\n" +
			"If you didn't do this, reset your password now at " + strings.TrimRight(s.Life.PublicURL, "/") + "/forgot"},
		false)
}

// CleanUp removes expired links and accounts that were never verified.
func (s *Service) CleanUp(ctx context.Context) (int64, int64, error) {
	if s.Life == nil || s.Life.Accounts == nil {
		return 0, 0, nil
	}
	now := s.now()
	return s.Life.Accounts.CleanUp(ctx, now, now.Add(-UnverifiedKept))
}

// ---------------- PostgreSQL ----------------

func (p *Postgres) SaveToken(ctx context.Context, t Token) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `DELETE FROM account_tokens WHERE user_id = $1 AND purpose = $2`, t.UserID, t.Purpose); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO account_tokens (token_hash, user_id, purpose, created_at, expires_at)
		VALUES ($1, $2, $3, $4, $5)`, t.Hash, t.UserID, t.Purpose, t.CreatedAt, t.ExpiresAt); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// useToken deletes a live token of the purpose and returns its user (locked), inside tx.
func useToken(ctx context.Context, tx pgx.Tx, hash []byte, purpose string, now time.Time) (*User, error) {
	var userID string
	err := tx.QueryRow(ctx, `DELETE FROM account_tokens WHERE token_hash = $1 AND purpose = $2 AND expires_at > $3
		RETURNING user_id::text`, hash, purpose, now).Scan(&userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return scanUser(tx.QueryRow(ctx, `SELECT `+userCols+` FROM users u WHERE u.user_id = $1 FOR UPDATE`, userID))
}

func (p *Postgres) VerifyEmail(ctx context.Context, hash []byte, now time.Time) (*User, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	u, err := useToken(ctx, tx, hash, PurposeVerify, now)
	if err != nil {
		return nil, err
	}
	if u.Disabled {
		return nil, ErrNotFound
	}
	if u.EmailVerifiedAt == nil {
		if _, err := tx.Exec(ctx, `UPDATE users SET email_verified_at = $2 WHERE user_id = $1`, u.ID, now); err != nil {
			return nil, err
		}
		u.EmailVerifiedAt = &now
	}
	return u, tx.Commit(ctx)
}

func (p *Postgres) ResetPassword(ctx context.Context, hash []byte, passwordHash string, now time.Time) (*User, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	u, err := useToken(ctx, tx, hash, PurposeReset, now)
	if err != nil {
		return nil, err
	}
	if u.Disabled {
		return nil, ErrNotFound
	}
	// The link reached the mailbox, so the address is verified too.
	if _, err := tx.Exec(ctx, `UPDATE users SET password_hash = $2, password_changed_at = $3,
			email_verified_at = coalesce(email_verified_at, $3) WHERE user_id = $1`, u.ID, passwordHash, now); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1`, u.ID); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM account_tokens WHERE user_id = $1 AND purpose = $2`, u.ID, PurposeReset); err != nil {
		return nil, err
	}
	return u, tx.Commit(ctx)
}

func (p *Postgres) ChangePassword(ctx context.Context, userID, passwordHash string, keep []byte, now time.Time) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `UPDATE users SET password_hash = $2, password_changed_at = $3 WHERE user_id = $1`,
		userID, passwordHash, now)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1 AND token_hash IS DISTINCT FROM $2`, userID, keep); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM account_tokens WHERE user_id = $1 AND purpose = $2`, userID, PurposeReset); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (p *Postgres) CleanUp(ctx context.Context, now, unverifiedBefore time.Time) (int64, int64, error) {
	t, err := p.pool.Exec(ctx, `DELETE FROM account_tokens WHERE expires_at <= $1`, now)
	if err != nil {
		return 0, 0, fmt.Errorf("expired links: %w", err)
	}
	// An unverified account never signed in, so it owns nothing.
	u, err := p.pool.Exec(ctx, `DELETE FROM users WHERE email_verified_at IS NULL AND created_at < $1`, unverifiedBefore)
	if err != nil {
		return t.RowsAffected(), 0, fmt.Errorf("unverified accounts: %w", err)
	}
	return t.RowsAffected(), u.RowsAffected(), nil
}
