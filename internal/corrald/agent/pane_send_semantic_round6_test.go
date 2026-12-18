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

// TestRound6Item6_AnsweredRequestAfterPreviousTurnDurationReturnsAlreadyAnswered
// reproduces review-p2-4 Section 4.6: when the log tail begins with a previous
// turn's system/turn_duration record followed by tool_use x, tool_result x,
// and a new pending tool_use y, submitting stale approval x MUST return
// already_answered (matching b2267e81), NOT instance_changed.
func TestRound6Item6_AnsweredRequestAfterPreviousTurnDurationReturnsAlreadyAnswered(t *testing.T) {
	pwdSem, ok := convo.ParseClaudePromptSemantic("Bash command\n\n  pwd\n\nDo you want to proceed?\n❯ 1. Yes\n  2. No\nEsc to cancel\n")
	if !ok || pwdSem == nil {
		t.Fatal("failed to parse Bash pwd prompt semantic")
	}

	home := t.TempDir()
	logDir := filepath.Join(home, ".claude", "projects", "-home-dev-sample-project")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sid := "66666666-6666-4666-8666-666666666666"
	logPath := filepath.Join(logDir, sid+".jsonl")
	logBody := strings.Join([]string{
		`{"type":"system","subtype":"turn_duration","durationMs":1200}`,
		`{"type":"assistant","cwd":"/home/dev/sample-project","message":{"content":[{"type":"tool_use","id":"toolu_r6_x","name":"Bash","input":{"command":"pwd"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_r6_x","content":"ok"}]}}`,
		`{"type":"assistant","cwd":"/home/dev/sample-project","message":{"content":[{"type":"tool_use","id":"toolu_r6_y","name":"Bash","input":{"command":"ls"}}]}}`,
		"",
	}, "\n")
	if err := os.WriteFile(logPath, []byte(logBody), 0o600); err != nil {
		t.Fatal(err)
	}

	gateStr := "sem:" + pwdSem.ContentHash + ":" + pwdSem.StateHash + ":" + hex.EncodeToString([]byte("toolu_r6_x"))
	pg := parseGate(gateStr)
	if !pg.sem || pg.semBad || pg.semInstanceID != "toolu_r6_x" {
		t.Fatalf("parseGate(%q) = %+v", gateStr, pg)
	}
	run := &gatedRun{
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

	chk, exitCode, reason := run.verifySemInstanceFor(pwdSem)
	if chk.Status != convo.InstanceAnswered || exitCode != 10 || reason != "already_answered" {
		t.Fatalf("got (status=%q, exit=%d, reason=%q), want (status=%q, exit=10, reason=%q)",
			chk.Status, exitCode, reason, convo.InstanceAnswered, "already_answered")
	}
}
