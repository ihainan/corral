package auth

import (
	"context"
	"crypto/subtle"
	"errors"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/vault"
)

var (
	ErrInvalidLogin  = errors.New("invalid username or password")
	ErrLocked        = errors.New("too many failed attempts")
	ErrRateLimited   = errors.New("too many attempts from this address")
	ErrSetupDone     = errors.New("setup already completed")
	ErrBadSetupToken = errors.New("invalid setup token")
	ErrBadInvite     = errors.New("invite is invalid, used, revoked or expired")
	ErrBadUsername   = errors.New("username must be 2–32 characters: letters, digits, dot, dash or underscore")
	ErrUnauthorized  = errors.New("not signed in")
	ErrSamePassword  = errors.New("choose a password other than the one you were given")
	ErrBadRole       = errors.New("invalid role")
	// ErrLocalLoginOff: the password was right, but this account may not sign
	// in with one (CORRAL_LOCAL_LOGIN): single sign-on is its way in.
	ErrLocalLoginOff = errors.New("signing in with a password is turned off for this account")
	// ErrNoPassword: the account has no password to check or change (single sign-on only).
	ErrNoPassword = errors.New("this account has no password")
)

var usernameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{1,31}$`)

func CheckUsername(u string) error {
	if !usernameRE.MatchString(u) {
		return ErrBadUsername
	}
	return nil
}

type Service struct {
	store          *store.Store
	timeoutMu      sync.RWMutex
	idle           time.Duration
	maxAge         time.Duration
	now            func() time.Time
	sleep          func(context.Context, time.Duration) error
	checkPassword  func(pw, encoded string) (bool, error)
	serializeWait  time.Duration
	limiter        *ipLimiter
	trackerOnce    sync.Once
	tracker        *loginTracker
	setupMu        sync.Mutex
	setupHash      string
	OnUserGone     func(userID int64) // called when a user's access must end now (disable, password change)
	OnUserDisabled func(userID int64) // called only when an account is permanently disabled or deleted (NOT password reset)
	touchMu        sync.Mutex
	lastTouched    map[string]time.Time

	// localLogin: who may sign in with a password (config.LocalLogin*: "all", "admins", "off").
	localLogin string

	vault   *vault.Vault // seals authenticator secrets (see UseVault)
	mfaOnce sync.Once
	mfaS    *mfaState
}

type LockedError struct{ RetryAfter time.Duration }

func (e *LockedError) Error() string { return ErrLocked.Error() }
func (e *LockedError) Unwrap() error { return ErrLocked }

func NewService(st *store.Store, idle, maxAge time.Duration) *Service {
	return &Service{
		store:       st,
		idle:        idle,
		maxAge:      maxAge,
		now:         time.Now,
		limiter:     newIPLimiter(30, 5*time.Minute),
		lastTouched: map[string]time.Time{},
	}
}

// SetTimeouts updates the login idle timeout and absolute max age at runtime.
func (s *Service) SetTimeouts(idle, maxAge time.Duration) {
	s.timeoutMu.Lock()
	if idle > 0 {
		s.idle = idle
	}
	if maxAge > 0 {
		s.maxAge = maxAge
	}
	s.timeoutMu.Unlock()
}

// Timeouts returns the current login idle timeout and absolute max age.
func (s *Service) Timeouts() (idle, maxAge time.Duration) {
	s.timeoutMu.RLock()
	idle, maxAge = s.idle, s.maxAge
	s.timeoutMu.RUnlock()
	return idle, maxAge
}

// Now returns the current time according to the auth service clock.
func (s *Service) Now() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// SetClock overrides the auth service clock (used in tests).
func (s *Service) SetClock(fn func() time.Time) {
	if fn == nil {
		fn = time.Now
	}
	s.now = fn
}

// SetSleep overrides the delay function used for global login throttling (used in tests).
func (s *Service) SetSleep(fn func(context.Context, time.Duration) error) {
	s.sleep = fn
}

// SetPasswordChecker overrides password hash verification (used in tests).
func (s *Service) SetPasswordChecker(fn func(pw, encoded string) (bool, error)) {
	s.checkPassword = fn
}

// SetGlobalSerializeWait overrides the maximum queue wait time for serialized
// per-username login attempts (used in tests).
func (s *Service) SetGlobalSerializeWait(d time.Duration) {
	s.serializeWait = d
}

func (s *Service) globalSerializeWait() time.Duration {
	if s.serializeWait > 0 {
		return s.serializeWait
	}
	return GlobalSerializeWait
}

// verifyDummy spends one password check on dummyHash (unknown accounts, locked
// attempts) so those paths cost the same as a real check.
func (s *Service) verifyDummy(pw string) error {
	if s.checkPassword != nil {
		_, err := s.checkPassword(pw, dummyHash)
		return err
	}
	_, err := CheckPassword(pw, dummyHash)
	return err
}

func (s *Service) verifyUserPassword(pw string, u *store.User) (bool, error) {
	if s.checkPassword == nil {
		return verifyPassword(pw, u)
	}
	if !u.HasPassword() {
		return false, s.verifyDummy(pw)
	}
	return s.checkPassword(pw, u.PasswordHash())
}

func lockedError(until, now time.Time) *LockedError {
	retry := until.Sub(now).Round(time.Second)
	if retry < time.Second {
		retry = time.Second
	}
	return &LockedError{RetryAfter: retry}
}

func (s *Service) failures() *loginTracker {
	s.trackerOnce.Do(func() {
		s.tracker = newLoginTracker()
	})
	return s.tracker
}

func (s *Service) waitDelay(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	if s.sleep != nil {
		return s.sleep(ctx, d)
	}
	return sleepContext(ctx, d)
}

// ResetLoginFailures clears in-memory per-IP lockouts and global failure
// counters for username.
func (s *Service) ResetLoginFailures(username string) {
	s.failures().resetUser(normalizeUsername(username))
}

// SetupNeeded reports whether no account exists yet.
func (s *Service) SetupNeeded(ctx context.Context) (bool, error) {
	n, err := s.store.CountUsers(ctx)
	return n == 0, err
}

// PrepareSetup issues a one-time token for creating the first admin. It lives
// only in memory and is printed to the server log, so only someone with access
// to the server can claim a fresh install.
func (s *Service) PrepareSetup(ctx context.Context) (string, error) {
	needed, err := s.SetupNeeded(ctx)
	if err != nil || !needed {
		return "", err
	}
	tok, hash, err := NewToken()
	if err != nil {
		return "", err
	}
	s.setupMu.Lock()
	s.setupHash = hash
	s.setupMu.Unlock()
	return tok, nil
}

func (s *Service) CompleteSetup(ctx context.Context, token, username, displayName, password string) (*store.User, error) {
	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	if s.setupHash == "" {
		return nil, ErrSetupDone
	}
	if subtle.ConstantTimeCompare([]byte(HashToken(token)), []byte(s.setupHash)) != 1 {
		return nil, ErrBadSetupToken
	}
	needed, err := s.SetupNeeded(ctx)
	if err != nil {
		return nil, err
	}
	if !needed {
		s.setupHash = ""
		return nil, ErrSetupDone
	}
	if !s.RoleMayUsePassword(store.RoleAdmin) {
		return nil, ErrLocalLoginOff
	}
	if err := CheckUsername(username); err != nil {
		return nil, err
	}
	if err := CheckPasswordPolicy(password); err != nil {
		return nil, err
	}
	hash, err := HashPassword(password)
	if err != nil {
		return nil, err
	}
	uid, err := s.store.CreateFirstAdmin(ctx, username, displayName, hash)
	if errors.Is(err, store.ErrAlreadySetup) {
		s.setupHash = ""
		return nil, ErrSetupDone
	}
	if err != nil {
		return nil, err
	}
	s.setupHash = ""
	return s.store.UserByID(ctx, uid)
}

// VerifySetupToken checks that initial setup is still pending and that token
// matches the one-time setup token without consuming it.
func (s *Service) VerifySetupToken(ctx context.Context, token string) error {
	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	if s.setupHash == "" {
		return ErrSetupDone
	}
	if subtle.ConstantTimeCompare([]byte(HashToken(token)), []byte(s.setupHash)) != 1 {
		return ErrBadSetupToken
	}
	needed, err := s.SetupNeeded(ctx)
	if err != nil {
		return err
	}
	if !needed {
		s.setupHash = ""
		return ErrSetupDone
	}
	return nil
}

// ClearSetupToken clears the in-memory one-time setup token after setup finishes.
func (s *Service) ClearSetupToken() {
	s.setupMu.Lock()
	s.setupHash = ""
	s.setupMu.Unlock()
}

// AllowAttempt applies the per-address limit shared by sign-in, setup and
// invite redemption (everything that hashes a password for an anonymous caller).
func (s *Service) AllowAttempt(ip string) bool { return s.limiter.allow(ip, s.now()) }

// Exhausted: key has no attempts left in the window (asking does not count as one).
func (s *Service) Exhausted(key string) bool { return s.limiter.over(key, s.now()) }

// SetLocalLogin sets who may sign in with a password: "all", "admins" or "off".
func (s *Service) SetLocalLogin(mode string) {
	s.timeoutMu.Lock()
	s.localLogin = mode
	s.timeoutMu.Unlock()
}

func (s *Service) localLoginMode() string {
	s.timeoutMu.RLock()
	mode := s.localLogin
	s.timeoutMu.RUnlock()
	return mode
}

// PasswordAllowed: the account may sign in with its password (has one, and CORRAL_LOCAL_LOGIN lets it).
func (s *Service) PasswordAllowed(u *store.User) bool { return u.HasPassword() && s.passwordAllowed(u) }

// RoleMayUsePassword: an account of role may sign in with a password (CORRAL_LOCAL_LOGIN).
func (s *Service) RoleMayUsePassword(role string) bool {
	return s.passwordAllowed(&store.User{Role: role})
}

// passwordAllowed: the account may sign in with a password (CORRAL_LOCAL_LOGIN).
func (s *Service) passwordAllowed(u *store.User) bool {
	switch s.localLoginMode() {
	case "off":
		return false
	case "admins":
		return u.Role == store.RoleAdmin
	}
	return true
}

// verifyPassword is the one check of a password against an account's: every
// sign-in, change and confirmation goes by it. An account with no password
// (single sign-on only) matches none — the empty one neither — and is
// checked against a dummy hash all the same, so that how long it takes does
// not tell such an account from one with a password.
func verifyPassword(pw string, u *store.User) (bool, error) {
	if !u.HasPassword() {
		_, err := CheckPassword(pw, dummyHash)
		return false, err
	}
	return CheckPassword(pw, u.PasswordHash())
}

// Login checks credentials and, on success, returns a new session token.
func (s *Service) Login(ctx context.Context, username, password, ip, ua string) (*store.User, string, error) {
	if !s.AllowAttempt(ip) {
		return nil, "", ErrRateLimited
	}
	now := s.Now()
	normUser := normalizeUsername(username)
	normIP := normalizeSourceIP(ip)

	attempt, until, locked, overloaded := s.failures().beginAttempt(normUser, normIP, now)
	if overloaded {
		return nil, "", ErrRateLimited
	}
	if locked {
		return nil, "", lockedError(until, now)
	}
	defer attempt.release()

	if delay := s.failures().globalDelay(normUser, now); delay > 0 {
		waitLimit := s.globalSerializeWait()
		release, timedOut, err := s.failures().acquireUserGate(ctx, normUser, waitLimit)
		if err != nil {
			return nil, "", err
		}
		if timedOut {
			retry := waitLimit.Round(time.Second)
			if retry < time.Second {
				retry = time.Second
			}
			return nil, "", &LockedError{RetryAfter: retry}
		}
		defer release()

		now = s.Now()
		// Re-check explicit lockout in case a prior attempt locked this pair while we waited.
		if until, locked := attempt.explicitLockoutUntil(now); locked {
			if attempt.isOverflow {
				return nil, "", ErrRateLimited
			}
			return nil, "", lockedError(until, now)
		}
		delay = s.failures().globalDelay(normUser, now)
		if delay > 0 {
			if err := s.waitDelay(ctx, delay); err != nil {
				return nil, "", err
			}
		}
	}
	u, err := s.store.UserByName(ctx, strings.TrimSpace(username))
	if errors.Is(err, store.ErrNotFound) {
		if err := s.verifyDummy(password); errors.Is(err, ErrBusy) {
			return nil, "", ErrBusy
		}
		attempt.fail(s.Now())
		return nil, "", ErrInvalidLogin
	}
	if err != nil {
		return nil, "", err
	}
	ok, err := s.verifyUserPassword(password, u)
	if err != nil {
		return nil, "", err // busy: not the user's fault, not counted
	}
	if !ok {
		// (Counted for an account with no password too: it backs off as any
		// account does, not telling whether it has one.)
		attempt.fail(s.Now())
		return nil, "", ErrInvalidLogin
	}
	if u.Disabled {
		return nil, "", ErrInvalidLogin
	}
	// (Only once the password was right: a wrong one says the same whoever's account it is.)
	if !s.passwordAllowed(u) {
		return u, "", ErrLocalLoginOff
	}
	if u.TOTP {
		// The failure count for this IP is reset once the code is right too.
		tok, err := s.newChallenge(u)
		if err != nil {
			return nil, "", err
		}
		return u, "", &MFARequiredError{Token: tok}
	}
	tok, hash, err := NewToken()
	if err != nil {
		return nil, "", err
	}
	if len(ua) > 300 {
		ua = ua[:300]
	}
	// Created only if the password we just verified is still the current one.
	// Not if two-step sign-in was turned on since u was read: then a code is due.
	if err := s.store.CreateLoginSessionIfCurrent(ctx, hash, u.ID, u.PasswordHash(), ip, ua, true, s.localLoginMode() == "admins"); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, "", ErrInvalidLogin
		}
		return nil, "", err
	}
	attempt.succeed()
	return u, tok, nil
}

func (s *Service) startSession(ctx context.Context, userID int64, ip, ua string) (string, error) {
	tok, hash, err := NewToken()
	if err != nil {
		return "", err
	}
	if len(ua) > 300 {
		ua = ua[:300]
	}
	if err := s.store.CreateLoginSession(ctx, hash, userID, ip, ua); err != nil {
		return "", err
	}
	return tok, nil
}

// StartSession creates a login for a user who just proved who they are some
// other way (setup, invite redemption).
func (s *Service) StartSession(ctx context.Context, userID int64, ip, ua string) (string, error) {
	return s.startSession(ctx, userID, ip, ua)
}

// Authenticate resolves a session token to its user, enforcing expiry and
// account state on every call.
func (s *Service) Authenticate(ctx context.Context, token string) (*store.User, string, error) {
	if token == "" {
		return nil, "", ErrUnauthorized
	}
	hash := HashToken(token)
	u, err := s.CheckLogin(ctx, hash)
	if err != nil {
		return nil, "", err
	}
	return u, hash, nil
}

// CheckLogin re-validates a login by its stored hash. Long-lived connections
// call it periodically so expiry, sign-out and disabling reach them too.
func (s *Service) CheckLogin(ctx context.Context, hash string) (*store.User, error) {
	u, err := s.validLogin(ctx, hash)
	if err != nil {
		return nil, err
	}
	s.touch(ctx, hash, s.now())
	return u, nil
}

// LoginValid reports whether a login is still in force, without counting the
// check as activity (used before sending to a device bound to that login).
// An error means it could not be checked (cancelled, database trouble): the
// login is not known to be invalid.
func (s *Service) LoginValid(ctx context.Context, hash string) (bool, error) {
	_, err := s.validLogin(ctx, hash)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, ErrUnauthorized):
		return false, nil
	}
	return false, err
}

func (s *Service) validLogin(ctx context.Context, hash string) (*store.User, error) {
	ls, err := s.store.LoginSessionByHash(ctx, hash)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrUnauthorized
	}
	if err != nil {
		return nil, err
	}
	now := s.now()
	idle, maxAge := s.Timeouts()
	if now.Sub(time.Unix(ls.LastSeenAt, 0)) > idle || now.Sub(time.Unix(ls.CreatedAt, 0)) > maxAge {
		_ = s.store.DeleteLoginSession(ctx, hash)
		return nil, ErrUnauthorized
	}
	u, err := s.store.UserByID(ctx, ls.UserID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrUnauthorized
	}
	if err != nil {
		return nil, err
	}
	// A login older than the current password is void, even if deleting it
	// after a password change or reset did not happen. A password-created login
	// is also void if CORRAL_LOCAL_LOGIN no longer permits password login for
	// the account's current role (e.g. policy tightened or admin demoted).
	if u.Disabled || ls.CreatedAt < u.PasswordChangedAt || (ls.AuthMethod != store.LoginMethodOIDC && !s.passwordAllowed(u)) {
		_ = s.store.DeleteLoginSession(ctx, hash)
		return nil, ErrUnauthorized
	}
	return u, nil
}

// LoginExpiry is when a login ends at the latest, regardless of activity.
func (s *Service) LoginExpiry(ctx context.Context, hash string) (time.Time, error) {
	ls, err := s.store.LoginSessionByHash(ctx, hash)
	if err != nil {
		return time.Time{}, err
	}
	_, maxAge := s.Timeouts()
	return time.Unix(ls.CreatedAt, 0).Add(maxAge), nil
}

// touch refreshes last_seen at most once a minute per session to spare writes.
func (s *Service) touch(ctx context.Context, hash string, now time.Time) {
	s.touchMu.Lock()
	last := s.lastTouched[hash]
	if now.Sub(last) < time.Minute {
		s.touchMu.Unlock()
		return
	}
	s.lastTouched[hash] = now
	if len(s.lastTouched) > 10000 {
		s.lastTouched = map[string]time.Time{hash: now}
	}
	s.touchMu.Unlock()
	_ = s.store.TouchLoginSession(ctx, hash)
}

// Logout ends one login; with the user's last valid one, nothing of theirs
// is opened again after a restart (their terminals stay: other devices may
// use them).
func (s *Service) Logout(ctx context.Context, sessionHash string) error {
	return s.store.LogoutTx(ctx, sessionHash, s.LoginRule())
}

// LoginRule is validLogin's policy now, for the store to apply within its
// own transactions: seen within the idle timeout, made within the absolute
// limit (the rest — user enabled, not told to choose a password, login not
// older than the password — is the store's).
func (s *Service) LoginRule() store.LoginRule {
	// (Rounded up: a login seen at a whole second is valid while now minus
	// it is at most the limit, as validLogin tells. review523-3)
	now := s.now()
	idle, maxAge := s.Timeouts()
	return store.LoginRule{SeenSince: ceilUnix(now.Add(-idle)), CreatedSince: ceilUnix(now.Add(-maxAge)), LocalLogin: s.localLoginMode()}
}

func ceilUnix(t time.Time) int64 {
	if t.Nanosecond() > 0 {
		return t.Unix() + 1
	}
	return t.Unix()
}

// HasLogin: the user has a valid login now (no login is touched by it). An
// error: it could not be told.
func (s *Service) HasLogin(ctx context.Context, userID int64) (bool, error) {
	return s.store.HasLogin(ctx, userID, s.LoginRule())
}

// ChangePassword verifies the current password, stores the new one and signs
// out every other browser, atomically with respect to admin resets.
func (s *Service) ChangePassword(ctx context.Context, u *store.User, current, next, keepSession string) error {
	if !u.HasPassword() {
		return ErrNoPassword // (an administrator gives it one)
	}
	ok, err := verifyPassword(current, u)
	if err != nil {
		return err
	}
	if !ok {
		return ErrInvalidLogin
	}
	if err := CheckPasswordPolicy(next); err != nil {
		return err
	}
	// Told to choose one's own: not the one someone else knows.
	if u.MustChangePassword && next == current {
		return ErrSamePassword
	}
	hash, err := HashPassword(next)
	if err != nil {
		return err
	}
	if err := s.store.ChangePasswordIf(ctx, u.ID, u.PasswordHash(), hash, keepSession); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrInvalidLogin // password or login changed underneath us
		}
		return err
	}
	s.ResetLoginFailures(u.Username)
	return nil
}

// ResetPassword is the admin path: new password, all sessions and terminals
// ended. mustChange: the account must choose its own at its next sign-in.
func (s *Service) ResetPassword(ctx context.Context, userID int64, next string, mustChange bool) error {
	if err := CheckPasswordPolicy(next); err != nil {
		return err
	}
	hash, err := HashPassword(next)
	if err != nil {
		return err
	}
	u, _ := s.store.UserByID(ctx, userID)
	if err := s.store.ResetPasswordTx(ctx, userID, hash, mustChange); err != nil {
		return err
	}
	if u != nil {
		s.ResetLoginFailures(u.Username)
	}
	s.CloseConnections(userID)
	return nil
}

// LogoutAll revokes all login sessions of a user without disabling their
// account or closing their running terminal sessions. Returns how many
// login sessions were removed.
func (s *Service) LogoutAll(ctx context.Context, userID int64) (int64, error) {
	return s.store.DeleteAllUserLoginsTx(context.WithoutCancel(ctx), userID)
}

// EndAccess signs a user out everywhere and closes everything they had open.
// It keeps going if the caller's request is cancelled: half-revoked access is
// worse than a slow response.
func (s *Service) EndAccess(ctx context.Context, userID int64) error {
	err := s.store.EndAccessTx(context.WithoutCancel(ctx), userID)
	s.CloseConnections(userID)
	return err
}

// CloseConnections ends a user's terminals, sockets and pending connects. The
// logins themselves must already be gone (or the account disabled).
func (s *Service) CloseConnections(userID int64) {
	if s.OnUserGone != nil {
		s.OnUserGone(userID)
	}
}

// DisableUserConnections ends a user's live connections AND runs permanent
// account-disable/delete cleanup hooks (e.g. corrald host cleanup).
func (s *Service) DisableUserConnections(userID int64) {
	s.CloseConnections(userID)
	if s.OnUserDisabled != nil {
		s.OnUserDisabled(userID)
	}
}

// CreateUser is the admin path to an account without an invite: the
// administrator chooses the user name and a first password, which the
// account is made to replace at its first sign-in when mustChange is set.
func (s *Service) CreateUser(ctx context.Context, username, displayName, password, role string, mustChange bool) (*store.User, error) {
	if role != store.RoleAdmin && role != store.RoleMember {
		return nil, ErrBadRole
	}
	if !s.RoleMayUsePassword(role) {
		return nil, ErrLocalLoginOff
	}
	if err := CheckUsername(username); err != nil {
		return nil, err
	}
	if err := CheckPasswordPolicy(password); err != nil {
		return nil, err
	}
	hash, err := HashPassword(password)
	if err != nil {
		return nil, err
	}
	return s.store.CreateUserWith(ctx, username, displayName, hash, role, mustChange)
}

// CreateInvite returns the invite's opaque id, raw invite token (shown once),
// and expiry timestamp; only the token hash is stored.
func (s *Service) CreateInvite(ctx context.Context, by *store.User, role, note string, ttl time.Duration) (string, string, int64, error) {
	if role != store.RoleAdmin && role != store.RoleMember {
		return "", "", 0, errors.New("invalid role")
	}
	if !s.RoleMayUsePassword(role) {
		return "", "", 0, ErrLocalLoginOff
	}
	tok, hash, err := NewToken()
	if err != nil {
		return "", "", 0, err
	}
	exp := s.now().Add(ttl).Unix()
	id, err := s.store.CreateInvite(ctx, hash, role, note, by.ID, exp)
	if err != nil {
		return "", "", 0, err
	}
	return id, tok, exp, nil
}

func (s *Service) InviteInfo(ctx context.Context, token string) (*store.Invite, error) {
	inv, err := s.store.InviteByHash(ctx, HashToken(token))
	if err != nil || inv.UsedAt != 0 || inv.RevokedAt != 0 || inv.ExpiresAt <= s.now().Unix() {
		return nil, ErrBadInvite
	}
	return inv, nil
}

func (s *Service) RedeemInvite(ctx context.Context, token, username, displayName, password string) (*store.User, error) {
	// Check the invite before spending a password hash on the request.
	inv, err := s.InviteInfo(ctx, token)
	if err != nil {
		return nil, err
	}
	if !s.RoleMayUsePassword(inv.Role) {
		return nil, ErrLocalLoginOff
	}
	if err := CheckUsername(username); err != nil {
		return nil, err
	}
	if err := CheckPasswordPolicy(password); err != nil {
		return nil, err
	}
	hash, err := HashPassword(password)
	if err != nil {
		return nil, err
	}
	u, err := s.store.RedeemInvite(ctx, HashToken(token), username, displayName, hash)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrBadInvite
	}
	return u, err
}

const (
	maxIPLimiterEntries = 50000
	ipLimiterPruneBatch = 16
)

// ipLimiter is a bounded fixed-window counter per client address for login
// attempts. When the table is at capacity with no expired entries to reclaim,
// new addresses are hashed into a fixed array of overflow shards rather than
// evicting active windows. Once an overflow shard has an active window, un-tracked
// addresses hashing to that shard stay on it until the window expires even if
// slots free up in the primary table.
type ipLimiter struct {
	mu         sync.Mutex
	limit      int
	window     time.Duration
	maxEntries int
	hits       map[string]*ipWindowEntry
	head, tail *ipWindowEntry
	overflow   []window
}

type window struct {
	start time.Time
	n     int
}

type ipWindowEntry struct {
	key        string
	start      time.Time
	n          int
	prev, next *ipWindowEntry
}

func newIPLimiter(limit int, w time.Duration) *ipLimiter {
	return &ipLimiter{
		limit:      limit,
		window:     w,
		maxEntries: maxIPLimiterEntries,
		hits:       map[string]*ipWindowEntry{},
		overflow:   make([]window, overflowShardCount),
	}
}

func (l *ipLimiter) overflowShardLocked(ip string) *window {
	if len(l.overflow) == 0 {
		l.overflow = make([]window, overflowShardCount)
	}
	return &l.overflow[overflowShardIndex(ip, len(l.overflow))]
}

func (l *ipLimiter) unlinkLocked(e *ipWindowEntry) {
	if e.prev != nil {
		e.prev.next = e.next
	} else {
		l.head = e.next
	}
	if e.next != nil {
		e.next.prev = e.prev
	} else {
		l.tail = e.prev
	}
	e.prev = nil
	e.next = nil
}

func (l *ipLimiter) pushTailLocked(e *ipWindowEntry) {
	e.prev = l.tail
	e.next = nil
	if l.tail != nil {
		l.tail.next = e
	} else {
		l.head = e
	}
	l.tail = e
}

func (l *ipLimiter) pruneBatchLocked(now time.Time, limit int) {
	for i := 0; i < limit && l.head != nil; i++ {
		if now.Sub(l.head.start) <= l.window {
			break
		}
		oldest := l.head
		l.unlinkLocked(oldest)
		delete(l.hits, oldest.key)
	}
}

// over: ip has used up its attempts in the window (not counted as one).
func (l *ipLimiter) over(ip string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if w := l.hits[ip]; w != nil {
		return now.Sub(w.start) <= l.window && w.n >= l.limit
	}
	s := l.overflowShardLocked(ip)
	if !s.start.IsZero() && now.Sub(s.start) <= l.window {
		return s.n >= l.limit
	}
	return false
}

func (l *ipLimiter) allow(ip string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if w := l.hits[ip]; w != nil {
		if now.Sub(w.start) > l.window {
			w.start = now
			w.n = 1
			l.unlinkLocked(w)
			l.pushTailLocked(w)
			return true
		}
		w.n++
		return w.n <= l.limit
	}
	l.pruneBatchLocked(now, ipLimiterPruneBatch)
	s := l.overflowShardLocked(ip)
	if !s.start.IsZero() && now.Sub(s.start) <= l.window {
		s.n++
		return s.n <= l.limit
	}
	if l.maxEntries <= 0 || len(l.hits) < l.maxEntries {
		e := &ipWindowEntry{key: ip, start: now, n: 1}
		l.hits[ip] = e
		l.pushTailLocked(e)
		return true
	}
	s.start = now
	s.n = 1
	return true
}
