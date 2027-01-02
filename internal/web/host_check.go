package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/netguard"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/vault"
)

const (
	pendingHostKeyTTL = 10 * time.Minute
	pendingHostKeyMax = 256
)

type hostKeyTokenBinding struct {
	ownerID         int64
	address         string
	port            int
	username        string
	jumpHostID      *int64
	jumpAddress     string
	jumpPort        int
	jumpFingerprint string
}

type pendingHostKeyEntry struct {
	bind      hostKeyTokenBinding
	key       *store.HostKey
	expiresAt time.Time
}

// pendingHostKeys holds short-lived host keys verified during POST /api/hosts/test
// or POST /api/hosts/install-key so a subsequent save pins the exact key the user
// confirmed, without letting clients supply arbitrary key bytes.
type pendingHostKeys struct {
	mu      sync.Mutex
	entries map[string]pendingHostKeyEntry
}

func (p *pendingHostKeys) issue(bind hostKeyTokenBinding, key *store.HostKey) string {
	if key == nil || len(key.KeyData) == 0 || key.Fingerprint == "" {
		return ""
	}
	now := time.Now()
	tok := installNonce()
	if bind.jumpHostID != nil {
		v := *bind.jumpHostID
		bind.jumpHostID = &v
	}
	kcopy := &store.HostKey{
		KeyType:     key.KeyType,
		KeyData:     append([]byte(nil), key.KeyData...),
		Fingerprint: key.Fingerprint,
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.entries == nil {
		p.entries = make(map[string]pendingHostKeyEntry)
	}
	for k, e := range p.entries {
		if now.After(e.expiresAt) {
			delete(p.entries, k)
		}
	}
	for len(p.entries) >= pendingHostKeyMax {
		var oldestKey string
		var oldestTime time.Time
		for k, e := range p.entries {
			if oldestKey == "" || e.expiresAt.Before(oldestTime) {
				oldestKey, oldestTime = k, e.expiresAt
			}
		}
		if oldestKey == "" {
			break
		}
		delete(p.entries, oldestKey)
	}
	p.entries[tok] = pendingHostKeyEntry{
		bind:      bind,
		key:       kcopy,
		expiresAt: now.Add(pendingHostKeyTTL),
	}
	return tok
}

func (p *pendingHostKeys) take(token string, bind hostKeyTokenBinding) *store.HostKey {
	if token == "" {
		return nil
	}
	now := time.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.entries[token]
	if !ok {
		return nil
	}
	if now.After(e.expiresAt) {
		delete(p.entries, token)
		return nil
	}
	if e.bind.ownerID != bind.ownerID ||
		e.bind.address != bind.address ||
		e.bind.port != bind.port ||
		e.bind.username != bind.username ||
		!sameID(e.bind.jumpHostID, bind.jumpHostID) ||
		e.bind.jumpAddress != bind.jumpAddress ||
		e.bind.jumpPort != bind.jumpPort ||
		e.bind.jumpFingerprint != bind.jumpFingerprint {
		return nil
	}
	delete(p.entries, token)
	return &store.HostKey{
		KeyType:     e.key.KeyType,
		KeyData:     append([]byte(nil), e.key.KeyData...),
		Fingerprint: e.key.Fingerprint,
	}
}

// currentJumpBinding reads the jump host's current address, port, and pinned
// fingerprint under its host gate so host_key_token redemption only succeeds
// when the jump path has not changed since verification.
func (s *Server) currentJumpBinding(ctx context.Context, ownerID int64, jumpHostID *int64) (addr string, port int, fp string, ok bool) {
	if jumpHostID == nil {
		return "", 0, "", true
	}
	release, err := s.hostGate.acquire(ctx, [2]int64{ownerID, *jumpHostID})
	if err != nil {
		return "", 0, "", false
	}
	defer release()
	j, err := s.store.Host(ctx, ownerID, *jumpHostID)
	if err != nil {
		return "", 0, "", false
	}
	k, err := s.store.HostKey(ctx, ownerID, *jumpHostID)
	if err != nil || k.Fingerprint == "" {
		return "", 0, "", false
	}
	return j.Address, j.Port, k.Fingerprint, true
}

// A host's connection, checked from its form before it is saved (POST
// /api/hosts/test), and its public key put on it with a password typed once
// (POST /api/hosts/install-key). Both go the way a connection to open a
// terminal goes — the network guard, the jump host, the host's key, signing
// in — and say where it failed, in words of a fixed list: nothing a host
// said is passed on. Nothing is stored: not the password, nor the key seen
// (a host's key is pinned when it is first connected to, as before). Each is
// audited without its secrets, and counted per user like sign-in attempts:
// it can be used to look about the network.

// hostCheckBody is the form as it stands, and the host it edits (0: a new one).
type hostCheckBody struct {
	hostBody
	ID                int64  `json:"id"`
	VerifyFirstUse    bool   `json:"verify_first_use,omitempty"`
	AcceptFingerprint string `json:"accept_fingerprint,omitempty"`
	KeepCorrald       *bool  `json:"keep_corrald,omitempty"`
	PinHostKey        bool   `json:"pin_host_key,omitempty"`
}

// hostCheck says how far a connection got. Stage, where it stopped: address
// (the name or the guard), jump, connect (the port), ssh (no SSH server
// there), hostkey, auth; reason, why there (a word of a fixed list); field,
// the form's field that belongs to it. Fingerprint: the key the host showed
// (new hosts: to be compared with the host's own, before it is pinned on
// first connect). LoginTested: signing in was tried (not for a host whose
// password is asked each time); Open: such a host let it in with nothing.
type hostCheck struct {
	OK                   bool                    `json:"ok"`
	Stage                string                  `json:"stage,omitempty"`
	Reason               string                  `json:"reason,omitempty"`
	Field                string                  `json:"field,omitempty"`
	ProbeStatus          string                  `json:"probe_status,omitempty"` // "ok", "partial", "failed"
	ProbeReason          string                  `json:"probe_reason,omitempty"` // "timeout", "busy", "incomplete", "exec_failed"
	Fingerprint          string                  `json:"fingerprint,omitempty"`
	Expected             string                  `json:"expected,omitempty"`
	HostKeyToken         string                  `json:"host_key_token,omitempty"`
	CorraldEnabled       bool                    `json:"corrald_enabled,omitempty"`
	SharedAccount        bool                    `json:"shared_account,omitempty"`
	LoginTested          bool                    `json:"login_tested"`
	Open                 bool                    `json:"open,omitempty"`
	Installed            string                  `json:"installed,omitempty"`               // (install-key: "added" or "present")
	Switched             bool                    `json:"switched,omitempty"`                // (install-key with switch_to_key: host updated to key auth)
	Host                 *store.Host             `json:"host,omitempty"`                    // (updated host when Switched is true)
	Credential           *credentialView         `json:"credential,omitempty"`              // (install-key with generate_key_name: newly generated key)
	CreatedCredentialID  int64                   `json:"created_credential_id,omitempty"`   // (install-key: generated/saved credential ID for follow-up POST /api/hosts)
	GeneratedKeyName     string                  `json:"generated_key_name,omitempty"`      // (install-key: name of generated key)
	GeneratedPublicKeyFP string                  `json:"generated_public_key_fp,omitempty"` // (install-key: SHA256 fingerprint of generated public key)
	OrphanKeyPossible    bool                    `json:"orphan_key_possible,omitempty"`     // (install-key: key may have been appended remotely before failure)
	OperationID          string                  `json:"operation_id,omitempty"`            // (install-key: echoed idempotency operation_id)
	Capabilities         *store.HostCapabilities `json:"capabilities,omitempty"`
	Diagnostics          *store.HostDiagnostics  `json:"diagnostics,omitempty"`
	JumpHostID           int64                   `json:"jump_host_id,omitempty"`
	JumpHostName         string                  `json:"jump_host_name,omitempty"`
	JumpHop              string                  `json:"jump_hop,omitempty"`
	seenKey              *sshx.Pinned
	jumpAddress          string
	jumpPort             int
	jumpFingerprint      string
	probeStartedAt       time.Time
}

// recentTestCapsKey uniquely binds a server-verified capability check from
// POST /api/hosts/test (before the host exists in SQLite) to the exact host
// endpoint, auth mode, credential (key ID or SHA-256 password digest, never
// plaintext), and jump-host binding being created so apiCreateHost can persist
// it without trusting client-supplied capability JSON or leaking results across
// hosts, credentials, or modified jump hosts.
type recentTestCapsKey struct {
	OwnerID         int64
	Address         string
	Port            int
	Username        string
	Auth            string
	CredentialID    int64
	PasswordDigest  [32]byte
	JumpHostID      int64
	JumpAddress     string
	JumpPort        int
	JumpFingerprint string
	TmuxSocket      string
}

type recentTestCapsBinding struct {
	ownerID         int64
	host            *store.Host
	credentialID    *int64
	password        string
	jumpAddress     string
	jumpPort        int
	jumpFingerprint string
}

type recentTestCapsEntry struct {
	caps      *store.HostCapabilities
	expiresAt time.Time
}

type recentTestCapsCache struct {
	mu      sync.Mutex
	entries map[recentTestCapsKey]recentTestCapsEntry
}

const recentTestCapsTTL = 2 * time.Minute

func makeRecentTestCapsKey(bind recentTestCapsBinding) recentTestCapsKey {
	h := bind.host
	key := recentTestCapsKey{
		OwnerID:    bind.ownerID,
		Address:    h.Address,
		Port:       h.Port,
		Username:   h.Username,
		Auth:       h.Auth,
		TmuxSocket: h.TmuxSocket,
	}
	if h.Auth == store.AuthKey {
		cid := bind.credentialID
		if cid == nil {
			cid = h.CredentialID
		}
		if cid != nil {
			key.CredentialID = *cid
		}
	}
	if h.Auth == store.AuthPassword && bind.password != "" {
		key.PasswordDigest = sha256.Sum256([]byte(bind.password))
	}
	if h.JumpHostID != nil {
		key.JumpHostID = *h.JumpHostID
		key.JumpAddress = bind.jumpAddress
		key.JumpPort = bind.jumpPort
		key.JumpFingerprint = bind.jumpFingerprint
	}
	return key
}

func (c *recentTestCapsCache) put(bind recentTestCapsBinding, caps *store.HostCapabilities) {
	if c == nil || bind.host == nil || caps == nil || isUncheckedCaps(caps) {
		return
	}
	key := makeRecentTestCapsKey(bind)
	cp := *caps
	cp.Agents = maps.Clone(caps.Agents)
	cp.AgentVersions = maps.Clone(caps.AgentVersions)
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if c.entries == nil {
		c.entries = map[recentTestCapsKey]recentTestCapsEntry{}
	}
	for k, e := range c.entries {
		if now.After(e.expiresAt) {
			delete(c.entries, k)
		}
	}
	if len(c.entries) >= 256 {
		// Bound memory under bursty tests.
		c.entries = map[recentTestCapsKey]recentTestCapsEntry{}
	}
	c.entries[key] = recentTestCapsEntry{caps: &cp, expiresAt: now.Add(recentTestCapsTTL)}
}

func (c *recentTestCapsCache) take(bind recentTestCapsBinding) *store.HostCapabilities {
	if c == nil || bind.host == nil {
		return nil
	}
	key := makeRecentTestCapsKey(bind)
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok {
		return nil
	}
	delete(c.entries, key)
	if time.Now().After(e.expiresAt) {
		return nil
	}
	return e.caps
}

type hostCheckTargetOptions struct {
	allowDeferredKey bool
	requireFirstUse  bool
}

// hostCheckTarget is what reaching the form's host takes, as dialForOpen
// builds it: its credential (or the password typed; editing, the one
// stored where none is typed), its jump host, and the decision on its key —
// the one on record where the host is edited and its address, port and jump
// host are as they were; else none (shown, not pinned). A problem with the
// form is written as save would write it, and ok is false.
func (s *Server) hostCheckTarget(ctx context.Context, w http.ResponseWriter, r *http.Request, b *hostCheckBody, opts hostCheckTargetOptions) (t sshx.Target, _ *store.Host, initialPinned *store.HostKey, initialEndpointSame bool, ok bool) {
	u := currentUser(r)
	var h *store.Host
	if b.ID != 0 {
		var err error
		if h, err = s.store.Host(ctx, u.ID, b.ID); err != nil {
			writeError(w, http.StatusNotFound, "not_found", "no such host")
			return t, nil, nil, false, false
		}
		if b.Persistence == "" {
			b.Persistence, b.TmuxSession, b.HerdrSession = h.Persistence, h.TmuxSession, h.HerdrSession
		}
		if b.TmuxSocket == nil {
			cur := h.TmuxSocket
			b.TmuxSocket = &cur
		}
	}
	if err := s.validateHostWithOptions(ctx, u, b.ID, &b.hostBody, opts.allowDeferredKey); err != nil {
		if !writeFieldError(w, err) {
			s.internalError(w, r, err)
		}
		return t, nil, nil, false, false
	}
	t = sshx.Target{Address: b.Address, Port: b.Port, User: b.Username}
	switch b.Auth {
	case store.AuthAsk:
		t.ProbeOnly = true
	case store.AuthKey:
		if opts.allowDeferredKey && b.CredentialID == nil {
			break
		}
		_, sec, err := s.openCredential(ctx, u.ID, *b.CredentialID)
		if err != nil {
			if errors.Is(err, vault.ErrDecrypt) {
				writeErrorExtra(w, http.StatusConflict, "credential_unreadable", "stored credential cannot be decrypted; please re-enter it", map[string]string{"field": "credential_id"})
				return t, nil, nil, false, false
			}
			s.internalError(w, r, err)
			return t, nil, nil, false, false
		}
		t.PrivateKey, t.Passphrase = []byte(sec.PrivateKey), []byte(sec.Passphrase)
	case store.AuthPassword:
		switch {
		case b.Password != "":
			t.Password = b.Password
		// (The one stored: only to where it was stored for — another address, port or jump
		// host is another machine, which a password it was not given for is not sent to.)
		case h != nil && h.Auth == store.AuthPassword && h.CredentialID != nil && h.Address == b.Address && h.Port == b.Port && sameID(h.JumpHostID, b.JumpHostID):
			_, sec, err := s.openCredential(ctx, u.ID, *h.CredentialID)
			if err != nil {
				if errors.Is(err, vault.ErrDecrypt) {
					writeErrorExtra(w, http.StatusConflict, "credential_unreadable", "stored credential cannot be decrypted; please re-enter it", map[string]string{"field": "password"})
					return t, nil, nil, false, false
				}
				s.internalError(w, r, err)
				return t, nil, nil, false, false
			}
			t.Password = sec.Password
		case h != nil && h.Auth == store.AuthPassword && h.CredentialID != nil:
			writeErrorExtra(w, http.StatusUnprocessableEntity, "invalid_field", "the address changed: enter the password to check it", map[string]string{"field": "password"})
			return t, nil, nil, false, false
		default:
			writeErrorExtra(w, http.StatusUnprocessableEntity, "invalid_field", "enter the password", map[string]string{"field": "password"})
			return t, nil, nil, false, false
		}
	}
	tmuxSocket := ""
	if b.TmuxSocket != nil {
		tmuxSocket = *b.TmuxSocket
	}
	// (A host of its own to ask the store about: what the form says, the user's.)
	form := &store.Host{OwnerID: u.ID, Name: b.Name, Address: b.Address, Port: b.Port, Username: b.Username, Auth: b.Auth, TmuxSocket: tmuxSocket, JumpHostID: b.JumpHostID}
	if h != nil {
		form.ID = h.ID
	}
	var pinned *store.HostKey
	endpointSame := h != nil && h.Address == b.Address && h.Port == b.Port && sameID(h.JumpHostID, b.JumpHostID)
	if endpointSame {
		// (Not pinned yet: only ErrNotFound. Any other failure to read it is no
		// leave to sign in to whatever key is shown — as a connection's own does.)
		k, err := checkHostKey(s, ctx, u.ID, h.ID)
		switch {
		case err == nil:
			pinned = k
		case !errors.Is(err, store.ErrNotFound):
			s.internalError(w, r, err)
			return t, nil, nil, false, false
		}
	}
	acceptFP := strings.TrimSpace(b.AcceptFingerprint)
	verifyFirstUse := b.VerifyFirstUse || opts.requireFirstUse
	// (Decided in the handshake, before any credential is sent, as a connection's is.)
	t.Verify = func(seen *sshx.Pinned) error {
		if pinned != nil {
			if bytes.Equal(pinned.KeyData, seen.KeyData) {
				return nil
			}
			if acceptFP != "" && acceptFP == seen.Fingerprint {
				return nil
			}
			return &sshx.HostKeyChangedError{Expected: pinned.Fingerprint, Got: seen.Fingerprint}
		}
		if verifyFirstUse && (acceptFP == "" || acceptFP != seen.Fingerprint) {
			return &sshx.HostKeyUnknownError{Got: seen.Fingerprint, KeyType: seen.KeyType}
		}
		return nil
	}
	return t, form, pinned, endpointSame, true
}

// checkHostKey reads a host's pinned key for a check (a test's to fail).
var checkHostKey = func(s *Server, ctx context.Context, ownerID, hostID int64) (*store.HostKey, error) {
	return s.store.HostKey(ctx, ownerID, hostID)
}

// checkDial dials t (its jump host, for form, first), closes what it got at
// once — nothing is kept, pooled or used — and says how far it got.
func (s *Server) checkDial(ctx context.Context, form *store.Host, t sshx.Target) (hostCheck, error) {
	authField := "password"
	if form.Auth == store.AuthKey {
		authField = "credential_id"
	}
	jt, _, err := s.jumpTarget(ctx, form)
	if err != nil {
		if ctx.Err() != nil {
			return hostCheck{}, ctx.Err()
		}
		hc := hostCheck{Stage: "jump", Reason: jumpProblem(err), Field: "jump_host_id"}
		if jid, jname := jumpHostMeta(err); jid != 0 {
			hc.JumpHostID, hc.JumpHostName = jid, jname
		}
		return hc, nil
	}
	t.Jump = jt
	var jumpAddr, jumpFP string
	var jumpPort int
	if jt != nil {
		jumpAddr = jt.Address
		jumpPort = jt.Port
		if jt.Pinned != nil {
			jumpFP = jt.Pinned.Fingerprint
		}
	}
	res, err := sshx.Dial(ctx, s.guard, t)
	var caps *store.HostCapabilities
	var probeStatus, probeReason string
	var probeStartedAt time.Time
	if res != nil && res.Client != nil {
		if err == nil && !t.ProbeOnly {
			// Reuse the already-authenticated SSH connection to inspect host
			// capabilities (tmux/herdr versions, OS/arch) before closing it.
			// Record probe start time before running the remote check so a
			// probe started before a herdr install succeeded cannot later wipe
			// the succeeded install state.
			probeStartedAt = time.Now()
			pr := probeHostCapabilitiesWithStatus(ctx, res.Client, probeStartedAt.Unix(), form.TmuxSocket)
			caps = pr.Caps
			probeStatus = pr.Status
			probeReason = pr.Reason
		}
		res.Client.Close()
	}
	seen := ""
	var seenKey *sshx.Pinned
	if res != nil && res.SeenKey != nil {
		seen = res.SeenKey.Fingerprint
		seenKey = res.SeenKey
	}
	switch {
	case err == nil:
		// (Probing a host whose password is asked each time, and let in with none: said.)
		return hostCheck{OK: true, Fingerprint: seen, LoginTested: !t.ProbeOnly, Open: t.ProbeOnly, Capabilities: caps, ProbeStatus: probeStatus, ProbeReason: probeReason, seenKey: seenKey, jumpAddress: jumpAddr, jumpPort: jumpPort, jumpFingerprint: jumpFP, probeStartedAt: probeStartedAt}, nil
	case errors.Is(err, sshx.ErrProbed):
		return hostCheck{OK: true, Fingerprint: seen, seenKey: seenKey, jumpAddress: jumpAddr, jumpPort: jumpPort, jumpFingerprint: jumpFP}, nil
	}
	c, err := s.checkFailure(ctx, err)
	if c.Stage == "jump" && form.JumpHostID != nil && c.JumpHostID == 0 {
		c.JumpHostID = *form.JumpHostID
		if jh, jerr := s.store.Host(ctx, form.OwnerID, *form.JumpHostID); jerr == nil {
			c.JumpHostName = jh.Name
		}
	}
	if c.Stage == "auth" && c.Reason != "bad_key" {
		c.Field, c.Fingerprint = authField, seen
	}
	return c, err
}

// hostCheckAllowed counts one check of the user's (with sign-in's limits,
// in a count of its own); written and false where there have been too many.
func (s *Server) hostCheckAllowed(w http.ResponseWriter, r *http.Request) bool {
	if !s.auth.AllowAttempt("host-check:" + strconv.FormatInt(currentUser(r).ID, 10)) {
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many connection checks; try again in a few minutes")
		return false
	}
	return true
}

// POST /api/hosts/test: the form's host connected to as a terminal would be,
// and closed at once (hostCheck).
func (s *Server) apiTestHost(w http.ResponseWriter, r *http.Request) {
	if !s.hostCheckAllowed(w, r) {
		return
	}
	var b hostCheckBody
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "the form could not be read")
		return
	}
	ctx := r.Context()
	t, form, initialPinned, initialEndpointSame, ok := s.hostCheckTarget(ctx, w, r, &b, hostCheckTargetOptions{})
	if !ok {
		return
	}
	c, err := s.checkDial(ctx, form, t)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
		return
	}
	u := currentUser(r)
	if c.Stage == "hostkey" && c.Reason == "changed" && b.ID != 0 {
		c.CorraldEnabled = s.hasCorraldAuthForRotation(ctx, u.ID, b.ID, c.Expected)
		s.freezeCorraldOnHostKeyChanged(ctx, u.ID, b.ID)
	}
	if c.Stage == "jump" && c.Reason == "key_changed" {
		if form.JumpHostID != nil {
			s.freezeCorraldOnHostKeyChanged(ctx, u.ID, *form.JumpHostID)
		}
		if b.ID != 0 {
			s.freezeCorraldOnHostKeyChanged(ctx, u.ID, b.ID)
		}
	}
	if c.OK && c.seenKey != nil {
		acceptFP := strings.TrimSpace(b.AcceptFingerprint)
		if !c.LoginTested {
			// auth=ask (ProbeOnly) does not authenticate during test, so it cannot
			// commit host-key rotation or pin an existing host's key.
			needsLoginForKey := false
			if b.ID != 0 {
				if b.PinHostKey {
					needsLoginForKey = true
				} else if initialEndpointSame && initialPinned != nil && !bytes.Equal(initialPinned.KeyData, c.seenKey.KeyData) {
					needsLoginForKey = true
				} else if h, herr := s.store.Host(ctx, u.ID, b.ID); herr == nil &&
					h.Address == form.Address && h.Port == form.Port && sameID(h.JumpHostID, form.JumpHostID) {
					if k, kerr := checkHostKey(s, ctx, u.ID, h.ID); kerr == nil && !bytes.Equal(k.KeyData, c.seenKey.KeyData) {
						needsLoginForKey = true
					}
				}
			}
			if needsLoginForKey {
				c.OK = false
				c.Stage = "hostkey"
				c.Reason = "rotation_needs_login"
			}
		} else {
			issueToken := func() {
				c.HostKeyToken = s.hostKeyTokens.issue(hostKeyTokenBinding{
					ownerID:         u.ID,
					address:         form.Address,
					port:            form.Port,
					username:        form.Username,
					jumpHostID:      form.JumpHostID,
					jumpAddress:     c.jumpAddress,
					jumpPort:        c.jumpPort,
					jumpFingerprint: c.jumpFingerprint,
				}, toHostKey(c.seenKey))
			}
			failKeySave := func(kerr error) {
				c.OK = false
				c.Stage = "hostkey"
				c.Capabilities = nil
				var hk *sshx.HostKeyChangedError
				if errors.As(kerr, &hk) {
					c.Reason = "changed"
					c.Expected = hk.Expected
					c.Fingerprint = hk.Got
					if b.ID != 0 {
						c.CorraldEnabled = s.hasCorraldAuthForRotation(ctx, u.ID, b.ID, hk.Expected)
						s.freezeCorraldOnHostKeyChanged(ctx, u.ID, b.ID)
					}
				} else {
					c.Reason = "save_failed"
				}
			}
			if b.ID == 0 {
				issueToken()
			} else {
				release, gerr := s.hostGate.acquire(ctx, [2]int64{u.ID, b.ID})
				if gerr != nil {
					failKeySave(gerr)
				} else {
					func() {
						defer release()
						existing, herr := s.store.Host(ctx, u.ID, b.ID)
						endpointSame := herr == nil && existing.Address == form.Address && existing.Port == form.Port && sameID(existing.JumpHostID, form.JumpHostID)
						if !endpointSame {
							if b.PinHostKey || (initialEndpointSame && initialPinned != nil && !bytes.Equal(initialPinned.KeyData, c.seenKey.KeyData) && acceptFP != "" && acceptFP == c.seenKey.Fingerprint) {
								failKeySave(errHostEndpointChanged)
								return
							}
							issueToken()
							return
						}
						existingPinned, kerr := checkHostKey(s, ctx, u.ID, existing.ID)
						if kerr != nil && !errors.Is(kerr, store.ErrNotFound) {
							failKeySave(kerr)
							return
						}
						switch {
						case existingPinned != nil && !bytes.Equal(existingPinned.KeyData, c.seenKey.KeyData) && acceptFP != "" && acceptFP == c.seenKey.Fingerprint:
							// User explicitly trusted a rotated host key during test/save: commit
							// rotation with the exact same post-acceptance cleanup as session open.
							ok, accepted, terr := s.trustHostKey(ctx, existing, c.seenKey, acceptFP)
							if terr != nil || !ok {
								failKeySave(terr)
								return
							}
							if accepted {
								s.audit(r, "hostkey.accept", hostTarget(existing), map[string]any{"fingerprint": c.seenKey.Fingerprint})
								keepCorrald := b.KeepCorrald != nil && *b.KeepCorrald
								s.applyHostKeyRotation(ctx, u.ID, existing.ID, c.seenKey.Fingerprint, keepCorrald)
							}
						case existingPinned != nil && !bytes.Equal(existingPinned.KeyData, c.seenKey.KeyData):
							failKeySave(&sshx.HostKeyChangedError{Expected: existingPinned.Fingerprint, Got: c.seenKey.Fingerprint})
						case existingPinned == nil && b.PinHostKey && acceptFP != "" && acceptFP == c.seenKey.Fingerprint:
							// User explicitly verified and pinned an untrusted existing host (e.g. jump host).
							ok, _, terr := s.trustHostKey(ctx, existing, c.seenKey, "")
							if terr != nil || !ok {
								failKeySave(terr)
							}
						case existingPinned == nil:
							// New host, moved endpoint, or untrusted existing host: issue a short-lived
							// token so saving the host pins the verified host key immediately.
							issueToken()
						}
					}()
				}
			}
			// Only after full authentication and any requested host-key write succeed:
			// report whether another Corral user already binds this (fingerprint, username).
			if c.OK {
				if shared, serr := s.store.HasSharedHostAccountByFingerprint(ctx, u.ID, c.seenKey.Fingerprint, form.Username); serr == nil {
					c.SharedAccount = shared
				}
			}
		}
	}
	if c.OK && c.Capabilities != nil && !isUncheckedCaps(c.Capabilities) {
		if b.ID != 0 {
			if c.ProbeStatus != "failed" {
				s.maybeCacheHostCapabilities(ctx, u.ID, b.ID, form, c.Capabilities, c.probeStartedAt)
			}
		} else if c.ProbeStatus == "ok" || c.ProbeStatus == "partial" {
			s.recentTestCaps.put(recentTestCapsBinding{
				ownerID:         u.ID,
				host:            form,
				credentialID:    b.CredentialID,
				password:        t.Password,
				jumpAddress:     c.jumpAddress,
				jumpPort:        c.jumpPort,
				jumpFingerprint: c.jumpFingerprint,
			}, c.Capabilities)
		}
		var cs store.CorraldHostSummary
		var hasRow bool
		if b.ID != 0 {
			if states, serr := s.store.ListCorraldHostStates(ctx, u.ID); serr == nil {
				cs, hasRow = states[b.ID]
			}
		}
		formWithCaps := *form
		formWithCaps.Capabilities = c.Capabilities
		c.Diagnostics = s.buildHostDiagnostics(&formWithCaps, cs, hasRow)
	} else if c.OK && c.ProbeStatus == "failed" {
		c.Capabilities = nil
	}
	s.audit(r, "host.test", hostTarget(form), checkDetail(b.ID, c))
	writeJSON(w, http.StatusOK, c)
}

// maybeCacheHostCapabilities atomically persists probed capabilities on a saved
// host only if its endpoint, username, jump host, and tmux socket still match
// what was just checked.
func (s *Server) maybeCacheHostCapabilities(ctx context.Context, ownerID, hostID int64, form *store.Host, caps *store.HostCapabilities, probeStartedAt time.Time) {
	if caps == nil || hostID == 0 {
		return
	}
	if updated, err := s.store.SaveHostCapabilitiesIfMatch(ctx, ownerID, hostID, form.Address, form.Port, form.Username, form.JumpHostID, form.TmuxSocket, caps); err == nil && updated && caps.Herdr == store.CapMissing {
		s.clearStaleSucceededHerdrInstall(ownerID, hostID, probeStartedAt)
	}
}

func checkDetail(id int64, c hostCheck) map[string]any {
	d := map[string]any{"ok": c.OK, "login_tested": c.LoginTested}
	if id != 0 {
		d["host"] = id
	}
	if c.Stage != "" {
		d["stage"], d["reason"] = c.Stage, c.Reason
	}
	if c.Open {
		d["open"] = true
	}
	if c.Installed != "" {
		d["installed"] = c.Installed
	}
	if c.Switched {
		d["switched"] = true
	}
	return d
}

// installKeyBody: the form (its key the one to put on the host) and the
// password to sign in with this once (never stored, nor logged).
// When SwitchToKey is true and ID != 0, a successful install+verify switches
// the saved host to AuthKey and deletes its old password credential.
type installKeyBody struct {
	hostCheckBody
	InstallPassword  string `json:"install_password"`
	SwitchToKey      bool   `json:"switch_to_key,omitempty"`
	GenerateKeyName  string `json:"generate_key_name,omitempty"`
	OperationID      string `json:"operation_id,omitempty"`
	SaveGeneratedKey bool   `json:"save_generated_key,omitempty"`
}

var operationIDRE = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,96}$`)

// installKeyRequestHash hashes the non-secret parameters of an install-key
// operation so reusing operation_id with a different target or parameters is
// rejected as 409 operation_conflict. Never hashes or persists install_password.
func installKeyRequestHash(b *installKeyBody) string {
	port := b.Port
	if port == 0 {
		port = 22
	}
	var jumpID, credID int64
	if b.JumpHostID != nil {
		jumpID = *b.JumpHostID
	}
	if b.CredentialID != nil {
		credID = *b.CredentialID
	}
	addr := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(b.Address), "["), "]")
	payload := fmt.Sprintf("v1|%d|%s|%d|%s|%d|%t|%s|%d",
		b.ID, addr, port, strings.TrimSpace(b.Username), jumpID, b.SwitchToKey, strings.TrimSpace(b.GenerateKeyName), credID)
	sum := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(sum[:])
}

// keyComment: what of a key's comment goes onto the host with it — letters,
// digits and a few marks (it is written by echo, which some shells read
// backslashes in): the rest dropped.
var keyComment = regexp.MustCompile(`[^A-Za-z0-9@._:+=-]`)

// authorizedLine is the key as a line of authorized_keys: its type, its
// data and its comment (keyComment's), from the credential's public key.
func authorizedLine(publicKey string) (line, typ, data string, ok bool) {
	k, comment, _, _, err := ssh.ParseAuthorizedKey([]byte(strings.TrimSpace(publicKey)))
	if err != nil {
		return "", "", "", false
	}
	full := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))
	typ, data, _ = strings.Cut(full, " ")
	line = full
	if c := keyComment.ReplaceAllString(comment, ""); c != "" {
		line += " " + c
	}
	return line, typ, data, true
}

// installKeyScript puts the key line read from its input into the user's
// ~/.ssh/authorized_keys: the folder made (700) and the file (600) where
// they are not there; the line added only where that key (its type and
// data, as an entry: after any options, not in a comment) is not already
// in it, at the end, nothing else of it touched. Its words on a line of
// their own (a login file's output without a line break before it is not
// run into them). A
// link, or what is not a folder or a file there, or a file it may not write
// to, is said, not replaced. It prints "<nonce> OK added", "<nonce> OK
// present" or "<nonce> E <why>". Fixed POSIX script, run by sh whatever the
// user's shell is (fish too): it has no single quote nor backslash in it,
// so that it is the same however the login shell reads a quoted word. Its
// arguments: a hex nonce, and authorizedKeysScan; the key comes on its
// input, never on the command line.
const installKeyScript = `N=$1
A=$2
say() { echo; echo "$N $*"; }
umask 077
[ -n "$HOME" ] && [ -d "$HOME" ] || { say E nohome; exit 0; }
d=$HOME/.ssh
f=$d/authorized_keys
IFS= read -r k || [ -n "$k" ] || { say E nokey; exit 0; }
set -f
set -- $k
set +f
t=$1
b=$2
[ -n "$t" ] && [ -n "$b" ] || { say E nokey; exit 0; }
[ -L "$d" ] && { say E dirlink; exit 0; }
if [ ! -e "$d" ]; then mkdir -m 700 "$d" 2>/dev/null || { say E mkdir; exit 0; }; fi
[ -d "$d" ] || { say E notdir; exit 0; }
[ -L "$f" ] && { say E link; exit 0; }
if [ -e "$f" ] && [ ! -f "$f" ]; then say E notfile; exit 0; fi
if [ -f "$f" ]; then
  [ -r "$f" ] || { say E notreadable; exit 0; }
  awk -v b="$b" "$A" "$f" 2>/dev/null
  case $? in 0) say OK present; exit 0;; 3) ;; *) say E scan; exit 0;; esac
fi

new=
[ -e "$f" ] || new=1
if [ -z "$new" ] && [ ! -w "$f" ]; then say E notwritable; exit 0; fi
[ -w "$d" ] || [ -z "$new" ] || { say E notwritable; exit 0; }
if [ -s "$f" ] && [ -n "$(tail -c 1 "$f")" ]; then echo >> "$f" || { say E write; exit 0; }; fi
echo "$k" >> "$f" 2>/dev/null || { say E write; exit 0; }
[ -z "$new" ] || chmod 600 "$f" 2>/dev/null
say OK added
`

// authorizedKeysScan is the awk program installKeyScript asks whether the key
// is in authorized_keys already: exit 0 it is, 3 it is not (anything else:
// it could not be read). It leans to "it is": any line — but a blank one or
// one whose first character not blank is "#" — with the key's data (b, its
// base64) as a whole field of it, between blanks or at an end, whatever
// else the line has (options, the type's name, a comment, another key's
// comment). Options are not read: sshd's rules for them are many, and a
// line misread as without the key would have the key added again, without
// what that line restricts it to. A CR at a line's end is dropped (CRLF
// files). Each line is looked through for the data once, then blanks made
// spaces, so a long one costs little (BusyBox's awk too). Like the script,
// no single quote nor backslash in it (its tab and CR made by sprintf), so
// it is passed as it is, quoted, under any login shell.
const authorizedKeysScan = `BEGIN { tab = sprintf("%c", 9); cr = sprintf("%c", 13); found = 0 }
{
  l = $0
  if (index(l, b) == 0) next
  if (substr(l, length(l), 1) == cr) l = substr(l, 1, length(l) - 1)
  gsub(tab, " ", l)
  sub("^ +", "", l)
  if (l == "" || substr(l, 1, 1) == "#") next
  if (index(" " l " ", " " b " ") > 0) { found = 1; exit }
}
END { exit (found ? 0 : 3) }
`

// installKeyCommand: installKeyScript run by sh, with the nonce and authorizedKeysScan.
func installKeyCommand(nonce string) string {
	return "sh -c " + sshx.QuoteShell(installKeyScript) + " corral " + sshx.QuoteShell(nonce) + " " + sshx.QuoteShell(authorizedKeysScan)
}

// POST /api/hosts/install-key: the form's key put on the host — signed in
// with the password typed (used once), installKeyScript run, the key line on
// its input — and then signed in with the key, to see it take.
func (s *Server) apiInstallHostKey(w http.ResponseWriter, r *http.Request) {
	if !s.hostCheckAllowed(w, r) {
		return
	}
	var b installKeyBody
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "the form could not be read")
		return
	}
	if b.Auth != store.AuthKey {
		writeErrorExtra(w, http.StatusUnprocessableEntity, "invalid_field", "choose a key", map[string]string{"field": "auth"})
		return
	}
	if b.InstallPassword == "" {
		writeErrorExtra(w, http.StatusUnprocessableEntity, "invalid_field", "enter the password", map[string]string{"field": "install_password"})
		return
	}
	ctx := r.Context()
	u := currentUser(r)
	if b.SwitchToKey && b.ID != 0 && b.Version != nil {
		if cur, err := s.store.Host(ctx, u.ID, b.ID); err == nil && *b.Version != cur.Version {
			writeHostChanged(w)
			return
		}
	}
	wantGen := b.GenerateKeyName != ""
	genName := strings.TrimSpace(b.GenerateKeyName)
	if wantGen {
		if genName == "" || len([]rune(genName)) > 64 {
			writeErrorExtra(w, http.StatusUnprocessableEntity, "invalid_field", "required, at most 64 characters", map[string]string{"field": "name"})
			return
		}
		if b.CredentialID != nil {
			writeErrorExtra(w, http.StatusUnprocessableEntity, "invalid_field", "choose a key", map[string]string{"field": "credential_id"})
			return
		}
	}

	opID := strings.TrimSpace(b.OperationID)
	var reqHash string
	var existingOp *store.HostInstallKeyOp
	opClaimed := false
	opFinalized := false
	claimPort := b.Port
	if claimPort == 0 {
		claimPort = 22
	}
	targetLabel := fmt.Sprintf("%s@%s:%d", strings.TrimSpace(b.Username), strings.TrimSpace(b.Address), claimPort)
	if opID != "" {
		if !operationIDRE.MatchString(opID) {
			writeErrorExtra(w, http.StatusUnprocessableEntity, "invalid_field", "invalid operation_id", map[string]string{"field": "operation_id"})
			return
		}
		reqHash = installKeyRequestHash(&b)
		claimed, op, err := s.store.ClaimInstallKeyOp(ctx, u.ID, opID, b.ID, targetLabel, reqHash)
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		existingOp = op
		if !claimed {
			if existingOp == nil {
				s.internalError(w, r, errors.New("install key operation claim failed"))
				return
			}
			if existingOp.RequestHash != reqHash {
				writeError(w, http.StatusConflict, "operation_conflict", "operation_id was already used with different request parameters")
				return
			}
			if existingOp.State == store.InstallKeyStateInFlight {
				writeError(w, http.StatusConflict, "operation_in_flight", "this key installation is already in progress")
				return
			}
			if existingOp.State == store.InstallKeyStateBound && existingOp.ResultJSON != "" {
				var cached hostCheck
				if json.Unmarshal([]byte(existingOp.ResultJSON), &cached) == nil {
					cached.OperationID = opID
					if b.ID != 0 {
						if refreshed, err := s.store.Host(ctx, u.ID, b.ID); err == nil {
							s.enrichHosts(ctx, u.ID, refreshed)
							cached.Host = refreshed
						}
					}
					writeJSON(w, http.StatusOK, cached)
					return
				}
			}
			if existingOp.State == store.InstallKeyStateVerified && !b.SwitchToKey && existingOp.ResultJSON != "" {
				credOK := true
				if existingOp.CredentialID != nil {
					if _, err := s.store.Credential(ctx, u.ID, *existingOp.CredentialID); err != nil {
						credOK = false
					}
				}
				if credOK {
					var cached hostCheck
					if json.Unmarshal([]byte(existingOp.ResultJSON), &cached) == nil {
						cached.OperationID = opID
						writeJSON(w, http.StatusOK, cached)
						return
					}
				}
			}
			writeError(w, http.StatusConflict, "operation_conflict", "operation_id cannot be reused in its current state")
			return
		}
		opClaimed = true
	}

	var genSec secret
	var genPubLine, genFP string
	var genMade bool
	var createdCredID int64
	savedGenCred := false
	lastMilestone := store.InstallKeyStateFailed
	if existingOp != nil && (existingOp.State == store.InstallKeyStateKeySaved || existingOp.State == store.InstallKeyStateRemoteInstalled) {
		lastMilestone = existingOp.State
	}
	saveOpProgress := func(credID *int64, fp string) error {
		if opID == "" {
			return nil
		}
		bg, cancelBg := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancelBg()
		return s.store.SaveInstallKeyProgress(bg, u.ID, opID, credID, fp)
	}
	saveOp := func(state string, credID *int64, fp string, res *hostCheck) error {
		if opID == "" {
			return nil
		}
		var resJSON string
		if res != nil {
			if raw, merr := json.Marshal(res); merr == nil {
				resJSON = string(raw)
			}
		}
		bg, cancelBg := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancelBg()
		return s.store.UpsertInstallKeyOp(bg, &store.HostInstallKeyOp{
			OperationID:  opID,
			OwnerID:      u.ID,
			HostID:       b.ID,
			Target:       targetLabel,
			RequestHash:  reqHash,
			State:        state,
			CredentialID: credID,
			PublicKeyFP:  fp,
			ResultJSON:   resJSON,
		})
	}
	defer func() {
		if !opClaimed || opFinalized {
			return
		}
		var cid *int64
		if savedGenCred && createdCredID != 0 {
			v := createdCredID
			cid = &v
		} else if existingOp != nil && existingOp.CredentialID != nil {
			v := *existingOp.CredentialID
			cid = &v
		} else if b.CredentialID != nil {
			v := *b.CredentialID
			cid = &v
		}
		fp := genFP
		if fp == "" && existingOp != nil {
			fp = existingOp.PublicKeyFP
		}
		_ = saveOp(lastMilestone, cid, fp, nil)
	}()

	// If a previous attempt with the same operation_id already saved a generated
	// credential, reuse that credential instead of generating a duplicate key.
	var reusedCred *store.Credential
	var reusedFP string
	if existingOp != nil && existingOp.CredentialID != nil && wantGen {
		if cred, cerr := s.store.Credential(ctx, u.ID, *existingOp.CredentialID); cerr == nil && cred.Kind == store.CredPrivateKey {
			reusedCred = cred
			reusedFP = existingOp.PublicKeyFP
			cid := cred.ID
			b.CredentialID = &cid
		}
	}

	t, form, initialPinned, initialEndpointSame, ok := s.hostCheckTarget(ctx, w, r, &b.hostCheckBody, hostCheckTargetOptions{
		allowDeferredKey: wantGen && reusedCred == nil,
		requireFirstUse:  true,
	})
	if !ok {
		return
	}
	targetLabel = fmt.Sprintf("%s@%s:%d", form.Username, form.Address, form.Port)
	var line string

	var genKey func() ([]byte, string, error)
	if wantGen && reusedCred == nil {
		genKey = func() ([]byte, string, error) {
			sec, pubLine, fp, gerr := generateEd25519Key(u.Username)
			if gerr != nil {
				return nil, "", gerr
			}
			l, _, _, lok := authorizedLine(pubLine)
			if !lok {
				return nil, "", errors.New("generated key has no valid public key")
			}
			genSec, genPubLine, genFP, genMade = sec, pubLine, fp, true
			if opID != "" {
				// Persist generated credential before mutating remote authorized_keys so
				// mid-flight disconnects retry with the exact same keypair.
				cid, cerr := s.saveCredential(ctx, u.ID, genName, store.CredPrivateKey, genPubLine, genSec)
				if cerr != nil {
					return nil, "", cerr
				}
				createdCredID = cid
				savedGenCred = true
				b.CredentialID = &createdCredID
				s.audit(r, "credential.create", genName, map[string]any{"mode": "generate", "fingerprint": genFP})
				if serr := saveOpProgress(&createdCredID, genFP); serr != nil {
					return nil, "", serr
				}
				lastMilestone = store.InstallKeyStateKeySaved
			}
			return []byte(sec.PrivateKey), l, nil
		}
	} else {
		cred := reusedCred
		if cred == nil {
			var err error
			cred, err = s.store.Credential(ctx, u.ID, *b.CredentialID)
			if err != nil {
				s.internalError(w, r, err)
				return
			}
		}
		if reusedCred != nil {
			createdCredID = reusedCred.ID
			savedGenCred = true
			genPubLine = reusedCred.PublicKey
			genFP = reusedFP
			if genFP == "" {
				if pk, _, _, _, perr := ssh.ParseAuthorizedKey([]byte(strings.TrimSpace(reusedCred.PublicKey))); perr == nil {
					genFP = ssh.FingerprintSHA256(pk)
				}
			}
		}
		var lok bool
		line, _, _, lok = authorizedLine(cred.PublicKey)
		if !lok {
			writeErrorExtra(w, http.StatusUnprocessableEntity, "invalid_field", "this key has no public key to put on the host", map[string]string{"field": "credential_id"})
			return
		}
	}
	var onRemoteInstalled func(string)
	if opID != "" {
		onRemoteInstalled = func(_ string) {
			var cid *int64
			if savedGenCred && createdCredID != 0 {
				v := createdCredID
				cid = &v
			} else if b.CredentialID != nil {
				v := *b.CredentialID
				cid = &v
			}
			lastMilestone = store.InstallKeyStateRemoteInstalled
			if serr := saveOpProgress(cid, genFP); serr != nil && s.log != nil {
				s.log.Warn("install key op progress update failed", "state", store.InstallKeyStateRemoteInstalled, "err", serr)
			}
		}
	}
	c, err := s.installKey(ctx, form, t, b.InstallPassword, line, genKey, onRemoteInstalled)
	if err != nil {
		if opID != "" {
			var cid *int64
			if savedGenCred && createdCredID != 0 {
				v := createdCredID
				cid = &v
			} else if b.CredentialID != nil {
				v := *b.CredentialID
				cid = &v
			}
			opFinalized = true
			if serr := saveOp(lastMilestone, cid, genFP, nil); serr != nil && s.log != nil {
				s.log.Warn("install key op state update failed", "state", lastMilestone, "err", serr)
			}
		}
		if ctx.Err() != nil {
			writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
			return
		}
		s.internalError(w, r, err)
		return
	}
	if opID != "" {
		c.OperationID = opID
	}
	if c.Stage == "hostkey" && c.Reason == "changed" && b.ID != 0 {
		c.CorraldEnabled = s.hasCorraldAuthForRotation(ctx, u.ID, b.ID, c.Expected)
		s.freezeCorraldOnHostKeyChanged(ctx, u.ID, b.ID)
	}
	if c.Stage == "jump" && c.Reason == "key_changed" {
		if form.JumpHostID != nil {
			s.freezeCorraldOnHostKeyChanged(ctx, u.ID, *form.JumpHostID)
		}
		if b.ID != 0 {
			s.freezeCorraldOnHostKeyChanged(ctx, u.ID, b.ID)
		}
	}
	acceptFP := strings.TrimSpace(b.AcceptFingerprint)
	keepCorrald := b.KeepCorrald != nil && *b.KeepCorrald
	if c.OK && b.SwitchToKey && b.ID != 0 {
		if wantGen && genMade && !savedGenCred {
			var cerr error
			createdCredID, cerr = s.saveCredential(ctx, u.ID, genName, store.CredPrivateKey, genPubLine, genSec)
			if cerr != nil {
				s.internalError(w, r, cerr)
				return
			}
			b.CredentialID = &createdCredID
			savedGenCred = true
			s.audit(r, "credential.create", genName, map[string]any{"mode": "generate", "fingerprint": genFP})
		}
		if !s.switchHostToKey(w, r, u, b.ID, &b.hostBody, acceptFP, keepCorrald, &c) {
			if savedGenCred && opID == "" {
				bg, cancelBg := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				_ = s.store.DeleteCredential(bg, u.ID, createdCredID)
				cancelBg()
			} else if opID != "" {
				var cid *int64
				if savedGenCred && createdCredID != 0 {
					v := createdCredID
					cid = &v
				} else if b.CredentialID != nil {
					v := *b.CredentialID
					cid = &v
				}
				opFinalized = true
				if serr := saveOp(lastMilestone, cid, genFP, nil); serr != nil && s.log != nil {
					s.log.Warn("install key op state update failed", "state", lastMilestone, "err", serr)
				}
			}
			return
		}
		if savedGenCred {
			c.CreatedCredentialID = createdCredID
			c.GeneratedKeyName = genName
			c.GeneratedPublicKeyFP = genFP
			c.Credential = &credentialView{ID: createdCredID, Name: genName, Kind: store.CredPrivateKey, PublicKey: genPubLine, Fingerprint: genFP, CreatedAt: time.Now().Unix()}
		}
	}
	if c.OK && c.seenKey != nil && (b.ID == 0 || !c.Switched) {
		issueToken := func() {
			c.HostKeyToken = s.hostKeyTokens.issue(hostKeyTokenBinding{
				ownerID:         u.ID,
				address:         form.Address,
				port:            form.Port,
				username:        form.Username,
				jumpHostID:      form.JumpHostID,
				jumpAddress:     c.jumpAddress,
				jumpPort:        c.jumpPort,
				jumpFingerprint: c.jumpFingerprint,
			}, toHostKey(c.seenKey))
		}
		if b.ID == 0 {
			issueToken()
		} else if initialEndpointSame && initialPinned != nil && !bytes.Equal(initialPinned.KeyData, c.seenKey.KeyData) && acceptFP != "" && acceptFP == c.seenKey.Fingerprint {
			release, gerr := s.hostGate.acquire(ctx, [2]int64{u.ID, b.ID})
			if gerr != nil {
				c.OK = false
				c.Stage = "hostkey"
				c.Reason = "save_failed"
			} else {
				func() {
					defer release()
					existing, herr := s.store.Host(ctx, u.ID, b.ID)
					if herr != nil || existing.Address != form.Address || existing.Port != form.Port || !sameID(existing.JumpHostID, form.JumpHostID) {
						c.OK = false
						c.Stage = "hostkey"
						c.Reason = "save_failed"
						return
					}
					ok, accepted, terr := s.trustHostKey(ctx, existing, c.seenKey, acceptFP)
					if terr != nil || !ok {
						c.OK = false
						c.Stage = "hostkey"
						var hk *sshx.HostKeyChangedError
						if errors.As(terr, &hk) {
							c.Reason = "changed"
							c.Expected = hk.Expected
							c.Fingerprint = hk.Got
							c.CorraldEnabled = s.hasCorraldAuthForRotation(ctx, u.ID, b.ID, hk.Expected)
							s.freezeCorraldOnHostKeyChanged(ctx, u.ID, b.ID)
						} else {
							c.Reason = "save_failed"
						}
						return
					}
					if accepted {
						s.audit(r, "hostkey.accept", hostTarget(existing), map[string]any{"fingerprint": c.seenKey.Fingerprint})
						s.applyHostKeyRotation(ctx, u.ID, existing.ID, c.seenKey.Fingerprint, keepCorrald)
					}
				}()
			}
		} else {
			issueToken()
		}
	}
	if c.OK && wantGen {
		if genMade && !savedGenCred {
			var cerr error
			createdCredID, cerr = s.saveCredential(ctx, u.ID, genName, store.CredPrivateKey, genPubLine, genSec)
			if cerr != nil {
				s.internalError(w, r, cerr)
				return
			}
			savedGenCred = true
			s.audit(r, "credential.create", genName, map[string]any{"mode": "generate", "fingerprint": genFP})
		}
		if savedGenCred && createdCredID != 0 {
			c.CreatedCredentialID = createdCredID
			c.GeneratedKeyName = genName
			c.GeneratedPublicKeyFP = genFP
			if c.Credential == nil {
				c.Credential = &credentialView{ID: createdCredID, Name: genName, Kind: store.CredPrivateKey, PublicKey: genPubLine, Fingerprint: genFP, CreatedAt: time.Now().Unix()}
			}
		}
	}
	if c.OK && c.Capabilities != nil && !isUncheckedCaps(c.Capabilities) && b.ID != 0 {
		s.maybeCacheHostCapabilities(ctx, u.ID, b.ID, form, c.Capabilities, c.probeStartedAt)
		if c.Host != nil {
			if refreshed, err := s.store.Host(ctx, u.ID, b.ID); err == nil {
				s.enrichHosts(ctx, u.ID, refreshed)
				c.Host = refreshed
			}
		}
	}
	if opID != "" {
		var cid *int64
		if savedGenCred && createdCredID != 0 {
			v := createdCredID
			cid = &v
		} else if b.CredentialID != nil {
			v := *b.CredentialID
			cid = &v
		}
		opFinalized = true
		var serr error
		switch {
		case c.OK && c.Switched:
			serr = saveOp(store.InstallKeyStateBound, cid, genFP, &c)
		case c.OK:
			serr = saveOp(store.InstallKeyStateVerified, cid, genFP, &c)
		default:
			serr = saveOp(lastMilestone, cid, genFP, nil)
		}
		if serr != nil && s.log != nil {
			s.log.Warn("install key op final state persist failed", "err", serr)
		}
	}
	s.audit(r, "host.install_key", hostTarget(form), checkDetail(b.ID, c))
	writeJSON(w, http.StatusOK, c)
}

// switchHostToKey atomically switches an existing host to AuthKey after its
// public key has been installed and verified. On error it writes the HTTP
// response and returns false, leaving the caller to return without auditing
// a completed switch.
func (s *Server) switchHostToKey(w http.ResponseWriter, r *http.Request, u *store.User, hostID int64, b *hostBody, acceptFP string, keepCorrald bool, c *hostCheck) bool {
	var switchedHost *store.Host
	var errResp bool
	resp, err := s.underHostGate(r.Context(), u.ID, hostID, func(gw http.ResponseWriter) {
		h, err := s.store.Host(r.Context(), u.ID, hostID)
		if err != nil {
			errResp = true
			writeError(gw, http.StatusNotFound, "not_found", "no such host")
			return
		}
		if b.Version != nil && *b.Version != h.Version {
			errResp = true
			writeHostChanged(gw)
			return
		}
		if b.Persistence == "" {
			b.Persistence, b.TmuxSession, b.HerdrSession = h.Persistence, h.TmuxSession, h.HerdrSession
		}
		if b.TmuxSocket == nil {
			cur := h.TmuxSocket
			b.TmuxSocket = &cur
		}
		if err := s.validateHost(r.Context(), u, h.ID, b); err != nil {
			errResp = true
			if !writeFieldError(gw, err) {
				s.internalError(gw, r, err)
			}
			return
		}
		// Re-confirm inside the host gate that the target key credential still exists
		// (UpdateHost also enforces this atomically in SQLite).
		if b.CredentialID == nil {
			errResp = true
			writeErrorExtra(gw, http.StatusUnprocessableEntity, "invalid_field", "choose a key", map[string]string{"field": "credential_id"})
			return
		}
		if cred, cerr := s.store.Credential(r.Context(), u.ID, *b.CredentialID); cerr != nil || cred.Kind != store.CredPrivateKey {
			errResp = true
			writeErrorExtra(gw, http.StatusUnprocessableEntity, "invalid_field", "choose one of your keys", map[string]string{"field": "credential_id"})
			return
		}
		endpointChanged := h.Address != b.Address || h.Port != b.Port || !sameID(h.JumpHostID, b.JumpHostID)
		usernameChanged := h.Username != b.Username
		connChanged := endpointChanged || usernameChanged || h.Auth != store.AuthKey || !sameID(h.CredentialID, b.CredentialID)
		oldCred := h.CredentialID
		oldAuth := h.Auth
		h.Name, h.Address, h.Port, h.Username, h.Persistence, h.TmuxSession = b.Name, b.Address, b.Port, b.Username, b.Persistence, b.TmuxSession
		if b.TmuxSocket != nil {
			h.TmuxSocket = *b.TmuxSocket
		}
		h.HerdrSession = b.HerdrSession
		h.Auth = store.AuthKey
		h.CredentialID = b.CredentialID
		h.JumpHostID = b.JumpHostID

		err = s.store.UpdateHost(r.Context(), h, connChanged)
		bg, cancelBg := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
		defer cancelBg()
		if err != nil {
			errResp = true
			switch {
			case errors.Is(err, store.ErrNotFound):
				writeHostChanged(gw)
			case errors.Is(err, store.ErrCredentialMissing):
				writeErrorExtra(gw, http.StatusUnprocessableEntity, "invalid_field", "choose one of your keys", map[string]string{"field": "credential_id"})
			case errors.Is(err, store.ErrJumpConflict):
				writeError(gw, http.StatusConflict, "jump_conflict", "the jump hosts were changed meanwhile; check and save again")
			default:
				s.internalError(gw, r, err)
			}
			return
		}
		if oldAuth == store.AuthPassword && oldCred != nil {
			_ = s.store.DeleteCredential(bg, u.ID, *oldCred)
		}
		if endpointChanged {
			_ = s.store.ForgetHostKey(bg, u.ID, h.ID)
		}
		if c.seenKey != nil {
			if endpointChanged {
				if err := s.store.PinHostKeyIfMatch(bg, u.ID, h.ID, h.Address, h.Port, h.JumpHostID, toHostKey(c.seenKey)); err != nil {
					c.OK = false
					c.Stage = "hostkey"
					c.Reason = "save_failed"
				}
			} else {
				ok, accepted, terr := s.trustHostKey(bg, h, c.seenKey, acceptFP)
				if terr != nil || !ok {
					c.OK = false
					c.Stage = "hostkey"
					var hk *sshx.HostKeyChangedError
					if errors.As(terr, &hk) {
						c.Reason = "changed"
						c.Expected = hk.Expected
						c.Fingerprint = hk.Got
						c.CorraldEnabled = s.hasCorraldAuthForRotation(bg, u.ID, h.ID, hk.Expected)
						s.freezeCorraldOnHostKeyChanged(bg, u.ID, h.ID)
					} else {
						c.Reason = "save_failed"
					}
				} else if accepted {
					s.audit(r, "hostkey.accept", hostTarget(h), map[string]any{"fingerprint": c.seenKey.Fingerprint})
					s.applyHostKeyRotation(bg, u.ID, h.ID, c.seenKey.Fingerprint, keepCorrald)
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
			s.closeHostForwards(u.ID, h.ID)
			s.forgetHostCode(u.ID, h.ID)
			s.permHooks.invalidateHostBackend(u.ID, h.ID)
			s.forgetThrough(bg, u.ID, h.ID)
			s.picks.dropHost(u.ID, h.ID)
		}
		updated, _ := s.store.Host(bg, u.ID, h.ID)
		s.enrichHosts(bg, u.ID, updated)
		switchedHost = updated
	})
	if err != nil {
		if errors.Is(err, errGateBusy) {
			writeError(w, http.StatusTooManyRequests, "busy", "this host is busy; try again in a moment")
		} else {
			writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
		}
		return false
	}
	if errResp {
		resp.writeTo(w)
		return false
	}
	c.Switched = true
	c.Host = switchedHost
	return true
}

// installKey signs in to t's host with password (not its key), runs
// installKeyScript with line on its input, closes that connection, and signs
// in with the key (checkDial) to see it take. Stage "install": the script
// said why it did not (reason its word); "verify": put there, but signing in
// with it did not work (reason as checkDial's).
func (s *Server) installKey(ctx context.Context, form *store.Host, keyed sshx.Target, password, line string, genKey func() (privKey []byte, line string, err error), onRemoteInstalled func(string)) (hostCheck, error) {
	pw := keyed
	pw.PrivateKey, pw.Passphrase, pw.ProbeOnly = nil, nil, false
	pw.Password = password
	jt, _, err := s.jumpTarget(ctx, form)
	if err != nil {
		if ctx.Err() != nil {
			return hostCheck{}, ctx.Err()
		}
		hc := hostCheck{Stage: "jump", Reason: jumpProblem(err), Field: "jump_host_id"}
		if jid, jname := jumpHostMeta(err); jid != 0 {
			hc.JumpHostID, hc.JumpHostName = jid, jname
		}
		return hc, nil
	}
	pw.Jump = jt
	res, err := sshx.Dial(ctx, s.guard, pw)
	if err != nil {
		c, cerr := s.checkFailure(ctx, err)
		if c.Stage == "jump" && form.JumpHostID != nil && c.JumpHostID == 0 {
			c.JumpHostID = *form.JumpHostID
			if jh, jerr := s.store.Host(ctx, form.OwnerID, *form.JumpHostID); jerr == nil {
				c.JumpHostName = jh.Name
			}
		}
		if c.Stage == "auth" {
			c.Field = "install_password"
		}
		return c, cerr
	}
	defer res.Client.Close()
	if genKey != nil {
		privKey, genLine, gerr := genKey()
		if gerr != nil {
			return hostCheck{}, gerr
		}
		keyed.PrivateKey = privKey
		line = genLine
	}
	nonce := installNonce()
	ectx, cancel := context.WithTimeout(ctx, 20*time.Second)
	out, err := sshx.Exec(ectx, res.Client, installKeyCommand(nonce), 64<<10, sshx.ExecOptions{Stdin: strings.NewReader(line + "\n"), Interactive: true, AwaitSlot: 2 * time.Second})
	cancel()
	res.Client.Close()
	if err != nil && len(out.Out) == 0 {
		if ctx.Err() != nil {
			return hostCheck{}, ctx.Err()
		}
		return hostCheck{Stage: "install", Reason: "failed", OrphanKeyPossible: true}, nil
	}
	said := installSaid(string(out.Out), nonce)
	installed := ""
	switch {
	case said == "OK added":
		installed = "added"
	case said == "OK present":
		installed = "present"
	case strings.HasPrefix(said, "E "):
		why := strings.TrimPrefix(said, "E ")
		if !installReasons[why] {
			why = "failed"
		}
		return hostCheck{Stage: "install", Reason: why}, nil
	default:
		return hostCheck{Stage: "install", Reason: "failed", OrphanKeyPossible: true}, nil
	}
	if onRemoteInstalled != nil {
		onRemoteInstalled(installed)
	}
	// (Signed in with the key to the very machine the password went to: its key
	// as that connection saw it, whatever is on record.)
	first := res.SeenKey
	prev := keyed.Verify
	keyed.RequireKeySign = true
	keyed.Verify = func(seen *sshx.Pinned) error {
		if first == nil || !bytes.Equal(first.KeyData, seen.KeyData) {
			exp := ""
			if first != nil {
				exp = first.Fingerprint
			}
			return &sshx.HostKeyChangedError{Expected: exp, Got: seen.Fingerprint}
		}
		if prev != nil {
			if err := prev(seen); err != nil {
				return err
			}
		}
		return nil
	}
	c, err := s.checkDial(ctx, form, keyed)
	if err != nil {
		return c, err
	}
	c.Installed = installed
	switch {
	case c.OK:
	case installed == "present" && c.Stage == "auth" && c.Reason != "key_not_challenged":
		// (There already, and signing in with it refused: that line is not
		// what it seems — restricted, or not right. Nothing is added.)
		c.Stage, c.Reason, c.Field = "install", "present_but_refused", ""
	default:
		if installed == "added" {
			c.OrphanKeyPossible = true
		}
		c.Stage = "verify:" + c.Stage
	}
	return c, nil
}

// installSaid: what installKeyScript said, from its output (a line of its
// own, its nonce first; the last of them), "" for none.
func installSaid(out, nonce string) string {
	said := ""
	for _, l := range strings.Split(out, "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimRight(l, "\r"), nonce+" "); ok {
			said = rest
		}
	}
	return said
}

// installReasons: the words installKeyScript says why it did not in.
var installReasons = map[string]bool{"notreadable": true, "scan": true, "nohome": true, "nokey": true, "dirlink": true, "mkdir": true, "notdir": true, "link": true, "notfile": true, "notwritable": true, "write": true}

// checkFailure is checkDial's account of a dial's failure (its jump host
// and the rest, as there).
func (s *Server) checkFailure(ctx context.Context, err error) (hostCheck, error) {
	var hk *sshx.HostKeyChangedError
	var hku *sshx.HostKeyUnknownError
	var je *sshx.JumpError
	switch {
	case ctx.Err() != nil && !errors.Is(err, context.DeadlineExceeded):
		return hostCheck{}, ctx.Err()
	case errors.As(err, &je):
		hop := "jump"
		if je.Through {
			hop = "target"
		}
		c := hostCheck{Stage: "jump", Field: "jump_host_id", Reason: jumpReason(err), JumpHop: hop}
		switch {
		case errors.As(je.Err, &hk):
			c.Reason = "key_changed"
		case errors.Is(je.Err, sshx.ErrAuthFailed):
			c.Reason = "auth_failed"
		case errors.Is(je.Err, netguard.ErrForbidden):
			c.Reason = "forbidden"
		}
		return c, nil
	case errors.As(err, &hk):
		return hostCheck{Stage: "hostkey", Reason: "changed", Field: "address", Fingerprint: hk.Got, Expected: hk.Expected}, nil
	case errors.As(err, &hku):
		return hostCheck{Stage: "hostkey", Reason: "unknown", Fingerprint: hku.Got}, nil
	case errors.Is(err, netguard.ErrForbidden):
		reason := "forbidden"
		if errors.Is(err, netguard.ErrForbiddenLoopback) {
			reason = "forbidden_loopback"
		}
		return hostCheck{Stage: "address", Reason: reason, Field: "address"}, nil
	case errors.Is(err, sshx.ErrInteractiveAuthRequired):
		return hostCheck{Stage: "auth", Reason: "interactive_required", LoginTested: true}, nil
	case errors.Is(err, sshx.ErrKeyNotChallenged):
		return hostCheck{Stage: "auth", Reason: "key_not_challenged", LoginTested: true}, nil
	case errors.Is(err, sshx.ErrAuthNotOffered):
		return hostCheck{Stage: "auth", Reason: "not_offered", LoginTested: true}, nil
	case errors.Is(err, sshx.ErrAuthFailed):
		return hostCheck{Stage: "auth", Reason: "refused", LoginTested: true}, nil
	}
	switch why := failureReason(err); why {
	case "dns":
		return hostCheck{Stage: "address", Reason: "dns", Field: "address"}, nil
	case "bad_key":
		return hostCheck{Stage: "auth", Reason: "bad_key", Field: "credential_id"}, nil
	case "handshake_algo":
		return hostCheck{Stage: "ssh", Reason: "algo"}, nil
	case "handshake_reset":
		return hostCheck{Stage: "ssh", Reason: "reset"}, nil
	case "handshake":
		return hostCheck{Stage: "ssh", Reason: "handshake", Field: "port"}, nil
	case "refused":
		return hostCheck{Stage: "connect", Reason: "refused", Field: "port"}, nil
	default:
		return hostCheck{Stage: "connect", Reason: why, Field: "address"}, nil
	}
}

// installNonce: a marker of the gateway's own for one run of installKeyScript.
func installNonce() string {
	b := make([]byte, 12)
	rand.Read(b)
	return hex.EncodeToString(b)
}
