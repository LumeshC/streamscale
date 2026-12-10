.PHONY: test test-unit test-e2e bench up down logs psql count topic status windows realtime redis-cli api dashboard-install dashboard-test dashboard-dev dashboard-build \
	test-extraction-e2e worker-image worker-lint worker-test worker-test-integration extraction-key extraction-logs lint \
	renderer-image renderer-lint renderer-test bench-extraction test-extraction-perf create-user list-users delete-user dead-letters replay-dead-letter discard-dead-letter \
	postgres-image intelligence-image intelligence-lint intelligence-test intelligence-test-integration ai-eval \
	compact-events grafana-password up-monitoring down-monitoring monitoring-dashboards monitoring-check

# A repo-root .env (git-ignored) is passed to Compose when present, e.g. EXTRACTION_API_KEYS.
COMPOSE := docker compose -f infrastructure/docker/docker-compose.yml $(if $(wildcard .env),--env-file .env)

test-unit:
	go test ./pkg/... ./event-generator/... ./stream-processor/internal/... ./stream-processor/ ./analytics-api/ ./analytics-api/internal/... ./analytics-api/api/ ./egress-proxy/... ./infrastructure/monitoring/

# Colima users: DOCKER_HOST is set automatically when ~/.colima/default/docker.sock exists.
COLIMA_ENV := if [ -S "$$HOME/.colima/default/docker.sock" ]; then \
		export DOCKER_HOST="unix://$$HOME/.colima/default/docker.sock"; \
		export TESTCONTAINERS_DOCKER_SOCKET_OVERRIDE=/var/run/docker.sock; \
		export TESTCONTAINERS_RYUK_DISABLED=true; \
	fi

# PostgreSQL 16 (Alpine) with pgvector, used by Compose and by every test that starts PostgreSQL.
POSTGRES_IMAGE := streamscale-postgres:16-pgvector
postgres-image:
	@$(COLIMA_ENV); docker build -q -t $(POSTGRES_IMAGE) infrastructure/docker/postgres >/dev/null

# Existing integration suites. The Phase 7 full-pipeline test builds several
# images and runs separately (make test-extraction-e2e).
test-e2e: postgres-image
	@$(COLIMA_ENV); \
	go test ./stream-processor/e2e ./analytics-api/e2e ./egress-proxy/e2e -count=1 -timeout 15m -skip 'TestExtraction'

# Phase 7: API -> Kafka -> egress-proxy -> Python worker -> PostgreSQL + object store,
# against local fixture servers only (no external websites).
test-extraction-e2e: postgres-image
	@$(COLIMA_ENV); \
	go test ./analytics-api/e2e -run 'TestExtraction' -count=1 -timeout 30m -v

bench:
	go test ./stream-processor/internal/analytics -bench=BenchmarkOnEvent -benchmem -count=3

# Phase 7.4: SSRF-check microbenchmarks and the opt-in end-to-end extraction measurement
# (local fixture pages; writes docs/benchmarks/phase-7-extraction.json).
bench-extraction:
	go test -run '^$$' -bench . -benchmem -count=3 ./pkg/netguard/ ./egress-proxy/internal/proxy/

test-extraction-perf: postgres-image
	@$(COLIMA_ENV); \
	EXTRACTION_PERF=1 EXTRACTION_PERF_OUT=$(CURDIR)/docs/benchmarks/phase-7-extraction.json \
	go test ./analytics-api/e2e -run 'TestExtractionPerf' -count=1 -timeout 45m -v

test: test-unit test-e2e

up:
	$(COMPOSE) up --build -d

down:
	$(COMPOSE) down -v

# ---- Phase 11.2: optional monitoring stack (Compose profile "monitoring") ----
MONITORING_SERVICES := prometheus alertmanager grafana postgres-exporter redis-exporter kafka-exporter otel-collector tempo
PROMTOOL := docker run --rm --entrypoint promtool -v $(CURDIR)/infrastructure/monitoring/prometheus:/etc/prometheus -w /etc/prometheus prom/prometheus:v2.55.1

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
# and that the committed dashboards match the generator.
monitoring-check:
	$(PROMTOOL) check config prometheus.yml
	$(PROMTOOL) test rules alerts_test.yml
	docker run --rm --entrypoint amtool -v $(CURDIR)/infrastructure/monitoring/alertmanager:/a prom/alertmanager:v0.27.0 check-config /a/alertmanager.yml
	docker run --rm -v $(CURDIR)/infrastructure/monitoring/otel-collector:/c otel/opentelemetry-collector:0.114.0 validate --config=/c/config.yml
	go test ./infrastructure/monitoring/ -count=1
	@python3 infrastructure/monitoring/grafana/build_dashboards.py >/dev/null && \
	git diff --quiet -- infrastructure/monitoring/grafana/dashboards || \
	(echo "dashboards differ from build_dashboards.py output (run make monitoring-dashboards and commit)" && exit 1)

logs:
	$(COMPOSE) logs -f stream-processor event-generator analytics-api

psql:
	$(COMPOSE) exec postgres psql -U streamscale -d streamscale

count:
	$(COMPOSE) exec postgres psql -U streamscale -d streamscale -c "SELECT COUNT(*) AS events FROM events;"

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
	curl -s http://127.0.0.1:8082/metrics/overview; echo

# Go + Python static checks.
lint: worker-lint renderer-lint intelligence-lint
	@test -z "$$(gofmt -l .)" || (gofmt -l . && echo "gofmt: files need formatting" && exit 1)
	go vet ./...

# ---- dashboard (React + TypeScript) ----
# Runs Node in Docker, so no local Node.js install is needed. With Node 20+
# installed you can instead run the npm scripts in ./dashboard directly.
# -it only when attached to a terminal (CI and agents have no TTY).
NODE := docker run --rm $(shell [ -t 0 ] && echo -it) -v $(CURDIR)/dashboard:/app -w /app
NODE_IMAGE := node:20.18.1-alpine

dashboard-install:
	$(NODE) $(NODE_IMAGE) npm ci

dashboard-test:
	$(NODE) $(NODE_IMAGE) sh -c "npm run typecheck && npm test"

dashboard-build:
	$(NODE) $(NODE_IMAGE) npm run build

# Dev server with hot reload on http://localhost:5173, proxying /api to the
# analytics-api on the host (start the backend with `make up` first).
dashboard-dev:
	$(NODE) -p 5173:5173 --add-host=host.docker.internal:host-gateway \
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

# ---- renderer (Playwright, in Docker) ----
RENDERER_TEST_IMAGE := streamscale-renderer-test
RENDERER_RUN := docker run --rm -v $(CURDIR):/repo $(RENDERER_TEST_IMAGE)

renderer-image:
	docker build -q --target test -t $(RENDERER_TEST_IMAGE) -f extraction-renderer/Dockerfile . >/dev/null

renderer-lint: renderer-image
	$(RENDERER_RUN) sh -c "ruff check src tests && ruff format --check src tests && mypy"

renderer-test: renderer-image
	$(RENDERER_RUN) pytest -q
