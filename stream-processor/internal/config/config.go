package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/LumeshC/streamscale/pkg/envcfg"
	"github.com/LumeshC/streamscale/pkg/ktopic"
	"github.com/LumeshC/streamscale/pkg/visit"
	"github.com/LumeshC/streamscale/stream-processor/internal/realtime"
)

type Config struct {
	Brokers       []string
	Topic         string
	Partitions    int
	DLQTopic      string
	DLQPartitions int
	GroupID       string
	DatabaseURL   string
	// MigrateOnly applies the migrations and exits: the Kubernetes migration job (Phase 12.3).
	MigrateOnly bool
	// Migrate applies the migrations at start (DATABASE_MIGRATE, default true). With one role per service (P0-3) the
	// processor's own role cannot change the schema: the setup job migrates and the processor waits for it.
	Migrate bool
	// RoleURLs are the database addresses of the services' own roles (DB_ROLE_<PURPOSE>_URL), which the migration
	// step creates and grants (P0-3). Only the setup job is given them.
	RoleURLs         map[string]string
	HTTPAddr         string
	MaxRetries       int
	RetryBase        time.Duration
	RetryMax         time.Duration
	AllowedLateness  time.Duration
	AnalyticsEnabled bool
	RedisEnabled     bool
	Redis            realtime.Config
	// EventsRetentionDays deletes events and processing records after this many days (0 = keep).
	EventsRetentionDays   int
	EventsCleanupInterval time.Duration

	// Phase 14: visits of websites.
	VisitsTopic, VisitsDLQTopic, VisitsGroupID string
	VisitsDays                                 int // single visits are kept this many days, today included
	VisitsMonths                               int // daily totals are kept this many months
	VisitsPerDay                               int // stored per website and day; 0: no limit
}

// MinEventsRetentionDays keeps stored events longer than Kafka can redeliver them (Compose
// keeps the events topic for 1 day when retention is on): a redelivered event whose row was
// already deleted would be stored and counted again.
const MinEventsRetentionDays = 2

// strictInt is for settings that delete data: a typo must stop the start, not fall back.
func strictInt(key string, def int) (int, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("%s must be a whole number", key)
	}
	return n, nil
}

func ms(key string, def time.Duration) time.Duration {
	return time.Duration(envcfg.Int(key, int(def/time.Millisecond))) * time.Millisecond
}

func secs(key string, def time.Duration) time.Duration {
	return time.Duration(envcfg.Int(key, int(def/time.Second))) * time.Second
}

func loadRedis() realtime.Config {
	d := realtime.DefaultConfig()
	return realtime.Config{
		Addr:             envcfg.String("REDIS_ADDR", d.Addr),
		Password:         envcfg.String("REDIS_PASSWORD", ""),
		DB:               envcfg.Int("REDIS_DB", 0),
		PoolSize:         envcfg.Int("REDIS_POOL_SIZE", d.PoolSize),
		MinIdleConns:     envcfg.Int("REDIS_MIN_IDLE_CONNS", d.MinIdleConns),
		PoolTimeout:      ms("REDIS_POOL_TIMEOUT_MS", d.PoolTimeout),
		ConnMaxIdleTime:  d.ConnMaxIdleTime,
		DialTimeout:      ms("REDIS_DIAL_TIMEOUT_MS", d.DialTimeout),
		ReadTimeout:      ms("REDIS_READ_TIMEOUT_MS", d.ReadTimeout),
		WriteTimeout:     ms("REDIS_WRITE_TIMEOUT_MS", d.WriteTimeout),
		OpTimeout:        ms("REDIS_OP_TIMEOUT_MS", d.OpTimeout),
		MaxRetries:       envcfg.Int("REDIS_MAX_RETRIES", d.MaxRetries),
		MinRetryBackoff:  d.MinRetryBackoff,
		MaxRetryBackoff:  d.MaxRetryBackoff,
		BreakerThreshold: envcfg.Int("REDIS_BREAKER_THRESHOLD", d.BreakerThreshold),
		BreakerCooldown:  ms("REDIS_BREAKER_COOLDOWN_MS", d.BreakerCooldown),
		BucketRetention:  secs("REALTIME_BUCKET_RETENTION_S", d.BucketRetention),
		ActiveWindow:     secs("REALTIME_ACTIVE_WINDOW_S", d.ActiveWindow),
		UserStateTTL:     secs("REALTIME_USER_STATE_TTL_S", d.UserStateTTL),
		DedupTTL:         secs("REALTIME_DEDUP_TTL_S", d.DedupTTL),
		UserRateLimit:    envcfg.Int("REALTIME_USER_RATE_LIMIT", d.UserRateLimit),
		RateWindow:       secs("REALTIME_RATE_WINDOW_S", d.RateWindow),
	}
}

func Load() (Config, error) {
	c := Config{
		Brokers:          envcfg.CSV("KAFKA_BROKERS", "localhost:9092"),
		Topic:            envcfg.String("KAFKA_TOPIC", ktopic.DefaultName),
		Partitions:       envcfg.Int("KAFKA_PARTITIONS", ktopic.DefaultPartitions),
		DLQTopic:         envcfg.String("KAFKA_DLQ_TOPIC", ktopic.DefaultDLQName),
		DLQPartitions:    envcfg.Int("KAFKA_DLQ_PARTITIONS", ktopic.DefaultDLQPartitions),
		GroupID:          envcfg.String("KAFKA_GROUP_ID", "streamscale-processor"),
		DatabaseURL:      envcfg.String("DATABASE_URL", "postgres://streamscale:streamscale@localhost:5432/streamscale?sslmode=disable"),
		HTTPAddr:         envcfg.String("HTTP_ADDR", ":8081"),
		MaxRetries:       envcfg.Int("PROCESSOR_MAX_RETRIES", 3),
		RetryBase:        time.Duration(envcfg.Int("PROCESSOR_RETRY_BASE_MS", 100)) * time.Millisecond,
		RetryMax:         time.Duration(envcfg.Int("PROCESSOR_RETRY_MAX_MS", 2000)) * time.Millisecond,
		AllowedLateness:  time.Duration(envcfg.Int("ANALYTICS_ALLOWED_LATENESS_MS", 30000)) * time.Millisecond,
		AnalyticsEnabled: envcfg.String("ANALYTICS_ENABLED", "true") != "false",
		RedisEnabled:     envcfg.String("REDIS_ENABLED", "true") != "false",
		Redis:            loadRedis(),
		MigrateOnly:      envcfg.String("MIGRATE_ONLY", "false") == "true",
		Migrate:          envcfg.String("DATABASE_MIGRATE", "true") != "false",
		RoleURLs:         roleURLs(),
		VisitsTopic:      envcfg.String("SITE_VISITS_TOPIC", visit.Topic),
		VisitsDLQTopic:   envcfg.String("SITE_VISITS_DLQ_TOPIC", visit.DLQTopic),
		VisitsGroupID:    envcfg.String("SITE_VISITS_GROUP_ID", "streamscale-visits"),
	}
	if len(c.Brokers) == 0 {
		return Config{}, fmt.Errorf("KAFKA_BROKERS is required")
	}
	if c.DatabaseURL == "" {
		return Config{}, fmt.Errorf("DATABASE_URL is required")
	}
	if c.MigrateOnly && !c.Migrate {
		return Config{}, fmt.Errorf("MIGRATE_ONLY needs DATABASE_MIGRATE")
	}
	if len(c.RoleURLs) > 0 && !c.Migrate {
		return Config{}, fmt.Errorf("DB_ROLE_*_URL are for the migration step (DATABASE_MIGRATE=true)")
	}
	days, err := strictInt("EVENTS_RETENTION_DAYS", 0)
	if err != nil {
		return Config{}, err
	}
	if days != 0 && days < MinEventsRetentionDays {
		return Config{}, fmt.Errorf("EVENTS_RETENTION_DAYS must be 0 (keep) or >= %d", MinEventsRetentionDays)
	}
	interval, err := strictInt("EVENTS_CLEANUP_INTERVAL_S", 3600)
	if err != nil {
		return Config{}, err
	}
	if interval < 60 || interval > 86400 {
		return Config{}, fmt.Errorf("EVENTS_CLEANUP_INTERVAL_S must be 60..86400")
	}
	c.EventsRetentionDays, c.EventsCleanupInterval = days, time.Duration(interval)*time.Second
	if c.VisitsDays, err = strictInt("SITE_VISITS_RETENTION_DAYS", 7); err != nil {
		return Config{}, err
	}
	if c.VisitsDays < 3 || c.VisitsDays > 90 {
		return Config{}, fmt.Errorf("SITE_VISITS_RETENTION_DAYS must be 3..90")
	}
	if c.VisitsMonths, err = strictInt("SITE_TOTALS_RETENTION_MONTHS", 13); err != nil {
		return Config{}, err
	}
	if c.VisitsMonths < 4 || c.VisitsMonths > 120 {
		return Config{}, fmt.Errorf("SITE_TOTALS_RETENTION_MONTHS must be 4..120")
	}
	if c.VisitsPerDay, err = strictInt("SITE_VISITS_PER_DAY", 500_000); err != nil {
		return Config{}, err
	}
	if c.VisitsPerDay < 0 || c.VisitsPerDay > 100_000_000 {
		return Config{}, fmt.Errorf("SITE_VISITS_PER_DAY must be 0..100000000 (0 = no limit)")
	}
	if c.MaxRetries < 1 {
		c.MaxRetries = 1
	}
	return c, nil
}

// roleURLs reads DB_ROLE_PROCESSOR_URL, DB_ROLE_API_URL … (P0-3); unset ones are left out.
func roleURLs() map[string]string {
	out := map[string]string{}
	for _, p := range []string{"processor", "api", "worker", "intelligence", "backup", "monitor"} {
		if v := os.Getenv("DB_ROLE_" + strings.ToUpper(p) + "_URL"); v != "" {
			out[p] = v
		}
	}
	return out
}
