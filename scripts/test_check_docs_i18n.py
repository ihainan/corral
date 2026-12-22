import hashlib
import importlib.util
import os
import subprocess
import tempfile
import unittest
from pathlib import Path

SCRIPT_PATH = Path(__file__).resolve().parent / "check-docs-i18n.py"
RELEASE_NOTES_SCRIPT = Path(__file__).resolve().parent / "build-release-notes.sh"
REPO_ROOT = Path(__file__).resolve().parent.parent
SPEC = importlib.util.spec_from_file_location("check_docs_i18n", SCRIPT_PATH)
assert SPEC is not None and SPEC.loader is not None
mod = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(mod)


def write(path: Path, text: str) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text, encoding="utf-8")


def sha12(text: str) -> str:
    return hashlib.sha256(text.encode("utf-8")).hexdigest()[:12]


class CheckDocsI18nTest(unittest.TestCase):
    def make_valid_repo(self, root: Path) -> None:
        write(root / "LICENSE", "Apache 2.0\n")
        write(root / "go.mod", "module example.com/corral\n")
        write(
            root / "cmd" / "corral" / "main.go",
            'package main\nimport "os"\nfunc main() { _ = os.Getenv("CORRAL_PUBLIC_URL") }\n',
        )
        write(
            root / "internal" / "web" / "helper.go",
            'package web\nvar x = "CORRAL_SIDE_COPY"\nvar y = "CORRAL_PARENT_PANE"\n',
        )
        # Test files should be ignored.
        write(
            root / "internal" / "web" / "helper_test.go",
            'package web\nvar testOnly = "CORRAL_TEST_ONLY_VAR"\n',
        )

        en_readme = (
            '<div align="center">\n\n'
            "**English** | [简体中文](README.zh-CN.md)\n\n"
            "</div>\n\n"
            "# Corral\n\n"
            "See [Configuration](docs/configuration.md) and `CORRAL_OIDC_*`.\n"
        )
        zh_readme = (
            f"<!-- i18n-source: README.md sha256:{sha12(en_readme)} -->\n"
            '<div align="center">\n\n'
            "[English](README.md) | **简体中文**\n\n"
            "</div>\n\n"
            "# Corral\n\n"
            "详见[配置参考](docs/zh-CN/configuration.md)与 `CORRAL_OIDC_*`。\n"
        )
        write(root / "README.md", en_readme)
        write(root / "README.zh-CN.md", zh_readme)

        en_changelog = (
            "**English** | [简体中文](CHANGELOG.zh-CN.md)\n\n"
            "# Changelog\n\n"
            "## [Unreleased]\n\n"
            "### Added\n\n"
            "- Something.\n"
        )
        zh_changelog = (
            f"<!-- i18n-source: CHANGELOG.md sha256:{sha12(en_changelog)} -->\n"
            "[English](CHANGELOG.md) | **简体中文**\n\n"
            "# 更新日志\n\n"
            "## [未发布]\n\n"
            "### 新增\n\n"
            "- 某项改动。\n"
        )
        write(root / "CHANGELOG.md", en_changelog)
        write(root / "CHANGELOG.zh-CN.md", zh_changelog)

        en_cfg = (
            "**English** | [简体中文](zh-CN/configuration.md)\n\n"
            "# Configuration\n\n"
            "`CORRAL_PUBLIC_URL`\n"
        )
        zh_cfg = (
            f"<!-- i18n-source: docs/configuration.md sha256:{sha12(en_cfg)} -->\n"
            "[English](../configuration.md) | **简体中文**\n\n"
            "# 配置参考\n\n"
            "`CORRAL_PUBLIC_URL`\n"
        )
        write(root / "docs" / "configuration.md", en_cfg)
        write(root / "docs" / "zh-CN" / "configuration.md", zh_cfg)
        # Internal docs are excluded from bilingual checks.
        write(root / "docs" / "internal" / "notes.md", "# 内部记录\n")

    def test_valid_repo_passes(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            self.make_valid_repo(root)
            self.assertEqual(mod.run_checks(root), [])

    def test_missing_and_orphan_chinese_doc(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            self.make_valid_repo(root)
            write(root / "docs" / "hosts.md", "**English** | [简体中文](zh-CN/hosts.md)\n\n# Hosts\n")
            write(root / "docs" / "zh-CN" / "orphan.md", "[English](../orphan.md) | **简体中文**\n\n# 孤立\n")
            errs = mod.run_checks(root)
            self.assertTrue(any("docs/hosts.md" in e and "docs/zh-CN/hosts.md" in e for e in errs), errs)
            self.assertTrue(any("docs/zh-CN/orphan.md" in e for e in errs), errs)

    def test_stale_hash_detected_and_update_hash_fixes(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            self.make_valid_repo(root)
            # Modify English file so Chinese fingerprint becomes stale.
            write(
                root / "docs" / "configuration.md",
                "**English** | [简体中文](zh-CN/configuration.md)\n\n# Configuration\n\n`CORRAL_PUBLIC_URL` updated.\n",
            )
            errs = mod.run_checks(root)
            self.assertTrue(
                any(
                    "英文文档 docs/configuration.md 已修改，请同步更新 docs/zh-CN/configuration.md 并更新指纹" in e
                    for e in errs
                ),
                errs,
            )

            rc = mod.update_hash(root, ["docs/zh-CN/configuration.md"])
            self.assertEqual(rc, 0)
            self.assertEqual(mod.run_checks(root), [])

    def test_missing_language_switcher_fails(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            self.make_valid_repo(root)
            en_cfg = "# Configuration\n\n`CORRAL_PUBLIC_URL`\n"
            write(root / "docs" / "configuration.md", en_cfg)
            mod.update_hash(root, ["docs/zh-CN/configuration.md"])
            errs = mod.run_checks(root)
            self.assertTrue(any("语言切换行" in e and "docs/configuration.md" in e for e in errs), errs)

    def test_broken_relative_links_detected_and_code_blocks_ignored(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            self.make_valid_repo(root)
            en_cfg = (
                "**English** | [简体中文](zh-CN/configuration.md)\n\n"
                "# Configuration\n\n"
                "`CORRAL_PUBLIC_URL`\n\n"
                "Broken: [missing](does-not-exist.md#sec)\n"
                'Broken img: <img src="../screenshots/nope.png">\n'
                "Inline code ignored: `[fake](no-file.md)`\n"
                "```md\n[fenced](also-ignored.md)\n```\n"
            )
            write(root / "docs" / "configuration.md", en_cfg)
            mod.update_hash(root, ["docs/zh-CN/configuration.md"])
            errs = mod.run_checks(root)
            self.assertTrue(any("does-not-exist.md#sec" in e for e in errs), errs)
            self.assertTrue(any("../screenshots/nope.png" in e for e in errs), errs)
            self.assertFalse(any("no-file.md" in e for e in errs), errs)
            self.assertFalse(any("also-ignored.md" in e for e in errs), errs)

    def test_angle_bracket_external_links_accepted(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            self.make_valid_repo(root)
            en_cfg = (
                "**English** | [简体中文](zh-CN/configuration.md)\n\n"
                "# Configuration\n\n"
                "`CORRAL_PUBLIC_URL`\n\n"
                "See [site][site], [proto][proto], [mail][mail], [upper][upper], "
                "[inline](<https://example.org/inline>), and [local](<zh-CN/configuration.md>).\n\n"
                "[site]: <https://example.org/page>\n"
                "[proto]: <//example.org/page>\n"
                "[mail]: <mailto:ops@example.org>\n"
                "[upper]: <HTTPS://example.org/upper>\n"
            )
            write(root / "docs" / "configuration.md", en_cfg)
            mod.update_hash(root, ["docs/zh-CN/configuration.md"])
            self.assertEqual(mod.run_checks(root), [])

            # Broken angle-bracketed relative link MUST still be flagged.
            write(
                root / "docs" / "configuration.md",
                en_cfg + "\n[broken]: <does-not-exist.md>\n",
            )
            mod.update_hash(root, ["docs/zh-CN/configuration.md"])
            errs = mod.run_checks(root)
            self.assertTrue(any("does-not-exist.md" in e for e in errs), errs)

    def test_env_var_missing_in_docs_and_ghost_in_docs(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            self.make_valid_repo(root)
            write(
                root / "internal" / "config" / "extra.go",
                'package config\nimport "os"\nfunc f() { _ = os.Getenv("CORRAL_NEW_FLAG") }\n',
            )
            en_cfg = (
                "**English** | [简体中文](zh-CN/configuration.md)\n\n"
                "# Configuration\n\n"
                "`CORRAL_PUBLIC_URL` and `CORRAL_GHOST_VAR`\n"
            )
            write(root / "docs" / "configuration.md", en_cfg)
            mod.update_hash(root, ["docs/zh-CN/configuration.md"])
            errs = mod.run_checks(root)
            self.assertTrue(any("CORRAL_NEW_FLAG" in e and "docs/configuration.md" in e for e in errs), errs)
            self.assertTrue(any("CORRAL_GHOST_VAR" in e for e in errs), errs)

    def test_changelog_missing_and_orphan_detected(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            self.make_valid_repo(root)
            (root / "CHANGELOG.zh-CN.md").unlink()
            errs = mod.run_checks(root)
            self.assertTrue(
                any("CHANGELOG.md" in e and "CHANGELOG.zh-CN.md" in e for e in errs),
                errs,
            )

        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            self.make_valid_repo(root)
            (root / "CHANGELOG.md").unlink()
            errs = mod.run_checks(root)
            self.assertTrue(
                any("孤立中文文档" in e and "CHANGELOG.zh-CN.md" in e for e in errs),
                errs,
            )

    def test_changelog_stale_hash_and_missing_translation_fails_even_after_update_hash(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            self.make_valid_repo(root)
            en_updated = (
                "**English** | [简体中文](CHANGELOG.zh-CN.md)\n\n"
                "# Changelog\n\n"
                "## [Unreleased]\n\n"
                "### Added\n\n"
                "- Something.\n"
                "- Another entry.\n"
            )
            write(root / "CHANGELOG.md", en_updated)
            errs = mod.run_checks(root)
            self.assertTrue(
                any(
                    "英文文档 CHANGELOG.md 已修改，请同步更新 CHANGELOG.zh-CN.md 并更新指纹" in e
                    for e in errs
                ),
                errs,
            )

            # Only bumping the hash without adding the Chinese entry MUST still fail.
            rc = mod.update_hash(root, ["CHANGELOG.zh-CN.md"])
            self.assertEqual(rc, 0)
            errs_after_hash_only = mod.run_checks(root)
            self.assertTrue(
                any("Unreleased" in e and "2" in e and "1" in e for e in errs_after_hash_only),
                errs_after_hash_only,
            )

            # Translating the missing entry and updating the hash makes the check pass.
            zh_updated = (
                f"<!-- i18n-source: CHANGELOG.md sha256:{sha12(en_updated)} -->\n"
                "[English](CHANGELOG.md) | **简体中文**\n\n"
                "# 更新日志\n\n"
                "## [未发布]\n\n"
                "### 新增\n\n"
                "- 某项改动。\n"
                "- 另一项改动。\n"
            )
            write(root / "CHANGELOG.zh-CN.md", zh_updated)
            self.assertEqual(mod.run_checks(root), [])

    def test_changelog_headings_only_zh_section_fails(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            self.make_valid_repo(root)
            en_cl = (
                "**English** | [简体中文](CHANGELOG.zh-CN.md)\n\n"
                "# Changelog\n\n"
                "## [0.5.0] - 2026-12-20\n\n"
                "### Added\n\n"
                "- Feature A.\n"
                "  - Detail A1.\n"
            )
            zh_cl = (
                f"<!-- i18n-source: CHANGELOG.md sha256:{sha12(en_cl)} -->\n"
                "[English](CHANGELOG.md) | **简体中文**\n\n"
                "# 更新日志\n\n"
                "## [0.5.0] - 2026-12-20\n\n"
                "### 新增\n"
            )
            write(root / "CHANGELOG.md", en_cl)
            write(root / "CHANGELOG.zh-CN.md", zh_cl)
            errs = mod.run_checks(root)
            self.assertTrue(
                any("0.5.0" in e and "一级列表项" in e and "1" in e and "0" in e for e in errs),
                errs,
            )
            self.assertTrue(
                any("0.5.0" in e and "嵌套列表项" in e and "1" in e and "0" in e for e in errs),
                errs,
            )

    def test_changelog_missing_version_in_zh_fails(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            self.make_valid_repo(root)
            en_cl = (
                "**English** | [简体中文](CHANGELOG.zh-CN.md)\n\n"
                "# Changelog\n\n"
                "## [0.5.0] - 2026-12-20\n\n"
                "### Added\n\n"
                "- Feature A.\n\n"
                "## [0.4.0] - 2026-12-09\n\n"
                "### Added\n\n"
                "- Feature B.\n"
            )
            zh_cl = (
                f"<!-- i18n-source: CHANGELOG.md sha256:{sha12(en_cl)} -->\n"
                "[English](CHANGELOG.md) | **简体中文**\n\n"
                "# 更新日志\n\n"
                "## [0.4.0] - 2026-12-09\n\n"
                "### 新增\n\n"
                "- 功能 B。\n"
            )
            write(root / "CHANGELOG.md", en_cl)
            write(root / "CHANGELOG.zh-CN.md", zh_cl)
            errs = mod.run_checks(root)
            self.assertTrue(
                any("0.5.0" in e and "缺少版本" in e for e in errs),
                errs,
            )

    def test_changelog_retired_env_var_allowed(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            self.make_valid_repo(root)
            en_cl = (
                "**English** | [简体中文](CHANGELOG.zh-CN.md)\n\n"
                "# Changelog\n\n"
                "## [0.1.0] - 2026-10-20\n\n"
                "### Removed\n\n"
                "- Removed legacy `CORRAL_RETIRED_OLD_FLAG`.\n"
            )
            zh_cl = (
                f"<!-- i18n-source: CHANGELOG.md sha256:{sha12(en_cl)} -->\n"
                "[English](CHANGELOG.md) | **简体中文**\n\n"
                "# 更新日志\n\n"
                "## [0.1.0] - 2026-10-20\n\n"
                "### 移除\n\n"
                "- 移除旧变量 `CORRAL_RETIRED_OLD_FLAG`。\n"
            )
            write(root / "CHANGELOG.md", en_cl)
            write(root / "CHANGELOG.zh-CN.md", zh_cl)
            self.assertEqual(mod.run_checks(root), [])

    def test_changelog_missing_switcher_fails(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            self.make_valid_repo(root)
            en_cl = "# Changelog\n\n## [Unreleased]\n\n### Added\n\n- Something.\n"
            write(root / "CHANGELOG.md", en_cl)
            mod.update_hash(root, ["CHANGELOG.zh-CN.md"])
            errs = mod.run_checks(root)
            self.assertTrue(any("语言切换行" in e and "CHANGELOG.md" in e for e in errs), errs)

    def test_changelog_bullet_markers_dash_star_plus(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            self.make_valid_repo(root)
            en_cl = (
                "**English** | [简体中文](CHANGELOG.zh-CN.md)\n\n"
                "# Changelog\n\n"
                "## [0.6.0] - 2026-12-25\n\n"
                "### Added\n\n"
                "- Dash item.\n"
                "  + Nested plus item.\n"
                "* Star item.\n"
                "  * Nested star item.\n"
                "+ Plus item.\n"
                "  - Nested dash item.\n"
            )
            # First test: ZH missing the '+' top-level and nested items -> MUST fail!
            zh_missing = (
                f"<!-- i18n-source: CHANGELOG.md sha256:{sha12(en_cl)} -->\n"
                "[English](CHANGELOG.md) | **简体中文**\n\n"
                "# 更新日志\n\n"
                "## [0.6.0] - 2026-12-25\n\n"
                "### 新增\n\n"
                "- 破折号项。\n"
                "* 星号项。\n"
                "  * 嵌套星号项。\n"
            )
            write(root / "CHANGELOG.md", en_cl)
            write(root / "CHANGELOG.zh-CN.md", zh_missing)
            errs = mod.run_checks(root)
            self.assertTrue(
                any("0.6.0" in e and "一级列表项" in e and "3" in e and "2" in e for e in errs),
                errs,
            )
            self.assertTrue(
                any("0.6.0" in e and "嵌套列表项" in e and "3" in e and "1" in e for e in errs),
                errs,
            )

            # Second test: ZH matches all 3 top-level and 3 nested items (mixing -, *, +) -> passes!
            zh_ok = (
                f"<!-- i18n-source: CHANGELOG.md sha256:{sha12(en_cl)} -->\n"
                "[English](CHANGELOG.md) | **简体中文**\n\n"
                "# 更新日志\n\n"
                "## [0.6.0] - 2026-12-25\n\n"
                "### 新增\n\n"
                "+ 第一项。\n"
                "  + 子项一。\n"
                "* 第二项。\n"
                "  - 子项二。\n"
                "- 第三项。\n"
                "  * 子项三。\n"
            )
            write(root / "CHANGELOG.zh-CN.md", zh_ok)
            self.assertEqual(mod.run_checks(root), [])

    def test_broken_reference_link_definition_detected(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            self.make_valid_repo(root)
            en_cfg = (
                "**English** | [简体中文](zh-CN/configuration.md)\n\n"
                "# Configuration\n\n"
                "`CORRAL_PUBLIC_URL`\n\n"
                "See [Missing][missing-ref].\n\n"
                "[missing-ref]: does-not-exist-ref.md#top\n"
                "```md\n"
                "[fenced-ref]: ignored-in-fence.md\n"
                "```\n"
            )
            write(root / "docs" / "configuration.md", en_cfg)
            mod.update_hash(root, ["docs/zh-CN/configuration.md"])
            errs = mod.run_checks(root)
            self.assertTrue(any("does-not-exist-ref.md#top" in e for e in errs), errs)
            self.assertFalse(any("ignored-in-fence.md" in e for e in errs), errs)


class ReleaseNotesTest(unittest.TestCase):
    def run_builder(
        self,
        tag: str,
        repo: str,
        en_path: Path,
        zh_path: Path,
        out_dir: Path,
    ) -> tuple[subprocess.CompletedProcess[str], Path, Path]:
        notes = out_dir / "notes.md"
        version = out_dir / "version.txt"
        env = dict(os.environ)
        env["EN_CHANGELOG"] = str(en_path)
        env["ZH_CHANGELOG"] = str(zh_path)
        proc = subprocess.run(
            [str(RELEASE_NOTES_SCRIPT), tag, repo, str(notes), str(version)],
            env=env,
            capture_output=True,
            text=True,
            check=False,
        )
        return proc, notes, version

    def test_bilingual_notes_and_relative_link_rewrite(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            en = root / "CHANGELOG.md"
            zh = root / "CHANGELOG.zh-CN.md"
            write(
                en,
                "**English** | [简体中文](CHANGELOG.zh-CN.md)\n\n"
                "# Changelog\n\n"
                "## [0.5.0] - 2026-12-20\n\n"
                "### Added\n\n"
                "- See [Operations](docs/operations.md#backup), [DotSlash](./docs/hosts.md#req), "
                "[License](<LICENSE>), [Chinese](CHANGELOG.zh-CN.md), "
                "[README](README.md), [RefOps][ops], [RefLic][lic], [RefTab][tabref], "
                "and [External](https://example.com/x).\n\n"
                "[ops]: docs/operations.md#restore\n"
                "  [lic]: <LICENSE>\n"
                "[tabref]:\t./docs/security.md#threat\n"
                "[ext]: https://example.com/docs/operations.md\n\n"
                "## [0.4.1] - 2026-12-09\n\n"
                "### Fixed\n\n"
                "- Old item.\n",
            )
            write(
                zh,
                "<!-- i18n-source: CHANGELOG.md sha256:000000000000 -->\n"
                "[English](CHANGELOG.md) | **简体中文**\n\n"
                "# 更新日志\n\n"
                "## [0.5.0] - 2026-12-20\n\n"
                "### 新增\n\n"
                "- 详见[运维指南](./docs/zh-CN/operations.md#备份)、[英文日志](CHANGELOG.md)、"
                "[中文日志](<./CHANGELOG.zh-CN.md#未发布>)、[参考][zhops]与 [外链](https://example.com/y)。\n\n"
                "   [zhops]:\t<./docs/zh-CN/operations.md#恢复>\n\n"
                "## [0.4.1] - 2026-12-09\n\n"
                "### 修复\n\n"
                "- 旧条目。\n",
            )
            proc, notes_path, version_path = self.run_builder(
                "v0.5.0", "ihainan/corral", en, zh, root
            )
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertEqual(version_path.read_text(encoding="utf-8").strip(), "0.5.0")

            text = notes_path.read_text(encoding="utf-8")
            self.assertIn("### Added", text)
            self.assertIn("\n---\n\n## 中文\n\n", text)
            self.assertIn("### 新增", text)
            self.assertLess(text.index("### Added"), text.index("## 中文"))
            self.assertLess(text.index("## 中文"), text.index("### 新增"))
            self.assertNotIn("Old item.", text)
            self.assertNotIn("旧条目。", text)

            base = "https://github.com/ihainan/corral/blob/v0.5.0"
            self.assertIn(f"[Operations]({base}/docs/operations.md#backup)", text)
            self.assertIn(f"[DotSlash]({base}/docs/hosts.md#req)", text)
            self.assertIn(f"[License](<{base}/LICENSE>)", text)
            self.assertIn(f"[Chinese]({base}/CHANGELOG.zh-CN.md)", text)
            self.assertIn(f"[README]({base}/README.md)", text)
            self.assertIn(f"[ops]: {base}/docs/operations.md#restore", text)
            self.assertIn(f"  [lic]: <{base}/LICENSE>", text)
            self.assertIn(f"[tabref]:\t{base}/docs/security.md#threat", text)
            self.assertIn("[ext]: https://example.com/docs/operations.md", text)
            self.assertIn(f"[运维指南]({base}/docs/zh-CN/operations.md#备份)", text)
            self.assertIn(f"[英文日志]({base}/CHANGELOG.md)", text)
            self.assertIn(f"[中文日志](<{base}/CHANGELOG.zh-CN.md#未发布>)", text)
            self.assertIn(f"   [zhops]:\t<{base}/docs/zh-CN/operations.md#恢复>", text)
            self.assertIn("[External](https://example.com/x)", text)
            self.assertIn("[外链](https://example.com/y)", text)

    def test_missing_english_or_chinese_section_fails(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            en = root / "CHANGELOG.md"
            zh = root / "CHANGELOG.zh-CN.md"
            write(en, "## [0.5.0] - 2026-12-20\n\n### Added\n\n- A.\n")
            write(zh, "## [0.4.0] - 2026-12-09\n\n### 新增\n\n- 旧。\n")
            proc, _, _ = self.run_builder("v0.5.0", "ihainan/corral", en, zh, root)
            self.assertNotEqual(proc.returncode, 0)
            self.assertIn("no notes for 0.5.0", proc.stderr)

            proc2, _, _ = self.run_builder("v0.4.0", "ihainan/corral", en, zh, root)
            self.assertNotEqual(proc2.returncode, 0)
            self.assertIn("no notes for 0.4.0", proc2.stderr)

    def test_invalid_tag_fails(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            en = REPO_ROOT / "CHANGELOG.md"
            zh = REPO_ROOT / "CHANGELOG.zh-CN.md"
            proc, _, _ = self.run_builder("0.4.1", "ihainan/corral", en, zh, root)
            self.assertNotEqual(proc.returncode, 0)
            self.assertIn("not a release tag", proc.stderr)

    def test_repo_changelogs_all_released_versions(self) -> None:
        en = REPO_ROOT / "CHANGELOG.md"
        zh = REPO_ROOT / "CHANGELOG.zh-CN.md"
        for tag in ("v0.4.1", "v0.4.0", "v0.3.0", "v0.2.0", "v0.1.0"):
            with tempfile.TemporaryDirectory() as td:
                root = Path(td)
                proc, notes_path, version_path = self.run_builder(
                    tag, "ihainan/corral", en, zh, root
                )
                self.assertEqual(proc.returncode, 0, f"{tag}: {proc.stderr}")
                self.assertEqual(version_path.read_text(encoding="utf-8").strip(), tag[1:])
                text = notes_path.read_text(encoding="utf-8")
                self.assertIn("\n---\n\n## 中文\n\n", text)
                if tag == "v0.1.0":
                    # Reference-link definitions at the end of CHANGELOG* are preserved
                    # with absolute URLs untouched.
                    self.assertIn(
                        "[0.1.0]: https://github.com/ihainan/corral/releases/tag/v0.1.0",
                        text,
                    )
                if tag == "v0.4.0":
                    self.assertIn(
                        "https://github.com/ihainan/corral/blob/v0.4.0/docs/operations.md",
                        text,
                    )
                    self.assertIn(
                        "https://github.com/ihainan/corral/blob/v0.4.0/docs/zh-CN/operations.md",
                        text,
                    )
                    self.assertIn(
                        "https://github.com/ihainan/corral/blob/v0.4.0/docs/zh-CN/api.md",
                        text,
                    )

    def test_same_name_ref_links_disambiguated_between_en_and_zh(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            en = root / "CHANGELOG.md"
            zh = root / "CHANGELOG.zh-CN.md"
            write(
                en,
                "## [0.6.0] - 2026-12-25\n\n"
                "### Added\n\n"
                "- See [Operations][ops], [sec][], [guide], and [Shared][shared].\n\n"
                "[ops]: docs/operations.md\n"
                "[sec]: docs/security.md\n"
                "[guide]: docs/hosts.md\n"
                "[shared]: https://example.com/shared\n",
            )
            write(
                zh,
                "## [0.6.0] - 2026-12-25\n\n"
                "### 新增\n\n"
                "- 详见[运维][OPS]、[sec][]、[guide]、[已有][ops-zh]、[内联](https://example.com/ops) 与 [共享][shared]。\n\n"
                "[ops]: docs/zh-CN/operations.md\n"
                "[ops-zh]: docs/zh-CN/configuration.md\n"
                "[sec]: docs/zh-CN/security.md\n"
                "[guide]: docs/zh-CN/hosts.md\n"
                "[shared]: https://example.com/shared\n",
            )
            proc, notes_path, _ = self.run_builder("v0.6.0", "ihainan/corral", en, zh, root)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            text = notes_path.read_text(encoding="utf-8")
            base = "https://github.com/ihainan/corral/blob/v0.6.0"

            # English definitions remain untouched.
            self.assertIn(f"[ops]: {base}/docs/operations.md", text)
            self.assertIn(f"[sec]: {base}/docs/security.md", text)
            self.assertIn(f"[guide]: {base}/docs/hosts.md", text)

            # Chinese colliding definitions are disambiguated without clobbering existing [ops-zh].
            self.assertIn(f"[ops-zh]: {base}/docs/zh-CN/configuration.md", text)
            self.assertIn(f"[ops-zh-2]: {base}/docs/zh-CN/operations.md", text)
            self.assertIn("[运维][ops-zh-2]", text)
            self.assertIn(f"[sec-zh]: {base}/docs/zh-CN/security.md", text)
            self.assertIn("[sec][sec-zh]", text)
            self.assertIn(f"[guide-zh]: {base}/docs/zh-CN/hosts.md", text)
            self.assertIn("[guide][guide-zh]", text)

            # Inline link kept intact; identical [shared] definition deduplicated to one copy.
            self.assertIn("[内联](https://example.com/ops)", text)
            self.assertEqual(text.count("[shared]: https://example.com/shared"), 1)

    def test_code_blocks_and_inline_code_preserved_verbatim(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            en = root / "CHANGELOG.md"
            zh = root / "CHANGELOG.zh-CN.md"
            write(
                en,
                "## [0.6.0] - 2026-12-25\n\n"
                "### Changed\n\n"
                "- Example `[Inline](docs/operations.md)` and real [Ops][ops]:\n\n"
                "```markdown\n"
                "## Fake heading inside fence\n"
                "[FencedInline](docs/operations.md)\n"
                "[ops]: docs/operations.md\n"
                "```\n\n"
                "~~~md\n"
                "[TildeFenced](README.md)\n"
                "[ops]: ./docs/security.md\n"
                "~~~\n\n"
                "- Indented fence inside list item:\n\n"
                "  ```markdown\n"
                "  ## Indented fake heading\n"
                "  [Indented](docs/hosts.md)\n"
                "  ```\n\n"
                "[ops]: docs/operations.md\n",
            )
            write(
                zh,
                "## [0.6.0] - 2026-12-25\n\n"
                "### 变更\n\n"
                "- 示例 `[Inline](docs/zh-CN/operations.md)` 与 `[ops]`，真正链接 [运维][ops]：\n\n"
                "```markdown\n"
                "## 代码块内的标题\n"
                "See [ops] and [Ops](docs/zh-CN/operations.md)\n"
                "[ops]: docs/zh-CN/operations.md\n"
                "```\n\n"
                "[ops]: docs/zh-CN/operations.md\n",
            )
            proc, notes_path, _ = self.run_builder("v0.6.0", "ihainan/corral", en, zh, root)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            text = notes_path.read_text(encoding="utf-8")
            base = "https://github.com/ihainan/corral/blob/v0.6.0"

            # Fenced code blocks (backtick and tilde) including ## headings, inline links,
            # and reference definitions/uses MUST remain verbatim.
            self.assertIn(
                "```markdown\n"
                "## Fake heading inside fence\n"
                "[FencedInline](docs/operations.md)\n"
                "[ops]: docs/operations.md\n"
                "```",
                text,
            )
            self.assertIn(
                "~~~md\n"
                "[TildeFenced](README.md)\n"
                "[ops]: ./docs/security.md\n"
                "~~~",
                text,
            )
            self.assertIn(
                "  ```markdown\n"
                "  ## Indented fake heading\n"
                "  [Indented](docs/hosts.md)\n"
                "  ```",
                text,
            )
            self.assertIn(
                "```markdown\n"
                "## 代码块内的标题\n"
                "See [ops] and [Ops](docs/zh-CN/operations.md)\n"
                "[ops]: docs/zh-CN/operations.md\n"
                "```",
                text,
            )
            # Inline code spans MUST remain verbatim.
            self.assertIn("`[Inline](docs/operations.md)`", text)
            self.assertIn("`[Inline](docs/zh-CN/operations.md)`", text)
            self.assertIn("`[ops]`", text)

            # Real links outside code blocks ARE rewritten and disambiguated.
            self.assertIn(f"[ops]: {base}/docs/operations.md", text)
            self.assertIn(f"[ops-zh]: {base}/docs/zh-CN/operations.md", text)
            self.assertIn("[运维][ops-zh]", text)

    def test_inline_code_in_zh_ref_link_text_rewritten_cleanly(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            en = root / "CHANGELOG.md"
            zh = root / "CHANGELOG.zh-CN.md"
            write(
                en,
                "## [0.6.0] - 2026-12-25\n\n"
                "### Added\n\n"
                "- Run [run `corral`][setup] and [`corral`][].\n\n"
                "[setup]: docs/operations.md\n"
                "[`corral`]: docs/hosts.md\n",
            )
            write(
                zh,
                "## [0.6.0] - 2026-12-25\n\n"
                "### 新增\n\n"
                "- 参考 [运行 `corral`][setup]、[运行 ``a`b``][setup]、[`corral`][]、"
                "[内联 `corral`](docs/zh-CN/operations.md)，以及字面量 `[setup]`。\n\n"
                "[setup]: docs/zh-CN/operations.md\n"
                "[`corral`]: docs/zh-CN/hosts.md\n",
            )
            proc, notes_path, _ = self.run_builder("v0.6.0", "ihainan/corral", en, zh, root)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            text = notes_path.read_text(encoding="utf-8")
            base = "https://github.com/ihainan/corral/blob/v0.6.0"

            self.assertIn("[运行 `corral`][setup-zh]", text)
            self.assertNotIn("[运行 `corral`][setup][setup-zh]", text)
            self.assertIn("[运行 ``a`b``][setup-zh]", text)
            self.assertIn("[`corral`][`corral`-zh]", text)
            self.assertIn(f"[内联 `corral`]({base}/docs/zh-CN/operations.md)", text)
            self.assertIn("字面量 `[setup]`", text)
            self.assertIn(f"[setup]: {base}/docs/operations.md", text)
            self.assertIn(f"[setup-zh]: {base}/docs/zh-CN/operations.md", text)
            self.assertIn(f"[`corral`-zh]: {base}/docs/zh-CN/hosts.md", text)

    def test_repo_changelogs_stay_concise(self) -> None:
        for name in ("CHANGELOG.md", "CHANGELOG.zh-CN.md"):
            size = (REPO_ROOT / name).stat().st_size
            self.assertLess(
                size,
                32_768,
                f"{name} is {size} bytes; keep root changelogs concise (< 32 KiB) and archive older releases",
            )

    def test_archive_fallback_and_subdir_relative_link_rewrite(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            en = root / "CHANGELOG.md"
            zh = root / "CHANGELOG.zh-CN.md"
            write(en, "## [0.4.0] - 2026-12-09\n\n### Added\n\n- Current.\n")
            write(zh, "## [0.4.0] - 2026-12-09\n\n### 新增\n\n- 当前。\n")
            write(
                root / "docs" / "changelog-archive.md",
                "**English** | [简体中文](zh-CN/changelog-archive.md)\n\n"
                "# Changelog Archive\n\n"
                "## [0.3.0] - 2026-12-06\n\n"
                "### Upgrade notes\n\n"
                "- See [Operations](operations.md#backup), [README](../README.md), "
                "[RefSec][sec], and [External](https://example.com/a).\n\n"
                "[sec]: security.md#isolation\n",
            )
            write(
                root / "docs" / "zh-CN" / "changelog-archive.md",
                "<!-- i18n-source: docs/changelog-archive.md sha256:000000000000 -->\n"
                "[English](../changelog-archive.md) | **简体中文**\n\n"
                "# 更新日志归档\n\n"
                "## [0.3.0] - 2026-12-06\n\n"
                "### 升级说明\n\n"
                "- 见[运维指南](operations.md#备份)、[更新日志](../../CHANGELOG.zh-CN.md)、"
                "[安全][sec]与 [外链](https://example.com/b)。\n\n"
                "[sec]: security.md#隔离\n",
            )
            proc, notes_path, version_path = self.run_builder(
                "v0.3.0", "ihainan/corral", en, zh, root
            )
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertEqual(version_path.read_text(encoding="utf-8").strip(), "0.3.0")
            text = notes_path.read_text(encoding="utf-8")
            base = "https://github.com/ihainan/corral/blob/v0.3.0"

            self.assertIn(f"[Operations]({base}/docs/operations.md#backup)", text)
            self.assertIn(f"[README]({base}/README.md)", text)
            self.assertIn(f"[sec]: {base}/docs/security.md#isolation", text)
            self.assertIn("[External](https://example.com/a)", text)

            self.assertIn(f"[运维指南]({base}/docs/zh-CN/operations.md#备份)", text)
            self.assertIn(f"[更新日志]({base}/CHANGELOG.zh-CN.md)", text)
            self.assertIn(f"[sec-zh]: {base}/docs/zh-CN/security.md#隔离", text)
            self.assertIn("[安全][sec-zh]", text)
            self.assertIn("[外链](https://example.com/b)", text)


if __name__ == "__main__":
    unittest.main()
