package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// AgyHostAuthState records the last verified Antigravity CLI sign-in identity
// for one (owner, host) pair. verified_since tracks when active_email first
// continuously became the host's signed-in account.
type AgyHostAuthState struct {
	OwnerID       int64
	HostID        int64
	ActiveEmail   string
	SignedOut     bool
	TokenSig      string
	VerifiedSince int64
	UpdatedAt     int64
}

// AgySessionAccount binds an Antigravity conversation sid on (owner, host) to
// the process (auth_pid, start_ticks) and confirmed/unknown account state.
type AgySessionAccount struct {
	OwnerID      int64
	HostID       int64
	SID          string
	AuthPID      int64
	StartTicks   int64
	AccountEmail string
	State        string // "confirmed" | "unknown"
	SharedServer bool
	Source       string // "" | "probe" | "launch" | "ack" | "screen" | "transition"
	UpdatedAt    int64
}

// GetAgyHostAuthState returns the recorded host auth state for (ownerID, hostID),
// or ErrNotFound if none has been persisted yet.
func (s *Store) GetAgyHostAuthState(ctx context.Context, ownerID, hostID int64) (*AgyHostAuthState, error) {
	if ownerID <= 0 || hostID <= 0 {
		return nil, ErrNotFound
	}
	var st AgyHostAuthState
	var signedOutInt int
	err := s.db.QueryRowContext(ctx,
		`SELECT owner_id, host_id, active_email, signed_out, token_sig, verified_since, updated_at
		 FROM agy_host_auth_state
		 WHERE owner_id = ? AND host_id = ?`,
		ownerID, hostID,
	).Scan(&st.OwnerID, &st.HostID, &st.ActiveEmail, &signedOutInt, &st.TokenSig, &st.VerifiedSince, &st.UpdatedAt)
	if err != nil {
		return nil, notFound(err)
	}
	st.SignedOut = signedOutInt != 0
	return &st, nil
}

// ListAgyHostAuthStates returns all recorded Antigravity host auth states for
// ownerID keyed by host_id.
func (s *Store) ListAgyHostAuthStates(ctx context.Context, ownerID int64) (map[int64]*AgyHostAuthState, error) {
	out := map[int64]*AgyHostAuthState{}
	if ownerID <= 0 {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT owner_id, host_id, active_email, signed_out, token_sig, verified_since, updated_at
		 FROM agy_host_auth_state
		 WHERE owner_id = ?`,
		ownerID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var st AgyHostAuthState
		var signedOutInt int
		if err := rows.Scan(&st.OwnerID, &st.HostID, &st.ActiveEmail, &signedOutInt, &st.TokenSig, &st.VerifiedSince, &st.UpdatedAt); err != nil {
			return nil, err
		}
		st.SignedOut = signedOutInt != 0
		cp := st
		out[st.HostID] = &cp
	}
	return out, rows.Err()
}

// UpsertAgyHostAuthState atomically updates the host's Antigravity auth state.
// When active_email remains unchanged (case-insensitive) and signed_out is false,
// verified_since is preserved; when the account changes or signs in fresh,
// verified_since resets to now.
func (s *Store) UpsertAgyHostAuthState(ctx context.Context, ownerID, hostID int64, activeEmail string, signedOut bool, tokenSig string) (*AgyHostAuthState, error) {
	if ownerID <= 0 || hostID <= 0 {
		return nil, errors.New("agy host auth state requires owner and host")
	}
	now := s.unix()
	email := strings.TrimSpace(activeEmail)
	if signedOut {
		email = ""
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var (
		prevEmail         string
		prevSignedOutInt  int
		prevTokenSig      string
		prevVerifiedSince int64
	)
	err = tx.QueryRowContext(ctx,
		`SELECT active_email, signed_out, token_sig, verified_since
		 FROM agy_host_auth_state
		 WHERE owner_id = ? AND host_id = ?`,
		ownerID, hostID,
	).Scan(&prevEmail, &prevSignedOutInt, &prevTokenSig, &prevVerifiedSince)
	hasPrev := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	var verifiedSince int64
	if signedOut {
		if hasPrev && prevSignedOutInt == 0 && prevEmail != "" {
			if _, uerr := tx.ExecContext(ctx,
				`UPDATE agy_session_accounts
				 SET state = 'confirmed', account_email = ?, source = 'transition', updated_at = ?
				 WHERE owner_id = ? AND host_id = ? AND state = 'unknown'`,
				prevEmail, now, ownerID, hostID,
			); uerr != nil {
				return nil, uerr
			}
		}
	} else if email != "" {
		if !hasPrev || (prevEmail == "" && prevSignedOutInt == 0) {
			// Initial baseline discovery (no account transition observed): use epoch baseline 1.
			verifiedSince = 1
		} else if prevSignedOutInt == 0 && strings.EqualFold(prevEmail, email) {
			// Same account still active: preserve verified_since, and self-heal
			// existing single-account deployments back to baseline 1 ONLY when
			// neither subscription_snapshots nor agy_session_accounts records
			// another email for this owner/host.
			verifiedSince = prevVerifiedSince
			if verifiedSince <= 0 {
				verifiedSince = 1
			}
			if verifiedSince > 1 {
				var otherSnapCount, otherSessCount int
				acctKey := "acct:" + strings.ToLower(email)
				if q1 := tx.QueryRowContext(ctx,
					`SELECT COUNT(DISTINCT account_key)
					 FROM subscription_snapshots
					 WHERE owner_id = ? AND provider = 'agy' AND account_key LIKE 'acct:%' AND account_key != ?`,
					ownerID, acctKey,
				).Scan(&otherSnapCount); q1 == nil && otherSnapCount == 0 {
					if q2 := tx.QueryRowContext(ctx,
						`SELECT COUNT(1)
						 FROM agy_session_accounts
						 WHERE owner_id = ? AND host_id = ? AND state = 'confirmed'
						   AND account_email != '' AND LOWER(account_email) != LOWER(?)`,
						ownerID, hostID, email,
					).Scan(&otherSessCount); q2 == nil && otherSessCount == 0 {
						verifiedSince = 1
					}
				}
			}
		} else {
			// Real account transition (signed_out -> signed_in or Account A -> Account B).
			verifiedSince = now
			if prevSignedOutInt == 0 && prevEmail != "" {
				if _, uerr := tx.ExecContext(ctx,
					`UPDATE agy_session_accounts
					 SET state = 'confirmed', account_email = ?, source = 'transition', updated_at = ?
					 WHERE owner_id = ? AND host_id = ? AND state = 'unknown'`,
					prevEmail, now, ownerID, hostID,
				); uerr != nil {
					return nil, uerr
				}
			}
		}
	}

	finalSig := strings.TrimSpace(tokenSig)
	if finalSig == "" && !signedOut && hasPrev && prevSignedOutInt == 0 && strings.EqualFold(prevEmail, email) {
		finalSig = prevTokenSig
	}
	if signedOut && finalSig == "" {
		finalSig = "signed_out"
	}

	signedOutInt := 0
	if signedOut {
		signedOutInt = 1
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO agy_host_auth_state (owner_id, host_id, active_email, signed_out, token_sig, verified_since, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(owner_id, host_id) DO UPDATE SET
		   active_email = excluded.active_email,
		   signed_out = excluded.signed_out,
		   token_sig = excluded.token_sig,
		   verified_since = excluded.verified_since,
		   updated_at = excluded.updated_at`,
		ownerID, hostID, email, signedOutInt, finalSig, verifiedSince, now,
	); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &AgyHostAuthState{
		OwnerID:       ownerID,
		HostID:        hostID,
		ActiveEmail:   email,
		SignedOut:     signedOut,
		TokenSig:      finalSig,
		VerifiedSince: verifiedSince,
		UpdatedAt:     now,
	}, nil
}

// GetAgySessionAccount returns the bound account record for (ownerID, hostID, sid),
// or ErrNotFound if absent.
func (s *Store) GetAgySessionAccount(ctx context.Context, ownerID, hostID int64, sid string) (*AgySessionAccount, error) {
	sid = strings.ToLower(strings.TrimSpace(sid))
	if ownerID <= 0 || hostID <= 0 || sid == "" {
		return nil, ErrNotFound
	}
	var rec AgySessionAccount
	var sharedInt int
	err := s.db.QueryRowContext(ctx,
		`SELECT owner_id, host_id, sid, auth_pid, start_ticks, account_email, state, shared_server, source, updated_at
		 FROM agy_session_accounts
		 WHERE owner_id = ? AND host_id = ? AND sid = ?`,
		ownerID, hostID, sid,
	).Scan(&rec.OwnerID, &rec.HostID, &rec.SID, &rec.AuthPID, &rec.StartTicks, &rec.AccountEmail, &rec.State, &sharedInt, &rec.Source, &rec.UpdatedAt)
	if err != nil {
		return nil, notFound(err)
	}
	rec.SharedServer = sharedInt != 0
	return &rec, nil
}

// UpsertAgySessionAccount persists the (auth_pid, start_ticks) account binding
// for an Antigravity conversation sid.
func (s *Store) UpsertAgySessionAccount(ctx context.Context, rec AgySessionAccount) error {
	rec.SID = strings.ToLower(strings.TrimSpace(rec.SID))
	if rec.OwnerID <= 0 || rec.HostID <= 0 || rec.SID == "" {
		return errors.New("agy session account requires owner, host and sid")
	}
	if rec.State != "confirmed" {
		rec.State = "unknown"
		rec.AccountEmail = ""
	} else {
		rec.AccountEmail = strings.TrimSpace(rec.AccountEmail)
	}
	rec.Source = strings.TrimSpace(rec.Source)
	if rec.UpdatedAt <= 0 {
		rec.UpdatedAt = s.unix()
	}
	sharedInt := 0
	if rec.SharedServer {
		sharedInt = 1
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO agy_session_accounts (owner_id, host_id, sid, auth_pid, start_ticks, account_email, state, shared_server, source, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(owner_id, host_id, sid) DO UPDATE SET
		   auth_pid = excluded.auth_pid,
		   start_ticks = excluded.start_ticks,
		   account_email = excluded.account_email,
		   state = excluded.state,
		   shared_server = excluded.shared_server,
		   source = excluded.source,
		   updated_at = excluded.updated_at`,
		rec.OwnerID, rec.HostID, rec.SID, rec.AuthPID, rec.StartTicks, rec.AccountEmail, rec.State, sharedInt, rec.Source, rec.UpdatedAt,
	)
	return err
}

// DeleteAgySessionAccount clears any stored binding for (ownerID, hostID, sid).
func (s *Store) DeleteAgySessionAccount(ctx context.Context, ownerID, hostID int64, sid string) error {
	sid = strings.ToLower(strings.TrimSpace(sid))
	if ownerID <= 0 || hostID <= 0 || sid == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM agy_session_accounts
		 WHERE owner_id = ? AND host_id = ? AND sid = ?`,
		ownerID, hostID, sid,
	)
	return err
}

// HasOtherConfirmedAgySessionEmail reports whether any confirmed Antigravity
// session on (ownerID, hostID) is bound to an email different from activeEmail.
func (s *Store) HasOtherConfirmedAgySessionEmail(ctx context.Context, ownerID, hostID int64, activeEmail string) (bool, error) {
	if ownerID <= 0 || hostID <= 0 {
		return false, nil
	}
	var cnt int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(1)
		 FROM agy_session_accounts
		 WHERE owner_id = ? AND host_id = ? AND state = 'confirmed'
		   AND account_email != '' AND LOWER(account_email) != LOWER(?)`,
		ownerID, hostID, strings.TrimSpace(activeEmail),
	).Scan(&cnt)
	if err != nil {
		return false, err
	}
	return cnt > 0, nil
}

// TryClaimAgyAccountRefresh atomically enforces both:
//  1. per-(owner, host, account_key) minimum cooldown (cooldownSec), and
//  2. at most maxDistinct distinct account_keys refreshed on (owner, host)
//     within cooldownSec.
func (s *Store) TryClaimAgyAccountRefresh(ctx context.Context, ownerID, hostID int64, accountKey string, cooldownSec int64, maxDistinct int) (allowed bool, retryAfter int64, nextAt int64, err error) {
	accountKey = strings.ToLower(strings.TrimSpace(accountKey))
	if ownerID <= 0 || hostID <= 0 || accountKey == "" {
		return false, 0, 0, errors.New("agy account refresh claim requires owner, host and account key")
	}
	now := s.unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, 0, 0, err
	}
	defer tx.Rollback()

	var last int64
	qerr := tx.QueryRowContext(ctx,
		`SELECT last_refresh_at FROM agy_account_refresh_cooldowns
		 WHERE owner_id = ? AND host_id = ? AND account_key = ?`,
		ownerID, hostID, accountKey,
	).Scan(&last)
	if qerr != nil && !errors.Is(qerr, sql.ErrNoRows) {
		return false, 0, 0, qerr
	}
	if qerr == nil && last > 0 && (now-last) < cooldownSec {
		nextAt = last + cooldownSec
		retryAfter = nextAt - now
		if retryAfter < 1 {
			retryAfter = 1
		}
		return false, retryAfter, nextAt, nil
	}

	if maxDistinct > 0 {
		rows, rerr := tx.QueryContext(ctx,
			`SELECT last_refresh_at FROM agy_account_refresh_cooldowns
			 WHERE owner_id = ? AND host_id = ? AND account_key != ?
			   AND last_refresh_at > 0 AND (? - last_refresh_at) < ?
			 ORDER BY last_refresh_at ASC`,
			ownerID, hostID, accountKey, now, cooldownSec,
		)
		if rerr != nil {
			return false, 0, 0, rerr
		}
		var activeTimes []int64
		for rows.Next() {
			var ts int64
			if serr := rows.Scan(&ts); serr != nil {
				rows.Close()
				return false, 0, 0, serr
			}
			activeTimes = append(activeTimes, ts)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return false, 0, 0, err
		}
		rows.Close()
		if len(activeTimes) >= maxDistinct {
			nextAt = activeTimes[0] + cooldownSec
			retryAfter = nextAt - now
			if retryAfter < 1 {
				retryAfter = 1
			}
			return false, retryAfter, nextAt, nil
		}
	}

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO agy_account_refresh_cooldowns (owner_id, host_id, account_key, last_refresh_at)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(owner_id, host_id, account_key) DO UPDATE SET last_refresh_at = excluded.last_refresh_at`,
		ownerID, hostID, accountKey, now,
	); err != nil {
		return false, 0, 0, err
	}
	// Prune stale cooldown rows for this (owner, host) to keep the table bounded.
	_, _ = tx.ExecContext(ctx,
		`DELETE FROM agy_account_refresh_cooldowns
		 WHERE owner_id = ? AND host_id = ? AND account_key != ? AND (? - last_refresh_at) >= ?`,
		ownerID, hostID, accountKey, now, cooldownSec,
	)
	if err := tx.Commit(); err != nil {
		return false, 0, 0, err
	}
	return true, 0, now + cooldownSec, nil
}

// RecordAgyAccountRefresh persists the last refresh timestamp for
// (ownerID, hostID, accountKey) after an on-demand or background fetch.
func (s *Store) RecordAgyAccountRefresh(ctx context.Context, ownerID, hostID int64, accountKey string, at int64) error {
	accountKey = strings.ToLower(strings.TrimSpace(accountKey))
	if ownerID <= 0 || hostID <= 0 || accountKey == "" {
		return nil
	}
	if at <= 0 {
		at = s.unix()
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO agy_account_refresh_cooldowns (owner_id, host_id, account_key, last_refresh_at)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(owner_id, host_id, account_key) DO UPDATE SET
		   last_refresh_at = MAX(agy_account_refresh_cooldowns.last_refresh_at, excluded.last_refresh_at)`,
		ownerID, hostID, accountKey, at,
	)
	return err
}

// ResetAgyAccountRefresh restores last_refresh_at for (ownerID, hostID, accountKey)
// only if it still matches claimedAt (used when an attempt discovered a different
// account or aborted before running).
func (s *Store) ResetAgyAccountRefresh(ctx context.Context, ownerID, hostID int64, accountKey string, claimedAt, restoreTo int64) error {
	accountKey = strings.ToLower(strings.TrimSpace(accountKey))
	if ownerID <= 0 || hostID <= 0 || accountKey == "" || claimedAt <= 0 {
		return nil
	}
	if restoreTo <= 0 {
		_, err := s.db.ExecContext(ctx,
			`DELETE FROM agy_account_refresh_cooldowns
			 WHERE owner_id = ? AND host_id = ? AND account_key = ? AND last_refresh_at = ?`,
			ownerID, hostID, accountKey, claimedAt,
		)
		return err
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE agy_account_refresh_cooldowns
		 SET last_refresh_at = ?
		 WHERE owner_id = ? AND host_id = ? AND account_key = ? AND last_refresh_at = ?`,
		restoreTo, ownerID, hostID, accountKey, claimedAt,
	)
	return err
}

// GetAgyAccountRefreshAt returns the last refresh timestamp (unix seconds) for
// (ownerID, hostID, accountKey), or 0 if none is recorded.
func (s *Store) GetAgyAccountRefreshAt(ctx context.Context, ownerID, hostID int64, accountKey string) (int64, error) {
	accountKey = strings.ToLower(strings.TrimSpace(accountKey))
	if ownerID <= 0 || hostID <= 0 || accountKey == "" {
		return 0, nil
	}
	var last int64
	err := s.db.QueryRowContext(ctx,
		`SELECT last_refresh_at FROM agy_account_refresh_cooldowns
		 WHERE owner_id = ? AND host_id = ? AND account_key = ?`,
		ownerID, hostID, accountKey,
	).Scan(&last)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return last, err
}

// GetAgyHostDistinctRefreshCapNextAt returns the earliest unix timestamp when a
// new account refresh becomes allowed on (ownerID, hostID) if maxDistinct other
// accounts were already refreshed within cooldownSec, or 0 if under the cap.
func (s *Store) GetAgyHostDistinctRefreshCapNextAt(ctx context.Context, ownerID, hostID int64, accountKey string, cooldownSec int64, maxDistinct int) (int64, error) {
	accountKey = strings.ToLower(strings.TrimSpace(accountKey))
	if ownerID <= 0 || hostID <= 0 || maxDistinct <= 0 || cooldownSec <= 0 {
		return 0, nil
	}
	now := s.unix()
	rows, err := s.db.QueryContext(ctx,
		`SELECT last_refresh_at FROM agy_account_refresh_cooldowns
		 WHERE owner_id = ? AND host_id = ? AND account_key != ?
		   AND last_refresh_at > 0 AND (? - last_refresh_at) < ?
		 ORDER BY last_refresh_at ASC`,
		ownerID, hostID, accountKey, now, cooldownSec,
	)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var active []int64
	for rows.Next() {
		var ts int64
		if err := rows.Scan(&ts); err != nil {
			return 0, err
		}
		active = append(active, ts)
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(active) >= maxDistinct {
		return active[0] + cooldownSec, nil
	}
	return 0, nil
}
