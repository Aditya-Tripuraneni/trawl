# Running a cluster

On one machine, `trawl` needs none of this. To let many people search many repositories, the same engine can run as servers:

```
git repositories -> trawl-ingest -> an index in N shards
                                              |
browser, trawl -> trawl-server -- gRPC --> trawl-shard, N shards x R replicas
```

`trawl-ingest` builds the index. Each `trawl-shard` serves one part of it. `trawl-server` asks one replica of each part, puts the answers together, and
has a web page and a JSON API. All programs are in the archives and in the Homebrew package, and have `--help`.

> Trawl has no users, no encryption and no limits per client. Keep the servers on a private network, and put a proxy in front that adds what is
> missing. The clusters it was tested with ran on a single machine.

## By hand

In a git repository:

```sh
trawl-ingest --repo my-project=. --shards 1 --out /tmp/index
trawl-shard --segment /tmp/index/current/shard-000.seg --listen 127.0.0.1:9000 & shard=$!
trawl-server --shards 127.0.0.1:9000 --listen 127.0.0.1:8080 & server=$!
```

Then open http://127.0.0.1:8080, or search from the command line:

```sh
trawl -server http://127.0.0.1:8080 'TODO|FIXME'
curl 'http://127.0.0.1:8080/api/search?q=TODO'
kill $server $shard
```

`--repo` can be given many times. With several shards and replicas, `--shards` of the server lists them as `host1:9000,host2:9000;host1:9001,host2:9001`:
commas between replicas of a shard, semicolons between shards.

## With Docker

In the source code of Trawl, after [building it](development.md), this starts two shards with two replicas each:

```sh
bin/trawl-ingest --repo trawl=. --shards 2 --out data/index
docker compose -f deploy/compose.yaml up --build --detach
docker compose -f deploy/compose.yaml kill shard-0-a   # answers stay complete
docker compose -f deploy/compose.yaml down
```

The first build of the images compiles gRPC, which takes a while.

## With Kubernetes

The manifests are in [`deploy/k8s`](../deploy/k8s). `bench/rollout/run.sh` starts them in a temporary cluster on your machine, replaces every server and
the index while searches keep coming, and checks each answer. They have only run in such a cluster with a single node, not in a cloud.

## Answers

If the JSON says `"incomplete": true`, matches may be missing, for example because all replicas of a shard are down, or counted twice, if the index was
just being replaced. `problems` says why. `trawl` then prints a warning and exits with status 2, even if it found something.

| Address | What it is |
|---|---|
| `/` | The web page |
| `/api/search` | A search: `q`, and optionally `i=1`, `literal=1`, `repo`, `file`, `files`, `lines`, `timeout` |
| `/api/info` | What the index contains |
| `/healthz` | Whether the server runs |

`--status-listen` gives `/metrics` for Prometheus and `/readyz` an address of their own, because they name the shard servers.

## A new index

`trawl-ingest` writes a complete new index and then moves the link `current` to it. Send each `trawl-shard` a HUP signal to load it. Searches that are
under way finish on the old one, and no answer mixes the two without saying so. With `--previous`, a shard keeps the last index as well, so that all
shards can change over together: [How it works](design.md#many-shards-many-copies) explains this.
