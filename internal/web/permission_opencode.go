package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

const (
	maxOCFormAnswerBytes = 64 << 10

	// JavaScript IEEE-754 safe integer bounds (OpenCode parses form JSON in JS).
	ocMinSafeInteger int64 = -(1<<53 - 1)
	ocMaxSafeInteger int64 = 1<<53 - 1

	ocBridgeNudgeInterval = 10 * time.Second
)

var (
	errOpenCodeSessionUnverified = errors.New("opencode live session could not be verified")
	errOpenCodeSessionMismatch   = errors.New("opencode live session does not match request")
)

func isOpenCodeDecisionBehavior(behavior string) bool {
	switch behavior {
	case proto.PermissionBehaviorOnce,
		proto.PermissionBehaviorAlways,
		proto.PermissionBehaviorReject,
		proto.PermissionBehaviorAnswer,
		proto.PermissionBehaviorCancel:
		return true
	default:
		return false
	}
}

type openCodePaneMatch struct {
	sessionID string
	pane      string
}

type openCodePaneCandidate struct {
	sessID string
	pane   string
	st     *convoState
}

func classifyOpenCodeCandidateLocked(cand openCodePaneCandidate, ocSID string) (isExact, isUnbound bool) {
	agent := cand.st.agent
	if agent == "" && cand.st.bind != nil {
		agent = cand.st.bind.Agent
	}
	isService := cand.st.ocService
	sub := cand.st.sub
	reason := cand.st.reason
	boundSID := cand.st.sid
	if boundSID == "" && cand.st.bind != nil {
		boundSID = cand.st.bind.Session
	}
	if sub || reason != "" || agent != proto.PermissionAgentOpenCode || !isService {
		return false, false
	}
	if ocSID != "" && boundSID == ocSID {
		return true, false
	}
	if boundSID == "" || boundSID == convoNoSession {
		return false, true
	}
	return false, false
}

// openCodePanesForSession inspects active conversation states without blocking
// on any pane whose st.mu is currently held by an in-flight RPC/SSH read.
// Busy panes are returned separately so callers can wake them asynchronously
// without stalling the corrald event dispatch loop.
func (c *convoStates) openCodePanesForSession(sessIDs map[string]bool, ocSID string) (exact []openCodePaneMatch, unbound []openCodePaneMatch, busy []openCodePaneCandidate) {
	if c == nil || len(sessIDs) == 0 {
		return nil, nil, nil
	}
	c.mu.Lock()
	var cands []openCodePaneCandidate
	for k, st := range c.m {
		sid, pane, _ := strings.Cut(k, "\x00")
		if pane != "" && sessIDs[sid] && !st.idle() {
			cands = append(cands, openCodePaneCandidate{sessID: sid, pane: pane, st: st})
		}
	}
	c.mu.Unlock()

	for _, cand := range cands {
		if !cand.st.mu.TryLock() {
			busy = append(busy, cand)
			continue
		}
		isExact, isUnbound := classifyOpenCodeCandidateLocked(cand, ocSID)
		cand.st.mu.Unlock()
		if isExact {
			exact = append(exact, openCodePaneMatch{sessionID: cand.sessID, pane: cand.pane})
		} else if isUnbound {
			unbound = append(unbound, openCodePaneMatch{sessionID: cand.sessID, pane: cand.pane})
		}
	}
	return exact, unbound, busy
}

var ocBusyWakeSem = make(chan struct{}, 8)

func (s *Server) wakeOpenCodeTargets(ownerID, hostID int64, byID map[string]*term.Session, targets []openCodePaneMatch) {
	for _, m := range targets {
		sess := byID[m.sessionID]
		if sess == nil || m.pane == "" || !validSessionPane(sess.CurrentPersistence(), m.pane) {
			continue
		}
		if sess.CurrentPersistence() == "tmux" {
			s.events.WakeConvoForTmuxPermission(ownerID, hostID, sess.ID, m.pane)
		} else if sess.CurrentPersistence() == store.PersistHerdr {
			s.events.WakeConvoForPermission(ownerID, hostID, sess.ID, m.pane)
		}
	}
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
	exact, unbound, busy := s.convos.openCodePanesForSession(sessIDs, ocSessionID)
	targets := exact
	if len(targets) == 0 {
		targets = unbound
	}
	s.wakeOpenCodeTargets(ownerID, hostID, byID, targets)
	if len(busy) > 0 && len(exact) == 0 {
		select {
		case ocBusyWakeSem <- struct{}{}:
			go func() {
				defer func() { <-ocBusyWakeSem }()
				var bExact, bUnbound []openCodePaneMatch
				for _, cand := range busy {
					cand.st.mu.Lock()
					isExact, isUnbound := classifyOpenCodeCandidateLocked(cand, ocSessionID)
					cand.st.mu.Unlock()
					if isExact {
						bExact = append(bExact, openCodePaneMatch{sessionID: cand.sessID, pane: cand.pane})
					} else if isUnbound {
						bUnbound = append(bUnbound, openCodePaneMatch{sessionID: cand.sessID, pane: cand.pane})
					}
				}
				if len(bExact) > 0 {
					s.wakeOpenCodeTargets(ownerID, hostID, byID, bExact)
				} else if len(targets) == 0 && len(bUnbound) > 0 {
					s.wakeOpenCodeTargets(ownerID, hostID, byID, bUnbound)
				}
			}()
		default:
		}
	}
}

// openCodePermissionAllowed reports whether OpenCode structured permission
// cards may be stored, displayed, or acted on for (ownerID, hostID). When
// corrald is configured (or admin-disabled), the host must have consented to
// the OpenCode scope and advertise FeaturePermissionOpenCode.
func (s *Server) openCodePermissionAllowed(ownerID, hostID int64) bool {
	if s == nil || ownerID <= 0 || hostID <= 0 {
		return false
	}
	if s.corrald != nil && (s.corrald.Available() || s.corrald.AdminDisabled()) {
		return s.corrald.SupportsOpenCodePermission(ownerID, hostID)
	}
	return true
}

func hasOpenCodePermissionRequests(reqs []convoPermissionRequest) bool {
	for _, req := range reqs {
		if proto.NormalizePermissionAgentKind(req.AgentKind) == proto.PermissionAgentOpenCode {
			return true
		}
	}
	return false
}

func stripOpenCodePermissionRequests(ans *convoAnswer) {
	if ans == nil || len(ans.PermissionRequests) == 0 {
		return
	}
	kept := ans.PermissionRequests[:0]
	for _, req := range ans.PermissionRequests {
		if proto.NormalizePermissionAgentKind(req.AgentKind) == proto.PermissionAgentOpenCode {
			continue
		}
		kept = append(kept, req)
	}
	if len(kept) == 0 {
		ans.PermissionRequests = nil
		ans.PermissionRequest = nil
		return
	}
	ans.PermissionRequests = kept
	first := kept[0]
	ans.PermissionRequest = &first
}

func (s *Server) markConvoRelocNow(sess *term.Session, pane string) {
	if s == nil || sess == nil {
		return
	}
	if st := s.convos.peek(convoStateKey(sess, pane)); st != nil {
		st.relocAfter.Store(time.Now().UnixNano())
	}
}

// verifyOpenCodeSessionLive performs a live (non-cached) check on both tmux
// and herdr that pane currently runs a service-backed OpenCode 2.x process on
// wantSID. Any mismatch or inability to verify fails closed.
func (s *Server) verifyOpenCodeSessionLive(ctx context.Context, sess *term.Session, pane, wantSID string) error {
	if s == nil || sess == nil || pane == "" || !ocSessionID.MatchString(wantSID) {
		return errOpenCodeSessionUnverified
	}
	persistence := sess.CurrentPersistence()
	if (persistence != "tmux" && persistence != store.PersistHerdr) || !validSessionPane(persistence, pane) {
		return errOpenCodeSessionUnverified
	}
	if s.verifyOCSessionLiveFn != nil {
		return s.verifyOCSessionLiveFn(ctx, sess, pane, wantSID)
	}
	if sess.Client() == nil {
		return errOpenCodeSessionUnverified
	}
	cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	if persistence == "tmux" {
		chk, err := s.checkTmuxPaneLive(cctx, sess, pane, false)
		if err != nil {
			return err
		}
		id := s.ensureTmuxTarget(cctx, sess)
		tmuxName := sess.CurrentTmuxSession()
		params := proto.AgentLocateParams{
			Mode:          "tmux",
			TmuxName:      tmuxName,
			TmuxPane:      pane,
			TmuxSessionID: id.SessionID,
			TmuxServerPID: id.ServerPID,
			TmuxSocket:    id.SocketPath,
			Only:          "opencode",
		}
		out, ok := s.tryCorraldLocate(cctx, sess, params)
		if !ok {
			cmd := convoLocateWithSession("tmux", tmuxName, pane, "", "opencode", id.SessionID, id.ServerPID, id.SocketPath)
			res, serr := sshx.Exec(cctx, sess.Client(), cmd, convoLocateMax, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
			if serr != nil {
				return serr
			}
			out = res.Out
		}
		l := parseConvoLocate(string(out))
		if l.noProc {
			return errOpenCodeSessionUnverified
		}
		if l.paneOther {
			s.revokeTmuxPaneState(sess, pane)
			s.nudgeTmuxWatch(sess)
			return errPaneForbidden
		}
		if l.paneMissing {
			s.revokeTmuxPaneState(sess, pane)
			s.nudgeTmuxWatch(sess)
			return errPaneMissing
		}
		if l.tmuxPID == "" {
			l.tmuxPID = chk.tmuxPID
		}
		if l.paneTTY == "" {
			l.paneTTY = chk.paneTTY
		}
		if l.paneTitle == "" {
			l.paneTitle = chk.paneTitle
		}
		p := pickConvoProc(l.procs, "tmux", pane, "", l.tmuxPID, l.paneTTY, "")
		if p == nil || p.agent != "opencode" || !p.ocService {
			s.markConvoRelocNow(sess, pane)
			return errOpenCodeSessionMismatch
		}
		sid, why, err := s.ocSessionOfInteractive(cctx, sess, p, pane, l, true)
		if err != nil {
			return err
		}
		if why != "" || !ocSessionID.MatchString(sid) {
			return errOpenCodeSessionUnverified
		}
		if sid != wantSID {
			s.markConvoRelocNow(sess, pane)
			return errOpenCodeSessionMismatch
		}
		return nil
	}

	// herdr live session verification.
	socket := s.herdrSocks.get(sess.ID)
	if socket == "" {
		return errOpenCodeSessionUnverified
	}
	hc, err := herdr.DialWait(cctx, sess.Client(), socket, 2*time.Second)
	if err != nil {
		return err
	}
	liveSnap, err := hc.Snapshot(cctx)
	_ = hc.Close()
	if err != nil || liveSnap == nil {
		return errOpenCodeSessionUnverified
	}
	paneFound := false
	for _, list := range [][]herdr.Pane{liveSnap.Agents, liveSnap.Panes} {
		for _, hp := range list {
			if hp.ID == pane {
				paneFound = true
				break
			}
		}
		if paneFound {
			break
		}
	}
	if !paneFound {
		s.markConvoRelocNow(sess, pane)
		return errOpenCodeSessionMismatch
	}
	params := proto.AgentLocateParams{Mode: "herdr", Only: "opencode"}
	out, ok := s.tryCorraldLocate(cctx, sess, params)
	if !ok {
		res, serr := sshx.Exec(cctx, sess.Client(), convoLocateOpenCodeCommand("herdr", ""), convoLocateMax, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
		if serr != nil {
			return serr
		}
		out = res.Out
	}
	l := parseConvoLocate(string(out))
	if l.noProc {
		return errOpenCodeSessionUnverified
	}
	p := pickConvoProc(l.procs, "herdr", pane, socket, "", "", "")
	if p == nil || p.agent != "opencode" || !p.ocService {
		s.markConvoRelocNow(sess, pane)
		return errOpenCodeSessionMismatch
	}
	sid, why, err := s.ocSessionOfInteractiveWithHerdrSnap(cctx, sess, p, pane, l, liveSnap, true)
	if err != nil {
		return err
	}
	if why != "" || !ocSessionID.MatchString(sid) {
		return errOpenCodeSessionUnverified
	}
	if sid != wantSID {
		s.markConvoRelocNow(sess, pane)
		return errOpenCodeSessionMismatch
	}
	return nil
}

// openCodeBridgeNudger throttles best-effort corrald agent.locate(Only:"opencode")
// calls triggered from tmux watchers / tmux conversation reads so corrald's
// OpenCodeBridge starts even when tmux scans run over SSH.
type openCodeBridgeNudger struct {
	mu   sync.Mutex
	last map[permScopeKey]time.Time
}

func (n *openCodeBridgeNudger) allow(ownerID, hostID int64, now time.Time) bool {
	if n == nil || ownerID <= 0 || hostID <= 0 {
		return false
	}
	k := permScopeKey{ownerID: ownerID, hostID: hostID}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.last == nil {
		n.last = make(map[permScopeKey]time.Time)
	}
	if prev, ok := n.last[k]; ok && now.Sub(prev) < ocBridgeNudgeInterval {
		return false
	}
	n.last[k] = now
	return true
}

func (n *openCodeBridgeNudger) forgetHost(ownerID, hostID int64) {
	if n == nil || ownerID <= 0 || hostID <= 0 {
		return
	}
	n.mu.Lock()
	delete(n.last, permScopeKey{ownerID: ownerID, hostID: hostID})
	n.mu.Unlock()
}

func (n *openCodeBridgeNudger) forgetUser(ownerID int64) {
	if n == nil || ownerID <= 0 {
		return
	}
	n.mu.Lock()
	for k := range n.last {
		if k.ownerID == ownerID {
			delete(n.last, k)
		}
	}
	n.mu.Unlock()
}

func (s *Server) nudgeOpenCodeBridge(ownerID, hostID int64) {
	if s == nil || s.closed.Load() || s.corrald == nil || ownerID <= 0 || hostID <= 0 {
		return
	}
	if !s.corrald.SupportsOpenCodePermission(ownerID, hostID) {
		return
	}
	cl, ok := s.CorraldClient(ownerID, hostID, "locate")
	if !ok || cl == nil {
		return
	}
	if !s.ocBridgeNudge.allow(ownerID, hostID, time.Now()) {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, _ = cl.Locate(ctx, proto.AgentLocateParams{Only: "opencode"})
	}()
}

func (s *Server) authorizeOpenCodePermission(sess *term.Session, pane string, req proto.PermissionRequestInfo) bool {
	if s == nil || sess == nil || strings.TrimSpace(req.SessionID) == "" {
		return false
	}
	if !s.openCodePermissionAllowed(sess.OwnerID, sess.HostID) {
		return false
	}
	persistence := sess.CurrentPersistence()
	if persistence != "tmux" && persistence != store.PersistHerdr {
		return false
	}
	if pane == "" || !validSessionPane(persistence, pane) {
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
	sub := st.sub
	reason := st.reason
	ocSID := strings.TrimSpace(st.sid)
	if ocSID == "" && st.bind != nil {
		ocSID = strings.TrimSpace(st.bind.Session)
	}
	st.mu.Unlock()
	return !sub && reason == "" && agent == proto.PermissionAgentOpenCode && isService && ocSessionID.MatchString(ocSID) && ocSID == req.SessionID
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
	Minimum   *json.Number   `json:"minimum"`
	Maximum   *json.Number   `json:"maximum"`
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

func ocNumericRat(v any) (*big.Rat, bool) {
	switch n := v.(type) {
	case *big.Rat:
		return n, n != nil
	case int64:
		return new(big.Rat).SetInt64(n), true
	case int:
		return new(big.Rat).SetInt64(int64(n)), true
	case json.Number:
		r, ok := new(big.Rat).SetString(strings.TrimSpace(n.String()))
		return r, ok
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) {
			return nil, false
		}
		r := new(big.Rat).SetFloat64(n)
		return r, r != nil
	default:
		return nil, false
	}
}

func ocValuesEqual(a, b any) bool {
	if ar, okA := ocNumericRat(a); okA {
		if br, okB := ocNumericRat(b); okB {
			return ar.Cmp(br) == 0
		}
		return false
	}
	switch av := a.(type) {
	case string:
		bv, ok := b.(string)
		return ok && av == bv
	case bool:
		bv, ok := b.(bool)
		return ok && av == bv
	default:
		return false
	}
}

func decodeOCRawObject(trimmed []byte) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("answer must be a valid JSON object")
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, fmt.Errorf("answer must be a valid JSON object")
	}
	out := make(map[string]json.RawMessage)
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("answer must be a valid JSON object")
		}
		key, ok := kt.(string)
		if !ok {
			return nil, fmt.Errorf("answer must be a valid JSON object")
		}
		if _, dup := out[key]; dup {
			return nil, fmt.Errorf("duplicate form field %q", key)
		}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return nil, fmt.Errorf("answer must be a valid JSON object")
		}
		out[key] = val
	}
	if _, err := dec.Token(); err != nil {
		return nil, fmt.Errorf("answer must be a valid JSON object")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("answer must be a valid JSON object")
	}
	return out, nil
}

func decodeOCJSONNumber(raw json.RawMessage) (json.Number, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return "", fmt.Errorf("invalid number")
	}
	if _, err := dec.Token(); err != io.EOF {
		return "", fmt.Errorf("invalid number")
	}
	num, ok := v.(json.Number)
	if !ok {
		return "", fmt.Errorf("invalid number")
	}
	return num, nil
}

func parseOCBoundRat(n *json.Number) (*big.Rat, bool) {
	if n == nil {
		return nil, false
	}
	s := strings.TrimSpace(n.String())
	if s == "" {
		return nil, false
	}
	return new(big.Rat).SetString(s)
}

func validateOpenCodeFormAnswer(fields []ocFormField, rawAnswer json.RawMessage) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(rawAnswer)
	if len(trimmed) == 0 || trimmed[0] != '{' || len(trimmed) > maxOCFormAnswerBytes {
		return nil, fmt.Errorf("answer must be a valid JSON object")
	}
	rawMap, err := decodeOCRawObject(trimmed)
	if err != nil {
		return nil, err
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
	// evaluate against earlier exact decimal/typed values (matching host and OpenCode).
	parsed := make(map[string]any, len(rawMap))
	whenVals := make(map[string]any, len(rawMap))
	for _, f := range fields {
		rawVal, present := rawMap[f.Key]
		active := ocFormFieldActive(f, whenVals)
		if !present {
			if f.Required && active {
				return nil, fmt.Errorf("missing required form field %q", f.Key)
			}
			continue
		}
		if !active {
			return nil, fmt.Errorf("form field %q is not active", f.Key)
		}
		if bytes.Equal(bytes.TrimSpace(rawVal), []byte("null")) {
			return nil, fmt.Errorf("field %q cannot be null", f.Key)
		}
		val, cmpVal, err := validateOpenCodeFormFieldValue(f, rawVal)
		if err != nil {
			return nil, err
		}
		parsed[f.Key] = val
		whenVals[f.Key] = cmpVal
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(parsed); err != nil {
		return nil, err
	}
	return json.RawMessage(bytes.TrimRight(buf.Bytes(), "\n")), nil
}

func validateOpenCodeFormFieldValue(f ocFormField, raw json.RawMessage) (any, any, error) {
	switch f.Type {
	case "string":
		tr := bytes.TrimSpace(raw)
		if len(tr) == 0 || tr[0] != '"' {
			return nil, nil, fmt.Errorf("field %q must be a string", f.Key)
		}
		var s string
		if err := json.Unmarshal(tr, &s); err != nil {
			return nil, nil, fmt.Errorf("field %q must be a string", f.Key)
		}
		if !utf8.ValidString(s) {
			return nil, nil, fmt.Errorf("field %q has invalid UTF-8", f.Key)
		}
		n := utf8.RuneCountInString(s)
		if n > maxPermAnswerText {
			return nil, nil, fmt.Errorf("field %q is too long", f.Key)
		}
		if f.Required && len(s) == 0 {
			return nil, nil, fmt.Errorf("missing required form field %q", f.Key)
		}
		if f.MinLength != nil && n < *f.MinLength {
			return nil, nil, fmt.Errorf("field %q is too short", f.Key)
		}
		if f.MaxLength != nil && n > *f.MaxLength {
			return nil, nil, fmt.Errorf("field %q is too long", f.Key)
		}
		if len(s) > 0 {
			switch f.Format {
			case "email":
				if !ocEmailRE.MatchString(s) {
					return nil, nil, fmt.Errorf("field %q must be a valid email", f.Key)
				}
			case "uri":
				if u, err := url.Parse(s); err != nil || u.Scheme == "" {
					return nil, nil, fmt.Errorf("field %q must be a valid URI", f.Key)
				}
			case "date":
				if !ocDateRE.MatchString(s) {
					return nil, nil, fmt.Errorf("field %q must be a valid date", f.Key)
				}
				if _, err := time.Parse("2006-01-02", s); err != nil {
					return nil, nil, fmt.Errorf("field %q must be a valid date", f.Key)
				}
			case "date-time":
				if _, err := time.Parse(time.RFC3339, s); err != nil {
					return nil, nil, fmt.Errorf("field %q must be a valid date-time", f.Key)
				}
			}
			if f.Pattern != "" {
				if re, err := regexp.Compile(f.Pattern); err == nil && !re.MatchString(s) {
					return nil, nil, fmt.Errorf("field %q does not match required pattern", f.Key)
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
				return nil, nil, fmt.Errorf("invalid option for field %q", f.Key)
			}
		}
		return s, s, nil

	case "integer":
		num, err := decodeOCJSONNumber(raw)
		if err != nil {
			return nil, nil, fmt.Errorf("field %q must be an integer", f.Key)
		}
		rat, ok := new(big.Rat).SetString(strings.TrimSpace(num.String()))
		if !ok || !rat.IsInt() || !rat.Num().IsInt64() {
			return nil, nil, fmt.Errorf("field %q must be an integer", f.Key)
		}
		iv := rat.Num().Int64()
		if iv < ocMinSafeInteger || iv > ocMaxSafeInteger {
			return nil, nil, fmt.Errorf("field %q is outside safe integer range", f.Key)
		}
		if minR, hasMin := parseOCBoundRat(f.Minimum); hasMin && rat.Cmp(minR) < 0 {
			return nil, nil, fmt.Errorf("field %q is too small", f.Key)
		}
		if maxR, hasMax := parseOCBoundRat(f.Maximum); hasMax && rat.Cmp(maxR) > 0 {
			return nil, nil, fmt.Errorf("field %q is too large", f.Key)
		}
		return iv, iv, nil

	case "number":
		num, err := decodeOCJSONNumber(raw)
		if err != nil {
			return nil, nil, fmt.Errorf("field %q must be a number", f.Key)
		}
		fval, err := num.Float64()
		if err != nil || math.IsNaN(fval) || math.IsInf(fval, 0) {
			return nil, nil, fmt.Errorf("field %q must be a number", f.Key)
		}
		rat, ok := new(big.Rat).SetString(strings.TrimSpace(num.String()))
		if !ok {
			return nil, nil, fmt.Errorf("field %q must be a number", f.Key)
		}
		if minR, hasMin := parseOCBoundRat(f.Minimum); hasMin && rat.Cmp(minR) < 0 {
			return nil, nil, fmt.Errorf("field %q is too small", f.Key)
		}
		if maxR, hasMax := parseOCBoundRat(f.Maximum); hasMax && rat.Cmp(maxR) > 0 {
			return nil, nil, fmt.Errorf("field %q is too large", f.Key)
		}
		return fval, rat, nil

	case "boolean":
		tr := bytes.TrimSpace(raw)
		if !bytes.Equal(tr, []byte("true")) && !bytes.Equal(tr, []byte("false")) {
			return nil, nil, fmt.Errorf("field %q must be a boolean", f.Key)
		}
		var v bool
		if err := json.Unmarshal(tr, &v); err != nil {
			return nil, nil, fmt.Errorf("field %q must be a boolean", f.Key)
		}
		return v, v, nil

	case "multiselect":
		tr := bytes.TrimSpace(raw)
		if len(tr) == 0 || tr[0] != '[' {
			return nil, nil, fmt.Errorf("field %q must be a string array", f.Key)
		}
		var rawItems []json.RawMessage
		if err := json.Unmarshal(tr, &rawItems); err != nil {
			return nil, nil, fmt.Errorf("field %q must be a string array", f.Key)
		}
		arr := make([]string, 0, len(rawItems))
		for _, rawItem := range rawItems {
			itr := bytes.TrimSpace(rawItem)
			if len(itr) == 0 || itr[0] != '"' {
				return nil, nil, fmt.Errorf("field %q must be a string array", f.Key)
			}
			var item string
			if err := json.Unmarshal(itr, &item); err != nil {
				return nil, nil, fmt.Errorf("field %q must be a string array", f.Key)
			}
			if !utf8.ValidString(item) || utf8.RuneCountInString(item) > maxPermAnswerText {
				return nil, nil, fmt.Errorf("invalid selection in field %q", f.Key)
			}
			arr = append(arr, item)
		}
		if f.Required && len(arr) == 0 {
			return nil, nil, fmt.Errorf("missing required form field %q", f.Key)
		}
		if f.MinItems != nil && len(arr) < *f.MinItems {
			return nil, nil, fmt.Errorf("too few selections for field %q", f.Key)
		}
		if f.MaxItems != nil && len(arr) > *f.MaxItems {
			return nil, nil, fmt.Errorf("too many selections for field %q", f.Key)
		}
		if !f.Custom {
			allowed := make(map[string]struct{}, len(f.Options))
			for _, opt := range f.Options {
				allowed[opt.Value] = struct{}{}
			}
			for _, item := range arr {
				if _, ok := allowed[item]; !ok {
					return nil, nil, fmt.Errorf("invalid option for field %q", f.Key)
				}
			}
		}
		return arr, arr, nil

	default:
		return nil, nil, fmt.Errorf("unsupported form field type %q", f.Type)
	}
}

func openCodePermissionHasSave(toolInput json.RawMessage) bool {
	if len(bytes.TrimSpace(toolInput)) == 0 {
		return false
	}
	var payload struct {
		Save []string `json:"save"`
	}
	if err := json.Unmarshal(toolInput, &payload); err != nil {
		return false
	}
	for _, s := range payload.Save {
		if strings.TrimSpace(s) != "" {
			return true
		}
	}
	return false
}

func formatOpenCodePermissionDecision(req proto.PermissionRequestInfo, b permissionAnswerBody) (proto.PermissionDecideParams, error) {
	behavior := strings.TrimSpace(b.Behavior)
	if len(b.Answers) > 0 || len(b.FormValues) > 0 || strings.TrimSpace(b.Mode) != "" {
		return proto.PermissionDecideParams{}, fmt.Errorf("answers, form_values, and mode are not allowed for OpenCode requests")
	}
	switch req.Kind {
	case "", proto.PermissionKindPermission:
		switch behavior {
		case proto.PermissionBehaviorOnce:
			if len(bytes.TrimSpace(b.Answer)) > 0 {
				return proto.PermissionDecideParams{}, fmt.Errorf("answer is not allowed for permission decisions")
			}
			if strings.TrimSpace(b.Message) != "" {
				return proto.PermissionDecideParams{}, fmt.Errorf("message is only allowed for reject decisions")
			}
			return proto.PermissionDecideParams{
				ID:       req.ID,
				Behavior: behavior,
			}, nil
		case proto.PermissionBehaviorAlways:
			if !openCodePermissionHasSave(req.ToolInput) {
				return proto.PermissionDecideParams{}, fmt.Errorf("always allow is not available for this permission request")
			}
			if len(bytes.TrimSpace(b.Answer)) > 0 {
				return proto.PermissionDecideParams{}, fmt.Errorf("answer is not allowed for permission decisions")
			}
			if strings.TrimSpace(b.Message) != "" {
				return proto.PermissionDecideParams{}, fmt.Errorf("message is only allowed for reject decisions")
			}
			return proto.PermissionDecideParams{
				ID:       req.ID,
				Behavior: behavior,
			}, nil
		case proto.PermissionBehaviorReject:
			if len(bytes.TrimSpace(b.Answer)) > 0 {
				return proto.PermissionDecideParams{}, fmt.Errorf("answer is not allowed for reject decisions")
			}
			if !utf8.ValidString(b.Message) {
				return proto.PermissionDecideParams{}, fmt.Errorf("invalid message encoding")
			}
			msg := strings.TrimSpace(b.Message)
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
			if len(bytes.TrimSpace(b.Answer)) > 0 {
				return proto.PermissionDecideParams{}, fmt.Errorf("answer is not allowed for cancel decisions")
			}
			if !utf8.ValidString(b.Message) {
				return proto.PermissionDecideParams{}, fmt.Errorf("invalid message encoding")
			}
			msg := strings.TrimSpace(b.Message)
			if utf8.RuneCountInString(msg) > maxPermDenyMessage {
				return proto.PermissionDecideParams{}, fmt.Errorf("cancel message too long")
			}
			return proto.PermissionDecideParams{
				ID:       req.ID,
				Behavior: proto.PermissionBehaviorCancel,
				Message:  msg,
			}, nil
		case proto.PermissionBehaviorAnswer:
			if strings.TrimSpace(b.Message) != "" {
				return proto.PermissionDecideParams{}, fmt.Errorf("message is not allowed for form answers")
			}
			var formPayload struct {
				Fields []ocFormField `json:"fields"`
			}
			dec := json.NewDecoder(bytes.NewReader(req.ToolInput))
			dec.UseNumber()
			if err := dec.Decode(&formPayload); err != nil || len(formPayload.Fields) == 0 {
				return proto.PermissionDecideParams{}, fmt.Errorf("invalid opencode form payload")
			}
			cleanAnswer, err := validateOpenCodeFormAnswer(formPayload.Fields, b.Answer)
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
