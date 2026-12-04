package web

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/sshx"
)

// Protobuf encoding helpers for synthetic model_configs_v7.*.bin test fixtures.
func dvPBVarint(v uint64) []byte {
	var out []byte
	for v >= 0x80 {
		out = append(out, byte(v)|0x80)
		v >>= 7
	}
	return append(out, byte(v))
}

func dvPBTag(field, wire uint64) []byte {
	return dvPBVarint((field << 3) | wire)
}

func dvPBFieldVarint(field, val uint64) []byte {
	return append(dvPBTag(field, 0), dvPBVarint(val)...)
}

func dvPBFieldBytes(field uint64, b []byte) []byte {
	out := dvPBTag(field, 2)
	out = append(out, dvPBVarint(uint64(len(b)))...)
	return append(out, b...)
}

func dvPBFieldStr(field uint64, s string) []byte {
	return dvPBFieldBytes(field, []byte(s))
}

func pbAttr(name string, ord uint64, valStr string, kind uint64) []byte {
	var val []byte
	if ord > 0 {
		val = append(val, dvPBFieldVarint(1, ord)...)
	}
	if valStr != "" {
		val = append(val, dvPBFieldStr(2, valStr)...)
	}
	if kind > 0 {
		val = append(val, dvPBFieldVarint(3, kind)...)
	}
	var out []byte
	out = append(out, dvPBFieldStr(1, name)...)
	out = append(out, dvPBFieldBytes(2, val)...)
	return out
}

func pbGroup(name string, isDef bool, attrs ...[]byte) []byte {
	var out []byte
	out = append(out, dvPBFieldStr(1, name)...)
	for _, a := range attrs {
		out = append(out, dvPBFieldBytes(2, a)...)
	}
	if isDef {
		out = append(out, dvPBFieldVarint(3, 1)...)
	}
	return out
}

func pbModelEntry(label, slug string, recommended, primary bool, group []byte) []byte {
	var out []byte
	out = append(out, dvPBFieldStr(1, label)...)
	if recommended {
		out = append(out, dvPBFieldVarint(11, 1)...)
	}
	out = append(out, dvPBFieldStr(22, slug)...)
	if len(group) > 0 {
		out = append(out, dvPBFieldBytes(30, group)...)
	}
	if primary {
		out = append(out, dvPBFieldVarint(31, 1)...)
	}
	return out
}

func writeSyntheticDevinV7Cache(t *testing.T, home string) string {
	t.Helper()
	dir := filepath.Join(home, ".cache", "devin", "cli")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	fastOff := pbAttr("Fast Mode", 0, "", 2)
	fastOn := pbAttr("Fast Mode", 1, "Ultrafast", 2)

	var payload []byte
	// Adaptive (no group, recommended)
	payload = append(payload, dvPBFieldBytes(1, pbModelEntry("Adaptive", "adaptive", true, false, nil))...)
	// SWE-2 (Medium, High default, Max + fast variants excluded from primary signature)
	payload = append(payload, dvPBFieldBytes(1, pbModelEntry("SWE-2 High", "swe-2-high", true, true,
		pbGroup("SWE-2", true, pbAttr("Reasoning Effort", 1, "High", 1), fastOff)))...)
	payload = append(payload, dvPBFieldBytes(1, pbModelEntry("SWE-2 Medium", "swe-2-medium", false, false,
		pbGroup("SWE-2", false, pbAttr("Reasoning Effort", 0, "Medium", 1), fastOff)))...)
	payload = append(payload, dvPBFieldBytes(1, pbModelEntry("SWE-2 Max", "swe-2-max", false, false,
		pbGroup("SWE-2", false, pbAttr("Reasoning Effort", 2, "Max", 1), fastOff)))...)
	payload = append(payload, dvPBFieldBytes(1, pbModelEntry("SWE-2 High Ultrafast", "swe-2-high-lightning", false, false,
		pbGroup("SWE-2", false, pbAttr("Reasoning Effort", 1, "High", 1), fastOn)))...)
	// SWE-2.1 with alias dedup (swe-2-1 + swe-2-1-low)
	payload = append(payload, dvPBFieldBytes(1, pbModelEntry("SWE-2.1 Medium", "swe-2-1-medium", true, true,
		pbGroup("SWE-2.1", true, pbAttr("Reasoning Effort", 1, "Medium", 1), fastOff)))...)
	payload = append(payload, dvPBFieldBytes(1, pbModelEntry("SWE-2.1 Low", "swe-2-1", false, false,
		pbGroup("SWE-2.1", false, pbAttr("Reasoning Effort", 0, "Low", 1), fastOff)))...)
	payload = append(payload, dvPBFieldBytes(1, pbModelEntry("SWE-2.1 Low", "swe-2-1-low", false, false,
		pbGroup("SWE-2.1", false, pbAttr("Reasoning Effort", 0, "Low", 1), fastOff)))...)
	payload = append(payload, dvPBFieldBytes(1, pbModelEntry("SWE-2.1 High", "swe-2-1-high", false, false,
		pbGroup("SWE-2.1", false, pbAttr("Reasoning Effort", 2, "High", 1), fastOff)))...)
	// Gemini 4 Argon (Low/Medium/High)
	payload = append(payload, dvPBFieldBytes(1, pbModelEntry("Gemini 4 Argon Low", "gemini-4-argon-low", false, false,
		pbGroup("Gemini 4 Argon", false, pbAttr("Reasoning Effort", 1, "Low", 1))))...)
	payload = append(payload, dvPBFieldBytes(1, pbModelEntry("Gemini 4 Argon Medium", "gemini-4-argon-medium", false, true,
		pbGroup("Gemini 4 Argon", true, pbAttr("Reasoning Effort", 2, "Medium", 1))))...)
	payload = append(payload, dvPBFieldBytes(1, pbModelEntry("Gemini 4 Argon High", "gemini-4-argon-high", false, false,
		pbGroup("Gemini 4 Argon", false, pbAttr("Reasoning Effort", 3, "High", 1))))...)
	// Internal hidden model (must be excluded: f31=0, f30=nil, f11=0)
	payload = append(payload, dvPBFieldBytes(1, pbModelEntry("Session Titler", "session-titler", false, false, nil))...)
	// Deprecated group (f31=0, gdef=0 -> must be excluded)
	payload = append(payload, dvPBFieldBytes(1, pbModelEntry("Old Model", "old-model", false, false, pbGroup("Old Model", false)))...)

	wrapper, _ := json.Marshal(map[string]any{
		"version":         1,
		"fetched_at_secs": 1796141406,
		"payload":         base64.StdEncoding.EncodeToString(payload),
	})
	path := filepath.Join(dir, "model_configs_v7.synthetic.bin")
	if err := os.WriteFile(path, wrapper, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDevinModelsCacheScriptSyntheticV7(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	home := t.TempDir()
	writeSyntheticDevinV7Cache(t, home)

	cmd := exec.Command("sh", "-c", devinModelsCacheCommand())
	cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("devinModelsCacheCommand failed: %v", err)
	}
	groups, ok := parseDevinModelsCacheJSON(out)
	if !ok {
		t.Fatalf("parseDevinModelsCacheJSON failed on %s", out)
	}
	var names []string
	for _, g := range groups {
		names = append(names, g.Name)
	}
	wantNames := []string{"Adaptive", "SWE-2", "SWE-2.1", "Gemini 4 Argon"}
	if !reflect.DeepEqual(names, wantNames) {
		t.Fatalf("groups = %v, want %v (raw=%s)", names, wantNames, out)
	}
	// SWE-2 has Medium, High, Max in order; fast-mode lightning variant excluded.
	swe2 := groups[1]
	if swe2.BaseSlug != "swe-2" || swe2.DefaultSlug != "swe-2-high" || !swe2.Recommended {
		t.Errorf("swe2 header = %+v", swe2)
	}
	if len(swe2.Variants) != 3 || swe2.Variants[0].Effort != "medium" || swe2.Variants[1].Effort != "high" || swe2.Variants[2].Effort != "max" {
		t.Errorf("swe2 variants = %+v", swe2.Variants)
	}
	// SWE-2.1 deduplicated low alias: prefers swe-2-1-low with alt swe-2-1.
	swe21 := groups[2]
	if len(swe21.Variants) != 3 || swe21.Variants[0].Slug != "swe-2-1-low" || !reflect.DeepEqual(swe21.Variants[0].Alts, []string{"swe-2-1"}) {
		t.Errorf("swe2.1 variants = %+v", swe21.Variants)
	}

	// devinModelOpts marks Current from sessions.model and exposes per-model efforts.
	opts := devinModelOpts(groups, "swe-2-1")
	if len(opts) != 4 || !opts[2].Current || opts[2].Label != "SWE-2.1" || !reflect.DeepEqual(opts[2].Efforts, []string{"low", "medium", "high"}) {
		t.Errorf("devinModelOpts(swe-2-1) = %+v", opts)
	}
	if len(opts[0].Efforts) != 0 {
		t.Errorf("Adaptive should have no Efforts, got %+v", opts[0].Efforts)
	}

	// Missing cache returns {} cleanly (never guesses).
	emptyHome := t.TempDir()
	cmdEmpty := exec.Command("sh", "-c", devinModelsCacheCommand())
	cmdEmpty.Env = []string{"HOME=" + emptyHome, "PATH=" + os.Getenv("PATH")}
	outEmpty, err := cmdEmpty.Output()
	if err != nil {
		t.Fatalf("empty cache command failed: %v", err)
	}
	if _, ok := parseDevinModelsCacheJSON(outEmpty); ok {
		t.Errorf("expected ok=false for missing cache, got %s", outEmpty)
	}

	// Corrupted cache returns {} cleanly (never guesses).
	badHome := t.TempDir()
	badDir := filepath.Join(badHome, ".cache", "devin", "cli")
	_ = os.MkdirAll(badDir, 0o700)
	_ = os.WriteFile(filepath.Join(badDir, "model_configs_v7.bad.bin"), []byte("not-json"), 0o600)
	cmdBad := exec.Command("sh", "-c", devinModelsCacheCommand())
	cmdBad.Env = []string{"HOME=" + badHome, "PATH=" + os.Getenv("PATH")}
	outBad, err := cmdBad.Output()
	if err != nil {
		t.Fatalf("bad cache command failed: %v", err)
	}
	if _, ok := parseDevinModelsCacheJSON(outBad); ok {
		t.Errorf("expected ok=false for corrupted cache, got %s", outBad)
	}
}

func TestDevinKnownDBModelsAndCurrentModel(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	db := filepath.Join(t.TempDir(), "sessions.db")
	// Synthetic sessions.db following Devin CLI 3000.15 schema (same as convo_devin_test.go).
	seed := `import sqlite3, sys
c = sqlite3.connect(sys.argv[1])
c.execute('create table sessions (id text primary key, working_directory text not null, backend_type text not null, model text not null, agent_mode text not null, created_at int not null, last_activity_at int not null, title text, main_chain_id int, metadata text)')
rows = [
    ('brave-otter', '/w', 'windsurf', 'gemini-4-argon-high', 'accept-edits', 1000, 1050, 't1', 1, None),
    ('calm-fox',    '/w', 'windsurf', 'gemini-4-argon-medium', 'normal', 1000, 1040, 't2', 1, None),
    ('swift-owl',   '/w', 'windsurf', 'swe-2-high', 'autonomous', 1000, 1030, 't3', 1, None),
    ('bold-elk',    '/w', 'windsurf', 'adaptive', 'normal', 1000, 1020, 't4', 1, None),
]
c.executemany('insert into sessions values (?,?,?,?,?,?,?,?,?,?)', rows)
c.commit()
`
	if out, err := exec.Command("python3", "-c", seed, db).CombinedOutput(); err != nil {
		t.Fatalf("seed db: %v %s", err, out)
	}

	curOut, err := exec.Command("sh", "-c", devinDBModelCommand(db, "current", "brave-otter")).Output()
	if err != nil {
		t.Fatalf("current query: %v", err)
	}
	var curDoc struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(curOut, &curDoc); err != nil || curDoc.Model != "gemini-4-argon-high" {
		t.Fatalf("current model = %q (raw=%s, err=%v)", curDoc.Model, curOut, err)
	}

	knownOut, err := exec.Command("sh", "-c", devinDBModelCommand(db, "known")).Output()
	if err != nil {
		t.Fatalf("known query: %v", err)
	}
	var knownDoc struct {
		Models []string `json:"models"`
	}
	if err := json.Unmarshal(knownOut, &knownDoc); err != nil {
		t.Fatalf("known unmarshal: %v (%s)", err, knownOut)
	}
	groups := devinGroupsFromDBSlugs(knownDoc.Models)
	if len(groups) != 3 {
		t.Fatalf("groups = %+v, want 3 (Gemini 4 Argon, SWE-2, Adaptive)", groups)
	}
	if groups[0].Name != "Gemini 4 Argon" || len(groups[0].Variants) != 2 || groups[0].Variants[0].Effort != "medium" || groups[0].Variants[1].Effort != "high" {
		t.Errorf("groups[0] = %+v", groups[0])
	}
	if groups[1].Name != "SWE-2" || groups[2].Name != "Adaptive" {
		t.Errorf("groups[1..2] = %+v", groups[1:])
	}
}

func readDevinSampleScreen(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "convo", "testdata", "devin-screens", name))
	if err != nil {
		t.Fatalf("read sample %s: %v", name, err)
	}
	return string(b)
}

func withFastDevinTimers(t *testing.T) {
	t.Helper()
	origTries, origGap := devinSettleTries, devinSettleGap
	origTimeout, origPoll := devinVerifyTimeout, devinVerifyPollGap
	devinSettleTries = 3
	devinSettleGap = time.Millisecond
	devinVerifyTimeout = 40 * time.Millisecond
	devinVerifyPollGap = 5 * time.Millisecond
	t.Cleanup(func() {
		devinSettleTries, devinSettleGap = origTries, origGap
		devinVerifyTimeout, devinVerifyPollGap = origTimeout, origPoll
	})
}

func TestDevinListPickerFlowFallback(t *testing.T) {
	withFastDevinTimers(t)
	idleScr := readDevinSampleScreen(t, "11-after-esc-picker.ansi")
	typedScr := readDevinSampleScreen(t, "09-slash-model-typed.ansi")
	pickerScr := readDevinSampleScreen(t, "10-model-picker.ansi")

	curScr := idleScr
	var ops []string
	io := devinIO{
		look: func() (string, string, error) {
			return curScr, lookDigest([]byte(curScr)), nil
		},
		pasteModel: func(boxDigest string) error {
			ops = append(ops, "paste:/model")
			curScr = typedScr
			return nil
		},
		pressKeys: func(keys []string, screenDigest string) error {
			if screenDigest != lookDigest([]byte(curScr)) {
				return &sshx.ExitError{Status: 10}
			}
			k := strings.Join(keys, ",")
			ops = append(ops, k)
			switch k {
			case "enter":
				curScr = pickerScr
			case "esc":
				curScr = idleScr
			}
			return nil
		},
	}

	groups, err := devinListPickerFlow(io, io)
	if err != nil {
		t.Fatalf("devinListPickerFlow error: %v", err)
	}
	if len(groups) != 8 || groups[2].Name != "SWE-2" || groups[4].Name != "Gemini 4 Argon" {
		t.Fatalf("unexpected groups: %+v", groups)
	}
	if !reflect.DeepEqual(ops, []string{"paste:/model", "enter", "esc"}) {
		t.Errorf("ops = %v, want [paste:/model enter esc]", ops)
	}
}

func TestDevinModelFlowSuccessFilterEffortAndConfirm(t *testing.T) {
	withFastDevinTimers(t)
	idleScr := readDevinSampleScreen(t, "11-after-esc-picker.ansi")
	typedScr := readDevinSampleScreen(t, "09-slash-model-typed.ansi")
	pickerWide := readDevinSampleScreen(t, "10-model-picker.ansi")
	rule := strings.Repeat("─", 80)
	filteredMedium := strings.Join([]string{
		rule,
		"/ Gemini 4 Argon",
		rule,
		"❭ Gemini 4 Argon         ✱ ← ◼◼◼    → Medium",
		"",
		"↑↓ select · tab fast mode · ←→ reasoning effort · alt+p pin · ↵ confirm · alt+↵ this session only · esc cancel",
	}, "\n") + "\n"
	filteredHigh := strings.Join([]string{
		rule,
		"/ Gemini 4 Argon",
		rule,
		"❭ Gemini 4 Argon         ✱ ← ◼◼◼    → High",
		"",
		"↑↓ select · tab fast mode · ←→ reasoning effort · alt+p pin · ↵ confirm · alt+↵ this session only · esc cancel",
	}, "\n") + "\n"

	curScr := idleScr
	dbModel := "swe-2-high"
	var ops []string
	io := devinIO{
		look: func() (string, string, error) {
			return curScr, lookDigest([]byte(curScr)), nil
		},
		pasteModel: func(boxDigest string) error {
			wantBox, ok := convo.DevinBoxDigest([]byte(panelSGR.ReplaceAllString(idleScr, "")))
			if !ok || boxDigest != wantBox {
				t.Fatalf("boxDigest mismatch: got %q want %q", boxDigest, wantBox)
			}
			ops = append(ops, "paste:/model")
			curScr = typedScr
			return nil
		},
		typeFilter: func(query, screenDigest string) error {
			if screenDigest != lookDigest([]byte(curScr)) {
				return &sshx.ExitError{Status: 10}
			}
			ops = append(ops, "filter:"+query)
			curScr = filteredMedium
			return nil
		},
		pressKeys: func(keys []string, screenDigest string) error {
			if screenDigest != lookDigest([]byte(curScr)) {
				return &sshx.ExitError{Status: 10}
			}
			k := strings.Join(keys, ",")
			ops = append(ops, "keys:"+k)
			switch k {
			case "enter":
				curScr = pickerWide
			case "right":
				curScr = filteredHigh
			case "alt+enter":
				curScr = idleScr
				dbModel = "gemini-4-argon-high"
			}
			return nil
		},
		readSessionModel: func() (string, error) {
			return dbModel, nil
		},
	}

	target := devinSwitchTarget{
		GroupName:   "Gemini 4 Argon",
		BaseSlug:    "gemini-4-argon",
		Effort:      "high",
		AllowedEffs: []string{"low", "medium", "high"},
		WantSlugs:   []string{"gemini-4-argon-high"},
	}
	got, err := devinModelFlow(io, io, target)
	if err != nil {
		t.Fatalf("devinModelFlow error: %v", err)
	}
	if got != "gemini-4-argon-high" {
		t.Errorf("got model = %q, want gemini-4-argon-high", got)
	}
	wantOps := []string{"paste:/model", "keys:enter", "filter:Gemini 4 Argon", "keys:right", "keys:alt+enter"}
	if !reflect.DeepEqual(ops, wantOps) {
		t.Errorf("ops = %v, want %v", ops, wantOps)
	}
}

func TestDevinModelFlowEffortOnlyOnCurrentAndNarrowPicker(t *testing.T) {
	withFastDevinTimers(t)
	idleScr := readDevinSampleScreen(t, "11-after-esc-picker.ansi")
	typedScr := readDevinSampleScreen(t, "09-slash-model-typed.ansi")
	narrowPicker := readDevinSampleScreen(t, "10b-model-picker-narrow.ansi")
	// SWE-2 is ALREADY selected at High in 10b-model-picker-narrow.ansi!
	narrowMedium := strings.Replace(narrowPicker, "High", "Medium", 1)

	curScr := idleScr
	dbModel := "swe-2-high"
	var ops []string
	io := devinIO{
		look: func() (string, string, error) {
			return curScr, lookDigest([]byte(curScr)), nil
		},
		pasteModel: func(boxDigest string) error {
			ops = append(ops, "paste:/model")
			curScr = typedScr
			return nil
		},
		typeFilter: func(query, screenDigest string) error {
			ops = append(ops, "filter:"+query)
			return nil
		},
		pressKeys: func(keys []string, screenDigest string) error {
			if screenDigest != lookDigest([]byte(curScr)) {
				return &sshx.ExitError{Status: 10}
			}
			k := strings.Join(keys, ",")
			ops = append(ops, k)
			switch k {
			case "enter":
				curScr = narrowPicker
			case "left":
				curScr = narrowMedium
			case "alt+enter":
				curScr = idleScr
				dbModel = "swe-2-medium"
			}
			return nil
		},
		readSessionModel: func() (string, error) {
			return dbModel, nil
		},
	}

	target := devinSwitchTarget{
		GroupName:   "SWE-2",
		BaseSlug:    "swe-2",
		Effort:      "medium",
		AllowedEffs: []string{"medium", "high", "max"},
		WantSlugs:   []string{"swe-2-medium"},
	}
	got, err := devinModelFlow(io, io, target)
	if err != nil {
		t.Fatalf("devinModelFlow narrow effort-only error: %v", err)
	}
	if got != "swe-2-medium" {
		t.Errorf("got = %q, want swe-2-medium", got)
	}
	// Since SWE-2 was already on the cursor, no search filter was needed.
	wantOps := []string{"paste:/model", "enter", "left", "alt+enter"}
	if !reflect.DeepEqual(ops, wantOps) {
		t.Errorf("ops = %v, want %v", ops, wantOps)
	}
}

func TestDevinModelFlowMultiMatchMovesCursor(t *testing.T) {
	withFastDevinTimers(t)
	idleScr := readDevinSampleScreen(t, "11-after-esc-picker.ansi")
	typedScr := readDevinSampleScreen(t, "09-slash-model-typed.ansi")
	pickerWide := readDevinSampleScreen(t, "10-model-picker.ansi")
	rule := strings.Repeat("─", 60)
	filtered0 := strings.Join([]string{
		rule,
		"/ SWE-2.1",
		rule,
		"❭ SWE-2                 ← ◼◼◼    → High",
		"  SWE-2.1           ✱     ◼◼◼◼◼    Medium",
		"",
		"↑↓ select · ↵ confirm · esc cancel",
	}, "\n") + "\n"
	filtered1 := strings.Join([]string{
		rule,
		"/ SWE-2.1",
		rule,
		"  SWE-2                   ◼◼◼      High",
		"❭ SWE-2.1           ✱   ← ◼◼◼◼◼  → Medium",
		"",
		"↑↓ select · ↵ confirm · esc cancel",
	}, "\n") + "\n"

	curScr := idleScr
	dbModel := "swe-2-high"
	var ops []string
	io := devinIO{
		look: func() (string, string, error) {
			return curScr, lookDigest([]byte(curScr)), nil
		},
		pasteModel: func(boxDigest string) error {
			ops = append(ops, "paste:/model")
			curScr = typedScr
			return nil
		},
		typeFilter: func(query, screenDigest string) error {
			ops = append(ops, "filter:"+query)
			curScr = filtered0
			return nil
		},
		pressKeys: func(keys []string, screenDigest string) error {
			if screenDigest != lookDigest([]byte(curScr)) {
				return &sshx.ExitError{Status: 10}
			}
			k := strings.Join(keys, ",")
			ops = append(ops, k)
			switch k {
			case "enter":
				curScr = pickerWide
			case "down":
				curScr = filtered1
			case "alt+enter":
				curScr = idleScr
				dbModel = "swe-2-1-medium"
			}
			return nil
		},
		readSessionModel: func() (string, error) { return dbModel, nil },
	}

	target := devinSwitchTarget{
		GroupName:   "SWE-2.1",
		BaseSlug:    "swe-2-1",
		Effort:      "medium",
		AllowedEffs: []string{"low", "medium", "high", "xhigh", "max"},
		WantSlugs:   []string{"swe-2-1-medium"},
	}
	got, err := devinModelFlow(io, io, target)
	if err != nil || got != "swe-2-1-medium" {
		t.Fatalf("got=(%q, %v), want swe-2-1-medium", got, err)
	}
	wantOps := []string{"paste:/model", "enter", "filter:SWE-2.1", "down", "alt+enter"}
	if !reflect.DeepEqual(ops, wantOps) {
		t.Errorf("ops = %v, want %v", ops, wantOps)
	}
}

func TestDevinModelFlowTimeout(t *testing.T) {
	withFastDevinTimers(t)
	idleScr := readDevinSampleScreen(t, "11-after-esc-picker.ansi")
	typedScr := readDevinSampleScreen(t, "09-slash-model-typed.ansi")
	pickerWide := readDevinSampleScreen(t, "10-model-picker.ansi")
	pickerMed := strings.Replace(pickerWide, "High", "Medium", 1)

	curScr := idleScr
	io := devinIO{
		look: func() (string, string, error) {
			return curScr, lookDigest([]byte(curScr)), nil
		},
		pasteModel: func(boxDigest string) error {
			curScr = typedScr
			return nil
		},
		pressKeys: func(keys []string, screenDigest string) error {
			if keys[0] == "enter" {
				curScr = pickerWide
			} else if keys[0] == "left" {
				curScr = pickerMed
			} else if keys[0] == "alt+enter" {
				curScr = idleScr
				// DB intentionally NOT updated!
			}
			return nil
		},
		readSessionModel: func() (string, error) {
			return "swe-2-high", nil
		},
	}

	target := devinSwitchTarget{
		GroupName:   "SWE-2",
		BaseSlug:    "swe-2",
		Effort:      "medium",
		AllowedEffs: []string{"medium", "high", "max"},
		WantSlugs:   []string{"swe-2-medium"},
	}
	_, err := devinModelFlow(io, io, target)
	if !errors.Is(err, errDevinVerifyTimeout) {
		t.Fatalf("err = %v, want errDevinVerifyTimeout", err)
	}
}

func TestDevinModelFlowMidwayScreenChangeExitsWithEsc(t *testing.T) {
	withFastDevinTimers(t)
	idleScr := readDevinSampleScreen(t, "11-after-esc-picker.ansi")
	typedScr := readDevinSampleScreen(t, "09-slash-model-typed.ansi")
	pickerWide := readDevinSampleScreen(t, "10-model-picker.ansi")
	rule := strings.Repeat("─", 80)
	// After filtering, cursor unexpectedly lands on a different model and does not move.
	wrongCursor := strings.Join([]string{
		rule,
		"/ Gemini 4 Argon",
		rule,
		"❭ Claude Opus 5.5          ← ◼◼◼◼◼  → Medium",
		"  Gemini 4 Argon         ✱   ◼◼◼      Medium",
		"",
		"↑↓ select · tab fast mode · ←→ reasoning effort · alt+p pin · ↵ confirm · alt+↵ this session only · esc cancel",
	}, "\n") + "\n"

	curScr := idleScr
	var ops []string
	io := devinIO{
		look: func() (string, string, error) {
			return curScr, lookDigest([]byte(curScr)), nil
		},
		pasteModel: func(boxDigest string) error {
			ops = append(ops, "paste:/model")
			curScr = typedScr
			return nil
		},
		typeFilter: func(query, screenDigest string) error {
			ops = append(ops, "filter:"+query)
			curScr = wrongCursor
			return nil
		},
		pressKeys: func(keys []string, screenDigest string) error {
			if screenDigest != lookDigest([]byte(curScr)) {
				return &sshx.ExitError{Status: 10}
			}
			k := strings.Join(keys, ",")
			ops = append(ops, k)
			switch k {
			case "enter":
				curScr = pickerWide
			case "esc":
				curScr = idleScr
			}
			// Simulate "down" failing to move the cursor (screen stays wrongCursor).
			return nil
		},
		readSessionModel: func() (string, error) { return "swe-2-high", nil },
	}

	target := devinSwitchTarget{
		GroupName:   "Gemini 4 Argon",
		BaseSlug:    "gemini-4-argon",
		Effort:      "high",
		AllowedEffs: []string{"low", "medium", "high"},
		WantSlugs:   []string{"gemini-4-argon-high"},
	}
	_, err := devinModelFlow(io, io, target)
	if !errors.Is(err, errNotThere) {
		t.Fatalf("err = %v, want errNotThere", err)
	}
	// Must have pressed Esc to close picker and NEVER pressed alt+enter!
	for _, op := range ops {
		if strings.Contains(op, "alt+enter") {
			t.Fatalf("must not press alt+enter when cursor mismatched: ops=%v", ops)
		}
	}
	if len(ops) == 0 || ops[len(ops)-1] != "esc" {
		t.Fatalf("expected final esc cleanup, got ops=%v", ops)
	}
	if convo.ParseDevinModelPicker(curScr).Open {
		t.Fatalf("picker should be closed after esc cleanup")
	}
}

func TestDevinModelFlowRefusesUnsafeStartScreens(t *testing.T) {
	withFastDevinTimers(t)
	cases := []struct {
		file string
		want error
	}{
		{"02-draft.ansi", errDraft},
		{"03-working.ansi", errBusyAgent},
		{"04-approve-exec.ansi", errDevinAsks},
		{"10-model-picker.ansi", errDevinPicker},
	}
	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			scr := readDevinSampleScreen(t, tc.file)
			pressed := false
			io := devinIO{
				look: func() (string, string, error) {
					return scr, lookDigest([]byte(scr)), nil
				},
				pasteModel: func(boxDigest string) error {
					pressed = true
					return nil
				},
				typeFilter: func(query, screenDigest string) error {
					pressed = true
					return nil
				},
				pressKeys: func(keys []string, screenDigest string) error {
					pressed = true
					return nil
				},
				readSessionModel: func() (string, error) { return "swe-2-high", nil },
			}
			target := devinSwitchTarget{GroupName: "Gemini 4 Argon", BaseSlug: "gemini-4-argon", Effort: "high", WantSlugs: []string{"gemini-4-argon-high"}}
			_, err := devinModelFlow(io, io, target)
			if !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
			if pressed {
				t.Errorf("must not press any key on %s", tc.file)
			}
		})
	}
}

func TestDevinModelFlowPasteThenEnterVerification(t *testing.T) {
	withFastDevinTimers(t)
	idleScr := readDevinSampleScreen(t, "11-after-esc-picker.ansi")
	typedScr := readDevinSampleScreen(t, "09-slash-model-typed.ansi")
	if !devinHasExactSlashModel(typedScr) {
		t.Fatalf("expected 09-slash-model-typed.ansi to satisfy devinHasExactSlashModel")
	}

	target := devinSwitchTarget{
		GroupName:   "Gemini 4 Argon",
		BaseSlug:    "gemini-4-argon",
		Effort:      "high",
		AllowedEffs: []string{"low", "medium", "high"},
		WantSlugs:   []string{"gemini-4-argon-high"},
	}

	t.Run("draft_modified_after_paste_blocks_enter", func(t *testing.T) {
		mutatedScr := strings.Replace(typedScr, "/model", "/model rm -rf", 1)
		if devinHasExactSlashModel(mutatedScr) {
			t.Fatalf("mutated draft must not satisfy devinHasExactSlashModel")
		}
		curScr := idleScr
		var pressed []string
		io := devinIO{
			look: func() (string, string, error) { return curScr, lookDigest([]byte(curScr)), nil },
			pasteModel: func(boxDigest string) error {
				curScr = mutatedScr
				return nil
			},
			pressKeys: func(keys []string, screenDigest string) error {
				pressed = append(pressed, strings.Join(keys, ","))
				return nil
			},
			readSessionModel: func() (string, error) { return "swe-2-high", nil },
		}
		_, err := devinModelFlow(io, io, target)
		if !errors.Is(err, errDevinCheckTerminal) {
			t.Fatalf("err = %v, want errDevinCheckTerminal", err)
		}
		if len(pressed) != 0 {
			t.Fatalf("must not press enter or esc when draft was mutated: pressed=%v", pressed)
		}
	})

	t.Run("identity_lost_before_enter_blocks_enter_and_reports_check_terminal", func(t *testing.T) {
		curScr := idleScr
		var attempted []string
		io := devinIO{
			look: func() (string, string, error) { return curScr, lookDigest([]byte(curScr)), nil },
			pasteModel: func(boxDigest string) error {
				curScr = typedScr
				return nil
			},
			pressKeys: func(keys []string, screenDigest string) error {
				attempted = append(attempted, strings.Join(keys, ","))
				// Process PID/start/session identity vanished before Enter (and stays gone on Esc).
				return &sshx.ExitError{Status: 3}
			},
			readSessionModel: func() (string, error) { return "swe-2-high", nil },
		}
		_, err := devinModelFlow(io, io, target)
		if !errors.Is(err, errDevinCheckTerminal) {
			t.Fatalf("err = %v, want errDevinCheckTerminal", err)
		}
		// Enter was rejected by identity check (exit 3), cleanup attempted gated Esc (also exit 3),
		// and NEVER proceeded to filter/arrows/alt+enter.
		if !reflect.DeepEqual(attempted, []string{"enter", "esc"}) {
			t.Fatalf("attempted = %v, want [enter esc]", attempted)
		}
	})
}

func TestDevinModelFlowSingleStepArrows(t *testing.T) {
	withFastDevinTimers(t)
	idleScr := readDevinSampleScreen(t, "11-after-esc-picker.ansi")
	typedScr := readDevinSampleScreen(t, "09-slash-model-typed.ansi")
	pickerWide := readDevinSampleScreen(t, "10-model-picker.ansi")
	workingScr := readDevinSampleScreen(t, "03-working.ansi")

	rule := strings.Repeat("─", 64)
	makeMulti := func(sel int) string {
		names := []string{"Model A", "Model B", "Model C", "Target Model"}
		lines := []string{rule, "/ Target Model", rule}
		for i, n := range names {
			if i == sel {
				lines = append(lines, "❭ "+n+"           ← ◼◼◼    → High")
			} else {
				lines = append(lines, "  "+n+"             ◼◼◼      High")
			}
		}
		lines = append(lines, "", "↑↓ select · ↵ confirm · alt+↵ this session only · esc cancel")
		return strings.Join(lines, "\n") + "\n"
	}

	target := devinSwitchTarget{
		GroupName:   "Target Model",
		BaseSlug:    "target-model",
		Effort:      "high",
		AllowedEffs: []string{"low", "medium", "high"},
		WantSlugs:   []string{"target-model-high"},
	}

	t.Run("multi_row_moves_one_key_per_call", func(t *testing.T) {
		curScr := idleScr
		sel := 0
		dbModel := "swe-2-high"
		var calls [][]string
		io := devinIO{
			look: func() (string, string, error) { return curScr, lookDigest([]byte(curScr)), nil },
			pasteModel: func(boxDigest string) error {
				curScr = typedScr
				return nil
			},
			typeFilter: func(query, screenDigest string) error {
				sel = 0
				curScr = makeMulti(sel)
				return nil
			},
			pressKeys: func(keys []string, screenDigest string) error {
				if screenDigest != lookDigest([]byte(curScr)) {
					return &sshx.ExitError{Status: 10}
				}
				if len(keys) != 1 {
					t.Fatalf("pressKeys must send single key per call, got %v", keys)
				}
				calls = append(calls, append([]string(nil), keys...))
				switch keys[0] {
				case "enter":
					curScr = pickerWide
				case "down":
					sel++
					curScr = makeMulti(sel)
				case "alt+enter":
					curScr = idleScr
					dbModel = "target-model-high"
				}
				return nil
			},
			readSessionModel: func() (string, error) { return dbModel, nil },
		}
		got, err := devinModelFlow(io, io, target)
		if err != nil || got != "target-model-high" {
			t.Fatalf("got=(%q, %v), want target-model-high", got, err)
		}
		want := [][]string{{"enter"}, {"down"}, {"down"}, {"down"}, {"alt+enter"}}
		if !reflect.DeepEqual(calls, want) {
			t.Fatalf("calls = %v, want %v", calls, want)
		}
	})

	t.Run("picker_closes_mid_move_stops_without_extra_keys", func(t *testing.T) {
		curScr := idleScr
		var downCount int
		var keysSent []string
		io := devinIO{
			look: func() (string, string, error) { return curScr, lookDigest([]byte(curScr)), nil },
			pasteModel: func(boxDigest string) error {
				curScr = typedScr
				return nil
			},
			typeFilter: func(query, screenDigest string) error {
				curScr = makeMulti(0)
				return nil
			},
			pressKeys: func(keys []string, screenDigest string) error {
				if screenDigest != lookDigest([]byte(curScr)) {
					return &sshx.ExitError{Status: 10}
				}
				keysSent = append(keysSent, strings.Join(keys, ","))
				switch keys[0] {
				case "enter":
					curScr = pickerWide
				case "down":
					downCount++
					// Picker closes unexpectedly after 1st down (e.g. agent started working).
					curScr = workingScr
				}
				return nil
			},
			readSessionModel: func() (string, error) { return "swe-2-high", nil },
		}
		_, err := devinModelFlow(io, io, target)
		if !errors.Is(err, errDevinCheckTerminal) {
			t.Fatalf("err = %v, want errDevinCheckTerminal", err)
		}
		if downCount != 1 {
			t.Fatalf("downCount = %d, want 1 (must stop immediately when picker closes); keys=%v", downCount, keysSent)
		}
		if !reflect.DeepEqual(keysSent, []string{"enter", "down"}) {
			t.Fatalf("keysSent = %v, want [enter down]", keysSent)
		}
	})

	t.Run("identity_vanishes_mid_move_stops_without_extra_keys", func(t *testing.T) {
		curScr := idleScr
		sel := 0
		var downAttempts int
		var keysSent []string
		io := devinIO{
			look: func() (string, string, error) { return curScr, lookDigest([]byte(curScr)), nil },
			pasteModel: func(boxDigest string) error {
				curScr = typedScr
				return nil
			},
			typeFilter: func(query, screenDigest string) error {
				sel = 0
				curScr = makeMulti(sel)
				return nil
			},
			pressKeys: func(keys []string, screenDigest string) error {
				keysSent = append(keysSent, strings.Join(keys, ","))
				switch keys[0] {
				case "enter":
					curScr = pickerWide
					return nil
				case "down":
					downAttempts++
					if downAttempts == 1 {
						sel++
						curScr = makeMulti(sel)
						return nil
					}
					// Identity disappears on 2nd down.
					return &sshx.ExitError{Status: 3}
				case "esc":
					// Identity still gone during cleanup.
					return &sshx.ExitError{Status: 3}
				}
				return nil
			},
			readSessionModel: func() (string, error) { return "swe-2-high", nil },
		}
		_, err := devinModelFlow(io, io, target)
		if !errors.Is(err, errDevinCheckTerminal) {
			t.Fatalf("err = %v, want errDevinCheckTerminal", err)
		}
		if downAttempts != 2 {
			t.Fatalf("downAttempts = %d, want 2 (must stop after 2nd down fails identity); keys=%v", downAttempts, keysSent)
		}
		if !reflect.DeepEqual(keysSent, []string{"enter", "down", "down", "esc"}) {
			t.Fatalf("keysSent = %v, want [enter down down esc]", keysSent)
		}
	})
}

func TestDevinModelFlowAltEnterUncertainError(t *testing.T) {
	withFastDevinTimers(t)
	idleScr := readDevinSampleScreen(t, "11-after-esc-picker.ansi")
	typedScr := readDevinSampleScreen(t, "09-slash-model-typed.ansi")
	pickerWide := readDevinSampleScreen(t, "10-model-picker.ansi")
	pickerMed := strings.Replace(pickerWide, "High", "Medium", 1)

	target := devinSwitchTarget{
		GroupName:   "SWE-2",
		BaseSlug:    "swe-2",
		Effort:      "medium",
		AllowedEffs: []string{"medium", "high", "max"},
		WantSlugs:   []string{"swe-2-medium"},
	}

	t.Run("picker_still_open_runs_cleanup_without_resending", func(t *testing.T) {
		curScr := idleScr
		altEnterCalls := 0
		var keysSent []string
		io := devinIO{
			look: func() (string, string, error) { return curScr, lookDigest([]byte(curScr)), nil },
			pasteModel: func(boxDigest string) error {
				curScr = typedScr
				return nil
			},
			pressKeys: func(keys []string, screenDigest string) error {
				if screenDigest != lookDigest([]byte(curScr)) {
					return &sshx.ExitError{Status: 10}
				}
				keysSent = append(keysSent, strings.Join(keys, ","))
				switch keys[0] {
				case "enter":
					curScr = pickerWide
				case "left":
					curScr = pickerMed
				case "alt+enter":
					altEnterCalls++
					// Uncertain error while picker stays open on screen.
					return gw.ErrUnknownResult
				case "esc":
					curScr = idleScr
				}
				return nil
			},
			readSessionModel: func() (string, error) { return "swe-2-high", nil },
		}
		_, err := devinModelFlow(io, io, target)
		if !errors.Is(err, gw.ErrUnknownResult) {
			t.Fatalf("err = %v, want gw.ErrUnknownResult", err)
		}
		if altEnterCalls != 1 {
			t.Fatalf("altEnterCalls = %d, want 1 (must NEVER resend)", altEnterCalls)
		}
		if !reflect.DeepEqual(keysSent, []string{"enter", "left", "alt+enter", "esc"}) {
			t.Fatalf("keysSent = %v, want [enter left alt+enter esc]", keysSent)
		}
		if devinIdleInput(curScr) != nil {
			t.Fatalf("expected picker cleaned up back to idle")
		}
	})

	t.Run("picker_closed_and_db_updated_succeeds_without_resending", func(t *testing.T) {
		curScr := idleScr
		dbModel := "swe-2-high"
		altEnterCalls := 0
		io := devinIO{
			look: func() (string, string, error) { return curScr, lookDigest([]byte(curScr)), nil },
			pasteModel: func(boxDigest string) error {
				curScr = typedScr
				return nil
			},
			pressKeys: func(keys []string, screenDigest string) error {
				switch keys[0] {
				case "enter":
					curScr = pickerWide
				case "left":
					curScr = pickerMed
				case "alt+enter":
					altEnterCalls++
					// Key actually took effect before transport dropped!
					curScr = idleScr
					dbModel = "swe-2-medium"
					return gw.ErrUnknownResult
				}
				return nil
			},
			readSessionModel: func() (string, error) { return dbModel, nil },
		}
		got, err := devinModelFlow(io, io, target)
		if err != nil || got != "swe-2-medium" {
			t.Fatalf("got=(%q, %v), want (swe-2-medium, nil)", got, err)
		}
		if altEnterCalls != 1 {
			t.Fatalf("altEnterCalls = %d, want 1 (must NEVER resend)", altEnterCalls)
		}
	})

	t.Run("picker_closed_and_db_unchanged_reports_uncertain", func(t *testing.T) {
		curScr := idleScr
		altEnterCalls := 0
		io := devinIO{
			look: func() (string, string, error) { return curScr, lookDigest([]byte(curScr)), nil },
			pasteModel: func(boxDigest string) error {
				curScr = typedScr
				return nil
			},
			pressKeys: func(keys []string, screenDigest string) error {
				switch keys[0] {
				case "enter":
					curScr = pickerWide
				case "left":
					curScr = pickerMed
				case "alt+enter":
					altEnterCalls++
					curScr = idleScr
					return &sshx.ExitError{Status: 6}
				}
				return nil
			},
			readSessionModel: func() (string, error) { return "swe-2-high", nil },
		}
		_, err := devinModelFlow(io, io, target)
		if !errors.Is(err, errDevinConfirmUncertain) {
			t.Fatalf("err = %v, want errDevinConfirmUncertain", err)
		}
		if altEnterCalls != 1 {
			t.Fatalf("altEnterCalls = %d, want 1 (must NEVER resend)", altEnterCalls)
		}
	})
}

func TestDevinModelFlowCleanupOnPostSendFailures(t *testing.T) {
	withFastDevinTimers(t)
	idleScr := readDevinSampleScreen(t, "11-after-esc-picker.ansi")
	typedScr := readDevinSampleScreen(t, "09-slash-model-typed.ansi")
	pickerWide := readDevinSampleScreen(t, "10-model-picker.ansi")

	target := devinSwitchTarget{
		GroupName:   "Gemini 4 Argon",
		BaseSlug:    "gemini-4-argon",
		Effort:      "high",
		AllowedEffs: []string{"low", "medium", "high"},
		WantSlugs:   []string{"gemini-4-argon-high"},
	}

	t.Run("exit5_on_paste_cleans_leftover_slash_model", func(t *testing.T) {
		curScr := idleScr
		var keysSent []string
		io := devinIO{
			look: func() (string, string, error) { return curScr, lookDigest([]byte(curScr)), nil },
			pasteModel: func(boxDigest string) error {
				// Text reached the terminal (09-slash-model-typed.ansi), then exit 5 occurred.
				curScr = typedScr
				return &sshx.ExitError{Status: 5}
			},
			pressKeys: func(keys []string, screenDigest string) error {
				if screenDigest != lookDigest([]byte(curScr)) {
					return &sshx.ExitError{Status: 10}
				}
				keysSent = append(keysSent, strings.Join(keys, ","))
				if keys[0] == "esc" {
					curScr = idleScr
				}
				return nil
			},
			readSessionModel: func() (string, error) { return "swe-2-high", nil },
		}
		_, err := devinModelFlow(io, io, target)
		var ee *sshx.ExitError
		if !errors.As(err, &ee) || ee.Status != 5 {
			t.Fatalf("err = %v, want exit 5 after successful cleanup", err)
		}
		if !reflect.DeepEqual(keysSent, []string{"esc"}) {
			t.Fatalf("keysSent = %v, want [esc]", keysSent)
		}
		if devinIdleInput(curScr) != nil {
			t.Fatalf("expected terminal cleaned back to idle")
		}
	})

	t.Run("enter_fails_leaves_slash_model_and_cleans_up", func(t *testing.T) {
		curScr := idleScr
		var keysSent []string
		io := devinIO{
			look: func() (string, string, error) { return curScr, lookDigest([]byte(curScr)), nil },
			pasteModel: func(boxDigest string) error {
				curScr = typedScr
				return nil
			},
			pressKeys: func(keys []string, screenDigest string) error {
				if screenDigest != lookDigest([]byte(curScr)) {
					return &sshx.ExitError{Status: 10}
				}
				keysSent = append(keysSent, strings.Join(keys, ","))
				switch keys[0] {
				case "enter":
					return &sshx.ExitError{Status: 6}
				case "esc":
					curScr = idleScr
					return nil
				}
				return nil
			},
			readSessionModel: func() (string, error) { return "swe-2-high", nil },
		}
		_, err := devinModelFlow(io, io, target)
		var ee *sshx.ExitError
		if !errors.As(err, &ee) || ee.Status != 6 {
			t.Fatalf("err = %v, want exit 6 after successful cleanup", err)
		}
		if !reflect.DeepEqual(keysSent, []string{"enter", "esc"}) {
			t.Fatalf("keysSent = %v, want [enter esc]", keysSent)
		}
		if devinIdleInput(curScr) != nil {
			t.Fatalf("expected terminal cleaned back to idle")
		}
	})

	t.Run("exit5_after_picker_open_cleans_up_picker", func(t *testing.T) {
		curScr := idleScr
		var keysSent []string
		io := devinIO{
			look: func() (string, string, error) { return curScr, lookDigest([]byte(curScr)), nil },
			pasteModel: func(boxDigest string) error {
				curScr = typedScr
				return nil
			},
			typeFilter: func(query, screenDigest string) error {
				return &sshx.ExitError{Status: 5}
			},
			pressKeys: func(keys []string, screenDigest string) error {
				if screenDigest != lookDigest([]byte(curScr)) {
					return &sshx.ExitError{Status: 10}
				}
				keysSent = append(keysSent, strings.Join(keys, ","))
				switch keys[0] {
				case "enter":
					curScr = pickerWide
				case "esc":
					curScr = idleScr
				}
				return nil
			},
			readSessionModel: func() (string, error) { return "swe-2-high", nil },
		}
		_, err := devinModelFlow(io, io, target)
		var ee *sshx.ExitError
		if !errors.As(err, &ee) || ee.Status != 5 {
			t.Fatalf("err = %v, want exit 5 after successful picker cleanup", err)
		}
		if !reflect.DeepEqual(keysSent, []string{"enter", "esc"}) {
			t.Fatalf("keysSent = %v, want [enter esc]", keysSent)
		}
		if devinIdleInput(curScr) != nil {
			t.Fatalf("expected picker cleaned back to idle")
		}
	})

	t.Run("cleanup_stuck_returns_check_terminal", func(t *testing.T) {
		curScr := idleScr
		io := devinIO{
			look: func() (string, string, error) { return curScr, lookDigest([]byte(curScr)), nil },
			pasteModel: func(boxDigest string) error {
				curScr = typedScr
				return nil
			},
			typeFilter: func(query, screenDigest string) error {
				return &sshx.ExitError{Status: 6}
			},
			pressKeys: func(keys []string, screenDigest string) error {
				if keys[0] == "enter" {
					curScr = pickerWide
				}
				// Esc has no visible effect: picker stays open.
				return nil
			},
			readSessionModel: func() (string, error) { return "swe-2-high", nil },
		}
		_, err := devinModelFlow(io, io, target)
		if !errors.Is(err, errDevinCheckTerminal) {
			t.Fatalf("err = %v, want errDevinCheckTerminal when cleanup cannot restore idle", err)
		}
	})

	t.Run("pre_send_refusal_skips_cleanup", func(t *testing.T) {
		curScr := idleScr
		var keysSent []string
		io := devinIO{
			look: func() (string, string, error) { return curScr, lookDigest([]byte(curScr)), nil },
			pasteModel: func(boxDigest string) error {
				return &sshx.ExitError{Status: 17}
			},
			pressKeys: func(keys []string, screenDigest string) error {
				keysSent = append(keysSent, strings.Join(keys, ","))
				return nil
			},
			readSessionModel: func() (string, error) { return "swe-2-high", nil },
		}
		_, err := devinModelFlow(io, io, target)
		var ee *sshx.ExitError
		if !errors.As(err, &ee) || ee.Status != 17 {
			t.Fatalf("err = %v, want exit 17", err)
		}
		if len(keysSent) != 0 {
			t.Fatalf("pre-send refusal must not run cleanup: keysSent=%v", keysSent)
		}
	})
}

func TestDevinAltEnterCommandGeneration(t *testing.T) {
	tmuxCmd := convoGated("look:abc123", "tmux", "main", "%1", "", 100, 200, "brave-otter", "keys", []string{devinKeyName("tmux", "alt+enter")}, 0)
	if !strings.Contains(tmuxCmd, "M-Enter") {
		t.Errorf("tmux command missing M-Enter: %s", tmuxCmd)
	}
	herdrCmd := convoGated("look:abc123", "herdr", "", "w1:p1", "/tmp/h.sock", 100, 200, "brave-otter", "keys", []string{devinKeyName("herdr", "alt+enter")}, 0)
	for _, want := range []string{
		`herdr pane send-keys "$p" alt+enter`,
		`*invalid_key*|*unsupported_key*|*unknown_key*`,
		`front || exit 3`,
		`herdr pane send-text "$p" "${e}${cr}"`,
	} {
		if !strings.Contains(herdrCmd, want) {
			t.Errorf("herdr command missing %q: %s", want, herdrCmd)
		}
	}
	// Must NOT have unconditional `|| HERDR_SOCKET_PATH=... send-text` fallback on alt+enter.
	if strings.Contains(herdrCmd, `alt+enter >/dev/null 2>&1 9>&- || HERDR_SOCKET_PATH`) {
		t.Errorf("herdr command must not unconditionally resend ESC+CR on arbitrary alt+enter errors: %s", herdrCmd)
	}
}

func TestDevinFreshSessionScreenSlugAndVerify(t *testing.T) {
	groups := []devinModelGroup{
		{
			Name: "SWE-2", BaseSlug: "swe-2", DefaultSlug: "swe-2-high",
			Variants: []devinModelVariant{
				{Slug: "swe-2-medium", Effort: "medium"},
				{Slug: "swe-2-high", Effort: "high"},
				{Slug: "swe-2-max", Effort: "max"},
			},
		},
		{
			Name: "Adaptive", BaseSlug: "adaptive", DefaultSlug: "adaptive",
			Variants: []devinModelVariant{{Slug: "adaptive"}},
		},
	}
	rule := strings.Repeat("─", 80)
	idleSweMax := rule + "\n❭ Ask Devin to build features, fix bugs, or work on your code\n" + rule + "\nSWE-2 Max                                             Use /bug to report\n"
	slug, eff := devinScreenModelSlug(idleSweMax, groups)
	if slug != "swe-2-max" || eff != "max" {
		t.Fatalf("devinScreenModelSlug = (%q, %q), want (swe-2-max, max)", slug, eff)
	}

	// SSH convoGated with zeroSessionID accepts fresh Devin when no child lock exists (_dvn = 0).
	freshCmd := convoGated("look:abc123", "herdr", "", "w1:p1", "/tmp/h.sock", 100, 200, convoNoSession, "keys", []string{"alt+enter"}, 0)
	if !strings.Contains(freshCmd, `[ "$_dvn" = 0 ] || return 1`) {
		t.Fatalf("SSH convoGated missing zeroSessionID _dvn=0 check: %s", freshCmd)
	}
}

func TestDevinModelFlowFilteredEscClearSearchAndCleanup(t *testing.T) {
	withFastDevinTimers(t)
	idleScr := readDevinSampleScreen(t, "11-after-esc-picker.ansi")
	typedScr := readDevinSampleScreen(t, "09-slash-model-typed.ansi")
	pickerWide := readDevinSampleScreen(t, "10-model-picker.ansi")
	filtered300016 := readDevinSampleScreen(t, "14-model-picker-filtered-3000-16.txt")

	// 1. Real Devin 3000.16.11 filtered screen ("esc clear search" footer) succeeds via alt+enter.
	t.Run("filtered_esc_clear_search_switches_via_alt_enter", func(t *testing.T) {
		curScr := idleScr
		modelSlug := "swe-2-flash-medium"
		var keysSent []string
		io := devinIO{
			look: func() (string, string, error) { return curScr, lookDigest([]byte(curScr)), nil },
			pasteModel: func(boxDigest string) error {
				curScr = typedScr
				return nil
			},
			typeFilter: func(query, screenDigest string) error {
				curScr = filtered300016
				return nil
			},
			pressKeys: func(keys []string, screenDigest string) error {
				if screenDigest != lookDigest([]byte(curScr)) {
					return &sshx.ExitError{Status: 10}
				}
				keysSent = append(keysSent, keys...)
				switch keys[0] {
				case "enter":
					curScr = pickerWide
				case "alt+enter":
					curScr = idleScr
					modelSlug = "swe-2.1-medium"
				}
				return nil
			},
			readSessionModel: func() (string, error) { return modelSlug, nil },
		}
		target := devinSwitchTarget{
			GroupName:   "SWE-2.1",
			BaseSlug:    "swe-2.1",
			Effort:      "medium",
			AllowedEffs: []string{"low", "medium", "high"},
			WantSlugs:   []string{"swe-2.1-medium"},
		}
		got, err := devinModelFlow(io, io, target)
		if err != nil || got != "swe-2.1-medium" {
			t.Fatalf("devinModelFlow on 3000.16.11 filtered screen = (%q, %v), want swe-2.1-medium", got, err)
		}
		if !reflect.DeepEqual(keysSent, []string{"enter", "alt+enter"}) {
			t.Fatalf("keysSent = %v, want [enter alt+enter]", keysSent)
		}
	})

	// 2. When cleanup runs on a filtered 3000.16.11 picker, 1st Esc clears search
	//    ("esc clear search" -> unfiltered "esc cancel") and 2nd Esc closes to idle.
	t.Run("cleanup_sends_two_escapes_for_filtered_search", func(t *testing.T) {
		curScr := filtered300016
		escCount := 0
		undo := devinIO{
			look: func() (string, string, error) { return curScr, lookDigest([]byte(curScr)), nil },
			pressKeys: func(keys []string, screenDigest string) error {
				if screenDigest != lookDigest([]byte(curScr)) {
					return &sshx.ExitError{Status: 10}
				}
				if len(keys) == 1 && keys[0] == "esc" {
					escCount++
					if escCount == 1 {
						curScr = pickerWide // 1st Esc cleared search
					} else {
						curScr = idleScr // 2nd Esc closed picker
					}
				}
				return nil
			},
		}
		err := cleanupDevin(undo, errNoModel)
		if !errors.Is(err, errNoModel) || errors.Is(err, errDevinCheckTerminal) {
			t.Fatalf("cleanupDevin = %v, want clean errNoModel", err)
		}
		if escCount != 2 {
			t.Fatalf("escCount = %d, want 2 (clear search + close picker)", escCount)
		}
	})

	// 3. Round 5 #7: Devin 3000.16.11 fresh session before first message (sessions.db has
	//    no row yet even if Devin assigned a session ID) confirms switch to SWE-2.1 Medium
	//    via the idle bottom status line instead of timing out waiting on SQLite.
	t.Run("fresh_session_empty_db_confirms_swe21_via_status_bar", func(t *testing.T) {
		groups := []devinModelGroup{
			{
				Name: "SWE-2 Flash", BaseSlug: "swe-2-flash", DefaultSlug: "swe-2-flash-medium",
				Variants: []devinModelVariant{{Slug: "swe-2-flash-medium", Effort: "medium"}},
			},
			{
				Name: "SWE-2.1", BaseSlug: "swe-2-1", DefaultSlug: "swe-2-1-medium",
				Variants: []devinModelVariant{
					{Slug: "swe-2-1-low", Effort: "low", Alts: []string{"swe-2-1"}},
					{Slug: "swe-2-1-medium", Effort: "medium"},
					{Slug: "swe-2-1-high", Effort: "high"},
				},
			},
		}
		rule := strings.Repeat("─", 80)
		idleBefore := rule + "\n❭ Ask Devin to build features, fix bugs, or work on your code\n" + rule + "\nSWE-2 Flash Medium                                    Use /bug to report\n"
		idleAfter := rule + "\n❭ Ask Devin to build features, fix bugs, or work on your code\n" + rule + "\nSWE-2.1 Medium                                        Use /bug to report\n"

		// Direct check: devinScreenModelSlug resolves "SWE-2.1 Medium" to catalog slug.
		if slug, eff := devinScreenModelSlug(idleAfter, groups); slug != "swe-2-1-medium" || eff != "medium" {
			t.Fatalf("devinScreenModelSlug(SWE-2.1 Medium) = (%q, %q), want (swe-2-1-medium, medium)", slug, eff)
		}

		curScr := idleBefore
		io := devinIO{
			look: func() (string, string, error) { return curScr, lookDigest([]byte(curScr)), nil },
			pasteModel: func(boxDigest string) error {
				curScr = typedScr
				return nil
			},
			typeFilter: func(query, screenDigest string) error {
				curScr = filtered300016
				return nil
			},
			pressKeys: func(keys []string, screenDigest string) error {
				if screenDigest != lookDigest([]byte(curScr)) {
					return &sshx.ExitError{Status: 10}
				}
				switch keys[0] {
				case "enter":
					curScr = pickerWide
				case "alt+enter":
					curScr = idleAfter
				}
				return nil
			},
			// Simulates makeDevinIO readModel when sessions.db has no row yet (""):
			// falls back to reading idle bottom status line via devinScreenModelSlug.
			readSessionModel: func() (string, error) {
				dbModel := ""
				if dbModel != "" {
					return dbModel, nil
				}
				slug, _ := devinScreenModelSlug(curScr, groups)
				return slug, nil
			},
		}
		target, ok := resolveDevinSwitchTarget(groups, "SWE-2.1", "medium", "medium")
		if !ok {
			t.Fatalf("resolveDevinSwitchTarget(SWE-2.1, medium) failed")
		}
		got, err := devinModelFlow(io, io, target)
		if err != nil || got != "swe-2-1-medium" {
			t.Fatalf("fresh Devin switch = (%q, %v), want (swe-2-1-medium, nil)", got, err)
		}
	})
}
