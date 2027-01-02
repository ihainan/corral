package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"path"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

const codexWatchSyncTimeout = 5 * time.Second

type codexWatchedPane struct {
	sessionID   string
	pane        string
	threadID    string
	codexHome   string
	launchToken string
	targetKey   string
}

type codexHostSyncState struct {
	dirty    bool
	running  bool
	hasSent  bool
	lastSent []proto.CodexWatchThread
}

// codexPermWatcher tracks Corral-known Codex conversation panes per
// (ownerID, hostID) and keeps corrald's Codex app-server bridge synchronized
// with only the threads Corral currently knows about. Updates per host scope
// are coalesced and sent strictly in order, skipping unchanged snapshots and
// retrying after send failures.
type codexPermWatcher struct {
	mu        sync.Mutex
	byHost    map[permScopeKey]map[string]codexWatchedPane // scope -> convoStateKey -> entry
	syncState map[permScopeKey]*codexHostSyncState
	syncFn    func(ctx context.Context, ownerID, hostID int64, threads []proto.CodexWatchThread) error // test hook
}

func codexHomeFromLogPath(logPath string) string {
	logPath = strings.TrimSpace(logPath)
	if logPath == "" || !strings.HasPrefix(logPath, "/") {
		return ""
	}
	// <home>/sessions/<year>/<month>/<day>/rollout-....jsonl
	s := path.Dir(path.Dir(path.Dir(path.Dir(logPath))))
	if path.Base(s) != "sessions" {
		return ""
	}
	home := path.Dir(s)
	if home == "" || home == "/" || home == "." {
		return ""
	}
	return home
}

func buildCodexLaunchTarget(pctx permSessionCtx) (permLaunchTarget, bool) {
	if pctx.OwnerID <= 0 || pctx.HostID <= 0 || pctx.WebSessionID == "" {
		return permLaunchTarget{}, false
	}
	if pctx.Persistence == store.PersistHerdr {
		if pctx.HerdrSocket == "" || pctx.Pane == "" || !herdrPaneID.MatchString(pctx.Pane) {
			return permLaunchTarget{}, false
		}
		return permLaunchTarget{
			OwnerID:        pctx.OwnerID,
			HostID:         pctx.HostID,
			HerdrSocket:    pctx.HerdrSocket,
			HerdrWorkspace: pctx.HerdrWorkspace,
			Pane:           pctx.Pane,
			WebSessionID:   pctx.WebSessionID,
		}, true
	}
	if pctx.Persistence == "tmux" {
		if pctx.TmuxSessionID == "" && pctx.TmuxSession == "" {
			return permLaunchTarget{}, false
		}
		// Never mint a panelless wildcard Codex launch token for tmux.
		if pctx.Pane == "" || !tmuxPaneID.MatchString(pctx.Pane) {
			return permLaunchTarget{}, false
		}
		return permLaunchTarget{
			OwnerID:       pctx.OwnerID,
			HostID:        pctx.HostID,
			TmuxSocket:    pctx.TmuxSocket,
			TmuxSessionID: pctx.TmuxSessionID,
			TmuxSession:   pctx.TmuxSession,
			TmuxPane:      pctx.Pane,
			WebSessionID:  pctx.WebSessionID,
		}, true
	}
	return permLaunchTarget{}, false
}

func (w *codexPermWatcher) snapshotLocked(scope permScopeKey) []proto.CodexWatchThread {
	panes := w.byHost[scope]
	if len(panes) == 0 {
		return nil
	}
	keys := make([]string, 0, len(panes))
	for k := range panes {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	seen := make(map[string]proto.CodexWatchThread, len(panes))
	for _, pk := range keys {
		entry := panes[pk]
		k := entry.codexHome + "\x00" + entry.threadID
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = proto.CodexWatchThread{
			ThreadID:    entry.threadID,
			LaunchToken: entry.launchToken,
			CodexHome:   entry.codexHome,
		}
	}
	out := make([]proto.CodexWatchThread, 0, len(seen))
	for _, t := range seen {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CodexHome != out[j].CodexHome {
			return out[i].CodexHome < out[j].CodexHome
		}
		if out[i].ThreadID != out[j].ThreadID {
			return out[i].ThreadID < out[j].ThreadID
		}
		return out[i].LaunchToken < out[j].LaunchToken
	})
	return out
}

func codexWatchSlicesEqual(a, b []proto.CodexWatchThread) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (w *codexPermWatcher) scheduleSyncLocked(s *Server, scope permScopeKey, force bool) {
	if s == nil {
		return
	}
	if w.syncState == nil {
		w.syncState = make(map[permScopeKey]*codexHostSyncState)
	}
	st := w.syncState[scope]
	if st == nil {
		st = &codexHostSyncState{}
		w.syncState[scope] = st
	}
	if force {
		st.hasSent = false
		st.lastSent = nil
	}
	desired := w.snapshotLocked(scope)
	if !force && st.hasSent && !st.dirty && codexWatchSlicesEqual(desired, st.lastSent) {
		return
	}
	st.dirty = true
	if st.running {
		return
	}
	st.running = true
	go w.runScopeSync(s, scope)
}

func (w *codexPermWatcher) runScopeSync(s *Server, scope permScopeKey) {
	for {
		w.mu.Lock()
		st := w.syncState[scope]
		if st == nil || !st.dirty {
			if st != nil {
				st.running = false
			}
			w.mu.Unlock()
			return
		}
		threads := w.snapshotLocked(scope)
		if st.hasSent && codexWatchSlicesEqual(threads, st.lastSent) {
			st.dirty = false
			st.running = false
			if len(threads) == 0 && len(w.byHost[scope]) == 0 {
				delete(w.syncState, scope)
			}
			w.mu.Unlock()
			return
		}
		st.dirty = false
		customFn := w.syncFn
		w.mu.Unlock()

		var err error
		if customFn != nil {
			ctx, cancel := context.WithTimeout(context.Background(), codexWatchSyncTimeout)
			err = customFn(ctx, scope.ownerID, scope.hostID, threads)
			cancel()
		} else if mgr := s.CorraldManager(); mgr == nil || !mgr.SupportsCodexAppServer(scope.ownerID, scope.hostID) {
			err = gw.ErrNotConnected
		} else {
			ctx, cancel := context.WithTimeout(context.Background(), codexWatchSyncTimeout)
			_, err = mgr.CodexWatchThreads(ctx, scope.ownerID, scope.hostID, threads)
			cancel()
		}

		w.mu.Lock()
		st = w.syncState[scope]
		if st == nil {
			w.mu.Unlock()
			return
		}
		if err == nil {
			st.lastSent = threads
			st.hasSent = true
			if !st.dirty {
				st.running = false
				if len(threads) == 0 && len(w.byHost[scope]) == 0 {
					delete(w.syncState, scope)
				}
				w.mu.Unlock()
				return
			}
		} else {
			// Leave hasSent=false so the next observe or reconnect resync retries.
			st.hasSent = false
			st.lastSent = nil
			if !st.dirty {
				st.running = false
				if len(w.byHost[scope]) == 0 {
					delete(w.syncState, scope)
				}
				w.mu.Unlock()
				return
			}
		}
		w.mu.Unlock()
	}
}

// observeCodexConversation registers or updates the Codex thread for a
// Corral-known conversation pane when its host's corrald advertises
// codex_app_server, or removes it when the pane is no longer a bound Codex
// conversation.
func (s *Server) observeCodexConversation(sess *term.Session, pane string, st *convoState) {
	if s == nil || sess == nil || st == nil || st.sub {
		return
	}
	scope := permScopeKey{ownerID: sess.OwnerID, hostID: sess.HostID}
	if scope.ownerID <= 0 || scope.hostID <= 0 {
		return
	}
	paneKey := convoStateKey(sess, pane)
	agent := st.agent
	if agent == "" && st.bind != nil {
		agent = st.bind.Agent
	}
	sid := strings.ToLower(strings.TrimSpace(st.sid))
	if sid == "" && st.bind != nil {
		sid = strings.ToLower(strings.TrimSpace(st.bind.Session))
	}
	active := agent == proto.PermissionAgentCodex &&
		st.reason == "" &&
		convoUUID.MatchString(sid) &&
		sid != convoNoSession

	if !active {
		s.codexPerms.forgetPaneKey(s, scope.ownerID, scope.hostID, paneKey)
		return
	}

	s.codexPerms.mu.Lock()
	hasCustom := s.codexPerms.syncFn != nil
	s.codexPerms.mu.Unlock()
	if !hasCustom {
		mgr := s.CorraldManager()
		if mgr == nil || !mgr.SupportsCodexAppServer(scope.ownerID, scope.hostID) {
			return
		}
	}

	pctx := s.permSessionCtxWith(sess, pane, st)
	target, ok := buildCodexLaunchTarget(pctx)
	if !ok {
		s.codexPerms.forgetPaneKey(s, scope.ownerID, scope.hostID, paneKey)
		return
	}
	targetKey := permLaunchTargetKey(target) + "\x00" + target.WebSessionID
	codexHome := codexHomeFromLogPath(st.log)

	s.codexPerms.mu.Lock()
	if panes := s.codexPerms.byHost[scope]; panes != nil {
		if prev, exists := panes[paneKey]; exists &&
			prev.threadID == sid &&
			prev.codexHome == codexHome &&
			prev.targetKey == targetKey &&
			prev.launchToken != "" {
			// If a previous send failed (hasSent == false), retry now!
			sst := s.codexPerms.syncState[scope]
			if sst == nil || !sst.hasSent {
				s.codexPerms.scheduleSyncLocked(s, scope, false)
			}
			s.codexPerms.mu.Unlock()
			return
		}
	}
	s.codexPerms.mu.Unlock()

	tok, err := s.permHooks.mintLaunchToken(target)
	if err != nil {
		return
	}

	s.codexPerms.mu.Lock()
	if s.codexPerms.byHost == nil {
		s.codexPerms.byHost = make(map[permScopeKey]map[string]codexWatchedPane)
	}
	panes := s.codexPerms.byHost[scope]
	if panes == nil {
		panes = make(map[string]codexWatchedPane)
		s.codexPerms.byHost[scope] = panes
	}
	panes[paneKey] = codexWatchedPane{
		sessionID:   sess.ID,
		pane:        pane,
		threadID:    sid,
		codexHome:   codexHome,
		launchToken: tok,
		targetKey:   targetKey,
	}
	s.codexPerms.scheduleSyncLocked(s, scope, false)
	s.codexPerms.mu.Unlock()
}

func (w *codexPermWatcher) forgetPaneKey(s *Server, ownerID, hostID int64, paneKey string) {
	if w == nil || ownerID <= 0 || hostID <= 0 || paneKey == "" {
		return
	}
	scope := permScopeKey{ownerID: ownerID, hostID: hostID}
	w.mu.Lock()
	defer w.mu.Unlock()
	panes := w.byHost[scope]
	if panes == nil {
		return
	}
	if _, existed := panes[paneKey]; !existed {
		return
	}
	delete(panes, paneKey)
	if len(panes) == 0 {
		delete(w.byHost, scope)
	}
	w.scheduleSyncLocked(s, scope, false)
}

func (w *codexPermWatcher) forgetSessionPane(s *Server, sessID, paneID string) {
	if w == nil || sessID == "" || paneID == "" {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for scope, panes := range w.byHost {
		changed := false
		for k, entry := range panes {
			if entry.sessionID == sessID && (entry.pane == paneID || k == sessID+"\x00"+paneID) {
				delete(panes, k)
				changed = true
			}
		}
		if changed {
			if len(panes) == 0 {
				delete(w.byHost, scope)
			}
			w.scheduleSyncLocked(s, scope, false)
		}
	}
}

func (w *codexPermWatcher) forgetSession(s *Server, sessID string) {
	if w == nil || sessID == "" {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for scope, panes := range w.byHost {
		changed := false
		for k, entry := range panes {
			if entry.sessionID == sessID {
				delete(panes, k)
				changed = true
			}
		}
		if changed {
			if len(panes) == 0 {
				delete(w.byHost, scope)
			}
			w.scheduleSyncLocked(s, scope, false)
		}
	}
}

func (w *codexPermWatcher) onHostDisconnected(ownerID, hostID int64) {
	if w == nil || ownerID <= 0 || hostID <= 0 {
		return
	}
	scope := permScopeKey{ownerID: ownerID, hostID: hostID}
	w.mu.Lock()
	defer w.mu.Unlock()
	if st := w.syncState[scope]; st != nil {
		st.hasSent = false
		st.lastSent = nil
		if !st.running && len(w.byHost[scope]) == 0 {
			delete(w.syncState, scope)
		}
	}
}

func (w *codexPermWatcher) forgetHost(ownerID, hostID int64) {
	if w == nil || ownerID <= 0 || hostID <= 0 {
		return
	}
	scope := permScopeKey{ownerID: ownerID, hostID: hostID}
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.byHost, scope)
	if st := w.syncState[scope]; st != nil {
		st.dirty = false
		st.hasSent = false
		st.lastSent = nil
		if !st.running {
			delete(w.syncState, scope)
		}
	}
}

func (w *codexPermWatcher) forgetUser(s *Server, ownerID int64) {
	if w == nil || ownerID <= 0 {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for scope := range w.byHost {
		if scope.ownerID == ownerID {
			delete(w.byHost, scope)
			w.scheduleSyncLocked(s, scope, false)
		}
	}
}

func (w *codexPermWatcher) resyncRefs(s *Server, refs []gw.HostUserRef) {
	if w == nil || s == nil || len(refs) == 0 {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, ref := range refs {
		if ref.UserID <= 0 || ref.HostID <= 0 {
			continue
		}
		scope := permScopeKey{ownerID: ref.UserID, hostID: ref.HostID}
		if len(w.snapshotLocked(scope)) > 0 {
			w.scheduleSyncLocked(s, scope, true)
		} else if st := w.syncState[scope]; st != nil {
			st.hasSent = false
			st.lastSent = nil
		}
	}
}

// formatCodexPermissionDecision validates the user's answer for a Codex
// app-server approval, question, permissions, or elicitation request and builds
// the PermissionDecideParams forwarded to corrald.
func formatCodexPermissionDecision(req proto.PermissionRequestInfo, b permissionAnswerBody) (proto.PermissionDecideParams, error) {
	behavior := strings.TrimSpace(b.Behavior)
	if strings.TrimSpace(b.Message) != "" {
		return proto.PermissionDecideParams{}, fmt.Errorf("message is not supported for codex requests")
	}

	switch req.ToolName {
	case proto.CodexToolCommand:
		if len(b.Answers) > 0 || len(b.FormValues) > 0 {
			return proto.PermissionDecideParams{}, fmt.Errorf("answers and form_values are not allowed for command approval")
		}
		if !isCodexDecisionBehavior(behavior) {
			return proto.PermissionDecideParams{}, fmt.Errorf("behavior must be allow, allow_session, deny, or cancel")
		}
		var in struct {
			AvailableDecisions []string `json:"available_decisions"`
		}
		var recognized []string
		if len(req.ToolInput) > 0 && json.Unmarshal(req.ToolInput, &in) == nil {
			for _, d := range in.AvailableDecisions {
				switch d {
				case "accept", "acceptForSession", "decline", "cancel":
					recognized = append(recognized, d)
				}
			}
		}
		if len(recognized) == 0 {
			// When available_decisions is empty or unparseable, only cancel is allowed.
			if behavior != proto.PermissionBehaviorCancel {
				return proto.PermissionDecideParams{}, fmt.Errorf("choice %q is not available for this command approval", behavior)
			}
		} else {
			want := codexBehaviorWireDecision(behavior)
			allowed := false
			for _, d := range recognized {
				if d == want {
					allowed = true
					break
				}
			}
			if !allowed {
				return proto.PermissionDecideParams{}, fmt.Errorf("choice %q is not available for this command approval", behavior)
			}
		}
		return proto.PermissionDecideParams{
			ID:       req.ID,
			Behavior: behavior,
		}, nil

	case proto.CodexToolFileChange:
		if len(b.Answers) > 0 || len(b.FormValues) > 0 {
			return proto.PermissionDecideParams{}, fmt.Errorf("answers and form_values are not allowed for file change approval")
		}
		if !isCodexDecisionBehavior(behavior) {
			return proto.PermissionDecideParams{}, fmt.Errorf("behavior must be allow, allow_session, deny, or cancel")
		}
		if codexFileChangeDiffOmitted(req.ToolInput) && (behavior == proto.PermissionBehaviorAllow || behavior == proto.PermissionBehaviorAllowSession) {
			return proto.PermissionDecideParams{}, fmt.Errorf("cannot approve file change whose diffs were omitted; review in terminal or deny/cancel")
		}
		return proto.PermissionDecideParams{
			ID:       req.ID,
			Behavior: behavior,
		}, nil

	case proto.CodexToolPermissions:
		if len(b.Answers) > 0 || len(b.FormValues) > 0 {
			return proto.PermissionDecideParams{}, fmt.Errorf("answers and form_values are not allowed for permissions approval")
		}
		if !isCodexDecisionBehavior(behavior) {
			return proto.PermissionDecideParams{}, fmt.Errorf("behavior must be allow, allow_session, deny, or cancel")
		}
		return proto.PermissionDecideParams{
			ID:       req.ID,
			Behavior: behavior,
		}, nil

	case proto.CodexToolQuestion:
		if len(b.FormValues) > 0 {
			return proto.PermissionDecideParams{}, fmt.Errorf("form_values is not allowed for codex questions")
		}
		switch behavior {
		case proto.PermissionBehaviorDeny, proto.PermissionBehaviorCancel:
			if len(b.Answers) > 0 {
				return proto.PermissionDecideParams{}, fmt.Errorf("answers are not allowed when behavior is %s", behavior)
			}
			return proto.PermissionDecideParams{
				ID:       req.ID,
				Behavior: behavior,
			}, nil
		case proto.PermissionBehaviorAllow:
			return formatCodexQuestionAnswers(req, b.Answers)
		default:
			return proto.PermissionDecideParams{}, fmt.Errorf("behavior must be allow, deny, or cancel")
		}

	case proto.CodexToolElicitation:
		if len(b.Answers) > 0 {
			return proto.PermissionDecideParams{}, fmt.Errorf("answers is not allowed for codex elicitation")
		}
		switch behavior {
		case proto.PermissionBehaviorDeny, proto.PermissionBehaviorCancel:
			if len(b.FormValues) > 0 {
				return proto.PermissionDecideParams{}, fmt.Errorf("form_values are not allowed when behavior is %s", behavior)
			}
			return proto.PermissionDecideParams{
				ID:       req.ID,
				Behavior: behavior,
			}, nil
		case proto.PermissionBehaviorAllow:
			return formatCodexElicitationAnswers(req, b.FormValues)
		default:
			return proto.PermissionDecideParams{}, fmt.Errorf("behavior must be allow, deny, or cancel")
		}

	default:
		return proto.PermissionDecideParams{}, fmt.Errorf("unsupported codex permission tool %q", req.ToolName)
	}
}

func isCodexDecisionBehavior(behavior string) bool {
	switch behavior {
	case proto.PermissionBehaviorAllow,
		proto.PermissionBehaviorAllowSession,
		proto.PermissionBehaviorDeny,
		proto.PermissionBehaviorCancel:
		return true
	default:
		return false
	}
}

func codexFileChangeDiffOmitted(toolInput json.RawMessage) bool {
	if len(toolInput) == 0 {
		return false
	}
	var payload struct {
		DiffOmitted bool `json:"diff_omitted"`
	}
	if err := json.Unmarshal(toolInput, &payload); err != nil {
		return false
	}
	return payload.DiffOmitted
}

func codexBehaviorWireDecision(behavior string) string {
	switch behavior {
	case proto.PermissionBehaviorAllow:
		return "accept"
	case proto.PermissionBehaviorAllowSession:
		return "acceptForSession"
	case proto.PermissionBehaviorDeny:
		return "decline"
	case proto.PermissionBehaviorCancel:
		return "cancel"
	default:
		return ""
	}
}

func formatCodexQuestionAnswers(req proto.PermissionRequestInfo, answers []permissionQuestionAnswer) (proto.PermissionDecideParams, error) {
	var in struct {
		Questions []struct {
			ID       string `json:"id"`
			Question string `json:"question"`
			IsOther  bool   `json:"is_other"`
			IsSecret bool   `json:"is_secret"`
			Options  []struct {
				Label string `json:"label"`
			} `json:"options"`
		} `json:"questions"`
	}
	if err := json.Unmarshal(req.ToolInput, &in); err != nil || len(in.Questions) == 0 {
		return proto.PermissionDecideParams{}, fmt.Errorf("invalid codex question payload")
	}
	if len(answers) != len(in.Questions) {
		return proto.PermissionDecideParams{}, fmt.Errorf("expected %d answers, got %d", len(in.Questions), len(answers))
	}

	qByID := make(map[string]int, len(in.Questions))
	qTextCount := make(map[string]int, len(in.Questions))
	qByText := make(map[string]int, len(in.Questions))
	for i, q := range in.Questions {
		qid := strings.TrimSpace(q.ID)
		if qid == "" {
			return proto.PermissionDecideParams{}, fmt.Errorf("question is missing id")
		}
		if _, dup := qByID[qid]; dup {
			return proto.PermissionDecideParams{}, fmt.Errorf("duplicate question id %q", qid)
		}
		qByID[qid] = i
		qTextCount[q.Question]++
		qByText[q.Question] = i
	}

	seenIdx := make([]bool, len(in.Questions))
	formatted := make(map[string]map[string][]string, len(in.Questions))
	for _, ans := range answers {
		var (
			idx int
			ok  bool
		)
		if qid := strings.TrimSpace(ans.QuestionID); qid != "" {
			idx, ok = qByID[qid]
			if !ok {
				return proto.PermissionDecideParams{}, fmt.Errorf("unknown question_id %q", qid)
			}
			if ans.Index != nil && *ans.Index != idx {
				return proto.PermissionDecideParams{}, fmt.Errorf("question_id %q does not match index %d", qid, *ans.Index)
			}
			if ans.Question != "" && ans.Question != in.Questions[idx].Question {
				return proto.PermissionDecideParams{}, fmt.Errorf("question text does not match question_id %q", qid)
			}
		} else if ans.Index != nil {
			idx = *ans.Index
			if idx < 0 || idx >= len(in.Questions) {
				return proto.PermissionDecideParams{}, fmt.Errorf("invalid question index %d", idx)
			}
			if ans.Question != "" && ans.Question != in.Questions[idx].Question {
				return proto.PermissionDecideParams{}, fmt.Errorf("question text does not match index %d", idx)
			}
		} else if ans.Question != "" {
			if qTextCount[ans.Question] != 1 {
				return proto.PermissionDecideParams{}, fmt.Errorf("unknown or ambiguous question text")
			}
			idx = qByText[ans.Question]
		} else {
			return proto.PermissionDecideParams{}, fmt.Errorf("answer is missing question identifier")
		}

		if seenIdx[idx] {
			return proto.PermissionDecideParams{}, fmt.Errorf("duplicate answer for question %q", in.Questions[idx].ID)
		}
		seenIdx[idx] = true

		q := in.Questions[idx]
		qid := strings.TrimSpace(q.ID)

		if !utf8.ValidString(ans.Text) {
			return proto.PermissionDecideParams{}, fmt.Errorf("invalid text encoding")
		}
		custom := strings.TrimSpace(ans.Text)
		if utf8.RuneCountInString(custom) > maxPermAnswerText {
			return proto.PermissionDecideParams{}, fmt.Errorf("answer text too long")
		}

		hasText := custom != ""
		hasSelected := len(ans.Selected) > 0
		if hasText && hasSelected {
			return proto.PermissionDecideParams{}, fmt.Errorf("answer cannot include both selected option and custom text")
		}
		if !hasText && !hasSelected {
			return proto.PermissionDecideParams{}, fmt.Errorf("question requires a choice or custom answer")
		}

		var vals []string
		if hasText {
			allowFreeText := q.IsOther || q.IsSecret || len(q.Options) == 0
			if !allowFreeText {
				return proto.PermissionDecideParams{}, fmt.Errorf("custom text is not allowed for question %q", qid)
			}
			vals = []string{custom}
		} else {
			if len(ans.Selected) != 1 {
				return proto.PermissionDecideParams{}, fmt.Errorf("question %q accepts exactly one selected option", qid)
			}
			if len(q.Options) == 0 {
				return proto.PermissionDecideParams{}, fmt.Errorf("question %q has no selectable options", qid)
			}
			sel := ans.Selected[0]
			if !utf8.ValidString(sel) {
				return proto.PermissionDecideParams{}, fmt.Errorf("invalid option encoding")
			}
			if utf8.RuneCountInString(sel) > maxPermAnswerText {
				return proto.PermissionDecideParams{}, fmt.Errorf("answer text too long")
			}
			matched := ""
			for _, opt := range q.Options {
				if opt.Label == sel {
					matched = opt.Label
					break
				}
			}
			if matched == "" {
				return proto.PermissionDecideParams{}, fmt.Errorf("selected option is not valid for question %q", qid)
			}
			vals = []string{matched}
		}
		formatted[qid] = map[string][]string{"answers": vals}
	}

	if len(formatted) != len(in.Questions) {
		return proto.PermissionDecideParams{}, fmt.Errorf("missing answer for question")
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(map[string]any{"answers": formatted}); err != nil {
		return proto.PermissionDecideParams{}, err
	}
	return proto.PermissionDecideParams{
		ID:           req.ID,
		Behavior:     proto.PermissionBehaviorAllow,
		UpdatedInput: json.RawMessage(bytes.TrimRight(buf.Bytes(), "\n")),
	}, nil
}

func formatCodexElicitationAnswers(req proto.PermissionRequestInfo, formValues map[string]any) (proto.PermissionDecideParams, error) {
	var in struct {
		Simple  bool `json:"simple"`
		Complex bool `json:"complex"`
		Fields  []struct {
			Name     string   `json:"name"`
			Type     string   `json:"type"`
			Required bool     `json:"required"`
			Minimum  *float64 `json:"minimum"`
			Maximum  *float64 `json:"maximum"`
			Options  []struct {
				Value string `json:"value"`
			} `json:"options"`
		} `json:"fields"`
	}
	if err := json.Unmarshal(req.ToolInput, &in); err != nil {
		return proto.PermissionDecideParams{}, fmt.Errorf("invalid codex elicitation payload")
	}
	if !in.Simple || in.Complex {
		return proto.PermissionDecideParams{}, fmt.Errorf("complex elicitation must be handled in terminal")
	}
	if formValues == nil {
		formValues = map[string]any{}
	}
	knownFields := make(map[string]struct{}, len(in.Fields))
	for _, f := range in.Fields {
		knownFields[f.Name] = struct{}{}
	}
	for k := range formValues {
		if _, ok := knownFields[k]; !ok {
			return proto.PermissionDecideParams{}, fmt.Errorf("unknown field %q", k)
		}
	}

	content := make(map[string]any, len(in.Fields))
	for _, f := range in.Fields {
		val, exists := formValues[f.Name]
		if !exists {
			if f.Required {
				return proto.PermissionDecideParams{}, fmt.Errorf("missing required field %q", f.Name)
			}
			continue
		}
		if val == nil {
			return proto.PermissionDecideParams{}, fmt.Errorf("field %q cannot be null", f.Name)
		}
		switch f.Type {
		case "string":
			s, ok := val.(string)
			if !ok || !utf8.ValidString(s) {
				return proto.PermissionDecideParams{}, fmt.Errorf("field %q must be a valid string", f.Name)
			}
			if utf8.RuneCountInString(s) > maxPermAnswerText {
				return proto.PermissionDecideParams{}, fmt.Errorf("field %q is too long", f.Name)
			}
			if f.Required && strings.TrimSpace(s) == "" {
				return proto.PermissionDecideParams{}, fmt.Errorf("field %q is required", f.Name)
			}
			content[f.Name] = s
		case "enum":
			s, ok := val.(string)
			if !ok || !utf8.ValidString(s) {
				return proto.PermissionDecideParams{}, fmt.Errorf("field %q must be a string", f.Name)
			}
			if utf8.RuneCountInString(s) > maxPermAnswerText {
				return proto.PermissionDecideParams{}, fmt.Errorf("field %q is too long", f.Name)
			}
			valid := false
			for _, o := range f.Options {
				if o.Value == s {
					valid = true
					break
				}
			}
			if !valid {
				return proto.PermissionDecideParams{}, fmt.Errorf("field %q has an invalid option", f.Name)
			}
			content[f.Name] = s
		case "boolean":
			bv, ok := val.(bool)
			if !ok {
				return proto.PermissionDecideParams{}, fmt.Errorf("field %q must be a boolean", f.Name)
			}
			content[f.Name] = bv
		case "number":
			nv, ok := parseCodexFormFloat(val)
			if !ok || math.IsNaN(nv) || math.IsInf(nv, 0) {
				return proto.PermissionDecideParams{}, fmt.Errorf("field %q must be a number", f.Name)
			}
			if f.Minimum != nil && nv < *f.Minimum {
				return proto.PermissionDecideParams{}, fmt.Errorf("field %q is below minimum", f.Name)
			}
			if f.Maximum != nil && nv > *f.Maximum {
				return proto.PermissionDecideParams{}, fmt.Errorf("field %q is above maximum", f.Name)
			}
			content[f.Name] = nv
		case "integer":
			iv, rat, ok := parseCodexFormInt64(val)
			if !ok {
				return proto.PermissionDecideParams{}, fmt.Errorf("field %q must be an integer", f.Name)
			}
			if f.Minimum != nil {
				if minR := new(big.Rat).SetFloat64(*f.Minimum); minR != nil && rat.Cmp(minR) < 0 {
					return proto.PermissionDecideParams{}, fmt.Errorf("field %q is below minimum", f.Name)
				}
			}
			if f.Maximum != nil {
				if maxR := new(big.Rat).SetFloat64(*f.Maximum); maxR != nil && rat.Cmp(maxR) > 0 {
					return proto.PermissionDecideParams{}, fmt.Errorf("field %q is above maximum", f.Name)
				}
			}
			content[f.Name] = iv
		default:
			return proto.PermissionDecideParams{}, fmt.Errorf("unsupported field type %q", f.Type)
		}
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(map[string]any{"content": content}); err != nil {
		return proto.PermissionDecideParams{}, err
	}
	return proto.PermissionDecideParams{
		ID:           req.ID,
		Behavior:     proto.PermissionBehaviorAllow,
		UpdatedInput: json.RawMessage(bytes.TrimRight(buf.Bytes(), "\n")),
	}, nil
}

func parseCodexFormFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	case float64:
		return n, true
	case int64:
		return float64(n), true
	case int:
		return float64(n), true
	default:
		return 0, false
	}
}

func parseCodexFormInt64(v any) (int64, *big.Rat, bool) {
	switch n := v.(type) {
	case json.Number:
		r, ok := new(big.Rat).SetString(strings.TrimSpace(n.String()))
		if !ok || !r.IsInt() || !r.Num().IsInt64() {
			return 0, nil, false
		}
		return r.Num().Int64(), r, true
	case int64:
		return n, new(big.Rat).SetInt64(n), true
	case int:
		return int64(n), new(big.Rat).SetInt64(int64(n)), true
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) || math.Trunc(n) != n || math.Abs(n) > (1<<53) {
			return 0, nil, false
		}
		iv := int64(n)
		return iv, new(big.Rat).SetInt64(iv), true
	default:
		return 0, nil, false
	}
}
