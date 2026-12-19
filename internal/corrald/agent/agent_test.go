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

func TestAgyBoxRound2SecurityAndParity(t *testing.T) {
	rule := strings.Repeat("─", 48)
	ctx14 := "────── 14% · 28k/200k ctx ──────────────"

	// P0-1: Stale scrollback box above permission prompt or picker must NOT match.
	stalePerm := strings.Join([]string{
		ctx14,
		"> old draft",
		rule,
		"Requesting permission for:",
		"> 1. Allow once",
		"  2. Deny",
		"enter Confirm · esc Skip",
		"esc to cancel   auto · Gemini 4 Neon · high",
	}, "\n")
	if _, ok := agyBox(stalePerm); ok {
		t.Fatalf("P0-1: corrald agyBox matched stale box above permission prompt")
	}
	stalePicker := strings.Join([]string{
		rule,
		"> /model",
		rule,
		"Choose a model",
		"> Gemini 4 Neon (High)",
		"↑/↓ Navigate · Enter Select · Esc Back",
	}, "\n")
	if _, ok := agyBox(stalePicker); ok {
		t.Fatalf("P0-1: corrald agyBox matched stale box above picker")
	}

	// P1-1 & P1-5: Grey placeholder vs non-grey same-text draft (colon-SGR truecolor).
	greyPlaceholder := ctx14 + "\n> \x1b[38:2::132:130:128mType your message or @path/to/file\x1b[0m\n" + rule + "\n? for shortcuts   auto · Gemini 4 Neon · high\n"
	emptyPlain := ctx14 + "\n> \n" + rule + "\n? for shortcuts   auto · Gemini 4 Neon · high\n"
	realDraft := ctx14 + "\n> \x1b[38:2::255:255:255mType your message or @path/to/file\x1b[0m\n" + rule + "\n? for shortcuts   auto · Gemini 4 Neon · high\n"
	dGrey, okG := agyBoxDigest(greyPlaceholder)
	dEmpty, okE := agyBoxDigest(emptyPlain)
	dReal, okR := agyBoxDigest(realDraft)
	if !okG || !okE || !okR {
		t.Fatalf("digests failed: grey=%v empty=%v real=%v", okG, okE, okR)
	}
	if dGrey != dEmpty {
		t.Fatalf("grey placeholder digest %q != empty digest %q", dGrey, dEmpty)
	}
	if dReal == dGrey {
		t.Fatalf("P1-1: non-grey real draft collided with grey placeholder digest %q", dGrey)
	}
	if box, _ := agyBox(greyPlaceholder); agyBoxHasText(box) {
		t.Fatalf("grey placeholder must have agyBoxHasText=false")
	}
	if box, _ := agyBox(realDraft); !agyBoxHasText(box) {
		t.Fatalf("non-grey real draft must have agyBoxHasText=true")
	}

	// P1-2: Multi-line draft with pasted indented and column-0 horizontal rules.
	pastedA := rule + "\n> first\n  " + strings.Repeat("─", 24) + "\n  second\n" + rule + "\n? for shortcuts   auto · Gemini 4 Neon · high\n"
	pastedB := strings.Replace(pastedA, "  second", "  second changed", 1)
	da, oka := agyBoxDigest(pastedA)
	db, okb := agyBoxDigest(pastedB)
	if !oka || !okb || da == db {
		t.Fatalf("P1-2 indented rule: da=(%q,%v) db=(%q,%v)", da, oka, db, okb)
	}
	col0A := rule + "\n> first\n" + strings.Repeat("─", 24) + "\nsecond\n" + rule + "\n? for shortcuts   auto · Gemini 4 Neon · high\n"
	col0B := strings.Replace(col0A, "\nsecond\n", "\nsecond changed\n", 1)
	ca, okca := agyBoxDigest(col0A)
	cb, okcb := agyBoxDigest(col0B)
	if !okca || !okcb || ca == cb {
		t.Fatalf("P1-2 col-0 pasted rule: ca=(%q,%v) cb=(%q,%v)", ca, okca, cb, okcb)
	}

	// P2-5: 65-line draft box (> 60, <= 88) must match.
	tall := []string{ctx14, "> line 1"}
	for i := 2; i <= 65; i++ {
		tall = append(tall, "  line body")
	}
	tall = append(tall, rule, "? for shortcuts   auto · Gemini 4 Neon · high")
	boxTall, okTall := agyBox(strings.Join(tall, "\n"))
	if !okTall || !agyBoxHasText(boxTall) {
		t.Fatalf("P2-5 tall 65-line box: ok=%v hasText=%v", okTall, agyBoxHasText(boxTall))
	}
}
