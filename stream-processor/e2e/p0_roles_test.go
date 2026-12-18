package e2e_test

// P0-3: one database role per service. Against a real PostgreSQL: the migrator creates the roles, each logs in with its
// own password, has exactly the rights store.Grants lists, and nothing more.

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/LumeshC/streamscale/pkg/dbroles"
	"github.com/LumeshC/streamscale/stream-processor/internal/store"
)

// e2eRoles are the roles of the tests: users ss_<purpose>, test passwords.
func e2eRoles(suffix string) []dbroles.Role {
	var out []dbroles.Role
	for _, p := range dbroles.Purposes {
		out = append(out, dbroles.Role{Purpose: p, User: "ss_" + p, Password: "e2e-" + p + "-password" + suffix})
	}
	return out
}

func roleURL(base string, ro dbroles.Role) string {
	u, _ := url.Parse(base)
	u.User = url.UserPassword(ro.User, ro.Password)
	return u.String()
}

func denied(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "42501"
}

func TestDatabaseRoles(t *testing.T) {
	requireDocker(t)
	if testing.Short() {
		t.Skip("e2e")
	}
	ctx := context.Background()
	c, err := tcpostgres.Run(ctx, "streamscale-postgres:16-pgvector",
		tcpostgres.WithDatabase("streamscale"), tcpostgres.WithUsername("streamscale"),
		tcpostgres.WithPassword("streamscale"), tcpostgres.BasicWaitStrategies())
	if err != nil {
		t.Fatalf("postgres: %v", err)
	}
	t.Cleanup(func() { _ = c.Terminate(context.Background()) })
	base, err := c.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	owner, err := pgxpool.New(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	if err := store.Migrate(ctx, owner); err != nil {
		t.Fatal(err)
	}
	roles := e2eRoles("-1")
	if err := dbroles.Apply(ctx, owner, roles); err != nil {
		t.Fatal(err)
	}
	conns := map[string]*pgx.Conn{}
	for _, ro := range roles {
		cn, err := pgx.Connect(ctx, roleURL(base, ro))
		if err != nil {
			t.Fatalf("%s logs in: %v", ro.User, err)
		}
		t.Cleanup(func() { _ = cn.Close(context.Background()) })
		conns[ro.Purpose] = cn
	}

	t.Run("every table has a decision, and every decision a table", func(t *testing.T) {
		rows, _ := owner.Query(ctx, `SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p', 'v', 'm')`)
		have, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		set := map[string]bool{}
		for _, o := range have {
			set[o] = true
		}
		for o := range dbroles.Grants {
			if !set[o] {
				t.Errorf("store.Grants names %q, which the schema does not have", o)
			}
		}
		if len(set) != len(dbroles.Grants) {
			t.Errorf("%d tables, %d decisions", len(set), len(dbroles.Grants))
		}
	})

	t.Run("each role has exactly the rights of the table", func(t *testing.T) {
		for _, ro := range roles {
			for o, by := range dbroles.Grants {
				want := by[ro.Purpose]
				for _, priv := range []string{"SELECT", "INSERT", "UPDATE", "DELETE", "TRUNCATE", "REFERENCES", "TRIGGER"} {
					var got bool
					// The backup role reads everything through pg_read_all_data.
					if err := owner.QueryRow(ctx, `SELECT has_table_privilege($1, $2, $3)`, ro.User, o, priv).Scan(&got); err != nil {
						t.Fatal(err)
					}
					exp := strings.Contains(want, priv) || (ro.Purpose == dbroles.Backup && priv == "SELECT")
					if got != exp {
						t.Errorf("%s %s on %s: %v, want %v", ro.User, priv, o, got, exp)
					}
				}
			}
			var create bool
			_ = owner.QueryRow(ctx, `SELECT has_schema_privilege($1, 'public', 'CREATE')`, ro.User).Scan(&create)
			if create {
				t.Errorf("%s may create objects", ro.User)
			}
		}
	})

	t.Run("allowed and refused statements", func(t *testing.T) {
		site := "33333333-3333-4333-8333-333333333333"
		if _, err := owner.Exec(ctx, `INSERT INTO users (user_id, email, password_hash, role)
			VALUES ('44444444-4444-4444-8444-444444444444', 'roles@example.test', 'x', 'user')`); err != nil {
			t.Fatal(err)
		}
		if _, err := owner.Exec(ctx, `INSERT INTO sites (site_id, owner, host, url, name) VALUES ($1, 'user:44444444-4444-4444-8444-444444444444',
			'roles.test', 'https://roles.test/', 'Roles')`, site); err != nil {
			t.Fatal(err)
		}
		cases := []struct {
			purpose, sql string
			ok           bool
		}{
			{dbroles.API, `SELECT count(*) FROM users`, true},
			{dbroles.API, `UPDATE users SET email = email`, true},
			{dbroles.API, `INSERT INTO dead_letters (topic, kafka_partition, kafka_offset, reason, payload) VALUES ('t', 0, 0, 'roles', '\x00')`, true}, // a serial column
			{dbroles.Worker, `SELECT count(*) FROM users`, false},
			{dbroles.Worker, `SELECT count(*) FROM sessions`, false},
			{dbroles.Worker, `SELECT count(*) FROM extraction_sources`, true},
			{dbroles.Worker, `DELETE FROM extraction_jobs`, false},
			{dbroles.Worker, `SELECT extraction_recompute_job('55555555-5555-4555-8555-555555555555')`, true},
			{dbroles.Intelligence, `SELECT count(*) FROM api_keys`, false},
			{dbroles.Intelligence, `SELECT count(*) FROM site_verifications`, false},
			{dbroles.Intelligence, `UPDATE extraction_results SET status = status`, false},
			{dbroles.Intelligence, `SELECT count(*) FROM ai_runs`, true},
			{dbroles.Processor, `SELECT count(*) FROM users`, false},
			{dbroles.Processor, `UPDATE sites SET url = 'https://elsewhere.test/'`, false},
			{dbroles.Processor, `UPDATE sites SET visits_today = visits_today`, true},
			{dbroles.Processor, `SELECT 1 FROM sites WHERE site_id = '` + site + `' FOR NO KEY UPDATE`, true},
			{dbroles.Processor, `DELETE FROM sites`, false},
			{dbroles.Backup, `SELECT count(*) FROM users`, true},
			{dbroles.Backup, `DELETE FROM users`, false},
			{dbroles.Monitor, `SELECT count(*) FROM pg_stat_activity`, true},
			{dbroles.Monitor, `SELECT count(*) FROM events`, false},
			{dbroles.Processor, `CREATE TABLE stolen (x int)`, false},
			{dbroles.API, `CREATE TABLE stolen (x int)`, false},
		}
		for _, k := range cases {
			// Each in its own transaction that is rolled back: the checks change nothing.
			tx, err := conns[k.purpose].Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			_, err = tx.Exec(ctx, k.sql)
			_ = tx.Rollback(ctx)
			switch {
			case k.ok && err != nil:
				t.Errorf("%s: %s: %v", k.purpose, k.sql, err)
			case !k.ok && !denied(err):
				t.Errorf("%s: %s: want permission denied, got %v", k.purpose, k.sql, err)
			}
		}
	})

	t.Run("applied again: new passwords, the old ones stop working", func(t *testing.T) {
		next := e2eRoles("-2")
		if err := dbroles.Apply(ctx, owner, next); err != nil {
			t.Fatal(err)
		}
		if err := dbroles.Apply(ctx, owner, next); err != nil { // and once more: nothing changes
			t.Fatal(err)
		}
		if cn, err := pgx.Connect(ctx, roleURL(base, roles[1])); err == nil {
			_ = cn.Close(ctx)
			t.Error("the old password still works")
		}
		cn, err := pgx.Connect(ctx, roleURL(base, next[1]))
		if err != nil {
			t.Fatalf("new password: %v", err)
		}
		_ = cn.Close(ctx)
		// The password itself never reaches the server: it stores a SCRAM verifier.
		var stored string
		if err := owner.QueryRow(ctx, `SELECT rolpassword FROM pg_authid WHERE rolname = $1`, next[1].User).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(stored, "SCRAM-SHA-256$4096:") || strings.Contains(stored, next[1].Password) {
			t.Errorf("stored %.20q…", stored)
		}
	})

	t.Run("refused setups change nothing", func(t *testing.T) {
		for name, bad := range map[string][]dbroles.Role{
			"the schema owner": {{Purpose: dbroles.API, User: "streamscale", Password: "e2e-api-password-3"}},
			"one user twice": {{Purpose: dbroles.API, User: "ss_same", Password: "e2e-api-password-3"},
				{Purpose: dbroles.Worker, User: "ss_same", Password: "e2e-worker-password-3"}},
			"a short password":   {{Purpose: dbroles.API, User: "ss_api", Password: "short"}},
			"a reserved name":    {{Purpose: dbroles.API, User: "pg_monitor", Password: "e2e-api-password-3"}},
			"an unknown purpose": {{Purpose: "admin", User: "ss_admin", Password: "e2e-admin-password-3"}},
		} {
			if err := dbroles.Apply(ctx, owner, bad); err == nil {
				t.Errorf("%s: accepted", name)
			}
		}
		// A superuser is never turned into a service role.
		if _, err := owner.Exec(ctx, `CREATE ROLE ss_super SUPERUSER`); err != nil {
			t.Fatal(err)
		}
		err := dbroles.Apply(ctx, owner, []dbroles.Role{{Purpose: dbroles.Worker, User: "ss_super", Password: "e2e-worker-password-3"}})
		if err == nil || !strings.Contains(err.Error(), "superuser") {
			t.Errorf("superuser: %v", err)
		}
		// A new table without a decision stops the setup, naming it.
		if _, err := owner.Exec(ctx, `CREATE TABLE undecided (x int)`); err != nil {
			t.Fatal(err)
		}
		err = dbroles.Apply(ctx, owner, e2eRoles("-2"))
		if err == nil || !strings.Contains(err.Error(), "undecided") {
			t.Errorf("undecided table: %v", err)
		}
		if _, err := owner.Exec(ctx, `DROP TABLE undecided`); err != nil {
			t.Fatal(err)
		}
		if err := dbroles.Apply(ctx, owner, e2eRoles("-2")); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("the processor waits for the migration step", func(t *testing.T) {
		pool, err := pgxpool.New(ctx, roleURL(base, e2eRoles("-2")[0]))
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Close()
		calls := 0
		if err := store.WaitForSchema(ctx, pool, func() { calls++ }); err != nil || calls != 0 {
			t.Fatalf("schema there: %v, %d waits", err, calls)
		}
		var last int
		if err := owner.QueryRow(ctx, `DELETE FROM schema_migrations WHERE version = (SELECT max(version) FROM schema_migrations)
			RETURNING version`).Scan(&last); err != nil {
			t.Fatal(err)
		}
		wctx, cancel := context.WithCancel(ctx)
		err = store.WaitForSchema(wctx, pool, func() {
			calls++
			if calls == 3 {
				cancel()
			}
		})
		if !errors.Is(err, context.Canceled) || calls != 3 {
			t.Errorf("schema missing a migration: %v after %d waits", err, calls)
		}
		if err := store.Migrate(ctx, pool); err == nil {
			t.Error("the processor role applied a migration")
		}
		if _, err := owner.Exec(ctx, `INSERT INTO schema_migrations (version) VALUES ($1)`, last); err != nil {
			t.Fatal(fmt.Errorf("restore: %w", err))
		}
	})
}
