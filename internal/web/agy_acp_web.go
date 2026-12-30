package web

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sftplite"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

const (
	persistACP               = "acp"
	acpMaxImageAttachmentB   = 20 << 20 // 20 MiB cap for inline ACP image blocks
	acpWorkerLaunchTimeout   = 35 * time.Second
	acpReconcileGetRetries   = 4
	acpReconcileGetRetryStep = 150 * time.Millisecond
)

var (
	errAgyACPAuthRequired    = errors.New("agy_auth_required")
	errAgyACPPresenceLocked  = errors.New("presence_locked")
	errAgyACPAlreadyActive   = errors.New("already_active")
	errAgyACPSessionNotFound = errors.New("session_not_found")
	acpSemverRE              = regexp.MustCompile(`(\d+)\.(\d+)(?:\.(\d+))?`)
	acpImageRefRE            = regexp.MustCompile(`@((?:/[^\s"'<>]+)\.(?:png|jpe?g|webp|gif))`)
)

type agyACPWorkerErr struct {
	Code   string
	Detail string
}

func (e *agyACPWorkerErr) Error() string {
	if e.Detail != "" {
		return e.Code + ": " + e.Detail
	}
	return e.Code
}

type acpObservedEntry struct {
	sid           string
	sess          *term.Session
	snap          proto.AgyACPSessionSnap
	registeredGen uint64
	sinceMs       int64
	round         int64
	lastStatus    string
	lastHash      string
}

func writeACPNoTerminal(w http.ResponseWriter) {
	writeError(w, http.StatusConflict, "acp_no_terminal", "ACP native mode has no live terminal screen; convert to terminal mode first")
}

func acpModeToUI(mode string) string {
	switch strings.TrimSpace(mode) {
	case "accept-edits", "accept_edits", "acceptEdits":
		return "acceptEdits"
	default:
		return strings.TrimSpace(mode)
	}
}

func uiModeToACP(mode string) string {
	switch strings.TrimSpace(mode) {
	case "acceptEdits", "accept-edits", "accept_edits":
		return "accept-edits"
	default:
		return strings.TrimSpace(mode)
	}
}

func agyVersionSupportsACP(ver string) bool {
	m := acpSemverRE.FindStringSubmatch(strings.TrimSpace(ver))
	if m == nil {
		return true
	}
	maj, err1 := strconv.Atoi(m[1])
	minV, err2 := strconv.Atoi(m[2])
	if err1 != nil || err2 != nil {
		return true
	}
	return maj > 1 || (maj == 1 && minV >= 6)
}

// agyACPReadinessForHost returns whether Antigravity ACP native mode can be
// launched on h for ownerID, plus the exact reason code when unavailable.
func (s *Server) agyACPReadinessForHost(ownerID int64, h *store.Host) (bool, string) {
	if s == nil || h == nil || ownerID <= 0 {
		return false, "corrald_not_running"
	}
	if s.corrald == nil {
		return false, "corrald_not_running"
	}
	avail, reason := s.corrald.AgyACPReadiness(ownerID, h.ID)
	if !avail {
		return false, reason
	}
	if h.Capabilities != nil {
		if h.Capabilities.Agents != nil && h.Capabilities.Agents["agy"] == store.CapMissing {
			return false, "agy_not_installed"
		}
		if ver := strings.TrimSpace(h.Capabilities.AgentVersions["agy"]); ver != "" && !agyVersionSupportsACP(ver) {
			return false, "agy_acp_unsupported"
		}
	}
	return true, ""
}

func (s *Server) agyACPReadinessForHostID(ctx context.Context, ownerID, hostID int64) (bool, string) {
	if s == nil || s.store == nil || ownerID <= 0 || hostID <= 0 {
		return false, "corrald_not_running"
	}
	h, err := s.store.Host(ctx, ownerID, hostID)
	if err != nil || h == nil {
		return false, "corrald_not_running"
	}
	return s.agyACPReadinessForHost(ownerID, h)
}

// buildACPHerdrSummary formats an ACP worker snapshot as a HerdrSummary JSON
// payload so sidebar, Focus Inbox, unread counters, and project grouping work
// uniformly alongside herdr and tmux sessions.
func buildACPHerdrSummary(snap proto.AgyACPSessionSnap, hasPendingPerm bool, sinceMs, round int64) ([]byte, string) {
	agentStatus := herdr.StatusIdle
	waitKind := ""
	waitingCount := 0
	if hasPendingPerm || len(snap.PendingPermissions) > 0 {
		agentStatus = herdr.StatusBlocked
		waitKind = "approve"
		if len(snap.PendingPermissions) > 0 && snap.PendingPermissions[0].Kind == proto.PermissionKindForm {
			waitKind = "question"
		}
		waitingCount = 1
	} else if snap.AuthRequired {
		agentStatus = herdr.StatusBlocked
		waitKind = "relogin"
		waitingCount = 1
	} else if snap.Phase == proto.AgyACPPhaseStreaming || snap.Phase == proto.AgyACPPhaseDraining {
		agentStatus = herdr.StatusWorking
	}

	wsLabel := strings.TrimSpace(snap.Label)
	if wsLabel == "" && snap.CWD != "" {
		wsLabel = path.Base(strings.TrimRight(snap.CWD, "/"))
	}
	if wsLabel == "" || wsLabel == "." || wsLabel == "/" {
		wsLabel = "ACP"
	}
	title := strings.TrimSpace(snap.Title)
	if title == "" {
		title = wsLabel
	}
	sum := herdrSummary{
		T:       "herdr",
		Session: persistACP,
		Version: "acp-1",
		Waiting: waitingCount,
		Workspaces: []herdrWorkspace{{
			ID:      persistACP,
			Label:   wsLabel,
			Number:  1,
			Status:  agentStatus,
			Focused: true,
			Agents: []herdrAgent{{
				PaneID:       persistACP,
				Agent:        "agy",
				AgyTransport: persistACP,
				Status:       agentStatus,
				WaitKind:     waitKind,
				Title:        title,
				ThreadTitle:  truncate(title, 120),
				Cwd:          snap.CWD,
				Session:      snap.SID,
				Model:        snap.CurrentModelID,
				InstanceID:   snap.WorkerInstanceID,
				Since:        sinceMs,
				Round:        round,
			}},
		}},
	}
	raw, _ := json.Marshal(sum)
	return raw, agentStatus
}

// UpsertACPSession creates or updates the observed *term.Session for an ACP
// worker on (ownerID, hostID) and broadcasts a host_agents_delta when changed.
func (m *hostObserverManager) UpsertACPSession(ownerID, hostID int64, hostName string, snap proto.AgyACPSessionSnap, sshClient *ssh.Client) *term.Session {
	if m == nil || ownerID <= 0 || hostID <= 0 || strings.TrimSpace(snap.SID) == "" {
		return nil
	}
	sid := strings.TrimSpace(snap.SID)
	key := hostObserverKey{ownerID: ownerID, hostID: hostID}
	gen := m.acpGen.Add(1)
	nowMs := m.now().UnixMilli()

	if hostName == "" && m.s != nil && m.s.store != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		if h, err := m.s.store.Host(ctx, ownerID, hostID); err == nil && h != nil {
			hostName = h.Name
		}
		cancel()
	}

	hasPendingPerm := len(snap.PendingPermissions) > 0
	if !hasPendingPerm && m.s != nil {
		obsID := term.ObservedSessionID(term.ObservedIdentity{HostID: hostID, MuxKind: persistACP, SessionID: sid})
		pctx := permSessionCtx{
			OwnerID:         ownerID,
			HostID:          hostID,
			WebSessionID:    obsID,
			Persistence:     persistACP,
			Pane:            persistACP,
			AgyACPSessionID: sid,
		}
		if reqs, _ := m.s.permHooks.matchAllForConversation(pctx, proto.PermissionAgentAgyACP, ""); len(reqs) > 0 {
			hasPendingPerm = true
		}
	}

	var (
		sess       *term.Session
		info       term.Info
		changed    bool
		shellCount int
	)

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	if m.acpByHost == nil {
		m.acpByHost = make(map[hostObserverKey]map[string]*acpObservedEntry)
	}
	hostMap := m.acpByHost[key]
	if hostMap == nil {
		hostMap = make(map[string]*acpObservedEntry)
		m.acpByHost[key] = hostMap
	}
	ent := hostMap[sid]
	if ent != nil && ent.snap.WorkerInstanceID == snap.WorkerInstanceID && snap.Revision < ent.snap.Revision {
		// Stale out-of-order snapshot for same worker instance; keep newer state.
		sess = ent.sess
		if sshClient != nil && sess != nil && sess.Client() == nil {
			sess.SetClient(sshClient)
		}
		m.mu.Unlock()
		return sess
	}
	if ent == nil {
		short := sid
		if len(short) > 8 {
			short = short[:8]
		}
		sess = term.NewObservedSession(term.ObservedSessionSpec{
			OwnerID:     ownerID,
			HostID:      hostID,
			HostName:    hostName,
			Persistence: persistACP,
			MuxSession:  persistACP,
			SourceLabel: "acp:" + short,
			DisplayName: snap.Label,
			IdentityTuple: term.ObservedIdentity{
				HostID:      hostID,
				MuxKind:     persistACP,
				SessionID:   sid,
				SessionName: persistACP,
			},
			Client: sshClient,
		})
		sinceMs := snap.CreatedAtMs
		if sinceMs <= 0 {
			sinceMs = nowMs
		}
		ent = &acpObservedEntry{
			sid:           sid,
			sess:          sess,
			snap:          snap,
			registeredGen: gen,
			sinceMs:       sinceMs,
			round:         1,
		}
		hostMap[sid] = ent
		m.bySessID[sess.ID] = sess
		m.sessOwner[sess.ID] = ownerID
	} else {
		sess = ent.sess
		if sshClient != nil && sess.Client() == nil {
			sess.SetClient(sshClient)
		}
		ent.snap = snap
		ent.registeredGen = gen
	}

	metaRaw, newStatus := buildACPHerdrSummary(snap, hasPendingPerm, ent.sinceMs, ent.round)
	if ent.lastStatus != "" && ent.lastStatus != newStatus {
		ent.sinceMs = nowMs
		if ent.lastStatus == herdr.StatusWorking && newStatus != herdr.StatusWorking {
			ent.round++
		}
		metaRaw, newStatus = buildACPHerdrSummary(snap, hasPendingPerm, ent.sinceMs, ent.round)
	}
	ent.lastStatus = newStatus
	sess.PublishMeta(metaRaw)
	info = sess.Info()
	h := hashTermInfo(info)
	if h != ent.lastHash {
		ent.lastHash = h
		changed = true
	}
	if ob := m.hosts[key]; ob != nil {
		ob.mu.Lock()
		shellCount = len(ob.shells)
		ob.mu.Unlock()
	}
	m.mu.Unlock()

	if changed && m.s != nil && m.s.events != nil {
		m.s.events.BroadcastHostAgentsDelta(ownerID, hostID, []term.Info{info}, nil, shellCount)
	}
	return sess
}

// RefreshACPSessionMeta re-publishes Meta for an existing ACP entry (e.g., when
// a permission request arrives or resolves).
func (m *hostObserverManager) RefreshACPSessionMeta(ownerID, hostID int64, sid string) {
	if m == nil || ownerID <= 0 || hostID <= 0 || sid == "" {
		return
	}
	key := hostObserverKey{ownerID: ownerID, hostID: hostID}
	m.mu.Lock()
	var snap proto.AgyACPSessionSnap
	var hostName string
	var found bool
	if hostMap := m.acpByHost[key]; hostMap != nil {
		if ent := hostMap[sid]; ent != nil {
			snap = ent.snap
			if ent.sess != nil {
				hostName = ent.sess.HostName
			}
			found = true
		}
	}
	m.mu.Unlock()
	if found {
		m.UpsertACPSession(ownerID, hostID, hostName, snap, nil)
	}
}

// RemoveACPSession removes an ACP observed session from hostObserverManager and
// broadcasts a host_agents_delta removal event.
func (m *hostObserverManager) RemoveACPSession(ownerID, hostID int64, sid string) {
	if m == nil || ownerID <= 0 || hostID <= 0 || strings.TrimSpace(sid) == "" {
		return
	}
	sid = strings.TrimSpace(sid)
	key := hostObserverKey{ownerID: ownerID, hostID: hostID}
	var (
		removedSess *term.Session
		removedID   string
		shellCount  int
	)
	m.mu.Lock()
	if hostMap := m.acpByHost[key]; hostMap != nil {
		if ent := hostMap[sid]; ent != nil {
			delete(hostMap, sid)
			if len(hostMap) == 0 {
				delete(m.acpByHost, key)
			}
			removedSess = ent.sess
			if removedSess != nil {
				removedID = removedSess.ID
				if m.bySessID[removedID] == removedSess {
					delete(m.bySessID, removedID)
					delete(m.sessOwner, removedID)
				}
			}
		}
	}
	if ob := m.hosts[key]; ob != nil {
		ob.mu.Lock()
		shellCount = len(ob.shells)
		ob.mu.Unlock()
	}
	m.mu.Unlock()

	if removedSess != nil {
		removedSess.Close("acp session closed")
		if m.s != nil {
			m.s.convos.forgetPrefix(removedID + "\x00")
			if m.s.events != nil {
				m.s.events.BroadcastHostAgentsDelta(ownerID, hostID, nil, []string{removedID}, shellCount)
			}
		}
	}
}

// GetACPSnap returns the latest cached ACP snapshot for (ownerID, hostID, sid).
func (m *hostObserverManager) GetACPSnap(ownerID, hostID int64, sid string) (proto.AgyACPSessionSnap, bool) {
	if m == nil || ownerID <= 0 || hostID <= 0 || sid == "" {
		return proto.AgyACPSessionSnap{}, false
	}
	key := hostObserverKey{ownerID: ownerID, hostID: hostID}
	m.mu.Lock()
	defer m.mu.Unlock()
	if hostMap := m.acpByHost[key]; hostMap != nil {
		if ent := hostMap[sid]; ent != nil {
			return ent.snap, true
		}
	}
	return proto.AgyACPSessionSnap{}, false
}

// ReconcileACPHost fetches AgyACPList from corrald for (ownerID, hostID) and
// merges it race-freely into hostObserverManager without ever deleting entries
// registered concurrently while the RPC was in flight.
func (m *hostObserverManager) ReconcileACPHost(ctx context.Context, ownerID, hostID int64, hostName string, sshClient *ssh.Client) {
	if m == nil || m.s == nil || m.s.corrald == nil || ownerID <= 0 || hostID <= 0 {
		return
	}
	if !m.s.corrald.SupportsAgyACP(ownerID, hostID) {
		return
	}
	scanGen := m.acpGen.Add(1)
	lctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	list, err := m.s.corrald.AgyACPList(lctx, ownerID, hostID)
	cancel()
	if err != nil {
		return
	}

	liveSIDs := make(map[string]struct{}, len(list))
	for _, snap := range list {
		if strings.TrimSpace(snap.SID) == "" || snap.Phase == proto.AgyACPPhaseClosed {
			continue
		}
		liveSIDs[snap.SID] = struct{}{}
		m.UpsertACPSession(ownerID, hostID, hostName, snap, sshClient)
	}

	key := hostObserverKey{ownerID: ownerID, hostID: hostID}
	var toRemove []string
	m.mu.Lock()
	if hostMap := m.acpByHost[key]; hostMap != nil {
		for sid, ent := range hostMap {
			if _, alive := liveSIDs[sid]; !alive && ent.registeredGen < scanGen {
				toRemove = append(toRemove, sid)
			}
		}
	}
	m.mu.Unlock()

	for _, sid := range toRemove {
		m.RemoveACPSession(ownerID, hostID, sid)
	}
}

func (m *hostObserverManager) clearACPHostLocked(ownerID, hostID int64) ([]*term.Session, *ssh.Client) {
	key := hostObserverKey{ownerID: ownerID, hostID: hostID}
	var sessions []*term.Session
	if hostMap := m.acpByHost[key]; hostMap != nil {
		for _, ent := range hostMap {
			if ent.sess != nil {
				sessions = append(sessions, ent.sess)
				if m.bySessID[ent.sess.ID] == ent.sess {
					delete(m.bySessID, ent.sess.ID)
					delete(m.sessOwner, ent.sess.ID)
				}
			}
		}
		delete(m.acpByHost, key)
	}
	var client *ssh.Client
	if m.acpClients != nil {
		client = m.acpClients[key]
		delete(m.acpClients, key)
	}
	return sessions, client
}

func (m *hostObserverManager) clearACPUserLocked(ownerID int64) ([]*term.Session, []*ssh.Client) {
	var sessions []*term.Session
	for k, hostMap := range m.acpByHost {
		if k.ownerID != ownerID {
			continue
		}
		for _, ent := range hostMap {
			if ent.sess != nil {
				sessions = append(sessions, ent.sess)
				if m.bySessID[ent.sess.ID] == ent.sess {
					delete(m.bySessID, ent.sess.ID)
					delete(m.sessOwner, ent.sess.ID)
				}
			}
		}
		delete(m.acpByHost, k)
	}
	var clients []*ssh.Client
	for k, c := range m.acpClients {
		if k.ownerID != ownerID {
			continue
		}
		if c != nil {
			clients = append(clients, c)
		}
		delete(m.acpClients, k)
	}
	return sessions, clients
}

func (s *Server) onCorraldAgyACPUpdated(refs []gw.HostUserRef, ev proto.AgyACPUpdatedEvent) {
	if s == nil || s.observer == nil || len(refs) == 0 || strings.TrimSpace(ev.SID) == "" {
		return
	}
	for _, ref := range refs {
		if ref.UserID <= 0 || ref.HostID <= 0 {
			continue
		}
		if ev.Removed || ev.Session == nil || ev.Session.Phase == proto.AgyACPPhaseClosed {
			s.observer.RemoveACPSession(ref.UserID, ref.HostID, ev.SID)
			continue
		}
		sess := s.observer.UpsertACPSession(ref.UserID, ref.HostID, "", *ev.Session, nil)
		if sess != nil && s.events != nil {
			s.events.WakeConvoForTmuxPermission(ref.UserID, ref.HostID, sess.ID, persistACP)
		}
	}
}

// acquireSSHClientForHost returns an active SSH client for (ownerID, hostID),
// preferring existingClient, a running terminal session, an observer client, or
// dialing on demand. The returned release func closes ONLY freshly dialed clients.
func (s *Server) acquireSSHClientForHost(ctx context.Context, ownerID, hostID int64, existing *ssh.Client) (*ssh.Client, func(), *store.Host, error) {
	h, err := s.store.Host(ctx, ownerID, hostID)
	if err != nil {
		return nil, nil, nil, err
	}
	if existing != nil {
		return existing, func() {}, h, nil
	}
	cfg := hostConfig(h)
	if s.terms != nil {
		for _, rs := range s.terms.Running(ownerID, hostID) {
			if baseHostConfig(rs.HostConfig) == cfg && rs.Client() != nil {
				return rs.Client(), func() {}, h, nil
			}
		}
	}
	if s.observer != nil {
		key := hostObserverKey{ownerID: ownerID, hostID: hostID}
		s.observer.mu.Lock()
		ob := s.observer.hosts[key]
		cachedACP := s.observer.acpClients[key]
		s.observer.mu.Unlock()
		if ob != nil {
			ob.mu.Lock()
			c := ob.ownClient
			ob.mu.Unlock()
			if c != nil {
				return c, func() {}, h, nil
			}
		}
		if cachedACP != nil {
			return cachedACP, func() {}, h, nil
		}
	}
	t, err := s.storedTarget(ctx, h)
	if err != nil {
		return nil, nil, h, err
	}
	dialed, err := sshx.Dial(ctx, s.guard, *t)
	if err != nil {
		return nil, nil, h, err
	}
	return dialed.Client, func() { _ = dialed.Client.Close() }, h, nil
}

// ensureACPSessionClient guarantees sess has a usable SSH client attached (for
// reading transcript_full.jsonl, files, git, turns, subagents, images).
func (s *Server) ensureACPSessionClient(ctx context.Context, sess *term.Session) *ssh.Client {
	if s == nil || sess == nil {
		return nil
	}
	if c := sess.Client(); c != nil {
		return c
	}
	h, err := s.store.Host(ctx, sess.OwnerID, sess.HostID)
	if err != nil {
		return nil
	}
	cfg := hostConfig(h)
	if s.terms != nil {
		for _, rs := range s.terms.Running(sess.OwnerID, sess.HostID) {
			if baseHostConfig(rs.HostConfig) == cfg && rs.Client() != nil {
				sess.SetClient(rs.Client())
				return rs.Client()
			}
		}
	}
	if s.observer != nil {
		key := hostObserverKey{ownerID: sess.OwnerID, hostID: sess.HostID}
		s.observer.mu.Lock()
		ob := s.observer.hosts[key]
		cached := s.observer.acpClients[key]
		s.observer.mu.Unlock()
		if ob != nil {
			ob.mu.Lock()
			c := ob.ownClient
			ob.mu.Unlock()
			if c != nil {
				sess.SetClient(c)
				return c
			}
		}
		if cached != nil {
			sess.SetClient(cached)
			return cached
		}
		t, err := s.storedTarget(ctx, h)
		if err != nil {
			return nil
		}
		dctx, cancel := context.WithTimeout(ctx, observerDialTimeout)
		dialed, derr := sshx.Dial(dctx, s.guard, *t)
		cancel()
		if derr != nil || dialed == nil || dialed.Client == nil {
			return nil
		}
		s.observer.mu.Lock()
		if s.observer.closed {
			s.observer.mu.Unlock()
			_ = dialed.Client.Close()
			return nil
		}
		if s.observer.acpClients == nil {
			s.observer.acpClients = make(map[hostObserverKey]*ssh.Client)
		}
		if prev := s.observer.acpClients[key]; prev != nil {
			s.observer.mu.Unlock()
			_ = dialed.Client.Close()
			sess.SetClient(prev)
			return prev
		}
		s.observer.acpClients[key] = dialed.Client
		s.observer.mu.Unlock()
		sess.SetClient(dialed.Client)
		return dialed.Client
	}
	return nil
}

type spawnACPResult struct {
	ObsSess     *term.Session
	SID         string
	InstanceID  string
	SockPath    string
	ResolvedDir string
}

// buildSpawnAgyACPWorkerCmd constructs the shell command that resolves `agy`,
// expands dir (and optionally creates a git worktree), strips mux env vars, and
// invokes `corrald agy-acp-worker --detach ...`.
func buildSpawnAgyACPWorkerCmd(target gw.AgyACPWorkerTarget, dir, resumeSID, label, model, effort, mode string, sandbox, worktree bool, worktreeBranch string) string {
	var b strings.Builder
	b.WriteString(agentExtraPathSh)
	b.WriteString("\nunset HERDR_ENV HERDR_PANE_ID HERDR_SOCKET_PATH HERDR_WORKSPACE_ID HERDR_TAB_ID TMUX TMUX_PANE\n")
	b.WriteString("agy_bin=$(command -v agy 2>/dev/null || true)\n")
	b.WriteString(`[ -n "$agy_bin" ] || { printf 'error=agy_not_found\ndetail=agy binary not found in PATH\n'; exit 1; }` + "\n")
	b.WriteString("raw_dir=" + sshx.QuoteShell(dir) + "\n")
	b.WriteString(`case "$raw_dir" in
  "~"|"") resolved_dir="$HOME" ;;
  "~/"*) resolved_dir="$HOME/${raw_dir#~/}" ;;
  /*) resolved_dir="$raw_dir" ;;
  *) printf 'error=bad_folder\ndetail=directory must be absolute or under ~/\n'; exit 1 ;;
esac
[ -d "$resolved_dir" ] || { printf 'error=dir_not_found\ndetail=directory does not exist\n'; exit 1; }
`)
	if worktree && resumeSID == "" {
		b.WriteString("wt_branch=" + sshx.QuoteShell(worktreeBranch) + "\n")
		b.WriteString(`git_root=$(git -C "$resolved_dir" rev-parse --show-toplevel 2>/dev/null || true)
[ -n "$git_root" ] || { printf 'error=not_git_repo\ndetail=worktree requires a git repository\n'; exit 1; }
wt_base="${git_root}/.worktrees"
mkdir -p "$wt_base"
if [ -n "$wt_branch" ]; then
  wt_name=$(printf '%s' "$wt_branch" | tr '/ ' '--')
  wt_dir="${wt_base}/${wt_name}"
  if git -C "$git_root" show-ref --verify --quiet "refs/heads/$wt_branch"; then
    git -C "$git_root" worktree add "$wt_dir" "$wt_branch" >/dev/null 2>&1 || { printf 'error=worktree_failed\ndetail=git worktree add failed\n'; exit 1; }
  else
    git -C "$git_root" worktree add -b "$wt_branch" "$wt_dir" >/dev/null 2>&1 || { printf 'error=worktree_failed\ndetail=git worktree add failed\n'; exit 1; }
  fi
else
  wt_name="acp-$(date +%s)-$$"
  wt_dir="${wt_base}/${wt_name}"
  git -C "$git_root" worktree add -b "$wt_name" "$wt_dir" >/dev/null 2>&1 || { printf 'error=worktree_failed\ndetail=git worktree add failed\n'; exit 1; }
fi
resolved_dir="$wt_dir"
`)
	}
	b.WriteString("printf 'resolved_dir=%s\\n' \"$resolved_dir\"\n")
	b.WriteString("exec " + sshx.QuoteShell(target.BinPath) + " agy-acp-worker --detach" +
		` --agy-bin "$agy_bin"` +
		" --home " + sshx.QuoteShell(target.HomeDir) +
		` --cwd "$resolved_dir"` +
		" --state-dir " + sshx.QuoteShell(target.StateDir) +
		" --sock-dir " + sshx.QuoteShell(target.SocketDir))
	if resumeSID != "" {
		b.WriteString(" --resume " + sshx.QuoteShell(resumeSID))
	}
	if model != "" {
		b.WriteString(" --model " + sshx.QuoteShell(model))
	}
	if mode != "" {
		b.WriteString(" --mode " + sshx.QuoteShell(uiModeToACP(mode)))
	}
	if effort != "" {
		b.WriteString(" --effort " + sshx.QuoteShell(effort))
	}
	if sandbox {
		b.WriteString(" --sandbox")
	}
	if label != "" {
		b.WriteString(" --label " + sshx.QuoteShell(label))
	}
	b.WriteString("\n")
	return "sh -c " + sshx.QuoteShell(b.String()) + " corral-acp-launch"
}

func (s *Server) spawnAgyACPWorkerRemote(
	ctx context.Context,
	ownerID, hostID int64,
	dir, resumeSID, label, model, effort, mode string,
	sandbox, worktree bool,
	worktreeBranch string,
	existingClient *ssh.Client,
) (*spawnACPResult, error) {
	if s.corrald == nil {
		return nil, &agyACPWorkerErr{Code: "corrald_not_running", Detail: "corrald helper daemon is not running"}
	}
	avail, reason := s.corrald.AgyACPReadiness(ownerID, hostID)
	if !avail {
		return nil, &agyACPWorkerErr{Code: reason, Detail: "corrald is not ready for Antigravity ACP"}
	}
	target, ok := s.corrald.AgyACPWorkerTargetForHost(ownerID, hostID)
	if !ok {
		return nil, &agyACPWorkerErr{Code: "corrald_not_running", Detail: "cannot resolve corrald paths on host"}
	}

	client, release, h, err := s.acquireSSHClientForHost(ctx, ownerID, hostID, existingClient)
	if err != nil {
		return nil, err
	}
	defer release()

	if target.HomeDir == "" {
		if homeRes, herr := sshx.Exec(ctx, client, `sh -c 'printf "%s\n" "$HOME"'`, 1024, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second}); herr == nil {
			target.HomeDir = strings.TrimSpace(string(homeRes.Out))
		}
	}

	cmd := buildSpawnAgyACPWorkerCmd(target, dir, resumeSID, label, model, effort, mode, sandbox, worktree, worktreeBranch)
	lctx, cancel := context.WithTimeout(ctx, acpWorkerLaunchTimeout)
	defer cancel()
	res, xerr := sshx.Exec(lctx, client, cmd, 16<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 3 * time.Second})
	kv := gw.ParseKeyValues(res.Out)
	if kv["result"] != "ok" {
		code := kv["error"]
		detail := kv["detail"]
		if code == "" && xerr != nil {
			code = "start_failed"
			detail = xerr.Error()
		}
		switch code {
		case "auth_required":
			return nil, errAgyACPAuthRequired
		case "presence_locked":
			return nil, errAgyACPPresenceLocked
		case "already_active":
			return nil, errAgyACPAlreadyActive
		case "session_not_found":
			return nil, errAgyACPSessionNotFound
		default:
			if code == "" {
				code = "start_failed"
			}
			return nil, &agyACPWorkerErr{Code: code, Detail: detail}
		}
	}

	sid := strings.TrimSpace(kv["sid"])
	inst := strings.TrimSpace(kv["instance"])
	sock := strings.TrimSpace(kv["sock"])
	resolvedDir := strings.TrimSpace(kv["resolved_dir"])
	if resolvedDir == "" {
		resolvedDir = dir
	}
	if sid == "" {
		return nil, &agyACPWorkerErr{Code: "start_failed", Detail: "worker returned empty session id"}
	}

	// Pull fresh snapshot via corrald so AgyACPBridge discovers and subscribes immediately.
	var snap proto.AgyACPSessionSnap
	gotSnap := false
	for i := 0; i < acpReconcileGetRetries; i++ {
		gctx, gcancel := context.WithTimeout(ctx, 3*time.Second)
		got, gerr := s.corrald.AgyACPGet(gctx, ownerID, hostID, sid)
		gcancel()
		if gerr == nil && got != nil {
			snap = *got
			gotSnap = true
			break
		}
		time.Sleep(acpReconcileGetRetryStep)
	}
	if !gotSnap {
		sb := proto.AgyACPSandboxDisabled
		if sandbox {
			sb = proto.AgyACPSandboxEnabled
		}
		snap = proto.AgyACPSessionSnap{
			SID:              sid,
			WorkerInstanceID: inst,
			CWD:              resolvedDir,
			Label:            label,
			Sandbox:          sb,
			Phase:            proto.AgyACPPhaseIdle,
			CurrentModelID:   model,
			CurrentModeID:    uiModeToACP(mode),
			ThoughtLevel:     effort,
			CreatedAtMs:      time.Now().UnixMilli(),
			UpdatedAtMs:      time.Now().UnixMilli(),
		}
	}

	var obsSess *term.Session
	if s.observer != nil {
		// Pass existingClient only if caller owns a long-lived client (not a temporary one we're about to release).
		obsSess = s.observer.UpsertACPSession(ownerID, hostID, h.Name, snap, existingClient)
	}
	return &spawnACPResult{
		ObsSess:     obsSess,
		SID:         sid,
		InstanceID:  inst,
		SockPath:    sock,
		ResolvedDir: resolvedDir,
	}, nil
}

func writeSpawnACPError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errAgyACPAuthRequired):
		writeError(w, http.StatusConflict, "agy_auth_required", "Antigravity CLI requires sign-in on this host")
	case errors.Is(err, errAgyACPPresenceLocked):
		writeError(w, http.StatusConflict, "presence_locked", "this Antigravity session is currently active in another process")
	case errors.Is(err, errAgyACPAlreadyActive):
		writeError(w, http.StatusConflict, "already_active", "this Antigravity session is already running in ACP mode")
	case errors.Is(err, errAgyACPSessionNotFound):
		writeError(w, http.StatusNotFound, "session_not_found", "Antigravity session not found on host")
	default:
		var werr *agyACPWorkerErr
		if errors.As(err, &werr) {
			if werr.Code == "corrald_not_running" || werr.Code == "corrald_outdated" || werr.Code == "corrald_needs_consent" {
				writeErrorExtra(w, http.StatusConflict, werr.Code, werr.Detail, map[string]any{"reason": werr.Code})
				return
			}
			writeErrorExtra(w, http.StatusUnprocessableEntity, "start_failed", "could not start Antigravity ACP session", map[string]any{"reason": werr.Code})
			return
		}
		writeError(w, http.StatusBadGateway, "host_error", "could not connect to host to start Antigravity ACP session")
	}
}

// POST /api/hosts/{id}/agents
// Starts a new Antigravity ACP session directly on a host even when zero
// herdr/tmux sessions are open.
func (s *Server) apiHostNewAgent(w http.ResponseWriter, r *http.Request) {
	h, ok := s.ownedHost(w, r)
	if !ok {
		return
	}
	var b struct {
		Dir            string `json:"dir"`
		Kind           string `json:"kind"`
		AgyTransport   string `json:"agy_transport"`
		Label          string `json:"label"`
		Resume         string `json:"resume"`
		Model          string `json:"model"`
		Effort         string `json:"effort"`
		Mode           string `json:"mode"`
		Sandbox        bool   `json:"sandbox"`
		Worktree       bool   `json:"worktree"`
		WorktreeBranch string `json:"worktree_branch"`
		Key            string `json:"key"`
	}
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON request body")
		return
	}
	if b.Kind != "agy" || strings.TrimSpace(b.AgyTransport) != persistACP {
		writeError(w, http.StatusConflict, "unsupported", "host-direct agent launch currently requires kind=agy with agy_transport=acp")
		return
	}
	dir, dirOK := agentDir(b.Dir)
	if !dirOK {
		writeErrorExtra(w, http.StatusBadRequest, "bad_folder", "a folder's full path (or one under ~/) is required", map[string]any{"reason": "format"})
		return
	}
	model := strings.TrimSpace(b.Model)
	if model != "" && (!agentModelOK("agy", model) || b.Resume != "") {
		writeError(w, http.StatusBadRequest, "invalid_model", "invalid model name")
		return
	}
	effort := strings.TrimSpace(b.Effort)
	if effort != "" && (!agentEffortOK("agy", effort) || b.Resume != "") {
		writeError(w, http.StatusBadRequest, "invalid_effort", "invalid effort level")
		return
	}
	mode := strings.TrimSpace(b.Mode)
	if mode != "" {
		normMode := uiModeToACP(mode)
		if !agentModeOK("agy", normMode) || b.Resume != "" {
			writeError(w, http.StatusBadRequest, "invalid_mode", "invalid execution mode")
			return
		}
		mode = normMode
	}
	if b.Resume != "" && !sessionUUID.MatchString(b.Resume) {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid resume session uuid")
		return
	}
	if b.Worktree && b.Resume != "" {
		writeError(w, http.StatusBadRequest, "bad_request", "worktree cannot be combined with resume")
		return
	}
	if !worktreeBranchOK(strings.TrimSpace(b.WorktreeBranch)) {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid worktree branch")
		return
	}
	label := strings.TrimSpace(b.Label)
	if len([]rune(label)) > maxAgentLabel {
		label = string([]rune(label)[:maxAgentLabel])
	}

	u := currentUser(r)
	spawned, err := s.spawnAgyACPWorkerRemote(r.Context(), u.ID, h.ID, dir, b.Resume, label, model, effort, mode, b.Sandbox, b.Worktree, strings.TrimSpace(b.WorktreeBranch), nil)
	if err != nil {
		writeSpawnACPError(w, err)
		return
	}
	sessID := ""
	if spawned.ObsSess != nil {
		sessID = spawned.ObsSess.ID
	} else {
		sessID = term.ObservedSessionID(term.ObservedIdentity{HostID: h.ID, MuxKind: persistACP, SessionID: spawned.SID})
	}
	s.audit(r, "agents.new", h.Name, map[string]any{
		"session":   sessID,
		"kind":      "agy",
		"transport": persistACP,
		"acp_sid":   spawned.SID,
		"outcome":   "ok",
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"session_id": sessID,
		"pane":       persistACP,
		"workspace":  persistACP,
		"acp_sid":    spawned.SID,
		"transport":  persistACP,
	})
}

func (s *Server) closeACPSessionHTTP(w http.ResponseWriter, r *http.Request, ownerID int64, sess *term.Session) {
	acpSID := ""
	if sess != nil && sess.IdentityTuple != nil {
		acpSID = strings.TrimSpace(sess.IdentityTuple.SessionID)
	}
	if acpSID == "" {
		writeError(w, http.StatusNotFound, "not_found", "no such session")
		return
	}
	if s.corrald != nil {
		cctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		_, _ = s.corrald.AgyACPClose(cctx, ownerID, sess.HostID, proto.AgyACPCloseParams{
			SID:         acpSID,
			ForceCancel: true,
		})
		cancel()
	}
	if s.observer != nil {
		s.observer.RemoveACPSession(ownerID, sess.HostID, acpSID)
	}
	s.newAgents.forgetSession(sess.ID)
	s.agentLaunchMeta.invalidateSession(sess.ID)
	s.audit(r, "session.close", sess.ID, map[string]any{"transport": persistACP, "acp_sid": acpSID})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// restartAgyACPAgent cleanly closes the running ACP worker and spawns a fresh
// `corrald agy-acp-worker --detach --resume <sid>` preserving cwd/model/mode/effort/sandbox/label.
func (s *Server) restartAgyACPAgent(ctx context.Context, w http.ResponseWriter, r *http.Request, sess *term.Session) {
	acpSID := ""
	if sess.IdentityTuple != nil {
		acpSID = strings.TrimSpace(sess.IdentityTuple.SessionID)
	}
	if acpSID == "" {
		writeError(w, http.StatusNotFound, "not_found", "no such ACP session")
		return
	}
	var snap proto.AgyACPSessionSnap
	if s.corrald != nil {
		if got, err := s.corrald.AgyACPGet(ctx, sess.OwnerID, sess.HostID, acpSID); err == nil && got != nil {
			snap = *got
		}
	}
	if snap.SID == "" && s.observer != nil {
		if cached, ok := s.observer.GetACPSnap(sess.OwnerID, sess.HostID, acpSID); ok {
			snap = cached
		}
	}
	if snap.CWD == "" {
		snap.CWD = "~"
	}

	if s.corrald != nil {
		if _, err := s.corrald.AgyACPClose(ctx, sess.OwnerID, sess.HostID, proto.AgyACPCloseParams{
			SID:         acpSID,
			ForceCancel: true,
		}); err != nil {
			writeError(w, http.StatusBadGateway, "restart_failed", "could not close running ACP worker before restart")
			return
		}
	}

	sandbox := snap.Sandbox == proto.AgyACPSandboxEnabled
	spawned, err := s.spawnAgyACPWorkerRemote(ctx, sess.OwnerID, sess.HostID, snap.CWD, acpSID, snap.Label, snap.CurrentModelID, snap.ThoughtLevel, snap.CurrentModeID, sandbox, false, "", sess.Client())
	if err != nil {
		writeSpawnACPError(w, err)
		return
	}
	s.audit(r, "agents.restart", sess.HostName, map[string]any{
		"session":   sess.ID,
		"kind":      "agy",
		"transport": persistACP,
		"acp_sid":   acpSID,
		"outcome":   "ok",
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"session":   acpSID,
		"pane":      persistACP,
		"transport": persistACP,
		"instance":  spawned.InstanceID,
	})
}

// POST /api/sessions/{id}/conversation/acp-retry-auth
func (s *Server) apiConversationACPRetryAuth(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.runningSession(w, r)
	if !ok {
		return
	}
	if sess.CurrentPersistence() != persistACP || sess.IdentityTuple == nil || strings.TrimSpace(sess.IdentityTuple.SessionID) == "" {
		writeError(w, http.StatusConflict, "unsupported", "session is not running in Antigravity ACP mode")
		return
	}
	if s.corrald == nil {
		writeError(w, http.StatusConflict, "corrald_not_running", "helper daemon is not running")
		return
	}
	acpSID := strings.TrimSpace(sess.IdentityTuple.SessionID)
	res, err := s.corrald.AgyACPRetryAuth(r.Context(), sess.OwnerID, sess.HostID, proto.AgyACPRetryAuthParams{SID: acpSID})
	if err != nil {
		writeError(w, http.StatusBadGateway, "host_error", "could not retry authentication on host")
		return
	}
	if s.observer != nil {
		if snap, gerr := s.corrald.AgyACPGet(r.Context(), sess.OwnerID, sess.HostID, acpSID); gerr == nil && snap != nil {
			s.observer.UpsertACPSession(sess.OwnerID, sess.HostID, sess.HostName, *snap, nil)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            res.OK,
		"auth_required": res.AuthRequired,
	})
}

// readConversationAgyACP serves GET /api/sessions/{id}/conversation for
// observed ACP sessions by combining the durable transcript_full.jsonl parser
// (`s.convos` + `convo.NewAgy()`) with live worker snapshot (`acp_live`,
// `acp_auth_required`, `acp_sandbox`) and structured permission requests.
func (s *Server) readConversationAgyACP(w http.ResponseWriter, r *http.Request, sess *term.Session, pane string, gen int64, rev int, older bool, look string) (*convoAnswer, bool) {
	ctx := r.Context()
	acpSID := ""
	if sess.IdentityTuple != nil {
		acpSID = strings.TrimSpace(sess.IdentityTuple.SessionID)
	}
	if acpSID == "" {
		return &convoAnswer{Reason: convoNoAgent, Entries: []convo.Entry{}}, true
	}

	var snap *proto.AgyACPSessionSnap
	if s.corrald != nil {
		gctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		got, err := s.corrald.AgyACPGet(gctx, sess.OwnerID, sess.HostID, acpSID)
		cancel()
		if err == nil && got != nil {
			snap = got
			if s.observer != nil {
				s.observer.UpsertACPSession(sess.OwnerID, sess.HostID, sess.HostName, *got, nil)
			}
		}
	}
	if snap == nil && s.observer != nil {
		if cached, ok := s.observer.GetACPSnap(sess.OwnerID, sess.HostID, acpSID); ok {
			snap = &cached
		}
	}
	if snap == nil {
		return &convoAnswer{Reason: convoNoAgent, Entries: []convo.Entry{}}, true
	}

	// Determine transcript_full.jsonl path from corrald's known remote home dir.
	homeDir := ""
	if s.corrald != nil {
		if tgt, ok := s.corrald.AgyACPWorkerTargetForHost(sess.OwnerID, sess.HostID); ok {
			homeDir = strings.TrimRight(strings.TrimSpace(tgt.HomeDir), "/")
		}
	}
	logPath := ""
	if homeDir != "" {
		logPath = homeDir + "/.gemini/antigravity-cli/brain/" + acpSID + "/.system_generated/logs/transcript_full.jsonl"
	}

	key := convoStateKey(sess, persistACP)
	st := s.convos.get(key)
	defer st.done()
	st.mu.Lock()
	defer st.mu.Unlock()

	startTicks, _ := strconv.ParseInt(snap.StartTicks, 10, 64)
	sandbox := snap.Sandbox
	if sandbox == "" {
		sandbox = proto.AgyACPSandboxUnknown
	}
	st.pane = persistACP
	st.bind = &convoBind{
		Pane:             persistACP,
		PID:              int64(snap.PID),
		Start:            startTicks,
		Session:          acpSID,
		Agent:            "agy",
		Title:            snap.Title,
		Transport:        persistACP,
		WorkerInstanceID: snap.WorkerInstanceID,
		Sandbox:          sandbox,
		started:          snap.CreatedAtMs,
		cwd:              snap.CWD,
	}
	if st.sid != acpSID || st.agent != "agy" || (logPath != "" && st.log != logPath) {
		st.adopt(acpSID, logPath, "agy", "")
	}
	if st.parser == nil {
		st.parser = convo.NewAgy()
		st.gen++
	}

	// Read durable transcript_full.jsonl incrementally when SSH client & path are available.
	more := false
	if logPath != "" && s.ensureACPSessionClient(ctx, sess) != nil {
		if older && st.older {
			_ = s.readOlderCtx(ctx, sess, st)
		}
		if m, rerr := s.readConvoWithCtx(ctx, sess, st, true); rerr == nil {
			more = m
		} else if !errors.Is(rerr, fs.ErrNotExist) {
			// Non-fatal: still return live ACP snapshot & pending permissions even if transcript read fails.
			more = false
		}
	}

	ans := convoAnswer{
		Available:       true,
		Gen:             st.gen,
		Rev:             st.parser.Rev(),
		Older:           st.older,
		OlderCut:        st.older && (st.parser.Trimmed() || st.from < 0),
		More:            more,
		Bind:            cloneConvoBind(st.bind),
		AcpAuthRequired: snap.AuthRequired,
		AcpSandbox:      sandbox,
		Entries:         []convo.Entry{},
	}
	if gen != st.gen {
		ans.Reset = true
		rev = 0
	}
	ans.Entries = st.parser.Since(rev)
	if ans.Entries == nil {
		ans.Entries = []convo.Entry{}
	}
	ans.Title = st.parser.Title()
	if ans.Title == "" {
		ans.Title = snap.Title
	}
	ans.Tasks = st.parser.Tasks()
	ans.Queued = st.parser.Queued()
	ans.Running = st.parser.Running()
	if ended := convo.EndedCmds(st.parser); len(ended) > 0 {
		ans.EndedCmds = ended
	}

	// Merge durable convo.Meta with authoritative live ACP model/mode/effort.
	meta := st.meta()
	if snap.CurrentModelID != "" {
		meta.Model = snap.CurrentModelID
	}
	if snap.CurrentModeID != "" {
		meta.Mode = acpModeToUI(snap.CurrentModeID)
	}
	if snap.ThoughtLevel != "" {
		meta.Effort = strings.ToLower(snap.ThoughtLevel)
	}
	if meta != (convo.Meta{}) {
		ans.Meta = &meta
	}

	// Attach AcpLive strictly while streaming or draining (never inserting temp rows into Entries).
	if snap.Live != nil && (snap.Live.Phase == proto.AgyACPPhaseStreaming || snap.Live.Phase == proto.AgyACPPhaseDraining) {
		liveCopy := *snap.Live
		ans.AcpLive = &liveCopy
	}

	// Attach structured permissions/elicitations from permHooks (seeding from
	// snap.PendingPermissions if the permission event hasn't landed yet so
	// POST /conversation/permission always authorizes the pending request).
	s.attachConversationPermission(sess, persistACP, st, &ans)
	if len(ans.PermissionRequests) == 0 && len(snap.PendingPermissions) > 0 {
		refs := []gw.HostUserRef{{UserID: sess.OwnerID, HostID: sess.HostID}}
		for _, p := range snap.PendingPermissions {
			var suggRaw json.RawMessage
			if len(p.PermissionSuggestions) > 0 {
				suggRaw, _ = json.Marshal(p.PermissionSuggestions)
			}
			s.onCorraldPermissionRequest(refs, proto.PermissionRequestInfo{
				ID:                    p.RequestID,
				AgentKind:             proto.PermissionAgentAgyACP,
				Kind:                  p.Kind,
				SessionID:             acpSID,
				ToolUseID:             p.ToolCallID,
				ToolName:              p.ToolName,
				ToolInput:             p.ToolInput,
				PermissionSuggestions: suggRaw,
				CreatedAtMs:           p.CreatedAtMs,
			})
		}
		s.attachConversationPermission(sess, persistACP, st, &ans)
	}

	if len(ans.PermissionRequests) > 0 {
		ans.AgentStatus = "waiting"
		ans.WaitingFor = "permission prompt"
	} else if snap.AuthRequired {
		ans.AgentStatus = "waiting"
		ans.WaitingFor = "sign in"
	} else if snap.Phase == proto.AgyACPPhaseStreaming || snap.Phase == proto.AgyACPPhaseDraining {
		ans.AgentStatus = "busy"
	} else {
		ans.AgentStatus = "idle"
	}
	if !st.grewAt.IsZero() {
		ans.QuietMs = max(0, time.Since(st.grewAt).Milliseconds())
	}
	return &ans, true
}

func randomUUIDv4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func imageMimeFromExt(p string) string {
	switch strings.ToLower(path.Ext(p)) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	default:
		return ""
	}
}

// buildACPPromptBlocks converts text (and any referenced uploaded image paths
// readable via SFTP <= 20 MiB) into ACP prompt content blocks.
func (s *Server) buildACPPromptBlocks(ctx context.Context, sess *term.Session, text string) []proto.AgyACPPromptBlock {
	blocks := []proto.AgyACPPromptBlock{{Type: "text", Text: text}}
	matches := acpImageRefRE.FindAllStringSubmatch(text, 8)
	if len(matches) == 0 || s == nil || sess == nil {
		return blocks
	}
	if s.ensureACPSessionClient(ctx, sess) == nil {
		return blocks
	}
	seen := make(map[string]struct{}, len(matches))
	_ = s.withSFTPPriority(ctx, sess, true, 5*time.Second, func(c *sftplite.Client) error {
		for _, m := range matches {
			imgPath := path.Clean(m[1])
			if _, dup := seen[imgPath]; dup {
				continue
			}
			seen[imgPath] = struct{}{}
			mime := imageMimeFromExt(imgPath)
			if mime == "" {
				continue
			}
			fi, err := c.Stat(imgPath)
			if err != nil || fi.IsDir() || fi.Size() <= 0 || fi.Size() > acpMaxImageAttachmentB {
				continue
			}
			data, err := c.ReadRange(imgPath, 0, int(fi.Size()))
			if err != nil || len(data) == 0 {
				continue
			}
			blocks = append(blocks, proto.AgyACPPromptBlock{
				Type:     "image",
				Data:     base64.StdEncoding.EncodeToString(data),
				MimeType: mime,
			})
		}
		return nil
	})
	return blocks
}

// convoPressAgyACP handles conversation actions (send, send_now, interrupt,
// mode, models, model, effort) for observed Antigravity ACP sessions, failing
// closed with 409 acp_no_terminal for terminal-only operations.
func (s *Server) convoPressAgyACP(w http.ResponseWriter, r *http.Request, what string, sess *term.Session, b convoPressBody, readErr error) {
	if readErr != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON request body")
		return
	}
	if b.Pane != "" && b.Pane != persistACP {
		writeError(w, http.StatusBadRequest, "bad_request", "bad pane")
		return
	}
	if sess.IdentityTuple == nil || strings.TrimSpace(sess.IdentityTuple.SessionID) == "" {
		writeError(w, http.StatusNotFound, "not_found", "ACP session id unavailable")
		return
	}
	acpSID := strings.TrimSpace(sess.IdentityTuple.SessionID)

	switch what {
	case "screen", "reply", "panel_screen", "panel", "box_draft", "close_dialog",
		"sent_missing", "sent_enter", "agy_dismiss_survey", "agy_trust",
		"skip_update", "suggestion", "card", "side", "command":
		writeACPNoTerminal(w)
		return
	}

	if s.corrald == nil {
		writeError(w, http.StatusConflict, "corrald_not_running", "helper daemon is not running")
		return
	}
	ctx := r.Context()

	switch what {
	case "send", "send_now":
		text, ok := sendText(b.Text)
		if !ok || strings.TrimSpace(text) == "" {
			writeError(w, http.StatusBadRequest, "bad_request", "message text is required")
			return
		}
		blocks := s.buildACPPromptBlocks(ctx, sess, text)
		res, err := s.corrald.AgyACPPrompt(ctx, sess.OwnerID, sess.HostID, proto.AgyACPPromptParams{
			SID:          acpSID,
			OperationID:  randomUUIDv4(),
			PromptBlocks: blocks,
		})
		if err != nil {
			writeError(w, http.StatusBadGateway, "host_error", "could not send message to Antigravity ACP")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      res.OK,
			"turn_id": res.TurnID,
			"steered": res.Steered,
		})

	case "interrupt":
		res, err := s.corrald.AgyACPCancel(ctx, sess.OwnerID, sess.HostID, proto.AgyACPCancelParams{
			SID: acpSID,
		})
		if err != nil {
			writeError(w, http.StatusBadGateway, "host_error", "could not cancel Antigravity ACP turn")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": res.OK})

	case "mode":
		mode := strings.TrimSpace(b.Mode)
		if mode == "" {
			writeError(w, http.StatusBadRequest, "bad_request", "mode is required")
			return
		}
		acpMode := uiModeToACP(mode)
		if acpMode != "default" && !agyStartupModes[acpMode] {
			writeError(w, http.StatusBadRequest, "bad_request", "unsupported mode")
			return
		}
		res, err := s.corrald.AgyACPSetMode(ctx, sess.OwnerID, sess.HostID, proto.AgyACPSetModeParams{
			SID:    acpSID,
			ModeID: acpMode,
		})
		if err != nil {
			writeError(w, http.StatusBadGateway, "host_error", "could not change mode on Antigravity ACP")
			return
		}
		uiMode := acpModeToUI(res.CurrentModeID)
		if uiMode == "" {
			uiMode = acpModeToUI(acpMode)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"mode":    uiMode,
			"pressed": true,
		})

	case "models":
		snap, err := s.corrald.AgyACPGet(ctx, sess.OwnerID, sess.HostID, acpSID)
		if err != nil || snap == nil {
			writeError(w, http.StatusBadGateway, "host_error", "could not list models from Antigravity ACP")
			return
		}
		efforts := make([]string, 0, len(snap.ThoughtLevels))
		for _, tl := range snap.ThoughtLevels {
			v := strings.ToLower(strings.TrimSpace(tl.Value))
			if v == "extra" {
				v = "xhigh"
			}
			if v != "" {
				efforts = append(efforts, v)
			}
		}
		opts := make([]modelOpt, 0, len(snap.AvailableModels))
		for _, m := range snap.AvailableModels {
			label := strings.TrimSpace(m.Name)
			if label == "" {
				label = m.ModelID
			}
			opts = append(opts, modelOpt{
				Label:   label,
				Slug:    m.ModelID,
				Desc:    m.Description,
				Current: m.ModelID == snap.CurrentModelID,
				Efforts: efforts,
			})
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"models":  opts,
			"efforts": efforts,
		})

	case "model":
		targetModel := strings.TrimSpace(b.Model)
		if targetModel == "" {
			writeError(w, http.StatusBadRequest, "bad_request", "model is required")
			return
		}
		// Allow matching by display Name or ModelID.
		if snap, err := s.corrald.AgyACPGet(ctx, sess.OwnerID, sess.HostID, acpSID); err == nil && snap != nil {
			for _, m := range snap.AvailableModels {
				if strings.EqualFold(m.ModelID, targetModel) || strings.EqualFold(m.Name, targetModel) {
					targetModel = m.ModelID
					break
				}
			}
		}
		res, err := s.corrald.AgyACPSetModel(ctx, sess.OwnerID, sess.HostID, proto.AgyACPSetModelParams{
			SID:     acpSID,
			ModelID: targetModel,
		})
		if err != nil {
			writeError(w, http.StatusBadGateway, "host_error", "could not switch model on Antigravity ACP")
			return
		}
		out := map[string]any{
			"ok":    true,
			"model": res.CurrentModelID,
		}
		if eff := strings.TrimSpace(b.Effort); eff != "" {
			if eres, eerr := s.corrald.AgyACPSetEffort(ctx, sess.OwnerID, sess.HostID, proto.AgyACPSetEffortParams{
				SID:    acpSID,
				Effort: eff,
			}); eerr == nil && eres != nil {
				out["effort"] = strings.ToLower(eres.ThoughtLevel)
			}
		}
		writeJSON(w, http.StatusOK, out)

	case "effort":
		eff := strings.TrimSpace(b.Effort)
		if eff == "" {
			writeError(w, http.StatusBadRequest, "bad_request", "effort is required")
			return
		}
		res, err := s.corrald.AgyACPSetEffort(ctx, sess.OwnerID, sess.HostID, proto.AgyACPSetEffortParams{
			SID:    acpSID,
			Effort: eff,
		})
		if err != nil {
			writeError(w, http.StatusBadGateway, "host_error", "could not change reasoning effort on Antigravity ACP")
			return
		}
		lvl := strings.ToLower(res.ThoughtLevel)
		if lvl == "extra" {
			lvl = "xhigh"
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":     true,
			"effort": lvl,
		})

	default:
		writeACPNoTerminal(w)
	}
}
