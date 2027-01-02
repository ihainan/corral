package web

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
)

// secret is the plaintext stored inside a credential's ciphertext.
type secret struct {
	Password   string `json:"password,omitempty"`
	PrivateKey string `json:"private_key,omitempty"`
	Passphrase string `json:"passphrase,omitempty"`
}

// credAAD binds a ciphertext to its owner and row.
func credAAD(ownerID, id int64) []byte {
	return []byte("corral-credential:" + strconv.FormatInt(ownerID, 10) + ":" + strconv.FormatInt(id, 10))
}

func (s *Server) saveCredential(ctx context.Context, ownerID int64, name, kind, publicKey string, sec secret) (int64, error) {
	id, err := s.store.ReserveCredential(ctx, ownerID, name, kind, publicKey)
	if err != nil {
		return 0, err
	}
	if err := s.sealInto(ctx, ownerID, id, sec); err != nil {
		// (Removed also when the request was given up meanwhile.)
		_ = s.store.DeleteCredential(context.WithoutCancel(ctx), ownerID, id)
		return 0, err
	}
	return id, nil
}

func (s *Server) sealInto(ctx context.Context, ownerID, id int64, sec secret) error {
	plain, err := json.Marshal(sec)
	if err != nil {
		return err
	}
	sealed, err := s.vault.Seal(plain, credAAD(ownerID, id))
	if err != nil {
		return err
	}
	return s.store.FillCredential(ctx, ownerID, id, sealed.Ciphertext, sealed.WrappedKey, sealed.KeyID)
}

func (s *Server) openCredential(ctx context.Context, ownerID, id int64) (*store.Credential, *secret, error) {
	c, err := s.store.Credential(ctx, ownerID, id)
	if err != nil {
		return nil, nil, err
	}
	plain, err := s.vault.Open(vaultSealed(c), credAAD(ownerID, id))
	if err != nil {
		return nil, nil, err
	}
	defer clear(plain)
	var sec secret
	if err := json.Unmarshal(plain, &sec); err != nil {
		return nil, nil, err
	}
	return c, &sec, nil
}

// credentialUnreadable reports whether c cannot be decrypted under the active
// or previous master key.
func (s *Server) credentialUnreadable(c *store.Credential) bool {
	if c == nil || s.vault == nil {
		return false
	}
	return !s.vault.CanOpen(vaultSealed(c), credAAD(c.OwnerID, c.ID))
}

// corraldRunningHosts returns the host IDs where corrald is effectively
// running for ownerID (not admin-disabled, and not paused by ownerID), using
// the same policy as GET /api/hosts/{id}/corrald.
func (s *Server) corraldRunningHosts(ctx context.Context, ownerID int64) map[int64]bool {
	if s.corraldAdminDisabled() {
		return nil
	}
	running, err := s.store.ListCorraldRunningHostIDs(ctx, ownerID)
	if err != nil {
		return nil
	}
	return running
}

// enrichHosts sets computed API fields on each host: CredentialUnreadable,
// HostKeyTrusted, CredentialKind, AccessState, CorraldRunning, ExperienceLevel,
// and Diagnostics. It never clears or mutates stored credential_id/ciphertext.
func (s *Server) enrichHosts(ctx context.Context, ownerID int64, hosts ...*store.Host) {
	if len(hosts) == 0 {
		return
	}
	byID := make(map[int64]*store.Host, len(hosts))
	all := make([]*store.Host, 0, len(hosts))
	for _, h := range hosts {
		if h == nil {
			continue
		}
		byID[h.ID] = h
		all = append(all, h)
	}
	// Resolve any jump-host ancestors not already present in hosts so
	// jump_unavailable propagation works for both GET /api/hosts and GET /api/hosts/{id}.
	for i := 0; i < len(all); i++ {
		h := all[i]
		if h.JumpHostID == nil {
			continue
		}
		jid := *h.JumpHostID
		if _, ok := byID[jid]; ok {
			continue
		}
		if jh, err := s.store.Host(ctx, ownerID, jid); err == nil && jh != nil {
			byID[jh.ID] = jh
			all = append(all, jh)
		}
	}

	s.markHostCredentialState(ctx, ownerID, all...)
	adminDisabled := s.corraldAdminDisabled()
	corraldStates, _ := s.store.ListCorraldHostStates(ctx, ownerID)
	pinnedIDs, _ := s.store.ListPinnedHostIDs(ctx, ownerID)
	for _, h := range all {
		h.HostKeyTrusted = pinnedIDs[h.ID]
		h.CredentialKind = ComputeCredentialKind(h)
		h.AccessState = ComputeOwnAccessState(h)
	}
	// Propagate jump_unavailable across JumpHostID chains while preserving each
	// downstream host's own CredentialKind.
	resolved := make(map[int64]string, len(all))
	var resolveAccess func(h *store.Host, visiting map[int64]bool) string
	resolveAccess = func(h *store.Host, visiting map[int64]bool) string {
		if st, ok := resolved[h.ID]; ok {
			return st
		}
		own := h.AccessState
		if h.JumpHostID == nil {
			resolved[h.ID] = own
			return own
		}
		jid := *h.JumpHostID
		if visiting[jid] {
			resolved[h.ID] = store.AccessJumpUnavailable
			return store.AccessJumpUnavailable
		}
		jh := byID[jid]
		if jh == nil {
			resolved[h.ID] = store.AccessJumpUnavailable
			return store.AccessJumpUnavailable
		}
		visiting[h.ID] = true
		jState := resolveAccess(jh, visiting)
		delete(visiting, h.ID)
		if jumpStateBlocksDownstream(jState) {
			resolved[h.ID] = store.AccessJumpUnavailable
			return store.AccessJumpUnavailable
		}
		resolved[h.ID] = own
		return own
	}
	visiting := map[int64]bool{}
	for _, h := range hosts {
		if h == nil {
			continue
		}
		h.AccessState = resolveAccess(h, visiting)
		cs, hasRow := corraldStates[h.ID]
		h.CorraldRunning = !adminDisabled && hasRow && cs.State == "running" && !cs.UserPaused
		h.ExperienceLevel = HostExperienceLevel(h.Auth, h.CredentialUnreadable, h.Capabilities, h.CorraldRunning)
		h.Diagnostics = s.buildHostDiagnostics(h, cs, hasRow)
	}
}

// markHostCredentialState sets CredentialUnreadable on each host in hosts by
// checking its saved credential against the vault once per credential.
func (s *Server) markHostCredentialState(ctx context.Context, ownerID int64, hosts ...*store.Host) {
	if s.vault == nil || len(hosts) == 0 {
		return
	}
	need := false
	for _, h := range hosts {
		if h != nil && h.Auth != store.AuthAsk && h.CredentialID != nil {
			need = true
			break
		}
	}
	if !need {
		return
	}
	if len(hosts) == 1 {
		h := hosts[0]
		if c, err := s.store.Credential(ctx, ownerID, *h.CredentialID); err == nil {
			h.CredentialUnreadable = s.credentialUnreadable(c)
		}
		return
	}
	creds, err := s.store.ListCredentials(ctx, ownerID)
	if err != nil {
		return
	}
	unreadable := make(map[int64]bool, len(creds))
	for _, c := range creds {
		unreadable[c.ID] = s.credentialUnreadable(c)
	}
	for _, h := range hosts {
		if h != nil && h.Auth != store.AuthAsk && h.CredentialID != nil {
			h.CredentialUnreadable = unreadable[*h.CredentialID]
		}
	}
}

// Hosts --------------------------------------------------------------------

type hostBody struct {
	Name               string  `json:"name"`
	Address            string  `json:"address"`
	Port               int     `json:"port"`
	Username           string  `json:"username"`
	Auth               string  `json:"auth"`
	Password           string  `json:"password"`      // auth=password: new password (empty keeps the stored one)
	CredentialID       *int64  `json:"credential_id"` // auth=key
	JumpHostID         *int64  `json:"jump_host_id"`  // reached through this host of the user's, or null
	Persistence        string  `json:"persistence"`
	TmuxSession        string  `json:"tmux_session"`
	TmuxSocket         *string `json:"tmux_socket"`
	HerdrSession       string  `json:"herdr_session"`
	AutoDiscoverAgents *bool   `json:"auto_discover_agents,omitempty"`
	// Edits: the host's version the form was loaded at (see store.Host).
	// Omitted, the edit is saved whatever changed since.
	Version *int64 `json:"version"`
	// Short-lived server-issued token from POST /api/hosts/test or /install-key
	// carrying the verified host key so saving pins it immediately.
	HostKeyToken string `json:"host_key_token,omitempty"`
}

var (
	// herdrNameRE validates herdr session names (safe identifier subset).
	herdrNameRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	// tmuxNameRE is retained as an alias for herdr/default-name helpers;
	// arbitrary tmux session names are validated by validTmuxSessionName.
	tmuxNameRE       = herdrNameRE
	tmuxSocketNameRE = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)
	hostnameRE       = regexp.MustCompile(`^[A-Za-z0-9_]([A-Za-z0-9._-]{0,251}[A-Za-z0-9_])?$`)
	// The user name travels in the SSH protocol, never through a shell, so any
	// visible characters are fine (e.g. "user@corp", "DOMAIN\\user").
	sshUserRE  = regexp.MustCompile(`^[^\s\x00-\x1f\x7f]{1,255}$`)
	tmuxUnsafe = regexp.MustCompile(`[^A-Za-z0-9_-]`)
)

// isValidTmuxSocketName reports whether s is a safe tmux -L socket name:
// [A-Za-z0-9_.-]{1,64}, not starting with '-' (prevents CLI option injection),
// and not '.' or '..'.
func isValidTmuxSocketName(s string) bool {
	if s == "" || s == "." || s == ".." || strings.HasPrefix(s, "-") {
		return false
	}
	return tmuxSocketNameRE.MatchString(s)
}

// isValidTmuxSocket reports whether s is empty (default tmux socket), a valid
// -L socket name, or a valid -S absolute socket path.
func isValidTmuxSocket(s string) bool {
	if s == "" {
		return true
	}
	if strings.HasPrefix(s, "/") {
		return isValidTmuxSocketPath(s)
	}
	return isValidTmuxSocketName(s)
}

// validTmuxSessionName reports whether s is a valid tmux session name:
// 1..256 UTF-8 bytes, no control characters (spaces, '.', ':', non-ASCII allowed).
// Existing sessions on the host containing '#' or trailing ';' remain valid for
// read-only listing, attaching, and restoration.
func validTmuxSessionName(s string) bool {
	if len(s) == 0 || len(s) > 256 || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return false
		}
	}
	return true
}

// tmuxCreateNameReason checks additional restrictions when creating or renaming
// a tmux session: tmux expands '#' format strings (including '#(...)') and strips
// a trailing ';' as a command separator.
func tmuxCreateNameReason(s string) (reason, msg string) {
	if strings.ContainsRune(s, '#') {
		return "tmux_hash", "session name cannot contain '#'"
	}
	if strings.HasSuffix(s, ";") {
		return "tmux_trailing_semicolon", "session name cannot end with ';'"
	}
	return "", ""
}

// validTmuxCreateName reports whether s is safe to pass to tmux new-session -s
// or rename-session.
func validTmuxCreateName(s string) bool {
	if !validTmuxSessionName(s) {
		return false
	}
	reason, _ := tmuxCreateNameReason(s)
	return reason == ""
}

// tmuxSocketError returns a descriptive validation error message for a host's
// tmux_socket setting, or "" if valid.
func tmuxSocketError(s string) string {
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "/") {
		if len(s) > maxTmuxSocketPathBytes {
			return "absolute socket path must be at most 100 bytes (Unix domain socket sun_path limit)"
		}
		if strings.ContainsAny(s, `\,`) {
			return "socket path cannot contain '\\' or ','"
		}
		if !isValidTmuxSocketPath(s) {
			return "absolute socket path must be at most 100 bytes with no control characters, '\\', or ','"
		}
		return ""
	}
	if !isValidTmuxSocketName(s) {
		return "must be a socket name (1–64 letters, digits, dot, dash, underscore, not starting with '-') or an absolute path starting with '/' (at most 100 bytes, no control characters, '\\', or ',')"
	}
	return ""
}

// tmuxNormalizedName applies tmux's own '.' and ':' -> '_' rewrite before
// creating, renaming, or duplicate-checking sessions (required for tmux <= 3.0a
// and consistent with tmux 3.1+).
func tmuxNormalizedName(s string) string {
	return strings.NewReplacer(".", "_", ":", "_").Replace(s)
}

// hostDefaultName: a host's name where none is given — its address, cut to
// the 64 characters a name may have.
func hostDefaultName(addr string) string {
	if r := []rune(addr); len(r) > 64 {
		return string(r[:64])
	}
	return addr
}

// defaultTmuxSession is "corral-<user>" with characters tmux would rewrite replaced.
func defaultTmuxSession(username string) string {
	name := "corral-" + tmuxUnsafe.ReplaceAllString(username, "_")
	if len(name) > 64 {
		name = name[:64]
	}
	return name
}

type fieldError struct{ field, msg string }

func (e *fieldError) Error() string { return e.field + ": " + e.msg }

// validateHost checks a host's form; hostID is the host being edited (0 when
// creating).
func (s *Server) validateHost(ctx context.Context, owner *store.User, hostID int64, b *hostBody) error {
	return s.validateHostWithOptions(ctx, owner, hostID, b, false)
}

func (s *Server) validateHostWithOptions(ctx context.Context, owner *store.User, hostID int64, b *hostBody, allowDeferredKey bool) error {
	b.Name = strings.TrimSpace(b.Name)
	b.Address = strings.TrimSpace(b.Address)
	b.Username = strings.TrimSpace(b.Username)
	addr := strings.TrimSuffix(strings.TrimPrefix(b.Address, "["), "]")
	if !hostnameRE.MatchString(addr) && !strings.Contains(addr, ":") {
		return &fieldError{"address", "must be a host name or IP address"}
	}
	b.Address = addr
	// (No name given: the address is its name, as the form says it will be.)
	if b.Name == "" {
		b.Name = hostDefaultName(addr)
	}
	if len([]rune(b.Name)) > 64 {
		return &fieldError{"name", "at most 64 characters"}
	}
	if b.Port == 0 {
		b.Port = 22
	}
	if b.Port < 1 || b.Port > 65535 {
		return &fieldError{"port", "must be 1–65535"}
	}
	if !sshUserRE.MatchString(b.Username) {
		return &fieldError{"username", "enter the user name, without spaces"}
	}
	switch b.Auth {
	case store.AuthPassword, store.AuthAsk:
	case store.AuthKey:
		if allowDeferredKey && b.CredentialID == nil {
			break
		}
		if b.CredentialID == nil {
			return &fieldError{"credential_id", "choose a key"}
		}
		c, err := s.store.Credential(ctx, owner.ID, *b.CredentialID)
		if err != nil || c.Kind != store.CredPrivateKey {
			return &fieldError{"credential_id", "choose one of your keys"}
		}
	default:
		return &fieldError{"auth", "must be password, key or ask"}
	}
	if b.Persistence == "" {
		b.Persistence = store.PersistTmux
	}
	if b.Persistence != store.PersistNone && b.Persistence != store.PersistTmux && b.Persistence != store.PersistHerdr {
		return &fieldError{"persistence", "must be none, tmux or herdr"}
	}
	b.HerdrSession = strings.TrimSpace(b.HerdrSession)
	if b.HerdrSession != "" && !herdrNameRE.MatchString(b.HerdrSession) {
		return &fieldError{"herdr_session", "letters, digits, dash and underscore only"}
	}
	b.TmuxSession = strings.TrimSpace(b.TmuxSession)
	if b.TmuxSession == "" {
		b.TmuxSession = defaultTmuxSession(owner.Username)
	}
	if !validTmuxSessionName(b.TmuxSession) {
		return &fieldError{"tmux_session", "must be 1–256 bytes with no control characters"}
	}
	if _, msg := tmuxCreateNameReason(b.TmuxSession); msg != "" {
		return &fieldError{"tmux_session", msg}
	}
	b.TmuxSession = tmuxNormalizedName(b.TmuxSession)
	if b.TmuxSocket != nil {
		trimmed := strings.TrimSpace(*b.TmuxSocket)
		if msg := tmuxSocketError(trimmed); msg != "" {
			return &fieldError{"tmux_socket", msg}
		}
		*b.TmuxSocket = trimmed
	}
	// Hosts reached through this one need it reachable directly, with a
	// saved credential.
	var through []string
	if hostID != 0 {
		var err error
		if through, err = s.store.HostsThrough(ctx, owner.ID, hostID); err != nil {
			return err
		}
	}
	if len(through) > 0 && b.Auth == store.AuthAsk {
		return &fieldError{"auth", "other hosts are reached through this one: it needs a saved password or key"}
	}
	if b.JumpHostID != nil {
		if *b.JumpHostID == hostID {
			return &fieldError{"jump_host_id", "a host cannot be reached through itself"}
		}
		j, err := s.store.Host(ctx, owner.ID, *b.JumpHostID)
		if err != nil {
			return &fieldError{"jump_host_id", "choose one of your hosts"}
		}
		switch {
		case j.JumpHostID != nil:
			return &fieldError{"jump_host_id", "that host is itself reached through another one"}
		case j.Auth == store.AuthAsk || j.CredentialID == nil:
			return &fieldError{"jump_host_id", "that host needs a saved password or key to be a jump host"}
		case len(through) > 0:
			return &fieldError{"jump_host_id", "other hosts are reached through this one, so it cannot use a jump host itself"}
		}
	}
	return nil
}

func writeFieldError(w http.ResponseWriter, err error) bool {
	var fe *fieldError
	if errors.As(err, &fe) {
		writeErrorExtra(w, http.StatusUnprocessableEntity, "invalid_field", fe.msg, map[string]string{"field": fe.field})
		return true
	}
	return false
}

type hostAPIView struct {
	*store.Host
	AgyACPAvailable bool   `json:"agy_acp_available"`
	AgyACPReason    string `json:"agy_acp_reason,omitempty"`
}

func (s *Server) apiListHosts(w http.ResponseWriter, r *http.Request) {
	uid := currentUser(r).ID
	hosts, err := s.store.ListHosts(r.Context(), uid)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	s.enrichHosts(r.Context(), uid, hosts...)
	out := make([]hostAPIView, len(hosts))
	for i, h := range hosts {
		avail, reason := s.agyACPReadinessForHost(uid, h)
		out[i] = hostAPIView{
			Host:            h,
			AgyACPAvailable: avail,
			AgyACPReason:    reason,
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) apiGetHost(w http.ResponseWriter, r *http.Request) {
	h, ok := s.ownedHost(w, r)
	if !ok {
		return
	}
	s.enrichHosts(r.Context(), h.OwnerID, h)
	shared, _ := s.store.HasSharedHostAccount(r.Context(), h.OwnerID, h.ID)
	avail, reason := s.agyACPReadinessForHost(h.OwnerID, h)
	writeJSON(w, http.StatusOK, struct {
		*store.Host
		SharedAccount   bool   `json:"shared_account,omitempty"`
		AgyACPAvailable bool   `json:"agy_acp_available"`
		AgyACPReason    string `json:"agy_acp_reason,omitempty"`
	}{
		Host:            h,
		SharedAccount:   shared,
		AgyACPAvailable: avail,
		AgyACPReason:    reason,
	})
}

// PUT /api/hosts/{id}/install-hints toggles per-host install suggestions without
// bumping host version or connection version.
func (s *Server) apiSetHostInstallHints(w http.ResponseWriter, r *http.Request) {
	h, ok := s.ownedHost(w, r)
	if !ok {
		return
	}
	var b struct {
		Muted bool `json:"muted"`
	}
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if err := s.store.SetHostInstallHintsMuted(r.Context(), h.OwnerID, h.ID, b.Muted); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "no such host")
			return
		}
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"install_hints_muted": b.Muted})
}

func (s *Server) ownedHost(w http.ResponseWriter, r *http.Request) (*store.Host, bool) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "no such host")
		return nil, false
	}
	h, err := s.store.Host(r.Context(), currentUser(r).ID, id)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "no such host")
		return nil, false
	}
	return h, true
}

func (s *Server) apiCreateHost(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var b hostBody
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if b.Auth == store.AuthAsk {
		writeErrorExtra(w, http.StatusUnprocessableEntity, "invalid_field", "ask-every-time authentication is retired for new hosts", map[string]string{"field": "auth", "reason": "ask_retired"})
		return
	}
	if b.Auth == store.AuthPassword {
		if pol, perr := s.store.SecurityPolicy(r.Context()); perr == nil && pol.ForbidSavedPassword {
			writeErrorExtra(w, http.StatusUnprocessableEntity, "saved_password_forbidden", "saving host passwords is disabled by administrator policy", map[string]string{"field": "auth"})
			return
		}
	}
	if err := s.validateHost(r.Context(), u, 0, &b); err != nil {
		writeFieldError(w, err)
		return
	}
	tmuxSocket := ""
	if b.TmuxSocket != nil {
		tmuxSocket = *b.TmuxSocket
	}
	autoDiscover := true
	if b.AutoDiscoverAgents != nil {
		autoDiscover = *b.AutoDiscoverAgents
	}
	h := &store.Host{OwnerID: u.ID, Name: b.Name, Address: b.Address, Port: b.Port, Username: b.Username,
		Auth: b.Auth, Persistence: b.Persistence, TmuxSession: b.TmuxSession, TmuxSocket: tmuxSocket, HerdrSession: b.HerdrSession, JumpHostID: b.JumpHostID, AutoDiscoverAgents: autoDiscover}
	switch b.Auth {
	case store.AuthKey:
		h.CredentialID = b.CredentialID
	case store.AuthPassword:
		if b.Password == "" {
			writeErrorExtra(w, http.StatusUnprocessableEntity, "invalid_field", "enter the password", map[string]string{"field": "password"})
			return
		}
		id, err := s.saveCredential(r.Context(), u.ID, "password for "+b.Name, store.CredPassword, "", secret{Password: b.Password})
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		h.CredentialID = &id
	}
	created, err := s.store.CreateHost(r.Context(), h)
	if err != nil && created == nil && b.Auth == store.AuthPassword && h.CredentialID != nil {
		// Not saved: the password made for it goes too.
		_ = s.store.DeleteCredential(context.WithoutCancel(r.Context()), u.ID, *h.CredentialID)
	}
	if errors.Is(err, store.ErrSavedPasswordForbidden) {
		writeErrorExtra(w, http.StatusUnprocessableEntity, "saved_password_forbidden", "saving host passwords is disabled by administrator policy", map[string]string{"field": "auth"})
		return
	}
	if errors.Is(err, store.ErrJumpConflict) {
		writeError(w, http.StatusConflict, "jump_conflict", "the jump host cannot be used; it was changed meanwhile")
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	pinned := false
	jAddr, jPort, jFP, jumpBindOK := s.currentJumpBinding(r.Context(), u.ID, created.JumpHostID)
	if b.HostKeyToken != "" && jumpBindOK {
		bind := hostKeyTokenBinding{
			ownerID:         u.ID,
			address:         created.Address,
			port:            created.Port,
			username:        created.Username,
			jumpHostID:      created.JumpHostID,
			jumpAddress:     jAddr,
			jumpPort:        jPort,
			jumpFingerprint: jFP,
		}
		if hk := s.hostKeyTokens.take(b.HostKeyToken, bind); hk != nil {
			if err := s.store.PinHostKeyIfMatch(r.Context(), u.ID, created.ID, created.Address, created.Port, created.JumpHostID, hk); err == nil {
				pinned = true
			}
		}
	}
	if jumpBindOK {
		if caps := s.recentTestCaps.take(recentTestCapsBinding{
			ownerID:         u.ID,
			host:            created,
			credentialID:    created.CredentialID,
			password:        b.Password,
			jumpAddress:     jAddr,
			jumpPort:        jPort,
			jumpFingerprint: jFP,
		}); caps != nil {
			if updated, cerr := s.store.SaveHostCapabilitiesIfMatch(r.Context(), u.ID, created.ID, created.Address, created.Port, created.Username, created.JumpHostID, created.TmuxSocket, caps); cerr == nil && updated {
				created.Capabilities = caps
			}
		}
	}
	s.audit(r, "host.create", hostTarget(created), nil)
	s.enrichHosts(r.Context(), u.ID, created)
	// Only claim the fingerprint is trusted if this create actually pinned it
	// from a valid, matching host_key_token.
	created.HostKeyTrusted = pinned
	var shared bool
	if pinned {
		shared, _ = s.store.HasSharedHostAccount(r.Context(), created.OwnerID, created.ID)
	}
	writeJSON(w, http.StatusCreated, struct {
		*store.Host
		SharedAccount bool `json:"shared_account,omitempty"`
	}{
		Host:          created,
		SharedAccount: shared,
	})
}

// hostTurn runs f with the host's turn held (see underHostGate): edits do not
// interleave with opens, code-server starts or forwarding dials of the host.
func (s *Server) hostTurn(w http.ResponseWriter, r *http.Request, f func(w http.ResponseWriter)) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "no such host")
		return
	}
	resp, err := s.underHostGate(r.Context(), currentUser(r).ID, id, f)
	switch {
	case errors.Is(err, errGateBusy):
		writeError(w, http.StatusTooManyRequests, "busy", "this host is busy; try again in a moment")
	case err == nil:
		resp.writeTo(w)
	}
}

func (s *Server) apiUpdateHost(w http.ResponseWriter, r *http.Request) {
	var b hostBody
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	s.hostTurn(w, r, func(w http.ResponseWriter) { s.updateHost(w, r, &b) })
}

func (s *Server) updateHost(w http.ResponseWriter, r *http.Request, b *hostBody) {
	u := currentUser(r)
	h, ok := s.ownedHost(w, r)
	if !ok {
		return
	}
	// Saved since the form was loaded (on another device or tab): saving it
	// would silently undo that edit. Checked before anything is stored.
	if b.Version != nil && *b.Version != h.Version {
		writeHostChanged(w)
		return
	}
	// What terminals run in is chosen when opening; the old per-host
	// settings are kept as they are when an edit leaves them out.
	if b.Persistence == "" {
		b.Persistence, b.TmuxSession, b.HerdrSession = h.Persistence, h.TmuxSession, h.HerdrSession
	}
	if b.TmuxSocket == nil {
		cur := h.TmuxSocket
		b.TmuxSocket = &cur
	}
	if b.Auth == store.AuthAsk && h.Auth != store.AuthAsk {
		writeErrorExtra(w, http.StatusUnprocessableEntity, "invalid_field", "cannot switch a host to ask-every-time authentication", map[string]string{"field": "auth", "reason": "ask_retired"})
		return
	}
	if b.Auth == store.AuthPassword {
		if pol, perr := s.store.SecurityPolicy(r.Context()); perr == nil && pol.ForbidSavedPassword {
			writeErrorExtra(w, http.StatusUnprocessableEntity, "saved_password_forbidden", "saving host passwords is disabled by administrator policy", map[string]string{"field": "auth"})
			return
		}
	}
	if err := s.validateHost(r.Context(), u, h.ID, b); err != nil {
		writeFieldError(w, err)
		return
	}
	endpointChanged := h.Address != b.Address || h.Port != b.Port || !sameID(h.JumpHostID, b.JumpHostID)
	usernameChanged := h.Username != b.Username
	// Anything that changes what a connection to the host is: connections
	// made before are then neither reused nor borrowed nor kept in the pool.
	connChanged := endpointChanged || usernameChanged || h.Auth != b.Auth ||
		(b.Auth == store.AuthKey && !sameID(h.CredentialID, b.CredentialID)) || (b.Auth == store.AuthPassword && b.Password != "")
	oldCred := h.CredentialID
	oldAuth := h.Auth
	tmuxSocketChanged := b.TmuxSocket != nil && h.TmuxSocket != *b.TmuxSocket
	h.Name, h.Address, h.Port, h.Username, h.Persistence, h.TmuxSession = b.Name, b.Address, b.Port, b.Username, b.Persistence, b.TmuxSession
	if b.TmuxSocket != nil {
		h.TmuxSocket = *b.TmuxSocket
	}
	if b.AutoDiscoverAgents != nil {
		h.AutoDiscoverAgents = *b.AutoDiscoverAgents
	}
	h.HerdrSession = b.HerdrSession
	h.Auth = b.Auth
	h.JumpHostID = b.JumpHostID
	if b.Auth == store.AuthKey || b.Auth == store.AuthPassword {
		h.AccessReason = ""
	}

	var dropCred *int64 // a host-private password credential that is no longer used
	// A new password goes into a credential of its own, which the host is
	// switched to in the same save: refused, the host keeps its old one and
	// the new one is removed.
	var madeCred *int64
	switch b.Auth {
	case store.AuthKey:
		h.CredentialID = b.CredentialID
		if oldAuth == store.AuthPassword {
			dropCred = oldCred
		}
	case store.AuthAsk:
		h.CredentialID = nil
		if oldAuth == store.AuthPassword {
			dropCred = oldCred
		}
	case store.AuthPassword:
		keep := oldAuth == store.AuthPassword && oldCred != nil
		if b.Password == "" && !keep {
			writeErrorExtra(w, http.StatusUnprocessableEntity, "invalid_field", "enter the password", map[string]string{"field": "password"})
			return
		}
		if b.Password != "" {
			id, err := s.saveCredential(r.Context(), u.ID, "password for "+b.Name, store.CredPassword, "", secret{Password: b.Password})
			if err != nil {
				s.internalError(w, r, err)
				return
			}
			h.CredentialID = &id
			madeCred = &id
			if keep {
				dropCred = oldCred
			}
		}
	}
	err := s.store.UpdateHost(r.Context(), h, connChanged)
	// What follows the save is done whatever becomes of the request.
	bg, cancelBg := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
	defer cancelBg()
	if err != nil {
		if madeCred != nil {
			_ = s.store.DeleteCredential(bg, u.ID, *madeCred)
		}
		switch {
		case errors.Is(err, store.ErrNotFound):
			writeHostChanged(w) // changed or deleted since it was read
		case errors.Is(err, store.ErrSavedPasswordForbidden):
			writeErrorExtra(w, http.StatusUnprocessableEntity, "saved_password_forbidden", "saving host passwords is disabled by administrator policy", map[string]string{"field": "auth"})
		case errors.Is(err, store.ErrCredentialMissing):
			writeErrorExtra(w, http.StatusUnprocessableEntity, "invalid_field", "choose one of your keys", map[string]string{"field": "credential_id"})
		case errors.Is(err, store.ErrJumpConflict):
			writeError(w, http.StatusConflict, "jump_conflict", "the jump hosts were changed meanwhile; check and save again")
		default:
			s.internalError(w, r, err)
		}
		return
	}
	if dropCred != nil {
		_ = s.store.DeleteCredential(bg, u.ID, *dropCred)
	}
	if endpointChanged {
		_ = s.store.ForgetHostKey(bg, u.ID, h.ID) // a different machine is verified afresh
	}
	if b.HostKeyToken != "" {
		if jAddr, jPort, jFP, ok := s.currentJumpBinding(bg, u.ID, h.JumpHostID); ok {
			bind := hostKeyTokenBinding{
				ownerID:         u.ID,
				address:         h.Address,
				port:            h.Port,
				username:        h.Username,
				jumpHostID:      h.JumpHostID,
				jumpAddress:     jAddr,
				jumpPort:        jPort,
				jumpFingerprint: jFP,
			}
			if hk := s.hostKeyTokens.take(b.HostKeyToken, bind); hk != nil {
				_ = s.store.PinHostKeyIfMatch(bg, u.ID, h.ID, h.Address, h.Port, h.JumpHostID, hk)
			}
		}
	}
	if endpointChanged || usernameChanged {
		_ = s.store.ClearHostCapabilities(bg, u.ID, h.ID)
		_ = s.store.MarkCorraldRebind(bg, h.ID)
		if mgr := s.CorraldManager(); mgr != nil {
			mgr.DetachHost(h.ID)
		}
		s.corraldHints.forgetHost(u.ID, h.ID)
		s.permHooks.invalidateHostBackend(u.ID, h.ID)
	}
	if connChanged {
		// Nothing open through the old settings carries on, here or on the
		// hosts reached through this one.
		s.closeHostForwards(u.ID, h.ID)
		s.forgetHostCode(u.ID, h.ID)
		s.forgetHostHerdrInstall(u.ID, h.ID)
		s.permHooks.invalidateHostBackend(u.ID, h.ID)
		s.forgetThrough(bg, u.ID, h.ID)
		s.picks.dropHost(u.ID, h.ID)
		s.retryReconnectNow(u.ID, h.ID)
	} else if tmuxSocketChanged {
		s.picks.dropHost(u.ID, h.ID)
		s.retryReconnectNow(u.ID, h.ID)
	}
	if s.observer != nil {
		s.observer.InvalidateHost(u.ID, h.ID)
	}
	s.audit(r, "host.update", hostTarget(h), map[string]any{"endpoint_changed": endpointChanged, "connection_changed": connChanged})
	updated, _ := s.store.Host(bg, u.ID, h.ID)
	s.enrichHosts(bg, u.ID, updated)
	writeJSON(w, http.StatusOK, updated)
}

func writeHostChanged(w http.ResponseWriter) {
	writeError(w, http.StatusConflict, "host_changed", "this host was changed elsewhere; open it again to edit it")
}

func sameID(a, b *int64) bool { return (a == nil && b == nil) || (a != nil && b != nil && *a == *b) }

func (s *Server) apiDeleteHost(w http.ResponseWriter, r *http.Request) {
	s.hostTurn(w, r, func(w http.ResponseWriter) { s.deleteHost(w, r) })
}

func (s *Server) deleteHost(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	h, ok := s.ownedHost(w, r)
	if !ok {
		return
	}
	var opts struct {
		RemoveCorrald bool `json:"remove_corrald"`
		StopVSCode    bool `json:"stop_vscode"`
		RemoveVSCode  bool `json:"remove_vscode"`
	}
	rawBody, rerr := io.ReadAll(io.LimitReader(r.Body, 16<<10))
	if rerr != nil {
		writeError(w, http.StatusBadRequest, "bad_request", rerr.Error())
		return
	}
	hasBody := len(bytes.TrimSpace(rawBody)) > 0
	if hasBody {
		dec := json.NewDecoder(bytes.NewReader(rawBody))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&opts); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
	}
	// Hosts reached through it keep it.
	if names, err := s.store.HostsThrough(r.Context(), u.ID, h.ID); err == nil && len(names) > 0 {
		writeErrorExtra(w, http.StatusConflict, "jump_in_use", "other hosts are reached through this host", map[string]any{"hosts": names})
		return
	}

	// When an explicit request body is provided, strictly honor its options
	// (if all three flags are false, perform NO remote cleanup and do NOT fall
	// back to legacy VS Code stop — Item 20). Only an empty body uses the
	// legacy async VS Code stop path.
	var (
		reachable      = true
		corraldOutcome any
		vscodeOutcome  map[string]any
		stopCode       func()
	)
	fp := ""
	if k, kerr := s.store.HostKey(r.Context(), u.ID, h.ID); kerr == nil {
		fp = k.Fingerprint
	}
	if hasBody {
		if opts.RemoveCorrald || opts.StopVSCode || opts.RemoveVSCode {
			var (
				sshClient *ssh.Client
				release   = func() {}
			)
			// Borrow a running terminal SSH connection if available, else dial once.
			cfg := hostConfig(h)
			for _, rs := range s.terms.Running(u.ID, h.ID) {
				if baseHostConfig(rs.HostConfig) == cfg && rs.Client() != nil {
					sshClient = rs.Client()
					break
				}
			}
			if sshClient == nil {
				if t, terr := s.storedTarget(r.Context(), h); terr == nil {
					dctx, dcancel := context.WithTimeout(r.Context(), 15*time.Second)
					if dialed, derr := sshx.Dial(dctx, s.guard, *t); derr == nil {
						sshClient = dialed.Client
						if dialed.SeenKey != nil && fp == "" {
							fp = dialed.SeenKey.Fingerprint
						}
						release = func() { _ = dialed.Client.Close() }
					}
					dcancel()
				}
			}
			if sshClient == nil {
				reachable = false
			}
			if mgr := s.CorraldManager(); mgr != nil && opts.RemoveCorrald {
				if sshClient != nil {
					s.bestEffortUninstallDevinHook(r.Context(), u.ID, h.ID, sshClient)
				}
				co := mgr.DeleteHostCleanup(r.Context(), u.ID, h.ID, u.Username, fp, h.Username, true, sshClient)
				corraldOutcome = co
				if co != nil && co.State == "removed" {
					s.audit(r, "corrald.remove", hostTarget(h), map[string]any{"via": "host.delete"})
				}
			} else if mgr != nil {
				_ = mgr.DeleteHostCleanup(r.Context(), u.ID, h.ID, u.Username, fp, h.Username, false, nil)
			}
			if opts.StopVSCode || opts.RemoveVSCode {
				vscodeOutcome = s.deleteHostCodeCleanup(r.Context(), sshClient, opts.StopVSCode, opts.RemoveVSCode)
			}
			release()
		} else if mgr := s.CorraldManager(); mgr != nil {
			// All three options explicitly false: cancel any in-progress op and unregister without remote cleanup.
			_ = mgr.DeleteHostCleanup(r.Context(), u.ID, h.ID, u.Username, fp, h.Username, false, nil)
		}
	} else {
		// Legacy DELETE without request body: unregister corrald best-effort and stop VS Code async.
		if mgr := s.CorraldManager(); mgr != nil {
			_ = mgr.DeleteHostCleanup(r.Context(), u.ID, h.ID, u.Username, fp, h.Username, false, nil)
		}
		stopCode = s.codeStopperFor(r.Context(), h)
	}

	acct := s.hostAccountOf(r.Context(), u.ID, h.ID, h)
	if err := s.store.DeleteHost(r.Context(), u.ID, h.ID); errors.Is(err, store.ErrInUse) {
		names, _ := s.store.HostsThrough(r.Context(), u.ID, h.ID)
		writeErrorExtra(w, http.StatusConflict, "jump_in_use", "other hosts are reached through this host", map[string]any{"hosts": names})
		return
	} else if err != nil {
		s.internalError(w, r, err)
		return
	}
	// Deleted first, then closed: a connect finishing now fails its host re-check.
	if mgr := s.CorraldManager(); mgr != nil {
		detachFP := acct.fingerprint
		if detachFP == "" {
			detachFP = fp
		}
		detachUser := acct.username
		if detachUser == "" {
			detachUser = h.Username
		}
		mgr.DetachHostAccount(h.ID, detachFP, detachUser)
	}
	s.exitedAgents.forgetHost(u.ID, h.ID)
	s.onCorraldHostRemoved(r.Context(), u.ID, acct)
	s.cancelPendingForHost(u.ID, h.ID)
	s.cancelRestores(u.ID, h.ID)
	s.cancelReconnects(u.ID, h.ID)
	s.picks.dropHost(u.ID, h.ID)
	s.closeHostForwards(u.ID, h.ID)
	s.forgetHostCode(u.ID, h.ID)
	s.forgetHostHerdrInstall(u.ID, h.ID)
	s.corraldHints.forgetHost(u.ID, h.ID)
	s.codexPerms.forgetHost(u.ID, h.ID)
	s.permHooks.forgetHost(u.ID, h.ID)
	s.waitAlerts.endPermHost(u.ID, h.ID)
	s.ocBridgeNudge.forgetHost(u.ID, h.ID)
	s.ocContested.forgetHost(h.ID)
	if s.observer != nil {
		s.observer.InvalidateHost(u.ID, h.ID)
	}
	s.terms.CloseHost(u.ID, h.ID, "host deleted")
	if h.Auth == store.AuthPassword && h.CredentialID != nil {
		_ = s.store.DeleteCredential(r.Context(), u.ID, *h.CredentialID)
	}
	s.audit(r, "host.delete", hostTarget(h), nil)
	if stopCode != nil {
		stopCode()
	}
	resp := map[string]any{"ok": true, "deleted": true, "reachable": reachable}
	if corraldOutcome != nil {
		resp["corrald"] = corraldOutcome
	}
	if vscodeOutcome != nil {
		resp["vscode"] = vscodeOutcome
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) apiGetHostKey(w http.ResponseWriter, r *http.Request) {
	h, ok := s.ownedHost(w, r)
	if !ok {
		return
	}
	k, err := s.store.HostKey(r.Context(), currentUser(r).ID, h.ID)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusOK, map[string]any{"pinned": false})
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"pinned": true, "key_type": k.KeyType, "fingerprint": k.Fingerprint, "first_seen": k.FirstSeen})
}

func hostTarget(h *store.Host) string {
	return fmt.Sprintf("%s (%s@%s:%d)", h.Name, h.Username, h.Address, h.Port)
}

// Credentials --------------------------------------------------------------

type credentialView struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	PublicKey   string `json:"public_key"`
	Fingerprint string `json:"fingerprint"` // as ssh-keygen -l shows it: SHA256:…
	CreatedAt   int64  `json:"created_at"`
	Unreadable  bool   `json:"unreadable,omitempty"`
}

// keyFingerprint is an authorized_keys line's SHA256 fingerprint, "" for one not parsed.
func keyFingerprint(line string) string {
	pk, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil {
		return ""
	}
	return ssh.FingerprintSHA256(pk)
}

func (s *Server) apiListCredentials(w http.ResponseWriter, r *http.Request) {
	creds, err := s.store.ListCredentials(r.Context(), currentUser(r).ID)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	// Host-bound passwords are managed through the host form; list keys only.
	out := []credentialView{}
	for _, c := range creds {
		if c.Kind == store.CredPrivateKey {
			out = append(out, credentialView{
				ID:          c.ID,
				Name:        c.Name,
				Kind:        c.Kind,
				PublicKey:   c.PublicKey,
				Fingerprint: keyFingerprint(c.PublicKey),
				CreatedAt:   c.CreatedAt,
				Unreadable:  s.credentialUnreadable(c),
			})
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// generateEd25519Key creates a fresh Ed25519 keypair in memory with the
// standard "corral:<username>" comment, ready to persist or install.
func generateEd25519Key(username string) (sec secret, pubLine, fingerprint string, err error) {
	pk, sk, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return secret{}, "", "", err
	}
	block, err := ssh.MarshalPrivateKey(sk, "corral:"+username)
	if err != nil {
		return secret{}, "", "", err
	}
	sec.PrivateKey = string(pem.EncodeToMemory(block))
	pub, err := ssh.NewPublicKey(pk)
	if err != nil {
		return secret{}, "", "", err
	}
	pubLine = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub))) + " corral:" + username
	return sec, pubLine, ssh.FingerprintSHA256(pub), nil
}

func (s *Server) apiCreateCredential(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	var b struct {
		Name       string `json:"name"`
		Mode       string `json:"mode"` // "generate" or "import"
		PrivateKey string `json:"private_key"`
		Passphrase string `json:"passphrase"`
	}
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	b.Name = strings.TrimSpace(b.Name)
	if b.Name == "" || len([]rune(b.Name)) > 64 {
		writeErrorExtra(w, http.StatusUnprocessableEntity, "invalid_field", "required, at most 64 characters", map[string]string{"field": "name"})
		return
	}
	var sec secret
	var pubLine, fp string
	switch b.Mode {
	case "generate":
		var err error
		sec, pubLine, fp, err = generateEd25519Key(u.Username)
		if err != nil {
			s.internalError(w, r, err)
			return
		}
	case "import":
		var signer ssh.Signer
		var err error
		if b.Passphrase != "" {
			signer, err = ssh.ParsePrivateKeyWithPassphrase([]byte(b.PrivateKey), []byte(b.Passphrase))
		} else {
			signer, err = ssh.ParsePrivateKey([]byte(b.PrivateKey))
		}
		if err != nil {
			var missing *ssh.PassphraseMissingError
			if errors.As(err, &missing) {
				writeErrorExtra(w, http.StatusUnprocessableEntity, "invalid_field", "this key needs its passphrase", map[string]string{"field": "passphrase", "reason": "missing_passphrase"})
				return
			}
			if b.Passphrase != "" {
				// Distinguish a wrong passphrase for a valid encrypted key from an invalid key file.
				if errors.Is(err, x509.IncorrectPasswordError) {
					writeErrorExtra(w, http.StatusUnprocessableEntity, "invalid_field", "incorrect passphrase", map[string]string{"field": "passphrase", "reason": "wrong_passphrase"})
					return
				}
				if _, probeErr := ssh.ParsePrivateKey([]byte(b.PrivateKey)); errors.As(probeErr, &missing) {
					writeErrorExtra(w, http.StatusUnprocessableEntity, "invalid_field", "incorrect passphrase", map[string]string{"field": "passphrase", "reason": "wrong_passphrase"})
					return
				}
			}
			writeErrorExtra(w, http.StatusUnprocessableEntity, "invalid_field", "not a valid private key", map[string]string{"field": "private_key", "reason": "invalid_private_key"})
			return
		}
		sec.PrivateKey, sec.Passphrase = b.PrivateKey, b.Passphrase
		pub := signer.PublicKey()
		pubLine = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub))) + " corral:" + u.Username
		fp = ssh.FingerprintSHA256(pub)
	default:
		writeError(w, http.StatusBadRequest, "bad_request", "mode must be generate or import")
		return
	}
	id, err := s.saveCredential(r.Context(), u.ID, b.Name, store.CredPrivateKey, pubLine, sec)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	s.audit(r, "credential.create", b.Name, map[string]any{"mode": b.Mode, "fingerprint": fp})
	writeJSON(w, http.StatusCreated, credentialView{ID: id, Name: b.Name, Kind: store.CredPrivateKey, PublicKey: pubLine, Fingerprint: keyFingerprint(pubLine)})
}

func (s *Server) apiRenameCredential(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "no such key")
		return
	}
	var b struct {
		Name string `json:"name"`
	}
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	name := strings.TrimSpace(b.Name)
	if name == "" || len([]rune(name)) > 64 {
		writeErrorExtra(w, http.StatusUnprocessableEntity, "invalid_field", "required, at most 64 characters", map[string]string{"field": "name"})
		return
	}
	if err := s.store.RenameCredential(r.Context(), currentUser(r).ID, id, name); err != nil {
		writeError(w, http.StatusNotFound, "not_found", "no such key")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// beforeDeleteCredential is a test hook invoked between apiDeleteCredential's
// initial host-usage check and the atomic DeleteCredential call.
var beforeDeleteCredential func()

func (s *Server) apiDeleteCredential(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "no such key")
		return
	}
	c, err := s.store.Credential(r.Context(), u.ID, id)
	if err != nil || c.Kind != store.CredPrivateKey {
		writeError(w, http.StatusNotFound, "not_found", "no such key")
		return
	}
	users, err := s.store.HostsUsingCredential(r.Context(), u.ID, id)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if len(users) > 0 {
		writeErrorExtra(w, http.StatusConflict, "in_use", "this key is used by hosts", map[string]any{"hosts": users})
		return
	}
	if beforeDeleteCredential != nil {
		beforeDeleteCredential()
	}
	if err := s.store.DeleteCredential(r.Context(), u.ID, id); err != nil {
		if errors.Is(err, store.ErrInUse) {
			users, _ = s.store.HostsUsingCredential(r.Context(), u.ID, id)
			writeErrorExtra(w, http.StatusConflict, "in_use", "this key is used by hosts", map[string]any{"hosts": users})
			return
		}
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "no such key")
			return
		}
		s.internalError(w, r, err)
		return
	}
	s.audit(r, "credential.delete", c.Name, nil)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
