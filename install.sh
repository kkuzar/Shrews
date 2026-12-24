#!/bin/sh
# Install shrews from the GitHub release.
#   SHREWS_VERSION  a tag such as v0.1.0 (default: the latest release)
#   SHREWS_BIN      the target folder (default: ~/.local/bin)
#   SHREWS_ARCHIVE  a local folder with the archives, for tests
set -eu

fail() {
	echo "install.sh: $1" >&2
	exit 1
}

main() {
	repo=https://github.com/kkuzar/Shrews/releases
	bin=${SHREWS_BIN:-$HOME/.local/bin}
	os=$(uname -s | tr '[:upper:]' '[:lower:]')
	arch=$(uname -m)
	case $arch in
	x86_64) arch=amd64 ;;
	aarch64) arch=arm64 ;;
	esac
	case $os-$arch in
	linux-amd64 | linux-arm64 | darwin-amd64 | darwin-arm64) ;;
	*) fail "no build for $os $arch; see $repo" ;;
	esac
	if [ -n "${SHREWS_VERSION:-}" ]; then url=$repo/download/$SHREWS_VERSION; else url=$repo/latest/download; fi

	# The system cleans its temporary folder, so nothing here deletes files.
	tmp=$(mktemp -d)
	file=shrews_${os}_$arch.tar.gz
	for f in "$file" checksums.txt; do
		if [ -n "${SHREWS_ARCHIVE:-}" ]; then
			cp "$SHREWS_ARCHIVE/$f" "$tmp/"
		else
			curl -fsSL --retry 3 -o "$tmp/$f" "$url/$f" || fail "download failed: $url/$f"
		fi
	done
	want=$(awk -v f="$file" '$2 == f { print $1 }' "$tmp/checksums.txt")
	if command -v sha256sum >/dev/null; then got=$(sha256sum "$tmp/$file"); else got=$(shasum -a 256 "$tmp/$file"); fi
	if [ -z "$want" ] || [ "$want" != "${got%% *}" ]; then fail "the checksum of $file is wrong"; fi

	tar -xzf "$tmp/$file" -C "$tmp" shrews
	mkdir -p "$bin"
	mv "$tmp/shrews" "$bin/shrews"
	"$bin/shrews" version
	echo "installed: $bin/shrews"
	case :$PATH: in
	*":$bin:"*) ;;
	*) echo "add this folder to PATH: $bin" ;;
	esac
}

main
