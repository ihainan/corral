package web

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

const sampleAgyModelsTSV = `gemini-4-neon-high	Gemini 4 Neon (High)
gemini-4-neon-xhigh	Gemini 4 Neon (XHigh)
gemini-4-neon-medium	Gemini 4 Neon (Medium)
gemini-4-neon-low	Gemini 4 Neon (Low)
gemini-4-argon-medium	Gemini 4 Argon (Medium)
gemini-4-argon-high	Gemini 4 Argon (High)
gemini-4-argon-low	Gemini 4 Argon (Low)
gemini-pro-orchestrator-neon	Orchestrator (Neon)
gemini-pro-orchestrator-g1-pro	Orchestrator (Argon)
gemini-3.8-flash-high	Gemini 3.8 Flash (High)
gemini-3.8-flash-medium	Gemini 3.8 Flash (Medium)
gemini-3.8-flash-low	Gemini 3.8 Flash (Low)
claude-opus-5-5-low	Claude Opus 5.5 (Low)
claude-opus-5-5-medium	Claude Opus 5.5 (Medium)
claude-opus-5-5-high	Claude Opus 5.5 (High)
gpt-oss-120b-medium	GPT-OSS 120B (Medium)
`

func TestParseAgyModelsAndResolve(t *testing.T) {
	groups := parseAgyModels(sampleAgyModelsTSV)
	if len(groups) != 7 {
		t.Fatalf("groups = %d, want 7", len(groups))
	}
	opts := agyModelOpts(groups, "Gemini 4 Neon")
	if len(opts) != 7 {
		t.Fatalf("opts = %d, want 7", len(opts))
	}
	if opts[0].Label != "Gemini 4 Neon" || !opts[0].Current || !slices.Equal(opts[0].Efforts, []string{"low", "medium", "high", "xhigh"}) {
		t.Fatalf("opts[0] = %+v", opts[0])
	}
	if opts[1].Label != "Gemini 4 Argon" || !slices.Equal(opts[1].Efforts, []string{"low", "medium", "high"}) {
		t.Fatalf("opts[1] = %+v", opts[1])
	}
	if opts[2].Label != "Orchestrator (Neon)" || len(opts[2].Efforts) != 0 {
		t.Fatalf("opts[2] = %+v", opts[2])
	}
	if opts[6].Label != "GPT-OSS 120B (Medium)" || len(opts[6].Efforts) != 0 {
		t.Fatalf("opts[6] = %+v", opts[6])
	}

	// Resolve group label + effort.
	v, disp, ok := resolveAgyModelID(groups, "Claude Opus 5.5", "medium", "high")
	if !ok || v.id != "claude-opus-5-5-medium" || v.effort != "medium" || disp != "Claude Opus 5.5" {
		t.Fatalf("resolve opus medium: ok=%v v=%+v disp=%q", ok, v, disp)
	}
	// Unsupported effort for model rejected.
	if _, _, ok := resolveAgyModelID(groups, "Claude Opus 5.5", "xhigh", "high"); ok {
		t.Fatal("expected unsupported xhigh on Claude Opus 5.5 to fail")
	}
	// No effort passed: falls back to current effort if supported.
	v, _, ok = resolveAgyModelID(groups, "Gemini 3.8 Flash", "", "low")
	if !ok || v.id != "gemini-3.8-flash-low" {
		t.Fatalf("resolve flash fallback low: ok=%v v=%+v", ok, v)
	}
	// Single-variant model resolves directly.
	v, _, ok = resolveAgyModelID(groups, "Orchestrator (Neon)", "", "high")
	if !ok || v.id != "gemini-pro-orchestrator-neon" || v.effort != "" {
		t.Fatalf("resolve orchestrator: ok=%v v=%+v", ok, v)
	}
	v, _, ok = resolveAgyModelID(groups, "GPT-OSS 120B (Medium)", "", "")
	if !ok || v.id != "gpt-oss-120b-medium" || v.effort != "medium" {
		t.Fatalf("resolve gpt-oss: ok=%v v=%+v", ok, v)
	}
}

func TestAgyStatusModelEffortAndConfirmations(t *testing.T) {
	rule := strings.Repeat("─", 80)
	cases := []struct {
		name       string
		screen     string
		wantModel  string
		wantEffort string
	}{
		{
			name: "auto mode idle",
			screen: strings.Join([]string{
				rule, "> ", rule,
				"? for shortcuts                                         auto · Gemini 4 Neon · high",
			}, "\n"),
			wantModel: "Gemini 4 Neon", wantEffort: "high",
		},
		{
			name: "background task strip 3 rules",
			screen: strings.Join([]string{
				rule, "> ", rule,
				"  ● [22:13:40] test running",
				rule,
				"esc to cancel                        auto · Gemini 4 Neon · xhigh · 1 task(s) · /tasks",
			}, "\n"),
			wantModel: "Gemini 4 Neon", wantEffort: "xhigh",
		},
		{
			name: "default mode without mode prefix",
			screen: strings.Join([]string{
				rule, "> ", rule,
				"? for shortcuts                                         Gemini 3.8 Flash · medium",
			}, "\n"),
			wantModel: "Gemini 3.8 Flash", wantEffort: "medium",
		},
		{
			name: "single variant orchestrator without effort",
			screen: strings.Join([]string{
				rule, "> ", rule,
				"? for shortcuts                                         auto · Orchestrator (Neon)",
			}, "\n"),
			wantModel: "Orchestrator (Neon)", wantEffort: "",
		},
	}
	for _, tc := range cases {
		m, e := agyStatusModelEffort(tc.screen)
		if m != tc.wantModel || e != tc.wantEffort {
			t.Errorf("%s: got (%q, %q), want (%q, %q)", tc.name, m, e, tc.wantModel, tc.wantEffort)
		}
	}

	confirmScreen := "> /model\n⎿  Model set to Gemini 3.8 Flash (Low)\n> /effort\n⎿  Effort set to medium\n"
	if got := agyModelSetResult(confirmScreen); got != "Gemini 3.8 Flash (Low)" {
		t.Fatalf("agyModelSetResult = %q", got)
	}
	if setTo, unsup := agyEffortSetResult(confirmScreen); setTo != "medium" || unsup != "" {
		t.Fatalf("agyEffortSetResult = (%q, %q)", setTo, unsup)
	}
	unsupScreen := "> /effort\n⎿  gemini-3.8-flash has no \"xhigh\" effort (available: low, medium, high)\n"
	if setTo, unsup := agyEffortSetResult(unsupScreen); setTo != "" || !strings.Contains(unsup, `has no "xhigh" effort`) {
		t.Fatalf("agyEffortSetResult unsup = (%q, %q)", setTo, unsup)
	}
}

func TestAgyModelShellScriptsParse(t *testing.T) {
	scripts := []string{
		agyModelsCommand,
		agySettingsReadCommand,
		agySettingsWriteCommand([]byte(`{"model":"a"}`), []byte(`{"model":"b"}`)),
	}
	for i, sc := range scripts {
		cmd := exec.Command("sh", "-n")
		cmd.Stdin = strings.NewReader(sc)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("script %d sh -n failed: %v\n%s", i, err, out)
		}
	}
}

func TestKeptAgyAndCodexModelsCache(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv := &Server{store: st}
	ctx := context.Background()

	// 1. AGY models persisted to SQLite and served immediately by keptAgyModels without SSH.
	const agyHost int64 = 9901
	t.Cleanup(func() {
		agyModelsCacheMu.Lock()
		delete(agyModelsCache, agyHost)
		agyModelsCacheMu.Unlock()
		agyModelFronts.Delete(modelFrontKey("s-agy", "w1:p1", 10, 20, "sid-agy"))
	})
	groups := parseAgyModels("gemini-4-neon-low\tGemini 4 Neon (Low)\ngemini-4-neon-high\tGemini 4 Neon (High)\ngemini-pro-orchestrator-neon\tOrchestrator (Neon)\n")
	raw, err := marshalAgyGroups(groups)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutModelList(ctx, agyModelStoreKey(agyHost), time.Now().Unix(), raw); err != nil {
		t.Fatal(err)
	}
	noteAgyModelFront(modelFrontKey("s-agy", "w1:p1", 10, 20, "sid-agy"), time.Now())
	sess := &term.Session{ID: "s-agy", HostID: agyHost}
	rec := httptest.NewRecorder()
	var outcome, reason string
	if !srv.keptAgyModels(rec, ctx, sess, "w1:p1", 10, 20, "sid-agy", &outcome, &reason) {
		t.Fatalf("expected keptAgyModels hit from SQLite store")
	}
	if outcome != "kept" || reason != "list_kept" {
		t.Fatalf("outcome=%q reason=%q", outcome, reason)
	}
	var agyResp struct {
		Kept   bool       `json:"kept"`
		Models []modelOpt `json:"models"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &agyResp); err != nil || !agyResp.Kept || len(agyResp.Models) != 2 {
		t.Fatalf("unexpected agy kept response: %v %s", err, rec.Body.String())
	}

	// Verify agy models cache expires after agyModelCacheTTL (6h) and does not
	// trigger any background refresh when served by keptAgyModels.
	if agyModelCacheTTL != 6*time.Hour {
		t.Fatalf("agyModelCacheTTL = %v, want 6h", agyModelCacheTTL)
	}
	// Stale entry older than 6h is a cache miss (only fetched when user opens picker).
	if err := st.PutModelList(ctx, agyModelStoreKey(agyHost), time.Now().Add(-7*time.Hour).Unix(), raw); err != nil {
		t.Fatal(err)
	}
	agyModelsCacheMu.Lock()
	delete(agyModelsCache, agyHost)
	agyModelsCacheMu.Unlock()
	recExpired := httptest.NewRecorder()
	if srv.keptAgyModels(recExpired, ctx, sess, "w1:p1", 10, 20, "sid-agy", &outcome, &reason) {
		t.Fatalf("expected keptAgyModels miss after 6h TTL")
	}

	// 2. Codex models persisted to SQLite, served without SSH, and cleared on forgetCodexModels.
	const cxHost int64 = 9902
	t.Cleanup(func() {
		srv.forgetCodexModels(ctx, cxHost, "", "")
		codexModelFronts.Delete(modelFrontKey("s-cx", "w2:p1", 30, 40, "sid-cx"))
	})
	srv.noteCodexModels(ctx, cxHost, "", "", []modelOpt{
		{Label: "gpt-5.4", Desc: "Frontier", Current: true},
		{Label: "gpt-5.4-mini", Desc: "Fast"},
	})
	// Clear in-memory cache to verify SQLite fallback hydration too.
	codexModelsCacheMu.Lock()
	delete(codexModelsCache, codexModelStoreKey(cxHost, "", ""))
	codexModelsCacheMu.Unlock()

	noteCodexModelFront(modelFrontKey("s-cx", "w2:p1", 30, 40, "sid-cx"), codexModelFront{hostID: cxHost, at: time.Now()})
	cxSess := &term.Session{ID: "s-cx", HostID: cxHost}
	rec2 := httptest.NewRecorder()
	outcome, reason = "", ""
	if !srv.keptCodexModels(rec2, ctx, cxSess, "w2:p1", 30, 40, "sid-cx", &outcome, &reason) {
		t.Fatalf("expected keptCodexModels hit from SQLite store")
	}
	var cxResp struct {
		Kept   bool       `json:"kept"`
		Models []modelOpt `json:"models"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &cxResp); err != nil || !cxResp.Kept || len(cxResp.Models) != 2 || cxResp.Models[0].Current {
		t.Fatalf("unexpected codex kept response: %v %s", err, rec2.Body.String())
	}
	srv.forgetCodexModels(ctx, cxHost, "", "")
	rec3 := httptest.NewRecorder()
	if srv.keptCodexModels(rec3, ctx, cxSess, "w2:p1", 30, 40, "sid-cx", &outcome, &reason) {
		t.Fatalf("expected miss after forgetCodexModels")
	}
}

func TestParseAgyModelsStrictLines(t *testing.T) {
	// Rejects plain text, single-space prose, table headers, numeric codes, flags, and empty displays.
	invalid := []string{
		"Error fetching models\n",
		"error fetching models\n",
		"Error\tfetching models\n",
		"error  fetching models\n",
		"ID\tDisplay Name\n",
		"Model   Name\n",
		"404  Not Found\n",
		"2026-12-04  Error\n",
		"--help  Show help\n",
		"gemini-4-neon-high\t   \n",
		"gemini-4-neon-high Gemini 4 Neon (High)\n",
		"a..b\tBad\n",
		"a//b\tBad\n",
	}
	for _, raw := range invalid {
		if got := parseAgyModels(raw); len(got) != 0 {
			t.Errorf("parseAgyModels(%q) = %+v, want empty", raw, got)
		}
	}

	// Accepts TSV, wide-gap aligned columns, slash-namespaced IDs, and skips surrounding noise lines.
	mixed := strings.Join([]string{
		"ID\tDisplay Name",
		"Error fetching warning",
		"gemini-4-neon-high\tGemini 4 Neon (High)",
		"gemini-4-neon-low   Gemini 4 Neon (Low)",
		"google/gemini-3.8-flash  Gemini 3.8 Flash",
	}, "\n")
	groups := parseAgyModels(mixed)
	if len(groups) != 2 {
		t.Fatalf("parseAgyModels(mixed) = %+v, want 2 groups", groups)
	}
	if groups[0].baseID != "gemini-4-neon" || len(groups[0].variants) != 2 {
		t.Fatalf("groups[0] = %+v", groups[0])
	}
	if groups[1].baseID != "google/gemini-3.8-flash" || len(groups[1].variants) != 1 {
		t.Fatalf("groups[1] = %+v", groups[1])
	}
}

func TestAgyModelExtraNoneAndCustomAPI(t *testing.T) {
	// 1. "Gemini 4 Neon (Extra)" <-> xhigh, effort "none", and custom "gemini-api:<id>" models.
	raw := strings.Join([]string{
		"gemini-4-neon-none\tGemini 4 Neon (None)",
		"gemini-4-neon-low\tGemini 4 Neon (Low)",
		"gemini-4-neon-high\tGemini 4 Neon (High)",
		"gemini-4-neon-xhigh\tGemini 4 Neon (Extra)",
		"gemini-api:gemini-2.5-pro-exp\tGemini API Custom",
	}, "\n")
	groups := parseAgyModels(raw)
	if len(groups) != 2 {
		t.Fatalf("parseAgyModels = %+v, want 2 groups", groups)
	}
	if groups[0].baseID != "gemini-4-neon" || groups[0].display != "Gemini 4 Neon" || len(groups[0].variants) != 4 {
		t.Fatalf("groups[0] = %+v", groups[0])
	}
	wantEffs := []string{"none", "low", "high", "xhigh"}
	for i, want := range wantEffs {
		if groups[0].variants[i].effort != want {
			t.Fatalf("variant[%d].effort = %q, want %q", i, groups[0].variants[i].effort, want)
		}
	}
	if groups[1].baseID != "gemini-api:gemini-2.5-pro-exp" || groups[1].display != "Gemini API Custom" {
		t.Fatalf("groups[1] = %+v", groups[1])
	}
	if !isAgyModelID("gemini-api:gemini-2.5-pro-exp") || isAgyModelID("gemini-api::bad") {
		t.Fatalf("isAgyModelID custom gemini-api check failed")
	}

	// Bidirectional resolve: "Gemini 4 Neon (Extra)" or ("Gemini 4 Neon", "xhigh"|"extra"|"none").
	if v, disp, ok := resolveAgyModelID(groups, "Gemini 4 Neon", "xhigh", ""); !ok || v.id != "gemini-4-neon-xhigh" || disp != "Gemini 4 Neon" {
		t.Fatalf("resolve xhigh = (%+v, %q, %v)", v, disp, ok)
	}
	if v, _, ok := resolveAgyModelID(groups, "Gemini 4 Neon", "extra", ""); !ok || v.id != "gemini-4-neon-xhigh" {
		t.Fatalf("resolve extra = (%+v, %v)", v, ok)
	}
	if v, _, ok := resolveAgyModelID(groups, "Gemini 4 Neon (Extra)", "", ""); !ok || v.id != "gemini-4-neon-xhigh" {
		t.Fatalf("resolve display (Extra) = (%+v, %v)", v, ok)
	}
	if v, _, ok := resolveAgyModelID(groups, "Gemini 4 Neon", "none", ""); !ok || v.id != "gemini-4-neon-none" {
		t.Fatalf("resolve none = (%+v, %v)", v, ok)
	}

	// Status bar parsing for Extra / xhigh / none.
	rule := strings.Repeat("─", 40)
	for _, tc := range []struct {
		status string
		wantM  string
		wantE  string
	}{
		{"? for shortcuts   auto · Gemini 4 Neon (Extra)", "Gemini 4 Neon", "xhigh"},
		{"? for shortcuts   auto · Gemini 4 Neon · extra", "Gemini 4 Neon", "xhigh"},
		{"? for shortcuts   auto · Gemini 4 Neon · xhigh", "Gemini 4 Neon", "xhigh"},
		{"? for shortcuts   auto · Gemini 4 Neon · none", "Gemini 4 Neon", "none"},
		{"? for shortcuts   auto · Orchestrator (Neon)", "Orchestrator (Neon)", ""},
	} {
		scr := rule + "\n> \n" + rule + "\n" + tc.status + "\n"
		m, e := agyStatusModelEffort(scr)
		if m != tc.wantM || e != tc.wantE {
			t.Errorf("agyStatusModelEffort(%q) = (%q, %q), want (%q, %q)", tc.status, m, e, tc.wantM, tc.wantE)
		}
	}

	if setTo, unsup := agyEffortSetResult("Effort set to extra\n"); setTo != "xhigh" || unsup != "" {
		t.Fatalf("agyEffortSetResult(extra) = (%q, %q)", setTo, unsup)
	}
	if setTo, unsup := agyEffortSetResult("Effort set to none\n"); setTo != "none" || unsup != "" {
		t.Fatalf("agyEffortSetResult(none) = (%q, %q)", setTo, unsup)
	}

	// Fresh proc model validation accepts gemini-api:<id> and effort "none".
	if !isValidProcModel("gemini-api:gemini-2.5-pro") {
		t.Fatalf("isValidProcModel(gemini-api:gemini-2.5-pro) = false, want true")
	}
	meta := parseFreshProcModelOutput("agy", []byte("cmdline\tgemini-api:gemini-2.5-pro\tnone\n"))
	if meta == nil || meta.Model != "gemini-api:gemini-2.5-pro" || meta.Effort != "none" {
		t.Fatalf("parseFreshProcModelOutput = %+v", meta)
	}
	if agyEffortFromModelID("gemini-4-neon-extra") != "xhigh" || agyEffortFromModelID("gemini-4-neon-none") != "none" {
		t.Fatalf("agyEffortFromModelID failed for extra/none")
	}

	// P1-5: Colon-separated truecolor SGR sequences must be stripped consistently.
	colonStatus := rule + "\n> \n" + rule + "\n\x1b[38:2::255:255:255m? for shortcuts   auto · Gemini 4 Neon · high\x1b[0m\n"
	if m, e := agyStatusModelEffort(colonStatus); m != "Gemini 4 Neon" || e != "high" {
		t.Fatalf("P1-5 agyStatusModelEffort(colon SGR) = (%q, %q), want (Gemini 4 Neon, high)", m, e)
	}
	if got := agyModelSetResult("\x1b[38:2::255:255:255mModel set to Gemini 4 Neon (High)\x1b[0m\n"); got != "Gemini 4 Neon (High)" {
		t.Fatalf("P1-5 agyModelSetResult(colon SGR) = %q", got)
	}
	if setTo, unsup := agyEffortSetResult("\x1b[38:2::255:255:255mEffort set to high\x1b[0m\n"); setTo != "high" || unsup != "" {
		t.Fatalf("P1-5 agyEffortSetResult(colon SGR) = (%q, %q)", setTo, unsup)
	}
}
