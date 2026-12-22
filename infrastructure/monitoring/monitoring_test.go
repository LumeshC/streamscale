// Package monitoring holds tests for the Phase 11.2 monitoring configuration: the Grafana
// dashboards and Prometheus alert rules must only use metrics that exist.
package monitoring

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// exporterMetrics were checked against the running exporters (postgres-exporter v0.16.0,
// redis_exporter v1.66.0, kafka-exporter v1.8.0, Prometheus v2.55.1) on 2026-12-09.
var exporterMetrics = map[string]bool{
	"up": true, "pg_up": true, "pg_stat_activity_count": true, "pg_settings_max_connections": true,
	"pg_stat_database_xact_commit": true, "pg_stat_database_xact_rollback": true,
	"pg_stat_database_deadlocks": true, "pg_database_size_bytes": true,
	"redis_up": true, "redis_memory_used_bytes": true, "redis_connected_clients": true,
	"redis_commands_processed_total": true, "redis_commands_duration_seconds_total": true,
	"redis_commands_total": true, "redis_keyspace_hits_total": true, "redis_keyspace_misses_total": true,
	"kafka_brokers": true, "kafka_topic_partition_current_offset": true, "kafka_topic_partition_oldest_offset": true,
	"kafka_consumergroup_lag": true, "kafka_consumergroup_current_offset": true,
	"prometheus_tsdb_storage_blocks_bytes": true,
	// postgres-exporter v0.21.1, checked against a running exporter on 2026-12-22 (P1-2).
	"pg_stat_archiver_failed_count": true, "pg_stat_archiver_archived_count": true,
	// Client-library collectors (Go and Python services).
	"process_cpu_seconds_total": true, "process_resident_memory_bytes": true, "process_start_time_seconds": true,
	"process_open_fds": true, "go_goroutines": true,
	"ALERTS": true, // Prometheus' own series of firing and pending alerts
}

var (
	metricToken = regexp.MustCompile(`\b(slo:[a-z0-9_:]+|streamscale_[a-z0-9_]+|kafka_[a-z_]+|pg_[a-z_]+|redis_[a-z_]+|process_[a-z_]+|go_[a-z_]+|prometheus_[a-z_]+|up|ALERTS)\b`)
	braces      = regexp.MustCompile(`\{[^}]*\}`)
	byClause    = regexp.MustCompile(`\b(by|without|on|ignoring)\s*\([^)]*\)`)
)

func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// sourceText is every Go and Python source file of the services, where metric names are defined.
func sourceText(t *testing.T) string {
	t.Helper()
	var b strings.Builder
	root := repoRoot(t)
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "node_modules", ".git", "infrastructure", "docs", "dashboard", "testdata", "e2e":
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(p, "_test.go") || strings.Contains(p, "/tests/") {
			return nil
		}
		if strings.HasSuffix(p, ".go") || strings.HasSuffix(p, ".py") {
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			b.Write(data)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// metricsIn returns the metric names an expression uses (label names and values excluded).
func metricsIn(expr string) []string {
	e := braces.ReplaceAllString(expr, "")
	e = byClause.ReplaceAllString(e, "")
	e = regexp.MustCompile(`"[^"]*"`).ReplaceAllString(e, "")
	return metricToken.FindAllString(e, -1)
}

// defined reports whether a streamscale metric is defined in the sources: its name without
// the "streamscale_" prefix (Go: Namespace + Name) or with it (Python f-strings use NS).
func defined(src, name string) bool {
	base := strings.TrimPrefix(name, "streamscale_")
	for _, suf := range []string{"_bucket", "_sum", "_count"} {
		if strings.HasSuffix(base, suf) && !strings.Contains(src, `"`+base+`"`) {
			base = strings.TrimSuffix(base, suf)
			break
		}
	}
	for _, q := range []string{`"` + base + `"`, `_` + base + `"`, `"` + name + `"`, `"` + base + `",`} {
		if strings.Contains(src, q) {
			return true
		}
	}
	// Python: f"{NS}_<base>"
	return strings.Contains(src, `{NS}_`+base+`"`)
}

type dashboard struct {
	UID    string  `json:"uid"`
	Title  string  `json:"title"`
	Panels []panel `json:"panels"`
}

type panel struct {
	Type       string `json:"type"`
	Title      string `json:"title"`
	ID         int    `json:"id"`
	Datasource *struct {
		UID string `json:"uid"`
	} `json:"datasource"`
	GridPos struct{ X, Y, W, H int } `json:"gridPos"`
	Targets []struct {
		Expr  string `json:"expr"`
		RefID string `json:"refId"`
	} `json:"targets"`
}

func TestDashboards(t *testing.T) {
	src := sourceText(t)
	files, err := filepath.Glob("grafana/dashboards/*.json")
	if err != nil || len(files) != 10 {
		t.Fatalf("want 10 dashboards, got %d (%v)", len(files), err)
	}
	recorded := recordedSeries(t)
	uids := map[string]string{}
	used := map[string]bool{}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var d dashboard
		if err := json.Unmarshal(raw, &d); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if d.UID == "" || d.Title == "" || uids[d.UID] != "" {
			t.Errorf("%s: missing or duplicate uid/title %q", f, d.UID)
		}
		uids[d.UID] = f
		ids := map[int]bool{}
		for _, p := range d.Panels {
			if ids[p.ID] {
				t.Errorf("%s: duplicate panel id %d", f, p.ID)
			}
			ids[p.ID] = true
			if p.GridPos.X+p.GridPos.W > 24 || p.GridPos.W <= 0 || p.GridPos.H <= 0 {
				t.Errorf("%s/%s: bad gridPos %+v", f, p.Title, p.GridPos)
			}
			if p.Type == "row" {
				continue
			}
			if p.Datasource == nil || p.Datasource.UID != "prometheus" {
				t.Errorf("%s/%s: datasource must be the provisioned Prometheus", f, p.Title)
			}
			if len(p.Targets) == 0 {
				t.Errorf("%s/%s: no queries", f, p.Title)
			}
			for _, tg := range p.Targets {
				names := metricsIn(tg.Expr)
				if len(names) == 0 {
					t.Errorf("%s/%s: query uses no known metric: %s", f, p.Title, tg.Expr)
				}
				for _, n := range names {
					used[n] = true
					if strings.HasPrefix(n, "slo:") {
						if !recorded[n] {
							t.Errorf("%s/%s: %s is not recorded in prometheus/slo.yml", f, p.Title, n)
						}
					} else if strings.HasPrefix(n, "streamscale_") {
						if !defined(src, n) {
							t.Errorf("%s/%s: metric %s is not defined by any service", f, p.Title, n)
						}
					} else if !exporterMetrics[n] {
						t.Errorf("%s/%s: metric %s is not a verified exporter metric", f, p.Title, n)
					}
				}
			}
		}
	}
	// The dashboards cover both pipelines and every dependency.
	for _, must := range []string{"streamscale_events_processed_total", "streamscale_extraction_attempts_total",
		"streamscale_extraction_duration_seconds_bucket", "kafka_consumergroup_lag", "pg_stat_activity_count",
		"redis_up", "streamscale_dead_letters", "process_resident_memory_bytes", "streamscale_render_total", "streamscale_collector_requests_total"} {
		if !used[must] {
			t.Errorf("no dashboard shows %s", must)
		}
	}
}

func TestAlertRules(t *testing.T) {
	src := sourceText(t)
	raw, err := os.ReadFile("prometheus/alerts.yml")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Groups []struct {
			Rules []struct {
				Alert       string            `yaml:"alert"`
				Expr        string            `yaml:"expr"`
				Labels      map[string]string `yaml:"labels"`
				Annotations map[string]string `yaml:"annotations"`
			} `yaml:"rules"`
		} `yaml:"groups"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	docs, err := os.ReadFile(filepath.Join(repoRoot(t), "docs", "phase-11.md"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, g := range doc.Groups {
		for _, r := range g.Rules {
			names = append(names, r.Alert)
			if s := r.Labels["severity"]; s != "warning" && s != "critical" {
				t.Errorf("%s: severity %q", r.Alert, s)
			}
			if r.Annotations["summary"] == "" {
				t.Errorf("%s: no summary", r.Alert)
			}
			rb := r.Annotations["runbook"]
			anchor := strings.TrimPrefix(rb, "docs/phase-11.md#")
			if anchor == rb || !strings.Contains(strings.ToLower(string(docs)), "### "+anchor) {
				t.Errorf("%s: runbook %q has no section in docs/phase-11.md", r.Alert, rb)
			}
			for _, n := range metricsIn(r.Expr) {
				if strings.HasPrefix(n, "streamscale_") {
					if !defined(src, n) {
						t.Errorf("%s: metric %s is not defined by any service", r.Alert, n)
					}
				} else if !exporterMetrics[n] {
					t.Errorf("%s: metric %s is not a verified exporter metric", r.Alert, n)
				}
			}
		}
	}
	sort.Strings(names)
	want := []string{"AnalyticsWindowsFailing", "ApiErrorRateHigh", "BrowserFailuresHigh", "CountryDatabaseOld", "DatabaseConnectionsExhausted", "DatabasePoolSaturated", "DeadLettersGrowing", "EventProcessorStalled", "EventRetentionFailing", "EventsDeadLettered", "EventsWaitingForDatabase", "ExtractionFailureRateHigh", "ExtractionRetryRateHigh", "ExtractionWorkerRetrying", "ExtractionWorkerStalled", "KafkaConsumerLagCritical", "KafkaConsumerLagHigh", "MonitoringStorageNearLimit", "PostgresWALArchiveFailing", "RedisDown", "RedisSlow", "ServiceDown", "ServiceRestarting", "SiteChecksStopped", "SiteReportsFailing", "VisitTotalsFailing", "VisitsFlood", "VisitsLost", "VisitsRefused", "VisitsWaiting"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("alerts %v", names)
	}
}

func TestMetricsInIgnoresLabels(t *testing.T) {
	got := metricsIn(`sum by (consumergroup) (kafka_consumergroup_lag{topic="up"}) / on (job) up`)
	if strings.Join(got, ",") != "kafka_consumergroup_lag,up" {
		t.Fatal(got)
	}
}

// TestSLORules (P1-2): every objective's rules use metrics a service defines, and every burn-rate alert has a
// severity, a summary and a runbook section in the operations guide.
func TestSLORules(t *testing.T) {
	src := sourceText(t)
	raw, err := os.ReadFile("prometheus/slo.yml")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Groups []struct {
			Rules []struct {
				Record      string            `yaml:"record"`
				Alert       string            `yaml:"alert"`
				Expr        string            `yaml:"expr"`
				Labels      map[string]string `yaml:"labels"`
				Annotations map[string]string `yaml:"annotations"`
			} `yaml:"rules"`
		} `yaml:"groups"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	guide, err := os.ReadFile(filepath.Join(repoRoot(t), "docs", "guides", "operations.md"))
	if err != nil {
		t.Fatal(err)
	}
	anchors := map[string]bool{}
	for _, line := range strings.Split(string(guide), "\n") {
		if h, ok := strings.CutPrefix(line, "#### "); ok {
			anchors[strings.ReplaceAll(strings.ToLower(strings.TrimSpace(h)), " ", "-")] = true
		}
	}
	slos := map[string]bool{}
	var alerts []string
	for _, g := range doc.Groups {
		for _, r := range g.Rules {
			slos[r.Labels["slo"]] = true
			for _, n := range metricsIn(r.Expr) {
				switch {
				case strings.Contains(n, ":"): // a recorded series of this file
				case strings.HasPrefix(n, "streamscale_"):
					if !defined(src, n) {
						t.Errorf("%s%s: metric %s is not defined by any service", r.Record, r.Alert, n)
					}
				case n != "vector":
					t.Errorf("%s%s: metric %s is not a StreamScale metric", r.Record, r.Alert, n)
				}
			}
			if r.Alert == "" {
				continue
			}
			alerts = append(alerts, r.Alert)
			if s := r.Labels["severity"]; s != "warning" && s != "critical" {
				t.Errorf("%s: severity %q", r.Alert, s)
			}
			if r.Annotations["summary"] == "" || r.Annotations["description"] == "" {
				t.Errorf("%s: no summary or description", r.Alert)
			}
			anchor := strings.TrimPrefix(r.Annotations["runbook"], "docs/guides/operations.md#")
			if !anchors[anchor] {
				t.Errorf("%s: runbook %q has no #### section in docs/guides/operations.md", r.Alert, r.Annotations["runbook"])
			}
		}
	}
	for _, s := range []string{"api-availability", "api-latency", "report-completion", "check-freshness", "guide-answer"} {
		if !slos[s] {
			t.Errorf("no rules for objective %s", s)
		}
	}
	if len(alerts) != 13 {
		t.Errorf("%d burn-rate alerts: %v", len(alerts), alerts)
	}
}

// recordedSeries are the series prometheus/slo.yml records (P1-2).
func recordedSeries(t *testing.T) map[string]bool {
	t.Helper()
	raw, err := os.ReadFile("prometheus/slo.yml")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^\s*- record: (\S+)`).FindAllStringSubmatch(string(raw), -1) {
		out[m[1]] = true
	}
	if len(out) == 0 {
		t.Fatal("slo.yml records nothing")
	}
	return out
}
