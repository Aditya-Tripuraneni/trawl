#!/usr/bin/env bash
# Deletes everything up.sh created: the cluster, the images and the bucket.
#
#   PROJECT=my-project deploy/gke/down.sh
#
# Goes on when something is already gone, and ends with a list of what is left.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=deploy/gke/config.sh
source "$here/config.sh"
need gcloud

cat <<EOT
This will DELETE, in project $PROJECT:

  - GKE cluster $CLUSTER in $ZONE and its disks
  - Artifact Registry repository $REPOSITORY in $REGION with all images in it
  - Storage bucket gs://$BUCKET with all objects in it

EOT
confirm "Type the project id to go on:" "$PROJECT"

gc() { gcloud --project "$PROJECT" --quiet "$@"; }
failed=0

# Deletes one resource if it exists and has the label that up.sh gives. The
# label guards against settings that name something else.
remove() { # what describe-command... -- delete-command...
  local what="$1" labels
  shift
  local describe=()
  while [[ "$1" != "--" ]]; do
    describe+=("$1")
    shift
  done
  shift
  if ! labels="$(gc "${describe[@]}" 2>/dev/null)"; then
    echo "$what: not there, or not readable"
    return
  fi
  if [[ "$labels" != *"trawl-up"* ]]; then
    echo "$what: NOT deleted, because it does not have the label $LABEL" >&2
    failed=1
    return
  fi
  echo "$what: deleting"
  gc "$@" || failed=1
}

remove "cluster $CLUSTER" \
  container clusters describe "$CLUSTER" --zone "$ZONE" --format 'value(resourceLabels)' -- \
  container clusters delete "$CLUSTER" --zone "$ZONE"
remove "bucket gs://$BUCKET" \
  storage buckets describe "gs://$BUCKET" --format 'value(labels)' -- \
  storage rm --recursive "gs://$BUCKET"
remove "image repository $REPOSITORY" \
  artifacts repositories describe "$REPOSITORY" --location "$REGION" --format 'value(labels)' -- \
  artifacts repositories delete "$REPOSITORY" --location "$REGION"

echo
echo "What the project still has, whoever made it (each list should be empty or not yours):"
echo "clusters:";     gc container clusters list --format 'value(name,location)' || failed=1
echo "disks:";        gc compute disks list --format 'value(name,zone,sizeGb)' || failed=1
echo "addresses:";    gc compute addresses list --format 'value(name,region)' || failed=1
echo "repositories:"; gc artifacts repositories list --format 'value(name)' || failed=1
echo "buckets:";      gc storage buckets list --format 'value(name)' || failed=1
echo "Cloud Build keeps its uploads in gs://${PROJECT}_cloudbuild; delete that bucket too if you do not need it."
exit "$failed"
