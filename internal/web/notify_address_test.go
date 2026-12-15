package web

import (
	"testing"

	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

// An alert about an agent opens the agents page at it (its pane's ":" kept
// as it is read back, see AgentsChat's readPick).
func TestAgentAddress(t *testing.T) {
	if got, want := agentAddress("0123abcd", "w27K:p1"), "/agents?s=0123abcd&pane=w27K%3Ap1"; got != want {
		t.Fatalf("%s, want %s", got, want)
	}
}

func TestAgentAddressWithStableIdentity(t *testing.T) {
	// Herdr default session normalizes empty muxSession to "default".
	herdrDefault := &term.Session{ID: "0123abcd", HostID: 7, Persistence: store.PersistHerdr, HerdrSession: ""}
	if got, want := agentAddressForSession(herdrDefault, "w1:p2"), "/agents?s=0123abcd&pane=w1%3Ap2&host=7&mux=herdr&mux_session=default"; got != want {
		t.Fatalf("herdr default = %q, want %q", got, want)
	}
	// Named herdr session preserves its session name.
	herdrNamed := &term.Session{ID: "0123abcd", HostID: 7, Persistence: store.PersistHerdr, HerdrSession: "work space"}
	if got, want := agentAddressForSession(herdrNamed, "w1:p2"), "/agents?s=0123abcd&pane=w1%3Ap2&host=7&mux=herdr&mux_session=work+space"; got != want {
		t.Fatalf("herdr named = %q, want %q", got, want)
	}
	// Tmux session carries host, mux=tmux, and mux_session.
	tmuxSess := &term.Session{ID: "deadbeef", HostID: 12, Persistence: store.PersistTmux, TmuxSession: "dev"}
	if got, want := agentAddressForSession(tmuxSess, "%3"), "/agents?s=deadbeef&pane=%253&host=12&mux=tmux&mux_session=dev"; got != want {
		t.Fatalf("tmux = %q, want %q", got, want)
	}
	// waitAlert carries the same stable identity for handled/retracted replacements.
	al := &waitAlert{session: "deadbeef", pane: "w1:p2", hostID: 9, mux: store.PersistHerdr, muxSession: "proj"}
	if got, want := agentAddressForAlert(al), "/agents?s=deadbeef&pane=w1%3Ap2&host=9&mux=herdr&mux_session=proj"; got != want {
		t.Fatalf("alert = %q, want %q", got, want)
	}
}
