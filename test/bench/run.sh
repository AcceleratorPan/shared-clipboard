#!/bin/bash
set -eu
programs=$(realpath "${1:?usage: test/bench/run.sh DIR}")
cd "$(dirname "$0")/../.."
bench=$PWD/test/bench
relay=$(mktemp test/bench/relay.XXXXXX)
containers=()
cleanup() {
    if ((${#containers[@]})); then
        docker rm -f "${containers[@]}" >/dev/null
    fi
    rm -f "$relay"
}
trap cleanup EXIT
trap 'exit 1' INT TERM HUP

CGO_ENABLED=0 GOOS=linux GOARCH=amd64 scripts/go.sh build -o "$relay" ./test/bench/relay

start() {
    local name=sclip-bench-$1 program=$2 id
    shift 2
    id=$(docker run -d --init --name "$name" \
        --tmpfs /sys/devices/virtual/dmi/id:ro,nosuid,noexec,nodev,size=4k \
        -v "$bench:/bench:ro" --mount "type=bind,src=$programs/$program,dst=/usr/local/bin/$program,readonly" \
        "$@" sclip-desktop sleep infinity)
    containers+=("$id")
}

start server sclipd --network bridge --user nobody --memory=200m --memory-swap=200m -e GOMEMLIMIT=100MiB
desktop() {
    start "$1" sclip --network container:sclip-bench-server -e HOME="/tmp/$1" -e DISPLAY=":$2"
    docker exec "sclip-bench-$1" dbus-run-session -- python3 /bench/measure.py "$1" >&2 &
}
desktop a 11
desktop b 12
docker exec sclip-bench-server python3 -u /bench/measure.py "/bench/${relay##*/}"
