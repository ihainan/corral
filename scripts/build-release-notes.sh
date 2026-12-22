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

python3 - "$tag" "$v" "$repo" "$en_changelog" "$zh_changelog" "$notes_out" "$version_out" <<'PY'
import posixpath
import re
import sys
from pathlib import Path

tag, version, repo, en_path_str, zh_path_str, notes_out_str, version_out_str = sys.argv[1:]
base_url = f"https://github.com/{repo}/blob/{tag}"
REL_TARGETS = r"(?:docs|README|CHANGELOG\.zh-CN|CHANGELOG|LICENSE|SECURITY|CONTRIBUTING)"
REPO_REL_TARGET_RE = re.compile(rf"^{REL_TARGETS}(?:/|\.|-|$)")
EXTERNAL_SCHEMES = ("http://", "https://", "mailto:", "data:", "tel:")

FENCE_OPEN_RE = re.compile(r"^[ \t]*(`{3,}|~{3,})")
INLINE_ANGLE_RE = re.compile(r"\]\(<([^>\n]+)>([^)]*)\)")
INLINE_PLAIN_RE = re.compile(r"\]\(([^) \t<>][^)\t ]*)([ \t][^)]*)?\)")
REF_DEF_RE = re.compile(r"^([ \t]{0,3})\[([^\]\n]+)\]:([ \t]*)(<[^>\n]*>|[^ \t\n]+)(.*)$")

REF_USE_RE = re.compile(
    r"(!?\[(?:\\.|[^\]\n])*\])\([^)\n]*\)"   # inline link: consume verbatim
    r"|(!?\[(?:\\.|[^\]\n])*\])\[([^\]\n]*)\]"  # full [text][ref] or collapsed [ref][]
    r"|(!?\[([^\]\n]+)\])(?![(\[:])"         # shortcut [ref]
)


def norm_label(label: str) -> str:
    return re.sub(r"\s+", " ", label.strip()).casefold()


def iter_fence_aware_lines(text: str):
    """Yield (line_with_ending, in_fence) where fence delimiter lines are treated as in_fence=True."""
    in_fence = False
    fence_char = ""
    fence_len = 0
    for line in text.splitlines(keepends=True):
        stripped = line.lstrip(" \t")
        if not in_fence:
            m = FENCE_OPEN_RE.match(line)
            if m:
                fence_char = m.group(1)[0]
                fence_len = len(m.group(1))
                in_fence = True
                yield line, True
                continue
            yield line, False
        else:
            if re.match(rf"^{re.escape(fence_char)}{{{fence_len},}}[ \t]*\r?\n?$", stripped):
                in_fence = False
                yield line, True
                continue
            yield line, True


def extract_version_section(path: Path, ver: str) -> str:
    text = path.read_text(encoding="utf-8")
    out: list[str] = []
    collecting = False
    for line, in_fence in iter_fence_aware_lines(text):
        if not in_fence and line.startswith("## "):
            parts = line[3:].strip().split()
            token = parts[0] if parts else ""
            collecting = token == f"[{ver}]" or token == ver
            continue
        if collecting:
            out.append(line)
    return "".join(out)


def split_inline_code(line: str) -> list[tuple[str, bool]]:
    """Split a single line into (segment, is_code) preserving multi-backtick spans."""
    parts: list[tuple[str, bool]] = []
    n = len(line)
    i = 0
    buf_start = 0
    while i < n:
        if line[i] != "`":
            i += 1
            continue
        j = i
        while j < n and line[j] == "`":
            j += 1
        ticks = line[i:j]
        # Find exact matching closing backtick run (not adjacent to another backtick).
        search = j
        close_idx = -1
        while search < n:
            pos = line.find(ticks, search)
            if pos == -1:
                break
            after = pos + len(ticks)
            if (pos == j or line[pos - 1] != "`") and (after == n or line[after] != "`"):
                close_idx = pos
                break
            search = pos + 1
        if close_idx != -1:
            if i > buf_start:
                parts.append((line[buf_start:i], False))
            end = close_idx + len(ticks)
            parts.append((line[i:end], True))
            i = end
            buf_start = end
        else:
            i = j
    if buf_start < n:
        parts.append((line[buf_start:], False))
    return parts


def mask_inline_code(line: str) -> tuple[str, list[tuple[str, str]]]:
    """Replace inline code spans with opaque placeholders absent from line."""
    sentinel = "\x00IC"
    while sentinel in line:
        sentinel += "X"
    placeholders: list[tuple[str, str]] = []
    out: list[str] = []
    for seg, is_code in split_inline_code(line):
        if is_code:
            tok = f"{sentinel}{len(placeholders)}\x00"
            placeholders.append((tok, seg))
            out.append(tok)
        else:
            out.append(seg)
    return "".join(out), placeholders


def unmask_inline_code(text: str, placeholders: list[tuple[str, str]]) -> str:
    for tok, orig in placeholders:
        text = text.replace(tok, orig)
    return text


def resolve_repo_relative_target(raw_target: str, source_subdir: str) -> str | None:
    if not raw_target or raw_target.startswith("#") or raw_target.startswith("/"):
        return None
    if raw_target.lower().startswith(EXTERNAL_SCHEMES):
        return None
    q_idx = raw_target.find("?")
    h_idx = raw_target.find("#")
    split_indices = [i for i in (q_idx, h_idx) if i != -1]
    if split_indices:
        split_at = min(split_indices)
        path_part = raw_target[:split_at]
        suffix = raw_target[split_at:]
    else:
        path_part = raw_target
        suffix = ""
    if not path_part:
        return None
    joined = posixpath.join(source_subdir, path_part) if source_subdir else path_part
    norm = posixpath.normpath(joined)
    if norm in (".", "..") or norm.startswith("../") or norm.startswith("/"):
        return None
    if not REPO_REL_TARGET_RE.match(norm):
        return None
    return f"{norm}{suffix}"


def rewrite_relative_links(text: str, source_subdir: str = "") -> str:
    out: list[str] = []
    for line, in_fence in iter_fence_aware_lines(text):
        if in_fence:
            out.append(line)
            continue
        eol = "\r\n" if line.endswith("\r\n") else ("\n" if line.endswith("\n") else "")
        body = line[:-len(eol)] if eol else line
        m_def = REF_DEF_RE.match(body)
        if m_def:
            indent, label, sep, dest, rest = m_def.groups()
            if dest.startswith("<") and dest.endswith(">"):
                resolved = resolve_repo_relative_target(dest[1:-1], source_subdir)
                if resolved is not None:
                    dest = f"<{base_url}/{resolved}>"
            else:
                resolved = resolve_repo_relative_target(dest, source_subdir)
                if resolved is not None:
                    dest = f"{base_url}/{resolved}"
            out.append(f"{indent}[{label}]:{sep}{dest}{rest}{eol}")
            continue
        masked, placeholders = mask_inline_code(body)
        masked = INLINE_ANGLE_RE.sub(
            lambda m: (
                f"](<{base_url}/{resolved}>{m.group(2)})"
                if (resolved := resolve_repo_relative_target(m.group(1), source_subdir)) is not None
                else m.group(0)
            ),
            masked,
        )
        masked = INLINE_PLAIN_RE.sub(
            lambda m: (
                f"]({base_url}/{resolved}{m.group(2) or ''})"
                if (resolved := resolve_repo_relative_target(m.group(1), source_subdir)) is not None
                else m.group(0)
            ),
            masked,
        )
        out.append(unmask_inline_code(masked, placeholders) + eol)
    return "".join(out)


def parse_ref_defs(text: str) -> dict[str, tuple[str, str, str]]:
    """Return norm_label -> (orig_label, normalized_dest, normalized_rest) outside fences."""
    defs: dict[str, tuple[str, str, str]] = {}
    for line, in_fence in iter_fence_aware_lines(text):
        if in_fence:
            continue
        body = line.rstrip("\r\n")
        m = REF_DEF_RE.match(body)
        if not m:
            continue
        label = m.group(2)
        dest = m.group(4)
        if dest.startswith("<") and dest.endswith(">"):
            dest = dest[1:-1]
        rest = m.group(5).strip()
        key = norm_label(label)
        if key not in defs:
            defs[key] = (label, dest, rest)
    return defs


def disambiguate_zh_refs(en_text: str, zh_text: str) -> str:
    en_defs = parse_ref_defs(en_text)
    zh_defs = parse_ref_defs(zh_text)
    if not en_defs or not zh_defs:
        return zh_text

    used_norms = set(en_defs.keys()) | set(zh_defs.keys())
    drop_norms: set[str] = set()
    rename_map: dict[str, str] = {}

    for key, (orig_label, zh_dest, zh_rest) in zh_defs.items():
        if key not in en_defs:
            continue
        _, en_dest, en_rest = en_defs[key]
        if (zh_dest, zh_rest) == (en_dest, en_rest):
            drop_norms.add(key)
        else:
            cand = f"{orig_label}-zh"
            n = 2
            while norm_label(cand) in used_norms:
                cand = f"{orig_label}-zh-{n}"
                n += 1
            used_norms.add(norm_label(cand))
            rename_map[key] = cand

    if not drop_norms and not rename_map:
        return zh_text

    def rewrite_uses(body_line: str) -> str:
        masked, placeholders = mask_inline_code(body_line)

        def repl(m: re.Match[str]) -> str:
            if m.group(1) is not None:
                # Inline link: keep verbatim
                return m.group(0)
            if m.group(2) is not None:
                # Full [text][ref] or collapsed [ref][]
                prefix, ref = m.group(2), m.group(3)
                if ref:
                    key = norm_label(unmask_inline_code(ref, placeholders))
                    if key in rename_map:
                        return f"{prefix}[{rename_map[key]}]"
                    return m.group(0)
                # Collapsed [ref][] or ![ref][]
                inner = prefix[2:-1] if prefix.startswith("![") else prefix[1:-1]
                key = norm_label(unmask_inline_code(inner, placeholders))
                if key in rename_map:
                    return f"{prefix}[{rename_map[key]}]"
                return m.group(0)
            # Shortcut [ref] or ![ref]
            prefix, label = m.group(4), m.group(5)
            key = norm_label(unmask_inline_code(label, placeholders))
            if key in rename_map:
                return f"{prefix}[{rename_map[key]}]"
            return m.group(0)

        return unmask_inline_code(REF_USE_RE.sub(repl, masked), placeholders)

    out: list[str] = []
    for line, in_fence in iter_fence_aware_lines(zh_text):
        if in_fence:
            out.append(line)
            continue
        eol = "\r\n" if line.endswith("\r\n") else ("\n" if line.endswith("\n") else "")
        body = line[:-len(eol)] if eol else line
        m_def = REF_DEF_RE.match(body)
        if m_def:
            indent, label, sep, dest, rest = m_def.groups()
            key = norm_label(label)
            if key in drop_norms:
                continue
            if key in rename_map:
                out.append(f"{indent}[{rename_map[key]}]:{sep}{dest}{rest}{eol}")
                continue
            out.append(line)
            continue
        if not rename_map:
            out.append(line)
            continue
        out.append(rewrite_uses(body) + eol)
    return "".join(out)


en_path = Path(en_path_str)
zh_path = Path(zh_path_str)
en_subdir = ""
en_sec = extract_version_section(en_path, version)
if not en_sec.strip():
    en_archive = en_path.parent / "docs" / "changelog-archive.md"
    if en_archive.is_file():
        en_sec = extract_version_section(en_archive, version)
        en_subdir = "docs"
if not en_sec.strip():
    print(f"{en_path_str} has no notes for {version}", file=sys.stderr)
    sys.exit(1)

zh_subdir = ""
zh_sec = extract_version_section(zh_path, version)
if not zh_sec.strip():
    zh_archive = zh_path.parent / "docs" / "zh-CN" / "changelog-archive.md"
    if zh_archive.is_file():
        zh_sec = extract_version_section(zh_archive, version)
        zh_subdir = "docs/zh-CN"
if not zh_sec.strip():
    print(f"{zh_path_str} has no notes for {version}", file=sys.stderr)
    sys.exit(1)

en_rewritten = rewrite_relative_links(en_sec, en_subdir)
zh_rewritten = rewrite_relative_links(zh_sec, zh_subdir)
zh_rewritten = disambiguate_zh_refs(en_rewritten, zh_rewritten)

combined = f"{en_rewritten}\n---\n\n## 中文\n\n{zh_rewritten}"
Path(notes_out_str).write_text(combined, encoding="utf-8")
Path(version_out_str).write_text(f"{version}\n", encoding="utf-8")
PY
