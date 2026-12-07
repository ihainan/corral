package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/big"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

const maxOCFormAnswerBytes = 64 << 10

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
		if pane != "" && sessIDs[sid] && !st.idle() {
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
		sub := cand.st.sub
		reason := cand.st.reason
		boundSID := cand.st.sid
		if boundSID == "" && cand.st.bind != nil {
			boundSID = cand.st.bind.Session
		}
		cand.st.mu.Unlock()
		if sub || reason != "" || agent != proto.PermissionAgentOpenCode || !isService {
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

func (s *Server) authorizeOpenCodePermission(sess *term.Session, pane string, req proto.PermissionRequestInfo) bool {
	if s == nil || sess == nil || strings.TrimSpace(req.SessionID) == "" {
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
	// evaluate against earlier normalized values (matching OpenCode's core/form.ts).
	parsed := make(map[string]any, len(rawMap))
	for _, f := range fields {
		rawVal, present := rawMap[f.Key]
		active := ocFormFieldActive(f, parsed)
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
			if f.Pattern != "" {
				if re, err := regexp.Compile(f.Pattern); err == nil && !re.MatchString(s) {
					return nil, fmt.Errorf("field %q does not match required pattern", f.Key)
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

	case "integer":
		num, err := decodeOCJSONNumber(raw)
		if err != nil {
			return nil, fmt.Errorf("field %q must be an integer", f.Key)
		}
		rat, ok := new(big.Rat).SetString(strings.TrimSpace(num.String()))
		if !ok || !rat.IsInt() || !rat.Num().IsInt64() {
			return nil, fmt.Errorf("field %q must be an integer", f.Key)
		}
		if minR, hasMin := parseOCBoundRat(f.Minimum); hasMin && rat.Cmp(minR) < 0 {
			return nil, fmt.Errorf("field %q is too small", f.Key)
		}
		if maxR, hasMax := parseOCBoundRat(f.Maximum); hasMax && rat.Cmp(maxR) > 0 {
			return nil, fmt.Errorf("field %q is too large", f.Key)
		}
		return rat.Num().Int64(), nil

	case "number":
		num, err := decodeOCJSONNumber(raw)
		if err != nil {
			return nil, fmt.Errorf("field %q must be a number", f.Key)
		}
		fval, err := num.Float64()
		if err != nil || math.IsNaN(fval) || math.IsInf(fval, 0) {
			return nil, fmt.Errorf("field %q must be a number", f.Key)
		}
		rat, ok := new(big.Rat).SetString(strings.TrimSpace(num.String()))
		if !ok {
			return nil, fmt.Errorf("field %q must be a number", f.Key)
		}
		if minR, hasMin := parseOCBoundRat(f.Minimum); hasMin && rat.Cmp(minR) < 0 {
			return nil, fmt.Errorf("field %q is too small", f.Key)
		}
		if maxR, hasMax := parseOCBoundRat(f.Maximum); hasMax && rat.Cmp(maxR) > 0 {
			return nil, fmt.Errorf("field %q is too large", f.Key)
		}
		return fval, nil

	case "boolean":
		var v bool
		if err := json.Unmarshal(raw, &v); err != nil {
			return nil, fmt.Errorf("field %q must be a boolean", f.Key)
		}
		return v, nil

	case "multiselect":
		var rawItems []json.RawMessage
		if err := json.Unmarshal(raw, &rawItems); err != nil {
			return nil, fmt.Errorf("field %q must be a string array", f.Key)
		}
		arr := make([]string, 0, len(rawItems))
		for _, rawItem := range rawItems {
			tr := bytes.TrimSpace(rawItem)
			if len(tr) == 0 || tr[0] != '"' {
				return nil, fmt.Errorf("field %q must be a string array", f.Key)
			}
			var item string
			if err := json.Unmarshal(tr, &item); err != nil {
				return nil, fmt.Errorf("field %q must be a string array", f.Key)
			}
			if !utf8.ValidString(item) || utf8.RuneCountInString(item) > maxPermAnswerText {
				return nil, fmt.Errorf("invalid selection in field %q", f.Key)
			}
			arr = append(arr, item)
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
		if !f.Custom {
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

func formatOpenCodePermissionDecision(req proto.PermissionRequestInfo, b permissionAnswerBody) (proto.PermissionDecideParams, error) {
	behavior := strings.TrimSpace(b.Behavior)
	if len(b.Answers) > 0 || len(b.FormValues) > 0 || strings.TrimSpace(b.Mode) != "" {
		return proto.PermissionDecideParams{}, fmt.Errorf("answers, form_values, and mode are not allowed for OpenCode requests")
	}
	switch req.Kind {
	case "", proto.PermissionKindPermission:
		switch behavior {
		case proto.PermissionBehaviorOnce, proto.PermissionBehaviorAlways:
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
