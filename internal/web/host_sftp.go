package web

// Host-scoped SFTP operations (GET /api/hosts/{id}/files,
// GET /api/hosts/{id}/files/view, POST /api/hosts/{id}/files/mkdir, and
// POST /api/hosts/{id}/upload) and shared host SSH connection acquisition for
// host-level directory/worktree pickers and 0-session uploads.
//
// Connections are acquired via s.hostSSHConn (reusing a matching running
// terminal session or a pooled forwarding connection under hostGate, netguard,
// pinned host key verification, jump host resolution, and ConnVersion checks).
// Each host SFTP operation opens a short-lived SFTP client on that shared SSH
// connection (bounded by maxHostSFTPOps per host) and closes the channel
// deterministically when the request ends, without touching the session-keyed
// s.files pool.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/netguard"
	"github.com/ihainan/corral/internal/sftplite"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/vault"
)

const maxHostSFTPOps = 4

// hostSFTPLimiter bounds concurrent host-scoped SFTP channel operations per
// (ownerID, hostID) without retaining per-host state once idle.
type hostSFTPLimiter struct {
	mu     sync.Mutex
	active map[[2]int64]int
}

func (l *hostSFTPLimiter) acquire(key [2]int64) (release func(), ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.active == nil {
		l.active = map[[2]int64]int{}
	}
	if l.active[key] >= maxHostSFTPOps {
		return nil, false
	}
	l.active[key]++
	var once sync.Once
	return func() {
		once.Do(func() {
			l.mu.Lock()
			if l.active[key]--; l.active[key] <= 0 {
				delete(l.active, key)
			}
			l.mu.Unlock()
		})
	}, true
}

// acquireHostConnForRequest registers the request with the forwarder's stream
// revocation tracker (so logout, password change, user disable, host edit or
// host delete immediately cancels it) and acquires a shared host SSH
// connection via hostSSHConn. On failure, it writes a structured JSON error.
func (s *Server) acquireHostConnForRequest(w http.ResponseWriter, r *http.Request, h *store.Host) (context.Context, *fwdConn, func(), bool) {
	return s.acquireHostConnForRequestWithVersion(w, r, h, 0)
}

func (s *Server) acquireHostConnForRequestWithVersion(w http.ResponseWriter, r *http.Request, h *store.Host, wantVersion int64) (context.Context, *fwdConn, func(), bool) {
	ctx, cancel := context.WithCancel(r.Context())
	st, ok := s.fwd.startStream(fwdUse{
		userID:    h.OwnerID,
		loginHash: loginHash(r),
		ownerID:   h.OwnerID,
		hostID:    h.ID,
	}, cancel)
	if !ok {
		cancel()
		writeError(w, http.StatusServiceUnavailable, "busy", "too many connections are open; try again in a moment")
		return nil, nil, nil, false
	}
	// Re-check ConnVersion (and optional caller-pinned host Version) after
	// registering stream revocation so a concurrent host edit that committed
	// between ownedHost and startStream cannot slip past revocation and dial
	// the new host target under the stale snapshot.
	cur, err := s.store.Host(ctx, h.OwnerID, h.ID)
	if err != nil {
		s.fwd.endStream(st)
		cancel()
		s.writeHostConnectError(w, r, h, err)
		return nil, nil, nil, false
	}
	if cur.ConnVersion != h.ConnVersion {
		s.fwd.endStream(st)
		cancel()
		writeError(w, http.StatusConflict, "connection_revoked", "the host connection was closed; try again")
		return nil, nil, nil, false
	}
	if wantVersion > 0 && cur.Version != wantVersion {
		s.fwd.endStream(st)
		cancel()
		writeError(w, http.StatusConflict, "connection_revoked", "the host configuration changed; try again")
		return nil, nil, nil, false
	}
	fc, err := s.hostSSHConn(ctx, h.OwnerID, h.ID, false)
	if err != nil {
		s.fwd.endStream(st)
		cancel()
		s.writeHostConnectError(w, r, h, err)
		return nil, nil, nil, false
	}
	// Guard against revocation or pooled connection replacement during dial
	// (borrowed terminal sessions have fc.owned == false and are guarded by
	// ctx revocation via startStream; pooled connections carry fc.version).
	if ctx.Err() != nil || (fc.owned && fc.version != h.ConnVersion) {
		s.fwd.release(fc)
		s.fwd.endStream(st)
		cancel()
		writeError(w, http.StatusConflict, "connection_revoked", "the host connection was closed; try again")
		return nil, nil, nil, false
	}
	if wantVersion > 0 {
		cur, err = s.store.Host(ctx, h.OwnerID, h.ID)
		if err != nil || cur.Version != wantVersion {
			s.fwd.release(fc)
			s.fwd.endStream(st)
			cancel()
			writeError(w, http.StatusConflict, "connection_revoked", "the host configuration changed; try again")
			return nil, nil, nil, false
		}
	}
	cleanup := func() {
		s.fwd.release(fc)
		s.fwd.endStream(st)
		cancel()
	}
	return ctx, fc, cleanup, true
}

// writeHostConnectError maps hostSSHConn dial/config errors to structured,
// actionable HTTP JSON errors without leaking raw remote SSH text.
func (s *Server) writeHostConnectError(w http.ResponseWriter, r *http.Request, h *store.Host, err error) {
	var hk *sshx.HostKeyChangedError
	switch {
	case errors.Is(err, errFwdBusy):
		writeError(w, http.StatusServiceUnavailable, "busy", "too many connections to this host are open; try again in a moment")
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "no such host")
	case errors.Is(err, errFwdRevoked):
		writeError(w, http.StatusConflict, "connection_revoked", "the host connection was closed; try again")
	case errors.Is(err, errHostInteractiveAuth):
		writeError(w, http.StatusConflict, "interactive_auth_required", "this host requires interactive sign-in; open a terminal to it first")
	case errors.Is(err, errHostKeyUntrusted):
		writeError(w, http.StatusConflict, "host_key_untrusted", "connect to this host once from a terminal first to verify its host key")
	case errors.Is(err, vault.ErrDecrypt):
		writeError(w, http.StatusConflict, "credential_unreadable", "the stored credential for this host cannot be decrypted; update it in host settings")
	case jumpProblem(err) != "":
		if errors.As(err, &hk) {
			if h.JumpHostID != nil {
				s.freezeCorraldOnHostKeyChanged(r.Context(), h.OwnerID, *h.JumpHostID)
			}
			s.freezeCorraldOnHostKeyChanged(r.Context(), h.OwnerID, h.ID)
		}
		writeJumpError(w, err)
	case errors.As(err, &hk):
		s.audit(r, "hostkey.mismatch", hostTarget(h), map[string]any{"expected": hk.Expected, "got": hk.Got})
		s.freezeCorraldOnHostKeyChanged(r.Context(), h.OwnerID, h.ID)
		writeErrorExtra(w, http.StatusConflict, "host_key_changed", "the host key has changed; open a terminal to review and accept the new key", map[string]any{"expected": hk.Expected, "got": hk.Got})
	case errors.Is(err, netguard.ErrForbidden):
		if errors.Is(err, netguard.ErrForbiddenLoopback) {
			writeErrorExtra(w, http.StatusForbidden, "target_forbidden",
				"loopback addresses are not allowed by default (inside Docker, 127.0.0.1 refers to the container itself; use the host's LAN/Tailscale IP or host.docker.internal, or explicitly allow loopback in CORRAL_ALLOWED_NETWORKS)",
				map[string]any{"reason": "loopback"})
		} else {
			writeError(w, http.StatusForbidden, "target_forbidden", "this address is not allowed (CORRAL_ALLOWED_NETWORKS, CORRAL_DENIED_NETWORKS)")
		}
	case errors.Is(err, sshx.ErrInteractiveAuthRequired):
		writeError(w, http.StatusConflict, "interactive_auth_required", "this host requires interactive authentication; open a terminal to it first")
	case errors.Is(err, sshx.ErrAuthNotOffered):
		writeErrorExtra(w, http.StatusUnprocessableEntity, "auth_not_offered", "this host does not accept this authentication method", map[string]any{"auth": h.Auth})
	case errors.Is(err, sshx.ErrAuthFailed):
		writeError(w, http.StatusUnprocessableEntity, "auth_failed", "the host rejected the user name or credential")
	case errors.Is(err, context.DeadlineExceeded):
		writeError(w, http.StatusGatewayTimeout, "connect_timeout", "timed out connecting to the host")
	default:
		writeErrorExtra(w, http.StatusBadGateway, "connect_failed", "cannot connect to the host", map[string]any{"reason": failureReason(err)})
	}
}

// withHostSFTP opens a bounded short-lived sftplite.Client on client, executes
// f within limit, and closes the SFTP channel deterministically on completion,
// timeout, or cancellation.
func (s *Server) withHostSFTP(ctx context.Context, client *ssh.Client, key [2]int64, limit time.Duration, f func(*sftplite.Client) error) error {
	releaseSlot, ok := s.hostSFTPs.acquire(key)
	if !ok {
		return errFilesBusy
	}
	defer releaseSlot()

	opCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()

	c, closeFn, err := openSFTPLite(opCtx, client, true, sftpSlotWait)
	if err != nil {
		if errors.Is(opCtx.Err(), context.DeadlineExceeded) {
			return errFileTimeout
		}
		if errors.Is(opCtx.Err(), context.Canceled) {
			return opCtx.Err()
		}
		return fmt.Errorf("%w: %w", errSFTPUnavailable, err)
	}
	stopWatch := afterFuncWait(opCtx, closeFn)
	defer func() {
		stopWatch()
		closeFn()
	}()

	err = f(c)
	if err != nil {
		if errors.Is(opCtx.Err(), context.DeadlineExceeded) {
			return errFileTimeout
		}
		if errors.Is(opCtx.Err(), context.Canceled) {
			return opCtx.Err()
		}
	}
	return err
}

// GET /api/hosts/{id}/files lists a folder on a host over SFTP without needing
// an open terminal session; without ?path=, lists the remote home folder.
func (s *Server) apiHostFilesList(w http.ResponseWriter, r *http.Request) {
	h, ok := s.ownedHost(w, r)
	if !ok {
		return
	}
	dir := r.URL.Query().Get("path")
	if dir != "" {
		if dir, ok = cleanRemotePath(dir); !ok {
			writeError(w, http.StatusBadRequest, "bad_path", "the path must be absolute")
			return
		}
	}
	ctx, fc, cleanup, ok := s.acquireHostConnForRequest(w, r, h)
	if !ok {
		return
	}
	defer cleanup()

	var entries []fileEntry
	truncated := false
	err := s.withHostSFTP(ctx, fc.client, [2]int64{h.OwnerID, h.ID}, fileOpTimeout, func(c *sftplite.Client) error {
		var lerr error
		dir, entries, truncated, lerr = listRemoteDir(c, dir)
		return lerr
	})
	if err != nil {
		writeFileError(w, err)
		return
	}
	if entries == nil {
		entries = []fileEntry{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": dir, "entries": entries, "truncated": truncated})
}

// POST /api/hosts/{id}/files/mkdir creates a single folder level on a host over
// SFTP without needing an open terminal session.
func (s *Server) apiHostFilesMkdir(w http.ResponseWriter, r *http.Request) {
	h, ok := s.ownedHost(w, r)
	if !ok {
		return
	}
	var b struct {
		Dir  string `json:"dir"`
		Name string `json:"name"`
	}
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "dir and name are required")
		return
	}
	dir, ok := cleanRemotePath(b.Dir)
	if !ok || !validName(b.Name) {
		writeError(w, http.StatusBadRequest, "bad_name", "this name cannot be used")
		return
	}
	ctx, fc, cleanup, ok := s.acquireHostConnForRequest(w, r, h)
	if !ok {
		return
	}
	defer cleanup()

	full := path.Join(dir, b.Name)
	err := s.withHostSFTP(ctx, fc.client, [2]int64{h.OwnerID, h.ID}, fileOpTimeout, func(c *sftplite.Client) error {
		return mkdirRemoteDir(c, full)
	})
	if err != nil {
		writeFileError(w, err)
		return
	}
	s.audit(r, "file.mkdir", hostTarget(h), map[string]any{"host_id": h.ID, "path": full})
	writeJSON(w, http.StatusCreated, map[string]any{"path": full})
}

// beginHostTransfer reserves a per-host SFTP slot and binds a host-scoped file
// transfer to the login, stream revocation context, and transferStall watchdog.
// When expireWriteOnCancel is true (downloads/views), cancellation expires the
// write deadline immediately to unblock slow response writes; for uploads, a
// short write deadline is kept so the handler can deliver a structured error
// response (e.g. 409 connection_revoked) before closing the connection.
// On failure it writes a JSON error and returns ok=false.
func (s *Server) beginHostTransfer(w http.ResponseWriter, r *http.Request, baseCtx context.Context, h *store.Host, expireWriteOnCancel bool) (*transfer, bool) {
	releaseSlot, ok := s.hostSFTPs.acquire([2]int64{h.OwnerID, h.ID})
	if !ok {
		writeFileError(w, errFilesBusy)
		return nil, false
	}
	t := &transfer{cleanup: []func(){releaseSlot}}
	hash := loginHash(r)
	expiry, err := s.auth.LoginExpiry(r.Context(), hash)
	if err != nil {
		t.end()
		writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
		return nil, false
	}
	t.ctx, t.cancel = context.WithDeadline(baseCtx, expiry)
	t.cleanup = append(t.cleanup, t.cancel)
	t.cleanup = append(t.cleanup, s.trackPending(h.OwnerID, &liveSocket{loginHash: hash, hostID: h.ID, cancel: t.cancel}))
	t.stall = time.AfterFunc(transferStall, t.cancel)
	if _, err := s.auth.CheckLogin(r.Context(), hash); err != nil {
		t.end()
		writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
		return nil, false
	}
	recheckDone := make(chan struct{})
	go func() {
		defer close(recheckDone)
		tick := time.NewTicker(loginRecheck)
		defer tick.Stop()
		for {
			select {
			case <-t.ctx.Done():
				return
			case <-tick.C:
				if _, err := s.auth.CheckLogin(t.ctx, hash); err != nil {
					t.cancel()
					return
				}
			}
		}
	}()
	t.cleanup = append(t.cleanup, func() { t.cancel(); <-recheckDone })
	takeBodyReadDeadline(r)
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(expiry)
	_ = rc.SetWriteDeadline(expiry)
	stop := afterFuncWait(t.ctx, func() {
		_ = rc.SetReadDeadline(time.Now())
		if expireWriteOnCancel {
			_ = rc.SetWriteDeadline(time.Now())
		} else {
			_ = rc.SetWriteDeadline(time.Now().Add(5 * time.Second))
		}
		r.Body.Close()
	})
	t.cleanup = append(t.cleanup, stop)
	return t, true
}

// openHostTransferSFTP opens a pipe-isolated *sftp.Client over c bound to t.
func (s *Server) openHostTransferSFTP(t *transfer, c *ssh.Client) (*sftp.Client, error) {
	client, closeSFTP, err := openSFTP(t.ctx, c)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errSFTPUnavailable, err)
	}
	stop := afterFuncWait(t.ctx, closeSFTP)
	t.cleanup = append(t.cleanup, closeSFTP, stop)
	return client, nil
}

// removeHostFileLater removes a partial host upload over the upload's own SFTP
// client when still usable, falling back to a short background SFTP cleanup on
// the shared host SSH connection if the upload channel broke.
func (s *Server) removeHostFileLater(c *sftp.Client, fc *fwdConn, key [2]int64, full string) {
	if err := c.Remove(full); err == nil || errors.Is(err, fs.ErrNotExist) {
		return
	}
	s.fwd.mu.Lock()
	closed := s.fwd.closed
	if !closed {
		fc.users++
	}
	s.fwd.mu.Unlock()
	if closed {
		return
	}
	go func() {
		defer s.fwd.release(fc)
		ctx, cancel := context.WithTimeout(context.Background(), fileOpTimeout)
		defer cancel()
		delay := 10 * time.Millisecond
		for {
			err := s.withHostSFTP(ctx, fc.client, key, fileOpTimeout, func(sc *sftplite.Client) error {
				if err := sc.Remove(full); err != nil && !errors.Is(err, fs.ErrNotExist) {
					return err
				}
				return nil
			})
			if !errors.Is(err, errFilesBusy) {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-s.fwd.stop:
				return
			case <-time.After(delay):
				if delay < 250*time.Millisecond {
					delay *= 2
				}
			}
		}
	}()
}

// POST /api/hosts/{id}/upload uploads a file into ~/.cache/corral/uploads on a
// host over SFTP without requiring an open terminal session.
func (s *Server) apiHostUpload(w http.ResponseWriter, r *http.Request) {
	h, ok := s.ownedHost(w, r)
	if !ok {
		return
	}
	var wantVer int64
	if hv := strings.TrimSpace(r.URL.Query().Get("host_version")); hv != "" {
		v, err := strconv.ParseInt(hv, 10, 64)
		if err != nil || v <= 0 {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid host_version")
			return
		}
		wantVer = v
		if h.Version != wantVer {
			writeError(w, http.StatusConflict, "connection_revoked", "the host configuration changed; try again")
			return
		}
	}
	// Zero-I/O Content-Type precheck so non-multipart or missing-boundary
	// requests fail fast without dialing SSH, while keeping all multipart body
	// I/O behind stream revocation and the transfer stall watchdog.
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/form-data" || strings.TrimSpace(params["boundary"]) == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "expected a multipart upload")
		return
	}
	ctx, fc, cleanup, ok := s.acquireHostConnForRequestWithVersion(w, r, h, wantVer)
	if !ok {
		return
	}
	defer cleanup()

	t, ok := s.beginHostTransfer(w, r, ctx, h, false)
	if !ok {
		return
	}
	defer t.end()

	part, head, ctype, ext, ok := readUploadHead(w, r, func(rd io.Reader) io.Reader {
		return &progressReader{r: rd, t: t}
	})
	if !ok {
		return
	}
	if ctx.Err() != nil {
		w.Header().Set("Connection", "close")
		writeError(w, http.StatusConflict, "connection_revoked", "the host connection was closed; try again")
		return
	}

	client, err := s.openHostTransferSFTP(t, fc.client)
	if errors.Is(err, sshx.ErrBusy) {
		writeSSHChannelsBusy(w)
		return
	}
	if err != nil {
		writeError(w, http.StatusBadGateway, "sftp_unavailable", "the host does not allow file transfer")
		return
	}

	key := [2]int64{h.OwnerID, h.ID}
	full, written, ok := writeUploadToSFTP(w, client, head, part, ext, s.sysSettings.UploadMaxBytes(), func(p string) {
		s.removeHostFileLater(client, fc, key, p)
	})
	if !ok {
		return
	}
	s.audit(r, "file.upload", hostTarget(h), map[string]any{"host": h.ID, "path": full, "bytes": written, "type": ctype})
	writeJSON(w, http.StatusCreated, map[string]any{"path": full, "bytes": written, "type": ctype, "prefix": ""})
}

// GET /api/hosts/{id}/files/view serves an image file from a host over SFTP
// without requiring an open terminal session, enforcing the same regular-file,
// byte/pixel, header, and audit checks as GET /api/sessions/{id}/files/view.
func (s *Server) apiHostFilesView(w http.ResponseWriter, r *http.Request) {
	h, ok := s.ownedHost(w, r)
	if !ok {
		return
	}
	p, ok := cleanRemotePath(r.URL.Query().Get("path"))
	if !ok || p == "/" {
		writeError(w, http.StatusBadRequest, "bad_path", "the path must be absolute")
		return
	}
	ctx, fc, cleanup, ok := s.acquireHostConnForRequest(w, r, h)
	if !ok {
		return
	}
	defer cleanup()

	t, ok := s.beginHostTransfer(w, r, ctx, h, true)
	if !ok {
		return
	}
	defer t.end()

	client, err := s.openHostTransferSFTP(t, fc.client)
	if err != nil {
		writeFileError(w, err)
		return
	}
	s.serveImageFromSFTP(w, r, client, t, p, hostTarget(h), map[string]any{"host": h.ID, "path": p})
}
