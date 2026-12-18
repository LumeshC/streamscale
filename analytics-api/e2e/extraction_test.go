// Phase 7 end-to-end: analytics-api (in process) → Kafka → Python worker
// (container, internal networks only) → egress-proxy → fixture server, with
// results in PostgreSQL and the S3-compatible object store. No external sites.
package e2e_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/LumeshC/streamscale/pkg/obs"
	"github.com/LumeshC/streamscale/pkg/visit"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LumeshC/streamscale/analytics-api/internal/auth"
	"github.com/LumeshC/streamscale/analytics-api/internal/extraction"
	"github.com/LumeshC/streamscale/analytics-api/internal/handler"
	"github.com/LumeshC/streamscale/analytics-api/internal/intelligence"
	"github.com/LumeshC/streamscale/analytics-api/internal/repo"
	"github.com/LumeshC/streamscale/analytics-api/internal/sites"
	"github.com/LumeshC/streamscale/pkg/extraction/contract"
	intelcontract "github.com/LumeshC/streamscale/pkg/intelligence/contract"
	"github.com/LumeshC/streamscale/pkg/ktopic"
	"github.com/LumeshC/streamscale/pkg/netguard"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
	"github.com/segmentio/kafka-go"
	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
	tckafka "github.com/testcontainers/testcontainers-go/modules/kafka"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"
)

const (
	e2eKey    = "e2e-extraction-key-0123456789abcdef"
	s3User    = "e2e-access"
	s3Secret  = "e2e-secret-key"
	s3Bucket  = "streamscale-extraction"
	fixHost   = "fixtures.test"
	dbAliasPv = "internal-db.test" // a public-looking name that resolves to PostgreSQL's private IP
)

func repoRoot() string {
	_, f, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(f), "..", "..")
}

type xenv struct {
	api      *httptest.Server
	brokers  []string
	pool     *pgxpool.Pool
	worker   testcontainers.Container
	intel    testcontainers.Container
	renderer testcontainers.Container
	proxy    testcontainers.Container
	fixtures testcontainers.Container
	fixIP    string
	fixURL   string // the fixture server from the test process (mapped port)
	pgIP     string
	// startWorker adds another worker replica to the consumer group.
	startWorker func() testcontainers.Container
	auth        *auth.Service
	mc          *minio.Client
	objects     extraction.Objects // Phase 10.2: cleanup runs in the test
	svc         *extraction.Service
	pub         extraction.Publisher
	build       func(dockerfile, target string) testcontainers.FromDockerfile
	public      string // network of the fixture websites
	runReports  func(measured int)
	siteStore   *sites.Postgres
	visitProxy  string // the egress proxy's entrance for visits, from the test process
}

func containerIP(t *testing.T, ctx context.Context, c testcontainers.Container, netName string) string {
	t.Helper()
	insp, err := c.Inspect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	n, ok := insp.NetworkSettings.Networks[netName]
	if !ok {
		t.Fatalf("container not on network %s", netName)
	}
	return n.IPAddress.String()
}

func dumpLogs(t *testing.T, ctx context.Context, name string, c testcontainers.Container) {
	if c == nil {
		return
	}
	rc, err := c.Logs(ctx)
	if err != nil {
		return
	}
	b, _ := io.ReadAll(rc)
	lines := strings.Split(string(b), "\n")
	if len(lines) > 120 {
		lines = lines[len(lines)-120:]
	}
	t.Logf("---- %s logs ----\n%s", name, strings.Join(lines, "\n"))
}

// productionLimits makes setupExtraction use the limits and timings of the Compose stack instead of
// fast ones. For measurements only.
var productionLimits bool

func setupExtraction(t *testing.T, ctx context.Context) *xenv {
	t.Helper()
	requireDocker(t)
	root := repoRoot()

	pub, err := network.New(ctx)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := network.New(ctx, network.WithInternal())
	if err != nil {
		t.Fatal(err)
	}
	egress, err := network.New(ctx, network.WithInternal())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, n := range []*testcontainers.DockerNetwork{egress, backend, pub} {
			_ = n.Remove(context.Background())
		}
	})
	term := func(c testcontainers.Container) {
		t.Cleanup(func() { _ = c.Terminate(context.Background()) })
	}

	pg, err := tcpostgres.Run(ctx, "streamscale-postgres:16-pgvector",
		tcpostgres.WithDatabase("streamscale"), tcpostgres.WithUsername("streamscale"),
		tcpostgres.WithPassword("streamscale"), tcpostgres.BasicWaitStrategies(),
		network.WithNetwork([]string{"postgres", dbAliasPv}, pub),
		network.WithNetwork([]string{"postgres"}, backend),
	)
	if err != nil {
		t.Fatalf("postgres: %v", err)
	}
	term(pg)
	pgURL, _ := pg.ConnectionString(ctx, "sslmode=disable")
	admin, err := pgxpool.New(ctx, pgURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	applyProcessorMigrations(t, ctx, admin)

	kc, err := tckafka.Run(ctx, "confluentinc/confluent-local:8.3.3",
		network.WithNetwork([]string{"kafka"}, pub),
		network.WithNetwork([]string{"kafka"}, backend),
		testcontainers.WithConfigModifier(func(c *container.Config) { c.Hostname = "kafka" }),
	)
	if err != nil {
		t.Fatalf("kafka: %v", err)
	}
	term(kc)
	brokers, _ := kc.Brokers(ctx)
	topics := map[string]int{contract.TopicJobs: 6, contract.TopicRetry: 6,
		contract.TopicDocuments: 6, contract.TopicDocumentsRetry: 6, contract.TopicCompleted: 3,
		contract.TopicFailed: 3, contract.TopicProcessed: 3, contract.TopicDLQ: 3,
		intelcontract.TopicRequests: 3, intelcontract.TopicEvents: 3, intelcontract.TopicDLQ: 3,
		visit.Topic: visit.Partitions}
	if err := ktopic.EnsureMany(ctx, brokers, topics, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatalf("topics: %v", err)
	}

	obj, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:          "versity/versitygw:v1.12.0",
			Cmd:            []string{"posix", "/tmp"},
			Env:            map[string]string{"ROOT_ACCESS_KEY": s3User, "ROOT_SECRET_KEY": s3Secret},
			ExposedPorts:   []string{"7070/tcp"},
			Networks:       []string{pub.Name, backend.Name},
			NetworkAliases: map[string][]string{pub.Name: {"objectstore"}, backend.Name: {"objectstore"}},
			WaitingFor:     wait.ForListeningPort("7070/tcp"),
		},
		Started: true,
	})
	if err != nil {
		t.Fatalf("objectstore: %v", err)
	}
	term(obj)
	objHost, _ := obj.Host(ctx)
	objPort, _ := obj.MappedPort(ctx, "7070/tcp")
	objEndpoint := fmt.Sprintf("%s:%d", objHost, objPort.Num())
	mc, err := minio.New(objEndpoint, &minio.Options{Creds: credentials.NewStaticV4(s3User, s3Secret, ""),
		Region: "us-east-1", BucketLookup: minio.BucketLookupPath})
	if err != nil {
		t.Fatal(err)
	}
	if err := mc.MakeBucket(ctx, s3Bucket, minio.MakeBucketOptions{Region: "us-east-1"}); err != nil {
		t.Fatalf("bucket: %v", err)
	}

	// Fixed names, so a run replaces the images of the last one; `make test-extraction-e2e` removes
	// the replaced ones by this label.
	build := func(dockerfile, target string) testcontainers.FromDockerfile {
		var out bytes.Buffer
		t.Cleanup(func() { // the error of a failed build names the command, not its reason
			if s := out.String(); t.Failed() && s != "" && !strings.Contains(s, "Successfully built") {
				t.Logf("building %s:\n%s", dockerfile, s[max(0, len(s)-6000):])
			}
		})
		return testcontainers.FromDockerfile{Context: root, Dockerfile: dockerfile, KeepImage: true, BuildLogWriter: &out,
			Repo: "streamscale-e2e", Tag: filepath.Base(filepath.Dir(dockerfile)),
			BuildOptionsModifier: func(o *client.ImageBuildOptions) {
				o.Target = target
				if o.Labels == nil {
					o.Labels = map[string]string{}
				}
				o.Labels["streamscale.e2e"] = "true"
			}}
	}

	siteCA, siteCerts := siteCertificates(t)
	fx, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Files:          siteCerts,
			FromDockerfile: build("analytics-api/e2e/testdata/fixture-server/Dockerfile", ""),
			ExposedPorts:   []string{"80/tcp"},
			Networks:       []string{pub.Name},
			NetworkAliases: map[string][]string{pub.Name: append([]string{fixHost}, siteHosts...)},
			WaitingFor:     wait.ForHTTP("/robots.txt").WithPort("80/tcp"),
		},
		Started: true,
	})
	if err != nil {
		t.Fatalf("fixture server: %v", err)
	}
	term(fx)
	fxHost, _ := fx.Host(ctx)
	fxPort, err := fx.MappedPort(ctx, "80/tcp")
	if err != nil {
		t.Fatal(err)
	}
	fixIP := containerIP(t, ctx, fx, pub.Name)
	pgIP := containerIP(t, ctx, pg, pub.Name)

	pxEnv := map[string]string{
		"EGRESS_ALLOW_CIDRS": fixIP, // exact /32: the fixture server only (TEST ONLY)
		"REDIS_ENABLED":      "false", "EGRESS_DOMAIN_RPS": "100", "EGRESS_DOMAIN_BURST": "200",
		"EGRESS_REQUEST_TIMEOUT_MS": "30000",
		"EGRESS_DOMAIN_LIMITS":      "busy.test=4/1", // Phase 13.3: a website StreamScale may ask only slowly
	}
	if productionLimits {
		pxEnv["EGRESS_DOMAIN_RPS"], pxEnv["EGRESS_DOMAIN_BURST"] = "5", "20"
		pxEnv["EGRESS_DOMAIN_CONCURRENCY"], pxEnv["EGRESS_DOMAIN_WAIT_MS"] = "2", "5000"
	}
	px, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			FromDockerfile: build("egress-proxy/Dockerfile", ""),
			ExposedPorts:   []string{"8083/tcp", "3129/tcp"},
			Env:            pxEnv,
			Networks:       []string{pub.Name, egress.Name},
			NetworkAliases: map[string][]string{pub.Name: {"egress-proxy"}, egress.Name: {"egress-proxy"}},
			WaitingFor:     wait.ForHTTP("/healthz").WithPort("8083/tcp"),
		},
		Started: true,
	})
	if err != nil {
		t.Fatalf("egress-proxy: %v", err)
	}
	term(px)

	// Renderer with the same hardening as Compose (Chromium sandbox on).
	seccomp, err := os.ReadFile(filepath.Join(root, "extraction-renderer", "seccomp_profile.json"))
	if err != nil {
		t.Fatal(err)
	}
	pids := int64(512)
	rd, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			FromDockerfile: build("extraction-renderer/Dockerfile", "runtime"),
			Env:            map[string]string{"EGRESS_PROXY_URL": "http://egress-proxy:3128", "RENDER_TIMEOUT_MS": "20000"},
			Networks:       []string{egress.Name},
			NetworkAliases: map[string][]string{egress.Name: {"extraction-renderer"}},
			HostConfigModifier: func(hc *container.HostConfig) {
				hc.ReadonlyRootfs = true
				hc.Tmpfs = map[string]string{"/tmp": "size=512m"}
				hc.CapDrop = []string{"ALL"}
				hc.CapAdd = []string{"SYS_CHROOT"}
				hc.SecurityOpt = []string{"no-new-privileges:true", "seccomp=" + string(seccomp)}
				hc.Resources.Memory = 1 << 30
				hc.Resources.PidsLimit = &pids
			},
			WaitingFor: wait.ForLog("renderer listening").WithStartupTimeout(3 * time.Minute),
		},
		Started: true,
	})
	if err != nil {
		t.Fatalf("renderer: %v", err)
	}
	term(rd)

	workerReq := testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			FromDockerfile: build("extraction-worker/Dockerfile", "runtime"),
			Files:          []testcontainers.ContainerFile{siteCA}, // the worker trusts the fixture websites
			Env: map[string]string{
				"KAFKA_BROKERS":                 "kafka:9092",
				"DATABASE_URL":                  "postgresql://streamscale:streamscale@postgres:5432/streamscale",
				"S3_ENDPOINT":                   "http://objectstore:7070",
				"S3_BUCKET":                     s3Bucket,
				"S3_ACCESS_KEY_ID":              s3User,
				"S3_SECRET_ACCESS_KEY":          s3Secret,
				"REDIS_ENABLED":                 "false",
				"EGRESS_PROXY_URL":              "http://egress-proxy:3128",
				"RENDERER_URL":                  "http://extraction-renderer:8085",
				"EXTRACTION_RETRY_BASE_S":       "1",
				"EXTRACTION_RETRY_MAX_S":        "2",
				"EXTRACTION_FETCH_TIMEOUT_S":    "4",
				"EXTRACTION_LEASE_S":            "60",
				"EXTRACTION_MAX_ATTEMPTS":       "3",
				"EXTRACTION_RESPECT_ROBOTS":     "true",
				"EXTRACTION_MAX_RESPONSE_BYTES": "26214400",
			},
			Networks:       []string{backend.Name, egress.Name},
			NetworkAliases: map[string][]string{backend.Name: {"extraction-worker"}},
			WaitingFor:     wait.ForLog("partitions assigned").WithStartupTimeout(3 * time.Minute),
		},
		Started: true,
	}
	if productionLimits {
		for _, k := range []string{"RETRY_BASE_S", "RETRY_MAX_S", "FETCH_TIMEOUT_S", "LEASE_S"} {
			delete(workerReq.Env, "EXTRACTION_"+k) // the worker's own defaults, as in Compose
		}
	}
	// startWorker adds a worker replica (same image, same consumer group).
	startWorker := func() testcontainers.Container {
		c, err := testcontainers.GenericContainer(ctx, workerReq)
		if err != nil {
			t.Fatalf("worker: %v", err)
		}
		term(c)
		return c
	}
	wk := startWorker()

	// Phase 9: the intelligence worker with the deterministic fake provider (no model).
	iw, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			FromDockerfile: build("intelligence-worker/Dockerfile", "runtime"),
			Env: map[string]string{
				"KAFKA_BROKERS":     "kafka:9092",
				"DATABASE_URL":      "postgresql://streamscale:streamscale@postgres:5432/streamscale",
				"AI_PROVIDER":       "fake",
				"AI_RETRY_BASE_S":   "1",
				"AI_CONCURRENCY":    "2",
				"AI_CONSUMER_GROUP": "streamscale-intelligence-e2e",
			},
			// pub only so the in-process API can reach /internal/embed through a mapped port.
			Networks:     []string{backend.Name, pub.Name},
			ExposedPorts: []string{"8086/tcp"},
			WaitingFor:   wait.ForLog("intelligence worker started").WithStartupTimeout(3 * time.Minute),
		},
		Started: true,
	})
	if err != nil {
		t.Fatalf("intelligence worker: %v", err)
	}
	term(iw)
	iwHost, _ := iw.Host(ctx)
	iwPort, err := iw.MappedPort(ctx, "8086/tcp")
	if err != nil {
		t.Fatal(err)
	}

	// analytics-api in process, wired exactly like main.go's setupExtraction.
	ro, err := repo.NewPool(ctx, repo.PoolConfig{URL: pgURL, MaxConns: 4, StatementTimeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ro.Close)
	rw, err := repo.NewPool(ctx, repo.PoolConfig{URL: pgURL, MaxConns: 4, StatementTimeout: 10 * time.Second, ReadWrite: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rw.Close)
	sum := sha256.Sum256([]byte(e2eKey))
	envKeys, _ := auth.ParseEnvKeys("e2e:" + hex.EncodeToString(sum[:]))
	pub0 := extraction.NewKafkaPublisher(brokers, 5*time.Second)
	t.Cleanup(func() { _ = pub0.Close() })
	objects, err := extraction.NewS3Objects(objEndpoint, "us-east-1", s3Bucket, s3User, s3Secret, false, true)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	// As the API's main does: W3C propagation (export off), so trace context is carried on.
	if _, err := obs.SetupTracing(ctx, "analytics-api-e2e", obs.TraceConfig{}); err != nil {
		t.Fatal(err)
	}
	svc := &extraction.Service{Store: extraction.NewPostgres(rw), Publisher: extraction.InstrumentedPublisher{Publisher: pub0}, Objects: objects, Log: log,
		Settings: extraction.Settings{MaxAttempts: 3, RetryBase: time.Second, RetryMax: 2 * time.Second,
			Freshness: time.Hour, ConfigVersion: "extraction-config/1",
			SweepInterval: time.Second, DispatchGrace: 2 * time.Second,
			Topics: extraction.Topics{Jobs: contract.TopicJobs, Retry: contract.TopicRetry,
				Documents: contract.TopicDocuments, DocumentsRetry: contract.TopicDocumentsRetry, Completed: contract.TopicCompleted,
				Failed: contract.TopicFailed, Processed: contract.TopicProcessed, DLQ: contract.TopicDLQ}}}
	sweepCtx, stopSweep := context.WithCancel(context.Background())
	t.Cleanup(stopSweep)
	go svc.RunSweeper(sweepCtx, extraction.NewPostgres(rw))
	// Phase 10.3: record DLQ messages as the API does.
	go (&extraction.DLQRecorder{Brokers: brokers, GroupID: "e2e-dlq-recorder",
		Topics: []string{contract.TopicDLQ, intelcontract.TopicDLQ}, Store: extraction.NewPostgres(rw), Log: log}).Run(sweepCtx)
	// Phase 13: two runners, as with two API processes.
	siteStore, runners, interval := sites.NewPostgres(rw), 2, 200*time.Millisecond
	if productionLimits {
		runners, interval = 1, 2*time.Second
	}
	// runReports replaces the runners. measured: pages per report that are opened in a browser (Phase 15.1).
	// None by default: the tests of Phase 13 count how often each page is fetched.
	stopReports := func() {}
	runReports := func(measured int) {
		stopReports()
		runCtx, stop := context.WithCancel(sweepCtx)
		var wg sync.WaitGroup
		for range runners {
			wg.Go(func() {
				(&sites.Runner{Store: siteStore, Dispatch: svc, Policy: netguard.DefaultPolicy(), Interval: interval,
					Measured: measured, Log: log}).Run(runCtx)
			})
		}
		stopReports = func() { stop(); wg.Wait() }
	}
	runReports(0)
	authSvc := &auth.Service{Store: auth.NewPostgres(rw), Env: envKeys, Log: log,
		Throttle: &auth.MemoryThrottle{MaxFailures: 5, Window: 15 * time.Minute},
		Settings: auth.Settings{CookieSecure: false, SessionTTL: 12 * time.Hour, SessionIdle: 2 * time.Hour}}
	eh := &extraction.Handler{Service: svc, Auth: authSvc, Limiter: extraction.NoLimit{}, Objects: objects,
		Policy: netguard.DefaultPolicy(), MaxURLsPerJob: 100, ArtifactTimeout: 30 * time.Second, Log: log,
		Semantic: &intelligence.Semantic{
			Embedder: &intelligence.EmbedClient{URL: "http://" + iwHost + ":" + iwPort.Port(), Timeout: 10 * time.Second},
			Store:    intelligence.NewPostgres(rw)}}
	routes := append(eh.Routes(), (&auth.Handler{Svc: authSvc}).Routes()...)
	aiH := &intelligence.Handler{Store: intelligence.NewPostgres(rw), Publisher: aiPub{pub0}, Auth: authSvc,
		Topic: intelcontract.TopicRequests, Log: log}
	routes = append(routes, aiH.Routes()...)
	routes = append(routes, (&sites.Handler{Store: siteStore, Auth: authSvc, Limiter: extraction.NoLimit{},
		Policy: netguard.DefaultPolicy(), Settings: sites.Settings{DefaultPages: 100, MaxPages: 500, Timeout: time.Hour,
			CollectorURL: "http://collector.test:8084", VisitDays: 7, CheckEvery: checkEvery,
			QuestionsPerDay: 3, GuidesPerDay: 3}}).Routes()...)
	a := handler.New(handler.Options{Repo: repo.NewPostgres(ro), MethodRoutes: routes, Protect: authSvc.RequireOperator,
		SkipTimeout: extraction.IsArtifactRequest, Log: log})
	srv := httptest.NewServer(a.Router(log, 5*time.Second))
	t.Cleanup(srv.Close)

	pxHost, _ := px.Host(ctx)
	pxPort, err := px.MappedPort(ctx, "3129/tcp")
	if err != nil {
		t.Fatal(err)
	}

	e := &xenv{siteStore: siteStore, visitProxy: "http://" + pxHost + ":" + pxPort.Port(), build: build, public: pub.Name, api: srv, brokers: brokers, pool: admin, worker: wk, intel: iw, renderer: rd, proxy: px, fixtures: fx, fixIP: fixIP,
		fixURL: "http://" + fxHost + ":" + fxPort.Port(),
		pgIP:   pgIP, startWorker: startWorker, auth: authSvc, runReports: runReports, mc: mc, objects: objects, svc: svc, pub: pub0}
	t.Cleanup(func() {
		if t.Failed() {
			dumpLogs(t, context.Background(), "extraction-worker", wk)
			dumpLogs(t, context.Background(), "intelligence-worker", iw)
			dumpLogs(t, context.Background(), "egress-proxy", px)
			dumpLogs(t, context.Background(), "extraction-renderer", rd)
		}
	})
	return e
}

func (e *xenv) call(t *testing.T, method, path string, body any, hdr map[string]string) (int, map[string]any, http.Header) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, e.api.URL+path, rd)
	req.Header.Set("Authorization", "Bearer "+e2eKey)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return resp.StatusCode, m, resp.Header
}

func (e *xenv) waitTerminal(t *testing.T, jobID string, timeout time.Duration) map[string]any {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		_, job, _ := e.call(t, "GET", "/v1/extractions/"+jobID, nil, nil)
		switch job["status"] {
		case "succeeded", "failed", "partially_succeeded":
			return job
		}
		if time.Now().After(deadline) {
			t.Fatalf("job %s not terminal after %s: %v", jobID, timeout, job)
		}
		time.Sleep(time.Second)
	}
}

func readTopic(t *testing.T, brokers []string, topic string, partitions int) []kafka.Message {
	t.Helper()
	var out []kafka.Message
	for p := 0; p < partitions; p++ {
		conn, err := kafka.DialLeader(context.Background(), "tcp", brokers[0], topic, p)
		if err != nil {
			t.Fatal(err)
		}
		last, err := conn.ReadLastOffset()
		if err != nil {
			t.Fatal(err)
		}
		for off := int64(0); off < last; {
			_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			if _, err := conn.Seek(off, kafka.SeekAbsolute); err != nil {
				t.Fatal(err)
			}
			batch := conn.ReadBatch(1, 10<<20)
			for {
				m, err := batch.ReadMessage()
				if err != nil {
					break
				}
				out = append(out, m)
				off = m.Offset + 1
			}
			_ = batch.Close()
		}
		_ = conn.Close()
	}
	return out
}

func sourcesByURL(job map[string]any) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, s := range job["sources"].([]any) {
		m := s.(map[string]any)
		out[m["url"].(string)] = m
	}
	return out
}

func errCodeOf(s map[string]any) string {
	le, _ := s["last_error"].(map[string]any)
	c, _ := le["code"].(string)
	return c
}

func TestExtractionPipeline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Minute)
	defer cancel()
	e := setupExtraction(t, ctx)
	fx := "http://" + fixHost

	t.Run("single URL end to end", func(t *testing.T) {
		code, job, hdr := e.call(t, "POST", "/v1/extractions", map[string]any{"urls": []string{fx + "/fixtures/article.html"}}, nil)
		if code != 202 || hdr.Get("Location") == "" {
			t.Fatalf("submit: %d %v", code, job)
		}
		job = e.waitTerminal(t, job["job_id"].(string), 2*time.Minute)
		src := job["sources"].([]any)[0].(map[string]any)
		if job["status"] != "succeeded" || src["source_type"] != "html" {
			t.Fatalf("job %v", job)
		}
		path := fmt.Sprintf("/v1/extractions/%s/sources/%s/result", job["job_id"], src["source_id"])
		code, res, _ := e.call(t, "GET", path, nil, nil)
		if code != 200 || res["title"] != "StreamScale Fixture Article" || res["schema_version"] != "extraction-result/1" {
			t.Fatalf("result %d %v", code, res)
		}
		if txt, _ := res["extracted_text"].(string); !strings.Contains(txt, "StreamScale extracts readable text") ||
			strings.Contains(txt, "must not appear") {
			t.Fatalf("text %q", txt)
		}
		if len(res["discovered_links"].([]any)) < 3 || len(res["artifacts"].([]any)) != 3 {
			t.Fatalf("links/artifacts: %v / %v", res["discovered_links"], res["artifacts"])
		}
		req, _ := http.NewRequest("GET", e.api.URL+strings.TrimSuffix(path, "result")+"artifacts/raw", nil)
		req.Header.Set("Authorization", "Bearer "+e2eKey)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/octet-stream" ||
			resp.Header.Get("X-Content-Type-Options") != "nosniff" || !bytes.Contains(raw, []byte("<title>StreamScale")) {
			t.Fatalf("raw artifact %d %v", resp.StatusCode, resp.Header)
		}
		sum := sha256.Sum256(raw)
		if res["content_hash"] != "sha256:"+hex.EncodeToString(sum[:]) {
			t.Fatal("content_hash does not match stored raw bytes")
		}
	})

	t.Run("API rejects SSRF targets at submission", func(t *testing.T) {
		for _, u := range []string{"http://127.0.0.1/", "http://169.254.169.254/latest/meta-data/", "http://[::1]/",
			"http://0x7f000001/", "http://postgres/", "http://" + e.pgIP + "/", "file:///etc/passwd",
			"http://user:pw@" + fixHost + "/"} {
			code, body, _ := e.call(t, "POST", "/v1/extractions", map[string]any{"urls": []string{u}}, nil)
			if code != 400 {
				t.Errorf("%s accepted: %d %v", u, code, body)
			}
		}
	})

	t.Run("batch with every outcome", func(t *testing.T) {
		urls := map[string]struct{ status, sourceType, code string }{
			fx + "/fixtures/data.json":                         {"succeeded", "json", ""},
			fx + "/fixtures/feed.xml":                          {"succeeded", "xml", ""},
			fx + "/fixtures/table.csv":                         {"succeeded", "csv", ""},
			fx + "/api/items?page=1":                           {"succeeded", "rest_api", ""},
			fx + "/redirect?to=/fixtures/article.html":         {"succeeded", "html", ""},
			fx + "/fixtures/mislabeled.pdf":                    {"succeeded", "pdf", ""},
			fx + "/fixtures/sample.pdf":                        {"succeeded", "pdf", ""},
			fx + "/fixtures/sample.docx":                       {"succeeded", "docx", ""},
			fx + "/fixtures/sample.xlsx":                       {"succeeded", "xlsx", ""},
			fx + "/fixtures/photo.jpg":                         {"succeeded", "image", ""},
			fx + "/fixtures/bundle.zip":                        {"succeeded", "zip", ""},
			fx + "/fixtures/encrypted.pdf":                     {"failed", "pdf", "encrypted_document"},
			fx + "/fixtures/zipslip.zip":                       {"failed", "zip", "archive_unsafe"},
			fx + "/fixtures/dtd.docx":                          {"failed", "docx", "archive_unsafe"},
			fx + "/status/404":                                 {"failed", "", "not_found"},
			fx + "/private/secret.html":                        {"failed", "", "robots_disallowed"},
			fx + "/redirect?to=/private/secret.html":           {"failed", "", "robots_disallowed"},
			fx + "/loop":                                       {"failed", "", "redirect_loop"},
			fx + "/huge":                                       {"failed", "", "response_too_large"},
			fx + "/gzip-bomb":                                  {"failed", "", "response_too_large"},
			fx + "/redirect?to=http://169.254.169.254/latest/": {"failed", "", "blocked_destination"},
			fx + "/redirect?to=http://" + dbAliasPv + "/":      {"failed", "", "blocked_destination"},
			"http://" + dbAliasPv + "/":                        {"failed", "", "blocked_destination"},
			fx + "/slow":                                       {"failed", "", "fetch_timeout"},
		}
		var list []string
		for u := range urls {
			list = append(list, u)
		}
		code, job, _ := e.call(t, "POST", "/v1/extractions", map[string]any{"urls": list},
			map[string]string{"Idempotency-Key": "batch-1"})
		if code != 202 {
			t.Fatalf("submit %d %v", code, job)
		}
		jobID := job["job_id"].(string)
		job = e.waitTerminal(t, jobID, 4*time.Minute)
		if job["status"] != "partially_succeeded" {
			t.Errorf("job status %v", job["status"])
		}
		by := sourcesByURL(job)
		for u, want := range urls {
			s := by[u]
			if s == nil {
				t.Errorf("%s missing", u)
				continue
			}
			got := errCodeOf(s)
			if s["status"] != want.status || got != want.code || (want.sourceType != "" && s["source_type"] != want.sourceType) {
				t.Errorf("%s: status=%v type=%v code=%q; want %+v", u, s["status"], s["source_type"], got, want)
			}
		}
		if s := by[fx+"/slow"]; s["attempts"].(float64) != 3 {
			t.Errorf("slow attempts %v, want 3 (bounded retries)", s["attempts"])
		}
		if s := by[fx+"/status/404"]; s["attempts"].(float64) != 1 {
			t.Errorf("permanent failure retried: attempts %v", s["attempts"])
		}

		// Idempotent replay returns the same job.
		code, again, hdr := e.call(t, "POST", "/v1/extractions", map[string]any{"urls": list},
			map[string]string{"Idempotency-Key": "batch-1"})
		if code != 200 || again["job_id"] != jobID || hdr.Get("Idempotent-Replayed") != "true" {
			t.Errorf("replay: %d %v", code, again["job_id"])
		}

		// Kafka: exactly one terminal event per source (after dedup on message_id), all schema-valid;
		// the retries-exhausted source is in the DLQ; permanent failures are not.
		// The worker publishes AFTER its database commit (at-least-once), so a job can look
		// terminal in PostgreSQL a moment before its last messages are on Kafka: wait for them.
		slowID := by[fx+"/slow"]["source_id"].(string)
		var problems []string
		deadline := time.Now().Add(20 * time.Second)
		for {
			problems = nil
			processed := map[string]map[string]bool{}
			for _, m := range readTopic(t, e.brokers, contract.TopicProcessed, 3) {
				if err := contract.Validate(contract.SchemaSourceProcessed, m.Value); err != nil {
					problems = append(problems, fmt.Sprintf("processed message invalid: %v", err))
				}
				var env contract.Envelope
				_ = json.Unmarshal(m.Value, &env)
				if env.JobID != jobID {
					continue
				}
				if processed[env.SourceID] == nil {
					processed[env.SourceID] = map[string]bool{}
				}
				processed[env.SourceID][env.MessageID] = true
				if len(m.Value) >= 64<<10 {
					problems = append(problems, fmt.Sprintf("message too large: %d", len(m.Value)))
				}
			}
			if len(processed) != len(urls) {
				problems = append(problems, fmt.Sprintf("processed events for %d sources, want %d", len(processed), len(urls)))
			}
			for sid, ids := range processed {
				if len(ids) != 1 {
					problems = append(problems, fmt.Sprintf("source %s has %d distinct terminal events", sid, len(ids)))
				}
			}
			var dlqSources []string
			for _, m := range readTopic(t, e.brokers, contract.TopicDLQ, 3) {
				for _, h := range m.Headers {
					if h.Key == "dlq.source_id" {
						dlqSources = append(dlqSources, string(h.Value))
					}
				}
			}
			if strings.Join(dlqSources, ",") != slowID {
				problems = append(problems, fmt.Sprintf("DLQ sources %v, want only the exhausted one %s", dlqSources, slowID))
			}
			var retries int
			for _, m := range readTopic(t, e.brokers, contract.TopicRetry, 6) {
				if err := contract.Validate(contract.SchemaJob, m.Value); err != nil {
					problems = append(problems, fmt.Sprintf("retry message invalid: %v", err))
				}
				if string(m.Key) == slowID {
					retries++
				}
			}
			if retries != 2 {
				problems = append(problems, fmt.Sprintf("retry messages for slow source: %d, want 2", retries))
			}
			if len(problems) == 0 || time.Now().After(deadline) {
				break
			}
			time.Sleep(500 * time.Millisecond)
		}
		for _, p := range problems {
			t.Error(p)
		}

		// Attempts are recorded once per attempt; results only for successes.
		var attempts, results int
		_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM extraction_attempts a JOIN extraction_sources s USING (source_id)
			WHERE s.job_id = $1`, jobID).Scan(&attempts)
		_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM extraction_results WHERE job_id = $1`, jobID).Scan(&results)
		wantResults := 0
		for _, w := range urls {
			if w.status == "succeeded" {
				wantResults++
			}
		}
		if attempts != len(urls)+2 || results != wantResults {
			t.Errorf("attempt rows %d (want %d), result rows %d (want %d)", attempts, len(urls)+2, results, wantResults)
		}

		// Document results carry the extracted content through the API.
		for u, check := range map[string]string{
			fx + "/fixtures/sample.pdf":  "StreamScale PDF fixture page one",
			fx + "/fixtures/sample.docx": "Quarterly Report",
			fx + "/fixtures/sample.xlsx": "eu-west-1",
			fx + "/fixtures/bundle.zip":  "=== page.html ===",
		} {
			s := by[u]
			_, res, _ := e.call(t, "GET", fmt.Sprintf("/v1/extractions/%s/sources/%s/result", jobID, s["source_id"]), nil, nil)
			if txt, _ := res["extracted_text"].(string); !strings.Contains(txt, check) {
				t.Errorf("%s: extracted_text missing %q", u, check)
			}
		}
		_, img, _ := e.call(t, "GET", fmt.Sprintf("/v1/extractions/%s/sources/%s/result", jobID, by[fx+"/fixtures/photo.jpg"]["source_id"]), nil, nil)
		exif := img["structured_data"].(map[string]any)["image"].(map[string]any)["exif"].(map[string]any)
		if exif["Make"] != "StreamScaleCam" || exif["GPSInfo"] != nil {
			t.Errorf("image exif %v (GPS must be stripped)", exif)
		}
	})

	t.Run("batch of 30 URLs", func(t *testing.T) {
		urls := make([]string, 30)
		for i := range urls {
			urls[i] = fmt.Sprintf("%s/fixtures/data.json?n=%d", fx, i)
		}
		code, job, _ := e.call(t, "POST", "/v1/extractions", map[string]any{"urls": urls}, nil)
		if code != 202 || len(job["sources"].([]any)) != 30 {
			t.Fatalf("submit %d", code)
		}
		job = e.waitTerminal(t, job["job_id"].(string), 3*time.Minute)
		if job["status"] != "succeeded" || job["succeeded_count"].(float64) != 30 {
			t.Fatalf("job %v succeeded=%v", job["status"], job["succeeded_count"])
		}
	})

	t.Run("sweeper recovers stuck dispatch and lost workers", func(t *testing.T) {
		// Simulate failures the API cannot see directly by seeding rows:
		//  a) Kafka was down at submit: source stuck in pending_dispatch.
		//  b) A worker died holding attempt 1: expired lease, attempts left → retry.
		//  c) A worker died holding the last attempt → failed + DLQ.
		seed := func(status string, attempts int, expiredLease bool) (jobID, sourceID string) {
			err := e.pool.QueryRow(ctx, `
				WITH j AS (
					INSERT INTO extraction_jobs (job_id, owner, api_key_id, request_hash, status, profile, render_mode, source_count, created_at)
					VALUES (gen_random_uuid(), 'key:e2e', 'e2e', 'seeded', 'queued', 'auto', 'auto', 1, now() - interval '1 minute')
					RETURNING job_id)
				INSERT INTO extraction_sources (source_id, job_id, position, submitted_url, normalized_url, status,
					attempts, max_attempts, lease_owner, lease_expires_at, updated_at)
				SELECT gen_random_uuid(), j.job_id, 0, $1, $1, $2, $3, 3,
					CASE WHEN $4 THEN 'dead-worker' END, CASE WHEN $4 THEN now() - interval '1 second' END,
					now() - interval '1 minute'
				FROM j RETURNING job_id::text, source_id::text`,
				fx+"/fixtures/data.json?seed="+status+fmt.Sprint(attempts), status, attempts, expiredLease).Scan(&jobID, &sourceID)
			if err != nil {
				t.Fatalf("seed: %v", err)
			}
			return jobID, sourceID
		}
		stuckJob, _ := seed("pending_dispatch", 0, false)
		lostJob, lostSrc := seed("running", 1, true)
		deadJob, deadSrc := seed("running", 3, true)

		if j := e.waitTerminal(t, stuckJob, 2*time.Minute); j["status"] != "succeeded" {
			t.Errorf("pending_dispatch source not dispatched by sweeper: %v", j)
		}
		j := e.waitTerminal(t, lostJob, 2*time.Minute)
		src := j["sources"].([]any)[0].(map[string]any)
		if j["status"] != "succeeded" || src["attempts"].(float64) != 2 {
			t.Errorf("lost-worker source: status %v attempts %v (want succeeded on attempt 2)", j["status"], src["attempts"])
		}
		var wid, code string
		_ = e.pool.QueryRow(ctx, `SELECT worker_id, error_code FROM extraction_attempts WHERE source_id = $1 AND attempt = 1`,
			lostSrc).Scan(&wid, &code)
		if wid != "sweeper" || code != "worker_lost" {
			t.Errorf("attempt 1 recorded as %q/%q, want sweeper/worker_lost", wid, code)
		}
		j = e.waitTerminal(t, deadJob, time.Minute)
		src = j["sources"].([]any)[0].(map[string]any)
		if j["status"] != "failed" || errCodeOf(src) != "worker_lost" {
			t.Errorf("exhausted lost worker: %v %v", j["status"], errCodeOf(src))
		}
		found := false
		for _, m := range readTopic(t, e.brokers, contract.TopicDLQ, 3) {
			for _, h := range m.Headers {
				if h.Key == "dlq.source_id" && string(h.Value) == deadSrc {
					found = true
				}
			}
		}
		if !found {
			t.Error("exhausted worker_lost source not in DLQ")
		}
	})

	t.Run("rendering, profiles and renderer isolation", func(t *testing.T) {
		submit := func(body map[string]any) map[string]any {
			code, job, _ := e.call(t, "POST", "/v1/extractions", body, nil)
			if code != 202 {
				t.Fatalf("submit %d %v", code, job)
			}
			return e.waitTerminal(t, job["job_id"].(string), 3*time.Minute)
		}
		result := func(job map[string]any, i int) map[string]any {
			src := job["sources"].([]any)[i].(map[string]any)
			_, res, _ := e.call(t, "GET", fmt.Sprintf("/v1/extractions/%s/sources/%s/result", job["job_id"], src["source_id"]), nil, nil)
			return res
		}
		// render=auto: the client-side page is detected and rendered.
		job := submit(map[string]any{"urls": []string{fx + "/fixtures/spa.html", fx + "/fixtures/news.html",
			fx + "/fixtures/product.html"}})
		if job["status"] != "succeeded" {
			t.Fatalf("job %v", job)
		}
		spa := result(job, 0)
		meta, _ := spa["metadata"].(map[string]any)
		if spa["source_type"] != "html_rendered" || spa["title"] != "StreamScale SPA Fixture" ||
			!strings.Contains(fmt.Sprint(spa["extracted_text"]), "Rendered Dashboard") || meta["rendered"] != true {
			t.Errorf("spa: type=%v title=%v text=%.80v meta=%v", spa["source_type"], spa["title"], spa["extracted_text"], meta)
		}
		news := result(job, 1)
		article, _ := news["structured_data"].(map[string]any)["article"].(map[string]any)
		if news["profile"] != "news" || article["headline"] != "Rivers Rise After Record Rain" ||
			strings.Contains(fmt.Sprint(news["extracted_text"]), "Subscribe now") {
			t.Errorf("news: profile=%v article=%v", news["profile"], article)
		}
		prod := result(job, 2)
		product, _ := prod["structured_data"].(map[string]any)["product"].(map[string]any)
		if prod["profile"] != "ecommerce" || product["name"] != "Trail Runner 2" || product["sku"] != "TR2-42" {
			t.Errorf("product: profile=%v product=%v", prod["profile"], product)
		}

		// render=never keeps the static (empty) page; render=always renders even static pages.
		never := result(submit(map[string]any{"urls": []string{fx + "/fixtures/spa.html?n=1"}, "render": "never"}), 0)
		if never["source_type"] != "html" || strings.Contains(fmt.Sprint(never["extracted_text"]), "Rendered Dashboard") {
			t.Errorf("render=never: %v %.80v", never["source_type"], never["extracted_text"])
		}
		always := result(submit(map[string]any{"urls": []string{fx + "/fixtures/article.html?n=2"}, "render": "always"}), 0)
		if always["source_type"] != "html_rendered" {
			t.Errorf("render=always: %v", always["source_type"])
		}

		// The SPA's own fetches to loopback and to an internal host were refused by the proxy
		// (Chromium's implicit loopback bypass is disabled).
		rc, err := e.proxy.Logs(ctx)
		if err != nil {
			t.Fatal(err)
		}
		logs, _ := io.ReadAll(rc)
		var loopback, internal bool
		for _, line := range strings.Split(string(logs), "\n") {
			if strings.Contains(line, `"host":"127.0.0.1"`) && strings.Contains(line, `"status":403`) {
				loopback = true
			}
			if strings.Contains(line, `"host":"`+dbAliasPv+`"`) && strings.Contains(line, `"status":403`) {
				internal = true
			}
		}
		if !loopback || !internal {
			t.Errorf("proxy did not refuse the browser's loopback (%v) / internal (%v) requests", loopback, internal)
		}

		// Renderer runs non-root with no effective capabilities, Chromium without --no-sandbox,
		// and has no direct network path.
		code, out, err := e.renderer.Exec(ctx, []string{"python", "-c", `
import os, socket
caps = dict(l.split(":\t") for l in open("/proc/self/status").read().splitlines() if l.startswith("Cap"))
nosandbox = 0
for pid in filter(str.isdigit, os.listdir("/proc")):
    try:
        args = open(f"/proc/{pid}/cmdline", "rb").read().split(b"\0")
    except OSError:
        continue
    nosandbox += b"--no-sandbox" in args
try:
    socket.create_connection(("` + e.fixIP + `", 80), timeout=3); direct = "CONNECTED"
except OSError:
    direct = "BLOCKED"
print(os.getuid(), caps["CapEff"].strip(), caps["CapBnd"].strip(), nosandbox, direct)
`}, tcexec.Multiplexed())
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(out)
		got := strings.Fields(string(b))
		if code != 0 || len(got) < 5 || got[0] == "0" || got[1] != "0000000000000000" ||
			got[2] != "0000000000040000" || got[3] != "0" || got[4] != "BLOCKED" {
			t.Errorf("renderer isolation (uid capEff capBnd no-sandbox direct): %q", b)
		}
	})

	phase8Subtests(t, ctx, e)
	phase9Subtests(t, ctx, e)
	phase10Subtests(t, ctx, e)
	phase102Subtests(t, ctx, e)
	phase113Subtests(t, ctx, e)
	phase103Subtests(t, ctx, e)
	phase13Subtests(t, ctx, e)
	phase132Subtests(t, ctx, e)
	phase133Subtests(t, ctx, e)
	phase151Subtests(t, ctx, e)
	phase152Subtests(t, ctx, e)
	phase153Subtests(t, ctx, e)
	gapsSubtests(t, ctx, e)
	phase141Subtests(t, ctx, e)
	phase142Subtests(t, ctx, e)

	t.Run("worker has no direct network path", func(t *testing.T) {
		for _, target := range []string{e.fixIP + ":80", "1.1.1.1:443"} {
			code, out, err := e.worker.Exec(ctx, []string{"python", "-c",
				"import socket,sys\ntry:\n socket.create_connection(('" + strings.Split(target, ":")[0] + "'," +
					strings.Split(target, ":")[1] + "),timeout=3)\n print('CONNECTED')\nexcept OSError as e:\n print('BLOCKED',type(e).__name__)"})
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(out)
			if code != 0 || !strings.Contains(string(b), "BLOCKED") {
				t.Errorf("direct connect to %s from worker: %s", target, b)
			}
		}
	})
}
