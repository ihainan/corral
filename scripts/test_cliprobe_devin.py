#!/usr/bin/env python3
"""Unit tests for scripts/cliprobe_devin.py (degrade-only Devin hook probe)."""

from __future__ import annotations

import http.server
import json
import os
import sys
import tempfile
import threading
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import cliprobe_devin  # noqa: E402


def healthy_observation(version: str = "3000.17.20") -> dict:
    return {
        "version": version,
        "permission_request": {
            "session_id": "sess-probe-1",
            "tool_use_id": "call_probe_001",
            "tool_name": "exec",
        },
        "post_tool_use": {
            "session_id": "sess-probe-1",
            "tool_use_id": "call_probe_001",
            "tool_response": {"output": "ok\n\nExit code: 0", "success": True},
        },
        "post_tool_use_nonzero": {
            "session_id": "sess-probe-1",
            "tool_use_id": "call_probe_002",
            "tool_response": {"output": "boom\n\nExit code: 2", "success": True},
        },
        "sessions_db_tool_record": {
            "session_id": "sess-probe-1",
            "tool_call_id": "call_probe_001",
        },
        "approve_accepted": True,
        "block_accepted": True,
        "empty_release_fallback": True,
        "delivery_ack_supported": True,
        "rejection_record": {
            "role": "tool",
            "session_id": "sess-probe-1",
            "tool_call_id": "call_probe_001",
            "content": "Tool execution was rejected: blocked in web [corral:0123456789abcdef0123456789abcdef]",
            "expected_marker": "0123456789abcdef0123456789abcdef",
        },
    }


class CliprobeDevinTests(unittest.TestCase):
    def test_healthy_baseline_version_no_degradations(self) -> None:
        outcome = cliprobe_devin.evaluate_probe("3000.17.20", healthy_observation())
        self.assertTrue(outcome.whitelisted)
        self.assertFalse(outcome.auto_open_allowed)
        self.assertEqual(outcome.degraded, [])
        self.assertTrue(outcome.capabilities["native_id"])
        self.assertTrue(outcome.capabilities["structured_approval"])
        self.assertTrue(outcome.capabilities["delivery_ack"])
        self.assertTrue(outcome.capabilities["execution_result"])
        self.assertTrue(outcome.capabilities["rejection_adoption"])
        self.assertFalse(outcome.capabilities["decision_adoption"])

    def test_unwhitelisted_new_version_never_auto_opens(self) -> None:
        obs = healthy_observation("3000.17.21")
        outcome = cliprobe_devin.evaluate_probe("3000.17.21", obs)
        self.assertFalse(outcome.whitelisted)
        self.assertFalse(outcome.auto_open_allowed)
        self.assertEqual(outcome.degraded, [])
        self.assertFalse(any(outcome.capabilities.values()))
        # Even when degrade_url is passed, nothing is posted for unwhitelisted versions.
        reported = cliprobe_devin.post_degradations(outcome, "http://127.0.0.1:1/never")
        self.assertEqual(reported, [])

    def test_degraded_capabilities_detected_and_posted_only_for_failures(self) -> None:
        obs = healthy_observation("3000.17.20")
        obs["post_tool_use"]["tool_response"]["output"] = "output without footer"
        obs["rejection_record"]["content"] = "Tool was denied without expected prefix"

        outcome = cliprobe_devin.evaluate_probe("3000.17.20", obs)
        self.assertTrue(outcome.whitelisted)
        degraded_caps = {d["capability"] for d in outcome.degraded}
        self.assertEqual(degraded_caps, {"execution_result", "rejection_adoption"})

        received: list[dict] = []

        class Handler(http.server.BaseHTTPRequestHandler):
            def do_POST(self) -> None:  # noqa: N802
                length = int(self.headers.get("Content-Length", "0"))
                body = json.loads(self.rfile.read(length).decode("utf-8"))
                received.append(
                    {
                        "path": self.path,
                        "auth": self.headers.get("Authorization"),
                        "body": body,
                    }
                )
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.end_headers()
                self.wfile.write(b'{"ok":true}')

            def log_message(self, format: str, *args: object) -> None:
                return

        srv = http.server.HTTPServer(("127.0.0.1", 0), Handler)
        t = threading.Thread(target=srv.serve_forever, daemon=True)
        t.start()
        try:
            url = f"http://127.0.0.1:{srv.server_port}/api/v1/admin/devin-capabilities/degrade"
            with tempfile.NamedTemporaryFile("w", suffix=".json", delete=False, encoding="utf-8") as tf:
                json.dump(obs, tf)
                fixture_path = tf.name
            try:
                rc = cliprobe_devin.main(
                    ["--fixture", fixture_path, "--degrade-url", url, "--token", "crl_test_tok"]
                )
            finally:
                os.unlink(fixture_path)
            self.assertEqual(rc, 2)
        finally:
            srv.shutdown()
            srv.server_close()
            t.join(timeout=2)

        self.assertEqual(len(received), 2)
        posted_caps = {r["body"]["capabilities"][0] for r in received}
        self.assertEqual(posted_caps, {"execution_result", "rejection_adoption"})
        for r in received:
            self.assertEqual(r["path"], "/api/v1/admin/devin-capabilities/degrade")
            self.assertEqual(r["auth"], "Bearer crl_test_tok")
            self.assertEqual(r["body"]["version"], "3000.17.20")
            self.assertEqual(r["body"]["source"], "cliprobe")
            # P3-02: reason must be a fixed structured error code, never raw output or markers.
            self.assertNotIn("output without footer", r["body"]["reason"])
            self.assertNotIn("[corral:", r["body"]["reason"])

    def test_exact_version_non_truncation_and_strict_parity(self) -> None:
        # P2-10: 4-part, build, and prerelease versions MUST NOT be truncated to 3000.17.20!
        for raw_ver in ("devin 3000.17.20.1", "devin 3000.17.20+build.7", "devin 3000.17.20-rc1"):
            outcome = cliprobe_devin.evaluate_probe(raw_ver, healthy_observation(raw_ver))
            self.assertFalse(outcome.whitelisted, f"{raw_ver} must not match 3000.17.20")
            self.assertEqual(outcome.degraded, [])

        # P2-10: Single-newline Exit code must NOT pass execution_result (matches Go result.go).
        obs_single_nl = healthy_observation("3000.17.20")
        obs_single_nl["post_tool_use"]["tool_response"]["output"] = "body\nExit code: 0"
        out_single = cliprobe_devin.evaluate_probe("3000.17.20", obs_single_nl)
        self.assertFalse(out_single.capabilities["execution_result"])

        # P2-10: Missing PostToolUse.tool_use_id must fail native_id check.
        obs_no_pt_id = healthy_observation("3000.17.20")
        obs_no_pt_id["post_tool_use"]["tool_use_id"] = ""
        out_no_pt = cliprobe_devin.evaluate_probe("3000.17.20", obs_no_pt_id)
        self.assertFalse(out_no_pt.capabilities["native_id"])

        # P3-02: Even if raw output contains a [corral:<hex>] marker, reason never carries it.
        obs_secret = healthy_observation("3000.17.20")
        obs_secret["post_tool_use"]["tool_response"]["output"] = "secret [corral:0123456789abcdef0123456789abcdef]"
        out_sec = cliprobe_devin.evaluate_probe("3000.17.20", obs_secret)
        self.assertTrue(out_sec.degraded)
        for item in out_sec.degraded:
            self.assertNotIn("0123456789abcdef", item["reason"])
            self.assertNotIn("secret", item["reason"])

    def test_round3_four_parity_rules_with_go(self) -> None:
        # 1. Rejection record MUST carry BOTH non-empty session_id and tool_call_id matching permission_request.
        for missing_field in ("session_id", "tool_call_id"):
            obs = healthy_observation("3000.17.20")
            obs["rejection_record"].pop(missing_field, None)
            out = cliprobe_devin.evaluate_probe("3000.17.20", obs)
            self.assertFalse(
                out.capabilities["rejection_adoption"],
                f"missing rejection_record.{missing_field} must fail rejection_adoption",
            )
            obs_empty = healthy_observation("3000.17.20")
            obs_empty["rejection_record"][missing_field] = ""
            out_empty = cliprobe_devin.evaluate_probe("3000.17.20", obs_empty)
            self.assertFalse(
                out_empty.capabilities["rejection_adoption"],
                f"empty rejection_record.{missing_field} must fail rejection_adoption",
            )

        # 2. PostToolUse.session_id MUST be non-empty and equal to PermissionRequest.session_id.
        for bad_sid in ("", "other-session-id"):
            obs = healthy_observation("3000.17.20")
            obs["post_tool_use"]["session_id"] = bad_sid
            out = cliprobe_devin.evaluate_probe("3000.17.20", obs)
            self.assertFalse(
                out.capabilities["native_id"],
                f"post_tool_use.session_id={bad_sid!r} must fail native_id",
            )

        # 3. Background output MUST match exact single-line pattern (compound output + trailing bg line MUST fail!).
        obs_bg_compound = healthy_observation("3000.17.20")
        obs_bg_compound["post_tool_use"]["tool_response"]["output"] = (
            "hello world\n\nCommand running in background with ID: bg-1"
        )
        out_bg_bad = cliprobe_devin.evaluate_probe("3000.17.20", obs_bg_compound)
        self.assertFalse(
            out_bg_bad.capabilities["execution_result"],
            "compound text ending with background phrase must NOT pass execution_result",
        )
        obs_bg_exact = healthy_observation("3000.17.20")
        obs_bg_exact["post_tool_use"]["tool_response"]["output"] = (
            "  Command running in background with ID: bg-1  \n"
        )
        out_bg_ok = cliprobe_devin.evaluate_probe("3000.17.20", obs_bg_exact)
        self.assertTrue(
            out_bg_ok.capabilities["execution_result"],
            "exact single-line background output must pass execution_result",
        )

        # 4. Version parsing supports optional leading v/V matching Go ParseVersion while rejecting non-exact tokens.
        self.assertEqual(cliprobe_devin.parse_version("devin v3000.17.20"), "3000.17.20")
        self.assertEqual(cliprobe_devin.parse_version("devin V3000.17.20 (abc)"), "3000.17.20")
        out_v_ok = cliprobe_devin.evaluate_probe("devin v3000.17.20", healthy_observation("devin v3000.17.20"))
        self.assertTrue(out_v_ok.whitelisted)
        self.assertEqual(out_v_ok.degraded, [])
        for bad_v in ("devin v3000.17.20.1", "devin v3000.17.20+build.1", "devin v3000.17.20-rc1"):
            out_bad = cliprobe_devin.evaluate_probe(bad_v, healthy_observation(bad_v))
            self.assertFalse(out_bad.whitelisted, f"{bad_v} must not be whitelisted")


if __name__ == "__main__":
    unittest.main()
