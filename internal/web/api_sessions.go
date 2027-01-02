package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/netguard"
	"github.com/ihainan/corral/internal/sftplite"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
	"github.com/ihainan/corral/internal/vault"
)

func vaultSealed(c *store.Credential) vault.Sealed {
	return vault.Sealed{Ciphertext: c.Ciphertext, WrappedKey: c.WrappedKey, KeyID: c.KeyID}
}

func parseInt(s string) (int64, error) { return strconv.ParseInt(s, 10, 64) }

// failureReason turns a connection error into a fixed category. Remote error
// text is never returned or stored: a hostile server controls it and could
// echo back the password it was sent.
func failureReason(err error) string {
	var ne net.Error
	msg := err.Error()
	switch {
	case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()):
		return "timeout"
	case strings.Contains(msg, "connection refused"):
		return "refused"
	case strings.Contains(msg, "no such host") || strings.Contains(msg, "cannot resolve"):
		return "dns"
	case strings.Contains(msg, "network is unreachable") || strings.Contains(msg, "no route to host"):
		return "unreachable"
	case strings.Contains(msg, "cannot use private key"):
		return "bad_key"
	case strings.Contains(msg, "no common algorithm"):
		return "handshake_algo"
	case strings.Contains(msg, "ssh: handshake failed") &&
		(strings.Contains(msg, "connection reset by peer") || strings.Contains(msg, "broken pipe") || strings.Contains(msg, "ssh: disconnect")):
		return "handshake_reset"
	case strings.Contains(msg, "ssh: handshake failed"):
		return "handshake"
	default:
		return "other"
	}
}

func (s *Server) apiListSessions(w http.ResponseWriter, r *http.Request) {
	// When it was read, by the clock alerts are numbered by (Note.Seq): the
	// page tells the app icon's count with it, ordered with the alerts'.
	// X-Corral-Instance lets TerminalTabs notice a gateway restart even when
	// every session restored under its preserved SessionID before the poll.
	u := currentUser(r)
	if s.observer != nil {
		s.observer.EnsureUserObserved(u.ID)
	}
	w.Header().Set("X-Corral-Now", strconv.FormatInt(time.Now().UnixMicro(), 10))
	w.Header().Set("X-Corral-Instance", instance)
	writeJSONCompressed(w, r, http.StatusOK, s.listMergedSessions(u.ID))
}

func (s *Server) apiOpenSession(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var b openBody
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	// Waiting for the turn and everything after it end with the login at
	// the latest, and revoking access (sign-out, disable, password change,
	// host deletion) cancels them.
	expiry, err := s.auth.LoginExpiry(r.Context(), loginHash(r))
	if err != nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
		return
	}
	ctx, cancel := context.WithDeadline(r.Context(), expiry)
	defer cancel()
	untrack := s.trackPending(u.ID, &liveSocket{loginHash: loginHash(r), hostID: b.HostID, cancel: cancel, opens: true})
	defer untrack()
	// Opens, edits and forwarding dials of one host take turns, so two taps
	// cannot both find nothing running and start two, and an open reads the
	// host, its credential and its pinned key as they are together. The
	// response is written after the turn is over.
	resp, err := s.underHostGate(ctx, u.ID, b.HostID, func(w http.ResponseWriter) { s.openSession(ctx, w, r, &b) })
	// Cancelled by the gateway stopping: not signed out (a 401 signs the
	// page out), nor a failure of the host (whatever the step cancelled
	// answered); to be tried again once it is back. review525-2
	if s.terms.Closing() && ctx.Err() != nil && r.Context().Err() == nil && (err != nil && !errors.Is(err, errGateBusy) || err == nil && resp.status >= 400) {
		writeError(w, http.StatusServiceUnavailable, "restarting", "the gateway is restarting; try again in a moment")
		return
	}
	switch {
	case errors.Is(err, errGateBusy):
		writeError(w, http.StatusTooManyRequests, "busy", "this host is already being opened; try again in a moment")
	case err != nil && r.Context().Err() == nil:
		writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in") // signed out or expired while waiting
	case err == nil:
		resp.writeTo(w)
	}
}

type openBody struct {
	HostID   int64  `json:"host_id"`
	Cols     int    `json:"cols"`
	Rows     int    `json:"rows"`
	Password string `json:"password"` // for hosts set to ask every time
	// After a host key change or first-use check: the fingerprint the user saw
	// and accepted. The connection only goes ahead if the host presents exactly this key.
	AcceptFingerprint string `json:"accept_fingerprint"`
	// VerifyFirstUse asks the gateway to stop during the SSH handshake before
	// sending credentials when no host key is pinned yet, returning
	// host_key_unknown with the fingerprint for explicit user confirmation.
	VerifyFirstUse bool `json:"verify_first_use,omitempty"`
	// KeepCorrald controls whether an existing corrald authorization carries
	// over to the newly accepted host key (nil or false = freeze/rebind; true = rebind to new key).
	KeepCorrald *bool `json:"keep_corrald"`
	// What to open; absent, the host is asked what it has and the answer
	// lists it to choose from (with Pending, the connection kept for that).
	Open    *openChoice `json:"open"`
	Pending string      `json:"pending"`
}

// cancelled: err is a context's end (it tells nothing of what was asked).
func cancelled(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// openSession runs with the host's turn held; ctx ends with the login.
func (s *Server) openSession(ctx context.Context, w http.ResponseWriter, r *http.Request, b *openBody) {
	u := currentUser(r)
	switch ok, err := s.auth.LoginValid(ctx, loginHash(r)); {
	case ctx.Err() != nil:
		if r.Context().Err() == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
		}
		return
	case err != nil:
		s.internalError(w, r, err)
		return
	case !ok:
		writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
		return
	}
	h, err := s.store.Host(ctx, u.ID, b.HostID)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "no such host")
		return
	}
	sshCfg := hostConfig(h)
	pickerCfg := hostConfigFor(h, store.PersistTmux, h.TmuxSocket)
	var choice *openChoice
	if b.Open != nil {
		if b.Open.Kind == openTmuxNew && b.Open.Name != "" {
			if !validTmuxSessionName(b.Open.Name) {
				writeError(w, http.StatusBadRequest, "invalid_session_name", "session name must be 1–256 bytes with no control characters")
				return
			}
			if reason, msg := tmuxCreateNameReason(b.Open.Name); reason != "" {
				writeErrorExtra(w, http.StatusUnprocessableEntity, "invalid_session_name", msg, map[string]any{"field": "name", "reason": reason})
				return
			}
		}
		if b.Open.Kind == openHerdrNew && b.Open.Name != "" && !herdrNameRE.MatchString(b.Open.Name) {
			writeError(w, http.StatusBadRequest, "invalid_session_name", "session name may only contain letters, digits, dashes and underscores (1–64 characters)")
			return
		}
		if b.Open.Kind == openTmux && b.Open.TmuxSocket != nil && !isValidTmuxSocket(*b.Open.TmuxSocket) {
			writeErrorExtra(w, http.StatusUnprocessableEntity, "invalid_field", tmuxSocketError(*b.Open.TmuxSocket), map[string]string{"field": "tmux_socket"})
			return
		}
		if (b.Open.Kind == openTmux || b.Open.Kind == openTmuxNew) && b.Open.ListedSocket != nil && !isValidTmuxSocket(*b.Open.ListedSocket) {
			writeErrorExtra(w, http.StatusUnprocessableEntity, "invalid_field", tmuxSocketError(*b.Open.ListedSocket), map[string]string{"field": "tmux_socket"})
			return
		}
		if !b.Open.valid() {
			writeError(w, http.StatusBadRequest, "bad_request", "unknown choice of what to open")
			return
		}
		choice = b.Open
	}
	// Stale picker check: before reusing any running terminal or opening anything,
	// verify that a picker choice's listed socket still matches the host's current
	// tmux_socket. Prevents a stale picker from opening (or reusing) a same-ID /
	// same-name session on a different tmux server after the host socket changed.
	if choice != nil && (choice.Kind == openTmux || choice.Kind == openTmuxNew) && choice.ListedSocket != nil && *choice.ListedSocket != h.TmuxSocket {
		extra := map[string]any{}
		if s.opening.acquire(u.ID) {
			defer s.opening.release(u.ID)
			client := s.picks.take(b.Pending, u.ID, h.ID, pickerCfg, loginHash(r))
			if client == nil && (h.Auth != store.AuthAsk || b.Password != "") {
				var ok bool
				if client, sshCfg, ok = s.dialForOpen(ctx, w, r, h, b, sshCfg); !ok {
					return
				}
				pickerCfg = withTmuxConfig(sshCfg, store.PersistTmux, h.TmuxSocket)
			}
			if client != nil {
				refreshed, authOK := s.probeRefreshedPicker(ctx, r, u.ID, h, sshCfg, pickerCfg, client)
				if !authOK {
					writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
					return
				}
				if refreshed != nil {
					extra = refreshed
				}
			}
		}
		writeErrorExtra(w, http.StatusConflict, "session_list_changed", "the tmux session list has changed; please pick again", extra)
		return
	}
	targetSock := h.TmuxSocket
	explicitSock := false
	if choice != nil && choice.Kind == openTmux && choice.TmuxSocket != nil {
		targetSock = *choice.TmuxSocket
		explicitSock = true
	}
	sessionCfg := sshCfg
	if choice != nil && (choice.Kind == openTmux || choice.Kind == openTmuxNew) {
		sessionCfg = withTmuxConfig(sshCfg, store.PersistTmux, targetSock)
	}

	// Every gateway terminal attached to one tmux or herdr session would
	// only mirror the first (and fight it over the terminal size). Opening
	// one that a terminal of this host shows returns that terminal, as long
	// as it was made with the host's current settings. (For "ask" hosts this
	// re-attaches without a password, like opening the terminal from the
	// list: no new connection is made and nothing is sent to the host.)
	if choice != nil && (choice.Kind == openTmux || choice.Kind == openHerdr) {
		for _, rs := range s.terms.Active(u.ID, h.ID) {
			matched := false
			if rs.HostConfig == sessionCfg && sessionKind(rs.CurrentPersistence()) == choice.Kind {
				if choice.Kind == openTmux && choice.SessionID != "" && rs.CurrentTmuxSessionID() != "" {
					matched = rs.CurrentTmuxSessionID() == choice.SessionID && (choice.Name == "" || rs.CurrentTmuxSession() == choice.Name)
				} else {
					matched = sameMux(choice.Kind, rs.Info().MuxSession, choice.Name)
				}
			}
			if matched {
				if rs.CurrentPersistence() == store.PersistTmux {
					s.bindTmuxPermissionLaunches(rs)
				}
				if rs.State() == term.StateReconnecting {
					s.retryReconnectNow(u.ID, h.ID)
				} else if mgr := s.CorraldManager(); mgr != nil && rs.Client() != nil {
					mgr.MaybeRetryPendingCleanup(u.ID, h.ID, u.Username, rs.Client())
				}
				// Marked as reused: a client that gave up on this open must
				// not close it, as other devices may be using it.
				writeJSON(w, http.StatusOK, struct {
					term.Info
					Reused bool `json:"reused"`
				}{rs.Info(), true})
				return
			}
		}
	}

	if !s.opening.acquire(u.ID) {
		writeError(w, http.StatusTooManyRequests, "busy", "too many hosts are being opened at once; try again in a moment")
		return
	}
	defer s.opening.release(u.ID)
	// The connection made when the host was asked what it has, if still
	// kept for this pick; otherwise a new one.
	client := s.picks.take(b.Pending, u.ID, h.ID, pickerCfg, loginHash(r))
	if client == nil {
		var ok bool
		if client, sshCfg, ok = s.dialForOpen(ctx, w, r, h, b, sshCfg); !ok {
			return
		}
		pickerCfg = withTmuxConfig(sshCfg, store.PersistTmux, h.TmuxSocket)
		if choice != nil && (choice.Kind == openTmux || choice.Kind == openTmuxNew) {
			sessionCfg = withTmuxConfig(sshCfg, store.PersistTmux, targetSock)
		} else {
			sessionCfg = sshCfg
		}
	}
	buildPicker := func(hc hostChoices) (running []runningChoice, token string, ok bool) {
		if aliases, err := s.store.ListSessionDisplayNames(ctx, u.ID, h.ID, sshCfg, store.PersistHerdr); err == nil && len(aliases) > 0 {
			for i := range hc.HerdrList {
				key := herdrDisplayKey(hc.HerdrList[i].Name)
				if hc.HerdrList[i].Default {
					key = "default"
				}
				if dn := aliases[key]; dn != "" {
					hc.HerdrList[i].DisplayName = dn
				}
			}
		}
		running = []runningChoice{}
		for _, rs := range s.terms.Running(u.ID, h.ID) {
			in := rs.Info()
			rc := runningChoice{ID: in.ID, Kind: sessionKind(in.Persistence), Name: in.MuxSession, DisplayName: in.DisplayName, Title: in.Title, CreatedAt: in.CreatedAt}
			if in.Persistence == store.PersistTmux {
				rc.SessionID = rs.CurrentTmuxSessionID()
				sock := rs.CurrentTmuxSocket()
				rc.TmuxSocket = &sock
			}
			running = append(running, rc)
		}
		token = s.picks.put(u.ID, h.ID, pickerCfg, loginHash(r), client)
		// Signed out meanwhile (the drop on sign-out may have run before
		// the put): nothing is kept for it.
		if _, err := s.auth.CheckLogin(ctx, loginHash(r)); err != nil {
			if c := s.picks.take(token, u.ID, h.ID, pickerCfg, loginHash(r)); c != nil {
				c.Close()
			}
			return nil, "", false
		}
		return running, token, true
	}
	noMux := false
	isAutoNew := choice != nil && choice.Kind == openAutoNew
	var autoHC hostChoices
	if isAutoNew {
		probeStartedAt := time.Now()
		autoHC = probeHost(ctx, client, h.TmuxSocket)
		if ctx.Err() != nil {
			client.Close()
			writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
			return
		}
		if !autoHC.Unknown && !autoHC.Herdr {
			s.clearStaleSucceededHerdrInstall(u.ID, h.ID, probeStartedAt)
		}
	}
	if choice == nil {
		// What the host has. Nothing to choose from: a plain shell.
		probeStartedAt := time.Now()
		hc := probeHost(ctx, client, h.TmuxSocket)
		if ctx.Err() != nil {
			client.Close()
			writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
			return
		}
		// Use the picker probe only for this dialog's display — do NOT persist
		// un-nonced probe output into the host's cached capabilities.
		if !hc.Unknown && !hc.Herdr {
			s.clearStaleSucceededHerdrInstall(u.ID, h.ID, probeStartedAt)
		}
		liveCaps := mergeChoicesIntoCapabilities(h.Capabilities, hc, time.Now().Unix())
		corraldRunning := s.corraldRunningHosts(ctx, u.ID)[h.ID]
		hc.CorraldRunning = corraldRunning
		hc.ExperienceLevel = HostExperienceLevel(h.Auth, false, liveCaps, corraldRunning)
		if !hc.any() {
			choice = &openChoice{Kind: openShell}
			noMux = true
		} else {
			running, token, ok := buildPicker(hc)
			if !ok {
				writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"choose": hc, "running": running, "pending": token})
			return
		}
	}
	opts := term.StartOptions{Cols: b.Cols, Rows: b.Rows, Persistence: store.PersistNone, HostConfig: sessionCfg, NoMux: noMux}
	keepForRetry := func() string {
		tok := s.picks.put(u.ID, h.ID, pickerCfg, loginHash(r), client)
		if _, err := s.auth.CheckLogin(ctx, loginHash(r)); err != nil {
			if c := s.picks.take(tok, u.ID, h.ID, pickerCfg, loginHash(r)); c != nil {
				c.Close()
			}
			return ""
		}
		return tok
	}
	var probedRemoteID, probedRemoteServer string
	switch choice.Kind {
	case openAutoNew:
		tmuxSessionCfg := withTmuxConfig(sshCfg, store.PersistTmux, targetSock)
		pickAutoTmuxName := func(allowProbeFallback bool) (string, bool) {
			lctx, lcancel := context.WithTimeout(ctx, probeTimeout)
			installed, taken, err := tmuxSessions(lctx, client, h.TmuxSocket)
			lcancel()
			if err != nil {
				if !allowProbeFallback {
					return "", false
				}
				taken = append([]tmuxSession(nil), autoHC.TmuxList...)
			} else if !installed {
				return "", false
			}
			for _, rs := range s.terms.Running(u.ID, h.ID) {
				if rs.HostConfig == tmuxSessionCfg && rs.CurrentPersistence() == store.PersistTmux {
					taken = append(taken, tmuxSession{Name: rs.CurrentTmuxSession()})
				}
			}
			return newTmuxName(u.Username, taken), true
		}
		if autoHC.Herdr {
			lctx, lcancel := context.WithTimeout(ctx, probeTimeout)
			taken, err := herdr.Discover(lctx, client)
			lcancel()
			if err == nil {
				for _, rs := range s.terms.Running(u.ID, h.ID) {
					if rs.HostConfig == sshCfg && rs.CurrentPersistence() == store.PersistHerdr {
						taken = append(taken, herdr.SessionInfo{Name: rs.Info().MuxSession})
					}
				}
				name := newHerdrName(u.Username, taken)
				opts.Persistence, opts.HerdrSession, opts.AutoFallback = store.PersistHerdr, name, true
				if dn, derr := s.store.SessionDisplayName(ctx, u.ID, h.ID, sshCfg, store.PersistHerdr, herdrDisplayKey(name)); derr == nil {
					opts.DisplayName = dn
				}
				if autoHC.Tmux {
					if fbTmux, ok := pickAutoTmuxName(true); ok {
						opts.FallbackTmuxSession = fbTmux
						opts.FallbackTmuxSocket = h.TmuxSocket
						opts.FallbackTmuxHostConfig = tmuxSessionCfg
					}
				}
				break
			}
		}
		if autoHC.Tmux {
			if name, ok := pickAutoTmuxName(false); ok {
				sessionCfg = tmuxSessionCfg
				opts.HostConfig = sessionCfg
				opts.Persistence, opts.TmuxSession, opts.TmuxSocket, opts.TmuxNew, opts.AutoFallback = store.PersistTmux, name, h.TmuxSocket, true, true
				break
			}
		}
		opts.Persistence = store.PersistNone
		opts.NoMux = !autoHC.Unknown
	case openTmux:
		var resolvedID, resolvedPID, resolvedSock string
		if choice.SessionID != "" {
			// Verify the session ID still exists and resolves to the expected name
			// (or discover the canonical name when only session_id was supplied,
			// preventing stale picker entries and empty-name open_tabs collisions).
			vctx, vcancel := context.WithTimeout(ctx, probeTimeout)
			vRes, vErr := sshx.Exec(vctx, client, tmuxResolveSessionByIDCommandWithSocket(choice.SessionID, targetSock), 512, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
			vcancel()
			if errors.Is(vErr, sshx.ErrBusy) {
				client.Close()
				writeError(w, http.StatusTooManyRequests, "busy", "the host is busy; try again in a moment")
				return
			}
			if ctx.Err() != nil {
				client.Close()
				if r.Context().Err() == nil {
					writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
				}
				return
			}
			var actualName string
			resolvedID, resolvedPID, resolvedSock, actualName = parseTmuxSessionIdentityWithName(string(vRes.Out))
			nameMismatch := (choice.Name != "" && actualName != choice.Name) || (choice.Name == "" && !validTmuxSessionName(actualName))
			if vErr != nil || resolvedID != choice.SessionID || nameMismatch {
				extra := map[string]any{}
				if !explicitSock {
					probeStartedAt := time.Now()
					hc := probeHost(ctx, client, h.TmuxSocket)
					if ctx.Err() == nil && hc.any() {
						if !hc.Unknown && !hc.Herdr {
							s.clearStaleSucceededHerdrInstall(u.ID, h.ID, probeStartedAt)
						}
						liveCaps := mergeChoicesIntoCapabilities(h.Capabilities, hc, time.Now().Unix())
						corraldRunning := s.corraldRunningHosts(ctx, u.ID)[h.ID]
						hc.CorraldRunning = corraldRunning
						hc.ExperienceLevel = HostExperienceLevel(h.Auth, false, liveCaps, corraldRunning)
						if running, token, ok := buildPicker(hc); ok {
							extra["choose"] = hc
							extra["running"] = running
							extra["pending"] = token
						}
					} else {
						client.Close()
					}
				} else {
					client.Close()
				}
				writeErrorExtra(w, http.StatusConflict, "session_list_changed", "the tmux session list has changed; please pick again", extra)
				return
			}
			if choice.Name == "" {
				choice.Name = actualName
			}
			probedRemoteID = resolvedID
			probedRemoteServer = formatTmuxRemoteServer(resolvedSock, resolvedPID)
		}
		opts.Persistence, opts.TmuxSession, opts.TmuxSessionID, opts.TmuxSocket = store.PersistTmux, choice.Name, choice.SessionID, targetSock
		// If a browser reconnect/reopen beats StartRestore after a gateway restart,
		// inherit the persisted SessionID when still within both restoreFresh and
		// DetachTimeout and when the same remote tmux instance is still running.
		if prevTab, err := s.store.OpenTabByLogical(ctx, u.ID, h.ID, store.PersistTmux, choice.Name, sessionCfg); err == nil && tabWithinRestoreWindow(prevTab, time.Now(), s.sysSettings.DetachTimeout()) {
			if _, gerr := s.terms.Get(u.ID, prevTab.SessionID); errors.Is(gerr, term.ErrNotFound) {
				var there bool
				var probedID, probedServer string
				var merr error
				if choice.SessionID != "" {
					there = true
					probedID = resolvedID
					probedServer = formatTmuxRemoteServer(resolvedSock, resolvedPID)
				} else {
					there, _, probedID, probedServer, merr = muxRunning(ctx, client, targetSock, prevTab)
				}
				if merr == nil && there {
					probedRemoteID = probedID
					probedRemoteServer = probedServer
					if remoteIdentityMatches(store.PersistTmux, prevTab.RemoteID, prevTab.RemoteServer, probedID, probedServer) {
						opts.SessionID = prevTab.SessionID
						if opts.TmuxSessionID == "" && probedID != "" {
							opts.TmuxSessionID = probedID
						}
					}
				}
			}
		}
	case openTmuxNew:
		// Named after all the sessions there are: a name taken would attach
		// to that session instead of starting a new one. Do not downgrade
		// based on this non-PTY aux probe: the PTY itself decides whether
		// tmux runs or falls back to a plain shell.
		lctx, lcancel := context.WithTimeout(ctx, probeTimeout)
		_, taken, err := tmuxSessions(lctx, client, h.TmuxSocket)
		lcancel()
		if err != nil {
			client.Close()
			writeError(w, http.StatusBadGateway, "tmux_list_failed", "could not list the tmux sessions on the host; try again")
			return
		}
		for _, rs := range s.terms.Running(u.ID, h.ID) {
			if rs.HostConfig == sessionCfg && rs.CurrentPersistence() == store.PersistTmux {
				taken = append(taken, tmuxSession{Name: rs.CurrentTmuxSession()})
			}
		}
		name := choice.Name
		if name != "" {
			name = tmuxNormalizedName(name)
			for _, t := range taken {
				if t.Name == name {
					extra := map[string]any{}
					if tok := keepForRetry(); tok != "" {
						extra["pending"] = tok
					}
					writeErrorExtra(w, http.StatusConflict, "session_name_taken", "a tmux session with that name already exists", extra)
					return
				}
			}
		} else {
			name = newTmuxName(u.Username, taken)
		}
		// (Started as new: one of that name made meanwhile is not attached.)
		opts.Persistence, opts.TmuxSession, opts.TmuxSocket, opts.TmuxNew = store.PersistTmux, name, h.TmuxSocket, true
	case openHerdr:
		opts.Persistence, opts.HerdrSession = store.PersistHerdr, choice.Name
		if dn, err := s.store.SessionDisplayName(ctx, u.ID, h.ID, sshCfg, store.PersistHerdr, herdrDisplayKey(choice.Name)); err == nil {
			opts.DisplayName = dn
		}
		tabName := choice.Name
		if tabName == "" {
			tabName = "default"
		}
		if prevTab, err := s.store.OpenTabByLogical(ctx, u.ID, h.ID, store.PersistHerdr, tabName, sessionCfg); err == nil && tabWithinRestoreWindow(prevTab, time.Now(), s.sysSettings.DetachTimeout()) {
			if _, gerr := s.terms.Get(u.ID, prevTab.SessionID); errors.Is(gerr, term.ErrNotFound) {
				if there, _, probedID, probedServer, merr := muxRunning(ctx, client, "", prevTab); merr == nil && there {
					probedRemoteID = probedID
					probedRemoteServer = probedServer
					if remoteIdentityMatches(store.PersistHerdr, prevTab.RemoteID, prevTab.RemoteServer, probedID, probedServer) {
						opts.SessionID = prevTab.SessionID
					}
				}
			}
		}
	case openHerdrNew:
		// Named after all its sessions, as for tmux. Do not downgrade based on
		// the non-PTY aux probe: the PTY itself decides whether herdr runs or
		// falls back to a plain shell.
		lctx, lcancel := context.WithTimeout(ctx, probeTimeout)
		taken, err := herdr.Discover(lctx, client)
		lcancel()
		if err != nil && !errors.Is(err, herdr.ErrNotInstalled) {
			client.Close()
			writeError(w, http.StatusBadGateway, "herdr_list_failed", "could not list the herdr sessions on the host; try again")
			return
		}
		// Also the names of this host's terminals here: one just started may
		// not be in herdr's list yet.
		for _, rs := range s.terms.Running(u.ID, h.ID) {
			if rs.HostConfig == sshCfg && rs.CurrentPersistence() == store.PersistHerdr {
				taken = append(taken, herdr.SessionInfo{Name: rs.Info().MuxSession})
			}
		}
		name := choice.Name
		if name != "" {
			for _, t := range taken {
				if sameMux(openHerdr, t.Name, name) {
					extra := map[string]any{}
					if tok := keepForRetry(); tok != "" {
						extra["pending"] = tok
					}
					writeErrorExtra(w, http.StatusConflict, "session_name_taken", "a herdr session with that name already exists", extra)
					return
				}
			}
		} else {
			name = newHerdrName(u.Username, taken)
		}
		opts.Persistence, opts.HerdrSession = store.PersistHerdr, name
		if dn, err := s.store.SessionDisplayName(ctx, u.ID, h.ID, sshCfg, store.PersistHerdr, herdrDisplayKey(name)); err == nil {
			opts.DisplayName = dn
		}
	}
	// A terminal slot is taken only to start one (choosing needs none).
	res, err := s.terms.Reserve(u.ID)
	if err != nil {
		client.Close()
		if errors.Is(err, term.ErrClosing) {
			writeError(w, http.StatusServiceUnavailable, "restarting", "the gateway is restarting; try again in a moment")
			return
		}
		writeError(w, http.StatusTooManyRequests, "too_many_sessions", "close some sessions first")
		return
	}
	defer res.Release() // no-op once Start took it
	if opts.Persistence != store.PersistNone {
		// Kept, to be opened again after a restart (see tabs.go).
		opts.Register = s.registerOpened(u.ID, h.ID, sessionCfg, loginHash(r), explicitSock, probedRemoteID, probedRemoteServer)
		opts.OnFallback = s.onSessionFallback
		if opts.AutoFallback && opts.FallbackTmuxSession != "" {
			opts.OnFallbackTmux = s.onSessionFallbackTmux(h)
		}
	}
	// Last check before anything runs on the host.
	if _, err := s.auth.CheckLogin(ctx, loginHash(r)); err != nil || ctx.Err() != nil {
		client.Close()
		writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
		return
	}
	s.observeSSHBusy(client, h.ID)
	sess, err := s.startTermSession(ctx, res, u, h, client, opts)
	if err != nil {
		sshx.SetBusyObserver(client, nil)
		if errors.Is(err, term.ErrClosing) {
			writeError(w, http.StatusServiceUnavailable, "restarting", "the gateway is restarting; try again in a moment")
			return
		}
		if ctx.Err() != nil || errors.Is(err, store.ErrNoLogin) {
			writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
			return
		}
		if errors.Is(err, store.ErrHostChanged) {
			writeError(w, http.StatusConflict, "host_changed", "the host was changed meanwhile; open it again")
			return
		}
		if errors.Is(err, term.ErrTmuxSessionMismatch) {
			extra := map[string]any{}
			if !explicitSock && (h.Auth != store.AuthAsk || b.Password != "") {
				if rc, rSSH, ok := s.dialForOpen(ctx, w, r, h, b, sshCfg); ok {
					rPickerCfg := withTmuxConfig(rSSH, store.PersistTmux, h.TmuxSocket)
					refreshed, authOK := s.probeRefreshedPicker(ctx, r, u.ID, h, rSSH, rPickerCfg, rc)
					if !authOK {
						writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
						return
					}
					if refreshed != nil {
						extra = refreshed
					}
				} else {
					return
				}
			}
			writeErrorExtra(w, http.StatusConflict, "session_list_changed", "the tmux session list has changed; please pick again", extra)
			return
		}
		writeError(w, http.StatusBadGateway, "start_failed", "connected, but could not start a shell")
		return
	}
	// Access or the host may have gone while we were starting. The session is
	// registered first, then checked, so a concurrent revocation or deletion
	// either sees it (and closes it) or this check sees the change. A check
	// the gateway stopping cancelled tells nothing: the session is left to
	// the stop, to end as stopped (and be kept); one that told the login or
	// host gone closes it, stopping or not. review525-1
	if _, err := s.auth.CheckLogin(ctx, loginHash(r)); err != nil {
		if cancelled(err) && s.terms.Closing() {
			writeError(w, http.StatusServiceUnavailable, "restarting", "the gateway is restarting; try again in a moment")
			return
		}
		sess.Close("access revoked")
		writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
		return
	}
	if _, err := s.store.Host(ctx, u.ID, h.ID); err != nil {
		if cancelled(err) && s.terms.Closing() {
			writeError(w, http.StatusServiceUnavailable, "restarting", "the gateway is restarting; try again in a moment")
			return
		}
		sess.Close("host deleted")
		writeError(w, http.StatusNotFound, "not_found", "no such host")
		return
	}
	s.broadcastSessionState(sess)
	if sess.CurrentPersistence() == store.PersistHerdr {
		s.startHerdrWatch(sess, h)
	}
	if sess.CurrentPersistence() == store.PersistTmux {
		s.bindTmuxSessionIDOnAttach(ctx, sess)
		s.bindTmuxPermissionLaunches(sess)
		s.readTmuxPrefixOnAttach(ctx, sess)
		s.startTmuxWatch(sess, h)
	}
	{
		fp := ""
		if k, kerr := s.store.HostKey(r.Context(), u.ID, h.ID); kerr == nil {
			fp = k.Fingerprint
		}
		s.notifyCorraldConnected(u.ID, h.ID, u.Username, h.Username, fp, sess.Client())
	}
	_ = s.store.TouchHostConnected(r.Context(), u.ID, h.ID)
	openDetail := map[string]any{"session": sess.ID, "open": choice.Kind}
	if sess.CurrentPersistence() == store.PersistNone && choice.Kind != openShell {
		openDetail["fallback"] = openShell
	}
	if mux := sess.Info().MuxSession; mux != "" {
		openDetail["name"] = mux
	}
	s.audit(r, "session.open", hostTarget(h), openDetail)
	writeJSON(w, http.StatusCreated, sess.Info())
}

// dialForOpen connects to the host to open a terminal: its credential (or
// the password typed), its jump host, the trust decision on its key (a
// changed key only if the user accepted exactly the one presented). On a
// failure the response is written and ok is false. cfg is returned updated
// when an accepted key changed the host's connection version.
func (s *Server) dialForOpen(ctx context.Context, w http.ResponseWriter, r *http.Request, h *store.Host, b *openBody, cfg string) (client *ssh.Client, _ string, ok bool) {
	u := currentUser(r)
	var err error
	t := sshx.Target{Address: h.Address, Port: h.Port, User: h.Username}
	switch h.Auth {
	case store.AuthAsk:
		if b.Password == "" {
			writeError(w, http.StatusConflict, "password_required", "enter the password for this host")
			return nil, cfg, false
		}
		t.Password = b.Password
	case store.AuthPassword, store.AuthKey:
		if h.CredentialID == nil {
			writeError(w, http.StatusConflict, "credential_missing", "this host has no saved credential; edit the host")
			return nil, cfg, false
		}
		_, sec, err := s.openCredential(ctx, u.ID, *h.CredentialID)
		if err != nil {
			if errors.Is(err, vault.ErrDecrypt) {
				writeError(w, http.StatusConflict, "credential_unreadable", "stored credential cannot be decrypted; please re-enter it")
				return nil, cfg, false
			}
			s.internalError(w, r, err)
			return nil, cfg, false
		}
		t.Password, t.PrivateKey, t.Passphrase = sec.Password, []byte(sec.PrivateKey), []byte(sec.Passphrase)
	}
	var jumpVersion int64
	if t.Jump, jumpVersion, err = s.jumpTarget(ctx, h); err != nil {
		if ctx.Err() != nil {
			writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
			return nil, cfg, false
		}
		writeJumpError(w, err)
		return nil, cfg, false
	}
	// Registered (by the caller) first, then checked: a revocation in between
	// is caught either way.
	if _, err := s.auth.CheckLogin(ctx, loginHash(r)); err != nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
		return nil, cfg, false
	}

	// Verify the host key during the handshake before credentials are sent,
	// without writing to the database yet; the key is persisted only after SSH
	// authentication succeeds so failed logins cannot pin keys or probe
	// shared_account status.
	t.Verify = func(seen *sshx.Pinned) error {
		return s.verifyHostKeyWithFirstUse(ctx, h, seen, b.AcceptFingerprint, b.VerifyFirstUse)
	}
	dialed, err := sshx.Dial(ctx, s.guard, t)
	if err != nil {
		var hk *sshx.HostKeyChangedError
		var hku *sshx.HostKeyUnknownError
		switch {
		case jumpProblem(err) != "":
			// (Before the host key case: the jump host's key is not this host's.)
			if ctx.Err() != nil {
				writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
				break
			}
			if errors.As(err, &hk) {
				if h.JumpHostID != nil {
					s.freezeCorraldOnHostKeyChanged(ctx, u.ID, *h.JumpHostID)
				}
				s.freezeCorraldOnHostKeyChanged(ctx, u.ID, h.ID)
			}
			s.audit(r, "session.connect_failed", hostTarget(h), map[string]any{"reason": "jump host: " + jumpReason(err)})
			writeJumpError(w, err)
		case errors.As(err, &hk):
			s.audit(r, "hostkey.mismatch", hostTarget(h), map[string]any{"expected": hk.Expected, "got": hk.Got})
			extra := map[string]any{"expected": hk.Expected, "got": hk.Got}
			if s.hasCorraldAuthForRotation(ctx, u.ID, h.ID, hk.Expected) {
				extra["corrald_enabled"] = true
			}
			s.freezeCorraldOnHostKeyChanged(ctx, u.ID, h.ID)
			writeErrorExtra(w, http.StatusConflict, "host_key_changed", "the host key has changed", extra)
		case errors.As(err, &hku):
			writeErrorExtra(w, http.StatusConflict, "host_key_unknown", "verify the host key fingerprint before connecting", map[string]any{"got": hku.Got, "key_type": hku.KeyType})
		case errors.Is(err, netguard.ErrForbidden):
			s.audit(r, "session.forbidden", hostTarget(h), nil)
			if errors.Is(err, netguard.ErrForbiddenLoopback) {
				writeErrorExtra(w, http.StatusForbidden, "target_forbidden",
					"loopback addresses are not allowed by default (inside Docker, 127.0.0.1 refers to the container itself; use the host's LAN/Tailscale IP or host.docker.internal, or explicitly allow loopback in CORRAL_ALLOWED_NETWORKS)",
					map[string]any{"reason": "loopback"})
			} else {
				writeError(w, http.StatusForbidden, "target_forbidden", "this address is not allowed (CORRAL_ALLOWED_NETWORKS, CORRAL_DENIED_NETWORKS)")
			}
		case errors.Is(err, sshx.ErrInteractiveAuthRequired):
			s.audit(r, "session.auth_failed", hostTarget(h), map[string]any{"reason": "interactive_required"})
			writeError(w, http.StatusUnprocessableEntity, "auth_interactive_required", "this host requires interactive authentication (such as a verification code or password change), which is not supported")
		case errors.Is(err, sshx.ErrAuthNotOffered):
			s.audit(r, "session.auth_failed", hostTarget(h), map[string]any{"reason": "not_offered"})
			writeErrorExtra(w, http.StatusUnprocessableEntity, "auth_not_offered", "this host does not accept this authentication method", map[string]any{"auth": h.Auth})
		case errors.Is(err, sshx.ErrAuthFailed):
			s.audit(r, "session.auth_failed", hostTarget(h), nil)
			writeError(w, http.StatusUnprocessableEntity, "auth_failed", "the host rejected the user name or credential")
		case ctx.Err() != nil:
			writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
		default:
			reason := failureReason(err)
			s.audit(r, "session.connect_failed", hostTarget(h), map[string]any{"reason": reason})
			writeErrorExtra(w, http.StatusBadGateway, "connect_failed", "cannot connect to the host", map[string]any{"reason": reason})
		}
		return nil, cfg, false
	}
	ok, accepted, err := s.trustHostKey(ctx, h, dialed.SeenKey, b.AcceptFingerprint)
	if err != nil || !ok {
		dialed.Client.Close()
		var hk *sshx.HostKeyChangedError
		switch {
		case errors.As(err, &hk):
			s.audit(r, "hostkey.mismatch", hostTarget(h), map[string]any{"expected": hk.Expected, "got": hk.Got})
			extra := map[string]any{"expected": hk.Expected, "got": hk.Got}
			if s.hasCorraldAuthForRotation(ctx, u.ID, h.ID, hk.Expected) {
				extra["corrald_enabled"] = true
			}
			s.freezeCorraldOnHostKeyChanged(ctx, u.ID, h.ID)
			writeErrorExtra(w, http.StatusConflict, "host_key_changed", "the host key has changed", extra)
		case errors.Is(err, errHostEndpointChanged):
			writeError(w, http.StatusConflict, "host_changed", "this host was changed elsewhere; open it again")
		case ctx.Err() != nil:
			writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
		default:
			if err == nil {
				err = errHostKeyRejected
			}
			s.internalError(w, r, err)
		}
		return nil, cfg, false
	}
	if accepted {
		s.audit(r, "hostkey.accept", hostTarget(h), map[string]any{"fingerprint": dialed.SeenKey.Fingerprint})
		keepCorrald := b.KeepCorrald != nil && *b.KeepCorrald
		s.applyHostKeyRotation(ctx, u.ID, h.ID, dialed.SeenKey.Fingerprint, keepCorrald)
		if nh, err := s.store.Host(ctx, u.ID, h.ID); err == nil {
			cfg = hostConfig(nh)
		}
		// The new version labels this connection, so it must be one made
		// with what that version is: not if the jump host changed meanwhile.
		if h.JumpHostID != nil {
			if j, err := s.store.Host(ctx, u.ID, *h.JumpHostID); err != nil || j.ConnVersion != jumpVersion {
				dialed.Client.Close()
				writeError(w, http.StatusConflict, "host_changed", "the jump host was changed meanwhile; open the host again")
				return nil, cfg, false
			}
		}
	}
	return dialed.Client, cfg, true
}

// startTermSession starts a terminal session through the single reviewed
// s.terms.Start call site (used by saved-host opens and on-demand attaches).
func (s *Server) startTermSession(ctx context.Context, res *term.Reservation, u *store.User, h *store.Host, client *ssh.Client, opts term.StartOptions) (*term.Session, error) {
	sess, err := s.terms.Start(ctx, res, u.ID, h.ID, h.Name, client, opts)
	if err == nil && sess != nil && s.observer != nil && h != nil && h.ID > 0 {
		s.observer.NotifyAttached(u.ID, h.ID)
		s.observer.WakeHost(u.ID, h.ID)
	}
	return sess, err
}

// applyHostKeyRotation runs the post-rotation cleanup shared by session open,
// host connection test, and herdr install whenever a user explicitly accepts a
// changed host key.
func (s *Server) applyHostKeyRotation(ctx context.Context, ownerID, hostID int64, newFingerprint string, keepCorrald bool) {
	// Carry over corrald authorization on confirmed key rotation unless the user opted out.
	_ = s.store.UpdateCorraldFingerprint(ctx, hostID, newFingerprint, keepCorrald)
	if mgr := s.CorraldManager(); mgr != nil {
		mgr.DetachHost(hostID)
	}
	// Another machine key: nothing connected under the old one is reused.
	_ = s.store.BumpConnVersion(ctx, ownerID, hostID)
	s.closeHostForwards(ownerID, hostID)
	s.forgetHostCode(ownerID, hostID)
	s.permHooks.invalidateHostBackend(ownerID, hostID)
	s.forgetThrough(ctx, ownerID, hostID)
	if s.observer != nil {
		s.observer.InvalidateHost(ownerID, hostID)
	}
}

var (
	errHostKeyRejected     = errors.New("host key rejected")
	errHostEndpointChanged = errors.New("host endpoint changed before host key could be saved")
)

// verifyHostKeyWithFirstUse checks, during the handshake before credentials
// are sent, whether the presented key matches the pinned record (or the user's
// explicit accept fingerprint). It never writes to the database; trustHostKey
// persists the key only after SSH authentication succeeds.
func (s *Server) verifyHostKeyWithFirstUse(ctx context.Context, h *store.Host, seen *sshx.Pinned, accept string, verifyFirstUse bool) error {
	cur, err := s.store.HostKey(ctx, h.OwnerID, h.ID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		if verifyFirstUse && (accept == "" || accept != seen.Fingerprint) {
			return &sshx.HostKeyUnknownError{Got: seen.Fingerprint, KeyType: seen.KeyType}
		}
		return nil
	case err != nil:
		return err
	}
	if bytes.Equal(cur.KeyData, seen.KeyData) {
		return nil
	}
	if accept != "" && accept == seen.Fingerprint {
		return nil
	}
	return &sshx.HostKeyChangedError{Expected: cur.Fingerprint, Got: seen.Fingerprint}
}

// trustHostKey commits the verified host key after SSH authentication succeeds.
// With no key on record it is pinned (trust on first successful login). A
// different key is accepted only when it matches the fingerprint the user
// confirmed, and then replaces the record atomically. Concurrent requests
// resolve through the conditional writes: whatever ends up stored must equal
// what we saw.
func (s *Server) trustHostKey(ctx context.Context, h *store.Host, seen *sshx.Pinned, accept string) (ok, replaced bool, err error) {
	want := toHostKey(seen)
	hostStillMatches := func() (bool, error) {
		live, herr := s.store.Host(ctx, h.OwnerID, h.ID)
		if herr != nil {
			if errors.Is(herr, store.ErrNotFound) {
				return false, nil
			}
			return false, herr
		}
		return live.Address == h.Address && live.Port == h.Port && sameID(live.JumpHostID, h.JumpHostID), nil
	}
	for attempt := 0; attempt < 3; attempt++ {
		cur, err := s.store.HostKey(ctx, h.OwnerID, h.ID)
		switch {
		case errors.Is(err, store.ErrNotFound):
			perr := s.store.PinHostKeyIfMatch(ctx, h.OwnerID, h.ID, h.Address, h.Port, h.JumpHostID, want)
			if perr == nil {
				return true, false, nil
			}
			if !errors.Is(perr, store.ErrNotFound) {
				return false, false, perr
			}
			matches, merr := hostStillMatches()
			if merr != nil {
				return false, false, merr
			}
			if !matches {
				return false, false, errHostEndpointChanged
			}
			continue // concurrent request pinned a key for the same endpoint
		case err != nil:
			return false, false, err
		}
		if bytes.Equal(cur.KeyData, want.KeyData) {
			matches, merr := hostStillMatches()
			if merr != nil {
				return false, false, merr
			}
			if !matches {
				return false, false, errHostEndpointChanged
			}
			return true, replaced, nil
		}
		if accept == "" || accept != want.Fingerprint {
			return false, false, &sshx.HostKeyChangedError{Expected: cur.Fingerprint, Got: want.Fingerprint}
		}
		rerr := s.store.ReplaceHostKeyIfMatch(ctx, h.OwnerID, h.ID, h.Address, h.Port, h.JumpHostID, cur.Fingerprint, want)
		if rerr == nil {
			return true, true, nil
		}
		if !errors.Is(rerr, store.ErrNotFound) {
			return false, false, rerr
		}
		matches, merr := hostStillMatches()
		if merr != nil {
			return false, false, merr
		}
		if !matches {
			return false, false, errHostEndpointChanged
		}
	}
	return false, false, errors.New("host key record kept changing")
}

func toHostKey(p *sshx.Pinned) *store.HostKey {
	return &store.HostKey{KeyType: p.KeyType, KeyData: p.KeyData, Fingerprint: p.Fingerprint}
}

func (s *Server) apiCloseSession(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	id := r.PathValue("id")
	if strings.HasPrefix(id, "obs_") {
		if s.observer != nil {
			if obs, oerr := s.observer.GetSession(u.ID, id); oerr == nil && obs.CurrentPersistence() == persistACP {
				s.closeACPSessionHTTP(w, r, u.ID, obs)
				return
			}
		}
		writeError(w, http.StatusConflict, "observed_session", "observed sessions cannot be closed; attach a terminal first")
		return
	}
	if err := s.terms.Remove(u.ID, id); err != nil {
		writeError(w, http.StatusNotFound, "not_found", "no such session")
		return
	}
	s.newAgents.forgetSession(id)
	s.agentLaunchMeta.invalidateSession(id)
	if s.store != nil {
		dctx, dcancel := context.WithTimeout(context.WithoutCancel(r.Context()), 3*time.Second)
		_ = s.store.DeleteApprovalReceiptsBySession(dctx, id)
		dcancel()
	}
	s.audit(r, "session.close", id, nil)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// tmuxSocketOf returns the resolved runtime socket path for sess if bound,
// otherwise the host's configured tmux socket spec (-L name or -S path).
func tmuxSocketOf(sess *term.Session) string {
	if sess == nil {
		return ""
	}
	if cfg := sess.CurrentTmuxSocket(); isValidTmuxSocket(cfg) {
		return cfg
	}
	return ""
}

// bindTmuxSessionIDOnAttach resolves and CAS-binds tmux's immutable session_id
// (e.g. "$7") and server identity right after attaching or creating a tmux
// session so subsequent end/rename/inspect/prefix operations always verify
// against the original session. Failures are logged and never fail attach.
func (s *Server) bindTmuxSessionIDOnAttach(ctx context.Context, sess *term.Session) {
	if sess == nil || sess.CurrentPersistence() != store.PersistTmux || sess.State() != term.StateRunning || sess.Client() == nil {
		return
	}
	boundID := sess.CurrentTmuxSessionID()
	srvPID, sockPath := sess.CurrentTmuxServerIdentity()
	if boundID != "" && srvPID != "" && sockPath != "" {
		return
	}
	name := sess.CurrentTmuxSession()
	if boundID == "" && !validTmuxSessionName(name) {
		return
	}
	sock := tmuxSocketOf(sess)
	cmd := tmuxResolveSessionIDCommandWithSocket(name, sock)
	if boundID != "" && tmuxSessionIDRE.MatchString(boundID) {
		cmd = tmuxResolveSessionByIDCommandWithSocket(boundID, sock)
	}
	// Retry briefly if a newly spawned tmux session is still registering.
	backoffs := [...]time.Duration{0, 150 * time.Millisecond, 300 * time.Millisecond}
	for attempt, wait := range backoffs {
		if wait > 0 {
			select {
			case <-time.After(wait):
			case <-ctx.Done():
				return
			}
			curID := sess.CurrentTmuxSessionID()
			curSrv, curSock := sess.CurrentTmuxServerIdentity()
			if sess.State() != term.StateRunning || sess.Client() == nil || (curID != "" && curSrv != "" && curSock != "") {
				return
			}
		}
		rctx, rcancel := context.WithTimeout(ctx, 3*time.Second)
		res, err := sshx.Exec(rctx, sess.Client(), cmd, 512, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
		rcancel()
		if err != nil {
			var xe *sshx.ExitError
			out := strings.TrimSpace(string(res.Out))
			if (errors.As(err, &xe) && xe.Status == 13) || out == "no_tmux" {
				// Non-PTY aux probe could not see tmux (e.g. PATH only set under SSH_TTY).
				// Never downgrade the session or delete its open_tab based on an aux probe.
				s.log.Debug("tmux attach: aux probe did not see tmux on PATH", "session", sess.ID, "name", name)
				return
			}
			if attempt+1 < len(backoffs) && errors.As(err, &xe) && (xe.Status == 11 || out == "missing") {
				continue
			}
			s.log.Debug("tmux attach: could not resolve session_id", "session", sess.ID, "name", name, "err", err)
			return
		}
		resolvedID, serverPID, socketPath, actualName := parseTmuxSessionIdentityWithName(string(res.Out))
		if resolvedID != "" {
			sess.SetTmuxIdentity(resolvedID, serverPID, socketPath)
			if s.store != nil {
				tctx, tcancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
				_ = s.store.UpdateTabRemoteIdentity(tctx, sess.OwnerID, sess.ID, resolvedID, formatTmuxRemoteServer(socketPath, serverPID))
				if actualName != "" && actualName != sess.CurrentTmuxSession() {
					sess.SetTmuxSession(actualName)
					_ = s.store.RenameTab(tctx, sess.OwnerID, sess.ID, actualName)
				}
				tcancel()
			} else if actualName != "" && actualName != sess.CurrentTmuxSession() {
				sess.SetTmuxSession(actualName)
			}
		}
		return
	}
}

var tmuxPrefixTimeout = 3 * time.Second

// readTmuxPrefixOnAttach reads the effective tmux prefix for sess (session
// option first, then global prefix) and stores it if it passes strict
// validation. Failures, timeouts, and unsupported prefixes leave the previous
// TmuxPrefix value intact (empty on initial attach so the shortcut panel falls
// back to C-b).
func (s *Server) readTmuxPrefixOnAttach(ctx context.Context, sess *term.Session) {
	_, _ = s.refreshTmuxPrefix(ctx, sess)
}

// refreshTmuxPrefix re-reads the effective tmux prefix for a running tmux
// session (targeting bound #{session_id} on the session's socket). On failure
// or unparseable output it preserves the previously stored prefix.
func (s *Server) refreshTmuxPrefix(ctx context.Context, sess *term.Session) (prefix string, refreshed bool) {
	if sess == nil || sess.CurrentPersistence() != store.PersistTmux || sess.State() != term.StateRunning || sess.Client() == nil {
		if sess != nil {
			return sess.CurrentTmuxPrefix(), false
		}
		return "", false
	}
	boundID := sess.CurrentTmuxSessionID()
	name := ""
	if boundID == "" {
		if n := sess.CurrentTmuxSession(); validTmuxSessionName(n) {
			name = n
		}
	}
	sock := tmuxSocketOf(sess)
	rctx, rcancel := context.WithTimeout(ctx, tmuxPrefixTimeout)
	res, err := sshx.Exec(rctx, sess.Client(), tmuxPrefixCommandWithSession(name, boundID, sock), 256, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
	rcancel()
	if err != nil {
		s.log.Debug("tmux prefix: could not read prefix", "session", sess.ID, "id", boundID, "name", name, "err", err)
		return sess.CurrentTmuxPrefix(), false
	}
	if p, ok := parseTmuxPrefix(string(res.Out)); ok {
		sess.SetTmuxPrefix(p)
		return p, true
	}
	return sess.CurrentTmuxPrefix(), false
}

// GET /api/sessions/{id}/tmux-prefix
// Re-reads the effective tmux prefix key for the owner's running tmux session
// and returns the latest known value (preserving the previous value if reading
// fails or times out).
func (s *Server) apiSessionTmuxPrefix(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	sess, err := s.resolveWorkSession(u.ID, r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "no such session")
		return
	}
	if sess.State() != term.StateRunning {
		writeError(w, http.StatusConflict, "ended", "the session has ended")
		return
	}
	if sess.CurrentPersistence() == persistACP {
		writeACPNoTerminal(w)
		return
	}
	if sess.CurrentPersistence() != store.PersistTmux {
		writeError(w, http.StatusBadRequest, "not_tmux", "tmux prefix is only available for tmux sessions")
		return
	}
	prefix, refreshed := s.refreshTmuxPrefix(r.Context(), sess)
	writeJSON(w, http.StatusOK, map[string]any{
		"tmux_prefix": prefix,
		"refreshed":   refreshed,
	})
}

// tmuxFocusPaneCommand verifies that pane ($4, validated %<digits>) belongs to
// the session's bound tmux session ($2, validated $<digits>) and server PID
// ($3, required digits) on validated socket ($1), then focuses its window and
// pane using strictly session-scoped targets ($session:@window and
// $session:@window.%pane) in one tmux invocation. Never falls back to session
// name lookup.
// Exit codes: 0 ("ok"), 11 ("missing"), 12 ("other"), 13 ("failed").
func tmuxFocusPaneCommand(socketPath, boundID, boundServerPID, pane string) string {
	if !isValidTmuxSocket(socketPath) {
		socketPath = ""
	}
	if !tmuxSessionIDRE.MatchString(boundID) {
		boundID = ""
	}
	if !isDigits(boundServerPID) {
		boundServerPID = ""
	}
	if !tmuxPane.MatchString(pane) {
		pane = ""
	}
	script := `PATH="$HOME/.local/bin:$HOME/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"
unset TMUX TMUX_PANE
tsock=$1 sidwant=$2 pidwant=$3 pane=$4
[ -n "$sidwant" ] && [ -n "$pidwant" ] || { echo other; exit 12; }
[ -n "$pane" ] || { echo missing; exit 11; }
` + tmuxCmdHelperSh + `
command -v tmux >/dev/null 2>&1 || { echo missing; exit 11; }
spid=$(tcmd display-message -p -t "$sidwant" '#{pid}' 2>/dev/null | head -c 64 | tr -d '\n')
[ -n "$spid" ] || { echo missing; exit 11; }
[ "$spid" = "$pidwant" ] || { echo other; exit 12; }
gwin=$(tcmd list-panes -s -t "$sidwant" -F '#{pane_id} #{window_id}' 2>/dev/null | awk -v p="$pane" '($1 "") == (p "") { print $2; exit }')
if [ -z "$gwin" ]; then
  if tcmd display-message -p -t "$pane" '#{pane_id}' >/dev/null 2>&1; then
    echo other; exit 12
  fi
  echo missing; exit 11
fi
case "$gwin" in
  @[0-9]*)
    case "${gwin#@}" in *[!0-9]*) echo other; exit 12 ;; esac ;;
  *) echo other; exit 12 ;;
esac
tcmd select-window -t "$sidwant:$gwin" \; select-pane -t "$sidwant:$gwin.$pane" >/dev/null 2>&1 || { echo failed; exit 13; }
echo ok
`
	return "sh -c " + sshx.QuoteShell(script) + " corral " +
		sshx.QuoteShell(socketPath) + " " +
		sshx.QuoteShell(boundID) + " " +
		sshx.QuoteShell(boundServerPID) + " " +
		sshx.QuoteShell(pane)
}

// POST /api/sessions/{id}/tmux/focus-pane {"pane":"%3"}
// Focuses the given tmux pane (and its containing window) in the owner's
// running tmux session after verifying the pane belongs to that session.
func (s *Server) apiSessionTmuxFocusPane(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	if sess, err := s.resolveWorkSession(u.ID, r.PathValue("id")); err == nil && sess.CurrentPersistence() == persistACP {
		writeACPNoTerminal(w)
		return
	}
	var b struct {
		Pane string `json:"pane"`
	}
	if err := readJSON(r, &b); err != nil || !tmuxPane.MatchString(b.Pane) {
		writeError(w, http.StatusBadRequest, "bad_request", "valid tmux pane id is required")
		return
	}
	sess, err := s.resolveWorkSession(u.ID, r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "no such session")
		return
	}
	if sess.State() == term.StateReconnecting {
		writeError(w, http.StatusConflict, "session_reconnecting", "this session is reconnecting")
		return
	}
	if sess.State() != term.StateRunning {
		writeError(w, http.StatusConflict, "session_ended", "this session has ended")
		return
	}
	if sess.CurrentPersistence() != store.PersistTmux {
		writeError(w, http.StatusBadRequest, "not_tmux", "tmux pane focus is only available for tmux sessions")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	id := s.ensureTmuxTarget(ctx, sess)
	if id.SessionID != "" && id.ServerPID == "" {
		bctx, bcancel := context.WithTimeout(ctx, 4*time.Second)
		s.bindTmuxSessionIDOnAttach(bctx, sess)
		bcancel()
		id = tmuxTargetOf(sess)
	}
	if !tmuxSessionIDRE.MatchString(id.SessionID) || !isDigits(id.ServerPID) {
		writeError(w, http.StatusConflict, "tmux_unbound", "could not verify tmux session binding")
		return
	}
	res, err := sshx.Exec(ctx, sess.Client(), tmuxFocusPaneCommand(id.SocketPath, id.SessionID, id.ServerPID, b.Pane), 256, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
	if err != nil {
		if errors.Is(err, sshx.ErrBusy) {
			writeSSHChannelsBusy(w)
			return
		}
		var xe *sshx.ExitError
		if errors.As(err, &xe) {
			out := strings.TrimSpace(string(res.Out))
			switch {
			case xe.Status == 11 || out == "missing":
				writeError(w, http.StatusNotFound, "pane_missing", "tmux pane not found")
				return
			case xe.Status == 12 || out == "other":
				writeError(w, http.StatusConflict, "pane_other_session", "tmux pane belongs to another session")
				return
			}
			writeError(w, http.StatusBadGateway, "host_error", "could not focus tmux pane")
			return
		}
		writeError(w, http.StatusBadGateway, "host_error", "could not reach host")
		return
	}
	if strings.TrimSpace(string(res.Out)) == "ok" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	writeError(w, http.StatusBadGateway, "host_error", "could not focus tmux pane")
}

// tmuxVerifySessionCommand performs a read-only check on the default socket.
func tmuxVerifySessionCommand(name, boundID string) string {
	return tmuxVerifySessionCommandWithSocket(name, boundID, "")
}

// tmuxVerifySessionCommandWithSocket performs a read-only check on the host
// verifying that boundID ($2, must match tmuxSessionIDRE) still exists on sock
// and carries session name ($1). Never constructs a name-based -t target.
// Exit codes: 0 ("ok"), 11 ("missing"), 12 ("mismatch").
func tmuxVerifySessionCommandWithSocket(name, boundID, sock string) string {
	if !tmuxSessionIDRE.MatchString(boundID) {
		boundID = ""
	}
	sock = sanitizeTmuxSocketArg(sock)
	script := `PATH="$HOME/.local/bin:$HOME/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"; ` +
		`unset TMUX TMUX_PANE; ` +
		`tsock="$3"; ` +
		tmuxCmdHelperSh + `; ` +
		`command -v tmux >/dev/null 2>&1 || { echo missing; exit 11; }; ` +
		`[ -n "$2" ] || { echo missing; exit 11; }; ` +
		`us=$(printf '\037'); ` +
		`esc="$1"; case "$esc" in *\\*) r="$1"; esc=""; while :; do case "$r" in *\\*) esc="${esc}${r%%\\*}\\\\"; r="${r#*\\}" ;; *) esc="${esc}${r}"; break ;; esac; done ;; esac; ` +
		`found_bound=""; bound_name=""; other_same=0; ` +
		`while IFS= read -r line; do ` +
		`case "$line" in ` +
		`*"$us"*) id=${line%%"$us"*}; nm=${line#*"$us"}; ` +
		`if [ "$id" = "$2" ]; then found_bound=1; bound_name="$nm"; elif [ "$nm" = "$1" ]; then other_same=1; fi ;; ` +
		`*'\037'*) id=${line%%'\037'*}; nm=${line#*'\037'}; ` +
		`if [ "$id" = "$2" ]; then found_bound=1; bound_name="$nm"; elif [ "$nm" = "$esc" ]; then other_same=1; fi ;; ` +
		`esac; ` +
		`done <<EOF
$(tcmd list-sessions -F "#{session_id}${us}#{session_name}" 2>/dev/null)
EOF
` +
		`if [ -z "$found_bound" ]; then ` +
		`if [ "$other_same" = 1 ]; then echo mismatch; exit 12; fi; ` +
		`echo missing; exit 11; ` +
		`fi; ` +
		`if [ "$bound_name" != "$1" ] && [ "$bound_name" != "$esc" ]; then echo mismatch; exit 12; fi; ` +
		`echo ok`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(name) + " " + sshx.QuoteShell(boundID) + " " + sshx.QuoteShell(sock)
}

// tmuxKillSessionCommand terminates a tmux session strictly by its immutable
// session_id ($1, must match tmuxSessionIDRE) on the default socket.
func tmuxKillSessionCommand(boundID string) string {
	return tmuxKillSessionCommandWithSocket(boundID, "")
}

// tmuxKillSessionCommandWithSocket terminates a tmux session strictly by its
// immutable session_id ($1, must match tmuxSessionIDRE) on sock in a detached
// delayed subshell so ending the currently attached session does not tear down
// this SSH exec channel before returning.
func tmuxKillSessionCommandWithSocket(boundID, sock string) string {
	if !tmuxSessionIDRE.MatchString(boundID) {
		boundID = ""
	}
	sock = sanitizeTmuxSocketArg(sock)
	script := `PATH="$HOME/.local/bin:$HOME/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"; ` +
		`unset TMUX TMUX_PANE; ` +
		`tsock="$2"; ` +
		`exec_tmux() { case "$tsock" in '') exec tmux -u "$@" ;; /*) exec tmux -u -S "$tsock" "$@" ;; *) exec tmux -u -L "$tsock" "$@" ;; esac; }; ` +
		`command -v tmux >/dev/null 2>&1 || exit 127; ` +
		`[ -n "$1" ] || exit 11; ` +
		`(trap '' HUP; sleep 0.5; exec_tmux kill-session -t "$1" >/dev/null 2>&1) </dev/null >/dev/null 2>&1 &`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(boundID) + " " + sshx.QuoteShell(sock)
}

// herdrStopSessionCommand stops a herdr session on the host (default session
// when name is empty, otherwise --session "$1", matching term.HerdrCommand)
// in a detached delayed subshell so ending the currently attached session
// does not interrupt the SSH exec channel. Fixed script; name is quoted as $1.
func herdrStopSessionCommand(name string) string {
	script := `PATH="$HOME/.local/bin:$HOME/bin:$HOME/.cargo/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"; ` +
		`command -v herdr >/dev/null 2>&1 || exit 127; ` +
		`(trap '' HUP; sleep 0.5; if [ -n "$1" ]; then exec herdr --session "$1" server stop >/dev/null 2>&1; else exec herdr server stop >/dev/null 2>&1; fi) </dev/null >/dev/null 2>&1 &`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(name)
}

// herdrStopSessionSyncCommand runs `herdr [--session "$1"] server stop`
// synchronously and captures output so apiEndSession can distinguish a
// genuinely absent socket ("No such file or directory" -> gone) from a
// permission or connection error when herdr.Discover reported not running.
// Fixed script; validated session name is shell-quoted as $1.
func herdrStopSessionSyncCommand(name string) string {
	script := `PATH="$HOME/.local/bin:$HOME/bin:$HOME/.cargo/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"; ` +
		`command -v herdr >/dev/null 2>&1 || exit 127; ` +
		`if [ -n "$1" ]; then exec herdr --session "$1" server stop 2>&1; else exec herdr server stop 2>&1; fi`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(name)
}

func remoteSessionAlreadyGone(persistence string, out []byte) bool {
	s := strings.ToLower(string(out))
	switch persistence {
	case store.PersistTmux:
		return strings.Contains(s, "can't find session") ||
			strings.Contains(s, "no server running")
	case store.PersistHerdr:
		// Only treat herdr as already stopped when the socket file itself is
		// missing ("No such file or directory"); permission or connect errors
		// must be treated as failures.
		return strings.Contains(s, "server is not running or cannot be reached") &&
			strings.Contains(s, "no such file or directory")
	default:
		return false
	}
}

func (s *Server) stopWaitDuration() time.Duration {
	if s.stopConfirmWait > 0 {
		return s.stopConfirmWait
	}
	return 2 * time.Second
}

// waitForRemoteExit waits up to wait for a detached delayed stop command to
// cause the attached remote terminal session to finish.
func waitForRemoteExit(ctx context.Context, sess *term.Session, wait time.Duration) bool {
	select {
	case <-sess.Finished():
		return true
	default:
	}
	if wait <= 0 {
		return false
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-sess.Finished():
		return true
	case <-timer.C:
		select {
		case <-sess.Finished():
			return true
		default:
			return false
		}
	case <-ctx.Done():
		select {
		case <-sess.Finished():
			return true
		default:
			return false
		}
	}
}

type endSessionOpts struct {
	auditAction string
	extraAudit  map[string]any
	closeReason string
	closeLocal  func()
}

// POST /api/sessions/{id}/end
// Terminates the underlying remote tmux or herdr session on the host (for
// plain SSH sessions, closes the gateway session directly) and closes the
// gateway tab. Same owner-only permission as apiCloseSession / apiRenameSession.
func (s *Server) apiEndSession(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	if _, err := s.auth.CheckLogin(r.Context(), loginHash(r)); err != nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
		return
	}
	id := r.PathValue("id")
	if strings.HasPrefix(id, "obs_") && s.observer != nil {
		if obs, oerr := s.observer.GetSession(u.ID, id); oerr == nil && obs.CurrentPersistence() == persistACP {
			s.closeACPSessionHTTP(w, r, u.ID, obs)
			return
		}
	}
	sess, err := s.terms.Get(u.ID, id)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "no such session")
		return
	}
	s.endSession(w, r, sess, endSessionOpts{
		auditAction: "session.end",
		closeReason: term.ReasonUserClosed,
		closeLocal: func() {
			_ = s.terms.Remove(u.ID, id)
			if s.store != nil {
				dctx, dcancel := context.WithTimeout(context.Background(), 3*time.Second)
				_ = s.store.DeleteApprovalReceiptsBySession(dctx, id)
				dcancel()
			}
		},
	})
}

func (s *Server) endSession(w http.ResponseWriter, r *http.Request, sess *term.Session, opts endSessionOpts) {
	// (One snapshot: a late plain-shell fallback between reading the mode and
	// the herdr name would leave an empty name, which means the default herdr
	// session, and stop that one instead.)
	persistence, snapMux := sess.MuxSnapshot()
	auditEnd := func(name, result, reason string) {
		actx, acancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
		defer acancel()
		detail := map[string]any{
			"session":     sess.ID,
			"host":        sess.HostName,
			"name":        name,
			"persistence": persistence,
			"result":      result,
		}
		for k, v := range opts.extraAudit {
			detail[k] = v
		}
		if reason != "" {
			detail["reason"] = reason
		}
		s.audit(r.WithContext(actx), opts.auditAction, sess.HostName, detail)
	}

	switch persistence {
	case store.PersistTmux:
		if sess.State() != term.StateRunning || sess.Client() == nil {
			writeError(w, http.StatusConflict, "not_connected", "not connected to the host; cannot end the session on the host")
			return
		}
		expiry, err := s.auth.LoginExpiry(r.Context(), loginHash(r))
		if err != nil {
			writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
			return
		}
		ctx, cancel := context.WithDeadline(r.Context(), expiry)
		defer cancel()
		resp, err := s.underHostGate(ctx, sess.OwnerID, sess.HostID, func(w http.ResponseWriter) {
			if _, err := s.auth.CheckLogin(ctx, loginHash(r)); err != nil {
				writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
				return
			}
			if sess.State() != term.StateRunning || sess.Client() == nil {
				writeError(w, http.StatusConflict, "not_connected", "not connected to the host; cannot end the session on the host")
				return
			}
			muxName := sess.CurrentTmuxSession()
			if !validTmuxSessionName(muxName) {
				writeError(w, http.StatusBadRequest, "invalid_session_name", "invalid tmux session name")
				return
			}
			auditEnd(muxName, "requested", "")

			sock := tmuxSocketOf(sess)
			boundID := sess.CurrentTmuxSessionID()
			if boundID == "" {
				// Step 1a (read-only): resolve session_id and CAS-bind before mutating.
				rctx, rcancel := context.WithTimeout(ctx, probeTimeout)
				idRes, err := sshx.Exec(rctx, sess.Client(), tmuxResolveSessionIDCommandWithSocket(muxName, sock), 512, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
				rcancel()
				if err != nil {
					var xe *sshx.ExitError
					if errors.As(err, &xe) {
						out := strings.TrimSpace(string(idRes.Out))
						if xe.Status == 11 || out == "missing" {
							opts.closeLocal()
							auditEnd(muxName, "gone", "")
							writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": "ended"})
							return
						}
					}
					if errors.Is(err, sshx.ErrBusy) {
						auditEnd(muxName, "failed", "busy")
						writeError(w, http.StatusTooManyRequests, "busy", "the host is busy; try again in a moment")
						return
					}
					auditEnd(muxName, "failed", "resolve_failed")
					writeError(w, http.StatusBadGateway, "end_failed", "could not end the session on the host")
					return
				}
				resolvedID, _, _ := parseTmuxSessionIdentity(string(idRes.Out))
				if !tmuxSessionIDRE.MatchString(resolvedID) {
					opts.closeLocal()
					auditEnd(muxName, "gone", "")
					writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": "ended"})
					return
				}
				// The ID is normally bound on attach. If that failed, a session
				// found by name now may be a same-named replacement created
				// after an external rename, so never bind it here for a
				// destructive operation: ask the user to reconnect instead.
				auditEnd(muxName, "failed", "session_unverified")
				writeError(w, http.StatusConflict, "session_unverified", "could not confirm this is the tmux session Corral attached; reconnect and try again")
				return
			}
			// Step 1b (read-only): verify muxName still maps to boundID and boundID exists.
			vctx, vcancel := context.WithTimeout(ctx, probeTimeout)
			vRes, err := sshx.Exec(vctx, sess.Client(), tmuxVerifySessionCommandWithSocket(muxName, boundID, sock), 256, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
			vcancel()
			if err != nil {
				var xe *sshx.ExitError
				if errors.As(err, &xe) {
					out := strings.TrimSpace(string(vRes.Out))
					switch {
					case xe.Status == 12 || out == "mismatch":
						auditEnd(muxName, "failed", "session_mismatch")
						writeError(w, http.StatusConflict, "session_mismatch", "the tmux session was renamed or replaced on the host")
						return
					case xe.Status == 11 || out == "missing":
						opts.closeLocal()
						auditEnd(muxName, "gone", "")
						writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": "ended"})
						return
					}
				}
				if errors.Is(err, sshx.ErrBusy) {
					auditEnd(muxName, "failed", "busy")
					writeError(w, http.StatusTooManyRequests, "busy", "the host is busy; try again in a moment")
					return
				}
				auditEnd(muxName, "failed", "verify_failed")
				writeError(w, http.StatusBadGateway, "end_failed", "could not end the session on the host")
				return
			}
			if !sess.StillMux(store.PersistTmux, muxName) {
				auditEnd(muxName, "failed", "session_changed")
				writeError(w, http.StatusConflict, "session_changed", "the session changed while ending it; try again")
				return
			}
			// Step 2: schedule detached kill strictly by bound session_id so the
			// attached terminal disconnect does not abort this SSH exec.
			ectx, ecancel := context.WithTimeout(ctx, 10*time.Second)
			kRes, err := sshx.Exec(ectx, sess.Client(), tmuxKillSessionCommandWithSocket(boundID, sock), 4096, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
			ecancel()
			if err != nil {
				if errors.Is(err, sshx.ErrBusy) {
					auditEnd(muxName, "failed", "busy")
					writeError(w, http.StatusTooManyRequests, "busy", "the host is busy; try again in a moment")
					return
				}
				var xe *sshx.ExitError
				if errors.As(err, &xe) && remoteSessionAlreadyGone(store.PersistTmux, kRes.Out) {
					opts.closeLocal()
					auditEnd(muxName, "gone", "")
					writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": "ended"})
					return
				}
				auditEnd(muxName, "failed", "end_failed")
				writeError(w, http.StatusBadGateway, "end_failed", "could not end the session on the host")
				return
			}
			if opts.closeReason != "" {
				sess.SetPendingCloseReason(opts.closeReason)
			}
			confirmed := waitForRemoteExit(ctx, sess, s.stopWaitDuration())
			opts.closeLocal()
			if confirmed {
				auditEnd(muxName, "ok", "")
				writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": "ended"})
				return
			}
			// Because kill-session runs in a detached delayed subshell so it
			// survives SSH teardown of the attached terminal, its final exit
			// code is not observed if it does not finish within the wait window;
			// record and return "dispatched" rather than "ended".
			auditEnd(muxName, "dispatched", "")
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": "dispatched"})
		})
		switch {
		case errors.Is(err, errGateBusy):
			writeError(w, http.StatusTooManyRequests, "busy", "this host is busy; try again in a moment")
		case err != nil && r.Context().Err() == nil:
			writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
		case err == nil:
			resp.writeTo(w)
		}

	case store.PersistHerdr:
		muxName := snapMux
		if muxName != "" && !tmuxNameRE.MatchString(muxName) {
			writeError(w, http.StatusBadRequest, "invalid_session_name", "invalid herdr session name")
			return
		}
		auditName := muxName
		if auditName == "" {
			auditName = "default"
		}
		unlock := s.herdrRenameMu.lock([2]int64{sess.OwnerID, sess.HostID})
		defer unlock()
		if sess.State() != term.StateRunning || sess.Client() == nil {
			writeError(w, http.StatusConflict, "not_connected", "not connected to the host; cannot end the session on the host")
			return
		}
		expiry, err := s.auth.LoginExpiry(r.Context(), loginHash(r))
		if err != nil {
			writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
			return
		}
		ctx, cancel := context.WithDeadline(r.Context(), expiry)
		defer cancel()
		auditEnd(auditName, "requested", "")

		// Step 1 (read-only): verify the target herdr session is running on the host.
		vctx, vcancel := context.WithTimeout(ctx, probeTimeout)
		remote, derr := herdr.Discover(vctx, sess.Client())
		vcancel()
		if derr != nil {
			if errors.Is(derr, sshx.ErrBusy) {
				auditEnd(auditName, "failed", "busy")
				writeError(w, http.StatusTooManyRequests, "busy", "the host is busy; try again in a moment")
				return
			}
			auditEnd(auditName, "failed", "verify_failed")
			writeError(w, http.StatusBadGateway, "end_failed", "could not end the session on the host")
			return
		}
		if !sess.StillMux(store.PersistHerdr, muxName) {
			auditEnd(auditName, "failed", "session_changed")
			writeError(w, http.StatusConflict, "session_changed", "the session changed while ending it; try again")
			return
		}
		var target *herdr.SessionInfo
		for i := range remote {
			si := &remote[i]
			if muxName == "" {
				if si.Default || si.Name == "default" {
					target = si
					break
				}
			} else if si.Name == muxName {
				target = si
				break
			}
		}
		if target == nil || !target.Running {
			// When herdr.Discover reports the session as not running (or absent),
			// the attached terminal is not connected to a live server, so run
			// `herdr server stop` synchronously to inspect its exact output:
			// only a missing socket ("No such file or directory") counts as gone;
			// permission or connection errors fail and preserve the tab.
			sctx, scancel := context.WithTimeout(ctx, 10*time.Second)
			sRes, serr := sshx.Exec(sctx, sess.Client(), herdrStopSessionSyncCommand(muxName), 4096, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
			scancel()
			if serr != nil {
				if errors.Is(serr, sshx.ErrBusy) {
					auditEnd(auditName, "failed", "busy")
					writeError(w, http.StatusTooManyRequests, "busy", "the host is busy; try again in a moment")
					return
				}
				var xe *sshx.ExitError
				if errors.As(serr, &xe) && remoteSessionAlreadyGone(store.PersistHerdr, sRes.Out) {
					opts.closeLocal()
					auditEnd(auditName, "gone", "")
					writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": "ended"})
					return
				}
				auditEnd(auditName, "failed", "end_failed")
				writeError(w, http.StatusBadGateway, "end_failed", "could not end the session on the host")
				return
			}
			opts.closeLocal()
			auditEnd(auditName, "ok", "")
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": "ended"})
			return
		}

		// Step 2: schedule detached delayed stop so ending the attached herdr
		// terminal does not tear down the SSH exec channel mid-command.
		ectx, ecancel := context.WithTimeout(ctx, 10*time.Second)
		res, err := sshx.Exec(ectx, sess.Client(), herdrStopSessionCommand(muxName), 4096, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
		ecancel()
		if err != nil {
			if errors.Is(err, sshx.ErrBusy) {
				auditEnd(auditName, "failed", "busy")
				writeError(w, http.StatusTooManyRequests, "busy", "the host is busy; try again in a moment")
				return
			}
			var xe *sshx.ExitError
			if errors.As(err, &xe) && remoteSessionAlreadyGone(store.PersistHerdr, res.Out) {
				opts.closeLocal()
				auditEnd(auditName, "gone", "")
				writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": "ended"})
				return
			}
			auditEnd(auditName, "failed", "end_failed")
			writeError(w, http.StatusBadGateway, "end_failed", "could not end the session on the host")
			return
		}
		if opts.closeReason != "" {
			sess.SetPendingCloseReason(opts.closeReason)
		}
		confirmed := waitForRemoteExit(ctx, sess, s.stopWaitDuration())
		opts.closeLocal()
		if confirmed {
			auditEnd(auditName, "ok", "")
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": "ended"})
			return
		}
		// Detached delayed stop did not confirm remote exit within the wait
		// window; record and return "dispatched" rather than "ended".
		auditEnd(auditName, "dispatched", "")
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": "dispatched"})

	default:
		auditEnd("", "requested", "")
		opts.closeLocal()
		auditEnd("", "ok", "")
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": "ended"})
	}
}

// PUT /api/sessions/{id}/name {"name": "..."}
// Renames a running terminal session. For tmux, renames the remote tmux
// session via rename-session and updates open_tabs. For herdr (which has no
// session rename command or RPC), saves a per-user Corral display name in
// session_names so it persists across reconnects and gateway restarts.
func (s *Server) apiRenameSession(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var b struct {
		Name string `json:"name"`
	}
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if _, err := s.auth.CheckLogin(r.Context(), loginHash(r)); err != nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
		return
	}
	id := r.PathValue("id")
	sess, err := s.terms.Get(u.ID, id)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "no such session")
		return
	}
	if sess.State() != term.StateRunning {
		writeError(w, http.StatusConflict, "ended", "the session has ended")
		return
	}
	switch sess.CurrentPersistence() {
	case store.PersistTmux:
		rawName := b.Name
		if !validTmuxSessionName(rawName) {
			writeError(w, http.StatusBadRequest, "invalid_session_name", "session name must be 1–256 bytes with no control characters")
			return
		}
		if reason, msg := tmuxCreateNameReason(rawName); reason != "" {
			writeErrorExtra(w, http.StatusUnprocessableEntity, "invalid_session_name", msg, map[string]any{"field": "name", "reason": reason})
			return
		}
		expiry, err := s.auth.LoginExpiry(r.Context(), loginHash(r))
		if err != nil {
			writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
			return
		}
		ctx, cancel := context.WithDeadline(r.Context(), expiry)
		defer cancel()
		resp, err := s.underHostGate(ctx, u.ID, sess.HostID, func(w http.ResponseWriter) {
			if _, err := s.auth.CheckLogin(ctx, loginHash(r)); err != nil {
				writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
				return
			}
			if sess.State() != term.StateRunning {
				writeError(w, http.StatusConflict, "ended", "the session has ended")
				return
			}
			if sess.CurrentPersistence() != store.PersistTmux {
				oldDisplay := sess.CurrentDisplayName()
				sess.SetDisplayName(rawName)
				s.audit(r, "session.rename", sess.HostName, map[string]any{
					"session": sess.ID, "persistence": sess.CurrentPersistence(), "from": oldDisplay, "to": rawName, "remote": false,
				})
				s.broadcastSessionState(sess)
				writeJSON(w, http.StatusOK, sess.Info())
				return
			}
			name := tmuxNormalizedName(rawName)
			oldName := sess.CurrentTmuxSession()
			if name == oldName {
				writeJSON(w, http.StatusOK, sess.Info())
				return
			}
			for _, rs := range s.terms.Running(u.ID, sess.HostID) {
				if rs.ID != sess.ID && rs.HostConfig == sess.HostConfig && rs.CurrentPersistence() == store.PersistTmux && rs.CurrentTmuxSession() == name {
					writeError(w, http.StatusConflict, "session_name_taken", "a tmux session with that name already exists")
					return
				}
			}
			sock := tmuxSocketOf(sess)
			boundID := sess.CurrentTmuxSessionID()
			if boundID == "" {
				// Step 1 (read-only): resolve session ID and CAS-bind locally BEFORE mutating anything remotely.
				rctx, rcancel := context.WithTimeout(ctx, probeTimeout)
				idRes, err := sshx.Exec(rctx, sess.Client(), tmuxResolveSessionIDCommandWithSocket(oldName, sock), 512, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
				rcancel()
				if err != nil {
					var xe *sshx.ExitError
					if errors.As(err, &xe) {
						out := strings.TrimSpace(string(idRes.Out))
						if xe.Status == 11 || out == "missing" {
							writeError(w, http.StatusConflict, "session_not_found", "the tmux session was not found on the host")
							return
						}
					}
					if errors.Is(err, sshx.ErrBusy) {
						writeError(w, http.StatusTooManyRequests, "busy", "the host is busy; try again in a moment")
						return
					}
					writeError(w, http.StatusBadGateway, "rename_failed", "could not rename the tmux session on the host")
					return
				}
				resolvedID, resolvedServerPID, resolvedSocket := parseTmuxSessionIdentity(string(idRes.Out))
				if !tmuxSessionIDRE.MatchString(resolvedID) {
					writeError(w, http.StatusConflict, "session_not_found", "the tmux session was not found on the host")
					return
				}
				if !sess.SetTmuxIdentity(resolvedID, resolvedServerPID, resolvedSocket) {
					writeError(w, http.StatusConflict, "session_mismatch", "the tmux session was renamed or replaced outside Corral")
					return
				}
				boundID = resolvedID
				sock = tmuxSocketOf(sess)
			}
			// Step 2: rename strictly targeting the bound session ID (never by name).
			rctx, rcancel := context.WithTimeout(ctx, probeTimeout)
			res, err := sshx.Exec(rctx, sess.Client(), tmuxRenameCommandWithSocket(oldName, name, boundID, sock), 4096, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
			rcancel()
			if err != nil {
				var xe *sshx.ExitError
				if errors.As(err, &xe) {
					out := strings.TrimSpace(string(res.Out))
					switch {
					case xe.Status == 10 || out == "duplicate":
						writeError(w, http.StatusConflict, "session_name_taken", "a tmux session with that name already exists")
					case xe.Status == 11 || out == "missing":
						writeError(w, http.StatusConflict, "session_not_found", "the tmux session was not found on the host")
					case xe.Status == 12 || out == "mismatch":
						writeError(w, http.StatusConflict, "session_mismatch", "the tmux session was renamed or replaced outside Corral")
					default:
						writeError(w, http.StatusBadGateway, "rename_failed", "could not rename the tmux session on the host")
					}
					return
				}
				if errors.Is(err, sshx.ErrBusy) {
					writeError(w, http.StatusTooManyRequests, "busy", "the host is busy; try again in a moment")
					return
				}
				writeError(w, http.StatusBadGateway, "rename_failed", "could not rename the tmux session on the host")
				return
			}
			rawOut := strings.TrimRight(string(res.Out), "\r\n")
			renamedID := rawOut
			finalName := name
			if idx := strings.IndexByte(rawOut, '\n'); idx >= 0 {
				renamedID = strings.TrimSpace(rawOut[:idx])
				if rest := strings.TrimSuffix(rawOut[idx+1:], "\r"); rest != "" {
					if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
						rest = rest[:nl]
					}
					if actual := unescapeTmuxField(rest); validTmuxSessionName(actual) {
						finalName = actual
					}
				}
			} else {
				renamedID = strings.TrimSpace(rawOut)
			}
			if renamedID != boundID || !sess.SetTmuxSessionID(boundID) {
				writeError(w, http.StatusConflict, "session_mismatch", "the tmux session was renamed or replaced outside Corral")
				return
			}
			sess.SetTmuxSession(finalName)
			if err := s.store.RenameTab(ctx, u.ID, sess.ID, finalName); err != nil {
				s.log.Warn("open tabs: rename not recorded", "session", sess.ID, "err", err)
			}
			for _, rs := range s.terms.Running(u.ID, sess.HostID) {
				if rs.ID != sess.ID && rs.HostConfig == sess.HostConfig && rs.CurrentPersistence() == store.PersistTmux && rs.CurrentTmuxSession() == oldName {
					if peerID := rs.CurrentTmuxSessionID(); peerID != "" && renamedID != "" && peerID != renamedID {
						continue
					}
					rs.SetTmuxSession(finalName)
					if renamedID != "" {
						rs.SetTmuxSessionID(renamedID)
					}
					if err := s.store.RenameTab(ctx, u.ID, rs.ID, finalName); err != nil {
						s.log.Warn("open tabs: peer rename not recorded", "session", rs.ID, "err", err)
					}
				}
			}
			s.audit(r, "session.rename", sess.HostName, map[string]any{
				"session": sess.ID, "persistence": sess.CurrentPersistence(), "from": oldName, "to": finalName, "remote": true,
			})
			s.broadcastSessionState(sess)
			writeJSON(w, http.StatusOK, sess.Info())
		})
		switch {
		case errors.Is(err, errGateBusy):
			writeError(w, http.StatusTooManyRequests, "busy", "this host is busy; try again in a moment")
		case err != nil && r.Context().Err() == nil:
			writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
		case err == nil:
			resp.writeTo(w)
		}
	case store.PersistHerdr:
		name := strings.TrimSpace(b.Name)
		if !validSessionDisplayName(name) {
			writeError(w, http.StatusBadRequest, "invalid_session_name", "enter a session name (1–64 characters, no control characters)")
			return
		}
		unlock := s.herdrRenameMu.lock([2]int64{u.ID, sess.HostID})
		defer unlock()
		if sess.State() != term.StateRunning {
			writeError(w, http.StatusConflict, "ended", "the session has ended")
			return
		}
		if sess.CurrentPersistence() != store.PersistHerdr {
			oldDisplay := sess.CurrentDisplayName()
			sess.SetDisplayName(name)
			s.audit(r, "session.rename", sess.HostName, map[string]any{
				"session": sess.ID, "persistence": sess.CurrentPersistence(), "from": oldDisplay, "to": name, "remote": false,
			})
			s.broadcastSessionState(sess)
			writeJSON(w, http.StatusOK, sess.Info())
			return
		}
		muxKey := herdrDisplayKey(sess.CurrentHerdrSession())
		oldDisplay := sess.CurrentDisplayName()
		if oldDisplay == "" {
			oldDisplay = sess.CurrentHerdrSession()
		}
		aliases, err := s.store.ListSessionDisplayNames(r.Context(), u.ID, sess.HostID, sess.HostConfig, store.PersistHerdr)
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		for k, v := range aliases {
			if k != muxKey && v == name {
				writeError(w, http.StatusConflict, "session_name_taken", "another session on this host already uses that name")
				return
			}
		}
		for _, rs := range s.terms.Running(u.ID, sess.HostID) {
			if rs.HostConfig != sess.HostConfig || rs.CurrentPersistence() != store.PersistHerdr {
				continue
			}
			rk := herdrDisplayKey(rs.CurrentHerdrSession())
			if rk == muxKey {
				continue
			}
			other := rs.CurrentDisplayName()
			if other == "" {
				other = rs.CurrentHerdrSession()
			}
			if other == name || (rs.CurrentDisplayName() == "" && rk == name) {
				writeError(w, http.StatusConflict, "session_name_taken", "another session on this host already uses that name")
				return
			}
		}
		// Best-effort check against remote herdr sessions so display names do not
		// collide with unopened sessions on the same host.
		if c := sess.Client(); c != nil {
			dctx, dcancel := context.WithTimeout(r.Context(), 3*time.Second)
			remote, derr := herdr.Discover(dctx, c)
			dcancel()
			if derr == nil {
				for _, si := range remote {
					rk := herdrDisplayKey(si.Name)
					if si.Default {
						rk = "default"
					}
					if rk == muxKey {
						continue
					}
					if aliases[rk] == "" && si.Name == name {
						writeError(w, http.StatusConflict, "session_name_taken", "another session on this host already uses that name")
						return
					}
				}
			}
		}
		if err := s.store.SetSessionDisplayName(r.Context(), u.ID, sess.HostID, sess.HostConfig, store.PersistHerdr, muxKey, name); err != nil {
			s.internalError(w, r, err)
			return
		}
		sess.SetDisplayName(name)
		for _, rs := range s.terms.Running(u.ID, sess.HostID) {
			if rs.ID != sess.ID && rs.HostConfig == sess.HostConfig && rs.CurrentPersistence() == store.PersistHerdr && herdrDisplayKey(rs.CurrentHerdrSession()) == muxKey {
				rs.SetDisplayName(name)
			}
		}
		s.audit(r, "session.rename", sess.HostName, map[string]any{
			"session": sess.ID, "persistence": sess.CurrentPersistence(), "mux_session": muxKey, "from": oldDisplay, "to": name, "remote": false,
		})
		s.broadcastSessionState(sess)
		writeJSON(w, http.StatusOK, sess.Info())
	default:
		name := strings.TrimSpace(b.Name)
		if !validSessionDisplayName(name) {
			writeError(w, http.StatusBadRequest, "invalid_session_name", "enter a session name (1–64 characters, no control characters)")
			return
		}
		oldDisplay := sess.CurrentDisplayName()
		sess.SetDisplayName(name)
		s.audit(r, "session.rename", sess.HostName, map[string]any{
			"session": sess.ID, "persistence": sess.CurrentPersistence(), "from": oldDisplay, "to": name, "remote": false,
		})
		s.broadcastSessionState(sess)
		writeJSON(w, http.StatusOK, sess.Info())
	}
}

// Screen previews -----------------------------------------------------------
//
// The session list shows each running session's screen in small. The gateway
// keeps no screen of its own, so the owner's windows send what they show
// (text only), now and then and when they are left; the latest is kept in
// memory with the session.

const (
	previewMaxLines = 100
	previewMaxCols  = 500
	previewMaxBytes = 64 << 10
)

// PUT /api/sessions/{id}/preview {"cols":N,"lines":["…",…],"win":"…","seq":N}
// win names the sending window (page) and seq numbers its previews, so an
// older one arriving late is dropped; both are optional.
func (s *Server) apiPutPreview(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Cols  int      `json:"cols"`
		Lines []string `json:"lines"`
		Win   string   `json:"win"`
		Seq   int64    `json:"seq"`
	}
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	lines, ok := cleanPreview(b.Lines)
	if !ok || b.Cols < 1 || b.Cols > previewMaxCols || len(b.Win) > 64 {
		writeError(w, http.StatusBadRequest, "bad_request", "a preview is up to 100 lines of text")
		return
	}
	sess, err := s.terms.Get(currentUser(r).ID, r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "no such session")
		return
	}
	if sess.State() != term.StateRunning {
		writeError(w, http.StatusConflict, "ended", "the session has ended")
		return
	}
	sess.SetPreview(term.Preview{Cols: b.Cols, Lines: lines}, b.Win, b.Seq) // (an older one is dropped quietly)
	w.WriteHeader(http.StatusNoContent)
}

// GET /api/sessions/{id}/preview
func (s *Server) apiGetPreview(w http.ResponseWriter, r *http.Request) {
	sess, err := s.terms.Get(currentUser(r).ID, r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "no such session")
		return
	}
	p := sess.Preview()
	if p == nil {
		writeError(w, http.StatusNotFound, "no_preview", "no preview yet")
		return
	}
	writeJSON(w, http.StatusOK, p)
}

const tmuxScrollbackMaxBytes = 1 << 20

// tmuxScrollbackCommand reads up to 3000 lines of scrollback history from the
// active pane of the exact tmux session on the default socket.
func tmuxScrollbackCommand(name string) string {
	return tmuxScrollbackCommandWithTarget(name, "", "")
}

// tmuxScrollbackCommandWithTarget reads up to 3000 lines of scrollback history
// from the active pane of the tmux session targeted by immutable #{session_id}
// (preferred) or exact name lookup on sock without modifying any tmux state.
func tmuxScrollbackCommandWithTarget(name, boundID, sock string) string {
	if !tmuxSessionIDRE.MatchString(boundID) {
		boundID = ""
	}
	sock = sanitizeTmuxSocketArg(sock)
	script := `PATH="$HOME/.local/bin:$HOME/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"; ` +
		`unset TMUX TMUX_PANE; ` +
		`tid="$2"; tsock="$3"; ` +
		tmuxCmdHelperSh + `; ` +
		`exec_tmux() { case "$tsock" in '') exec tmux -u "$@" ;; /*) exec tmux -u -S "$tsock" "$@" ;; *) exec tmux -u -L "$tsock" "$@" ;; esac; }; ` +
		`command -v tmux >/dev/null 2>&1 || exit 127; ` +
		`if [ -z "$tid" ]; then ` +
		tmuxFindSessionByNameSh +
		`tid="$cur_id"; ` +
		`fi; ` +
		`[ -n "$tid" ] || exit 1; ` +
		`exec_tmux capture-pane -p -J -S -3000 -t "$tid:"`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(name) + " " + sshx.QuoteShell(boundID) + " " + sshx.QuoteShell(sock)
}

// GET /api/sessions/{id}/scrollback
// Returns the full tmux pane scrollback text for the owner's running tmux
// session so "Select text" can inspect output above the current viewport.
func (s *Server) apiSessionScrollback(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	id := r.PathValue("id")
	sess, err := s.terms.Get(u.ID, id)
	if err != nil {
		if s.observer != nil {
			if obs, oerr := s.observer.GetSession(u.ID, id); oerr == nil && obs.CurrentPersistence() == persistACP {
				writeACPNoTerminal(w)
				return
			}
		}
		writeError(w, http.StatusNotFound, "not_found", "no such session")
		return
	}
	if sess.State() != term.StateRunning {
		writeError(w, http.StatusConflict, "ended", "the session has ended")
		return
	}
	persistence, muxName := sess.MuxSnapshot()
	if persistence != store.PersistTmux || !validTmuxSessionName(muxName) {
		writeError(w, http.StatusBadRequest, "not_tmux", "scrollback capture is only available for tmux sessions")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	res, err := sshx.Exec(ctx, sess.Client(), tmuxScrollbackCommandWithTarget(muxName, sess.CurrentTmuxSessionID(), tmuxSocketOf(sess)), tmuxScrollbackMaxBytes, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
	truncated := false
	if err != nil {
		if errors.Is(err, sshx.ErrOutputTooLarge) {
			truncated = true
		} else if errors.Is(err, sshx.ErrBusy) {
			writeError(w, http.StatusTooManyRequests, "busy", "the host is busy; try again in a moment")
			return
		} else {
			writeError(w, http.StatusBadGateway, "scrollback_failed", "could not read tmux scrollback")
			return
		}
	}
	text := strings.TrimRight(strings.ReplaceAll(string(res.Out), "\r\n", "\n"), "\n")
	writeJSON(w, http.StatusOK, map[string]any{"text": text, "truncated": truncated})
}

// cleanPreview checks the size of a preview and turns control characters
// (and invalid UTF-8) into spaces, so it is plain text.
func cleanPreview(in []string) ([]string, bool) {
	if len(in) > previewMaxLines {
		return nil, false
	}
	out := make([]string, len(in))
	total := 0
	for i, l := range in {
		total += len(l)
		if total > previewMaxBytes || utf8.RuneCountInString(l) > 2*previewMaxCols {
			return nil, false
		}
		out[i] = strings.Map(func(c rune) rune {
			if c < 0x20 || c == 0x7f || (c >= 0x80 && c < 0xa0) || c == utf8.RuneError {
				return ' '
			}
			return c
		}, l)
	}
	return out, true
}

// Terminal socket ----------------------------------------------------------
//
// Server → browser
//   binary: 8-byte big-endian offset, then raw terminal output
//   text:   {"t":"hello","offset":N,"reset":bool,"modes":"…","version":"…","instance":"…"}  sent first
//           (modes, on some resets: terminal output to write after clearing
//           and before the backlog; it restores modes set by output the
//           backlog no longer holds)
//           {"t":"live"}  after the backlog: output from here on is new
//           {"t":"state","state":"exited|lost|closed","code":N,"reason":"…","offset":N}
//           (sent after every output byte up to offset)
//           {"t":"pong","ts":N}
//           {"t":"error","code":"too_many_viewers"}  then close 4429: the
//           session already has as many viewers as it allows
// Browser → server
//   binary: keyboard input
// (the socket URL may carry ?viewer=ID, the same for all connections of one
// browser window, so a reconnecting window keeps being the one in charge)
//   text:   {"t":"resize","cols":N,"rows":N,"seq":N,"take":bool} | {"t":"ping","ts":N}
//           (seq numbers this socket's resize requests, from 1; take: the user
//           acted here, so the size is taken over; without it the size only
//           applies while this socket set it, or nobody did)
//   (server text also includes {"t":"size","cols":N,"rows":N,"own":bool,"ack":N}:
//   the terminal's current size, whether this socket set it, and the last of
//   its resize requests applied; sent on attach, whenever the size or the
//   socket that set it changes, and in answer to each resize request)

var viewerIDRE = regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}$`)

const (
	maxFrame          = 64 << 10
	maxSocketsPerUser = 32
	// statusTooManyViewers closes a socket the session has no room for
	// (application range 4000-4999; 429 as in Too Many Requests).
	statusTooManyViewers websocket.StatusCode = 4429
)

// loginRecheck is how often long-lived connections (terminal sockets,
// forwarded WebSockets and streams) re-check the login they run under.
var loginRecheck = time.Minute

func (s *Server) apiSessionSocket(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	id := r.PathValue("id")
	sess, err := s.terms.Get(u.ID, id)
	if err != nil {
		if s.observer != nil {
			if obs, oerr := s.observer.GetSession(u.ID, id); oerr == nil && obs.CurrentPersistence() == persistACP {
				writeACPNoTerminal(w)
				return
			}
		}
		writeError(w, http.StatusNotFound, "not_found", "no such session")
		return
	}
	s.serveTerminal(w, r, sess, 0)
}

// apiWatchSocket is the read-only socket of a user the owner let watch.
func (s *Server) apiWatchSocket(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	sess, err := s.terms.GetShared(u.ID, r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "no such session")
		return
	}
	s.serveTerminal(w, r, sess, u.ID)
}

// paneTargetOfMeta derives a canonical foreground pane/session identifier from
// a session's persistence mode and latest published metadata JSON.
//   - Plain shell ("none"): "none"
//   - Herdr: "herdr:<session>:<focused_pane>" (empty string when lost or unknown)
//   - Tmux:  "tmux:<server_pid>:<socket_path>:<session_id|session>:<focused_pane>" (empty string when lost or unknown)
func paneTargetOfMeta(persistence string, meta []byte) string {
	if len(meta) > 0 {
		var m struct {
			T           string `json:"t"`
			Persistence string `json:"persistence"`
			Session     string `json:"session"`
			SessionID   string `json:"session_id"`
			ServerPID   string `json:"server_pid"`
			SocketPath  string `json:"socket_path"`
			FocusedPane string `json:"focused_pane"`
			Lost        bool   `json:"lost"`
		}
		if json.Unmarshal(meta, &m) == nil {
			switch m.T {
			case "meta":
				if m.Persistence == "none" {
					return "none"
				}
			case "herdr":
				if m.Lost || m.FocusedPane == "" {
					return ""
				}
				return "herdr:" + m.Session + ":" + m.FocusedPane
			case "tmux":
				if m.Lost || m.FocusedPane == "" {
					return ""
				}
				sid := m.SessionID
				if sid == "" {
					sid = m.Session
				}
				return "tmux:" + m.ServerPID + ":" + m.SocketPath + ":" + sid + ":" + m.FocusedPane
			}
		}
	}
	if persistence == "none" || persistence == "" {
		return "none"
	}
	return ""
}

func paneTargetOfSession(sess *term.Session) string {
	if sess == nil {
		return ""
	}
	return paneTargetOfMeta(sess.CurrentPersistence(), sess.CurrentMeta())
}

// statusRevoked closes a watcher's socket once the owner took the leave back.
const statusRevoked websocket.StatusCode = 4403

// serveTerminal runs a terminal socket: for the owner, or (watcher != 0) for
// a user watching, whose input, sizes and visibility are all ignored.
func (s *Server) serveTerminal(w http.ResponseWriter, r *http.Request, sess *term.Session, watcher int64) {
	u := currentUser(r)
	hash := loginHash(r)
	var offset uint64
	have := false
	if v := r.URL.Query().Get("offset"); v != "" {
		if n, err := strconv.ParseUint(v, 10, 64); err == nil {
			offset, have = n, true
		}
	}
	// If the session has a buffer incarnation token (always set by Manager.Start),
	// only resume from the client's byte offset when the client's epoch matches.
	// When a gateway restarts and preserves SessionID, the fresh ring buffer starts
	// at offset 0 with a new BufEpoch, so stale pre-restart offsets force a full reset.
	if have && sess.BufEpoch != "" && r.URL.Query().Get("epoch") != sess.BufEpoch {
		have = false
		offset = 0
	}
	if _, err := s.auth.LoginExpiry(r.Context(), hash); err != nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
		return
	}
	// Everything on this socket, including the backlog, ends when the login does
	// (recalculated dynamically if login_max_age is changed at runtime).
	ctx, cancel, loginExpired := s.withDynamicLoginExpiry(context.WithoutCancel(r.Context()), hash)
	defer cancel()
	me := &liveSocket{loginHash: hash, cancel: cancel}
	untrack, ok := s.trackSocket(u.ID, me)
	if !ok {
		writeError(w, http.StatusTooManyRequests, "too_many_windows", "too many open terminal windows")
		return
	}
	defer untrack()
	// Until the page says otherwise, an open socket counts as someone watching
	// (for notifications: the owner's windows only).
	if watcher == 0 {
		if s.vis.set(sess.ID, me, true) {
			s.herdrCmds.onViewerActive(sess.OwnerID, sess.HostID)
		}
		defer s.vis.drop(sess.ID, me)
	}
	// Registered before this check, so a sign-out racing with us is caught either way.
	if _, err := s.auth.CheckLogin(ctx, hash); err != nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
		return
	}

	// Origin was already checked against the configured site in guardRequest.
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true, CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return
	}
	c.SetReadLimit(1 << 20)

	// The browser window, so its reconnections count as the same viewer
	// (the one in charge of the terminal size stays in charge).
	viewer := r.URL.Query().Get("viewer")
	if !viewerIDRE.MatchString(viewer) {
		viewer = ""
	}
	var sub *term.Sub
	var backlog []byte
	var start uint64
	var reset bool
	var ev *term.Event
	if watcher != 0 {
		sub, backlog, start, reset, ev, err = sess.AttachWatcher(watcher, offset, have)
		if errors.Is(err, term.ErrNotFound) {
			c.Close(statusRevoked, "revoked")
			return
		}
	} else {
		sub, backlog, start, reset, ev, err = sess.AttachAs(viewer, offset, have)
	}
	if err != nil {
		// Said in a frame and a close code of its own, so the browser stops
		// reconnecting instead of retrying a socket that is refused anyway.
		wctx, wcancel := context.WithTimeout(ctx, 10*time.Second)
		_ = c.Write(wctx, websocket.MessageText, []byte(`{"t":"error","code":"too_many_viewers"}`))
		wcancel()
		c.Close(statusTooManyViewers, "too_many_viewers")
		return
	}
	defer sess.Detach(sub)
	if watcher != 0 {
		// The leave taken back ends the socket at once: what is still being
		// sent (a replay, queued output) is cut off, not delivered first.
		go func() {
			select {
			case <-sub.Revoked():
				// Said first: cancelling would drop the connection before
				// the close frame goes out.
				c.Close(statusRevoked, "revoked")
				cancel()
			case <-ctx.Done():
			}
		}()
		if sub.FirstWatch() {
			owner := ""
			if o, err := s.store.UserByID(r.Context(), sess.OwnerID); err == nil {
				owner = o.Username
			}
			s.audit(r, "session.watch", sess.HostName, map[string]any{"session": sess.ID, "owner": owner})
		}
	}
	revoked := func() bool {
		select {
		case <-sub.Revoked():
			return true
		default:
			return false
		}
	}

	writeText := func(v any) error {
		b, _ := json.Marshal(v)
		wctx, wcancel := context.WithTimeout(ctx, 10*time.Second)
		defer wcancel()
		return c.Write(wctx, websocket.MessageText, b)
	}
	writeData := func(off uint64, data []byte) error {
		for len(data) > 0 {
			n := min(len(data), maxFrame)
			frame := make([]byte, 8+n)
			binary.BigEndian.PutUint64(frame, off)
			copy(frame[8:], data[:n])
			wctx, wcancel := context.WithTimeout(ctx, 10*time.Second)
			err := c.Write(wctx, websocket.MessageBinary, frame)
			wcancel()
			if err != nil {
				return err
			}
			off += uint64(n)
			data = data[n:]
		}
		return nil
	}
	sendState := func(e term.Event) bool {
		msg := map[string]any{"t": "state", "state": e.State, "code": e.ExitCode, "reason": e.Reason, "offset": e.Offset}
		if e.ConnGen > 0 {
			msg["conn_gen"] = e.ConnGen
		}
		if e.ReasonCode != "" {
			msg["reason_code"] = e.ReasonCode
		}
		if e.State == term.StateReconnecting {
			msg["attempt"] = e.Attempt
			msg["next_retry_at"] = e.NextRetryAt
		}
		_ = writeText(msg)
		if !term.IsActiveState(e.State) {
			c.Close(websocket.StatusNormalClosure, "session ended")
			return true
		}
		return false
	}
	sendInputRejected := func(rej term.InputRejection) error {
		reason := rej.Reason
		if reason == "" {
			reason = "reconnecting"
		}
		msg := map[string]any{"t": "input_rejected", "reason": reason}
		if rej.Bytes > 0 {
			msg["unsent_bytes"] = rej.Bytes
		}
		if len(rej.Unsent) > 0 {
			msg["unsent"] = strings.ToValidUTF8(string(rej.Unsent), "")
		}
		if rej.FGRejected {
			msg["fg_rejected"] = true
		}
		return writeText(msg)
	}
	// drain forwards output already queued for this viewer, keeping order.
	drain := func() error {
		for {
			select {
			case ch := <-sub.C:
				if err := writeData(ch.Offset, ch.Data); err != nil {
					return err
				}
			default:
				return nil
			}
		}
	}
	drainMeta := func() error {
		if watcher != 0 {
			return nil
		}
		for {
			select {
			case m := <-sub.Meta:
				wctx, wcancel := context.WithTimeout(ctx, 10*time.Second)
				err := c.Write(wctx, websocket.MessageText, m)
				wcancel()
				if err != nil {
					return err
				}
			default:
				return nil
			}
		}
	}
	drainRejected := func() error {
		for {
			select {
			case rej := <-sub.InputRejected:
				if err := sendInputRejected(rej); err != nil {
					return err
				}
			default:
				return nil
			}
		}
	}

	ev0 := sub.InitEvent
	hello := map[string]any{"t": "hello", "offset": start, "reset": reset, "state": ev0.State, "conn_gen": ev0.ConnGen, "version": Version, "instance": instance}
	if sess.BufEpoch != "" {
		hello["epoch"] = sess.BufEpoch
	}
	if watcher == 0 {
		hello["pane_target"] = paneTargetOfSession(sess)
		hello["fg_input_seq"] = sess.ForegroundInputSeq()
	}
	if ev0.State == term.StateReconnecting {
		hello["attempt"] = ev0.Attempt
		hello["next_retry_at"] = ev0.NextRetryAt
		if ev0.Reason != "" {
			hello["reason"] = ev0.Reason
		}
	}
	if len(sub.Prelude) > 0 {
		hello["modes"] = string(sub.Prelude)
	}
	if err := writeText(hello); err != nil {
		return
	}
	if err := writeData(start, backlog); err != nil {
		return
	}
	// Flush any output chunks or pane-focus metadata queued after AttachAs
	// before emitting "live", so a reconnecting browser sees both the newest
	// output offset and the current foreground pane before deciding whether to
	// release queued offline input.
	if err := drain(); err != nil {
		return
	}
	if err := drainMeta(); err != nil {
		return
	}
	if err := drain(); err != nil {
		return
	}
	// Replayed output may contain old terminal queries; the browser ignores its
	// automatic answers until this marker.
	liveMsg := map[string]any{"t": "live"}
	if watcher == 0 {
		liveMsg["pane_target"] = paneTargetOfSession(sess)
	}
	if err := writeText(liveMsg); err != nil {
		return
	}
	if ev != nil {
		sendState(*ev)
		return
	}
	// Only the owner's windows repaint the host (it briefly changes the size).
	if reset && start > 0 && watcher == 0 {
		go sess.Redraw()
	}

	pongs := make(chan int64, 4)
	inputNotSent := make(chan term.InputRejection, 16)
	initialGen := ev0.ConnGen
	go func() {
		defer cancel()
		clientGen := initialGen
		writeInput := func(payload []byte) bool {
			hasFG := len(payload) > 0 && !isWheelInput(payload) && hasForegroundChangeInput(payload)
			sent, werr := sess.WriteFrom(ctx, sub, clientGen, payload)
			if werr != nil {
				if errors.Is(werr, term.ErrReconnecting) || errors.Is(werr, term.ErrStaleGeneration) {
					reason := "reconnecting"
					if errors.Is(werr, term.ErrStaleGeneration) {
						reason = "stale_generation"
					}
					sentFG := hasFG && sent > 0 && sent <= len(payload) && hasForegroundChangeInput(payload[:sent])
					if sentFG {
						sess.NoteForegroundInput()
						s.nudgeTmuxWatchForInput(sess)
					}
					rem := payload
					if sent > 0 && sent <= len(payload) {
						rem = payload[sent:]
					}
					previewLen := min(len(rem), 512)
					rej := term.InputRejection{
						Reason:     reason,
						Unsent:     append([]byte(nil), rem[:previewLen]...),
						Bytes:      len(rem),
						FGRejected: hasFG && !sentFG,
					}
					select {
					case inputNotSent <- rej:
					default:
					}
					return true
				}
				if errors.Is(werr, term.ErrInputBusy) {
					c.Close(websocket.StatusTryAgainLater, "the host is not reading input")
				}
				return false
			}
			if len(payload) > 0 && !isWheelInput(payload) {
				sess.NoteInput(sub)
				if hasFG {
					sess.NoteForegroundInput()
					s.nudgeTmuxWatchForInput(sess)
				}
			}
			return true
		}
		for {
			typ, data, err := c.Read(ctx)
			if err != nil {
				return
			}
			if typ == websocket.MessageBinary {
				if watcher != 0 {
					continue // read-only
				}
				if !writeInput(data) {
					return
				}
				continue
			}
			var m struct {
				T          string `json:"t"`
				Cols       int    `json:"cols"`
				Rows       int    `json:"rows"`
				Seq        int64  `json:"seq"`
				Take       bool   `json:"take"`
				TS         int64  `json:"ts"`
				Visible    bool   `json:"v"`
				Gen        uint64 `json:"gen"`
				PaneTarget string `json:"pane_target"`
				Data       string `json:"data"`
			}
			if json.Unmarshal(data, &m) != nil {
				continue
			}
			if watcher != 0 && m.T != "ping" {
				continue // a watcher only follows
			}
			switch m.T {
			case "resize":
				_ = sess.ResizeFrom(sub, m.Seq, m.Take, m.Cols, m.Rows)
			case "ping":
				select {
				case pongs <- m.TS:
				default:
				}
			case "visible":
				if s.vis.set(sess.ID, me, m.Visible) {
					s.herdrCmds.onViewerActive(sess.OwnerID, sess.HostID)
				}
			case "gen":
				if m.Gen > clientGen {
					clientGen = m.Gen
				}
			case "queued_input":
				if len(m.Data) > 128<<10 {
					continue
				}
				raw, derr := base64.StdEncoding.DecodeString(m.Data)
				if derr != nil || len(raw) == 0 || len(raw) > 64<<10 {
					continue
				}
				curTarget := paneTargetOfSession(sess)
				if m.PaneTarget == "" || curTarget == "" || curTarget != m.PaneTarget {
					previewLen := min(len(raw), 512)
					rej := term.InputRejection{
						Reason:     "pane_changed",
						Unsent:     append([]byte(nil), raw[:previewLen]...),
						Bytes:      len(raw),
						FGRejected: !isWheelInput(raw) && hasForegroundChangeInput(raw),
					}
					select {
					case inputNotSent <- rej:
					default:
					}
					continue
				}
				if !writeInput(raw) {
					return
				}
			}
		}
	}()

	recheck := time.NewTicker(loginRecheck)
	defer recheck.Stop()
	for {
		select {
		case <-ctx.Done():
			if revoked() {
				c.Close(statusRevoked, "revoked")
				return
			}
			if loginExpired() || errors.Is(ctx.Err(), context.DeadlineExceeded) {
				c.Close(websocket.StatusPolicyViolation, "sign-in expired")
			} else {
				c.Close(websocket.StatusGoingAway, "closing")
			}
			return
		case <-recheck.C:
			if _, err := s.auth.CheckLogin(ctx, hash); err != nil {
				c.Close(websocket.StatusPolicyViolation, "signed out")
				return
			}
		case ch := <-sub.C:
			if err := writeData(ch.Offset, ch.Data); err != nil {
				return
			}
		case e := <-sub.Events:
			if drain() != nil {
				return
			}
			if drainRejected() != nil {
				return
			}
			if sendState(e) {
				return
			}
		case <-sub.Done():
			if revoked() {
				c.Close(statusRevoked, "revoked")
				return
			}
			if drain() != nil {
				return
			}
			if drainRejected() != nil {
				return
			}
			select {
			case e := <-sub.Events:
				sendState(e)
			default:
				if watcher != 0 && !sess.Granted(watcher) {
					c.Close(statusRevoked, "revoked")
				} else {
					c.Close(websocket.StatusTryAgainLater, "reconnect")
				}
			}
			return
		case ts := <-pongs:
			if err := writeText(map[string]any{"t": "pong", "ts": ts}); err != nil {
				return
			}
		case rej := <-inputNotSent:
			if err := sendInputRejected(rej); err != nil {
				return
			}
		case rej := <-sub.InputRejected:
			if err := sendInputRejected(rej); err != nil {
				return
			}
		case m := <-sub.Meta:
			if watcher != 0 {
				continue // side information (herdr) is the owner's
			}
			wctx, wcancel := context.WithTimeout(ctx, 10*time.Second)
			err := c.Write(wctx, websocket.MessageText, m)
			wcancel()
			if err != nil {
				return
			}
		case sz := <-sub.Size:
			if err := writeText(map[string]any{"t": "size", "cols": sz.Cols, "rows": sz.Rows, "own": sz.Own, "ack": sz.Ack}); err != nil {
				return
			}
		}
	}
}

var sgrMouseWheelRE = regexp.MustCompile(`^\x1b\[<(\d+);\d+;\d+[Mm]$`)

// isWheelInput reports whether data is an SGR or X10 mouse wheel report
// (buttons 64–67, with any modifier bits), which scrolls without claiming
// terminal size ownership.
func isWheelInput(data []byte) bool {
	if len(data) == 6 && data[0] == 0x1b && data[1] == '[' && data[2] == 'M' {
		return ((int(data[3]) - 32) & 0xc0) == 0x40
	}
	if m := sgrMouseWheelRE.FindSubmatch(data); m != nil {
		btn, err := strconv.Atoi(string(m[1]))
		return err == nil && (btn&0xc0) == 0x40
	}
	return false
}

// hasForegroundChangeInput reports whether terminal input bytes contain a key
// that commonly starts, stops, or suspends a foreground program: Enter (\r or
// \n / Ctrl+J), Ctrl+C (0x03), Ctrl+D (0x04), or Ctrl+Z (0x1a).
func hasForegroundChangeInput(data []byte) bool {
	for _, b := range data {
		switch b {
		case '\r', '\n', 0x03, 0x04, 0x1a:
			return true
		}
	}
	return false
}

// Upload -------------------------------------------------------------------
//
// Files (typically images for coding agents) are written over SFTP to a private
// directory in the remote user's home. The remote name is generated here; the
// browser-supplied file name is never used in a path or a command.

var uploadExt = map[string]string{
	"image/png": ".png", "image/jpeg": ".jpg", "image/gif": ".gif", "image/webp": ".webp",
	"application/pdf": ".pdf", "text/plain; charset=utf-8": ".txt",
}

var errTooLarge = errors.New("file too large")

// sftpSlotWait bounds how long an interactive SFTP open (file panel or file
// transfer) queues for a slot in the per-connection SSH session ledger before
// failing with sshx.ErrBusy.
var sftpSlotWait = 2 * time.Second

// takeSFTPChan reserves one SFTP channel on c from the unified SSH session
// ledger without waiting; release is safe to call twice.
func takeSFTPChan(c *ssh.Client) (release func(), ok bool) {
	rel, err := sshx.AcquireSession(context.Background(), c, sshx.SessionSFTP, true, 0)
	if err != nil {
		return nil, false
	}
	return rel, true
}

// openSFTP starts the sftp subsystem on its own channel with hard bounds that
// do not depend on the host cooperating:
//   - opening the channel and the subsystem handshake share one time limit;
//     on timeout we return at once and a background goroutine cleans up;
//   - the sftp client talks through local pipes, so closing them unblocks it
//     immediately even if the host never answers;
//   - stderr is read continuously so it cannot fill the channel window;
//   - the channel counts against the unified per-connection SSH session ledger
//     (sshx.SessionSFTP, up to sshx.MaxSFTPPerConn and sshx.MaxSessionChannels)
//     until it has really ended (its request stream closes), not merely until
//     we gave up on it, so a host that never lets go cannot pile up channels.
func openSFTP(ctx context.Context, c *ssh.Client) (*sftp.Client, func(), error) {
	return openSFTPWith(ctx, c, true, sftpSlotWait, func(r io.Reader, w io.WriteCloser, closeAll func()) (*sftp.Client, func(), error) {
		client, err := sftp.NewClientPipe(r, w)
		if err != nil {
			return nil, nil, err
		}
		return client, func() { closeAll(); go client.Close() }, nil
	})
}

// openSFTPLite is openSFTP for the file panel's quick operations and shared
// SFTP log readers. interactive and await propagate caller priority so
// background log polling never draws from InteractiveReserve.
func openSFTPLite(ctx context.Context, c *ssh.Client, interactive bool, await time.Duration) (*sftplite.Client, func(), error) {
	return openSFTPWith(ctx, c, interactive, await, func(r io.Reader, w io.WriteCloser, closeAll func()) (*sftplite.Client, func(), error) {
		client, err := sftplite.New(r, w, closeAll)
		if err != nil {
			return nil, nil, err
		}
		return client, func() { client.Close() }, nil
	})
}

// openSFTPWith does the work of openSFTP; mk starts the client on the local
// pipes (r: from the host, w: to it), closeAll ends them and the channel.
func openSFTPWith[T any](ctx context.Context, c *ssh.Client, interactive bool, await time.Duration, mk func(r io.Reader, w io.WriteCloser, closeAll func()) (T, func(), error)) (T, func(), error) {
	var zero T
	releaseChan, err := sshx.AcquireSession(ctx, c, sshx.SessionSFTP, interactive, await)
	if err != nil {
		return zero, nil, err
	}
	type result struct {
		client T
		close  func()
		err    error
	}
	done := make(chan result, 1)
	// If we give up waiting, whatever the setup goroutine has acquired so far is
	// released right away (and anything acquired later as soon as it is).
	var mu sync.Mutex
	abandoned := false
	var release func()
	hold := func(f func()) bool {
		mu.Lock()
		defer mu.Unlock()
		if abandoned {
			f()
			return false
		}
		release = f
		return true
	}
	go func() {
		ch, reqs, err := c.OpenChannel("session", nil)
		if err != nil {
			releaseChan()
			done <- result{err: err}
			return
		}
		go func() {
			for r := range reqs {
				if r.WantReply {
					_ = r.Reply(false, nil)
				}
			}
			releaseChan()
		}()
		if !hold(func() { go ch.Close() }) {
			return
		}
		go io.Copy(io.Discard, ch.Stderr())
		// Local pipes between the sftp client and the channel.
		outR, outW := io.Pipe()
		inR, inW := io.Pipe()
		var once sync.Once
		// Local pipes close at once; the channel close needs the transport and
		// may wait on a stalled host, so it runs in the background.
		closeAll := func() {
			once.Do(func() {
				outR.CloseWithError(io.ErrClosedPipe)
				inW.CloseWithError(io.ErrClosedPipe)
				go ch.Close()
			})
		}
		if !hold(closeAll) {
			return
		}
		ok, err := ch.SendRequest("subsystem", true, ssh.Marshal(&struct{ Name string }{"sftp"}))
		if err == nil && !ok {
			err = errors.New("the host refused the sftp subsystem")
		}
		if err != nil {
			closeAll()
			done <- result{err: err}
			return
		}
		go func() { _, err := io.Copy(outW, ch); outW.CloseWithError(err) }()
		go func() { _, err := io.Copy(ch, inR); inR.CloseWithError(err) }()
		client, closer, err := mk(outR, inW, closeAll)
		if err != nil {
			closeAll()
			done <- result{err: err}
			return
		}
		if !hold(closer) {
			return
		}
		done <- result{client: client, close: closer}
	}()
	t := time.NewTimer(15 * time.Second)
	defer t.Stop()
	select {
	case r := <-done:
		if r.err != nil {
			return zero, nil, r.err
		}
		return r.client, r.close, nil
	case <-t.C:
		mu.Lock()
		abandoned = true
		rel := release
		mu.Unlock()
		if rel != nil {
			rel()
		}
		return zero, nil, errors.New("file transfer did not start in time")
	}
}

// readUploadHead parses a multipart request, locates the "file" part, reads up
// to 512 bytes for content-type sniffing, and maps the detected MIME type to an
// extension. On failure it writes a 400 JSON error and returns ok=false.
func readUploadHead(w http.ResponseWriter, r *http.Request, wrap func(io.Reader) io.Reader) (part io.Reader, head []byte, ctype, ext string, ok bool) {
	mr, err := r.MultipartReader()
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "expected a multipart upload")
		return nil, nil, "", "", false
	}
	for {
		p, err := mr.NextPart()
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "no file in upload")
			return nil, nil, "", "", false
		}
		if p.FormName() == "file" {
			if wrap != nil {
				part = wrap(p)
			} else {
				part = p
			}
			break
		}
	}
	head = make([]byte, 512)
	n, _ := io.ReadFull(part, head)
	head = head[:n]
	if n == 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "the file is empty")
		return nil, nil, "", "", false
	}
	ctype = http.DetectContentType(head)
	ext, ok = uploadExt[ctype]
	if !ok {
		ext = ".bin"
	}
	return part, head, ctype, ext, true
}

// writeUploadToSFTP writes head+rest into ~/.cache/corral/uploads/<stamp>-<hex><ext>
// over client with 0700 directories, 0600 file permissions, and a strict limit.
// On failure or size overflow it invokes removePartial and writes the JSON error.
func writeUploadToSFTP(w http.ResponseWriter, client *sftp.Client, head []byte, rest io.Reader, ext string, limit int64, removePartial func(string)) (string, int64, bool) {
	home, err := client.Getwd()
	if err != nil {
		writeError(w, http.StatusBadGateway, "sftp_failed", "cannot find the home directory")
		return "", 0, false
	}
	dir := path.Join(home, ".cache", "corral", "uploads")
	if err := client.MkdirAll(dir); err != nil {
		writeError(w, http.StatusBadGateway, "sftp_failed", "cannot create the upload directory")
		return "", 0, false
	}
	_ = client.Chmod(path.Join(home, ".cache", "corral"), 0o700)
	_ = client.Chmod(dir, 0o700)

	rnd := make([]byte, 4)
	_, _ = rand.Read(rnd)
	name := time.Now().Format("20060102-150405") + "-" + hex.EncodeToString(rnd) + ext
	full := path.Join(dir, name)
	f, err := client.OpenFile(full, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if err != nil {
		// (Made, maybe, the answer lost on the way: by its random name, ours.)
		if !errors.Is(err, fs.ErrExist) {
			removePartial(full)
		}
		writeError(w, http.StatusBadGateway, "sftp_failed", "cannot create the file")
		return "", 0, false
	}
	_ = f.Chmod(0o600)
	src := io.LimitReader(io.MultiReader(bytes.NewReader(head), rest), limit+1)
	written, err := io.Copy(f, src)
	if err == nil && written > limit {
		err = errTooLarge
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		removePartial(full)
		var tooBig *http.MaxBytesError
		if errors.Is(err, errTooLarge) || errors.As(err, &tooBig) {
			writeError(w, http.StatusRequestEntityTooLarge, "too_large", fmt.Sprintf("files are limited to %d MB", limit>>20))
			return "", 0, false
		}
		writeError(w, http.StatusBadGateway, "sftp_failed", "upload failed")
		return "", 0, false
	}
	return full, written, true
}

func (s *Server) apiUpload(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	sess, err := s.resolveWorkSession(u.ID, r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "no such session")
		return
	}
	if sess.State() != term.StateRunning {
		writeError(w, http.StatusConflict, "session_ended", "this session has ended")
		return
	}
	// Bound to the login like a terminal socket (sign-out, password change,
	// disable or the login's expiry stop it), as the file panel's transfers
	// are; so is a client or host that makes no progress for transferStall.
	t, ok := s.beginTransfer(w, r, sess)
	if !ok {
		return
	}
	defer t.end()
	ctx := t.ctx
	part, head, ctype, ext, ok := readUploadHead(w, r, func(rd io.Reader) io.Reader {
		return &progressReader{r: rd, t: t}
	})
	if !ok {
		return
	}

	if sess.CurrentPersistence() == persistACP {
		s.ensureACPSessionClient(ctx, sess)
	}
	client, err := s.openTransferSFTP(t, sess)
	if errors.Is(err, sshx.ErrBusy) {
		writeError(w, http.StatusTooManyRequests, "ssh_channels_busy", "too many active SSH channels on this connection; close a panel or try again shortly")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadGateway, "sftp_unavailable", "the host does not allow file transfer")
		return
	}

	full, written, ok := writeUploadToSFTP(w, client, head, part, ext, s.sysSettings.UploadMaxBytes(), func(p string) {
		s.removeFileLater(client, sess, p)
	})
	if !ok {
		return
	}
	s.audit(r, "file.upload", sess.HostName, map[string]any{"session": sess.ID, "path": full, "bytes": written, "type": ctype})
	// "prefix": what to type before the path (Gemini CLI takes @path).
	writeJSON(w, http.StatusCreated, map[string]any{"path": full, "bytes": written, "type": ctype, "prefix": s.pathPrefix(ctx, sess)})
}

// removeFileLater deletes a file an upload left half written: with the
// upload's own channel while it works, otherwise (the upload was stopped,
// which closes it) with the session's shared one.
func (s *Server) removeFileLater(c *sftp.Client, sess *term.Session, full string) {
	if err := c.Remove(full); err == nil || errors.Is(err, fs.ErrNotExist) {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), fileOpTimeout)
		defer cancel()
		_ = s.withSFTP(ctx, sess, fileOpTimeout, func(c *sftplite.Client) error {
			if err := c.Remove(full); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			return nil
		})
	}()
}

// hostConfig fingerprints the SSH connection settings a host is reached with
// (independent of per-host tmux socket so herdr sessions, display names,
// forwards, and SSH connection reuse are unaffected by tmux socket edits).
func hostConfig(h *store.Host) string {
	cred := int64(0)
	if h.CredentialID != nil {
		cred = *h.CredentialID
	}
	return fmt.Sprintf("%d|%s|%d|%s|%s|%d", h.ConnVersion, h.Address, h.Port, h.Username, h.Auth, cred)
}

// withTmuxConfig appends the custom tmux socket tag to base SSH hostConfig
// only for tmux sessions using a non-default socket.
func withTmuxConfig(base, persistence, tmuxSocket string) string {
	if persistence == store.PersistTmux && tmuxSocket != "" {
		return base + "|tmux:" + tmuxSocket
	}
	return base
}

// hostConfigFor returns the session-scoped host configuration fingerprint:
// tmux sessions include any custom tmux socket; herdr and plain shells use
// only the base SSH connection fingerprint.
func hostConfigFor(h *store.Host, persistence, tmuxSocket string) string {
	return withTmuxConfig(hostConfig(h), persistence, tmuxSocket)
}

// baseHostConfig strips any "|tmux:..." suffix from a session's HostConfig to
// obtain the underlying SSH connection fingerprint.
func baseHostConfig(cfg string) string {
	if idx := strings.Index(cfg, "|tmux:"); idx >= 0 {
		return cfg[:idx]
	}
	return cfg
}

// tmuxSocketFromHostConfig returns the tmux socket recorded in a session's
// HostConfig ("" for the default socket or non-tmux sessions).
func tmuxSocketFromHostConfig(cfg string) string {
	if _, sock, ok := strings.Cut(cfg, "|tmux:"); ok {
		return sock
	}
	return ""
}

// probeRefreshedPicker probes h with its current tmux_socket using client and
// builds a picker payload (choose/running/pending) suitable for a 409
// session_list_changed response. Always takes ownership of client (either stores
// it in s.picks or closes it). Returns authOK=false if the login was revoked.
func (s *Server) probeRefreshedPicker(ctx context.Context, r *http.Request, userID int64, h *store.Host, sshCfg, pickerCfg string, client *ssh.Client) (map[string]any, bool) {
	probeStartedAt := time.Now()
	hc := probeHost(ctx, client, h.TmuxSocket)
	if ctx.Err() != nil {
		client.Close()
		return nil, false
	}
	if !hc.any() {
		client.Close()
		return nil, true
	}
	if !hc.Unknown && !hc.Herdr {
		s.clearStaleSucceededHerdrInstall(userID, h.ID, probeStartedAt)
	}
	liveCaps := mergeChoicesIntoCapabilities(h.Capabilities, hc, time.Now().Unix())
	corraldRunning := s.corraldRunningHosts(ctx, userID)[h.ID]
	hc.CorraldRunning = corraldRunning
	hc.ExperienceLevel = HostExperienceLevel(h.Auth, false, liveCaps, corraldRunning)
	if aliases, err := s.store.ListSessionDisplayNames(ctx, userID, h.ID, sshCfg, store.PersistHerdr); err == nil && len(aliases) > 0 {
		for i := range hc.HerdrList {
			key := herdrDisplayKey(hc.HerdrList[i].Name)
			if hc.HerdrList[i].Default {
				key = "default"
			}
			if dn := aliases[key]; dn != "" {
				hc.HerdrList[i].DisplayName = dn
			}
		}
	}
	running := []runningChoice{}
	for _, rs := range s.terms.Running(userID, h.ID) {
		in := rs.Info()
		rc := runningChoice{ID: in.ID, Kind: sessionKind(in.Persistence), Name: in.MuxSession, DisplayName: in.DisplayName, Title: in.Title, CreatedAt: in.CreatedAt}
		if in.Persistence == store.PersistTmux {
			rc.SessionID = rs.CurrentTmuxSessionID()
			sock := rs.CurrentTmuxSocket()
			rc.TmuxSocket = &sock
		}
		running = append(running, rc)
	}
	token := s.picks.put(userID, h.ID, pickerCfg, loginHash(r), client)
	if _, err := s.auth.CheckLogin(ctx, loginHash(r)); err != nil {
		if c := s.picks.take(token, userID, h.ID, pickerCfg, loginHash(r)); c != nil {
			c.Close()
		}
		return nil, false
	}
	return map[string]any{"choose": hc, "running": running, "pending": token}, true
}

// underHostGate runs f with the host's turn held, collecting its response;
// the caller writes it once the turn is over, so a slow client never holds
// the turn.
func (s *Server) underHostGate(ctx context.Context, owner, host int64, f func(w http.ResponseWriter)) (*bufferedResponse, error) {
	release, err := s.hostGate.acquire(ctx, [2]int64{owner, host})
	if err != nil {
		return nil, err
	}
	defer release()
	resp := &bufferedResponse{header: http.Header{}}
	f(resp)
	return resp, nil
}

// bufferedResponse holds a small response until it can be written.
type bufferedResponse struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (b *bufferedResponse) Header() http.Header { return b.header }

func (b *bufferedResponse) WriteHeader(code int) {
	if b.status == 0 {
		b.status = code
	}
}

func (b *bufferedResponse) Write(p []byte) (int, error) {
	b.WriteHeader(http.StatusOK)
	return b.body.Write(p)
}

func (b *bufferedResponse) writeTo(w http.ResponseWriter) {
	for k, v := range b.header {
		w.Header()[k] = v
	}
	b.WriteHeader(http.StatusOK)
	w.WriteHeader(b.status)
	w.Write(b.body.Bytes())
}

var errGateBusy = errors.New("too many waiting")

// maxGateWaiters bounds how many opens of one host may queue up.
var maxGateWaiters = 4

// keyedGate lets one holder per key through at a time. Waiting can be
// cancelled, and entries disappear when nobody holds or waits for them.
type keyedGate struct {
	mu    sync.Mutex
	gates map[[2]int64]*gate
}

type gate struct {
	turn chan struct{}
	refs int // holder and waiters
}

func (g *keyedGate) acquire(ctx context.Context, key [2]int64) (func(), error) {
	g.mu.Lock()
	if g.gates == nil {
		g.gates = map[[2]int64]*gate{}
	}
	gt := g.gates[key]
	if gt == nil {
		gt = &gate{turn: make(chan struct{}, 1)}
		g.gates[key] = gt
	}
	if gt.refs > maxGateWaiters {
		g.mu.Unlock()
		return nil, errGateBusy
	}
	gt.refs++
	g.mu.Unlock()
	select {
	case gt.turn <- struct{}{}:
	case <-ctx.Done():
		g.drop(key, gt)
		return nil, ctx.Err()
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			<-gt.turn
			g.drop(key, gt)
		})
	}, nil
}

func (g *keyedGate) drop(key [2]int64, gt *gate) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if gt.refs--; gt.refs == 0 {
		delete(g.gates, key)
	}
}

func (g *keyedGate) size() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.gates)
}

// keyedMutex serializes work per key (e.g. per-user per-host herdr renames)
// without a waiter cap, cleaning up entries when no goroutine holds or waits.
type keyedMutex struct {
	mu    sync.Mutex
	locks map[[2]int64]*refMutex
}

type refMutex struct {
	mu   sync.Mutex
	refs int
}

func (k *keyedMutex) lock(key [2]int64) func() {
	k.mu.Lock()
	if k.locks == nil {
		k.locks = map[[2]int64]*refMutex{}
	}
	rm := k.locks[key]
	if rm == nil {
		rm = &refMutex{}
		k.locks[key] = rm
	}
	rm.refs++
	k.mu.Unlock()

	rm.mu.Lock()
	var once sync.Once
	return func() {
		once.Do(func() {
			rm.mu.Unlock()
			k.mu.Lock()
			rm.refs--
			if rm.refs == 0 {
				delete(k.locks, key)
			}
			k.mu.Unlock()
		})
	}
}
