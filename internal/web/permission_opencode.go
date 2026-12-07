package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/term"
)

const maxOCFormAnswerBytes = 64 << 10

func (p *permHookStore) upsertSessionRequestTracked(ownerID, hostID int64, req proto.PermissionRequestInfo) (ok bool, isNew bool) {
	if ownerID <= 0 || hostID <= 0 || req.ID == "" || req.AgentKind == "" || strings.TrimSpace(req.SessionID) == "" || !proto.ValidPermissionToolName(req.ToolName) {
		return false, false
	}
	now := p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	b := p.bucketLocked(ownerID, hostID, true)
	if rec, alreadyResolved := b.resolved[req.ID]; alreadyResolved {
		if rec.reason != proto.PermissionReasonDisconnected {
			return false, false
		}
		delete(b.resolved, req.ID)
	}
	if prev, existed := b.pending[req.ID]; existed {
		prev.req = req
		b.pending[req.ID] = prev
		return true, false
	}
	p.seq++
	b.pending[req.ID] = permPendingEntry{
		req:        req,
		addedSeq:   p.seq,
		receivedAt: now,
	}
	return true, true
}

func (p *permHookStore) markSessionResolved(ownerID, hostID int64, ev proto.PermissionResolvedEventData) string {
	if ownerID <= 0 || hostID <= 0 || ev.ID == "" {
		return ""
	}
	now := p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	b := p.bucketLocked(ownerID, hostID, true)
	ent, existed := b.pending[ev.ID]
	delete(b.pending, ev.ID)
	var req proto.PermissionRequestInfo
	if existed {
		req = ent.req
	} else if prev, ok := b.resolved[ev.ID]; ok {
		req = prev.req
	} else {
		req = proto.PermissionRequestInfo{
			ID:        ev.ID,
			AgentKind: ev.AgentKind,
			Kind:      ev.Kind,
			SessionID: ev.SessionID,
			ToolName:  ev.ToolName,
		}
	}
	reason := parsePermResolvedReason(ev.Reason)
	b.resolved[ev.ID] = permResolvedRec{
		req:      req,
		reason:   reason,
		behavior: ev.Behavior,
		at:       now,
	}
	p.pruneResolvedLocked(b, now)
	return req.SessionID
}

func (p *permHookStore) syncHostWithSessions(ownerID, hostID int64, reqs []resolvedLaunchReq, syncBeforeSeq uint64) (changedTargets []permLaunchTarget, changedOCSessions []string) {
	if ownerID <= 0 || hostID <= 0 {
		return nil, nil
	}
	now := p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	b := p.bucketLocked(ownerID, hostID, len(reqs) > 0)
	if b == nil {
		return nil, nil
	}
	live := make(map[string]resolvedLaunchReq, len(reqs))
	for _, item := range reqs {
		if item.req.ID == "" || !proto.ValidPermissionToolName(item.req.ToolName) {
			continue
		}
		live[item.req.ID] = item
	}
	ocSeen := make(map[string]struct{})
	addChanged := func(req proto.PermissionRequestInfo, tgt permLaunchTarget) {
		if req.AgentKind == proto.PermissionAgentOpenCode {
			if req.SessionID != "" {
				if _, dup := ocSeen[req.SessionID]; !dup {
					ocSeen[req.SessionID] = struct{}{}
					changedOCSessions = append(changedOCSessions, req.SessionID)
				}
			}
			return
		}
		changedTargets = append(changedTargets, tgt)
	}
	for id, oldEnt := range b.pending {
		if _, ok := live[id]; !ok {
			if oldEnt.addedSeq > syncBeforeSeq {
				continue
			}
			delete(b.pending, id)
			delete(b.releasedSubagent, id)
			b.resolved[id] = permResolvedRec{
				req:    oldEnt.req,
				target: oldEnt.target,
				reason: proto.PermissionReasonClosed,
				at:     now,
			}
			addChanged(oldEnt.req, oldEnt.target)
		}
	}
	for id, item := range live {
		if rec, resolved := b.resolved[id]; resolved {
			if rec.reason != proto.PermissionReasonDisconnected {
				continue
			}
			delete(b.resolved, id)
		}
		if prev, existed := b.pending[id]; existed {
			prev.req = item.req
			prev.target = item.target
			b.pending[id] = prev
			continue
		}
		p.seq++
		b.pending[id] = permPendingEntry{
			req:        item.req,
			target:     item.target,
			addedSeq:   p.seq,
			receivedAt: now,
		}
		addChanged(item.req, item.target)
	}
	p.pruneResolvedLocked(b, now)
	return changedTargets, changedOCSessions
}

func (p *permHookStore) onHostDisconnectedWithSessions(ownerID, hostID int64) (affectedTargets []permLaunchTarget, affectedOCSessions []string) {
	if ownerID <= 0 || hostID <= 0 {
		return nil, nil
	}
	now := p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	b := p.bucketLocked(ownerID, hostID, false)
	if b == nil || len(b.pending) == 0 {
		return nil, nil
	}
	ocSeen := make(map[string]struct{})
	for id, ent := range b.pending {
		delete(b.pending, id)
		b.resolved[id] = permResolvedRec{
			req:    ent.req,
			target: ent.target,
			reason: proto.PermissionReasonDisconnected,
			at:     now,
		}
		if ent.req.AgentKind == proto.PermissionAgentOpenCode {
			if ent.req.SessionID != "" {
				if _, dup := ocSeen[ent.req.SessionID]; !dup {
					ocSeen[ent.req.SessionID] = struct{}{}
					affectedOCSessions = append(affectedOCSessions, ent.req.SessionID)
				}
			}
		} else {
			affectedTargets = append(affectedTargets, ent.target)
		}
	}
	p.pruneResolvedLocked(b, now)
	return affectedTargets, affectedOCSessions
}

func (p *permHookStore) matchAllForSession(ownerID, hostID int64, agentKind, agentSessionID string) ([]convoPermissionRequest, *convoPermissionOutcome) {
	if ownerID <= 0 || hostID <= 0 || agentKind == "" || agentSessionID == "" {
		return nil, nil
	}
	now := p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	b := p.bucketLocked(ownerID, hostID, false)
	if b == nil {
		return nil, nil
	}
	type matchedEntry struct {
		req      proto.PermissionRequestInfo
		addedSeq uint64
	}
	var matches []matchedEntry
	for _, ent := range b.pending {
		if ent.req.AgentKind != agentKind || ent.req.SessionID != agentSessionID {
			continue
		}
		matches = append(matches, matchedEntry{req: ent.req, addedSeq: ent.addedSeq})
	}
	if len(matches) > 0 {
		sort.Slice(matches, func(i, j int) bool {
			if matches[i].req.CreatedAtMs != matches[j].req.CreatedAtMs {
				return matches[i].req.CreatedAtMs < matches[j].req.CreatedAtMs
			}
			if matches[i].addedSeq != matches[j].addedSeq {
				return matches[i].addedSeq < matches[j].addedSeq
			}
			return matches[i].req.ID < matches[j].req.ID
		})
		out := make([]convoPermissionRequest, 0, len(matches))
		for _, m := range matches {
			out = append(out, convoPermissionRequest{
				ID:          m.req.ID,
				AgentKind:   m.req.AgentKind,
				Kind:        m.req.Kind,
				ToolName:    m.req.ToolName,
				ToolInput:   m.req.ToolInput,
				CreatedAtMs: m.req.CreatedAtMs,
				ExpiresAtMs: m.req.ExpiresAtMs,
			})
		}
		return out, nil
	}

	var latest *permResolvedRec
	for _, rec := range b.resolved {
		if rec.req.AgentKind != agentKind || rec.req.SessionID != agentSessionID {
			continue
		}
		if now.Sub(rec.at) > permOutcomeTTL {
			continue
		}
		if latest == nil || rec.at.After(latest.at) {
			cp := rec
			latest = &cp
		}
	}
	if latest != nil {
		return nil, &convoPermissionOutcome{
			ID:        latest.req.ID,
			AgentKind: latest.req.AgentKind,
			Kind:      latest.req.Kind,
			ToolName:  latest.req.ToolName,
			Reason:    latest.reason,
			Behavior:  latest.behavior,
			AtMs:      latest.at.UnixMilli(),
		}
	}
	return nil, nil
}

type openCodePaneMatch struct {
	sessionID string
	pane      string
}

func (c *convoStates) openCodePanesForSession(sessIDs map[string]bool, ocSID string) (exact []openCodePaneMatch, unbound []openCodePaneMatch) {
	if c == nil || len(sessIDs) == 0 {
		return nil, nil
	}
	type candidate struct {
		sessID string
		pane   string
		st     *convoState
	}
	c.mu.Lock()
	var cands []candidate
	for k, st := range c.m {
		sid, pane, _ := strings.Cut(k, "\x00")
		if sessIDs[sid] && !st.idle() {
			cands = append(cands, candidate{sessID: sid, pane: pane, st: st})
		}
	}
	c.mu.Unlock()

	for _, cand := range cands {
		cand.st.mu.Lock()
		agent := cand.st.agent
		if agent == "" && cand.st.bind != nil {
			agent = cand.st.bind.Agent
		}
		isService := cand.st.ocService
		boundSID := cand.st.sid
		if boundSID == "" && cand.st.bind != nil {
			boundSID = cand.st.bind.Session
		}
		cand.st.mu.Unlock()
		if agent != proto.PermissionAgentOpenCode || !isService {
			continue
		}
		if ocSID != "" && boundSID == ocSID {
			exact = append(exact, openCodePaneMatch{sessionID: cand.sessID, pane: cand.pane})
		} else if boundSID == "" || boundSID == convoNoSession {
			unbound = append(unbound, openCodePaneMatch{sessionID: cand.sessID, pane: cand.pane})
		}
	}
	return exact, unbound
}

func (s *Server) wakeMatchingOpenCodeSessions(ownerID, hostID int64, ocSessionID string) {
	if s == nil || s.events == nil || s.terms == nil {
		return
	}
	active := s.terms.Active(ownerID, hostID)
	if len(active) == 0 {
		return
	}
	byID := make(map[string]*term.Session, len(active))
	sessIDs := make(map[string]bool, len(active))
	for _, sess := range active {
		if sess == nil {
			continue
		}
		byID[sess.ID] = sess
		sessIDs[sess.ID] = true
	}
	exact, unbound := s.convos.openCodePanesForSession(sessIDs, ocSessionID)
	targets := exact
	if len(targets) == 0 {
		targets = unbound
	}
	for _, m := range targets {
		sess := byID[m.sessionID]
		if sess == nil {
			continue
		}
		if sess.CurrentPersistence() == "tmux" {
			s.events.WakeConvoForTmuxPermission(ownerID, hostID, sess.ID, m.pane)
		} else {
			s.events.WakeConvoForPermission(ownerID, hostID, sess.ID, m.pane)
		}
	}
}

func (s *Server) onOpenCodePermissionRequest(refs []gw.HostUserRef, req proto.PermissionRequestInfo) {
	if strings.TrimSpace(req.SessionID) == "" {
		return
	}
	for _, ref := range refs {
		if ref.UserID <= 0 || ref.HostID <= 0 {
			continue
		}
		if stored, _ := s.permHooks.upsertSessionRequestTracked(ref.UserID, ref.HostID, req); stored {
			s.wakeMatchingOpenCodeSessions(ref.UserID, ref.HostID, req.SessionID)
		}
	}
}

func (s *Server) onOpenCodePermissionResolved(refs []gw.HostUserRef, ev proto.PermissionResolvedEventData) {
	for _, ref := range refs {
		if ref.UserID <= 0 || ref.HostID <= 0 {
			continue
		}
		sid := s.permHooks.markSessionResolved(ref.UserID, ref.HostID, ev)
		if sid == "" {
			sid = ev.SessionID
		}
		s.wakeMatchingOpenCodeSessions(ref.UserID, ref.HostID, sid)
	}
}

func (s *Server) attachOpenCodeConversationPermission(sess *term.Session, st *convoState, ans *convoAnswer) {
	if s == nil || sess == nil || st == nil || ans == nil || st.sub {
		return
	}
	// --standalone OpenCode sessions (and OpenCode 1.x) do not use the shared
	// background service and stay on the screen path.
	if !st.ocService {
		return
	}
	ocSID := strings.TrimSpace(st.sid)
	if ocSID == "" && st.bind != nil {
		ocSID = strings.TrimSpace(st.bind.Session)
	}
	if !ocSessionID.MatchString(ocSID) {
		return
	}
	reqs, outcome := s.permHooks.matchAllForSession(sess.OwnerID, sess.HostID, proto.PermissionAgentOpenCode, ocSID)
	if len(reqs) > 0 {
		ans.PermissionRequests = reqs
		first := reqs[0]
		ans.PermissionRequest = &first
	} else {
		ans.PermissionOutcome = outcome
	}
}

func (s *Server) authorizeOpenCodePermission(sess *term.Session, pane string, req proto.PermissionRequestInfo) bool {
	if s == nil || sess == nil || strings.TrimSpace(req.SessionID) == "" {
		return false
	}
	st := s.convos.peek(convoStateKey(sess, pane))
	if st == nil {
		return false
	}
	st.mu.Lock()
	agent := st.agent
	if agent == "" && st.bind != nil {
		agent = st.bind.Agent
	}
	isService := st.ocService
	ocSID := strings.TrimSpace(st.sid)
	if ocSID == "" && st.bind != nil {
		ocSID = strings.TrimSpace(st.bind.Session)
	}
	st.mu.Unlock()
	return agent == proto.PermissionAgentOpenCode && isService && ocSID == req.SessionID
}

type ocFormWhen struct {
	Key   string `json:"key"`
	Op    string `json:"op"` // "eq" | "neq"
	Value any    `json:"value"`
}

type ocFormOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

type ocFormField struct {
	Key       string         `json:"key"`
	Type      string         `json:"type"` // string | number | integer | boolean | multiselect | external
	Required  bool           `json:"required"`
	Hidden    bool           `json:"hidden"`
	When      []ocFormWhen   `json:"when"`
	Format    string         `json:"format"`
	MinLength *int           `json:"minLength"`
	MaxLength *int           `json:"maxLength"`
	Pattern   string         `json:"pattern"`
	Options   []ocFormOption `json:"options"`
	Custom    bool           `json:"custom"`
	Minimum   *float64       `json:"minimum"`
	Maximum   *float64       `json:"maximum"`
	MinItems  *int           `json:"minItems"`
	MaxItems  *int           `json:"maxItems"`
}

var ocEmailRE = regexp.MustCompile(`^[^\s@]+@[^\s@]+\.[^\s@]+$`)
var ocDateRE = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

func ocFormFieldActive(f ocFormField, answer map[string]any) bool {
	if len(f.When) == 0 {
		return true
	}
	for _, w := range f.When {
		v, ok := answer[w.Key]
		if !ok || v == nil {
			return false
		}
		var hit bool
		if arr, isArr := v.([]string); isArr {
			wantStr, okStr := w.Value.(string)
			if okStr {
				for _, item := range arr {
					if item == wantStr {
						hit = true
						break
					}
				}
			}
		} else {
			hit = ocValuesEqual(v, w.Value)
		}
		switch w.Op {
		case "eq":
			if !hit {
				return false
			}
		case "neq":
			if hit {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func ocValuesEqual(a, b any) bool {
	switch av := a.(type) {
	case string:
		bv, ok := b.(string)
		return ok && av == bv
	case bool:
		bv, ok := b.(bool)
		return ok && av == bv
	case float64:
		bv, ok := b.(float64)
		return ok && av == bv
	default:
		return false
	}
}

func validateOpenCodeFormAnswer(fields []ocFormField, rawAnswer json.RawMessage) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(rawAnswer)
	if len(trimmed) == 0 || trimmed[0] != '{' || len(trimmed) > maxOCFormAnswerBytes {
		return nil, fmt.Errorf("answer must be a valid JSON object")
	}
	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &rawMap); err != nil {
		return nil, fmt.Errorf("answer must be a valid JSON object")
	}
	byKey := make(map[string]ocFormField, len(fields))
	for _, f := range fields {
		if f.Type == "external" {
			return nil, fmt.Errorf("form contains an external step that must be handled in the terminal")
		}
		byKey[f.Key] = f
	}
	for k := range rawMap {
		if _, ok := byKey[k]; !ok {
			return nil, fmt.Errorf("unknown form field %q", k)
		}
	}

	// First pass: decode typed values in field order so `when` conditions
	// evaluate against earlier normalized values (matching OpenCode's core/form.ts).
	parsed := make(map[string]any, len(rawMap))
	for _, f := range fields {
		rawVal, present := rawMap[f.Key]
		active := ocFormFieldActive(f, parsed)
		if !present || bytes.Equal(bytes.TrimSpace(rawVal), []byte("null")) {
			if f.Required && active {
				return nil, fmt.Errorf("missing required form field %q", f.Key)
			}
			continue
		}
		if !active {
			return nil, fmt.Errorf("form field %q is not active", f.Key)
		}
		val, err := validateOpenCodeFormFieldValue(f, rawVal)
		if err != nil {
			return nil, err
		}
		parsed[f.Key] = val
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(parsed); err != nil {
		return nil, err
	}
	return json.RawMessage(bytes.TrimRight(buf.Bytes(), "\n")), nil
}

func validateOpenCodeFormFieldValue(f ocFormField, raw json.RawMessage) (any, error) {
	switch f.Type {
	case "string":
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, fmt.Errorf("field %q must be a string", f.Key)
		}
		if !utf8.ValidString(s) {
			return nil, fmt.Errorf("field %q has invalid UTF-8", f.Key)
		}
		n := utf8.RuneCountInString(s)
		if n > maxPermAnswerText {
			return nil, fmt.Errorf("field %q is too long", f.Key)
		}
		if f.Required && len(s) == 0 {
			return nil, fmt.Errorf("missing required form field %q", f.Key)
		}
		if f.MinLength != nil && n < *f.MinLength {
			return nil, fmt.Errorf("field %q is too short", f.Key)
		}
		if f.MaxLength != nil && n > *f.MaxLength {
			return nil, fmt.Errorf("field %q is too long", f.Key)
		}
		if len(s) > 0 {
			switch f.Format {
			case "email":
				if !ocEmailRE.MatchString(s) {
					return nil, fmt.Errorf("field %q must be a valid email", f.Key)
				}
			case "uri":
				if u, err := url.Parse(s); err != nil || u.Scheme == "" {
					return nil, fmt.Errorf("field %q must be a valid URI", f.Key)
				}
			case "date":
				if !ocDateRE.MatchString(s) {
					return nil, fmt.Errorf("field %q must be a valid date", f.Key)
				}
				if _, err := time.Parse("2006-01-02", s); err != nil {
					return nil, fmt.Errorf("field %q must be a valid date", f.Key)
				}
			case "date-time":
				if _, err := time.Parse(time.RFC3339, s); err != nil {
					return nil, fmt.Errorf("field %q must be a valid date-time", f.Key)
				}
			}
		}
		if len(f.Options) > 0 && !f.Custom {
			ok := false
			for _, opt := range f.Options {
				if opt.Value == s {
					ok = true
					break
				}
			}
			if !ok {
				return nil, fmt.Errorf("invalid option for field %q", f.Key)
			}
		}
		return s, nil

	case "number", "integer":
		var num float64
		if err := json.Unmarshal(raw, &num); err != nil || math.IsNaN(num) || math.IsInf(num, 0) {
			return nil, fmt.Errorf("field %q must be a number", f.Key)
		}
		if f.Type == "integer" && math.Trunc(num) != num {
			return nil, fmt.Errorf("field %q must be an integer", f.Key)
		}
		if f.Minimum != nil && num < *f.Minimum {
			return nil, fmt.Errorf("field %q is too small", f.Key)
		}
		if f.Maximum != nil && num > *f.Maximum {
			return nil, fmt.Errorf("field %q is too large", f.Key)
		}
		return num, nil

	case "boolean":
		var v bool
		if err := json.Unmarshal(raw, &v); err != nil {
			return nil, fmt.Errorf("field %q must be a boolean", f.Key)
		}
		return v, nil

	case "multiselect":
		var arr []string
		if err := json.Unmarshal(raw, &arr); err != nil {
			return nil, fmt.Errorf("field %q must be a string array", f.Key)
		}
		if arr == nil {
			arr = []string{}
		}
		for _, item := range arr {
			if !utf8.ValidString(item) || utf8.RuneCountInString(item) > maxPermAnswerText {
				return nil, fmt.Errorf("invalid selection in field %q", f.Key)
			}
		}
		if f.Required && len(arr) == 0 {
			return nil, fmt.Errorf("missing required form field %q", f.Key)
		}
		if f.MinItems != nil && len(arr) < *f.MinItems {
			return nil, fmt.Errorf("too few selections for field %q", f.Key)
		}
		if f.MaxItems != nil && len(arr) > *f.MaxItems {
			return nil, fmt.Errorf("too many selections for field %q", f.Key)
		}
		if !f.Custom && len(f.Options) > 0 {
			allowed := make(map[string]struct{}, len(f.Options))
			for _, opt := range f.Options {
				allowed[opt.Value] = struct{}{}
			}
			for _, item := range arr {
				if _, ok := allowed[item]; !ok {
					return nil, fmt.Errorf("invalid option for field %q", f.Key)
				}
			}
		}
		return arr, nil

	default:
		return nil, fmt.Errorf("unsupported form field type %q", f.Type)
	}
}

func formatOpenCodePermissionDecision(req proto.PermissionRequestInfo, behavior, message string, rawAnswer json.RawMessage) (proto.PermissionDecideParams, error) {
	behavior = strings.TrimSpace(behavior)
	switch req.Kind {
	case "", proto.PermissionKindPermission:
		switch behavior {
		case proto.PermissionBehaviorOnce, proto.PermissionBehaviorAlways:
			if len(bytes.TrimSpace(rawAnswer)) > 0 {
				return proto.PermissionDecideParams{}, fmt.Errorf("answer is not allowed for permission decisions")
			}
			return proto.PermissionDecideParams{
				ID:       req.ID,
				Behavior: behavior,
			}, nil
		case proto.PermissionBehaviorReject:
			if len(bytes.TrimSpace(rawAnswer)) > 0 {
				return proto.PermissionDecideParams{}, fmt.Errorf("answer is not allowed for reject decisions")
			}
			if !utf8.ValidString(message) {
				return proto.PermissionDecideParams{}, fmt.Errorf("invalid message encoding")
			}
			msg := strings.TrimSpace(message)
			if utf8.RuneCountInString(msg) > maxPermDenyMessage {
				return proto.PermissionDecideParams{}, fmt.Errorf("reject message too long")
			}
			return proto.PermissionDecideParams{
				ID:       req.ID,
				Behavior: proto.PermissionBehaviorReject,
				Message:  msg,
			}, nil
		default:
			return proto.PermissionDecideParams{}, fmt.Errorf("behavior must be once, always, or reject")
		}

	case proto.PermissionKindForm:
		switch behavior {
		case proto.PermissionBehaviorCancel:
			if !utf8.ValidString(message) {
				return proto.PermissionDecideParams{}, fmt.Errorf("invalid message encoding")
			}
			msg := strings.TrimSpace(message)
			if utf8.RuneCountInString(msg) > maxPermDenyMessage {
				return proto.PermissionDecideParams{}, fmt.Errorf("cancel message too long")
			}
			return proto.PermissionDecideParams{
				ID:       req.ID,
				Behavior: proto.PermissionBehaviorCancel,
				Message:  msg,
			}, nil
		case proto.PermissionBehaviorAnswer:
			var formPayload struct {
				Fields []ocFormField `json:"fields"`
			}
			if err := json.Unmarshal(req.ToolInput, &formPayload); err != nil || len(formPayload.Fields) == 0 {
				return proto.PermissionDecideParams{}, fmt.Errorf("invalid opencode form payload")
			}
			cleanAnswer, err := validateOpenCodeFormAnswer(formPayload.Fields, rawAnswer)
			if err != nil {
				return proto.PermissionDecideParams{}, err
			}
			return proto.PermissionDecideParams{
				ID:       req.ID,
				Behavior: proto.PermissionBehaviorAnswer,
				Answer:   cleanAnswer,
			}, nil
		default:
			return proto.PermissionDecideParams{}, fmt.Errorf("behavior must be answer or cancel for forms")
		}

	default:
		return proto.PermissionDecideParams{}, fmt.Errorf("unsupported opencode request kind %q", req.Kind)
	}
}

func (s *Server) apiConversationOpenCodePermission(
	w http.ResponseWriter,
	r *http.Request,
	sess *term.Session,
	pane string,
	lookup permHookLookup,
	b permissionAnswerBody,
	behavior string,
) {
	if !s.authorizeOpenCodePermission(sess, pane, lookup.req) {
		writeError(w, http.StatusNotFound, "not_found", "permission request not found")
		return
	}

	auditDetail := func(decision, outcome, resolvedBy string) map[string]any {
		d := map[string]any{
			"session":  sess.ID,
			"agent":    proto.PermissionAgentOpenCode,
			"kind":     lookup.req.Kind,
			"tool":     lookup.req.ToolName,
			"decision": decision,
			"outcome":  outcome,
		}
		if resolvedBy != "" {
			d["resolved_by"] = resolvedBy
		}
		if sessTmuxID := sess.CurrentTmuxSessionID(); sessTmuxID != "" {
			d["tmux_session_id"] = sessTmuxID
		}
		return d
	}

	if !lookup.pending {
		s.audit(r, "session.permission_answer", sess.HostName, auditDetail(behavior, "already_resolved", lookup.reason))
		msg := "this permission request was already resolved"
		if lookup.reason == proto.PermissionReasonTerminal {
			msg = "already answered in the terminal"
		}
		writeErrorExtra(w, http.StatusConflict, "already_resolved", msg, map[string]any{
			"resolved_by": lookup.reason,
		})
		return
	}

	decideParams, err := formatOpenCodePermissionDecision(lookup.req, behavior, b.Message, b.Answer)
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
		if errors.As(err, &rpcErr) && rpcErr.Code == proto.ErrInvalidParams {
			writeError(w, http.StatusBadRequest, "bad_request", rpcErr.Message)
			return
		}
		if errors.As(err, &rpcErr) && rpcErr.Code == proto.ErrAlreadyResolved {
			reason := parsePermResolvedReason(rpcErr.Message)
			s.permHooks.markSessionResolved(sess.OwnerID, sess.HostID, proto.PermissionResolvedEventData{
				ID:        lookup.req.ID,
				AgentKind: proto.PermissionAgentOpenCode,
				Kind:      lookup.req.Kind,
				SessionID: lookup.req.SessionID,
				ToolName:  lookup.req.ToolName,
				Reason:    reason,
			})
			s.wakeMatchingOpenCodeSessions(sess.OwnerID, sess.HostID, lookup.req.SessionID)
			s.audit(r, "session.permission_answer", sess.HostName, auditDetail(decideParams.Behavior, "already_resolved", reason))
			msg := "this permission request was already resolved"
			if reason == proto.PermissionReasonTerminal {
				msg = "already answered in the terminal"
			}
			writeErrorExtra(w, http.StatusConflict, "already_resolved", msg, map[string]any{
				"resolved_by": reason,
			})
			return
		}
		if errors.As(err, &rpcErr) && rpcErr.Code == proto.ErrNotFound {
			s.permHooks.markSessionResolved(sess.OwnerID, sess.HostID, proto.PermissionResolvedEventData{
				ID:        lookup.req.ID,
				AgentKind: proto.PermissionAgentOpenCode,
				Kind:      lookup.req.Kind,
				SessionID: lookup.req.SessionID,
				ToolName:  lookup.req.ToolName,
				Reason:    proto.PermissionReasonClosed,
			})
			s.wakeMatchingOpenCodeSessions(sess.OwnerID, sess.HostID, lookup.req.SessionID)
			s.audit(r, "session.permission_answer", sess.HostName, auditDetail(decideParams.Behavior, "already_resolved", proto.PermissionReasonClosed))
			writeErrorExtra(w, http.StatusConflict, "already_resolved", "this permission request is no longer pending", map[string]any{
				"resolved_by": proto.PermissionReasonClosed,
			})
			return
		}
		if errors.Is(err, gw.ErrNotConnected) {
			_, affectedOC := s.permHooks.onHostDisconnectedWithSessions(sess.OwnerID, sess.HostID)
			for _, ocSID := range affectedOC {
				s.wakeMatchingOpenCodeSessions(sess.OwnerID, sess.HostID, ocSID)
			}
			s.audit(r, "session.permission_answer", sess.HostName, auditDetail(decideParams.Behavior, "hook_unavailable", ""))
			writeError(w, http.StatusConflict, "hook_unavailable", "helper daemon disconnected; answer in the terminal card")
			return
		}
		s.audit(r, "session.permission_answer", sess.HostName, auditDetail(decideParams.Behavior, "failed", ""))
		writeError(w, http.StatusBadGateway, "host_error", "could not deliver decision to host")
		return
	}

	s.permHooks.markSessionResolved(sess.OwnerID, sess.HostID, proto.PermissionResolvedEventData{
		ID:        lookup.req.ID,
		AgentKind: proto.PermissionAgentOpenCode,
		Kind:      lookup.req.Kind,
		SessionID: lookup.req.SessionID,
		ToolName:  lookup.req.ToolName,
		Reason:    proto.PermissionReasonCorral,
		Behavior:  decideParams.Behavior,
	})
	s.wakeMatchingOpenCodeSessions(sess.OwnerID, sess.HostID, lookup.req.SessionID)
	s.audit(r, "session.permission_answer", sess.HostName, auditDetail(decideParams.Behavior, "answered", ""))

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
