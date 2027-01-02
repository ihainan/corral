package web

import "github.com/ihainan/corral/internal/store"

// HostAccessDecision summarizes what operations are permitted on a host from
// its decoupled credential kind and access state (including jump-host state).
type HostAccessDecision struct {
	CredentialKind     string
	AccessState        string
	CanOpenSession     bool
	CanDialUnattended  bool
	CanReuseConnection bool
	CanRestoreSession  bool
	CanServeAsJump     bool
	CanInstallTools    bool
	CanStartCode       bool
}

// ComputeCredentialKind classifies what credential is stored for h,
// independent of whether it is currently decryptable or whether its jump host
// is healthy.
func ComputeCredentialKind(h *store.Host) string {
	if h == nil {
		return store.CredKindNone
	}
	switch h.Auth {
	case store.AuthKey:
		if h.CredentialID != nil {
			return store.CredKindPrivateKey
		}
	case store.AuthPassword:
		if h.CredentialID != nil {
			return store.CredKindPassword
		}
	}
	return store.CredKindNone
}

// ComputeOwnAccessState evaluates h's own access state without considering its
// jump host. Expects h.CredentialUnreadable and h.HostKeyTrusted to be set.
func ComputeOwnAccessState(h *store.Host) string {
	if h == nil {
		return store.AccessNeedsCredential
	}
	if h.Auth == store.AuthAsk {
		if h.AccessReason != "" {
			return store.AccessNeedsCredential
		}
		return store.AccessLegacyAsk
	}
	if h.CredentialID == nil {
		return store.AccessNeedsCredential
	}
	if h.CredentialUnreadable {
		return store.AccessCredentialUnreadable
	}
	if !h.HostKeyTrusted {
		return store.AccessHostKeyUnverified
	}
	return store.AccessReady
}

func jumpStateBlocksDownstream(state string) bool {
	switch state {
	case store.AccessNeedsCredential,
		store.AccessLegacyAsk,
		store.AccessCredentialUnreadable,
		store.AccessJumpUnavailable:
		return true
	default:
		return false
	}
}

// EvaluateHostAccess returns the unified access decision for h given its
// optional resolved jump host. It never mutates h or jump.
func EvaluateHostAccess(h *store.Host, jump *store.Host) HostAccessDecision {
	credKind := ComputeCredentialKind(h)
	state := ComputeOwnAccessState(h)
	jumpReady := true
	if h != nil && h.JumpHostID != nil {
		if jump == nil {
			state = store.AccessJumpUnavailable
			jumpReady = false
		} else {
			jState := jump.AccessState
			if jState == "" {
				jState = ComputeOwnAccessState(jump)
			}
			if jumpStateBlocksDownstream(jState) {
				state = store.AccessJumpUnavailable
				jumpReady = false
			} else if jState != store.AccessReady {
				jumpReady = false
			}
		}
	}
	return HostAccessDecision{
		CredentialKind:     credKind,
		AccessState:        state,
		CanOpenSession:     state == store.AccessReady || state == store.AccessHostKeyUnverified || state == store.AccessLegacyAsk,
		CanDialUnattended:  state == store.AccessReady && jumpReady,
		CanReuseConnection: state == store.AccessReady && jumpReady,
		CanRestoreSession:  state == store.AccessReady && jumpReady,
		CanServeAsJump:     h != nil && h.JumpHostID == nil && state == store.AccessReady,
		CanInstallTools:    (state == store.AccessReady || state == store.AccessHostKeyUnverified) && jumpReady,
		CanStartCode:       state == store.AccessReady && jumpReady,
	}
}
