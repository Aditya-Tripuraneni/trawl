#!/usr/bin/env bash
# Runs a load test inside the cluster that up.sh created and prints the result
# as JSON. Fails if a search failed or an answer was incomplete.
#
#   PROJECT=my-project QPS=50 DURATION=2m deploy/gke/load.sh
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
root="$(cd "$here/../.." && pwd)"
# shellcheck source=deploy/gke/config.sh
source "$here/config.sh"
need kubectl

qps="${QPS:-20}"
duration="${DURATION:-1m}"
queries="${QUERIES:-$root/bench/queries.jsonl}"
# The same images that are running, whatever is checked out now.
image="$(k -n trawl get deployment trawl-server -o jsonpath='{.spec.template.spec.containers[0].image}')"
tag="${image##*:}"

k -n trawl create configmap trawl-queries --from-file "queries.jsonl=$queries" \
  --dry-run=client -o yaml | k apply -f - >&2
k -n trawl delete job trawl-load --ignore-not-found >&2
sed -e "s|TRAWL_REGISTRY|$REGISTRY|g" -e "s|TRAWL_TAG|$tag|g" \
  -e "s|TRAWL_QPS|$qps|g" -e "s|TRAWL_DURATION|$duration|g" "$here/load-job.yaml" |
  k apply -f - >&2
k -n trawl wait --for=condition=complete --timeout=30m job/trawl-load >&2 || {
  k -n trawl logs job/trawl-load >&2 || true
  exit 1
}
report="$(k -n trawl logs job/trawl-load)"
printf '%s\n' "$report"
if grep -Eq '"(errors|incomplete)": [1-9]' <<<"$report"; then
  echo "error: some searches failed or had incomplete answers; see \"errors\" and \"incomplete\" above" >&2
  exit 1
fi
