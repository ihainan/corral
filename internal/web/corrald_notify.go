package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/notify"
)

// agentAlertLabels builds the user-facing agent name (English & Chinese) and
// location subtitle ("<host> · <workspace> · <program>") shared by both
// terminal-session herdr notifications and corrald background notifications.
func agentAlertLabels(hostName, workspace, paneLabel, paneAgent string) (agent, agentZh, where string) {
	prog, progZh := agentProgram(paneAgent)
	agent = strings.TrimSpace(paneLabel)
	if agent == "" && workspace != "~" {
		agent = strings.TrimSpace(workspace)
	}
	if agent == "" {
		agent = prog
	}
	agentZh = agent
	if agent == prog {
		agentZh = progZh
	}
	where = hostName
	if workspace != "" && workspace != "~" && workspace != agent {
		where += " · " + workspace
	}
	if agent != prog {
		where += " · " + prog
	}
	return agent, agentZh, where
}

// corraldAlertTag builds a deterministic, URL-safe notification tag (<= 32 chars
// in typical herdr pane naming so Web Push Topic preserves the pane id) that
// causes newer alerts for the same agent to replace older ones on the device.
func corraldAlertTag(hostID int64, socket, paneID string) string {
	cleanPane := strings.ReplaceAll(paneID, ":", "-")
	if socket == "" {
		return "herdr-h" + strconv.FormatInt(hostID, 10) + "-" + cleanPane
	}
	sum := sha256.Sum256([]byte(socket))
	return "herdr-h" + strconv.FormatInt(hostID, 10) + "-" + hex.EncodeToString(sum[:2]) + "-" + cleanPane
}

// notifyDedupWindow suppresses duplicate alerts for the same pane transition
// when herdr does not report (terminal_id, state_change_seq), e.g. during a
// terminal session teardown race between Path A (watchHerdr) and Path B (corrald).
const (
	notifyDedupWindow = 5 * time.Second
	notifyDedupTTL    = 5 * time.Minute
)

type notifyDedupKey struct {
	userID int64
	hostID int64
	socket string
	paneID string
	to     string
}

type notifyDedupEntry struct {
	terminalID string
	stateSeq   int64
	at         time.Time
}

// agentNotifyDedup prevents duplicate phone notifications across the
// terminal-session herdr watcher and the corrald agent.status path.
type agentNotifyDedup struct {
	mu      sync.Mutex
	entries map[notifyDedupKey]notifyDedupEntry
}

func (d *agentNotifyDedup) record(userID, hostID int64, socket, paneID, terminalID string, stateSeq int64, to string) {
	if userID <= 0 || hostID <= 0 || paneID == "" || to == "" {
		return
	}
	now := time.Now()
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.entries == nil {
		d.entries = make(map[notifyDedupKey]notifyDedupEntry)
	}
	if len(d.entries) > 512 {
		for k, e := range d.entries {
			if now.Sub(e.at) > notifyDedupTTL {
				delete(d.entries, k)
			}
		}
	}
	ent := notifyDedupEntry{terminalID: terminalID, stateSeq: stateSeq, at: now}
	d.entries[notifyDedupKey{userID: userID, hostID: hostID, socket: socket, paneID: paneID, to: to}] = ent
	if socket != "" {
		d.entries[notifyDedupKey{userID: userID, hostID: hostID, socket: "", paneID: paneID, to: to}] = ent
	}
}

func (d *agentNotifyDedup) seen(userID, hostID int64, socket, paneID, terminalID string, stateSeq int64, to string) bool {
	if userID <= 0 || hostID <= 0 || paneID == "" || to == "" {
		return false
	}
	now := time.Now()
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.entries == nil {
		return false
	}
	check := func(k notifyDedupKey) bool {
		e, ok := d.entries[k]
		if !ok || now.Sub(e.at) > notifyDedupTTL {
			return false
		}
		if terminalID != "" && stateSeq > 0 && e.terminalID != "" && e.stateSeq > 0 {
			return e.terminalID == terminalID && e.stateSeq == stateSeq
		}
		return now.Sub(e.at) < notifyDedupWindow
	}
	if check(notifyDedupKey{userID: userID, hostID: hostID, socket: socket, paneID: paneID, to: to}) {
		return true
	}
	if socket == "" {
		return false
	}
	return check(notifyDedupKey{userID: userID, hostID: hostID, socket: "", paneID: paneID, to: to})
}

type corraldWaitKey struct {
	userID int64
	hostID int64
	socket string
	paneID string
}

// corraldWaitingTracker is a leaf-lock tracker of panes currently reported as
// "blocked" via corrald so Server.agentsWaiting includes offline waiting agents
// when computing app icon badges.
type corraldWaitingTracker struct {
	mu      sync.Mutex
	waiting map[corraldWaitKey]struct{}
}

func (w *corraldWaitingTracker) set(userID, hostID int64, socket, paneID string, blocked bool) {
	if userID <= 0 || hostID <= 0 || paneID == "" {
		return
	}
	k := corraldWaitKey{userID: userID, hostID: hostID, socket: socket, paneID: paneID}
	w.mu.Lock()
	defer w.mu.Unlock()
	if blocked {
		if w.waiting == nil {
			w.waiting = make(map[corraldWaitKey]struct{})
		}
		w.waiting[k] = struct{}{}
	} else {
		delete(w.waiting, k)
	}
}

func (w *corraldWaitingTracker) clearHost(userID, hostID int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for k := range w.waiting {
		if k.userID == userID && k.hostID == hostID {
			delete(w.waiting, k)
		}
	}
}

func (w *corraldWaitingTracker) count(userID int64, coveredSockets map[string]bool) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for k := range w.waiting {
		if k.userID != userID {
			continue
		}
		if k.socket != "" && coveredSockets[k.socket] {
			continue
		}
		n++
	}
	return n
}

func (s *Server) sendNotification(ctx context.Context, userID int64, note notify.Note) bool {
	if s.notifier == nil {
		return false
	}
	ok := s.notifier.Send(ctx, userID, note)
	if ok && s.onNotifySend != nil {
		s.onNotifySend(userID, note)
	}
	return ok
}

func (s *Server) reconcileCorraldWatchForUser(userID int64) {
	if s == nil || s.corrald == nil || userID <= 0 {
		return
	}
	s.corrald.ReconcileWatchForUser(userID)
}

// userHasNotificationsEnabled reports whether userID has at least one active
// notification delivery channel configured (a Web Push subscription or an
// admin-allowed webhook) and is not disabled.
func (s *Server) userHasNotificationsEnabled(ctx context.Context, userID int64) bool {
	if s == nil || s.notifier == nil || s.store == nil || userID <= 0 {
		return false
	}
	u, err := s.store.UserByID(ctx, userID)
	if err != nil || u.Disabled {
		return false
	}
	if subs, err := s.store.PushSubscriptions(ctx, userID); err == nil && len(subs) > 0 {
		return true
	}
	if s.notifier.WebhooksEnabled() {
		raw, err := s.store.UserSettings(ctx, userID)
		if err == nil {
			var prefs struct {
				Webhook string `json:"webhook"`
			}
			if json.Unmarshal([]byte(raw), &prefs) == nil && prefs.Webhook != "" && s.notifier.CheckWebhook(prefs.Webhook) == nil {
				return true
			}
		}
	}
	return false
}

func (s *Server) hasCorraldNotifyDemand(userID, hostID int64) bool {
	if s == nil || s.notifier == nil || userID <= 0 || hostID <= 0 {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return s.userHasNotificationsEnabled(ctx, userID)
}

// hasActiveHerdrWatcher reports whether userID currently has a running herdr
// terminal session on hostID actively watching socket (or any herdr socket on
// hostID when socket is empty). When true, the terminal-session herdr watcher
// owns notification delivery for that server so corrald does not duplicate it.
func (s *Server) hasActiveHerdrWatcher(userID, hostID int64, socket string) bool {
	if s == nil || s.terms == nil {
		return false
	}
	for _, sess := range s.terms.Running(userID, hostID) {
		sock := s.herdrSocks.get(sess.ID)
		if sock == "" {
			continue
		}
		if socket == "" || sock == socket {
			return true
		}
	}
	return false
}

// isHostPaneWatched reports whether userID is currently looking at paneID on
// any running session for hostID (either on the agents page or in a visible
// terminal focused on that pane).
func (s *Server) isHostPaneWatched(userID, hostID int64, paneID string) bool {
	if s == nil || s.terms == nil || paneID == "" {
		return false
	}
	for _, sess := range s.terms.Running(userID, hostID) {
		if s.paneWatched(sess.ID, paneID) {
			return true
		}
	}
	return false
}

func (s *Server) onCorraldHostDisconnected(refs []gw.HostUserRef) {
	if s == nil {
		return
	}
	for _, ref := range refs {
		s.corraldWaiting.clearHost(ref.UserID, ref.HostID)
	}
}

// onCorraldAgentStatus turns corrald's agent.status transitions into Web Push /
// webhook alerts when the user has no active terminal-session herdr watcher
// covering that server (e.g. all browsers closed and terminal sessions reaped),
// while the gateway still holds a live corrald connection to the host.
func (s *Server) onCorraldAgentStatus(refs []gw.HostUserRef, ev proto.AgentStatusEventData) {
	if s == nil || s.notifier == nil || s.corrald == nil || len(refs) == 0 || ev.PaneID == "" || ev.To == "" {
		return
	}

	// Group attached host IDs per user so a user with multiple host records
	// pointing at the same (fingerprint, sshUser) never gets duplicate alerts.
	byUser := make(map[int64][]int64)
	var userOrder []int64
	for _, ref := range refs {
		if ref.UserID <= 0 || ref.HostID <= 0 {
			continue
		}
		if _, exists := byUser[ref.UserID]; !exists {
			userOrder = append(userOrder, ref.UserID)
		}
		byUser[ref.UserID] = append(byUser[ref.UserID], ref.HostID)
	}

	for _, userID := range userOrder {
		hostIDs := byUser[userID]
		var eligible []int64
		for _, hid := range hostIDs {
			if s.corrald.IsAgentStatusEligible(userID, hid) {
				eligible = append(eligible, hid)
			}
		}
		if len(eligible) == 0 {
			continue
		}
		primaryHostID := eligible[0]
		s.corraldWaiting.set(userID, primaryHostID, ev.Socket, ev.PaneID, ev.To == herdr.StatusBlocked)

		tag := corraldAlertTag(primaryHostID, ev.Socket, ev.PaneID)

		activeHerdr := false
		watched := false
		for _, hid := range hostIDs {
			if s.hasActiveHerdrWatcher(userID, hid, ev.Socket) {
				activeHerdr = true
			}
			if s.isHostPaneWatched(userID, hid, ev.PaneID) {
				watched = true
			}
		}

		// Leaving "blocked": always replace any earlier corrald "needs you"
		// alert on this tag (even if a browser/session was opened meanwhile to
		// answer it), matching onHerdrTransition.
		if ev.From == herdr.StatusBlocked && ev.To != herdr.StatusBlocked {
			if al := s.waitAlerts.end(tag); al != nil {
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				h, herr := s.store.Host(ctx, userID, primaryHostID)
				cancel()
				if herr == nil && h != nil {
					agent, agentZh, where := agentAlertLabels(h.Name, ev.Workspace, ev.Label, ev.Agent)
					note := notify.Note{
						Title:   agent + " no longer waits for you",
						TitleZh: agentZh + " 不再等你了",
						Body:    where,
						BodyZh:  where,
						URL:     "/agents",
						Tag:     tag,
						Replace: true,
						Quiet:   true,
					}
					if ev.To != herdr.StatusDone || activeHerdr {
						s.replaceAlert(userID, al, note)
					} else {
						go func(uid, hid int64, al *waitAlert, note notify.Note, agent, agentZh, where string) {
							body, bodyZh := s.corraldDoneBody(uid, hid, ev, where)
							note.Title, note.TitleZh = agent+" finished", agentZh+" 已完成"
							note.Body, note.BodyZh = body, bodyZh
							s.replaceAlert(uid, al, note)
						}(userID, primaryHostID, al, note, agent, agentZh, where)
					}
				}
				continue
			}
		}

		// Terminal-session herdr watcher owns notifications whenever live.
		if activeHerdr {
			continue
		}

		// Keep "user is looking at this agent" suppression.
		if watched {
			continue
		}

		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		enabled := s.userHasNotificationsEnabled(ctx, userID)
		if !enabled {
			cancel()
			continue
		}
		h, herr := s.store.Host(ctx, userID, primaryHostID)
		cancel()
		if herr != nil || h == nil {
			continue
		}

		// Cross-path dedup (guards against session teardown races).
		if s.notifyDedup.seen(userID, primaryHostID, ev.Socket, ev.PaneID, ev.TerminalID, ev.StateSeq, ev.To) {
			continue
		}

		agent, agentZh, where := agentAlertLabels(h.Name, ev.Workspace, ev.Label, ev.Agent)
		note := notify.Note{
			Body:   where,
			BodyZh: where,
			URL:    "/agents",
			Tag:    tag,
		}

		if ev.To == herdr.StatusBlocked {
			wait := s.waitAlerts.begin(tag)
			s.notifyDedup.record(userID, primaryHostID, ev.Socket, ev.PaneID, ev.TerminalID, ev.StateSeq, ev.To)
			note.Title, note.TitleZh = agent+" needs you", agentZh+" 在等你处理"
			note.Distinct = true
			if ev.ScreenText != "" {
				w := waitQuestion(ev.ScreenText)
				if w.question != "" {
					note.Body += "\n" + w.question
				}
			} else if ev.Title != "" {
				note.Body += "\n" + truncate(ev.Title, 120)
			}
			note.BodyZh = note.Body
			if s.isHostPaneWatched(userID, primaryHostID, ev.PaneID) || !s.corrald.IsAgentStatusEligible(userID, primaryHostID) {
				continue
			}
			al := &waitAlert{tag: tag, wait: wait, user: userID, pane: ev.PaneID}
			s.waitAlerts.send(al, func() bool { return s.sendNotification(context.Background(), userID, note) })
			continue
		}

		if ev.To == herdr.StatusDone && ev.From == herdr.StatusWorking {
			if ev.LogMtimeMs > 0 && ev.HostNowMs > 0 && doneQuiet(ev.LogMtimeMs, ev.HostNowMs) {
				continue
			}
			s.notifyDedup.record(userID, primaryHostID, ev.Socket, ev.PaneID, ev.TerminalID, ev.StateSeq, ev.To)
			go func(uid, hid int64, hostIDs []int64, note notify.Note, agent, agentZh, where string) {
				body, bodyZh := s.corraldDoneBody(uid, hid, ev, where)
				if !s.corrald.IsAgentStatusEligible(uid, hid) {
					return
				}
				for _, id := range hostIDs {
					if s.hasActiveHerdrWatcher(uid, id, ev.Socket) || s.isHostPaneWatched(uid, id, ev.PaneID) {
						return
					}
				}
				note.Title, note.TitleZh = agent+" finished", agentZh+" 已完成"
				note.Body, note.BodyZh = body, bodyZh
				note.Quiet = !s.chimeOnDone(uid)
				s.sendNotification(context.Background(), uid, note)
			}(userID, primaryHostID, hostIDs, note, agent, agentZh, where)
		}
	}
}

// corraldDoneBody builds the "finished" alert body matching Server.doneBody:
// the agent's last answer read via corrald's convo.tails RPC (if log_path is
// known), else a meaningful terminal title, followed by the host/workspace line.
func (s *Server) corraldDoneBody(userID, hostID int64, ev proto.AgentStatusEventData, where string) (string, string) {
	said := plainWords(s.corraldLastAnswer(userID, hostID, ev))
	if said == "" && titleSays(ev.Title, ev.Agent) {
		said = truncate(maskSecrets(ev.Title), doneSaidMax)
	}
	if said == "" {
		return where, where
	}
	return said + "\n" + where, said + "\n" + where
}

func (s *Server) corraldLastAnswer(userID, hostID int64, ev proto.AgentStatusEventData) string {
	if ev.LogPath == "" || s == nil || s.corrald == nil {
		return ""
	}
	cl, ok := s.CorraldClient(userID, hostID, "tails")
	if !ok || cl == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), saidCodexWait)
	out, err := cl.Tails(ctx, []string{ev.LogPath})
	cancel()
	if err != nil {
		return ""
	}
	parts := splitTails(string(out), []string{ev.LogPath})
	tail := parts[ev.LogPath]
	if tail == "" {
		return ""
	}
	raw := []byte(tail)
	a := strings.ToLower(ev.Agent)
	switch {
	case strings.Contains(a, "claude"):
		return lastSaidIn(bytes.Split(raw, []byte("\n")))
	case strings.Contains(a, "codex"):
		return codexLastSaid(raw)
	case a == "agy" || strings.Contains(a, "antigravity"):
		return agyLastSaid(raw)
	default:
		return ""
	}
}
