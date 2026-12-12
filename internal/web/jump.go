package web

// Jump hosts: a host may be reached through another host of the same owner.
// The jump host is connected to with its own saved credential and the key
// pinned for it (connected to directly once before); one level only.

import (
	"context"
	"errors"
	"net/http"

	"github.com/ihainan/corral/internal/netguard"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/vault"
)

var (
	errJumpGone                 = errors.New("the jump host no longer exists")
	errJumpChained              = errors.New("the jump host is itself reached through another host")
	errJumpNoCredential         = errors.New("the jump host has no saved password or key")
	errJumpCredentialUnreadable = errors.New("the jump host's stored credential cannot be decrypted")
	errJumpNotTrusted           = errors.New("connect to the jump host directly once first, to check its host key")
)

type jumpCredentialUnreadableError struct {
	HostID   int64
	HostName string
}

func (e *jumpCredentialUnreadableError) Error() string {
	return errJumpCredentialUnreadable.Error()
}

func (e *jumpCredentialUnreadableError) Is(target error) bool {
	return target == errJumpCredentialUnreadable
}

type jumpHostError struct {
	Err      error
	HostID   int64
	HostName string
}

func (e *jumpHostError) Error() string { return e.Err.Error() }
func (e *jumpHostError) Unwrap() error { return e.Err }

func jumpHostMeta(err error) (int64, string) {
	var jcu *jumpCredentialUnreadableError
	if errors.As(err, &jcu) {
		return jcu.HostID, jcu.HostName
	}
	var jhe *jumpHostError
	if errors.As(err, &jhe) {
		return jhe.HostID, jhe.HostName
	}
	return 0, ""
}

// storedTarget is what reaching h takes with what is stored: its saved
// credential, the key pinned for it, and its jump host if it has one.
func (s *Server) storedTarget(ctx context.Context, h *store.Host) (*sshx.Target, error) {
	t, _, err := s.storedTargetWithJumpConfig(ctx, h)
	return t, err
}

// storedTargetWithJumpConfig is storedTarget that also returns hostConfig of
// h's jump host (or "" when h has no jump host), read under the jump host's gate.
func (s *Server) storedTargetWithJumpConfig(ctx context.Context, h *store.Host) (*sshx.Target, string, error) {
	if h.Auth == store.AuthAsk || h.CredentialID == nil {
		return nil, "", errors.New("no stored credential")
	}
	_, sec, err := s.openCredential(ctx, h.OwnerID, *h.CredentialID)
	if err != nil {
		return nil, "", err
	}
	k, err := s.store.HostKey(ctx, h.OwnerID, h.ID)
	if err != nil {
		return nil, "", errors.New("connect to this host once from a terminal first")
	}
	t := &sshx.Target{Address: h.Address, Port: h.Port, User: h.Username, Password: sec.Password, PrivateKey: []byte(sec.PrivateKey),
		Passphrase: []byte(sec.Passphrase), Pinned: &sshx.Pinned{KeyType: k.KeyType, KeyData: k.KeyData, Fingerprint: k.Fingerprint}}
	var jumpCfg string
	if t.Jump, _, jumpCfg, err = s.jumpTargetWithConfig(ctx, h); err != nil {
		return nil, "", err
	}
	return t, jumpCfg, nil
}

// jumpTarget is what reaching h's jump host takes, or nil without one,
// with the jump host's connection version at that moment. It is read with
// the jump host's turn held, so that an edit of it (credential, address and
// key are saved one after another) is never seen half done.
func (s *Server) jumpTarget(ctx context.Context, h *store.Host) (*sshx.Target, int64, error) {
	t, ver, _, err := s.jumpTargetWithConfig(ctx, h)
	return t, ver, err
}

func (s *Server) jumpTargetWithConfig(ctx context.Context, h *store.Host) (*sshx.Target, int64, string, error) {
	if h.JumpHostID == nil {
		return nil, 0, "", nil
	}
	release, err := s.hostGate.acquire(ctx, [2]int64{h.OwnerID, *h.JumpHostID})
	if err != nil {
		return nil, 0, "", err
	}
	defer release()
	j, err := s.store.Host(ctx, h.OwnerID, *h.JumpHostID)
	if err != nil {
		return nil, 0, "", errJumpGone
	}
	if j.JumpHostID != nil {
		return nil, 0, "", &jumpHostError{Err: errJumpChained, HostID: j.ID, HostName: j.Name}
	}
	if j.Auth == store.AuthAsk || j.CredentialID == nil {
		return nil, 0, "", &jumpHostError{Err: errJumpNoCredential, HostID: j.ID, HostName: j.Name}
	}
	_, sec, err := s.openCredential(ctx, j.OwnerID, *j.CredentialID)
	if err != nil {
		if errors.Is(err, vault.ErrDecrypt) {
			return nil, 0, "", &jumpCredentialUnreadableError{HostID: j.ID, HostName: j.Name}
		}
		return nil, 0, "", err
	}
	k, err := s.store.HostKey(ctx, j.OwnerID, j.ID)
	if err != nil {
		return nil, 0, "", &jumpHostError{Err: errJumpNotTrusted, HostID: j.ID, HostName: j.Name}
	}
	return &sshx.Target{Address: j.Address, Port: j.Port, User: j.Username, Password: sec.Password, PrivateKey: []byte(sec.PrivateKey),
		Passphrase: []byte(sec.Passphrase), Pinned: &sshx.Pinned{KeyType: k.KeyType, KeyData: k.KeyData, Fingerprint: k.Fingerprint}}, j.ConnVersion, hostConfig(j), nil
}

// jumpProblem is the user-facing code for a failure to reach a host through
// its jump host, or "".
func jumpProblem(err error) string {
	switch {
	case errors.Is(err, errJumpGone), errors.Is(err, errJumpChained):
		return "jump_invalid"
	case errors.Is(err, errJumpCredentialUnreadable):
		return "credential_unreadable"
	case errors.Is(err, errJumpNoCredential):
		return "jump_no_credential"
	case errors.Is(err, errJumpNotTrusted):
		return "jump_not_trusted"
	}
	var je *sshx.JumpError
	if errors.As(err, &je) {
		return "jump_failed"
	}
	return ""
}

// writeJumpError answers a request that failed on the way through a jump host.
func writeJumpError(w http.ResponseWriter, err error) {
	var jcu *jumpCredentialUnreadableError
	if errors.As(err, &jcu) {
		writeErrorExtra(w, http.StatusConflict, "credential_unreadable",
			"jump host stored credential cannot be decrypted; please re-enter it",
			map[string]any{"jump_host_id": jcu.HostID, "jump_host_name": jcu.HostName})
		return
	}
	code := jumpProblem(err)
	if code == "" {
		code = "jump_failed"
	}
	reason := jumpReason(err)
	var hk *sshx.HostKeyChangedError
	switch {
	case errors.As(err, &hk):
		code = "jump_key_changed" // connect to it directly to check and accept the new key
	case errors.Is(err, sshx.ErrAuthFailed):
		code = "jump_auth_failed"
	case errors.Is(err, netguard.ErrForbidden):
		code = "target_forbidden"
		if errors.Is(err, netguard.ErrForbiddenLoopback) {
			reason = "loopback"
		}
	}
	extra := map[string]any{"reason": reason}
	var je *sshx.JumpError
	if errors.As(err, &je) {
		if je.Through {
			extra["hop"] = "target"
		} else {
			extra["hop"] = "jump"
		}
	}
	if jid, jname := jumpHostMeta(err); jid != 0 {
		extra["jump_host_id"] = jid
		extra["jump_host_name"] = jname
	}
	// (Fixed text: what the hosts said is not passed on, only the reason
	// as failureReason puts it.)
	writeErrorExtra(w, http.StatusBadGateway, code, "cannot connect through the jump host", extra)
}

// jumpReason is failureReason of the cause behind a jump host failure (a
// word from a fixed list: nothing the hosts said).
func jumpReason(err error) string {
	var je *sshx.JumpError
	if errors.As(err, &je) {
		err = je.Err
	}
	return failureReason(err)
}

// forgetThrough closes the forwards and VS Code connections of the hosts
// reached through a host whose connection changed.
func (s *Server) forgetThrough(ctx context.Context, ownerID, hostID int64) {
	hosts, err := s.store.ListHosts(ctx, ownerID)
	if err != nil {
		return
	}
	for _, d := range hosts {
		if d.JumpHostID != nil && *d.JumpHostID == hostID {
			s.closeHostForwards(ownerID, d.ID)
			s.forgetHostCode(ownerID, d.ID)
			s.permHooks.invalidateHostBackend(ownerID, d.ID)
		}
	}
}
