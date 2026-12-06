package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/term"
)

const (
	permOutcomeTTL        = 25 * time.Second
	permResolvedKeepTTL   = 2 * time.Minute
	maxPermResolvedPerKey = 128
	maxPermAnswerText     = 4000
	maxPermDenyMessage    = 2000
)

// convoPermissionRequest is the structured pending PermissionRequest exposed to
// the conversation view when a corrald hook is waiting for a decision.
type convoPermissionRequest struct {
	ID             string          `json:"id"`
	ToolName       string          `json:"tool_name"`
	ToolInput      json.RawMessage `json:"tool_input,omitempty"`
	PermissionMode string          `json:"permission_mode,omitempty"`
	CreatedAtMs    int64           `json:"created_at_ms"`
	ExpiresAtMs    int64           `json:"expires_at_ms"`
}

// convoPermissionOutcome reports the recent resolution of a structured
// PermissionRequest for the conversation view (answered here, answered in
// terminal, or hook released/timed out and falling back to the screen path).
type convoPermissionOutcome struct {
	ID       string `json:"id"`
	ToolName string `json:"tool_name"`
	Reason   string `json:"reason"`
	Behavior string `json:"behavior,omitempty"`
	AtMs     int64  `json:"at_ms"`
}

type permScopeKey struct {
	ownerID int64
	hostID  int64
}

type permResolvedRec struct {
	req      proto.PermissionRequestInfo
	reason   string
	behavior string
	at       time.Time
}

type permHostBucket struct {
	pending  map[string]proto.PermissionRequestInfo
	resolved map[string]permResolvedRec
}

type permHookLookup struct {
	req      proto.PermissionRequestInfo
	pending  bool
	reason   string
	behavior string
}

// permHookStore holds pending and recently resolved Claude Code
// PermissionRequest hook records strictly scoped by (ownerID, hostID).
type permHookStore struct {
	mu      sync.Mutex
	buckets map[permScopeKey]*permHostBucket
	nowFn   func() time.Time
}

func (p *permHookStore) now() time.Time {
	if p.nowFn != nil {
		return p.nowFn()
	}
	return time.Now()
}

func (p *permHookStore) bucketLocked(ownerID, hostID int64, create bool) *permHostBucket {
	if p.buckets == nil {
		if !create {
			return nil
		}
		p.buckets = make(map[permScopeKey]*permHostBucket)
	}
	k := permScopeKey{ownerID: ownerID, hostID: hostID}
	b := p.buckets[k]
	if b == nil && create {
		b = &permHostBucket{
			pending:  make(map[string]proto.PermissionRequestInfo),
			resolved: make(map[string]permResolvedRec),
		}
		p.buckets[k] = b
	}
	return b
}

func (p *permHookStore) pruneResolvedLocked(b *permHostBucket, now time.Time) {
	if b == nil || len(b.resolved) == 0 {
		return
	}
	for id, rec := range b.resolved {
		if now.Sub(rec.at) > permResolvedKeepTTL {
			delete(b.resolved, id)
		}
	}
	for len(b.resolved) > maxPermResolvedPerKey {
		var oldestID string
		var oldestAt time.Time
		first := true
		for id, rec := range b.resolved {
			if first || rec.at.Before(oldestAt) {
				oldestID = id
				oldestAt = rec.at
				first = false
			}
		}
		if first {
			break
		}
		delete(b.resolved, oldestID)
	}
}

func (p *permHookStore) upsertRequest(ownerID, hostID int64, req proto.PermissionRequestInfo) {
	if ownerID <= 0 || hostID <= 0 || req.ID == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	b := p.bucketLocked(ownerID, hostID, true)
	if _, alreadyResolved := b.resolved[req.ID]; alreadyResolved {
		return
	}
	b.pending[req.ID] = req
}

func (p *permHookStore) markResolved(ownerID, hostID int64, ev proto.PermissionResolvedEventData) {
	if ownerID <= 0 || hostID <= 0 || ev.ID == "" {
		return
	}
	now := p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	b := p.bucketLocked(ownerID, hostID, true)
	req, existed := b.pending[ev.ID]
	delete(b.pending, ev.ID)
	if !existed {
		if prev, ok := b.resolved[ev.ID]; ok {
			req = prev.req
		} else {
			req = proto.PermissionRequestInfo{
				ID:             ev.ID,
				SessionID:      ev.SessionID,
				TranscriptPath: ev.TranscriptPath,
				ToolName:       ev.ToolName,
			}
		}
	}
	reason := sanitizePermReason(ev.Reason)
	b.resolved[ev.ID] = permResolvedRec{
		req:      req,
		reason:   reason,
		behavior: ev.Behavior,
		at:       now,
	}
	p.pruneResolvedLocked(b, now)
}

func (p *permHookStore) syncHost(ownerID, hostID int64, reqs []proto.PermissionRequestInfo) (changed []proto.PermissionRequestInfo) {
	if ownerID <= 0 || hostID <= 0 {
		return nil
	}
	now := p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	b := p.bucketLocked(ownerID, hostID, len(reqs) > 0)
	if b == nil {
		return nil
	}
	live := make(map[string]proto.PermissionRequestInfo, len(reqs))
	for _, req := range reqs {
		if req.ID == "" {
			continue
		}
		live[req.ID] = req
		if _, prev := b.pending[req.ID]; !prev {
			changed = append(changed, req)
		}
	}
	for id, oldReq := range b.pending {
		if _, ok := live[id]; !ok {
			delete(b.pending, id)
			b.resolved[id] = permResolvedRec{
				req:    oldReq,
				reason: proto.PermissionReasonClosed,
				at:     now,
			}
			changed = append(changed, oldReq)
		}
	}
	for id, req := range live {
		if _, resolved := b.resolved[id]; !resolved {
			b.pending[id] = req
		}
	}
	p.pruneResolvedLocked(b, now)
	return changed
}

func (p *permHookStore) onHostDisconnected(ownerID, hostID int64) []proto.PermissionRequestInfo {
	if ownerID <= 0 || hostID <= 0 {
		return nil
	}
	now := p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	b := p.bucketLocked(ownerID, hostID, false)
	if b == nil || len(b.pending) == 0 {
		return nil
	}
	affected := make([]proto.PermissionRequestInfo, 0, len(b.pending))
	for id, req := range b.pending {
		delete(b.pending, id)
		b.resolved[id] = permResolvedRec{
			req:    req,
			reason: proto.PermissionReasonDisconnected,
			at:     now,
		}
		affected = append(affected, req)
	}
	p.pruneResolvedLocked(b, now)
	return affected
}

func (p *permHookStore) forgetUser(ownerID int64) {
	if ownerID <= 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for k := range p.buckets {
		if k.ownerID == ownerID {
			delete(p.buckets, k)
		}
	}
}

func (p *permHookStore) lookup(ownerID, hostID int64, reqID string) (permHookLookup, bool) {
	if ownerID <= 0 || hostID <= 0 || reqID == "" {
		return permHookLookup{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	b := p.bucketLocked(ownerID, hostID, false)
	if b == nil {
		return permHookLookup{}, false
	}
	if req, ok := b.pending[reqID]; ok {
		return permHookLookup{req: req, pending: true}, true
	}
	if rec, ok := b.resolved[reqID]; ok {
		return permHookLookup{
			req:      rec.req,
			pending:  false,
			reason:   rec.reason,
			behavior: rec.behavior,
		}, true
	}
	return permHookLookup{}, false
}

// matchForConversation returns the oldest pending PermissionRequest matching
// (ownerID, hostID, sessionID, logPath) for a Claude Code conversation, or the
// most recent resolution outcome within permOutcomeTTL when none is pending.
func (p *permHookStore) matchForConversation(ownerID, hostID int64, agent, sessionID, logPath string) (*convoPermissionRequest, *convoPermissionOutcome) {
	if ownerID <= 0 || hostID <= 0 || agent != "claude" {
		return nil, nil
	}
	now := p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	b := p.bucketLocked(ownerID, hostID, false)
	if b == nil {
		return nil, nil
	}
	var matches []proto.PermissionRequestInfo
	for _, req := range b.pending {
		if req.ExpiresAtMs > 0 && now.UnixMilli() > req.ExpiresAtMs+5000 {
			continue
		}
		if matchesPermissionRequest(ownerID, hostID, sessionID, logPath, ownerID, hostID, req) {
			matches = append(matches, req)
		}
	}
	if len(matches) > 0 {
		sort.Slice(matches, func(i, j int) bool {
			if matches[i].CreatedAtMs != matches[j].CreatedAtMs {
				return matches[i].CreatedAtMs < matches[j].CreatedAtMs
			}
			return matches[i].ID < matches[j].ID
		})
		chosen := matches[0]
		return &convoPermissionRequest{
			ID:             chosen.ID,
			ToolName:       chosen.ToolName,
			ToolInput:      chosen.ToolInput,
			PermissionMode: chosen.PermissionMode,
			CreatedAtMs:    chosen.CreatedAtMs,
			ExpiresAtMs:    chosen.ExpiresAtMs,
		}, nil
	}

	var latest *permResolvedRec
	for _, rec := range b.resolved {
		if now.Sub(rec.at) > permOutcomeTTL {
			continue
		}
		if !matchesPermissionRequest(ownerID, hostID, sessionID, logPath, ownerID, hostID, rec.req) {
			continue
		}
		if latest == nil || rec.at.After(latest.at) {
			cp := rec
			latest = &cp
		}
	}
	if latest != nil {
		return nil, &convoPermissionOutcome{
			ID:       latest.req.ID,
			ToolName: latest.req.ToolName,
			Reason:   latest.reason,
			Behavior: latest.behavior,
			AtMs:     latest.at.UnixMilli(),
		}
	}
	return nil, nil
}

// matchesPermissionRequest reports whether a corrald PermissionRequest scoped
// to (reqOwnerID, reqHostID) belongs to the conversation identified by
// (ownerID, hostID, sessionID, logPath). Strict owner, host, and Claude
// session_id / transcript_path isolation is enforced.
func matchesPermissionRequest(ownerID, hostID int64, sessionID, logPath string, reqOwnerID, reqHostID int64, req proto.PermissionRequestInfo) bool {
	if ownerID <= 0 || hostID <= 0 || ownerID != reqOwnerID || hostID != reqHostID {
		return false
	}
	reqSID := strings.TrimSpace(req.SessionID)
	reqPath := cleanPosixPath(req.TranscriptPath)
	convSID := strings.TrimSpace(sessionID)
	if convSID == convoNoSession {
		convSID = ""
	}
	convPath := cleanPosixPath(logPath)

	// When both sides know a Claude session ID, they must agree strictly.
	if reqSID != "" && convSID != "" {
		return reqSID == convSID
	}
	// Exact transcript path equality.
	if reqPath != "" && convPath != "" {
		return reqPath == convPath
	}
	// Fallback: match session UUID against <session_id>.jsonl basename.
	if reqSID != "" && convPath != "" {
		return path.Base(convPath) == reqSID+".jsonl"
	}
	if reqPath != "" && convSID != "" {
		return path.Base(reqPath) == convSID+".jsonl"
	}
	return false
}

func cleanPosixPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	return path.Clean(p)
}

func sanitizePermReason(reason string) string {
	switch strings.TrimSpace(reason) {
	case proto.PermissionReasonCorral,
		proto.PermissionReasonTerminal,
		proto.PermissionReasonTimeout,
		proto.PermissionReasonClosed,
		proto.PermissionReasonShutdown,
		proto.PermissionReasonDisconnected:
		return strings.TrimSpace(reason)
	default:
		return proto.PermissionReasonClosed
	}
}

func (s *Server) onCorraldPermissionRequest(refs []gw.HostUserRef, req proto.PermissionRequestInfo) {
	if s == nil || len(refs) == 0 || req.ID == "" {
		return
	}
	for _, ref := range refs {
		if ref.UserID <= 0 || ref.HostID <= 0 {
			continue
		}
		s.permHooks.upsertRequest(ref.UserID, ref.HostID, req)
		if s.events != nil {
			s.events.WakeConvoForPermission(ref.UserID, ref.HostID, req.SessionID, req.TranscriptPath)
		}
	}
}

func (s *Server) onCorraldPermissionResolved(refs []gw.HostUserRef, ev proto.PermissionResolvedEventData) {
	if s == nil || len(refs) == 0 || ev.ID == "" {
		return
	}
	for _, ref := range refs {
		if ref.UserID <= 0 || ref.HostID <= 0 {
			continue
		}
		s.permHooks.markResolved(ref.UserID, ref.HostID, ev)
		if s.events != nil {
			s.events.WakeConvoForPermission(ref.UserID, ref.HostID, ev.SessionID, ev.TranscriptPath)
		}
	}
}

func (s *Server) onCorraldPermissionSync(refs []gw.HostUserRef, reqs []proto.PermissionRequestInfo) {
	if s == nil || len(refs) == 0 {
		return
	}
	for _, ref := range refs {
		if ref.UserID <= 0 || ref.HostID <= 0 {
			continue
		}
		changed := s.permHooks.syncHost(ref.UserID, ref.HostID, reqs)
		if s.events != nil {
			for _, req := range changed {
				s.events.WakeConvoForPermission(ref.UserID, ref.HostID, req.SessionID, req.TranscriptPath)
			}
		}
	}
}

func (s *Server) onCorraldPermissionHostDisconnected(refs []gw.HostUserRef) {
	if s == nil || len(refs) == 0 {
		return
	}
	for _, ref := range refs {
		if ref.UserID <= 0 || ref.HostID <= 0 {
			continue
		}
		affected := s.permHooks.onHostDisconnected(ref.UserID, ref.HostID)
		if s.events != nil {
			for _, req := range affected {
				s.events.WakeConvoForPermission(ref.UserID, ref.HostID, req.SessionID, req.TranscriptPath)
			}
		}
	}
}

func (s *Server) attachConversationPermission(sess *term.Session, st *convoState, ans *convoAnswer) {
	if s == nil || sess == nil || st == nil || ans == nil || st.sub {
		return
	}
	agent := st.agent
	sessionID := ""
	if st.bind != nil {
		if agent == "" {
			agent = st.bind.Agent
		}
		sessionID = st.bind.Session
	}
	if agent != "claude" {
		return
	}
	req, outcome := s.permHooks.matchForConversation(sess.OwnerID, sess.HostID, agent, sessionID, st.log)
	ans.PermissionRequest = req
	ans.PermissionOutcome = outcome
}

// permissionQuestionAnswer carries the user's answer for one question in an
// AskUserQuestion PermissionRequest.
type permissionQuestionAnswer struct {
	Question string   `json:"question"`
	Selected []string `json:"selected,omitempty"`
	Text     string   `json:"text,omitempty"`
}

type permissionAnswerBody struct {
	RequestID string                     `json:"request_id"`
	Pane      string                     `json:"pane,omitempty"`
	Behavior  string                     `json:"behavior"` // "allow" or "deny"
	Message   string                     `json:"message,omitempty"`
	Answers   []permissionQuestionAnswer `json:"answers,omitempty"`
}

// formatPermissionDecision validates the user's submission and constructs the
// corrald PermissionDecideParams (including exact updatedInput with preserved
// tool_input.questions and ", "-joined multi-select labels for AskUserQuestion).
func formatPermissionDecision(req proto.PermissionRequestInfo, behavior, message string, answers []permissionQuestionAnswer) (proto.PermissionDecideParams, error) {
	behavior = strings.TrimSpace(behavior)
	if behavior != proto.PermissionBehaviorAllow && behavior != proto.PermissionBehaviorDeny {
		return proto.PermissionDecideParams{}, fmt.Errorf("behavior must be allow or deny")
	}

	if behavior == proto.PermissionBehaviorDeny {
		if !utf8.ValidString(message) {
			return proto.PermissionDecideParams{}, fmt.Errorf("invalid message encoding")
		}
		msg := strings.TrimSpace(message)
		if utf8.RuneCountInString(msg) > maxPermDenyMessage {
			return proto.PermissionDecideParams{}, fmt.Errorf("deny message too long")
		}
		return proto.PermissionDecideParams{
			ID:       req.ID,
			Behavior: proto.PermissionBehaviorDeny,
			Message:  msg,
		}, nil
	}

	if req.ToolName != "AskUserQuestion" {
		return proto.PermissionDecideParams{
			ID:       req.ID,
			Behavior: proto.PermissionBehaviorAllow,
		}, nil
	}

	var rawInput struct {
		Questions json.RawMessage `json:"questions"`
	}
	if err := json.Unmarshal(req.ToolInput, &rawInput); err != nil || len(bytes.TrimSpace(rawInput.Questions)) == 0 {
		return proto.PermissionDecideParams{}, fmt.Errorf("invalid AskUserQuestion tool_input")
	}
	var questions []struct {
		Question    string `json:"question"`
		MultiSelect bool   `json:"multiSelect"`
		Options     []struct {
			Label string `json:"label"`
		} `json:"options"`
	}
	if err := json.Unmarshal(rawInput.Questions, &questions); err != nil || len(questions) == 0 {
		return proto.PermissionDecideParams{}, fmt.Errorf("AskUserQuestion has no questions")
	}

	byQuestion := make(map[string]permissionQuestionAnswer, len(answers))
	for _, a := range answers {
		byQuestion[a.Question] = a
	}

	formatted := make(map[string]string, len(questions))
	for _, q := range questions {
		ans, ok := byQuestion[q.Question]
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

		var val string
		if q.MultiSelect {
			var parts []string
			seen := make(map[string]bool)
			for _, sel := range ans.Selected {
				if !utf8.ValidString(sel) {
					return proto.PermissionDecideParams{}, fmt.Errorf("invalid option encoding")
				}
				s := strings.TrimSpace(sel)
				if s == "" || seen[s] {
					continue
				}
				seen[s] = true
				parts = append(parts, s)
			}
			if custom != "" && !seen[custom] {
				parts = append(parts, custom)
			}
			if len(parts) == 0 {
				return proto.PermissionDecideParams{}, fmt.Errorf("multi-select question requires at least one choice")
			}
			val = strings.Join(parts, ", ")
		} else {
			if custom != "" {
				val = custom
			} else if len(ans.Selected) == 1 {
				if !utf8.ValidString(ans.Selected[0]) {
					return proto.PermissionDecideParams{}, fmt.Errorf("invalid option encoding")
				}
				val = strings.TrimSpace(ans.Selected[0])
			}
			if val == "" {
				return proto.PermissionDecideParams{}, fmt.Errorf("single-select question requires one choice or custom text")
			}
		}
		if utf8.RuneCountInString(val) > maxPermAnswerText {
			return proto.PermissionDecideParams{}, fmt.Errorf("formatted answer too long")
		}
		formatted[q.Question] = val
	}

	// Preserve tool_input.questions verbatim without HTML escaping.
	var qCompact bytes.Buffer
	if err := json.Compact(&qCompact, rawInput.Questions); err != nil {
		return proto.PermissionDecideParams{}, fmt.Errorf("invalid questions JSON")
	}
	var ansBuf bytes.Buffer
	enc := json.NewEncoder(&ansBuf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(formatted); err != nil {
		return proto.PermissionDecideParams{}, err
	}
	var updated bytes.Buffer
	updated.WriteString(`{"questions":`)
	updated.Write(qCompact.Bytes())
	updated.WriteString(`,"answers":`)
	updated.Write(bytes.TrimRight(ansBuf.Bytes(), "\n"))
	updated.WriteByte('}')

	return proto.PermissionDecideParams{
		ID:           req.ID,
		Behavior:     proto.PermissionBehaviorAllow,
		UpdatedInput: json.RawMessage(updated.Bytes()),
	}, nil
}

// POST /api/sessions/{id}/conversation/permission
// Submits a structured decision for a pending Claude Code PermissionRequest
// hook. Only the session's owner may decide.
func (s *Server) apiConversationPermission(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.runningSession(w, r)
	if !ok {
		return
	}
	var b permissionAnswerBody
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	reqID := strings.TrimSpace(b.RequestID)
	if reqID == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "request_id is required")
		return
	}
	pane := strings.TrimSpace(b.Pane)
	if pane != "" && !validSessionPane(sess.CurrentPersistence(), pane) {
		writeError(w, http.StatusBadRequest, "bad_request", "bad pane")
		return
	}

	lookup, found := s.permHooks.lookup(sess.OwnerID, sess.HostID, reqID)
	if !found {
		writeError(w, http.StatusNotFound, "not_found", "permission request not found")
		return
	}

	// Enforce that the request belongs to this conversation's bound Claude
	// session whenever a conversation binding is known for the pane.
	if st := s.convos.peek(convoStateKey(sess, pane)); st != nil {
		st.mu.Lock()
		var convSID, convLog, convAgent string
		convAgent = st.agent
		convLog = st.log
		if st.bind != nil {
			convSID = st.bind.Session
			if convAgent == "" {
				convAgent = st.bind.Agent
			}
		}
		st.mu.Unlock()
		if convAgent != "" && convAgent != "claude" {
			writeError(w, http.StatusNotFound, "not_found", "permission request not found")
			return
		}
		if (convSID != "" && convSID != convoNoSession) || convLog != "" {
			if !matchesPermissionRequest(sess.OwnerID, sess.HostID, convSID, convLog, sess.OwnerID, sess.HostID, lookup.req) {
				writeError(w, http.StatusNotFound, "not_found", "permission request not found")
				return
			}
		}
	}

	auditDecision := strings.TrimSpace(b.Behavior)
	if !lookup.pending {
		s.audit(r, "session.permission_answer", sess.HostName, map[string]any{
			"session":     sess.ID,
			"tool":        lookup.req.ToolName,
			"decision":    auditDecision,
			"outcome":     "already_resolved",
			"resolved_by": lookup.reason,
		})
		writeErrorExtra(w, http.StatusConflict, "already_resolved", "this permission request was already resolved", map[string]any{
			"resolved_by": lookup.reason,
		})
		return
	}

	decideParams, err := formatPermissionDecision(lookup.req, b.Behavior, b.Message, b.Answers)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}

	if s.corrald == nil {
		writeError(w, http.StatusConflict, "hook_unavailable", "helper daemon is unavailable")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	res, err := s.corrald.PermissionDecide(ctx, sess.OwnerID, sess.HostID, decideParams)
	if err != nil {
		var rpcErr *proto.RPCError
		if errors.As(err, &rpcErr) && rpcErr.Code == proto.ErrAlreadyResolved {
			reason := sanitizePermReason(rpcErr.Message)
			s.permHooks.markResolved(sess.OwnerID, sess.HostID, proto.PermissionResolvedEventData{
				ID:             lookup.req.ID,
				SessionID:      lookup.req.SessionID,
				TranscriptPath: lookup.req.TranscriptPath,
				ToolName:       lookup.req.ToolName,
				Reason:         reason,
			})
			s.audit(r, "session.permission_answer", sess.HostName, map[string]any{
				"session":     sess.ID,
				"tool":        lookup.req.ToolName,
				"decision":    decideParams.Behavior,
				"outcome":     "already_resolved",
				"resolved_by": reason,
			})
			writeErrorExtra(w, http.StatusConflict, "already_resolved", "this permission request was already resolved", map[string]any{
				"resolved_by": reason,
			})
			return
		}
		if errors.As(err, &rpcErr) && rpcErr.Code == proto.ErrNotFound {
			s.permHooks.markResolved(sess.OwnerID, sess.HostID, proto.PermissionResolvedEventData{
				ID:             lookup.req.ID,
				SessionID:      lookup.req.SessionID,
				TranscriptPath: lookup.req.TranscriptPath,
				ToolName:       lookup.req.ToolName,
				Reason:         proto.PermissionReasonClosed,
			})
			s.audit(r, "session.permission_answer", sess.HostName, map[string]any{
				"session":     sess.ID,
				"tool":        lookup.req.ToolName,
				"decision":    decideParams.Behavior,
				"outcome":     "already_resolved",
				"resolved_by": proto.PermissionReasonClosed,
			})
			writeErrorExtra(w, http.StatusConflict, "already_resolved", "this permission request is no longer pending", map[string]any{
				"resolved_by": proto.PermissionReasonClosed,
			})
			return
		}
		if errors.Is(err, gw.ErrNotConnected) {
			s.permHooks.onHostDisconnected(sess.OwnerID, sess.HostID)
			s.audit(r, "session.permission_answer", sess.HostName, map[string]any{
				"session":  sess.ID,
				"tool":     lookup.req.ToolName,
				"decision": decideParams.Behavior,
				"outcome":  "hook_unavailable",
			})
			writeError(w, http.StatusConflict, "hook_unavailable", "helper daemon disconnected; answer in the terminal card")
			return
		}
		s.audit(r, "session.permission_answer", sess.HostName, map[string]any{
			"session":  sess.ID,
			"tool":     lookup.req.ToolName,
			"decision": decideParams.Behavior,
			"outcome":  "failed",
		})
		writeError(w, http.StatusBadGateway, "host_error", "could not deliver decision to host")
		return
	}

	s.permHooks.markResolved(sess.OwnerID, sess.HostID, proto.PermissionResolvedEventData{
		ID:             lookup.req.ID,
		SessionID:      lookup.req.SessionID,
		TranscriptPath: lookup.req.TranscriptPath,
		ToolName:       lookup.req.ToolName,
		Reason:         proto.PermissionReasonCorral,
		Behavior:       decideParams.Behavior,
	})
	if s.events != nil {
		s.events.WakeConvoForPermission(sess.OwnerID, sess.HostID, lookup.req.SessionID, lookup.req.TranscriptPath)
	}
	// Audit tool name and decision only, never tool_input or answer content.
	s.audit(r, "session.permission_answer", sess.HostName, map[string]any{
		"session":  sess.ID,
		"tool":     lookup.req.ToolName,
		"decision": decideParams.Behavior,
		"outcome":  "answered",
	})

	resolvedBy := proto.PermissionReasonCorral
	if res != nil && res.ResolvedBy != "" {
		resolvedBy = res.ResolvedBy
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"id":          lookup.req.ID,
		"resolved_by": resolvedBy,
		"behavior":    decideParams.Behavior,
	})
}
