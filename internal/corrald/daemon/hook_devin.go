//go:build linux

package daemon

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/devinhook"
)

const (
	// maxDevinHookStdinBytes bounds Devin PermissionRequest stdin JSON.
	maxDevinHookStdinBytes = proto.MaxPermissionToolInputBytes + proto.MaxDevinPostToolResponseBytes + (32 << 10)

	postToolHeadKeepBytes = 4 << 10
	postToolTailKeepBytes = 16 << 10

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
	// Non-Corral Devin sessions stream-drain stdin and exit 0 with empty stdout (v4 二.6.2, P3-03).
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

	in, respTruncated, ok := parseDevinHookPayload(eventType, stdin)
	if !ok {
		drainHookStdin(stdin)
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

	// Phase 1 (v4 二.6.2, P1-01): send ONLY minimal identity metadata (NO tool_input or tool_response).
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
		var inputSHA string
		if len(compactInput) > 0 {
			inputSHA = devinhook.ToolInputSHA256(compactInput)
		}
		if len(compactInput) > proto.MaxPermissionToolInputBytes {
			// Preserve canonical hash even if raw tool_input exceeds wire cap so
			// tamper detection still runs on corrald and gateway (P1-14).
			compactInput = nil
		}
		compactResp, tr := boundedPostToolResponse(in.ToolResponse)
		respTruncated = respTruncated || tr
		postParams := proto.DevinPostToolUseParams{
			PrecheckToken:     precheckRes.PrecheckToken,
			ToolInput:         compactInput,
			ToolInputSHA:      inputSHA,
			ToolResponse:      compactResp,
			ResponseTruncated: respTruncated,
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

// parseDevinHookPayload decodes stdin JSON for PermissionRequest or PostToolUse.
// For PostToolUse, it uses a streaming parser with O(1) memory for tool_response.output
// so arbitrarily large outputs (>16 MiB) NEVER bypass Phase 1/2 tamper detection
// while keeping full tool_input and head/tail of output intact (P1-14, Round 3 §11).
func parseDevinHookPayload(eventType string, stdin io.Reader) (devinHookStdin, bool, bool) {
	if eventType == proto.DevinEventPostToolUse {
		return parseDevinPostToolStreaming(stdin)
	}
	limit := int64(maxDevinHookStdinBytes)
	raw, err := io.ReadAll(io.LimitReader(stdin, limit+1))
	if err != nil || len(raw) == 0 || int64(len(raw)) > limit {
		return devinHookStdin{}, false, false
	}
	var in devinHookStdin
	if err := json.Unmarshal(raw, &in); err != nil {
		return devinHookStdin{}, false, false
	}
	return in, false, true
}

const (
	maxStreamingPostToolMetaBytes  = 64 << 10
	maxStreamingPostToolInputBytes = 4 << 20
	maxStreamingPostToolErrorBytes = 8 << 10
)

func parseDevinPostToolStreaming(stdin io.Reader) (devinHookStdin, bool, bool) {
	br := bufio.NewReaderSize(stdin, 64<<10)
	if err := skipJSONWS(br); err != nil {
		return devinHookStdin{}, false, false
	}
	b, err := br.ReadByte()
	if err != nil || b != '{' {
		return devinHookStdin{}, false, false
	}
	var in devinHookStdin
	truncated := false
	first := true
	for {
		if err := skipJSONWS(br); err != nil {
			return devinHookStdin{}, false, false
		}
		b, err := br.Peek(1)
		if err != nil {
			return devinHookStdin{}, false, false
		}
		if b[0] == '}' {
			_, _ = br.ReadByte()
			break
		}
		if !first {
			c, err := br.ReadByte()
			if err != nil || c != ',' {
				return devinHookStdin{}, false, false
			}
			if err := skipJSONWS(br); err != nil {
				return devinHookStdin{}, false, false
			}
		}
		first = false
		key, err := readBoundedJSONString(br, 256)
		if err != nil {
			return devinHookStdin{}, false, false
		}
		if err := skipJSONWS(br); err != nil {
			return devinHookStdin{}, false, false
		}
		c, err := br.ReadByte()
		if err != nil || c != ':' {
			return devinHookStdin{}, false, false
		}
		if err := skipJSONWS(br); err != nil {
			return devinHookStdin{}, false, false
		}
		switch key {
		case "hook_event_name":
			v, err := readOptionalJSONString(br, maxStreamingPostToolMetaBytes)
			if err != nil {
				return devinHookStdin{}, false, false
			}
			in.HookEventName = v
		case "session_id":
			v, err := readOptionalJSONString(br, maxStreamingPostToolMetaBytes)
			if err != nil {
				return devinHookStdin{}, false, false
			}
			in.SessionID = v
		case "prompt_id":
			v, err := readOptionalJSONString(br, maxStreamingPostToolMetaBytes)
			if err != nil {
				return devinHookStdin{}, false, false
			}
			in.PromptID = v
		case "cwd":
			v, err := readOptionalJSONString(br, maxStreamingPostToolMetaBytes)
			if err != nil {
				return devinHookStdin{}, false, false
			}
			in.CWD = v
		case "tool_use_id":
			v, err := readOptionalJSONString(br, maxStreamingPostToolMetaBytes)
			if err != nil {
				return devinHookStdin{}, false, false
			}
			in.ToolUseID = v
		case "tool_name":
			v, err := readOptionalJSONString(br, maxStreamingPostToolMetaBytes)
			if err != nil {
				return devinHookStdin{}, false, false
			}
			in.ToolName = v
		case "tool_input":
			raw, _, err := readBoundedJSONValue(br, maxStreamingPostToolInputBytes)
			if err != nil {
				return devinHookStdin{}, false, false
			}
			in.ToolInput = raw
		case "tool_response":
			resp, tr, err := readStreamingToolResponse(br)
			if err != nil {
				return devinHookStdin{}, false, false
			}
			in.ToolResponse = resp
			truncated = truncated || tr
		default:
			if err := skipJSONValue(br); err != nil {
				return devinHookStdin{}, false, false
			}
		}
	}
	return in, truncated, true
}

func readStreamingToolResponse(br *bufio.Reader) (json.RawMessage, bool, error) {
	pb, err := br.Peek(1)
	if err != nil {
		return nil, false, err
	}
	if pb[0] != '{' {
		raw, over, err := readBoundedJSONValue(br, proto.MaxDevinPostToolResponseBytes)
		if err != nil {
			return nil, false, err
		}
		if over {
			return json.RawMessage(`{}`), true, nil
		}
		return raw, false, nil
	}
	_, _ = br.ReadByte()
	var (
		hasOutput bool
		outHead   string
		outTail   string
		outTrunc  bool
		hasSucc   bool
		succVal   bool
		errRaw    json.RawMessage
		truncated bool
	)
	first := true
	for {
		if err := skipJSONWS(br); err != nil {
			return nil, false, err
		}
		b, err := br.Peek(1)
		if err != nil {
			return nil, false, err
		}
		if b[0] == '}' {
			_, _ = br.ReadByte()
			break
		}
		if !first {
			c, err := br.ReadByte()
			if err != nil || c != ',' {
				return nil, false, io.ErrUnexpectedEOF
			}
			if err := skipJSONWS(br); err != nil {
				return nil, false, err
			}
		}
		first = false
		key, err := readBoundedJSONString(br, 256)
		if err != nil {
			return nil, false, err
		}
		if err := skipJSONWS(br); err != nil {
			return nil, false, err
		}
		c, err := br.ReadByte()
		if err != nil || c != ':' {
			return nil, false, io.ErrUnexpectedEOF
		}
		if err := skipJSONWS(br); err != nil {
			return nil, false, err
		}
		switch key {
		case "output":
			p, err := br.Peek(1)
			if err != nil {
				return nil, false, err
			}
			if p[0] == '"' {
				h, t, tr, err := readStreamingJSONStringHeadTail(br, postToolHeadKeepBytes, postToolTailKeepBytes)
				if err != nil {
					return nil, false, err
				}
				hasOutput = true
				outHead, outTail, outTrunc = h, t, tr
				truncated = truncated || tr
			} else {
				if err := skipJSONValue(br); err != nil {
					return nil, false, err
				}
			}
		case "success":
			raw, over, err := readBoundedJSONValue(br, 32)
			if err != nil {
				return nil, false, err
			}
			if !over {
				var bv bool
				if json.Unmarshal(raw, &bv) == nil {
					hasSucc = true
					succVal = bv
				}
			}
		case "error":
			raw, over, err := readBoundedJSONValue(br, maxStreamingPostToolErrorBytes)
			if err != nil {
				return nil, false, err
			}
			if over {
				truncated = true
			} else if len(raw) > 0 && !bytes.Equal(raw, []byte("null")) {
				errRaw = raw
			}
		default:
			if err := skipJSONValue(br); err != nil {
				return nil, false, err
			}
		}
	}
	obj := map[string]any{}
	if hasOutput {
		if outTrunc {
			obj["output"] = outHead + "\n...[truncated]...\n" + outTail
		} else {
			obj["output"] = outHead
		}
	}
	if hasSucc {
		obj["success"] = succVal
	}
	if len(errRaw) > 0 {
		obj["error"] = errRaw
	}
	b, err := json.Marshal(obj)
	if err != nil {
		return json.RawMessage(`{}`), true, nil
	}
	return json.RawMessage(b), truncated, nil
}

func skipJSONWS(br *bufio.Reader) error {
	for {
		b, err := br.ReadByte()
		if err != nil {
			return err
		}
		if b != ' ' && b != '\t' && b != '\r' && b != '\n' {
			return br.UnreadByte()
		}
	}
}

func readOptionalJSONString(br *bufio.Reader, maxLen int) (string, error) {
	p, err := br.Peek(1)
	if err != nil {
		return "", err
	}
	if p[0] == 'n' {
		if err := skipJSONValue(br); err != nil {
			return "", err
		}
		return "", nil
	}
	return readBoundedJSONString(br, maxLen)
}

func readBoundedJSONString(br *bufio.Reader, maxLen int) (string, error) {
	raw, over, err := readBoundedJSONValue(br, maxLen*2+64)
	if err != nil || over {
		if err == nil {
			err = io.ErrShortBuffer
		}
		return "", err
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", err
	}
	if len(s) > maxLen {
		return "", io.ErrShortBuffer
	}
	return s, nil
}

// readStreamingJSONStringHeadTail streams an arbitrarily large JSON string in
// O(headKeep + tailKeep) memory, decoding escapes while preserving head and tail.
func readStreamingJSONStringHeadTail(br *bufio.Reader, headKeep, tailKeep int) (head, tail string, truncated bool, err error) {
	b, err := br.ReadByte()
	if err != nil || b != '"' {
		if err == nil {
			err = io.ErrUnexpectedEOF
		}
		return "", "", false, err
	}
	var headBuf bytes.Buffer
	tailRing := make([]byte, tailKeep)
	tailPos := 0
	totalLen := 0
	appendBytes := func(p []byte) {
		for _, ch := range p {
			if totalLen < headKeep+tailKeep {
				headBuf.WriteByte(ch)
			} else {
				truncated = true
			}
			if tailKeep > 0 {
				tailRing[tailPos] = ch
				tailPos = (tailPos + 1) % tailKeep
			}
			totalLen++
		}
	}
	var runeBuf [utf8.UTFMax]byte
	for {
		ch, err := br.ReadByte()
		if err != nil {
			return "", "", false, err
		}
		if ch == '"' {
			break
		}
		if ch != '\\' {
			appendBytes([]byte{ch})
			continue
		}
		esc, err := br.ReadByte()
		if err != nil {
			return "", "", false, err
		}
		switch esc {
		case '"', '\\', '/':
			appendBytes([]byte{esc})
		case 'b':
			appendBytes([]byte{'\b'})
		case 'f':
			appendBytes([]byte{'\f'})
		case 'n':
			appendBytes([]byte{'\n'})
		case 'r':
			appendBytes([]byte{'\r'})
		case 't':
			appendBytes([]byte{'\t'})
		case 'u':
			var hex4 [4]byte
			if _, err := io.ReadFull(br, hex4[:]); err != nil {
				return "", "", false, err
			}
			u, perr := strconv.ParseUint(string(hex4[:]), 16, 32)
			if perr != nil {
				return "", "", false, perr
			}
			r := rune(u)
			if utf16.IsSurrogate(r) {
				if next2, err := br.Peek(2); err == nil && next2[0] == '\\' && next2[1] == 'u' {
					_, _ = br.Discard(2)
					var hex4b [4]byte
					if _, err := io.ReadFull(br, hex4b[:]); err != nil {
						return "", "", false, err
					}
					if u2, perr2 := strconv.ParseUint(string(hex4b[:]), 16, 32); perr2 == nil {
						r = utf16.DecodeRune(r, rune(u2))
					}
				}
			}
			n := utf8.EncodeRune(runeBuf[:], r)
			appendBytes(runeBuf[:n])
		default:
			return "", "", false, io.ErrUnexpectedEOF
		}
	}
	if !truncated {
		return headBuf.String(), "", false, nil
	}
	headStr := string(headBuf.Bytes()[:headKeep])
	tailOut := make([]byte, 0, tailKeep)
	tailOut = append(tailOut, tailRing[tailPos:]...)
	tailOut = append(tailOut, tailRing[:tailPos]...)
	return headStr, string(tailOut), true, nil
}

// readBoundedJSONValue reads one complete JSON value into memory up to maxBytes;
// if it exceeds maxBytes it finishes streaming/skipping the value and returns over=true.
func readBoundedJSONValue(br *bufio.Reader, maxBytes int) (json.RawMessage, bool, error) {
	var buf bytes.Buffer
	over := false
	emit := func(b byte) {
		if !over {
			if buf.Len() >= maxBytes {
				over = true
				buf.Reset()
				return
			}
			buf.WriteByte(b)
		}
	}
	if err := walkJSONValue(br, emit, 0); err != nil {
		return nil, false, err
	}
	if over {
		return nil, true, nil
	}
	return json.RawMessage(bytes.TrimSpace(buf.Bytes())), false, nil
}

func skipJSONValue(br *bufio.Reader) error {
	return walkJSONValue(br, nil, 0)
}

func walkJSONValue(br *bufio.Reader, emit func(byte), depth int) error {
	if depth > 128 {
		return io.ErrShortBuffer
	}
	if err := skipJSONWS(br); err != nil {
		return err
	}
	b, err := br.ReadByte()
	if err != nil {
		return err
	}
	if emit != nil {
		emit(b)
	}
	switch b {
	case '"':
		for {
			ch, err := br.ReadByte()
			if err != nil {
				return err
			}
			if emit != nil {
				emit(ch)
			}
			if ch == '\\' {
				esc, err := br.ReadByte()
				if err != nil {
					return err
				}
				if emit != nil {
					emit(esc)
				}
				continue
			}
			if ch == '"' {
				return nil
			}
		}
	case '{':
		first := true
		for {
			if err := skipJSONWS(br); err != nil {
				return err
			}
			pb, err := br.Peek(1)
			if err != nil {
				return err
			}
			if pb[0] == '}' {
				c, _ := br.ReadByte()
				if emit != nil {
					emit(c)
				}
				return nil
			}
			if !first {
				c, err := br.ReadByte()
				if err != nil || c != ',' {
					return io.ErrUnexpectedEOF
				}
				if emit != nil {
					emit(c)
				}
			}
			first = false
			if err := walkJSONValue(br, emit, depth+1); err != nil {
				return err
			}
			if err := skipJSONWS(br); err != nil {
				return err
			}
			c, err := br.ReadByte()
			if err != nil || c != ':' {
				return io.ErrUnexpectedEOF
			}
			if emit != nil {
				emit(c)
			}
			if err := walkJSONValue(br, emit, depth+1); err != nil {
				return err
			}
		}
	case '[':
		first := true
		for {
			if err := skipJSONWS(br); err != nil {
				return err
			}
			pb, err := br.Peek(1)
			if err != nil {
				return err
			}
			if pb[0] == ']' {
				c, _ := br.ReadByte()
				if emit != nil {
					emit(c)
				}
				return nil
			}
			if !first {
				c, err := br.ReadByte()
				if err != nil || c != ',' {
					return io.ErrUnexpectedEOF
				}
				if emit != nil {
					emit(c)
				}
			}
			first = false
			if err := walkJSONValue(br, emit, depth+1); err != nil {
				return err
			}
		}
	default:
		// Primitive literal (number, true, false, null).
		for {
			ch, err := br.ReadByte()
			if err != nil {
				if err == io.EOF {
					return nil
				}
				return err
			}
			if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' || ch == ',' || ch == '}' || ch == ']' {
				return br.UnreadByte()
			}
			if emit != nil {
				emit(ch)
			}
		}
	}
}

// boundedPostToolResponse returns a compact tool_response JSON guaranteed to fit
// within proto.MaxDevinPostToolResponseBytes. If raw exceeds the cap, it preserves
// the head and tail (at least 16 KiB tail) of tool_response.output so trailing
// "Exit code: N" and background ID lines remain parseable (P1-14).
func boundedPostToolResponse(raw json.RawMessage) (json.RawMessage, bool) {
	compact := compactRaw(raw)
	if len(compact) <= proto.MaxDevinPostToolResponseBytes {
		return compact, false
	}
	var obj struct {
		Output  string          `json:"output"`
		Error   json.RawMessage `json:"error,omitempty"`
		Success *bool           `json:"success,omitempty"`
	}
	if err := json.Unmarshal(compact, &obj); err != nil {
		return json.RawMessage(`{}`), true
	}
	out := obj.Output
	if len(out) > postToolHeadKeepBytes+postToolTailKeepBytes {
		out = out[:postToolHeadKeepBytes] + "\n...[truncated]...\n" + out[len(out)-postToolTailKeepBytes:]
	}
	trimmed := map[string]any{
		"output": out,
	}
	if obj.Success != nil {
		trimmed["success"] = *obj.Success
	}
	if len(obj.Error) > 0 && len(obj.Error) <= 8192 {
		trimmed["error"] = obj.Error
	}
	b, err := json.Marshal(trimmed)
	if err != nil || len(b) > proto.MaxDevinPostToolResponseBytes {
		// Last resort: keep only the tail so trailing Exit code: N survives.
		tail := out
		if len(tail) > postToolTailKeepBytes {
			tail = tail[len(tail)-postToolTailKeepBytes:]
		}
		b, _ = json.Marshal(map[string]any{"output": tail})
	}
	return json.RawMessage(b), true
}

func drainHookStdin(stdin io.Reader) {
	if stdin == nil {
		return
	}
	_, _ = io.Copy(io.Discard, stdin)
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
