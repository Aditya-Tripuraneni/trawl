#!/usr/bin/env bash
# Proves that updates go unnoticed: in a temporary Kubernetes cluster on this
# machine, replaces all servers, evicts them all as draining their nodes would,
# replaces the index, goes back to the one before, and replaces it twice in a
# row, while searches keep coming.
# Every answer must be there, be complete, and have the totals that a plain scan
# of the files finds. An answer from several versions of the index has to say so,
# and is counted apart. Writes the counts to bench/results/DATE-rollout.json.
#
# usage: bench/rollout/run.sh [--prepare]
#
#   --prepare                      only downloads and builds what is needed, so that
#                                  the next run needs no network
#
#   QPS=50 SECONDS_PER_STEP=130    the load during each of the five steps
#   JOBS=N                         compilers to run at once for the images
#
# Needs Docker, kubectl, Go and git, and downloads kind, its node image, and three
# versions of ripgrep to search. The cluster is deleted at the end. Your own kubectl
# configuration is not touched.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$root"
qps="${QPS:-50}"
seconds="${SECONDS_PER_STEP:-130}"
cluster=trawl-rollout
kind_version=v0.33.0
# The default of this version of kind.
node=kindest/node:v1.37.0@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5
url=https://github.com/BurntSushi/ripgrep.git
clone="$root/data/src/ripgrep.git"
old=15.1.0
new=16.0.0
third=14.1.1
if [[ $# -gt 1 || ($# -eq 1 && "$1" != --prepare) ]]; then
  echo "usage: $0 [--prepare]" >&2
  exit 2
fi

work="$(mktemp -d)"
export KUBECONFIG="$work/kubeconfig"
created=
cleanup() {
  local status=$?
  trap - EXIT
  if [[ -n "$created" ]]; then
    if ((status != 0)); then
      echo "--- state of the cluster at the failure" >&2
      kubectl -n trawl get pods >&2 || true
      kubectl -n trawl logs --selector=app.kubernetes.io/part-of=trawl --all-containers --prefix --tail=8 >&2 || true
    fi
    "$kind" delete cluster --name "$cluster" || true
  fi
  docker image rm trawl-rollout trawl-rollout-ingest >/dev/null 2>&1 || true
  rm -rf -- "$work"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

mkdir -p data/tools data/src
kind="$root/data/tools/kind"
# "go install" would need the network even for a version that it has.
if [[ "$(go version -m "$kind" 2>/dev/null)" != *"$kind_version"* ]]; then
  GOBIN="$root/data/tools" go install "sigs.k8s.io/kind@$kind_version"
fi
if [[ " $("$kind" get clusters --quiet | tr '\n' ' ') " == *" $cluster "* ]]; then
  echo "error: there is already a kind cluster named $cluster; if it is left over, delete it with" >&2
  echo "  $kind delete cluster --name $cluster" >&2
  exit 1
fi

if ! docker image inspect "$node" >/dev/null 2>&1; then
  echo "downloading kind's node image"
  docker pull --quiet "$node"
fi
if [[ ! -d "$clone" ]]; then git init --quiet --bare "$clone"; fi
for tag in "$old" "$new" "$third"; do
  if ! git -C "$clone" rev-parse --verify --quiet "$tag^{commit}" >/dev/null; then
    git -C "$clone" fetch --quiet --depth 1 "$url" "refs/tags/$tag:refs/tags/$tag"
  fi
done

echo "building the images"
for target in shard ingest server; do
  docker build --quiet ${JOBS:+--build-arg "JOBS=$JOBS"} -f deploy/docker/Dockerfile --target "$target" -t "trawl-$target" .
done
mkdir "$work/image"
CGO_ENABLED=0 GOOS=linux GOARCH="$(docker version --format '{{.Server.Arch}}')" go build -o "$work/image/rollout" ./bench/rollout
printf 'FROM scratch\nCOPY rollout /rollout\nENTRYPOINT ["/rollout"]\n' >"$work/image/Dockerfile"
docker build --quiet -t trawl-rollout "$work/image"
# With the repository inside, so that nothing in the cluster needs the network.
printf 'FROM trawl-ingest\nCOPY --chown=65532:65532 ripgrep.git /ripgrep.git\n' >"$work/ingest.Dockerfile"
docker build --quiet -f "$work/ingest.Dockerfile" -t trawl-rollout-ingest data/src
if [[ "${1:-}" == --prepare ]]; then
  echo "ready"
  exit
fi

echo "working out the right answers"
go build -o "$work/rollout" ./bench/rollout
ingest() {
  docker run --rm --user "$(id -u):$(id -g)" --volume "$work:/work" --volume "$clone:/ripgrep.git:ro" trawl-ingest "$@"
}
generation_of() { # the id is the same wherever this version is indexed
  ingest --repo "ripgrep=/ripgrep.git@$1" --shards 2 --out "/work/index-$1" 2>>"$work/ingest.log"
  ingest --repo "ripgrep=/ripgrep.git@$1" --export "/work/files-$1" 2>>"$work/ingest.log"
  readlink "$work/index-$1/current"
}
old_generation="$(generation_of "$old")"
new_generation="$(generation_of "$new")"
third_generation="$(generation_of "$third")"
echo "ripgrep $old is generation $old_generation, $new is $new_generation, $third is $third_generation"
"$work/rollout" truth "$old_generation=$work/files-$old" "$new_generation=$work/files-$new" \
  "$third_generation=$work/files-$third" >"$work/truth.json"

k() { kubectl --namespace trawl "$@"; }
publish() { # indexes a version in the cluster; the shards do not load it yet
  k delete job trawl-ingest --ignore-not-found
  kubectl kustomize bench/rollout | sed "s/ROLLOUT_VERSION/$1/" | kubectl apply --filename - >/dev/null
  k wait --for=condition=complete --timeout=10m job/trawl-ingest
}
updated() {
  k rollout status --timeout=5m statefulset/trawl-shard-0
  k rollout status --timeout=5m statefulset/trawl-shard-1
  k rollout status --timeout=5m deployment/trawl-server
} >/dev/null

echo "starting the cluster"
created=yes
"$kind" create cluster --name "$cluster" --image "$node" --wait 120s --quiet
"$kind" load docker-image --name "$cluster" --quiet trawl-shard trawl-server trawl-rollout trawl-rollout-ingest
publish "$old"
k create configmap rollout-truth --from-file="$work/truth.json"
updated

# step NAME FIRST_GENERATION LAST_GENERATION UPDATE [OPTION]: runs UPDATE under
# load; OPTION is one more for check
step() {
  local name="$1" began
  echo "== $name"
  sed -e "s/ROLLOUT_JOB/$name/" -e "s/ROLLOUT_QPS/$qps/" -e "s/ROLLOUT_SECONDS/$seconds/" \
    -e "s/ROLLOUT_FIRST/$2/" -e "s/ROLLOUT_LAST/$3/" \
    -e "${5:+s/ROLLOUT_OPTION/$5/}" -e /ROLLOUT_OPTION/d bench/rollout/check.yaml | kubectl apply --filename - >/dev/null
  k wait --for=condition=ready --timeout=60s pod --selector="job-name=$name" >/dev/null
  until [[ "$(k logs "job/$name")" == *sending* ]]; do sleep 0.2; done
  began=$SECONDS
  "$4"
  updated
  echo "the update took $((SECONDS - began)) s"
  if [[ "$(k get job "$name" --output 'jsonpath={.status.active}')" != 1 ]]; then
    k logs "job/$name"
    echo "error: the searches ended before the update did, or failed; see above, or raise SECONDS_PER_STEP" >&2
    exit 1
  fi
  until [[ "$(k get job "$name" --output 'jsonpath={.status.conditions[*].type}')" =~ (Complete|Failed) ]]; do sleep 1; done
  k logs "job/$name" | tee "$work/$name.log" | grep -v '^{'
  [[ "$(k get job "$name" --output 'jsonpath={.status.succeeded}')" == 1 ]] || exit 1
}

restart_everything() {
  k rollout restart statefulset/trawl-shard-0 statefulset/trawl-shard-1 deployment/trawl-server >/dev/null
}
# Evicts one pod as kubectl drain does: again and again until the disruption
# budget allows it. The cluster has a single node, which cannot itself be drained.
evict() {
  local deadline=$((SECONDS + 120))
  until kubectl create --raw "/api/v1/namespaces/trawl/pods/$1/eviction" --filename - >/dev/null 2>>"$work/evict.log" \
    <<<"{\"apiVersion\": \"policy/v1\", \"kind\": \"Eviction\", \"metadata\": {\"name\": \"$1\", \"namespace\": \"trawl\"}}"; do
    if ((SECONDS > deadline)); then
      echo "error: cannot evict $1: $(tail -1 "$work/evict.log")" >&2
      return 1
    fi
    sleep 0.5
  done
}
evict_everything() {
  local pod evictions=()
  # All at the same time, so that only the disruption budgets keep order.
  for pod in $(k get pods --selector='app.kubernetes.io/name in (trawl-shard, trawl-server)' --output name); do
    evict "${pod#pod/}" &
    evictions+=($!)
  done
  for pod in "${evictions[@]}"; do wait "$pod"; done
  echo "$(grep -c "disruption budget" "$work/evict.log" || true) evictions had to wait for a disruption budget"
  # The last ones still answer for a few seconds before they are replaced.
  sleep 15
}
change_index() { # to a version
  publish "$1" >/dev/null
  k rollout restart statefulset/trawl-shard-0 statefulset/trawl-shard-1 >/dev/null
}
update_index() { change_index "$new"; }
go_back() { change_index "$old"; }
update_twice() {
  # Its uid and whether it is ready. For a moment there is no such pod.
  state() { k get pod/trawl-shard-0-1 --output 'jsonpath={.metadata.uid} {.status.conditions[?(@.type=="Ready")].status}' 2>/dev/null; }
  local before now deadline=$((SECONDS + 90))
  before="$(state)"
  change_index "$new"
  # Updates begin with this one. Without waiting for it, no server would ever load
  # the second index, because the third is there before the first one has stopped.
  until now="$(state)" && [[ "$now" == *" True" && "$now" != "$before" ]]; do
    if ((SECONDS > deadline)); then
      echo "error: no server has loaded the second index" >&2
      return 1
    fi
    sleep 0.2
  done
  publish "$third" >/dev/null
  # Otherwise this would only be two updates one after the other.
  if [[ "$(k get statefulset/trawl-shard-0 --output 'jsonpath={.status.currentRevision}')" == \
    "$(k get statefulset/trawl-shard-0 --output 'jsonpath={.status.updateRevision}')" ]]; then
    echo "error: the first update was over before the second began" >&2
    return 1
  fi
  # With the query servers, so that new ones find shards that differ.
  restart_everything
}
# The first restart comes right after the start on purpose: that is when it once
# took both replicas of every shard away at the same time.
step restart "$old_generation" "$old_generation" restart_everything
step evictions "$old_generation" "$old_generation" evict_everything
step index-update "$old_generation" "$new_generation" update_index
step index-back "$new_generation" "$old_generation" go_back
# The first update has not reached every shard when the second begins, so there
# may be no version that all of them have.
step two-index-updates "$old_generation" "$third_generation" update_twice --allow-mixed
mkdir -p bench/results
result="bench/results/$(date +%F)-rollout.json"
"$work/rollout" report restart="$work/restart.log" evictions="$work/evictions.log" \
  index-update="$work/index-update.log" index-back="$work/index-back.log" \
  two-index-updates="$work/two-index-updates.log" >"$work/report.json"
mv -- "$work/report.json" "$result"
echo "PASSED; wrote $result"
echo "Docker still has the images trawl-shard, trawl-ingest and trawl-server, kindest/node, and the build cache."
echo "To delete the images: docker image rm trawl-shard trawl-ingest trawl-server \$(docker image ls --quiet kindest/node)"
