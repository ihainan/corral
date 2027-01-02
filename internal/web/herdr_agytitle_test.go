package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
)

func TestAgyTitleBare(t *testing.T) {
	cases := []struct {
		agent, title, cwd string
		want              bool
	}{
		{"agy", "", "/home/u/AI", true},
		{"agy", "agy", "/home/u/AI", true},
		{"agy", "agy --conversation 123", "/home/u/AI", true},
		{"agy", "agy --conversation=7741b9ca-3d5d-448a-8418-1a8464f064bf --mode auto", "/home/u/AI", true},
		{"agy", "aswap run 1 --share-history -- --conversation  -i", "/home/u/AI", true},
		{"agy", "✳ agy", "/home/u/AI", true},
		{"agy", "AI", "/home/u/AI", true},
		{"agy", "Antigravity", "/home/u/AI", true},
		{"antigravity", "agy", "/home/u/AI", true},
		{"agy", "自定义标题", "/home/u/AI", false},
		{"claude", "agy", "/home/u/AI", false},
		{"codex", "AI", "/home/u/AI", false},
	}
	for _, tc := range cases {
		if got := agyTitleBare(tc.agent, tc.title, tc.cwd); got != tc.want {
			t.Errorf("agyTitleBare(%q, %q, %q) = %v, want %v", tc.agent, tc.title, tc.cwd, got, tc.want)
		}
	}
}

func TestCleanAndFilterAgyPrompts(t *testing.T) {
	raw := "<USER_REQUEST>\n/home/alice/.cache/corral/uploads/20261121-105200-954941bf.png 下面的描述文字，有两个问题：\n\n1. 每次重启显示目录名\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\nThe current local time is: 2026-11-21\n</ADDITIONAL_METADATA>"
	got := cleanAgyPrompt(raw)
	want := "下面的描述文字，有两个问题： 1. 每次重启显示目录名"
	if got != want {
		t.Fatalf("cleanAgyPrompt = %q, want %q", got, want)
	}

	for _, triv := range []string{"", "继续", "确认。", "可以！", "好的", "OK", "yes!", "1", "  "} {
		if !isTrivialAgyPrompt(triv) {
			t.Errorf("isTrivialAgyPrompt(%q) = false, want true", triv)
		}
	}
	for _, real := range []string{"排查 nginx 403", "chat mode 模型加载提速", "fix menu"} {
		if isTrivialAgyPrompt(real) {
			t.Errorf("isTrivialAgyPrompt(%q) = true, want false", real)
		}
	}

	info1 := agyPaneTitleInfo{
		Pane:         "w28:p1",
		SID:          "6490c7d4-0626-4ed8-a158-da789586d5b1",
		SummaryTitle: "Claude Code Session Continuation",
		First:        "你能读取到 claude code session 91df602d 吗",
		Recent: []string{
			"chat mode 模型加载的速度能否提升",
			"确认",
			"下面的描述文字，有两个问题",
		},
	}
	info2 := info1
	info2.Recent = append(append([]string(nil), info1.Recent...), "可以", "继续")
	if agyTitleDigest(info1) != agyTitleDigest(info2) {
		t.Fatalf("trivial follow-ups changed agyTitleDigest")
	}
	if fb := agyFallbackTitle(info2); fb != "Claude Code Session Continuation" {
		t.Fatalf("agyFallbackTitle = %q, want SummaryTitle first", fb)
	}

	// Terse follow-up "做吧" in Recent must never overwrite SummaryTitle or First.
	followUpInfo := agyPaneTitleInfo{
		Pane:         "w28:p1",
		SID:          "6490c7d4-0626-4ed8-a158-da789586d5b1",
		SummaryTitle: "",
		First:        "排查网关 502 超时",
		Recent:       []string{"做吧", "可以，做吧"},
	}
	if fb := agyFallbackTitle(followUpInfo); fb != "排查网关 502 超时" {
		t.Fatalf("agyFallbackTitle with follow-ups = %q, want First prompt", fb)
	}

	// "Antigravity CLI · <Topic>" extracts "<Topic>" as non-bare.
	if th, bare := agyTitleParts("agy", "Antigravity CLI · Fix OAuth Redirect", "/home/u/AI"); bare || th != "Fix OAuth Redirect" {
		t.Fatalf("agyTitleParts(Antigravity CLI · Topic) = (%q, %v), want (Fix OAuth Redirect, false)", th, bare)
	}
	if !agyTitleBare("agy", "Antigravity CLI", "/home/u/AI") {
		t.Fatalf("Antigravity CLI should be bare")
	}

	imgOnly := agyPaneTitleInfo{
		Pane:         "w28:p1",
		SID:          "6490c7d4-0626-4ed8-a158-da789586d5b1",
		SummaryTitle: "Image Diagnosis",
		Recent:       []string{"/home/u/.cache/corral/uploads/a.png", "继续"},
	}
	if fb := agyFallbackTitle(imgOnly); fb != "Image Diagnosis" {
		t.Fatalf("img-only agyFallbackTitle = %q, want Image Diagnosis", fb)
	}
}

func TestCleanAgyLLMTitle(t *testing.T) {
	cases := map[string]string{
		"「侧边栏小标题优化」":           "侧边栏小标题优化",
		"标题：Corral 聊天菜单修复。":    "Corral 聊天菜单修复",
		"\n\"生产 k8s 智能体上限\"\n": "生产 k8s 智能体上限",
	}
	for in, want := range cases {
		if got := cleanAgyLLMTitle(in); got != want {
			t.Errorf("cleanAgyLLMTitle(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAgyTitlerFallbackAndLLMCache(t *testing.T) {
	h := newHarness(t)
	alice := h.admin()
	me := alice.do("GET", "/api/me", nil)
	mustStatus(t, me, 200, "get me")
	var u struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(me.Body, &u); err != nil || u.ID <= 0 {
		t.Fatalf("parse /api/me: err=%v body=%s", err, me.Body)
	}

	var llmCalls atomic.Int32
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		llmCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": "「侧边栏小标题优化」"}},
			},
		})
	}))
	defer mockLLM.Close()
	h.srv.translateClient = mockLLM.Client()

	var scanMu sync.Mutex
	scanData := map[string]agyPaneTitleInfo{
		"w28:p1": {
			Pane:         "w28:p1",
			SID:          "6490c7d4-0626-4ed8-a158-da789586d5b1",
			SummaryTitle: "Claude Code Session Continuation",
			First:        "你能读取到 claude code session 吗",
			Recent:       []string{"下面的描述文字，有两个问题", "可以"},
		},
	}
	getScan := func(context.Context) (map[string]agyPaneTitleInfo, error) {
		scanMu.Lock()
		defer scanMu.Unlock()
		cp := make(map[string]agyPaneTitleInfo, len(scanData))
		for k, v := range scanData {
			cp[k] = v
		}
		return cp, nil
	}

	makeSum := func() herdrSummary {
		return herdrSummary{
			Workspaces: []herdrWorkspace{{
				ID: "w28",
				Agents: []herdrAgent{{
					PaneID:    "w28:p1",
					Agent:     "agy",
					Title:     "agy",
					BareTitle: true,
				}},
			}},
		}
	}

	// 1. With translate LLM disabled: falls back immediately to latest meaningful prompt, 0 LLM calls.
	poked := make(chan struct{}, 8)
	at1 := newAgyTitler(
		getScan,
		func(ctx context.Context, _ string, info agyPaneTitleInfo) (string, bool) {
			return h.srv.resolveAgyTitleSync(ctx, u.ID, info)
		},
		func(ctx context.Context, _ string, info agyPaneTitleInfo) (string, error) {
			return h.srv.generateAgyTitleLLM(ctx, u.ID, info)
		},
	)
	at1.setPoke(func() {
		select {
		case poked <- struct{}{}:
		default:
		}
	})
	ctx1, cancel1 := context.WithCancel(context.Background())
	done1 := make(chan struct{})
	go func() {
		at1.run(ctx1)
		close(done1)
	}()
	sum := makeSum()
	at1.track(&sum)
	select {
	case <-poked:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for fallback poke")
	}
	at1.decorate(&sum)
	if got := sum.Workspaces[0].Agents[0].ThreadTitle; got != "Claude Code Session Continuation" {
		t.Fatalf("disabled LLM fallback title = %q, want SummaryTitle", got)
	}
	if llmCalls.Load() != 0 {
		t.Fatalf("expected 0 LLM calls when disabled, got %d", llmCalls.Load())
	}
	cancel1()
	<-done1

	// 2. Enable translate LLM: generates concise Chinese title via LLM and caches in SQLite.
	r := alice.do("PUT", "/api/me/translate", map[string]any{
		"enabled":     true,
		"target_lang": "zh-CN",
		"base_url":    mockLLM.URL + "/v1",
		"model":       "deepseek-flash",
		"api_key":     "sk-test-key",
	})
	mustStatus(t, r, 200, "enable translate")

	poked2 := make(chan struct{}, 8)
	at2 := newAgyTitler(
		getScan,
		func(ctx context.Context, _ string, info agyPaneTitleInfo) (string, bool) {
			return h.srv.resolveAgyTitleSync(ctx, u.ID, info)
		},
		func(ctx context.Context, _ string, info agyPaneTitleInfo) (string, error) {
			return h.srv.generateAgyTitleLLM(ctx, u.ID, info)
		},
	)
	at2.setPoke(func() {
		select {
		case poked2 <- struct{}{}:
		default:
		}
	})
	ctx2, cancel2 := context.WithCancel(context.Background())
	done2 := make(chan struct{})
	go func() {
		at2.run(ctx2)
		close(done2)
	}()
	sum2 := makeSum()
	at2.track(&sum2)

	deadline := time.After(4 * time.Second)
	for {
		s := makeSum()
		at2.decorate(&s)
		if s.Workspaces[0].Agents[0].ThreadTitle == "侧边栏小标题优化" {
			break
		}
		select {
		case <-poked2:
		case <-deadline:
			t.Fatalf("timed out waiting for LLM title, got %q", s.Workspaces[0].Agents[0].ThreadTitle)
		}
	}
	if llmCalls.Load() != 1 {
		t.Fatalf("expected 1 LLM call, got %d", llmCalls.Load())
	}
	cancel2()
	<-done2

	// 3. Simulate Corral restart (brand new agyTitler): hits SQLite cache immediately with 0 extra LLM calls.
	poked3 := make(chan struct{}, 8)
	at3 := newAgyTitler(
		getScan,
		func(ctx context.Context, _ string, info agyPaneTitleInfo) (string, bool) {
			return h.srv.resolveAgyTitleSync(ctx, u.ID, info)
		},
		func(ctx context.Context, _ string, info agyPaneTitleInfo) (string, error) {
			return h.srv.generateAgyTitleLLM(ctx, u.ID, info)
		},
	)
	at3.setPoke(func() {
		select {
		case poked3 <- struct{}{}:
		default:
		}
	})
	ctx3, cancel3 := context.WithCancel(context.Background())
	done3 := make(chan struct{})
	go func() {
		at3.run(ctx3)
		close(done3)
	}()
	sum3 := makeSum()
	at3.track(&sum3)
	select {
	case <-poked3:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for cached restart poke")
	}
	at3.decorate(&sum3)
	if got := sum3.Workspaces[0].Agents[0].ThreadTitle; got != "侧边栏小标题优化" {
		t.Fatalf("restarted cached title = %q, want 侧边栏小标题优化", got)
	}
	if llmCalls.Load() != 1 {
		t.Fatalf("expected 0 extra LLM calls after restart cache hit, total=%d", llmCalls.Load())
	}
	cancel3()
	<-done3
}

// TestAgyTitlerSeedBySIDOnRestart verifies that when Herdr reports an agy
// session UUID on the very first snapshot after Corral restarts, track()
// immediately seeds ThreadTitle from SQLite before any SSH scan completes.
func TestAgyTitlerSeedBySIDOnRestart(t *testing.T) {
	at := newAgyTitler(
		func(ctx context.Context) (map[string]agyPaneTitleInfo, error) {
			return nil, context.DeadlineExceeded
		},
		func(ctx context.Context, _ string, info agyPaneTitleInfo) (string, bool) {
			return agyFallbackTitle(info), false
		},
		nil,
	)
	at.seedBySID = func(_ context.Context, sids []string) map[string]string {
		out := map[string]string{}
		for _, sid := range sids {
			if sid == "7741b9ca-3d5d-448a-8418-1a8464f064bf" {
				out[sid] = "执行任务4 Gateway 102"
			}
		}
		return out
	}
	sum := herdrSummary{
		Workspaces: []herdrWorkspace{{
			ID: "w33",
			Agents: []herdrAgent{{
				PaneID:    "w33:p5",
				Agent:     "agy",
				Label:     "ag-hub",
				BareTitle: true,
				Session:   "7741b9ca-3d5d-448a-8418-1a8464f064bf",
			}},
		}},
	}
	at.track(&sum)
	at.decorate(&sum)
	if got := sum.Workspaces[0].Agents[0].ThreadTitle; got != "执行任务4 Gateway 102" {
		t.Fatalf("expected immediate 0ms SQLite seed on restart, got %q", got)
	}
}

func TestHerdrAgyTitleModelHoverForBareAndCustomPanes(t *testing.T) {
	poked := make(chan struct{}, 8)
	at := newAgyTitler(
		func(ctx context.Context) (map[string]agyPaneTitleInfo, error) {
			return map[string]agyPaneTitleInfo{
				"w1:p1": {
					Pane:   "w1:p1",
					SID:    "11111111-2222-4333-8444-555555555501",
					Recent: []string{"排查后台过滤"},
					Model:  "gemini-4-neon-high",
				},
				"w1:p2": {
					Pane:   "w1:p2",
					SID:    "11111111-2222-4333-8444-555555555502",
					Recent: []string{"自定义标题窗格"},
					Model:  "gemini-4-carbon-medium",
				},
			}, nil
		},
		func(ctx context.Context, _ string, info agyPaneTitleInfo) (string, bool) {
			return agyFallbackTitle(info), false
		},
		nil,
	)
	at.setPoke(func() {
		select {
		case poked <- struct{}{}:
		default:
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		at.run(ctx)
		close(done)
	}()
	defer func() {
		cancel()
		<-done
	}()

	makeSum := func() herdrSummary {
		return herdrSummary{
			Workspaces: []herdrWorkspace{{
				ID: "w1",
				Agents: []herdrAgent{
					{PaneID: "w1:p1", Agent: "agy", Title: "agy", BareTitle: true},
					{PaneID: "w1:p2", Agent: "agy", Title: "My Custom Title", BareTitle: false},
				},
			}},
		}
	}
	sum := makeSum()
	at.track(&sum)
	select {
	case <-poked:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for agyTitler model scan")
	}
	sum2 := makeSum()
	at.decorate(&sum2)
	a1, a2 := sum2.Workspaces[0].Agents[0], sum2.Workspaces[0].Agents[1]
	if a1.Model != "gemini-4-neon-high" || a1.ThreadTitle != "排查后台过滤" {
		t.Fatalf("bare pane decorated = %+v, want model + thread title", a1)
	}
	if a2.Model != "gemini-4-carbon-medium" || a2.ThreadTitle != "" {
		t.Fatalf("custom-titled pane decorated = %+v, want model populated without overriding custom title", a2)
	}
}

func TestHerdrSeenPreserveUnreadDoneWithBg(t *testing.T) {
	r := newSeenRounds(nil, nil)
	r.changed("w1:p1", "done", "s1")
	sumDone := herdrSummary{Workspaces: []herdrWorkspace{{
		ID:     "w1",
		Agents: []herdrAgent{{PaneID: "w1:p1", Agent: "agy", Status: "done", Session: "s1"}},
	}}}
	r.number(&sumDone, false)
	toldDone := r.withSeen(sumDone)
	doneRound := toldDone.Workspaces[0].Agents[0].Round
	if doneRound <= 0 || toldDone.Workspaces[0].Agents[0].Status != "done" {
		t.Fatalf("expected unread done round, got %+v", toldDone.Workspaces[0].Agents[0])
	}

	// Pane flickers to idle while independent bg commands are still running (Bg == "", BgCmds == 2).
	sumIdleBg := herdrSummary{Workspaces: []herdrWorkspace{{
		ID:     "w1",
		Agents: []herdrAgent{{PaneID: "w1:p1", Agent: "agy", Status: "idle", Session: "s1", BgCmds: 2}},
	}}}
	r.number(&sumIdleBg, false)
	told := r.withSeen(sumIdleBg)
	r.preserveUnreadDoneWithBg(&told)
	if got := told.Workspaces[0].Agents[0]; got.Status != "done" || got.Round != doneRound {
		t.Fatalf("expected unread done preserved with independent bg cmds, got %+v", got)
	}

	// Subagent-waiting turn (Bg == "running") must NOT be forcibly flipped from idle.
	sumSubWaiting := herdrSummary{Workspaces: []herdrWorkspace{{
		ID:     "w1",
		Agents: []herdrAgent{{PaneID: "w1:p1", Agent: "agy", Status: "idle", Session: "s1", Bg: bgRunning, BgCmds: 1}},
	}}}
	toldSub := r.withSeen(sumSubWaiting)
	r.preserveUnreadDoneWithBg(&toldSub)
	if got := toldSub.Workspaces[0].Agents[0]; got.Status != "idle" {
		t.Fatalf("subagent-waiting turn must stay idle, got %+v", got)
	}

	// User opens and marks the unread done round seen -> green dot clears while bg cmds persist.
	ok, err := r.markSeen("w1:p1", doneRound, "s1")
	if err != nil || !ok {
		t.Fatalf("markSeen(%d) failed: ok=%v err=%v", doneRound, ok, err)
	}
	toldAfterSeen := r.withSeen(sumIdleBg)
	r.preserveUnreadDoneWithBg(&toldAfterSeen)
	if got := toldAfterSeen.Workspaces[0].Agents[0]; got.Status != "idle" || got.BgCmds != 2 {
		t.Fatalf("after markSeen expected status=idle with BgCmds=2 retained, got %+v", got)
	}
}

// TestHerdrSeenMarkSeenCrossRoundUnseenDoneRace covers P1-4: while an old
// round's markSeen keep() persistence is in flight, a newer unread done round
// arrives on the same pane and transitions to idle with BgCmds > 0. Completing
// the stale markSeen MUST NOT delete the newer round's unseenDone green dot.
func TestHerdrSeenMarkSeenCrossRoundUnseenDoneRace(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	r := newSeenRounds(nil, func(pane string, a store.AgentSeen) error {
		close(entered)
		<-release
		return nil
	})
	// Round 1: working -> done -> idle (with bg cmds)
	r.changed("w1:p1", herdr.StatusWorking, "s1")
	r.changed("w1:p1", herdr.StatusDone, "s1")
	sumDone1 := herdrSummary{Workspaces: []herdrWorkspace{{
		ID:     "w1",
		Agents: []herdrAgent{{PaneID: "w1:p1", Agent: "agy", Status: herdr.StatusDone, Session: "s1", Mark: "t1#1"}},
	}}}
	r.number(&sumDone1, false)
	told1 := r.withSeen(sumDone1)
	round1 := told1.Workspaces[0].Agents[0].Round

	sumIdle1 := herdrSummary{Workspaces: []herdrWorkspace{{
		ID:     "w1",
		Agents: []herdrAgent{{PaneID: "w1:p1", Agent: "agy", Status: herdr.StatusIdle, Session: "s1", Mark: "t1#2", BgCmds: 1}},
	}}}
	r.number(&sumIdle1, false)

	// Start markSeen for round 1; block inside keep().
	doneCh := make(chan bool, 1)
	go func() {
		marked, err := r.markSeen("w1:p1", round1, "s1")
		if err != nil {
			t.Errorf("markSeen unexpected err: %v", err)
		}
		doneCh <- marked
	}()
	<-entered

	// Meanwhile, pane runs a brand new turn (round 2) and finishes -> idle with bg cmds.
	r.changed("w1:p1", herdr.StatusWorking, "s1")
	r.changed("w1:p1", herdr.StatusDone, "s1")
	sumDone2 := herdrSummary{Workspaces: []herdrWorkspace{{
		ID:     "w1",
		Agents: []herdrAgent{{PaneID: "w1:p1", Agent: "agy", Status: herdr.StatusDone, Session: "s1", Mark: "t1#3"}},
	}}}
	r.number(&sumDone2, false)
	told2 := r.withSeen(sumDone2)
	round2 := told2.Workspaces[0].Agents[0].Round
	if round2 == round1 {
		t.Fatalf("expected distinct round2 (%d) != round1 (%d)", round2, round1)
	}
	sumIdle2 := herdrSummary{Workspaces: []herdrWorkspace{{
		ID:     "w1",
		Agents: []herdrAgent{{PaneID: "w1:p1", Agent: "agy", Status: herdr.StatusIdle, Session: "s1", Mark: "t1#4", BgCmds: 1}},
	}}}
	r.number(&sumIdle2, false)

	// Release stale round 1 keep() callback.
	close(release)
	if marked := <-doneCh; marked {
		t.Fatalf("stale round1 markSeen must return marked=false after round2 arrived")
	}
	// Round 2's unread green dot MUST still be intact!
	toldFinal := r.withSeen(sumIdle2)
	r.preserveUnreadDoneWithBg(&toldFinal)
	if got := toldFinal.Workspaces[0].Agents[0]; got.Status != herdr.StatusDone || got.Round != round2 {
		t.Fatalf("P1-4 failed: stale round1 markSeen erased round2 unseenDone; got=%+v want done round=%d", got, round2)
	}
}

// TestHerdrSeenReconnectPriorNoResurrectUnseenDone covers P2-6: when a watcher
// reconnects with a persisted prior seen record and its first frame reports
// StatusDone (downgraded to StatusIdle by withSeen), a subsequent StatusIdle
// frame with BgCmds > 0 MUST NOT resurrect the historical round as StatusDone.
func TestHerdrSeenReconnectPriorNoResurrectUnseenDone(t *testing.T) {
	prior := map[string]store.AgentSeen{
		"w1:p1": {Session: "s1", Mark: "t1#5", At: 1000, Unread: false, Version: 1},
	}
	r := newSeenRounds(prior, nil)
	// Frame 1 on reconnect: historical done with matching prior mark -> downgraded to idle.
	sumDone := herdrSummary{Workspaces: []herdrWorkspace{{
		ID:     "w1",
		Agents: []herdrAgent{{PaneID: "w1:p1", Agent: "agy", Status: herdr.StatusDone, Session: "s1", Mark: "t1#5", BgCmds: 2}},
	}}}
	r.number(&sumDone, false)
	told1 := r.withSeen(sumDone)
	r.preserveUnreadDoneWithBg(&told1)
	if got := told1.Workspaces[0].Agents[0]; got.Status != herdr.StatusIdle {
		t.Fatalf("frame 1 with prior seen should downgrade to idle, got %+v", got)
	}

	// Frame 2: herdr reports StatusIdle (which clears non-unread prior) while BgCmds > 0.
	sumIdle := herdrSummary{Workspaces: []herdrWorkspace{{
		ID:     "w1",
		Agents: []herdrAgent{{PaneID: "w1:p1", Agent: "agy", Status: herdr.StatusIdle, Session: "s1", Mark: "t1#6", BgCmds: 2}},
	}}}
	r.number(&sumIdle, false)
	told2 := r.withSeen(sumIdle)
	r.preserveUnreadDoneWithBg(&told2)
	if got := told2.Workspaces[0].Agents[0]; got.Status != herdr.StatusIdle {
		t.Fatalf("P2-6 failed: historical seen round resurrected as StatusDone on idle+BgCmds frame: %+v", got)
	}

	// Contrast: reconnect with a DIFFERENT terminal mark where lookedOver proves
	// new output arrived AFTER prior.At -> genuinely unread -> MUST preserve green dot.
	prior2 := map[string]store.AgentSeen{
		"w1:p2": {Session: "s2", Mark: "t1#1", At: 1000, Unread: false, Version: 1},
	}
	r2 := newSeenRounds(prior2, nil)
	sumDoneNew := herdrSummary{Workspaces: []herdrWorkspace{{
		ID:     "w1",
		Agents: []herdrAgent{{PaneID: "w1:p2", Agent: "agy", Status: herdr.StatusDone, Session: "s2", Mark: "t2#1", BgCmds: 1}},
	}}}
	r2.number(&sumDoneNew, false)
	// Before lookedOver completes, prior hides done and must NOT set unseenDone.
	toldPre := r2.withSeen(sumDoneNew)
	if toldPre.Workspaces[0].Agents[0].Status != herdr.StatusIdle {
		t.Fatalf("expected idle before lookedOver, got %+v", toldPre.Workspaces[0].Agents[0])
	}
	_, gen := r2.wantsLook()
	r2.lookedOver(map[string]int64{"w1:p2": 2000}, gen)
	toldPost := r2.withSeen(sumDoneNew)
	if toldPost.Workspaces[0].Agents[0].Status != herdr.StatusDone {
		t.Fatalf("expected genuinely newer done after lookedOver, got %+v", toldPost.Workspaces[0].Agents[0])
	}
	sumIdleNew := herdrSummary{Workspaces: []herdrWorkspace{{
		ID:     "w1",
		Agents: []herdrAgent{{PaneID: "w1:p2", Agent: "agy", Status: herdr.StatusIdle, Session: "s2", Mark: "t2#2", BgCmds: 1}},
	}}}
	r2.number(&sumIdleNew, false)
	toldPreserved := r2.withSeen(sumIdleNew)
	r2.preserveUnreadDoneWithBg(&toldPreserved)
	if got := toldPreserved.Workspaces[0].Agents[0]; got.Status != herdr.StatusDone {
		t.Fatalf("genuinely unread post-reconnect done should stay preserved with BgCmds, got %+v", got)
	}
}

// TestHerdrAgyBgWaitProbeDedupAndWithdraw covers P2-2 (shared notifiedSig prevents
// 2s duplicate alerts after transition probe) and P2-3 (clearing overrideBlocked
// emits StatusBlocked -> nextStatus withdrawal transition).
func TestHerdrAgyBgWaitProbeDedupAndWithdraw(t *testing.T) {
	wk := newWaitKindTracker()
	st := newAgyBgWaitState()
	pane := herdr.Pane{ID: "w1:p1", Agent: "agy", AgentStatus: herdr.StatusIdle}
	approveScreen := strings.Join([]string{
		"Requesting permission for: run_command",
		"Run this command?",
		"  > 1. Yes, run command",
		"    2. No",
		"↑/↓ Navigate · enter Confirm · tab Amend",
	}, "\n")
	var transitions []herdr.Transition
	notify := func(tr herdr.Transition) { transitions = append(transitions, tr) }

	// 1. Immediate transition probe detects approval -> notifies once and records sig.
	applyAgyBgWaitProbe(wk, st, pane, "ws1", herdr.StatusWorking, herdr.StatusIdle, approveScreen, notify)
	if len(transitions) != 1 || transitions[0].From != herdr.StatusWorking || transitions[0].To != herdr.StatusBlocked {
		t.Fatalf("transition probe: got %+v, want 1 working->blocked", transitions)
	}
	if !wk.hasOverrideBlocked("w1:p1") {
		t.Fatal("expected overrideBlocked set after transition probe")
	}

	// 2. P2-2: 2 seconds later periodic probe sees the same approval -> MUST NOT notify a second time.
	applyAgyBgWaitProbe(wk, st, pane, "ws1", herdr.StatusIdle, herdr.StatusIdle, approveScreen, notify)
	if len(transitions) != 1 {
		t.Fatalf("P2-2 failed: periodic probe duplicated notification for same approval sig; transitions=%+v", transitions)
	}

	// 3. P2-3: user answered approval; raw status transitions working -> idle with clean screen.
	// Transition probe MUST emit StatusBlocked -> StatusIdle withdrawal and clear overrideBlocked.
	idleScreen := strings.Join([]string{
		"Finished running tests.",
		"────────────────────────",
		"> Auto mode: Type a message",
		"────────────────────────",
	}, "\n")
	applyAgyBgWaitProbe(wk, st, pane, "ws1", herdr.StatusWorking, herdr.StatusIdle, idleScreen, notify)
	if len(transitions) != 2 || transitions[1].From != herdr.StatusBlocked || transitions[1].To != herdr.StatusIdle {
		t.Fatalf("P2-3 failed: expected StatusBlocked->StatusIdle withdrawal, got %+v", transitions)
	}
	if wk.hasOverrideBlocked("w1:p1") {
		t.Fatal("expected overrideBlocked cleared after withdrawal")
	}
	// Repeat on already-cleared state -> no extra withdrawal.
	applyAgyBgWaitProbe(wk, st, pane, "ws1", herdr.StatusIdle, herdr.StatusIdle, idleScreen, notify)
	if len(transitions) != 2 {
		t.Fatalf("unexpected extra transition after already cleared: %+v", transitions)
	}
}

func TestHerdrAgyBgWaitClassify(t *testing.T) {
	// 1. Permission prompt with trailing ActiveItemsModel background strip -> waitKindApprove.
	approveScreen := strings.Join([]string{
		"Requesting permission for: run_command",
		"Run this command?",
		"  > 1. Yes, run command",
		"    2. No",
		"↑/↓ Navigate · enter Confirm · tab Amend",
		"────────────────────────────────────────",
		"· 2 background tasks running",
	}, "\n")
	waits, kind, sig1 := classifyAgyBgWait(approveScreen)
	if !waits || kind != waitKindApprove || sig1 == "" {
		t.Fatalf("approveScreen: waits=%v kind=%q sig=%q, want true/approve/non-empty", waits, kind, sig1)
	}

	// 2. ask_question prompt -> waitKindQuestion and distinct dedup signature.
	askScreen := strings.Join([]string{
		"Question 1/2",
		"Which deploy target should we use?",
		"  > 1. Staging",
		"    2. Production",
		"↑/↓ Navigate · enter Confirm · esc Skip",
	}, "\n")
	waits2, kind2, sig2 := classifyAgyBgWait(askScreen)
	if !waits2 || kind2 != waitKindQuestion || sig2 == "" || sig2 == sig1 {
		t.Fatalf("askScreen: waits=%v kind=%q sig=%q (sig1=%q)", waits2, kind2, sig2, sig1)
	}

	// 3. Stale approval in old scrollback far above normal working output -> MUST NOT false-positive.
	var staleLines []string
	staleLines = append(staleLines, "Requesting permission for: old_command", "Run this command?", "> 1. Yes")
	for i := 0; i < 20; i++ {
		staleLines = append(staleLines, "Compiling module ...")
	}
	if w, _, _ := classifyAgyBgWait(strings.Join(staleLines, "\n")); w {
		t.Fatal("stale scrollback approval must not trigger waiting")
	}

	// 4. P2-4: Short-distance (7-line) stale scrollback where active execution
	// output already appeared right below the answered approval -> MUST NOT false-positive.
	shortScrollScreen := strings.Join([]string{
		"Requesting permission for: run_command",
		"Run this command?",
		"  > 1. Yes, run command",
		"    2. No",
		"↑/↓ Navigate · enter Confirm · tab Amend",
		"● Running (go test ./internal/web)",
		"⢿ Running command...",
		"Working...",
		"────────────────────────────────────────",
		"auto · Gemini Neon · esc to cancel",
	}, "\n")
	if w, k, _ := classifyAgyBgWait(shortScrollScreen); w {
		t.Fatalf("P2-4 failed: short-distance scrollback with active execution below prompt falsely classified as waiting (kind=%q)", k)
	}

	// 5. Normal input box visible -> MUST NOT trigger waiting.
	boxedScreen := strings.Join([]string{
		"Requesting permission for: previous_turn",
		"────────────────────────",
		"> Auto mode: Type a message",
		"────────────────────────",
		"auto · Gemini Neon",
	}, "\n")
	if w, _, _ := classifyAgyBgWait(boxedScreen); w {
		t.Fatal("visible input box must not trigger waiting")
	}

	// 6. Interactive slash picker (/model, /tasks, etc.) without strong approval
	// phrases -> MUST NOT trigger waiting.
	pickerScreen := strings.Join([]string{
		"Choose a model",
		"  Gemini 4 Neon",
		"  Gemini 4 Flash",
		"↑/↓ Navigate · Enter Select · Esc Back",
	}, "\n")
	if w, k, _ := classifyAgyBgWait(pickerScreen); w {
		t.Fatalf("pickerScreen (/model) must not trigger waiting (kind=%q)", k)
	}
	pickerNumberedScreen := strings.Join([]string{
		"Choose a model",
		"  > 1. Gemini 4 Neon",
		"    2. Gemini 4 Flash",
		"↑/↓ Navigate · Enter Select · Esc Back",
	}, "\n")
	if w, k, _ := classifyAgyBgWait(pickerNumberedScreen); w {
		t.Fatalf("pickerNumberedScreen must not trigger waiting (kind=%q)", k)
	}
}

func TestAgyTitleExtractPinnedConversation(t *testing.T) {
	const (
		u1 = "244d8c47-0168-4c70-bc2c-1d9c8c4980e7"
		u2 = "7741b9ca-3d5d-448a-8418-1a8464f064bf"
		u3 = "513a6dde-6e11-4a02-bcd9-aec56443fd09"
	)
	cases := []struct {
		title string
		want  string
	}{
		{"agy --conversation " + u1, u1},
		{"agy --conversation=" + strings.ToUpper(u2) + " --mode auto", u2},
		{"✳ agy --model gemini-4 --conversation " + u3, u3},
		{"/usr/local/bin/antigravity --conversation " + u3, u3},
		{"agy --conversation " + u1 + " -- -p", u1},
		{"aswap run 1 --share-history -- --conversation " + u1, ""},
		{"agy -p hello --conversation " + u1, ""},
		{"agy --conversation " + u1 + " --print", ""},
		{"agy --prompt=hi --conversation " + u1, ""},
		{"agy mcp --conversation " + u1, ""},
		{"agy --mode auto acp --conversation " + u1, ""},
		{"agy -- --conversation " + u1, ""},
		{"debugging agy --conversation " + u1, ""},
		{"agy --conversation not-a-uuid", ""},
		{"agy", ""},
		{"", ""},
	}
	for _, tc := range cases {
		if got := extractPinnedAgyConversationFromTitle(tc.title); got != tc.want {
			t.Errorf("extractPinnedAgyConversationFromTitle(%q) = %q, want %q", tc.title, got, tc.want)
		}
	}
}

// TestHerdrAgyPinnedConversationNoPhantomExit reproduces Bug 2 production cases:
//   - Pane w5Q:p1 ("agy --conversation 244d8c47-...") briefly reports subagent
//     37b2eeaa's .lock FD session then reverts.
//   - Pane w1C:p1 ("agy --conversation 513a6dde-...") briefly reports child
//     codex-review session 01a2a366-... then reverts.
//
// Both agentSession() / summarize() and decorateExitsWithServer() must keep the
// live pane stably bound to its pinned --conversation UUID and emit ZERO
// phantom herdr:inferred exited records.
func TestHerdrAgyPinnedConversationNoPhantomExit(t *testing.T) {
	const (
		pinnedW5Q  = "244d8c47-0168-4c70-bc2c-1d9c8c4980e7"
		subagentID = "37b2eeaa-9999-4888-8777-666666666666"
		pinnedW1C  = "513a6dde-6e11-4a02-bcd9-aec56443fd09"
		codexRevID = "01a2a366-b9ef-7ae1-b796-bc4209d371f7"
	)

	// 1. summarize() / agentSession() overrides polluted child sessions with pinned UUID.
	snap := &herdr.Snapshot{
		ServerID: "srv-agy-pin",
		Workspaces: []herdr.Workspace{
			{ID: "w5Q", Label: "Model Hub Dev", Number: 1},
			{ID: "w1C", Label: "Better AGY", Number: 2},
		},
		Panes: []herdr.Pane{
			{
				ID: "w5Q:p1", WorkspaceID: "w5Q", TerminalID: "term-w5q",
				Agent: "agy", AgentStatus: herdr.StatusWorking,
				Title:        "agy --conversation " + pinnedW5Q,
				AgentSession: &herdr.AgentSessionInfo{Value: subagentID, Source: "herdr:agy", Agent: "agy"},
			},
			{
				ID: "w1C:p1", WorkspaceID: "w1C", TerminalID: "term-w1c",
				Agent: "agy", AgentStatus: herdr.StatusWorking,
				Title:        "agy --conversation " + pinnedW1C,
				AgentSession: &herdr.AgentSessionInfo{Value: codexRevID, Source: "herdr:codex", Agent: "codex"},
			},
		},
	}
	sum := summarize("default", snap, &agentTimes{at: map[string]agentTime{}}, false, true)
	if got := sum.Workspaces[0].Agents[0].Session; got != pinnedW5Q {
		t.Fatalf("summarize w5Q:p1 session = %q, want pinned %q", got, pinnedW5Q)
	}
	if got := sum.Workspaces[1].Agents[0].Session; got != pinnedW1C {
		t.Fatalf("summarize w1C:p1 session = %q, want pinned %q", got, pinnedW1C)
	}

	// 2. decorateExitsWithServer() with NO /proc PID cached must still normalize
	// a.Session to the pinned UUID and produce ZERO phantom exited records across
	// repeated child session blips and reversions.
	h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
	me := h.admin()
	uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
	hid := mustCreateTestHost(t, me, "agy-pin-host", "10.20.99.1")
	sessID := "herdr-agy-pinned-repro"
	h.srv.herdrSocks.setExitScope(sessID, uid, hid, "srv-agy-pin", "default")

	makeSnap := func(sessW5Q, sessW1C string) herdrSummary {
		return herdrSummary{
			serverLifecycle: "srv-agy-pin",
			Workspaces: []herdrWorkspace{
				{
					ID: "w5Q", Label: "Model Hub Dev", Number: 1,
					Agents: []herdrAgent{{
						PaneID: "w5Q:p1", TerminalID: "term-w5q", Agent: "agy",
						Status: herdr.StatusWorking, Title: "agy --conversation " + pinnedW5Q,
						Session: sessW5Q,
					}},
				},
				{
					ID: "w1C", Label: "Better AGY", Number: 2,
					Agents: []herdrAgent{{
						PaneID: "w1C:p1", TerminalID: "term-w1c", Agent: "agy",
						Status: herdr.StatusWorking, Title: "agy --conversation " + pinnedW1C,
						Session: sessW1C,
					}},
				},
			},
		}
	}

	s1 := makeSnap(pinnedW5Q, pinnedW1C)
	h.srv.herdrSocks.decorateExitsWithServer(h.srv, sessID, &s1)
	instW5Q := s1.Workspaces[0].Agents[0].InstanceID
	instW1C := s1.Workspaces[1].Agents[0].InstanceID

	// Blip both panes to child sessions, then revert back twice.
	for _, pair := range [][2]string{
		{subagentID, codexRevID},
		{pinnedW5Q, pinnedW1C},
		{subagentID, codexRevID},
		{pinnedW5Q, pinnedW1C},
	} {
		sn := makeSnap(pair[0], pair[1])
		h.srv.herdrSocks.decorateExitsWithServer(h.srv, sessID, &sn)
		if len(sn.Workspaces[0].Agents) != 1 || sn.Workspaces[0].Agents[0].Exited {
			t.Fatalf("w5Q:p1 produced unexpected exited agent after blip %q: %+v", pair[0], sn.Workspaces[0].Agents)
		}
		if len(sn.Workspaces[1].Agents) != 1 || sn.Workspaces[1].Agents[0].Exited {
			t.Fatalf("w1C:p1 produced unexpected exited agent after blip %q: %+v", pair[1], sn.Workspaces[1].Agents)
		}
		if sn.Workspaces[0].Agents[0].Session != pinnedW5Q || sn.Workspaces[0].Agents[0].InstanceID != instW5Q {
			t.Fatalf("w5Q:p1 session/instance drifted: got (%q, %q), want (%q, %q)",
				sn.Workspaces[0].Agents[0].Session, sn.Workspaces[0].Agents[0].InstanceID, pinnedW5Q, instW5Q)
		}
		if sn.Workspaces[1].Agents[0].Session != pinnedW1C || sn.Workspaces[1].Agents[0].InstanceID != instW1C {
			t.Fatalf("w1C:p1 session/instance drifted: got (%q, %q), want (%q, %q)",
				sn.Workspaces[1].Agents[0].Session, sn.Workspaces[1].Agents[0].InstanceID, pinnedW1C, instW1C)
		}
	}

	h.srv.herdrSocks.mu.Lock()
	exCount := len(h.srv.herdrSocks.exitTrack[sessID].exited)
	h.srv.herdrSocks.mu.Unlock()
	if exCount != 0 {
		t.Fatalf("expected 0 exited records in tracker, got %d", exCount)
	}
	if recs := h.srv.exitedAgents.listForOwner(context.Background(), uid); len(recs) != 0 {
		t.Fatalf("expected 0 persisted exited_agents rows, got %+v", recs)
	}
}

// TestExitedAgentsAgyBareProcFromTitler verifies that for a bare agy pane
// ("agy" without --conversation in its title) when s.peers has no cached PID,
// agyTitler's /proc (pid, start) keeps the live process identity stable across
// transient child subagent / codex-review session blips, while still detecting
// a genuine process replacement and never leaking agy PIDs onto non-agy panes.
func TestExitedAgentsAgyBareProcFromTitler(t *testing.T) {
	const (
		parentSID  = "244d8c47-0168-4c70-bc2c-1d9c8c4980e7"
		subagentID = "37b2eeaa-9999-4888-8777-666666666666"
		newRunSID  = "88888888-1111-4222-8333-444444444444"
	)

	// 1. parseAgyTitles parses optional pid/start backward-compatibly.
	parsed := parseAgyTitles([]byte(`[
		{"pane":"w5Q:p1","sid":"244d8c47-0168-4c70-bc2c-1d9c8c4980e7","pid":313942,"start":987654,"summary_title":"Hub"},
		{"pane":"w5Q:p2","sid":"513a6dde-6e11-4a02-bcd9-aec56443fd09","summary_title":"Legacy"}
	]`))
	if parsed["w5Q:p1"].PID != 313942 || parsed["w5Q:p1"].Start != 987654 {
		t.Fatalf("parseAgyTitles pid/start = (%d, %d), want (313942, 987654)", parsed["w5Q:p1"].PID, parsed["w5Q:p1"].Start)
	}
	if parsed["w5Q:p2"].PID != 0 || parsed["w5Q:p2"].Start != 0 {
		t.Fatalf("parseAgyTitles legacy pid/start = (%d, %d), want (0, 0)", parsed["w5Q:p2"].PID, parsed["w5Q:p2"].Start)
	}

	// 2. Wire agyTitler into herdrSockets with empty s.peers and verify bare agy
	//    session blips produce zero phantom exits when PID+Start stay unchanged.
	h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
	me := h.admin()
	uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
	hid := mustCreateTestHost(t, me, "agy-bare-host", "10.20.99.2")
	sessID := "herdr-agy-bare-proc"
	h.srv.herdrSocks.setExitScope(sessID, uid, hid, "srv-agy-bare", "default")

	at := newAgyTitler(nil, nil, nil)
	at.mu.Lock()
	at.procs["w5Q:p1"] = herdrPaneProcInfo{pid: 313942, start: 987654, termID: "term-bare"}
	at.mu.Unlock()
	h.srv.herdrSocks.setAgyTitles(sessID, at)

	makeBare := func(agent, sid string) herdrSummary {
		return herdrSummary{
			serverLifecycle: "srv-agy-bare",
			Workspaces: []herdrWorkspace{{
				ID: "w5Q", Label: "Bare AGY", Number: 1,
				Agents: []herdrAgent{{
					PaneID: "w5Q:p1", TerminalID: "term-bare", Agent: agent,
					Status: herdr.StatusWorking, Title: agent, BareTitle: true,
					Session: sid,
				}},
			}},
		}
	}

	s1 := makeBare("agy", parentSID)
	h.srv.herdrSocks.decorateExitsWithServer(h.srv, sessID, &s1)
	inst1 := s1.Workspaces[0].Agents[0].InstanceID

	// Subagent session blip under same (pid=313942, start=987654): no exit!
	s2 := makeBare("agy", subagentID)
	h.srv.herdrSocks.decorateExitsWithServer(h.srv, sessID, &s2)
	if len(s2.Workspaces[0].Agents) != 1 || s2.Workspaces[0].Agents[0].Exited || s2.Workspaces[0].Agents[0].InstanceID != inst1 {
		t.Fatalf("bare agy blip caused false exit or ID drift: %+v (want inst=%q)", s2.Workspaces[0].Agents, inst1)
	}

	// Revert back to parentSID: still same process, 0 exits!
	s3 := makeBare("agy", parentSID)
	h.srv.herdrSocks.decorateExitsWithServer(h.srv, sessID, &s3)
	if len(s3.Workspaces[0].Agents) != 1 || s3.Workspaces[0].Agents[0].Exited || s3.Workspaces[0].Agents[0].InstanceID != inst1 {
		t.Fatalf("bare agy revert caused false exit or ID drift: %+v (want inst=%q)", s3.Workspaces[0].Agents, inst1)
	}

	// Genuine new agy process (different PID+Start): previous run transitions cleanly to exited.
	at.mu.Lock()
	at.procs["w5Q:p1"] = herdrPaneProcInfo{pid: 400001, start: 999999, termID: "term-bare"}
	at.mu.Unlock()
	s4 := makeBare("agy", newRunSID)
	h.srv.herdrSocks.decorateExitsWithServer(h.srv, sessID, &s4)
	h.srv.herdrSocks.mu.Lock()
	exCount := len(h.srv.herdrSocks.exitTrack[sessID].exited)
	h.srv.herdrSocks.mu.Unlock()
	if exCount != 1 {
		t.Fatalf("expected 1 exited record after genuine PID replacement, got %d", exCount)
	}
	if recs := h.srv.exitedAgents.listForOwner(context.Background(), uid); len(recs) != 1 || recs[0].ProcPID != 313942 {
		t.Fatalf("expected 1 persisted exited_agents row for PID 313942, got %+v", recs)
	}

	// Verify agyTitler proc fallback is NEVER applied to a non-agy agent on the same pane.
	sessClaude := "herdr-non-agy-isolation"
	h.srv.herdrSocks.setExitScope(sessClaude, uid, hid, "srv-non-agy", "default")
	h.srv.herdrSocks.setAgyTitles(sessClaude, at)
	sc1 := makeBare("claude", parentSID)
	h.srv.herdrSocks.decorateExitsWithServer(h.srv, sessClaude, &sc1)
	h.srv.herdrSocks.mu.Lock()
	actClaude := h.srv.herdrSocks.exitTrack[sessClaude].active["term:term-bare"]
	h.srv.herdrSocks.mu.Unlock()
	if actClaude == nil || actClaude.procPID != 0 {
		t.Fatalf("non-agy pane must not inherit agyTitler PID; got %+v", actClaude)
	}
}

// TestAgyTitleStaleScanDiscardedAcrossRestartSameTerm verifies P1-4:
// when an in-flight agyTitler scan for process A in pane p (term_1) is running
// while process A exits to shell and process B starts in the SAME pane/terminal
// (term_1 unchanged), the stale scan result for process A MUST be discarded so
// A's (PID, Start, Model) never pollutes process B.
func TestAgyTitleStaleScanDiscardedAcrossRestartSameTerm(t *testing.T) {
	scan1Started := make(chan struct{})
	releaseScan1 := make(chan struct{})
	scan2Done := make(chan struct{})
	var scanCalls atomic.Int32

	at := newAgyTitler(
		func(ctx context.Context) (map[string]agyPaneTitleInfo, error) {
			n := scanCalls.Add(1)
			if n == 1 {
				close(scan1Started)
				<-releaseScan1
				return map[string]agyPaneTitleInfo{
					"w5Q:p1": {
						Pane:         "w5Q:p1",
						SID:          "11111111-1111-4111-8111-111111111111",
						PID:          10001,
						Start:        50001,
						SummaryTitle: "Stale Title A",
						Model:        "stale-model-A",
					},
				}, nil
			}
			defer func() {
				if n == 2 {
					close(scan2Done)
				}
			}()
			return map[string]agyPaneTitleInfo{
				"w5Q:p1": {
					Pane:         "w5Q:p1",
					SID:          "22222222-2222-4222-8222-222222222222",
					PID:          20002,
					Start:        60002,
					SummaryTitle: "Fresh Title B",
					Model:        "fresh-model-B",
				},
			}, nil
		},
		func(_ context.Context, _ string, info agyPaneTitleInfo) (string, bool) {
			return agyFallbackTitle(info), false
		},
		nil,
	)
	at.every = time.Hour

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		at.run(ctx)
		close(done)
	}()
	defer func() {
		cancel()
		<-done
	}()

	makeLive := func(sid string) herdrSummary {
		return herdrSummary{
			Workspaces: []herdrWorkspace{{
				ID: "w5Q",
				Agents: []herdrAgent{{
					PaneID:     "w5Q:p1",
					TerminalID: "term_1",
					Agent:      "agy",
					Title:      "agy",
					BareTitle:  true,
					Session:    sid,
				}},
			}},
		}
	}
	emptyShell := herdrSummary{
		Workspaces: []herdrWorkspace{{ID: "w5Q"}},
	}

	// 1. Track process A on w5Q:p1 (term_1) and wait until scan #1 is in flight.
	sA := makeLive("11111111-1111-4111-8111-111111111111")
	at.track(&sA)
	select {
	case <-scan1Started:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for scan #1 to start")
	}

	// 2. While scan #1 is blocked: process A exits to shell, then process B starts
	//    in the exact SAME pane and terminal_id ("term_1").
	at.track(&emptyShell)
	sB := makeLive("22222222-2222-4222-8222-222222222222")
	at.track(&sB)

	// 3. Release stale scan #1: its (PID 10001, Start 50001, stale-model-A, Stale Title A) MUST be discarded.
	close(releaseScan1)

	// Wait briefly for scan #1 post-processing (before scan #2's 2s soon throttle fires).
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if procs := at.snapshotProcs(); len(procs) > 0 && procs["w5Q:p1"].pid == 10001 {
			t.Fatalf("stale process A PID 10001 leaked into process B: %+v", procs)
		}
		at.mu.Lock()
		m := at.models["w5Q:p1"]
		at.mu.Unlock()
		if m == "stale-model-A" {
			t.Fatalf("stale process A model leaked into process B: %q", m)
		}
		if title := at.titleOf("w5Q:p1"); title == "Stale Title A" {
			t.Fatalf("stale process A title leaked into process B: %q", title)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// 4. Scan #2 completes for process B and populates fresh (PID 20002, Start 60002, fresh-model-B, Fresh Title B).
	select {
	case <-scan2Done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for scan #2 for process B")
	}
	// Give run() a moment to store scan #2 results under lock.
	var gotProc herdrPaneProcInfo
	var gotModel, gotTitle string
	deadline2 := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline2) {
		procs := at.snapshotProcs()
		at.mu.Lock()
		gotModel = at.models["w5Q:p1"]
		at.mu.Unlock()
		gotTitle = at.titleOf("w5Q:p1")
		if p, ok := procs["w5Q:p1"]; ok && p.pid == 20002 && gotModel == "fresh-model-B" && gotTitle == "Fresh Title B" {
			gotProc = p
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if gotProc.pid != 20002 || gotProc.start != 60002 || gotProc.termID != "term_1" || gotModel != "fresh-model-B" || gotTitle != "Fresh Title B" {
		t.Fatalf("process B scan #2 state = (proc=%+v, model=%q, title=%q), want PID=20002 Start=60002 term_1 fresh-model-B 'Fresh Title B'", gotProc, gotModel, gotTitle)
	}
}

// TestAgyTitleDirectSessionSwapWithoutShellSnapshot verifies the remaining P1-4
// race: process A (SID_A) exits and process B (SID_B) starts directly in the
// same pane/term_1 WITHOUT an intermediate shell snapshot being observed.
// Both an in-flight agyTitler scan for SID_A and a cached SID_A proc entry in
// decorateExitsWithServer MUST NOT poison SID_B with process A's PID/model/title.
func TestAgyTitleDirectSessionSwapWithoutShellSnapshot(t *testing.T) {
	const (
		sidA = "11111111-1111-4111-8111-111111111111"
		sidB = "22222222-2222-4222-8222-222222222222"
	)

	// Part 1: Direct SID_A -> SID_B swap in track() while scan #1 for SID_A is in flight.
	scan1Started := make(chan struct{})
	releaseScan1 := make(chan struct{})
	scan2Done := make(chan struct{})
	var scanCalls atomic.Int32

	at := newAgyTitler(
		func(ctx context.Context) (map[string]agyPaneTitleInfo, error) {
			n := scanCalls.Add(1)
			if n == 1 {
				close(scan1Started)
				<-releaseScan1
				return map[string]agyPaneTitleInfo{
					"w5Q:p1": {
						Pane:         "w5Q:p1",
						SID:          sidA,
						PID:          10001,
						Start:        50001,
						SummaryTitle: "Stale Title A",
						Model:        "stale-model-A",
					},
				}, nil
			}
			defer func() {
				if n == 2 {
					close(scan2Done)
				}
			}()
			return map[string]agyPaneTitleInfo{
				"w5Q:p1": {
					Pane:         "w5Q:p1",
					SID:          sidB,
					PID:          20002,
					Start:        60002,
					SummaryTitle: "Fresh Title B",
					Model:        "fresh-model-B",
				},
			}, nil
		},
		func(_ context.Context, _ string, info agyPaneTitleInfo) (string, bool) {
			return agyFallbackTitle(info), false
		},
		nil,
	)
	at.every = time.Hour

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		at.run(ctx)
		close(done)
	}()
	defer func() {
		cancel()
		<-done
	}()

	makeLive := func(sid string) herdrSummary {
		return herdrSummary{
			serverLifecycle: "srv-direct-swap",
			Workspaces: []herdrWorkspace{{
				ID: "w5Q",
				Agents: []herdrAgent{{
					PaneID:     "w5Q:p1",
					TerminalID: "term_1",
					Agent:      "agy",
					Title:      "agy",
					BareTitle:  true,
					Session:    sid,
				}},
			}},
		}
	}

	sA := makeLive(sidA)
	at.track(&sA)
	select {
	case <-scan1Started:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for scan #1 to start")
	}

	// Direct SID_A -> SID_B swap in the same pane/term_1 with NO shell snapshot in between.
	sB := makeLive(sidB)
	at.track(&sB)
	close(releaseScan1)

	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if procs := at.snapshotProcs(); len(procs) > 0 && procs["w5Q:p1"].pid == 10001 {
			t.Fatalf("direct swap leaked stale PID 10001 into SID_B: %+v", procs)
		}
		at.mu.Lock()
		m := at.models["w5Q:p1"]
		at.mu.Unlock()
		if m == "stale-model-A" {
			t.Fatalf("direct swap leaked stale model into SID_B: %q", m)
		}
		if title := at.titleOf("w5Q:p1"); title == "Stale Title A" {
			t.Fatalf("direct swap leaked stale title into SID_B: %q", title)
		}
		time.Sleep(10 * time.Millisecond)
	}

	select {
	case <-scan2Done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for scan #2 for SID_B")
	}
	var gotProc herdrPaneProcInfo
	var gotModel, gotTitle string
	deadline2 := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline2) {
		procs := at.snapshotProcs()
		at.mu.Lock()
		gotModel = at.models["w5Q:p1"]
		at.mu.Unlock()
		gotTitle = at.titleOf("w5Q:p1")
		if p, ok := procs["w5Q:p1"]; ok && p.pid == 20002 && gotModel == "fresh-model-B" && gotTitle == "Fresh Title B" {
			gotProc = p
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if gotProc.pid != 20002 || gotProc.start != 60002 || gotProc.sid != sidB || gotModel != "fresh-model-B" || gotTitle != "Fresh Title B" {
		t.Fatalf("direct swap scan #2 state = (proc=%+v, model=%q, title=%q)", gotProc, gotModel, gotTitle)
	}

	// Part 2: In decorateExitsWithServer:
	//   (a) When a live AGY pane explicitly pins --conversation sidB in its title,
	//       a stale cached SID_A proc entry MUST NOT bind to SID_B.
	//   (b) When a live bare AGY pane ("agy" without --conversation) has a drifted
	//       herdr-guessed Session (sidB) while /proc agyPaneProcs reports authoritative
	//       pi.sid == sidA on that exact pane/term_1, decorateExitsWithServer pins
	//       a.Session = sidA and preserves (pid=10001, start=50001) so InstanceID never drops!
	h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
	me := h.admin()
	uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
	hid := mustCreateTestHost(t, me, "agy-swap-host", "10.20.99.3")
	sessID := "herdr-agy-direct-swap"
	h.srv.herdrSocks.setExitScope(sessID, uid, hid, "srv-direct-swap", "default")

	atCached := newAgyTitler(nil, nil, nil)
	atCached.mu.Lock()
	atCached.procs["w5Q:p1"] = herdrPaneProcInfo{pid: 10001, start: 50001, termID: "term_1", sid: sidA}
	atCached.mu.Unlock()
	h.srv.herdrSocks.setAgyTitles(sessID, atCached)

	sPinnedB := makeLive(sidB)
	sPinnedB.Workspaces[0].Agents[0].Title = "agy --conversation " + sidB
	sPinnedB.Workspaces[0].Agents[0].BareTitle = false
	h.srv.herdrSocks.decorateExitsWithServer(h.srv, sessID, &sPinnedB)
	h.srv.herdrSocks.mu.Lock()
	actPinnedB := h.srv.herdrSocks.exitTrack[sessID].active["term:term_1"]
	h.srv.herdrSocks.mu.Unlock()
	if actPinnedB == nil || actPinnedB.procPID != 0 || sPinnedB.Workspaces[0].Agents[0].Session != sidB {
		t.Fatalf("pinned --conversation SID_B must not bind stale SID_A proc entry; got act=%+v session=%q", actPinnedB, sPinnedB.Workspaces[0].Agents[0].Session)
	}

	sessBare := "herdr-agy-bare-proc-pin"
	h.srv.herdrSocks.setExitScope(sessBare, uid, hid, "srv-bare-pin", "default")
	h.srv.herdrSocks.setAgyTitles(sessBare, atCached)
	sBareDrifted := makeLive(sidB)
	h.srv.herdrSocks.decorateExitsWithServer(h.srv, sessBare, &sBareDrifted)
	h.srv.herdrSocks.mu.Lock()
	actBare := h.srv.herdrSocks.exitTrack[sessBare].active["term:term_1"]
	h.srv.herdrSocks.mu.Unlock()
	if actBare == nil || actBare.procPID != 10001 || actBare.procStart != 50001 || sBareDrifted.Workspaces[0].Agents[0].Session != sidA || sBareDrifted.Workspaces[0].Agents[0].InstanceID == "" {
		t.Fatalf("bare agy pane must pin authoritative /proc sidA and keep (10001, 50001); got act=%+v ag=%+v", actBare, sBareDrifted.Workspaces[0].Agents[0])
	}
}

func TestHerdrAgySessionGuardExclusivityAndSubagentFilter(t *testing.T) {
	const (
		parentA  = "11111111-1111-4111-8111-111111111111"
		subSID   = "22222222-2222-4222-8222-222222222222"
		emptySID = "33333333-3333-4333-8333-333333333333"
		codexSID = "44444444-4444-4444-8444-444444444444"
	)

	// 1. Cross-agent session guard in herdrSessionOK.
	if herdrSessionOK("agy", "herdr:codex", "codex", codexSID) {
		t.Fatal("herdrSessionOK must reject codex session on agy pane")
	}
	if herdrSessionOK("agy", "herdr:codex", "", codexSID) {
		t.Fatal("herdrSessionOK must reject herdr:codex source on agy pane even when agent is empty")
	}
	if herdrSessionOK("claude", "herdr:devin", "devin", "cuddly-dime") {
		t.Fatal("herdrSessionOK must reject devin session on claude pane")
	}
	if !herdrSessionOK("agy", "herdr:antigravity_cli", "antigravity_cli", parentA) {
		t.Fatal("herdrSessionOK must accept matching antigravity_cli session on agy pane")
	}
	if !herdrSessionOK("agy", "", "", parentA) {
		t.Fatal("herdrSessionOK must accept agy session with empty source/agent")
	}

	// 2. Cross-pane AGY SID exclusivity & subagent SID exclusion in decorateExitsWithServer.
	h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
	me := h.admin()
	uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
	hid := mustCreateTestHost(t, me, "agy-excl-host", "10.20.99.4")
	sessID := "herdr-agy-excl"
	h.srv.herdrSocks.setExitScope(sessID, uid, hid, "srv-excl", "default")

	at := newAgyTitler(nil, nil, nil)
	at.mu.Lock()
	at.procs["w1:p1"] = herdrPaneProcInfo{pid: 20001, start: 70001, termID: "term_a", sid: parentA}
	at.subagentSIDs[subSID] = true
	at.mu.Unlock()
	h.srv.herdrSocks.setAgyTitles(sessID, at)

	sum := herdrSummary{
		serverLifecycle: "srv-excl",
		Workspaces: []herdrWorkspace{{
			ID: "w1", Label: "AI", Number: 1,
			Agents: []herdrAgent{
				// Pane A: herdr guessed subSID, /proc pins parentA!
				{PaneID: "w1:p1", TerminalID: "term_a", Agent: "agy", Title: "agy", BareTitle: true, Status: herdr.StatusDone, Session: subSID},
				// Pane B: bare, no /proc, herdr guessed parentA (owned by Pane A) -> cleared!
				{PaneID: "w1:p2", TerminalID: "term_b", Agent: "agy", Title: "agy", BareTitle: true, Status: herdr.StatusDone, Session: parentA},
				// Pane C: bare, no /proc, herdr guessed subSID (known subagent) -> cleared!
				{PaneID: "w1:p3", TerminalID: "term_c", Agent: "agy", Title: "agy", BareTitle: true, Status: herdr.StatusDone, Session: subSID},
			},
		}},
	}
	h.srv.herdrSocks.decorateExitsWithServer(h.srv, sessID, &sum)
	ags := sum.Workspaces[0].Agents
	if ags[0].Session != parentA || ags[0].InstanceID == "" {
		t.Fatalf("pane A should pin parentA with stable InstanceID, got %+v", ags[0])
	}
	if ags[1].Session != "" {
		t.Fatalf("pane B must not impersonate pane A's parentA, got session=%q", ags[1].Session)
	}
	if ags[2].Session != "" {
		t.Fatalf("pane C must not adopt confirmed subagent SID, got session=%q", ags[2].Session)
	}

	// 3. observedTitlesScript detects subagent transcripts while never blacklisting 0-byte transcripts.
	tmpBase := t.TempDir()
	mkTranscript := func(sid, content string) {
		dir := filepath.Join(tmpBase, "brain", sid, ".system_generated", "logs")
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "transcript.jsonl"), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	mkTranscript(parentA, `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","content":"<USER_REQUEST>\nFix inbox zombie cards\n</USER_REQUEST>"}`+"\n")
	mkTranscript(subSID, `{"step_index":0,"source":"SYSTEM","type":"SYSTEM_MESSAGE","content":"[Message] subagent prompt"}`+"\n"+`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","content":"working"}`+"\n")
	mkTranscript(emptySID, "")

	pyTest := `
import json, os, sys
os.environ['ANTIGRAVITY_CLI_HOME'] = sys.argv[1]
sys.argv = ['script', json.dumps([sys.argv[2], sys.argv[3], sys.argv[4]]), json.dumps([])]
` + observedTitlesScript
	out, err := exec.Command("python3", "-I", "-c", pyTest, tmpBase, parentA, subSID, emptySID).CombinedOutput()
	if err != nil {
		t.Fatalf("observedTitlesScript failed: %v\n%s", err, out)
	}
	titles := parseObservedTitlesBatch(out)
	subs := parseObservedAgySubagentsBatch(out)
	if titles[parentA] != "Fix inbox zombie cards" {
		t.Fatalf("expected user title for parentA, got %q (raw=%s)", titles[parentA], out)
	}
	if !subs[subSID] || titles[subSID] != "" {
		t.Fatalf("expected subSID flagged as subagent with empty title, got subs=%v titles=%v (raw=%s)", subs, titles, out)
	}
	if subs[emptySID] {
		t.Fatalf("brand-new 0-byte transcript must NOT be flagged as subagent, got subs=%v", subs)
	}
}
