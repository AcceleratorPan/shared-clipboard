#!/bin/sh
# Runs the Go tool in a container: scripts/go.sh test ./...
# Set GOOS, GOARCH or CGO_ENABLED in the environment to pass them on.
# The libraries are in vendor/, so nothing is downloaded.
cd "$(dirname "$0")/.." || exit 1
mkdir -p .cache
exec docker run --rm --user "$(id -u):$(id -g)" \
	--tmpfs /sys/devices/virtual/dmi/id:ro,nosuid,noexec,nodev,size=4k \
	-v "$PWD:/src" -v "$PWD/.cache:/cache" -w /src \
	-e GOCACHE=/cache/build -e GOMODCACHE=/cache/mod -e HOME=/tmp \
	-e GOPROXY=off -e GOTOOLCHAIN=local \
	-e GOOS -e GOARCH -e CGO_ENABLED \
	golang:1.27-bookworm go "$@"
