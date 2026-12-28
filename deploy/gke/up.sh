#!/usr/bin/env bash
# Creates a small GKE cluster, builds the images with Cloud Build, indexes the
# Linux kernel, and starts Trawl. COSTS MONEY until down.sh is run; see README.md.
#
#   PROJECT=my-project deploy/gke/up.sh
#
# If it stops half way, fix the cause and run it again: it skips what exists.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
root="$(cd "$here/../.." && pwd)"
# shellcheck source=deploy/gke/config.sh
source "$here/config.sh"
need gcloud
need kubectl
need git

tag="$(git -C "$root" rev-parse --short=12 HEAD)"
if [[ -n "$(git -C "$root" status --porcelain)" ]]; then
  echo "error: commit your changes first, so that the image tag says what is in it" >&2
  exit 1
fi

cat <<EOT
This will create, in project $PROJECT:

  - GKE cluster $CLUSTER in $ZONE: 4 nodes of type $MACHINE_TYPE with 50 GB disks
  - Artifact Registry repository $REPOSITORY in $REGION, filled by Cloud Build
  - Storage bucket gs://$BUCKET

It enables the APIs these need. THIS IS NOT FREE: all of it costs money, or uses
up the credit of a free trial, from now until you run down.sh. An estimate is in
deploy/gke/README.md. bench/rollout/run.sh needs no cloud and costs nothing.

EOT
confirm "Type the project id to go on:" "$PROJECT"

gc() { gcloud --project "$PROJECT" --quiet "$@"; }

gc services enable container.googleapis.com artifactregistry.googleapis.com \
  cloudbuild.googleapis.com storage.googleapis.com

if ! gc artifacts repositories describe "$REPOSITORY" --location "$REGION" >/dev/null 2>&1; then
  gc artifacts repositories create "$REPOSITORY" --location "$REGION" \
    --repository-format docker --labels "$LABEL"
fi

if gc artifacts docker images describe "$REGISTRY/tools:$tag" >/dev/null 2>&1; then
  echo "images for $tag exist"
else
  # Compiling gRPC takes most of an hour on Cloud Build's default machine, which
  # is the one with free minutes.
  gc builds submit "$root" --config "$here/cloudbuild.yaml" \
    --ignore-file "$here/gcloudignore" --substitutions "_REGISTRY=$REGISTRY,_TAG=$tag"
fi

if ! gc storage buckets describe "gs://$BUCKET" >/dev/null 2>&1; then
  gc storage buckets create "gs://$BUCKET" --location "$REGION" \
    --uniform-bucket-level-access --public-access-prevention
  gc storage buckets update "gs://$BUCKET" --update-labels "$LABEL"
fi

if ! gc container clusters describe "$CLUSTER" --zone "$ZONE" >/dev/null 2>&1; then
  # Upgrades replace nodes instead of adding one, which would go over 8 vCPUs.
  gc container clusters create "$CLUSTER" --zone "$ZONE" --labels "$LABEL" \
    --release-channel regular --num-nodes 3 --machine-type "$MACHINE_TYPE" \
    --disk-type pd-balanced --disk-size 50 \
    --node-labels trawl.dev/pool=search \
    --max-surge-upgrade 0 --max-unavailable-upgrade 1 \
    --workload-pool "$PROJECT.svc.id.goog" --addons GcsFuseCsiDriver \
    --enable-dataplane-v2 --enable-ip-alias --enable-shielded-nodes \
    --no-enable-basic-auth --no-issue-client-certificate
fi
if ! gc container node-pools describe load --cluster "$CLUSTER" --zone "$ZONE" >/dev/null 2>&1; then
  gc container node-pools create load --cluster "$CLUSTER" --zone "$ZONE" \
    --num-nodes 1 --machine-type "$MACHINE_TYPE" --disk-type pd-balanced --disk-size 50 \
    --node-labels trawl.dev/pool=load --node-taints trawl.dev/pool=load:NoSchedule \
    --max-surge-upgrade 0 --max-unavailable-upgrade 1
fi
gc container clusters get-credentials "$CLUSTER" --zone "$ZONE"

# Pods act as their Kubernetes service account; there are no keys. Only the
# ingester may write.
number="$(gc projects describe "$PROJECT" --format 'value(projectNumber)')"
principal="principal://iam.googleapis.com/projects/$number/locations/global/workloadIdentityPools/$PROJECT.svc.id.goog/subject/ns/trawl/sa"
gc storage buckets add-iam-policy-binding "gs://$BUCKET" \
  --member "$principal/trawl-ingest" --role roles/storage.objectUser >/dev/null
gc storage buckets add-iam-policy-binding "gs://$BUCKET" \
  --member "$principal/trawl-shard" --role roles/storage.objectViewer >/dev/null

kubectl kustomize "$here/../k8s/gke" |
  sed -e "s|TRAWL_REGISTRY|$REGISTRY|g" -e "s|TRAWL_TAG|$tag|g" -e "s|TRAWL_BUCKET|$BUCKET|g" |
  k apply -f -

echo "waiting for the index, then for the shards to load it"
k -n trawl wait --for=condition=complete --timeout=60m job/trawl-ingest
k -n trawl rollout status --timeout=20m statefulset/trawl-shard-0
k -n trawl rollout status --timeout=20m statefulset/trawl-shard-1
k -n trawl rollout status --timeout=10m deployment/trawl-server

cat <<EOT

Trawl is running. It is not reachable from the internet; to use it from here:

  kubectl --context $CONTEXT -n trawl port-forward service/trawl-server 8080:80
  open http://localhost:8080

Load test:           deploy/gke/load.sh
WHEN DONE, DELETE:   PROJECT=$PROJECT deploy/gke/down.sh
EOT
