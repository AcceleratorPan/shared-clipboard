#!/bin/bash
# Builds a test image: test/images/build.sh desktop|wine
# Needs an Ubuntu or Debian host with apt-get. The packages are downloaded on the
# host with a private package list, checked by SHA-256 and installed offline.
set -eu
cd "$(dirname "$0")/../.."
case $1 in
desktop)
	base=ubuntu:22.04 keys=ubuntu-archive-keyring.gpg
	repos=("http://archive.ubuntu.com/ubuntu jammy main universe"
		"http://archive.ubuntu.com/ubuntu jammy-updates main universe"
		"http://archive.ubuntu.com/ubuntu jammy-security main universe")
	packages="mutter xwayland xvfb xclip dbus wl-clipboard libgl1-mesa-dri python3-gi gir1.2-gtk-4.0
		python3-xlib python3-dbus libnotify-bin ca-certificates" ;;
wine)
	base=debian:trixie-slim keys=debian-archive-keyring.gpg
	repos=("http://deb.debian.org/debian trixie main"
		"http://deb.debian.org/debian trixie-updates main"
		"http://security.debian.org/debian-security trixie-security main")
	packages="wine wine64 xvfb xauth" ;;
esac
work=$PWD/dist/images/$1
mkdir -p "$work"/{lists,cache,debs}/ "$work"/{lists,cache/archives}/partial
cd "$work"
from_base() { docker run --rm --tmpfs /sys/devices/virtual/dmi/id:ro,nosuid,noexec,nodev,size=4k $base cat "$1"; }
from_base /var/lib/dpkg/status >status
from_base /usr/share/keyrings/$keys >keys.gpg
printf "deb [arch=amd64 signed-by=$work/keys.gpg] %s\n" "${repos[@]}" >sources.list
apt() {
	apt-get -o Dir::Etc::sourcelist="$work/sources.list" -o Dir::Etc::sourceparts=/dev/null \
		-o Dir::Etc::preferencesparts=/dev/null -o Dir::State::lists="$work/lists" \
		-o Dir::Cache="$work/cache" -o Dir::State::status="$work/status" \
		-o Debug::NoLocking=1 -o Acquire::ForceHash=SHA256 -o Acquire::Retries=4 "$@"
}
apt update
apt --no-install-recommends --print-uris -y install $packages | grep "^'" | tr -d "'" >uris
while read -r url name size hash; do
	file=debs/$(basename "$url")
	[ -f "$file" ] || curl -sSfL --retry 8 --retry-all-errors -o "$file" "$url"
	echo "${hash#SHA256:}  $file" | sha256sum -c --quiet
done <uris
cat >Dockerfile <<END
FROM $base
COPY debs /debs
RUN DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends /debs/*.deb >/dev/null && rm -rf /debs
END
printf '%s\n' '*' '!debs' >.dockerignore
docker build -t "sclip-$1" .
