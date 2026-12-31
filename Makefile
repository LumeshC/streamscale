.PHONY: demo demo-stop country-db chart-check backup-test backup restore-check backup-prune pitr-status pitr-restore-check pitr-drill test test-unit test-e2e bench up down logs psql count topic status windows realtime redis-cli api dashboard-install dashboard-test dashboard-dev dashboard-build \
	test-extraction-e2e test-browser worker-image worker-lint worker-test worker-test-integration extraction-key extraction-logs lint \
	renderer-image renderer-lint renderer-test bench-extraction test-extraction-perf test-report-perf create-user list-users delete-user dead-letters replay-dead-letter discard-dead-letter \
	postgres-image intelligence-image intelligence-lint intelligence-test intelligence-test-integration ai-eval \
	guide-reports guide-eval-record guide-eval guide-eval-accept search-eval \
	staticcheck audit audit-go audit-python audit-npm scan-secrets scan-image scan-images workflow-lint \
	compact-events grafana-password up-monitoring down-monitoring monitoring-dashboards monitoring-check

# A repo-root .env (git-ignored) is passed to Compose when present, e.g. EXTRACTION_API_KEYS.
COMPOSE := docker compose -f infrastructure/docker/docker-compose.yml $(if $(wildcard .env),--env-file .env)

# CI adds GOTESTFLAGS=-race.
test-unit:
	go test $(GOTESTFLAGS) ./pkg/... ./migrations/ ./event-generator/... ./stream-processor/internal/... ./stream-processor/ ./analytics-api/ ./analytics-api/internal/... ./analytics-api/api/ ./egress-proxy/internal/... ./collector/... ./infrastructure/docker/ ./infrastructure/monitoring/ ./infrastructure/status/ ./infrastructure/security/...

# Colima users: DOCKER_HOST is set automatically when ~/.colima/default/docker.sock exists, unless it is
# already set (for example to the test VM: heavy tests must not run beside the live stack).
COLIMA_ENV := if [ -z "$$DOCKER_HOST" ] && [ -S "$$HOME/.colima/default/docker.sock" ]; then \
		export DOCKER_HOST="unix://$$HOME/.colima/default/docker.sock"; \
		export TESTCONTAINERS_DOCKER_SOCKET_OVERRIDE=/var/run/docker.sock; \
		export TESTCONTAINERS_RYUK_DISABLED=true; \
	fi

# PostgreSQL 16 (Alpine) with pgvector, used by Compose and by every test that starts PostgreSQL.
POSTGRES_IMAGE := streamscale-postgres:16-pgvector
postgres-image:
	@$(COLIMA_ENV); docker build -q -t $(POSTGRES_IMAGE) infrastructure/docker/postgres >/dev/null

# The extraction suite builds its images under fixed names; this removes only the ones a newer run
# replaced (untagged and carrying the suite's label).
E2E_PRUNE := docker image prune -f --filter label=streamscale.e2e=true

# Existing integration suites. The Phase 7 full-pipeline test builds several
# images and runs separately (make test-extraction-e2e).
test-e2e: postgres-image
	@$(COLIMA_ENV); \
	go test ./stream-processor/e2e ./analytics-api/e2e ./egress-proxy/e2e -count=1 -timeout 15m -skip 'TestExtraction|TestBrowser'

# Phase 7: API -> Kafka -> egress-proxy -> Python worker -> PostgreSQL + object store,
# against local fixture servers only (no external websites).
test-extraction-e2e: postgres-image
	@$(COLIMA_ENV); \
	go test ./analytics-api/e2e -run 'TestExtraction' -count=1 -timeout 30m -v; status=$$?; \
	$(E2E_PRUNE); exit $$status

# P1-5: people's journeys through the dashboard in a real browser, each page checked with axe (dashboard/e2e).
# After a failure, $(BROWSER_RESULTS) has screenshots and traces.
BROWSER_RESULTS := $(CURDIR)/.scans/browser-results.tgz
test-browser: postgres-image
	@$(COLIMA_ENV); mkdir -p $(dir $(BROWSER_RESULTS)); rm -f $(BROWSER_RESULTS); \
	BROWSER_RESULTS=$(BROWSER_RESULTS) go test ./analytics-api/e2e -run 'TestBrowser' -count=1 -timeout 30m -v; status=$$?; \
	$(E2E_PRUNE); exit $$status

bench:
	go test ./stream-processor/internal/analytics -bench=BenchmarkOnEvent -benchmem -count=3

# Phase 7.4: SSRF-check microbenchmarks and the opt-in end-to-end extraction measurement
# (local fixture pages; writes docs/benchmarks/phase-7-extraction.json).
bench-extraction:
	go test -run '^$$' -bench . -benchmem -count=3 ./pkg/netguard/ ./egress-proxy/internal/proxy/

test-extraction-perf: postgres-image
	@$(COLIMA_ENV); \
	EXTRACTION_PERF=1 EXTRACTION_PERF_OUT=$(CURDIR)/docs/benchmarks/phase-7-extraction.json \
	go test ./analytics-api/e2e -run 'TestExtractionPerf' -count=1 -timeout 45m -v; status=$$?; \
	$(E2E_PRUNE); exit $$status

# Duration of a 100-page website report and its effect on a user's job (docs/benchmarks/phase-13-reports.md).
test-report-perf: postgres-image
	@$(COLIMA_ENV); \
	SITE_REPORT_PERF=1 SITE_REPORT_PERF_OUT=$(CURDIR)/docs/benchmarks/phase-13-reports.json \
	go test ./analytics-api/e2e -run 'TestSiteReportPerf' -count=1 -timeout 45m -v; status=$$?; \
	$(E2E_PRUNE); exit $$status

# P1-4: scans the made-up websites and saves what the AI guide sees of their reports. Afterwards: make guide-eval-record.
guide-reports: postgres-image
	@$(COLIMA_ENV); \
	GUIDE_REPORTS_OUT=$(CURDIR)/intelligence-worker/eval/guide/reports.json \
	go test ./analytics-api/e2e -run 'TestGuideReports' -count=1 -timeout 45m -v; status=$$?; \
	$(E2E_PRUNE); exit $$status

test: test-unit test-e2e

up:
	$(COMPOSE) up --build -d

down:
	$(COMPOSE) --profile demo down -v

# P1-3: the generated e-commerce events and their analytics, for development. The page is in the dashboard's
# development server only (make dashboard-dev, as an admin). demo-stop goes back to the normal stack.
demo:
	DEMO_ANALYTICS=true $(COMPOSE) --profile demo up --build -d

demo-stop:
	$(COMPOSE) --profile demo rm --stop --force event-generator
	DEMO_ANALYTICS=false $(COMPOSE) up -d --no-deps analytics-api

# Phase 14: the country database of the visit collector, DB-IP Country Lite (CC BY 4.0; pages that show
# countries link to DB-IP.com). New every month; a running collector takes the new file by itself.
COUNTRY_DB_MONTH ?= $(shell date -u +%Y-%m)
country-db:
	@mkdir -p geo
	curl -fsSL --max-time 120 -o geo/country.mmdb.gz https://download.db-ip.com/free/dbip-country-lite-$(COUNTRY_DB_MONTH).mmdb.gz
	gunzip -c geo/country.mmdb.gz > geo/.country.tmp && go run ./collector/countrycheck geo/.country.tmp
	mv geo/.country.tmp geo/country.mmdb && rm geo/country.mmdb.gz

# ---- Phase 11.2: optional monitoring stack (Compose profile "monitoring") ----
MONITORING_SERVICES := prometheus alertmanager grafana postgres-exporter redis-exporter kafka-exporter otel-collector tempo
PROMTOOL := docker run --rm --entrypoint promtool -v $(CURDIR)/infrastructure/monitoring/prometheus:/etc/prometheus -w /etc/prometheus prom/prometheus:v3.16.0@sha256:e04987641b57704f408e31f6373ba4138ecf27cb4a165d24aabb6c38fddd0f06

# Writes a random Grafana admin password to .env (git-ignored) unless one is set; never prints it.
grafana-password:
	@touch .env; \
	if grep -q '^GRAFANA_ADMIN_PASSWORD=.' .env; then echo "GRAFANA_ADMIN_PASSWORD is already set in .env"; \
	else printf 'GRAFANA_ADMIN_PASSWORD=%s\n' "$$(openssl rand -hex 24)" >> .env; \
	echo "GRAFANA_ADMIN_PASSWORD added to .env (sign in to Grafana as admin; the value is only in .env)"; fi

up-monitoring:
	@grep -q '^GRAFANA_ADMIN_PASSWORD=.' .env 2>/dev/null || (echo "GRAFANA_ADMIN_PASSWORD is not set: run make grafana-password first" && exit 2)
	OTEL_ENABLED=true $(COMPOSE) --profile monitoring up --build -d
	@echo "Grafana http://127.0.0.1:3001  Prometheus http://127.0.0.1:9090  Alertmanager http://127.0.0.1:9093  Tempo http://127.0.0.1:3200"

# Stops the monitoring containers (data stays in its volumes).
down-monitoring:
	$(COMPOSE) --profile monitoring stop $(MONITORING_SERVICES)

# Regenerates the provisioned dashboards from build_dashboards.py.
monitoring-dashboards:
	python3 infrastructure/monitoring/grafana/build_dashboards.py

# Prometheus config and rules, rule unit tests, Alertmanager config, dashboard/rule metric checks,
# and that the dashboards match the generator.
monitoring-check:
	$(PROMTOOL) check config prometheus.yml
	$(PROMTOOL) test rules alerts_test.yml
	$(PROMTOOL) test rules slo_test.yml
	python3 infrastructure/monitoring/prometheus/slo_gen.py --check
	docker run --rm --entrypoint amtool -v $(CURDIR)/infrastructure/monitoring/alertmanager:/a prom/alertmanager:v0.35.1@sha256:4e3d029e69c7f61dd53a2b31a3dc427a2b81736cffca185c0854075e07969e36 check-config /a/alertmanager.yml
	docker run --rm -v $(CURDIR)/infrastructure/monitoring/otel-collector:/c otel/opentelemetry-collector:0.167.0@sha256:5aa3a4501ec3748a48ec7bc1558ce8803d8250f3f859cd8fbc789f3f771dac83 validate --config=/c/config.yml
	go test ./infrastructure/monitoring/ -count=1
	python3 infrastructure/monitoring/grafana/build_dashboards.py --check

logs:
	$(COMPOSE) logs -f stream-processor event-generator analytics-api

psql:
	$(COMPOSE) exec postgres psql -U streamscale -d streamscale

count:
	$(COMPOSE) exec postgres psql -U streamscale -d streamscale -c "SELECT COUNT(*) AS events FROM events;"

# Phase 12.5 backups of the Compose stack to BACKUP_DIR (default ~/streamscale-backups/compose),
# outside the Docker disk (docs/guides/backup.md). restore-check restores the newest into a throwaway database.
backup:
	infrastructure/docker/backup.sh backup

restore-check:
	infrastructure/docker/backup.sh restore-check

backup-prune:
	infrastructure/docker/backup.sh prune

# P1-2: restores of the Compose database to a point in time (docs/guides/backup.md#point-in-time-recovery).
# PITR_TIME: a time with its zone, e.g. 2026-12-22T01:02:03Z (default: the newest archived WAL).
pitr-status:
	infrastructure/docker/pitr.sh status

pitr-restore-check:
	infrastructure/docker/pitr.sh restore-check $(PITR_TIME)

# The drill runs in containers of its own, on the Docker of DOCKER_HOST (the test VM, never beside the live stack),
# and adds its result to docs/benchmarks/p1-2-pitr.jsonl.
pitr-drill:
	docker build -q -t $(POSTGRES_IMAGE) infrastructure/docker/postgres >/dev/null
	docker build -q -t streamscale-objectstore:1.12.0 infrastructure/docker/objectstore >/dev/null
	infrastructure/docker/pitr.sh drill | tee -a docs/benchmarks/p1-2-pitr.jsonl

# Returns the space of deleted events to the disk (docs/event-retention.md). Pauses the stream
# processor (Kafka holds new events) and needs free space for a copy of the remaining rows.
compact-events:
	@$(COMPOSE) stop stream-processor && \
	trap '$(COMPOSE) start stream-processor' EXIT && \
	$(COMPOSE) exec -T -e PGOPTIONS='-c lock_timeout=60s' postgres psql -v ON_ERROR_STOP=1 -U streamscale -d streamscale \
		-c "VACUUM (FULL, ANALYZE) processing_status" -c "VACUUM (FULL, ANALYZE) events" \
		-c "SELECT relname, pg_size_pretty(pg_total_relation_size(oid)) AS size FROM pg_class WHERE relname IN ('events', 'processing_status')"

topic:
	$(COMPOSE) exec kafka /opt/kafka/bin/kafka-topics.sh --bootstrap-server kafka:9092 --describe --topic events
	$(COMPOSE) exec kafka /opt/kafka/bin/kafka-topics.sh --bootstrap-server kafka:9092 --describe --topic events.dlq

status:
	$(COMPOSE) exec postgres psql -U streamscale -d streamscale -c "SELECT status, COUNT(*) FROM processing_status GROUP BY 1 ORDER BY 1;"

windows:
	$(COMPOSE) exec postgres psql -U streamscale -d streamscale -c "SELECT spec_name, window_start, event_count, events_per_second, purchases_per_minute, revenue, active_users FROM metrics_windows ORDER BY window_start DESC LIMIT 20;"

realtime:
	curl -s "http://127.0.0.1:8081/v1/realtime?window=60"; echo
	curl -s http://127.0.0.1:8081/v1/realtime/stats; echo

redis-cli:
	$(COMPOSE) exec redis redis-cli

api:
	curl -s http://127.0.0.1:8082/health; echo
	@echo "demo analytics (make demo) need an admin's API key: curl -H 'Authorization: Bearer <key>' http://127.0.0.1:8082/v1/demo/metrics/overview"

# Go + Python static checks.
lint: worker-lint renderer-lint intelligence-lint
	@test -z "$$(gofmt -l .)" || (gofmt -l . && echo "gofmt: files need formatting" && exit 1)
	go vet ./...
	$(MAKE) staticcheck

# ---- Phase 12.2: security checks (CI runs these same targets; docs/phase-12.md) ----
PYTHON_IMAGE := python:3.12.16-slim-bookworm@sha256:44cf1793efa7c7a476bb0f2cff81443f4a072c90c1cb127e2924933daa3e8c64
TRIVY_IMAGE := aquasec/trivy:0.77.0@sha256:6c905f47039ccead7e05e9c452b9a880e02d5a410d7eb6b70fa71fd9f7f54a36
GITLEAKS_IMAGE := zricethezav/gitleaks:v8.30.1@sha256:c00b6bd0aeb3071cbcb79009cb16a60dd9e0a7c60e2be9ab65d25e6bc8abbb7f
ACTIONLINT_IMAGE := rhysd/actionlint:1.7.12@sha256:b1934ee5f1c509618f2508e6eb47ee0d3520686341fec936f3b79331f9315667
AUDIT := go run ./infrastructure/security/audit
SCANS := .scans

staticcheck:
	go run honnef.co/go/tools/cmd/staticcheck@2026.2.2 ./...

# Known vulnerabilities in dependencies. Exceptions: infrastructure/security/exceptions.yaml.
audit: audit-go audit-python audit-npm

audit-go:
	@mkdir -p $(SCANS)
	go run golang.org/x/vuln/cmd/govulncheck@v1.10.0 -format json ./... > $(SCANS)/go.json
	$(AUDIT) -tool govulncheck < $(SCANS)/go.json

# pip-audit and npm audit exit 1 when they find something; the audit command decides, and it
# refuses a report that is missing or incomplete.
audit-python:
	@mkdir -p $(SCANS); for d in extraction-worker extraction-renderer intelligence-worker; do \
		echo "$$d"; docker run --rm -v $(CURDIR)/$$d:/w:ro $(PYTHON_IMAGE) sh -c \
			'pip -q --disable-pip-version-check install --root-user-action ignore pip-audit==2.10.1 >&2 && pip-audit -r /w/requirements-dev.txt -f json --progress-spinner off' \
			> $(SCANS)/$$d.json; \
		$(AUDIT) -tool pip-audit < $(SCANS)/$$d.json || exit 1; done

audit-npm:
	@mkdir -p $(SCANS); docker run --rm -v $(CURDIR)/dashboard:/app:ro -w /app $(NODE_IMAGE) npm audit --json > $(SCANS)/npm.json; \
	$(AUDIT) -tool npm < $(SCANS)/npm.json

# Secrets anywhere in the git history (never prints them).
scan-secrets:
	docker run --rm -v $(CURDIR):/repo:ro $(GITLEAKS_IMAGE) git /repo --redact --no-banner -v --gitleaks-ignore-path /repo/.gitleaksignore

# Fails on critical or high vulnerabilities that have a fix: make scan-image IMAGE=name:tag
scan-image:
	@test -n "$(IMAGE)" || (echo "usage: make scan-image IMAGE=name:tag" && exit 2)
	$(AUDIT) -tool exceptions
	docker run --rm -v streamscale-trivy-cache:/root/.cache -v /var/run/docker.sock:/var/run/docker.sock \
		-v $(CURDIR)/infrastructure/security/exceptions.yaml:/exceptions.yaml:ro $(TRIVY_IMAGE) \
		image --quiet --scanners vuln,secret --ignore-unfixed --severity HIGH,CRITICAL --exit-code 1 --ignorefile /exceptions.yaml $(IMAGE)

# Builds and scans every image of infrastructure/images.json, or one: make scan-images NAME=egress-proxy
# On GitHub (CI is set) a failed build is repeated: package mirrors time out there. A finding never is.
scan-images:
	@mkdir -p $(SCANS); python3 -c 'import json; [print(i["name"], i["context"], i["dockerfile"], i["target"]) for i in json.load(open("infrastructure/images.json")) if "$(NAME)" in ("", i["name"])]' | \
	{ n=0; while read -r name context file target; do n=$$((n+1)); \
		$${CI:+infrastructure/retry.sh} docker build -t streamscale-scan-$$name -f $$file $${target:+--target $$target} $$context </dev/null >$(SCANS)/build.log 2>&1 || \
			{ tail -60 $(SCANS)/build.log; echo "building $$name failed"; exit 1; }; \
		$(MAKE) --no-print-directory scan-image IMAGE=streamscale-scan-$$name </dev/null || exit 1; \
		docker rmi streamscale-scan-$$name >/dev/null; done; \
	test $$n -gt 0 || { echo "no image named $(NAME)"; exit 2; }; }

# Syntax, shell scripts and security of the GitHub workflows.
# The Helm chart: lint, schemas, the production guard and the release's digest file (runs in Docker).
chart-check:
	infrastructure/helm/check.sh

# Backup retention and checksums, and restore retries against a simulated cluster. Needs Python 3.11+.
backup-test:
	python3 -m unittest discover -s infrastructure/helm/streamscale/tests

workflow-lint:
	docker run --rm -v $(CURDIR):/repo:ro -w /repo $(ACTIONLINT_IMAGE) -color
	docker run --rm -v $(CURDIR)/.github:/repo/.github:ro $(PYTHON_IMAGE) sh -c \
		'pip -q --disable-pip-version-check install --root-user-action ignore zizmor==1.33.1 && zizmor --offline --config /repo/.github/zizmor.yml /repo/.github'

# ---- dashboard (React + TypeScript) ----
# Runs Node in Docker, so no local Node.js install is needed. With Node 24
# installed you can instead run the npm scripts in ./dashboard directly.
# -it only when attached to a terminal (CI and agents have no TTY).
NODE := docker run --rm $(shell [ -t 0 ] && echo -it) -v $(CURDIR)/dashboard:/app -w /app
NODE_IMAGE := node:24.24.0-alpine3.24

dashboard-install:
	$(NODE) $(NODE_IMAGE) npm ci

dashboard-test:
	$(NODE) $(NODE_IMAGE) sh -c "npm run typecheck && npm test"

dashboard-build:
	$(NODE) $(NODE_IMAGE) npm run build

# Dev server with hot reload on http://localhost:5173, proxying /api to the
# analytics-api on the host (start the backend with `make up` first).
dashboard-dev:
	$(NODE) -p 127.0.0.1:5173:5173 --add-host=host.docker.internal:host-gateway \
		-e API_TARGET=http://host.docker.internal:8082 $(NODE_IMAGE) npm run dev

# ---- extraction (Phase 7) ----
# The Python worker's tools run in Docker; no local Python 3.12 needed.
WORKER_TEST_IMAGE := streamscale-extraction-worker-test
WORKER_RUN := docker run --rm -v $(CURDIR):/repo $(WORKER_TEST_IMAGE)

worker-image:
	docker build -q --target test -t $(WORKER_TEST_IMAGE) -f extraction-worker/Dockerfile . >/dev/null

worker-lint: worker-image
	$(WORKER_RUN) sh -c "ruff check src tests && ruff format --check src tests && mypy"

worker-test: worker-image
	$(WORKER_RUN) pytest -q tests/unit

# PostgreSQL/Kafka/object-store semantics of the worker against real containers.
worker-test-integration: worker-image postgres-image
	docker run --rm -v $(CURDIR):/repo -v /var/run/docker.sock:/var/run/docker.sock \
		-e TESTCONTAINERS_RYUK_DISABLED=true -e TESTCONTAINERS_HOST_OVERRIDE=host.docker.internal \
		--add-host=host.docker.internal:host-gateway $(WORKER_TEST_IMAGE) pytest -q -m integration tests/integration

# Phase 8: create a dashboard account (prompts for the password; never pass it as an argument).
#   make create-user EMAIL=ada@example.com [ROLE=admin]
create-user:
	@test -n "$(EMAIL)" || (echo "usage: make create-user EMAIL=you@example.com [ROLE=admin|user]" && exit 2)
	$(COMPOSE) exec $(shell [ -t 0 ] || echo -T) analytics-api streamscale-admin create-user --email "$(EMAIL)" --role "$(or $(ROLE),user)"

list-users:
	$(COMPOSE) exec -T analytics-api streamscale-admin list-users

# Phase 10.2: delete an account and all of its data (asks you to type the email again).
#   make delete-user EMAIL=ada@example.com
delete-user:
	@test -n "$(EMAIL)" || (echo "usage: make delete-user EMAIL=you@example.com" && exit 2)
	$(COMPOSE) exec analytics-api streamscale-admin delete-user --email "$(EMAIL)"

# Phase 10.3: dead letters (extraction.dlq / intelligence.dlq).
#   make dead-letters [STATUS=open|replayed|discarded|all]
#   make replay-dead-letter ID=42      make discard-dead-letter ID=42 [NOTE="why"]
dead-letters:
	$(COMPOSE) exec -T analytics-api streamscale-admin dead-letters --status "$(or $(STATUS),open)"

replay-dead-letter:
	@test -n "$(ID)" || (echo "usage: make replay-dead-letter ID=42" && exit 2)
	$(COMPOSE) exec -T analytics-api streamscale-admin replay-dead-letter --id "$(ID)"

discard-dead-letter:
	@test -n "$(ID)" || (echo "usage: make discard-dead-letter ID=42 [NOTE=why]" && exit 2)
	$(COMPOSE) exec -T analytics-api streamscale-admin discard-dead-letter --id "$(ID)" --note "$(NOTE)"

# Prints a new extraction API key and the EXTRACTION_API_KEYS line (sha256 hash only) for .env.
extraction-key:
	@key=$$(openssl rand -hex 32); \
	hash=$$(printf '%s' "$$key" | openssl dgst -sha256 -r | cut -d' ' -f1); \
	echo "API key (give to the client; it is not stored anywhere): $$key"; \
	echo "Add to .env: EXTRACTION_API_KEYS=local:$$hash"

extraction-logs:
	$(COMPOSE) logs -f analytics-api egress-proxy extraction-worker extraction-renderer

# ---- AI content intelligence (Phase 9, Python in Docker) ----
INTEL_TEST_IMAGE := streamscale-intelligence-worker-test
INTEL_RUN := docker run --rm -v $(CURDIR):/repo $(INTEL_TEST_IMAGE)

intelligence-image:
	docker build -q --target test -t $(INTEL_TEST_IMAGE) -f intelligence-worker/Dockerfile . >/dev/null

intelligence-lint: intelligence-image
	$(INTEL_RUN) sh -c "ruff check src tests eval && ruff format --check src tests eval && mypy"

intelligence-test: intelligence-image
	$(INTEL_RUN) pytest -q tests/unit

# Queue, lease and usage semantics against real PostgreSQL with pgvector.
intelligence-test-integration: intelligence-image postgres-image
	docker run --rm -v $(CURDIR):/repo -v /var/run/docker.sock:/var/run/docker.sock \
		-e TESTCONTAINERS_RYUK_DISABLED=true -e TESTCONTAINERS_HOST_OVERRIDE=host.docker.internal \
		--add-host=host.docker.internal:host-gateway $(INTEL_TEST_IMAGE) pytest -q -m integration tests/integration

# Phase 9 evaluation against the local models (Ollama on the host); writes measured results.
ai-eval: intelligence-image
	docker run --rm -v $(CURDIR):/repo --add-host=host.docker.internal:host-gateway \
		-e AI_OLLAMA_URL=$(or $(AI_OLLAMA_URL),http://host.docker.internal:11434) \
		-e AI_TEXT_MODEL=$(or $(AI_TEXT_MODEL),llama3.2:3b) -e AI_EMBED_MODEL=$(or $(AI_EMBED_MODEL),nomic-embed-text) \
		$(INTEL_TEST_IMAGE) python -m eval.run_eval --out /repo/docs/benchmarks/phase-9-eval.json

# P1-4: how good the website guide is, on the reports of 32 made-up websites (docs/p1-4-ai-quality.md). Recording
# asks the local model; the check replays the recording and needs none. CI runs the same check with the unit tests.
GUIDE_RESULTS := /repo/docs/benchmarks/p1-4-guide-eval.json
OLLAMA_RUN := docker run --rm -v $(CURDIR):/repo --add-host=host.docker.internal:host-gateway \
	-e AI_OLLAMA_URL=$(or $(AI_OLLAMA_URL),http://host.docker.internal:11434) \
	-e AI_TEXT_MODEL=$(or $(AI_TEXT_MODEL),llama3.2:3b) -e AI_EMBED_MODEL=$(or $(AI_EMBED_MODEL),nomic-embed-text) \
	$(INTEL_TEST_IMAGE)

guide-eval-record: intelligence-image
	$(OLLAMA_RUN) python -m eval.guide_eval record --out $(GUIDE_RESULTS)

guide-eval: intelligence-image
	$(INTEL_RUN) python -m eval.guide_eval check --out $(GUIDE_RESULTS)

guide-eval-accept: intelligence-image
	$(INTEL_RUN) python -m eval.guide_eval accept --out $(GUIDE_RESULTS)

search-eval: intelligence-image
	$(OLLAMA_RUN) python -m eval.search_eval --out /repo/docs/benchmarks/p1-4-search-eval.json

# ---- renderer (Playwright, in Docker) ----
RENDERER_TEST_IMAGE := streamscale-renderer-test
RENDERER_RUN := docker run --rm -v $(CURDIR):/repo $(RENDERER_TEST_IMAGE)

renderer-image:
	docker build -q --target test -t $(RENDERER_TEST_IMAGE) -f extraction-renderer/Dockerfile . >/dev/null

renderer-lint: renderer-image
	$(RENDERER_RUN) sh -c "ruff check src tests && ruff format --check src tests && mypy"

renderer-test: renderer-image
	$(RENDERER_RUN) pytest -q
