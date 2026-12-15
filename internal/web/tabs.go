package web

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

// The tmux and herdr sessions a user has open, kept in the database
// (store.OpenTab) so that the gateway opens them again by itself after it
// restarts (see restore.go). A record is written as its session is set up,
// before it is published (term.StartOptions.Register): none of its ends can
// come first. It goes with the session, but where the gateway stops: then
// it is kept, with when, and since when nobody had looked.

// tabHeartbeat: how often running sessions are recorded as running (for a
// gateway that is killed, not stopped).
const tabHeartbeat = 10 * time.Minute

func formatTmuxRemoteServer(socketPath, serverPID string) string {
	switch {
	case socketPath != "" && serverPID != "":
		return socketPath + "#" + serverPID
	case serverPID != "":
		return serverPID
	default:
		return socketPath
	}
}

func splitTmuxRemoteServer(v string) (socketPath, serverPID string) {
	if v == "" {
		return "", ""
	}
	if i := strings.LastIndexByte(v, '#'); i >= 0 {
		return v[:i], v[i+1:]
	}
	if isDigits(v) {
		return "", v
	}
	return v, ""
}

func sessionRemoteIdentity(sess *term.Session) (remoteID, remoteServer string) {
	if sess == nil {
		return "", ""
	}
	switch sess.CurrentPersistence() {
	case store.PersistTmux:
		pid, sock := sess.CurrentTmuxServerIdentity()
		return sess.CurrentTmuxSessionID(), formatTmuxRemoteServer(sock, pid)
	case store.PersistHerdr:
		sock, dir := sess.CurrentHerdrIdentity()
		return dir, sock
	default:
		return "", ""
	}
}

// remoteIdentityMatches verifies that a probed remote mux session is the same
// remote instance that was previously persisted in open_tabs. Whenever either
// side carries an instance ID or server identity, both sides must be non-empty
// and match (failing closed on pre-0055 legacy rows with empty remote_id /
// remote_server so a session recreated during upgrade never inherits an old ID).
// Only when both stored and probed fields are empty (e.g. minimal stand-in
// mocks that emit no instance identity) does it treat them as matching.
func remoteIdentityMatches(kind, storedID, storedServer, probedID, probedServer string) bool {
	if storedID != "" || probedID != "" {
		if storedID == "" || probedID == "" || probedID != storedID {
			return false
		}
	}
	if storedServer != "" || probedServer != "" {
		if storedServer == "" || probedServer == "" {
			return false
		}
		if kind == store.PersistTmux {
			sSock, sPID := splitTmuxRemoteServer(storedServer)
			pSock, pPID := splitTmuxRemoteServer(probedServer)
			if sPID != "" || pPID != "" {
				if sPID == "" || pPID == "" || pPID != sPID {
					return false
				}
			}
			if sSock != "" || pSock != "" {
				if sSock == "" || pSock == "" || pSock != sSock {
					return false
				}
			}
			return true
		}
		if probedServer != storedServer {
			return false
		}
	}
	return true
}

// tabWithinRestoreWindow reports whether a persisted open_tabs record is still
// within both the gateway restart freshness window (restoreFresh) and the
// configured idle detach timeout.
func tabWithinRestoreWindow(t *store.OpenTab, now time.Time, detachTimeout time.Duration) bool {
	if t == nil {
		return false
	}
	if now.Sub(time.Unix(t.AliveAt, 0)) > restoreFresh {
		return false
	}
	idle := time.Unix(t.IdleSince, 0)
	if t.IdleSince == 0 {
		idle = time.Unix(t.AliveAt, 0)
	}
	return now.Sub(idle) <= detachTimeout
}

// tabOf is the record of a session just set up.
func tabOf(sess *term.Session, owner, host int64, cfg string) *store.OpenTab {
	kind, name := sess.CurrentPersistence(), sess.Info().MuxSession
	def := false
	if kind == store.PersistHerdr && (name == "" || name == "default") {
		name, def = "default", true // (herdr's default session: one name, see sameMux)
	}
	snap := sess.Snapshot()
	var idle int64 // (since when nobody looked: one opened again keeps it. review526-4)
	if !snap.IdleSince.IsZero() {
		idle = snap.IdleSince.Unix()
	}
	remoteID, remoteServer := sessionRemoteIdentity(sess)
	return &store.OpenTab{SessionID: sess.ID, OwnerID: owner, HostID: host, Kind: kind, Name: name, HerdrDefault: def,
		HostConfig: cfg, Cols: snap.Cols, Rows: snap.Rows, IdleSince: idle, AliveAt: time.Now().Unix(),
		RemoteID: remoteID, RemoteServer: remoteServer}
}

// registerOpened is the Register of a session a person opens (tmux or
// herdr): kept while the login that opened it is valid, in the same
// transaction (a revocation committed before: refused, nothing published),
// and while the host is as it was dialed (changed: refused too).
// The database failing otherwise: opened all the same, not kept (it is not
// opened again after a restart; the browser still does).
func (s *Server) registerOpened(owner, host int64, cfg, login string, explicitSocket bool, remoteID, remoteServer string) func(context.Context, *term.Session) error {
	return func(ctx context.Context, sess *term.Session) error {
		p := sess.CurrentPersistence()
		if p != store.PersistTmux && p != store.PersistHerdr {
			return nil
		}
		actualCfg := cfg
		if scfg := sess.CurrentHostConfig(); scfg != "" {
			actualCfg = scfg
		}
		rec := tabOf(sess, owner, host, actualCfg)
		if remoteID != "" && rec.RemoteID == "" {
			rec.RemoteID = remoteID
		}
		if remoteServer != "" && rec.RemoteServer == "" {
			rec.RemoteServer = remoteServer
		}
		err := s.store.RegisterTab(ctx, rec, login, s.auth.LoginRule(),
			func(h *store.Host) bool {
				if explicitSocket && p == store.PersistTmux {
					return hostConfig(h) == baseHostConfig(actualCfg)
				}
				return hostConfigFor(h, p, h.TmuxSocket) == actualCfg
			})
		switch {
		case errors.Is(err, store.ErrNoLogin), errors.Is(err, store.ErrHostChanged):
			return err
		case err != nil && ctx.Err() == nil:
			s.log.Warn("open tabs: a session not kept", "err", err)
		}
		return nil
	}
}

// onSessionFallback handles a tmux/herdr session whose PTY fallback marker
// arrived after Manager.Start's initial wait: stop any herdr watcher and clear
// its state, remove any open_tabs entry written before fallback, and notify
// connected viewers over the existing session meta channel so the plain-terminal
// hint banner shows right away.
func (s *Server) onSessionFallback(sess *term.Session) {
	s.stopHerdrWatch(sess)
	s.stopTmuxWatch(sess)
	ctx, cancel := s.endCtx()
	defer cancel()
	if err := s.store.DeleteTab(ctx, sess.OwnerID, sess.ID); err != nil {
		s.log.Warn("open tabs: late fallback tab not removed", "session", sess.ID, "err", err)
	}
	sess.PublishMeta([]byte(`{"t":"meta","persistence":"none","mux_session":"","no_mux":true}`))
	s.events.NotifyAgentsChanged(sess.OwnerID, sess.HostID)
}

// onSessionFallbackTmux handles an auto_new herdr session whose PTY fell back
// to tmux after Manager.Start's initial wait.
func (s *Server) onSessionFallbackTmux(h *store.Host) func(*term.Session) {
	return func(sess *term.Session) {
		s.stopHerdrWatch(sess)
		ctx, cancel := s.endCtx()
		defer cancel()
		muxName := sess.CurrentTmuxSession()
		if b, err := json.Marshal(map[string]any{
			"t":           "meta",
			"persistence": store.PersistTmux,
			"mux_session": muxName,
		}); err == nil {
			sess.PublishMeta(b)
		}
		s.bindTmuxSessionIDOnAttach(ctx, sess)
		s.readTmuxPrefixOnAttach(ctx, sess)
		s.startTmuxWatch(sess, h)
		s.events.NotifyAgentsChanged(sess.OwnerID, sess.HostID)
	}
}

// tabEnded keeps or removes the record of a session that ended: kept (with
// when it was last running, and since when nobody looked: then, if someone
// did) where the gateway stopped it; removed otherwise.
func (s *Server) tabEnded(sess *term.Session) {
	if p := sess.CurrentPersistence(); p != store.PersistTmux && p != store.PersistHerdr {
		return
	}
	ctx, cancel := s.endCtx()
	defer cancel()
	snap := sess.Snapshot()
	var err error
	if snap.Reason == term.ReasonShutdown {
		idle := snap.IdleSince
		if idle.IsZero() {
			idle = snap.EndedAt
		}
		remoteID, remoteServer := sessionRemoteIdentity(sess)
		err = s.store.KeepTabs(ctx, []store.TabState{{SessionID: sess.ID, OwnerID: sess.OwnerID, AliveAt: snap.EndedAt.Unix(), IdleSince: idle.Unix(), Cols: snap.Cols, Rows: snap.Rows, RemoteID: remoteID, RemoteServer: remoteServer}})
	} else {
		err = s.store.DeleteTab(ctx, sess.OwnerID, sess.ID)
	}
	if err != nil {
		s.log.Warn("open tabs: a session's end not recorded", "session", sess.ID, "err", err)
	}
}

// endCtx bounds a write made as a session ends: by the stop's deadline
// while the gateway stops, else five seconds.
func (s *Server) endCtx() (context.Context, context.CancelFunc) {
	s.stopMu.Lock()
	stop := s.stopCtx
	s.stopMu.Unlock()
	if stop != nil {
		return context.WithCancel(stop)
	}
	return context.WithTimeout(context.Background(), 5*time.Second)
}

// RunTabHeartbeat records the running sessions as running every
// tabHeartbeat, until ctx ends.
func (s *Server) RunTabHeartbeat(ctx context.Context) {
	t := time.NewTicker(tabHeartbeat)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		s.keepRunningTabs(ctx)
	}
}

func (s *Server) keepRunningTabs(ctx context.Context) {
	now := time.Now().Unix()
	var states []store.TabState
	for _, sess := range s.terms.ActiveAll() {
		if p := sess.CurrentPersistence(); p != store.PersistTmux && p != store.PersistHerdr {
			continue
		}
		snap := sess.Snapshot()
		if !term.IsActiveState(snap.State) {
			continue
		}
		var idle int64
		if !snap.IdleSince.IsZero() {
			idle = snap.IdleSince.Unix()
		}
		remoteID, remoteServer := sessionRemoteIdentity(sess)
		states = append(states, store.TabState{SessionID: sess.ID, OwnerID: sess.OwnerID, AliveAt: now, IdleSince: idle, Cols: snap.Cols, Rows: snap.Rows, RemoteID: remoteID, RemoteServer: remoteServer})
	}
	if err := s.store.KeepTabs(ctx, states); err != nil && ctx.Err() == nil {
		s.log.Warn("open tabs: running sessions not recorded", "err", err)
	}
}

// BeginShutdown stops what opens sessions: the manager refuses new ones,
// restores are cancelled, opens under way are cancelled and new ones refused (only those: other
// requests drain; one cancelled would answer "sign in", which signs the
// page out), and writes made as sessions end are bounded by stop (the
// stop's deadline).
func (s *Server) BeginShutdown(stop context.Context) {
	s.stopMu.Lock()
	s.stopCtx = stop
	s.stopMu.Unlock()
	s.terms.BeginShutdown()
	s.stopRestores()
	s.stopReconnects()
	s.closeCorraldNotify()
	s.sockMu.Lock()
	s.stopping = true
	for _, m := range s.pending {
		for ls := range m {
			if ls.opens {
				ls.cancel()
			}
		}
	}
	s.sockMu.Unlock()
}
