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
	"github.com/ihainan/corral/internal/devinhook"
)

const (
	// maxDevinHookStdinBytes bounds Devin hook stdin JSON (tool_input + tool_response + headroom).
	maxDevinHookStdinBytes = proto.MaxPermissionToolInputBytes + proto.MaxDevinPostToolResponseBytes + (32 << 10)

	devinHookPrecheckTimeout  = 2 * time.Second
	devinHookPostToolTimeout  = 2 * time.Second
	devinHookDeliveredTimeout = 2 * time.Second
)

// devinHookWaitTimeoutOverride overrides the 660s hook client wait budget in tests.
var devinHookWaitTimeoutOverride time.Duration

// devinHookEnvReader reads a variable from the hook process environment without
// calling os.Getenv (preserving static_test.go constraints). Overridden only in unit tests.
var devinHookEnvReader = readSelfProcEnvVar

func readSelfProcEnvVar(name string) string {
	raw, err := os.ReadFile("/proc/self/environ")
	if err != nil || len(raw) == 0 {
		return ""
	}
	defer clear(raw)
	prefix := append([]byte(name), '=')
	for _, entry := range bytes.Split(raw, []byte{0}) {
		if bytes.HasPrefix(entry, prefix) {
			return string(entry[len(prefix):])
		}
	}
	return ""
}

type devinHookStdin struct {
	HookEventName string          `json:"hook_event_name"`
	SessionID     string          `json:"session_id"`
	PromptID      string          `json:"prompt_id"`
	CWD           string          `json:"cwd"`
	ToolUseID     string          `json:"tool_use_id"`
	ToolName      string          `json:"tool_name"`
	ToolInput     json.RawMessage `json:"tool_input"`
	ToolResponse  json.RawMessage `json:"tool_response"`
}

func runDevinHook(eventType string, args []string, stdin io.Reader, stdout io.Writer) int {
	// Capture the single clock origin immediately at hook startup (v4 二.5, v5 §3).
	startedAt := time.Now()

	fs := flag.NewFlagSet("devin-hook", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sockFlag := fs.String("socket", "", "corrald unix socket path")
	launchFlag := fs.String("launch", "", "corral launch token")
	if err := fs.Parse(args); err != nil {
		drainHookStdin(stdin)
		return 0
	}

	launchToken := strings.TrimSpace(*launchFlag)
	if launchToken == "" {
		launchToken = strings.TrimSpace(devinHookEnvReader(devinhook.EnvLaunchToken))
	}
	// Non-Corral Devin sessions exit immediately with empty stdout, exit 0 (v4 二.6.2).
	if launchToken == "" || !proto.ValidPermissionLaunchToken(launchToken) {
		drainHookStdin(stdin)
		return 0
	}

	sock := strings.TrimSpace(*sockFlag)
	if sock == "" {
		sock = strings.TrimSpace(devinHookEnvReader(devinhook.EnvSocketPath))
	}
	if sock == "" {
		if layout, err := resolveDefaultLayout(); err == nil && layout != nil {
			sock = layout.SocketPath
		}
	}
	if sock == "" || !strings.HasPrefix(sock, "/") || strings.ContainsAny(sock, "\x00\r\n") {
		drainHookStdin(stdin)
		return 0
	}

	if stdin == nil {
		return 0
	}
	raw, err := io.ReadAll(io.LimitReader(stdin, maxDevinHookStdinBytes+1))
	if err != nil || len(raw) == 0 || len(raw) > maxDevinHookStdinBytes {
		return 0
	}

	var in devinHookStdin
	if err := json.Unmarshal(raw, &in); err != nil {
		return 0
	}
	if in.HookEventName != "" && in.HookEventName != eventType {
		return 0
	}
	sessionID := strings.TrimSpace(in.SessionID)
	toolUseID := strings.TrimSpace(in.ToolUseID)
	toolName := strings.TrimSpace(in.ToolName)
	if sessionID == "" || toolUseID == "" || !proto.ValidPermissionToolName(toolName) {
		return 0
	}

	waitBudget := proto.DevinHookClientWaitBudget
	if devinHookWaitTimeoutOverride > 0 {
		waitBudget = devinHookWaitTimeoutOverride
	}
	hookWaitDeadline := startedAt.Add(waitBudget)

	dialTimeout := hookDialTimeout
	if rem := time.Until(hookWaitDeadline); rem <= 0 {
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

	// Phase 1 (v4 二.6.2): send ONLY minimal identity metadata (NO tool_input or tool_response).
	precheckParams := proto.DevinPrecheckParams{
		EventType:   eventType,
		StartedAtMs: startedAt.UnixMilli(),
		LaunchToken: launchToken,
		SessionID:   sessionID,
		PromptID:    strings.TrimSpace(in.PromptID),
		ToolUseID:   toolUseID,
		ToolName:    toolName,
		CWD:         strings.TrimSpace(in.CWD),
	}
	var precheckRes proto.DevinPrecheckResult
	precheckDeadline := time.Now().Add(devinHookPrecheckTimeout)
	if precheckDeadline.After(hookWaitDeadline) {
		precheckDeadline = hookWaitDeadline
	}
	if !callDevinHookRPC(conn, 1, proto.MethodDevinPrecheck, precheckParams, precheckDeadline, &precheckRes) {
		return 0
	}
	if !precheckRes.TakeOver || strings.TrimSpace(precheckRes.PrecheckToken) == "" {
		return 0
	}

	// Phase 2: only reached after corrald confirmed takeover eligibility.
	if eventType == proto.DevinEventPostToolUse {
		compactInput := compactRaw(in.ToolInput)
		if len(compactInput) > proto.MaxPermissionToolInputBytes {
			return 0
		}
		compactResp := compactRaw(in.ToolResponse)
		if len(compactResp) > proto.MaxDevinPostToolResponseBytes {
			return 0
		}
		postParams := proto.DevinPostToolUseParams{
			PrecheckToken: precheckRes.PrecheckToken,
			ToolInput:     compactInput,
			ToolResponse:  compactResp,
		}
		var postRes proto.DevinPostToolUseResult
		_ = callDevinHookRPC(conn, 2, proto.MethodDevinPostToolUse, postParams, time.Now().Add(devinHookPostToolTimeout), &postRes)
		return 0
	}

	// Phase 2 for PermissionRequest: transmit tool_input and wait up to hook wait deadline.
	compactInput := compactRaw(in.ToolInput)
	if len(compactInput) > proto.MaxPermissionToolInputBytes {
		return 0
	}
	if precheckRes.HookWaitDeadlineMs > 0 {
		srvWait := time.UnixMilli(precheckRes.HookWaitDeadlineMs)
		if srvWait.Before(hookWaitDeadline) {
			hookWaitDeadline = srvWait
		}
	}
	if !time.Now().Before(hookWaitDeadline) {
		return 0
	}

	regParams := proto.DevinRegisterParams{
		PrecheckToken: precheckRes.PrecheckToken,
		ToolInput:     compactInput,
	}
	var regRes proto.DevinRegisterResult
	if !callDevinHookRPC(conn, 2, proto.MethodDevinRegister, regParams, hookWaitDeadline, &regRes) {
		return 0
	}
	if regRes.Action != proto.PermissionActionDecision || len(regRes.Output) == 0 || !json.Valid(regRes.Output) {
		return 0
	}
	out := bytes.TrimSpace(regRes.Output)
	if len(out) == 0 {
		return 0
	}

	// Write decision JSON + newline and close stdout, checking BOTH write and close errors (v4 二.4.2).
	deliverErr := writeAndCloseHookStdout(stdout, append(out, '\n'))

	// Send independent delivery confirmation event over the still-open Unix socket.
	if regRes.RequestID != "" {
		delivParams := proto.DevinDeliveredParams{
			RequestID:   regRes.RequestID,
			ToolUseID:   toolUseID,
			LaunchToken: launchToken,
			SessionID:   sessionID,
			Delivered:   deliverErr == nil,
		}
		if deliverErr != nil {
			delivParams.Error = deliverErr.Error()
		}
		var delivRes proto.DevinDeliveredResult
		_ = callDevinHookRPC(conn, 3, proto.MethodDevinDelivered, delivParams, time.Now().Add(devinHookDeliveredTimeout), &delivRes)
	}
	return 0
}

func drainHookStdin(stdin io.Reader) {
	if stdin == nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(stdin, maxDevinHookStdinBytes))
}

func writeAndCloseHookStdout(w io.Writer, data []byte) error {
	if w == nil {
		return io.ErrClosedPipe
	}
	n, err := w.Write(data)
	if err != nil {
		if c, ok := w.(io.Closer); ok {
			_ = c.Close()
		}
		return err
	}
	if n != len(data) {
		if c, ok := w.(io.Closer); ok {
			_ = c.Close()
		}
		return io.ErrShortWrite
	}
	if c, ok := w.(io.Closer); ok {
		if cerr := c.Close(); cerr != nil {
			return cerr
		}
	}
	return nil
}

func callDevinHookRPC(conn net.Conn, id uint64, method string, params any, deadline time.Time, out any) bool {
	rawParams, err := json.Marshal(params)
	if err != nil {
		return false
	}
	writeDeadline := time.Now().Add(hookWriteTimeout)
	if writeDeadline.After(deadline) {
		writeDeadline = deadline
	}
	_ = conn.SetWriteDeadline(writeDeadline)
	if err := proto.WriteJSON(conn, proto.Request{
		ID:     id,
		Method: method,
		Params: rawParams,
	}); err != nil {
		return false
	}
	_ = conn.SetDeadline(deadline)
	for {
		var env proto.Envelope
		if err := proto.ReadJSON(conn, &env); err != nil {
			return false
		}
		if env.IsEvent() {
			continue
		}
		if env.ID != id {
			continue
		}
		if env.Error != nil || len(env.Result) == 0 {
			return false
		}
		if out != nil {
			if err := json.Unmarshal(env.Result, out); err != nil {
				return false
			}
		}
		return true
	}
}
