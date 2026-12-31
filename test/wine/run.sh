#!/bin/bash
set -eu
cd "$(dirname "$0")/../.."
mkdir -p dist/wine
bin=$(mktemp -d dist/wine/run.XXXXXX)
chmod 755 "$bin"
containers=()
cleanup() {
    if ((${#containers[@]})); then
        docker rm -f "${containers[@]}" >/dev/null
    fi
    rm -f "$bin"/{sclip.exe,sclipw.exe,helper.exe,control.go,overlay.json}
    rmdir "$bin"
}
trap cleanup EXIT
trap 'exit 1' INT TERM HUP

awk '
    # Command still checks configDir, but TCP does not use its result.
    /^func Command\(/,/^}/ { sub(/dir, err := configDir/, "_, err := configDir") }
    { changes += sub(/"unix", (filepath\.Join\(dir, "agent\.sock"\)|path)/, "\"tcp\", \"127.0.0.1:8399\""); print }
    END {
        if (changes != 4) {
            print "Expected four control socket replacements, got " changes > "/dev/stderr"
            exit 1
        }
    }
' internal/agent/control.go > "$bin/control.go"
printf '{"Replace":{"/src/internal/agent/control.go":"/src/%s/control.go"}}\n' "$bin" > "$bin/overlay.json"

export CGO_ENABLED=0 GOARCH=amd64 GOOS=windows
scripts/go.sh build -overlay "/src/$bin/overlay.json" -o "$bin/sclip.exe" ./cmd/sclip
scripts/go.sh build -overlay "/src/$bin/overlay.json" -ldflags "-H windowsgui" -o "$bin/sclipw.exe" ./cmd/sclipw
rm "$bin/control.go" "$bin/overlay.json"
scripts/go.sh build -o "$bin/helper.exe" ./test/wine/helper

start() {
    local name=$1 programs=$2 id
    shift 2
    id=$(docker run -d --init --name "sclip-wine-$name" \
        --tmpfs /sys/devices/virtual/dmi/id:ro,nosuid,noexec,nodev,size=4k \
        -v "$PWD/$programs:/bin-test:ro" "$@")
    containers+=("$id")
}
start server dist/linux-amd64 --network bridge sclip-desktop /bin-test/sclipd serve -v -addr 127.0.0.1:8377
start linux dist/linux-amd64 --network container:sclip-wine-server -e DISPLAY=:1 -e XDG_CONFIG_HOME=/cfg --tmpfs /cfg \
    sclip-desktop Xvfb :1 -nolisten tcp -noreset
start win "$bin" --network container:sclip-wine-server -e DISPLAY=:2 -e WINEPREFIX=/wine -e WINEDEBUG=-all -e LANG=C.UTF-8 \
    --tmpfs /wine/drive_c/users/root/AppData/Roaming \
    sclip-wine Xvfb :2 -nolisten tcp -noreset
python3 -u test/wine/check.py
