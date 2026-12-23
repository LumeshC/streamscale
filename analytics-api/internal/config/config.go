// Package config loads analytics-api settings from environment variables.
package config

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/LumeshC/streamscale/pkg/envcfg"
)

type Config struct {
	HTTPAddr string
	// OpsAddr serves /metrics, /healthz and /readyz for operators (Phase 11). It is never
	// published: the public port's /metrics/* routes are business data.
	OpsAddr string
	// Role (P1-1, API_ROLE): "serve" answers requests and starts no background loops; "background" runs the
	// loops (reports, website checks, the extraction sweeper, clean-ups, the dead-letter recorder) and opens
	// only the ops port; "all", the default, does both in one process (Compose).
	Role string

	DatabaseURL string
	DBMaxConns  int32
	// DBStatementTimeout is enforced server-side by PostgreSQL as a backstop
	// in case a client-side deadline is not honored.
	DBStatementTimeout time.Duration

	RedisEnabled bool
	RedisAddr    string
	RedisPass    string
	RedisDB      int
	RedisTimeout time.Duration // per live read; Redis is optional

	// Kafka is used only to read consumer-group lag (optional).
	KafkaEnabled bool
	KafkaBrokers []string
	KafkaGroupID string
	KafkaTopic   string
	KafkaTimeout time.Duration

	// DemoAnalytics (P1-3, DEMO_ANALYTICS) serves /metrics/*, /anomalies and /errors, which show the generated
	// events of the event generator. For development and load tests; off unless set to "true".
	DemoAnalytics bool

	// LatencyMaxRange caps /metrics/latency, which computes percentiles over raw rows.
	LatencyMaxRange time.Duration

	// RequestTimeout bounds each request end to end (handler context deadline).
	RequestTimeout time.Duration
	// ShutdownTimeout bounds graceful drain of in-flight requests.
	ShutdownTimeout time.Duration

	DefaultRange time.Duration // when ?from is omitted
	MaxRange     time.Duration // largest allowed to-from

	// Extraction (Phase 7). Writes go through a separate pool; the metrics
	// routes keep the read-only pool above.
	Extraction Extraction

	// Auth (Phase 8): local accounts and sessions for the extraction routes.
	Auth Auth
}

// Auth holds Phase 8 session and sign-in settings.
type Auth struct {
	CookieSecure     bool
	SessionTTL       time.Duration
	SessionIdle      time.Duration
	LoginMaxFailures int
	LoginWindow      time.Duration

	// P0-1: sign-up and emails. SMTP.Addr empty: no emails, so no sign-up or password reset.
	PublicURL      string // the dashboard's address, used in emailed links
	SignupEnabled  bool
	SignupsPerHour int // all sign-ups together
	EmailsPerHour  int // per address
	SMTPAddr       string
	SMTPUsername   string
	SMTPPassword   string
	SMTPFrom       string
	SMTPTLS        string
}

// Extraction holds Phase 7 settings for the /v1/extractions routes.
type Extraction struct {
	Enabled         bool
	APIKeys         string // "key_id:sha256hex,..." (hashes only)
	DBMaxConns      int32
	SubmitPerMinute int
	MaxURLsPerJob   int
	MaxURLLength    int
	AllowedPorts    []string
	MaxAttempts     int
	RetryBase       time.Duration
	RetryMax        time.Duration
	SweepInterval   time.Duration
	DispatchGrace   time.Duration
	ArtifactTimeout time.Duration
	JobsPartitions  int
	EventPartitions int
	Topics          ExtractionTopics

	S3Endpoint  string // host:port or URL
	S3Region    string
	S3Bucket    string
	S3AccessKey string
	S3SecretKey string
	S3UseTLS    bool
	S3PathStyle bool

	// Phase 9: the intelligence worker's query-embedding endpoint (semantic search).
	// Empty: mode=semantic returns 503.
	AIEmbedURL     string
	AIEmbedTimeout time.Duration

	// Phase 10: reuse window for recent results and the configuration version.
	Freshness     time.Duration
	ConfigVersion string

	// Phase 13: website reports.
	ReportPages    int
	ReportMaxPages int
	ReportTimeout  time.Duration
	ReportMeasured int // pages per report that are measured in a browser (Phase 15.1); 0: none
	ReportInterval time.Duration

	// CheckInterval is the time between two regular checks of a website (Phase 15.2). They go through the egress
	// proxy at CheckProxyURL; empty: no checks. CheckReferences tell a broken website from a broken connection.
	CheckInterval   time.Duration
	CheckProxyURL   string
	CheckReferences []string

	// CollectorURL is the public address of the visit collector (Phase 14); empty: none.
	CollectorURL string
	// VisitDays must be what the stream processor uses (SITE_VISITS_RETENTION_DAYS).
	VisitDays int
	// GuideQuestionsPerDay a user may ask the AI guide per UTC day (Phase 15.3); 0 switches questions off.
	GuideQuestionsPerDay int
	// GuideRunsPerDay is how many plans and suggestions a user may have made per UTC day; 0 switches them off.
	GuideRunsPerDay int

	// Phase 10.2: retention (0 = keep, decision D2) and cleanup of unreferenced objects.
	RetentionRawDays     int
	RetentionResultsDays int
	RetentionVersions    int
	CleanupInterval      time.Duration
	CleanupGrace         time.Duration

	// Phase 10.3: stale threshold and the DLQ recorder (consumer group).
	StaleAfter  time.Duration
	DLQRecorder bool
	DLQGroup    string
}

// ExtractionTopics are the Kafka topic names (H1).
type ExtractionTopics struct {
	Jobs, Retry, Documents, DocumentsRetry, Completed, Failed, Processed, DLQ string
}

// API roles (P1-1).
const (
	RoleAll        = "all"
	RoleServe      = "serve"
	RoleBackground = "background"
)

// Serves reports whether the process answers requests; RunsLoops whether it runs the background loops.
func (c Config) Serves() bool    { return c.Role != RoleBackground }
func (c Config) RunsLoops() bool { return c.Role != RoleServe }

func Load() (Config, error) {
	c := Config{
		HTTPAddr:           envcfg.String("API_HTTP_ADDR", ":8082"),
		OpsAddr:            envcfg.String("API_OPS_ADDR", ":8092"),
		Role:               envcfg.String("API_ROLE", RoleAll),
		DatabaseURL:        envcfg.String("DATABASE_URL", "postgres://streamscale:streamscale@localhost:5432/streamscale?sslmode=disable"),
		DBMaxConns:         conns("API_DB_MAX_CONNS", 10),
		DBStatementTimeout: ms("API_DB_STATEMENT_TIMEOUT_MS", 10*time.Second),
		RedisEnabled:       envcfg.String("REDIS_ENABLED", "true") != "false",
		RedisAddr:          envcfg.String("REDIS_ADDR", "localhost:6379"),
		RedisPass:          envcfg.String("REDIS_PASSWORD", ""),
		RedisDB:            envcfg.Int("REDIS_DB", 0),
		RedisTimeout:       ms("API_REDIS_TIMEOUT_MS", 300*time.Millisecond),
		KafkaEnabled:       envcfg.String("API_KAFKA_ENABLED", "true") != "false",
		KafkaBrokers:       envcfg.CSV("KAFKA_BROKERS", "localhost:9092"),
		KafkaGroupID:       envcfg.String("KAFKA_GROUP_ID", "streamscale-processor"),
		KafkaTopic:         envcfg.String("KAFKA_TOPIC", "events"),
		KafkaTimeout:       ms("API_KAFKA_TIMEOUT_MS", 2*time.Second),
		LatencyMaxRange:    time.Duration(envcfg.Int("API_LATENCY_MAX_RANGE_MINUTES", 180)) * time.Minute,
		RequestTimeout:     ms("API_REQUEST_TIMEOUT_MS", 5*time.Second),
		ShutdownTimeout:    ms("API_SHUTDOWN_TIMEOUT_MS", 10*time.Second),
		DemoAnalytics:      envcfg.String("DEMO_ANALYTICS", "false") == "true",
		DefaultRange:       time.Duration(envcfg.Int("API_DEFAULT_RANGE_MINUTES", 60)) * time.Minute,
		MaxRange:           time.Duration(envcfg.Int("API_MAX_RANGE_HOURS", 168)) * time.Hour,
	}
	c.Extraction = Extraction{
		Enabled:         envcfg.String("API_EXTRACTION_ENABLED", "true") != "false",
		APIKeys:         envcfg.String("EXTRACTION_API_KEYS", ""),
		DBMaxConns:      conns("API_EXTRACTION_DB_MAX_CONNS", 5),
		SubmitPerMinute: envcfg.Int("EXTRACTION_SUBMIT_RATE_PER_MIN", 60),
		MaxURLsPerJob:   envcfg.Int("EXTRACTION_MAX_URLS_PER_JOB", 100),
		MaxURLLength:    envcfg.Int("EXTRACTION_MAX_URL_LENGTH", 2048),
		AllowedPorts:    envcfg.CSV("EXTRACTION_ALLOWED_PORTS", "80,443"),
		MaxAttempts:     envcfg.Int("EXTRACTION_MAX_ATTEMPTS", 3),
		RetryBase:       time.Duration(envcfg.Int("EXTRACTION_RETRY_BASE_S", 30)) * time.Second,
		RetryMax:        time.Duration(envcfg.Int("EXTRACTION_RETRY_MAX_S", 600)) * time.Second,
		SweepInterval:   time.Duration(envcfg.Int("EXTRACTION_SWEEP_INTERVAL_S", 15)) * time.Second,
		DispatchGrace:   time.Duration(envcfg.Int("EXTRACTION_DISPATCH_GRACE_S", 30)) * time.Second,
		ArtifactTimeout: ms("API_ARTIFACT_TIMEOUT_MS", 60*time.Second),
		JobsPartitions:  envcfg.Int("EXTRACTION_JOBS_PARTITIONS", 6),
		EventPartitions: envcfg.Int("EXTRACTION_EVENTS_PARTITIONS", 3),
		Topics: ExtractionTopics{
			Jobs:           envcfg.String("EXTRACTION_TOPIC_JOBS", "extraction.jobs"),
			Retry:          envcfg.String("EXTRACTION_TOPIC_RETRY", "extraction.retry"),
			Documents:      envcfg.String("EXTRACTION_TOPIC_DOCUMENTS", "extraction.documents"),
			DocumentsRetry: envcfg.String("EXTRACTION_TOPIC_DOCUMENTS_RETRY", "extraction.documents.retry"),
			Completed:      envcfg.String("EXTRACTION_TOPIC_COMPLETED", "extraction.completed"),
			Failed:         envcfg.String("EXTRACTION_TOPIC_FAILED", "extraction.failed"),
			Processed:      envcfg.String("EXTRACTION_TOPIC_PROCESSED", "extraction.processed"),
			DLQ:            envcfg.String("EXTRACTION_TOPIC_DLQ", "extraction.dlq"),
		},
		S3Endpoint:     envcfg.String("S3_ENDPOINT", "http://localhost:7070"),
		S3Region:       envcfg.String("S3_REGION", "us-east-1"),
		S3Bucket:       envcfg.String("S3_BUCKET", "streamscale-extraction"),
		S3AccessKey:    envcfg.String("S3_ACCESS_KEY_ID", ""),
		S3SecretKey:    envcfg.String("S3_SECRET_ACCESS_KEY", ""),
		S3PathStyle:    envcfg.String("S3_FORCE_PATH_STYLE", "true") != "false",
		AIEmbedURL:     envcfg.String("API_AI_EMBED_URL", ""),
		AIEmbedTimeout: ms("API_AI_EMBED_TIMEOUT_MS", 20*time.Second),
		Freshness:      time.Duration(envcfg.Int("EXTRACTION_FRESHNESS_S", 3600)) * time.Second,
		ConfigVersion:  envcfg.String("EXTRACTION_CONFIG_VERSION", "extraction-config/1"),

		ReportPages:    envcfg.Int("SITE_REPORT_PAGES", 100),
		ReportMaxPages: envcfg.Int("SITE_REPORT_MAX_PAGES", 500),
		ReportMeasured: envcfg.Int("SITE_REPORT_MEASURED_PAGES", 3),
		ReportTimeout:  time.Duration(envcfg.Int("SITE_REPORT_TIMEOUT_S", 3600)) * time.Second,
		ReportInterval: ms("SITE_REPORT_INTERVAL_MS", 2*time.Second),

		CheckInterval:   time.Duration(envcfg.Int("SITE_CHECK_INTERVAL_S", 300)) * time.Second,
		CheckProxyURL:   envcfg.String("EGRESS_VISIT_PROXY_URL", ""),
		CheckReferences: envcfg.CSV("SITE_CHECK_REFERENCE_URLS", "https://example.com/,https://www.cloudflare.com/"),

		CollectorURL: strings.TrimSuffix(envcfg.String("COLLECTOR_PUBLIC_URL", ""), "/"),
		VisitDays:    envcfg.Int("SITE_VISITS_RETENTION_DAYS", 7),

		GuideQuestionsPerDay: envcfg.Int("SITE_GUIDE_QUESTIONS_PER_DAY", 30),
		GuideRunsPerDay:      envcfg.Int("SITE_GUIDE_RUNS_PER_DAY", 20),

		RetentionRawDays:     envcfg.Int("RETENTION_RAW_DAYS", 0),
		RetentionResultsDays: envcfg.Int("RETENTION_RESULTS_DAYS", 0),
		RetentionVersions:    envcfg.Int("RETENTION_VERSIONS_KEEP", 0),
		CleanupInterval:      time.Duration(envcfg.Int("CLEANUP_INTERVAL_S", 3600)) * time.Second,
		CleanupGrace:         time.Duration(envcfg.Int("CLEANUP_GRACE_S", 3600)) * time.Second,

		StaleAfter:  time.Duration(envcfg.Int("EXTRACTION_STALE_JOB_S", 3600)) * time.Second,
		DLQRecorder: envcfg.String("API_DLQ_RECORDER", "true") != "false",
		DLQGroup:    envcfg.String("API_DLQ_GROUP", "streamscale-dlq-recorder"),
	}
	if err := c.Extraction.validate(); err != nil {
		return Config{}, err
	}
	c.Auth = Auth{
		CookieSecure:     envcfg.String("API_COOKIE_SECURE", "true") != "false",
		SessionTTL:       time.Duration(envcfg.Int("API_SESSION_TTL_H", 12)) * time.Hour,
		SessionIdle:      time.Duration(envcfg.Int("API_SESSION_IDLE_MIN", 120)) * time.Minute,
		LoginMaxFailures: envcfg.Int("API_LOGIN_MAX_FAILURES", 5),
		LoginWindow:      time.Duration(envcfg.Int("API_LOGIN_WINDOW_MIN", 15)) * time.Minute,
		PublicURL:        envcfg.String("API_PUBLIC_URL", "http://localhost:3000"),
		SignupEnabled:    envcfg.String("API_SIGNUP_ENABLED", "true") != "false",
		SignupsPerHour:   envcfg.Int("API_SIGNUPS_PER_HOUR", 60),
		EmailsPerHour:    envcfg.Int("API_EMAILS_PER_ADDRESS_PER_HOUR", 5),
		SMTPAddr:         envcfg.String("API_SMTP_ADDR", ""),
		SMTPUsername:     envcfg.String("API_SMTP_USERNAME", ""),
		SMTPPassword:     envcfg.String("API_SMTP_PASSWORD", ""),
		SMTPFrom:         envcfg.String("API_SMTP_FROM", "StreamScale <no-reply@localhost>"),
		SMTPTLS:          envcfg.String("API_SMTP_TLS", "starttls"),
	}
	if u, err := url.Parse(c.Auth.PublicURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
		u.RawQuery != "" || u.Fragment != "" {
		return Config{}, fmt.Errorf("API_PUBLIC_URL must be an http(s) address without query, e.g. https://app.example.com")
	}
	if c.Auth.SignupsPerHour < 1 || c.Auth.SignupsPerHour > 100000 || c.Auth.EmailsPerHour < 1 || c.Auth.EmailsPerHour > 100 {
		return Config{}, fmt.Errorf("API_SIGNUPS_PER_HOUR must be 1..100000 and API_EMAILS_PER_ADDRESS_PER_HOUR 1..100")
	}
	if c.Auth.SessionTTL <= 0 || c.Auth.SessionIdle <= 0 || c.Auth.SessionIdle > c.Auth.SessionTTL ||
		c.Auth.LoginMaxFailures < 1 || c.Auth.LoginWindow <= 0 {
		return Config{}, fmt.Errorf("API_SESSION_* / API_LOGIN_* settings are invalid (idle must be <= TTL)")
	}
	if c.Role != RoleAll && c.Role != RoleServe && c.Role != RoleBackground {
		return Config{}, fmt.Errorf("API_ROLE must be all, serve or background (got %q)", c.Role)
	}
	if c.DatabaseURL == "" {
		return Config{}, fmt.Errorf("DATABASE_URL is required")
	}
	if c.DBMaxConns < 1 {
		return Config{}, fmt.Errorf("API_DB_MAX_CONNS must be 1..%d", maxConns)
	}
	if c.RequestTimeout <= 0 || c.RedisTimeout <= 0 || c.DBStatementTimeout <= 0 {
		return Config{}, fmt.Errorf("timeouts must be positive")
	}
	if c.KafkaEnabled && len(c.KafkaBrokers) == 0 {
		return Config{}, fmt.Errorf("KAFKA_BROKERS is required when API_KAFKA_ENABLED")
	}
	if c.LatencyMaxRange <= 0 {
		return Config{}, fmt.Errorf("API_LATENCY_MAX_RANGE_MINUTES must be positive")
	}
	if c.DefaultRange <= 0 || c.MaxRange <= 0 || c.DefaultRange > c.MaxRange {
		return Config{}, fmt.Errorf("API_DEFAULT_RANGE_MINUTES must be positive and <= API_MAX_RANGE_HOURS")
	}
	return c, nil
}

// maxConns is far above what one API process needs or PostgreSQL allows by default.
const maxConns = 1000

// conns reads a connection pool size. Anything but a number from 1 to maxConns gives 0, which
// the validation rejects, so a typing error neither wraps around nor goes unnoticed.
func conns(key string, def int) int32 {
	n, err := strconv.ParseInt(strings.TrimSpace(envcfg.String(key, strconv.Itoa(def))), 10, 32)
	if err != nil || n < 1 || n > maxConns {
		return 0
	}
	return int32(n)
}

func ms(key string, def time.Duration) time.Duration {
	return time.Duration(envcfg.Int(key, int(def/time.Millisecond))) * time.Millisecond
}

func (e *Extraction) validate() error {
	if !e.Enabled {
		return nil
	}
	switch {
	case e.DBMaxConns < 1:
		return fmt.Errorf("API_EXTRACTION_DB_MAX_CONNS must be 1..%d", maxConns)
	case e.MaxURLsPerJob < 1 || e.MaxURLsPerJob > 1000:
		return fmt.Errorf("EXTRACTION_MAX_URLS_PER_JOB must be 1..1000")
	case e.MaxURLLength < 32 || e.MaxURLLength > 2048:
		return fmt.Errorf("EXTRACTION_MAX_URL_LENGTH must be 32..2048")
	case e.MaxAttempts < 1 || e.MaxAttempts > 10:
		return fmt.Errorf("EXTRACTION_MAX_ATTEMPTS must be 1..10")
	case e.Freshness < 0 || e.Freshness > 30*24*time.Hour:
		return fmt.Errorf("EXTRACTION_FRESHNESS_S must be 0..2592000 (0 = always fetch)")
	case e.ReportMaxPages < 1 || e.ReportMaxPages > 1000:
		return fmt.Errorf("SITE_REPORT_MAX_PAGES must be 1..1000")
	case e.ReportPages < 1 || e.ReportPages > e.ReportMaxPages:
		return fmt.Errorf("SITE_REPORT_PAGES must be 1..SITE_REPORT_MAX_PAGES")
	case e.ReportMeasured < 0 || e.ReportMeasured > 10:
		return fmt.Errorf("SITE_REPORT_MEASURED_PAGES must be 0..10 (0 = none)")
	case e.ReportTimeout < time.Minute || e.ReportTimeout > 24*time.Hour:
		return fmt.Errorf("SITE_REPORT_TIMEOUT_S must be 60..86400")
	case e.ReportInterval < 100*time.Millisecond || e.ReportInterval > time.Minute:
		return fmt.Errorf("SITE_REPORT_INTERVAL_MS must be 100..60000")
	case e.CheckInterval < time.Minute || e.CheckInterval > time.Hour:
		return fmt.Errorf("SITE_CHECK_INTERVAL_S must be 60..3600")
	case e.VisitDays < 3 || e.VisitDays > 90:
		return fmt.Errorf("SITE_VISITS_RETENTION_DAYS must be 3..90")
	case e.GuideQuestionsPerDay < 0 || e.GuideQuestionsPerDay > 1000:
		return fmt.Errorf("SITE_GUIDE_QUESTIONS_PER_DAY must be 0..1000")
	case e.GuideRunsPerDay < 0 || e.GuideRunsPerDay > 1000:
		return fmt.Errorf("SITE_GUIDE_RUNS_PER_DAY must be 0..1000")
	case e.CollectorURL != "" && !isOrigin(e.CollectorURL):
		return fmt.Errorf("COLLECTOR_PUBLIC_URL must be an address such as https://stats.example.com")
	case e.RetentionRawDays < 0 || e.RetentionResultsDays < 0 || e.RetentionVersions < 0:
		return fmt.Errorf("RETENTION_RAW_DAYS, RETENTION_RESULTS_DAYS and RETENTION_VERSIONS_KEEP must be >= 0 (0 = keep)")
	case e.CleanupInterval < time.Minute || e.CleanupInterval > 7*24*time.Hour:
		return fmt.Errorf("CLEANUP_INTERVAL_S must be 60..604800")
	case e.CleanupGrace < time.Minute:
		return fmt.Errorf("CLEANUP_GRACE_S must be >= 60 (uploads in progress must never be collected)")
	case e.StaleAfter < 5*time.Minute || e.StaleAfter > 7*24*time.Hour:
		return fmt.Errorf("EXTRACTION_STALE_JOB_S must be 300..604800 (longer than the longest retry delay)")
	case e.DLQGroup == "":
		return fmt.Errorf("API_DLQ_GROUP must not be empty")
	case e.ConfigVersion == "" || len(e.ConfigVersion) > 64:
		return fmt.Errorf("EXTRACTION_CONFIG_VERSION must be 1..64 characters")
	case e.RetryBase <= 0 || e.RetryMax < e.RetryBase:
		return fmt.Errorf("EXTRACTION_RETRY_BASE_S/MAX_S invalid")
	case e.SweepInterval <= 0 || e.DispatchGrace <= 0 || e.ArtifactTimeout <= 0:
		return fmt.Errorf("extraction intervals must be positive")
	case e.SubmitPerMinute < 1:
		return fmt.Errorf("EXTRACTION_SUBMIT_RATE_PER_MIN must be >= 1")
	case e.JobsPartitions < 1 || e.EventPartitions < 1:
		return fmt.Errorf("extraction partitions must be >= 1")
	}
	ep := strings.TrimSpace(e.S3Endpoint)
	switch {
	case strings.HasPrefix(ep, "https://"):
		e.S3UseTLS, ep = true, strings.TrimPrefix(ep, "https://")
	case strings.HasPrefix(ep, "http://"):
		ep = strings.TrimPrefix(ep, "http://")
	}
	e.S3Endpoint = strings.TrimSuffix(ep, "/")
	return nil
}

// isOrigin reports whether s is only a scheme and a host.
func isOrigin(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" && s == u.Scheme+"://"+u.Host
}
