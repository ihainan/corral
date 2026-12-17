package agent

import (
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/proto"
)

// TestRound7Item4_DefaultOffMatchesBaseline512KiBBoundary reproduces
// review-p2-5 Section 4.4: when both switches are OFF (VerbatimCallID == false)
// and the 512 KiB log read window cuts off the leading '{' of user/tool_result x
// (start of tool_result x to EOF == 524,289 bytes while semLogTailBytes == 524,288),
// corrald MUST match b2267e81 and return already_answered (exit 10), NOT
// instance_changed.
func TestRound7Item4_DefaultOffMatchesBaseline512KiBBoundary(t *testing.T) {
	pwdSem, ok := convo.ParseClaudePromptSemantic("Bash command\n\n  pwd\n\nDo you want to proceed?\n❯ 1. Yes\n  2. No\nEsc to cancel\n")
	if !ok || pwdSem == nil {
		t.Fatal("failed to parse Bash pwd prompt semantic")
	}

	home := t.TempDir()
	logDir := filepath.Join(home, ".claude", "projects", "-home-dev-sample-project")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sid := "77777777-7777-4777-8777-777777777704"
	logPath := filepath.Join(logDir, sid+".jsonl")

	lineUseX := `{"type":"assistant","cwd":"/home/dev/sample-project","message":{"content":[{"type":"tool_use","id":"toolu_r7_x","name":"Bash","input":{"command":"pwd"}}]}}` + "\n"
	lineResX := `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_r7_x","content":"ok"}]}}` + "\n"
	lineUseY := `{"type":"assistant","cwd":"/home/dev/sample-project","message":{"content":[{"type":"tool_use","id":"toolu_r7_y","name":"Bash","input":{"command":"ls"}}]}}` + "\n"

	// Build filler lines so that len(lineResX) + len(filler) + len(lineUseY) == semLogTailBytes + 1 (524,289).
	// Then reading the last semLogTailBytes (524,288) slices off exactly the leading '{' of lineResX!
	const targetTailPlusOne = semLogTailBytes + 1
	needFiller := targetTailPlusOne - len(lineResX) - len(lineUseY)
	if needFiller <= 0 {
		t.Fatalf("unexpected negative filler length %d", needFiller)
	}
	fillerPrefix := `{"type":"assistant","message":{"content":[{"type":"text","text":"`
	fillerSuffix := `"}]}}` + "\n"
	padLen := needFiller - len(fillerPrefix) - len(fillerSuffix)
	if padLen < 0 {
		t.Fatalf("unexpected negative padLen %d", padLen)
	}
	filler := fillerPrefix + strings.Repeat("a", padLen) + fillerSuffix
	if len(lineResX)+len(filler)+len(lineUseY) != targetTailPlusOne {
		t.Fatalf("tail distance = %d, want %d", len(lineResX)+len(filler)+len(lineUseY), targetTailPlusOne)
	}

	if err := os.WriteFile(logPath, []byte(lineUseX+lineResX+filler+lineUseY), 0o600); err != nil {
		t.Fatal(err)
	}

	gateStr := "sem:" + pwdSem.ContentHash + ":" + pwdSem.StateHash + ":" + hex.EncodeToString([]byte("toolu_r7_x"))
	pg := parseGate(gateStr)
	if !pg.sem || pg.semBad || pg.semInstanceID != "toolu_r7_x" {
		t.Fatalf("parseGate(%q) = %+v", gateStr, pg)
	}

	// Default-off (zero-value VerbatimCallID == false): matches b2267e81 already_answered!
	runOff := &gatedRun{
		ps: &PaneSender{val: NewPathValidator(home, uint32(os.Getuid()), "")},
		p: proto.PaneSendParams{
			PromptKind: string(pwdSem.Kind),
			PromptTool: pwdSem.ToolName,
			LogPath:    logPath,
			SID:        sid,
		},
		pg:     pg,
		curSem: pwdSem,
	}
	chkOff, codeOff, reasonOff := runOff.verifySemInstanceFor(pwdSem)
	if chkOff.Status != convo.InstanceAnswered || codeOff != 10 || reasonOff != "already_answered" {
		t.Fatalf("default-off boundary: got (status=%q, exit=%d, reason=%q), want (status=%q, exit=10, reason=%q)",
			chkOff.Status, codeOff, reasonOff, convo.InstanceAnswered, "already_answered")
	}

	// Enabled (VerbatimCallID == true): keeps strict JSONL parsing (ignores truncated
	// leading fragment without '{' and sees pending toolu_r7_y as superseded).
	runOn := &gatedRun{
		ps: &PaneSender{val: NewPathValidator(home, uint32(os.Getuid()), "")},
		p: proto.PaneSendParams{
			PromptKind:     string(pwdSem.Kind),
			PromptTool:     pwdSem.ToolName,
			LogPath:        logPath,
			SID:            sid,
			VerbatimCallID: true,
		},
		pg:     pg,
		curSem: pwdSem,
	}
	chkOn, codeOn, reasonOn := runOn.verifySemInstanceFor(pwdSem)
	if chkOn.Status != convo.InstanceSuperseded || codeOn != 10 || reasonOn != "instance_changed" {
		t.Fatalf("enabled strict boundary: got (status=%q, exit=%d, reason=%q), want (status=%q, exit=10, reason=%q)",
			chkOn.Status, codeOn, reasonOn, convo.InstanceSuperseded, "instance_changed")
	}
}
