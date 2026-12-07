package web

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/store"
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
	SessionID   string         `json:"session_id"`
	Pane        string         `json:"pane,omitempty"`
	Available   bool           `json:"available"`
	Reason      string         `json:"reason,omitempty"`
	Agent       string         `json:"agent,omitempty"`
	AgentStatus string         `json:"agent_status,omitempty"`
	WaitingFor  string         `json:"waiting_for,omitempty"`
	Title       string         `json:"title,omitempty"`
	Entries     []v1ConvoEntry `json:"entries"`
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
	infos := s.terms.List(u.ID)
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

// GET /api/v1/sessions/{id}/conversation?pane=
func (s *Server) apiV1Conversation(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.runningSession(w, r)
	if !ok {
		return
	}
	pane := strings.TrimSpace(r.URL.Query().Get("pane"))
	ans, ok := s.readConversation(w, r, sess, pane, 0, 0, false, "")
	if !ok {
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
	sess, ok := s.runningSession(w, r)
	if !ok {
		return
	}
	var b struct {
		Pane string `json:"pane"`
		Text string `json:"text"`
	}
	if err := readJSON(r, &b); err != nil {
		s.audit(r, "api.v1.send", sess.HostName, map[string]any{"session": sess.ID, "outcome": "refused", "reason": "bad_request"})
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if _, code := sendTextCheck(b.Text); code != "" {
		s.audit(r, "api.v1.send", sess.HostName, map[string]any{"session": sess.ID, "pane": b.Pane, "outcome": "refused", "reason": code})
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
	pers := sess.CurrentPersistence()
	if pers != "herdr" && pers != "tmux" {
		s.audit(r, "api.v1.send", sess.HostName, map[string]any{"session": sess.ID, "pane": b.Pane, "outcome": "refused", "reason": "unsupported"})
		writeError(w, http.StatusConflict, "unsupported", "only in tmux and herdr sessions")
		return
	}
	if (pers == "herdr" && !herdrPane.MatchString(b.Pane)) || (pers == "tmux" && !tmuxPane.MatchString(b.Pane)) {
		s.audit(r, "api.v1.send", sess.HostName, map[string]any{"session": sess.ID, "pane": b.Pane, "outcome": "refused", "reason": "bad_pane"})
		writeError(w, http.StatusBadRequest, "bad_request", "a valid pane is required")
		return
	}
	// Resolve the pane's active agent binding via the existing conversation locate logic.
	ans, ok := s.readConversation(w, r, sess, b.Pane, 0, 0, false, "")
	if !ok {
		s.audit(r, "api.v1.send", sess.HostName, map[string]any{"session": sess.ID, "pane": b.Pane, "outcome": "refused", "reason": "locate_failed"})
		return
	}
	if ans.Bind == nil || ans.Bind.PID <= 0 || ans.Bind.Start <= 0 || ans.Bind.Session == "" || ans.Bind.Session == convoNoSession {
		reason := ans.Reason
		if reason == "" {
			reason = convoNoAgent
		}
		s.audit(r, "api.v1.send", sess.HostName, map[string]any{"session": sess.ID, "pane": b.Pane, "outcome": "refused", "reason": reason})
		writeError(w, http.StatusConflict, reason, "no active agent conversation in this pane")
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
