//go:build linux

package daemon

import (
	"bytes"
	"encoding/json"
	"flag"
	"io"
	"net"
	"strings"
	"time"

	"github.com/ihainan/corral/internal/corrald/proto"
)

const (
	// maxHookStdinBytes caps the JSON read from Claude Code's hook stdin.
	maxHookStdinBytes = 256 << 10

	// hookDialTimeout bounds dialing the local corrald Unix socket. Missing or
	// unlistening sockets fail synchronously in <1 ms with ENOENT/ECONNREFUSED.
	hookDialTimeout = 200 * time.Millisecond

	// hookWriteTimeout bounds writing the permission.register RPC frame.
	hookWriteTimeout = 2 * time.Second

	// defaultHookWaitTimeout slightly exceeds corrald's 10-minute hold deadline
	// so the daemon's own release arrives first while guaranteeing the hook
	// process always exits within Claude Code's 660 s hook timeout.
	defaultHookWaitTimeout = 610 * time.Second
)

type claudePermissionHookInput struct {
	SessionID             string          `json:"session_id"`
	TranscriptPath        string          `json:"transcript_path"`
	CWD                   string          `json:"cwd"`
	HookEventName         string          `json:"hook_event_name"`
	PermissionMode        string          `json:"permission_mode"`
	PromptID              string          `json:"prompt_id"`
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
	default:
		return 0
	}
}

func runPermissionRequestHook(args []string, stdin io.Reader, stdout io.Writer) int {
	fs := flag.NewFlagSet("permission-request", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sockPath := fs.String("socket", "", "corrald unix socket path")
	timeoutSec := fs.Int("timeout", int(defaultHookWaitTimeout.Seconds()), "max wait seconds")
	if err := fs.Parse(args); err != nil {
		return 0
	}
	sock := strings.TrimSpace(*sockPath)
	if sock == "" {
		return 0
	}
	waitTimeout := defaultHookWaitTimeout
	if *timeoutSec > 0 && *timeoutSec <= 3600 {
		waitTimeout = time.Duration(*timeoutSec) * time.Second
	}

	if stdin == nil {
		return 0
	}
	raw, err := io.ReadAll(io.LimitReader(stdin, maxHookStdinBytes+1))
	if err != nil || len(raw) == 0 || len(raw) > maxHookStdinBytes {
		return 0
	}

	var in claudePermissionHookInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return 0
	}

	// Subagent requests carry agent_id (and/or agent_type): phase 2b scope.
	// Return at once with no output so Claude Code opens its terminal dialog.
	if hasNonEmptyJSONValue(in.AgentID) {
		return 0
	}

	if in.HookEventName != "" && in.HookEventName != "PermissionRequest" {
		return 0
	}
	if strings.TrimSpace(in.SessionID) == "" && strings.TrimSpace(in.TranscriptPath) == "" {
		return 0
	}
	if !hookToolHandled(in.ToolName, in.ToolInput) {
		return 0
	}

	d := net.Dialer{Timeout: hookDialTimeout}
	conn, err := d.Dial("unix", sock)
	if err != nil {
		return 0
	}
	defer conn.Close()

	params := proto.PermissionRegisterParams{
		SessionID:             strings.TrimSpace(in.SessionID),
		TranscriptPath:        strings.TrimSpace(in.TranscriptPath),
		CWD:                   strings.TrimSpace(in.CWD),
		PromptID:              strings.TrimSpace(in.PromptID),
		PermissionMode:        strings.TrimSpace(in.PermissionMode),
		ToolName:              strings.TrimSpace(in.ToolName),
		ToolInput:             compactRaw(in.ToolInput),
		PermissionSuggestions: compactRaw(in.PermissionSuggestions),
	}
	rawParams, err := json.Marshal(params)
	if err != nil {
		return 0
	}

	_ = conn.SetWriteDeadline(time.Now().Add(hookWriteTimeout))
	if err := proto.WriteJSON(conn, proto.Request{
		ID:     1,
		Method: proto.MethodPermissionRegister,
		Params: rawParams,
	}); err != nil {
		return 0
	}
	_ = conn.SetWriteDeadline(time.Time{})
	_ = conn.SetReadDeadline(time.Now().Add(waitTimeout))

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
		_, _ = stdout.Write(append(out, '\n'))
		return 0
	}
}

func hasNonEmptyJSONValue(raw json.RawMessage) bool {
	b := bytes.TrimSpace(raw)
	if len(b) == 0 || bytes.Equal(b, []byte("null")) || bytes.Equal(b, []byte(`""`)) {
		return false
	}
	return true
}

// hookToolHandled reports whether a PermissionRequest tool is handled in phase
// 2a (main-agent AskUserQuestion and ordinary tool approvals). Plan-mode tools
// (ExitPlanMode, EnterPlanMode) and malformed AskUserQuestion payloads return
// false so the hook exits immediately with no output.
func hookToolHandled(toolName string, toolInput json.RawMessage) bool {
	name := strings.TrimSpace(toolName)
	if name == "" {
		return false
	}
	switch name {
	case "ExitPlanMode", "EnterPlanMode":
		return false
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
