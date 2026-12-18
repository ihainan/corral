package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/devinhook"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
)

const devinHookFile = "~/.config/devin/config.json"

// devinHookRead inspects the remote OS user's ~/.config/devin/config.json,
// sha256 tool availability, and installed `devin --version` strictly read-only.
const devinHookRead = `f="$HOME/.config/devin/config.json"
if [ -L "$f" ]; then echo kind=link
elif [ ! -e "$f" ]; then echo kind=none
elif [ -f "$f" ]; then echo kind=file; echo "links=$(ls -ldn "$f" | awk '{print $2}')"; printf 'config='; base64 < "$f" | tr -d '\n'; echo
else echo kind=other; fi
if command -v sha256sum >/dev/null 2>&1 || command -v shasum >/dev/null 2>&1; then echo sum=1; fi
PATH="$HOME/.local/bin:$HOME/bin:$HOME/.cargo/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"
if command -v devin >/dev/null 2>&1; then
  to=""; command -v timeout >/dev/null 2>&1 && to="timeout 5"
  if dv=$($to devin --version </dev/null 2>/dev/null); then
    dv=$(printf '%s\n' "$dv" | head -n 1 | tr -d '\r')
    [ -n "$dv" ] && printf 'devin_version=%s\n' "$dv"
  fi
fi
true`

// devinHookWrite atomically updates ~/.config/devin/config.json under a host-side
// lock directory, verifying the prior sha256 ($1: hex or "none"), writing the
// new content from stdin to a 0600 same-directory temp file, verifying the new
// sha256 ($2), keeping a .corral-bak backup, and renaming atomically.
// Exit codes: 3=changed concurrently, 4=unsafe file type/symlink/hardlink, 5=write error, 6=lock busy.
const devinHookWrite = `set -u
d="$HOME/.config/devin"; f="$d/config.json"; b="$f.corral-bak"; lk="$d/.config.json.corral-lock"; was="$1"; new="$2"
sum() { { sha256sum "$1" 2>/dev/null || shasum -a 256 "$1" 2>/dev/null; } | cut -c1-64; }
if [ -L "$f" ]; then exit 4; fi
if [ -e "$f" ]; then
  [ -f "$f" ] || exit 4
  [ "$(ls -ldn "$f" | awk '{print $2}')" = 1 ] || exit 4
fi
if [ ! -d "$d" ]; then mkdir -p "$d" && chmod 700 "$d" || exit 5; fi
tmp=""; tb=""; held=""
trap 'rm -f "$tmp" "$tb"; [ -n "$held" ] && [ "$(cat "$lk/pid" 2>/dev/null)" = "$$" ] && rm -rf "$lk"' EXIT
take() { mkdir "$lk" 2>/dev/null && echo $$ > "$lk/pid"; }
old() { [ -n "$(find "$1" -maxdepth 0 -mmin +1 2>/dev/null)" ]; }
if ! take; then
  rc="$lk.reclaim"
  if ! mkdir "$rc" 2>/dev/null; then
    old "$rc" && rmdir "$rc" 2>/dev/null
    exit 6
  fi
  p=$(cat "$lk/pid" 2>/dev/null)
  ok=1
  if old "$lk" && { [ -z "$p" ] || ! kill -0 "$p" 2>/dev/null; }; then
    rm -rf "$lk" && take && ok=0
  fi
  rmdir "$rc" 2>/dev/null
  [ "$ok" = 0 ] || exit 6
fi
held=1
umask 077
tmp=$(mktemp "$d/.config.json.corral.XXXXXX") || exit 5
chmod 600 "$tmp" || exit 5
cat > "$tmp" || exit 5
[ -n "$new" ] && [ "$(sum "$tmp")" = "$new" ] || exit 5
if [ "$was" = none ]; then
  [ -e "$f" ] && exit 3
else
  [ -f "$f" ] && [ ! -L "$f" ] && [ "$(sum "$f")" = "$was" ] || exit 3
fi
if [ -L "$b" ]; then rm -f "$b" || exit 5
elif [ -e "$b" ] && [ ! -f "$b" ]; then exit 4; fi
if [ -e "$f" ]; then
  tb=$(mktemp "$d/.config.json.corral-bak.XXXXXX") || exit 5
  chmod 600 "$tb" || exit 5
  cp "$f" "$tb" || exit 5
  mv -f "$tb" "$b" || exit 5
  tb=""
fi
mv -f "$tmp" "$f" || exit 5
tmp=""
echo done`

type devinHookFileRead struct {
	kind         string
	links        string
	sum          bool
	config       []byte
	devinVersion string
}

type devinHookInfo struct {
	Enabled                 bool                    `json:"enabled"`
	State                   devinhook.State         `json:"state"`
	Cannot                  string                  `json:"cannot,omitempty"`
	ParseError              string                  `json:"parse_error,omitempty"`
	File                    string                  `json:"file"`
	OSUser                  string                  `json:"os_user,omitempty"`
	Seen                    string                  `json:"seen"`
	Snippet                 string                  `json:"snippet,omitempty"`
	CorraldSupported        bool                    `json:"corrald_supported"`
	BinPath                 string                  `json:"bin_path,omitempty"`
	DevinVersion            string                  `json:"devin_version,omitempty"`
	VersionWhitelisted      bool                    `json:"version_whitelisted"`
	AdmissionAllowed        bool                    `json:"admission_allowed"`
	AdmissionReason         string                  `json:"admission_reason,omitempty"`
	AllowPermitted          bool                    `json:"allow_permitted"`
	Capabilities            devinhook.CapabilitySet `json:"capabilities"`
	HasOrcaHook             bool                    `json:"has_orca_hook"`
	HasOtherPermissionHooks bool                    `json:"has_other_permission_hooks"`
	CircuitBroken           bool                    `json:"circuit_broken"`
	CircuitReason           string                  `json:"circuit_reason,omitempty"`
}

type devinHooks struct {
	mu   sync.Mutex
	busy map[[2]int64]bool
}

func (d *devinHooks) take(key [2]int64) (func(), bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.busy[key] {
		return nil, false
	}
	if d.busy == nil {
		d.busy = make(map[[2]int64]bool)
	}
	d.busy[key] = true
	var once sync.Once
	return func() {
		once.Do(func() {
			d.mu.Lock()
			delete(d.busy, key)
			d.mu.Unlock()
		})
	}, true
}

func parseDevinHookRead(out []byte) *devinHookFileRead {
	f := &devinHookFileRead{}
	for _, line := range strings.Split(string(out), "\n") {
		k, v, _ := strings.Cut(strings.TrimRight(line, "\r"), "=")
		switch k {
		case "kind":
			f.kind = v
		case "links":
			f.links = v
		case "sum":
			f.sum = v == "1"
		case "config":
			if dec, err := base64.StdEncoding.DecodeString(strings.TrimSpace(v)); err == nil {
				f.config = dec
			}
		case "devin_version":
			f.devinVersion = devinhook.ParseVersion(v)
		}
	}
	return f
}

func readDevinHookFile(ctx context.Context, c *ssh.Client) (*devinHookFileRead, error) {
	res, err := sshx.Exec(ctx, c, devinHookRead, 4<<20, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
	if err != nil {
		return nil, err
	}
	return parseDevinHookRead(res.Out), nil
}

func writeDevinHookFile(ctx context.Context, c *ssh.Client, wasSHA, newSHA string, body []byte) (int, []byte, error) {
	cmd := "sh -c " + sshx.QuoteShell(devinHookWrite) + " corral " + sshx.QuoteShell(wasSHA) + " " + sshx.QuoteShell(newSHA)
	res, err := sshx.Exec(ctx, c, cmd, 4096, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second, Stdin: bytes.NewReader(body)})
	exitCode := 0
	var ee *sshx.ExitError
	if errors.As(err, &ee) {
		exitCode = ee.Status
	}
	return exitCode, res.Out, err
}

func sha256HexBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func (s *Server) buildDevinHookInfo(ctx context.Context, h *store.Host, fr *devinHookFileRead) devinHookInfo {
	info := devinHookInfo{
		State:  devinhook.StateOff,
		File:   devinHookFile,
		OSUser: h.Username,
		Seen:   "none",
	}
	if s.corrald != nil {
		if tgt, ok := s.corrald.PermissionHookTargetForHost(h.OwnerID, h.ID); ok && tgt.SupportsDevin {
			info.CorraldSupported = true
			info.BinPath = tgt.BinPath
		}
	}
	snippetBin := info.BinPath
	if snippetBin == "" {
		snippetBin = "/home/" + safeSnippetUser(h.Username) + "/.local/lib/corral/corrald"
	}
	if snip, err := devinhook.Snippet(snippetBin); err == nil {
		info.Snippet = snip
	}

	var persisted store.HostDevinApprovalState
	if s.store != nil {
		if st, ok, err := s.store.GetHostDevinApprovalState(ctx, h.OwnerID, h.ID); err == nil && ok {
			persisted = st
		}
	}
	info.Enabled = persisted.Enabled
	info.CircuitBroken = persisted.CircuitBroken
	info.CircuitReason = persisted.CircuitReason
	info.DevinVersion = persisted.DevinVersion
	info.HasOtherPermissionHooks = persisted.OtherHooksDetected

	if fr != nil {
		if fr.devinVersion != "" {
			info.DevinVersion = fr.devinVersion
		}
		switch fr.kind {
		case "link":
			info.Cannot = "link"
		case "other":
			info.Cannot = "not_file"
		case "file":
			if fr.links != "" && fr.links != "1" {
				info.Cannot = "hard_link"
			}
			info.Seen = sha256HexBytes(fr.config)
		case "none", "":
			info.Seen = "none"
		}
		if info.Cannot == "" && !fr.sum {
			info.Cannot = "no_sum"
		}
		if info.Cannot == "" || info.Cannot == "no_sum" {
			insp := devinhook.Inspect(fr.config)
			info.State = insp.State
			info.HasOrcaHook = insp.HasOrcaHook
			info.HasOtherPermissionHooks = insp.HasOtherPermissionHooks
			if insp.State == devinhook.StateInvalid {
				info.Cannot = "invalid"
				info.ParseError = insp.ParseError
			}
		}
	} else if persisted.HookInstalled {
		info.State = devinhook.StateOn
	}

	var disabledCaps map[string]bool
	if s.store != nil && info.DevinVersion != "" {
		disabledCaps, _ = s.store.ListDisabledDevinCapabilities(ctx, info.DevinVersion)
	}
	adm := devinhook.EvaluateAdmission(devinhook.AdmissionInput{
		HostEnabled:      info.Enabled,
		HookInstalled:    info.State == devinhook.StateOn,
		CorraldSupported: info.CorraldSupported,
		DevinVersion:     info.DevinVersion,
		DisabledCaps:     disabledCaps,
		OtherPermHooks:   info.HasOtherPermissionHooks,
		CircuitBroken:    info.CircuitBroken,
		AcceptanceOpen:   s.devinApprovalAcceptanceOpen(),
	})
	info.VersionWhitelisted = adm.Whitelisted
	info.AdmissionAllowed = adm.Allowed
	info.AdmissionReason = adm.Reason
	info.AllowPermitted = adm.AllowPermitted
	info.Capabilities = adm.Capabilities
	return info
}

func safeSnippetUser(u string) string {
	u = strings.TrimSpace(u)
	if u == "" {
		return "dev"
	}
	for i := 0; i < len(u); i++ {
		c := u[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.') {
			return "dev"
		}
	}
	return u
}

// GET /api/hosts/{id}/devin-hook
func (s *Server) apiGetDevinHook(w http.ResponseWriter, r *http.Request) {
	h, ok := s.ownedHost(w, r)
	if !ok {
		return
	}
	var fr *devinHookFileRead
	if c := s.askHookClient(h); c != nil {
		rctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		got, err := readDevinHookFile(rctx, c)
		cancel()
		if err == nil {
			fr = got
			// Persist refreshed version & hook detection when readable.
			if s.store != nil {
				st, _, _ := s.store.GetHostDevinApprovalState(r.Context(), h.OwnerID, h.ID)
				insp := devinhook.Inspect(got.config)
				st.OwnerID = h.OwnerID
				st.HostID = h.ID
				st.HookInstalled = insp.State == devinhook.StateOn
				if got.devinVersion != "" {
					st.DevinVersion = got.devinVersion
				}
				if insp.State != devinhook.StateInvalid {
					st.OtherHooksDetected = insp.HasOtherPermissionHooks
				}
				_ = s.store.UpsertHostDevinApprovalState(r.Context(), st)
				s.syncHostDevinPolicy(r.Context(), h.OwnerID, h.ID, "")
			}
		}
	}
	info := s.buildDevinHookInfo(r.Context(), h, fr)
	writeJSON(w, http.StatusOK, info)
}

type setDevinHookBody struct {
	On           *bool  `json:"on,omitempty"`
	Confirmed    bool   `json:"confirmed,omitempty"`
	Seen         string `json:"seen,omitempty"`
	ResetBreaker bool   `json:"reset_breaker,omitempty"`
}

// POST /api/hosts/{id}/devin-hook
// Installs or uninstalls Corral's Devin approval hook in ~/.config/devin/config.json
// after explicit user consent (v4 二.6.3), re-reading and merging immediately
// before atomic write so concurrent user/Orca edits are preserved.
func (s *Server) apiSetDevinHook(w http.ResponseWriter, r *http.Request) {
	h, ok := s.ownedHost(w, r)
	if !ok {
		return
	}
	var b setDevinHookBody
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}

	if b.ResetBreaker {
		if s.store != nil {
			st, _, err := s.store.GetHostDevinApprovalState(r.Context(), h.OwnerID, h.ID)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "store_error", "failed to read host state")
				return
			}
			st.OwnerID = h.OwnerID
			st.HostID = h.ID
			st.CircuitBroken = false
			st.CircuitReason = ""
			st.CircuitAt = 0
			if err := s.store.UpsertHostDevinApprovalState(r.Context(), st); err != nil {
				writeError(w, http.StatusInternalServerError, "store_error", "failed to update host state")
				return
			}
			s.syncHostDevinPolicy(r.Context(), h.OwnerID, h.ID, "reset_breaker")
		}
		s.audit(r, "host.devin_hook_reset_breaker", h.Name, map[string]any{"host_id": h.ID})
		writeJSON(w, http.StatusOK, s.buildDevinHookInfo(r.Context(), h, nil))
		return
	}

	if b.On == nil {
		writeError(w, http.StatusBadRequest, "bad_request", "on is required")
		return
	}
	wantOn := *b.On
	if wantOn && !b.Confirmed {
		writeError(w, http.StatusBadRequest, "consent_required", "explicit user confirmation is required before modifying ~/.config/devin/config.json")
		return
	}

	key := [2]int64{h.OwnerID, h.ID}
	release, ok := s.devinHooks.take(key)
	if !ok {
		writeError(w, http.StatusConflict, "busy", "another Devin hook change is already in progress on this host")
		return
	}
	defer release()

	c := s.askHookClient(h)
	if c == nil {
		writeError(w, http.StatusConflict, "no_connection", "open a terminal session on this host before modifying ~/.config/devin/config.json")
		return
	}

	var binPath string
	if wantOn {
		if s.corrald == nil {
			writeError(w, http.StatusConflict, "corrald_required", "install and start corrald on this host first")
			return
		}
		tgt, tok := s.corrald.PermissionHookTargetForHost(h.OwnerID, h.ID)
		if !tok || !tgt.SupportsDevin || tgt.BinPath == "" {
			writeError(w, http.StatusConflict, "corrald_required", "corrald with Devin approval support must be running on this host")
			return
		}
		binPath = tgt.BinPath
	}

	// Re-read & merge with bounded retry on concurrent modification (up to 2 attempts)
	// so user and Orca entries added right before installation are preserved (v4 二.6.3).
	var finalRead *devinHookFileRead
	for attempt := 0; attempt < 2; attempt++ {
		rctx, rcancel := context.WithTimeout(r.Context(), 10*time.Second)
		fr, err := readDevinHookFile(rctx, c)
		rcancel()
		if err != nil {
			if errors.Is(err, sshx.ErrBusy) {
				writeSSHChannelsBusy(w)
				return
			}
			writeError(w, http.StatusBadGateway, "read_failed", "failed to read ~/.config/devin/config.json")
			return
		}
		infoBefore := s.buildDevinHookInfo(r.Context(), h, fr)
		if infoBefore.Cannot != "" {
			code := "cannot"
			if infoBefore.Cannot == "invalid" {
				code = "invalid_config"
			}
			writeErrorExtra(w, http.StatusUnprocessableEntity, code, "cannot modify ~/.config/devin/config.json", map[string]any{
				"cannot":      infoBefore.Cannot,
				"parse_error": infoBefore.ParseError,
				"info":        infoBefore,
			})
			return
		}

		var (
			nextBytes []byte
			changed   bool
			mergeErr  error
		)
		if wantOn {
			nextBytes, changed, mergeErr = devinhook.Install(fr.config, binPath)
		} else {
			nextBytes, changed, mergeErr = devinhook.Uninstall(fr.config)
		}
		if mergeErr != nil {
			writeErrorExtra(w, http.StatusUnprocessableEntity, "invalid_config", mergeErr.Error(), map[string]any{
				"cannot":      "invalid",
				"parse_error": mergeErr.Error(),
				"info":        infoBefore,
			})
			return
		}

		if changed {
			wasSHA := infoBefore.Seen
			newSHA := sha256HexBytes(nextBytes)
			wctx, wcancel := context.WithTimeout(r.Context(), 15*time.Second)
			exitCode, out, werr := writeDevinHookFile(wctx, c, wasSHA, newSHA, nextBytes)
			wcancel()
			if errors.Is(werr, sshx.ErrBusy) {
				writeSSHChannelsBusy(w)
				return
			}
			if exitCode == 3 && attempt == 0 {
				// File changed between read and write: re-read and re-merge latest user/Orca edits!
				continue
			}
			if exitCode == 6 {
				writeError(w, http.StatusConflict, "busy", "remote config lock is busy; try again")
				return
			}
			if exitCode == 4 {
				writeError(w, http.StatusUnprocessableEntity, "cannot", "refusing to overwrite symlink or non-regular file")
				return
			}
			if werr != nil || exitCode != 0 || !strings.Contains(string(out), "done") {
				writeError(w, http.StatusBadGateway, "write_failed", "failed to write ~/.config/devin/config.json")
				return
			}
		}

		// Read back the live file to confirm final state.
		vctx, vcancel := context.WithTimeout(r.Context(), 10*time.Second)
		after, aerr := readDevinHookFile(vctx, c)
		vcancel()
		if aerr == nil {
			finalRead = after
		} else {
			finalRead = fr
		}
		break
	}

	if s.store != nil {
		st, _, _ := s.store.GetHostDevinApprovalState(r.Context(), h.OwnerID, h.ID)
		insp := devinhook.Inspect(nil)
		if finalRead != nil {
			insp = devinhook.Inspect(finalRead.config)
			if finalRead.devinVersion != "" {
				st.DevinVersion = finalRead.devinVersion
			}
		}
		st.OwnerID = h.OwnerID
		st.HostID = h.ID
		st.Enabled = wantOn && insp.State == devinhook.StateOn
		st.HookInstalled = insp.State == devinhook.StateOn
		st.OtherHooksDetected = insp.HasOtherPermissionHooks
		_ = s.store.UpsertHostDevinApprovalState(r.Context(), st)
		revokeReason := ""
		if !wantOn {
			revokeReason = "host_disabled"
		}
		s.syncHostDevinPolicy(r.Context(), h.OwnerID, h.ID, revokeReason)
	}

	action := "host.devin_hook_uninstall"
	if wantOn {
		action = "host.devin_hook_install"
	}
	s.audit(r, action, h.Name, map[string]any{"host_id": h.ID, "file": devinHookFile})
	writeJSON(w, http.StatusOK, s.buildDevinHookInfo(r.Context(), h, finalRead))
}

// bestEffortUninstallDevinHook removes Corral's Devin hook entry when a host
// removes corrald while an SSH connection is already available. It re-reads
// and merges the file safely, never failing host deletion if the file is
// missing, invalid, or locked.
func (s *Server) bestEffortUninstallDevinHook(ctx context.Context, ownerID, hostID int64, c *ssh.Client) {
	if c == nil {
		return
	}
	key := [2]int64{ownerID, hostID}
	release, ok := s.devinHooks.take(key)
	if !ok {
		return
	}
	defer release()

	rctx, rcancel := context.WithTimeout(ctx, 8*time.Second)
	fr, err := readDevinHookFile(rctx, c)
	rcancel()
	if err != nil || fr == nil || fr.kind != "file" {
		return
	}
	nextBytes, changed, err := devinhook.Uninstall(fr.config)
	if err != nil || !changed {
		return
	}
	wasSHA := sha256HexBytes(fr.config)
	newSHA := sha256HexBytes(nextBytes)
	wctx, wcancel := context.WithTimeout(ctx, 10*time.Second)
	_, _, _ = writeDevinHookFile(wctx, c, wasSHA, newSHA, nextBytes)
	wcancel()
}
