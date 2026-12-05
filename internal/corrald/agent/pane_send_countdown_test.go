//go:build linux

package agent

import (
	"encoding/hex"
	"strings"
	"testing"

	"github.com/ihainan/corral/internal/corrald/proto"
)

func TestParseGateReplyCountdown(t *testing.T) {
	hash := strings.Repeat("a", 64)
	want := "Yes"
	wantHex := hex.EncodeToString([]byte(want))

	g1 := parseGate("replycd:" + hash + ":100:110")
	if g1.cdBad || g1.menuWantBad || g1.cdMasked != hash || g1.cdMin != 100 || g1.cdMax != 110 || g1.menuWant != "" {
		t.Fatalf("parseGate without target = %+v", g1)
	}
	if ActionCapForGate("replycd:"+hash+":100:110") != proto.ActionAnswerCard {
		t.Fatal("replycd gate must map to ActionAnswerCard")
	}

	g2 := parseGate("replycd:" + hash + ":100:110:" + wantHex)
	if g2.cdBad || g2.menuWantBad || g2.cdMasked != hash || g2.cdMin != 100 || g2.cdMax != 110 || g2.menuWant != want {
		t.Fatalf("parseGate with target = %+v", g2)
	}

	for _, bad := range []string{
		"replycd:short:100:110",
		"replycd:" + hash + ":120:110",
		"replycd:" + hash + ":-1:110",
		"replycd:" + hash + ":100",
	} {
		if g := parseGate(bad); !g.cdBad {
			t.Errorf("parseGate(%q) expected cdBad=true, got %+v", bad, g)
		}
	}

	if g := parseGate("replycd:" + hash + ":100:110:not-hex"); !g.menuWantBad {
		t.Errorf("invalid hex target must set menuWantBad: %+v", g)
	}
}
