#!/usr/bin/env bash
# Runs a command until it succeeds, at most RETRY_TRIES times (default 4), with a growing pause in between
# (RETRY_PAUSE seconds, default 15, doubled each time). For steps that depend on a registry or a mirror: only for
# commands that may run twice, never for a security scan or a test.
#
#   infrastructure/retry.sh docker pull ghcr.io/...
set -uo pipefail
[ $# -gt 0 ] || { sed -n '2,6p' "$0" >&2; exit 2; }
tries=${RETRY_TRIES:-4}
pause=${RETRY_PAUSE:-15}
for ((n = 1; ; n++)); do
	"$@"
	rc=$?
	[ $rc -ne 0 ] || exit 0
	if [ "$n" -ge "$tries" ]; then
		echo "retry: failed $n times, giving up: $1 (exit $rc)" >&2
		exit "$rc"
	fi
	# On GitHub this is shown on the run's page, so that failures that went away stay visible.
	echo "${GITHUB_ACTIONS:+::warning::}retry: try $n of $tries failed (exit $rc), again in $pause s: $1 ${2:-}" >&2
	sleep "$pause"
	pause=$((pause * 2))
done
