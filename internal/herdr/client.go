// Package herdr talks to a herdr server running on a target host.
//
// herdr exposes a newline-delimited JSON API on a Unix socket owned by the user.
// We reach that socket through the SSH connection we already hold (OpenSSH's
// direct-streamlocal channel), so nothing extra has to be installed or opened
// on the host. Only the documented socket API is used, never herdr's internal
// client protocol, which herdr does not promise to keep stable.
package herdr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/herdr/wire"
	"github.com/ihainan/corral/internal/sshx"
)

// SessionInfo is one entry of `herdr session list --json`.
type SessionInfo struct {
	Name       string `json:"name"`
	Default    bool   `json:"default"`
	Running    bool   `json:"running"`
	SocketPath string `json:"socket_path"`
	SessionDir string `json:"session_dir"`
}

// DiscoverCommand prints herdr's session list. Fixed text: uses the same
// common-dir + login-shell PATH resolution as capability probing and launch so
// detection, discovery, and startup always agree on PATH.
var DiscoverCommand = "sh -c " + sshx.QuoteShell(
	sshx.LoginShellPathSh+
		`command -v herdr >/dev/null 2>&1 || { printf '{"missing":true}\n'; exit 0; }; herdr session list --json`,
) + " corral"

type discoverOutput struct {
	Missing  bool          `json:"missing"`
	Sessions []SessionInfo `json:"sessions"`
}

var ErrNotInstalled = errors.New("herdr is not installed on this host")

// Discover runs the session list on the host.
func Discover(ctx context.Context, c *ssh.Client) ([]SessionInfo, error) {
	out, err := sshx.Output(ctx, c, DiscoverCommand, sshx.MaxOutput)
	if err != nil {
		return nil, fmt.Errorf("herdr session list: %w", err)
	}
	var d discoverOutput
	if err := json.Unmarshal(out, &d); err != nil {
		return nil, fmt.Errorf("herdr session list: unexpected output")
	}
	if d.Missing {
		return nil, ErrNotInstalled
	}
	return d.Sessions, nil
}

// Snapshot is the subset of `session.snapshot` the gateway uses.
type Snapshot struct {
	Version          string               `json:"version"`
	ServerID         string               `json:"server_id,omitempty"`
	StartedAt        int64                `json:"started_at,omitempty"`
	FocusedWorkspace string               `json:"focused_workspace_id"`
	FocusedTab       string               `json:"focused_tab_id"` // (not from herdr 0.8: its workspace's active tab then)
	FocusedPane      string               `json:"focused_pane_id"`
	Workspaces       []Workspace          `json:"workspaces"`
	Tabs             []Tab                `json:"tabs"`
	Panes            []Pane               `json:"panes"`
	Agents           []Pane               `json:"agents"` // the panes that run a detected agent
	Layouts          []PaneLayoutSnapshot `json:"layouts,omitempty"`
	InputSeq         uint64               `json:"-"` // gateway foreground input seq captured before Snapshot RPC began
	EventSeq         uint64               `json:"-"` // gateway monotonic herdr event seq captured before Snapshot RPC began
	HasEventSeq      bool                 `json:"-"` // true when EventSeq was captured (including initial seq 0)
}

type PaneLayoutRect struct {
	X      int `json:"x"`
	Y      int `json:"y"`
	Width  int `json:"width"`
	Height int `json:"height"`
}

type PaneLayoutPane struct {
	PaneID  string         `json:"pane_id"`
	Focused bool           `json:"focused"`
	Rect    PaneLayoutRect `json:"rect"`
}

type PaneLayoutSnapshot struct {
	WorkspaceID   string           `json:"workspace_id,omitempty"`
	TabID         string           `json:"tab_id,omitempty"`
	Zoomed        bool             `json:"zoomed,omitempty"`
	FocusedPaneID string           `json:"focused_pane_id,omitempty"`
	Panes         []PaneLayoutPane `json:"panes,omitempty"`
}

type Workspace struct {
	ID          string `json:"workspace_id"`
	Label       string `json:"label"`
	Number      int    `json:"number"`
	AgentStatus string `json:"agent_status"`
	Focused     bool   `json:"focused"`
	ActiveTab   string `json:"active_tab_id"`
	TabCount    int    `json:"tab_count"`
	PaneCount   int    `json:"pane_count"`
}

type Tab struct {
	ID          string `json:"tab_id"`
	WorkspaceID string `json:"workspace_id"`
	Label       string `json:"label"`
	Number      int    `json:"number"`
	AgentStatus string `json:"agent_status"`
	Focused     bool   `json:"focused"`
	PaneCount   int    `json:"pane_count"`
}

type AgentSessionInfo struct {
	Source string `json:"source,omitempty"`
	Agent  string `json:"agent,omitempty"`
	Kind   string `json:"kind,omitempty"`
	Value  string `json:"value"`
}

type Pane struct {
	ID            string `json:"pane_id"`
	TabID         string `json:"tab_id"`
	WorkspaceID   string `json:"workspace_id"`
	Cols          int    `json:"cols,omitempty"`
	AgentStatus   string `json:"agent_status"`
	Agent         string `json:"agent,omitempty"`
	Name          string `json:"name,omitempty"`
	Cwd           string `json:"cwd"`
	ForegroundCwd string `json:"foreground_cwd,omitempty"`
	Focused       bool   `json:"focused"`
	Label         string `json:"label,omitempty"` // (the name given it, if one was: pane.rename)
	Title         string `json:"terminal_title_stripped,omitempty"`
	// AgentSession is the agent's own id for what runs there, as herdr's
	// integration reports it (Claude Code's session id, Codex's id/path, etc.).
	AgentSession *AgentSessionInfo `json:"agent_session,omitempty"`
	// Tokens are pane metadata tokens reported via pane.report_metadata.
	Tokens map[string]string `json:"tokens,omitempty"`
	// TerminalID names the terminal the pane runs (a new one when herdr or
	// the pane starts again); StateSeq is herdr's count of status changes
	// at its agent's last one. Together they tell one status of the pane's
	// from another, whatever the gateway saw meanwhile. (In the agents'
	// list only, and not from every herdr: "", 0 where not said.)
	TerminalID string `json:"terminal_id,omitempty"`
	StateSeq   int64  `json:"state_change_seq,omitempty"`
	// Exited / ExitCode / ExitSignal / ExitReason are populated when herdr
	// reports that the pane's agent or process has exited (optional; omitted
	// by older herdr versions).
	Exited     bool   `json:"exited,omitempty"`
	ExitCode   *int   `json:"exit_code,omitempty"`
	ExitSignal string `json:"exit_signal,omitempty"`
	ExitReason string `json:"exit_reason,omitempty"`
}

// WorkCwd returns the foreground program's working directory when reported by
// herdr (foreground_cwd), falling back to the shell's cwd when absent.
func (p Pane) WorkCwd() string {
	if p.ForegroundCwd != "" {
		return p.ForegroundCwd
	}
	return p.Cwd
}

// Status values herdr reports for agents.
const (
	StatusIdle    = "idle"
	StatusWorking = "working"
	StatusBlocked = "blocked" // waiting for the user
	StatusDone    = "done"
	// StatusGone is not herdr's: a transition to it reports a pane that
	// closed.
	StatusGone    = "gone"
	StatusUnknown = "unknown"
)

// Client is one connection to a herdr socket. herdr closes a connection after
// an error, so callers open short-lived clients for requests and a dedicated one
// for the event stream.
type Client struct {
	w *wire.Conn
	// redial opens another connection to the same herdr: herdr answers one
	// request per connection and closes it (12-07, herdr 0.8), so a second
	// read needs its own. Nil for a client made without one.
	redial func(ctx context.Context) (*Client, error)
}

// dialTimeout bounds opening the socket channel.
var dialTimeout = 10 * time.Second

// Dial opens the socket through the SSH connection, giving up when ctx ends
// or after dialTimeout. The connection carries a terminal, so herdr traffic is
// a side operation: it is never cut off by closing the connection, and while
// sshx.MaxAuxPerConn of them are unfinished, Dial fails with sshx.ErrBusy.
func Dial(ctx context.Context, c *ssh.Client, socketPath string) (*Client, error) {
	return DialWait(ctx, c, socketPath, 0)
}

// DialWait is Dial waiting up to await for a side operation's slot on c
// where all are taken (sshx.DialOptions.AwaitSlot): for what a person asked.
func DialWait(ctx context.Context, c *ssh.Client, socketPath string, await time.Duration) (*Client, error) {
	return dial(ctx, c, socketPath, sshx.DialOptions{Aux: true, AwaitSlot: await})
}

// DialWatch opens the socket using the dedicated watch-channel quota
// (sshx.MaxWatchPerConn) so status watching does not compete with Aux traffic.
func DialWatch(ctx context.Context, c *ssh.Client, socketPath string) (*Client, error) {
	return DialWatchWait(ctx, c, socketPath, 0)
}

// DialWatchWait is DialWatch waiting up to await for a watch-channel slot on c
// where all are taken (sshx.DialOptions.AwaitSlot).
func DialWatchWait(ctx context.Context, c *ssh.Client, socketPath string, await time.Duration) (*Client, error) {
	return dial(ctx, c, socketPath, sshx.DialOptions{Watch: true, AwaitSlot: await})
}

func dial(ctx context.Context, c *ssh.Client, socketPath string, opt sshx.DialOptions) (*Client, error) {
	ctx, cancel := context.WithTimeout(ctx, dialTimeout+opt.AwaitSlot)
	defer cancel()
	conn, err := sshx.DialVia(ctx, c, "unix", socketPath, opt)
	if err != nil {
		return nil, fmt.Errorf("cannot reach herdr socket: %w", err)
	}
	return &Client{w: wire.NewConn(conn), redial: func(ctx context.Context) (*Client, error) { return dial(ctx, c, socketPath, opt) }}, nil
}

func (c *Client) Close() error { return c.w.Close() }

// APIError is an error reported by herdr itself (for example an unknown method
// on an older herdr), as opposed to a transport failure.
type APIError = wire.APIError

// callTimeout bounds one request/response exchange.
var callTimeout = wire.DefaultCallTimeout

// createCallTimeout bounds workspace/tab/pane/worktree creation RPCs, which
// spawn a PTY/shell (or git worktree) on the host and can exceed callTimeout
// during transient disk I/O spikes. Always bounded by ctx if ctx has a shorter
// deadline.
var createCallTimeout = 30 * time.Second

// Call sends one request and waits for its response, for at most
// callTimeout or until ctx ends. SSH channels have no deadlines, so giving up
// means closing the client, which is unusable afterwards.
func (c *Client) Call(ctx context.Context, method string, params any, out any) error {
	return c.CallWithin(ctx, callTimeout, method, params, out)
}

// CallWithin is Call with its own bound on the exchange (one that waits on
// herdr itself, an agent starting, is longer).
func (c *Client) CallWithin(ctx context.Context, within time.Duration, method string, params any, out any) error {
	return c.w.CallWithin(ctx, within, method, params, out)
}

func (c *Client) Snapshot(ctx context.Context) (*Snapshot, error) {
	var res struct {
		Snapshot *Snapshot `json:"snapshot"`
	}
	if err := c.Call(ctx, "session.snapshot", nil, &res); err != nil {
		return nil, err
	}
	if res.Snapshot == nil || res.Snapshot.Panes == nil || res.Snapshot.Workspaces == nil {
		return nil, errors.New("herdr snapshot missing panes or workspaces field")
	}
	// Do NOT backfill Pane.Cols / Agent.Cols from Snapshot.Layouts[].Rect.Width:
	// layout rect.width is the UI outer frame width (including scrollbar/border
	// or stale layout geometry) and differs from the real kernel PTY column width.
	return res.Snapshot, nil
}

// ReadPane returns the visible text of a pane (ANSI stripped), used to confirm
// a prompt is still on screen before answering it.
func (c *Client) ReadPane(ctx context.Context, paneID string, lines int) (string, error) {
	return c.w.ReadPane(ctx, paneID, lines)
}

// ReadPaneSource is ReadPane from another of herdr's sources ("recent",
// "recent_unwrapped": the lines it wrapped joined). One a herdr does not
// have is refused, and the connection closed: asked last on it.
//
// A blank "recent" read (a full-screen program on the alternate screen has no
// scrollback: wire.RecentBlank) is read again from "visible", on a new
// connection.
func (c *Client) ReadPaneSource(ctx context.Context, paneID, source string, lines int) (string, error) {
	text, err := c.w.ReadPaneSource(ctx, paneID, source, lines)
	if err == nil && wire.RecentBlank(source, text) {
		return c.readVisibleAgain(ctx, paneID, false)
	}
	return text, err
}

func (c *Client) readVisibleAgain(ctx context.Context, paneID string, ansi bool) (string, error) {
	if c.redial == nil {
		return "", errors.New("herdr: recent tail blank and no way to read the screen again")
	}
	c2, err := c.redial(ctx)
	if err != nil {
		return "", err
	}
	defer c2.Close()
	if ansi {
		return c2.w.ReadPaneANSI(ctx, paneID, "visible", 0)
	}
	return c2.w.ReadPaneSource(ctx, paneID, "visible", 0)
}

// ReadPaneANSI returns the pane's text with ANSI colour escape sequences intact
// (format: "ansi"), directly over the herdr Unix socket without spawning a shell.
func (c *Client) ReadPaneANSI(ctx context.Context, paneID, source string, lines int) (string, error) {
	text, err := c.w.ReadPaneANSI(ctx, paneID, source, lines)
	if err == nil && wire.RecentBlank(source, text) {
		return c.readVisibleAgain(ctx, paneID, true)
	}
	return text, err
}

// ReadPaneCols queries pane.get for the pane's explicit real PTY column width
// (>= 12, or 0 if not reported). Never copies UI layout rect.width.
func (c *Client) ReadPaneCols(ctx context.Context, paneID string) (int, error) {
	var res struct {
		Pane *struct {
			Cols int `json:"cols"`
			Size *struct {
				Cols int `json:"cols"`
			} `json:"size"`
		} `json:"pane"`
		Cols int `json:"cols"`
		Size *struct {
			Cols int `json:"cols"`
		} `json:"size"`
	}
	if err := c.Call(ctx, "pane.get", map[string]any{"pane_id": paneID}, &res); err != nil {
		return 0, err
	}
	if res.Pane != nil {
		if res.Pane.Cols >= 12 {
			return res.Pane.Cols, nil
		}
		if res.Pane.Size != nil && res.Pane.Size.Cols >= 12 {
			return res.Pane.Size.Cols, nil
		}
	}
	if res.Cols >= 12 {
		return res.Cols, nil
	}
	if res.Size != nil && res.Size.Cols >= 12 {
		return res.Size.Cols, nil
	}
	return 0, nil
}

func (c *Client) SendKeys(ctx context.Context, paneID string, keys []string) error {
	return c.w.SendKeys(ctx, paneID, keys)
}

// SendText types literal text into a pane via pane.send_text.
func (c *Client) SendText(ctx context.Context, paneID, text string) error {
	return c.w.SendText(ctx, paneID, text)
}

// SendInput types text into a pane, then presses keys, in one request.
func (c *Client) SendInput(ctx context.Context, paneID, text string, keys []string) error {
	return c.w.SendInput(ctx, paneID, text, keys)
}

// ZoomPane zooms a pane (focusing it) or ends the zoom, mode "on" or
// "off"; paneID "" is the focused pane.
func (c *Client) ZoomPane(ctx context.Context, paneID, mode string) error {
	params := map[string]any{"mode": mode}
	if paneID != "" {
		params["pane_id"] = paneID
	}
	return c.Call(ctx, "pane.zoom", params, nil)
}

// ToggleZoom zooms the focused pane, or ends its zoom.
func (c *Client) ToggleZoom(ctx context.Context) error {
	return c.Call(ctx, "pane.zoom", map[string]any{"mode": "toggle"}, nil)
}

// NewTab opens a tab in a workspace ("" for the focused one) and focuses it.
func (c *Client) NewTab(ctx context.Context, workspaceID string) error {
	params := map[string]any{"focus": true}
	if workspaceID != "" {
		params["workspace_id"] = workspaceID
	}
	return c.CallWithin(ctx, createCallTimeout, "tab.create", params, nil)
}

// NewWorkspace opens a workspace and focuses it; its folder follows the
// focused pane of sourceWS ("" for none) as herdr's settings say.
func (c *Client) NewWorkspace(ctx context.Context, sourceWS string) error {
	params := map[string]any{"focus": true}
	if sourceWS != "" {
		params["source_workspace_id"] = sourceWS
	}
	return c.CallWithin(ctx, createCallTimeout, "workspace.create", params, nil)
}

// CreateWorkspace opens a workspace in folder cwd, named label, not
// focused: its id and its first pane's.
func (c *Client) CreateWorkspace(ctx context.Context, cwd, label string) (workspace, pane string, err error) {
	ws, p, _, err := c.CreateWorkspaceWithEnv(ctx, cwd, label, nil)
	return ws, p, err
}

// CreateWorkspaceWithEnv opens a workspace in folder cwd, named label, not
// focused, optionally injecting env vars into its root pane, and returns the
// workspace id, root pane id, and root pane terminal id.
func (c *Client) CreateWorkspaceWithEnv(ctx context.Context, cwd, label string, env map[string]string) (workspace, pane, terminalID string, err error) {
	var res struct {
		Workspace struct {
			ID string `json:"workspace_id"`
		} `json:"workspace"`
		RootPane struct {
			ID         string `json:"pane_id"`
			TerminalID string `json:"terminal_id"`
		} `json:"root_pane"`
	}
	params := map[string]any{"cwd": cwd, "label": label, "focus": false}
	if len(env) > 0 {
		params["env"] = env
	}
	if err := c.CallWithin(ctx, createCallTimeout, "workspace.create", params, &res); err != nil {
		return "", "", "", err
	}
	return res.Workspace.ID, res.RootPane.ID, res.RootPane.TerminalID, nil
}

// ReportMetadata attaches metadata tokens to a pane via pane.report_metadata.
func (c *Client) ReportMetadata(ctx context.Context, paneID, source string, tokens map[string]string, ttlMs int64) error {
	params := map[string]any{
		"pane_id": paneID,
		"source":  source,
		"tokens":  tokens,
	}
	if ttlMs > 0 {
		params["ttl_ms"] = ttlMs
	}
	return c.Call(ctx, "pane.report_metadata", params, nil)
}

// CloseWorkspace closes a workspace, ending what runs in its panes.
func (c *Client) CloseWorkspace(ctx context.Context, workspace string) error {
	return c.Call(ctx, "workspace.close", map[string]any{"workspace_id": workspace}, nil)
}

// ClosePane closes a pane, ending what runs in it.
func (c *Client) ClosePane(ctx context.Context, paneID string) error {
	return c.Call(ctx, "pane.close", map[string]any{"pane_id": paneID}, nil)
}

// SwapPanes swaps two panes in the same tab.
func (c *Client) SwapPanes(ctx context.Context, sourcePaneID, targetPaneID string) error {
	return c.Call(ctx, "pane.swap", map[string]any{
		"source_pane_id": sourcePaneID,
		"target_pane_id": targetPaneID,
	}, nil)
}

// WorktreeInfo describes one Git worktree known to Herdr.
type WorktreeInfo struct {
	Path             string `json:"path"`
	Branch           string `json:"branch,omitempty"`
	Label            string `json:"label,omitempty"`
	OpenWorkspaceID  string `json:"open_workspace_id,omitempty"`
	IsBare           bool   `json:"is_bare"`
	IsDetached       bool   `json:"is_detached"`
	IsPrunable       bool   `json:"is_prunable"`
	IsLinkedWorktree bool   `json:"is_linked_worktree"`
}

// WorktreeSourceInfo describes the source Git repository for worktree.list.
type WorktreeSourceInfo struct {
	RepoName string `json:"repo_name,omitempty"`
	RepoRoot string `json:"repo_root,omitempty"`
}

// WorktreeListResult is the response payload of worktree.list.
type WorktreeListResult struct {
	Source    WorktreeSourceInfo `json:"source"`
	Worktrees []WorktreeInfo     `json:"worktrees"`
}

// CreateWorktree creates a Git worktree-backed workspace via worktree.create
// without stealing focus, returning workspace id, root pane id, terminal id,
// checkout path, and branch name.
func (c *Client) CreateWorktree(ctx context.Context, cwd, branch, label string) (workspace, pane, terminalID, wtPath, wtBranch string, err error) {
	return c.CreateWorktreeWithEnv(ctx, cwd, branch, label, nil)
}

// CreateWorktreeWithEnv creates a Git worktree-backed workspace via worktree.create
// passing optional process environment variables (P2-03).
func (c *Client) CreateWorktreeWithEnv(ctx context.Context, cwd, branch, label string, env map[string]string) (workspace, pane, terminalID, wtPath, wtBranch string, err error) {
	var res struct {
		Workspace struct {
			ID string `json:"workspace_id"`
		} `json:"workspace"`
		RootPane struct {
			ID         string `json:"pane_id"`
			TerminalID string `json:"terminal_id"`
		} `json:"root_pane"`
		Worktree WorktreeInfo `json:"worktree"`
	}
	params := map[string]any{"cwd": cwd, "focus": false}
	if branch != "" {
		params["branch"] = branch
	}
	if label != "" {
		params["label"] = label
	}
	if len(env) > 0 {
		params["env"] = env
	}
	// Creating a git worktree can take a few seconds on large repos.
	if err := c.CallWithin(ctx, createCallTimeout, "worktree.create", params, &res); err != nil {
		return "", "", "", "", "", err
	}
	return res.Workspace.ID, res.RootPane.ID, res.RootPane.TerminalID, res.Worktree.Path, res.Worktree.Branch, nil
}

// ListWorktrees queries Herdr's worktree.list for cwd or workspaceID.
func (c *Client) ListWorktrees(ctx context.Context, cwd, workspaceID string) (*WorktreeListResult, error) {
	params := map[string]any{}
	if workspaceID != "" {
		params["workspace_id"] = workspaceID
	} else if cwd != "" {
		params["cwd"] = cwd
	}
	var res WorktreeListResult
	if err := c.Call(ctx, "worktree.list", params, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// RemoveWorktree closes and removes a worktree-backed workspace via worktree.remove.
func (c *Client) RemoveWorktree(ctx context.Context, workspaceID string, force bool) error {
	return c.CallWithin(ctx, 20*time.Second, "worktree.remove", map[string]any{
		"workspace_id": workspaceID,
		"force":        force,
	}, nil)
}

// ProcessEntry is one foreground process reported by pane.process_info.
type ProcessEntry struct {
	PID     int      `json:"pid"`
	Name    string   `json:"name"`
	Argv    []string `json:"argv,omitempty"`
	Cmdline string   `json:"cmdline,omitempty"`
	Cwd     string   `json:"cwd,omitempty"`
}

// PaneProcessInfoResult is the structured process info for a Herdr pane.
type PaneProcessInfoResult struct {
	PaneID                   string         `json:"pane_id"`
	ShellPID                 int            `json:"shell_pid"`
	ForegroundProcessGroupID int            `json:"foreground_process_group_id"`
	ForegroundProcesses      []ProcessEntry `json:"foreground_processes"`
}

// PaneProcessInfo queries Herdr's pane.process_info for paneID.
func (c *Client) PaneProcessInfo(ctx context.Context, paneID string) (*PaneProcessInfoResult, error) {
	var res struct {
		ProcessInfo PaneProcessInfoResult `json:"process_info"`
	}
	if err := c.Call(ctx, "pane.process_info", map[string]any{"pane_id": paneID}, &res); err != nil {
		return nil, err
	}
	return &res.ProcessInfo, nil
}

// AgentExplain queries Herdr's agent.explain for target (pane id or agent name)
// and returns the raw JSON explain object.
func (c *Client) AgentExplain(ctx context.Context, target string) (json.RawMessage, error) {
	var res struct {
		Explain json.RawMessage `json:"explain"`
	}
	if err := c.Call(ctx, "agent.explain", map[string]any{"target": target}, &res); err != nil {
		return nil, err
	}
	return res.Explain, nil
}

// Split splits the focused pane, "right" or "down", focusing the new one.
func (c *Client) Split(ctx context.Context, direction string) error {
	return c.CallWithin(ctx, createCallTimeout, "pane.split", map[string]any{"direction": direction, "focus": true}, nil)
}

// SplitPaneWithEnv splits targetPaneID ("right" or "down") without stealing
// focus, optionally setting cwd and env vars on the new pane, and returns the
// workspace id, new pane id, and new pane terminal id.
func (c *Client) SplitPaneWithEnv(ctx context.Context, targetPaneID, direction, cwd string, env map[string]string) (workspace, pane, terminalID string, err error) {
	if direction == "" {
		direction = "right"
	}
	var res struct {
		Pane struct {
			ID          string `json:"pane_id"`
			WorkspaceID string `json:"workspace_id"`
			TerminalID  string `json:"terminal_id"`
		} `json:"pane"`
	}
	params := map[string]any{
		"direction":      direction,
		"target_pane_id": targetPaneID,
		"focus":          false,
	}
	if cwd != "" {
		params["cwd"] = cwd
	}
	if len(env) > 0 {
		params["env"] = env
	}
	if err := c.CallWithin(ctx, createCallTimeout, "pane.split", params, &res); err != nil {
		return "", "", "", err
	}
	return res.Pane.WorkspaceID, res.Pane.ID, res.Pane.TerminalID, nil
}

// FocusDirection focuses the pane next to the focused one: "left", "right",
// "up" or "down".
func (c *Client) FocusDirection(ctx context.Context, direction string) error {
	return c.Call(ctx, "pane.focus_direction", map[string]any{"direction": direction}, nil)
}

func (c *Client) FocusTab(ctx context.Context, tabID string) error {
	return c.Call(ctx, "tab.focus", map[string]any{"tab_id": tabID}, nil)
}

func (c *Client) FocusPane(ctx context.Context, paneID string) error {
	return c.Call(ctx, "pane.focus", map[string]any{"pane_id": paneID}, nil)
}

func (c *Client) FocusWorkspace(ctx context.Context, workspaceID string) error {
	return c.Call(ctx, "workspace.focus", map[string]any{"workspace_id": workspaceID}, nil)
}

// RenameWorkspace names a workspace (herdr sets even an empty name: not
// asked for one).
func (c *Client) RenameWorkspace(ctx context.Context, workspaceID, label string) error {
	return c.Call(ctx, "workspace.rename", map[string]any{"workspace_id": workspaceID, "label": label}, nil)
}

func (c *Client) RenameTab(ctx context.Context, tabID, label string) error {
	return c.Call(ctx, "tab.rename", map[string]any{"tab_id": tabID, "label": label}, nil)
}

// RenamePane gives a pane a name of its own; an empty one takes it away
// (herdr names it as before). herdr tells no event of it.
func (c *Client) RenamePane(ctx context.Context, paneID, label string) error {
	return c.Call(ctx, "pane.rename", map[string]any{"pane_id": paneID, "label": label}, nil)
}

// Subscribe starts an event stream on this connection. Each event is reported
// to fn as a raw JSON line; the call returns when the stream ends. herdr may
// drop a slow subscriber, so callers treat any event as "refresh the snapshot"
// and re-subscribe after the stream ends.
func (c *Client) Subscribe(ctx context.Context, subs []map[string]any, fn func(event json.RawMessage)) error {
	if err := c.StartSubscribe(ctx, subs); err != nil {
		return err
	}
	return c.ReadEvents(ctx, fn)
}

// StartSubscribe sends events.subscribe and waits for its acknowledgement.
// If it returns an error, herdr closes the connection and callers must Dial a
// fresh client before retrying.
func (c *Client) StartSubscribe(ctx context.Context, subs []map[string]any) error {
	return c.Call(ctx, "events.subscribe", map[string]any{"subscriptions": subs}, nil)
}

// ReadEvents reads raw event lines after StartSubscribe succeeded.
func (c *Client) ReadEvents(ctx context.Context, fn func(event json.RawMessage)) error {
	return c.w.ReadEvents(ctx, fn)
}
