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
            "tool_response": {"output": "ok\nExit code: 0", "success": True},
        },
        "post_tool_use_nonzero": {
            "session_id": "sess-probe-1",
            "tool_use_id": "call_probe_002",
            "tool_response": {"output": "boom\nExit code: 2", "success": True},
        },
        "sessions_db_tool_record": {
            "tool_call_id": "call_probe_001",
        },
        "approve_accepted": True,
        "block_accepted": True,
        "empty_release_fallback": True,
        "delivery_ack_supported": True,
        "rejection_record": {
            "role": "tool",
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
            url = f"http://127.0.0.1:{srv.server_port}/api/admin/devin-capabilities/degrade"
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
            self.assertEqual(r["path"], "/api/admin/devin-capabilities/degrade")
            self.assertEqual(r["auth"], "Bearer crl_test_tok")
            self.assertEqual(r["body"]["version"], "3000.17.20")
            self.assertEqual(r["body"]["source"], "cliprobe")


if __name__ == "__main__":
    unittest.main()
