// While a structured approval card is waiting for the user, the step line must
// show "awaiting approval" (live=true, moving=false) even if the host pane
// poller still reports agentStatus === 'working'. Once approved, moving turns
// back on so the step line shows "running".
export function resolveWorkRunningState(
  agentStatus: string | undefined,
  awaitingApproval: boolean,
): { working: boolean; waits: boolean } {
  const waits = agentStatus === 'blocked' || awaitingApproval
  const working = agentStatus === 'working' && !awaitingApproval
  return { working, waits }
}
