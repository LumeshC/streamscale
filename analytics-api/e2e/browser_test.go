// P1-5: people's journeys through the dashboard in a real browser, with an accessibility check (axe) of every page on
// the way. Everything is the built image: dashboard, API, workers, collector, processor; the websites are the fixture
// server's and the emails go to Mailpit. The journeys are in dashboard/e2e. `make test-browser`.
package e2e_test

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LumeshC/streamscale/pkg/dbroles"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

func TestBrowserJourneys(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Minute)
	defer cancel()
	e := setupExtraction(t, ctx)
	e.runReports(3) // as many pages in a browser as in production

	for mail, role := range map[string]string{"forgetful": "user", "leaver": "user", "owner": "user", "keeper": "user",
		"reader": "user", "keyboard": "user", "operator": "admin"} {
		if _, err := e.auth.CreateUser(ctx, mail+"@example.com", userPassword, role); err != nil {
			t.Fatal(err)
		}
	}

	dashboardDir := filepath.Join(repoRoot(), "dashboard")
	fromDashboard := func(tag, dockerfile string) testcontainers.FromDockerfile {
		d := e.build("dashboard/Dockerfile", "")
		d.Context, d.Dockerfile, d.Tag = dashboardDir, dockerfile, tag
		return d
	}
	start := func(name string, req testcontainers.ContainerRequest, aliases ...string) testcontainers.Container {
		t.Helper()
		req.Networks = []string{e.public}
		req.NetworkAliases = map[string][]string{e.public: aliases}
		c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{ContainerRequest: req, Started: true})
		if c != nil {
			t.Cleanup(func() {
				if t.Failed() && name != "browser" {
					dumpLogs(t, context.Background(), name, c)
				}
				_ = c.Terminate(context.Background())
			})
		}
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return c
	}

	// The same image as in docker-compose.yml.
	start("mailpit", testcontainers.ContainerRequest{
		Image:        "axllent/mailpit:v1.35.1@sha256:1f1a10999bb1ff72519f4d2693b1e08d878dd90f3beeb6abb5ecf1889f960721",
		ExposedPorts: []string{"8025/tcp"}, WaitingFor: wait.ForHTTP("/readyz").WithPort("8025/tcp")}, "mail.test")
	start("collector", testcontainers.ContainerRequest{FromDockerfile: e.build("collector/Dockerfile", ""),
		Env:          map[string]string{"KAFKA_BROKERS": "kafka:9092"},
		ExposedPorts: []string{"8085/tcp"}, WaitingFor: wait.ForHTTP("/healthz").WithPort("8085/tcp")}, "collector.test")
	start("stream-processor", testcontainers.ContainerRequest{FromDockerfile: e.build("stream-processor/Dockerfile", ""),
		Env: map[string]string{"KAFKA_BROKERS": "kafka:9092", "REDIS_ENABLED": "false",
			"DATABASE_URL": inNetwork(e.roles[dbroles.Processor]) + "?sslmode=disable", "DATABASE_MIGRATE": "false"},
		ExposedPorts: []string{"8081/tcp"}, WaitingFor: wait.ForHTTP("/healthz").WithPort("8081/tcp")}, "stream-processor")
	api := start("analytics-api", testcontainers.ContainerRequest{FromDockerfile: e.build("analytics-api/Dockerfile", ""),
		Env: map[string]string{
			"DATABASE_URL":  inNetwork(e.roles[dbroles.API]) + "?sslmode=disable",
			"REDIS_ENABLED": "false", "KAFKA_BROKERS": "kafka:9092",
			"S3_ENDPOINT": "http://objectstore:7070", "S3_BUCKET": s3Bucket, "S3_ACCESS_KEY_ID": s3User, "S3_SECRET_ACCESS_KEY": s3Secret,
			"API_COOKIE_SECURE": "false", // plain http in this network
			"API_PUBLIC_URL":    "http://app.test:8080", "API_SMTP_ADDR": "mail.test:1025", "API_SMTP_TLS": "none",
			"API_AI_EMBED_URL":     "http://intelligence-worker:8086",
			"COLLECTOR_PUBLIC_URL": "http://collector.test:8084", "EGRESS_VISIT_PROXY_URL": "http://egress-proxy:3129",
			"SITE_CHECK_REFERENCE_URLS": "http://good.test/",
		},
		ExposedPorts: []string{"8082/tcp"}, WaitingFor: wait.ForHTTP("/health").WithPort("8082/tcp")}, "analytics-api")
	dashboard := start("dashboard", testcontainers.ContainerRequest{FromDockerfile: fromDashboard("dashboard", "Dockerfile"),
		ExposedPorts: []string{"8080/tcp"}, WaitingFor: wait.ForHTTP("/healthz").WithPort("8080/tcp")}, "app.test")

	br := start("browser", testcontainers.ContainerRequest{FromDockerfile: fromDashboard("browser", "e2e/Dockerfile"),
		Env:        map[string]string{"BASE_URL": "http://app.test:8080", "MAIL_URL": "http://mail.test:8025", "USER_PASSWORD": userPassword},
		WaitingFor: wait.ForExit().WithExitTimeout(15 * time.Minute)})
	logs, err := br.Logs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	out, _ := io.ReadAll(logs)
	t.Logf("%s", out)
	st, err := br.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.ExitCode == 0 {
		// P2-5: the journeys opened emailed links and searched; the logs have the addresses without the values.
		for name, c := range map[string]testcontainers.Container{"dashboard": dashboard, "analytics-api": api} {
			log := containerLog(t, ctx, c)
			if !strings.Contains(log, "/v1/search") {
				t.Errorf("%s: the search is not in the log", name)
			}
			for _, value := range []string{"token=", "readable text", "readable+text", "readable%20text"} {
				if strings.Contains(strings.ReplaceAll(log, "token=*", ""), value) {
					t.Errorf("%s: the log contains %q", name, value)
				}
			}
		}
		return
	}
	t.Errorf("the journeys failed (exit code %d)", st.ExitCode)
	// Screenshots and traces (npx playwright show-trace …/trace.zip), for `make test-browser` and CI.
	if file := os.Getenv("BROWSER_RESULTS"); file != "" {
		r, err := br.CopyFileFromContainer(ctx, "/results/results.tgz")
		if err != nil {
			t.Fatalf("results: %v", err)
		}
		defer r.Close()
		b, err := io.ReadAll(r)
		if err == nil {
			err = os.WriteFile(file, b, 0o600)
		}
		if err != nil {
			t.Fatalf("results: %v", err)
		}
	}
}
