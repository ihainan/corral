#!/usr/bin/env python3
"""Daily cliprobe contract probe for Devin CLI structured approval hooks.

Implements the degrade-only daily probe required by:
  - screenmatch-no-id-agents-decision-v4.md §3 二.9
  - screenmatch-no-id-agents-decision-v5.md §2 & §5

Hard safety invariant:
  Probe results may ONLY disable degraded capabilities on an already-whitelisted
  Devin CLI version (via POST /api/admin/devin-capabilities/degrade). They NEVER
  open or admit any new or unwhitelisted version automatically.

Standard-library only.
"""

from __future__ import annotations

import argparse
import json
import os
import re
import subprocess
import sys
import urllib.error
import urllib.request
from dataclasses import dataclass, field
from typing import Any

# Must stay aligned with internal/devinhook/admission.go.
EXACT_WHITELIST: dict[str, dict[str, bool]] = {
    "3000.17.20": {
        "native_id": True,
        "structured_approval": True,
        "delivery_ack": True,
        "execution_result": True,
        "rejection_adoption": True,
        # v5 §2: Devin CLI does not persist allow attribution; always false.
        "decision_adoption": False,
    }
}

ALL_CAPABILITIES = (
    "native_id",
    "structured_approval",
    "delivery_ack",
    "execution_result",
    "rejection_adoption",
    "decision_adoption",
)

VERSION_RE = re.compile(r"\b(\d+\.\d+\.\d+)\b")
EXIT_CODE_LINE_RE = re.compile(r"^Exit code:\s*(-?\d+)\s*$")
BG_LINE_RE = re.compile(r"^Command running in background with ID:\s*(\S+)\s*$")
REJECT_PREFIX = "Tool execution was rejected: "


@dataclass
class ProbeOutcome:
    version: str
    whitelisted: bool
    auto_open_allowed: bool = False
    capabilities: dict[str, bool] = field(default_factory=dict)
    degraded: list[dict[str, str]] = field(default_factory=list)
    checks: dict[str, dict[str, Any]] = field(default_factory=dict)
    reported: list[dict[str, Any]] = field(default_factory=list)

    def to_dict(self) -> dict[str, Any]:
        return {
            "version": self.version,
            "whitelisted": self.whitelisted,
            "auto_open_allowed": False,
            "capabilities": self.capabilities,
            "degraded": self.degraded,
            "checks": self.checks,
            "reported": self.reported,
        }


def parse_version(raw: str) -> str:
    m = VERSION_RE.search(raw or "")
    return m.group(1) if m else ""


def detect_local_version(devin_bin: str) -> str:
    try:
        proc = subprocess.run(
            [devin_bin, "--version"],
            capture_output=True,
            text=True,
            timeout=10,
            check=False,
        )
    except OSError:
        return ""
    combined = f"{proc.stdout}\n{proc.stderr}"
    return parse_version(combined)


def _check_native_id(obs: dict[str, Any]) -> tuple[bool, str]:
    pr = obs.get("permission_request") or {}
    pt = obs.get("post_tool_use") or {}
    db = obs.get("sessions_db_tool_record") or {}
    pr_id = str(pr.get("tool_use_id") or "").strip()
    if not pr_id:
        return False, "PermissionRequest payload missing non-empty tool_use_id"
    if not str(pr.get("session_id") or "").strip():
        return False, "PermissionRequest payload missing session_id"
    if pt:
        pt_id = str(pt.get("tool_use_id") or "").strip()
        if pt_id and pt_id != pr_id:
            return False, f"PostToolUse tool_use_id ({pt_id}) != PermissionRequest ({pr_id})"
    if db:
        db_id = str(db.get("tool_call_id") or "").strip()
        if db_id and db_id != pr_id:
            return False, f"sessions.db tool_call_id ({db_id}) != PermissionRequest ({pr_id})"
    return True, "native tool_use_id present and consistent"


def _check_structured_approval(obs: dict[str, Any]) -> tuple[bool, str]:
    approve_ok = obs.get("approve_accepted")
    block_ok = obs.get("block_accepted")
    release_ok = obs.get("empty_release_fallback")
    if approve_ok is not True:
        return False, "approve decision JSON was not accepted by Devin CLI"
    if block_ok is not True:
        return False, "block decision JSON was not accepted by Devin CLI"
    if release_ok is not True:
        return False, "empty stdout exit-0 release did not fall back to terminal prompt"
    return True, "approve, block, and empty-output release verified"


def _check_delivery_ack(obs: dict[str, Any]) -> tuple[bool, str]:
    if obs.get("delivery_ack_supported") is not True:
        return False, "hook stdout close / delivery acknowledgement check failed"
    return True, "delivery acknowledgement verified"


def _check_execution_result(obs: dict[str, Any]) -> tuple[bool, str]:
    pt = obs.get("post_tool_use") or {}
    resp = pt.get("tool_response")
    if not isinstance(resp, dict):
        return False, "PostToolUse missing tool_response object"
    output = str(resp.get("output") or "")
    lines = [ln.strip() for ln in output.splitlines() if ln.strip()]
    if not lines:
        return False, "PostToolUse tool_response.output is empty"
    last_line = lines[-1]
    if not (EXIT_CODE_LINE_RE.match(last_line) or BG_LINE_RE.match(last_line)):
        return False, f"PostToolUse output tail lost Exit code / background format: {last_line!r}"
    # Verify failed-command case if provided (v5 §1.4: success can still be true on exit != 0).
    failed_case = obs.get("post_tool_use_nonzero")
    if isinstance(failed_case, dict):
        f_out = str((failed_case.get("tool_response") or {}).get("output") or "")
        f_lines = [ln.strip() for ln in f_out.splitlines() if ln.strip()]
        if not f_lines:
            return False, "PostToolUse non-zero exit fixture output is empty"
        m = EXIT_CODE_LINE_RE.match(f_lines[-1])
        if not m or int(m.group(1)) == 0:
            return False, f"PostToolUse non-zero exit tail missing non-zero Exit code: {f_lines[-1]!r}"
    return True, "PostToolUse execution result format verified"


def _check_rejection_adoption(obs: dict[str, Any]) -> tuple[bool, str]:
    rej = obs.get("rejection_record") or {}
    role = str(rej.get("role") or "").strip()
    content = str(rej.get("content") or "")
    marker = str(rej.get("expected_marker") or "").strip()
    if role != "tool":
        return False, f"rejection record role={role!r}, expected 'tool'"
    if not content.startswith(REJECT_PREFIX):
        return False, "rejection record content lost 'Tool execution was rejected: ' prefix"
    if not marker or f"[corral:{marker}]" not in content:
        return False, "rejection record content missing Corral block marker"
    return True, "sessions.db rejection record prefix and marker verified"


def evaluate_probe(version: str, observation: dict[str, Any]) -> ProbeOutcome:
    """Evaluate a Devin CLI observation against the exact whitelist.

    Never enables unwhitelisted versions; only detects capability degradations
    on whitelisted versions.
    """
    ver = parse_version(version) or version.strip()
    baseline = EXACT_WHITELIST.get(ver)
    whitelisted = baseline is not None

    checks: dict[str, dict[str, Any]] = {}
    check_fns = {
        "native_id": _check_native_id,
        "structured_approval": _check_structured_approval,
        "delivery_ack": _check_delivery_ack,
        "execution_result": _check_execution_result,
        "rejection_adoption": _check_rejection_adoption,
    }

    observed_caps: dict[str, bool] = {}
    for cap, fn in check_fns.items():
        ok, detail = fn(observation)
        checks[cap] = {"ok": ok, "detail": detail}
        observed_caps[cap] = ok
    # decision_adoption is always false unless proven AND manually added to code whitelist.
    checks["decision_adoption"] = {
        "ok": False,
        "detail": "allow attribution is not persisted by Devin CLI (v5 §2)",
    }
    observed_caps["decision_adoption"] = False

    outcome = ProbeOutcome(
        version=ver,
        whitelisted=whitelisted,
        auto_open_allowed=False,
        capabilities=observed_caps if whitelisted else {c: False for c in ALL_CAPABILITIES},
        checks=checks,
    )

    if not whitelisted:
        # Critical invariant (v4 二.9, task §4): probe NEVER opens new versions.
        return outcome

    for cap in ALL_CAPABILITIES:
        if baseline.get(cap, False) and not observed_caps.get(cap, False):
            outcome.degraded.append(
                {
                    "version": ver,
                    "capability": cap,
                    "reason": checks[cap]["detail"],
                }
            )
    return outcome


def post_degradations(
    outcome: ProbeOutcome,
    degrade_url: str,
    token: str = "",
    timeout_s: float = 10.0,
) -> list[dict[str, Any]]:
    """POST degraded capabilities to Corral's degrade-only admin endpoint.

    Never sends enable/open requests and does nothing for unwhitelisted versions.
    """
    if not outcome.whitelisted or not outcome.degraded:
        return []

    results: list[dict[str, Any]] = []
    headers = {"Content-Type": "application/json"}
    if token:
        headers["Authorization"] = f"Bearer {token}"

    for item in outcome.degraded:
        payload = json.dumps(
            {
                "version": item["version"],
                "capabilities": [item["capability"]],
                "reason": item["reason"],
                "source": "cliprobe",
            }
        ).encode("utf-8")
        req = urllib.request.Request(degrade_url, data=payload, headers=headers, method="POST")
        try:
            with urllib.request.urlopen(req, timeout=timeout_s) as resp:
                body = resp.read().decode("utf-8", errors="replace")
                results.append(
                    {
                        "capability": item["capability"],
                        "status": resp.status,
                        "ok": 200 <= resp.status < 300,
                        "body": body,
                    }
                )
        except urllib.error.HTTPError as exc:
            body = exc.read().decode("utf-8", errors="replace")
            results.append(
                {
                    "capability": item["capability"],
                    "status": exc.code,
                    "ok": False,
                    "body": body,
                }
            )
        except OSError as exc:
            results.append(
                {
                    "capability": item["capability"],
                    "status": 0,
                    "ok": False,
                    "body": str(exc),
                }
            )
    return results


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(
        description="Daily cliprobe contract checker for Devin CLI hooks (degrade-only)."
    )
    ap.add_argument("--version", default="", help="Override Devin CLI version string.")
    ap.add_argument("--devin-bin", default="devin", help="Devin CLI executable for --version detection.")
    ap.add_argument("--fixture", required=True, help="JSON file with observed hook/DB probe facts.")
    ap.add_argument(
        "--degrade-url",
        default="",
        help="Optional Corral degrade-only endpoint (e.g. http://127.0.0.1:8080/api/admin/devin-capabilities/degrade).",
    )
    ap.add_argument("--token", default="", help="Bearer PAT for --degrade-url (falls back to CORRAL_TOKEN).")
    args = ap.parse_args(argv)

    with open(args.fixture, "r", encoding="utf-8") as f:
        observation = json.load(f)

    version = args.version or str(observation.get("version") or "")
    if not version:
        version = detect_local_version(args.devin_bin)

    outcome = evaluate_probe(version, observation)
    if args.degrade_url and outcome.whitelisted and outcome.degraded:
        token = args.token or os.environ.get("CORRAL_TOKEN", "")
        outcome.reported = post_degradations(outcome, args.degrade_url, token=token)

    print(json.dumps(outcome.to_dict(), ensure_ascii=False, indent=2))
    if outcome.degraded:
        return 2
    return 0


if __name__ == "__main__":
    sys.exit(main())
