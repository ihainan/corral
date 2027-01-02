package web

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

const (
	apiV1MaxBodyBytes  = 1 << 20
	v1MaxPaneLen       = 64
	v1MaxTargetLen     = 128
	v1TargetPrefix     = "t1_"
	v1TargetMACPurpose = "api-v1-send-target-v1"
)

// /api/v1 endpoints: Bearer personal access token only, returning only the
// token owner's data with clean public DTOs.

type v1MeResponse struct {
	ID          int64         `json:"id"`
	Username    string        `json:"username"`
	DisplayName string        `json:"display_name"`
	Role        string        `json:"role"`
	Token       v1TokenDetail `json:"token"`
}

type v1TokenDetail struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Prefix    string `json:"prefix"`
	Scope     string `json:"scope"`
	ExpiresAt *int64 `json:"expires_at,omitempty"`
}

type v1Host struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Address     string `json:"address"`
	Port        int    `json:"port"`
	Username    string `json:"username"`
	Persistence string `json:"persistence"`
	CreatedAt   int64  `json:"created_at"`
}

type v1Session struct {
	ID          string   `json:"id"`
	HostID      int64    `json:"host_id"`
	HostName    string   `json:"host_name"`
	State       string   `json:"state"`
	Persistence string   `json:"persistence"`
	MuxSession  string   `json:"mux_session,omitempty"`
	DisplayName string   `json:"display_name,omitempty"`
	Title       string   `json:"title,omitempty"`
	CreatedAt   int64    `json:"created_at"`
	Panes       []v1Pane `json:"panes"`
}

type v1Pane struct {
	PaneID      string `json:"pane_id"`
	Agent       string `json:"agent"`
	Status      string `json:"status"`
	Title       string `json:"title,omitempty"`
	Cwd         string `json:"cwd,omitempty"`
	Workspace   string `json:"workspace,omitempty"`
	Label       string `json:"label,omitempty"`
	WaitKind    string `json:"wait_kind,omitempty"`
	Interrupted bool   `json:"interrupted,omitempty"`
	Since       int64  `json:"since,omitempty"`
}

type v1ConversationResponse struct {
	SessionID    string         `json:"session_id"`
	Pane         string         `json:"pane,omitempty"`
	Available    bool           `json:"available"`
	Reason       string         `json:"reason,omitempty"`
	Agent        string         `json:"agent,omitempty"`
	Conversation string         `json:"conversation,omitempty"`
	Target       string         `json:"target,omitempty"`
	AgentStatus  string         `json:"agent_status,omitempty"`
	WaitingFor   string         `json:"waiting_for,omitempty"`
	Title        string         `json:"title,omitempty"`
	Entries      []v1ConvoEntry `json:"entries"`
}

type v1ConvoEntry struct {
	Seq   int           `json:"seq"`
	Role  string        `json:"role"`
	Time  string        `json:"ts,omitempty"`
	Parts []v1ConvoPart `json:"parts"`
}

type v1ConvoPart struct {
	Kind      string       `json:"kind"`
	Text      string       `json:"text,omitempty"`
	Truncated bool         `json:"truncated,omitempty"`
	Tool      *v1ConvoTool `json:"tool,omitempty"`
	Event     string       `json:"event,omitempty"`
	Trouble   string       `json:"trouble,omitempty"`
	Output    string       `json:"output,omitempty"`
	Error     string       `json:"error,omitempty"`
	ExitCode  *int         `json:"exit_code,omitempty"`
}

type v1ConvoTool struct {
	Name      string `json:"name"`
	Title     string `json:"title,omitempty"`
	Detail    string `json:"detail,omitempty"`
	Done      bool   `json:"done,omitempty"`
	Error     bool   `json:"error,omitempty"`
	Result    string `json:"result,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

// GET /api/v1/me
func (s *Server) apiV1Me(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	tok := currentToken(r)
	s.audit(r, "api.v1.me", u.Username, nil)
	writeJSON(w, http.StatusOK, v1MeResponse{
		ID:          u.ID,
		Username:    u.Username,
		DisplayName: u.DisplayName,
		Role:        u.Role,
		Token: v1TokenDetail{
			ID:        tok.ID,
			Name:      tok.Name,
			Prefix:    tok.Prefix,
			Scope:     tok.Scope,
			ExpiresAt: tok.ExpiresAt,
		},
	})
}

// GET /api/v1/hosts
func (s *Server) apiV1ListHosts(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	hosts, err := s.store.ListHosts(r.Context(), u.ID)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := make([]v1Host, 0, len(hosts))
	for _, h := range hosts {
		persistence := h.Persistence
		if persistence == "" {
			persistence = store.PersistNone
		}
		out = append(out, v1Host{
			ID:          h.ID,
			Name:        h.Name,
			Address:     h.Address,
			Port:        h.Port,
			Username:    h.Username,
			Persistence: persistence,
			CreatedAt:   h.CreatedAt,
		})
	}
	s.audit(r, "api.v1.hosts", u.Username, map[string]any{"count": len(out)})
	writeJSON(w, http.StatusOK, out)
}

func extractV1Panes(meta json.RawMessage) []v1Pane {
	if len(meta) == 0 {
		return []v1Pane{}
	}
	var sum struct {
		Workspaces []herdrWorkspace `json:"workspaces"`
	}
	if err := json.Unmarshal(meta, &sum); err != nil {
		return []v1Pane{}
	}
	panes := []v1Pane{}
	for _, ws := range sum.Workspaces {
		for _, a := range ws.Agents {
			title := a.Title
			if a.ThreadTitle != "" {
				title = a.ThreadTitle
			}
			panes = append(panes, v1Pane{
				PaneID:      a.PaneID,
				Agent:       a.Agent,
				Status:      a.Status,
				Title:       title,
				Cwd:         a.Cwd,
				Workspace:   ws.Label,
				Label:       a.Label,
				WaitKind:    a.WaitKind,
				Interrupted: a.Interrupted,
				Since:       a.Since,
			})
		}
	}
	return panes
}

// GET /api/v1/sessions
func (s *Server) apiV1ListSessions(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	infos := s.listMergedSessions(u.ID)
	out := make([]v1Session, 0, len(infos))
	for _, info := range infos {
		persistence := info.Persistence
		if persistence == "" {
			persistence = store.PersistNone
		}
		out = append(out, v1Session{
			ID:          info.ID,
			HostID:      info.HostID,
			HostName:    info.HostName,
			State:       info.State,
			Persistence: persistence,
			MuxSession:  info.MuxSession,
			DisplayName: info.DisplayName,
			Title:       info.Title,
			CreatedAt:   info.CreatedAt,
			Panes:       extractV1Panes(info.Meta),
		})
	}
	s.audit(r, "api.v1.sessions", u.Username, map[string]any{"count": len(out)})
	writeJSON(w, http.StatusOK, out)
}

func toV1ConvoEntries(entries []convo.Entry) []v1ConvoEntry {
	out := make([]v1ConvoEntry, 0, len(entries))
	for _, e := range entries {
		if e.Gone {
			continue
		}
		parts := make([]v1ConvoPart, 0, len(e.Parts))
		for _, p := range e.Parts {
			vp := v1ConvoPart{
				Kind:      p.Kind,
				Text:      p.Text,
				Truncated: p.Truncated,
			}
			if p.Tool != nil {
				vp.Tool = &v1ConvoTool{
					Name:      p.Tool.Name,
					Title:     p.Tool.Title,
					Detail:    p.Tool.Detail,
					Done:      p.Tool.Done,
					Error:     p.Tool.Error,
					Result:    p.Tool.Result,
					Truncated: p.Tool.Truncated,
				}
			}
			if p.Event != nil {
				vp.Event = p.Event.Kind
				if vp.Text == "" && p.Event.Text != "" {
					vp.Text = p.Event.Text
				}
			}
			if p.Trouble != nil {
				vp.Trouble = p.Trouble.Kind
				if vp.Text == "" && p.Trouble.Text != "" {
					vp.Text = p.Trouble.Text
				}
			}
			if p.Shell != nil {
				vp.Output = p.Shell.Out
				vp.Error = p.Shell.Err
				vp.ExitCode = p.Shell.ExitCode
				if p.Shell.Truncated {
					vp.Truncated = true
				}
			}
			parts = append(parts, vp)
		}
		out = append(out, v1ConvoEntry{
			Seq:   e.Seq,
			Role:  e.Role,
			Time:  e.Time,
			Parts: parts,
		})
	}
	return out
}

type v1StatusCapture struct {
	http.ResponseWriter
	status int
}

func (c *v1StatusCapture) WriteHeader(code int) {
	c.status = code
	c.ResponseWriter.WriteHeader(code)
}

func (c *v1StatusCapture) Write(b []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	return c.ResponseWriter.Write(b)
}

func validV1Pane(pers, pane string) bool {
	if len(pane) == 0 || len(pane) > v1MaxPaneLen {
		return false
	}
	switch pers {
	case "herdr":
		return herdrPane.MatchString(pane)
	case "tmux":
		return tmuxPane.MatchString(pane)
	default:
		return herdrPane.MatchString(pane) || tmuxPane.MatchString(pane)
	}
}

func validV1OpaqueToken(v string) bool {
	if len(v) > v1MaxTargetLen {
		return false
	}
	for i := 0; i < len(v); i++ {
		if v[i] <= 0x20 || v[i] >= 0x7f {
			return false
		}
	}
	return true
}

func v1TargetCanonical(sessID, pane string, bind *convoBind) []byte {
	return []byte(fmt.Sprintf("v1\x00%s\x00%s\x00%s\x00%d\x00%d\x00%s",
		sessID, pane, bind.Agent, bind.PID, bind.Start, bind.Session))
}

func (s *Server) encodeV1Target(sessID, pane string, bind *convoBind) string {
	if bind == nil || bind.PID <= 0 || bind.Start <= 0 || bind.Session == "" || bind.Session == convoNoSession {
		return ""
	}
	data := v1TargetCanonical(sessID, pane, bind)
	var tag []byte
	if s.vault != nil {
		var err error
		tag, err = s.vault.SignMAC(v1TargetMACPurpose, data)
		if err != nil {
			return ""
		}
	} else {
		mac := hmac.New(sha256.New, s.v1TargetFallbackKey[:])
		_, _ = mac.Write([]byte(v1TargetMACPurpose))
		_, _ = mac.Write([]byte{0})
		_, _ = mac.Write(data)
		tag = mac.Sum(nil)
	}
	return v1TargetPrefix + base64.RawURLEncoding.EncodeToString(tag)
}

func (s *Server) verifyV1Target(sessID, pane string, bind *convoBind, target string) bool {
	if bind == nil || bind.PID <= 0 || bind.Start <= 0 || bind.Session == "" || bind.Session == convoNoSession {
		return false
	}
	if !strings.HasPrefix(target, v1TargetPrefix) {
		return false
	}
	tag, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(target, v1TargetPrefix))
	if err != nil || len(tag) != sha256.Size {
		return false
	}
	data := v1TargetCanonical(sessID, pane, bind)
	if s.vault != nil {
		return s.vault.VerifyMAC(v1TargetMACPurpose, data, tag)
	}
	mac := hmac.New(sha256.New, s.v1TargetFallbackKey[:])
	_, _ = mac.Write([]byte(v1TargetMACPurpose))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write(data)
	return hmac.Equal(mac.Sum(nil), tag)
}

func (s *Server) v1RunningSession(w http.ResponseWriter, r *http.Request, action string) (*term.Session, bool) {
	u := currentUser(r)
	sess, err := s.resolveWorkSession(u.ID, r.PathValue("id"))
	if err != nil {
		s.audit(r, action, u.Username, map[string]any{
			"status":  http.StatusNotFound,
			"outcome": "refused",
			"reason":  "not_found",
		})
		writeError(w, http.StatusNotFound, "not_found", "no such session")
		return nil, false
	}
	if sess.State() != term.StateRunning {
		s.audit(r, action, sess.HostName, map[string]any{
			"session": sess.ID,
			"status":  http.StatusConflict,
			"outcome": "refused",
			"reason":  "session_ended",
		})
		writeError(w, http.StatusConflict, "session_ended", "this session has ended")
		return nil, false
	}
	return sess, true
}

// GET /api/v1/sessions/{id}/conversation?pane=
func (s *Server) apiV1Conversation(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.v1RunningSession(w, r, "api.v1.conversation")
	if !ok {
		return
	}
	pane := strings.TrimSpace(r.URL.Query().Get("pane"))
	if pane != "" && !validSessionPane(sess.CurrentPersistence(), pane) {
		s.audit(r, "api.v1.conversation", sess.HostName, map[string]any{
			"session": sess.ID,
			"status":  http.StatusBadRequest,
			"outcome": "refused",
			"reason":  "bad_pane",
		})
		writeError(w, http.StatusBadRequest, "bad_request", "bad pane")
		return
	}
	sw := &v1StatusCapture{ResponseWriter: w}
	ans, ok := s.readConversation(sw, r, sess, pane, 0, 0, false, "")
	if !ok {
		status := sw.status
		if status == 0 {
			status = http.StatusInternalServerError
		}
		reason := "read_failed"
		switch status {
		case http.StatusForbidden:
			reason = "pane_not_in_session"
		case http.StatusBadRequest:
			reason = "bad_request"
		case http.StatusBadGateway:
			reason = "host_error"
		case http.StatusServiceUnavailable:
			reason = "ssh_busy"
		}
		detail := map[string]any{
			"session": sess.ID,
			"status":  status,
			"outcome": "refused",
			"reason":  reason,
		}
		if pane != "" {
			detail["pane"] = pane
		}
		s.audit(r, "api.v1.conversation", sess.HostName, detail)
		return
	}
	resp := v1ConversationResponse{
		SessionID:   sess.ID,
		Pane:        pane,
		Available:   ans.Available,
		Reason:      ans.Reason,
		AgentStatus: ans.AgentStatus,
		WaitingFor:  ans.WaitingFor,
		Title:       ans.Title,
		Entries:     toV1ConvoEntries(ans.Entries),
	}
	if ans.Bind != nil {
		resp.Agent = ans.Bind.Agent
		if resp.Pane == "" && ans.Bind.Pane != "" {
			resp.Pane = ans.Bind.Pane
		}
		if ans.Bind.PID > 0 && ans.Bind.Start > 0 && ans.Bind.Session != "" && ans.Bind.Session != convoNoSession {
			resp.Conversation = ans.Bind.Session
			bindPane := ans.Bind.Pane
			if bindPane == "" {
				bindPane = resp.Pane
			}
			resp.Target = s.encodeV1Target(sess.ID, bindPane, ans.Bind)
		}
	}
	s.audit(r, "api.v1.conversation", sess.HostName, map[string]any{
		"session":   sess.ID,
		"pane":      resp.Pane,
		"available": resp.Available,
		"entries":   len(resp.Entries),
	})
	writeJSONCompressed(w, r, http.StatusOK, resp)
}

// POST /api/v1/sessions/{id}/send
func (s *Server) apiV1Send(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.v1RunningSession(w, r, "api.v1.send")
	if !ok {
		return
	}
	var b struct {
		Pane         string `json:"pane"`
		Text         string `json:"text"`
		Target       string `json:"target"`
		Conversation string `json:"conversation"`
	}
	if err := readJSON(r, &b); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			s.audit(r, "api.v1.send", sess.HostName, map[string]any{"session": sess.ID, "status": http.StatusRequestEntityTooLarge, "outcome": "refused", "reason": "too_large"})
			writeError(w, http.StatusRequestEntityTooLarge, "too_large", "request body exceeds 1 MiB limit")
			return
		}
		s.audit(r, "api.v1.send", sess.HostName, map[string]any{"session": sess.ID, "status": http.StatusBadRequest, "outcome": "refused", "reason": "bad_request"})
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	pers := sess.CurrentPersistence()
	// Validate pane format before any audit entry so unvalidated/oversized pane
	// values can never enter the audit database.
	if !validV1Pane(pers, b.Pane) {
		s.audit(r, "api.v1.send", sess.HostName, map[string]any{"session": sess.ID, "status": http.StatusBadRequest, "outcome": "refused", "reason": "bad_pane"})
		writeError(w, http.StatusBadRequest, "bad_request", "a valid pane is required")
		return
	}
	if (b.Target != "" && !validV1OpaqueToken(b.Target)) || (b.Conversation != "" && !validV1OpaqueToken(b.Conversation)) {
		s.audit(r, "api.v1.send", sess.HostName, map[string]any{"session": sess.ID, "pane": b.Pane, "status": http.StatusBadRequest, "outcome": "refused", "reason": "bad_target"})
		writeError(w, http.StatusBadRequest, "bad_request", "invalid target or conversation identifier")
		return
	}
	if _, code := sendTextCheck(b.Text); code != "" {
		s.audit(r, "api.v1.send", sess.HostName, map[string]any{"session": sess.ID, "pane": b.Pane, "status": http.StatusBadRequest, "outcome": "refused", "reason": code})
		switch code {
		case "text_too_long":
			writeError(w, http.StatusBadRequest, "text_too_long", "the message exceeds the length limit")
		case "text_invalid":
			writeError(w, http.StatusBadRequest, "text_invalid", "the message is empty or cannot be sent")
		default:
			writeError(w, http.StatusBadRequest, "bad_request", "a valid message is required")
		}
		return
	}
	if pers != "herdr" && pers != "tmux" {
		s.audit(r, "api.v1.send", sess.HostName, map[string]any{"session": sess.ID, "pane": b.Pane, "status": http.StatusConflict, "outcome": "refused", "reason": "unsupported"})
		writeError(w, http.StatusConflict, "unsupported", "only in tmux and herdr sessions")
		return
	}
	// Resolve the pane's active agent binding via the existing conversation locate logic.
	sw := &v1StatusCapture{ResponseWriter: w}
	ans, ok := s.readConversation(sw, r, sess, b.Pane, 0, 0, false, "")
	if !ok {
		status := sw.status
		if status == 0 {
			status = http.StatusInternalServerError
		}
		reason := "locate_failed"
		if status == http.StatusForbidden {
			reason = "pane_not_in_session"
		}
		s.audit(r, "api.v1.send", sess.HostName, map[string]any{"session": sess.ID, "pane": b.Pane, "status": status, "outcome": "refused", "reason": reason})
		return
	}
	if ans.Bind == nil || ans.Bind.PID <= 0 || ans.Bind.Start <= 0 || ans.Bind.Session == "" || ans.Bind.Session == convoNoSession {
		if b.Target != "" || b.Conversation != "" {
			s.audit(r, "api.v1.send", sess.HostName, map[string]any{"session": sess.ID, "pane": b.Pane, "status": http.StatusConflict, "outcome": "refused", "reason": "agent_changed"})
			writeError(w, http.StatusConflict, "agent_changed", "that pane no longer runs this agent")
			return
		}
		reason := ans.Reason
		if reason == "" {
			reason = convoNoAgent
		}
		s.audit(r, "api.v1.send", sess.HostName, map[string]any{"session": sess.ID, "pane": b.Pane, "status": http.StatusConflict, "outcome": "refused", "reason": reason})
		writeError(w, http.StatusConflict, reason, "no active agent conversation in this pane")
		return
	}
	bindPane := ans.Bind.Pane
	if bindPane == "" {
		bindPane = b.Pane
	}
	if (b.Target != "" && !s.verifyV1Target(sess.ID, bindPane, ans.Bind, b.Target)) ||
		(b.Conversation != "" && b.Conversation != ans.Bind.Session) {
		s.audit(r, "api.v1.send", sess.HostName, map[string]any{"session": sess.ID, "pane": b.Pane, "status": http.StatusConflict, "outcome": "refused", "reason": "agent_changed"})
		writeError(w, http.StatusConflict, "agent_changed", "that pane no longer runs this agent")
		return
	}
	// Delegate to the existing conversation send flow with all validations and audit logging.
	s.convoPressWithBody(w, r, "send", sess, convoPressBody{
		Pane:    b.Pane,
		PID:     ans.Bind.PID,
		Start:   ans.Bind.Start,
		Session: ans.Bind.Session,
		Text:    b.Text,
	}, nil)
}
