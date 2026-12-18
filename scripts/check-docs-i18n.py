#!/usr/bin/env python3
"""Check documentation bilingual parity, source hashes, links, and CORRAL_* env vars.

Standard-library only. Run from anywhere in the repository:
    python3 scripts/check-docs-i18n.py
    python3 scripts/check-docs-i18n.py --update-hash README.zh-CN.md docs/zh-CN/hosts.md
"""

from __future__ import annotations

import argparse
import hashlib
import os
import re
import sys
from pathlib import Path

# Remote/child-process marker env vars used inside spawned agent panes or remote
# helper scripts rather than gateway configuration read via os.Getenv/LookupEnv.
INTERNAL_REMOTE_ENV_VARS = frozenset(
    {
        "CORRAL_PARENT_PANE",
        "CORRAL_PARENT_SESSION",
        "CORRAL_PARENT_TERM",
        "CORRAL_SIDE_COPY",
        "CORRAL_LOGDELTA_FAIL",
        "CORRAL_DEVIN_LAUNCH",
        "CORRAL_DEVIN_SOCK",
    }
)

I18N_SOURCE_RE = re.compile(
    r"^<!--\s*i18n-source:\s*(\S+)\s+sha256:([0-9a-f]{12})\s*-->$"
)
EN_SWITCHER_RE = re.compile(r"^\*\*English\*\*\s*\|\s*\[简体中文\]\(([^)]+)\)\s*$")
ZH_SWITCHER_RE = re.compile(r"^\[English\]\(([^)]+)\)\s*\|\s*\*\*简体中文\*\*\s*$")

MD_LINK_RE = re.compile(r"!?\[[^\]]*\]\((<[^>\n]+>|[^)\s]+)(?:\s+\"[^\"]*\")?\)")
MD_REF_DEF_RE = re.compile(r"^[ \t]{0,3}\[[^\]\n]+\]:[ \t]*(<[^>\n]+>|[^\s]+)")
HTML_LINK_RE = re.compile(r"""(?:href|src)\s*=\s*["']([^"']+)["']""")
GO_CORRAL_LITERAL_RE = re.compile(r'"(CORRAL_[A-Z0-9_]+)"')
DOC_CORRAL_VAR_RE = re.compile(r"\b(CORRAL_[A-Z0-9_]+)\b(\*)?")

EXTERNAL_SCHEMES = ("http://", "https://", "mailto:", "data:", "tel:")


def sha256_prefix(path: Path) -> str:
    return hashlib.sha256(path.read_bytes()).hexdigest()[:12]


def rel_posix(path: Path, root: Path) -> str:
    return path.relative_to(root).as_posix()


ROOT_BILINGUAL_PAIRS = (
    ("README.md", "README.zh-CN.md"),
    ("CHANGELOG.md", "CHANGELOG.zh-CN.md"),
)


def expected_en_for_zh(zh_rel: str) -> str | None:
    for en_name, zh_name in ROOT_BILINGUAL_PAIRS:
        if zh_rel == zh_name:
            return en_name
    if zh_rel.startswith("docs/zh-CN/") and zh_rel.endswith(".md"):
        name = zh_rel[len("docs/zh-CN/") :]
        if "/" not in name:
            return f"docs/{name}"
    return None


def expected_zh_for_en(en_rel: str) -> str | None:
    for en_name, zh_name in ROOT_BILINGUAL_PAIRS:
        if en_rel == en_name:
            return zh_name
    if en_rel.startswith("docs/") and en_rel.endswith(".md"):
        name = en_rel[len("docs/") :]
        if "/" not in name:
            return f"docs/zh-CN/{name}"
    return None


def discover_bilingual_pairs(root: Path) -> tuple[list[tuple[Path, Path]], list[str]]:
    errors: list[str] = []
    pairs: list[tuple[Path, Path]] = []

    for en_name, zh_name in ROOT_BILINGUAL_PAIRS:
        en_file = root / en_name
        zh_file = root / zh_name
        if en_file.is_file() and zh_file.is_file():
            pairs.append((en_file, zh_file))
        elif en_file.is_file():
            errors.append(f"缺少中文文档：{en_name} 对应的 {zh_name} 不存在。")
        elif zh_file.is_file():
            errors.append(f"存在孤立中文文档：{zh_name} 对应的英文源文件 {en_name} 不存在。")

    docs_dir = root / "docs"
    zh_docs_dir = docs_dir / "zh-CN"

    en_docs: dict[str, Path] = {}
    if docs_dir.is_dir():
        for p in sorted(docs_dir.iterdir()):
            if p.is_file() and p.suffix == ".md":
                en_docs[p.name] = p

    zh_docs: dict[str, Path] = {}
    if zh_docs_dir.is_dir():
        for p in sorted(zh_docs_dir.iterdir()):
            if p.is_file() and p.suffix == ".md":
                zh_docs[p.name] = p

    for name in sorted(set(en_docs) | set(zh_docs)):
        en_path = en_docs.get(name)
        zh_path = zh_docs.get(name)
        if en_path and zh_path:
            pairs.append((en_path, zh_path))
        elif en_path:
            errors.append(
                f"缺少中文文档：docs/{name} 对应的 docs/zh-CN/{name} 不存在。"
            )
        elif zh_path:
            errors.append(
                f"存在孤立中文文档：docs/zh-CN/{name} 对应的英文源文件 docs/{name} 不存在。"
            )

    return pairs, errors


def strip_code_for_links(text: str) -> list[tuple[int, str]]:
    """Return (1-based line_no, line_without_inline_code) skipping fenced code blocks."""
    out: list[tuple[int, str]] = []
    in_fence = False
    fence_char = ""
    fence_len = 0
    for idx, raw_line in enumerate(text.splitlines(), 1):
        stripped = raw_line.lstrip()
        if not in_fence:
            m = re.match(r"^(`{3,}|~{3,})", stripped)
            if m:
                in_fence = True
                fence_char = m.group(1)[0]
                fence_len = len(m.group(1))
                continue
        else:
            if re.match(rf"^{re.escape(fence_char)}{{{fence_len},}}\s*$", stripped):
                in_fence = False
                continue
            continue
        # Remove inline code spans (`...`) so literal examples aren't treated as links.
        cleaned = re.sub(r"`[^`]*`", "", raw_line)
        out.append((idx, cleaned))
    return out


def check_i18n_header(en_path: Path, zh_path: Path, root: Path) -> list[str]:
    errors: list[str] = []
    en_rel = rel_posix(en_path, root)
    zh_rel = rel_posix(zh_path, root)
    want_hash = sha256_prefix(en_path)

    lines = zh_path.read_text(encoding="utf-8").splitlines()
    if not lines:
        errors.append(
            f"中文文档 {zh_rel} 为空，首行缺少 `<!-- i18n-source: {en_rel} sha256:{want_hash} -->`。"
        )
        return errors

    m = I18N_SOURCE_RE.match(lines[0].strip())
    if not m:
        errors.append(
            f"中文文档 {zh_rel} 首行缺少或格式错误的 i18n-source 注释；期望："
            f"`<!-- i18n-source: {en_rel} sha256:{want_hash} -->`"
        )
        return errors

    src_path, got_hash = m.group(1), m.group(2)
    if src_path != en_rel:
        errors.append(
            f"中文文档 {zh_rel} 的 i18n-source 路径为 {src_path}，应为 {en_rel}。"
        )
    if got_hash != want_hash:
        errors.append(
            f"英文文档 {en_rel} 已修改，请同步更新 {zh_rel} 并更新指纹"
            f"（记录指纹 {got_hash}，当前英文指纹 {want_hash}；"
            f"人工同步后运行：python3 scripts/check-docs-i18n.py --update-hash {zh_rel}）"
        )
    return errors


def check_language_switcher(
    path: Path, is_zh: bool, expected_target: Path, root: Path
) -> list[str]:
    errors: list[str] = []
    rel = rel_posix(path, root)
    pattern = ZH_SWITCHER_RE if is_zh else EN_SWITCHER_RE
    lines = path.read_text(encoding="utf-8").splitlines()

    # Search the header region (before the first H2 or within the first 25 lines).
    found_target: str | None = None
    for line in lines[:25]:
        if line.startswith("## "):
            break
        m = pattern.match(line.strip())
        if m:
            found_target = m.group(1)
            break

    if found_target is None:
        exp_rel = os.path.relpath(expected_target, path.parent).replace(os.sep, "/")
        sample = (
            f"[English]({exp_rel}) | **简体中文**"
            if is_zh
            else f"**English** | [简体中文]({exp_rel})"
        )
        errors.append(
            f"文档 {rel} 顶部缺少语言切换行，期望包含：`{sample}`"
        )
        return errors

    target_clean = found_target.split("#", 1)[0].split("?", 1)[0]
    resolved = (path.parent / target_clean).resolve()
    if not resolved.exists():
        errors.append(
            f"文档 {rel} 顶部语言切换链接目标不存在：{found_target}"
        )
    elif resolved != expected_target.resolve():
        errors.append(
            f"文档 {rel} 顶部语言切换链接指向 {found_target}，期望指向 {rel_posix(expected_target, root)}。"
        )
    return errors


def check_relative_links(path: Path, root: Path) -> list[str]:
    errors: list[str] = []
    rel = rel_posix(path, root)
    text = path.read_text(encoding="utf-8")

    for line_no, line in strip_code_for_links(text):
        targets: list[str] = []
        for m in MD_LINK_RE.finditer(line):
            targets.append(m.group(1))
        m_ref = MD_REF_DEF_RE.match(line)
        if m_ref:
            targets.append(m_ref.group(1))
        for m in HTML_LINK_RE.finditer(line):
            targets.append(m.group(1))

        for raw_target in targets:
            target = raw_target.strip()
            # Strip optional angle brackets in Markdown links like <https://...> or <path>
            # BEFORE checking external schemes / protocol-relative URLs.
            if target.startswith("<") and target.endswith(">"):
                target = target[1:-1].strip()
            if not target or target.startswith("#"):
                continue
            if target.lower().startswith(EXTERNAL_SCHEMES) or target.startswith("//"):
                continue
            path_part = target.split("#", 1)[0].split("?", 1)[0]
            if not path_part:
                continue
            resolved = (path.parent / path_part).resolve()
            if not resolved.exists():
                errors.append(
                    f"相对链接失效：{rel}:{line_no} 指向 `{raw_target}`（解析路径不存在）"
                )
    return errors


def collect_go_corral_env_vars(root: Path) -> set[str]:
    found: set[str] = set()
    for base in ("cmd", "internal"):
        base_dir = root / base
        if not base_dir.is_dir():
            continue
        for dirpath, _, filenames in os.walk(base_dir):
            for fn in filenames:
                if (
                    not fn.endswith(".go")
                    or fn.endswith("_test.go")
                    or fn.endswith("_testbuild.go")
                ):
                    continue
                p = Path(dirpath) / fn
                text = p.read_text(encoding="utf-8")
                for m in GO_CORRAL_LITERAL_RE.finditer(text):
                    var = m.group(1)
                    if var not in INTERNAL_REMOTE_ENV_VARS:
                        found.add(var)
    return found


def collect_doc_corral_env_vars(paths: list[Path], root: Path) -> dict[str, set[str]]:
    """Return mapping of exact CORRAL_* env var name -> set of repo-relative doc paths."""
    found: dict[str, set[str]] = {}
    for p in paths:
        rel = rel_posix(p, root)
        text = p.read_text(encoding="utf-8")
        for m in DOC_CORRAL_VAR_RE.finditer(text):
            var, wildcard = m.group(1), m.group(2)
            # Ignore wildcard prefixes such as CORRAL_OIDC_* or CORRAL_*.
            if wildcard == "*" or var.endswith("_"):
                continue
            found.setdefault(var, set()).add(rel)
    return found


def check_corral_env_vars(root: Path, all_doc_paths: list[Path]) -> list[str]:
    errors: list[str] = []
    go_vars = collect_go_corral_env_vars(root)

    cfg_en = root / "docs" / "configuration.md"
    cfg_zh = root / "docs" / "zh-CN" / "configuration.md"
    if not cfg_en.is_file():
        errors.append("缺少配置文档 docs/configuration.md，无法校验 CORRAL_* 环境变量。")
        return errors

    cfg_en_vars = set(collect_doc_corral_env_vars([cfg_en], root).keys())
    for var in sorted(go_vars - cfg_en_vars):
        errors.append(
            f"环境变量缺失文档：代码中读取了 {var}，但 docs/configuration.md 中未出现，请补充说明。"
        )

    if cfg_zh.is_file():
        cfg_zh_vars = set(collect_doc_corral_env_vars([cfg_zh], root).keys())
        for var in sorted(go_vars - cfg_zh_vars):
            errors.append(
                f"环境变量缺失中文文档：代码中读取了 {var}，但 docs/zh-CN/configuration.md 中未出现，请补充说明。"
            )

    doc_vars = collect_doc_corral_env_vars(all_doc_paths, root)
    for var in sorted(set(doc_vars.keys()) - go_vars):
        locs = ", ".join(sorted(doc_vars[var]))
        errors.append(
            f"文档存在无效环境变量：{var} 出现在 {locs}，但 cmd/ 与 internal/ 非测试 Go 代码中不存在该变量。"
        )

    return errors


def update_hash(root: Path, targets: list[str]) -> int:
    rc = 0
    for raw in targets:
        zh_path = Path(raw)
        if not zh_path.is_absolute():
            zh_path = (root / zh_path).resolve()
        try:
            zh_rel = rel_posix(zh_path, root)
        except ValueError:
            print(f"错误：{raw} 不在仓库根目录 {root} 内。", file=sys.stderr)
            rc = 1
            continue

        en_rel = expected_en_for_zh(zh_rel)
        if en_rel is None:
            print(
                f"错误：{zh_rel} 不是受管的中文文档（期望 README.zh-CN.md、CHANGELOG.zh-CN.md 或 docs/zh-CN/<name>.md）。",
                file=sys.stderr,
            )
            rc = 1
            continue

        en_path = root / en_rel
        if not en_path.is_file():
            print(f"错误：对应的英文源文件 {en_rel} 不存在。", file=sys.stderr)
            rc = 1
            continue
        if not zh_path.is_file():
            print(f"错误：中文文档 {zh_rel} 不存在。", file=sys.stderr)
            rc = 1
            continue

        new_hash = sha256_prefix(en_path)
        new_header = f"<!-- i18n-source: {en_rel} sha256:{new_hash} -->"

        content = zh_path.read_text(encoding="utf-8")
        lines = content.splitlines(keepends=True)
        if lines and I18N_SOURCE_RE.match(lines[0].strip()):
            eol = "\n"
            if lines[0].endswith("\r\n"):
                eol = "\r\n"
            lines[0] = new_header + eol
            updated = "".join(lines)
        else:
            updated = new_header + "\n" + content

        zh_path.write_text(updated, encoding="utf-8")
        print(f"已更新 {zh_rel} 的指纹：{en_rel} sha256:{new_hash}")
    return rc


def parse_changelog_versions(path: Path) -> list[dict[str, object]]:
    """Parse `## ` version sections and their `###` and list-item counts."""
    versions: list[dict[str, object]] = []
    current: dict[str, object] | None = None
    in_fence = False
    fence_char = ""
    fence_len = 0

    for raw_line in path.read_text(encoding="utf-8").splitlines():
        stripped = raw_line.lstrip()
        if not in_fence:
            m = re.match(r"^(`{3,}|~{3,})", stripped)
            if m:
                in_fence = True
                fence_char = m.group(1)[0]
                fence_len = len(m.group(1))
                continue
        else:
            if re.match(rf"^{re.escape(fence_char)}{{{fence_len},}}\s*$", stripped):
                in_fence = False
                continue
            continue

        if raw_line.startswith("## "):
            heading = raw_line[3:].strip()
            token = heading.split()[0] if heading else ""
            bare = token.strip("[]")
            key = "Unreleased" if bare in ("Unreleased", "未发布") else bare
            current = {
                "key": key,
                "heading": heading,
                "h3": 0,
                "top_items": 0,
                "nested_items": 0,
                "sections": [],
            }
            versions.append(current)
            continue

        if current is None:
            continue

        if raw_line.startswith("### "):
            current["h3"] = int(current["h3"]) + 1
            sections = current["sections"]
            assert isinstance(sections, list)
            sections.append([0, 0])
        elif re.match(r"^[-*+]\s+", raw_line):
            current["top_items"] = int(current["top_items"]) + 1
            sections = current["sections"]
            assert isinstance(sections, list)
            if sections:
                sections[-1][0] += 1
        elif re.match(r"^[ \t]+[-*+]\s+", raw_line):
            current["nested_items"] = int(current["nested_items"]) + 1
            sections = current["sections"]
            assert isinstance(sections, list)
            if sections:
                sections[-1][1] += 1

    return versions


def check_changelog_structure(en_path: Path, zh_path: Path, root: Path) -> list[str]:
    errors: list[str] = []
    en_rel = rel_posix(en_path, root)
    zh_rel = rel_posix(zh_path, root)
    en_versions = parse_changelog_versions(en_path)
    zh_versions = parse_changelog_versions(zh_path)

    en_keys = [str(v["key"]) for v in en_versions]
    zh_keys = [str(v["key"]) for v in zh_versions]

    if en_keys != zh_keys:
        missing_in_zh = [k for k in en_keys if k not in zh_keys]
        extra_in_zh = [k for k in zh_keys if k not in en_keys]
        details: list[str] = []
        if missing_in_zh:
            details.append(f"{zh_rel} 缺少版本：{', '.join(missing_in_zh)}")
        if extra_in_zh:
            details.append(f"{zh_rel} 多出版本：{', '.join(extra_in_zh)}")
        if not details:
            details.append(f"顺序不一致（英文：{en_keys}，中文：{zh_keys}）")
        errors.append(
            f"更新日志版本标题不一致（{en_rel} 与 {zh_rel}）：{'；'.join(details)}。"
        )
        zh_by_key = {str(v["key"]): v for v in zh_versions}
        pairs_to_check = [
            (ev, zh_by_key[str(ev["key"])])
            for ev in en_versions
            if str(ev["key"]) in zh_by_key
        ]
    else:
        pairs_to_check = list(zip(en_versions, zh_versions))

    for ev, zv in pairs_to_check:
        ver = str(ev["key"])
        en_h3, zh_h3 = int(ev["h3"]), int(zv["h3"])
        en_top, zh_top = int(ev["top_items"]), int(zv["top_items"])
        en_nested, zh_nested = int(ev["nested_items"]), int(zv["nested_items"])

        ver_errs: list[str] = []
        if en_h3 != zh_h3:
            ver_errs.append(
                f"更新日志版本 {ver} 的三级标题（###）数量不一致：英文 {en_h3} 个，中文 {zh_h3} 个。"
            )
        if en_top != zh_top:
            ver_errs.append(
                f"更新日志版本 {ver} 的一级列表项数量不一致：英文 {en_top} 条，中文 {zh_top} 条。"
            )
        if en_nested != zh_nested:
            ver_errs.append(
                f"更新日志版本 {ver} 的嵌套列表项数量不一致：英文 {en_nested} 条，中文 {zh_nested} 条。"
            )
        if not ver_errs:
            en_secs = ev["sections"]
            zh_secs = zv["sections"]
            assert isinstance(en_secs, list) and isinstance(zh_secs, list)
            for idx, (es, zs) in enumerate(zip(en_secs, zh_secs), 1):
                if es != zs:
                    ver_errs.append(
                        f"更新日志版本 {ver} 第 {idx} 个三级分节的列表项数量不一致："
                        f"英文一级 {es[0]} 条/嵌套 {es[1]} 条，中文一级 {zs[0]} 条/嵌套 {zs[1]} 条。"
                    )
        errors.extend(ver_errs)

    return errors


def run_checks(root: Path) -> list[str]:
    pairs, errors = discover_bilingual_pairs(root)
    all_doc_paths: list[Path] = []
    for en_path, zh_path in pairs:
        if en_path.name != "CHANGELOG.md":
            all_doc_paths.extend([en_path, zh_path])
        errors.extend(check_i18n_header(en_path, zh_path, root))
        errors.extend(check_language_switcher(en_path, False, zh_path, root))
        errors.extend(check_language_switcher(zh_path, True, en_path, root))
        errors.extend(check_relative_links(en_path, root))
        errors.extend(check_relative_links(zh_path, root))
        if en_path.name == "CHANGELOG.md":
            errors.extend(check_changelog_structure(en_path, zh_path, root))

    errors.extend(check_corral_env_vars(root, all_doc_paths))
    return errors


def main(argv: list[str] | None = None) -> int:
    default_root = Path(__file__).resolve().parent.parent
    parser = argparse.ArgumentParser(
        description="Check Corral documentation i18n parity, hashes, links, and CORRAL_* env vars."
    )
    parser.add_argument(
        "--root",
        type=Path,
        default=default_root,
        help="Repository root directory (defaults to parent of scripts/).",
    )
    parser.add_argument(
        "--update-hash",
        nargs="+",
        metavar="ZH_FILE",
        help="Refresh the i18n-source sha256 header in one or more Chinese docs after manual sync.",
    )
    args = parser.parse_args(argv)
    root = args.root.resolve()

    if args.update_hash:
        return update_hash(root, args.update_hash)

    errors = run_checks(root)
    if errors:
        print(f"文档一致性检查失败（共 {len(errors)} 项问题）：", file=sys.stderr)
        for err in errors:
            print(f"  - {err}", file=sys.stderr)
        return 1

    print("文档一致性检查通过。")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
