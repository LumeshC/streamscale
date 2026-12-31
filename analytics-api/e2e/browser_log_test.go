// P2-5: the log of the dashboard's nginx, which is in front of the API, has no query values either. Emailed links carry
// their secret in the query. TestBrowserLog needs only the dashboard's image; `make test-browser`.
package e2e_test

import (
	"context"
	"io"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/client"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

func containerLog(t *testing.T, ctx context.Context, c testcontainers.Container) string {
	t.Helper()
	r, err := c.Logs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestBrowserLog(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{Started: true,
		ContainerRequest: testcontainers.ContainerRequest{
			FromDockerfile: testcontainers.FromDockerfile{Context: filepath.Join(repoRoot(), "dashboard"),
				Repo: "streamscale-e2e", Tag: "dashboard", KeepImage: true,
				BuildOptionsModifier: func(o *client.ImageBuildOptions) { o.Labels = map[string]string{"streamscale.e2e": "true"} }},
			Env:          map[string]string{"DASHBOARD_API_URL": "http://127.0.0.1:9"}, // nobody answers: nginx has errors to report
			ExposedPorts: []string{"8080/tcp"}, WaitingFor: wait.ForHTTP("/healthz").WithPort("8080/tcp")}})
	if c != nil {
		t.Cleanup(func() { _ = c.Terminate(context.Background()) })
	}
	if err != nil {
		t.Fatal(err)
	}
	base, err := c.PortEndpoint(ctx, "8080/tcp", "http")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []struct {
		path, referer string
		status        int
	}{
		{"/api/v1/search?q=private-words&limit=5", "", http.StatusBadGateway},
		{"/reset?token=private-token", "", http.StatusOK},
		{"/websites", "https://mail.example/read?message=private-message", http.StatusOK},
		{"/assets/missing.js?v=private-asset", "", http.StatusNotFound},
	} {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+r.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if r.referer != "" {
			req.Header.Set("Referer", r.referer)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != r.status {
			t.Errorf("%s: status %d, want %d", r.path, resp.StatusCode, r.status)
		}
	}
	// The lines are written after the answers.
	var log string
	for range 20 {
		if log = containerLog(t, ctx, c); strings.Contains(log, "/assets/missing.js") {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if strings.Contains(log, "private") {
		t.Errorf("a query value is in the log:\n%s", log)
	}
	// What an operator needs is still there: address, status, and that the API was not reached.
	for _, want := range []string{
		`"GET /api/v1/search HTTP/1\.1" 502 .* upstream_status=502 upstream_time=[0-9.]+`,
		`"GET /reset HTTP/1\.1" 200 `,
		`"GET /websites HTTP/1\.1" 200 \d+ "https://mail\.example/read" `,
		`"GET /assets/missing\.js HTTP/1\.1" 404 `,
	} {
		if !regexp.MustCompile(want).MatchString(log) {
			t.Errorf("no line like %s in:\n%s", want, log)
		}
	}
}
