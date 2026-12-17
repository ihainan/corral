package agent

import (
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/proto"
)

// TestRound4Item6A_CorraldVerifySemInstanceUsesVerbatimID exercises the real
// parseSemGate + (*gatedRun).verifySemInstanceFor path in corrald to verify
// that semantic final pre-send checks match Claude tool_use IDs verbatim (no
// TrimSpace):
//  1. Gate bound to " x ", log only has pending "x" -> MUST refuse (not exit 0).
//  2. Gate bound to " x ", log has pending " x " and unrelated tool_result "x"
//     -> MUST remain pending (exit 0), NOT already_answered.
func TestRound4Item6A_CorraldVerifySemInstanceUsesVerbatimID(t *testing.T) {
	pwdSem, ok := convo.ParseClaudePromptSemantic("Bash command\n\n  pwd\n\nDo you want to proceed?\n❯ 1. Yes\n  2. No\nEsc to cancel\n")
	if !ok || pwdSem == nil {
		t.Fatal("failed to parse Bash pwd prompt semantic")
	}

	makeRun := func(t *testing.T, logData string, instID string) *gatedRun {
		t.Helper()
		home := t.TempDir()
		projDir := filepath.Join(home, ".claude", "projects", "-home-dev-sample-project")
		if err := os.MkdirAll(projDir, 0o700); err != nil {
			t.Fatal(err)
		}
		sid := "11111111-1111-4111-8111-111111111111"
		logPath := filepath.Join(projDir, sid+".jsonl")
		if err := os.WriteFile(logPath, []byte(logData), 0o600); err != nil {
			t.Fatal(err)
		}
		gateStr := "sem:" + pwdSem.ContentHash + ":" + pwdSem.StateHash + ":" + hex.EncodeToString([]byte(instID))
		pg := parseGate(gateStr)
		if !pg.sem || pg.semBad || pg.semInstanceID != instID {
			t.Fatalf("parseGate(%q) = %+v, want sem=true semInstanceID=%q", gateStr, pg, instID)
		}
		return &gatedRun{
			ps: &PaneSender{
				val: NewPathValidator(home, uint32(os.Getuid()), ""),
			},
			p:      proto.PaneSendParams{LogPath: logPath, SID: sid, PromptKind: string(pwdSem.Kind), PromptTool: pwdSem.ToolName, VerbatimCallID: true},
			pg:     pg,
			curSem: pwdSem,
		}
	}

	t.Run("trimmed_log_id_must_not_match_verbatim_spaced_gate", func(t *testing.T) {
		logData := `{"type":"assistant","cwd":"/home/dev/sample-project","message":{"content":[{"type":"tool_use","id":"x","name":"Bash","input":{"command":"pwd"}}]}}` + "\n"
		r := makeRun(t, logData, " x ")
		chk, code, reason := r.verifySemInstanceFor(pwdSem)
		if code == 0 {
			t.Fatalf("corrald verifySemInstanceFor matched trimmed log ID \"x\" against verbatim gate \" x \" (chk=%+v); want non-zero refusal", chk)
		}
		if reason != "instance_changed" && reason != "instance_not_found" {
			t.Fatalf("unexpected refusal reason = %q (code=%d, chk=%+v)", reason, code, chk)
		}
	})

	t.Run("trimmed_result_id_must_not_mark_verbatim_spaced_call_answered", func(t *testing.T) {
		logData := `{"type":"assistant","cwd":"/home/dev/sample-project","message":{"content":[{"type":"tool_use","id":" x ","name":"Bash","input":{"command":"pwd"}}]}}` + "\n" +
			`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"x","content":"/home/dev/sample-project"}]}}` + "\n"
		r := makeRun(t, logData, " x ")
		chk, code, reason := r.verifySemInstanceFor(pwdSem)
		if code != 0 || chk.Status != convo.InstanceOK {
			t.Fatalf("corrald verifySemInstanceFor wrongly treated result for \"x\" as answering \" x \": code=%d reason=%q chk=%+v", code, reason, chk)
		}
	})
}
