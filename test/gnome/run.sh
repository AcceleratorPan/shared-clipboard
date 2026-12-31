#!/bin/sh
set -eu
cd "$(dirname "$0")/../.."
docker run --rm --init --network bridge \
    --tmpfs /sys/devices/virtual/dmi/id:ro,nosuid,noexec,nodev,size=4k \
    -v "$PWD/dist/linux-amd64:/usr/local/bin:ro" \
    -v "$PWD/test/gnome:/test:ro" \
    sclip-desktop sh -ec '
        install -d -m 1777 /tmp/.X11-unix
        install -d -m 700 -o nobody /tmp/session
        export XDG_RUNTIME_DIR=/tmp/session HOME=/tmp/session
        exec setpriv --reuid=nobody --regid=nogroup --clear-groups dbus-run-session -- \
            mutter --headless --wayland --virtual-monitor 1280x720 -- \
            sh -c "exec python3 -u /test/check.py 2>&1" 2>/tmp/mutter.log
    '
