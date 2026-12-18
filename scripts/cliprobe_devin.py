#!/usr/bin/env python3
"""Daily cliprobe contract probe for Devin CLI structured approval hooks.

Implements the degrade-only daily probe required by:
  - screenmatch-no-id-agents-decision-v4.md §3 二.9
  - screenmatch-no-id-agents-decision-v5.md §2 & §5

Hard safety invariant:
  Probe results may ONLY disable degraded capabilities on an already-whitelisted
  Devin CLI version (via POST /api/v1/admin/devin-capabilities/degrade using an
  admin Bearer PAT). They NEVER open or admit any new or unwhitelisted version
  automatically.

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

# Round 3 §18 / P2-10: Match Go internal/devinhook/admission.go ParseVersion exactly
# (supports optional leading v/V, preserves 4th numeric segment, prerelease, build).
VERSION_TOKEN_RE = re.compile(r"^\d+\.\d+\.\d+(?:\.\d+)*(?:-[A-Za-z0-9._-]+)?(?:\+[A-Za-z0-9._-]+)?$")
# Round 3 §18 / P2-10: Match Go internal/devinhook/result.go tail & exact background rules.
EXIT_CODE_TAIL_RE = re.compile(r"(?:^|\n\n)Exit code:\s*(-?\d+)\s*$")
BG_EXACT_RE = re.compile(r"^Command running in background with ID:\s*([^\s\r\n]+)$")
REJECT_MARKER_RE = re.compile(r"[ \t]*\[corral:[0-9a-fA-F]{32,128}\]")
REJECT_PREFIX = "Tool execution was rejected: "


def strip_reject_marker(text: str) -> str:
    if not text or "[corral:" not in text:
        return text
    return REJECT_MARKER_RE.sub("", text).strip()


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
    s = (raw or "").strip()
    if not s:
        return ""
    for field in s.split():
        tok = field.strip("()[]{},;:\"'")
        if len(tok) > 1 and tok[0] in ("v", "V") and tok[1].isdigit():
            tok = tok[1:]
        if VERSION_TOKEN_RE.match(tok):
            return tok
    return ""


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


def _check_native_id(obs: dict[str, Any]) -> tuple[bool, str, str]:
    pr = obs.get("permission_request") or {}
    pt = obs.get("post_tool_use")
    db = obs.get("sessions_db_tool_record")
    pr_id = str(pr.get("tool_use_id") or "").strip()
    pr_sid = str(pr.get("session_id") or "").strip()
    if not pr_id:
        return False, "native_id_missing_permission_request_id", "PermissionRequest payload missing non-empty tool_use_id"
    if not pr_sid:
        return False, "native_id_missing_session_id", "PermissionRequest payload missing session_id"
    if not isinstance(pt, dict):
        return False, "native_id_missing_post_tool_use", "PostToolUse payload missing"
    # P2-10 / Round 3 §18: PostToolUse.tool_use_id AND session_id are mandatory and must match.
    pt_id = str(pt.get("tool_use_id") or "").strip()
    if not pt_id:
        return False, "native_id_missing_post_tool_use_id", "PostToolUse payload missing non-empty tool_use_id"
    if pt_id != pr_id:
        return False, "native_id_post_tool_use_mismatch", "PostToolUse tool_use_id does not match PermissionRequest"
    pt_sid = str(pt.get("session_id") or "").strip()
    if not pt_sid:
        return False, "native_id_missing_post_tool_use_session_id", "PostToolUse payload missing non-empty session_id"
    if pt_sid != pr_sid:
        return False, "native_id_post_tool_use_session_mismatch", "PostToolUse session_id does not match PermissionRequest"
    if isinstance(db, dict):
        db_id = str(db.get("tool_call_id") or "").strip()
        if not db_id or db_id != pr_id:
            return False, "native_id_sessions_db_mismatch", "sessions.db tool_call_id missing or mismatched"
        db_sid = str(db.get("session_id") or "").strip()
        if db_sid and db_sid != pr_sid:
            return False, "native_id_sessions_db_session_mismatch", "sessions.db session_id does not match PermissionRequest"
    return True, "ok", "native tool_use_id present and consistent"


def _check_structured_approval(obs: dict[str, Any]) -> tuple[bool, str, str]:
    approve_ok = obs.get("approve_accepted")
    block_ok = obs.get("block_accepted")
    release_ok = obs.get("empty_release_fallback")
    if approve_ok is not True:
        return False, "structured_approval_approve_failed", "approve decision JSON was not accepted by Devin CLI"
    if block_ok is not True:
        return False, "structured_approval_block_failed", "block decision JSON was not accepted by Devin CLI"
    if release_ok is not True:
        return False, "structured_approval_release_failed", "empty stdout exit-0 release did not fall back to terminal prompt"
    return True, "ok", "approve, block, and empty-output release verified"


def _check_delivery_ack(obs: dict[str, Any]) -> tuple[bool, str, str]:
    if obs.get("delivery_ack_supported") is not True:
        return False, "delivery_ack_failed", "hook stdout close / delivery acknowledgement check failed"
    return True, "ok", "delivery acknowledgement verified"


def _normalize_output(raw: Any) -> str:
    return str(raw or "").replace("\r\n", "\n").rstrip("\n\r \t")


def _check_execution_result(obs: dict[str, Any]) -> tuple[bool, str, str]:
    pt = obs.get("post_tool_use") or {}
    resp = pt.get("tool_response")
    if not isinstance(resp, dict):
        return False, "execution_result_missing_response", "PostToolUse missing tool_response object"
    output = _normalize_output(resp.get("output"))
    if not output:
        return False, "execution_result_empty_output", "PostToolUse tool_response.output is empty"
    if not (BG_EXACT_RE.match(output.strip()) or EXIT_CODE_TAIL_RE.search(output)):
        return False, "execution_result_tail_format_changed", "PostToolUse output tail lost double-newline Exit code / exact background format"
    # Verify failed-command case if provided (v5 §1.4: success can still be true on exit != 0).
    failed_case = obs.get("post_tool_use_nonzero")
    if isinstance(failed_case, dict):
        f_out = _normalize_output((failed_case.get("tool_response") or {}).get("output"))
        if not f_out:
            return False, "execution_result_nonzero_empty", "PostToolUse non-zero exit fixture output is empty"
        m = EXIT_CODE_TAIL_RE.search(f_out)
        if not m or int(m.group(1)) == 0:
            return False, "execution_result_nonzero_missing_code", "PostToolUse non-zero exit tail missing non-zero Exit code"
    return True, "ok", "PostToolUse execution result format verified"


def _check_rejection_adoption(obs: dict[str, Any]) -> tuple[bool, str, str]:
    pr = obs.get("permission_request") or {}
    pr_sid = str(pr.get("session_id") or "").strip()
    pr_id = str(pr.get("tool_use_id") or "").strip()
    rej = obs.get("rejection_record") or {}
    role = str(rej.get("role") or "").strip()
    content = str(rej.get("content") or "")
    marker = str(rej.get("expected_marker") or "").strip()
    rej_sid = str(rej.get("session_id") or "").strip()
    rej_id = str(rej.get("tool_call_id") or "").strip()
    if role != "tool":
        return False, "rejection_adoption_wrong_role", "rejection record role is not 'tool'"
    # Round 3 §18: Both session_id and tool_call_id must be non-empty and match PermissionRequest.
    if not rej_sid or not pr_sid or rej_sid != pr_sid:
        return False, "rejection_adoption_session_mismatch", "rejection record missing or mismatched session_id"
    if not rej_id or not pr_id or rej_id != pr_id:
        return False, "rejection_adoption_tool_call_id_mismatch", "rejection record missing or mismatched tool_call_id"
    if not content.startswith(REJECT_PREFIX):
        return False, "rejection_adoption_missing_prefix", "rejection record content lost 'Tool execution was rejected: ' prefix"
    if not marker or f"[corral:{marker}]" not in content:
        return False, "rejection_adoption_missing_marker", "rejection record content missing Corral block marker"
    return True, "ok", "sessions.db rejection record prefix and marker verified"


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
        ok, code, detail = fn(observation)
        checks[cap] = {"ok": ok, "code": code, "detail": strip_reject_marker(detail)}
        observed_caps[cap] = ok
    # decision_adoption is always false unless proven AND manually added to code whitelist.
    checks["decision_adoption"] = {
        "ok": False,
        "code": "not_supported_by_cli",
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
            # P3-02: Emit ONLY structured error codes in reason (never raw output or markers).
            outcome.degraded.append(
                {
                    "version": ver,
                    "capability": cap,
                    "reason": str(checks[cap]["code"]),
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
        help="Optional Corral degrade-only endpoint (e.g. http://127.0.0.1:8080/api/v1/admin/devin-capabilities/degrade).",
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
