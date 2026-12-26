package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/ihainan/corral/internal/netguard"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
	"github.com/ihainan/corral/internal/vault"
)

type adhocOpenBody struct {
	Address           string `json:"address"`
	Port              int    `json:"port"`
	Username          string `json:"username"`
	Auth              string `json:"auth"` // "password" | "key"
	Password          string `json:"password"`
	CredentialID      *int64 `json:"credential_id"`
	AcceptFingerprint string `json:"accept_fingerprint,omitempty"`
	Cols              int    `json:"cols"`
	Rows              int    `json:"rows"`
}

// POST /api/adhoc/sessions opens a standalone temporary SSH terminal (/t) that
// writes zero rows to hosts, credentials, host_keys, or open_tabs.
func (s *Server) apiOpenAdhocSession(w http.ResponseWriter, r *http.Request) {
	if !s.hostCheckAllowed(w, r) {
		return
	}
	u := currentUser(r)
	var b adhocOpenBody
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	addr := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(b.Address), "["), "]")
	if !hostnameRE.MatchString(addr) && !strings.Contains(addr, ":") {
		writeErrorExtra(w, http.StatusUnprocessableEntity, "invalid_field", "must be a host name or IP address", map[string]string{"field": "address"})
		return
	}
	port := b.Port
	if port == 0 {
		port = 22
	}
	if port < 1 || port > 65535 {
		writeErrorExtra(w, http.StatusUnprocessableEntity, "invalid_field", "must be 1–65535", map[string]string{"field": "port"})
		return
	}
	username := strings.TrimSpace(b.Username)
	if !sshUserRE.MatchString(username) {
		writeErrorExtra(w, http.StatusUnprocessableEntity, "invalid_field", "enter the user name, without spaces", map[string]string{"field": "username"})
		return
	}

	expiry, err := s.auth.LoginExpiry(r.Context(), loginHash(r))
	if err != nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
		return
	}
	ctx, cancel := context.WithDeadline(r.Context(), expiry)
	defer cancel()
	untrack := s.trackPending(u.ID, &liveSocket{loginHash: loginHash(r), cancel: cancel, opens: true})
	defer untrack()

	t := sshx.Target{Address: addr, Port: port, User: username}
	switch b.Auth {
	case store.AuthPassword:
		if b.Password == "" {
			writeErrorExtra(w, http.StatusUnprocessableEntity, "invalid_field", "enter the password", map[string]string{"field": "password"})
			return
		}
		t.Password = b.Password
	case store.AuthKey:
		if b.CredentialID == nil {
			writeErrorExtra(w, http.StatusUnprocessableEntity, "invalid_field", "choose a key", map[string]string{"field": "credential_id"})
			return
		}
		c, sec, err := s.openCredential(ctx, u.ID, *b.CredentialID)
		if err != nil {
			if errors.Is(err, vault.ErrDecrypt) {
				writeErrorExtra(w, http.StatusConflict, "credential_unreadable", "stored credential cannot be decrypted; please re-enter it", map[string]string{"field": "credential_id"})
				return
			}
			if errors.Is(err, store.ErrNotFound) {
				writeErrorExtra(w, http.StatusUnprocessableEntity, "invalid_field", "choose one of your keys", map[string]string{"field": "credential_id"})
				return
			}
			s.internalError(w, r, err)
			return
		}
		if c.Kind != store.CredPrivateKey {
			writeErrorExtra(w, http.StatusUnprocessableEntity, "invalid_field", "choose one of your keys", map[string]string{"field": "credential_id"})
			return
		}
		t.PrivateKey, t.Passphrase = []byte(sec.PrivateKey), []byte(sec.Passphrase)
	default:
		writeErrorExtra(w, http.StatusUnprocessableEntity, "invalid_field", "must be password or key", map[string]string{"field": "auth"})
		return
	}

	if !s.opening.acquire(u.ID) {
		writeError(w, http.StatusTooManyRequests, "busy", "too many hosts are being opened at once; try again in a moment")
		return
	}
	defer s.opening.release(u.ID)

	if _, err := s.auth.CheckLogin(ctx, loginHash(r)); err != nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
		return
	}

	acceptFP := strings.TrimSpace(b.AcceptFingerprint)
	t.Verify = func(seen *sshx.Pinned) error {
		if acceptFP == "" || acceptFP != seen.Fingerprint {
			return &sshx.HostKeyUnknownError{Got: seen.Fingerprint, KeyType: seen.KeyType}
		}
		return nil
	}

	dialed, err := sshx.Dial(ctx, s.guard, t)
	t.Password = ""
	clear(t.PrivateKey)
	clear(t.Passphrase)
	if err != nil {
		var hku *sshx.HostKeyUnknownError
		switch {
		case errors.As(err, &hku):
			writeErrorExtra(w, http.StatusConflict, "host_key_unknown", "verify the host key fingerprint before connecting", map[string]any{"got": hku.Got, "key_type": hku.KeyType})
		case errors.Is(err, netguard.ErrForbidden):
			s.audit(r, "session.forbidden", fmt.Sprintf("%s@%s:%d", username, addr, port), map[string]any{"ephemeral": true})
			if errors.Is(err, netguard.ErrForbiddenLoopback) {
				writeErrorExtra(w, http.StatusForbidden, "target_forbidden",
					"loopback addresses are not allowed by default (inside Docker, 127.0.0.1 refers to the container itself; use the host's LAN/Tailscale IP or host.docker.internal, or explicitly allow loopback in CORRAL_ALLOWED_NETWORKS)",
					map[string]any{"reason": "loopback"})
			} else {
				writeError(w, http.StatusForbidden, "target_forbidden", "this address is not allowed (CORRAL_ALLOWED_NETWORKS, CORRAL_DENIED_NETWORKS)")
			}
		case errors.Is(err, sshx.ErrInteractiveAuthRequired):
			writeError(w, http.StatusUnprocessableEntity, "auth_interactive_required", "this host requires interactive authentication (such as a verification code or password change), which is not supported")
		case errors.Is(err, sshx.ErrAuthNotOffered):
			writeErrorExtra(w, http.StatusUnprocessableEntity, "auth_not_offered", "this host does not accept this authentication method", map[string]any{"auth": b.Auth})
		case errors.Is(err, sshx.ErrAuthFailed):
			writeError(w, http.StatusUnprocessableEntity, "auth_failed", "the host rejected the user name or credential")
		case ctx.Err() != nil:
			writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
		default:
			reason := failureReason(err)
			writeErrorExtra(w, http.StatusBadGateway, "connect_failed", "cannot connect to the host", map[string]any{"reason": reason})
		}
		return
	}

	res, err := s.terms.Reserve(u.ID)
	if err != nil {
		dialed.Client.Close()
		if errors.Is(err, term.ErrClosing) {
			writeError(w, http.StatusServiceUnavailable, "restarting", "the gateway is restarting; try again in a moment")
			return
		}
		writeError(w, http.StatusTooManyRequests, "too_many_sessions", "close some sessions first")
		return
	}
	defer res.Release()

	if _, err := s.auth.CheckLogin(ctx, loginHash(r)); err != nil || ctx.Err() != nil {
		dialed.Client.Close()
		writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
		return
	}

	displayName := fmt.Sprintf("%s@%s", username, addr)
	if port != 22 {
		displayName = fmt.Sprintf("%s@%s:%d", username, addr, port)
	}
	virtualHost := &store.Host{ID: 0, Name: displayName}
	opts := term.StartOptions{
		Cols:        b.Cols,
		Rows:        b.Rows,
		Persistence: store.PersistNone,
		DisplayName: displayName,
		Ephemeral:   true,
	}
	sess, err := s.startTermSession(ctx, res, u, virtualHost, dialed.Client, opts)
	if err != nil {
		if errors.Is(err, term.ErrClosing) {
			writeError(w, http.StatusServiceUnavailable, "restarting", "the gateway is restarting; try again in a moment")
			return
		}
		if ctx.Err() != nil {
			writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
			return
		}
		writeError(w, http.StatusBadGateway, "start_failed", "connected, but could not start a shell")
		return
	}
	if _, err := s.auth.CheckLogin(ctx, loginHash(r)); err != nil {
		sess.Close("access revoked")
		writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
		return
	}
	s.broadcastSessionState(sess)
	s.audit(r, "session.open", fmt.Sprintf("%s@%s:%d", username, addr, port), map[string]any{
		"session":   sess.ID,
		"open":      "adhoc",
		"ephemeral": true,
	})
	writeJSON(w, http.StatusCreated, sess.Info())
}
