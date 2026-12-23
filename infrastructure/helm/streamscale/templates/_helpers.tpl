{{/* Names and labels */}}
{{- define "ss.fullname" -}}{{ .Release.Name }}{{- end -}}

{{- define "ss.labels" -}}
app.kubernetes.io/name: streamscale
app.kubernetes.io/instance: {{ .root.Release.Name }}
app.kubernetes.io/component: {{ .component }}
app.kubernetes.io/version: {{ .root.Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .root.Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .root.Chart.Name .root.Chart.Version }}
{{- end -}}

{{- define "ss.selector" -}}
app.kubernetes.io/instance: {{ .root.Release.Name }}
app.kubernetes.io/component: {{ .component }}
{{- end -}}

{{- define "ss.svc" -}}{{ printf "%s-%s" .root.Release.Name .component }}{{- end -}}

{{/* Fully qualified service address, so it works from the renderer namespace too. */}}
{{- define "ss.host" -}}{{ printf "%s-%s.%s.svc.cluster.local" .root.Release.Name .component .root.Release.Namespace }}{{- end -}}

{{/* Image reference: by digest when known (always in production), else by tag. */}}
{{- define "ss.image" -}}
{{- $root := .root -}}
{{- include "ss.guard" $root -}}
{{- $digest := index $root.Values.image.digests .name | default "" -}}
{{- if $digest -}}
{{- if not (regexMatch "^sha256:[0-9a-f]{64}$" $digest) -}}{{ fail (printf "image.digests.%s must be sha256: and 64 hex digits, without the image name (got %q)" .name $digest) }}{{- end -}}
{{ printf "%s/%s@%s" $root.Values.image.repository .name $digest }}
{{- else if eq $root.Values.environment "production" -}}
{{ fail (printf "production needs image.digests.%s (images are deployed by digest)" .name) }}
{{- else if not $root.Values.image.tag -}}
{{ fail "image.tag is required when an image has no digest" }}
{{- else -}}
{{ printf "%s/%s:%s" $root.Values.image.repository .name $root.Values.image.tag }}
{{- end -}}
{{- end -}}

{{/* Connection addresses */}}
{{- define "ss.kafkaBrokers" -}}
{{- if .Values.infra.builtin -}}{{ include "ss.host" (dict "root" . "component" "kafka") }}:9092{{- else -}}{{ required "kafka.brokers is required" .Values.kafka.brokers }}{{- end -}}
{{- end -}}
{{- define "ss.redisAddr" -}}
{{- if .Values.infra.builtin -}}{{ include "ss.host" (dict "root" . "component" "redis") }}:6379{{- else -}}{{ required "redis.addr is required" .Values.redis.addr }}{{- end -}}
{{- end -}}
{{- define "ss.s3Endpoint" -}}
{{- if .Values.infra.builtin -}}http://{{ include "ss.host" (dict "root" . "component" "objectstore") }}:7070{{- else -}}{{ required "s3.endpoint is required" .Values.s3.endpoint }}{{- end -}}
{{- end -}}

{{/* Where browsers reach the collector; empty: websites cannot be connected. */}}
{{- define "ss.collectorUrl" -}}
{{- with .Values.workloads.collector -}}
{{- if and .enabled .publicUrl -}}{{ .publicUrl }}
{{- else if .enabled -}}https://{{ required "ingress.collectorHost (or workloads.collector.publicUrl) is required" $.Values.ingress.collectorHost }}{{- end -}}
{{- end -}}
{{- end -}}

{{/* Restricted Pod Security: pod and container security contexts */}}
{{- define "ss.podSecurity" -}}
runAsNonRoot: true
runAsUser: {{ .uid }}
runAsGroup: {{ .gid | default .uid }}
fsGroup: {{ .gid | default .uid }}
seccompProfile:
  type: RuntimeDefault
{{- end -}}
{{- define "ss.containerSecurity" -}}
allowPrivilegeEscalation: false
readOnlyRootFilesystem: {{ if hasKey . "readOnly" }}{{ .readOnly }}{{ else }}true{{ end }}
capabilities:
  drop: [ALL]
{{- end -}}

{{/* Environment shared by the application services */}}
{{- define "ss.env.common" -}}
- name: LOG_LEVEL
  value: {{ .Values.config.logLevel | quote }}
- name: OTEL_ENABLED
  value: {{ .Values.config.otel.enabled | quote }}
{{- with .Values.config.otel.endpoint }}
- name: OTEL_EXPORTER_OTLP_ENDPOINT
  value: {{ . | quote }}
{{- end }}
{{- end -}}

{{- define "ss.env.kafka" -}}
- name: KAFKA_BROKERS
  value: {{ include "ss.kafkaBrokers" . | quote }}
{{- range $k, $v := .Values.kafka.extraEnv }}
- name: {{ $k }}
  value: {{ $v | quote }}
{{- end }}
{{- with .Values.kafka.saslSecret.name }}
- name: KAFKA_SASL_USERNAME
  valueFrom: {secretKeyRef: {name: {{ . }}, key: {{ $.Values.kafka.saslSecret.usernameKey }}}}
- name: KAFKA_SASL_PASSWORD
  valueFrom: {secretKeyRef: {name: {{ . }}, key: {{ $.Values.kafka.saslSecret.passwordKey }}}}
{{- end }}
{{- end -}}

{{/* DATABASE_URL of a service: its own role (P0-3), or the owner's without roles. (dict "root" . "role" "api") */}}
{{- define "ss.env.db" -}}
{{- $db := .root.Values.database -}}
- name: DATABASE_URL
{{- if and $db.roles.enabled .role }}
  valueFrom: {secretKeyRef: {name: {{ $db.roles.secret.name }}, key: {{ .role }}}}
{{- else }}
  valueFrom: {secretKeyRef: {name: {{ $db.secret.name }}, key: {{ $db.secret.key }}}}
{{- end }}
{{- end -}}

{{/* The setup job's addresses of every service's role, which it creates and grants (P0-3). */}}
{{- define "ss.env.dbRoles" -}}
{{- $db := .Values.database -}}
{{- if $db.roles.enabled }}
{{- range $r := list "processor" "api" "worker" "intelligence" "backup" }}
- name: DB_ROLE_{{ upper $r }}_URL
  valueFrom: {secretKeyRef: {name: {{ $db.roles.secret.name }}, key: {{ $r }}}}
{{- end }}
{{- end }}
{{- end -}}

{{- define "ss.env.redis" -}}
- name: REDIS_ENABLED
  value: "true"
- name: REDIS_ADDR
  value: {{ include "ss.redisAddr" . | quote }}
- name: REDIS_PASSWORD
  valueFrom: {secretKeyRef: {name: {{ .Values.redis.secret.name }}, key: {{ .Values.redis.secret.key }}}}
{{- end -}}

{{/* P1-2: where wal-g keeps the built-in PostgreSQL's WAL and base backups. */}}
{{- define "ss.env.walg" -}}
- {name: WALG_S3_PREFIX, value: {{ printf "s3://%s/postgres" .Values.infra.postgres.walArchive.bucket | quote }}}
- {name: AWS_ENDPOINT, value: {{ include "ss.s3Endpoint" . | quote }}}
- {name: AWS_REGION, value: us-east-1}
- {name: AWS_S3_FORCE_PATH_STYLE, value: "true"}
- {name: WALG_COMPRESSION_METHOD, value: lz4}
- name: AWS_ACCESS_KEY_ID
  valueFrom: {secretKeyRef: {name: {{ .Values.s3.secret.name }}, key: {{ .Values.s3.secret.accessKeyKey }}}}
- name: AWS_SECRET_ACCESS_KEY
  valueFrom: {secretKeyRef: {name: {{ .Values.s3.secret.name }}, key: {{ .Values.s3.secret.secretKeyKey }}}}
{{- end -}}

{{- define "ss.env.s3" -}}
- name: S3_ENDPOINT
  value: {{ include "ss.s3Endpoint" . | quote }}
- name: S3_BUCKET
  value: {{ .Values.s3.bucket | quote }}
- name: S3_ACCESS_KEY_ID
  valueFrom: {secretKeyRef: {name: {{ .Values.s3.secret.name }}, key: {{ .Values.s3.secret.accessKeyKey }}}}
- name: S3_SECRET_ACCESS_KEY
  valueFrom: {secretKeyRef: {name: {{ .Values.s3.secret.name }}, key: {{ .Values.s3.secret.secretKeyKey }}}}
{{- end -}}

{{/* HTTP probes on one port: readiness, liveness and a startup allowance. */}}
{{- define "ss.probes" -}}
startupProbe:
  httpGet: {path: {{ .live }}, port: {{ .port }}}
  periodSeconds: 5
  failureThreshold: {{ .startupFailures | default 36 }}
livenessProbe:
  httpGet: {path: {{ .live }}, port: {{ .port }}}
  periodSeconds: 10
  timeoutSeconds: 5
  failureThreshold: 6
readinessProbe:
  httpGet: {path: {{ .ready }}, port: {{ .port }}}
  periodSeconds: 5
  timeoutSeconds: 5
  failureThreshold: 3
{{- end -}}

{{/* Production guard: run before anything else renders. */}}
{{- define "ss.guard" -}}
{{- if not (has .Values.environment (list "local" "production")) -}}
{{ fail "environment must be local or production" }}
{{- end -}}
{{- if eq .Values.environment "production" -}}
{{- if .Values.infra.builtin -}}{{ fail "production refuses the built-in infrastructure: set kafka.brokers, redis.addr, s3.endpoint and the database Secret" }}{{- end -}}
{{- if not .Values.config.cookieSecure -}}{{ fail "production needs config.cookieSecure=true (HTTPS)" }}{{- end -}}
{{- if not .Values.database.roles.enabled -}}{{ fail "production needs database.roles.enabled: every service with its own database role" }}{{- end -}}
{{- if .Values.workloads.eventGenerator.enabled -}}{{ fail "the event generator writes synthetic events: not in production" }}{{- end -}}
{{- if .Values.demoAnalytics -}}{{ fail "demoAnalytics shows generated events: not in production" }}{{- end -}}
{{- if not .Values.ingress.tlsSecret -}}{{ fail "production needs ingress.tlsSecret" }}{{- end -}}
{{- if .Values.workloads.collector.enabled -}}
{{- if or (not .Values.ingress.collectorHost) (not .Values.ingress.collectorTlsSecret) -}}{{ fail "production needs ingress.collectorHost and ingress.collectorTlsSecret for the collector" }}{{- end -}}
{{- if eq .Values.ingress.collectorHost .Values.ingress.host -}}{{ fail "ingress.collectorHost must not be the dashboard's host" }}{{- end -}}
{{- if not .Values.workloads.collector.trustedProxies -}}{{ fail "production needs workloads.collector.trustedProxies: behind the ingress all visitors would share one address" }}{{- end -}}
{{- end -}}
{{- if .Values.testing.enabled -}}{{ fail "testing.enabled opens the egress proxy to a fixture server: test clusters only" }}{{- end -}}
{{- with .Values.config.accounts -}}
{{- if not (hasPrefix "https://" .publicUrl) -}}{{ fail "production needs config.accounts.publicUrl with https:// (links in account emails)" }}{{- end -}}
{{- if and .smtp.addr (eq .smtp.tls "none") -}}{{ fail "production refuses config.accounts.smtp.tls=none: account emails carry sign-in links" }}{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{/* Pod settings every workload shares: own service account without an API token, priority, pool. */}}
{{- define "ss.podCommon" -}}
serviceAccountName: {{ include "ss.svc" . }}
automountServiceAccountToken: false
enableServiceLinks: false
{{- if .root.Values.priorityClasses.create }}
priorityClassName: {{ .root.Release.Name }}-{{ if .heavy }}heavy{{ else }}standard{{ end }}
{{- end }}
{{- if .heavy }}
{{- with .root.Values.pools.heavy.nodeSelector }}
nodeSelector: {{- toYaml . | nindent 2 }}
{{- end }}
{{- with .root.Values.pools.heavy.tolerations }}
tolerations: {{- toYaml . | nindent 2 }}
{{- end }}
{{- end }}
{{- end -}}

{{/* Rolling updates that never drop below the wanted copies. */}}
{{- define "ss.strategy" -}}
strategy:
  type: RollingUpdate
  rollingUpdate: {maxUnavailable: 0, maxSurge: 1}
{{- end -}}

{{/* Production refuses the development credentials that the local secrets helper or Compose use. */}}
{{- define "ss.guardSecrets" -}}
{{- if eq .Values.environment "production" -}}
{{- $db := lookup "v1" "Secret" .Release.Namespace .Values.database.secret.name -}}
{{- if $db -}}
{{- $url := index $db.data .Values.database.secret.key | default "" | b64dec -}}
{{- if or (contains "streamscale:streamscale@" $url) (contains "local-only" $url) -}}{{ fail "production refuses the development database password" }}{{- end -}}
{{- end -}}
{{- $s3 := lookup "v1" "Secret" .Release.Namespace .Values.s3.secret.name -}}
{{- if $s3 -}}
{{- $key := index $s3.data .Values.s3.secret.secretKeyKey | default "" | b64dec -}}
{{- if or (eq $key "streamscale-dev-secret") (hasPrefix "local-only" $key) -}}{{ fail "production refuses the development object store key" }}{{- end -}}
{{- end -}}
{{- $roles := lookup "v1" "Secret" .Release.Namespace .Values.database.roles.secret.name -}}
{{- range $k, $v := ($roles.data | default dict) -}}
{{- if regexMatch ":local-[a-z]+-db-password@" (b64dec $v) -}}{{ fail "production refuses the development database role passwords" }}{{- end -}}
{{- end -}}
{{- with index (lookup "v1" "Secret" .Release.Namespace .Values.database.roles.secret.name) "metadata" -}}
{{- if eq (index (.labels | default dict) "streamscale.io/local-only" | default "") "true" -}}{{ fail "production refuses secrets created by infrastructure/k8s/local.sh" }}{{- end -}}
{{- end -}}
{{- with index (lookup "v1" "Secret" .Release.Namespace .Values.database.secret.name) "metadata" -}}
{{- if eq (index (.labels | default dict) "streamscale.io/local-only" | default "") "true" -}}{{ fail "production refuses secrets created by infrastructure/k8s/local.sh" }}{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
