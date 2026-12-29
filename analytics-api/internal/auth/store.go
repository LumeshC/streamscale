package auth

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrNotFound means no such user/session/key.
var ErrNotFound = errors.New("not found")

// ErrConflict means a unique constraint (e.g. email) was violated.
var ErrConflict = errors.New("already exists")

type User struct {
	ID           string
	Email        string
	PasswordHash string
	Role         string
	Disabled     bool
	CreatedAt    time.Time
	LastLoginAt  *time.Time
	// EmailVerifiedAt is nil until the person opened the link sent at sign-up (P0-1).
	EmailVerifiedAt *time.Time
}

type Session struct {
	TokenHash     []byte
	UserID        string
	CSRFHash      []byte
	CreatedAt     time.Time
	ExpiresAt     time.Time
	IdleExpiresAt time.Time
	UserAgent     string
}

type APIKey struct {
	ID         string
	UserID     string
	Name       string
	Hash       []byte
	Prefix     string
	CreatedAt  time.Time
	LastUsedAt *time.Time
	RevokedAt  *time.Time
}

// Store is the persistence boundary (fakes in unit tests).
type Store interface {
	CreateUser(ctx context.Context, u User) error
	UserByEmail(ctx context.Context, email string) (*User, error)
	ListUsers(ctx context.Context) ([]User, error)
	SetUserDisabled(ctx context.Context, email string, disabled bool) error
	TouchLogin(ctx context.Context, userID string, at time.Time) error

	CreateSession(ctx context.Context, s Session) error
	SessionByHash(ctx context.Context, hash []byte) (*Session, *User, error)
	ExtendSession(ctx context.Context, hash []byte, idleUntil time.Time) error
	DeleteSession(ctx context.Context, hash []byte) error
	DeleteUserSessions(ctx context.Context, userID string) error
	// ListSessions returns the live sessions of a user, newest first; DeleteOtherSessions ends all but keep (P1-3).
	ListSessions(ctx context.Context, userID string, now time.Time) ([]Session, error)
	DeleteOtherSessions(ctx context.Context, userID string, keep []byte) (int64, error)
	DeleteExpiredSessions(ctx context.Context, now time.Time) (int64, error)

	CreateKey(ctx context.Context, k APIKey) error
	ListKeys(ctx context.Context, userID string) ([]APIKey, error)
	RevokeKey(ctx context.Context, userID, keyID string, at time.Time) (bool, error)
	KeyByHash(ctx context.Context, hash []byte) (*APIKey, *User, error)
	TouchKey(ctx context.Context, keyID string, at time.Time) error

	// DeleteUser removes the account and everything it owns (Phase 10.2).
	DeleteUser(ctx context.Context, userID, reason string) (*DeletedUser, error)
}

// DeletedUser is what a user deletion removed or scheduled for removal.
type DeletedUser struct {
	UserID    string `json:"user_id"`
	Email     string `json:"email"`
	Jobs      int64  `json:"jobs_deleting"`
	Documents int64  `json:"documents_deleted"`
}

// Postgres implements Store on the read-write pool (auth tables only).
type Postgres struct{ pool *pgxpool.Pool }

func NewPostgres(pool *pgxpool.Pool) *Postgres { return &Postgres{pool: pool} }

const userCols = `u.user_id::text, u.email, u.password_hash, u.role, u.disabled, u.created_at, u.last_login_at,
	u.email_verified_at`

func scanUser(row pgx.Row, extra ...any) (*User, error) {
	var u User
	dest := append([]any{&u.ID, &u.Email, &u.PasswordHash, &u.Role, &u.Disabled, &u.CreatedAt, &u.LastLoginAt,
		&u.EmailVerifiedAt}, extra...)
	if err := row.Scan(dest...); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &u, nil
}

func (p *Postgres) CreateUser(ctx context.Context, u User) error {
	_, err := p.pool.Exec(ctx, `INSERT INTO users (user_id, email, password_hash, role, created_at, email_verified_at)
		VALUES ($1, $2, $3, $4, $5, $6)`, u.ID, u.Email, u.PasswordHash, u.Role, u.CreatedAt, u.EmailVerifiedAt)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return ErrConflict
	}
	return err
}

func (p *Postgres) UserByEmail(ctx context.Context, email string) (*User, error) {
	return scanUser(p.pool.QueryRow(ctx, `SELECT `+userCols+` FROM users u WHERE u.email = $1`, email))
}

func (p *Postgres) ListUsers(ctx context.Context) ([]User, error) {
	rows, err := p.pool.Query(ctx, `SELECT `+userCols+` FROM users u ORDER BY u.created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *u)
	}
	return out, rows.Err()
}

func (p *Postgres) SetUserDisabled(ctx context.Context, email string, disabled bool) error {
	tag, err := p.pool.Exec(ctx, `UPDATE users SET disabled = $2 WHERE email = $1`, email, disabled)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

func (p *Postgres) TouchLogin(ctx context.Context, userID string, at time.Time) error {
	_, err := p.pool.Exec(ctx, `UPDATE users SET last_login_at = $2 WHERE user_id = $1`, userID, at)
	return err
}

func (p *Postgres) CreateSession(ctx context.Context, s Session) error {
	_, err := p.pool.Exec(ctx, `INSERT INTO sessions (token_hash, user_id, csrf_hash, created_at, expires_at,
		idle_expires_at, user_agent) VALUES ($1, $2, $3, $4, $5, $6, NULLIF($7, ''))`,
		s.TokenHash, s.UserID, s.CSRFHash, s.CreatedAt, s.ExpiresAt, s.IdleExpiresAt, s.UserAgent)
	return err
}

func (p *Postgres) SessionByHash(ctx context.Context, hash []byte) (*Session, *User, error) {
	var s Session
	var ua *string
	u, err := scanUser(p.pool.QueryRow(ctx, `SELECT `+userCols+`, s.token_hash, s.csrf_hash, s.created_at,
		s.expires_at, s.idle_expires_at, s.user_agent
		FROM sessions s JOIN users u ON u.user_id = s.user_id WHERE s.token_hash = $1`, hash),
		&s.TokenHash, &s.CSRFHash, &s.CreatedAt, &s.ExpiresAt, &s.IdleExpiresAt, &ua)
	if err != nil {
		return nil, nil, err
	}
	s.UserID = u.ID
	if ua != nil {
		s.UserAgent = *ua
	}
	return &s, u, nil
}

func (p *Postgres) ExtendSession(ctx context.Context, hash []byte, idleUntil time.Time) error {
	_, err := p.pool.Exec(ctx, `UPDATE sessions SET idle_expires_at = LEAST($2, expires_at) WHERE token_hash = $1`,
		hash, idleUntil)
	return err
}

func (p *Postgres) DeleteSession(ctx context.Context, hash []byte) error {
	_, err := p.pool.Exec(ctx, `DELETE FROM sessions WHERE token_hash = $1`, hash)
	return err
}

func (p *Postgres) DeleteUserSessions(ctx context.Context, userID string) error {
	_, err := p.pool.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1`, userID)
	return err
}

func (p *Postgres) ListSessions(ctx context.Context, userID string, now time.Time) ([]Session, error) {
	rows, err := p.pool.Query(ctx, `SELECT token_hash, created_at, expires_at, idle_expires_at, coalesce(user_agent, '')
		FROM sessions WHERE user_id = $1 AND expires_at > $2 AND idle_expires_at > $2
		ORDER BY created_at DESC LIMIT 100`, userID, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Session
	for rows.Next() {
		s := Session{UserID: userID}
		if err := rows.Scan(&s.TokenHash, &s.CreatedAt, &s.ExpiresAt, &s.IdleExpiresAt, &s.UserAgent); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (p *Postgres) DeleteOtherSessions(ctx context.Context, userID string, keep []byte) (int64, error) {
	tag, err := p.pool.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1 AND token_hash <> $2`, userID, keep)
	return tag.RowsAffected(), err
}

func (p *Postgres) DeleteExpiredSessions(ctx context.Context, now time.Time) (int64, error) {
	tag, err := p.pool.Exec(ctx, `DELETE FROM sessions WHERE expires_at < $1 OR idle_expires_at < $1`, now)
	return tag.RowsAffected(), err
}

func (p *Postgres) CreateKey(ctx context.Context, k APIKey) error {
	_, err := p.pool.Exec(ctx, `INSERT INTO api_keys (key_id, user_id, name, key_hash, prefix, created_at)
		VALUES ($1, $2, $3, $4, $5, $6)`, k.ID, k.UserID, k.Name, k.Hash, k.Prefix, k.CreatedAt)
	return err
}

func (p *Postgres) ListKeys(ctx context.Context, userID string) ([]APIKey, error) {
	rows, err := p.pool.Query(ctx, `SELECT key_id, user_id::text, name, prefix, created_at, last_used_at, revoked_at
		FROM api_keys WHERE user_id = $1 ORDER BY created_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []APIKey
	for rows.Next() {
		var k APIKey
		if err := rows.Scan(&k.ID, &k.UserID, &k.Name, &k.Prefix, &k.CreatedAt, &k.LastUsedAt, &k.RevokedAt); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

func (p *Postgres) RevokeKey(ctx context.Context, userID, keyID string, at time.Time) (bool, error) {
	tag, err := p.pool.Exec(ctx, `UPDATE api_keys SET revoked_at = COALESCE(revoked_at, $3)
		WHERE key_id = $1 AND user_id = $2`, keyID, userID, at)
	return tag.RowsAffected() > 0, err
}

func (p *Postgres) KeyByHash(ctx context.Context, hash []byte) (*APIKey, *User, error) {
	var k APIKey
	u, err := scanUser(p.pool.QueryRow(ctx, `SELECT `+userCols+`, k.key_id, k.name, k.prefix, k.created_at,
		k.last_used_at, k.revoked_at FROM api_keys k JOIN users u ON u.user_id = k.user_id WHERE k.key_hash = $1`, hash),
		&k.ID, &k.Name, &k.Prefix, &k.CreatedAt, &k.LastUsedAt, &k.RevokedAt)
	if err != nil {
		return nil, nil, err
	}
	k.UserID = u.ID
	return &k, u, nil
}

func (p *Postgres) TouchKey(ctx context.Context, keyID string, at time.Time) error {
	_, err := p.pool.Exec(ctx, `UPDATE api_keys SET last_used_at = $2 WHERE key_id = $1`, keyID, at)
	return err
}

// DeleteUser removes an account and everything it owns (decision D3) in one transaction:
//   - its extraction jobs are marked deleting and their sources cancelled; the Phase 8 purge
//     then removes their rows (results, links, AI outputs) and per-job files;
//   - its websites, their reports and visit statistics are deleted;
//   - its document history (documents and versions) is deleted;
//   - the user row is deleted; sessions and API keys cascade.
//
// Content-addressed files are removed by the cleanup once no result references them (at
// most CLEANUP_GRACE_S plus one cleanup interval later). The user row is locked first, so a
// submission running concurrently either commits before (and is deleted here) or fails.
func (p *Postgres) DeleteUser(ctx context.Context, userID, reason string) (*DeletedUser, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	d := DeletedUser{UserID: userID}
	err = tx.QueryRow(ctx, `SELECT email FROM users WHERE user_id = $1 FOR UPDATE`, userID).Scan(&d.Email)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	owner := "user:" + userID
	if _, err := tx.Exec(ctx, `UPDATE extraction_sources s SET status = 'cancelled', updated_at = now()
		FROM extraction_jobs j WHERE s.job_id = j.job_id AND j.owner = $1
		  AND s.status NOT IN ('succeeded', 'failed', 'cancelled')`, owner); err != nil {
		return nil, err
	}
	tag, err := tx.Exec(ctx, `UPDATE extraction_jobs SET status = 'deleting',
			delete_requested_at = coalesce(delete_requested_at, now()), delete_reason = $2, updated_at = now()
		WHERE owner = $1`, owner, reason)
	if err != nil {
		return nil, err
	}
	d.Jobs = tag.RowsAffected()
	// Websites with their reports, page lists (Phase 13) and visits (Phase 14); their jobs were marked above.
	// Locked in the order in which the stream processor locks them when it stores visits.
	if _, err := tx.Exec(ctx, `SELECT 1 FROM sites WHERE owner = $1 ORDER BY site_id FOR UPDATE`, owner); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM sites WHERE owner = $1`, owner); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM site_verifications WHERE owner = $1`, owner); err != nil { // P0-2
		return nil, err
	}
	tag, err = tx.Exec(ctx, `DELETE FROM extraction_documents WHERE owner = $1`, owner)
	if err != nil {
		return nil, err
	}
	d.Documents = tag.RowsAffected()
	if _, err := tx.Exec(ctx, `DELETE FROM users WHERE user_id = $1`, userID); err != nil {
		return nil, err
	}
	return &d, tx.Commit(ctx)
}
