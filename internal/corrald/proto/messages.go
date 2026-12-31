package proto

import (
	"encoding/json"
	"fmt"
)

// RPC method names.
const (
	MethodDaemonHello    = "daemon.hello"
	MethodDaemonResume   = "daemon.resume"
	MethodDaemonHealth   = "daemon.health"
	MethodDaemonHandoff  = "daemon.handoff"
	MethodDaemonShutdown = "daemon.shutdown"
	MethodDaemonForget   = "daemon.forget"

	// Stage 1 agent methods (implemented by T3).
	MethodAgentLocate        = "agent.locate"
	MethodAgentWatch         = "agent.watch"
	MethodAgentUnwatch       = "agent.unwatch"
	MethodConvoTails         = "convo.tails"
	MethodConvoMessageTails  = "convo.message_tails"
	MethodConvoSubscribe     = "convo.subscribe"
	MethodConvoUnsubscribe   = "convo.unsubscribe"
	MethodPaneSend           = "pane.send"
	MethodPaneAnswer         = "pane.answer"
	MethodPermissionRegister = "permission.register"
	MethodPermissionList     = "permission.list"
	MethodPermissionDecide   = "permission.decide"
	MethodPermissionRelease  = "permission.release"
	MethodDevinPrecheck      = "permission.devin_precheck"
	MethodDevinRegister      = "permission.devin_register"
	MethodDevinDelivered     = "permission.devin_delivered"
	MethodDevinPostToolUse   = "permission.devin_post_tool_use"
	MethodDevinBind          = "permission.devin_bind"
	MethodDevinPolicy        = "permission.devin_policy"
	MethodCodexWatchThreads  = "codex.watch_threads"
	MethodAgyACPList         = "agy_acp.list"
	MethodAgyACPGet          = "agy_acp.get"
	MethodAgyACPPrompt       = "agy_acp.prompt"
	MethodAgyACPCancel       = "agy_acp.cancel"
	MethodAgyACPSetModel     = "agy_acp.set_model"
	MethodAgyACPSetMode      = "agy_acp.set_mode"
	MethodAgyACPSetEffort    = "agy_acp.set_effort"
	MethodAgyACPRetryAuth    = "agy_acp.retry_auth"
	MethodAgyACPClose        = "agy_acp.close"
)

// Server-pushed event names.
const (
	EventDaemonReconnect       = "daemon.reconnect"
	EventAgentStatus           = "agent.status"
	EventAgentChanged          = "agent.changed"
	EventConvoDelta            = "convo.delta"
	EventPermissionRequest     = "permission.request"
	EventPermissionResolved    = "permission.resolved"
	EventPermissionDelivered   = "permission.delivered"
	EventPermissionPostToolUse = "permission.post_tool_use"
	EventDevinCircuitBreak     = "permission.devin_circuit_break"
	EventAgyACPUpdated         = "agy_acp.updated"
)

// Structured RPC error codes.
const (
	ErrProtoMismatch     = "proto_mismatch"
	ErrResyncRequired    = "resync_required"
	ErrHandoffInProgress = "handoff_in_progress"
	ErrHandoffFailed     = "handoff_failed"
	ErrRollbackFailed    = "rollback_failed"
	ErrBusy              = "busy"
	ErrNotNewer          = "not_newer"
	ErrInProgress        = "in_progress"
	ErrOpExpired         = "op_expired"
	ErrOpUnknown         = "op_unknown"
	ErrInvalidParams     = "invalid_params"
	ErrMethodNotFound    = "method_not_found"
	ErrInternal          = "internal_error"
	ErrRemoving          = "removing"
	ErrUnauthorized      = "unauthorized"
	ErrNotSupported      = "not_supported"
	ErrPaneNotLocated    = "pane_not_located"
	ErrOtherGateways     = "other_gateways"
	ErrShuttingDown      = "shutting_down"
	ErrAlreadyResolved   = "already_resolved"
	ErrNotFound          = "not_found"
	ErrCapacityFull      = "capacity_full"
)

// Feature flags advertised in HelloResult.Features so gateways can safely
// negotiate optional protocol-1 capabilities with both old and new daemons.
const (
	// FeatureConditionalShutdown indicates the daemon supports
	// ShutdownParams.OnlyIfSoleGateway and rejects new daemon.hello once a
	// conditional shutdown is accepted.
	FeatureConditionalShutdown = "conditional_shutdown"
	// FeatureTmuxPaneOwnership indicates the daemon enforces immutable tmux
	// server PID + session_id + pane_id ownership checks inside pane.send
	// (including before every key in multi-key sequences and every paste part).
	FeatureTmuxPaneOwnership = "tmux_pane_ownership"
	// FeatureReplyCountdownGate indicates the daemon supports host-side
	// replycd:<masked>:<min>:<max>[:<hexTarget>] countdown prompt gates.
	FeatureReplyCountdownGate = "reply_countdown_gate"

	// FeatureLookCountdownGate indicates the daemon supports host-side
	// lookcd:<masked>:<min>:<max> countdown gates for live PanelWindow keys.
	FeatureLookCountdownGate = "look_countdown_gate"
	// FeatureTmuxCustomSocket indicates the daemon supports per-request
	// tmux_socket (-L name or -S /abs/path) and arbitrary tmux session names.
	FeatureTmuxCustomSocket = "tmux_custom_socket"
	// FeatureReplySemanticGate indicates the daemon supports host-side
	// sem:<contentHash>:<stateHash>:<hexInstanceID>[:<hexTarget>] semantic +
	// instance prompt gates with closed-loop step verification and structured
	// refusal evidence in PaneSendResult.
	FeatureReplySemanticGate = "reply_semantic_gate"
	// FeatureReplySemanticGateClipped indicates the daemon's semantic prompt
	// parser also recognizes top-clipped Claude Code permission prompts (such
	// as 2.1.340 auto-mode parse-check / countdown dialogs in short panes) so
	// gateways route TopClipped prompts over sem: only when supported.
	FeatureReplySemanticGateClipped = "reply_semantic_gate_clipped"
	// FeatureReplyMenuVerify indicates the daemon enforces the updated host-side
	// final menu verification: re-reading and verifying prompt subject, option
	// label, and checkbox state before sending single-digit or Enter menu
	// replies, re-reading before Claude multi-select digit toggles, and parsing
	// scrolled/gapped Claude menus.
	FeatureReplyMenuVerify = "reply_menu_verify"
	// FeatureReplyMenuVerifyPlan indicates the daemon includes the full visible
	// Codex plan body above "Implement this plan?" in final menu prompt-subject
	// verification for Enter and digit replies (plus the accompanying narrow-wrap
	// and scrolled-menu safeguards). Gateways only delegate Codex plan replies to
	// daemons advertising this feature.
	FeatureReplyMenuVerifyPlan = "reply_menu_verify_plan"
	// FeatureReplyMenuVerifyCodexPartial indicates the daemon supports Codex
	// short-pane/partial menu parsing (scroll arrows, truncated options,
	// narrow-width header/wrap joining, visible-option arrow navigation, and
	// wrap-point-only identity comparison) in final menu verification before
	// Enter and digit replies. Gateways fall back to gateway-side SSH
	// verification when delegating Codex replies to older daemons lacking this
	// feature.
	FeatureReplyMenuVerifyCodexPartial = "reply_menu_verify_codex_partial"
	// FeaturePermissionHook indicates the daemon supports structured Claude Code
	// PermissionRequest hooks (`corrald hook permission-request`,
	// permission.register / permission.list / permission.decide, and
	// permission.request / permission.resolved events).
	FeaturePermissionHook = "permission_hook"
	// FeaturePermissionHookSubagent indicates the daemon and hook support
	// bounded holding of subagent PermissionRequest hooks (`--subagent-hold`),
	// agent_id / agent_type attribution, and explicit release-to-terminal
	// (`permission.release`).
	FeaturePermissionHookSubagent = "permission_hook_subagent"
	// FeaturePermissionOpenCode indicates the daemon supports bridging
	// OpenCode 2.x shared-service permission requests and forms over the
	// structured permission pipeline.
	FeaturePermissionOpenCode = "permission_opencode"
	// FeaturePermissionDevin indicates the daemon supports structured Devin CLI
	// PermissionRequest / PostToolUse hooks with two-phase handshake, identity
	// binding, delivery confirmation, and circuit-breaker enforcement.
	FeaturePermissionDevin = "permission_devin"
	// FeatureCodexAppServer indicates the daemon supports bridging structured
	// approval and question requests from the local Codex app-server daemon
	// control socket for Corral-known Codex threads (`codex.watch_threads`).
	FeatureCodexAppServer = "codex_app_server"
	// FeatureReplyOwnDraft indicates the daemon enforces cursor-on-own-row
	// verification before sending ctrl+e / C-e and single ctrl+u / C-u
	// draft-clear requests in reply gates and supports the updated
	// AskUserQuestion draft parsing rules. Gateways refuse own-draft clear
	// sequences (and semantic-gated draft replies) on daemons lacking this
	// feature so older daemons cannot clear unrelated input or fail with
	// prompt_content_mismatch.
	FeatureReplyOwnDraft = "reply_own_draft"
	// FeatureCallIDSendGate indicates the daemon supports v2 host-side
	// call:<agent>:<hexAgentSession>:<hexCallID>[:<hexTarget>] send gates with
	// verbatim pending call verification, CheckDialogReady screen readiness
	// verification, and pre-send LogCursor snapshotting in PaneSendResult.
	FeatureCallIDSendGate = "call-id-send-gate"
	// FeatureCallIDStrictGate indicates the daemon enforces Phase 6 strict
	// fail-closed call_id uniqueness in call: gates (no legacy v1 command-preview
	// disambiguation when >= 2 parallel calls are pending or on clipped >4 MiB
	// logs). Gateways only delegate call: directly to daemons advertising both
	// FeatureCallIDSendGate and FeatureCallIDStrictGate.
	FeatureCallIDStrictGate = "call_id_strict_gate"
	// FeatureAgyPhase1 indicates the daemon implements Antigravity CLI Phase 1
	// geometric input-box parsing (pane column width, dual-side divider
	// normalization, modal/autocomplete rules, ASCII whitespace parity), two-stage
	// non-interrupting draft clearing (agy_clear_draft), and shell-mode (!) /
	// search-mode (:) Enter guards on afree:, abox:, and amode gates.
	FeatureAgyPhase1 = "agy_phase1_box"
	// FeatureAgyPhase2 indicates the daemon supports Antigravity CLI Phase 2
	// areplyv2: approval/question send gates with ActiveItemsModel footer
	// stripping and fail-closed Amend/Write-in checks.
	FeatureAgyPhase2 = "agy_phase2"
	// FeatureAgySurveyRecover is retired (replaced by FeatureAgySurveyGateV1);
	// kept as a constant for protocol compatibility checks with older daemons.
	FeatureAgySurveyRecover = "agy_survey_recover"
	// FeatureAgySurveyGateV1 indicates the daemon supports explicit
	// asurvey:<16-hex> dismissal for ProactiveFeedbackModel (sending only '0'
	// after double-read + upward anti-quote + non-approval verification) and has
	// retired implicit '?' -> '0' auto-recovery on afree:/amode.
	FeatureAgySurveyGateV1 = "agy_survey_gate_v1"
	// FeatureAgySurveyChoiceV2 indicates the daemon's asurvey:<16-hex> gate
	// accepts an explicit single choice key ("0", "1", "2", or "3") after
	// double-read digest, upward anti-quote, and non-approval verification.
	FeatureAgySurveyChoiceV2 = "agy_survey_choice_v2"
	// FeatureAgySurveySteadyV1 indicates the daemon's agyScreenDigest16
	// normalizes live-ticking ActiveItemsModel elapsed durations, parenthesized
	// durations, bracketed wall-clock timer prefixes, and leading active-item
	// spinner glyphs in parity with the gateway and SSH pipe.
	FeatureAgySurveySteadyV1 = "agy_survey_steady_v1"
	// FeatureAgyAutocompleteCursorV1 indicates the daemon recognizes column-0
	// `> <suggestion>` cursor rows inside SuggestionModel autocomplete footers
	// (when "tab complete" is present below) and broadened active-item footer
	// spinner/clipped rows in parity with the gateway and SSH pipe.
	FeatureAgyAutocompleteCursorV1 = "agy_autocomplete_cursor_v1"
	// FeatureAgyTrustGateV1 indicates the daemon supports explicit
	// atrust:<16-hex>:<trust|exit> startup confirmation gates for
	// WorkspaceTrustModel using Up/Enter/Esc (never digits '1'/'2').
	FeatureAgyTrustGateV1 = "agy_trust_gate_v1"
	// FeatureAgyModeDigestV1 indicates the daemon enforces amode:<box_digest>
	// real-box digest verification and has retired the legacy bare amode
	// ("present") digest-skip bypass.
	FeatureAgyModeDigestV1 = "agy_mode_digest_v1"
	// FeatureAgyStopStrictV1 indicates the daemon enforces strict positive
	// running-evidence verification on astop while explicitly excluding
	// ProactiveFeedbackModel, autocomplete suggestions, in-file search,
	// subagentApprovalCard, and all approval/modal panels.
	FeatureAgyStopStrictV1 = "agy_stop_strict_v1"
	// FeatureAgyPanelGuardV1 indicates the daemon enforces highest-priority
	// subagentApprovalCard and unbound tool-approval rejection across aescp:,
	// look:, and all non-tool agy gates.
	FeatureAgyPanelGuardV1 = "agy_panel_guard_v1"
	// FeatureAgyClassfixV3 indicates the daemon implements the agy 1.6.1
	// class-level fixes: 36–58 col wrapped auxiliary header and expanded
	// attachment parsing, non-empty folded-draft/attachment box semantics,
	// strict 14-line validated active footers, 3 new approval + subagent/btw
	// exclusions, astop interrupt gate, aescp panel-Esc gate, abox Enter '>'
	// guard, and safe alt+m fallback.
	FeatureAgyClassfixV3 = "agy_classfix_v3"
	// FeatureAgyClassfixV4 indicates the daemon implements agy 1.6.1 post-paste
	// verification for collapsed paste placeholders ([Pasted text #<id> +<M> lines]
	// and [Pasted text #<id> <K> chars], including narrow wrapped rows) and
	// inline grey upward fold indicators (> ↑ N more lines on the prompt row).
	FeatureAgyClassfixV4 = "agy_classfix_v4"
	// FeatureRawBoxGate indicates the daemon supports rawbox:<sha256> gates
	// that hash Claude Code's input box while preserving internal spaces and
	// leading indentation (used by expected_text draft withdrawal).
	FeatureRawBoxGate = "rawbox_gate"
	// FeatureAgyACP indicates the daemon supports bridging detached Antigravity
	// CLI ACP workers (`corrald agy-acp-worker`, `agy_acp.*` RPCs, `agy_acp.updated`
	// events, and `agy_acp` structured permission & elicitation projection).
	FeatureAgyACP = "agy_acp"
)

// DefaultFeatures returns the protocol feature flags supported by this build.
func DefaultFeatures() []string {
	return []string{FeatureConditionalShutdown, FeatureTmuxPaneOwnership, FeatureTmuxCustomSocket, FeatureReplyCountdownGate, FeatureLookCountdownGate, FeatureReplyMenuVerify, FeatureReplyMenuVerifyPlan, FeatureReplyMenuVerifyCodexPartial, FeaturePermissionHook, FeaturePermissionHookSubagent, FeatureCodexAppServer, FeaturePermissionOpenCode, FeaturePermissionDevin, FeatureReplyOwnDraft, FeatureCallIDSendGate, FeatureCallIDStrictGate, FeatureAgyPhase1, FeatureAgyPhase2, FeatureAgySurveyGateV1, FeatureAgySurveyChoiceV2, FeatureAgySurveySteadyV1, FeatureAgyAutocompleteCursorV1, FeatureAgyTrustGateV1, FeatureAgyModeDigestV1, FeatureAgyStopStrictV1, FeatureAgyPanelGuardV1, FeatureAgyClassfixV3, FeatureAgyClassfixV4, FeatureRawBoxGate, FeatureAgyACP}
}

// IsPreExecutionRejectionCode reports whether code is a daemon RPC error that
// corrald ONLY returns before executing any side-effecting pane operation.
// Only these whitelisted codes (plus proven pre-write transport failures) may
// fall back to SSH; handoff_in_progress retries with the same op_id, and every
// other error (internal_error, panic, decode error, unknown code, etc.) MUST
// surface as ErrUnknownResult (HTTP 409) without SSH fallback.
func IsPreExecutionRejectionCode(code string) bool {
	switch code {
	case ErrMethodNotFound, ErrNotSupported, ErrInvalidParams, ErrPaneNotLocated:
		return true
	default:
		return false
	}
}

// Limits on daemon.hello identity fields and persisted client registry size
// so hello responses always remain well below MaxFrameSize.
const (
	MaxGatewayLen        = 256
	MaxGatewayVersionLen = 64
	MaxCorralUserLen     = 128
	MaxHostIDLen         = 128
	MaxRegisteredClients = 64
)

// Daemon operational states reported in daemon.hello and status output.
const (
	StateRunning  = "running"
	StateDraining = "draining"
	StateStopped  = "stopped"
)

// Request is a client-to-daemon RPC invocation frame.
type Request struct {
	ID     uint64          `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

// RPCError is the structured error returned inside a Response frame.
type RPCError struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable,omitempty"`
}

func (e *RPCError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message == "" {
		return e.Code
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// Response is a daemon-to-client RPC reply frame.
type Response struct {
	ID     uint64          `json:"id"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *RPCError       `json:"error,omitempty"`
}

// Event is an asynchronous server-to-client notification frame.
type Event struct {
	Event string          `json:"event"`
	Epoch string          `json:"epoch"`
	Seq   uint64          `json:"seq"`
	Data  json.RawMessage `json:"data,omitempty"`
}

// Envelope can unmarshal any wire frame (Request, Response, or Event) for
// multiplexed stream readers.
type Envelope struct {
	ID     uint64          `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *RPCError       `json:"error,omitempty"`
	Event  string          `json:"event,omitempty"`
	Epoch  string          `json:"epoch,omitempty"`
	Seq    uint64          `json:"seq,omitempty"`
	Data   json.RawMessage `json:"data,omitempty"`
}

// IsRequest reports whether the envelope carries an RPC request.
func (e Envelope) IsRequest() bool { return e.Method != "" }

// IsEvent reports whether the envelope carries a pushed event.
func (e Envelope) IsEvent() bool { return e.Event != "" }

// IsResponse reports whether the envelope carries an RPC response.
func (e Envelope) IsResponse() bool { return e.ID != 0 && e.Method == "" && e.Event == "" }

// AsEvent extracts the Event view of the envelope.
func (e Envelope) AsEvent() Event {
	return Event{
		Event: e.Event,
		Epoch: e.Epoch,
		Seq:   e.Seq,
		Data:  e.Data,
	}
}

// AsResponse extracts the Response view of the envelope.
func (e Envelope) AsResponse() Response {
	return Response{
		ID:     e.ID,
		Result: e.Result,
		Error:  e.Error,
	}
}

// ClientIdentity identifies the Corral user and host record on a gateway.
type ClientIdentity struct {
	CorralUser string `json:"corral_user"`
	HostID     string `json:"host_id"`
}

// ClientInfo is a persisted registered client entry returned by daemon.hello.
type ClientInfo struct {
	Gateway    string `json:"gateway"`
	CorralUser string `json:"corral_user"`
	HostID     string `json:"host_id,omitempty"`
	LastSeen   string `json:"last_seen"`
}

// HelloParams are the parameters for daemon.hello.
type HelloParams struct {
	Gateway        string         `json:"gateway"`
	GatewayVersion string         `json:"gateway_version"`
	ProtoMin       int            `json:"proto_min"`
	ProtoMax       int            `json:"proto_max"`
	Client         ClientIdentity `json:"client"`
}

// HelloResult is returned by daemon.hello.
//
// Epoch uniquely identifies the current daemon state lineage. It is preserved
// across clean hot updates and changes on cold restart or when events were
// missed while frozen. Gateways must treat any unacknowledged write from an
// earlier epoch as outcome-unknown and never retry it with the same op_id.
type HelloResult struct {
	Version          string       `json:"version"`
	Release          int64        `json:"release"`
	Commit           string       `json:"commit"`
	Protocol         int          `json:"protocol"`
	Epoch            string       `json:"epoch"`
	Seq              uint64       `json:"seq"`
	PID              int          `json:"pid"`
	StartTime        string       `json:"start_time"`
	Manifest         Manifest     `json:"manifest"`
	Clients          []ClientInfo `json:"clients"`
	State            string       `json:"state"`
	Features         []string     `json:"features,omitempty"`
	MachineID        string       `json:"machine_id,omitempty"`
	InstanceToken    string       `json:"instance_token,omitempty"`
	BootID           string       `json:"boot_id,omitempty"`
	Hostname         string       `json:"hostname,omitempty"`
	RuntimeTokenPath string       `json:"runtime_token_path,omitempty"`
}

// HasFeature reports whether the daemon advertised feature in HelloResult.
func (h *HelloResult) HasFeature(feature string) bool {
	if h == nil || feature == "" {
		return false
	}
	for _, f := range h.Features {
		if f == feature {
			return true
		}
	}
	return false
}

// ResumeParams are the parameters for daemon.resume.
type ResumeParams struct {
	Epoch   string `json:"epoch"`
	LastSeq uint64 `json:"last_seq"`
}

// ResumeResult is returned by daemon.resume when the ring buffer can satisfy
// the requested cursor. Replayed event frames are sent immediately following
// the response in strictly increasing sequence order.
type ResumeResult struct {
	Epoch      string `json:"epoch"`
	Replayed   int    `json:"replayed"`
	CurrentSeq uint64 `json:"current_seq"`
}

// HealthResult is returned by daemon.health.
type HealthResult struct {
	Caps              map[string]string `json:"caps"`
	RSSKB             int64             `json:"rss_kb"`
	UptimeS           int64             `json:"uptime_s"`
	Version           string            `json:"version,omitempty"`
	Release           int64             `json:"release,omitempty"`
	PID               int               `json:"pid,omitempty"`
	State             string            `json:"state,omitempty"`
	Socket            string            `json:"socket,omitempty"`
	ConnectedGateways int               `json:"connected_gateways"`
}

// HandoffParams are the parameters for daemon.handoff.
type HandoffParams struct {
	Path    string `json:"path"`
	SHA256  string `json:"sha256"`
	Release int64  `json:"release"`
}

// HandoffResult is returned by daemon.handoff after the replacement daemon
// signals READY.
type HandoffResult struct {
	PID        int   `json:"pid"`
	Release    int64 `json:"release"`
	DurationMS int64 `json:"duration_ms"`
}

// ShutdownParams are optional parameters for daemon.shutdown.
type ShutdownParams struct {
	Reason            string `json:"reason,omitempty"`
	OnlyIfSoleGateway string `json:"only_if_sole_gateway,omitempty"`
}

// ShutdownResult is returned by daemon.shutdown.
type ShutdownResult struct {
	OK            bool `json:"ok"`
	OtherGateways bool `json:"other_gateways,omitempty"`
}

// ForgetParams are the parameters for daemon.forget.
type ForgetParams struct {
	Gateway    string `json:"gateway"`
	CorralUser string `json:"corral_user"`
	HostID     string `json:"host_id,omitempty"`
}

// ForgetResult is returned by daemon.forget.
type ForgetResult struct {
	RemainingClients int `json:"remaining_clients"`
}

// ReconnectEventData is the payload of daemon.reconnect events sent before an
// old daemon exits after a successful handoff.
type ReconnectEventData struct {
	Reason     string `json:"reason"`
	Seq        uint64 `json:"seq"`
	NewPID     int    `json:"new_pid,omitempty"`
	NewRelease int64  `json:"new_release,omitempty"`
}

// AgentLocateParams are the parameters for agent.locate, mirroring the five
// positional arguments of convoLocateWith plus optional structured fast-path
// fields (ShellPID + PIDs).
type AgentLocateParams struct {
	Mode          string `json:"mode,omitempty"`
	TmuxName      string `json:"tmux_name,omitempty"`
	TmuxPane      string `json:"tmux_pane,omitempty"`
	TmuxSessionID string `json:"tmux_session_id,omitempty"`
	TmuxServerPID string `json:"tmux_server_pid,omitempty"`
	TmuxSocket    string `json:"tmux_socket,omitempty"`
	Times         bool   `json:"times,omitempty"`
	Only          string `json:"only,omitempty"`
	ShellPID      int    `json:"shell_pid,omitempty"`
	PIDs          []int  `json:"pids,omitempty"`
}

// AgentLocateResult is returned by agent.locate.
// Out is encoded as base64 in JSON ([]byte) so NUL record separators and any
// non-UTF-8 bytes in paths/titles survive wire framing verbatim.
type AgentLocateResult struct {
	Out []byte `json:"out"`
}

// ConvoTailsParams are the parameters for convo.tails and convo.message_tails.
type ConvoTailsParams struct {
	Logs []string `json:"logs"`
}

// ConvoTailsResult is returned by convo.tails and convo.message_tails.
// Out is base64-encoded ([]byte) so NUL delimiters, \x01 error markers, and
// byte-bounded tail slices that may split multi-byte UTF-8 sequences are
// preserved byte-for-byte.
type ConvoTailsResult struct {
	Out []byte `json:"out"`
}

// AgentWatchParams are the parameters for agent.watch.
type AgentWatchParams struct {
	Stop bool     `json:"stop,omitempty"`
	Logs []string `json:"logs,omitempty"`
}

// AgentWatchResult is returned by agent.watch and agent.unwatch.
type AgentWatchResult struct {
	Watching     bool   `json:"watching"`
	Mode         string `json:"mode"` // "inotify", "poll", or "idle"
	WatchedFiles int    `json:"watched_files"`
	MaxFiles     int    `json:"max_files"`
	Epoch        string `json:"epoch"`
	Seq          uint64 `json:"seq"`
}

// AgentChangedEventData is the hint-only payload of agent.changed events.
// It carries only PIDs and log paths that changed, never conversation or
// terminal content.
type AgentChangedEventData struct {
	AddedPIDs   []int    `json:"added_pids,omitempty"`
	RemovedPIDs []int    `json:"removed_pids,omitempty"`
	ChangedLogs []string `json:"changed_logs,omitempty"`
}

// AgentLivePane describes a live agent pane observed in the herdr snapshot when
// an agent.status blocked event was emitted, so the gateway can resolve
// persisted agent_lineage edges using the exact same live-parent check as the
// terminal watcher path without issuing any extra remote commands.
type AgentLivePane struct {
	PaneID       string `json:"pane_id"`
	Agent        string `json:"agent,omitempty"`
	AgentStatus  string `json:"agent_status,omitempty"`
	TerminalID   string `json:"terminal_id,omitempty"`
	AgentSession string `json:"agent_session,omitempty"`
}

// AgentStatusEventData is the payload of agent.status events emitted by
// corrald when an agent running inside a local herdr server changes status.
type AgentStatusEventData struct {
	Socket       string          `json:"socket"`
	PaneID       string          `json:"pane_id"`
	Workspace    string          `json:"workspace,omitempty"`
	Agent        string          `json:"agent,omitempty"`
	Label        string          `json:"label,omitempty"`
	Title        string          `json:"title,omitempty"`
	AgentSession string          `json:"agent_session,omitempty"`
	TerminalID   string          `json:"terminal_id,omitempty"`
	StateSeq     int64           `json:"state_change_seq,omitempty"`
	From         string          `json:"from"`
	To           string          `json:"to"`
	ScreenText   string          `json:"screen_text,omitempty"`
	LogPath      string          `json:"log_path,omitempty"`
	LogMtimeMs   int64           `json:"log_mtime_ms,omitempty"`
	HostNowMs    int64           `json:"host_now_ms,omitempty"`
	LivePanes    []AgentLivePane `json:"live_panes,omitempty"`
}

// PaneSendParams are the parameters for pane.send, mirroring convoGated's
// arguments plus a protocol-formatted op_id for epoch-scoped deduplication.
// Text is base64-encoded in JSON ([]byte) so arbitrary input bytes survive
// wire framing verbatim.
type PaneSendParams struct {
	OpID           string   `json:"op_id"`
	Mode           string   `json:"mode"`
	Session        string   `json:"session,omitempty"`
	SessionID      string   `json:"session_id,omitempty"`
	ServerPID      string   `json:"server_pid,omitempty"`
	TmuxSocket     string   `json:"tmux_socket,omitempty"`
	Pane           string   `json:"pane"`
	Socket         string   `json:"socket,omitempty"`
	PID            int64    `json:"pid"`
	Start          int64    `json:"start"`
	SID            string   `json:"sid"`
	LenSpec        string   `json:"len_spec"`
	Keys           []string `json:"keys,omitempty"`
	Read           int      `json:"read,omitempty"`
	Gate           string   `json:"gate,omitempty"`
	Text           []byte   `json:"text,omitempty"`
	LogPath        string   `json:"log_path,omitempty"`
	PromptKind     string   `json:"prompt_kind,omitempty"`
	PromptTool     string   `json:"prompt_tool,omitempty"`
	VerbatimCallID bool     `json:"verbatim_call_id,omitempty"`
}

// PaneSendLogExpected carries the log-side pending tool_use call that corrald
// observed on the host when verifying a semantic answer-card gate.
type PaneSendLogExpected struct {
	InstanceID string          `json:"instance_id,omitempty"`
	Tool       string          `json:"tool,omitempty"`
	Input      json.RawMessage `json:"input,omitempty"`
	Cwd        string          `json:"cwd,omitempty"`
	Version    string          `json:"version,omitempty"`
}

// PaneSendLogCursor snapshots the pre-send log file identity (dev + inode) and
// exact byte offset captured on the host under the pane lock immediately
// before sending the first key or paste byte.
type PaneSendLogCursor struct {
	Dev         string `json:"dev,omitempty"`
	Inode       string `json:"inode,omitempty"`
	Offset      int64  `json:"offset"`
	AtLineStart bool   `json:"at_line_start"`
	InitialCell string `json:"initial_cell,omitempty"`
	ToolName    string `json:"tool_name,omitempty"`
	PrefixSeed  []byte `json:"prefix_seed,omitempty"`
}

// PaneSendResult is returned by pane.send.
// Exit matches convoGated's shell exit codes (0-27) and Out holds the exact
// stdout bytes (base64-encoded in JSON). Refusal evidence fields are populated
// on gate/step refusals so the gateway can record the exact verification screen,
// prompt region, and log expectation observed at refusal time.
type PaneSendResult struct {
	Exit          int                  `json:"exit"`
	Out           []byte               `json:"out,omitempty"`
	Stage         string               `json:"stage,omitempty"`
	KeyIndex      int                  `json:"key_index,omitempty"`
	Reason        string               `json:"reason,omitempty"`
	CheckLookup   string               `json:"check_lookup,omitempty"`
	KeysSent      int                  `json:"keys_sent,omitempty"`
	PromptRegion  string               `json:"prompt_region,omitempty"`
	ScreenText    string               `json:"screen_text,omitempty"`
	ParserVersion int                  `json:"parser_version,omitempty"`
	PromptSummary string               `json:"prompt_summary,omitempty"`
	LogExpected   *PaneSendLogExpected `json:"log_expected,omitempty"`
	LogCursor     *PaneSendLogCursor   `json:"log_cursor,omitempty"`
	Retried       bool                 `json:"retried,omitempty"`
}
