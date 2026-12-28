# Settings shared by up.sh, load.sh and down.sh. Set the variables in the
# environment to change them; use the same values for all three.
# shellcheck shell=bash
# shellcheck disable=SC2034  # used by the scripts that source this

: "${PROJECT:?set PROJECT to the id of a Google Cloud project}"
ZONE="${ZONE:-us-central1-a}"
REGION="${ZONE%-*}"
CLUSTER="${CLUSTER:-trawl}"
# Two vCPUs each. With 3 search nodes and 1 for load, 8 vCPUs in total.
MACHINE_TYPE="${MACHINE_TYPE:-e2-standard-2}"
BUCKET="${BUCKET:-$PROJECT-trawl-index}"
REPOSITORY="${REPOSITORY:-trawl}"
REGISTRY="$REGION-docker.pkg.dev/$PROJECT/$REPOSITORY"
CONTEXT="gke_${PROJECT}_${ZONE}_${CLUSTER}"

# Every resource gets this label, and down.sh deletes nothing without it.
LABEL="created-by=trawl-up"

need() {
  command -v "$1" >/dev/null || {
    echo "error: $1 is not installed" >&2
    exit 1
  }
}

confirm() { # prompt expected-answer
  local answer
  read -r -p "$1 " answer
  if [[ "$answer" != "$2" ]]; then
    echo "stopped; nothing was changed"
    exit 1
  fi
}

# kubectl, but only ever on the cluster these scripts created.
k() { kubectl --context "$CONTEXT" "$@"; }
