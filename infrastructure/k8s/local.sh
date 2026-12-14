#!/usr/bin/env bash
# Local Kubernetes cluster for StreamScale (Phase 12.3, decision D1): a Colima VM of its own,
# separate from the Compose stack. Every command names the cluster's contexts explicitly, so it
# never touches the Docker VM that runs Compose.
#
#   infrastructure/k8s/local.sh start      start the VM (4 CPUs, 6 GB) with k3s
#   infrastructure/k8s/local.sh images     build every image inside the cluster VM (tag "local")
#   infrastructure/k8s/local.sh deploy     namespaces, secrets, seccomp profile, Helm release
#   infrastructure/k8s/local.sh up         images + deploy
#   infrastructure/k8s/local.sh status     pods, autoscalers and jobs
#   infrastructure/k8s/local.sh stop       stop the VM (data stays)
#
# Load and failure tests: infrastructure/k8s/tests.sh (Phase 12.4).
set -euo pipefail

PROFILE=${K8S_PROFILE:-streamscale-k8s}
KCTX=colima-$PROFILE
DCTX=colima-$PROFILE
NS=${K8S_NAMESPACE:-streamscale}
RNS=${K8S_RENDERER_NAMESPACE:-streamscale-renderer}
RELEASE=${K8S_RELEASE:-ss}
REPO=ghcr.io/lumeshc/streamscale
ROOT=$(cd "$(dirname "$0")/../.." && pwd)
CHART=$ROOT/infrastructure/helm/streamscale
KEDA_VERSION=2.21.1

k() { kubectl --context "$KCTX" "$@"; }
d() { docker --context "$DCTX" "$@"; }

start() {
	if colima status --profile "$PROFILE" >/dev/null 2>&1; then echo "VM $PROFILE is running"; else
		colima start --profile "$PROFILE" --kubernetes --runtime docker --cpu 4 --memory 6 --disk 40 \
			--vm-type vz --mount-type virtiofs
		# colima switches the default Docker context to the new VM; Compose stays the default.
		docker context use colima >/dev/null
	fi
	if ! helm --kube-context "$KCTX" status keda -n keda >/dev/null 2>&1; then
		helm repo add kedacore https://kedacore.github.io/charts >/dev/null
		helm repo update kedacore >/dev/null
		helm --kube-context "$KCTX" upgrade --install keda kedacore/keda --version "$KEDA_VERSION" \
			-n keda --create-namespace --wait --timeout 5m
	fi
}

images() {
	# One at a time: the VM has 6 GB, and the Go builds need most of it.
	python3 -c 'import json; [print(i["name"], i["context"], i["dockerfile"], i["target"]) for i in json.load(open("'"$ROOT"'/infrastructure/images.json"))]' |
		while read -r name context file target; do
			echo "== $name"
			d build -q -t "$REPO/$name:local" -f "$ROOT/$file" ${target:+--target "$target"} "$ROOT/$context" </dev/null >/dev/null
		done
	# Test-only images for the load and failure tests (values-local.yaml: testing.enabled); never released.
	echo "== fixture-server, loadtest (tests only)"
	d build -q -t "$REPO/fixture-server:local" -f "$ROOT/analytics-api/e2e/testdata/fixture-server/Dockerfile" "$ROOT" >/dev/null
	d build -q -t "$REPO/loadtest:local" -f "$ROOT/loadtest/Dockerfile" "$ROOT" >/dev/null
	d image prune -f >/dev/null
	d images "$REPO/*" --format '{{.Repository}}:{{.Tag}} {{.Size}}'
}

namespaces() {
	# Restricted Pod Security everywhere except the renderer (Chromium sandbox, see the chart).
	k apply -f - <<EOF
apiVersion: v1
kind: Namespace
metadata:
  name: $NS
  labels:
    pod-security.kubernetes.io/enforce: restricted
    pod-security.kubernetes.io/warn: restricted
    pod-security.kubernetes.io/audit: restricted
---
apiVersion: v1
kind: Namespace
metadata:
  name: $RNS
  labels:
    pod-security.kubernetes.io/enforce: baseline
    pod-security.kubernetes.io/warn: restricted
    pod-security.kubernetes.io/audit: restricted
EOF
}

secrets() {
	# Random passwords, created once and never printed. Labelled local-only: the chart's
	# production setting refuses them.
	if k -n "$NS" get secret streamscale-database >/dev/null 2>&1; then echo "secrets exist"; return; fi
	local pg redis s3
	pg=$(openssl rand -hex 24); redis=$(openssl rand -hex 24); s3=$(openssl rand -hex 24)
	k -n "$NS" create secret generic streamscale-database --from-literal=password="$pg" \
		--from-literal=url="postgres://streamscale:$pg@$RELEASE-postgres.$NS.svc.cluster.local:5432/streamscale?sslmode=disable" \
		--dry-run=client -o yaml | k label --local -f - streamscale.io/local-only=true -o yaml | k apply -f - >/dev/null
	k -n "$NS" create secret generic streamscale-redis --from-literal=password="$redis" \
		--dry-run=client -o yaml | k label --local -f - streamscale.io/local-only=true -o yaml | k apply -f - >/dev/null
	k -n "$NS" create secret generic streamscale-s3 --from-literal=access-key=streamscale-local \
		--from-literal=secret-key="$s3" \
		--dry-run=client -o yaml | k label --local -f - streamscale.io/local-only=true -o yaml | k apply -f - >/dev/null
	echo "secrets created"
}

seccomp() {
	# The renderer's Localhost seccomp profile must exist on the node before its pod starts.
	colima ssh --profile "$PROFILE" -- sudo sh -c \
		'mkdir -p /var/lib/kubelet/seccomp/profiles && cat > /var/lib/kubelet/seccomp/profiles/streamscale-renderer.json' \
		<"$ROOT/extraction-renderer/seccomp_profile.json"
}

deploy() {
	namespaces
	secrets
	seccomp
	helm --kube-context "$KCTX" upgrade --install "$RELEASE" "$CHART" -n "$NS" \
		-f "$CHART/values-local.yaml" --wait --timeout 15m "$@"
}

status() {
	k get pods -n "$NS" -o wide
	k get pods -n "$RNS" -o wide
	k get scaledobjects,hpa -n "$NS"
	k get hpa -n "$RNS"
	k get jobs -n "$NS"
}

case "${1:-}" in
start) start ;;
images) images ;;
deploy) shift; deploy "$@" ;;
up) start; images; deploy ;;
status) status ;;
stop) colima stop --profile "$PROFILE" ;;
*) sed -n '2,12p' "$0"; exit 2 ;;
esac
