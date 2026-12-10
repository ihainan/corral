#!/usr/bin/env bash
# Run Go tests for all packages except internal/web.
#
# Usage:
#   scripts/ci-go-rest.sh [extra go test args...]
set -euo pipefail

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)"
repo_root="$(cd -- "${script_dir}/.." && pwd -P)"
cd -- "${repo_root}"

mod_file="$(mktemp)"
list_file="$(mktemp)"
cleanup() {
	rm -f "${mod_file}" "${list_file}"
}
trap cleanup EXIT

if ! go list -m >"${mod_file}"; then
	echo "error: go list -m failed" >&2
	exit 1
fi

mod_path="$(<"${mod_file}")"
if [[ -z "${mod_path}" || "${mod_path}" == *$'\n'* ]]; then
	echo "error: unexpected module path from go list -m: ${mod_path}" >&2
	exit 1
fi

exclude_pkg="${mod_path}/internal/web"

if ! go list ./... >"${list_file}"; then
	echo "error: go list ./... failed" >&2
	exit 1
fi

pkgs=()
excluded=0
while IFS= read -r pkg; do
	[[ -z "${pkg}" ]] && continue
	if [[ "${pkg}" == "${exclude_pkg}" ]]; then
		excluded=$(( excluded + 1 ))
		continue
	fi
	pkgs+=("${pkg}")
done <"${list_file}"

if (( excluded == 0 )); then
	echo "error: expected to exclude ${exclude_pkg}, but it was not found in go list ./..." >&2
	exit 1
fi
if (( excluded > 1 )); then
	echo "error: expected to exclude ${exclude_pkg} once, but matched ${excluded} entries" >&2
	exit 1
fi
if (( ${#pkgs[@]} == 0 )); then
	echo "error: no packages remain after excluding ${exclude_pkg}" >&2
	exit 1
fi

echo "ci-go-rest: excluded ${exclude_pkg}; testing ${#pkgs[@]} packages"

set +e
go test "$@" "${pkgs[@]}"
rc=$?
set -e
exit "${rc}"
