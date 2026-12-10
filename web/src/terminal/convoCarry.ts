// The pane in front going from not yet known to a pane: the agents page opens
// an agent before the host's summary names the pane it is in (a tmux
// session's focused pane, say), and names it on the next sessions poll. When
// what was read under the unknown pane is of that same pane (its bind says
// so), it is the same agent: what was read is carried over to the new key
// rather than read again from nothing, so the conversation is not reset and
// the dock's question card is not taken down and drawn again (a choice
// clicked meanwhile was lost, and the review step flashed "loading").
export function shouldCarryConvo(fromPane: string | undefined, toPane: string | undefined, boundPane: string | undefined): boolean {
  return fromPane === undefined && !!toPane && boundPane === toPane
}

// What a group's agent view is known by to React (its `key`): the entry's key,
// except that a session first listed by itself (a tmux session before the
// host's summary names the agent in it) and then as the agent in one of its
// panes keeps the identity it had. It is the same agent on screen; remounting
// would throw away its conversation and draw the dock's question card again.
export type ViewIdentity = { s: string; pane?: string; key: string; view: string }

export function nextViewIdentity(prev: ViewIdentity | undefined, s: string, pane: string | undefined, key: string): ViewIdentity {
  if (prev && prev.s === s) {
    if (prev.pane === undefined && pane !== undefined) return { s, pane, key, view: prev.view }
    if (prev.pane === pane && prev.key === key) return prev
  }
  return { s, pane, key, view: key }
}

// The tab in front showing a session by itself, the session then listed as
// the agent in one of its panes (see nextViewIdentity): the tab becomes that
// agent's, in place — same tab, not another opened beside it (which redrew
// the view and left the session's tab behind, of an entry no longer listed).
// Not where the agent has a tab already: that one is gone to, as before.
export function adoptsTab(
  tab: { s: string; pane?: string; key: string } | undefined,
  cur: { s: string; pane?: string; key: string },
  agentHasTab: boolean,
): boolean {
  return !!tab && !agentHasTab && tab.key !== cur.key && tab.s === cur.s && tab.pane === undefined && cur.pane !== undefined
}
