package e2e_test

import (
	"bufio"
	"bytes"
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/LumeshC/streamscale/pkg/dbroles"
	"github.com/jackc/pgx/v5/pgxpool"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

// TestAPIRoles (P1-1) runs the real analytics-api binary in each API_ROLE against PostgreSQL: a serving process
// answers requests and runs no background loop (streamscale_api_background_loops 0); a background process runs
// the loops and opens no public port; "all", the default of Compose, does both.
func TestAPIRoles(t *testing.T) {
	requireDocker(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	pgC, err := tcpostgres.Run(ctx, "streamscale-postgres:16-pgvector", tcpostgres.WithDatabase("streamscale"),
		tcpostgres.WithUsername("streamscale"), tcpostgres.WithPassword("streamscale"), tcpostgres.BasicWaitStrategies())
	if err != nil {
		t.Fatalf("postgres: %v", err)
	}
	t.Cleanup(func() { _ = pgC.Terminate(context.Background()) })
	pgURL, err := pgC.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	admin, err := pgxpool.New(ctx, pgURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	applyProcessorMigrations(t, ctx, admin)
	dbURL := asRole(pgURL, serviceRoles(t, ctx, admin)[dbroles.API])

	bin := filepath.Join(t.TempDir(), "analytics-api")
	if out, err := exec.CommandContext(ctx, "go", "build", "-o", bin, "..").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}

	// Without Kafka the report runner and the dead-letter recorder do not start: the sweeper, the website checks
	// and the account clean-up do.
	for _, tc := range []struct {
		role   string
		serves bool
		loops  int
	}{{"serve", true, 0}, {"background", false, 3}, {"all", true, 3}} {
		t.Run(tc.role, func(t *testing.T) {
			httpAddr, opsAddr := unusedAddr(t), unusedAddr(t)
			cmd := exec.Command(bin)
			var logs bytes.Buffer
			cmd.Stdout, cmd.Stderr = &logs, &logs
			cmd.Env = append(os.Environ(), "API_ROLE="+tc.role, "DATABASE_URL="+dbURL, "API_HTTP_ADDR="+httpAddr,
				"API_OPS_ADDR="+opsAddr, "REDIS_ENABLED=false", "API_KAFKA_ENABLED=false",
				"EGRESS_VISIT_PROXY_URL=http://127.0.0.1:9", "API_PUBLIC_URL=http://localhost:3000")
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			exited := make(chan error, 1)
			go func() { exited <- cmd.Wait() }()
			defer func() {
				_ = cmd.Process.Signal(syscall.SIGTERM)
				select {
				case err := <-exited:
					if err != nil {
						t.Errorf("exit after SIGTERM: %v\n%s", err, logs.String())
					}
				case <-time.After(20 * time.Second):
					_ = cmd.Process.Kill()
					t.Errorf("no exit 20 s after SIGTERM\n%s", logs.String())
				}
			}()

			deadline := time.Now().Add(30 * time.Second)
			for status(t, "http://"+opsAddr+"/readyz") != http.StatusOK {
				select {
				case err := <-exited:
					t.Fatalf("exited before ready: %v\n%s", err, logs.String())
				default:
				}
				if time.Now().After(deadline) {
					t.Fatalf("ops port not ready\n%s", logs.String())
				}
				time.Sleep(200 * time.Millisecond)
			}
			if got := backgroundLoops(t, "http://"+opsAddr+"/metrics"); got != tc.loops {
				t.Fatalf("streamscale_api_background_loops = %d, want %d\n%s", got, tc.loops, logs.String())
			}
			code := status(t, "http://"+httpAddr+"/health")
			if tc.serves && code != http.StatusOK {
				t.Fatalf("public /health = %d, want 200\n%s", code, logs.String())
			}
			if !tc.serves && code != 0 {
				t.Fatalf("a background process answered on the public port (%d)", code)
			}
		})
	}
}

// status is the HTTP status of a GET, or 0 if nothing answers.
func status(t *testing.T, u string) int {
	t.Helper()
	c := http.Client{Timeout: 2 * time.Second}
	res, err := c.Get(u)
	if err != nil {
		return 0
	}
	_ = res.Body.Close()
	return res.StatusCode
}

func backgroundLoops(t *testing.T, u string) int {
	t.Helper()
	res, err := http.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	sc := bufio.NewScanner(res.Body)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "streamscale_api_background_loops "); ok {
			n, err := strconv.ParseFloat(v, 64)
			if err != nil {
				t.Fatalf("metric value %q: %v", v, err)
			}
			return int(n)
		}
	}
	t.Fatal("streamscale_api_background_loops is not exported")
	return -1
}
