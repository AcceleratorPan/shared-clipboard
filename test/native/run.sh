#!/bin/bash
set -eu
cd "$(dirname "$0")/../.."
bin=$(mktemp -d test/native/.run.XXXXXX)
trap 'rm -rf "$bin"' EXIT
export CGO_ENABLED=0 GOARCH=amd64
run=(docker run --rm --init --network bridge --tmpfs /sys/devices/virtual/dmi/id:ro,nosuid,noexec,nodev,size=4k)

GOOS=linux scripts/go.sh build -o "$bin/sclip" ./cmd/sclip
GOOS=linux scripts/go.sh build -o "$bin/sclip-check" ./test/native
for mode in '' -install; do
    echo "Linux $mode"
    "${run[@]}" -v "$PWD/$bin:/bin-test:ro" -v "$PWD/test/native/linux.py:/linux.py:ro" \
        sclip-desktop dbus-run-session -- python3 /linux.py $mode
done

# Wine lacks AF_UNIX. Only replace the four local control socket calls.
awk '
    /^func Command\(/,/^}/ { sub(/dir, err := configDir/, "_, err := configDir") }
    { changes += sub(/"unix", (filepath\.Join\(dir, "agent\.sock"\)|path)/, "\"tcp\", \"127.0.0.1:8399\""); print }
    END { if (changes != 4) exit 1 }
' internal/agent/control.go > "$bin/control.go"
sed -e '/^import (/a\    "bytes"; "encoding/binary"; "unicode/utf16"
    /^func (c \*check) clip(/,/^}/d' test/native/desktop_windows.go > "$bin/desktop_windows.go"
cat test/native/wine.inc >> "$bin/desktop_windows.go"
# Keep the helper's Win32 operations, changing only its input and output.
sed -e '/"encoding\/hex"/d' -e 's/hex.DecodeString(os.Args\[2\])/os.ReadFile(os.Args[2])/' \
    -e '/h := call(user, "GetClipboardData"/i\        if name != os.Args[2] { continue }' \
    -e 's/fmt.Printf("%s=%x\\n", name, /os.Stdout.Write(/' test/wine/helper/main.go > "$bin/helper.go"
cat > "$bin/overlay.json" <<JSON
{"Replace":{
    "/src/internal/agent/control.go":"/src/$bin/control.go",
    "/src/test/native/desktop_windows.go":"/src/$bin/desktop_windows.go"
}}
JSON
export GOOS=windows
scripts/go.sh build -overlay "/src/$bin/overlay.json" -o "$bin/sclip.exe" ./cmd/sclip
scripts/go.sh build -overlay "/src/$bin/overlay.json" -ldflags "-H windowsgui" -o "$bin/sclipw.exe" ./cmd/sclipw
scripts/go.sh build -overlay "/src/$bin/overlay.json" -o "$bin/sclip-check.exe" ./test/native
scripts/go.sh build -o "$bin/helper.exe" "$bin/helper.go"
for mode in '' -install; do
    echo "Wine $mode"
    "${run[@]}" -v "$PWD/$bin:/bin-test:ro" -e WINEPREFIX=/wine -e WINEDEBUG=-all -e LANG=C.UTF-8 \
        sclip-wine bash -ec '
        export DISPLAY=:1
        Xvfb "$DISPLAY" -nolisten tcp -noreset -displayfd 3 3>/tmp/display &
        timeout 10 bash -c "until [ -s /tmp/display ]; do sleep .05; done"
        wineboot -u 2>/tmp/boot
        WINEDEBUG=-all,+systray wine /bin-test/sclip-check.exe "$@" 2>/tmp/tray | tee /tmp/result
        status=${PIPESTATUS[0]}
        calls=$(grep -c "Shell_NotifyIconW dwMessage = 1," /tmp/tray || :)
        expected=$(awk "/^Please confirm/ {print \$5}" /tmp/result)
        echo "Tray modifications: $calls, expected $expected"
        [ "$status" = 0 ] && [ "$calls" = "$expected" ]
    ' bash $mode
done
