#!/usr/bin/env bash
# Local Kubernetes cluster for StreamScale (Phase 12.3, decision D1): a Colima VM of its own,
# separate from the Compose stack. Every command names the cluster's contexts explicitly, so it
# never touches the Docker VM that runs Compose.
#
#   infrastructure/k8s/local.sh start      start the VM (4 CPUs, 6 GB) with k3s
#   infrastructure/k8s/local.sh images     build every image inside the cluster VM (tag "local")
#   infrastructure/k8s/local.sh deploy     namespaces, secrets, seccomp profile, Helm release; restarts pods
#                                          whose local image was rebuilt
#   infrastructure/k8s/local.sh up         images + deploy
#   infrastructure/k8s/local.sh staging VERSION
#                                          staging (P0-4): checks the signatures of a published version and
#                                          deploys its images by digest instead of local builds; then run
#                                          infrastructure/k8s/tests.sh smoke
#   infrastructure/k8s/local.sh status     pods, autoscalers and jobs
#   infrastructure/k8s/local.sh stop       stop the VM (data stays)
#
# Load, failure and smoke tests: infrastructure/k8s/tests.sh (Phase 12.4).
#
# RUNNER_K3S=1 (the "Temporary cluster" job of .github/workflows/verify.yml): k3s runs on the machine itself
# instead of in a Colima VM, with the same version and options. Throwaway Linux machines only.
set -euo pipefail

PROFILE=${K8S_PROFILE:-streamscale-k8s}
if [ -n "${RUNNER_K3S:-}" ]; then
	KCTX=default DCTX=default
	export KUBECONFIG=/etc/rancher/k3s/k3s.yaml
else
	KCTX=colima-$PROFILE DCTX=colima-$PROFILE
fi
NS=${K8S_NAMESPACE:-streamscale}
RNS=${K8S_RENDERER_NAMESPACE:-streamscale-renderer}
RELEASE=${K8S_RELEASE:-ss}
REPO=ghcr.io/lumeshc/streamscale
ROOT=$(cd "$(dirname "$0")/../.." && pwd)
CHART=$ROOT/infrastructure/helm/streamscale
KEDA_VERSION=2.21.1
K3S_VERSION=v1.35.0+k3s1 # for RUNNER_K3S; the version of the Colima cluster
K3S_SHA256=959c9310a6ab893958d1c95bc5d7609de9d7884630c8832180f059369b6dc331

k() { kubectl --context "$KCTX" "$@"; }
d() { docker --context "$DCTX" "$@"; }

# Runs a command as root on the cluster's machine.
node() { if [ -n "${RUNNER_K3S:-}" ]; then sudo "$@"; else colima ssh --profile "$PROFILE" -- sudo "$@"; fi; }

start_k3s() {
	[ "$(uname -s)" = Linux ] && [ "${CI:-}" = true ] || { echo "RUNNER_K3S is for throwaway CI machines" >&2; exit 2; }
	curl -fsSL --retry 3 -o /tmp/k3s "https://github.com/k3s-io/k3s/releases/download/${K3S_VERSION/+/%2B}/k3s"
	echo "$K3S_SHA256  /tmp/k3s" | sha256sum -c -
	sudo install -m 755 /tmp/k3s /usr/local/bin/k3s
	# The cgroup driver that k3s uses, as in the Colima VM.
	sudo mkdir -p /etc/docker
	{ sudo cat /etc/docker/daemon.json 2>/dev/null || echo '{}'; } |
		jq '."exec-opts" = ["native.cgroupdriver=cgroupfs"]' | sudo tee /tmp/daemon.json >/dev/null
	sudo mv /tmp/daemon.json /etc/docker/daemon.json
	sudo systemctl restart docker
	sudo modprobe br_netfilter
	# The pinned Helm of the chart check, not the machine's.
	local image id
	image=$(sed -n 's/^HELM_IMAGE=//p' "$ROOT/infrastructure/helm/check.sh")
	id=$(docker create "$image")
	docker cp "$id:/usr/bin/helm" /tmp/helm
	docker rm "$id" >/dev/null
	sudo install -m 755 /tmp/helm /usr/local/bin/helm
	sudo systemd-run --unit=k3s --property=Delegate=yes --property=KillMode=process --property=LimitNOFILE=1048576 \
		/usr/local/bin/k3s server --docker --disable=traefik --write-kubeconfig-mode=644
	local i
	for i in $(seq 60); do k get nodes 2>/dev/null | grep -q ' Ready' && return; sleep 3; done
	sudo journalctl -u k3s --no-pager | tail -50
	return 1
}

start() {
	if [ -n "${RUNNER_K3S:-}" ]; then start_k3s; elif colima status --profile "$PROFILE" >/dev/null 2>&1; then echo "VM $PROFILE is running"; else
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

roles_secret() {
	# P0-3: one database role per service, each with its own random password (never printed). The setup job creates
	# the roles from these addresses.
	if k -n "$NS" get secret streamscale-database-roles >/dev/null 2>&1; then return; fi
	local args=() r
	for r in processor api worker intelligence backup; do
		args+=(--from-literal="$r=postgres://ss_$r:$(openssl rand -hex 24)@$RELEASE-postgres.$NS.svc.cluster.local:5432/streamscale?sslmode=disable")
	done
	k -n "$NS" create secret generic streamscale-database-roles "${args[@]}" \
		--dry-run=client -o yaml | k label --local -f - streamscale.io/local-only=true -o yaml | k apply -f - >/dev/null
	echo "database role secret created"
}

secrets() {
	# Random passwords, created once and never printed. Labelled local-only: the chart's
	# production setting refuses them.
	roles_secret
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
	node sh -c \
		'mkdir -p /var/lib/kubelet/seccomp/profiles && cat > /var/lib/kubelet/seccomp/profiles/streamscale-renderer.json' \
		<"$ROOT/extraction-renderer/seccomp_profile.json"
}

deploy() {
	namespaces
	secrets
	seccomp
	helm --kube-context "$KCTX" upgrade --install "$RELEASE" "$CHART" -n "$NS" \
		-f "$CHART/values-local.yaml" --wait --timeout 15m "$@"
	refresh
}

# Local builds keep the tag "local", so Helm sees no change and running pods keep the previous image.
# Restarts the workloads with a pod on another image than the one the tag names now; does nothing otherwise.
refresh() {
	local ns pods kind name image running current stale
	for ns in "$NS" "$RNS"; do
		pods=$(k -n "$ns" get pods --field-selector=status.phase=Running -o json | jq -r '
			.items[] | select(.metadata.deletionTimestamp == null) | .metadata.ownerReferences[0] as $o
			| select($o.kind == "ReplicaSet" or $o.kind == "StatefulSet")
			| (if $o.kind == "ReplicaSet" then "deployment " + ($o.name | sub("-[^-]+$"; "")) else "statefulset " + $o.name end) as $w
			| .spec.containers[] as $c | select($c.image | endswith(":local"))
			| .status.containerStatuses[] | select(.name == $c.name)
			| "\($w) \($c.image) \(.imageID | sub("^.*sha256:"; "sha256:"))"' | sort -u)
		stale=
		while read -r kind name image running; do
			[ -n "$kind" ] || continue
			current=$(d image inspect -f '{{.Id}}' "$image" </dev/null)
			[ "$running" = "$current" ] || stale+="$kind/$name"$'\n'
		done <<<"$pods"
		# Reverse order: the stateful sets first, because the applications need them.
		for name in $(printf %s "$stale" | sort -ru); do
			echo "restarting $name: its image was rebuilt"
			k -n "$ns" rollout restart "$name" >/dev/null
			k -n "$ns" rollout status "$name" --timeout=5m >/dev/null
		done
	done
}

# P0-4: this cluster is the staging environment. Only images that release.yml signed on main are deployed,
# by digest, exactly as deploy.yml checks them; the test-only images stay local builds.
IDENTITY=https://github.com/LumeshC/streamscale/.github/workflows/release.yml@refs/heads/main
staging() {
	local version=$1 tmp name digest
	tmp=$(mktemp -d)
	trap 'rm -rf "$tmp"' RETURN
	for name in $(jq -r '.[].name' "$ROOT/infrastructure/images.json"); do
		# The digest comes from the verified signature itself, so what is deployed is exactly what was signed.
		cosign verify "$REPO/$name:$version" --certificate-oidc-issuer https://token.actions.githubusercontent.com \
			--certificate-identity "$IDENTITY" >"$tmp/verified" 2>"$tmp/cosign" ||
			{ cat "$tmp/cosign" >&2; echo "$name:$version: not published or signature check failed, nothing deployed" >&2; return 1; }
		digest=$(jq -r '.[].critical.image."docker-manifest-digest"' "$tmp/verified" | sort -u)
		[[ "$digest" =~ ^sha256:[0-9a-f]{64}$ ]] || { echo "$name:$version: no single signed digest, nothing deployed" >&2; return 1; }
		echo "$name $digest" >>"$tmp/digests.txt"
		echo "signed: $name@$digest"
	done
	"$ROOT/infrastructure/image-values.sh" "$REPO" <"$tmp/digests.txt" >"$tmp/digests.json"
	# The load and smoke tests' own images are never released.
	if ! d image inspect "$REPO/loadtest:local" >/dev/null 2>&1 || ! d image inspect "$REPO/fixture-server:local" >/dev/null 2>&1; then
		d build -q -t "$REPO/fixture-server:local" -f "$ROOT/analytics-api/e2e/testdata/fixture-server/Dockerfile" "$ROOT" >/dev/null
		d build -q -t "$REPO/loadtest:local" -f "$ROOT/loadtest/Dockerfile" "$ROOT" >/dev/null
	fi
	deploy -f "$CHART/values-staging.yaml" -f "$tmp/digests.json" --description "staging $version"
	echo "staging runs $version; next: infrastructure/k8s/tests.sh smoke"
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
staging)
	# Checked before the VM starts.
	[[ "${2:-}" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "usage: local.sh staging VERSION (for example 0.12.34)" >&2; exit 2; }
	command -v cosign >/dev/null || { echo "cosign is needed to check the signatures: brew install cosign" >&2; exit 2; }
	start; staging "$2" ;;
status) status ;;
stop) colima stop --profile "$PROFILE" ;;
*) sed -n '2,16p' "$0"; exit 2 ;;
esac
