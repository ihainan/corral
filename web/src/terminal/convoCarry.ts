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

function parseTmuxPaneKey(key: string, pane: string): { host: string; srv: string; sid: string } | null {
  const suffix = '|' + pane
  if (!pane || !key.endsWith(suffix)) return null
  const head = key.slice(0, -suffix.length)
  const first = head.indexOf('|')
  if (first <= 0) return null
  const host = head.slice(0, first)
  if (!/^\d+$/.test(host)) return null
  if (!head.startsWith('|tmux|', first)) return null
  const rest = head.slice(first + '|tmux|'.length)
  const srvSep = rest.indexOf('|')
  if (srvSep < 0) return null
  const srv = rest.slice(0, srvSep)
  const sid = rest.slice(srvSep + 1)
  if (!sid) return null
  return { host, srv, sid }
}

// True when `fromKey` is an earlier/pre-summary tmux paned key (e.g.
// `23|tmux||name:demo|%1` or partial server identity) upgrading to a more
// specific tmux key (`23|tmux|/tmp/...#99|$0|%1`) for the exact same host+pane.
// Rejects draft tabs, exited-agent keys, and unrelated tmux session IDs.
export function isTmuxPaneKeyUpgrade(fromKey: string, toKey: string, pane: string): boolean {
  if (!pane || fromKey === toKey) return false
  const from = parseTmuxPaneKey(fromKey, pane)
  const to = parseTmuxPaneKey(toKey, pane)
  if (!from || !to || from.host !== to.host) return false
  if (from.sid.startsWith('name:')) {
    return !to.sid.startsWith('name:') || (from.srv !== to.srv && !!to.srv)
  }
  return from.sid === to.sid && from.srv !== to.srv && !!to.srv
}

// What a group's agent view is known by to React (its `key`): the entry's key,
// except that a session first listed by itself (a tmux session before the
// host's summary names the agent in it) and then as the agent in one of its
// panes — or a pre-summary tmux paned key (`host|tmux||name:w|%1`) upgrading
// to its server/session-id key (`host|tmux|sock#pid|$0|%1`) for the exact same
// session and pane — keeps the identity it had. It is the same agent on screen;
// remounting would throw away its conversation and draw the dock's question card again.
export type ViewIdentity = { s: string; pane?: string; key: string; view: string }

export function nextViewIdentity(prev: ViewIdentity | undefined, s: string, pane: string | undefined, key: string): ViewIdentity {
  if (prev && prev.s === s) {
    if (prev.pane === undefined && pane !== undefined) return { s, pane, key, view: prev.view }
    if (prev.pane === pane && prev.key === key) return prev
    if (prev.pane !== undefined && prev.pane === pane && isTmuxPaneKeyUpgrade(prev.key, key, pane)) {
      return { s, pane, key, view: prev.view }
    }
  }
  return { s, pane, key, view: key }
}

// The tab in front showing a session by itself, the session then listed as
// the agent in one of its panes (see nextViewIdentity), OR a pre-summary tmux
// paned tab (`host|tmux||name:w|%1`) upgrading once tmux summary arrives with
// server/session identity (`host|tmux|sock#pid|$0|%1`) for the same session
// and pane: the tab becomes that agent's, in place — same tab, not another
// opened beside it (which redrew the view and left the old tab behind).
// Not where the agent has a tab already: that one is gone to, as before.
export function adoptsTab(
  tab: { s: string; pane?: string; key: string } | undefined,
  cur: { s: string; pane?: string; key: string },
  agentHasTab: boolean,
): boolean {
  if (!tab || agentHasTab || tab.key === cur.key || tab.s !== cur.s || cur.pane === undefined) return false
  if (tab.pane === undefined) return !tab.key.startsWith('draft:') && !tab.key.startsWith('__draft__:')
  return tab.pane === cur.pane && isTmuxPaneKeyUpgrade(tab.key, cur.key, cur.pane)
}
