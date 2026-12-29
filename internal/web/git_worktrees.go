package web

// Read-only git worktree listing for a host folder (GET
// /api/sessions/{id}/git/worktrees?dir=...). Runs only when the user opens the
// existing-worktree picker or filters history by current folder; never polled.
// Fixed shell script; the folder is its only argument. Cached briefly per
// (owner, host, dir) and deduplicated in flight via s.gitCalls.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/sshx"
)

const (
	gitWorktreesTTL      = 8 * time.Second
	gitWorktreesOutMax   = 256 << 10
	gitWorktreesWaitTime = 15 * time.Second
)

type gitWorktreeEntry struct {
	Path           string `json:"path"`
	Head           string `json:"head,omitempty"`
	Branch         string `json:"branch,omitempty"`
	Detached       bool   `json:"detached,omitempty"`
	Bare           bool   `json:"bare,omitempty"`
	Locked         bool   `json:"locked,omitempty"`
	LockReason     string `json:"lock_reason,omitempty"`
	Prunable       bool   `json:"prunable,omitempty"`
	PrunableReason string `json:"prunable_reason,omitempty"`
	Main           bool   `json:"main,omitempty"`
}

type gitWorktreesResponse struct {
	Repo        bool               `json:"repo"`
	Reason      string             `json:"reason,omitempty"` // nodir, nogit, oldgit, norepo, timeout
	Dir         string             `json:"dir,omitempty"`
	MainPath    string             `json:"main_path,omitempty"`
	CurrentPath string             `json:"current_path,omitempty"`
	Worktrees   []gitWorktreeEntry `json:"worktrees,omitempty"`
	Skipped     int                `json:"skipped,omitempty"`
}

// gitWorktreesCommand lists the git worktrees for dir. Fixed script; dir is
// passed strictly as $1. Uses --porcelain -z on git >= 2.36, falls back to
// --porcelain on git 2.7..2.35, and reports oldgit below 2.7.
func gitWorktreesCommand(dir string) string {
	script := `PATH="$HOME/.local/bin:$HOME/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"; ` +
		`export GIT_OPTIONAL_LOCKS=0 GIT_TERMINAL_PROMPT=0 GIT_NO_LAZY_FETCH=1 LC_ALL=C; ` +
		`d=$1; case "$d" in '~') d=$HOME ;; '~/'*) d=$HOME/${d#'~/'} ;; esac; ` +
		`cd -- "$d" 2>/dev/null || { printf 'E nodir\n'; exit 0; }; ` +
		`command -v git >/dev/null 2>&1 || { printf 'E nogit\n'; exit 0; }; ` +
		`T=; K=; if command -v timeout >/dev/null 2>&1; then T=timeout; elif command -v gtimeout >/dev/null 2>&1; then T=gtimeout; fi; ` +
		`[ -n "$T" ] && $T -k 1 2 true 2>/dev/null && K='-k 2'; ` +
		`r() { s=$1; shift; if [ -n "$T" ]; then $T $K "$s" "$@"; else "$@"; fi; }; ` +
		`v=$(r 3 git version 2>/dev/null) || { case $? in 124|137|143) printf 'E timeout\n' ;; *) printf 'E nogit\n' ;; esac; exit 0; }; ` +
		`set -- $(printf '%s\n' "$v" | sed -n 's/^git version \([0-9]*\)\.\([0-9]*\).*/\1 \2/p'); ` +
		`[ -n "$2" ] && { [ "$1" -gt 2 ] || { [ "$1" -eq 2 ] && [ "$2" -ge 7 ]; }; } || { printf 'E oldgit\n'; exit 0; }; ` +
		`if [ "$1" -gt 2 ] || { [ "$1" -eq 2 ] && [ "$2" -ge 36 ]; }; then FS=false; Z=1; else FS=; Z=0; fi; ` +
		`q() { r 5 git -c core.fsmonitor=$FS -c core.quotepath=false "$@"; }; ` +
		`top=$(q rev-parse --show-toplevel 2>/dev/null); rc=$?; ` +
		`if [ $rc -ne 0 ]; then ` +
		`case $rc in 124|137|143) printf 'E timeout\n'; exit 0 ;; esac; ` +
		`bare=$(q rev-parse --is-bare-repository 2>/dev/null); ` +
		`[ "$bare" = true ] || { printf 'E norepo\n'; exit 0; }; ` +
		`gd=$(q rev-parse --git-dir 2>/dev/null); ` +
		`top=$(cd -- "${gd:-.}" 2>/dev/null && pwd -P); ` +
		`else top=$(cd -- "$top" 2>/dev/null && pwd -P); fi; ` +
		`if [ "$Z" = 1 ]; then ` +
		`printf 'FMT z\0CUR %s\0DATA\0' "$top"; ` +
		`q worktree list --porcelain -z 2>/dev/null; rc=$?; ` +
		`printf 'RC %d\0' "$rc"; ` +
		`else ` +
		`printf 'FMT line\nCUR %s\nDATA\n' "$top"; ` +
		`q worktree list --porcelain 2>/dev/null; rc=$?; ` +
		`printf '\nRC %d\n' "$rc"; ` +
		`fi; exit 0`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(dir)
}

func isTimeoutExit(rc int) bool {
	return rc == 124 || rc == 137 || rc == 143
}

func shortGitOID(hex string) string {
	if len(hex) < 7 {
		return ""
	}
	allZero := true
	for i := 0; i < len(hex); i++ {
		c := hex[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return ""
		}
		if c != '0' {
			allZero = false
		}
	}
	if allZero {
		return ""
	}
	return strings.ToLower(hex[:7])
}

func isValidGitOID(hex string) bool {
	if len(hex) != 40 && len(hex) != 64 {
		return false
	}
	for i := 0; i < len(hex); i++ {
		c := hex[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func unquoteGitReason(s string) string {
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		if u, err := strconv.Unquote(s); err == nil {
			return u
		}
	}
	return s
}

// parseWorktreePorcelainZ parses raw `git worktree list --porcelain -z` bytes.
func parseWorktreePorcelainZ(raw []byte) (entries []gitWorktreeEntry, skipped int) {
	if len(raw) == 0 {
		return nil, 0
	}
	parts := bytes.Split(raw, []byte{0})
	// Trim trailing empty split element after the final NUL byte.
	if len(parts) > 0 && len(parts[len(parts)-1]) == 0 {
		parts = parts[:len(parts)-1]
	}
	var cur []string
	stanzaIdx := 0
	flush := func() {
		if len(cur) == 0 {
			return
		}
		defer func() {
			cur = nil
			stanzaIdx++
		}()
		first := cur[0]
		if !strings.HasPrefix(first, "worktree ") {
			skipped++
			return
		}
		wtPath := strings.TrimPrefix(first, "worktree ")
		if wtPath == "" {
			skipped++
			return
		}
		e := gitWorktreeEntry{Path: wtPath, Main: stanzaIdx == 0}
		sawHead := false
		for _, rec := range cur[1:] {
			switch {
			case rec == "bare":
				e.Bare = true
			case strings.HasPrefix(rec, "HEAD "):
				hex := strings.TrimPrefix(rec, "HEAD ")
				if isValidGitOID(hex) {
					sawHead = true
					e.Head = shortGitOID(hex)
				}
			case strings.HasPrefix(rec, "branch "):
				e.Branch = strings.TrimPrefix(strings.TrimPrefix(rec, "branch "), "refs/heads/")
			case rec == "detached":
				e.Detached = true
			case rec == "locked":
				e.Locked = true
			case strings.HasPrefix(rec, "locked "):
				e.Locked = true
				e.LockReason = strings.TrimPrefix(rec, "locked ")
			case rec == "prunable":
				e.Prunable = true
			case strings.HasPrefix(rec, "prunable "):
				e.Prunable = true
				e.PrunableReason = strings.TrimPrefix(rec, "prunable ")
			}
		}
		if !e.Bare && !sawHead {
			skipped++
			return
		}
		entries = append(entries, e)
	}
	for _, p := range parts {
		if len(p) == 0 {
			flush()
			continue
		}
		cur = append(cur, string(p))
	}
	flush()
	return entries, skipped
}

// parseWorktreePorcelainLine parses plain `git worktree list --porcelain` text
// (git 2.7..2.35). Stanzas corrupted by embedded newlines in paths or unknown
// attribute lines are skipped and counted in skipped.
func parseWorktreePorcelainLine(raw string) (entries []gitWorktreeEntry, skipped int) {
	if raw == "" {
		return nil, 0
	}
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(raw, "\n")
	var cur []string
	stanzaIdx := 0
	prevBrokenIncomplete := false
	flush := func() {
		if len(cur) == 0 {
			return
		}
		defer func() {
			cur = nil
		}()
		first := cur[0]
		if !strings.HasPrefix(first, "worktree ") {
			if prevBrokenIncomplete {
				// Trailing fragment of a path containing "\n\n", already counted.
				prevBrokenIncomplete = false
				return
			}
			skipped++
			stanzaIdx++
			return
		}
		prevBrokenIncomplete = false
		wtPath := strings.TrimPrefix(first, "worktree ")
		if wtPath == "" || !strings.HasPrefix(wtPath, "/") {
			skipped++
			stanzaIdx++
			return
		}
		e := gitWorktreeEntry{Path: wtPath, Main: stanzaIdx == 0}
		sawHead := false
		invalid := false
		for _, line := range cur[1:] {
			switch {
			case line == "bare":
				e.Bare = true
			case strings.HasPrefix(line, "HEAD "):
				hex := strings.TrimPrefix(line, "HEAD ")
				if !isValidGitOID(hex) {
					invalid = true
				} else {
					sawHead = true
					e.Head = shortGitOID(hex)
				}
			case strings.HasPrefix(line, "branch "):
				e.Branch = strings.TrimPrefix(strings.TrimPrefix(line, "branch "), "refs/heads/")
			case line == "detached":
				e.Detached = true
			case line == "locked":
				e.Locked = true
			case strings.HasPrefix(line, "locked "):
				e.Locked = true
				e.LockReason = unquoteGitReason(strings.TrimPrefix(line, "locked "))
			case line == "prunable":
				e.Prunable = true
			case strings.HasPrefix(line, "prunable "):
				e.Prunable = true
				e.PrunableReason = unquoteGitReason(strings.TrimPrefix(line, "prunable "))
			default:
				invalid = true
			}
			if invalid {
				break
			}
		}
		if invalid || (!e.Bare && !sawHead) {
			skipped++
			if !e.Bare && !sawHead && !invalid {
				prevBrokenIncomplete = true
			}
			stanzaIdx++
			return
		}
		entries = append(entries, e)
		stanzaIdx++
	}
	for _, l := range lines {
		if l == "" {
			flush()
			continue
		}
		cur = append(cur, l)
	}
	flush()
	return entries, skipped
}

// parseGitWorktrees reads gitWorktreesCommand's output.
func parseGitWorktrees(out []byte) gitWorktreesResponse {
	if bytes.HasPrefix(out, []byte("E ")) {
		line := string(out)
		if i := strings.IndexByte(line, '\n'); i >= 0 {
			line = line[:i]
		}
		reason := strings.TrimSpace(strings.TrimPrefix(line, "E "))
		if reason == "" {
			reason = "norepo"
		}
		return gitWorktreesResponse{Reason: reason}
	}
	if bytes.HasPrefix(out, []byte("FMT z\x00")) {
		rest := out[len("FMT z\x00"):]
		curIdx := bytes.IndexByte(rest, 0)
		if curIdx < 0 || !bytes.HasPrefix(rest[:curIdx], []byte("CUR ")) {
			return gitWorktreesResponse{Reason: "norepo"}
		}
		curPath := string(rest[len("CUR "):curIdx])
		rest = rest[curIdx+1:]
		if !bytes.HasPrefix(rest, []byte("DATA\x00")) {
			return gitWorktreesResponse{Reason: "norepo"}
		}
		rest = rest[len("DATA\x00"):]
		// Extract trailing "RC <n>\x00" record.
		trimmed := bytes.TrimSuffix(rest, []byte{0})
		lastNul := bytes.LastIndexByte(trimmed, 0)
		var rcRec []byte
		var body []byte
		if lastNul >= 0 {
			rcRec = trimmed[lastNul+1:]
			body = trimmed[:lastNul+1]
		} else {
			rcRec = trimmed
			body = nil
		}
		if !bytes.HasPrefix(rcRec, []byte("RC ")) {
			return gitWorktreesResponse{Reason: "timeout"}
		}
		rc, err := strconv.Atoi(string(rcRec[len("RC "):]))
		if err != nil {
			return gitWorktreesResponse{Reason: "norepo"}
		}
		if rc != 0 {
			if isTimeoutExit(rc) {
				return gitWorktreesResponse{Reason: "timeout"}
			}
			return gitWorktreesResponse{Reason: "norepo"}
		}
		entries, skipped := parseWorktreePorcelainZ(body)
		return finalizeGitWorktrees(curPath, entries, skipped)
	}
	if bytes.HasPrefix(out, []byte("FMT line\n")) {
		s := strings.ReplaceAll(string(out), "\r\n", "\n")
		rest := strings.TrimPrefix(s, "FMT line\n")
		curNL := strings.IndexByte(rest, '\n')
		if curNL < 0 || !strings.HasPrefix(rest[:curNL], "CUR ") {
			return gitWorktreesResponse{Reason: "norepo"}
		}
		curPath := rest[len("CUR "):curNL]
		rest = rest[curNL+1:]
		if !strings.HasPrefix(rest, "DATA\n") {
			return gitWorktreesResponse{Reason: "norepo"}
		}
		rest = rest[len("DATA\n"):]
		rcMarker := strings.LastIndex(rest, "\nRC ")
		var rcStr, body string
		if rcMarker >= 0 {
			body = rest[:rcMarker]
			rcStr = strings.TrimSpace(rest[rcMarker+len("\nRC "):])
		} else if strings.HasPrefix(rest, "RC ") {
			rcStr = strings.TrimSpace(strings.TrimPrefix(rest, "RC "))
		} else {
			return gitWorktreesResponse{Reason: "timeout"}
		}
		rc, err := strconv.Atoi(rcStr)
		if err != nil {
			return gitWorktreesResponse{Reason: "norepo"}
		}
		if rc != 0 {
			if isTimeoutExit(rc) {
				return gitWorktreesResponse{Reason: "timeout"}
			}
			return gitWorktreesResponse{Reason: "norepo"}
		}
		entries, skipped := parseWorktreePorcelainLine(body)
		return finalizeGitWorktrees(curPath, entries, skipped)
	}
	return gitWorktreesResponse{Reason: "norepo"}
}

func finalizeGitWorktrees(curPath string, entries []gitWorktreeEntry, skipped int) gitWorktreesResponse {
	res := gitWorktreesResponse{
		Repo:      true,
		Worktrees: entries,
		Skipped:   skipped,
	}
	if len(entries) > 0 && entries[0].Main && !entries[0].Bare {
		res.MainPath = entries[0].Path
	}
	if curPath != "" {
		cleanCur := path.Clean(curPath)
		for _, e := range entries {
			if e.Path == curPath {
				res.CurrentPath = e.Path
				break
			}
		}
		if res.CurrentPath == "" {
			for _, e := range entries {
				if path.Clean(e.Path) == cleanCur {
					res.CurrentPath = e.Path
					break
				}
			}
		}
	}
	return res
}

func normalizeWorktreeCacheDir(dir string) string {
	if dir == "~/" {
		return "~"
	}
	return dir
}

func parseGitWorktreesDir(r *http.Request) (string, bool) {
	rawDir := strings.TrimSpace(r.URL.Query().Get("dir"))
	if rawDir == "" {
		return "~", true
	}
	return agentDir(rawDir)
}

func (s *Server) listGitWorktrees(ctx context.Context, cacheKey, dir string, getClient func(context.Context) (*ssh.Client, func(), error)) ([]byte, error) {
	return s.gitCalls.do(ctx, cacheKey, gitWorktreesTTL, func(ctx context.Context) ([]byte, error) {
		client, release, err := getClient(ctx)
		if err != nil {
			return nil, err
		}
		if release != nil {
			defer release()
		}
		res, err := sshx.Exec(ctx, client, gitWorktreesCommand(dir), gitWorktreesOutMax, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
		if err != nil {
			return nil, err
		}
		parsed := parseGitWorktrees(res.Out)
		if parsed.Reason == "timeout" {
			return nil, errGitTimeout
		}
		parsed.Dir = dir
		return json.Marshal(parsed)
	})
}

func writeGitWorktreesResult(w http.ResponseWriter, r *http.Request, dir string, v []byte, err error) {
	switch {
	case errors.Is(err, errGitTimeout):
		writeJSON(w, http.StatusOK, gitWorktreesResponse{Reason: "timeout", Dir: dir})
	case errors.Is(err, sshx.ErrBusy):
		writeSSHChannelsBusy(w)
	case err != nil:
		writeError(w, http.StatusBadGateway, "host_error", "the host did not say")
	default:
		writeJSONBytes(w, r, http.StatusOK, v)
	}
}

// GET /api/sessions/{id}/git/worktrees?dir=<dir>
// Permissions match GET /api/sessions/{id}/files (runningSession).
func (s *Server) apiGitWorktrees(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.runningSession(w, r)
	if !ok {
		return
	}
	dir, ok := parseGitWorktreesDir(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "bad_folder", "a folder's full path (or one under ~/) is required")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), gitWorktreesWaitTime)
	defer cancel()
	w.Header().Set("Cache-Control", "no-store")
	key := fmt.Sprintf("wt\x00%d\x00%d\x00%s", sess.OwnerID, sess.HostID, normalizeWorktreeCacheDir(dir))
	v, err := s.listGitWorktrees(ctx, key, dir, func(context.Context) (*ssh.Client, func(), error) {
		return sess.Client(), nil, nil
	})
	writeGitWorktreesResult(w, r, dir, v, err)
}

type hostConnError struct {
	err error
}

func (e *hostConnError) Error() string { return e.err.Error() }
func (e *hostConnError) Unwrap() error { return e.err }

// GET /api/hosts/{id}/git/worktrees?dir=<dir>
// Lists git worktrees on a host even when no terminal session is open, using
// the shared host SSH connection pool (hostSSHConn) and the same reviewed
// git worktree command as apiGitWorktrees.
func (s *Server) apiHostGitWorktrees(w http.ResponseWriter, r *http.Request) {
	h, ok := s.ownedHost(w, r)
	if !ok {
		return
	}
	dir, ok := parseGitWorktreesDir(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "bad_folder", "a folder's full path (or one under ~/) is required")
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	st, ok := s.fwd.startStream(fwdUse{
		userID:    h.OwnerID,
		loginHash: loginHash(r),
		ownerID:   h.OwnerID,
		hostID:    h.ID,
	}, cancel)
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "busy", "too many connections are open; try again in a moment")
		return
	}
	defer s.fwd.endStream(st)

	wctx, cancelWait := context.WithTimeout(ctx, gitWorktreesWaitTime)
	defer cancelWait()
	w.Header().Set("Cache-Control", "no-store")
	key := fmt.Sprintf("hwt\x00%d\x00%d\x00%d\x00%s", h.OwnerID, h.ID, h.ConnVersion, normalizeWorktreeCacheDir(dir))
	v, err := s.listGitWorktrees(wctx, key, dir, func(gctx context.Context) (*ssh.Client, func(), error) {
		fc, err := s.hostSSHConn(gctx, h.OwnerID, h.ID, false)
		if err != nil {
			return nil, nil, &hostConnError{err: err}
		}
		return fc.client, func() { s.fwd.release(fc) }, nil
	})
	var connErr *hostConnError
	switch {
	case errors.As(err, &connErr):
		s.writeHostConnectError(w, r, h, connErr.err)
	case err != nil && errors.Is(ctx.Err(), context.Canceled) && r.Context().Err() == nil:
		s.writeHostConnectError(w, r, h, errFwdRevoked)
	default:
		writeGitWorktreesResult(w, r, dir, v, err)
	}
}
