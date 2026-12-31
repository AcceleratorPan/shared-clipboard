#!/bin/bash
set -eu
cd "$(dirname "$0")/../.."
containers=()
cleanup() {
    if ((${#containers[@]})); then
        docker rm -f "${containers[@]}" >/dev/null
    fi
}
trap cleanup EXIT
trap 'exit 1' INT TERM HUP

start() {
    local name=$1 id
    shift
    id=$(docker run -d --init --name "sclip-e2e-$name" \
        --tmpfs /sys/devices/virtual/dmi/id:ro,nosuid,noexec,nodev,size=4k \
        -v "$PWD/test/e2e:/test:ro" -v "$PWD/dist/linux-amd64:/usr/local/bin:ro" \
        "$@" sclip-desktop sleep infinity)
    containers+=("$id")
}
start server --network bridge --user nobody --memory=200m --memory-swap=200m -e GOMEMLIMIT=100MiB
start a --network container:sclip-e2e-server -e HOME=/tmp/alpha -e DISPLAY=:11
start b --network container:sclip-e2e-server -e HOME=/tmp/beta -e DISPLAY=:12
python3 -u test/e2e/check.py
