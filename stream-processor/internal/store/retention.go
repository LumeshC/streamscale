package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// RetentionLockKey is the pg_advisory_lock key that lets one processor at a time delete
// expired events.
const RetentionLockKey int64 = 7_420_018

// RetentionSession is one cleanup run. It holds the retention lock on its own connection.
type RetentionSession struct {
	conn *pgxpool.Conn
}

// BeginRetention takes the retention lock. ok is false when another processor holds it.
func (p *Postgres) BeginRetention(ctx context.Context) (s *RetentionSession, ok bool, err error) {
	conn, err := p.pool.Acquire(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("acquire retention connection: %w", err)
	}
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, RetentionLockKey).Scan(&ok); err != nil {
		conn.Release()
		return nil, false, fmt.Errorf("retention lock: %w", err)
	}
	if !ok {
		conn.Release()
		return nil, false, nil
	}
	return &RetentionSession{conn: conn}, true, nil
}

// Close releases the lock and the connection.
func (s *RetentionSession) Close() {
	// A fresh context: the run's may be canceled, and the lock must not stay on a pooled
	// connection. If unlocking fails, close the connection, which ends the lock with it.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := s.conn.Exec(ctx, `SELECT pg_advisory_unlock($1)`, RetentionLockKey); err != nil {
		_ = s.conn.Conn().Close(ctx)
	}
	s.conn.Release()
}

// DeleteEvents deletes up to limit events ingested before the cutoff, oldest first.
func (s *RetentionSession) DeleteEvents(ctx context.Context, before time.Time, limit int) (int64, error) {
	tag, err := s.conn.Exec(ctx, `DELETE FROM events WHERE ctid = ANY (ARRAY(
			SELECT ctid FROM events WHERE ingested_at < $1 ORDER BY ingested_at LIMIT $2))`, before, limit)
	if err != nil {
		return 0, fmt.Errorf("delete expired events: %w", err)
	}
	return tag.RowsAffected(), nil
}

// DeleteStatuses deletes up to limit processing records updated before the cutoff, oldest
// first. Failed events (status dlq) are kept: they are few and document what was lost.
func (s *RetentionSession) DeleteStatuses(ctx context.Context, before time.Time, limit int) (int64, error) {
	tag, err := s.conn.Exec(ctx, `DELETE FROM processing_status WHERE ctid = ANY (ARRAY(
			SELECT ctid FROM processing_status WHERE updated_at < $1 AND status <> 'dlq'
			 ORDER BY updated_at LIMIT $2))`, before, limit)
	if err != nil {
		return 0, fmt.Errorf("delete expired processing records: %w", err)
	}
	return tag.RowsAffected(), nil
}
