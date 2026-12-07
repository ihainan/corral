package web

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/term"
)

func readRecentTestFixture(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fixture %s: %v", path, err)
	}
	return string(b)
}

func herdrRecentTestEnv(t *testing.T) (*harness, *fakeHerdr, *term.Session) {
	t.Helper()
	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	_, id := herdrReplyEnv(t, h, admin, hd)
	sess, err := h.srv.terms.Get(1, id)
	if err != nil {
		t.Fatalf("get session %s: %v", id, err)
	}
	return h, hd, sess
}

const agyAskingSample = `
Requesting permission for:
  touch approved-by-agy.txt

> 1. Yes, run command
  2. No

↑/↓ Navigate · enter Confirm
`

func TestDevinWaitsRecentBlank(t *testing.T) {
	devinIdle := readRecentTestFixture(t, "testdata/devin-idle-3000.16.ansi")
	devinApproval := readRecentTestFixture(t, "testdata/devin-approval-3000.16.11.txt")
	h, hd, sess := herdrRecentTestEnv(t)
	ctx := context.Background()

	newState := func() *convoState {
		return &convoState{
			bind: &convoBind{Agent: "devin", Pane: "w1:p1", PID: 101, Start: 202, Session: "cuddly-dime"},
		}
	}

	t.Run("recent_blank_idle", func(t *testing.T) {
		hd.setRecent("")
		hd.setScreen(devinIdle)
		st := newState()
		waits, _ := h.srv.devinWaits(ctx, sess, st)
		if waits {
			t.Fatalf("expected idle Devin not to wait, got waits=true")
		}
		if !st.dvIdle {
			t.Fatalf("expected idle Devin to be detected as idle via visible fallback (dvIdle=false)")
		}
	})

	t.Run("recent_blank_approval", func(t *testing.T) {
		hd.setRecent("")
		hd.setScreen(devinApproval)
		st := newState()
		waits, _ := h.srv.devinWaits(ctx, sess, st)
		if !waits {
			t.Fatalf("expected Devin approval menu to report waits=true when recent is blank")
		}
		if st.dvIdle {
			t.Fatalf("expected approval menu not to be idle")
		}
	})

	t.Run("recent_nonempty_used", func(t *testing.T) {
		// Scrolled-up viewport shows idle, while live recent tail shows approval.
		hd.setScreen(devinIdle)
		hd.setRecent(devinApproval)
		st := newState()
		waits, _ := h.srv.devinWaits(ctx, sess, st)
		if !waits {
			t.Fatalf("expected non-empty recent approval tail to be used over visible idle screen")
		}
	})
}

func TestProbeDevinScreenRecentBlank(t *testing.T) {
	devinIdle := readRecentTestFixture(t, "testdata/devin-idle-3000.16.ansi")
	devinApproval := readRecentTestFixture(t, "testdata/devin-approval-3000.16.11.txt")
	h, hd, sess := herdrRecentTestEnv(t)
	ctx := context.Background()

	t.Run("recent_blank_idle", func(t *testing.T) {
		hd.setRecent("")
		hd.setScreen(devinIdle)
		parsed, raw, ok := h.srv.probeDevinScreen(ctx, sess, "w1:p1")
		if !ok {
			t.Fatalf("probeDevinScreen failed")
		}
		if parsed.State != convo.DevinStateIdle {
			t.Fatalf("expected DevinStateIdle, got %v (raw=%q)", parsed.State, raw)
		}
		if !strings.Contains(raw, "Ask Devin") {
			t.Fatalf("expected visible Devin idle screen, got %q", raw)
		}
	})

	t.Run("recent_blank_approval", func(t *testing.T) {
		hd.setRecent("")
		hd.setScreen(devinApproval)
		parsed, raw, ok := h.srv.probeDevinScreen(ctx, sess, "w1:p1")
		if !ok {
			t.Fatalf("probeDevinScreen failed")
		}
		if parsed.State != convo.DevinStateApproval || parsed.Approval == nil {
			t.Fatalf("expected DevinStateApproval with parsed approval, got state=%v approval=%v raw=%q", parsed.State, parsed.Approval, raw)
		}
		if !strings.Contains(raw, "Exec(touch)") {
			t.Fatalf("expected visible Devin approval screen, got %q", raw)
		}
	})

	t.Run("recent_nonempty_used", func(t *testing.T) {
		hd.setScreen(devinIdle)
		hd.setRecent(devinApproval)
		parsed, _, ok := h.srv.probeDevinScreen(ctx, sess, "w1:p1")
		if !ok {
			t.Fatalf("probeDevinScreen failed")
		}
		if parsed.State != convo.DevinStateApproval || parsed.Approval == nil {
			t.Fatalf("expected non-empty recent approval to be used, got state=%v", parsed.State)
		}
	})
}

func TestAgyWaitsRecentBlank(t *testing.T) {
	agyIdle := readRecentTestFixture(t, "testdata/agy-idle.ansi")
	h, hd, sess := herdrRecentTestEnv(t)
	ctx := context.Background()

	newState := func() *convoState {
		return &convoState{
			bind: &convoBind{Agent: "agy", Pane: "w1:p1", PID: 102, Start: 203, Session: "11111111-1111-4111-8111-111111111111"},
		}
	}

	t.Run("recent_blank_idle", func(t *testing.T) {
		hd.setRecent("")
		hd.setScreen(agyIdle)
		st := newState()
		waits := h.srv.agyWaits(ctx, sess, st)
		if waits {
			t.Fatalf("expected idle Antigravity not to wait, got waits=true")
		}
		if st.agyMode != "auto" {
			t.Fatalf("expected agyMode=%q from visible fallback, got %q", "auto", st.agyMode)
		}
	})

	t.Run("recent_blank_asking", func(t *testing.T) {
		hd.setRecent("")
		hd.setScreen(agyAskingSample)
		st := newState()
		waits := h.srv.agyWaits(ctx, sess, st)
		if !waits {
			t.Fatalf("expected Antigravity permission screen to report waits=true when recent is blank")
		}
	})

	t.Run("recent_nonempty_used", func(t *testing.T) {
		hd.setScreen(agyIdle)
		hd.setRecent(agyAskingSample)
		st := newState()
		waits := h.srv.agyWaits(ctx, sess, st)
		if !waits {
			t.Fatalf("expected non-empty recent asking tail to be used over visible idle screen")
		}
	})
}

func TestPaneScreenFullForAgyRecentBlank(t *testing.T) {
	agyIdle := readRecentTestFixture(t, "testdata/agy-idle.ansi")
	_, hd, sess := herdrRecentTestEnv(t)
	ctx := context.Background()

	dial := func(t *testing.T) *herdr.Client {
		t.Helper()
		c, err := herdr.DialWait(ctx, sess.Client(), hd.path, 0)
		if err != nil {
			t.Fatalf("dial fakeHerdr: %v", err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}

	t.Run("recent_blank_matches_visible", func(t *testing.T) {
		hd.setRecent("")
		hd.setScreen(agyIdle)

		full, text, digest, cut, err := paneScreenFullFor(ctx, dial(t), "w1:p1", true)
		if err != nil {
			t.Fatalf("paneScreenFullFor(agy=true): %v", err)
		}
		wantFull, wantText, wantDigest, _, err := paneScreenFullFor(ctx, dial(t), "w1:p1", false)
		if err != nil {
			t.Fatalf("paneScreenFullFor(agy=false): %v", err)
		}
		if full == "" || text == "" || digest == "" {
			t.Fatalf("expected non-empty screen and digest, got full=%d text=%d digest=%q", len(full), len(text), digest)
		}
		if cut {
			t.Fatalf("unexpected cut=true for agy idle sample")
		}
		if full != wantFull || text != wantText || digest != wantDigest {
			t.Fatalf("agy blank-recent screen/digest mismatch visible:\n got digest=%q len=%d\nwant digest=%q len=%d", digest, len(text), wantDigest, len(wantText))
		}
		if !strings.Contains(text, "Antigravity CLI") {
			t.Fatalf("expected visible Antigravity screen text, got %q", text)
		}
	})

	t.Run("recent_nonempty_used", func(t *testing.T) {
		hd.setScreen(agyIdle)
		hd.setRecent(agyAskingSample)

		_, text, digest, _, err := paneScreenFullFor(ctx, dial(t), "w1:p1", true)
		if err != nil {
			t.Fatalf("paneScreenFullFor(agy=true) with non-empty recent: %v", err)
		}
		if !strings.Contains(text, "Requesting permission for:") || strings.Contains(text, "Antigravity CLI") {
			t.Fatalf("expected recent tail instead of visible screen, got %q", text)
		}
		if len(digest) != 64 {
			t.Fatalf("expected 64-hex digest, got %q", digest)
		}
	})
}

func TestReadFreshAgentScreenRecentBlank(t *testing.T) {
	agyIdle := readRecentTestFixture(t, "testdata/agy-idle.ansi")
	devinIdle := readRecentTestFixture(t, "testdata/devin-idle-3000.16.ansi")
	h, hd, sess := herdrRecentTestEnv(t)
	ctx := context.Background()

	t.Run("agy_recent_blank", func(t *testing.T) {
		hd.setRecent("")
		hd.setScreen(agyIdle)
		scr, ok := h.srv.readFreshAgentScreen(ctx, sess, &convoBind{Agent: "agy", Pane: "w1:p1"})
		if !ok || scr == "" {
			t.Fatalf("readFreshAgentScreen(agy) returned ok=%v scr=%q", ok, scr)
		}
		model, effort := agyScreenModelEffort(scr)
		if model != "Gemini 4 Neon" || effort != "high" {
			t.Fatalf("agyScreenModelEffort: got (%q, %q), want (%q, %q)", model, effort, "Gemini 4 Neon", "high")
		}
	})

	t.Run("agy_recent_nonempty_used", func(t *testing.T) {
		recentAgy := strings.Replace(agyIdle, "Gemini 4 Neon · high", "Gemini 4 Argon · medium", 1)
		hd.setScreen(agyIdle)
		hd.setRecent(recentAgy)
		scr, ok := h.srv.readFreshAgentScreen(ctx, sess, &convoBind{Agent: "agy", Pane: "w1:p1"})
		if !ok {
			t.Fatalf("readFreshAgentScreen(agy) failed")
		}
		model, effort := agyScreenModelEffort(scr)
		if model != "Gemini 4 Argon" || effort != "medium" {
			t.Fatalf("expected recent agy model/effort, got (%q, %q)", model, effort)
		}
	})

	t.Run("devin_recent_blank", func(t *testing.T) {
		hd.setRecent("")
		hd.setScreen(devinIdle)
		scr, ok := h.srv.readFreshAgentScreen(ctx, sess, &convoBind{Agent: "devin", Pane: "w1:p1"})
		if !ok || scr == "" {
			t.Fatalf("readFreshAgentScreen(devin) returned ok=%v scr=%q", ok, scr)
		}
		model, effort := devinScreenModelEffort(scr)
		if model != "SWE-2.1" || effort != "high" {
			t.Fatalf("devinScreenModelEffort: got (%q, %q), want (%q, %q)", model, effort, "SWE-2.1", "high")
		}
	})

	t.Run("devin_recent_nonempty_used", func(t *testing.T) {
		recentDevin := strings.Replace(devinIdle, "SWE-2.1 High", "SWE-2 Low", 1)
		hd.setScreen(devinIdle)
		hd.setRecent(recentDevin)
		scr, ok := h.srv.readFreshAgentScreen(ctx, sess, &convoBind{Agent: "devin", Pane: "w1:p1"})
		if !ok {
			t.Fatalf("readFreshAgentScreen(devin) failed")
		}
		model, effort := devinScreenModelEffort(scr)
		if model != "SWE-2" || effort != "low" {
			t.Fatalf("expected recent devin model/effort, got (%q, %q)", model, effort)
		}
	})
}

func TestHerdrReadPanelANSIAgyRecentBlank(t *testing.T) {
	agyIdle := readRecentTestFixture(t, "testdata/agy-idle.ansi")
	_, hd, sess := herdrRecentTestEnv(t)
	ctx := context.Background()

	t.Run("recent_blank_reads_visible_ansi", func(t *testing.T) {
		hd.setRecent("")
		hd.setScreen(agyIdle)
		raw, dialed, err := herdrReadPanelANSI(ctx, sess, hd.path, "w1:p1", true)
		if err != nil || !dialed {
			t.Fatalf("herdrReadPanelANSI(agy=true): dialed=%v err=%v", dialed, err)
		}
		if string(raw) != agyIdle {
			t.Fatalf("expected visible ANSI screen (len %d), got len %d (%q)", len(agyIdle), len(raw), string(raw))
		}
		if !strings.Contains(string(raw), "\x1b[") || !strings.Contains(string(raw), "Antigravity CLI") {
			t.Fatalf("expected ANSI-coloured Antigravity screen, got %q", string(raw))
		}
	})

	t.Run("recent_nonempty_used", func(t *testing.T) {
		recentANSI := "\x1b[32m> scrolled live prompt\x1b[0m\n"
		hd.setScreen(agyIdle)
		hd.setRecent(recentANSI)
		raw, dialed, err := herdrReadPanelANSI(ctx, sess, hd.path, "w1:p1", true)
		if err != nil || !dialed {
			t.Fatalf("herdrReadPanelANSI(agy=true) with recent: dialed=%v err=%v", dialed, err)
		}
		if string(raw) != recentANSI {
			t.Fatalf("expected recent ANSI tail %q, got %q", recentANSI, string(raw))
		}
	})
}
