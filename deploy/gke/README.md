# Trawl on Google Kubernetes Engine

For a short run on several machines: a failover demonstration and a load test. **Nothing here has been run yet.** The manifests are checked
against the Kubernetes schemas and the scripts with shellcheck, which does not prove that they work. Sizes, times and costs below are estimates.

## What it creates

| Resource | Size | Why |
|---|---|---|
| GKE cluster, one zone | 4 × `e2-standard-2`: 8 vCPUs, 32 GB, 50 GB disk each | A free trial allows 8 vCPUs at once |
| Artifact Registry repository | 4 images, some 200 MB | |
| Storage bucket | about 2 GB for the Linux kernel | Every shard server copies its segment from it when it starts |

Three nodes run two shards with two replicas each, and two query servers. The replicas of a shard are never on the same node. The fourth node
builds the index and then sends load. Trawl itself is not reachable from the internet.

## Cost

**This is not free.** On a free trial the cost is taken from the trial's credit, and nothing is charged to you unless you upgrade to a paid
account, so do not upgrade. To see Trawl on Kubernetes without any cloud, use [`bench/rollout/run.sh`](../../bench/rollout/run.sh), which
starts a temporary cluster on your own machine.

While it is up, the nodes and their disks cost **roughly 0.30 USD per hour, or 7 USD per day**, in `us-central1`. That is an estimate, not a
quote: check the [price calculator](https://cloud.google.com/products/calculator) before you start. GKE's management fee for one zonal
cluster is covered by its free tier. The bucket and the images cost cents. Cloud Build's default machine has free minutes every month, and the
first build uses about an hour of them because it compiles gRPC.

Set a [budget alert](https://console.cloud.google.com/billing/budgets) first, and run `down.sh` when you are done.

## Commands

You need `gcloud`, `kubectl` with the `gke-gcloud-auth-plugin`, a project with billing enabled (a free trial has that), and a clean git checkout.

```sh
gcloud auth login
export PROJECT=my-project      # its id; also: ZONE, MACHINE_TYPE, see config.sh

deploy/gke/up.sh               # asks first; more than an hour the first time

kubectl -n trawl port-forward service/trawl-server 8080:80     # then open http://localhost:8080

QPS=20 DURATION=2m deploy/gke/load.sh                          # prints JSON, fails if not all answers are complete

deploy/gke/down.sh             # asks first; deletes all of the above
```

`up.sh` can be run again after a failure; it skips what exists. `down.sh` deletes only resources that carry the label `up.sh` gives them, and
ends with a list of what the project still has.

## Failover

First send load without taking anything away, and lower `QPS` until `load.sh` no longer fails, which means that every search had a complete
answer. The same must then hold while you take things away in another terminal:

```sh
QPS=20 DURATION=3m deploy/gke/load.sh

kubectl -n trawl delete pod trawl-shard-0-0 --grace-period=0 --force                    # a crash
kubectl -n trawl rollout restart statefulset -l app.kubernetes.io/name=trawl-shard      # an update
kubectl drain NODE --ignore-daemonsets --delete-emptydir-data                           # maintenance; then: kubectl uncordon NODE
```

Deleting both `trawl-shard-0-0` and `trawl-shard-0-1` must give answers marked incomplete until one of them is back.

## Notes

- `e2` machines share their cores with other customers, so latencies vary between runs. For numbers worth publishing, use for example
  `MACHINE_TYPE=n2-standard-2` and say so.
- The images are built for `linux/amd64`. They use AVX2 where the processor has it and run without it elsewhere. For Arm nodes, build on an Arm machine.
- **When a node dies**, Kubernetes does not start its shard servers on another one, because it cannot know whether they still run. Their shards go on
  with one replica. If the node does not come back, `kubectl delete node NODE` makes Kubernetes create the missing pods again. This is from the
  [Kubernetes documentation](https://kubernetes.io/docs/tasks/run-application/force-delete-stateful-set-pod/) and has not been tried here.
- **Old indexes** are never deleted, so the bucket grows with each new one. Once all shards use the new index, this lists the others; add
  `| xargs gcloud storage rm --recursive` to delete them:

  ```sh
  index="gs://$PROJECT-trawl-index"
  keep="$(gcloud storage cat "$index/CURRENT")" && test -n "$keep" &&
    gcloud storage ls "$index/" | grep -v -e '/CURRENT$' -e "/$keep/\$"
  ```

- A new index: change `repos` in `deploy/k8s/base/kustomization.yaml`, commit, `kubectl -n trawl delete job trawl-ingest`, run `up.sh`,
  and restart the shards as above.
