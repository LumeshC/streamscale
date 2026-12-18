package e2e_test

import (
	"context"
	"net/url"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/LumeshC/streamscale/analytics-api/internal/repo"
	"github.com/LumeshC/streamscale/pkg/dbroles"
)

// serviceRoles gives every service its own database role, as the setup job does (P0-3), so that the tests run each
// service with exactly the rights it has in production. Test passwords only.
func serviceRoles(t *testing.T, ctx context.Context, owner *pgxpool.Pool) map[string]dbroles.Role {
	t.Helper()
	out := map[string]dbroles.Role{}
	var list []dbroles.Role
	for _, p := range dbroles.Purposes {
		ro := dbroles.Role{Purpose: p, User: "ss_" + p, Password: "e2e-" + p + "-password-1"}
		out[p] = ro
		list = append(list, ro)
	}
	if err := dbroles.Apply(ctx, owner, list); err != nil {
		t.Fatalf("database roles: %v", err)
	}
	return out
}

// asRole is the database address base (the owner's) with the role's login.
func asRole(base string, ro dbroles.Role) string {
	u, _ := url.Parse(base)
	u.User = url.UserPassword(ro.User, ro.Password)
	return u.String()
}

// inNetwork is the role's address for a container on the tests' network.
func inNetwork(ro dbroles.Role) string {
	return asRole("postgresql://postgres:5432/streamscale", ro)
}

// apiPool is a pool of the API's role, built as the API builds its pools.
func apiPool(t *testing.T, ctx context.Context, base string, roles map[string]dbroles.Role, readWrite bool) *pgxpool.Pool {
	t.Helper()
	p, err := repo.NewPool(ctx, repo.PoolConfig{URL: asRole(base, roles[dbroles.API]), MaxConns: 5,
		StatementTimeout: 10 * time.Second, ReadWrite: readWrite})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p
}
