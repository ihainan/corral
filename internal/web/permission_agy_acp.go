package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/term"
)

func isAgyACPDecisionBehavior(behavior string) bool {
	switch strings.TrimSpace(behavior) {
	case proto.PermissionBehaviorSelectOption,
		proto.PermissionBehaviorAnswer,
		proto.PermissionBehaviorDecline,
		proto.PermissionBehaviorCancel:
		return true
	default:
		return false
	}
}

func (s *Server) agyACPPermissionAllowed(ownerID, hostID int64) bool {
	if s == nil || ownerID <= 0 || hostID <= 0 {
		return false
	}
	mgr := s.CorraldManager()
	if mgr == nil {
		return true // tests without corrald manager
	}
	return mgr.SupportsAgyACP(ownerID, hostID)
}

// matchesAgyACPSessionCtx verifies that ctx is an observed ACP session whose
// bound ACP session ID matches reqSessionID.
func matchesAgyACPSessionCtx(ctx permSessionCtx, reqSessionID string) bool {
	want := strings.TrimSpace(reqSessionID)
	got := strings.TrimSpace(ctx.AgyACPSessionID)
	if want == "" || got == "" {
		return false
	}
	return ctx.Persistence == persistACP && strings.EqualFold(got, want)
}

// authorizeAgyACPPermission strictly binds an Agy ACP permission/elicitation
// decision to the owning user, host, observed ACP session, and exact ACP SID.
func (s *Server) authorizeAgyACPPermission(sess *term.Session, pane string, req proto.PermissionRequestInfo) bool {
	if s == nil || sess == nil || sess.CurrentPersistence() != persistACP {
		return false
	}
	if pane != "" && pane != persistACP {
		return false
	}
	if !s.agyACPPermissionAllowed(sess.OwnerID, sess.HostID) {
		return false
	}
	sessSID := ""
	if sess.IdentityTuple != nil {
		sessSID = strings.TrimSpace(sess.IdentityTuple.SessionID)
	}
	reqSID := strings.TrimSpace(req.SessionID)
	if sessSID == "" || reqSID == "" {
		return false
	}
	return strings.EqualFold(sessSID, reqSID)
}

// formatAgyACPPermissionDecision validates the user's submission for an
// Antigravity ACP permission or elicitation request and builds PermissionDecideParams.
func formatAgyACPPermissionDecision(req proto.PermissionRequestInfo, b permissionAnswerBody) (proto.PermissionDecideParams, error) {
	behavior := strings.TrimSpace(b.Behavior)
	kind := strings.TrimSpace(req.Kind)
	if kind == "" {
		kind = proto.PermissionKindPermission
	}

	switch kind {
	case proto.PermissionKindPermission:
		switch behavior {
		case proto.PermissionBehaviorSelectOption:
			oid := strings.TrimSpace(b.OptionID)
			if oid == "" {
				return proto.PermissionDecideParams{}, fmt.Errorf("option_id is required for select_option")
			}
			// Verify option_id exists in permission_suggestions when present.
			if len(bytes.TrimSpace(req.PermissionSuggestions)) > 0 {
				var opts []proto.AgyACPPermissionOption
				if json.Unmarshal(req.PermissionSuggestions, &opts) == nil && len(opts) > 0 {
					found := false
					for _, o := range opts {
						if o.OptionID == oid {
							found = true
							break
						}
					}
					if !found {
						return proto.PermissionDecideParams{}, fmt.Errorf("unknown option_id %q", oid)
					}
				}
			}
			return proto.PermissionDecideParams{
				ID:       req.ID,
				Behavior: proto.PermissionBehaviorSelectOption,
				OptionID: oid,
			}, nil
		case proto.PermissionBehaviorCancel:
			return proto.PermissionDecideParams{
				ID:       req.ID,
				Behavior: proto.PermissionBehaviorCancel,
			}, nil
		default:
			return proto.PermissionDecideParams{}, fmt.Errorf("behavior must be select_option or cancel for agy_acp permission")
		}

	case proto.PermissionKindForm:
		switch behavior {
		case proto.PermissionBehaviorAnswer:
			var ansRaw json.RawMessage
			if len(bytes.TrimSpace(b.Answer)) > 0 {
				ansRaw = bytes.TrimSpace(b.Answer)
			} else if b.AnswersMap != nil {
				encoded, err := json.Marshal(b.AnswersMap)
				if err != nil {
					return proto.PermissionDecideParams{}, fmt.Errorf("invalid answers_map: %v", err)
				}
				ansRaw = encoded
			} else if b.FormValues != nil {
				encoded, err := json.Marshal(b.FormValues)
				if err != nil {
					return proto.PermissionDecideParams{}, fmt.Errorf("invalid form_values: %v", err)
				}
				ansRaw = encoded
			}
			if len(ansRaw) == 0 || ansRaw[0] != '{' || !json.Valid(ansRaw) {
				return proto.PermissionDecideParams{}, fmt.Errorf("answers_map JSON object is required for answer")
			}
			return proto.PermissionDecideParams{
				ID:       req.ID,
				Behavior: proto.PermissionBehaviorAnswer,
				Answer:   ansRaw,
			}, nil
		case proto.PermissionBehaviorDecline:
			return proto.PermissionDecideParams{
				ID:       req.ID,
				Behavior: proto.PermissionBehaviorDecline,
			}, nil
		case proto.PermissionBehaviorCancel:
			return proto.PermissionDecideParams{
				ID:       req.ID,
				Behavior: proto.PermissionBehaviorCancel,
			}, nil
		default:
			return proto.PermissionDecideParams{}, fmt.Errorf("behavior must be answer, decline, or cancel for agy_acp form")
		}
	default:
		return proto.PermissionDecideParams{}, fmt.Errorf("unsupported agy_acp request kind %q", kind)
	}
}

func (s *Server) wakeMatchingAgyACPSessions(ownerID, hostID int64, acpSID string) {
	if s == nil || s.events == nil || ownerID <= 0 || hostID <= 0 || strings.TrimSpace(acpSID) == "" {
		return
	}
	obsID := term.ObservedSessionID(term.ObservedIdentity{
		HostID:    hostID,
		MuxKind:   persistACP,
		SessionID: strings.TrimSpace(acpSID),
	})
	s.events.WakeConvoForTmuxPermission(ownerID, hostID, obsID, persistACP)
	if s.observer != nil {
		s.observer.RefreshACPSessionMeta(ownerID, hostID, strings.TrimSpace(acpSID))
	}
}
