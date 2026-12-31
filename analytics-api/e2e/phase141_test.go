// Phase 14.1 end-to-end: a real browser visits a website that carries the collector's line. What
// reaches Kafka is compared with what the visitor did, and searched for what must not be there.
package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LumeshC/streamscale/collector/countrytest"
	"github.com/LumeshC/streamscale/pkg/visit"
	"github.com/segmentio/kafka-go"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// visitMessages returns every message of the topic so far, by partition order.
func visitMessages(t *testing.T, ctx context.Context, brokers []string) (raw []string, events []visit.Event) {
	t.Helper()
	for p := range visit.Partitions {
		r := kafka.NewReader(kafka.ReaderConfig{Brokers: brokers, Topic: visit.Topic, Partition: p, MaxWait: 200 * time.Millisecond})
		for {
			rctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			m, err := r.ReadMessage(rctx)
			cancel()
			if errors.Is(err, context.DeadlineExceeded) {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			var e visit.Event
			if err := json.Unmarshal(m.Value, &e); err != nil || string(m.Key) != e.Key {
				t.Errorf("message %s with key %s: %v", m.Value, m.Key, err)
			}
			raw, events = append(raw, string(m.Value)), append(events, e)
		}
		_ = r.Close()
	}
	return raw, events
}

func phase141Subtests(t *testing.T, ctx context.Context, e *xenv) {
	for _, n := range []string{"vera", "victor"} {
		if _, err := e.auth.CreateUser(ctx, n+"@example.com", userPassword, "user"); err != nil {
			t.Fatal(err)
		}
	}
	vera, victor := e.login(t, "vera@example.com"), e.login(t, "victor@example.com")

	t.Run("phase 14.1: settings and installation of a website", func(t *testing.T) {
		site := vera.addSite(t, "http://other.test/")
		path := "/v1/sites/" + site
		install := func() map[string]any {
			code, m := vera.json(t, "GET", path+"/installation", nil)
			if code != 200 {
				t.Fatalf("installation: %d %v", code, m)
			}
			return m
		}
		before := install()
		key, _ := before["key"].(string)
		if !visit.ValidKey(key) || before["snippet"] != fmt.Sprintf(`<script defer src="http://collector.test:8084/s.js" data-site="%s"></script>`, key) ||
			before["tracking"] != true || before["last_visit_at"] != nil {
			t.Errorf("installation %v", before)
		}
		if code, m := vera.json(t, "PATCH", path, map[string]any{"time_zone": "Asia/Kolkata", "tracking": false, "name": " Mine "}); code != 200 ||
			m["time_zone"] != "Asia/Kolkata" || m["tracking"] != false || m["name"] != "Mine" {
			t.Errorf("change: %d %v", code, m)
		}
		if install()["key"] != key {
			t.Error("a change of other settings replaced the key")
		}
		if code, _ := vera.json(t, "PATCH", path, map[string]any{"new_key": true}); code != 200 {
			t.Errorf("new key: %d", code)
		}
		if k := install()["key"]; k == key || !visit.ValidKey(k.(string)) {
			t.Errorf("new key %v", k)
		}
		for _, bad := range []map[string]any{{}, {"time_zone": "Local"}, {"time_zone": "Mars/Olympus"}, {"time_zone": ""}, {"name": " "},
			{"tracking_key": key}, {"tracking": "yes"}} {
			if code, m := vera.json(t, "PATCH", path, bad); code != 400 {
				t.Errorf("%v: %d %v", bad, code, m)
			}
		}
		if code, _ := victor.json(t, "PATCH", path, map[string]any{"tracking": true}); code != 404 {
			t.Errorf("another user changed the website: %d", code)
		}
		if code, _ := victor.json(t, "GET", path+"/installation", nil); code != 404 {
			t.Errorf("another user sees the installation: %d", code)
		}
	})

	t.Run("phase 14.1: what a real browser does is what arrives", func(t *testing.T) {
		root := repoRoot()
		_, inst := vera.json(t, "GET", "/v1/sites/"+vera.addSite(t, "http://visits.test/")+"/installation", nil)
		key := inst["key"].(string)
		req, _ := http.NewRequestWithContext(ctx, "PUT", e.fixURL+"/", strings.NewReader(inst["call_snippet"].(string)+inst["snippet"].(string)))
		req.Host = "visits.test"
		if res, err := http.DefaultClient.Do(req); err != nil || res.StatusCode != 200 {
			t.Fatalf("fixture: %v %v", res, err)
		}

		col, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
			ContainerRequest: testcontainers.ContainerRequest{
				FromDockerfile: e.build("collector/Dockerfile", ""),
				Files: []testcontainers.ContainerFile{{ContainerFilePath: "/geo.mmdb", FileMode: 0o444,
					Reader: bytes.NewReader(countrytest.File(map[string]string{"172.16.0.0/12": "IN", "192.168.0.0/16": "IN", "10.0.0.0/8": "IN"}))}},
				Env: map[string]string{"KAFKA_BROKERS": "kafka:9092", "COLLECTOR_COUNTRY_DB": "/geo.mmdb",
					"COLLECTOR_SPIKE_VISITS": "12"}, // all 12 visits below come from one network; phase 14.2 looks for the notice
				Networks:       []string{e.public},
				NetworkAliases: map[string][]string{e.public: {"collector.test"}},
				ExposedPorts:   []string{"8085/tcp"},
				WaitingFor:     wait.ForHTTP("/healthz").WithPort("8085/tcp"),
			}, Started: true})
		if err != nil {
			t.Fatalf("collector: %v", err)
		}
		defer func() { _ = col.Terminate(context.Background()) }()

		br, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
			ContainerRequest: testcontainers.ContainerRequest{
				FromDockerfile: e.build("extraction-renderer/Dockerfile", "runtime"), // has Playwright and Chromium
				Entrypoint:     []string{"python3", "/visits.py"},
				Files: []testcontainers.ContainerFile{{ContainerFilePath: "/visits.py", FileMode: 0o444,
					HostFilePath: filepath.Join(root, "analytics-api/e2e/testdata/browser_visits.py")}},
				Networks:   []string{e.public},
				WaitingFor: wait.ForExit().WithExitTimeout(2 * time.Minute),
			}, Started: true})
		if br != nil {
			defer func() { _ = br.Terminate(context.Background()) }()
		}
		if err != nil {
			t.Fatalf("browser: %v", err)
		}
		logs, err := br.Logs(ctx)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(logs)
		var seen struct {
			Errors  []string `json:"errors"`
			Heading string   `json:"unreachable_heading"`
			Cookies map[string][]struct {
				Name, Value, Domain, SameSite string
			} `json:"cookies"`
		}
		i := bytes.IndexByte(b, '{')
		if i < 0 || json.Unmarshal(bytes.TrimSpace(b[i:]), &seen) != nil {
			t.Fatalf("browser said: %s", b)
		}
		if len(seen.Errors) > 0 || seen.Heading != "Visits" {
			t.Errorf("errors on the website: %v, heading %q", seen.Errors, seen.Heading)
		}
		for when, want := range map[string]int{"agrees before": 0, "agrees after": 1, "agrees withdrawn": 0, "granted after": 1, "opted-out after": 0} {
			if c, ok := seen.Cookies[when]; !ok || len(c) != want {
				t.Errorf("cookies %s: %v, want %d", when, c, want)
			}
		}
		if t.Failed() {
			t.FailNow()
		}
		agreed, granted := seen.Cookies["agrees after"][0], seen.Cookies["granted after"][0]
		if agreed.Name != "_streamscale" || agreed.Domain != "visits.test" || agreed.SameSite != "Lax" || !visit.ValidKey(agreed.Value) {
			t.Errorf("cookie %+v", agreed)
		}

		names := map[string]string{"": "", visit.VisitorHash(key, agreed.Value): "agreed", visit.VisitorHash(key, granted.Value): "granted"}
		raw, events := visitMessages(t, ctx, e.brokers)
		var got []string
		for _, v := range events {
			who, known := names[v.Visitor]
			if !known {
				t.Errorf("unknown visitor in %+v", v)
			}
			if v.Version != 1 || v.Key != key || v.Host != "visits.test" || v.Country != "IN" || v.ID == "" || time.Since(v.Time) > 5*time.Minute {
				t.Errorf("event %+v", v)
			}
			got = append(got, strings.Join([]string{v.Type, v.Path, v.Action, v.Referrer, v.Source, v.Medium, v.Device, v.Browser, who}, "|"))
		}
		want := []string{ // type, path, action, referrer, source, medium, device, browser, visitor
			"pageview|/||search.test|news|email|desktop|Chrome|",
			"pageview|/app/one|||||desktop|Chrome|",
			"action|/app/one|signed-up||||desktop|Chrome|",
			"consent|/app/one|||||desktop|Chrome|agreed",
			"pageview|/about|||||desktop|Chrome|agreed",
			"action|/about|early /about||||desktop|Chrome|agreed",
			"pageview|/last|||||desktop|Chrome|",
			"action|/last|early /last||||desktop|Chrome|",
			"pageview|/granted|||||desktop|Chrome|granted",
			"action|/granted|early /granted||||desktop|Chrome|granted",
			"pageview|/no-referrer|||||mobile|Safari|",
			"action|/no-referrer|early /no-referrer||||mobile|Safari|",
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}

		clog, err := col.Logs(ctx)
		if err != nil {
			t.Fatal(err)
		}
		lb, _ := io.ReadAll(clog)
		for what, text := range map[string]string{"Kafka": strings.Join(raw, "\n"), "the collector's log": string(lb)} {
			for _, never := range []string{"secret", "token", agreed.Value, granted.Value, "Mozilla", "172.", "192.168."} {
				if strings.Contains(text, never) {
					t.Errorf("%s contains %q", what, never)
				}
			}
		}
	})
}
