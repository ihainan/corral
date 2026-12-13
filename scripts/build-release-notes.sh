#!/usr/bin/env bash
set -euo pipefail

# Build bilingual GitHub release notes from CHANGELOG.md and CHANGELOG.zh-CN.md.
# Usage: scripts/build-release-notes.sh <tag> <github-repository> [notes-out] [version-out]

if [ "$#" -lt 2 ] || [ "$#" -gt 4 ]; then
  echo "usage: $0 <tag> <github-repository> [notes-out] [version-out]" >&2
  exit 2
fi

tag="$1"
repo="$2"
notes_out="${3:-notes.md}"
version_out="${4:-version.txt}"
en_changelog="${EN_CHANGELOG:-CHANGELOG.md}"
zh_changelog="${ZH_CHANGELOG:-CHANGELOG.zh-CN.md}"

[[ "$tag" =~ ^v([0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?)$ ]] || {
  echo "not a release tag: $tag" >&2
  exit 1
}
v="${BASH_REMATCH[1]}"

tmp_en="$(mktemp)"
tmp_zh="$(mktemp)"
trap 'rm -f "$tmp_en" "$tmp_zh"' EXIT

# The section of each changelog for this version: from its heading to the next one.
awk -v v="$v" '/^## /{p = ($2 == "[" v "]" || $2 == v)} p && !/^## /' "$en_changelog" > "$tmp_en"
grep -q '[^[:space:]]' "$tmp_en" || {
  echo "$en_changelog has no notes for $v" >&2
  exit 1
}

awk -v v="$v" '/^## /{p = ($2 == "[" v "]" || $2 == v)} p && !/^## /' "$zh_changelog" > "$tmp_zh"
grep -q '[^[:space:]]' "$tmp_zh" || {
  echo "$zh_changelog has no notes for $v" >&2
  exit 1
}

{
  cat "$tmp_en"
  printf '\n---\n\n## 中文\n\n'
  cat "$tmp_zh"
} > "$notes_out"

# Links in CHANGELOG.md and CHANGELOG.zh-CN.md are relative to the repository; on the
# release page they would resolve under /releases/tag/. Point them at the files as of this tag.
# Rewrite both inline links `[text](target)` / `[text](<target>)` and reference-link
# definitions `[id]: target` / `[id]: <target>`, normalizing optional leading `./`.
base_url="https://github.com/${repo}/blob/${tag}"
rel_targets="(docs|README|CHANGELOG\.zh-CN|CHANGELOG|LICENSE|SECURITY|CONTRIBUTING)"
sed -i -E \
  -e "s#\]\(<(\./)?(${rel_targets}[^>]*)>([^)]*)\)#](<${base_url}/\2>\4)#g" \
  -e "s#\]\((\./)?(${rel_targets}[^) \t]*)([ \t][^)]*)?\)#](${base_url}/\2\4)#g" \
  -e "s#^([ \t]*\[[^]]+\]:[ \t]*)<(\./)?(${rel_targets}[^>]*)>(.*)\$#\1<${base_url}/\3>\5#" \
  -e "s#^([ \t]*\[[^]]+\]:[ \t]*)(\./)?(${rel_targets}[^ \t]*)(.*)\$#\1${base_url}/\3\5#" \
  "$notes_out"

printf '%s\n' "$v" > "$version_out"
