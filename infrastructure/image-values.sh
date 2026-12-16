#!/usr/bin/env bash
# Writes the chart's image values for one version: reads "name sha256:..." lines on stdin, prints JSON
# for `helm -f` (JSON is YAML). release.yml and deploy.yml use it, and `make chart-check` tests it
# against the chart.
#
#   infrastructure/image-values.sh ghcr.io/lumeshc/streamscale < digests.txt > digests.json
#
# Fails unless every image of images.json has exactly one valid digest.
set -euo pipefail
repository=${1:?usage: image-values.sh REPOSITORY < digests.txt}
jq -Rn --arg repository "$repository" --slurpfile images "$(dirname "$0")/images.json" '
  [inputs | select(length > 0) | split(" ") | {name: .[0], digest: (.[1] // "")}] as $d
  | ($d | map(select(.digest | test("^sha256:[0-9a-f]{64}$") | not))) as $bad
  | if ($bad | length) > 0 then error("not a digest: \($bad | map(.name) | join(", "))") else . end
  | if ($d | map(.name) | sort) != ($images[0] | map(.name) | sort)
    then error("the names differ from images.json") else . end
  | {image: {repository: $repository, digests: ($d | map({key: .name, value: .digest}) | from_entries)}}'
