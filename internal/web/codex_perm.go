package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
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
	threadID    string
	codexHome   string
	launchToken string
	targetKey   string
}

// codexPermWatcher tracks Corral-known Codex conversation panes per
// (ownerID, hostID) and keeps corrald's Codex app-server bridge synchronized
// with only the threads Corral currently knows about.
type codexPermWatcher struct {
	mu      sync.Mutex
	byHost  map[permScopeKey]map[string]codexWatchedPane // scope -> convoStateKey -> entry
	syncFn  func(ctx context.Context, ownerID, hostID int64, threads []proto.CodexWatchThread) error // test hook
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
	if pctx.OwnerID <= 0 || pctx.HostID <= 0 {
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
		}, true
	}
	if pctx.Persistence == "tmux" {
		if pctx.TmuxSessionID == "" && pctx.TmuxSession == "" {
			return permLaunchTarget{}, false
		}
		pane := pctx.Pane
		if pane != "" && !tmuxPaneID.MatchString(pane) {
			pane = ""
		}
		return permLaunchTarget{
			OwnerID:       pctx.OwnerID,
			HostID:        pctx.HostID,
			TmuxSocket:    pctx.TmuxSocket,
			TmuxSessionID: pctx.TmuxSessionID,
			TmuxSession:   pctx.TmuxSession,
			TmuxPane:      pane,
		}, true
	}
	return permLaunchTarget{}, false
}

func (w *codexPermWatcher) snapshotLocked(scope permScopeKey) []proto.CodexWatchThread {
	panes := w.byHost[scope]
	if len(panes) == 0 {
		return nil
	}
	seen := make(map[string]proto.CodexWatchThread, len(panes))
	for _, entry := range panes {
		k := entry.codexHome + "\x00" + entry.threadID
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
		return out[i].ThreadID < out[j].ThreadID
	})
	return out
}

func (w *codexPermWatcher) pushAsync(s *Server, scope permScopeKey, threads []proto.CodexWatchThread) {
	if s == nil {
		return
	}
	w.mu.Lock()
	customFn := w.syncFn
	w.mu.Unlock()
	if customFn == nil && (s.corrald == nil || !s.corrald.SupportsCodexAppServer(scope.ownerID, scope.hostID)) {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), codexWatchSyncTimeout)
		defer cancel()
		if customFn != nil {
			_ = customFn(ctx, scope.ownerID, scope.hostID, threads)
			return
		}
		_, _ = s.corrald.CodexWatchThreads(ctx, scope.ownerID, scope.hostID, threads)
	}()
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
		var (
			changed bool
			threads []proto.CodexWatchThread
		)
		s.codexPerms.mu.Lock()
		if panes := s.codexPerms.byHost[scope]; panes != nil {
			if _, existed := panes[paneKey]; existed {
				delete(panes, paneKey)
				if len(panes) == 0 {
					delete(s.codexPerms.byHost, scope)
				}
				changed = true
				threads = s.codexPerms.snapshotLocked(scope)
			}
		}
		s.codexPerms.mu.Unlock()
		if changed {
			s.codexPerms.pushAsync(s, scope, threads)
		}
		return
	}

	s.codexPerms.mu.Lock()
	hasCustom := s.codexPerms.syncFn != nil
	s.codexPerms.mu.Unlock()
	if !hasCustom && (s.corrald == nil || !s.corrald.SupportsCodexAppServer(scope.ownerID, scope.hostID)) {
		return
	}

	pctx := s.permSessionCtx(sess, pane)
	target, ok := buildCodexLaunchTarget(pctx)
	if !ok {
		return
	}
	targetKey := permLaunchTargetKey(target)
	codexHome := codexHomeFromLogPath(st.log)

	s.codexPerms.mu.Lock()
	if panes := s.codexPerms.byHost[scope]; panes != nil {
		if prev, exists := panes[paneKey]; exists &&
			prev.threadID == sid &&
			prev.codexHome == codexHome &&
			prev.targetKey == targetKey &&
			prev.launchToken != "" {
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
		threadID:    sid,
		codexHome:   codexHome,
		launchToken: tok,
		targetKey:   targetKey,
	}
	threads := s.codexPerms.snapshotLocked(scope)
	s.codexPerms.mu.Unlock()

	s.codexPerms.pushAsync(s, scope, threads)
}

func (w *codexPermWatcher) forgetSession(s *Server, sessID string) {
	if w == nil || sessID == "" {
		return
	}
	type hostUpdate struct {
		scope   permScopeKey
		threads []proto.CodexWatchThread
	}
	var updates []hostUpdate

	w.mu.Lock()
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
			updates = append(updates, hostUpdate{
				scope:   scope,
				threads: w.snapshotLocked(scope),
			})
		}
	}
	w.mu.Unlock()

	for _, u := range updates {
		w.pushAsync(s, u.scope, u.threads)
	}
}

func (w *codexPermWatcher) forgetUser(ownerID int64) {
	if w == nil || ownerID <= 0 {
		return
	}
	w.mu.Lock()
	for scope := range w.byHost {
		if scope.ownerID == ownerID {
			delete(w.byHost, scope)
		}
	}
	w.mu.Unlock()
}

func (w *codexPermWatcher) resyncRefs(s *Server, refs []gw.HostUserRef) {
	if w == nil || s == nil || len(refs) == 0 {
		return
	}
	type hostUpdate struct {
		scope   permScopeKey
		threads []proto.CodexWatchThread
	}
	var updates []hostUpdate
	w.mu.Lock()
	for _, ref := range refs {
		if ref.UserID <= 0 || ref.HostID <= 0 {
			continue
		}
		scope := permScopeKey{ownerID: ref.UserID, hostID: ref.HostID}
		if threads := w.snapshotLocked(scope); len(threads) > 0 {
			updates = append(updates, hostUpdate{scope: scope, threads: threads})
		}
	}
	w.mu.Unlock()

	for _, u := range updates {
		w.pushAsync(s, u.scope, u.threads)
	}
}

// formatCodexPermissionDecision validates the user's answer for a Codex
// app-server approval, question, permissions, or elicitation request and builds
// the PermissionDecideParams forwarded to corrald.
func formatCodexPermissionDecision(req proto.PermissionRequestInfo, b permissionAnswerBody) (proto.PermissionDecideParams, error) {
	behavior := strings.TrimSpace(b.Behavior)

	switch req.ToolName {
	case proto.CodexToolCommand:
		if !isCodexDecisionBehavior(behavior) {
			return proto.PermissionDecideParams{}, fmt.Errorf("behavior must be allow, allow_session, deny, or cancel")
		}
		var in struct {
			AvailableDecisions []string `json:"available_decisions"`
		}
		if len(req.ToolInput) > 0 && json.Unmarshal(req.ToolInput, &in) == nil && len(in.AvailableDecisions) > 0 {
			want := codexBehaviorWireDecision(behavior)
			allowed := false
			for _, d := range in.AvailableDecisions {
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
		if !isCodexDecisionBehavior(behavior) {
			return proto.PermissionDecideParams{}, fmt.Errorf("behavior must be allow, allow_session, deny, or cancel")
		}
		return proto.PermissionDecideParams{
			ID:       req.ID,
			Behavior: behavior,
		}, nil

	case proto.CodexToolPermissions:
		if !isCodexDecisionBehavior(behavior) {
			return proto.PermissionDecideParams{}, fmt.Errorf("behavior must be allow, allow_session, deny, or cancel")
		}
		return proto.PermissionDecideParams{
			ID:       req.ID,
			Behavior: behavior,
		}, nil

	case proto.CodexToolQuestion:
		switch behavior {
		case proto.PermissionBehaviorDeny, proto.PermissionBehaviorCancel:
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
		switch behavior {
		case proto.PermissionBehaviorDeny, proto.PermissionBehaviorCancel:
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
			Options  []struct {
				Label string `json:"label"`
			} `json:"options"`
		} `json:"questions"`
	}
	if err := json.Unmarshal(req.ToolInput, &in); err != nil || len(in.Questions) == 0 {
		return proto.PermissionDecideParams{}, fmt.Errorf("invalid codex question payload")
	}

	byID := make(map[string]permissionQuestionAnswer, len(answers))
	byIndex := make(map[int]permissionQuestionAnswer, len(answers))
	byQuestion := make(map[string]permissionQuestionAnswer, len(answers))
	for _, a := range answers {
		if id := strings.TrimSpace(a.QuestionID); id != "" {
			byID[id] = a
		}
		if a.Index != nil {
			byIndex[*a.Index] = a
		}
		if a.Question != "" {
			if _, exists := byQuestion[a.Question]; !exists {
				byQuestion[a.Question] = a
			}
		}
	}

	formatted := make(map[string]map[string][]string, len(in.Questions))
	for i, q := range in.Questions {
		qid := strings.TrimSpace(q.ID)
		if qid == "" {
			return proto.PermissionDecideParams{}, fmt.Errorf("question is missing id")
		}
		var (
			ans permissionQuestionAnswer
			ok  bool
		)
		if a, hit := byID[qid]; hit {
			ans, ok = a, true
		} else if a, hit := byIndex[i]; hit {
			ans, ok = a, true
		} else if len(answers) == len(in.Questions) && (answers[i].Question == "" || answers[i].Question == q.Question) {
			ans, ok = answers[i], true
		} else if a, hit := byQuestion[q.Question]; hit {
			ans, ok = a, true
		}
		if !ok {
			return proto.PermissionDecideParams{}, fmt.Errorf("missing answer for question")
		}
		if !utf8.ValidString(ans.Text) {
			return proto.PermissionDecideParams{}, fmt.Errorf("invalid text encoding")
		}
		custom := strings.TrimSpace(ans.Text)
		if utf8.RuneCountInString(custom) > maxPermAnswerText {
			return proto.PermissionDecideParams{}, fmt.Errorf("answer text too long")
		}

		var vals []string
		if custom != "" {
			vals = []string{custom}
		} else {
			for _, sel := range ans.Selected {
				if !utf8.ValidString(sel) {
					return proto.PermissionDecideParams{}, fmt.Errorf("invalid option encoding")
				}
				s := strings.TrimSpace(sel)
				if s != "" {
					if utf8.RuneCountInString(s) > maxPermAnswerText {
						return proto.PermissionDecideParams{}, fmt.Errorf("answer text too long")
					}
					vals = append(vals, s)
				}
			}
		}
		if len(vals) == 0 {
			return proto.PermissionDecideParams{}, fmt.Errorf("question requires a choice or custom answer")
		}
		formatted[qid] = map[string][]string{"answers": vals}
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
	content := make(map[string]any, len(in.Fields))
	for _, f := range in.Fields {
		val, exists := formValues[f.Name]
		if !exists || val == nil {
			if f.Required {
				return proto.PermissionDecideParams{}, fmt.Errorf("missing required field %q", f.Name)
			}
			continue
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
			nv, ok := val.(float64)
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
			nv, ok := val.(float64)
			if !ok || math.IsNaN(nv) || math.IsInf(nv, 0) || math.Trunc(nv) != nv {
				return proto.PermissionDecideParams{}, fmt.Errorf("field %q must be an integer", f.Name)
			}
			if f.Minimum != nil && nv < *f.Minimum {
				return proto.PermissionDecideParams{}, fmt.Errorf("field %q is below minimum", f.Name)
			}
			if f.Maximum != nil && nv > *f.Maximum {
				return proto.PermissionDecideParams{}, fmt.Errorf("field %q is above maximum", f.Name)
			}
			content[f.Name] = int64(nv)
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
