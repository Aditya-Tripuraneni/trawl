# syntax=docker/dockerfile:1@sha256:572cebbc2b15e6f84c077742952674889cb63cd5e9b80abdffcbe587b6f19183
# Distro packages are not pinned: rebuilding is how their security fixes arrive.
# hadolint global ignore=DL3008

# All of Trawl's images, one target each:
#
#   docker build -f deploy/docker/Dockerfile --target shard  -t trawl-shard  .
#   docker build -f deploy/docker/Dockerfile --target server -t trawl-server .
#   docker build -f deploy/docker/Dockerfile --target ingest -t trawl-ingest .
#   docker build -f deploy/docker/Dockerfile --target tools  -t trawl-tools  .
#
# Builds natively for linux/amd64 and linux/arm64. The C++
# stages do not cross-compile: with --platform for another architecture they
# run under emulation, which is slow: gRPC for amd64 alone took 41 minutes on
# an Apple M5 Pro with Rosetta and 3 cores.
#
# jobs.sh decides how many compilers run at once; --build-arg JOBS=N overrides it.

ARG DEBIAN=debian:trixie-slim@sha256:faa19aad47c2bab02ff384beff2e98af8a452d6a089015a639b502e123d48979
ARG GOLANG=golang:1.27.5-trixie@sha256:9e90ede802d84ae4c908cea5ebd9751386bd5c925d94e51c45b38844341e4e50
ARG DISTROLESS=gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5

# ---- C++ ----

FROM ${DEBIAN} AS cpp-deps
RUN apt-get update \
  && apt-get install -y --no-install-recommends \
    ca-certificates cmake curl g++ libc-ares-dev libssl-dev ninja-build pkg-config zlib1g-dev \
  && rm -rf /var/lib/apt/lists/*
# Copied alone, so that this stage, by far the slowest, is rebuilt only when
# the scripts change.
COPY deploy/docker/jobs.sh deploy/docker/build-deps.sh /
ARG JOBS=
RUN CMAKE_BUILD_PARALLEL_LEVEL="${JOBS:-$(/jobs.sh)}" /build-deps.sh /opt/deps

FROM cpp-deps AS cpp-build
WORKDIR /src
COPY CMakeLists.txt ./
COPY proto proto
COPY engine engine
ARG JOBS=
RUN cmake -G Ninja -S . -B build -DCMAKE_BUILD_TYPE=Release -DCMAKE_PREFIX_PATH=/opt/deps \
  && CMAKE_BUILD_PARALLEL_LEVEL="${JOBS:-$(/jobs.sh)}" cmake --build build --target trawl-index trawl-shard \
  && install -D --strip --target-directory=/out build/trawl-index build/trawl-shard

# What the C++ binaries need at run time. A user id rather than a name in USER,
# because Kubernetes can only check a number against runAsNonRoot.
FROM ${DEBIAN} AS cpp-runtime
RUN apt-get update \
  && apt-get install -y --no-install-recommends ca-certificates libcares2 libssl3t64 libstdc++6 zlib1g \
  && rm -rf /var/lib/apt/lists/* \
  && useradd --uid 65532 --user-group --home-dir /nonexistent --no-create-home --shell /usr/sbin/nologin trawl

# ---- Go ----

FROM ${GOLANG} AS go-build
WORKDIR /src
ENV CGO_ENABLED=0
COPY go.mod go.sum ./
RUN go mod download
COPY gen gen
COPY internal internal
COPY cmd cmd
COPY deploy/healthcheck deploy/healthcheck
RUN go build -trimpath -ldflags="-s -w" -o /out/ ./cmd/... ./deploy/healthcheck

# ---- Images ----

FROM cpp-runtime AS shard
COPY --from=cpp-build /out/trawl-shard /usr/local/bin/
COPY --from=go-build /out/healthcheck /usr/local/bin/
# Fails the build, rather than the first start, if a shared library is missing.
RUN ["/usr/local/bin/trawl-shard", "--help"]
USER 65532:65532
EXPOSE 9000
HEALTHCHECK --interval=5s --timeout=3s --start-period=60s --start-interval=1s \
  CMD ["/usr/local/bin/healthcheck", "grpc://127.0.0.1:9000"]
ENTRYPOINT ["/usr/local/bin/trawl-shard"]
CMD ["--segment", "/index/segment.seg", "--listen", "0.0.0.0:9000"]

# The ingester runs git, and pipes files to the C++ index builder beside it.
FROM cpp-runtime AS ingest
RUN apt-get update \
  && apt-get install -y --no-install-recommends git \
  && rm -rf /var/lib/apt/lists/*
COPY --from=cpp-build /out/trawl-index /usr/local/bin/
COPY --from=go-build /out/trawl-ingest /usr/local/bin/
RUN ["/usr/local/bin/trawl-index", "--help"]
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/trawl-ingest"]

FROM ${DISTROLESS} AS server
COPY --from=go-build /out/trawl-server /out/healthcheck /usr/local/bin/
USER 65532:65532
EXPOSE 8080
HEALTHCHECK --interval=5s --timeout=3s --start-period=30s --start-interval=1s \
  CMD ["/usr/local/bin/healthcheck", "http://127.0.0.1:8081/readyz"]
# The status is for the health check only, unless a later --status-listen says
# otherwise.
ENTRYPOINT ["/usr/local/bin/trawl-server", "--status-listen=127.0.0.1:8081"]

# The command line client and the load generator.
FROM ${DISTROLESS} AS tools
COPY --from=go-build /out/trawl /out/trawl-load /usr/local/bin/
USER 65532:65532
# Without a server, trawl looks for a project, and there is none here.
ENV TRAWL_SERVER=http://localhost:8080
ENTRYPOINT ["/usr/local/bin/trawl"]
