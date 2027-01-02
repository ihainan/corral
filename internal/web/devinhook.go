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
// sha256 tool availability, and the exact `devin` binary resolved under the
// SAME login-shell + supplemented PATH rules used when launching Devin (Round 3 §2).
var devinHookRead = `f="$HOME/.config/devin/config.json"
if [ -L "$f" ]; then echo kind=link
elif [ ! -e "$f" ]; then echo kind=none
elif [ -f "$f" ]; then echo kind=file; echo "links=$(ls -ldn "$f" | awk '{print $2}')"; printf 'config='; base64 < "$f" | tr -d '\n'; echo
else echo kind=other; fi
if command -v sha256sum >/dev/null 2>&1 || command -v shasum >/dev/null 2>&1; then echo sum=1; fi
` + agentSupplementPathBody + `
export PATH
_dbin=$(command -v devin 2>/dev/null || true)
if [ -n "$_dbin" ]; then
  case "$_dbin" in
    /*) ;;
    *) _dbin="" ;;
  esac
fi
if [ -n "$_dbin" ] && [ -x "$_dbin" ]; then
  printf 'devin_bin=%s\n' "$_dbin"
  to=""; command -v timeout >/dev/null 2>&1 && to="timeout 5"
  if dv=$($to "$_dbin" --version </dev/null 2>/dev/null); then
    dv=$(printf '%s\n' "$dv" | head -n 1 | tr -d '\r')
    [ -n "$dv" ] && printf 'devin_version=%s\n' "$dv"
  fi
fi
true`

// devinHookWrite atomically updates ~/.config/devin/config.json under a host-side
// lock directory, verifying the prior sha256 ($1: hex or "none"), writing the
// new content from stdin to a 0600 same-directory temp file, verifying the new
// sha256 ($2), keeping a .corral-bak backup, re-checking dev:inode + nlink + sha256
// immediately before swap (and using atomic ln for new files so concurrent creation
// is never clobbered, P2-01).
// Exit codes: 3=changed concurrently, 4=unsafe file type/symlink/hardlink, 5=write error, 6=lock busy.
const devinHookWrite = `set -u
d="$HOME/.config/devin"; f="$d/config.json"; b="$f.corral-bak"; lk="$d/.config.json.corral-lock"; was="$1"; new="$2"
sum() { { sha256sum "$1" 2>/dev/null || shasum -a 256 "$1" 2>/dev/null; } | cut -c1-64; }
idof() { stat -c '%d:%i' "$1" 2>/dev/null || stat -f '%d:%i' "$1" 2>/dev/null || echo ""; }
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
  ln "$tmp" "$f" 2>/dev/null || { [ -e "$f" ] && exit 3; exit 5; }
  rm -f "$tmp"
  tmp=""
  echo done
  exit 0
fi
[ -f "$f" ] && [ ! -L "$f" ] && [ "$(ls -ldn "$f" | awk '{print $2}')" = 1 ] || exit 4
[ "$(sum "$f")" = "$was" ] || exit 3
orig_id=$(idof "$f")
if [ -L "$b" ]; then rm -f "$b" || exit 5
elif [ -e "$b" ] && [ ! -f "$b" ]; then exit 4; fi
tb=$(mktemp "$d/.config.json.corral-bak.XXXXXX") || exit 5
chmod 600 "$tb" || exit 5
cp "$f" "$tb" || exit 5
mv -f "$tb" "$b" || exit 5
tb=""
# Second CAS check immediately before atomic rename (P2-01).
[ -f "$f" ] && [ ! -L "$f" ] && [ "$(ls -ldn "$f" | awk '{print $2}')" = 1 ] || exit 4
[ -z "$orig_id" ] || [ "$(idof "$f")" = "$orig_id" ] || exit 3
[ "$(sum "$f")" = "$was" ] || exit 3
mv -f "$tmp" "$f" || exit 5
tmp=""
echo done`

type devinHookFileRead struct {
	kind         string
	links        string
	sum          bool
	config       []byte
	devinVersion string
	devinBin     string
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
	CircuitGen              int64                   `json:"circuit_gen,omitempty"`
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
		case "devin_bin":
			if clean, err := devinhook.ValidateBinPath(v); err == nil {
				f.devinBin = clean
			}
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
	if mgr := s.CorraldManager(); mgr != nil {
		if tgt, ok := mgr.PermissionHookTargetForHost(h.OwnerID, h.ID); ok && tgt.SupportsDevin {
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
	info.CircuitGen = persisted.CircuitGen
	info.DevinVersion = persisted.DevinVersion
	info.HasOtherPermissionHooks = persisted.OtherHooksDetected

	if fr != nil {
		// Always reflect live detected version (clearing stale cached version on failure, P1-02).
		info.DevinVersion = fr.devinVersion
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
			insp := devinhook.InspectFile(fr.config, fr.kind == "file")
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
	capQueryFailed := false
	if s.store != nil && info.DevinVersion != "" {
		var derr error
		disabledCaps, derr = s.store.ListDisabledDevinCapabilities(ctx, info.DevinVersion)
		if derr != nil {
			// P1-15: fail closed when capability overrides cannot be read.
			capQueryFailed = true
		}
	}
	adm := devinhook.EvaluateAdmission(devinhook.AdmissionInput{
		HostEnabled:      info.Enabled,
		HookInstalled:    info.State == devinhook.StateOn,
		CorraldSupported: info.CorraldSupported,
		DevinVersion:     info.DevinVersion,
		DisabledCaps:     disabledCaps,
		OtherPermHooks:   info.HasOtherPermissionHooks,
		CircuitBroken:    info.CircuitBroken || capQueryFailed,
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
			// P1-02 & P1-08: Persist ONLY probe columns (never touch enabled or circuit_broken!).
			if s.store != nil {
				insp := devinhook.InspectFile(got.config, got.kind == "file")
				hookInstalled := insp.State == devinhook.StateOn
				otherHooks := insp.HasOtherPermissionHooks
				if insp.State == devinhook.StateInvalid {
					otherHooks = true
				}
				_ = s.store.UpdateHostDevinProbeState(r.Context(), h.OwnerID, h.ID, got.devinVersion, hookInstalled, otherHooks)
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
	ExpectedGen  int64  `json:"expected_gen,omitempty"`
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
		// Round 3 §6: Resetting a tripped circuit breaker MUST carry an explicit
		// positive expected_gen; zero/missing expected_gen is rejected (never unconditional).
		if b.ExpectedGen <= 0 {
			writeErrorExtra(w, http.StatusBadRequest, "expected_gen_required", "expected_gen is required to reset the circuit breaker", map[string]any{
				"info": s.buildDevinHookInfo(r.Context(), h, nil),
			})
			return
		}
		if s.store != nil {
			resetOK, curGen, err := s.store.ResetHostDevinCircuitBreaker(r.Context(), h.OwnerID, h.ID, b.ExpectedGen)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "store_error", "failed to update host state")
				return
			}
			if !resetOK {
				writeErrorExtra(w, http.StatusConflict, "circuit_gen_mismatch", "a newer circuit break occurred; refresh before resetting", map[string]any{
					"circuit_gen": curGen,
					"info":        s.buildDevinHookInfo(r.Context(), h, nil),
				})
				return
			}
			s.syncHostDevinPolicy(r.Context(), h.OwnerID, h.ID, "reset_breaker")
		}
		s.audit(r, "host.devin_hook_reset_breaker", h.Name, map[string]any{"host_id": h.ID, "expected_gen": b.ExpectedGen})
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

	// Round 3 §5: When turning OFF one host record on a remote account shared with
	// other still-enabled host records on the same corrald connection, only disable
	// this host record's DB flag & scope policy — do NOT uninstall the shared
	// ~/.config/devin/config.json hook out from under sibling enabled records.
	if !wantOn && s.hasOtherEnabledSharedDevinHost(r.Context(), h.OwnerID, h.ID) {
		if s.store != nil {
			st, _, _ := s.store.GetHostDevinApprovalState(r.Context(), h.OwnerID, h.ID)
			if err := s.store.SetHostDevinEnabled(
				r.Context(), h.OwnerID, h.ID,
				false,
				st.HookInstalled,
				st.OtherHooksDetected,
				st.DevinVersion,
			); err != nil {
				writeError(w, http.StatusInternalServerError, "store_error", "failed to save host Devin approval state")
				return
			}
			s.syncHostDevinPolicy(r.Context(), h.OwnerID, h.ID, "host_disabled")
		}
		s.audit(r, "host.devin_hook_disable_scoped", h.Name, map[string]any{"host_id": h.ID, "shared_hook_kept": true})
		writeJSON(w, http.StatusOK, s.buildDevinHookInfo(r.Context(), h, nil))
		return
	}

	c := s.askHookClient(h)
	if c == nil {
		writeError(w, http.StatusConflict, "no_connection", "open a terminal session on this host before modifying ~/.config/devin/config.json")
		return
	}

	var binPath string
	if wantOn {
		mgr := s.CorraldManager()
		if mgr == nil {
			writeError(w, http.StatusConflict, "corrald_required", "install and start corrald on this host first")
			return
		}
		tgt, tok := mgr.PermissionHookTargetForHost(h.OwnerID, h.ID)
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
			nextBytes, changed, mergeErr = devinhook.InstallFile(fr.config, fr.kind == "file", binPath)
		} else {
			nextBytes, changed, mergeErr = devinhook.UninstallFile(fr.config, fr.kind == "file")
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
			if exitCode == 3 {
				writeError(w, http.StatusConflict, "concurrent_modification", "config.json changed concurrently; please retry")
				return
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

		// P2-02: Read back the live file and verify the target state before updating DB or returning 200.
		vctx, vcancel := context.WithTimeout(r.Context(), 10*time.Second)
		after, aerr := readDevinHookFile(vctx, c)
		vcancel()
		if aerr != nil || after == nil {
			writeError(w, http.StatusBadGateway, "verify_failed", "wrote ~/.config/devin/config.json but could not verify the resulting file; refresh to check")
			return
		}
		finalRead = after
		break
	}

	insp := devinhook.InspectFile(finalRead.config, finalRead.kind == "file")
	if wantOn && insp.State != devinhook.StateOn {
		writeErrorExtra(w, http.StatusBadGateway, "verify_failed", "Devin hook was not active after writing config.json", map[string]any{
			"info": s.buildDevinHookInfo(r.Context(), h, finalRead),
		})
		return
	}
	if !wantOn && insp.State != devinhook.StateOff {
		writeErrorExtra(w, http.StatusBadGateway, "verify_failed", "Devin hook remained present after uninstall", map[string]any{
			"info": s.buildDevinHookInfo(r.Context(), h, finalRead),
		})
		return
	}

	if s.store != nil {
		// P1-08: Column-specific update preserves circuit_broken / circuit_gen.
		if err := s.store.SetHostDevinEnabled(
			r.Context(), h.OwnerID, h.ID,
			wantOn && insp.State == devinhook.StateOn,
			insp.State == devinhook.StateOn,
			insp.HasOtherPermissionHooks,
			finalRead.devinVersion,
		); err != nil {
			writeError(w, http.StatusInternalServerError, "store_error", "failed to save host Devin approval state")
			return
		}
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

// hasOtherEnabledSharedDevinHost reports whether any other host record sharing
// the same corrald connection as (ownerID, hostID) still has Devin approval
// enabled in the database (Round 3 §5).
func (s *Server) hasOtherEnabledSharedDevinHost(ctx context.Context, ownerID, hostID int64) bool {
	mgr := s.CorraldManager()
	if s == nil || s.store == nil || mgr == nil || ownerID <= 0 || hostID <= 0 {
		return false
	}
	for _, ref := range mgr.SharedHostRefsForHost(ownerID, hostID) {
		if ref.UserID == ownerID && ref.HostID == hostID {
			continue
		}
		st, ok, err := s.store.GetHostDevinApprovalState(ctx, ref.UserID, ref.HostID)
		if err == nil && ok && st.Enabled {
			return true
		}
	}
	return false
}

// probeLiveDevinForLaunch performs a live read-only check of the exact `devin`
// binary resolved under the launch PATH and `~/.config/devin/config.json` right
// before launching Devin (P1-02, Round 3 §2).
// Updates only probe columns (clearing stale version on failure, preserving
// circuit_broken); if persisting the probe result fails, fails closed (returns
// admitted=false -> falls back to A+).
func (s *Server) probeLiveDevinForLaunch(ctx context.Context, ownerID, hostID int64, c *ssh.Client) (admitted bool, liveVer, liveBin, cfgHash string) {
	if s == nil || s.store == nil || ownerID <= 0 || hostID <= 0 {
		return false, "", "", ""
	}
	st, ok, err := s.store.GetHostDevinApprovalState(ctx, ownerID, hostID)
	if err != nil || !ok || !st.Enabled || st.CircuitBroken {
		return false, "", "", ""
	}
	if c == nil {
		// Cannot verify live version/config -> fail closed (stay on A+).
		return false, "", "", ""
	}
	pctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	fr, rerr := readDevinHookFile(pctx, c)
	cancel()
	if rerr != nil || fr == nil || fr.devinBin == "" {
		// P1-02 / Round 3 §2: Failed live probe or unresolved binary clears stale version & falls back to A+.
		_ = s.store.UpdateHostDevinProbeState(ctx, ownerID, hostID, "", false, true)
		s.syncHostDevinPolicy(ctx, ownerID, hostID, "probe_failed")
		return false, "", "", ""
	}
	insp := devinhook.InspectFile(fr.config, fr.kind == "file")
	hookInstalled := fr.kind == "file" && insp.State == devinhook.StateOn
	otherHooks := insp.HasOtherPermissionHooks || insp.State == devinhook.StateInvalid
	if uerr := s.store.UpdateHostDevinProbeState(ctx, ownerID, hostID, fr.devinVersion, hookInstalled, otherHooks); uerr != nil {
		// Round 3 §2: Never ignore probe DB write failure — fail closed to A+.
		s.syncHostDevinPolicy(ctx, ownerID, hostID, "probe_store_error")
		return false, fr.devinVersion, "", ""
	}
	s.syncHostDevinPolicy(ctx, ownerID, hostID, "")

	disabledCaps, derr := s.store.ListDisabledDevinCapabilities(ctx, fr.devinVersion)
	if derr != nil {
		return false, fr.devinVersion, "", ""
	}
	corraldMgr := s.CorraldManager()
	adm := devinhook.EvaluateAdmission(devinhook.AdmissionInput{
		HostEnabled:      st.Enabled,
		HookInstalled:    hookInstalled,
		CorraldSupported: corraldMgr != nil && corraldMgr.SupportsDevinPermission(ownerID, hostID),
		DevinVersion:     fr.devinVersion,
		DisabledCaps:     disabledCaps,
		OtherPermHooks:   otherHooks,
		CircuitBroken:    st.CircuitBroken,
		AcceptanceOpen:   s.devinApprovalAcceptanceOpen(),
	})
	if fr.kind == "file" {
		cfgHash = sha256HexBytes(fr.config)
	}
	return adm.Allowed, fr.devinVersion, fr.devinBin, cfgHash
}

// bestEffortUninstallDevinHook removes Corral's Devin hook entry when a host
// removes corrald while an SSH connection is already available. It re-reads
// and merges the file safely, never failing host deletion if the file is
// missing, invalid, or locked, and preserves the shared config when another
// host record on the same corrald still has Devin approval enabled (Round 3 §5).
func (s *Server) bestEffortUninstallDevinHook(ctx context.Context, ownerID, hostID int64, c *ssh.Client) {
	if c == nil || s.hasOtherEnabledSharedDevinHost(ctx, ownerID, hostID) {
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
	nextBytes, changed, err := devinhook.UninstallFile(fr.config, true)
	if err != nil || !changed {
		return
	}
	wasSHA := sha256HexBytes(fr.config)
	newSHA := sha256HexBytes(nextBytes)
	wctx, wcancel := context.WithTimeout(ctx, 10*time.Second)
	_, _, _ = writeDevinHookFile(wctx, c, wasSHA, newSHA, nextBytes)
	wcancel()
}
