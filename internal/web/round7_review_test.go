package web

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"net"
	"strings"
	"sync"
	"testing"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/store"
)

// TestRound7Item4_CorraldGatedForwardsVerbatimCallIDBySwitch verifies that
// runGated forwards VerbatimCallID=false when both switches are OFF (matching
// b2267e81) and VerbatimCallID=true when either v2 switch is ON.
func TestRound7Item4_CorraldGatedForwardsVerbatimCallIDBySwitch(t *testing.T) {
	runCase := func(t *testing.T, receiptsOn, screenV2On, wantVerbatim bool) {
		var mu sync.Mutex
		var gotParams proto.PaneSendParams
		env := newFakeGatedEnv(t, func(conn net.Conn, req proto.Request) {
			if req.Method == proto.MethodPaneSend {
				mu.Lock()
				_ = json.Unmarshal(req.Params, &gotParams)
				mu.Unlock()
				resBytes, _ := json.Marshal(proto.PaneSendResult{Exit: 0})
				_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
			}
		})
		env.srv.approvalReceiptsEnabled = receiptsOn
		env.srv.screenMatchV2Enabled = screenV2On
		env.sess.Persistence = store.PersistTmux
		env.sess.TmuxSession = "work"
		env.sess.SetTmuxIdentity("$1", "99", "/tmp/tmux-1000/default")

		semGate := "sem:" + strings.Repeat("a", 64) + ":" + strings.Repeat("b", 64) + ":" + hex.EncodeToString([]byte("toolu_r7_x"))
		_, err := env.srv.runGated(context.Background(), env.sess, gatedReq{
			Gate:       semGate,
			Mode:       "tmux",
			Session:    "work",
			Pane:       "%1",
			PID:        100,
			Start:      200,
			SID:        "77777777-7777-4777-8777-777777777704",
			Keys:       []string{"Enter"},
			What:       "reply",
			LogPath:    "/home/dev/.claude/projects/-home-dev-sample-project/77777777-7777-4777-8777-777777777704.jsonl",
			PromptKind: string(convo.PromptKindClaudePermission),
			PromptTool: "Bash command",
		})
		if err != nil {
			t.Fatalf("runGated: %v", err)
		}
		mu.Lock()
		got := gotParams.VerbatimCallID
		mu.Unlock()
		if got != wantVerbatim {
			t.Fatalf("VerbatimCallID = %v, want %v (receiptsOn=%v screenV2On=%v)", got, wantVerbatim, receiptsOn, screenV2On)
		}
	}

	t.Run("both_switches_off_sends_false", func(t *testing.T) {
		runCase(t, false, false, false)
	})
	t.Run("receipts_on_sends_true", func(t *testing.T) {
		runCase(t, true, false, true)
	})
	t.Run("screen_v2_on_sends_true", func(t *testing.T) {
		runCase(t, false, true, true)
	})
}
