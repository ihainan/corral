import hashlib
import importlib.util
import tempfile
import unittest
from pathlib import Path

SCRIPT_PATH = Path(__file__).resolve().parent / "check-docs-i18n.py"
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


if __name__ == "__main__":
    unittest.main()
