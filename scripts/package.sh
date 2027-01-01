#!/bin/sh
# Packs the programs in dist/ for a release: scripts/package.sh VERSION
# Run scripts/build.sh VERSION first. The archives go to dist/release/.
set -e
cd "$(dirname "$0")/.."
out=$PWD/dist/release
rm -rf "$out"
mkdir -p "$out"
{
	echo "The programs contain Go's standard library and the libraries below."
	printf '\n==== Go\n\n'
	docker run --rm --tmpfs /sys/devices/virtual/dmi/id:ro,nosuid,noexec,nodev,size=4k \
		golang:1.27-bookworm cat /usr/local/go/LICENSE
	find vendor -name LICENSE | sort | while read -r file; do
		printf '\n==== %s\n\n' "$(dirname "${file#vendor/}")"
		cat "$file"
	done
} >"$out/THIRD_PARTY_LICENSES.txt"
for system in linux-amd64 linux-arm64 macos-amd64 macos-arm64 windows-amd64 windows-arm64; do
	name=sclip-$1-$system
	mkdir "$out/$name"
	cp dist/$system/* README.md LICENSE "$out/THIRD_PARTY_LICENSES.txt" "$out/$name/"
	case $system in
	linux-*) cp packaging/sclipd.service "$out/$name/" ;;
	esac
	case $system in
	windows-*) (cd "$out" && zip -qr "$name.zip" "$name") ;;
	*) tar -C "$out" --owner=0 --group=0 -czf "$out/$name.tar.gz" "$name" ;;
	esac
	rm -r "${out:?}/$name"
done
rm "$out/THIRD_PARTY_LICENSES.txt"
cd "$out"
sha256sum -- * >SHA256SUMS
