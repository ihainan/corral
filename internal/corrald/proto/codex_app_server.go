package proto

// CodexWatchThread describes one Corral-known Codex conversation thread on a
// host that corrald should monitor over the local Codex app-server daemon
// control socket.
type CodexWatchThread struct {
	ThreadID    string `json:"thread_id"`
	LaunchToken string `json:"launch_token"`
	CodexHome   string `json:"codex_home,omitempty"`
}

// CodexWatchThreadsParams replaces the calling gateway connection's set of
// Corral-known Codex threads. Passing an empty slice unsubscribes all threads
// for this connection and disconnects the Codex daemon bridge when no other
// gateway watches a thread on that socket.
type CodexWatchThreadsParams struct {
	Seq     uint64             `json:"seq,omitempty"`
	Threads []CodexWatchThread `json:"threads"`
}

// CodexWatchThreadsResult summarizes the active Codex bridge subscriptions
// after applying CodexWatchThreadsParams.
type CodexWatchThreadsResult struct {
	WatchedThreads int `json:"watched_threads"`
}

// Codex permission request tool names used in PermissionRequestInfo.ToolName
// when AgentKind == PermissionAgentCodex.
const (
	PermissionAgentClaude = "claude"
	PermissionAgentCodex  = "codex"

	CodexToolCommand     = "codex.command"
	CodexToolFileChange  = "codex.file_change"
	CodexToolQuestion    = "codex.question"
	CodexToolPermissions = "codex.permissions"
	CodexToolElicitation = "codex.elicitation"
)

// NormalizePermissionAgentKind normalizes an AgentKind value, treating empty
// as Claude Code for backwards compatibility with older corrald builds.
func NormalizePermissionAgentKind(kind string) string {
	switch kind {
	case "", PermissionAgentClaude:
		return PermissionAgentClaude
	case PermissionAgentAgyACP:
		return PermissionAgentAgyACP
	default:
		return kind
	}
}
