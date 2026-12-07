package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/sshx"
)

func cxScreen(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/codex/" + name + ".txt")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Codex 0.164's picker, with paths removed: its two steps.
func TestParseCodexPicker(t *testing.T) {
	latest := parseCodexPicker(cxScreen(t, "model-0167"))
	if !latest.ok || !latest.below || latest.options[0].Label != "GPT-6.1-Sol" {
		t.Fatalf("0.167 viewport: %+v", latest)
	}
	m := parseCodexPicker(cxScreen(t, "model"))
	c, _ := m.cursor()
	if !m.ok || m.effort || len(m.options) != 8 || c.N != 3 || m.options[0].Label != "GPT-6.1-Sol" || !strings.HasPrefix(m.options[0].Desc, "Latest") {
		t.Fatalf("models: %+v", m)
	}
	e := parseCodexPicker(cxScreen(t, "effort"))
	c, _ = e.cursor()
	if !e.ok || !e.effort || e.of != "GPT-6-Sol" || len(e.options) != 5 || c.N != 2 || codexEffortName(c.Label) != "Medium" {
		t.Fatalf("efforts: %+v", e)
	}
	// (In a narrow pane a description wraps: its line under it, indented.)
	w := parseCodexPicker(cxScreen(t, "effort-at07"))
	c, _ = w.cursor()
	if !w.ok || !w.effort || len(w.options) != 5 || c.N != 2 || !strings.HasSuffix(c.Desc, "everyday tasks") {
		t.Fatalf("efforts, wrapped: %+v", w)
	}
	if p := parseCodexPicker(cxScreen(t, "modelset")); p.ok {
		t.Fatalf("no picker: %+v", p)
	}
	if err := codexIdleInput(cxScreen(t, "modelset")); err != nil {
		t.Fatalf("idle: %v", err)
	}
	if err := codexIdleInput(strings.Replace(cxScreen(t, "modelset"), "› Ask Codex to do anything", "› half a message", 1)); err != errDraft {
		t.Fatalf("draft: %v", err)
	}
}

// A stand-in Codex for the flow: its picker drawn as a real one draws it,
// the keys pressed noted. Enter on the effort step (which saves the default)
// and digits are never to be pressed.
type fakeCodexPicker struct {
	t            *testing.T
	step         int // 0 at rest, 1 models, 2 efforts
	at           int
	of           string
	set          int
	setTo        string // (what its "Model changed to" says: the model chosen, or another — a Codex that took another)
	pressed      []string
	drawn        int // (screens drawn: a digest's)
	cut          int // (a key typed in its terminal before the press of that number: the screen changed)
	presses      int
	lag          bool   // (what a press brings drawn a read late)
	shown        string // (the screen the last press left, while lagging)
	late         bool
	wrap         bool // (its "Model changed…" wrapped, as in a narrow pane)
	queue        bool // (keys taken in a read late, the screen as it was meanwhile — its digest too)
	pending      [][]string
	page         int    // models visible at once, zero: the whole list
	stuck        bool   // a movement ignored by the terminal
	footerEffort string // optional effort word shown on the idle status footer (e.g. "high", "xhigh")
}

var fakeModels = []string{"GPT-6.1-Sol", "GPT-6-Astra", "GPT-6-Sol", "GPT-6-Luna"}
var fakeEfforts = []string{"Low", "Medium (default)", "High", "Extra high"}

func (f *fakeCodexPicker) screen() string {
	var b strings.Builder
	b.WriteString("  >_ OpenAI Codex (v0.164.0)\n\n")
	for i := 0; i < f.set; i++ {
		if f.wrap {
			b.WriteString("• Model changed to " + f.setTo + "\n  for this session only\n")
		} else {
			b.WriteString("• Model changed to " + f.setTo + " for this session only\n")
		}
	}
	switch f.step {
	case 0:
		foot := "gpt-mock default"
		if f.footerEffort != "" {
			foot = "gpt-mock " + f.footerEffort
		}
		b.WriteString("\n› Ask Codex to do anything\n\n  " + foot + " · ~/p\n")
	default:
		list := fakeModels
		if f.step == 1 {
			b.WriteString("  Select Model and Effort\n\n")
		} else {
			list = fakeEfforts
			b.WriteString("  Select Reasoning Level for " + f.of + "\n\n")
		}
		first, end := 0, len(list)
		if f.step == 1 && f.page > 0 {
			first = f.at / f.page * f.page
			end = min(first+f.page, len(list))
			if first > 0 {
				b.WriteString("↑\n")
			}
		}
		for i := first; i < end; i++ {
			l := list[i]
			mark := " "
			if i == f.at {
				mark = "›"
			}
			fmt.Fprintf(&b, "%s %d. %-18s description %d\n", mark, i+1, l, i)
		}
		if end < len(list) {
			b.WriteString("↓\n")
		}
		if f.step == 1 {
			b.WriteString("\n  enter select · esc back\n")
		} else {
			b.WriteString("\n  enter default · s session · esc back\n")
		}
	}
	return b.String()
}

func (f *fakeCodexPicker) look() (string, string, error) {
	if f.queue && len(f.pending) > 0 {
		if f.late {
			f.late = false // (not yet: this read sees the screen before them)
			return f.screen(), fmt.Sprint(f.drawn), nil
		}
		for _, k := range f.pending {
			f.run(k, "", 0)
		}
		f.pending = nil
	}
	if f.late {
		f.late = false
		return f.shown, "stale", nil // (the screen before: its digest no longer the screen's)
	}
	return f.screen(), fmt.Sprint(f.drawn), nil
}

// press: as the host does, only on the screen read last (its digest).
func (f *fakeCodexPicker) press(keys []string, text, digest string) error {
	if keys == nil && text == "" {
		f.t.Fatalf("an empty paste, and Enter (review498)")
	}
	f.presses++
	if f.lag {
		f.shown, f.late = f.screen(), true
	}
	if f.presses == f.cut {
		f.drawn++ // (the person pressed a key in the terminal: another screen)
	}
	if digest != fmt.Sprint(f.drawn) {
		return &sshx.ExitError{Status: 10}
	}
	if f.queue && text == "" {
		f.pending, f.late = append(f.pending, keys), true
		return nil
	}
	f.run(keys, text, 0)
	return nil
}

func (f *fakeCodexPicker) run(keys []string, text string, read int) (string, error) {
	if text == "/model" {
		f.step, f.at = 1, 0
	}
	for _, k := range keys {
		f.pressed = append(f.pressed, fmt.Sprint(f.step)+":"+k)
		if _, ok := modelKeys[k]; !ok {
			f.t.Fatalf("a key not of modelKeys: %q", k)
		}
		switch {
		case k == "down":
			if !f.stuck {
				f.at++
			}
		case k == "up":
			if !f.stuck {
				f.at--
			}
		case k == "esc":
			f.step = 0
		case k == "yes" && f.step == 1:
			f.of, f.step, f.at = fakeModels[f.at], 2, 1
		case k == "yes" && f.step == 2:
			f.t.Fatalf("Enter on the effort step: the default saved")
		case k == "this" && f.step == 2:
			if f.setTo == "" {
				f.setTo = strings.ToLower(f.of) + " " + codexEffortID(codexEffortName(fakeEfforts[f.at]))
			}
			f.step, f.set = 0, f.set+1
		}
	}
	if text != "" || len(keys) > 0 {
		f.drawn++
	}
	return f.screen(), nil
}

func TestCodexModelFlowScrolled(t *testing.T) {
	codexSettleGap = 0
	f := &fakeCodexPicker{t: t, page: 2}
	io := codexIO{f.look, f.press}
	options, err := codexModelFlow(io, io, "", "")
	if err != nil || len(options) != len(fakeModels) || f.step != 0 {
		t.Fatalf("complete paged list: %+v, %v, step %d", options, err, f.step)
	}
	f = &fakeCodexPicker{t: t, page: 2}
	io = codexIO{f.look, f.press}
	if _, err := codexModelFlow(io, io, "GPT-6.1-Sol", "High"); err != nil || f.set != 1 {
		t.Fatalf("switch back to an earlier page: %v, %+v", err, f)
	}
	f = &fakeCodexPicker{t: t, page: 2, stuck: true}
	io = codexIO{f.look, f.press}
	if options, err := codexModelFlow(io, io, "", ""); err == nil || len(options) != 0 || f.step != 0 {
		t.Fatalf("ignored scroll returned a partial list: %+v, %v, step %d", options, err, f.step)
	}
}

func TestCodexModelFlow(t *testing.T) {
	codexSettleGap = 0
	flow := func(f *fakeCodexPicker, model, effort string) ([]modelOpt, error) {
		io := codexIO{f.look, f.press}
		return codexModelFlow(io, io, model, effort)
	}
	f := &fakeCodexPicker{t: t}
	opts, err := flow(f, "", "")
	if err != nil || len(opts) != 4 || opts[2].Label != "GPT-6-Sol" || f.step != 0 {
		t.Fatalf("list: %v %+v step %d", err, opts, f.step)
	}
	f = &fakeCodexPicker{t: t}
	opts, err = flow(f, "GPT-6-Sol", "High")
	if err != nil || len(opts) != 1 || f.set != 1 || f.of != "GPT-6-Sol" {
		t.Fatalf("switch: %v %+v %+v", err, opts, f)
	}
	if got := strings.Join(f.pressed, " "); got != "1:down 1:down 1:yes 2:down 2:this" {
		t.Fatalf("keys: %s", got)
	}
	f = &fakeCodexPicker{t: t}
	if _, err = flow(f, "GPT-9", "High"); err != errNoModel || f.step != 0 {
		t.Fatalf("no such model: %v, left at step %d", err, f.step)
	}
	f = &fakeCodexPicker{t: t}
	if _, err = flow(f, "GPT-6-Sol", "Ultra"); err != errNoModel || f.step != 0 {
		t.Fatalf("no such effort: %v, left at step %d", err, f.step)
	}
	// (review493: a key typed in the terminal between a read and a press —
	// at each press in turn: that press not made, the picker left, never
	// Enter on the effort step; nothing said to be done.)
	for cut := 1; cut <= 5; cut++ {
		f = &fakeCodexPicker{t: t, cut: cut}
		_, err = flow(f, "GPT-6-Sol", "High")
		if !screenRefused(err) || f.step != 0 || f.set != 0 {
			t.Errorf("screen changed before press %d: %v, step %d, set %d (%v)", cut, err, f.step, f.set, f.pressed)
		}
	}
	// (review493: what it says it took is another model's: not done.)
	f = &fakeCodexPicker{t: t, setTo: "gpt-6-luna high"}
	if _, err = flow(f, "GPT-6-Sol", "High"); err == nil {
		t.Errorf("another model said taken: ok")
	}
	// (review498: Codex draws what a press brought a read late: read again.)
	f = &fakeCodexPicker{t: t, lag: true}
	if _, err = flow(f, "GPT-6-Sol", "High"); err != nil || f.set != 1 {
		t.Errorf("drawn late: %v, set %d (%v)", err, f.set, f.pressed)
	}
	// (review498: its "Model changed…" wrapped: done all the same.)
	f = &fakeCodexPicker{t: t, wrap: true}
	if _, err = flow(f, "GPT-6-Sol", "High"); err != nil {
		t.Errorf("wrapped: %v", err)
	}
	// (review498: left after a failure on the effort step — Escape only,
	// never Enter (the fake fails on Enter there, and on an empty paste).)
	f = &fakeCodexPicker{t: t}
	if _, err = flow(f, "GPT-6-Sol", "Ultra"); err != errNoModel || f.step != 0 {
		t.Errorf("no such effort, left: %v step %d (%v)", err, f.step, f.pressed)
	}
	// (review501: leaving, the Escape taken in a read late: not pressed again.)
	f = &fakeCodexPicker{t: t, queue: true}
	if _, err = flow(f, "GPT-6-Sol", "Ultra"); err != errNoModel || f.step != 0 {
		t.Errorf("left, drawn late: %v step %d", err, f.step)
	}
	if n := strings.Count(strings.Join(f.pressed, " "), ":esc"); n != 1 {
		t.Errorf("left, drawn late: %d Escapes (%v)", n, f.pressed)
	}
	// (A picker left open that does not read as known (its footer there):
	// closed first, then on as at rest.)
	f = &fakeCodexPicker{t: t, step: 1}
	scr := f.screen()
	if !codexPickerOpen(strings.Replace(scr, "1. ", "1) ", 1)) || parseCodexPicker(strings.Replace(scr, "1. ", "1) ", 1)).ok {
		t.Fatalf("a picker not read as known, its footer there")
	}
}

func TestCodexModelSwitchCaseInsensitiveAndEarlyStop(t *testing.T) {
	codexSettleGap = 0
	// Case-insensitive match (e.g. slug/display_name casing differences) and
	// early stop on page 1 without scrolling through every subsequent page.
	f := &fakeCodexPicker{t: t, page: 2}
	io := codexIO{f.look, f.press}
	if _, err := codexModelFlow(io, io, "gpt-6.1-sol", "High"); err != nil || f.set != 1 {
		t.Fatalf("case-insensitive switch: err=%v set=%d pressed=%v", err, f.set, f.pressed)
	}
	if strings.Contains(strings.Join(f.pressed, " "), "1:down") {
		t.Fatalf("scrolled past page 1 when target was already on page 1: %v", f.pressed)
	}
}

func TestParseCodexModelsCache(t *testing.T) {
	now := time.Date(2026, 11, 23, 15, 0, 0, 0, time.UTC)
	raw := []byte(`{
		"fetched_at": "2026-11-23T14:00:00Z",
		"client_version": "0.171.0",
		"models": [
			{"slug": "gpt-4o-audio", "display_name": "gpt-4o-audio", "description": "Routed via Sub2API", "visibility": "list", "priority": 50, "supported_in_api": true},
			{"slug": "hidden-model", "display_name": "Hidden", "description": "Should not appear", "visibility": "hide", "priority": 0, "supported_in_api": true},
			{"slug": "gpt-5.6", "display_name": "GPT-5.6 (Sol)", "description": "Latest workhorse", "visibility": "list", "priority": 1, "supported_in_api": true},
			{"slug": "gpt-5.6-dup", "display_name": "gpt-5.6 (sol)", "description": "Duplicate casing", "visibility": "list", "priority": 2, "supported_in_api": true},
			{"slug": "slug-only", "display_name": "", "description": "Fallback to slug", "visibility": "list", "priority": 5}
		]
	}`)
	opts, fetchedAt, ok := parseCodexModelsCache(raw, now)
	if !ok || len(opts) != 3 {
		t.Fatalf("got ok=%v %d models, want ok=true 3: %+v", ok, len(opts), opts)
	}
	if !fetchedAt.Equal(time.Date(2026, 11, 23, 14, 0, 0, 0, time.UTC)) {
		t.Fatalf("fetchedAt = %v", fetchedAt)
	}
	if opts[0].Label != "GPT-5.6 (Sol)" || opts[0].Slug != "gpt-5.6" || opts[0].Desc != "Latest workhorse" {
		t.Fatalf("first model: %+v", opts[0])
	}
	if opts[1].Label != "slug-only" || opts[1].Slug != "slug-only" || opts[2].Label != "gpt-4o-audio" {
		t.Fatalf("ordering: %+v", opts)
	}

	// Missing fetched_at -> reject (fall back to TUI).
	if _, _, ok := parseCodexModelsCache([]byte(`{"models":[{"slug":"gpt-5.6","visibility":"list"}]}`), now); ok {
		t.Fatalf("missing fetched_at should be rejected")
	}
	// Stale fetched_at (>12h) -> reject.
	stale := []byte(`{"fetched_at":"2026-11-23T01:00:00Z","models":[{"slug":"gpt-5.6","visibility":"list"}]}`)
	if _, _, ok := parseCodexModelsCache(stale, now); ok {
		t.Fatalf("stale fetched_at (>12h) should be rejected")
	}
	// Far-future fetched_at (>5m) -> reject.
	future := []byte(`{"fetched_at":"2026-11-23T15:10:00Z","models":[{"slug":"gpt-5.6","visibility":"list"}]}`)
	if _, _, ok := parseCodexModelsCache(future, now); ok {
		t.Fatalf("future fetched_at should be rejected")
	}
	// Any model with supported_in_api=false -> reject fast path (fall back to TUI).
	unsupported := []byte(`{"fetched_at":"2026-11-23T14:30:00Z","models":[{"slug":"gpt-5.6","visibility":"list","supported_in_api":true},{"slug":"chatgpt-only","visibility":"list","supported_in_api":false}]}`)
	if _, _, ok := parseCodexModelsCache(unsupported, now); ok {
		t.Fatalf("supported_in_api=false should disqualify disk cache fast path")
	}
	if _, _, ok := parseCodexModelsCache([]byte(`{"fetched_at":"2026-11-23T14:30:00Z","models":[]}`), now); ok {
		t.Fatalf("empty models should return ok=false")
	}
	if _, _, ok := parseCodexModelsCache([]byte(`not json`), now); ok {
		t.Fatalf("invalid json should return ok=false")
	}
}

func TestCodexDiskCacheTimestampAndRejection(t *testing.T) {
	srv := &Server{}
	ctx := context.Background()
	const hostID int64 = 904001
	const via = "gw.example"
	const expiredHostID int64 = 904002
	key := codexModelStoreKey(hostID, via, "")
	expiredKey := codexModelStoreKey(expiredHostID, via, "")
	t.Cleanup(func() {
		codexModelsCacheMu.Lock()
		delete(codexModelsCache, key)
		delete(codexModelsCache, expiredKey)
		delete(codexRejectedDiskAt, key)
		delete(codexRejectedDiskAt, expiredKey)
		codexModelsCacheMu.Unlock()
	})

	// 1. Stored timestamp uses fetched_at, not time.Now(): an entry older than lineListFor is not served.
	oldFetched := time.Now().Add(-lineListFor - time.Minute).UTC().Truncate(time.Second)
	srv.noteCodexDiskModels(ctx, hostID, via, "", []modelOpt{{Label: "Old"}}, oldFetched)
	var outcome, reason string
	if srv.keptCodexModelsFor(httptest.NewRecorder(), ctx, hostID, via, "", &outcome, &reason) {
		t.Fatalf("expired fetched_at should not be served from keptCodexModelsFor")
	}

	// 2. Fresh disk cache is served; after forgetCodexModels (switch failure), fetched_at <= failure time is rejected,
	// while a strictly newer fetched_at (after failure time) is accepted.
	freshFetched := time.Now().Add(-30 * time.Minute).UTC().Truncate(time.Second)
	srv.noteCodexDiskModels(ctx, hostID, via, "", []modelOpt{{Label: "GPT-5.6 (Sol)", Slug: "gpt-5.6"}}, freshFetched)
	rec := httptest.NewRecorder()
	if !srv.keptCodexModelsFor(rec, ctx, hostID, via, "", &outcome, &reason) {
		t.Fatalf("expected fresh disk cache hit")
	}
	if isCodexDiskCacheRejected(hostID, via, "", freshFetched) {
		t.Fatalf("fresh disk cache should not be rejected before forgetCodexModels")
	}
	srv.forgetCodexModels(ctx, hostID, via, "")
	if !isCodexDiskCacheRejected(hostID, via, "", freshFetched) {
		t.Fatalf("old disk fetched_at (<= failure time) must be rejected after forgetCodexModels")
	}
	newerFetched := time.Now().Add(time.Second).UTC().Truncate(time.Second)
	if isCodexDiskCacheRejected(hostID, via, "", newerFetched) {
		t.Fatalf("disk fetched_at strictly after failure time should be accepted")
	}

	// 3. A subsequent live TUI read (noteCodexModels) must NOT clear the disk rejection timestamp:
	// the same stale on-disk file remains rejected if needed later.
	srv.noteCodexModels(ctx, hostID, via, "", []modelOpt{{Label: "GPT-5.6 (Sol)"}})
	if !isCodexDiskCacheRejected(hostID, via, "", freshFetched) {
		t.Fatalf("live TUI read must not clear disk rejection for older fetched_at")
	}

	// 4. Simulated restart (in-memory maps cleared, as if list was recovered from SQLite):
	// calling forgetCodexModels must still record rejection for older disk files.
	codexModelsCacheMu.Lock()
	delete(codexModelsCache, key)
	delete(codexRejectedDiskAt, key)
	codexModelsCacheMu.Unlock()
	srv.forgetCodexModels(ctx, hostID, via, "")
	if !isCodexDiskCacheRejected(hostID, via, "", freshFetched) {
		t.Fatalf("forgetCodexModels after restart (empty memory) must still reject older disk fetched_at")
	}

	// 5. Expired entries in both codexModelsCache and codexRejectedDiskAt are pruned on writes.
	staleTime := time.Now().Add(-codexDiskCacheMaxAge - time.Minute)
	codexModelsCacheMu.Lock()
	codexModelsCache[expiredKey] = codexModelCacheEntry{opts: []modelOpt{{Label: "Stale"}}, at: staleTime}
	codexRejectedDiskAt[expiredKey] = staleTime
	codexModelsCacheMu.Unlock()
	srv.noteCodexModels(ctx, hostID, via, "", []modelOpt{{Label: "Fresh"}})
	codexModelsCacheMu.Lock()
	_, cacheStillThere := codexModelsCache[expiredKey]
	_, rejStillThere := codexRejectedDiskAt[expiredKey]
	codexModelsCacheMu.Unlock()
	if cacheStillThere || rejStillThere {
		t.Fatalf("expected expired map entries to be pruned, cache=%v rejected=%v", cacheStillThere, rejStillThere)
	}
}

func TestCodexModelsCacheCommand(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	dir := t.TempDir()
	cache := `{"fetched_at":"` + now.Format(time.RFC3339) + `","client_version":"0.171.0","models":[{"slug":"gpt-5.6","display_name":"GPT-5.6 (Sol)","description":"Fast","visibility":"list","priority":0,"supported_in_api":true,"model_messages":{"instructions_template":"` + strings.Repeat("x", 20000) + `"}},{"slug":"secret","display_name":"Secret","visibility":"hide","priority":0,"supported_in_api":true}]}`
	if err := os.WriteFile(dir+"/models_cache.json", []byte(cache), 0o644); err != nil {
		t.Fatal(err)
	}
	c := exec.Command("sh", "-c", codexModelsCacheCommand(0))
	c.Env = append(os.Environ(), "CODEX_HOME="+dir)
	out, err := c.Output()
	if err != nil {
		t.Fatalf("codexModelsCacheCommand failed: %v", err)
	}
	if !bytes.HasPrefix(out, []byte("now=")) {
		t.Fatalf("output does not start with the host's clock: %q", out[:min(len(out), 40)])
	}
	opts, fetchedAt, ok := parseCodexModelsCacheAt(out, time.Now())
	if !ok || len(opts) != 1 || opts[0].Label != "GPT-5.6 (Sol)" || opts[0].Slug != "gpt-5.6" || opts[0].Desc != "Fast" {
		t.Fatalf("parsed output: ok=%v %+v (raw %d bytes)", ok, opts, len(out))
	}
	if d := fetchedAt.Sub(now); d < -2*time.Second || d > 2*time.Second {
		t.Fatalf("fetchedAt = %v, want about %v", fetchedAt, now)
	}
	if _, err := exec.LookPath("python3"); err == nil && len(out) > 2048 {
		t.Fatalf("expected python3 extractor to strip instructions_template, got %d bytes", len(out))
	}

	// Preserve supported_in_api=false through the python3 extractor so Go rejects fast path.
	apiFalse := `{"fetched_at":"` + now.Format(time.RFC3339) + `","models":[{"slug":"gpt-5.6","visibility":"list","supported_in_api":false}]}`
	if err := os.WriteFile(dir+"/models_cache.json", []byte(apiFalse), 0o644); err != nil {
		t.Fatal(err)
	}
	c = exec.Command("sh", "-c", codexModelsCacheCommand(0))
	c.Env = append(os.Environ(), "CODEX_HOME="+dir)
	out, err = c.Output()
	if err != nil {
		t.Fatalf("codexModelsCacheCommand (supported_in_api=false) failed: %v", err)
	}
	_, body, found := bytes.Cut(out, []byte("\n"))
	var rawCheck map[string]any
	if !found || json.Unmarshal(body, &rawCheck) != nil {
		t.Fatalf("invalid json from extractor: %q", string(out))
	}
	if _, _, ok := parseCodexModelsCacheAt(out, time.Now()); ok {
		t.Fatalf("expected supported_in_api=false to be preserved and rejected")
	}

	// Oversized file (>4 MiB) must exit 3 before python3 parses it.
	if err := os.WriteFile(dir+"/models_cache.json", make([]byte, (4<<20)+10), 0o644); err != nil {
		t.Fatal(err)
	}
	c = exec.Command("sh", "-c", codexModelsCacheCommand(0))
	c.Env = append(os.Environ(), "CODEX_HOME="+dir)
	_, err = c.Output()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 3 {
		t.Fatalf("oversized cache: got err=%v, want exit 3", err)
	}

	// CODEX_HOME containing a newline in /proc/<pid>/environ must exit 3 (not guess the path).
	if _, statErr := os.Stat("/proc/self/environ"); statErr == nil {
		sleeper := exec.Command("sleep", "5")
		sleeper.Env = append(os.Environ(), "CODEX_HOME="+dir+"\ninjected")
		if err := sleeper.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() {
			_ = sleeper.Process.Kill()
			_ = sleeper.Wait()
		}()
		c = exec.Command("sh", "-c", codexModelsCacheCommand(int64(sleeper.Process.Pid)))
		_, err = c.Output()
		if !errors.As(err, &ee) || ee.ExitCode() != 3 {
			t.Fatalf("newline in CODEX_HOME: got err=%v, want exit 3", err)
		}
	}
}

// A host's clock off the gateway's: fetched_at is aged by the host's clock and
// told in the gateway's, so a switch's failure (gateway time) keeps refusing
// the list read before it, and lets one read well after it in (review E, F,
// G; 11-24). The shift is the earliest the clocks allow: at most a second
// (and the command's time) early, never late.
func TestCodexModelsCacheHostClockSkew(t *testing.T) {
	gw := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	out := func(hostNow, fetched time.Time) []byte {
		return []byte("now=" + strconv.FormatInt(hostNow.Unix(), 10) + "\n" + `{"fetched_at":"` + fetched.Format(time.RFC3339Nano) + `","models":[{"slug":"gpt-5.6","visibility":"list","supported_in_api":true}]}`)
	}
	// rejected: what isCodexDiskCacheRejected does with a failure at fail.
	rejected := func(at, fail time.Time) bool { return !at.After(fail) }
	for _, skew := range []time.Duration{-30 * time.Minute, -10 * time.Second, -2 * time.Second, 0, 2 * time.Second, 10 * time.Second, 30 * time.Minute} {
		// The command starts at gw (gateway) and prints within it, 0.4s in.
		print := gw.Add(400 * time.Millisecond)
		host := print.Add(skew).Truncate(time.Second)
		hostAt := func(g time.Time) time.Time { return g.Add(skew) } // a gateway moment by the host's clock
		// Read 10 minutes ago: about 10 minutes ago by the gateway's, never later.
		want := gw.Add(-10 * time.Minute)
		_, at, ok := parseCodexModelsCacheAt(out(host, hostAt(want)), gw)
		if !ok || at.After(want) || at.Before(want.Add(-2*time.Second)) {
			t.Fatalf("skew %v: ok=%v at=%v, want %v or up to 2s earlier", skew, ok, at, want)
		}
		// A switch failed at gw-2s: the list read at gw-2.5s stays refused; one read 5s after a failure is let in.
		fail := gw.Add(-2 * time.Second)
		if _, at, _ := parseCodexModelsCacheAt(out(host, hostAt(fail.Add(-500*time.Millisecond))), gw); !rejected(at, fail) {
			t.Fatalf("skew %v: a list read before the failure let in (at %v, failure %v)", skew, at, fail)
		}
		later := gw.Add(-10 * time.Minute)
		if _, at, _ := parseCodexModelsCacheAt(out(host, hostAt(later.Add(5*time.Second))), gw); rejected(at, later) {
			t.Fatalf("skew %v: a list read 5s after the failure refused (at %v, failure %v)", skew, at, later)
		}
		// 11 hours old by the host's clock: still in its 12; 13: not, whatever the gateway's clock says.
		if _, _, ok := parseCodexModelsCacheAt(out(host, host.Add(-11*time.Hour)), gw); !ok {
			t.Fatalf("skew %v: an 11-hour-old cache refused", skew)
		}
		if _, _, ok := parseCodexModelsCacheAt(out(host, host.Add(-13*time.Hour)), gw); ok {
			t.Fatalf("skew %v: a 13-hour-old cache taken", skew)
		}
	}
	// Review F's case: clocks in step, read at .100, failure at .500, the host
	// printing at .900: the list stays before the failure.
	if _, at, _ := parseCodexModelsCacheAt(out(gw, gw.Add(100*time.Millisecond)), gw.Add(550*time.Millisecond)); !rejected(at, gw.Add(500*time.Millisecond)) {
		t.Fatalf("review F: at %v let in", at)
	}
	// Review G's case: host 10s ahead, read at 12:00:15 (gateway), failure at 12:00:18.
	if _, at, _ := parseCodexModelsCacheAt(out(gw.Add(30*time.Second), gw.Add(25*time.Second)), gw.Add(20*time.Second)); !rejected(at, gw.Add(18*time.Second)) {
		t.Fatalf("review G: at %v let in", at)
	}
	// No clock line: the gateway's clock for both, as before.
	raw := []byte(`{"fetched_at":"` + gw.Add(-time.Minute).Format(time.RFC3339) + `","models":[{"slug":"a","visibility":"list"}]}`)
	if _, at, ok := parseCodexModelsCacheAt(raw, gw); !ok || !at.Equal(gw.Add(-time.Minute)) {
		t.Fatalf("no clock line: ok=%v at=%v", ok, at)
	}
	// A clock line that is not one: refused.
	for _, bad := range []string{"now=x\n{}", "now=123", "now=-5\n{}"} {
		if _, _, ok := parseCodexModelsCacheAt([]byte(bad), gw); ok {
			t.Fatalf("%q taken", bad)
		}
	}
}

func TestParseCodexPicker0172(t *testing.T) {
	p := parseCodexPicker(cxScreen(t, "model-0172"))
	if !p.ok || p.effort || !p.below {
		t.Fatalf("model-0172 parse failed: %+v", p)
	}
	if len(p.options) != 8 {
		t.Fatalf("model-0172 options = %d, want 8", len(p.options))
	}
	c, ok := p.cursor()
	if !ok || c.N != 4 || c.Label != "GPT-6.1-Sol" || !c.Current {
		t.Fatalf("model-0172 cursor = %+v (ok=%v), want N=4 GPT-6.1-Sol Current=true", c, ok)
	}
	if p.options[0].Label != "GPT-6.2-Sol" || p.options[2].Label != "GPT-6.1 Terra" {
		t.Fatalf("model-0172 labels = [%q, %q, %q]", p.options[0].Label, p.options[1].Label, p.options[2].Label)
	}
}

func TestCodexModelFlowEmptyEffortAndSlugMatch(t *testing.T) {
	origTries, origGap := codexSettleTries, codexSettleGap
	codexSettleTries, codexSettleGap = 2, time.Millisecond
	t.Cleanup(func() { codexSettleTries, codexSettleGap = origTries, origGap })

	origModels := fakeModels
	fakeModels = []string{"GPT-6.2-Sol", "GPT-6.2-Astra", "GPT-6.1 Terra", "GPT-6.1-Sol (current)"}
	t.Cleanup(func() { fakeModels = origModels })

	// 1. Clicking "Switch to GPT-6.2-Sol" without selecting a new effort (effort == "")
	//    must succeed using Codex's cursor default effort instead of returning errNoModel.
	f := &fakeCodexPicker{t: t}
	io1 := codexIO{f.look, f.press}
	got, err := codexModelFlow(io1, io1, "GPT-6.2-Sol", "")
	if err != nil {
		t.Fatalf("codexModelFlow empty effort failed: %v", err)
	}
	if len(got) != 1 || got[0].Label != "GPT-6.2-Sol" || got[0].Desc != "medium" {
		t.Fatalf("codexModelFlow empty effort = %+v, want [{Label:GPT-6.2-Sol Desc:medium}]", got)
	}

	// 2. Lowercase slug "gpt-6.1-terra" matches display name "GPT-6.1 Terra" and xhigh matches "Extra high".
	f2 := &fakeCodexPicker{t: t}
	io2 := codexIO{f2.look, f2.press}
	got2, err := codexModelFlow(io2, io2, "gpt-6.1-terra", "xhigh")
	if err != nil {
		t.Fatalf("codexModelFlow slug + xhigh failed: %v", err)
	}
	if len(got2) != 1 || got2[0].Label != "GPT-6.1 Terra" || got2[0].Desc != "xhigh" {
		t.Fatalf("codexModelFlow slug + xhigh = %+v, want [{Label:GPT-6.1 Terra Desc:xhigh}]", got2)
	}
}

func TestCodexModelFlowPreservesEffortAndFallback(t *testing.T) {
	origTries, origGap := codexSettleTries, codexSettleGap
	codexSettleTries, codexSettleGap = 2, time.Millisecond
	t.Cleanup(func() { codexSettleTries, codexSettleGap = origTries, origGap })

	origModels := fakeModels
	fakeModels = []string{"GPT-6.2-Sol", "GPT-6.1-Sol (current)"}
	t.Cleanup(func() { fakeModels = origModels })

	// 1. Model-only switch (effort == "") preserves the live effort read directly
	//    from Codex's terminal footer (e.g. "xhigh" -> "Extra high") even when
	//    step 2 starts its cursor on Low/Medium.
	f := &fakeCodexPicker{t: t, footerEffort: "xhigh"}
	io1 := codexIO{f.look, f.press}
	got, err := codexModelFlow(io1, io1, "GPT-6.2-Sol", "")
	if err != nil {
		t.Fatalf("preserve live xhigh effort failed: %v", err)
	}
	if len(got) != 1 || got[0].Label != "GPT-6.2-Sol" || got[0].Desc != "xhigh" {
		t.Fatalf("got = %+v, want GPT-6.2-Sol / xhigh", got)
	}

	// 2. When target model does NOT support live footer effort ("max"), falls back to
	//    the target model's (default) option ("medium") and reports it explicitly.
	f2 := &fakeCodexPicker{t: t, footerEffort: "max"}
	io2 := codexIO{f2.look, f2.press}
	got2, err := codexModelFlow(io2, io2, "GPT-6.2-Sol", "")
	if err != nil {
		t.Fatalf("fallback default effort failed: %v", err)
	}
	if len(got2) != 1 || got2[0].Label != "GPT-6.2-Sol" || got2[0].Desc != "medium" {
		t.Fatalf("got2 = %+v, want GPT-6.2-Sol / medium", got2)
	}

	// 3. codexFooterEffort extracts effort directly from Codex's idle status footer.
	if eff := codexFooterEffort("› Ask Codex\n\n  gpt-6.1-sol high · 98% left · ~/proj\n"); eff != "high" {
		t.Fatalf("codexFooterEffort = %q, want high", eff)
	}

	// 4. codexAnyDialogOpen detects pickers and confirmation dialogs without false positives on idle/working prompts
	//    or assistant prose containing "Press enter to confirm the installation path." above an active input box.
	if !codexAnyDialogOpen(cxScreen(t, "model")) {
		t.Fatalf("codexAnyDialogOpen must detect model picker")
	}
	if !codexAnyDialogOpen("  Approve action?\n  › 1. Yes\n  2. No\n  Press enter to confirm or esc to go back\n") {
		t.Fatalf("codexAnyDialogOpen must detect confirmation dialog replacing input box")
	}
	if codexAnyDialogOpen(cxScreen(t, "prose-press-enter")) {
		t.Fatalf("codexAnyDialogOpen must NOT trigger on prose-press-enter.txt when input box is present")
	}
	if codexAnyDialogOpen("› Ask Codex to do anything\n\n  gpt-6.1-sol high · ~/proj\n  ← for agents · ? for shortcuts\n") {
		t.Fatalf("codexAnyDialogOpen must not trigger on idle screen")
	}
	if codexAnyDialogOpen("• Working (5s · esc to interrupt)\n") {
		t.Fatalf("codexAnyDialogOpen must not trigger on working spinner")
	}
}

func TestCodexHerdrModelIdentityParityAndSameDirFreshPanes(t *testing.T) {
	// Round 5 #9: model/models/mode/effort/command on herdr must use the exact same
	// codexFront identity path as send/interrupt so named threads do not fail with
	// spurious 409 agent_changed on model switches.
	for _, act := range []string{"send", "send_now", "interrupt", "model", "models", "mode", "effort", "command"} {
		if !codexFrontAction(act) {
			t.Fatalf("codexFrontAction(%q) = false, want true", act)
		}
	}
	for _, act := range []string{"screen", "panel", "panel_screen", "suggest"} {
		if codexFrontAction(act) {
			t.Fatalf("codexFrontAction(%q) = true, want false", act)
		}
	}

	// Round 6 #1: on herdr (not tmux), a newly started fresh Codex pane in a folder
	// that already has another live Codex thread is marked fresh='1' ONLY when every
	// other live conversation can correspond to another running interactive daemon-backed
	// Codex process (live_other <= other_daemon) AND unexplained == 0. Resuming an old
	// daemon-held thread in this TUI (unexplained > 0 and/or live_other > other_daemon)
	// MUST return fresh='0' (matching baseline).
	if !strings.Contains(codexPanesScript, "other_daemon = len([o for o in procs if o is not q and o['home'] == q['home'] and o['cwd'] == q['cwd'] and o['sub'] == '' and not o['own_fd']])") {
		t.Fatalf("codexPanesScript missing other_daemon count")
	}
	if !strings.Contains(codexPanesScript, "begun_unowned = None if begun is None else [x for x in begun if (q['home'], x) not in others]") {
		t.Fatalf("codexPanesScript missing begun_unowned exclusion of threads owned by other Codex processes")
	}
	if !strings.Contains(codexPanesScript, "live_ok = (live_other == 0) if tmux else (live_other is not None and live_other <= other_daemon)") {
		t.Fatalf("codexPanesScript missing bounded live_other check")
	}
	if !strings.Contains(codexPanesScript, "unexplained == 0 and begun_unowned is not None and len(begun_unowned) == 0 and live_ok") {
		t.Fatalf("codexPanesScript must require unexplained == 0 for fresh='1'")
	}

	// codexStillFresh (via codexPaneStillFresh) must also reject Unexplained > 0.
	panesFresh := map[string]codexPane{
		"w2:p1": {PID: 100, Start: 200, Fresh: true, Unexplained: 0},
	}
	if !codexPaneStillFresh(panesFresh, "w2:p1", 100, 200) {
		t.Fatalf("codexPaneStillFresh rejected clean fresh pane")
	}
	panesUnexp := map[string]codexPane{
		"w2:p1": {PID: 100, Start: 200, Fresh: true, Unexplained: 1},
	}
	if codexPaneStillFresh(panesUnexp, "w2:p1", 100, 200) {
		t.Fatalf("codexPaneStillFresh must reject pane with Unexplained > 0")
	}

	if _, err := exec.LookPath("python3"); err == nil {
		// Verify the exact Python freshness predicate against an in-memory SQLite
		// Codex threads table covering both the review regression scenario and
		// same-directory multi-Codex fresh sending.
		py := `
import sqlite3

TALKED = "1=1"

def eval_fresh(tmux, procs, q_idx, held, rows):
    con = sqlite3.connect(":memory:")
    con.execute("CREATE TABLE threads (id TEXT, cwd TEXT, created_at INT, updated_at INT)")
    con.executemany("INSERT INTO threads VALUES (?,?,?,?)", rows)
    q = procs[q_idx]
    tid = ''
    since = q['started'] // 1000 - 5
    touched = [r[0] for r in con.execute('SELECT id, created_at FROM threads WHERE cwd = ? AND (created_at >= ? OR updated_at >= ?) AND ' + TALKED, (q['cwd'], since, since))]
    begun = [r[0] for r in con.execute('SELECT id FROM threads WHERE cwd = ? AND created_at >= ? AND ' + TALKED, (q['cwd'], since))]
    others, others_sure = set(), set()
    for o in procs:
        if o is not q:
            others |= o['own']
            others_sure |= o['own_fd']
    if not tid and begun is not None and len(begun) == 1 and (q['home'], begun[0]) not in others:
        tid = begun[0]
    unexplained = 99 if touched is None else len([x for x in touched if x != tid and (q['home'], x) not in others and (q['home'], x) in held])
    live_other = 0
    for h, x in held:
        if h == q['home'] and x != tid and (h, x) not in others_sure:
            r = con.execute('SELECT cwd FROM threads WHERE id = ? AND ' + TALKED, (x,)).fetchone()
            if r and r[0] == q['cwd']:
                live_other += 1
    other_daemon = len([o for o in procs if o is not q and o['home'] == q['home'] and o['cwd'] == q['cwd'] and o['sub'] == '' and not o['own_fd']])
    begun_unowned = None if begun is None else [x for x in begun if (q['home'], x) not in others]
    live_ok = (live_other == 0) if tmux else (live_other is not None and live_other <= other_daemon)
    fresh = '1' if q['sub'] == '' and not q['any'] and not tid and unexplained == 0 and begun_unowned is not None and len(begun_unowned) == 0 and live_ok else '0'
    return fresh, unexplained, live_other, other_daemon

# 1. Review #1 regression case (MUST be fresh='0', matching baseline):
#    Single Codex started at t=2000s; user /resumes an older thread created at t=1000s,
#    whose log is held by app-server daemon and updated at t=2010s.
p_single = [{'home': '/h', 'cwd': '/proj', 'started': 2000000, 'sub': '', 'any': False, 'own': set(), 'own_fd': set()}]
f, unexp, lo, od = eval_fresh(False, p_single, 0, {('/h', 't-old')}, [('t-old', '/proj', 1000, 2010)])
assert f == '0' and unexp == 1 and lo == 1 and od == 0, (f, unexp, lo, od)

# 1b. Same single-Codex /resume even before updated_at advances: live_other=1 > other_daemon=0 -> fresh='0'.
f, unexp, lo, od = eval_fresh(False, p_single, 0, {('/h', 't-old')}, [('t-old', '/proj', 1000, 1500)])
assert f == '0' and lo == 1 and od == 0, (f, unexp, lo, od)

# 2. Same-dir 2nd fresh Codex on herdr (MUST be fresh='1'):
#    Existing daemon-backed Codex runs thread t-existing (created 1000, updated 1500);
#    2nd fresh Codex starts at t=2000s. Every live_other thread maps to the other running Codex
#    and unexplained == 0.
p_two = [
    {'home': '/h', 'cwd': '/proj', 'started': 1000000, 'sub': '', 'any': False, 'own': set(), 'own_fd': set()},
    {'home': '/h', 'cwd': '/proj', 'started': 2000000, 'sub': '', 'any': False, 'own': set(), 'own_fd': set()},
]
f, unexp, lo, od = eval_fresh(False, p_two, 1, {('/h', 't-existing')}, [('t-existing', '/proj', 1000, 1500)])
assert f == '1' and unexp == 0 and lo == 1 and od == 1, (f, unexp, lo, od)
# On tmux, same setup still requires live_other == 0 -> fresh='0'.
f_tmux, _, _, _ = eval_fresh(True, p_two, 1, {('/h', 't-existing')}, [('t-existing', '/proj', 1000, 1500)])
assert f_tmux == '0', f_tmux

# 3. 2nd Codex in same dir ALSO /resumes an older thread t-old -> live_other=2 > other_daemon=1
#    and unexplained=1 -> fresh='0'.
f, unexp, lo, od = eval_fresh(False, p_two, 1, {('/h', 't-existing'), ('/h', 't-old')},
                              [('t-existing', '/proj', 1000, 1500), ('t-old', '/proj', 900, 2005)])
assert f == '0' and unexp == 1 and lo == 2 and od == 1, (f, unexp, lo, od)

# 4. 1st Codex holds its own rollout fd (own_fd): live_other=0, fresh='1' for 2nd Codex,
#    but if 2nd Codex /resumes a daemon-held old thread -> live_other=1 > other_daemon=0 -> fresh='0'.
p_fd = [
    {'home': '/h', 'cwd': '/proj', 'started': 1000000, 'sub': '', 'any': False, 'own': {('/h', 't-fd')}, 'own_fd': {('/h', 't-fd')}},
    {'home': '/h', 'cwd': '/proj', 'started': 2000000, 'sub': '', 'any': False, 'own': set(), 'own_fd': set()},
]
f_ok, _, lo_ok, od_ok = eval_fresh(False, p_fd, 1, {('/h', 't-fd')}, [('t-fd', '/proj', 1000, 2005)])
assert f_ok == '1' and lo_ok == 0 and od_ok == 0, (f_ok, lo_ok, od_ok)
f_bad, _, lo_bad, od_bad = eval_fresh(False, p_fd, 1, {('/h', 't-fd'), ('/h', 't-old')},
                                      [('t-fd', '/proj', 1000, 1500), ('t-old', '/proj', 900, 1500)])
assert f_bad == '0' and lo_bad == 1 and od_bad == 0, (f_bad, lo_bad, od_bad)
`
		if out, err := exec.Command("python3", "-I", "-c", py).CombinedOutput(); err != nil {
			t.Fatalf("python3 fresh check failed: %v (%s)", err, out)
		}
	}
}
