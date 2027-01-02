package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
)

const (
	AuthPassword = "password" // stored password credential
	AuthKey      = "key"      // stored private key credential
	AuthAsk      = "ask"      // password typed at connect time, never stored

	CredKindPrivateKey = "private_key"
	CredKindPassword   = "password"
	CredKindNone       = "none"

	AccessReady                = "ready"
	AccessNeedsCredential      = "needs_credential"
	AccessLegacyAsk            = "legacy_ask"
	AccessCredentialUnreadable = "credential_unreadable"
	AccessHostKeyUnverified    = "host_key_unverified"
	AccessJumpUnavailable      = "jump_unavailable"

	AccessReasonPasswordPolicy = "password_policy"

	PersistNone  = "none"
	PersistTmux  = "tmux"
	PersistHerdr = "herdr"

	CapUnknown   = "unknown"
	CapMissing   = "missing"
	CapInstalled = "installed"
	CapBroken    = "broken"

	ProtoUnknown     = "unknown"
	ProtoAvailable   = "available"
	ProtoUnavailable = "unavailable"

	ProcUnknown    = "unknown"
	ProcReadable   = "readable"
	ProcUnreadable = "unreadable"
	ProcMissing    = "missing"

	TriUnknown = "unknown"
	TriYes     = "yes"
	TriNo      = "no"

	DiagAvailable     = "available"
	DiagPartial       = "partial"
	DiagUnavailable   = "unavailable"
	DiagUnknown       = "unknown"
	DiagNotEnabled    = "not_enabled"
	DiagNotConfigured = "not_configured"
	DiagNotNeeded     = "not_needed"

	CorraldDiagRunning      = "running"
	CorraldDiagStopped      = "stopped"
	CorraldDiagNotInstalled = "not_installed"
	CorraldDiagUnsupported  = "unsupported"
)

// HostCapabilities holds cached remote capability probe results for a host.
// Any item that could not be read stays empty / CapUnknown rather than CapMissing.
type HostCapabilities struct {
	Tmux           string            `json:"tmux"`
	TmuxVersion    string            `json:"tmux_version,omitempty"`
	TmuxSessions   string            `json:"tmux_sessions,omitempty"`
	Herdr          string            `json:"herdr"`
	HerdrVersion   string            `json:"herdr_version,omitempty"`
	OS             string            `json:"os,omitempty"`
	Arch           string            `json:"arch,omitempty"`
	Machine        string            `json:"machine,omitempty"`
	Distro         string            `json:"distro,omitempty"`
	ProcStat       string            `json:"proc_stat,omitempty"`
	ProcEnviron    string            `json:"proc_environ,omitempty"`
	Python3        string            `json:"python3,omitempty"`
	Python3Version string            `json:"python3_version,omitempty"`
	Python3SQLite3 string            `json:"python3_sqlite3,omitempty"`
	InContainer    string            `json:"in_container,omitempty"`
	IsWSL          string            `json:"is_wsl,omitempty"`
	SFTP           string            `json:"sftp,omitempty"`
	StreamLocal    string            `json:"streamlocal,omitempty"`
	Agents         map[string]string `json:"agents,omitempty"`
	AgentVersions  map[string]string `json:"agent_versions,omitempty"`
	CheckedAt      int64             `json:"checked_at,omitempty"`
}

// HostReadinessItem summarizes one of the six canonical user-facing readiness
// dimensions (terminal, files, persistence, agent_detect, convo_read,
// live_updates) so host diagnostics, onboarding checklists, and empty states
// share a single structured source of truth.
type HostReadinessItem struct {
	ID         string            `json:"id"`
	Status     string            `json:"status"`
	ReasonCode string            `json:"reason_code,omitempty"`
	NextAction string            `json:"next_action,omitempty"`
	Command    string            `json:"command,omitempty"`
	Params     map[string]string `json:"params,omitempty"`
}

// HostDiagIssue identifies a structured diagnostic reason or environment note
// with sanitized template parameters for UI localization.
type HostDiagIssue struct {
	Code   string            `json:"code"`
	Params map[string]string `json:"params,omitempty"`
}

// HostDiagItem describes the server-evaluated readiness of one Corral feature
// on a host.
type HostDiagItem struct {
	Feature        string            `json:"feature"`
	Status         string            `json:"status"`
	Optional       bool              `json:"optional,omitempty"`
	ReasonCode     string            `json:"reason_code,omitempty"`
	SuggestionCode string            `json:"suggestion_code,omitempty"`
	Params         map[string]string `json:"params,omitempty"`
}

// HostDiagnostics holds server-evaluated capability diagnostics computed from
// cached or live HostCapabilities plus local corrald/herdr state.
type HostDiagnostics struct {
	CheckedAt    int64               `json:"checked_at,omitempty"`
	NeedsProbe   bool                `json:"needs_probe,omitempty"`
	CorraldState string              `json:"corrald_state"`
	PrimaryIssue *HostDiagIssue      `json:"primary_issue,omitempty"`
	Notes        []HostDiagIssue     `json:"notes,omitempty"`
	Items        []HostDiagItem      `json:"items"`
	Readiness    []HostReadinessItem `json:"readiness,omitempty"`
}

type Host struct {
	ID              int64  `json:"id"`
	OwnerID         int64  `json:"-"`
	Name            string `json:"name"`
	Address         string `json:"address"`
	Port            int    `json:"port"`
	Username        string `json:"username"`
	Auth            string `json:"auth"`
	CredentialID    *int64 `json:"credential_id"`
	JumpHostID      *int64 `json:"jump_host_id"` // reached through this host of the same owner
	Persistence     string `json:"persistence"`
	TmuxSession     string `json:"tmux_session"`
	TmuxSocket      string `json:"tmux_socket,omitempty"`
	HerdrSession    string `json:"herdr_session"`
	CreatedAt       int64  `json:"created_at"`
	UpdatedAt       int64  `json:"updated_at"`
	LastConnectedAt int64  `json:"last_connected_at"`
	// Version changes with every saved edit; an edit is only saved while
	// the host is still at the version it was loaded at.
	Version int64 `json:"version"`
	// ConnVersion changes with every edit to what a connection to the host
	// is (target, user, authentication, saved password) or the key it trusts.
	ConnVersion int64 `json:"-"`
	// Cached host capability check result (JSON + checked_at in hosts table).
	Capabilities       *HostCapabilities `json:"capabilities,omitempty"`
	InstallHintsMuted  bool              `json:"install_hints_muted,omitempty"`
	AutoDiscoverAgents bool              `json:"auto_discover_agents"`
	AccessReason       string            `json:"access_reason,omitempty"`
	// Computed by the web layer (not stored in SQLite):
	CredentialKind       string           `json:"credential_kind,omitempty"`
	AccessState          string           `json:"access_state,omitempty"`
	CredentialUnreadable bool             `json:"credential_unreadable,omitempty"`
	HostKeyTrusted       bool             `json:"host_key_trusted,omitempty"`
	CorraldRunning       bool             `json:"corrald_running,omitempty"`
	ExperienceLevel      string           `json:"experience_level,omitempty"`
	Diagnostics          *HostDiagnostics `json:"diagnostics,omitempty"`
}

const hostCols = `id, owner_id, name, address, port, username, auth, credential_id, persistence, tmux_session, tmux_socket, herdr_session, created_at, updated_at, last_connected_at, conn_version, version, jump_host_id, capabilities_json, capabilities_checked_at, install_hints_muted, auto_discover_agents, access_reason`

func scanHost(row interface{ Scan(...any) error }) (*Host, error) {
	h := &Host{}
	var cred, jump sql.NullInt64
	var capsJSON string
	var capsCheckedAt int64
	var hintsMuted int
	var autoDiscover int
	err := row.Scan(&h.ID, &h.OwnerID, &h.Name, &h.Address, &h.Port, &h.Username, &h.Auth, &cred,
		&h.Persistence, &h.TmuxSession, &h.TmuxSocket, &h.HerdrSession, &h.CreatedAt, &h.UpdatedAt, &h.LastConnectedAt, &h.ConnVersion, &h.Version, &jump,
		&capsJSON, &capsCheckedAt, &hintsMuted, &autoDiscover, &h.AccessReason)
	if err != nil {
		return nil, notFound(err)
	}
	if cred.Valid {
		h.CredentialID = &cred.Int64
	}
	if jump.Valid {
		h.JumpHostID = &jump.Int64
	}
	h.InstallHintsMuted = hintsMuted != 0
	h.AutoDiscoverAgents = autoDiscover != 0
	if capsJSON != "" {
		var caps HostCapabilities
		if json.Unmarshal([]byte(capsJSON), &caps) == nil {
			if capsCheckedAt > 0 {
				caps.CheckedAt = capsCheckedAt
			}
			h.Capabilities = &caps
		}
	}
	return h, nil
}

func (s *Store) ListHosts(ctx context.Context, ownerID int64) ([]*Host, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+hostCols+` FROM hosts WHERE owner_id = ? ORDER BY name COLLATE NOCASE, id`, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Host{}
	for rows.Next() {
		h, err := scanHost(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

func (s *Store) Host(ctx context.Context, ownerID, id int64) (*Host, error) {
	return scanHost(s.db.QueryRowContext(ctx, `SELECT `+hostCols+` FROM hosts WHERE owner_id = ? AND id = ?`, ownerID, id))
}

// ErrJumpConflict: the jump host chosen cannot be one (any more): it is
// itself reached through another host, has no saved credential, or the host
// saved has others reached through it. Checked in the same statement as the
// save, so concurrent edits cannot build a chain.
var ErrJumpConflict = errors.New("the jump host cannot be used")

// ErrCredentialMissing: the private-key credential referenced by a host update
// does not exist (e.g. deleted concurrently) or does not belong to the owner.
var ErrCredentialMissing = errors.New("credential not found")

// ErrSavedPasswordForbidden: the administrator security policy forbids saving
// host passwords.
var ErrSavedPasswordForbidden = errors.New("saving host passwords is disabled by administrator policy")

// CountHosts returns the number of hosts owned by ownerID.
func (s *Store) CountHosts(ctx context.Context, ownerID int64) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM hosts WHERE owner_id = ?`, ownerID).Scan(&n)
	return n, err
}

// jumpOK is the SQL condition (with its arguments) that a host (id; 0 for a
// new one) with jump host jump and authentication auth keeps jump hosts one
// level deep, each with a saved credential.
func jumpOK(ownerID, id int64, jump *int64, auth string) (string, []any) {
	return `(? IS NULL OR (? != ? AND EXISTS (SELECT 1 FROM hosts j WHERE j.owner_id = ? AND j.id = ? AND j.jump_host_id IS NULL
		       AND j.auth != 'ask' AND j.credential_id IS NOT NULL)))
		 AND ((? IS NULL AND ? != 'ask') OR NOT EXISTS (SELECT 1 FROM hosts d WHERE d.owner_id = ? AND d.jump_host_id = ?))`,
		[]any{jump, jump, id, ownerID, jump, jump, auth, ownerID, id}
}

// CreateHost saves a new host. On an error, the host returned is non-nil
// only if it was saved (and reading it back failed).
func (s *Store) CreateHost(ctx context.Context, h *Host) (*Host, error) {
	now := s.unix()
	cond, args := jumpOK(h.OwnerID, 0, h.JumpHostID, h.Auth)
	policyCond := ""
	if h.Auth == AuthPassword {
		policyCond = ` AND NOT EXISTS (SELECT 1 FROM security_policy WHERE id = 1 AND forbid_saved_password = 1)`
	}
	accessReason := h.AccessReason
	if (h.Auth == AuthKey || h.Auth == AuthPassword) && h.CredentialID != nil {
		accessReason = ""
	}
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO hosts (owner_id, name, address, port, username, auth, credential_id, persistence, tmux_session, tmux_socket, herdr_session, created_at, updated_at, jump_host_id, auto_discover_agents, access_reason)
		 SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ? WHERE `+cond+policyCond,
		append([]any{h.OwnerID, h.Name, h.Address, h.Port, h.Username, h.Auth, h.CredentialID, h.Persistence, h.TmuxSession, h.TmuxSocket, h.HerdrSession, now, now, h.JumpHostID, boolInt(h.AutoDiscoverAgents), accessReason}, args...)...)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		if h.Auth == AuthPassword {
			if pol, perr := s.SecurityPolicy(ctx); perr == nil && pol.ForbidSavedPassword {
				return nil, ErrSavedPasswordForbidden
			}
		}
		return nil, ErrJumpConflict
	}
	// Saved: from here on a host is returned, also if reading it back fails.
	id, _ := res.LastInsertId()
	created, err := s.Host(ctx, h.OwnerID, id)
	if err != nil {
		saved := *h
		saved.ID = id
		return &saved, err
	}
	return created, nil
}

// UpdateHost saves a host if it is still at h.Version (ErrNotFound if not)
// and bumps that; with newConn it also bumps the connection version, its
// own and that of the hosts reached through it.
func (s *Store) UpdateHost(ctx context.Context, h *Host, newConn bool) error {
	if h.Auth == AuthKey && h.CredentialID == nil {
		return ErrCredentialMissing
	}
	bump := 0
	if newConn {
		bump = 1
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var prevSocket, prevCapsJSON string
	_ = tx.QueryRowContext(ctx, `SELECT tmux_socket, capabilities_json FROM hosts WHERE owner_id = ? AND id = ?`, h.OwnerID, h.ID).Scan(&prevSocket, &prevCapsJSON)
	accessReason := h.AccessReason
	if (h.Auth == AuthKey || h.Auth == AuthPassword) && h.CredentialID != nil {
		accessReason = ""
	}
	cond, args := jumpOK(h.OwnerID, h.ID, h.JumpHostID, h.Auth)
	queryArgs := append([]any{h.Name, h.Address, h.Port, h.Username, h.Auth, h.CredentialID, h.Persistence, h.TmuxSession, h.TmuxSocket, h.HerdrSession, h.JumpHostID, boolInt(h.AutoDiscoverAgents), accessReason, s.unix(), bump,
		h.OwnerID, h.ID, h.Version}, args...)
	credCond := ""
	if h.Auth == AuthKey {
		credCond = ` AND EXISTS (SELECT 1 FROM credentials WHERE owner_id = ? AND id = ? AND kind = ?)`
		queryArgs = append(queryArgs, h.OwnerID, *h.CredentialID, CredPrivateKey)
	}
	policyCond := ""
	if h.Auth == AuthPassword {
		policyCond = ` AND NOT EXISTS (SELECT 1 FROM security_policy WHERE id = 1 AND forbid_saved_password = 1)`
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE hosts SET name = ?, address = ?, port = ?, username = ?, auth = ?, credential_id = ?, persistence = ?, tmux_session = ?, tmux_socket = ?,
		   herdr_session = ?, jump_host_id = ?, auto_discover_agents = ?, access_reason = ?, updated_at = ?, conn_version = conn_version + ?, version = version + 1
		 WHERE owner_id = ? AND id = ? AND version = ? AND `+cond+credCond+policyCond,
		queryArgs...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		// Changed or gone since (ErrNotFound), policy forbade passwords,
		// credential vanished concurrently (ErrCredentialMissing), or the jump
		// hosts no longer allow it.
		var v int64
		if err := tx.QueryRowContext(ctx, `SELECT version FROM hosts WHERE owner_id = ? AND id = ?`, h.OwnerID, h.ID).Scan(&v); err != nil || v != h.Version {
			return ErrNotFound
		}
		if h.Auth == AuthPassword {
			var forbid int
			if err := tx.QueryRowContext(ctx, `SELECT forbid_saved_password FROM security_policy WHERE id = 1`).Scan(&forbid); err == nil && forbid != 0 {
				return ErrSavedPasswordForbidden
			}
		}
		if h.Auth == AuthKey {
			var ok int
			if err := tx.QueryRowContext(ctx, `SELECT 1 FROM credentials WHERE owner_id = ? AND id = ? AND kind = ?`, h.OwnerID, *h.CredentialID, CredPrivateKey).Scan(&ok); err != nil {
				return ErrCredentialMissing
			}
		}
		return ErrJumpConflict
	}
	if prevSocket != h.TmuxSocket && prevCapsJSON != "" {
		var caps HostCapabilities
		if uerr := json.Unmarshal([]byte(prevCapsJSON), &caps); uerr == nil {
			if caps.TmuxSessions != "" {
				caps.TmuxSessions = ""
				if b, merr := json.Marshal(&caps); merr == nil {
					if _, err := tx.ExecContext(ctx, `UPDATE hosts SET capabilities_json = ? WHERE owner_id = ? AND id = ?`, string(b), h.OwnerID, h.ID); err != nil {
						return err
					}
				}
			}
		} else {
			if _, err := tx.ExecContext(ctx, `UPDATE hosts SET capabilities_json = '', capabilities_checked_at = 0 WHERE owner_id = ? AND id = ?`, h.OwnerID, h.ID); err != nil {
				return err
			}
		}
	}
	if newConn {
		if _, err := tx.ExecContext(ctx, `UPDATE hosts SET conn_version = conn_version + 1 WHERE owner_id = ? AND jump_host_id = ?`, h.OwnerID, h.ID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// BumpConnVersion marks every existing connection to the host as outdated,
// and those to the hosts reached through it.
func (s *Store) BumpConnVersion(ctx context.Context, ownerID, id int64) error {
	return affectedOrNotFound(s.db.ExecContext(ctx,
		`UPDATE hosts SET conn_version = conn_version + 1 WHERE owner_id = ? AND (id = ? OR jump_host_id = ?)`, ownerID, id, id))
}

// ErrInUse: other hosts are reached through this one.
var ErrInUse = errors.New("other hosts are reached through this host")

func (s *Store) DeleteHost(ctx context.Context, ownerID, id int64) error {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM hosts WHERE owner_id = ? AND jump_host_id = ?`, ownerID, id).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return ErrInUse
	}
	err := affectedOrNotFound(s.db.ExecContext(ctx, `DELETE FROM hosts WHERE owner_id = ? AND id = ?`, ownerID, id))
	if err != nil && strings.Contains(err.Error(), "FOREIGN KEY") {
		return ErrInUse // (one was set to go through it meanwhile)
	}
	if err == nil {
		_, _ = s.db.ExecContext(ctx, `DELETE FROM approval_receipts WHERE owner_id = ? AND host_id = ?`, ownerID, id)
		// Intentionally runs even when CORRAL_EXITED_AGENTS is off: a no-op when
		// the table is empty, and cleans up any historical rows from earlier opt-in runs.
		_, _ = s.db.ExecContext(ctx, `DELETE FROM exited_agents WHERE owner_id = ? AND host_id = ?`, ownerID, id)
	}
	return err
}

// HostsThrough lists the names of the owner's hosts reached through a host.
func (s *Store) HostsThrough(ctx context.Context, ownerID, id int64) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name FROM hosts WHERE owner_id = ? AND jump_host_id = ? ORDER BY name COLLATE NOCASE`, ownerID, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

func (s *Store) TouchHostConnected(ctx context.Context, ownerID, id int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE hosts SET last_connected_at = ? WHERE owner_id = ? AND id = ?`, s.unix(), ownerID, id)
	return err
}

// Host keys (trust on first use) -------------------------------------------

type HostKey struct {
	KeyType     string `json:"key_type"`
	KeyData     []byte `json:"-"`
	Fingerprint string `json:"fingerprint"`
	FirstSeen   int64  `json:"first_seen"`
}

// HostKey returns the pinned key for a host the caller owns.
func (s *Store) HostKey(ctx context.Context, ownerID, hostID int64) (*HostKey, error) {
	k := &HostKey{}
	err := s.db.QueryRowContext(ctx,
		`SELECT k.key_type, k.key_data, k.fingerprint, k.first_seen FROM host_keys k JOIN hosts h ON h.id = k.host_id
		 WHERE h.owner_id = ? AND k.host_id = ?`, ownerID, hostID).
		Scan(&k.KeyType, &k.KeyData, &k.Fingerprint, &k.FirstSeen)
	if err != nil {
		return nil, notFound(err)
	}
	return k, nil
}

// PinHostKey stores a key only if the host has none yet (first use).
func (s *Store) PinHostKey(ctx context.Context, ownerID, hostID int64, k *HostKey) error {
	return affectedOrNotFound(s.db.ExecContext(ctx,
		`INSERT INTO host_keys (host_id, key_type, key_data, fingerprint, first_seen)
		 SELECT id, ?, ?, ?, ? FROM hosts WHERE owner_id = ? AND id = ?
		 ON CONFLICT(host_id) DO NOTHING`,
		k.KeyType, k.KeyData, k.Fingerprint, s.unix(), ownerID, hostID))
}

// PinHostKeyIfMatch stores a key only if the host has none yet AND still has
// the exact endpoint (address, port, jump_host_id) that was verified.
func (s *Store) PinHostKeyIfMatch(ctx context.Context, ownerID, hostID int64, address string, port int, jumpHostID *int64, k *HostKey) error {
	return affectedOrNotFound(s.db.ExecContext(ctx,
		`INSERT INTO host_keys (host_id, key_type, key_data, fingerprint, first_seen)
		 SELECT id, ?, ?, ?, ? FROM hosts
		 WHERE owner_id = ? AND id = ? AND address = ? AND port = ? AND jump_host_id IS ?
		 ON CONFLICT(host_id) DO NOTHING`,
		k.KeyType, k.KeyData, k.Fingerprint, s.unix(), ownerID, hostID, address, port, jumpHostID))
}

// ReplaceHostKey swaps the pinned key, but only if it is still the one the
// user saw as "old" when accepting the change.
func (s *Store) ReplaceHostKey(ctx context.Context, ownerID, hostID int64, oldFingerprint string, k *HostKey) error {
	return affectedOrNotFound(s.db.ExecContext(ctx,
		`UPDATE host_keys SET key_type = ?, key_data = ?, fingerprint = ?, first_seen = ?
		 WHERE host_id = (SELECT id FROM hosts WHERE owner_id = ? AND id = ?) AND fingerprint = ?`,
		k.KeyType, k.KeyData, k.Fingerprint, s.unix(), ownerID, hostID, oldFingerprint))
}

// ReplaceHostKeyIfMatch swaps the pinned key only if it is still oldFingerprint
// AND the host still has the exact endpoint (address, port, jump_host_id) that
// was verified.
func (s *Store) ReplaceHostKeyIfMatch(ctx context.Context, ownerID, hostID int64, address string, port int, jumpHostID *int64, oldFingerprint string, k *HostKey) error {
	return affectedOrNotFound(s.db.ExecContext(ctx,
		`UPDATE host_keys SET key_type = ?, key_data = ?, fingerprint = ?, first_seen = ?
		 WHERE host_id = (
		   SELECT id FROM hosts
		   WHERE owner_id = ? AND id = ? AND address = ? AND port = ? AND jump_host_id IS ?
		 ) AND fingerprint = ?`,
		k.KeyType, k.KeyData, k.Fingerprint, s.unix(), ownerID, hostID, address, port, jumpHostID, oldFingerprint))
}

// ForgetHostKey drops the pinned key so the next connection pins a new one.
func (s *Store) ForgetHostKey(ctx context.Context, ownerID, hostID int64) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM host_keys WHERE host_id = (SELECT id FROM hosts WHERE owner_id = ? AND id = ?)`, ownerID, hostID)
	return err
}

// ListPinnedHostIDs returns the set of host IDs owned by ownerID that already
// have a pinned SSH host key in host_keys.
func (s *Store) ListPinnedHostIDs(ctx context.Context, ownerID int64) (map[int64]bool, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT k.host_id
		FROM host_keys k
		JOIN hosts h ON h.id = k.host_id
		WHERE h.owner_id = ?`, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int64]bool)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// HasSharedHostAccountByFingerprint reports whether any other Corral user on
// this gateway binds the same (fingerprint, username) pair via pinned host keys
// or active corrald bindings. Callers must only invoke this after verifying
// authentication to the target host so unauthenticated probes cannot query it.
func (s *Store) HasSharedHostAccountByFingerprint(ctx context.Context, ownerID int64, fingerprint, username string) (bool, error) {
	if fingerprint == "" || username == "" {
		return false, nil
	}
	if peers, perr := s.CorraldPeersByBinding(ctx, fingerprint, username); perr == nil {
		for _, p := range peers {
			if p.OwnerID != ownerID {
				return true, nil
			}
		}
	}
	var other int
	err := s.db.QueryRowContext(ctx, `
		SELECT 1 FROM hosts h
		JOIN host_keys k ON k.host_id = h.id
		WHERE h.owner_id != ? AND k.fingerprint = ? AND h.username = ?
		LIMIT 1`, ownerID, fingerprint, username).Scan(&other)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// HasSharedHostAccount reports whether any other Corral user on this gateway
// binds the same remote host account (matching pinned host key fingerprint and
// Linux username, or corrald_hosts binding). Used only to show a non-blocking
// advisory notice on the host settings page without exposing other users' info.
func (s *Store) HasSharedHostAccount(ctx context.Context, ownerID, hostID int64) (bool, error) {
	var username, pinnedFP, boundFP, boundUser string
	err := s.db.QueryRowContext(ctx, `
		SELECT h.username,
		       COALESCE(k.fingerprint, ''),
		       COALESCE(ch.bound_fingerprint, ''),
		       COALESCE(ch.bound_username, '')
		FROM hosts h
		LEFT JOIN host_keys k ON k.host_id = h.id
		LEFT JOIN corrald_hosts ch ON ch.host_id = h.id AND ch.state != 'off'
		WHERE h.owner_id = ? AND h.id = ?`, ownerID, hostID).
		Scan(&username, &pinnedFP, &boundFP, &boundUser)
	if err != nil {
		return false, notFound(err)
	}
	if boundFP != "" && boundUser != "" {
		if peers, perr := s.CorraldPeersByBinding(ctx, boundFP, boundUser); perr == nil {
			for _, p := range peers {
				if p.OwnerID != ownerID {
					return true, nil
				}
			}
		}
	}
	fp := pinnedFP
	if fp == "" {
		fp = boundFP
	}
	user := username
	if user == "" {
		user = boundUser
	}
	if fp == "" || user == "" {
		return false, nil
	}
	var other int
	err = s.db.QueryRowContext(ctx, `
		SELECT 1 FROM hosts h
		JOIN host_keys k ON k.host_id = h.id
		WHERE h.owner_id != ? AND k.fingerprint = ? AND h.username = ?
		LIMIT 1`, ownerID, fp, user).Scan(&other)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// Credentials --------------------------------------------------------------

const (
	CredPassword   = "password"
	CredPrivateKey = "private_key"
)

type Credential struct {
	ID         int64  `json:"id"`
	OwnerID    int64  `json:"-"`
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	PublicKey  string `json:"public_key"`
	CreatedAt  int64  `json:"created_at"`
	UpdatedAt  int64  `json:"updated_at"`
	Ciphertext []byte `json:"-"`
	WrappedKey []byte `json:"-"`
	KeyID      string `json:"-"`
}

const credCols = `id, owner_id, name, kind, public_key, ciphertext, wrapped_key, key_id, created_at, updated_at`

func scanCred(row interface{ Scan(...any) error }) (*Credential, error) {
	c := &Credential{}
	err := row.Scan(&c.ID, &c.OwnerID, &c.Name, &c.Kind, &c.PublicKey, &c.Ciphertext, &c.WrappedKey, &c.KeyID, &c.CreatedAt, &c.UpdatedAt)
	if err != nil {
		return nil, notFound(err)
	}
	return c, nil
}

func (s *Store) ListCredentials(ctx context.Context, ownerID int64) ([]*Credential, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+credCols+` FROM credentials WHERE owner_id = ? ORDER BY name COLLATE NOCASE, id`, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Credential{}
	for rows.Next() {
		c, err := scanCred(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) Credential(ctx context.Context, ownerID, id int64) (*Credential, error) {
	return scanCred(s.db.QueryRowContext(ctx, `SELECT `+credCols+` FROM credentials WHERE owner_id = ? AND id = ?`, ownerID, id))
}

// ReserveCredential inserts a placeholder row so the caller learns the id it must
// bind into the ciphertext's associated data, then FillCredential stores the secret.
func (s *Store) ReserveCredential(ctx context.Context, ownerID int64, name, kind, publicKey string) (int64, error) {
	now := s.unix()
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO credentials (owner_id, name, kind, public_key, ciphertext, wrapped_key, key_id, created_at, updated_at)
		 VALUES (?, ?, ?, ?, x'', x'', '', ?, ?)`, ownerID, name, kind, publicKey, now, now)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) FillCredential(ctx context.Context, ownerID, id int64, ciphertext, wrappedKey []byte, keyID string) error {
	return affectedOrNotFound(s.db.ExecContext(ctx,
		`UPDATE credentials SET ciphertext = ?, wrapped_key = ?, key_id = ?, updated_at = ? WHERE owner_id = ? AND id = ?`,
		ciphertext, wrappedKey, keyID, s.unix(), ownerID, id))
}

func (s *Store) RenameCredential(ctx context.Context, ownerID, id int64, name string) error {
	return affectedOrNotFound(s.db.ExecContext(ctx,
		`UPDATE credentials SET name = ?, updated_at = ? WHERE owner_id = ? AND id = ?`, name, s.unix(), ownerID, id))
}

// DeleteCredential atomically removes a credential owned by ownerID only when
// no host references it. Returns ErrInUse if any host still uses it, or
// ErrNotFound if it does not exist or is not owned by ownerID.
func (s *Store) DeleteCredential(ctx context.Context, ownerID, id int64) error {
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM credentials
		 WHERE owner_id = ? AND id = ?
		   AND NOT EXISTS (SELECT 1 FROM hosts WHERE credential_id = ?)`,
		ownerID, id, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}
	var exists int
	if err := s.db.QueryRowContext(ctx, `SELECT 1 FROM credentials WHERE owner_id = ? AND id = ?`, ownerID, id).Scan(&exists); err != nil {
		return notFound(err)
	}
	return ErrInUse
}

// HostsUsingCredential lists the names of the owner's hosts referencing credID.
func (s *Store) HostsUsingCredential(ctx context.Context, ownerID, credID int64) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT name FROM hosts WHERE owner_id = ? AND credential_id = ? ORDER BY name COLLATE NOCASE, id`,
		ownerID, credID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// AskHookDeclined: whether the owner said no to the gateway putting Claude
// Code's question hook in on this host (see web/askhook.go).
func (s *Store) AskHookDeclined(ctx context.Context, ownerID, hostID int64) (bool, error) {
	var d int
	err := s.db.QueryRowContext(ctx, `SELECT ask_hook_declined FROM hosts WHERE owner_id = ? AND id = ?`, ownerID, hostID).Scan(&d)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrNotFound
	}
	return d != 0, err
}

// SetAskHookDeclined records (or clears) that no.
func (s *Store) SetAskHookDeclined(ctx context.Context, ownerID, hostID int64, declined bool) error {
	d := 0
	if declined {
		d = 1
	}
	res, err := s.db.ExecContext(ctx, `UPDATE hosts SET ask_hook_declined = ? WHERE owner_id = ? AND id = ?`, d, ownerID, hostID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// AskHookCreated: the host's connection version when the gateway made its
// Claude Code settings file itself, turning the hook on (there was none);
// 0 when it did not.
func (s *Store) AskHookCreated(ctx context.Context, ownerID, hostID int64) (int64, error) {
	var v int64
	err := s.db.QueryRowContext(ctx, `SELECT ask_hook_created FROM hosts WHERE owner_id = ? AND id = ?`, ownerID, hostID).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	return v, err
}

// SetAskHookCreated records that (version 0: clears it).
func (s *Store) SetAskHookCreated(ctx context.Context, ownerID, hostID, version int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE hosts SET ask_hook_created = ? WHERE owner_id = ? AND id = ?`, version, ownerID, hostID)
	return err
}

// SaveHostCapabilities caches capability probe results on a host record.
// Passing nil clears the cached capabilities.
func (s *Store) SaveHostCapabilities(ctx context.Context, ownerID, hostID int64, caps *HostCapabilities) error {
	if caps == nil {
		return s.ClearHostCapabilities(ctx, ownerID, hostID)
	}
	cp := *caps
	cp.Agents = maps.Clone(caps.Agents)
	cp.AgentVersions = maps.Clone(caps.AgentVersions)
	if cp.CheckedAt == 0 {
		cp.CheckedAt = s.unix()
	}
	b, err := json.Marshal(&cp)
	if err != nil {
		return err
	}
	return affectedOrNotFound(s.db.ExecContext(ctx,
		`UPDATE hosts SET capabilities_json = ?, capabilities_checked_at = ? WHERE owner_id = ? AND id = ?`,
		string(b), cp.CheckedAt, ownerID, hostID))
}

// SaveHostCapabilitiesIfMatch atomically caches capability probe results on a
// host record only when its endpoint, username, jump host, and tmux socket
// still match what was probed, eliminating TOCTOU races with concurrent edits
// or unsaved form checks against a different socket.
func (s *Store) SaveHostCapabilitiesIfMatch(
	ctx context.Context,
	ownerID, hostID int64,
	address string,
	port int,
	username string,
	jumpHostID *int64,
	tmuxSocket string,
	caps *HostCapabilities,
) (bool, error) {
	if caps == nil {
		return false, nil
	}
	cp := *caps
	cp.Agents = maps.Clone(caps.Agents)
	cp.AgentVersions = maps.Clone(caps.AgentVersions)
	if cp.CheckedAt == 0 {
		cp.CheckedAt = s.unix()
	}
	b, err := json.Marshal(&cp)
	if err != nil {
		return false, err
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE hosts
		 SET capabilities_json = ?, capabilities_checked_at = ?
		 WHERE owner_id = ? AND id = ?
		   AND address = ? AND port = ? AND username = ?
		   AND jump_host_id IS ?
		   AND tmux_socket = ?`,
		string(b), cp.CheckedAt, ownerID, hostID, address, port, username, jumpHostID, tmuxSocket)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ClearHostCapabilities drops cached capabilities when a host's endpoint or user changes.
func (s *Store) ClearHostCapabilities(ctx context.Context, ownerID, hostID int64) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE hosts SET capabilities_json = '', capabilities_checked_at = 0 WHERE owner_id = ? AND id = ?`,
		ownerID, hostID)
	return err
}

// SetHostInstallHintsMuted sets or clears the per-host install suggestion mute flag.
func (s *Store) SetHostInstallHintsMuted(ctx context.Context, ownerID, hostID int64, muted bool) error {
	m := 0
	if muted {
		m = 1
	}
	return affectedOrNotFound(s.db.ExecContext(ctx,
		`UPDATE hosts SET install_hints_muted = ? WHERE owner_id = ? AND id = ?`,
		m, ownerID, hostID))
}

// CorraldHostSummary holds the persisted corrald state for one host and
// whether the querying owner has paused it.
type CorraldHostSummary struct {
	State      string
	UserPaused bool
}

// ListCorraldHostStates returns persisted corrald_hosts states for all hosts
// owned by ownerID in a single local SQLite query.
func (s *Store) ListCorraldHostStates(ctx context.Context, ownerID int64) (map[int64]CorraldHostSummary, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT ch.host_id, ch.state, ch.paused_users_json
		 FROM corrald_hosts ch
		 JOIN hosts h ON h.id = ch.host_id
		 WHERE h.owner_id = ?`,
		ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]CorraldHostSummary{}
	for rows.Next() {
		var id int64
		var state, pausedJSON string
		if err := rows.Scan(&id, &state, &pausedJSON); err != nil {
			return nil, err
		}
		paused := false
		if pausedJSON != "" && pausedJSON != "[]" {
			var list []int64
			if json.Unmarshal([]byte(pausedJSON), &list) == nil && slices.Contains(list, ownerID) {
				paused = true
			}
		}
		out[id] = CorraldHostSummary{State: state, UserPaused: paused}
	}
	return out, rows.Err()
}

// ListCorraldRunningHostIDs returns the set of host IDs owned by ownerID whose
// helper daemon (corrald) is effectively running for ownerID (state == 'running'
// and ownerID is NOT in paused_users_json, matching gw.EffectiveUserState).
func (s *Store) ListCorraldRunningHostIDs(ctx context.Context, ownerID int64) (map[int64]bool, error) {
	states, err := s.ListCorraldHostStates(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	out := map[int64]bool{}
	for id, st := range states {
		if st.State == "running" && !st.UserPaused {
			out[id] = true
		}
	}
	return out, nil
}
