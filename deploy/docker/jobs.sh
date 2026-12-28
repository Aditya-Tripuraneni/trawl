#!/bin/sh
# Prints how many compilers to run at once: one per core, but no more than
# there is memory for. Compiling gRPC and Protobuf takes up to 1.5 GB each, and
# Docker Desktop by default has many cores and only 8 GB.
set -eu
cores="$(nproc)"
fit="$(awk '/^MemTotal:/ { print int($2 / 1500000) }' /proc/meminfo)"
if [ "$fit" -lt 1 ]; then fit=1; fi
if [ "$fit" -lt "$cores" ]; then echo "$fit"; else echo "$cores"; fi
