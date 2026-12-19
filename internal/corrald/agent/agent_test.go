//go:build linux

package agent

import (
	"strings"
	"testing"
)

func TestAgyBoxContextDividerAndHasText(t *testing.T) {
	rule := strings.Repeat("─", 48)
	ctx14 := "────── 14% · 28k/200k ctx ──────────────"
	ctx18 := "────── 18% · 36k/200k ctx ──────────────"
	ctx1m := "── 5% · 50k/1m ctx ──"

	// 1. contextDivider tick (14% -> 18%) yields identical digest for same box.
	empty14 := ctx14 + "\n> \n" + rule + "\n"
	empty18 := ctx18 + "\n> \n" + rule + "\n"
	d14, ok1 := agyBoxDigest(empty14)
	d18, ok2 := agyBoxDigest(empty18)
	if !ok1 || !ok2 || d14 != d18 {
		t.Fatalf("empty contextDivider digests differ: (%q,%v) vs (%q,%v)", d14, ok1, d18, ok2)
	}
	if box, _ := agyBox(empty14); agyBoxHasText(box) {
		t.Fatalf("empty box must report agyBoxHasText=false")
	}

	// 2. P0-2: literal placeholder text in plain box is NEVER stripped from digest.
	literal14 := ctx14 + "\n> Type your message or @path/to/file\n" + rule + "\n"
	literal18 := ctx18 + "\n> Type your message or @path/to/file\n" + rule + "\n"
	dl14, ok3 := agyBoxDigest(literal14)
	dl18, ok4 := agyBoxDigest(literal18)
	if !ok3 || !ok4 || dl14 != dl18 {
		t.Fatalf("literal draft contextDivider digests differ: (%q,%v) vs (%q,%v)", dl14, ok3, dl18, ok4)
	}
	if dl14 == d14 {
		t.Fatalf("P0-2 violation: literal placeholder text collided with empty box digest")
	}
	if box, _ := agyBox(literal14); !agyBoxHasText(box) {
		t.Fatalf("literal draft must report agyBoxHasText=true")
	}

	// 3. Auxiliary header lines before ">" are supported and do not count as user text on an empty prompt.
	auxEmpty := strings.Join([]string{
		ctx1m,
		"  ↑ 3 more lines",
		"  📎 1 image(s) (12 KB)",
		"  ⎿ Interrupted",
		">   ",
		rule,
	}, "\n")
	boxAuxEmpty, ok := agyBox(auxEmpty)
	if !ok {
		t.Fatalf("agyBox(auxEmpty) = false, want true")
	}
	if agyBoxHasText(boxAuxEmpty) {
		t.Fatalf("agyBoxHasText(auxEmpty) = true, want false")
	}

	auxDraft := strings.Join([]string{
		ctx1m,
		"  ↑ 3 more lines",
		"  📎 1 image(s) (12 KB)",
		"  ⎿ Interrupted",
		"> fix parser",
		rule,
	}, "\n")
	boxAuxDraft, ok := agyBox(auxDraft)
	if !ok || !agyBoxHasText(boxAuxDraft) {
		t.Fatalf("agyBox(auxDraft) = (ok=%v, hasText=%v), want (true, true)", ok, agyBoxHasText(boxAuxDraft))
	}

	// 4. ParseGate handles abox:<digest> cleanly.
	pg := parseGate("abox:" + dl14)
	if pg.gate != "abox" || pg.agy != dl14 || pg.approvalDisabled {
		t.Fatalf("parseGate(abox) = %+v", pg)
	}
	if got := ActionCapForGate("abox:" + dl14); got == "" {
		t.Fatalf("ActionCapForGate(abox) returned empty")
	}
}

func TestAgyNonInterFromArgs(t *testing.T) {
	for _, args := range [][]string{
		{"agy", "server", "status"},
		{"agy", "usage"},
		{"agy", "models"},
		{"agy", "conversations", "list"},
		{"agy", "agentview"},
		{"agy", "login"},
		{"agy", "logout"},
		{"agy", "--hub"},
		{"agy", "--hub=true"},
		{"agy", "--hub-port", "4400", "--hub"},
		{"agy", "-p", "hello"},
	} {
		if !agyNonInterFromArgs(args) {
			t.Errorf("agyNonInterFromArgs(%v) = false, want true", args)
		}
	}
	for _, args := range [][]string{
		{"agy"},
		{"agy", "--mode", "auto", "--effort", "xhigh", "--sandbox"},
		{"agy", "-r", "11111111-2222-4333-8444-555555555555"},
		{"agy", "--model", "gemini-api:custom-v1"},
	} {
		if agyNonInterFromArgs(args) {
			t.Errorf("agyNonInterFromArgs(%v) = true, want false", args)
		}
	}
}
