#!/usr/bin/env bash
# Checks the Helm chart without a cluster (`make chart-check`, on every push): lint, Kubernetes
# schemas, the digest file that release.yml writes, and that the production guard refuses what it should.
# KEDA's resources have no schema here; the cluster job of verify.yml installs them for real.
set -euo pipefail

HELM_IMAGE=alpine/helm:4.3.3@sha256:7a67b35df96f2ebc295072d4748a82853224c8ea70eed5aaddc107482d0589ba
KUBECONFORM_IMAGE=ghcr.io/yannh/kubeconform:v0.8.0@sha256:faffaf43f95aa6425306e1ab8d6fcad72acb9049158f38e574c085ea1ec0f64e
KUBERNETES="1.30.0 1.35.0" # the oldest supported (docs/guides/deployment.md) and a recent one

ROOT=$(cd "$(dirname "$0")/../.." && pwd)
# Inside the repository: Docker on a Mac mounts only folders below the home directory.
mkdir -p "$ROOT/.scans"
OUT=$(mktemp -d "$ROOT/.scans/chart.XXXXXX")
trap 'rm -rf "$OUT"' EXIT

helm() { docker run --rm --network none -v "$ROOT/infrastructure/helm/streamscale:/chart:ro" -v "$OUT:/out:ro" "$HELM_IMAGE" "$@"; }
fail() { echo "chart-check: $*" >&2; exit 1; }

# A production deployment as in docs/guides/deployment.md, with the digest file of a release.
cat >"$OUT/production.yaml" <<'EOF'
kafka: {brokers: "kafka.example:9094"}
redis: {addr: "redis.example:6379"}
s3: {endpoint: "https://s3.example"}
ingress: {host: "streamscale.example", collectorHost: "stats.example", collectorTlsSecret: "stats-tls"}
workloads: {collector: {enabled: true, trustedProxies: ["10.1.0.0/16"]}}
networkPolicy: {externalBackends: [{cidr: "10.9.0.0/16", ports: [5432, 9094, 6379, 443]}]}
backup: {enabled: true}
config: {accounts: {publicUrl: "https://streamscale.example", smtp: {addr: "smtp.example:587", from: "StreamScale <no-reply@streamscale.example>", secret: {name: smtp}}}}
EOF
i=0
jq -r '.[].name' "$ROOT/infrastructure/images.json" | while read -r name; do
	i=$((i + 1))
	printf '%s sha256:%064x\n' "$name" "$i"
done >"$OUT/digests.txt"
"$ROOT/infrastructure/image-values.sh" ghcr.io/example/streamscale <"$OUT/digests.txt" >"$OUT/digests.json"
production=(-f /chart/values-production.yaml -f /out/production.yaml -f /out/digests.json)

helm lint --strict --quiet /chart -f /chart/values-local.yaml
helm lint --strict --quiet /chart "${production[@]}"
helm template ss /chart -n streamscale -f /chart/values-local.yaml >"$OUT/local.out"
helm template ss /chart -n streamscale "${production[@]}" >"$OUT/production.out"
for version in $KUBERNETES; do
	for f in local production; do
		docker run --rm -i "$KUBECONFORM_IMAGE" -strict -summary -kubernetes-version "$version" \
			-skip ScaledObject,TriggerAuthentication <"$OUT/$f.out" || fail "$f values: not valid for Kubernetes $version"
	done
done

# Every production image is repository/name@digest with the digest of that name.
grep -oE '^ +(- )?image: .*' "$OUT/production.out" | sed 's/.*image: //; s/"//g' | sort -u >"$OUT/images"
[ -s "$OUT/images" ] || fail "no images in the production render"
while read -r image; do
	name=${image##*/}; name=${name%%@*}
	[ "$image" = "ghcr.io/example/streamscale/$name@$(awk -v n="$name" '$1 == n {print $2}' "$OUT/digests.txt")" ] ||
		fail "unexpected production image $image"
done <"$OUT/images"
echo "chart-check: $(wc -l <"$OUT/images" | tr -d ' ') production images by digest"

# Staging (P0-4, local.sh staging): every released image by its signed digest, only the never-released test images
# by the local tag, and pulled when missing.
helm template ss /chart -n streamscale -f /chart/values-local.yaml -f /chart/values-staging.yaml -f /out/digests.json >"$OUT/staging.out"
grep -oE '^ +(- )?image: .*' "$OUT/staging.out" | sed 's/.*image: //; s/"//g' | sort -u >"$OUT/staging-images"
while read -r image; do
	name=${image##*/}; name=${name%%[@:]*}
	case $image in
	*:local) [[ "$name" =~ ^(fixture-server|loadtest)$ ]] || fail "staging uses a local build of $name" ;;
	*) [ "$image" = "ghcr.io/example/streamscale/$name@$(awk -v n="$name" '$1 == n {print $2}' "$OUT/digests.txt")" ] ||
		fail "unexpected staging image $image" ;;
	esac
done <"$OUT/staging-images"
missing=$(comm -23 "$OUT/images" "$OUT/staging-images")
[ -z "$missing" ] || fail "staging lacks production images: $missing"
grep -qE 'imagePullPolicy: Never' "$OUT/staging.out" && fail "staging would never pull the released images"
echo "chart-check: staging uses $(grep -c '@sha256:' "$OUT/staging-images") released images by digest"

# The collector is open to everyone: it may open connections to Kafka, DNS (a rule for all) and the egress proxy, no more.
policy=$(awk 'BEGIN {RS = "---\n"} /kind: NetworkPolicy/ && /name: ss-collector\n/' "$OUT/production.out" | sed -n '/^  egress:/,$p')
[ "$(grep -oE 'port: [0-9]+' <<<"$policy" | sort -u | tr '\n' ' ')" = "port: 3128 port: 9094 " ] || fail "the collector may reach more or less than Kafka and the egress proxy: $policy"
grep -q 'component: egress-proxy' <<<"$policy" || fail "port 3128 of the collector's policy is not the egress proxy"
deployment=$(awk 'BEGIN {RS = "---\n"} /kind: Deployment/ && /name: ss-collector\n/' "$OUT/production.out")
grep -q KAFKA_BROKERS <<<"$deployment" || fail "no collector in the production render"
if grep -E 'DATABASE|REDIS|S3_|API_KEYS' <<<"$deployment"; then fail "the collector has settings it must not know"; fi

# The API sends account emails: it gets the SMTP settings, its login from the Secret, and a way to the mail server.
api=$(awk 'BEGIN {RS = "---\n"} /kind: Deployment/ && /name: ss-analytics-api\n/' "$OUT/production.out")
for v in API_PUBLIC_URL API_SMTP_ADDR API_SMTP_FROM; do grep -q "$v" <<<"$api" || fail "the API lacks $v"; done
grep -A1 'name: API_SMTP_PASSWORD' <<<"$api" | grep -q 'secretKeyRef' || fail "the SMTP password is not from a Secret"
mailpolicy=$(helm template ss /chart -n streamscale "${production[@]}" --set networkPolicy.mailServer.cidr=203.0.113.0/24 |
	awk 'BEGIN {RS = "---\n"} /kind: NetworkPolicy/ && /name: ss-analytics-api\n/')
grep -A1 '203.0.113.0/24' <<<"$mailpolicy" | grep -q 'port: 587' || fail "the API may not reach the mail server: $mailpolicy"

# P1-3: no demo analytics in production.
grep -A1 'name: DEMO_ANALYTICS' <<<"$api" | grep -q '"false"' || fail "the production API serves the demo analytics"

# P1-1: the API runs as two deployments of one image. The serving pods start no background loop; the background
# pod runs them, opens only its ops port, and gets neither the mail settings nor the service keys.
grep -A1 'name: API_ROLE' <<<"$api" | grep -q 'value: serve' || fail "the serving API is not API_ROLE=serve"
bgapi=$(awk 'BEGIN {RS = "---\n"} /kind: Deployment/ && /name: ss-analytics-api-background\n/' "$OUT/production.out")
[ -n "$bgapi" ] || fail "no background API in the production render"
grep -A1 'name: API_ROLE' <<<"$bgapi" | grep -q 'value: background' || fail "the background API is not API_ROLE=background"
if grep -E 'API_SMTP|EXTRACTION_API_KEYS|containerPort: 8082' <<<"$bgapi"; then fail "the background API has settings or a port it must not have"; fi
grep -q 'replicas: 1' <<<"$bgapi" || fail "the background API does not run one copy"
grep -q 'path: /readyz, port: ops' <<<"$bgapi" || fail "the background API's readiness is not on its ops port"
if awk 'BEGIN {RS = "---\n"} /kind: HorizontalPodAutoscaler/ && /name: ss-analytics-api-background\n/' "$OUT/production.out" | grep -q .; then
	fail "the background API is autoscaled"
fi
bgpolicy=$(helm template ss /chart -n streamscale "${production[@]}" --set networkPolicy.mailServer.cidr=203.0.113.0/24 \
	--set networkPolicy.monitoringNamespace=monitoring | awk 'BEGIN {RS = "---\n"} /kind: NetworkPolicy/ && /name: ss-analytics-api-background\n/')
if grep -q '203.0.113.0/24' <<<"$bgpolicy"; then fail "the background API may reach the mail server"; fi
grep -B3 'port: 3129' <<<"$bgpolicy" | grep -q 'component: egress-proxy' || fail "the background API cannot check websites"
for comp in analytics-api analytics-api-background; do
	helm template ss /chart -n streamscale "${production[@]}" --set networkPolicy.monitoringNamespace=monitoring |
		awk -v n="name: ss-$comp" 'BEGIN {RS = "---\n"} /kind: NetworkPolicy/ && index($0, n "\n")' |
		grep -A1 'kubernetes.io/metadata.name: monitoring' | grep -q 'port: 8092' || fail "monitoring cannot read the metrics of $comp"
done

# P0-3: every service logs in with its own database role; only the setup job gets the owner's address.
for svc in stream-processor:processor analytics-api:api analytics-api-background:api extraction-pages:worker extraction-documents:worker; do
	d=$(awk -v n="name: ss-${svc%%:*}" 'BEGIN {RS = "---\n"} /kind: Deployment/ && index($0, n "\n")' "$OUT/production.out")
	grep -A1 'name: DATABASE_URL' <<<"$d" | grep -q "name: streamscale-database-roles, key: ${svc#*:}}" ||
		fail "${svc%%:*} does not use its own database role"
done
grep -A1 'name: DATABASE_URL' "$OUT/production.out" | grep -c 'name: streamscale-database, key: url' | grep -qx 1 ||
	fail "the owner's database address is given to more than the setup job"
grep -q 'name: DB_ROLE_BACKUP_URL' "$OUT/production.out" || fail "the setup job does not create the roles"
awk 'BEGIN {RS = "---\n"} /kind: Deployment/ && /name: ss-stream-processor\n/' "$OUT/production.out" |
	grep -A1 'name: DATABASE_MIGRATE' | grep -q '"false"' || fail "the processor would migrate with its own role"

# The production guard and the digest script refuse what they should, with the expected message.
refused() { # expected message, helm arguments...
	local want=$1 got; shift
	if got=$(helm template ss /chart -n streamscale "${production[@]}" "$@" 2>&1 >/dev/null); then fail "accepted: $*"; fi
	grep -qF -- "$want" <<<"$got" || fail "refused $* with another message: $got"
	echo "chart-check: refused ($want)"
}
refused "built-in infrastructure" --set infra.builtin=true
refused "config.cookieSecure" --set config.cookieSecure=false
refused "database.roles.enabled" --set database.roles.enabled=false
ai=$(helm template ss /chart -n streamscale "${production[@]}" --set workloads.intelligenceWorker.enabled=true --set config.ai.ollamaUrl=http://ollama.example:11434 |
	awk 'BEGIN {RS = "---\n"} /kind: Deployment/ && /name: ss-intelligence-worker\n/')
grep -A1 'name: DATABASE_URL' <<<"$ai" | grep -q 'key: intelligence}' || fail "the AI worker does not use its own database role"
refused "event generator" --set workloads.eventGenerator.enabled=true
refused "demoAnalytics" --set demoAnalytics=true
refused "ingress.tlsSecret" --set ingress.tlsSecret=
refused "test clusters only" --set testing.enabled=true
refused "config.accounts.publicUrl with https://" --set config.accounts.publicUrl=http://streamscale.example
refused "config.accounts.smtp.tls=none" --set config.accounts.smtp.tls=none
refused "ingress.collectorHost and ingress.collectorTlsSecret" --set ingress.collectorTlsSecret=
refused "must not be the dashboard" --set ingress.collectorHost=streamscale.example
refused "workloads.collector.trustedProxies" --set workloads.collector.trustedProxies=null
refused "kafka.brokers is required" --set kafka.brokers=
refused "exceeds the partitions" --set workloads.streamProcessor.autoscaling.maxReplicas=99
refused "production needs image.digests.analytics-api" --set image.digests.analytics-api=
refused "without the image name" --set "image.digests.analytics-api=ghcr.io/example/streamscale/analytics-api@sha256:$(printf '%064x' 1)"
refused "without the image name" --set image.digests.analytics-api=latest

bad() { # description; digest lines on stdin
	if "$ROOT/infrastructure/image-values.sh" ghcr.io/example/streamscale >/dev/null 2>&1; then fail "image-values.sh accepted $1"; fi
}
sed 1d "$OUT/digests.txt" | bad "a missing image"
sed '1s/sha256:/sha256:x/' "$OUT/digests.txt" | bad "an invalid digest"
sed '1p' "$OUT/digests.txt" | bad "an image twice"
echo "chart-check: ok"
