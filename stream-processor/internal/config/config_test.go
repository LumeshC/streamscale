package config

import (
	"os"
	"testing"
	"time"

	"github.com/LumeshC/streamscale/pkg/ktopic"
)

func TestLoadDefaults(t *testing.T) {
	os.Unsetenv("KAFKA_BROKERS")
	os.Unsetenv("DATABASE_URL")
	os.Unsetenv("KAFKA_DLQ_TOPIC")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Topic != ktopic.DefaultName || c.Partitions != 3 {
		t.Fatalf("%+v", c)
	}
	if c.DLQTopic != ktopic.DefaultDLQName || c.DLQPartitions != 3 {
		t.Fatalf("dlq %+v", c)
	}
	if c.GroupID != "streamscale-processor" {
		t.Fatalf("group %s", c.GroupID)
	}
	if c.MaxRetries != 3 {
		t.Fatalf("retries %d", c.MaxRetries)
	}
	if !c.AnalyticsEnabled {
		t.Fatal("analytics should be enabled by default")
	}
	if c.AllowedLateness != 30*time.Second {
		t.Fatalf("lateness %v", c.AllowedLateness)
	}
}

func TestEventRetentionSettings(t *testing.T) {
	for _, tc := range []struct {
		days, interval string
		want           int
		ok             bool
	}{
		{"", "", 0, true}, {"0", "", 0, true}, {"2", "60", 2, true},
		{"1", "", 0, false}, {"-1", "", 0, false}, {"2d", "", 0, false}, {"2", "5", 0, false}, {"2", "x", 0, false},
	} {
		t.Setenv("EVENTS_RETENTION_DAYS", tc.days)
		t.Setenv("EVENTS_CLEANUP_INTERVAL_S", tc.interval)
		c, err := Load()
		if (err == nil) != tc.ok || c.EventsRetentionDays != tc.want {
			t.Errorf("days=%q interval=%q: got %d, %v", tc.days, tc.interval, c.EventsRetentionDays, err)
		}
	}
}

func TestMigrateOnly(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x")
	c, err := Load()
	if err != nil || c.MigrateOnly {
		t.Fatalf("default: %v %v", c.MigrateOnly, err)
	}
	t.Setenv("MIGRATE_ONLY", "true")
	if c, err = Load(); err != nil || !c.MigrateOnly {
		t.Fatalf("MIGRATE_ONLY=true: %v %v", c.MigrateOnly, err)
	}
}

func TestSiteVisitSettings(t *testing.T) {
	for _, tc := range []struct {
		days, months string
		ok           bool
	}{
		{"", "", true}, {"3", "4", true}, {"2", "", false}, {"91", "", false}, {"7d", "", false}, {"", "3", false}, {"", "x", false},
	} {
		t.Setenv("SITE_VISITS_RETENTION_DAYS", tc.days)
		t.Setenv("SITE_TOTALS_RETENTION_MONTHS", tc.months)
		c, err := Load()
		if (err == nil) != tc.ok || tc.days == "" && tc.months == "" && (c.VisitsDays != 7 || c.VisitsMonths != 13) {
			t.Errorf("days=%q months=%q: %d, %d, %v", tc.days, tc.months, c.VisitsDays, c.VisitsMonths, err)
		}
	}
}

// P0-3: the setup step gets the services' role addresses; a service that does not migrate must not get them.
func TestDatabaseRoleSettings(t *testing.T) {
	c, err := Load()
	if err != nil || !c.Migrate || len(c.RoleURLs) != 0 {
		t.Fatalf("defaults: %+v %v", c, err)
	}
	t.Setenv("DB_ROLE_API_URL", "postgres://ss_api:0123456789abcdef0123@db/streamscale")
	t.Setenv("DB_ROLE_BACKUP_URL", "postgres://ss_backup:0123456789abcdef0123@db/streamscale")
	c, err = Load()
	if err != nil || len(c.RoleURLs) != 2 || c.RoleURLs["api"] == "" || c.RoleURLs["backup"] == "" {
		t.Fatalf("roles: %v %v", c.RoleURLs, err)
	}
	t.Setenv("DATABASE_MIGRATE", "false")
	if _, err := Load(); err == nil {
		t.Error("role addresses accepted without migrating")
	}
	t.Setenv("DB_ROLE_API_URL", "")
	t.Setenv("DB_ROLE_BACKUP_URL", "")
	if c, err := Load(); err != nil || c.Migrate {
		t.Errorf("no migration: %+v %v", c.Migrate, err)
	}
	t.Setenv("MIGRATE_ONLY", "true")
	if _, err := Load(); err == nil {
		t.Error("MIGRATE_ONLY accepted without migrating")
	}
}
