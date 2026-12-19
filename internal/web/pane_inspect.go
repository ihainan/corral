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
	"time"

	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sshx"
)

var (
	// launchFlagTokenRE redacts the launch token value after any spelling
	// accepted by Go's flag parser (-launch, --launch, -launch=..., --launch=...,
	// bare, single/double-quoted flag or value, JSON-escaped, or shell-escaped
	// inside --settings JSON), replacing it with "…".
	launchFlagTokenRE = regexp.MustCompile(`((?:^|[\s'"\\,;(&|])--?launch(?:=|(?:\\*['"])*[ \t]+)(?:\\*['"])*)([^\s'"\\,}\]]+)`)
	launchJSONTokenRE = regexp.MustCompile(`("(?:launch_token|launchToken)"\s*:\s*")([^"]*)`)
	launchEnvTokenRE  = regexp.MustCompile(`((?:^|[\s'"\\,;(&|])CORRAL_DEVIN_LAUNCH=(?:\\*['"])*)([^\s'"\\,;&|]+)`)
)

// redactPermLaunchTokens masks Corral permission launch tokens in process
// command lines (both direct `-launch`/`--launch <token>` hook argv,
// `CORRAL_DEVIN_LAUNCH=<token>` shell env wrappers, and `--settings` JSON
// containing the inline PermissionRequest hook command) before returning them
// to the browser or logs.
func redactPermLaunchTokens(s string) string {
	if s == "" {
		return s
	}
	if strings.Contains(s, "-launch") {
		s = launchFlagTokenRE.ReplaceAllString(s, "${1}…")
	}
	if strings.Contains(s, "launch_token") || strings.Contains(s, "launchToken") {
		s = launchJSONTokenRE.ReplaceAllString(s, "${1}…")
	}
	if strings.Contains(s, "CORRAL_DEVIN_LAUNCH=") {
		s = launchEnvTokenRE.ReplaceAllString(s, "${1}…")
	}
	return s
}

func formatHerdrInspectProcs(procs []herdr.ProcessEntry) []paneInspectProc {
	if len(procs) == 0 {
		return nil
	}
	out := make([]paneInspectProc, 0, min(len(procs), 16))
	for _, pr := range procs {
		cmd := strings.TrimSpace(pr.Cmdline)
		if cmd == "" && len(pr.Argv) > 0 {
			cmd = strings.Join(pr.Argv, " ")
		}
		out = append(out, paneInspectProc{
			PID:     pr.PID,
			Name:    truncate(pr.Name, 64),
			Cmdline: truncate(redactPermLaunchTokens(cmd), 240),
			Cwd:     truncate(pr.Cwd, 200),
		})
		if len(out) >= 16 {
			break
		}
	}
	return out
}

// GET /api/sessions/{id}/pane-inspect?pane=<pane>
// Returns live foreground process information, Herdr agent detection rationale
// (agent.explain), and Git worktree context for a Herdr or tmux pane.
// Read-only; called on demand when the user opens the Session Info Card.

type paneInspectProc struct {
	PID     int    `json:"pid"`
	Name    string `json:"name"`
	Cmdline string `json:"cmdline,omitempty"`
	Cwd     string `json:"cwd,omitempty"`
}

type paneInspectRule struct {
	ID     string `json:"id"`
	State  string `json:"state,omitempty"`
	Region string `json:"region,omitempty"`
}

type paneInspectExplain struct {
	Agent         string            `json:"agent,omitempty"`
	Authority     string            `json:"authority,omitempty"`
	ScreenSkipped bool              `json:"screen_skipped,omitempty"`
	SkipReason    string            `json:"skip_reason,omitempty"`
	MatchedRules  []paneInspectRule `json:"matched_rules,omitempty"`
}

type paneInspectWorktree struct {
	Linked   bool   `json:"linked"`
	Branch   string `json:"branch,omitempty"`
	Path     string `json:"path,omitempty"`
	RepoName string `json:"repo_name,omitempty"`
	Total    int    `json:"total,omitempty"`
}

type paneInspectResponse struct {
	Mode      string               `json:"mode"`
	Pane      string               `json:"pane,omitempty"`
	ShellPID  int                  `json:"shell_pid,omitempty"`
	Zoomed    bool                 `json:"zoomed,omitempty"`
	Processes []paneInspectProc    `json:"processes,omitempty"`
	Explain   *paneInspectExplain  `json:"explain,omitempty"`
	Worktree  *paneInspectWorktree `json:"worktree,omitempty"`
}

func parseHerdrExplain(raw json.RawMessage) *paneInspectExplain {
	if len(raw) == 0 {
		return nil
	}
	var doc struct {
		Agent                 string `json:"agent"`
		ScreenSkipped         bool   `json:"screen_detection_skipped"`
		SkipReason            string `json:"screen_detection_skip_reason"`
		FullLifecycleHookAuth bool   `json:"full_lifecycle_hook_authority"`
		EvaluatedRules        []struct {
			ID      string `json:"id"`
			Matched bool   `json:"matched"`
			State   string `json:"state"`
			Region  string `json:"region"`
		} `json:"evaluated_rules"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return nil
	}
	out := &paneInspectExplain{
		Agent:         truncate(doc.Agent, 64),
		ScreenSkipped: doc.ScreenSkipped,
		SkipReason:    truncate(doc.SkipReason, 120),
	}
	if doc.FullLifecycleHookAuth {
		out.Authority = "hook"
	} else {
		out.Authority = "screen"
	}
	for _, r := range doc.EvaluatedRules {
		if !r.Matched || r.ID == "" {
			continue
		}
		out.MatchedRules = append(out.MatchedRules, paneInspectRule{
			ID:     truncate(r.ID, 64),
			State:  truncate(r.State, 32),
			Region: truncate(r.Region, 64),
		})
		if len(out.MatchedRules) >= 6 {
			break
		}
	}
	if out.Agent == "" && len(out.MatchedRules) == 0 && !out.ScreenSkipped {
		return nil
	}
	return out
}

const tmuxPaneInspectScript = `PATH="$HOME/.local/bin:$HOME/bin:$HOME/.cargo/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"
unset TMUX TMUX_PANE
sess=$1 pane=$2 sess_id=$3 tsock=$4
` + tmuxCmdHelperSh + `
[ -n "$sess" ] || [ -n "$sess_id" ] || exit 0
cur_id=""
if [ -n "$sess" ]; then
  us=$(printf '\037')
  esc=$(printf '%s' "$sess" | sed 's/\\/\\\\/g')
  while IFS= read -r line; do
    case "$line" in
      *"$us"*) id=${line%%"$us"*}; nm=${line#*"$us"}; [ "$nm" = "$sess" ] && { cur_id="$id"; break; } ;;
      *'\037'*) id=${line%%'\037'*}; nm=${line#*'\037'}; [ "$nm" = "$esc" ] && { cur_id="$id"; break; } ;;
    esac
  done <<EOF
$(tcmd list-sessions -F "#{session_id}${us}#{session_name}" 2>/dev/null)
EOF
fi
case "$cur_id" in
  '$'[0-9]*)
    case "${cur_id#\$}" in
      ''|*[!0-9]*) cur_id="" ;;
    esac
    ;;
  *) cur_id="" ;;
esac
if [ -n "$sess_id" ]; then
  [ "$cur_id" = "$sess_id" ] || exit 0
  target="$sess_id:"
else
  [ -n "$cur_id" ] || exit 0
  printf 'ID\t%s\n' "$cur_id"
  target="$cur_id:"
fi
if [ -n "$pane" ]; then
  panes=$(tcmd list-panes -s -t "$target" -F '#{pane_id}' 2>/dev/null) || exit 0
  in_sess=0
  while IFS= read -r p; do
    if [ "$p" = "$pane" ]; then
      in_sess=1
      break
    fi
  done <<EOF
$panes
EOF
  [ "$in_sess" = 1 ] || exit 0
  line=$(tcmd display-message -p -t "$pane" '#{pane_id}|#{pane_pid}|#{pane_tty}|#{pane_current_command}|#{window_zoomed_flag}' 2>/dev/null)
else
  line=$(tcmd display-message -p -t "$target" '#{pane_id}|#{pane_pid}|#{pane_tty}|#{pane_current_command}|#{window_zoomed_flag}' 2>/dev/null)
fi
[ -n "$line" ] || exit 0
printf 'pane\t%s\n' "$line"
tty=$(printf '%s' "$line" | cut -d'|' -f3)
[ -n "$tty" ] && [ -r /proc/self/stat ] || exit 0
tdev=${tty#/dev/}
ps -t "$tdev" -o pid=,comm=,args= 2>/dev/null | head -n 16 | while IFS= read -r row; do
  printf 'proc\t%s\n' "$row"
done`

func tmuxPaneInspectCommand(tmuxSession, tmuxSessionID, pane string) string {
	return tmuxPaneInspectCommandWithSocket(tmuxSession, tmuxSessionID, pane, "")
}

func tmuxPaneInspectCommandWithSocket(tmuxSession, tmuxSessionID, pane, sock string) string {
	if !tmuxSessionIDRE.MatchString(tmuxSessionID) {
		tmuxSessionID = ""
	}
	sock = sanitizeTmuxSocketArg(sock)
	return "sh -c " + sshx.QuoteShell(tmuxPaneInspectScript) + " corral " + sshx.QuoteShell(tmuxSession) + " " + sshx.QuoteShell(pane) + " " + sshx.QuoteShell(tmuxSessionID) + " " + sshx.QuoteShell(sock)
}

func parseTmuxPaneInspect(out []byte) paneInspectResponse {
	res, _ := parseTmuxPaneInspectWithID(out)
	return res
}

func parseTmuxPaneInspectWithID(out []byte) (paneInspectResponse, string) {
	res := paneInspectResponse{Mode: "tmux"}
	var sessionID string
	for _, raw := range strings.Split(string(out), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		kind, rest, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		switch kind {
		case "ID":
			cand := strings.TrimSpace(rest)
			if sessionID == "" && tmuxSessionIDRE.MatchString(cand) {
				sessionID = cand
			}
		case "pane":
			parts := strings.Split(rest, "|")
			if len(parts) >= 1 {
				res.Pane = parts[0]
			}
			if len(parts) >= 2 {
				res.ShellPID, _ = strconv.Atoi(parts[1])
			}
			if len(parts) >= 5 {
				res.Zoomed = parts[4] == "1"
			}
		case "proc":
			fields := strings.Fields(rest)
			if len(fields) < 2 {
				continue
			}
			pid, err := strconv.Atoi(fields[0])
			if err != nil || pid <= 0 {
				continue
			}
			name := fields[1]
			cmdline := strings.Join(fields[2:], " ")
			if cmdline == "" {
				cmdline = name
			}
			res.Processes = append(res.Processes, paneInspectProc{
				PID:     pid,
				Name:    truncate(name, 64),
				Cmdline: truncate(redactPermLaunchTokens(cmdline), 240),
			})
			if len(res.Processes) >= 16 {
				return res, sessionID
			}
		}
	}
	return res, sessionID
}

func (s *Server) apiPaneInspect(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.runningSession(w, r)
	if !ok {
		return
	}
	pane := strings.TrimSpace(r.URL.Query().Get("pane"))
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	switch sess.CurrentPersistence() {
	case "herdr":
		if !herdrPaneID.MatchString(pane) {
			writeError(w, http.StatusBadRequest, "bad_request", "valid pane id is required")
			return
		}
		socket := s.herdrSocks.get(sess.ID)
		if socket == "" {
			writeError(w, http.StatusConflict, "herdr_unavailable", "herdr is not available in this session")
			return
		}
		out := paneInspectResponse{Mode: "herdr", Pane: pane}
		var paneWS, paneCwd string
		if hp, ok := s.herdrSocks.paneDetail(sess.ID, pane); ok {
			paneWS = hp.WorkspaceID
			paneCwd = hp.WorkCwd()
		}

		// Dial helper (herdr closes connections on RPC errors such as not_git_worktree).
		withClient := func(fn func(*herdr.Client) error) {
			cl, err := herdr.DialWait(ctx, sess.Client(), socket, 4*time.Second)
			if err != nil {
				return
			}
			defer cl.Close()
			_ = fn(cl)
		}

		withClient(func(cl *herdr.Client) error {
			pi, err := cl.PaneProcessInfo(ctx, pane)
			if err != nil || pi == nil {
				return err
			}
			out.ShellPID = pi.ShellPID
			out.Processes = formatHerdrInspectProcs(pi.ForegroundProcesses)
			return nil
		})

		withClient(func(cl *herdr.Client) error {
			raw, err := cl.AgentExplain(ctx, pane)
			if err != nil {
				return err
			}
			out.Explain = parseHerdrExplain(raw)
			return nil
		})

		if paneWS != "" || paneCwd != "" {
			withClient(func(cl *herdr.Client) error {
				wl, err := cl.ListWorktrees(ctx, paneCwd, paneWS)
				if err != nil || wl == nil || len(wl.Worktrees) == 0 {
					return err
				}
				wt := &paneInspectWorktree{
					RepoName: truncate(wl.Source.RepoName, 80),
					Total:    len(wl.Worktrees),
				}
				if item := matchHerdrWorktree(wl.Worktrees, paneCwd, paneWS); item != nil {
					wt.Linked = item.IsLinkedWorktree
					wt.Branch = truncate(item.Branch, 80)
					wt.Path = truncate(item.Path, 200)
				}
				out.Worktree = wt
				return nil
			})
		}

		writeJSON(w, http.StatusOK, out)

	case "tmux":
		if pane != "" && !tmuxPaneID.MatchString(pane) {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid tmux pane id")
			return
		}
		boundID := sess.CurrentTmuxSessionID()
		res, err := sshx.Exec(ctx, sess.Client(), tmuxPaneInspectCommandWithSocket(sess.CurrentTmuxSession(), boundID, pane, tmuxSocketOf(sess)), 64<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
		if errors.Is(err, sshx.ErrBusy) {
			writeSSHChannelsBusy(w)
			return
		}
		if err != nil {
			writeError(w, http.StatusBadGateway, "inspect_failed", "could not inspect tmux pane")
			return
		}
		parsed, discoveredID := parseTmuxPaneInspectWithID(res.Out)
		if boundID == "" {
			if discoveredID == "" {
				writeJSON(w, http.StatusOK, paneInspectResponse{Mode: "tmux"})
				return
			}
			if !sess.SetTmuxSessionID(discoveredID) {
				writeError(w, http.StatusConflict, "session_mismatch", "the tmux session was renamed or replaced outside Corral")
				return
			}
		} else if discoveredID != "" && !sess.SetTmuxSessionID(discoveredID) {
			writeError(w, http.StatusConflict, "session_mismatch", "the tmux session was renamed or replaced outside Corral")
			return
		}
		writeJSON(w, http.StatusOK, parsed)

	default:
		writeJSON(w, http.StatusOK, paneInspectResponse{Mode: sess.CurrentPersistence()})
	}
}

// matchHerdrWorktree selects the worktree entry for a Herdr pane: exact
// path.Clean match on paneCwd first (so a linked worktree opened via `claude -w`
// inside an ordinary workspace wins over the main repo's open_workspace_id),
// falling back to open_workspace_id when the pane directory is outside any
// listed worktree path.
func matchHerdrWorktree(worktrees []herdr.WorktreeInfo, paneCwd, paneWS string) *herdr.WorktreeInfo {
	if paneCwd != "" {
		cleanCwd := path.Clean(paneCwd)
		for i := range worktrees {
			if worktrees[i].Path != "" && path.Clean(worktrees[i].Path) == cleanCwd {
				return &worktrees[i]
			}
		}
	}
	if paneWS != "" {
		for i := range worktrees {
			if worktrees[i].OpenWorkspaceID == paneWS {
				return &worktrees[i]
			}
		}
	}
	return nil
}
