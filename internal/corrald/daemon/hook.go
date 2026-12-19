//go:build linux

package daemon

import (
	"bytes"
	"encoding/json"
	"flag"
	"io"
	"net"
	"os"
	"strings"
	"time"

	"github.com/ihainan/corral/internal/corrald/proto"
)

const (
	// maxHookStdinBytes caps the JSON read from Claude Code's hook stdin
	// (256 KiB tool_input + metadata headroom).
	maxHookStdinBytes = proto.MaxPermissionRegisterParamsBytes

	// hookDialTimeout bounds dialing the local corrald Unix socket. Missing or
	// unlistening sockets fail synchronously in <1 ms with ENOENT/ECONNREFUSED.
	hookDialTimeout = 200 * time.Millisecond

	// hookWriteTimeout bounds writing the permission.register RPC frame.
	hookWriteTimeout = 2 * time.Second

	// defaultHookWaitTimeout matches corrald's 10-minute hold deadline so a
	// socket that accepts but never replies cannot hold Claude Code longer than
	// the hold deadline itself.
	defaultHookWaitTimeout = 10 * time.Minute
)

// hookPeerUIDCheck verifies via SO_PEERCRED that the dialed Unix socket peer
// runs as the current process's effective UID. Overridden only in unit tests.
var hookPeerUIDCheck = func(conn *net.UnixConn, expectedUID uint32) error {
	_, _, err := CheckPeerCred(conn, expectedUID)
	return err
}

// hookWaitTimeoutOverride lets unit tests test sub-second total no-reply bounds.
var hookWaitTimeoutOverride time.Duration

type claudePermissionHookInput struct {
	SessionID             string          `json:"session_id"`
	TranscriptPath        string          `json:"transcript_path"`
	CWD                   string          `json:"cwd"`
	HookEventName         string          `json:"hook_event_name"`
	PermissionMode        string          `json:"permission_mode"`
	PromptID              string          `json:"prompt_id"`
	ToolUseID             string          `json:"tool_use_id"`
	ToolName              string          `json:"tool_name"`
	ToolInput             json.RawMessage `json:"tool_input"`
	PermissionSuggestions json.RawMessage `json:"permission_suggestions"`
	AgentID               json.RawMessage `json:"agent_id"`
	AgentType             json.RawMessage `json:"agent_type"`
}

func cmdHook(args []string, stdin io.Reader, stdout io.Writer) int {
	if len(args) == 0 {
		return 0
	}
	switch args[0] {
	case "permission-request":
		return runPermissionRequestHook(args[1:], stdin, stdout)
	case "devin-permission-request":
		return runDevinHook(proto.DevinEventPermissionRequest, args[1:], stdin, stdout)
	case "devin-post-tool-use":
		return runDevinHook(proto.DevinEventPostToolUse, args[1:], stdin, stdout)
	default:
		return 0
	}
}

func runPermissionRequestHook(args []string, stdin io.Reader, stdout io.Writer) int {
	fs := flag.NewFlagSet("permission-request", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sockPath := fs.String("socket", "", "corrald unix socket path")
	launchFlag := fs.String("launch", "", "corral launch token")
	timeoutSec := fs.Int("timeout", int(defaultHookWaitTimeout.Seconds()), "max wait seconds")
	subagentHoldSec := fs.Int("subagent-hold", proto.DefaultPermissionSubagentHoldSec, "max wait seconds for subagent requests (0 disables)")
	if err := fs.Parse(args); err != nil {
		return 0
	}
	sock := strings.TrimSpace(*sockPath)
	if sock == "" {
		return 0
	}
	launchToken := strings.TrimSpace(*launchFlag)
	if launchToken != "" && !proto.ValidPermissionLaunchToken(launchToken) {
		return 0
	}
	waitTimeout := defaultHookWaitTimeout
	if *timeoutSec > 0 && *timeoutSec <= int(defaultHookWaitTimeout.Seconds()) {
		waitTimeout = time.Duration(*timeoutSec) * time.Second
	}
	subHoldSec := *subagentHoldSec
	if subHoldSec < 0 {
		subHoldSec = 0
	} else if subHoldSec > proto.MaxPermissionSubagentHoldSec {
		subHoldSec = proto.MaxPermissionSubagentHoldSec
	}

	if stdin == nil {
		return 0
	}
	raw, err := io.ReadAll(io.LimitReader(stdin, maxExitPlanHookStdinBytes+1))
	if err != nil || len(raw) == 0 || len(raw) > maxExitPlanHookStdinBytes {
		return 0
	}

	var in claudePermissionHookInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return 0
	}

	// Subagent requests carry a non-empty agent_id (a main-session --agent run
	// carries agent_type without agent_id and is treated as a main request).
	// When --subagent-hold is 0, exit at once with no output so Claude Code
	// opens its terminal dialog immediately.
	agentID := extractJSONString(in.AgentID)
	agentType := ""
	isSubagent := agentID != ""
	if isSubagent {
		if subHoldSec <= 0 {
			return 0
		}
		if len(agentID) > proto.MaxPermissionAgentIDBytes || hasControlChar(agentID) {
			return 0
		}
		agentType = extractJSONString(in.AgentType)
		if len(agentType) > proto.MaxPermissionAgentTypeBytes || hasControlChar(agentType) {
			return 0
		}
		// Give corrald's exact hold timer a brief grace margin to reply with
		// reason=timeout before the hook closes the socket on its own deadline.
		subWait := time.Duration(subHoldSec)*time.Second + 500*time.Millisecond
		if subWait < waitTimeout || subHoldSec == proto.MaxPermissionSubagentHoldSec {
			waitTimeout = subWait
		}
	}
	if hookWaitTimeoutOverride > 0 {
		waitTimeout = hookWaitTimeoutOverride
	}

	if in.HookEventName != "" && in.HookEventName != "PermissionRequest" {
		return 0
	}
	if strings.TrimSpace(in.SessionID) == "" && strings.TrimSpace(in.TranscriptPath) == "" {
		return 0
	}
	toolName := strings.TrimSpace(in.ToolName)
	if toolName != "ExitPlanMode" && len(raw) > maxHookStdinBytes {
		return 0
	}
	if isSubagent && toolName == "ExitPlanMode" {
		return 0
	}
	if !proto.ValidPermissionToolName(toolName) || !hookToolHandled(toolName, in.ToolInput) {
		return 0
	}
	var (
		compactInput  json.RawMessage
		origPlanInput json.RawMessage
		planTruncated bool
	)
	if toolName == "ExitPlanMode" {
		var ok bool
		compactInput, origPlanInput, planTruncated, ok = prepareExitPlanToolInput(in.ToolInput, proto.MaxPermissionToolInputBytes)
		if !ok {
			return 0
		}
	} else {
		compactInput = compactRaw(in.ToolInput)
		if len(compactInput) > proto.MaxPermissionToolInputBytes {
			return 0
		}
	}

	deadline := time.Now().Add(waitTimeout)
	dialTimeout := hookDialTimeout
	if rem := time.Until(deadline); rem <= 0 {
		return 0
	} else if rem < dialTimeout {
		dialTimeout = rem
	}

	d := net.Dialer{Timeout: dialTimeout}
	conn, err := d.Dial("unix", sock)
	if err != nil {
		return 0
	}
	defer conn.Close()

	unixConn, ok := conn.(*net.UnixConn)
	if !ok {
		return 0
	}
	if err := hookPeerUIDCheck(unixConn, uint32(os.Geteuid())); err != nil {
		return 0
	}

	params := proto.PermissionRegisterParams{
		LaunchToken:           launchToken,
		SessionID:             strings.TrimSpace(in.SessionID),
		TranscriptPath:        strings.TrimSpace(in.TranscriptPath),
		CWD:                   strings.TrimSpace(in.CWD),
		PromptID:              strings.TrimSpace(in.PromptID),
		PermissionMode:        strings.TrimSpace(in.PermissionMode),
		ToolUseID:             strings.TrimSpace(in.ToolUseID),
		ToolName:              toolName,
		ToolInput:             compactInput,
		PermissionSuggestions: boundedPermissionSuggestions(in.PermissionSuggestions),
		PlanTruncated:         planTruncated,
	}
	if isSubagent {
		params.AgentID = agentID
		params.AgentType = agentType
		params.HoldSeconds = subHoldSec
	}
	rawParams, err := json.Marshal(params)
	if err != nil || len(rawParams) > proto.MaxPermissionRegisterParamsBytes {
		return 0
	}

	writeDeadline := time.Now().Add(hookWriteTimeout)
	if writeDeadline.After(deadline) {
		writeDeadline = deadline
	}
	_ = conn.SetWriteDeadline(writeDeadline)
	if err := proto.WriteJSON(conn, proto.Request{
		ID:     1,
		Method: proto.MethodPermissionRegister,
		Params: rawParams,
	}); err != nil {
		return 0
	}
	// Enforce the single shared hold deadline across the entire no-reply wait.
	_ = conn.SetDeadline(deadline)

	for {
		var env proto.Envelope
		if err := proto.ReadJSON(conn, &env); err != nil {
			return 0
		}
		if env.IsEvent() {
			continue
		}
		if env.ID != 1 {
			continue
		}
		if env.Error != nil || len(env.Result) == 0 {
			return 0
		}
		var res proto.PermissionRegisterResult
		if err := json.Unmarshal(env.Result, &res); err != nil {
			return 0
		}
		if res.Action != proto.PermissionActionDecision || len(res.Output) == 0 || !json.Valid(res.Output) {
			return 0
		}
		out := bytes.TrimSpace(res.Output)
		if len(out) == 0 {
			return 0
		}
		if toolName == "ExitPlanMode" && planTruncated {
			out = restoreExitPlanUpdatedInput(out, origPlanInput)
		}
		_, _ = stdout.Write(append(out, '\n'))
		return 0
	}
}

func extractJSONString(raw json.RawMessage) string {
	b := bytes.TrimSpace(raw)
	if len(b) == 0 || bytes.Equal(b, []byte("null")) || bytes.Equal(b, []byte(`""`)) {
		return ""
	}
	if b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return ""
		}
		return strings.TrimSpace(s)
	}
	// Non-string non-null JSON value: ignore booleans/containers, otherwise keep text.
	if b[0] == '{' || b[0] == '[' || bytes.Equal(b, []byte("false")) {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func hasControlChar(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

// hookToolHandled reports whether a PermissionRequest tool is handled through
// the structured hook channel (AskUserQuestion, main-agent ExitPlanMode, and
// ordinary tool approvals). EnterPlanMode and malformed AskUserQuestion /
// ExitPlanMode payloads return false so the hook exits immediately with no
// output.
func hookToolHandled(toolName string, toolInput json.RawMessage) bool {
	name := strings.TrimSpace(toolName)
	if name == "" {
		return false
	}
	switch name {
	case "EnterPlanMode":
		return false
	case "ExitPlanMode":
		return isExitPlanToolInputValid(toolInput)
	case "AskUserQuestion":
		var q struct {
			Questions []struct {
				Question string `json:"question"`
			} `json:"questions"`
		}
		if err := json.Unmarshal(toolInput, &q); err != nil || len(q.Questions) == 0 {
			return false
		}
		for _, item := range q.Questions {
			if strings.TrimSpace(item.Question) == "" {
				return false
			}
		}
		return true
	default:
		return true
	}
}

func compactRaw(raw json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, trimmed); err != nil {
		return trimmed
	}
	return json.RawMessage(buf.Bytes())
}
