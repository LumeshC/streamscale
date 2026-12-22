package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"time"

	"net/http"

	"github.com/LumeshC/streamscale/analytics-api/internal/auth"
	"github.com/LumeshC/streamscale/analytics-api/internal/config"
	"github.com/LumeshC/streamscale/analytics-api/internal/extraction"
	"github.com/LumeshC/streamscale/analytics-api/internal/httpx"
	"github.com/LumeshC/streamscale/analytics-api/internal/intelligence"
	"github.com/LumeshC/streamscale/analytics-api/internal/mail"
	"github.com/LumeshC/streamscale/analytics-api/internal/repo"
	"github.com/LumeshC/streamscale/analytics-api/internal/sites"
	"github.com/LumeshC/streamscale/pkg/conn"
	intelcontract "github.com/LumeshC/streamscale/pkg/intelligence/contract"
	"github.com/LumeshC/streamscale/pkg/ktopic"
	"github.com/LumeshC/streamscale/pkg/netguard"
	"github.com/LumeshC/streamscale/pkg/obs"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"
)

// setupExtraction wires the Phase 7 /v1/extractions routes and returns the sign-in check that
// also guards the analytics routes. Nothing here may
// stop the existing API from starting: Kafka, S3 and Redis are optional at
// runtime (submissions queue as pending_dispatch; downloads return 503).
// observability carries the Phase 11 metrics plumbing into the extraction setup.
type observability struct {
	reg    *prometheus.Registry
	tracer *obs.QueryTracer
	redis  *obs.RedisMetrics
	loops  *loops // P1-1: started only in a role that runs them
}

func setupExtraction(ctx context.Context, cfg config.Config, log *slog.Logger, ob observability) ([]httpx.MethodRoute,
	func(http.HandlerFunc) http.HandlerFunc, func(*http.Request) bool, func(), error) {
	ec := cfg.Extraction
	envKeys, err := auth.ParseEnvKeys(ec.APIKeys)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	if !ec.Enabled && !cfg.Serves() {
		return nil, nil, nil, nil, errors.New("API_ROLE=background needs API_EXTRACTION_ENABLED: its loops are part of extraction")
	}
	if !ec.Enabled {
		// Accounts are part of these routes. Without them analytics stays closed to everyone but
		// the service keys, rather than open to all.
		log.Warn("extraction and accounts disabled (API_EXTRACTION_ENABLED=false); analytics needs a service key")
		return nil, (&auth.Service{Env: envKeys}).RequireOperator, nil, func() {}, nil
	}
	ports, err := netguard.ParsePorts(ec.AllowedPorts)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	policy := netguard.Policy{AllowedPorts: ports, MaxURLLength: ec.MaxURLLength}

	pool, err := repo.NewPool(ctx, repo.PoolConfig{
		URL: cfg.DatabaseURL, MaxConns: ec.DBMaxConns, StatementTimeout: cfg.DBStatementTimeout, ReadWrite: true, Tracer: ob.tracer,
	})
	if err != nil {
		return nil, nil, nil, nil, err
	}
	store := extraction.NewPostgres(pool)
	stops := []func(){pool.Close}
	metrics := extraction.NewMetrics(ob.reg)
	ob.reg.MustRegister(obs.NewPoolCollector(pool, "extraction"), extraction.NewDeadLetterCollector(pool))

	var pub extraction.Publisher
	if cfg.KafkaEnabled {
		kp := extraction.NewKafkaPublisher(cfg.KafkaBrokers, 5*time.Second)
		pub = extraction.InstrumentedPublisher{Publisher: kp, M: metrics}
		stops = append(stops, func() { _ = kp.Close() })
		topics := map[string]int{
			ec.Topics.Jobs: ec.JobsPartitions, ec.Topics.Retry: ec.JobsPartitions,
			ec.Topics.Documents: ec.JobsPartitions, ec.Topics.DocumentsRetry: ec.JobsPartitions,
			ec.Topics.Completed: ec.EventPartitions, ec.Topics.Failed: ec.EventPartitions,
			ec.Topics.Processed: ec.EventPartitions, ec.Topics.DLQ: ec.EventPartitions,
			intelcontract.TopicRequests: ec.EventPartitions, intelcontract.TopicEvents: ec.EventPartitions,
			intelcontract.TopicDLQ: ec.EventPartitions,
		}
		go func() { // background, non-fatal: the API must start without Kafka
			if err := ktopic.EnsureMany(ctx, cfg.KafkaBrokers, topics, log); err != nil && ctx.Err() == nil {
				log.Warn("extraction topics not ensured", "err", err)
			}
		}()
	} else {
		log.Warn("extraction: Kafka disabled; submissions stay pending_dispatch")
	}

	var objects extraction.Objects
	if ec.S3AccessKey != "" && ec.S3SecretKey != "" {
		o, err := extraction.NewS3Objects(ec.S3Endpoint, ec.S3Region, ec.S3Bucket, ec.S3AccessKey, ec.S3SecretKey, ec.S3UseTLS, ec.S3PathStyle)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		objects = o
	} else {
		log.Warn("extraction: S3 credentials not set; artifact downloads return 503")
	}

	var limiter extraction.SubmitLimiter = extraction.NoLimit{}
	local := &auth.MemoryThrottle{MaxFailures: cfg.Auth.LoginMaxFailures, Window: cfg.Auth.LoginWindow}
	var throttle auth.Throttle = local
	if cfg.RedisEnabled {
		rc := redis.NewClient(conn.Redis(&redis.Options{Addr: cfg.RedisAddr, Password: cfg.RedisPass, DB: cfg.RedisDB,
			DialTimeout: 500 * time.Millisecond, ReadTimeout: 300 * time.Millisecond, WriteTimeout: 300 * time.Millisecond}))
		rc.AddHook(ob.redis.Hook())
		stops = append(stops, func() { _ = rc.Close() })
		limiter = &extraction.RedisSubmitLimiter{Client: rc, PerMinute: ec.SubmitPerMinute, Log: log}
		throttle = &auth.RedisThrottle{Client: rc, MaxFailures: cfg.Auth.LoginMaxFailures, Window: cfg.Auth.LoginWindow,
			Local: local, Log: log}
	}
	authStore := auth.NewPostgres(pool)
	authSvc := &auth.Service{Store: authStore, Env: envKeys, Throttle: throttle, Log: log,
		Settings: auth.Settings{CookieSecure: cfg.Auth.CookieSecure, SessionTTL: cfg.Auth.SessionTTL,
			SessionIdle: cfg.Auth.SessionIdle}}
	// P0-1: sign-up, email verification and password reset.
	life := &auth.Lifecycle{Accounts: authStore, PublicURL: cfg.Auth.PublicURL, SignupEnabled: cfg.Auth.SignupEnabled}
	newThrottle := func(max int) auth.Throttle {
		local := &auth.MemoryThrottle{MaxFailures: max, Window: time.Hour}
		if rc, ok := throttle.(*auth.RedisThrottle); ok {
			return &auth.RedisThrottle{Client: rc.Client, MaxFailures: max, Window: time.Hour, Local: local, Log: log}
		}
		return local
	}
	life.Signups, life.Emails = newThrottle(cfg.Auth.SignupsPerHour), newThrottle(cfg.Auth.EmailsPerHour)
	var mailQueue *mail.Queue
	if cfg.Auth.SMTPAddr != "" {
		sender := &mail.SMTP{Addr: cfg.Auth.SMTPAddr, Username: cfg.Auth.SMTPUsername, Password: cfg.Auth.SMTPPassword,
			From: cfg.Auth.SMTPFrom, TLS: cfg.Auth.SMTPTLS}
		if err := sender.Validate(); err != nil {
			return nil, nil, nil, nil, fmt.Errorf("API_SMTP_*: %w", err)
		}
		mailQueue = mail.NewQueue(sender, log, 1000)
		sent := prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: obs.Namespace, Name: "account_emails_total",
			Help: "Account emails (verification, password reset, notices) by result: sent or failed."}, []string{"result"})
		ob.reg.MustRegister(sent)
		mailQueue.OnResult = func(ok bool) {
			if ok {
				sent.WithLabelValues("sent").Inc()
			} else {
				sent.WithLabelValues("failed").Inc()
			}
		}
		life.Mail = mailQueue
	} else {
		log.Warn("email disabled (API_SMTP_ADDR is not set): no sign-up and no password reset by email")
	}
	authSvc.Life = life

	svc := &extraction.Service{
		Store: store, Publisher: pub, Objects: objects, Log: log, Metrics: metrics,
		Settings: extraction.Settings{
			MaxAttempts: ec.MaxAttempts, RetryBase: ec.RetryBase, RetryMax: ec.RetryMax,
			SweepInterval: ec.SweepInterval, DispatchGrace: ec.DispatchGrace,
			Freshness: ec.Freshness, ConfigVersion: ec.ConfigVersion,
			Lifecycle: extraction.Lifecycle{RawDays: ec.RetentionRawDays, ResultsDays: ec.RetentionResultsDays,
				VersionsKeep: ec.RetentionVersions, CleanupInterval: ec.CleanupInterval, Grace: ec.CleanupGrace},
			StaleAfter: ec.StaleAfter,
			Topics: extraction.Topics{Jobs: ec.Topics.Jobs, Retry: ec.Topics.Retry,
				Documents: ec.Topics.Documents, DocumentsRetry: ec.Topics.DocumentsRetry, Completed: ec.Topics.Completed,
				Failed: ec.Topics.Failed, Processed: ec.Topics.Processed, DLQ: ec.Topics.DLQ},
		},
	}
	sweepCtx, cancelSweep := context.WithCancel(ctx)
	bg := ob.loops
	// Dispatch and lease recovery need Kafka; the job purge does not.
	bg.start("extraction-sweeper", func() { svc.RunSweeper(sweepCtx, store) })
	// Requests queue the emails, so the queue runs where requests are answered.
	if mailQueue != nil && cfg.Serves() {
		go mailQueue.Run(sweepCtx)
	}
	siteStore, siteMetrics := sites.NewPostgres(pool), sites.NewMetrics(ob.reg)
	if pub != nil { // Phase 13: without Kafka nothing can be read, so reports wait
		runner := &sites.Runner{Store: siteStore, Dispatch: svc, Policy: policy, Interval: ec.ReportInterval,
			Measured: ec.ReportMeasured, Log: log, Metrics: siteMetrics}
		bg.start("site-reports", func() { runner.Run(sweepCtx) })
	}
	checkEvery := time.Duration(0)
	// P0-2: website ownership. DNS records are always looked up; pages and files only through the egress proxy.
	verifier := &sites.Verifier{LookupTXT: net.DefaultResolver.LookupTXT,
		Get: func(context.Context, string, int64) (int, *url.URL, []byte, error) {
			return 0, nil, nil, errors.New("no egress proxy: EGRESS_VISIT_PROXY_URL is not set")
		}}
	if ec.CheckProxyURL != "" { // Phase 15.2
		prober, err := sites.NewProber(ec.CheckProxyURL, ec.CheckReferences, policy)
		if err != nil {
			cancelSweep()
			return nil, nil, nil, nil, err
		}
		checkEvery = ec.CheckInterval
		verifier.Get = prober.Get
		monitor := &sites.Monitor{Store: siteStore, Prober: prober, Policy: policy, Every: checkEvery, Pages: ec.ReportPages,
			Timeout: ec.ReportTimeout, Log: log, Metrics: siteMetrics}
		bg.start("site-checks", func() { monitor.Run(sweepCtx) })
	} else {
		log.Warn("regular checks of websites disabled: EGRESS_VISIT_PROXY_URL is not set")
	}
	bg.start("account-cleanup", func() { // expired sessions, links and unconfirmed accounts
		t := time.NewTicker(10 * time.Minute)
		defer t.Stop()
		for {
			select {
			case <-sweepCtx.Done():
				return
			case <-t.C:
				if n, err := authStore.DeleteExpiredSessions(sweepCtx, time.Now().UTC()); err != nil {
					log.Warn("session cleanup failed", "err", err)
				} else if n > 0 {
					log.Info("expired sessions removed", "sessions", n)
				}
				if links, users, err := authSvc.CleanUp(sweepCtx); err != nil {
					log.Warn("account cleanup failed", "err", err)
				} else if links+users > 0 {
					log.Info("expired links and unconfirmed accounts removed", "links", links, "accounts", users)
				}
			}
		}
	})
	if cfg.KafkaEnabled && ec.DLQRecorder { // Phase 10.3: record DLQ messages for the admin view
		rec := &extraction.DLQRecorder{Brokers: cfg.KafkaBrokers, GroupID: ec.DLQGroup,
			Topics: []string{ec.Topics.DLQ, intelcontract.TopicDLQ}, Store: store, Log: log, Metrics: metrics}
		bg.start("dead-letter-recorder", func() { rec.Run(sweepCtx) })
	}
	stops = append([]func(){cancelSweep}, stops...)

	log.Info("API role", "role", cfg.Role, "background_loops", bg.names)
	log.Info("extraction routes enabled", "env_keys", envKeys.Configured(), "kafka", pub != nil, "s3", objects != nil,
		"cookie_secure", cfg.Auth.CookieSecure, "email", mailQueue != nil, "signup", authSvc.SignupOpen())

	h := &extraction.Handler{
		Service: svc, Auth: authSvc, Limiter: limiter, Objects: objects, Policy: policy,
		MaxURLsPerJob: ec.MaxURLsPerJob, ArtifactTimeout: ec.ArtifactTimeout, Log: log,
	}
	if ec.AIEmbedURL != "" {
		h.Semantic = &intelligence.Semantic{
			Embedder: &intelligence.EmbedClient{URL: ec.AIEmbedURL, Timeout: ec.AIEmbedTimeout},
			Store:    intelligence.NewPostgres(pool),
		}
	} else {
		log.Warn("semantic search disabled: API_AI_EMBED_URL is not set")
	}
	ai := &intelligence.Handler{Store: intelligence.NewPostgres(pool), Auth: authSvc,
		Topic: intelcontract.TopicRequests, Log: log}
	if pub != nil {
		ai.Publisher = aiPublisher{pub}
	}
	routes := append(h.Routes(), (&auth.Handler{Svc: authSvc}).Routes()...)
	routes = append(routes, ai.Routes()...)
	routes = append(routes, (&sites.Handler{Store: siteStore, Auth: authSvc, Limiter: limiter, Policy: policy, Metrics: siteMetrics,
		Verifier: verifier,
		Settings: sites.Settings{DefaultPages: ec.ReportPages, MaxPages: ec.ReportMaxPages, Timeout: ec.ReportTimeout,
			CollectorURL: ec.CollectorURL, VisitDays: ec.VisitDays, CheckEvery: checkEvery,
			QuestionsPerDay: ec.GuideQuestionsPerDay, GuidesPerDay: ec.GuideRunsPerDay}}).Routes()...)
	return routes, authSvc.RequireOperator, extraction.IsArtifactRequest, func() {
		for _, f := range stops {
			f()
		}
	}, nil
}

// aiPublisher adapts the extraction Kafka publisher (acks=all) for AI requests.
type aiPublisher struct{ p extraction.Publisher }

func (a aiPublisher) Publish(ctx context.Context, msgs []intelligence.Message) error {
	out := make([]extraction.Outgoing, len(msgs))
	for i, m := range msgs {
		out[i] = extraction.Outgoing{Topic: m.Topic, Key: m.Key, Value: m.Value, Headers: m.Headers}
	}
	return a.p.Publish(ctx, out)
}
