// Pure formatting helpers for Codex approval policy + approvals_reviewer display.
// Kept dependency-free so node unit tests can import directly.

export interface CodexApprovalMetaLike {
  mode?: string
  collab?: string
  approvals_reviewer?: string
}

/**
 * Reports whether Codex's auto-review model handles escalated approval requests
 * instead of prompting the user. Returns false when approvals_reviewer is
 * missing, set to "user", or when the policy is "never" (no approvals asked).
 */
export function isCodexAutoReview(meta: CodexApprovalMetaLike | undefined, isCodex: boolean): boolean {
  if (!isCodex || !meta) return false
  if (meta.approvals_reviewer !== 'auto_review') return false
  return meta.mode !== 'never'
}

export interface CodexModeFormatArgs {
  meta?: CodexApprovalMetaLike
  isCodex: boolean
  collabNow?: string
  modeName: (m: string) => string
  wrapAutoReview: (base: string) => string
  autoReviewOnly: string
}

/**
 * Computes the user-visible mode label for a Codex session:
 * - In plan collaboration mode: "Plan" (unchanged).
 * - When approvals_reviewer === "auto_review" (and policy !== "never"):
 *   "<policy> · Auto review" (or "Auto review" if policy is absent).
 * - When approvals_reviewer is "user" or missing: "<policy>" (unchanged).
 */
export function formatCodexModeLabel({
  meta,
  isCodex,
  collabNow,
  modeName,
  wrapAutoReview,
  autoReviewOnly,
}: CodexModeFormatArgs): string {
  if (collabNow === 'plan') return modeName('plan')
  const rawMode = meta?.mode
  if (isCodexAutoReview(meta, isCodex)) {
    return rawMode ? wrapAutoReview(modeName(rawMode)) : autoReviewOnly
  }
  return modeName(rawMode || 'default')
}
