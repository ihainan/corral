#!/usr/bin/env bash
# Run one deterministic shard of internal/web Go tests.
#
# Usage:
#   scripts/ci-web-shard.sh [--dry-run] <shard> <total> [extra go test args...]
set -euo pipefail

usage() {
	cat >&2 <<'EOF'
usage: scripts/ci-web-shard.sh [--dry-run] <shard> <total> [extra go test args...]
EOF
	exit 2
}

dry_run=0
if [[ "${1:-}" == "--dry-run" ]]; then
	dry_run=1
	shift
elif [[ "${1:-}" == "-h" || "${1:-}" == "--help" ]]; then
	usage
fi

if (( $# < 2 )); then
	usage
fi

shard_arg="$1"
total_arg="$2"
shift 2

if ! [[ "${shard_arg}" =~ ^[0-9]+$ ]] || ! [[ "${total_arg}" =~ ^[0-9]+$ ]]; then
	echo "error: shard (${shard_arg}) and total (${total_arg}) must be non-negative integers" >&2
	exit 2
fi

shard=$((10#${shard_arg}))
total=$((10#${total_arg}))

if (( total < 1 )); then
	echo "error: total must be >= 1 (got ${total})" >&2
	exit 2
fi
if (( shard < 0 || shard >= total )); then
	echo "error: shard must be in [0, $((total - 1))] (got ${shard})" >&2
	exit 2
fi

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)"
repo_root="$(cd -- "${script_dir}/.." && pwd -P)"
cd -- "${repo_root}/internal/web"

raw_list_file="$(mktemp)"
clean_list_file="$(mktemp)"
cleanup() {
	rm -f "${raw_list_file}" "${clean_list_file}"
}
trap cleanup EXIT

# Enumerate top-level Test/Fuzz/Example functions and check go test exit status directly.
if ! go test -list '^(Test|Fuzz|Example)' . >"${raw_list_file}"; then
	echo "error: go test -list failed in internal/web" >&2
	exit 1
fi

mapfile -t raw_lines <"${raw_list_file}"
if (( ${#raw_lines[@]} == 0 )); then
	echo "error: go test -list produced no output" >&2
	exit 1
fi

last_idx=$(( ${#raw_lines[@]} - 1 ))
if [[ "${raw_lines[$last_idx]}" =~ ^ok[[:space:]]+ ]]; then
	unset 'raw_lines[$last_idx]'
else
	echo "error: unexpected trailing line from go test -list: ${raw_lines[$last_idx]}" >&2
	exit 1
fi

name_re='^[A-Za-z_][A-Za-z0-9_]*$'
declare -A seen=()
tests=()
for name in "${raw_lines[@]}"; do
	if ! [[ "${name}" =~ ${name_re} ]]; then
		echo "error: invalid test name from go test -list: ${name}" >&2
		exit 1
	fi
	if [[ -n "${seen[$name]+x}" ]]; then
		echo "error: duplicate test name ${name} in internal/web; rename one of the duplicates" >&2
		exit 1
	fi
	seen["${name}"]=1
	tests+=("${name}")
done

total_tests="${#tests[@]}"
if (( total_tests < 100 )); then
	echo "error: expected at least 100 tests in internal/web, got ${total_tests}" >&2
	exit 1
fi

# Compute SHA-256 over the raw (unsorted) test list, one name per line.
printf '%s\n' "${tests[@]}" >"${clean_list_file}"
if command -v sha256sum >/dev/null 2>&1; then
	sha_line="$(sha256sum "${clean_list_file}")"
	list_sha="${sha_line%% *}"
elif command -v shasum >/dev/null 2>&1; then
	sha_line="$(shasum -a 256 "${clean_list_file}")"
	list_sha="${sha_line%% *}"
else
	echo "error: sha256sum or shasum is required" >&2
	exit 1
fi

if ! [[ "${list_sha}" =~ ^[0-9a-f]{64}$ ]]; then
	echo "error: failed to compute valid sha256 digest (got: ${list_sha})" >&2
	exit 1
fi

shard_tests=()
for (( i = 0; i < total_tests; i++ )); do
	if (( i % total == shard )); then
		shard_tests+=("${tests[$i]}")
	fi
done

shard_count="${#shard_tests[@]}"
if (( shard_count == 0 )); then
	echo "error: shard ${shard}/${total} has 0 tests (total=${total_tests})" >&2
	exit 1
fi

echo "ci-web-shard: shard=${shard}/${total} total=${total_tests} shard_count=${shard_count} list_sha=${list_sha}"

if [[ -n "${GITHUB_OUTPUT:-}" ]]; then
	{
		echo "list_sha=${list_sha}"
		echo "list_count=${total_tests}"
	} >>"${GITHUB_OUTPUT}"
fi

if (( dry_run == 1 )); then
	printf '%s\n' "${shard_tests[@]}"
	exit 0
fi

IFS='|'
run_pattern="^(${shard_tests[*]})$"
unset IFS

set +e
go test -count=1 "$@" -run "${run_pattern}" .
rc=$?
set -e
exit "${rc}"
