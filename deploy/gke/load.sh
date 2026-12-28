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
# Waiting for "complete" alone would not notice a job that has failed.
echo "waiting for the job trawl-load" >&2
state=""
for ((i = 0; i < 360; i++)); do # 30 minutes
  state="$(k -n trawl get job trawl-load -o jsonpath='{.status.conditions[?(@.status=="True")].type}')"
  [[ $state == *Complete* || $state == *Failed* ]] && break
  sleep 5
done
if [[ $state != *Complete* ]]; then
  echo "error: the job trawl-load has not completed: ${state:-still running after 30 minutes}" >&2
  k -n trawl logs job/trawl-load >&2 || true
  exit 1
fi
report="$(k -n trawl logs job/trawl-load)"
printf '%s\n' "$report"
if grep -Eq '"(errors|incomplete)": [1-9]' <<<"$report"; then
  echo "error: some searches failed or had incomplete answers; see \"errors\" and \"incomplete\" above" >&2
  exit 1
fi
