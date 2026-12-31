#!/bin/bash
# Runs everything: vet, unit tests, the X11 adapter against Xvfb, and the tests
# with the real programs. Build the images first: test/images/build.sh desktop|wine
set -euo pipefail
cd "$(dirname "$0")/.."
echo "== vet"
GOOS=linux scripts/go.sh vet ./internal/... ./cmd/... ./test/native
GOOS=windows scripts/go.sh vet ./internal/... ./cmd/sclip ./cmd/sclipw ./test/native
GOOS=darwin scripts/go.sh vet ./internal/... ./cmd/sclip ./test/native
echo "== unit tests"
CGO_ENABLED=1 scripts/go.sh test -count=1 -race ./internal/...
echo "== X11 adapter"
mkdir -p dist/test
CGO_ENABLED=0 scripts/go.sh test -c -o dist/test/clipboard.test ./internal/clipboard
docker run --rm --init --tmpfs /sys/devices/virtual/dmi/id:ro,nosuid,noexec,nodev,size=4k \
	-v "$PWD/dist/test:/test:ro" -w /tmp -e DISPLAY=:1 sclip-desktop \
	sh -c 'Xvfb :1 -nolisten tcp -noreset >/dev/null 2>&1 & until [ -S /tmp/.X11-unix/X1 ]; do sleep .1; done; /test/clipboard.test -test.v' |
	grep -E '^(---|PASS|FAIL|ok|panic)'
for t in e2e gnome wine native; do
	echo "== $t"
	test/$t/run.sh
done
echo "All passed."
