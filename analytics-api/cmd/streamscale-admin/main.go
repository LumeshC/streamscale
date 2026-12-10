// streamscale-admin manages StreamScale user accounts (Phase 8). There is no
// self-service sign-up: an operator creates accounts with this command.
//
//	streamscale-admin create-user --email ada@example.com [--role admin|user]
//	streamscale-admin disable-user --email ada@example.com
//	streamscale-admin enable-user --email ada@example.com
//	streamscale-admin list-users
//	streamscale-admin delete-user --email ada@example.com [--yes]
//	streamscale-admin dead-letters [--status open|replayed|discarded|all] [--limit 50]
//	streamscale-admin replay-dead-letter --id 42
//	streamscale-admin discard-dead-letter --id 42 [--note "why"]
//
// The password is read from a hidden terminal prompt (typed twice), or from the
// first line of stdin when stdin is not a terminal. It is never a command-line
// argument (those leak into shell history and process listings).
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/LumeshC/streamscale/analytics-api/internal/auth"
	"github.com/LumeshC/streamscale/analytics-api/internal/extraction"
	"github.com/LumeshC/streamscale/analytics-api/internal/repo"
	"github.com/LumeshC/streamscale/pkg/envcfg"
	"golang.org/x/term"
)

func usage() {
	fmt.Fprintln(os.Stderr, `usage:
  streamscale-admin create-user --email EMAIL [--role admin|user]
  streamscale-admin disable-user --email EMAIL
  streamscale-admin enable-user --email EMAIL
  streamscale-admin list-users
  streamscale-admin delete-user --email EMAIL [--yes]
  streamscale-admin dead-letters [--status open|replayed|discarded|all] [--limit N]
  streamscale-admin replay-dead-letter --id ID
  streamscale-admin discard-dead-letter --id ID [--note TEXT]`)
	os.Exit(2)
}

func readPassword() (string, error) {
	fd := int(os.Stdin.Fd())
	if term.IsTerminal(fd) {
		fmt.Fprint(os.Stderr, "Password: ")
		p1, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return "", err
		}
		fmt.Fprint(os.Stderr, "Repeat password: ")
		p2, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return "", err
		}
		if string(p1) != string(p2) {
			return "", errors.New("passwords do not match")
		}
		return string(p1), nil
	}
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" {
		return "", errors.New("no password on stdin")
	}
	return strings.TrimRight(line, "\r\n"), nil
}

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	cmd := os.Args[1]
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	email := fs.String("email", "", "account email")
	role := fs.String("role", "user", "admin or user")
	yes := fs.Bool("yes", false, "delete-user: skip the typed confirmation (scripts)")
	dlID := fs.Int64("id", 0, "dead letter id")
	dlStatus := fs.String("status", "open", "dead letters: open, replayed, discarded or all")
	dlLimit := fs.Int("limit", 50, "dead letters: how many")
	note := fs.String("note", "", "discard-dead-letter: why")
	_ = fs.Parse(os.Args[2:])

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, err := repo.NewPool(ctx, repo.PoolConfig{
		URL:              envcfg.String("DATABASE_URL", "postgres://streamscale:streamscale@localhost:5432/streamscale?sslmode=disable"),
		MaxConns:         2,
		StatementTimeout: 10 * time.Second,
		ReadWrite:        true,
	})
	if err != nil {
		fail(err)
	}
	defer pool.Close()
	store := auth.NewPostgres(pool)
	svc := &auth.Service{Store: store}

	switch cmd {
	case "create-user":
		if *email == "" {
			usage()
		}
		pw, err := readPassword()
		if err != nil {
			fail(err)
		}
		u, err := svc.CreateUser(ctx, *email, pw, *role)
		if errors.Is(err, auth.ErrConflict) {
			fail(errors.New("a user with this email already exists"))
		}
		if err != nil {
			fail(err)
		}
		fmt.Printf("created %s user %s (%s)\n", u.Role, u.Email, u.ID)
	case "disable-user", "enable-user":
		if *email == "" {
			usage()
		}
		disable := cmd == "disable-user"
		if err := store.SetUserDisabled(ctx, auth.NormalizeEmail(*email), disable); err != nil {
			fail(err)
		}
		if disable {
			// Existing sessions end immediately (keys stop working: disabled users are rejected).
			u, err := store.UserByEmail(ctx, auth.NormalizeEmail(*email))
			if err == nil {
				_ = store.DeleteUserSessions(ctx, u.ID)
			}
		}
		fmt.Printf("%s: %s\n", cmd, auth.NormalizeEmail(*email))
	case "delete-user":
		// Phase 10.2 (decision D3): the account, its sessions and keys, its jobs, results,
		// document history, AI outputs and files. Not reversible.
		if *email == "" {
			usage()
		}
		u, err := store.UserByEmail(ctx, auth.NormalizeEmail(*email))
		if errors.Is(err, auth.ErrNotFound) {
			fail(errors.New("no user with this email"))
		}
		if err != nil {
			fail(err)
		}
		if !*yes {
			if !term.IsTerminal(int(os.Stdin.Fd())) {
				fail(errors.New("not a terminal: pass --yes to confirm the deletion"))
			}
			fmt.Fprintf(os.Stderr, "This permanently deletes %s and all of their extraction data.\nType the email again to confirm: ", u.Email)
			line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
			if auth.NormalizeEmail(line) != u.Email {
				fail(errors.New("confirmation did not match; nothing was deleted"))
			}
		}
		d, err := store.DeleteUser(ctx, u.ID, "admin_deleted")
		if err != nil {
			fail(err)
		}
		fmt.Printf("deleted user %s (%s): %d jobs scheduled for purge, %d documents removed; "+
			"stored files are removed by the cleanup job\n", d.Email, d.UserID, d.Jobs, d.Documents)
	case "dead-letters":
		ex := extraction.NewPostgres(pool)
		st := *dlStatus
		if st == "all" {
			st = ""
		}
		items, err := ex.ListDeadLetters(ctx, extraction.DeadLetterFilter{Status: st}, max(1, min(*dlLimit, 500)))
		if err != nil {
			fail(err)
		}
		counts, err := ex.DeadLetterCounts(ctx)
		if err != nil {
			fail(err)
		}
		for _, c := range counts {
			fmt.Printf("# %s\t%s\t%d\n", c.Status, c.Reason, c.Count)
		}
		for _, d := range items {
			src := "-"
			if d.SourceID != nil {
				src = *d.SourceID
			}
			e := ""
			if d.Error != nil {
				e = *d.Error
			}
			fmt.Printf("%d\t%s\t%s\t%s\tsource=%s\t%s\t%s\n", d.ID, d.RecordedAt.UTC().Format(time.RFC3339),
				d.Topic, d.Reason, src, d.Status, e)
		}
	case "replay-dead-letter":
		if *dlID <= 0 {
			usage()
		}
		// A re-queued source is dispatched by the API's sweeper (pending_dispatch). Republishing
		// a payload needs Kafka (KAFKA_BROKERS).
		var publish func(context.Context, []extraction.Outgoing) error = func(context.Context, []extraction.Outgoing) error {
			return errors.New("KAFKA_BROKERS is not set")
		}
		if brokers := envcfg.CSV("KAFKA_BROKERS", ""); len(brokers) > 0 {
			kp := extraction.NewKafkaPublisher(brokers, 5*time.Second)
			defer func() { _ = kp.Close() }()
			publish = kp.Publish
		}
		plan, err := extraction.NewPostgres(pool).ReplayDeadLetter(ctx, *dlID, "cli", 3, publish)
		if err != nil {
			fail(err)
		}
		fmt.Printf("dead letter %d replayed (%s): %s\n", *dlID, plan.Mode, plan.Resolution)
	case "discard-dead-letter":
		if *dlID <= 0 {
			usage()
		}
		if err := extraction.NewPostgres(pool).DiscardDeadLetter(ctx, *dlID, "cli", *note); err != nil {
			fail(err)
		}
		fmt.Printf("dead letter %d discarded\n", *dlID)
	case "list-users":
		users, err := store.ListUsers(ctx)
		if err != nil {
			fail(err)
		}
		for _, u := range users {
			last := "never"
			if u.LastLoginAt != nil {
				last = u.LastLoginAt.UTC().Format(time.RFC3339)
			}
			fmt.Printf("%s\t%s\t%s\tdisabled=%v\tlast_login=%s\n", u.ID, u.Email, u.Role, u.Disabled, last)
		}
	default:
		usage()
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "error:", err)
	os.Exit(1)
}
