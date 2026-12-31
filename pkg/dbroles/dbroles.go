// Package dbroles gives every service a database role of its own (P0-3).
package dbroles

// P0-3: one database role per service. The migrator (the schema owner) creates a login role for every service it is
// given an address for, sets its password, and grants it exactly the tables in Grants, after every migration run. So
// a parser exploit in the extraction worker or a confused AI worker cannot read accounts, and the stream processor,
// which takes events from the public collector, can change no more than its own tables.

import (
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// LockKey is the advisory lock that serializes role setup with the migrations (migrations.LockKey).
const LockKey int64 = 7_420_017

// The services that get a role of their own.
const (
	Processor    = "processor"
	API          = "api"
	Worker       = "worker"
	Intelligence = "intelligence"
	Backup       = "backup"  // pg_dump: reads everything (pg_read_all_data), writes nothing
	Monitor      = "monitor" // postgres-exporter: statistics only (pg_monitor), no table
)

// Purposes lists every purpose, in the order roles are set up.
var Purposes = []string{Processor, API, Worker, Intelligence, Backup, Monitor}

// Privileges on a table.
const (
	r  = "SELECT"
	ru = "SELECT, UPDATE"
	rw = "SELECT, INSERT, UPDATE, DELETE"
)

// Grants says, for every table and view of the schema, what each service may do with it. A table that is missing
// here makes the role setup fail (and TestRolesCoverEverySchemaObject), so that a new table is a decision.
// Foreign-key cascades run with the table owner's rights, so deleting a user deletes their rows everywhere.
var Grants = map[string]map[string]string{
	// Accounts: only the API.
	"users":          {API: rw},
	"sessions":       {API: rw},
	"api_keys":       {API: rw},
	"account_tokens": {API: rw},

	// Events and their aggregates: written by the processor, read by the API's analytics.
	"events":                 {Processor: rw, API: r},
	"processing_status":      {Processor: rw, API: r},
	"metrics_windows":        {Processor: rw, API: r},
	"analytics_window_state": {Processor: rw},
	"schema_migrations":      {Processor: r, API: r}, // the processor waits for the schema

	// Extraction: the API creates and reads jobs, the worker does them, the AI worker reads results.
	"extraction_jobs":      {API: rw, Worker: ru, Intelligence: r},
	"extraction_sources":   {API: rw, Worker: ru, Intelligence: r},
	"extraction_results":   {API: rw, Worker: rw, Intelligence: r},
	"extraction_attempts":  {API: rw, Worker: rw},
	"extracted_links":      {API: rw, Worker: rw},
	"extraction_documents": {API: rw, Worker: rw},
	"extraction_versions":  {API: rw, Worker: rw},
	"extraction_objects":   {API: rw, Worker: rw},
	"extraction_events":    {API: rw},
	"dead_letters":         {API: rw},

	// AI enrichment: written by the AI worker, read by the API.
	"ai_runs":   {API: r, Intelligence: rw},
	"ai_chunks": {API: r, Intelligence: rw},
	"ai_usage":  {Intelligence: rw},

	// Websites: the API; the processor stores visits; the AI worker answers guide requests.
	"sites":                {API: rw, Processor: r}, // + the visit columns below
	"site_events":          {API: rw, Processor: rw},
	"site_event_values":    {API: r, Processor: r},
	"site_daily":           {API: rw, Processor: rw},
	"site_days_changed":    {API: rw, Processor: rw},
	"site_reports":         {API: rw},
	"site_report_pages":    {API: rw},
	"site_report_findings": {API: rw},
	"site_monitors":        {API: rw},
	"site_checks":          {API: rw},
	"site_outages":         {API: rw},
	"site_watches":         {API: rw},
	"site_weeks":           {API: rw},
	"site_guide_runs":      {API: rw, Intelligence: ru},
	"site_verifications":   {API: rw},
}

// ColumnGrants are privileges on single columns, on top of Grants.
var ColumnGrants = map[string]map[string]string{
	// The processor counts visits; it can change nothing else of a website (address, owner, key).
	"sites": {Processor: "UPDATE (last_visit_at, visits_day, visits_today, visits_limited_at, visits_spike_at)"},
}

// builtinRoles are PostgreSQL's predefined roles a purpose is a member of.
var builtinRoles = map[string]string{Backup: "pg_read_all_data", Monitor: "pg_monitor"}

// Role is a service's login: its purpose and the user and password from its database address.
type Role struct {
	Purpose, User, Password string
}

var roleName = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

// FromURL takes the user and password of a service's database address.
func FromURL(purpose, address string) (Role, error) {
	u, err := url.Parse(address)
	if err != nil || u.User == nil {
		return Role{}, fmt.Errorf("database address of %s: must be postgres://user:password@host/db", purpose)
	}
	pw, _ := u.User.Password()
	ro := Role{Purpose: purpose, User: u.User.Username(), Password: pw}
	return ro, ro.validate()
}

func (ro Role) validate() error {
	known := false
	for _, p := range Purposes {
		known = known || p == ro.Purpose
	}
	switch {
	case !known:
		return fmt.Errorf("unknown database role purpose %q", ro.Purpose)
	case !roleName.MatchString(ro.User) || strings.HasPrefix(ro.User, "pg_"):
		return fmt.Errorf("database user of %s: %q must be lower-case letters, digits and _", ro.Purpose, ro.User)
	case len(ro.Password) < 16 || len(ro.Password) > 200:
		return fmt.Errorf("database password of %s: 16 to 200 characters", ro.Purpose)
	}
	for _, c := range ro.Password { // no SASLprep needed: printable ASCII only
		if c < 0x21 || c > 0x7e {
			return fmt.Errorf("database password of %s: printable ASCII only, no spaces", ro.Purpose)
		}
	}
	return nil
}

// scramVerifier is what PostgreSQL stores for a SCRAM-SHA-256 password, so the password itself never reaches the
// server (nor its logs).
func scramVerifier(password string) (string, error) {
	const iterations = 4096
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	salted, err := pbkdf2.Key(sha256.New, password, salt, iterations, 32)
	if err != nil {
		return "", err
	}
	mac := func(key []byte, msg string) []byte {
		h := hmac.New(sha256.New, key)
		h.Write([]byte(msg))
		return h.Sum(nil)
	}
	stored := sha256.Sum256(mac(salted, "Client Key"))
	b64 := base64.StdEncoding.EncodeToString
	return fmt.Sprintf("SCRAM-SHA-256$%d:%s$%s:%s", iterations, b64(salt), b64(stored[:]), b64(mac(salted, "Server Key"))), nil
}

// Apply creates or updates the roles and their grants, in one transaction. It runs after Migrate as the schema
// owner, who needs the CREATEROLE attribute. Roles of different purposes must have different users.
func Apply(ctx context.Context, pool *pgxpool.Pool, roles []Role) error {
	if len(roles) == 0 {
		return nil
	}
	seen := map[string]string{}
	for _, ro := range roles {
		if err := ro.validate(); err != nil {
			return err
		}
		if other, ok := seen[ro.User]; ok {
			return fmt.Errorf("database user %q is used for both %s and %s", ro.User, other, ro.Purpose)
		}
		seen[ro.User] = ro.Purpose
	}
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, LockKey); err != nil {
			return err
		}
		var owner string
		if err := tx.QueryRow(ctx, `SELECT current_user`).Scan(&owner); err != nil {
			return err
		}
		objects, err := schemaObjects(ctx, tx)
		if err != nil {
			return err
		}
		var missing []string
		for _, o := range objects {
			if _, ok := Grants[o]; !ok {
				missing = append(missing, o)
			}
		}
		if len(missing) > 0 {
			return fmt.Errorf("tables without a decision in store.Grants: %s", strings.Join(missing, ", "))
		}
		// Only the schema owner creates objects (PostgreSQL 15 and later already have it so).
		if _, err := tx.Exec(ctx, `REVOKE CREATE ON SCHEMA public FROM PUBLIC`); err != nil {
			return err
		}
		for _, ro := range roles {
			if ro.User == owner {
				return fmt.Errorf("database user of %s is the schema owner %q: give the service a user of its own", ro.Purpose, owner)
			}
			if err := applyRole(ctx, tx, ro, objects); err != nil {
				return fmt.Errorf("database role %s (%s): %w", ro.User, ro.Purpose, err)
			}
		}
		return nil
	})
}

// schemaObjects are the tables and views of the public schema.
func schemaObjects(ctx context.Context, tx pgx.Tx) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p', 'v', 'm') ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func applyRole(ctx context.Context, tx pgx.Tx, ro Role, objects []string) error {
	id := pgx.Identifier{ro.User}.Sanitize()
	var exists, super bool
	err := tx.QueryRow(ctx, `SELECT true, rolsuper FROM pg_roles WHERE rolname = $1`, ro.User).Scan(&exists, &super)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if super {
		return errors.New("is a superuser: give the service a user of its own")
	}
	if !exists {
		if _, err := tx.Exec(ctx, `CREATE ROLE `+id); err != nil {
			return err
		}
	}
	verifier, err := scramVerifier(ro.Password)
	if err != nil {
		return err
	}
	// The verifier holds only base64 letters, digits and $:+/=, so it is safe inside quotes.
	if _, err := tx.Exec(ctx, `ALTER ROLE `+id+` WITH LOGIN NOCREATEDB NOCREATEROLE NOINHERIT NOREPLICATION NOBYPASSRLS
		CONNECTION LIMIT 100 PASSWORD '`+verifier+`'`); err != nil {
		return err
	}
	stmts := []string{
		`REVOKE ALL ON ALL TABLES IN SCHEMA public FROM ` + id,
		`REVOKE ALL ON ALL SEQUENCES IN SCHEMA public FROM ` + id,
		`GRANT USAGE ON SCHEMA public TO ` + id,
	}
	// NOINHERIT keeps the privileges of predefined roles out unless granted with INHERIT, which is what is wanted for
	// exactly these two.
	if b, ok := builtinRoles[ro.Purpose]; ok {
		stmts = append(stmts, `GRANT `+b+` TO `+id+` WITH INHERIT TRUE`)
	}
	var inserts []string
	for _, o := range objects {
		table := pgx.Identifier{o}.Sanitize()
		if p, ok := Grants[o][ro.Purpose]; ok {
			stmts = append(stmts, `GRANT `+p+` ON `+table+` TO `+id)
			if strings.Contains(p, "INSERT") {
				inserts = append(inserts, o)
			}
		}
		if p, ok := ColumnGrants[o][ro.Purpose]; ok {
			stmts = append(stmts, `GRANT `+p+` ON `+table+` TO `+id)
		}
	}
	for _, s := range stmts {
		if _, err := tx.Exec(ctx, s); err != nil {
			return fmt.Errorf("%s: %w", strings.SplitN(s, " TO ", 2)[0], err)
		}
	}
	// Inserting into a table with a serial column needs its sequence.
	if len(inserts) > 0 {
		rows, err := tx.Query(ctx, `SELECT DISTINCT s.relname FROM pg_class s
			JOIN pg_depend d ON d.objid = s.oid AND d.deptype IN ('a', 'i')
			JOIN pg_class t ON t.oid = d.refobjid
			JOIN pg_namespace n ON n.oid = s.relnamespace
			WHERE s.relkind = 'S' AND n.nspname = 'public' AND t.relname = ANY($1)`, inserts)
		if err != nil {
			return err
		}
		seqs, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		sort.Strings(seqs)
		for _, s := range seqs {
			if _, err := tx.Exec(ctx, `GRANT USAGE ON SEQUENCE `+pgx.Identifier{s}.Sanitize()+` TO `+id); err != nil {
				return err
			}
		}
	}
	// Functions (extraction_recompute_job …, and pgvector's) keep PostgreSQL's default EXECUTE for everyone: they run
	// with the caller's rights, so the table grants above decide what they may do.
	return nil
}
