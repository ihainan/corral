package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/devinhook"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

const (
	restartSuppressTTL       = 15 * time.Second
	restartDrainSuppressTTL  = 2 * time.Second
	restartGraceTimeout      = 2500 * time.Millisecond
	restartPollInterval      = 250 * time.Millisecond
	restartActionTimeout     = 60 * time.Second
	restartFallbackProcMax   = 16 << 10
	restartTmuxInspectOutMax = 16 << 10
)

var (
	restartSafeSessionRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
	restartSafeFlagValRE = regexp.MustCompile(`^[A-Za-z0-9._:/@=-]{1,128}$`)
	restartTmuxPaneRE    = regexp.MustCompile(`^%[0-9]+$`)
)

type restartSuppressEntry struct {
	until        time.Time
	oldPID       int64 // > 0: suppress only exits for oldPID; never swallow a new process crash
	newLaunching bool  // once true, require procPID > 0 && procPID == oldPID (never suppress procPID == 0)
}

// restartSuppressor tracks short-lived intentional in-place restarts scoped
// strictly to (ownerID, hostID, muxKey, paneID) and oldPID so exiting the old
// CLI process does not record a spurious abnormal exit row, while crashes of
// the newly started process or agents in other mux instances are never hidden.
type restartSuppressor struct {
	mu      sync.Mutex
	entries map[string]restartSuppressEntry
}

func restartSupKey(ownerID, hostID int64, muxKey, paneID string) string {
	return strconv.FormatInt(ownerID, 10) + "\x00" + strconv.FormatInt(hostID, 10) + "\x00" + muxKey + "\x00" + paneID
}

func (r *restartSuppressor) mark(ownerID, hostID int64, muxKey, paneID string, oldPID int64, ttl time.Duration) {
	if r == nil || paneID == "" || ttl <= 0 {
		return
	}
	now := time.Now()
	exp := now.Add(ttl)
	r.mu.Lock()
	if r.entries == nil {
		r.entries = map[string]restartSuppressEntry{}
	}
	for k, e := range r.entries {
		if !now.Before(e.until) {
			delete(r.entries, k)
		}
	}
	r.entries[restartSupKey(ownerID, hostID, muxKey, paneID)] = restartSuppressEntry{
		until:  exp,
		oldPID: oldPID,
	}
	r.mu.Unlock()
}

func (r *restartSuppressor) markNewLaunching(ownerID, hostID int64, muxKey, paneID string) {
	if r == nil || paneID == "" {
		return
	}
	key := restartSupKey(ownerID, hostID, muxKey, paneID)
	r.mu.Lock()
	if e, ok := r.entries[key]; ok {
		e.newLaunching = true
		r.entries[key] = e
	}
	r.mu.Unlock()
}

func (r *restartSuppressor) tighten(ownerID, hostID int64, muxKey, paneID string, maxRemaining time.Duration) {
	if r == nil || paneID == "" {
		return
	}
	key := restartSupKey(ownerID, hostID, muxKey, paneID)
	now := time.Now()
	capAt := now.Add(maxRemaining)
	r.mu.Lock()
	if e, ok := r.entries[key]; ok {
		if maxRemaining <= 0 || !now.Before(e.until) {
			delete(r.entries, key)
		} else {
			e.newLaunching = true
			if e.until.After(capAt) {
				e.until = capAt
			}
			r.entries[key] = e
		}
	}
	r.mu.Unlock()
}

func (r *restartSuppressor) isSuppressed(ownerID, hostID int64, muxKey, paneID string, procPID int64) bool {
	if r == nil || paneID == "" {
		return false
	}
	now := time.Now()
	key := restartSupKey(ownerID, hostID, muxKey, paneID)
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.entries) == 0 {
		return false
	}
	e, ok := r.entries[key]
	if !ok {
		return false
	}
	if !now.Before(e.until) {
		delete(r.entries, key)
		return false
	}
	if e.newLaunching {
		return e.oldPID > 0 && procPID > 0 && procPID == e.oldPID
	}
	if e.oldPID > 0 && procPID > 0 && procPID != e.oldPID {
		return false
	}
	return true
}

func (r *restartSuppressor) clear(ownerID, hostID int64, muxKey, paneID string) {
	if r == nil || paneID == "" {
		return
	}
	r.mu.Lock()
	delete(r.entries, restartSupKey(ownerID, hostID, muxKey, paneID))
	r.mu.Unlock()
}

func (s *Server) markIntentionalRestart(ownerID, hostID int64, muxKey, paneID string, oldPID int64, ttl time.Duration) {
	if s == nil {
		return
	}
	s.restartSup.mark(ownerID, hostID, muxKey, paneID, oldPID, ttl)
}

func (s *Server) markRestartNewLaunching(ownerID, hostID int64, muxKey, paneID string) {
	if s == nil {
		return
	}
	s.restartSup.markNewLaunching(ownerID, hostID, muxKey, paneID)
}

func (s *Server) tightenIntentionalRestart(ownerID, hostID int64, muxKey, paneID string, maxRemaining time.Duration) {
	if s == nil {
		return
	}
	s.restartSup.tighten(ownerID, hostID, muxKey, paneID, maxRemaining)
}

func (s *Server) clearIntentionalRestart(ownerID, hostID int64, muxKey, paneID string) {
	if s == nil {
		return
	}
	s.restartSup.clear(ownerID, hostID, muxKey, paneID)
}

func (s *Server) isIntentionalRestart(ownerID, hostID int64, muxKey, paneID string, procPID int64) bool {
	if s == nil {
		return false
	}
	return s.restartSup.isSuppressed(ownerID, hostID, muxKey, paneID, procPID)
}

// tmuxRestartPaneInspect holds the live read-only process snapshot of a tmux
// pane inspected before stopping or respawning it.
type tmuxRestartPaneInspect struct {
	Found              bool     `json:"found"`
	PanePID            int      `json:"pane_pid"`
	PaneDead           bool     `json:"pane_dead"`
	PanePath           string   `json:"pane_path"`
	IsInteractiveShell bool     `json:"is_interactive_shell"`
	FgPGID             int      `json:"fg_pgid"`
	AgentPID           int      `json:"agent_pid"`
	AgentKind          string   `json:"agent_kind"`
	FgNonShell         bool     `json:"fg_non_shell"`
	Argv               []string `json:"argv"`
	Cwd                string   `json:"cwd"`
}

// restartTestOps provides optional test-only seams for apiRestartAgent without
// requiring live SSH/herdr sockets. Nil in production.
type restartTestOps struct {
	herdrSnapshot       func(ctx context.Context, sess *term.Session, socket string) (*herdr.Snapshot, error)
	herdrProcInfo       func(ctx context.Context, sess *term.Session, socket, pane string) (*herdr.PaneProcessInfoResult, error)
	sendStopKeys        func(ctx context.Context, sess *term.Session, socket, pane string, keys []string) error
	herdrSendInput      func(ctx context.Context, sess *term.Session, socket, pane, text string, keys []string) error
	herdrKillGroup      func(ctx context.Context, sess *term.Session, shellPID, fgPGID int) error
	herdrStartAgent     func(ctx context.Context, sess *term.Session, socket, pane, name, kind string, how agentStart) (failed, busy bool, why string)
	agyPlainScreen      func(ctx context.Context, sess *term.Session, socket, pane string) ([]byte, error)
	tmuxInspectPane     func(ctx context.Context, sess *term.Session, pane string) (*tmuxRestartPaneInspect, error)
	tmuxRestartPane     func(ctx context.Context, sess *term.Session, cmd string) ([]byte, error)
	agySharedServerInfo func(ctx context.Context, sess *term.Session, sid string) (shared bool, activeTurns int)
	restartSharedServer func(ctx context.Context, sess *term.Session) error
	devinHookToken      string
	devinHookSocket     string
	graceTimeout        time.Duration
	pollInterval        time.Duration
}

// normalizeRestartAgentKind normalizes a pane's agent label or request kind to
// one of the five agents that support safe session-ID in-place restart.
func normalizeRestartAgentKind(raw string) (string, bool) {
	a := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case a == "":
		return "", false
	case a == "claude" || strings.Contains(a, "claude"):
		return "claude", true
	case a == "codex" || strings.Contains(a, "codex"):
		return "codex", true
	case a == "agy" || strings.Contains(a, "antigravity"):
		return "agy", true
	case a == "opencode" || strings.Contains(a, "opencode"):
		return "opencode", true
	case a == "devin" || strings.HasPrefix(a, "devin"):
		return "devin", true
	default:
		return "", false
	}
}

var restartCodexConfigValRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+=[A-Za-z0-9_.:/@"-]{1,96}$`)

// matchAgentExecName strictly matches an executable basename (never arbitrary
// file arguments like "CLAUDE.md" or wrapper scripts like "codex-review") to
// a restartable agent kind.
func matchAgentExecName(name string) string {
	base := strings.ToLower(strings.TrimLeft(path.Base(strings.TrimSpace(name)), "-"))
	switch {
	case base == "":
		return ""
	case base == "claude" || base == "claude-code":
		return "claude"
	case base == "codex" ||
		strings.HasPrefix(base, "codex-x86_64-") ||
		strings.HasPrefix(base, "codex-aarch64-") ||
		strings.HasPrefix(base, "codex-arm64-") ||
		strings.HasPrefix(base, "codex-linux-") ||
		strings.HasPrefix(base, "codex-darwin-"):
		return "codex"
	case base == "agy" || base == "antigravity" || base == "antigravity-cli":
		return "agy"
	case base == "opencode" ||
		strings.HasPrefix(base, "opencode-linux-") ||
		strings.HasPrefix(base, "opencode-darwin-") ||
		strings.HasPrefix(base, "opencode-x64") ||
		strings.HasPrefix(base, "opencode-arm64"):
		return "opencode"
	case base == "devin" || base == "devin-cli":
		return "devin"
	default:
		return ""
	}
}

func isRestartInterpreterExec(base string) bool {
	switch base {
	case "node", "nodejs", "bun", "deno", "python", "python3":
		return true
	}
	return false
}

// inferRestartKindFromProc identifies the agent kind strictly from the
// executable name (comm / argv[0], or the first positional script argument ONLY
// when argv[0] is an interpreter/env wrapper). Wrapper scripts like
// `codex-review`, inline interpreter code (`python3 - codex`), preload flags
// (`node -r ./claude app.js`), and file args (`vim CLAUDE.md`) return "".
func inferRestartKindFromProc(name string, argv []string) string {
	if k := matchAgentExecName(name); k != "" {
		return k
	}
	if len(argv) == 0 {
		return ""
	}
	base0 := strings.ToLower(strings.TrimLeft(path.Base(strings.TrimSpace(argv[0])), "-"))
	if k := matchAgentExecName(base0); k != "" {
		return k
	}
	idx := 1
	if base0 == "env" {
		for idx < len(argv) {
			a := argv[idx]
			if a == "--" {
				idx++
				break
			}
			if strings.HasPrefix(a, "-") || strings.Contains(a, "=") {
				idx++
				continue
			}
			break
		}
		if idx >= len(argv) {
			return ""
		}
		base0 = strings.ToLower(strings.TrimLeft(path.Base(strings.TrimSpace(argv[idx])), "-"))
		if k := matchAgentExecName(base0); k != "" {
			return k
		}
		idx++
	}
	if isRestartInterpreterExec(base0) {
		for idx < len(argv) {
			a := argv[idx]
			if a == "--" {
				idx++
				if idx < len(argv) {
					return matchAgentExecName(argv[idx])
				}
				return ""
			}
			if a == "-" || a == "-c" || a == "-e" || a == "-m" || a == "--eval" || a == "--print" ||
				strings.HasPrefix(a, "--eval=") || strings.HasPrefix(a, "--print=") {
				return ""
			}
			if a == "-r" || a == "--require" || a == "--import" || a == "--loader" || a == "-C" || a == "--conditions" {
				idx += 2
				continue
			}
			if strings.HasPrefix(a, "-") {
				idx++
				continue
			}
			return matchAgentExecName(a)
		}
	}
	return ""
}

func restartSessionIDValid(kind, sid string) bool {
	if sid == "" || strings.HasPrefix(sid, "-") || !restartSafeSessionRE.MatchString(sid) {
		return false
	}
	switch kind {
	case "claude", "codex", "agy":
		return sessionUUID.MatchString(sid)
	case "opencode":
		return ocSessionID.MatchString(sid)
	case "devin":
		return devinSessionID.MatchString(sid)
	default:
		return false
	}
}

// extractRestartSessionFromArgv extracts a validated conversation/session ID
// from the foreground agent's process argv when Herdr's snapshot didn't carry
// one.
func extractRestartSessionFromArgv(kind string, argv []string) string {
	if len(argv) < 2 {
		return ""
	}
	for i := 1; i < len(argv); i++ {
		a := argv[i]
		if a == "--" {
			break
		}
		switch kind {
		case "agy":
			if v, ok := strings.CutPrefix(a, "--conversation="); ok && restartSessionIDValid(kind, v) {
				return v
			}
			if a == "--conversation" && i+1 < len(argv) && restartSessionIDValid(kind, argv[i+1]) {
				return argv[i+1]
			}
		case "claude":
			for _, pfx := range []string{"--resume=", "--session-id="} {
				if v, ok := strings.CutPrefix(a, pfx); ok && restartSessionIDValid(kind, v) {
					return v
				}
			}
			if (a == "--resume" || a == "-r" || a == "--session-id") && i+1 < len(argv) && restartSessionIDValid(kind, argv[i+1]) {
				return argv[i+1]
			}
		case "codex":
			if (a == "resume" || a == "fork") && i+1 < len(argv) {
				for j := i + 1; j < len(argv); j++ {
					if strings.HasPrefix(argv[j], "-") {
						continue
					}
					if restartSessionIDValid(kind, argv[j]) {
						return argv[j]
					}
					break
				}
			}
		case "opencode":
			if v, ok := strings.CutPrefix(a, "--session="); ok && restartSessionIDValid(kind, v) {
				return v
			}
			if (a == "--session" || a == "-s") && i+1 < len(argv) && restartSessionIDValid(kind, argv[i+1]) {
				return argv[i+1]
			}
		case "devin":
			if v, ok := strings.CutPrefix(a, "--resume="); ok && restartSessionIDValid(kind, v) {
				return v
			}
			if (a == "-r" || a == "--resume") && i+1 < len(argv) && restartSessionIDValid(kind, argv[i+1]) {
				return argv[i+1]
			}
		}
	}
	return ""
}

// extractRestartKeptFlags extracts safe runtime flags from the foreground
// agent's argv using per-kind flag tables, while stripping one-shot prompts,
// previous inline --settings hook tokens, and old resume/session/fork/continue
// flags. Preserves Codex `-s`/`--sandbox` and repeatable `-c`/`--config` pairs.
func extractRestartKeptFlags(kind string, argv []string) []string {
	if len(argv) < 2 {
		return nil
	}
	boolFlags := map[string]bool{}
	valFlags := map[string]string{}    // raw flag -> canonical flag (deduped)
	repeatFlags := map[string]string{} // raw flag -> canonical flag (repeatable, e.g. codex -c)
	skipBool := map[string]bool{}      // per-kind stripped boolean flags
	skipWithVal := map[string]bool{}   // per-kind stripped value flags

	switch kind {
	case "claude":
		boolFlags["--dangerously-skip-permissions"] = true
		boolFlags["--allow-dangerously-skip-permissions"] = true
		valFlags["--permission-mode"] = "--permission-mode"
		valFlags["--model"] = "--model"
		valFlags["-m"] = "--model"
		valFlags["--effort"] = "--effort"
		skipBool["-c"] = true
		skipBool["--continue"] = true
		skipBool["--fork-session"] = true
		skipWithVal["-r"] = true
		skipWithVal["--resume"] = true
		skipWithVal["--session-id"] = true
		skipWithVal["--settings"] = true
		skipWithVal["-p"] = true
		skipWithVal["--print"] = true
	case "codex":
		boolFlags["--dangerously-bypass-approvals-and-sandbox"] = true
		boolFlags["--full-auto"] = true
		valFlags["-s"] = "--sandbox"
		valFlags["--sandbox"] = "--sandbox"
		valFlags["-a"] = "--ask-for-approval"
		valFlags["--ask-for-approval"] = "--ask-for-approval"
		valFlags["--model"] = "--model"
		valFlags["-m"] = "--model"
		repeatFlags["-c"] = "-c"
		repeatFlags["--config"] = "-c"
		skipWithVal["-p"] = true
		skipWithVal["--prompt"] = true
	case "agy":
		boolFlags["--sandbox"] = true
		boolFlags["--yolo"] = true
		valFlags["--model"] = "--model"
		valFlags["-m"] = "--model"
		valFlags["--effort"] = "--effort"
		valFlags["--mode"] = "--mode"
		skipWithVal["--conversation"] = true
		skipWithVal["-i"] = true
		skipWithVal["--prompt-interactive"] = true
		skipWithVal["-p"] = true
		skipWithVal["--print"] = true
		skipWithVal["--prompt"] = true
	case "opencode":
		valFlags["--model"] = "--model"
		valFlags["-m"] = "--model"
		skipBool["-c"] = true
		skipBool["--continue"] = true
		skipWithVal["-s"] = true
		skipWithVal["--session"] = true
		skipWithVal["-p"] = true
		skipWithVal["--prompt"] = true
	case "devin":
		valFlags["--model"] = "--model"
		valFlags["-m"] = "--model"
		skipWithVal["-r"] = true
		skipWithVal["--resume"] = true
		skipWithVal["-p"] = true
		skipWithVal["--prompt"] = true
	}

	var kept []string
	seenBool := map[string]bool{}
	seenVal := map[string]bool{}
	repeatCount := 0
	const maxRepeatFlags = 32
	safeVal := func(v string) bool {
		return v != "" && !strings.HasPrefix(v, "-") && restartSafeFlagValRE.MatchString(v)
	}
	safeConfigVal := func(v string) bool {
		return v != "" && restartCodexConfigValRE.MatchString(v)
	}
	for i := 1; i < len(argv); i++ {
		a := argv[i]
		if a == "--" {
			break
		}
		if skipWithVal[a] {
			i++ // skip its value
			continue
		}
		if skipBool[a] {
			continue
		}
		if boolFlags[a] {
			if !seenBool[a] {
				seenBool[a] = true
				kept = append(kept, a)
			}
			continue
		}
		if canon, ok := repeatFlags[a]; ok {
			if i+1 < len(argv) {
				v := argv[i+1]
				if safeConfigVal(v) && repeatCount < maxRepeatFlags {
					repeatCount++
					kept = append(kept, canon, v)
				}
				i++
			}
			continue
		}
		if canon, ok := valFlags[a]; ok {
			if i+1 < len(argv) {
				if safeVal(argv[i+1]) && !seenVal[canon] {
					seenVal[canon] = true
					kept = append(kept, canon, argv[i+1])
				}
				i++
			}
			continue
		}
		if eq := strings.IndexByte(a, '='); eq > 0 {
			flag, val := a[:eq], a[eq+1:]
			if skipWithVal[flag] {
				continue
			}
			if canon, ok := repeatFlags[flag]; ok && safeConfigVal(val) {
				if repeatCount < maxRepeatFlags {
					repeatCount++
					kept = append(kept, canon, val)
				}
				continue
			}
			if canon, ok := valFlags[flag]; ok && safeVal(val) {
				if !seenVal[canon] {
					seenVal[canon] = true
					kept = append(kept, canon, val)
				}
			}
		}
	}
	return kept
}

var claudeRestartPermModes = map[string]bool{
	"default":           true,
	"acceptEdits":       true,
	"plan":              true,
	"auto":              true,
	"bypassPermissions": true,
	"dontAsk":           true,
}

func isRestartKeptValFlag(kind, flag string) bool {
	switch flag {
	case "--permission-mode", "--model", "--effort", "--ask-for-approval", "--mode", "-c":
		return true
	case "--sandbox":
		return kind == "codex"
	default:
		return false
	}
}

func setRestartKeptFlag(kind string, flags []string, flag, val string) []string {
	out := make([]string, 0, len(flags)+2)
	replaced := false
	for i := 0; i < len(flags); {
		if isRestartKeptValFlag(kind, flags[i]) && i+1 < len(flags) {
			if flags[i] == flag {
				if !replaced {
					out = append(out, flag, val)
					replaced = true
				}
			} else {
				out = append(out, flags[i], flags[i+1])
			}
			i += 2
			continue
		}
		out = append(out, flags[i])
		i++
	}
	if !replaced {
		out = append(out, flag, val)
	}
	return out
}

func removeRestartKeptFlag(kind string, flags []string, flag string) []string {
	if len(flags) == 0 {
		return flags
	}
	out := make([]string, 0, len(flags))
	for i := 0; i < len(flags); {
		if isRestartKeptValFlag(kind, flags[i]) && i+1 < len(flags) {
			if flags[i] != flag {
				out = append(out, flags[i], flags[i+1])
			}
			i += 2
			continue
		}
		if flags[i] != flag {
			out = append(out, flags[i])
		}
		i++
	}
	return out
}

func setRestartCodexConfigFlag(flags []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(flags)+2)
	replaced := false
	for i := 0; i < len(flags); {
		if isRestartKeptValFlag("codex", flags[i]) && i+1 < len(flags) {
			if flags[i] == "-c" && strings.HasPrefix(flags[i+1], prefix) {
				if !replaced {
					out = append(out, "-c", prefix+value)
					replaced = true
				}
			} else {
				out = append(out, flags[i], flags[i+1])
			}
			i += 2
			continue
		}
		out = append(out, flags[i])
		i++
	}
	if !replaced {
		out = append(out, "-c", prefix+value)
	}
	return out
}

func removeRestartCodexConfigFlag(flags []string, key string) []string {
	if len(flags) == 0 {
		return flags
	}
	prefix := key + "="
	out := make([]string, 0, len(flags))
	for i := 0; i < len(flags); {
		if isRestartKeptValFlag("codex", flags[i]) && i+1 < len(flags) {
			if flags[i] == "-c" && strings.HasPrefix(flags[i+1], prefix) {
				i += 2
				continue
			}
			out = append(out, flags[i], flags[i+1])
			i += 2
			continue
		}
		out = append(out, flags[i])
		i++
	}
	return out
}

// readLiveAgyScreenStatus captures the live Antigravity pane screen (preferring
// ANSI color + live pane cols so narrow-terminal grey mode placeholders like
// "> auto mode: ..." are recognized, falling back to plain screen on error)
// and parses the live model display name, effort, and mode.
//
// modeDefaultAuth reports whether a returned mode == "default" is authoritative
// (safe to strip a stale --mode flag): true when the captured screen carried
// ANSI SGR (so narrow-screen grey mode placeholders would have been detected)
// OR the status bar model chip was visibly parsed (non-empty scrModel).
func (s *Server) readLiveAgyScreenStatus(
	ctx context.Context,
	sess *term.Session,
	socket, pane string,
	testHook func(ctx context.Context, sess *term.Session, socket, pane string) ([]byte, error),
	allowLive bool,
) (scrModel, scrEffort, scrMode string, modeDefaultAuth bool) {
	var raw []byte
	var paneCols int
	var err error
	if testHook != nil {
		raw, err = testHook(ctx, sess, socket, pane)
	} else if allowLive && s != nil && sess != nil && sess.Client() != nil {
		sctx, scancel := context.WithTimeout(ctx, 2500*time.Millisecond)
		raw, paneCols, _, err = s.readAgyColorScreenWithCols(sctx, sess, pane, socket)
		scancel()
		if err != nil || len(raw) == 0 {
			pctx, pcancel := context.WithTimeout(ctx, 2500*time.Millisecond)
			raw, err = s.execAgyPlainScreen(pctx, sess, pane, socket)
			pcancel()
			paneCols = 0
		}
	}
	if err != nil || len(raw) == 0 {
		return "", "", "", false
	}
	scrStr := string(raw)
	hasANSI := strings.Contains(scrStr, "\x1b[")
	scrMode = agyModeOnScreenWithCols(scrStr, paneCols)
	statusInput := scrStr
	if paneCols >= 12 && !strings.HasPrefix(statusInput, agyPaneColsPrefix) {
		statusInput = agyPaneColsPrefix + strconv.Itoa(paneCols) + "\n" + statusInput
	}
	scrModel, scrEffort = agyStatusModelEffort(statusInput)
	inTxt, boxOK := agyInputTextWithCols(scrStr, paneCols)
	modeDefaultAuth = scrModel != "" || (hasANSI && boxOK && strings.TrimSpace(inTxt) == "")
	return scrModel, scrEffort, scrMode, modeDefaultAuth
}

// canonicalizeAgyModelEffort resolves a raw Antigravity model (display name,
// base ID, or variant ID) and effort into a canonical CLI variant ID and
// normalized effort using the host's `agy models` catalog. noEffort is true
// when the resolved catalog model explicitly has no effort variants (single
// variant with empty effort) so callers can strip any stale --effort flag.
func (s *Server) canonicalizeAgyModelEffort(ctx context.Context, sess *term.Session, rawModel, rawEffort string, allowFetch bool) (modelID, effort string, noEffort bool) {
	rawModel = strings.TrimSpace(rawModel)
	normEffort := agyNormalizeEffort(rawEffort)
	if rawModel == "" {
		return "", normEffort, false
	}

	var groups []agyModelGroup
	if s != nil && sess != nil && sess.HostID > 0 {
		if cached, _, ok := s.agyCachedModels(ctx, sess.HostID); ok {
			groups = cached
		} else if allowFetch && sess.Client() != nil {
			mctx, mcancel := context.WithTimeout(ctx, 4*time.Second)
			fetched, ferr := s.fetchAgyModels(mctx, sess, false)
			mcancel()
			if ferr == nil && len(fetched) > 0 {
				groups = fetched
			}
		}
	}

	if len(groups) > 0 {
		variant, _, found := resolveAgyModelID(groups, rawModel, normEffort, normEffort)
		if !found && normEffort != "" {
			// If the requested effort doesn't exist on the target model group,
			// fall back to the group's default variant instead of losing the model.
			variant, _, found = resolveAgyModelID(groups, rawModel, "", "")
		}
		if found && isAgyModelID(variant.id) {
			singleNoEffort := false
			for _, g := range groups {
				for _, v := range g.variants {
					if strings.EqualFold(v.id, variant.id) {
						if len(g.variants) == 1 && v.effort == "" {
							singleNoEffort = true
						}
						break
					}
				}
			}
			if singleNoEffort {
				return variant.id, "", true
			}
			eff := variant.effort
			if eff == "" {
				eff = normEffort
			}
			return variant.id, eff, false
		}
	}

	if isAgyModelID(rawModel) && agentModelOK("agy", rawModel) {
		return rawModel, normEffort, false
	}
	return "", normEffort, false
}

// resolveRestartKeptFlags builds the preserved CLI flags for in-place agent
// restart by merging initial process argv flags with live runtime state
// (conversation metadata and, for Antigravity, the live terminal status bar
// read before stopping the process).
func (s *Server) resolveRestartKeptFlags(ctx context.Context, sess *term.Session, socket, pane, kind, resumeID string, fgArgv []string) []string {
	kept := extractRestartKeptFlags(kind, fgArgv)

	var meta convo.Meta
	if s != nil && sess != nil {
		st := s.convos.peek(convoStateKey(sess, pane))
		if st == nil && sess.CurrentPersistence() == store.PersistTmux {
			st = s.convos.peek(sess.ID)
		}
		if st != nil {
			st.mu.Lock()
			cAgent, cSID := st.agent, st.sid
			if st.parser != nil && (cAgent == "" || cAgent == kind) && (resumeID == "" || cSID == "" || strings.EqualFold(cSID, resumeID)) {
				meta = st.meta()
			}
			st.mu.Unlock()
		}
	}

	switch kind {
	case "agy":
		ops := s.restartOps
		var hook func(ctx context.Context, sess *term.Session, socket, pane string) ([]byte, error)
		if ops != nil {
			hook = ops.agyPlainScreen
		}
		scrModel, scrEffort, scrMode, modeDefaultAuth := s.readLiveAgyScreenStatus(ctx, sess, socket, pane, hook, ops == nil)

		// Merge priority for Model & Effort: live screen > convo meta.
		rawModel, rawEffort := "", ""
		if scrModel != "" {
			rawModel = scrModel
			rawEffort = scrEffort
		} else if meta.Model != "" {
			rawModel = meta.Model
			rawEffort = meta.Effort
		} else if scrEffort != "" {
			rawEffort = scrEffort
		} else if meta.Effort != "" {
			rawEffort = meta.Effort
		}

		modelID, effort, noEffort := s.canonicalizeAgyModelEffort(ctx, sess, rawModel, rawEffort, ops == nil)
		if modelID != "" && agentModelOK("agy", modelID) && restartSafeFlagValRE.MatchString(modelID) {
			kept = setRestartKeptFlag("agy", kept, "--model", modelID)
			if noEffort {
				kept = removeRestartKeptFlag("agy", kept, "--effort")
			} else if effort != "" && agentEffortOK("agy", effort) && restartSafeFlagValRE.MatchString(effort) {
				kept = setRestartKeptFlag("agy", kept, "--effort", effort)
			}
		} else if effort != "" && agentEffortOK("agy", effort) && restartSafeFlagValRE.MatchString(effort) {
			kept = setRestartKeptFlag("agy", kept, "--effort", effort)
		}

		// Merge priority for Mode: live screen > convo meta.
		// "default" means request-review mode (no --mode flag); strip any stale
		// --mode only when "default" is authoritative (ANSI screen where narrow
		// grey mode placeholders would be seen, visible model chip in footer, or
		// explicit meta.Mode == "default").
		liveMode := scrMode
		defaultAuth := modeDefaultAuth
		if liveMode == "" || (strings.EqualFold(liveMode, "default") && !defaultAuth) {
			if mm := strings.TrimSpace(meta.Mode); mm != "" {
				liveMode = mm
				defaultAuth = true
			} else if strings.EqualFold(liveMode, "default") && !defaultAuth {
				liveMode = ""
			}
		}
		if strings.EqualFold(liveMode, "default") && defaultAuth {
			kept = removeRestartKeptFlag("agy", kept, "--mode")
		} else if normMode := uiModeToACP(liveMode); normMode != "" && agentModeOK("agy", normMode) && restartSafeFlagValRE.MatchString(normMode) {
			kept = setRestartKeptFlag("agy", kept, "--mode", normMode)
		}

	case "claude":
		m := strings.TrimSpace(meta.Model)
		if m != "" && !isValidProcModel(m) {
			m = claudeModelCLIArg(modelOpt{Label: m})
		}
		if m != "" && isValidProcModel(m) && agentModelOK("claude", m) {
			kept = setRestartKeptFlag("claude", kept, "--model", m)
		}
		if eff := strings.ToLower(strings.TrimSpace(meta.Effort)); eff != "" && agentEffortOK("claude", eff) && restartSafeFlagValRE.MatchString(eff) {
			kept = setRestartKeptFlag("claude", kept, "--effort", eff)
		}
		if mode := strings.TrimSpace(meta.Mode); claudeRestartPermModes[mode] {
			kept = setRestartKeptFlag("claude", kept, "--permission-mode", mode)
		}

	case "codex":
		m := strings.TrimSpace(meta.Model)
		if m != "" && isValidProcModel(m) && agentModelOK("codex", m) && restartSafeFlagValRE.MatchString(m) {
			kept = removeRestartCodexConfigFlag(kept, "model")
			kept = setRestartKeptFlag("codex", kept, "--model", m)
		}
		if eff := strings.ToLower(strings.TrimSpace(meta.Effort)); eff != "" && agentEffortOK("codex", eff) && restartSafeFlagValRE.MatchString(eff) {
			kept = setRestartCodexConfigFlag(kept, "model_reasoning_effort", `"`+eff+`"`)
		}
	}

	return kept
}

func (s *Server) unbindConvoPIDForRestart(sess *term.Session, pane string) {
	if s == nil || sess == nil {
		return
	}
	keys := []string{sess.ID + "\x00" + pane}
	if sess.CurrentPersistence() == "tmux" {
		keys = append(keys, sess.ID)
	}
	nowNano := time.Now().UnixNano()
	for _, k := range keys {
		st := s.convos.peek(k)
		if st == nil {
			continue
		}
		st.mu.Lock()
		st.bind = nil
		st.located = time.Time{}
		st.screenPID, st.screenStart = 0, 0
		st.relocAfter.Store(nowNano)
		st.mu.Unlock()
	}
}

func isAgyStatusBusy(status string) bool {
	s := strings.ToLower(strings.TrimSpace(status))
	return s == herdr.StatusWorking || s == "busy" || s == herdr.StatusBlocked || strings.HasPrefix(s, "waiting:")
}

// inspectAgySummaryMetaBusy checks the terminal session's published herdrSummary
// metadata for an agent matching pane or sid so sessions without an open/fresh
// convoState are still recognized as busy during require_idle restarts.
func inspectAgySummaryMetaBusy(metaRaw []byte, pane, sid string) (turnActive bool, activeSubagents, bgCmds int) {
	if len(metaRaw) == 0 {
		return false, 0, 0
	}
	var sum herdrSummary
	if json.Unmarshal(metaRaw, &sum) != nil || len(sum.Workspaces) == 0 {
		return false, 0, 0
	}
	paneTrim := strings.TrimSpace(pane)
	sidTrim := strings.TrimSpace(sid)
	for _, ws := range sum.Workspaces {
		for _, ag := range ws.Agents {
			if ag.Exited || strings.EqualFold(ag.Status, "exited") {
				continue
			}
			paneMatch := paneTrim != "" && strings.TrimSpace(ag.PaneID) == paneTrim
			sidMatch := sidTrim != "" && strings.EqualFold(strings.TrimSpace(ag.Session), sidTrim)
			if !paneMatch && !sidMatch {
				continue
			}
			if isAgyStatusBusy(ag.Status) {
				turnActive = true
			}
			if ag.Bg == "running" {
				n := ag.BgN
				if n <= 0 {
					n = 1
				}
				if n > activeSubagents {
					activeSubagents = n
				}
			}
			if ag.BgCmds > bgCmds {
				bgCmds = ag.BgCmds
			}
		}
	}
	return turnActive, activeSubagents, bgCmds
}

// inspectAgySessionBusyState checks active turns, pending permissions, active
// subagents, running background tasks, and published terminal summary metadata
// for an Antigravity session.
func (s *Server) inspectAgySessionBusyState(ctx context.Context, sess *term.Session, pane, sid string) (turnActive bool, activeSubagents, bgCmds int) {
	pendingPerms := 0
	if sess != nil {
		metaTurn, metaSub, metaBg := inspectAgySummaryMetaBusy(sess.Meta(), pane, sid)
		if metaTurn {
			turnActive = true
		}
		if metaSub > activeSubagents {
			activeSubagents = metaSub
		}
		if metaBg > bgCmds {
			bgCmds = metaBg
		}
	}
	inspectConvo := func(st *convoState) {
		if st == nil {
			return
		}
		st.mu.Lock()
		defer st.mu.Unlock()
		if st.status == "busy" || strings.HasPrefix(st.status, "waiting:") {
			turnActive = true
		}
		if st.parser != nil {
			for _, run := range st.parser.Running() {
				if run.Kind == "agent" {
					activeSubagents++
				} else {
					bgCmds++
				}
			}
		}
	}
	if st := s.convos.peek(convoStateKey(sess, pane)); st != nil {
		inspectConvo(st)
	} else if pane != "" && convoStateKey(sess, pane) != sess.ID+"\x00"+pane {
		if st := s.convos.peek(sess.ID + "\x00" + pane); st != nil {
			inspectConvo(st)
		}
	} else if sess.CurrentPersistence() == store.PersistTmux {
		inspectConvo(s.convos.peek(sess.ID))
	}

	pctx := s.permSessionCtx(sess, pane)
	if sess.CurrentPersistence() == persistACP && sid != "" {
		pctx.AgyACPSessionID = sid
	}
	if reqs, _ := s.permHooks.matchAllForConversation(pctx, "", ""); len(reqs) > 0 {
		pendingPerms += len(reqs)
	}

	if sess.CurrentPersistence() == persistACP && sid != "" {
		if mgr := s.CorraldManager(); mgr != nil {
			if snap, err := mgr.AgyACPGet(ctx, sess.OwnerID, sess.HostID, sid); err == nil && snap != nil {
				if snap.Phase == "streaming" || snap.Phase == "draining" {
					turnActive = true
				}
				if len(snap.PendingPermissions) > pendingPerms {
					pendingPerms = len(snap.PendingPermissions)
				}
			}
		} else if s.observer != nil {
			if snap, ok := s.observer.GetACPSnap(sess.OwnerID, sess.HostID, sid); ok {
				if snap.Phase == "streaming" || snap.Phase == "draining" {
					turnActive = true
				}
				if len(snap.PendingPermissions) > pendingPerms {
					pendingPerms = len(snap.PendingPermissions)
				}
			}
		}
	}

	return turnActive || pendingPerms > 0, activeSubagents, bgCmds
}

// checkAgyRestartIdleGuard inspects active turns, pending permissions, active
// subagents, running background tasks, and shared `agy server` attachment when
// the caller passes `require_idle: true` on an Antigravity restart.
func (s *Server) checkAgyRestartIdleGuard(ctx context.Context, sess *term.Session, pane, sid string, restartSharedServer bool) (bool, map[string]any) {
	turnActive, activeSubagents, bgCmds := s.inspectAgySessionBusyState(ctx, sess, pane, sid)
	var (
		sharedServer            bool
		sharedServerActiveTurns int
	)

	if !restartSharedServer {
		sharedServer, sharedServerActiveTurns = s.agySharedServerInfo(ctx, sess, sid)
	}

	if turnActive || activeSubagents > 0 || bgCmds > 0 || (sharedServer && !restartSharedServer) {
		return true, map[string]any{
			"turn_active":                turnActive,
			"active_subagents":           activeSubagents,
			"bg_cmds":                    bgCmds,
			"shared_server":              sharedServer,
			"shared_server_active_turns": sharedServerActiveTurns,
		}
	}
	return false, nil
}

type restartAgentRequest struct {
	Pane                   string `json:"pane"`
	Kind                   string `json:"kind"`
	Session                string `json:"session"`
	RequireIdle            bool   `json:"require_idle"`
	RestartSharedServer    bool   `json:"restart_shared_server"`
	sharedServerPreRestart bool
}

// POST /api/sessions/{id}/agents/restart
// Restarts a live running agent CLI in place inside the exact same herdr or
// tmux pane, picking up upgraded CLI binaries / auth state while resuming the
// exact same conversation session ID.
func (s *Server) apiRestartAgent(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	sess, err := s.resolveWorkSession(u.ID, r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "no such session")
		return
	}

	var b restartAgentRequest
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON request body")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), restartActionTimeout)
	defer cancel()
	s.restartAgentForSession(ctx, w, r, sess, b)
}

func (s *Server) restartAgentForSession(ctx context.Context, w http.ResponseWriter, r *http.Request, sess *term.Session, b restartAgentRequest) {
	b.Pane = strings.TrimSpace(b.Pane)
	b.Kind = strings.TrimSpace(b.Kind)
	b.Session = strings.TrimSpace(b.Session)
	if sess.CurrentPersistence() == persistACP {
		if b.Pane != "" && b.Pane != persistACP {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid pane id for ACP session")
			return
		}
		s.restartAgyACPAgent(ctx, w, r, sess, b.RequireIdle, b.RestartSharedServer, b.sharedServerPreRestart)
		return
	}
	if b.Pane == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "pane is required")
		return
	}
	reqKind := ""
	if b.Kind != "" {
		norm, ok := normalizeRestartAgentKind(b.Kind)
		if !ok {
			writeError(w, http.StatusUnprocessableEntity, "unsupported_agent", "in-place restart is not supported for this agent")
			return
		}
		reqKind = norm
	}
	if b.Session != "" {
		if strings.HasPrefix(b.Session, "-") || !restartSafeSessionRE.MatchString(b.Session) {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid session id")
			return
		}
	}

	if sess.CurrentPersistence() == "tmux" || restartTmuxPaneRE.MatchString(b.Pane) {
		if sess.CurrentPersistence() != "tmux" {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid pane id for this session")
			return
		}
		if !restartTmuxPaneRE.MatchString(b.Pane) {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid tmux pane id")
			return
		}
		if sess.State() != term.StateRunning {
			writeError(w, http.StatusConflict, "not_running", "this session is not running")
			return
		}
		s.restartTmuxAgent(ctx, w, r, sess, b.Pane, reqKind, b.Session, b.RequireIdle, b.RestartSharedServer, b.sharedServerPreRestart)
		return
	}

	if !herdrPaneID.MatchString(b.Pane) {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid herdr pane id")
		return
	}
	var socket string
	if s.restartOps != nil && s.restartOps.herdrSnapshot != nil {
		socket = s.herdrSocks.get(sess.ID)
		if socket == "" {
			socket = "/tmp/herdr-test.sock"
		}
	} else {
		sess, socket = s.herdrSessionWait(w, r, 5*time.Second)
		if sess == nil {
			return
		}
	}
	s.restartHerdrAgent(ctx, w, r, sess, socket, b.Pane, reqKind, b.Session, b.RequireIdle, b.RestartSharedServer, b.sharedServerPreRestart)
}

func (s *Server) restartHerdrAgent(ctx context.Context, w http.ResponseWriter, r *http.Request, sess *term.Session, socket, pane, reqKind, reqSession string, requireIdle, restartSharedServer, sharedServerPreRestart bool) {
	ops := s.restartOps
	getSnap := func(cctx context.Context) (*herdr.Snapshot, error) {
		if ops != nil && ops.herdrSnapshot != nil {
			return ops.herdrSnapshot(cctx, sess, socket)
		}
		c, err := herdr.DialWait(cctx, sess.Client(), socket, 2*time.Second)
		if err != nil {
			return nil, err
		}
		defer c.Close()
		return c.Snapshot(cctx)
	}
	getProc := func(cctx context.Context) (*herdr.PaneProcessInfoResult, error) {
		if ops != nil && ops.herdrProcInfo != nil {
			return ops.herdrProcInfo(cctx, sess, socket, pane)
		}
		c, err := herdr.DialWait(cctx, sess.Client(), socket, 2*time.Second)
		if err == nil {
			pi, perr := c.PaneProcessInfo(cctx, pane)
			_ = c.Close()
			if perr == nil && pi != nil {
				return pi, nil
			}
		}
		// Fallback for older herdr daemons without pane.process_info RPC.
		res, xerr := sshx.Exec(cctx, sess.Client(), herdrPaneProcFallbackCommand(socket, pane), restartFallbackProcMax, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
		if xerr != nil {
			return nil, xerr
		}
		parsed := parseHerdrPaneProcFallback(pane, res.Out)
		if parsed == nil {
			return nil, errors.New("invalid pane process info fallback output")
		}
		return parsed, nil
	}
	sendKeys := func(cctx context.Context, keys []string) error {
		if ops != nil && ops.sendStopKeys != nil {
			return ops.sendStopKeys(cctx, sess, socket, pane, keys)
		}
		c, err := herdr.DialWait(cctx, sess.Client(), socket, 2*time.Second)
		if err != nil {
			return err
		}
		defer c.Close()
		return c.SendKeys(cctx, pane, keys)
	}
	sendInput := func(cctx context.Context, text string, keys []string) error {
		if ops != nil && ops.herdrSendInput != nil {
			return ops.herdrSendInput(cctx, sess, socket, pane, text, keys)
		}
		c, err := herdr.DialWait(cctx, sess.Client(), socket, 2*time.Second)
		if err != nil {
			return err
		}
		defer c.Close()
		return c.SendInput(cctx, pane, text, keys)
	}
	killGroup := func(cctx context.Context, shellPID, fgPGID int) error {
		if ops != nil && ops.herdrKillGroup != nil {
			return ops.herdrKillGroup(cctx, sess, shellPID, fgPGID)
		}
		if shellPID <= 1 || fgPGID <= 1 || fgPGID == shellPID {
			return nil
		}
		_, err := sshx.Exec(cctx, sess.Client(), killPaneFgGroupCommand(shellPID, fgPGID), 1024, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
		return err
	}
	startFn := func(cctx context.Context, startName, kind string, how agentStart) (bool, bool, string) {
		if ops != nil && ops.herdrStartAgent != nil {
			return ops.herdrStartAgent(cctx, sess, socket, pane, startName, kind, how)
		}
		return s.startAgent(cctx, sess, socket, pane, startName, kind, how)
	}

	snap, err := getSnap(ctx)
	if err != nil || snap == nil {
		writeError(w, http.StatusBadGateway, "herdr_unavailable", "could not reach herdr to inspect pane")
		return
	}
	var targetPane *herdr.Pane
	for i := range snap.Agents {
		if snap.Agents[i].ID == pane {
			cp := snap.Agents[i]
			targetPane = &cp
			break
		}
	}
	for i := range snap.Panes {
		if snap.Panes[i].ID == pane {
			if targetPane == nil {
				cp := snap.Panes[i]
				targetPane = &cp
			} else {
				if targetPane.Cwd == "" {
					targetPane.Cwd = snap.Panes[i].Cwd
				}
				if targetPane.ForegroundCwd == "" {
					targetPane.ForegroundCwd = snap.Panes[i].ForegroundCwd
				}
				if targetPane.Label == "" {
					targetPane.Label = snap.Panes[i].Label
				}
				if targetPane.AgentStatus == "" {
					targetPane.AgentStatus = snap.Panes[i].AgentStatus
				}
			}
			break
		}
	}
	if targetPane == nil {
		writeError(w, http.StatusNotFound, "pane_not_found", "pane not found in herdr session")
		return
	}

	procInfo, procErr := getProc(ctx)
	if procErr != nil || procInfo == nil {
		writeError(w, http.StatusBadGateway, "herdr_unavailable", "could not inspect pane foreground process")
		return
	}
	isFgAlive := func(pi *herdr.PaneProcessInfoResult) bool {
		if pi == nil {
			return false
		}
		if pi.ShellPID > 0 && pi.ForegroundProcessGroupID > 0 {
			return pi.ForegroundProcessGroupID != pi.ShellPID
		}
		return len(pi.ForegroundProcesses) > 0
	}
	fgAlive := isFgAlive(procInfo)
	initialFgPGID := 0
	var initialAgentPID int64
	var fgArgv []string
	var fgCwd string
	var procKind string
	var matchedPID int
	if procInfo.ShellPID > 1 && procInfo.ForegroundProcessGroupID > 1 && procInfo.ForegroundProcessGroupID != procInfo.ShellPID {
		initialFgPGID = procInfo.ForegroundProcessGroupID
		initialAgentPID = int64(procInfo.ForegroundProcessGroupID)
	}
	for _, fp := range procInfo.ForegroundProcesses {
		if len(fp.Argv) > 0 && len(fgArgv) == 0 {
			fgArgv = fp.Argv
		}
		if fp.Cwd != "" && fgCwd == "" {
			fgCwd = fp.Cwd
		}
		if fp.PID > 0 && initialAgentPID == 0 {
			initialAgentPID = int64(fp.PID)
		}
		if k := inferRestartKindFromProc(fp.Name, fp.Argv); k != "" {
			if procKind == "" || (fp.PID > 0 && (matchedPID == 0 || fp.PID < matchedPID)) {
				procKind = k
				if fp.PID > 0 {
					matchedPID = fp.PID
					initialAgentPID = int64(fp.PID)
				}
				fgArgv = fp.Argv
				fgCwd = fp.Cwd
			}
		}
	}

	// Verify live agent identity strictly from live foreground processes before
	// stopping anything (never trusting stale Herdr snapshot metadata alone when
	// a non-agent command like `vim CLAUDE.md` is running in the foreground).
	snapKind, snapKindOK := normalizeRestartAgentKind(targetPane.Agent)
	var kind string
	if fgAlive {
		if procKind == "" {
			if targetPane.Agent != "" && !snapKindOK {
				writeError(w, http.StatusUnprocessableEntity, "unsupported_agent", "in-place restart is not supported for this agent")
			} else {
				writeError(w, http.StatusConflict, "agent_changed", "another foreground command is running in this pane")
			}
			return
		}
		if snapKindOK && snapKind != procKind {
			writeError(w, http.StatusConflict, "agent_changed", "another agent is now running in this pane")
			return
		}
		if reqKind != "" && procKind != reqKind {
			writeError(w, http.StatusConflict, "agent_changed", "another agent is now running in this pane")
			return
		}
		kind = procKind
	} else {
		if snapKindOK {
			if reqKind != "" && snapKind != reqKind {
				writeError(w, http.StatusConflict, "agent_changed", "another agent is now running in this pane")
				return
			}
			kind = snapKind
		} else if reqKind != "" {
			kind = reqKind
		} else {
			writeError(w, http.StatusUnprocessableEntity, "unsupported_agent", "in-place restart is not supported for this agent")
			return
		}
	}

	if reqSession != "" && !restartSessionIDValid(kind, reqSession) {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid session id for agent kind")
		return
	}

	// Resolve live session ID first, then compare against reqSession when live.
	liveSID := ""
	if isTrackedProcAgent(kind) {
		if info := s.paneClaudeSession(sess, *targetPane); restartSessionIDValid(kind, info.Current) {
			liveSID = info.Current
		}
	}
	if liveSID == "" {
		if sid := agentSession(*targetPane); restartSessionIDValid(kind, sid) {
			liveSID = sid
		}
	}
	if liveSID == "" && len(fgArgv) > 0 {
		liveSID = extractRestartSessionFromArgv(kind, fgArgv)
	}
	if liveSID == "" {
		if st := s.convos.peek(sess.ID + "\x00" + pane); st != nil {
			st.mu.Lock()
			cagent, csid := st.agent, st.sid
			st.mu.Unlock()
			if (cagent == "" || cagent == kind) && restartSessionIDValid(kind, csid) {
				liveSID = csid
			}
		}
	}
	if fgAlive && liveSID != "" && reqSession != "" && !strings.EqualFold(liveSID, reqSession) {
		writeError(w, http.StatusConflict, "session_changed", "a different session is now running in this pane")
		return
	}
	resumeID := liveSID
	if resumeID == "" {
		resumeID = reqSession
	}
	if resumeID == "" {
		writeError(w, http.StatusConflict, "no_agent_session", "agent has no resumable session yet")
		return
	}

	if kind == "agy" {
		if requireIdle {
			if busy, extra := s.checkAgyRestartIdleGuard(ctx, sess, pane, resumeID, restartSharedServer || sharedServerPreRestart); busy {
				writeErrorExtra(w, http.StatusConflict, "agent_busy_confirm",
					"Antigravity session has active work or uses a shared CLI server; confirm before restarting",
					extra)
				return
			}
			if isAgyStatusBusy(targetPane.AgentStatus) {
				writeErrorExtra(w, http.StatusConflict, "agent_busy_confirm",
					"Antigravity session has active work or uses a shared CLI server; confirm before restarting",
					map[string]any{
						"turn_active":                true,
						"active_subagents":           0,
						"bg_cmds":                    0,
						"shared_server":              false,
						"shared_server_active_turns": 0,
					})
				return
			}
		}
		if restartSharedServer {
			if err := s.restartAgySharedServer(ctx, sess); err != nil {
				writeError(w, http.StatusBadGateway, "shared_server_restart_failed", "could not restart shared Antigravity CLI server")
				return
			}
		}
	}

	// Resolve target cwd and preserved CLI flags (before stopping the live agent).
	targetCwd := fgCwd
	if targetCwd == "" {
		targetCwd = targetPane.WorkCwd()
	}
	shellCwd := targetPane.Cwd
	keptFlags := s.resolveRestartKeptFlags(ctx, sess, socket, pane, kind, resumeID, fgArgv)

	how := agentStart{
		resume:     resumeID,
		extraFlags: keptFlags,
	}
	// Re-attach fresh Corral inline hooks (permission_hook + askhook) just like apiNewAgent.
	if kind == "claude" {
		if ops == nil {
			how.claudeVersion = s.claudeVersionForStart(ctx, sess)
		}
		if mgr := s.CorraldManager(); mgr != nil {
			if tgt, ok := mgr.PermissionHookTargetForHost(sess.OwnerID, sess.HostID); ok {
				how.permHookBin = tgt.BinPath
				how.permHookSocket = tgt.SocketPath
				how.permHookSubagent = tgt.SupportsSubagent
				if tgt.SupportsSubagent {
					how.permHookSubagentHold = s.subagentPermHoldSeconds(ctx, sess.OwnerID)
				}
				if tok, terr := s.permHooks.mintLaunchToken(permLaunchTarget{
					OwnerID:        sess.OwnerID,
					HostID:         sess.HostID,
					HerdrSocket:    socket,
					HerdrWorkspace: targetPane.WorkspaceID,
					Pane:           pane,
				}); terr == nil {
					how.permHookLaunch = tok
				}
			}
		}
	} else if kind == "devin" && ops != nil && ops.devinHookToken != "" && ops.devinHookSocket != "" {
		how.permHookLaunch = ops.devinHookToken
		how.permHookSocket = ops.devinHookSocket
	} else if kind == "devin" && ops == nil {
		if mgr := s.CorraldManager(); mgr != nil {
			if admitted, liveVer, liveBin, cfgHash := s.probeLiveDevinForLaunch(ctx, sess.OwnerID, sess.HostID, sess.Client()); admitted {
				if tgt, ok := mgr.PermissionHookTargetForHost(sess.OwnerID, sess.HostID); ok && tgt.SupportsDevin {
					how.permHookBin = tgt.BinPath
					how.permHookSocket = tgt.SocketPath
					how.devinLiveVersion = liveVer
					how.devinLiveBin = liveBin
					how.devinConfigHash = cfgHash
					if tok, terr := s.permHooks.mintLaunchToken(permLaunchTarget{
						OwnerID:        sess.OwnerID,
						HostID:         sess.HostID,
						HerdrSocket:    socket,
						HerdrWorkspace: targetPane.WorkspaceID,
						Pane:           pane,
					}); terr == nil {
						how.permHookLaunch = tok
					}
				}
			}
		}
	}

	// Exact serverKey matching herdrExitTracker & exitedAgentManager.
	srvKey := s.herdrSocks.exitServerKey(sess.ID)
	if srvKey == "" {
		srvKey = sess.Info().InboxServerKey
	}

	// Gracefully stop the foreground agent process without closing the pane or killing shell_pid.
	grace := restartGraceTimeout
	pollEvery := restartPollInterval
	if ops != nil {
		if ops.graceTimeout > 0 {
			grace = ops.graceTimeout
		}
		if ops.pollInterval > 0 {
			pollEvery = ops.pollInterval
		}
	}

	// Re-check idle guard right before stopping/unbinding so a turn that began
	// during the 1-4s resolveRestartKeptFlags screen/models read is still protected.
	if kind == "agy" && requireIdle {
		if busy, extra := s.checkAgyRestartIdleGuard(ctx, sess, pane, resumeID, restartSharedServer || sharedServerPreRestart); busy {
			if how.permHookLaunch != "" {
				s.permHooks.removeLaunch(how.permHookLaunch)
			}
			writeErrorExtra(w, http.StatusConflict, "agent_busy_confirm",
				"Antigravity session has active work or uses a shared CLI server; confirm before restarting",
				extra)
			return
		}
	}

	markedStop := false
	if fgAlive {
		s.markIntentionalRestart(sess.OwnerID, sess.HostID, srvKey, pane, initialAgentPID, restartSuppressTTL)
		markedStop = true
		s.unbindConvoPIDForRestart(sess, pane)

		_ = sendKeys(ctx, []string{"esc"})
		if !sleepWithCtx(ctx, 250*time.Millisecond) {
			s.tightenIntentionalRestart(sess.OwnerID, sess.HostID, srvKey, pane, restartDrainSuppressTTL)
			if how.permHookLaunch != "" {
				s.permHooks.removeLaunch(how.permHookLaunch)
			}
			writeError(w, http.StatusGatewayTimeout, "timeout", "restart canceled while stopping agent")
			return
		}
		_ = sendKeys(ctx, []string{"ctrl+c"})
		if !sleepWithCtx(ctx, 150*time.Millisecond) {
			s.tightenIntentionalRestart(sess.OwnerID, sess.HostID, srvKey, pane, restartDrainSuppressTTL)
			if how.permHookLaunch != "" {
				s.permHooks.removeLaunch(how.permHookLaunch)
			}
			writeError(w, http.StatusGatewayTimeout, "timeout", "restart canceled while stopping agent")
			return
		}
		_ = sendKeys(ctx, []string{"ctrl+c"})

		deadline := time.Now().Add(grace)
		for time.Now().Before(deadline) {
			if !sleepWithCtx(ctx, pollEvery) {
				s.tightenIntentionalRestart(sess.OwnerID, sess.HostID, srvKey, pane, restartDrainSuppressTTL)
				if how.permHookLaunch != "" {
					s.permHooks.removeLaunch(how.permHookLaunch)
				}
				writeError(w, http.StatusGatewayTimeout, "timeout", "restart canceled while waiting for shell")
				return
			}
			cur, perr := getProc(ctx)
			if perr == nil && cur != nil {
				procInfo = cur
				if !isFgAlive(cur) {
					break
				}
			}
		}
		if isFgAlive(procInfo) {
			// Guard against signaling a newly started process group if PGID changed mid-stop.
			if initialFgPGID > 1 && procInfo.ForegroundProcessGroupID > 1 && procInfo.ForegroundProcessGroupID != initialFgPGID {
				s.clearIntentionalRestart(sess.OwnerID, sess.HostID, srvKey, pane)
				if how.permHookLaunch != "" {
					s.permHooks.removeLaunch(how.permHookLaunch)
				}
				writeError(w, http.StatusConflict, "agent_changed", "foreground process changed during restart")
				return
			}
			if procInfo.ShellPID > 1 && procInfo.ForegroundProcessGroupID > 1 && procInfo.ForegroundProcessGroupID != procInfo.ShellPID {
				_ = killGroup(ctx, procInfo.ShellPID, procInfo.ForegroundProcessGroupID)
				_ = sleepWithCtx(ctx, 300*time.Millisecond)
				if cur, perr := getProc(ctx); perr == nil && cur != nil {
					procInfo = cur
				}
			}
			if isFgAlive(procInfo) {
				s.tightenIntentionalRestart(sess.OwnerID, sess.HostID, srvKey, pane, restartDrainSuppressTTL)
				if how.permHookLaunch != "" {
					s.permHooks.removeLaunch(how.permHookLaunch)
				}
				writeError(w, http.StatusConflict, "quit_timeout", "previous agent process did not exit in time")
				return
			}
		}
	} else {
		s.unbindConvoPIDForRestart(sess, pane)
	}

	if prepLine := herdrRestartPrepLine(targetCwd, shellCwd, kind, how); prepLine != "" {
		if err := sendInput(ctx, prepLine, []string{"enter"}); err != nil {
			if kind == "devin" && how.permHookLaunch != "" {
				if markedStop {
					s.tightenIntentionalRestart(sess.OwnerID, sess.HostID, srvKey, pane, restartDrainSuppressTTL)
				}
				s.permHooks.removeLaunch(how.permHookLaunch)
				writeError(w, http.StatusBadGateway, "herdr_unavailable", "failed to prepare pane environment for restart")
				return
			}
		} else {
			_ = sleepWithCtx(ctx, 200*time.Millisecond)
		}
	}

	// Mark newLaunching BEFORE starting the new agent so an immediate crash of
	// the newly launched process (including procPID == 0) is never suppressed.
	if markedStop {
		s.markRestartNewLaunching(sess.OwnerID, sess.HostID, srvKey, pane)
	}
	startName := agentName(targetPane.Label, kind)
	failed, busy, why := startFn(ctx, startName, kind, how)
	if markedStop {
		// Tighten suppression to a short drain window for late exit events of oldPID,
		// so any real crash of the newly started process is immediately visible.
		s.tightenIntentionalRestart(sess.OwnerID, sess.HostID, srvKey, pane, restartDrainSuppressTTL)
	}
	if busy {
		if how.permHookLaunch != "" {
			s.permHooks.removeLaunch(how.permHookLaunch)
		}
		writeError(w, http.StatusServiceUnavailable, "busy", "host connection is busy")
		return
	}
	if failed || why != "" {
		if how.permHookLaunch != "" {
			s.permHooks.removeLaunch(how.permHookLaunch)
		}
		status := http.StatusUnprocessableEntity
		code := "start_failed"
		if !failed {
			status = http.StatusBadGateway
			code = "unknown"
		}
		writeError(w, status, code, why)
		return
	}

	if kind == "devin" && how.permHookLaunch != "" && ops == nil {
		s.registerDevinLaunchBinding(ctx, sess, how, "herdr", socket, targetPane.WorkspaceID, pane, "", "", "", "", true)
	}
	if kind == "agy" {
		s.recordAgyLaunchBinding(ctx, sess.OwnerID, sess.HostID, resumeID, pane)
	}

	s.herdrSocks.poke(sess.ID)
	if s.observer != nil {
		s.observer.WakeHost(sess.OwnerID, sess.HostID)
	}
	if s.events != nil {
		s.events.NotifyAgentsChanged(sess.OwnerID, sess.HostID)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"pane":    pane,
		"kind":    kind,
		"session": resumeID,
	})
}

// herdrRestartPrepLine builds the shell preparation command sent before
// `herdr agent start`. Devin hook exports ALWAYS precede `cd` (separated by
// "; ") so a missing previous working directory never prevents exporting the
// freshly minted launch token and socket.
func herdrRestartPrepLine(targetCwd, shellCwd, kind string, how agentStart) string {
	var prepParts []string
	if kind == "devin" && how.permHookLaunch != "" && how.permHookSocket != "" {
		prepParts = append(prepParts,
			"export "+devinhook.EnvLaunchToken+"="+sshx.QuoteShell(how.permHookLaunch)+
				" "+devinhook.EnvSocketPath+"="+sshx.QuoteShell(how.permHookSocket))
	}
	if targetCwd != "" && shellCwd != "" && targetCwd != shellCwd {
		prepParts = append(prepParts, "cd -- "+sshx.QuoteShell(targetCwd))
	}
	return strings.Join(prepParts, "; ")
}

func (s *Server) restartTmuxAgent(ctx context.Context, w http.ResponseWriter, r *http.Request, sess *term.Session, pane, reqKind, reqSession string, requireIdle, restartSharedServer, sharedServerPreRestart bool) {
	ops := s.restartOps
	paneAg, _, hasPane := s.tmuxWatch.paneSummaryInfo(sess.ID, pane)
	var convoAgent, convoSID string
	if st := s.convos.peek(sess.ID + "\x00" + pane); st != nil {
		st.mu.Lock()
		convoAgent, convoSID = st.agent, st.sid
		st.mu.Unlock()
	} else if st := s.convos.peek(sess.ID); st != nil {
		st.mu.Lock()
		convoAgent, convoSID = st.agent, st.sid
		st.mu.Unlock()
	}

	tmuxSock := tmuxSocketOf(sess)
	tmuxSID := sess.CurrentTmuxSessionID()
	tmuxName := sess.CurrentTmuxSession()

	// Inspect live pane process state BEFORE signaling/respawning so we can:
	// (1) verify target agent/session identity (P1-3),
	// (2) distinguish interactive shell vs /bin/sh -c wrapper (P1-1),
	// (3) preserve runtime CLI flags (P1-4), and
	// (4) scope intentional-restart suppression to exact oldPID (P1-6).
	var inspected *tmuxRestartPaneInspect
	if ops != nil && ops.tmuxInspectPane != nil {
		pi, ierr := ops.tmuxInspectPane(ctx, sess, pane)
		if ierr != nil {
			writeError(w, http.StatusBadGateway, "tmux_unavailable", "could not inspect tmux pane")
			return
		}
		inspected = pi
	} else if ops == nil {
		ires, ierr := sshx.Exec(ctx, sess.Client(), tmuxInspectRestartPaneCommand(tmuxSock, tmuxSID, tmuxName, pane), restartTmuxInspectOutMax, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
		if ierr != nil {
			if errors.Is(ierr, sshx.ErrBusy) {
				writeError(w, http.StatusServiceUnavailable, "busy", "host connection is busy")
				return
			}
			writeError(w, http.StatusBadGateway, "tmux_unavailable", "could not inspect tmux pane")
			return
		}
		inspected = parseTmuxRestartPaneInspect(ires.Out)
	}

	if inspected == nil {
		writeError(w, http.StatusBadGateway, "tmux_unavailable", "could not inspect tmux pane process")
		return
	}
	if !inspected.Found {
		writeError(w, http.StatusNotFound, "pane_not_found", "pane not found in tmux session")
		return
	}

	// Determine live agent kind strictly from live process detection when a
	// foreground non-shell process is active (never falling back to stale
	// tmuxWatch summary when an arbitrary command like `vim CLAUDE.md` is live).
	liveKind, liveKindOK := normalizeRestartAgentKind(inspected.AgentKind)
	if !liveKindOK && len(inspected.Argv) > 0 {
		if k := inferRestartKindFromProc("", inspected.Argv); k != "" {
			liveKind, liveKindOK = k, true
		}
	}

	var kind string
	if inspected.FgNonShell {
		if !liveKindOK {
			writeError(w, http.StatusConflict, "agent_changed", "another foreground command is running in this pane")
			return
		}
		if reqKind != "" && liveKind != reqKind {
			writeError(w, http.StatusConflict, "agent_changed", "another agent is now running in this pane")
			return
		}
		kind = liveKind
	} else {
		if !liveKindOK && hasPane {
			liveKind, liveKindOK = normalizeRestartAgentKind(paneAg.Agent)
		}
		if liveKindOK {
			if reqKind != "" && liveKind != reqKind {
				writeError(w, http.StatusConflict, "agent_changed", "another agent is now running in this pane")
				return
			}
			kind = liveKind
		} else if reqKind != "" {
			kind = reqKind
		} else if k, ok := normalizeRestartAgentKind(convoAgent); ok {
			kind = k
		} else {
			writeError(w, http.StatusUnprocessableEntity, "unsupported_agent", "in-place restart is not supported for this agent")
			return
		}
	}

	if reqSession != "" && !restartSessionIDValid(kind, reqSession) {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid session id for agent kind")
		return
	}

	liveSID := ""
	if inspected != nil && len(inspected.Argv) > 0 {
		liveSID = extractRestartSessionFromArgv(kind, inspected.Argv)
	}
	if liveSID == "" && hasPane {
		paneKind, _ := normalizeRestartAgentKind(paneAg.Agent)
		if (paneKind == "" || paneKind == kind) && restartSessionIDValid(kind, paneAg.Session) {
			liveSID = paneAg.Session
		}
	}
	if liveSID == "" && (convoAgent == "" || convoAgent == kind) && restartSessionIDValid(kind, convoSID) {
		liveSID = convoSID
	}
	if inspected != nil && inspected.FgNonShell && liveSID != "" && reqSession != "" && !strings.EqualFold(liveSID, reqSession) {
		writeError(w, http.StatusConflict, "session_changed", "a different session is now running in this pane")
		return
	}

	resumeID := liveSID
	if resumeID == "" {
		resumeID = reqSession
	}
	if resumeID == "" {
		writeError(w, http.StatusConflict, "no_agent_session", "agent has no resumable session yet")
		return
	}

	if kind == "agy" {
		if requireIdle {
			if busy, extra := s.checkAgyRestartIdleGuard(ctx, sess, pane, resumeID, restartSharedServer || sharedServerPreRestart); busy {
				writeErrorExtra(w, http.StatusConflict, "agent_busy_confirm",
					"Antigravity session has active work or uses a shared CLI server; confirm before restarting",
					extra)
				return
			}
			if hasPane && (isAgyStatusBusy(paneAg.Status) || paneAg.Bg == "running" || paneAg.BgCmds > 0) {
				subCnt := 0
				if paneAg.Bg == "running" {
					subCnt = paneAg.BgN
					if subCnt <= 0 {
						subCnt = 1
					}
				}
				writeErrorExtra(w, http.StatusConflict, "agent_busy_confirm",
					"Antigravity session has active work or uses a shared CLI server; confirm before restarting",
					map[string]any{
						"turn_active":                isAgyStatusBusy(paneAg.Status),
						"active_subagents":           subCnt,
						"bg_cmds":                    paneAg.BgCmds,
						"shared_server":              false,
						"shared_server_active_turns": 0,
					})
				return
			}
		}
		if restartSharedServer {
			if err := s.restartAgySharedServer(ctx, sess); err != nil {
				writeError(w, http.StatusBadGateway, "shared_server_restart_failed", "could not restart shared Antigravity CLI server")
				return
			}
		}
	}

	cwd := ""
	if inspected != nil && inspected.Cwd != "" {
		cwd = inspected.Cwd
	} else if hasPane && paneAg.Cwd != "" {
		cwd = paneAg.Cwd
	} else if inspected != nil && inspected.PanePath != "" {
		cwd = inspected.PanePath
	}

	var fgArgv []string
	if inspected != nil && len(inspected.Argv) > 0 {
		fgArgv = inspected.Argv
	}
	keptFlags := s.resolveRestartKeptFlags(ctx, sess, "", pane, kind, resumeID, fgArgv)

	how := agentStart{
		resume:     resumeID,
		extraFlags: keptFlags,
	}
	home := ""
	if ops == nil {
		if kind == "claude" {
			how.claudeVersion = s.claudeVersionForStart(ctx, sess)
			if src, ferr := s.findForkSourcePath(ctx, sess, "claude", resumeID); ferr == nil && src != "" {
				if cfgDir, ok := claudeConfigDirFromLog(src); ok {
					home = cfgDir
				}
			}
			if mgr := s.CorraldManager(); mgr != nil {
				if tgt, ok := mgr.PermissionHookTargetForHost(sess.OwnerID, sess.HostID); ok {
					how.permHookBin = tgt.BinPath
					how.permHookSocket = tgt.SocketPath
					how.permHookSubagent = tgt.SupportsSubagent
					if tgt.SupportsSubagent {
						how.permHookSubagentHold = s.subagentPermHoldSeconds(ctx, sess.OwnerID)
					}
					if tok, terr := s.permHooks.mintLaunchToken(permLaunchTarget{
						OwnerID:       sess.OwnerID,
						HostID:        sess.HostID,
						TmuxSession:   tmuxName,
						TmuxSessionID: tmuxSID,
						TmuxSocket:    tmuxSock,
						Pane:          pane,
					}); terr == nil {
						how.permHookLaunch = tok
					}
				}
			}
		} else if kind == "codex" {
			if src, _, ferr := s.forkSource(ctx, sess, "codex", resumeID); ferr == nil && src != "" {
				home = codexHomeFromLog(src)
			}
		} else if kind == "devin" {
			if mgr := s.CorraldManager(); mgr != nil {
				if admitted, liveVer, liveBin, cfgHash := s.probeLiveDevinForLaunch(ctx, sess.OwnerID, sess.HostID, sess.Client()); admitted {
					if tgt, ok := mgr.PermissionHookTargetForHost(sess.OwnerID, sess.HostID); ok && tgt.SupportsDevin {
						how.permHookBin = tgt.BinPath
						how.permHookSocket = tgt.SocketPath
						how.devinLiveVersion = liveVer
						how.devinLiveBin = liveBin
						how.devinConfigHash = cfgHash
						if tok, terr := s.permHooks.mintLaunchToken(permLaunchTarget{
							OwnerID:       sess.OwnerID,
							HostID:        sess.HostID,
							TmuxSession:   tmuxName,
							TmuxSessionID: tmuxSID,
							TmuxSocket:    tmuxSock,
							Pane:          pane,
						}); terr == nil {
							how.permHookLaunch = tok
						}
					}
				}
			}
		}
	}

	var expectedPanePID, expectedFgPGID int
	var oldPID int64
	if inspected != nil {
		expectedPanePID = inspected.PanePID
		expectedFgPGID = inspected.FgPGID
		if inspected.AgentPID > 0 {
			oldPID = int64(inspected.AgentPID)
		} else if inspected.FgPGID > 0 {
			oldPID = int64(inspected.FgPGID)
		}
	}

	// Exact serverKey matching tmuxWatch & exitedAgentManager.
	srvKey := ""
	if _, _, srvPID, ok := s.tmuxWatch.serverIdentityOf(sess.ID); ok && srvPID != "" {
		srvKey = tmuxSeenServerKey(sess.HostConfig, tmuxSock, srvPID)
	}
	if srvKey == "" {
		if srvPID, _ := sess.CurrentTmuxServerIdentity(); srvPID != "" {
			srvKey = tmuxSeenServerKey(sess.HostConfig, tmuxSock, srvPID)
		}
	}
	if srvKey == "" {
		srvKey = sess.Info().InboxServerKey
	}

	// Re-check idle guard right before stopping/unbinding so a turn that began
	// during the 1-4s resolveRestartKeptFlags screen/models read is still protected.
	if kind == "agy" && requireIdle {
		if busy, extra := s.checkAgyRestartIdleGuard(ctx, sess, pane, resumeID, restartSharedServer || sharedServerPreRestart); busy {
			if how.permHookLaunch != "" {
				s.permHooks.removeLaunch(how.permHookLaunch)
			}
			writeErrorExtra(w, http.StatusConflict, "agent_busy_confirm",
				"Antigravity session has active work or uses a shared CLI server; confirm before restarting",
				extra)
			return
		}
	}

	s.markIntentionalRestart(sess.OwnerID, sess.HostID, srvKey, pane, oldPID, restartSuppressTTL)
	if oldPID > 0 {
		// tmuxRestartPaneCommand stops oldPID and launches the new process in one
		// SSH command; immediately require exact oldPID match so a fast procPID==0
		// crash of the newly started process is never suppressed.
		s.markRestartNewLaunching(sess.OwnerID, sess.HostID, srvKey, pane)
	}
	s.unbindConvoPIDForRestart(sess, pane)

	cmd := tmuxRestartPaneCommand(tmuxSock, tmuxSID, tmuxName, pane, cwd, kind, home, how, expectedPanePID, expectedFgPGID)
	var out []byte
	var execErr error
	if ops != nil && ops.tmuxRestartPane != nil {
		out, execErr = ops.tmuxRestartPane(ctx, sess, cmd)
	} else {
		res, err := sshx.Exec(ctx, sess.Client(), cmd, 16<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
		out, execErr = res.Out, err
	}
	if execErr != nil {
		if how.permHookLaunch != "" {
			s.permHooks.removeLaunch(how.permHookLaunch)
		}
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = execErr.Error()
		}
		if strings.Contains(msg, "agent_changed") {
			s.clearIntentionalRestart(sess.OwnerID, sess.HostID, srvKey, pane)
			writeError(w, http.StatusConflict, "agent_changed", "another process is now running in this pane")
			return
		}
		s.tightenIntentionalRestart(sess.OwnerID, sess.HostID, srvKey, pane, restartDrainSuppressTTL)
		if errors.Is(execErr, sshx.ErrBusy) {
			writeError(w, http.StatusServiceUnavailable, "busy", "host connection is busy")
			return
		}
		if strings.Contains(msg, "pane_not_found") {
			writeError(w, http.StatusNotFound, "pane_not_found", "pane not found in tmux session")
			return
		}
		if strings.Contains(msg, "quit_timeout") {
			writeError(w, http.StatusConflict, "quit_timeout", "previous agent process did not exit in time")
			return
		}
		writeError(w, http.StatusUnprocessableEntity, "restart_failed", truncate(maskSecrets(msg), 400))
		return
	}

	s.tightenIntentionalRestart(sess.OwnerID, sess.HostID, srvKey, pane, restartDrainSuppressTTL)

	if kind == "devin" && how.permHookLaunch != "" && ops == nil {
		s.registerDevinLaunchBinding(ctx, sess, how, "tmux", "", "", "", tmuxSock, tmuxName, tmuxSID, pane, true)
	}
	if kind == "agy" {
		s.recordAgyLaunchBinding(ctx, sess.OwnerID, sess.HostID, resumeID, pane)
	}

	s.tmuxWatch.nudge(sess.ID)
	if s.observer != nil {
		s.observer.WakeHost(sess.OwnerID, sess.HostID)
	}
	if s.events != nil {
		s.events.NotifyAgentsChanged(sess.OwnerID, sess.HostID)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"pane":    pane,
		"kind":    kind,
		"session": resumeID,
	})
}

// herdrPaneProcFallbackCommand is a read-only /proc fallback for older herdr
// daemons that lack pane.process_info RPC. Validated socket and pane are
// passed shell-quoted.
func herdrPaneProcFallbackCommand(socket, pane string) string {
	q := sshx.QuoteShell
	return `command -v python3 >/dev/null 2>&1 || exit 127
exec python3 -I -c ` + q(herdrPaneProcFallbackScript) + ` ` + q(socket) + ` ` + q(pane)
}

const herdrPaneProcFallbackScript = `import json, os, sys

sock = sys.argv[1]
pane = sys.argv[2]
uid = os.geteuid()
shell_names = {'sh', 'bash', 'zsh', 'fish', 'dash', 'ash', 'ksh', 'csh', 'tcsh', 'nu'}
shell_pid = 0
fg_pgid = 0
fg_procs = []

for name in os.listdir('/proc'):
    if not name.isdigit():
        continue
    pid = int(name)
    pdir = '/proc/' + name
    try:
        if os.stat(pdir).st_uid != uid:
            continue
        raw_env = open(pdir + '/environ', 'rb').read()
    except Exception:
        continue
    esock = ''
    epane = ''
    for item in raw_env.split(b'\x00'):
        if item.startswith(b'HERDR_SOCKET_PATH='):
            esock = item[18:].decode('utf-8', 'replace')
        elif item.startswith(b'HERDR_PANE_ID='):
            epane = item[14:].decode('utf-8', 'replace')
    if epane != pane or (sock and esock and esock != sock):
        continue
    try:
        stat_s = open(pdir + '/stat', 'rb').read().decode('utf-8', 'replace')
        rp = stat_s.rfind(')')
        if rp < 0:
            continue
        parts = stat_s[rp+2:].split()
        pgrp = int(parts[2])
        tpgid = int(parts[5])
        comm = open(pdir + '/comm', 'rb').read().decode('utf-8', 'replace').strip()
        raw_cmd = open(pdir + '/cmdline', 'rb').read()
        argv = [x.decode('utf-8', 'replace') for x in raw_cmd.split(b'\x00') if x]
        cwd = ''
        try:
            cwd = os.readlink(pdir + '/cwd')
        except Exception:
            pass
    except Exception:
        continue
    if comm.lstrip('-') in shell_names and (shell_pid == 0 or pid < shell_pid):
        shell_pid = pid
    if tpgid > 1 and pgrp == tpgid:
        fg_pgid = tpgid
        if comm.lstrip('-') not in shell_names:
            fg_procs.append({'pid': pid, 'name': comm, 'argv': argv, 'cwd': cwd})

sys.stdout.write(json.dumps({
    'pane_id': pane,
    'shell_pid': shell_pid,
    'foreground_process_group_id': fg_pgid,
    'foreground_processes': fg_procs,
}))
`

func parseHerdrPaneProcFallback(pane string, raw []byte) *herdr.PaneProcessInfoResult {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	var res herdr.PaneProcessInfoResult
	if json.Unmarshal(raw, &res) != nil {
		return nil
	}
	if res.PaneID == "" {
		res.PaneID = pane
	}
	return &res
}

// tmuxInspectRestartPaneCommand is a fixed read-only python3 -I script that
// inspects a verified tmux pane's pane_pid, whether pane_pid is a true
// interactive user shell (vs Corral's /bin/sh -c wrapper), and the live
// foreground process's agent kind, argv, cwd, and pgid.
func tmuxInspectRestartPaneCommand(sock, tmuxSID, tmuxName, pane string) string {
	q := sshx.QuoteShell
	sock = sanitizeTmuxSocketArg(sock)
	target := ""
	if tmuxSID != "" && tmuxSessionIDRE.MatchString(tmuxSID) {
		target = tmuxSID
	} else if tmuxName != "" && validTmuxSessionName(tmuxName) {
		target = tmuxName
	}
	return `command -v python3 >/dev/null 2>&1 || exit 127
exec python3 -I -c ` + q(tmuxInspectRestartPaneScript) + ` ` + q(sock) + ` ` + q(target) + ` ` + q(pane)
}

const tmuxInspectRestartPaneScript = `import json, os, subprocess, sys

sock = sys.argv[1]
target = sys.argv[2]
pane = sys.argv[3]
uid = os.geteuid()
shell_names = {'sh', 'bash', 'zsh', 'fish', 'dash', 'ash', 'ksh', 'csh', 'tcsh', 'nu'}

PATH = os.path.expanduser('~/.local/bin') + ':' + os.path.expanduser('~/bin') + ':/opt/homebrew/bin:/usr/local/bin:' + os.environ.get('PATH', '')
env = dict(os.environ, PATH=PATH)
env.pop('TMUX', None)
env.pop('TMUX_PANE', None)

tcmd = ['tmux', '-u']
if sock.startswith('/'):
    tcmd += ['-S', sock]
elif sock:
    tcmd += ['-L', sock]

r = subprocess.run(
    tcmd + ['display-message', '-p', '-t', pane, '#{session_id}\t#{pane_id}\t#{pane_pid}\t#{pane_tty}\t#{pane_current_command}\t#{pane_current_path}\t#{pane_dead}'],
    capture_output=True, timeout=5, env=env,
)
if r.returncode != 0:
    sys.stdout.write(json.dumps({'found': False}))
    sys.exit(0)

parts = r.stdout.decode('utf-8', 'replace').rstrip('\r\n').split('\t')
if len(parts) < 7:
    sys.stdout.write(json.dumps({'found': False}))
    sys.exit(0)

got_sid, got_pane, pane_pid_s, pane_tty, pane_cmd, pane_path, pane_dead_s = parts[:7]
if got_pane != pane or (target.startswith('$') and got_sid != target):
    sys.stdout.write(json.dumps({'found': False}))
    sys.exit(0)

pane_pid = int(pane_pid_s) if pane_pid_s.isdigit() else 0
pane_dead = pane_dead_s == '1'

def read_argv(pid):
    try:
        raw = open(f'/proc/{pid}/cmdline', 'rb').read()
        return [x.decode('utf-8', 'replace') for x in raw.split(b'\x00') if x]
    except Exception:
        return []

def read_comm(pid):
    try:
        return open(f'/proc/{pid}/comm', 'rb').read().decode('utf-8', 'replace').strip()
    except Exception:
        return ''

def is_interactive_shell_proc(comm, argv):
    c = comm.lstrip('-')
    if c not in shell_names:
        return False
    for a in argv[1:]:
        if a == '--':
            break
        if a in ('-c', '-lc', '-cl') or (a.startswith('-') and not a.startswith('--') and 'c' in a[1:]):
            return False
    for a in argv:
        if '_corral_run' in a:
            return False
    return True

def match_agent_exec(name):
    base = os.path.basename((name or '').strip()).lstrip('-').lower()
    if not base:
        return ''
    if base in ('claude', 'claude-code'):
        return 'claude'
    if base == 'codex' or base.startswith((
        'codex-x86_64-', 'codex-aarch64-', 'codex-arm64-',
        'codex-linux-', 'codex-darwin-',
    )):
        return 'codex'
    if base in ('agy', 'antigravity', 'antigravity-cli'):
        return 'agy'
    if base == 'opencode' or base.startswith((
        'opencode-linux-', 'opencode-darwin-', 'opencode-x64', 'opencode-arm64',
    )):
        return 'opencode'
    if base in ('devin', 'devin-cli'):
        return 'devin'
    return ''

def detect_kind(comm, argv):
    k = match_agent_exec(comm)
    if k:
        return k
    if not argv:
        return ''
    base0 = os.path.basename((argv[0] or '').strip()).lstrip('-').lower()
    k = match_agent_exec(base0)
    if k:
        return k
    idx = 1
    if base0 == 'env':
        while idx < len(argv):
            a = argv[idx]
            if a == '--':
                idx += 1
                break
            if a.startswith('-') or '=' in a:
                idx += 1
                continue
            break
        if idx >= len(argv):
            return ''
        base0 = os.path.basename((argv[idx] or '').strip()).lstrip('-').lower()
        k = match_agent_exec(base0)
        if k:
            return k
        idx += 1
    if base0 in ('node', 'nodejs', 'bun', 'deno', 'python', 'python3'):
        while idx < len(argv):
            a = argv[idx]
            if a == '--':
                idx += 1
                return match_agent_exec(argv[idx]) if idx < len(argv) else ''
            if a in ('-', '-c', '-e', '-m', '--eval', '--print') or a.startswith('--eval=') or a.startswith('--print='):
                return ''
            if a in ('-r', '--require', '--import', '--loader', '-C', '--conditions'):
                idx += 2
                continue
            if a.startswith('-'):
                idx += 1
                continue
            return match_agent_exec(a)
    return ''

def read_stat_fields(pid):
    try:
        st = open(f'/proc/{pid}/stat', 'rb').read().decode('utf-8', 'replace')
        rp = st.rfind(')')
        if rp < 0:
            return None
        sp = st[rp+2:].split()
        if len(sp) < 6:
            return None
        return int(sp[2]), int(sp[4]), int(sp[5])  # pgrp, tty_nr, tpgid
    except Exception:
        return None

pane_comm = read_comm(pane_pid) or pane_cmd
pane_argv = read_argv(pane_pid)
is_inter_shell = (not pane_dead) and is_interactive_shell_proc(pane_comm, pane_argv)

pane_tty_rdev = 0
if pane_tty:
    try:
        pane_tty_rdev = os.stat(pane_tty).st_rdev
    except Exception:
        pane_tty_rdev = 0
if pane_tty_rdev <= 0 and pane_pid > 0:
    sf = read_stat_fields(pane_pid)
    if sf and sf[1] > 0:
        pane_tty_rdev = sf[1]

fg_pgid = 0
fg_non_shell = False
agent_pid = 0
agent_kind = ''
agent_argv = []
agent_cwd = ''

if not pane_dead and (pane_tty_rdev > 0 or pane_tty):
    for name in os.listdir('/proc'):
        if not name.isdigit():
            continue
        pid = int(name)
        pdir = '/proc/' + name
        try:
            if os.stat(pdir).st_uid != uid:
                continue
            sf = read_stat_fields(pid)
            if not sf:
                continue
            pgrp, tty_nr, tpgid = sf
            if pane_tty_rdev > 0:
                if tty_nr != pane_tty_rdev:
                    continue
            else:
                matched_fd = False
                for fdn in ('0', '1', '2'):
                    try:
                        if os.readlink(pdir + '/fd/' + fdn) == pane_tty:
                            matched_fd = True
                            break
                    except Exception:
                        pass
                if not matched_fd:
                    continue
        except Exception:
            continue
        if tpgid <= 1 or pgrp != tpgid:
            continue
        if is_inter_shell and pgrp == pane_pid:
            continue
        comm = read_comm(pid)
        argv = read_argv(pid)
        if is_interactive_shell_proc(comm, argv):
            continue
        fg_pgid = tpgid
        fg_non_shell = True
        k = detect_kind(comm, argv)
        if k and (not agent_kind or pid < agent_pid):
            agent_kind = k
            agent_pid = pid
            agent_argv = argv
            try:
                agent_cwd = os.readlink(pdir + '/cwd')
            except Exception:
                agent_cwd = ''
        elif not agent_kind and not agent_argv:
            agent_pid = pid
            agent_argv = argv
            try:
                agent_cwd = os.readlink(pdir + '/cwd')
            except Exception:
                pass

sys.stdout.write(json.dumps({
    'found': True,
    'pane_pid': pane_pid,
    'pane_dead': pane_dead,
    'pane_path': pane_path,
    'is_interactive_shell': is_inter_shell,
    'fg_pgid': fg_pgid,
    'agent_pid': agent_pid,
    'agent_kind': agent_kind,
    'fg_non_shell': fg_non_shell,
    'argv': agent_argv,
    'cwd': agent_cwd,
}))
`

func parseTmuxRestartPaneInspect(raw []byte) *tmuxRestartPaneInspect {
	var res tmuxRestartPaneInspect
	if json.Unmarshal(raw, &res) != nil {
		return nil
	}
	return &res
}

// killPaneFgGroupCommand sends SIGTERM then SIGKILL to -fgPGID ONLY after
// verifying fgPGID > 1, shellPID > 1, fgPGID != shellPID, and that /proc/fgPGID
// is owned by the current SSH user. Uses POSIX `kill -SIG "-$pgid"` without
// `--` so Debian/Ubuntu dash never fails with `Illegal number: -`.
func killPaneFgGroupCommand(shellPID, fgPGID int) string {
	script := `spid=$1 pgid=$2
case "$spid" in ''|*[!0-9]*) exit 1;; esac
case "$pgid" in ''|*[!0-9]*) exit 1;; esac
[ "$spid" -gt 1 ] && [ "$pgid" -gt 1 ] && [ "$pgid" -ne "$spid" ] || exit 1
[ -O "/proc/$pgid" ] || exit 0
kill -TERM "-$pgid" 2>/dev/null || true
sleep 0.5
if kill -0 "-$pgid" 2>/dev/null; then
  kill -KILL "-$pgid" 2>/dev/null || true
fi`
	return "/bin/sh -c " + sshx.QuoteShell(script) + " corral " + strconv.Itoa(shellPID) + " " + strconv.Itoa(fgPGID)
}

// tmuxRestartPaneCommand builds an atomic POSIX shell script that restarts a
// running agent in place inside verified tmux pane %N without closing the pane
// or altering split layout. Distinguishes true interactive shells from
// non-interactive `/bin/sh -c` wrappers (taking `respawn-pane -k` for wrappers
// and direct-exec panes), verifies no foreground process remains before
// send-keys, and uses dash-safe `kill -SIG "-$fg_pgid"` syntax (no `--`).
func tmuxRestartPaneCommand(sock, tmuxSID, tmuxName, pane, cwd, kind, home string, how agentStart, expectedPanePID, expectedFgPGID int) string {
	q := sshx.QuoteShell
	sock = sanitizeTmuxSocketArg(sock)
	cmdBin := kind
	if kind == "devin" && how.devinLiveBin != "" {
		cmdBin = how.devinLiveBin
	}

	// Build inline command line for interactive-shell panes AND exec command for respawn-pane.
	envPrefix := ""
	if kind == "devin" && how.permHookLaunch != "" && how.permHookSocket != "" {
		envPrefix += devinhook.EnvLaunchToken + "=" + q(how.permHookLaunch) + " " + devinhook.EnvSocketPath + "=" + q(how.permHookSocket) + " "
	}
	if home != "" {
		if kind == "claude" {
			envPrefix += "CLAUDE_CONFIG_DIR=" + q(home) + " "
		} else if kind == "codex" {
			envPrefix += "CODEX_HOME=" + q(home) + " "
		}
	}
	var quotedArgs strings.Builder
	for _, a := range agentArgs(kind, how) {
		quotedArgs.WriteByte(' ')
		quotedArgs.WriteString(q(a))
	}
	shellLine := envPrefix + q(cmdBin) + quotedArgs.String()
	execRun := envPrefix + "exec " + q(cmdBin) + quotedArgs.String()
	postProfile := agentSupplementPathBody + "\nexport PATH\nunset _corral_run\n" + execRun
	respawnInner := `/bin/sh -c 'export _corral_run="$1"; exec "${SHELL:-/bin/sh}" -lc "$2"' corral ` + q(postProfile) + ` 'exec /bin/sh -c "$_corral_run"'`

	target := ""
	if tmuxSID != "" && tmuxSessionIDRE.MatchString(tmuxSID) {
		target = tmuxSID
	} else if tmuxName != "" && validTmuxSessionName(tmuxName) {
		target = tmuxName
	}

	expPaneStr := ""
	if expectedPanePID > 0 {
		expPaneStr = strconv.Itoa(expectedPanePID)
	}
	expFgStr := ""
	if expectedFgPGID > 0 {
		expFgStr = strconv.Itoa(expectedFgPGID)
	}

	outer := agentExtraPathSh + "\nexport PATH\nunset TMUX TMUX_PANE\ntsock=" + q(sock) + "\n" + tmuxCmdHelperSh + `
target=` + q(target) + `
pane=` + q(pane) + `
want_cwd=` + q(cwd) + `
shell_cmd=` + q(shellLine) + `
respawn_cmd=` + q(respawnInner) + `
exp_pane_pid=` + q(expPaneStr) + `
exp_fg_pgid=` + q(expFgStr) + `

info=$(tcmd display-message -p -t "$pane" '#{session_id}	#{pane_id}	#{pane_pid}	#{pane_tty}	#{pane_current_command}	#{pane_current_path}	#{pane_dead}' 2>/dev/null) || { echo pane_not_found; exit 2; }
IFS='	' read -r got_sid got_pane pane_pid pane_tty pane_cmd pane_path pane_dead <<EOF
$info
EOF
[ "$got_pane" = "$pane" ] || { echo pane_not_found; exit 2; }
if [ -n "$target" ]; then
  case "$target" in
    '$'[0-9]*) [ "$got_sid" = "$target" ] || { echo pane_not_found; exit 2; } ;;
  esac
fi
if [ -n "$exp_pane_pid" ] && [ "$pane_pid" != "$exp_pane_pid" ]; then
  echo agent_changed
  exit 5
fi

dir="$want_cwd"
[ -n "$dir" ] || dir="$pane_path"
[ -n "$dir" ] || dir="$HOME"

pane_comm=$(cat "/proc/$pane_pid/comm" 2>/dev/null | tr -d '\n' || true)
[ -n "$pane_comm" ] || pane_comm="$pane_cmd"
is_shell=0
case "${pane_comm#-}" in
  sh|bash|zsh|fish|dash|ash|ksh|csh|tcsh|nu)
    is_shell=1
    if [ -r "/proc/$pane_pid/cmdline" ]; then
      if tr '\0' '\n' <"/proc/$pane_pid/cmdline" 2>/dev/null | grep -Eq '^(-c|-lc|-cl|-[^-]*c[^-]*)$|_corral_run'; then
        is_shell=0
      fi
    fi
    ;;
esac

pane_tty_nr=0
if [ -r "/proc/$pane_pid/stat" ]; then
  _pst=$(tr '\n' ' ' <"/proc/$pane_pid/stat" 2>/dev/null || true)
  _prest=${_pst##*) }
  pane_tty_nr=$(printf '%s' "$_prest" | cut -d' ' -f5)
fi

find_fg_pgid() {
  for d in /proc/[0-9]*; do
    [ -O "$d" ] || continue
    st=$(tr '\n' ' ' <"$d/stat" 2>/dev/null || true)
    [ -n "$st" ] || continue
    rest=${st##*) }
    pg=$(printf '%s' "$rest" | cut -d' ' -f3)
    tnr=$(printf '%s' "$rest" | cut -d' ' -f5)
    tp=$(printf '%s' "$rest" | cut -d' ' -f6)
    [ "$tnr" = "$pane_tty_nr" ] || continue
    case "$tp" in ''|*[!0-9]*) continue;; esac
    if [ "$tp" -gt 1 ] && [ "$pg" = "$tp" ] && [ "$tp" -ne "$pane_pid" ]; then
      printf '%s\n' "$tp"
      return 0
    fi
  done
  return 1
}

if [ "$pane_dead" != "1" ] && [ "$is_shell" = "1" ]; then
  case "$pane_tty_nr" in ''|*[!0-9]*) pane_tty_nr=0;; esac
  if [ "$pane_tty_nr" -le 0 ]; then
    echo quit_timeout
    exit 6
  fi
  fg_pgid=$(find_fg_pgid || true)
  if [ -n "$exp_fg_pgid" ] && [ -n "$fg_pgid" ] && [ "$fg_pgid" != "$exp_fg_pgid" ]; then
    echo agent_changed
    exit 5
  fi
  if [ -z "$exp_fg_pgid" ] && [ -n "$exp_pane_pid" ] && [ -n "$fg_pgid" ]; then
    echo agent_changed
    exit 5
  fi
  if [ -n "$fg_pgid" ]; then
    case "$fg_pgid" in ''|*[!0-9]*) echo bad_pgid; exit 5;; esac
    [ "$fg_pgid" -gt 1 ] && [ "$fg_pgid" -ne "$pane_pid" ] || { echo bad_pgid; exit 5; }
    kill -INT "-$fg_pgid" 2>/dev/null || true
    i=0
    while [ "$i" -lt 8 ]; do
      sleep 0.25
      kill -0 "-$fg_pgid" 2>/dev/null || break
      i=$((i + 1))
    done
    if kill -0 "-$fg_pgid" 2>/dev/null; then
      kill -TERM "-$fg_pgid" 2>/dev/null || true
      sleep 0.4
      if kill -0 "-$fg_pgid" 2>/dev/null; then
        kill -KILL "-$fg_pgid" 2>/dev/null || true
        sleep 0.2
      fi
    fi
  fi
  still_fg=$(find_fg_pgid || true)
  if [ -n "$still_fg" ]; then
    echo quit_timeout
    exit 6
  fi
  line="cd -- '$(printf '%s' "$dir" | sed "s/'/'\\\\''/g")' && $shell_cmd"
  tcmd send-keys -l -t "$pane" -- "$line" || exit 3
  tcmd send-keys -t "$pane" Enter || exit 3
  echo restarted_shell
else
  tcmd respawn-pane -k -t "$pane" -c "$dir" "$respawn_cmd" || exit 4
  echo restarted_respawn
fi
`
	return "/bin/sh -c " + q(outer)
}
