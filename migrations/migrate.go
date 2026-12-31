// Package migrations is the database schema of StreamScale: numbered SQL files and the code that applies them (P2-2).
// The setup step runs Migrate as the schema owner, today with the stream processor's image (MIGRATE_ONLY); services
// that may not change the schema use WaitForSchema.
package migrations

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/LumeshC/streamscale/pkg/dbroles"
)

//go:embed *.sql
var files embed.FS

// LockKey is the pg_advisory_lock key that serializes Migrate across
// processes. Several services may start at once (scaled processors, tests);
// without the lock two of them could apply the same migration concurrently.
const LockKey int64 = dbroles.LockKey // the role setup (P0-3) takes the same lock

// Migrate applies embedded migrations in version order. It holds a
// session-level advisory lock on one dedicated connection for the whole run,
// so concurrent callers apply each version exactly once.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire migration connection: %w", err)
	}
	defer conn.Release()

	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, LockKey); err != nil {
		return fmt.Errorf("migration lock: %w", err)
	}
	defer func() {
		// Use a fresh context: ctx may already be canceled, and the lock must
		// not outlive this call on a pooled connection.
		_, _ = conn.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, LockKey)
	}()

	if _, err := conn.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version INT PRIMARY KEY,
			applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
		)`); err != nil {
		return fmt.Errorf("schema_migrations: %w", err)
	}

	names, err := fileNames()
	if err != nil {
		return err
	}

	for _, name := range names {
		version, err := versionOf(name)
		if err != nil {
			return err
		}
		var exists int
		if err := conn.QueryRow(ctx, `SELECT 1 FROM schema_migrations WHERE version = $1`, version).Scan(&exists); err == nil {
			continue
		}
		body, err := files.ReadFile(name)
		if err != nil {
			return err
		}
		tx, err := conn.Begin(ctx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, string(body)); err != nil {
			_ = tx.Rollback(ctx)
			return fmt.Errorf("apply %s: %w", name, err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO schema_migrations (version) VALUES ($1) ON CONFLICT DO NOTHING`, version); err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
	}
	return nil
}

func fileNames() ([]string, error) {
	entries, err := fs.ReadDir(files, ".")
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}

func versionOf(name string) (int, error) {
	i := strings.IndexByte(name, '_')
	if i < 0 {
		return 0, fmt.Errorf("migration name %q missing version prefix", name)
	}
	return strconv.Atoi(name[:i])
}

// WaitForSchema waits until the migrations this binary knows of are applied (by the migration job). For services that
// may not change the schema themselves.
func WaitForSchema(ctx context.Context, pool *pgxpool.Pool, retry func()) error {
	names, err := fileNames()
	if err != nil {
		return err
	}
	want, err := versionOf(names[len(names)-1])
	if err != nil {
		return err
	}
	for {
		var have int
		err := pool.QueryRow(ctx, `SELECT COALESCE(max(version), 0) FROM schema_migrations`).Scan(&have)
		if err == nil && have >= want {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		retry()
	}
}
