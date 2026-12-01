#!/bin/sh
# Download pinned official herdr release binaries for bundling into Corral
# gateway images, verifying every file against its hardcoded SHA-256 digest.
#
# Official source: https://github.com/herdrdev/herdr/releases/tag/v0.9.5
# License: Apache-2.0
set -eu

HERDR_VERSION="0.9.5"
HERDR_BASE_URL="${HERDR_BASE_URL:-https://github.com/herdrdev/herdr/releases/download/v${HERDR_VERSION}}"
OUT_DIR="dist/herdr"
PLATFORMS="linux-amd64 linux-arm64 darwin-amd64 darwin-arm64"

# Hardcoded SHA-256 digests from official GitHub Release v0.9.5.
# Any mismatch MUST fail the build.
SHA256_linux_amd64="14d9e8bc8b4a9e0118d77c32266f76d461f09b40342eb23752960bd89f59929d"
SHA256_linux_arm64="17d7536f2da50859523680ef279dffcac8e4a235f4e46fe8da6c2ec44141897c"
SHA256_darwin_amd64="5fb0a908ec7f6745e3e245738b06bfad56c46391c391ab3c0955fbead01f1369"
SHA256_darwin_arm64="fb77c2232a05a8035421382c894392f4174e4e38a18e48af3dd0290157c3a7e2"

usage() {
	cat >&2 <<EOF
usage: $0 [--out DIR] [--platforms "linux-amd64 ..."]
EOF
	exit 2
}

while [ "$#" -gt 0 ]; do
	case "$1" in
		--out)
			[ "$#" -ge 2 ] || usage
			OUT_DIR="$2"
			shift 2
			;;
		--platforms)
			[ "$#" -ge 2 ] || usage
			PLATFORMS="$2"
			shift 2
			;;
		-h|--help)
			usage
			;;
		*)
			usage
			;;
	esac
done

asset_for() {
	case "$1" in
		linux-amd64) echo "herdr-linux-x86_64" ;;
		linux-arm64) echo "herdr-linux-aarch64" ;;
		darwin-amd64) echo "herdr-macos-x86_64" ;;
		darwin-arm64) echo "herdr-macos-aarch64" ;;
		*) echo "unsupported platform: $1" >&2; exit 1 ;;
	esac
}

sha256_for() {
	case "$1" in
		linux-amd64) echo "$SHA256_linux_amd64" ;;
		linux-arm64) echo "$SHA256_linux_arm64" ;;
		darwin-amd64) echo "$SHA256_darwin_amd64" ;;
		darwin-arm64) echo "$SHA256_darwin_arm64" ;;
		*) echo "unsupported platform: $1" >&2; exit 1 ;;
	esac
}

calc_sha256() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | awk '{print tolower($1)}'
	elif command -v shasum >/dev/null 2>&1; then
		shasum -a 256 "$1" | awk '{print tolower($1)}'
	elif command -v openssl >/dev/null 2>&1; then
		openssl dgst -sha256 "$1" | awk '{print tolower($NF)}'
	else
		echo "error: sha256sum, shasum, or openssl is required to verify herdr digests" >&2
		exit 1
	fi
}

download_file() {
	url="$1"
	dst="$2"
	case "$url" in
		file://*)
			src="${url#file://}"
			cp "$src" "$dst"
			;;
		*)
			if command -v curl >/dev/null 2>&1; then
				curl -fsSL --retry 3 --retry-delay 2 -o "$dst" "$url"
			elif command -v wget >/dev/null 2>&1; then
				wget -q -O "$dst" "$url"
			else
				echo "error: curl or wget is required to download herdr" >&2
				exit 1
			fi
			;;
	esac
}

mkdir -p "$OUT_DIR"

for plat in $PLATFORMS; do
	asset="$(asset_for "$plat")"
	want_sha="$(sha256_for "$plat")"
	url="${HERDR_BASE_URL%/}/${asset}"
	plat_dir="${OUT_DIR}/${plat}"
	mkdir -p "$plat_dir"
	tmp="${plat_dir}/.herdr.download.$$"
	rm -f "$tmp"

	echo "Fetching ${asset} (v${HERDR_VERSION}) -> ${plat_dir}/herdr"
	if ! download_file "$url" "$tmp"; then
		rm -f "$tmp"
		echo "error: failed to download ${url}" >&2
		exit 1
	fi

	got_sha="$(calc_sha256 "$tmp")"
	if [ "$got_sha" != "$want_sha" ]; then
		rm -f "$tmp"
		echo "error: sha256 mismatch for ${asset}: got ${got_sha}, want ${want_sha}" >&2
		exit 1
	fi

	chmod 0755 "$tmp"
	mv -f "$tmp" "${plat_dir}/herdr"
done

cat > "${OUT_DIR}/version.json" <<EOF
{"version":"${HERDR_VERSION}"}
EOF

echo "Verified herdr v${HERDR_VERSION} in ${OUT_DIR}"
