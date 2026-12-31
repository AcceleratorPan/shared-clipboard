#!/bin/sh
# Builds all programs into dist/: scripts/build.sh [VERSION]
set -e
cd "$(dirname "$0")/.."
export CGO_ENABLED=0
release=${1:-unreleased}
build() { GOOS=$1 GOARCH=$2 scripts/go.sh build -trimpath -ldflags "-s -w -X main.release=$release $5" -o "dist/$3" "./$4"; }
for arch in amd64 arm64; do
	build linux $arch linux-$arch/sclipd cmd/sclipd
	build linux $arch linux-$arch/sclip cmd/sclip
	build linux $arch linux-$arch/sclip-check test/native
	build darwin $arch macos-$arch/sclip cmd/sclip
	build darwin $arch macos-$arch/sclip-check test/native
	build windows $arch windows-$arch/sclip.exe cmd/sclip
	build windows $arch windows-$arch/sclipw.exe cmd/sclipw "-H windowsgui"
	build windows $arch windows-$arch/sclip-check.exe test/native
done
