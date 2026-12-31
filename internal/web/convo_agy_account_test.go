package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

func TestParseAgyLoginStatus(t *testing.T) {
	if e, so, ok := parseAgyLoginStatus([]byte("Signed in as Alice.Dev@Example.com (Google AI Ultra)\n")); !ok || so || e != "Alice.Dev@Example.com" {
		t.Fatalf("unexpected parse: email=%q so=%v ok=%v", e, so, ok)
	}
	if e, so, ok := parseAgyLoginStatus([]byte("Signed in as: bob+1@corp.io\n")); !ok || so || e != "bob+1@corp.io" {
		t.Fatalf("unexpected parse with colon: email=%q so=%v ok=%v", e, so, ok)
	}
	if e, so, ok := parseAgyLoginStatus([]byte("Not signed in. Run `agy login`.\n")); !ok || !so || e != "" {
		t.Fatalf("unexpected signed_out parse: email=%q so=%v ok=%v", e, so, ok)
	}
	if e, so, ok := parseAgyLoginStatus([]byte("Using ADC credentials (no email)\n")); ok || so || e != "" {
		t.Fatalf("expected ok=false for WIF/ADC without email: email=%q so=%v ok=%v", e, so, ok)
	}
}

func TestAgyQuotaCommandAntiTornReadDiscardsSwitchMidFetch(t *testing.T) {
	shells := []string{"sh"}
	if p, err := exec.LookPath("dash"); err == nil {
		shells = append(shells, p)
	}
	for _, sh := range shells {
		for name, script := range map[string]string{
			"agyQuotaCommand":                   agyQuotaCommand(),
			"agyQuotaClearMarkerForHashCommand": agyQuotaClearMarkerForHashCommand("0123456789abcdef"),
			"agyHostAuthProbeCommand":           agyHostAuthProbeCommand("11111111-1111-4111-8111-111111111111", 42),
			"agyLoginStatusCommand":             agyLoginStatusCommand(),
			"agyServerRestartCommand":           agyServerRestartCommand(),
		} {
			chk := exec.Command(sh, "-n")
			chk.Stdin = strings.NewReader(script)
			if out, err := chk.CombinedOutput(); err != nil {
				t.Fatalf("%s failed syntax check under %s: %v\n%s", name, sh, err, out)
			}
		}

		t.Run("torn_read_"+filepath.Base(sh), func(t *testing.T) {
			home := t.TempDir()
			binDir := filepath.Join(home, ".local", "bin")
			agyDir := filepath.Join(home, ".gemini", "antigravity-cli")
			if err := os.MkdirAll(binDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(agyDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(agyDir, "installation_id"), []byte("inst-1\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(agyDir, "antigravity-oauth-token"), []byte("opaque\n"), 0o600); err != nil {
				t.Fatal(err)
			}

			countFile := filepath.Join(home, "login-count")
			usageJSON := `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"g-5h","window":"5h","remaining_fraction":0.8,"reset_time":"2026-12-31T20:00:00Z"}]}]}}}`
			creditsJSON := `{"status":"SUCCESS","command":{"name":"credits","data":{"remaining_credits":1000,"plan_name":"Google AI Ultra"}}}`
			fakeScript := fmt.Sprintf(`#!/bin/sh
if [ "$1" = "login" ] && [ "$2" = "--status" ]; then
  if [ ! -f %q ]; then
    echo 1 > %q
    printf 'Signed in as alice@example.com\n'
  else
    printf 'Signed in as bob@example.com\n'
  fi
  exit 0
fi
if [ "$1" = "usage" ] || [ "$2" = "/usage" ]; then
  printf '%%s\n' '%s'
elif [ "$2" = "/credits" ]; then
  printf '%%s\n' '%s'
fi
`, countFile, countFile, usageJSON, creditsJSON)
			if err := os.WriteFile(filepath.Join(binDir, "agy"), []byte(fakeScript), 0o755); err != nil {
				t.Fatal(err)
			}

			c := exec.Command(sh, "-c", agyQuotaCommand())
			c.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
			out, err := c.Output()
			if err == nil {
				t.Fatalf("expected anti-torn-read failure when account switched mid-fetch, got stdout=%q", out)
			}
			if len(bytes.TrimSpace(out)) != 0 {
				t.Fatalf("torn cross-account quota must NOT be emitted to stdout, got %q", out)
			}
			corralCache := filepath.Join(home, ".cache", "corral")
			entries, _ := os.ReadDir(corralCache)
			for _, e := range entries {
				t.Fatalf("expected marker and all temp files removed after torn read, found %q", e.Name())
			}
		})
	}
}

func TestAgyMultiAccountSwitchPreservesSnapshotsAndEnforcesCap(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	aliceUser, err := h.store.UserByName(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}

	var clockMu sync.Mutex
	curTime := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		curTime = curTime.Add(d)
		clockMu.Unlock()
	}
	h.srv.agyQuota.nowFn = clock
	h.store.SetClock(clock)

	hostHome := t.TempDir()
	binDir := filepath.Join(hostHome, ".local", "bin")
	agyDir := filepath.Join(hostHome, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(agyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agyDir, "installation_id"), []byte("inst-multi\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tokPath := filepath.Join(agyDir, "antigravity-oauth-token")
	acctStateFile := filepath.Join(hostHome, "active-account")
	usageLog := filepath.Join(hostHome, "usage.log")

	setHostAccount := func(email string, tokBytes string) {
		t.Helper()
		if email == "" {
			_ = os.Remove(tokPath)
			_ = os.WriteFile(acctStateFile, []byte("SIGNED_OUT\n"), 0o600)
			return
		}
		if err := os.WriteFile(tokPath, []byte(tokBytes), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(acctStateFile, []byte(email+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	reset5h := curTime.Add(4 * time.Hour).UTC().Format(time.RFC3339)
	fakeAgy := filepath.Join(binDir, "agy")
	fakeScript := fmt.Sprintf(`#!/bin/sh
acct=$(cat %q 2>/dev/null || echo SIGNED_OUT)
if [ "$1" = "login" ] && [ "$2" = "--status" ]; then
  if [ "$acct" = "SIGNED_OUT" ]; then
    printf 'Not signed in\n'
  else
    printf 'Signed in as %%s\n' "$acct"
  fi
  exit 0
fi
if [ "$1" = "usage" ] || [ "$2" = "/usage" ]; then
  printf '%%s %%s\n' "$acct" "$*" >> %q
  case "$acct" in
    Alice@Example.com) rem=0.8 ;;
    bob@example.com) rem=0.3 ;;
    carol@example.com) rem=0.5 ;;
    dave@example.com) rem=0.1 ;;
    *) rem=0.9 ;;
  esac
  printf '{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"g-5h","window":"5h","remaining_fraction":%%s,"reset_time":%q}]}]}}}\n' "$rem"
elif [ "$2" = "/credits" ]; then
  printf '{"status":"SUCCESS","command":{"name":"credits","data":{"remaining_credits":500,"plan_name":"Google AI Ultra"}}}\n'
fi
`, acctStateFile, usageLog, reset5h)
	if err := os.WriteFile(fakeAgy, []byte(fakeScript), 0o755); err != nil {
		t.Fatal(err)
	}

	usageCalls := func() int {
		b, _ := os.ReadFile(usageLog)
		if len(bytes.TrimSpace(b)) == 0 {
			return 0
		}
		return strings.Count(strings.TrimSpace(string(b)), "\n") + 1
	}

	srv := h.sshServer(t.TempDir())
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			c := exec.Command("sh", "-c", cmd)
			c.Env = []string{"HOME=" + hostHome, "PATH=/usr/bin:/bin"}
			out, runErr := c.Output()
			var exitCode uint32
			if runErr != nil {
				var ee *exec.ExitError
				if errors.As(runErr, &ee) {
					exitCode = uint32(ee.ExitCode())
				} else {
					exitCode = 1
				}
			}
			if len(out) > 0 {
				_, _ = ch.Write(out)
			}
			_ = ch.CloseWrite()
			_, _ = ch.SendRequest("exit-status", false, []byte{
				byte(exitCode >> 24), byte(exitCode >> 16), byte(exitCode >> 8), byte(exitCode),
			})
		}
	})

	rHost := alice.do("POST", "/api/hosts", map[string]any{
		"name": "multi-box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, rHost, http.StatusCreated, "create host")
	hostID := int64(rHost.json()["id"].(float64))

	rSess := alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, rSess, http.StatusCreated, "open session")
	sessID := rSess.json()["id"].(string)

	// Seed a legacy host:<hostID> placeholder (hidden=false, old quota 99%) to verify
	// PromoteSubscriptionPlaceholder runs AFTER fresh snapshot write and never copies old quota.
	_ = h.srv.recordSubscriptionSnapshot(aliceUser.ID, "agy", fmt.Sprintf("host:%d", hostID), "", hostID, "multi-box", quotaInfo{
		Known:     true,
		UpdatedAt: clock().Add(-30 * time.Minute).Unix(),
		Plan:      "Old Plan",
		Groups:    []quotaGroup{{Name: "Gemini Models", FiveHour: &quotaWindow{Used: 99, ResetsAt: clock().Add(time.Hour).Unix()}}},
	})

	// 1. Account A (Alice@Example.com) refreshes -> promotes host:<id> -> acct:alice@example.com with fresh 20% usage.
	setHostAccount("Alice@Example.com", "token-alice-v1")
	rRefA := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "agy",
		"account_key": fmt.Sprintf("host:%d", hostID),
	})
	mustStatus(t, rRefA, http.StatusOK, "refresh legacy placeholder promotes to Alice")
	var refA subscriptionRefreshResponse
	if err := json.Unmarshal(rRefA.Body, &refA); err != nil {
		t.Fatal(err)
	}
	if refA.Item.AccountKey != "acct:alice@example.com" || refA.Item.AccountLabel != "Alice@Example.com" || !refA.Item.ActiveOnHost {
		t.Fatalf("expected promoted acct:alice@example.com active_on_host=true, got %+v", refA.Item)
	}
	if len(refA.Item.Quota.Groups) != 1 || refA.Item.Quota.Groups[0].FiveHour.Used != 20 {
		t.Fatalf("expected fresh 20%% usage (not old 99%%), got %+v", refA.Item.Quota)
	}
	if _, err := h.store.GetSubscriptionSnapshot(context.Background(), aliceUser.ID, "agy", fmt.Sprintf("host:%d", hostID)); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected legacy host placeholder deleted after promotion, got err=%v", err)
	}
	if usageCalls() != 1 {
		t.Fatalf("expected 1 usage call after Alice, got %d", usageCalls())
	}

	// 2. Switch host to Account B (bob@example.com) within 15 minutes (+30s).
	advance(30 * time.Second)
	setHostAccount("bob@example.com", "token-bob-v1-longer")
	// Trigger a popover fetch for a session started under Bob (via pending launch binding) ->
	// immediately unlocks quota fetch for Bob without waiting 15m!
	const sidBob = "22222222-2222-4222-8222-222222222222"
	_, _ = h.store.UpsertAgyHostAuthState(context.Background(), aliceUser.ID, hostID, "bob@example.com", false, "")
	h.srv.recordAgyLaunchBinding(context.Background(), aliceUser.ID, hostID, sidBob, "")
	rBob := alice.do("GET", "/api/sessions/"+sessID+"/conversation/quota?session="+sidBob+"&agent=agy", nil)
	mustStatus(t, rBob, http.StatusOK, "bob quota immediately unlocked after switch")
	var qBob quotaInfo
	if err := json.Unmarshal(rBob.Body, &qBob); err != nil {
		t.Fatal(err)
	}
	if !qBob.Known || qBob.Account != "bob@example.com" || len(qBob.Groups) != 1 || qBob.Groups[0].FiveHour.Used != 70 {
		t.Fatalf("unexpected Bob quota: %+v", qBob)
	}
	if usageCalls() != 2 {
		t.Fatalf("expected 2nd usage call for Bob without waiting 15m, got %d", usageCalls())
	}

	// 3. GET /api/subscriptions preserves Alice (active_on_host=false, can_refresh=false, refresh_reason=account_inactive)
	//    and shows Bob (active_on_host=true, can_refresh=true).
	rList := alice.do("GET", "/api/subscriptions", nil)
	mustStatus(t, rList, http.StatusOK, "list subscriptions after A->B switch")
	var listResp subscriptionsListResponse
	if err := json.Unmarshal(rList.Body, &listResp); err != nil {
		t.Fatal(err)
	}
	byKey := map[string]subscriptionItem{}
	for _, it := range listResp.Items {
		byKey[it.AccountKey] = it
	}
	aliceIt, okA := byKey["acct:alice@example.com"]
	bobIt, okB := byKey["acct:bob@example.com"]
	if !okA || !okB {
		t.Fatalf("expected both Alice and Bob preserved in /api/subscriptions, got %+v", listResp.Items)
	}
	if aliceIt.ActiveOnHost || aliceIt.CanRefresh || aliceIt.RefreshReason != "account_inactive" {
		t.Fatalf("expected Alice inactive & non-refreshable, got %+v", aliceIt)
	}
	if !bobIt.ActiveOnHost || !bobIt.CanRefresh {
		t.Fatalf("expected Bob active_on_host=true & can_refresh=true, got %+v", bobIt)
	}

	// 4. Manual refresh of stale Account A while host is signed into B -> 409 account_changed (after A is stale).
	//    First test 3rd account Carol (succeeds), then 4th account Dave within 15m (rate-limited!).
	advance(30 * time.Second)
	setHostAccount("carol@example.com", "token-carol-v1-xxxxxx")
	const sidCarol = "33333333-3333-4333-8333-333333333333"
	_, _ = h.store.UpsertAgyHostAuthState(context.Background(), aliceUser.ID, hostID, "carol@example.com", false, "")
	h.srv.recordAgyLaunchBinding(context.Background(), aliceUser.ID, hostID, sidCarol, "")
	rCarol := alice.do("GET", "/api/sessions/"+sessID+"/conversation/quota?session="+sidCarol+"&agent=agy", nil)
	mustStatus(t, rCarol, http.StatusOK, "3rd account Carol succeeds within 15m")
	if usageCalls() != 3 {
		t.Fatalf("expected 3rd usage call for Carol, got %d", usageCalls())
	}

	// 4th distinct account Dave within 15m -> blocked by 3-distinct-accounts cap!
	advance(30 * time.Second)
	setHostAccount("dave@example.com", "token-dave-v1-xxxxxxxxx")
	const sidDave = "44444444-4444-4444-8444-444444444444"
	_, _ = h.store.UpsertAgyHostAuthState(context.Background(), aliceUser.ID, hostID, "dave@example.com", false, "")
	h.srv.recordAgyLaunchBinding(context.Background(), aliceUser.ID, hostID, sidDave, "")
	rDave := alice.do("GET", "/api/sessions/"+sessID+"/conversation/quota?session="+sidDave+"&agent=agy", nil)
	mustStatus(t, rDave, http.StatusOK, "4th account Dave returns throttled/unknown without calling agy")
	if usageCalls() != 3 {
		t.Fatalf("4th distinct account within 15m must be rate-limited (0 new usage calls), got %d", usageCalls())
	}
	// Also test host-level marker cap directly via agyQuotaCommand after clearing gateway memory!
	cCap := exec.Command("sh", "-c", agyQuotaCommand())
	cCap.Env = []string{"HOME=" + hostHome, "PATH=/usr/bin:/bin"}
	outCap, errCap := cCap.Output()
	if errCap != nil {
		t.Fatalf("direct agyQuotaCommand 4th account failed: %v", errCap)
	}
	if !strings.HasPrefix(strings.TrimSpace(string(outCap)), "throttled ") {
		t.Fatalf("expected on-host 4th account throttled, got %q", outCap)
	}
	if usageCalls() != 3 {
		t.Fatalf("on-host 3-account cap must prevent 4th usage call, got %d", usageCalls())
	}

	// 5. After >15m, manual refresh of Alice while host is signed into Dave ->
	//    persists Dave's fresh snapshot AND returns 409 account_changed (preserving Alice!).
	advance(16 * time.Minute)
	// Backdate on-host markers too.
	corralCache := filepath.Join(hostHome, ".cache", "corral")
	oldT := time.Now().Add(-20 * time.Minute)
	if ents, err := os.ReadDir(corralCache); err == nil {
		for _, e := range ents {
			_ = os.Chtimes(filepath.Join(corralCache, e.Name()), oldT, oldT)
		}
	}
	rChanged := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "agy",
		"account_key": "acct:alice@example.com",
	})
	mustStatus(t, rChanged, http.StatusConflict, "refreshing Alice while host on Dave returns 409")
	if rChanged.code() != "account_changed" {
		t.Fatalf("expected code=account_changed, got %q (%s)", rChanged.code(), rChanged.Body)
	}
	if _, err := h.store.GetSubscriptionSnapshot(context.Background(), aliceUser.ID, "agy", "acct:dave@example.com"); err != nil {
		t.Fatalf("expected Dave's fresh snapshot persisted on account_changed, got err=%v", err)
	}

	// 6. Sign out host -> manual refresh returns 409 signed_out, AND all acct:* snapshots are PRESERVED!
	advance(16 * time.Minute)
	setHostAccount("", "")
	rSO := alice.do("POST", "/api/subscriptions/refresh", map[string]any{
		"provider":    "agy",
		"account_key": "acct:dave@example.com",
	})
	mustStatus(t, rSO, http.StatusConflict, "signed_out returns 409")
	if rSO.code() != "signed_out" {
		t.Fatalf("expected code=signed_out, got %q", rSO.code())
	}
	for _, k := range []string{"acct:alice@example.com", "acct:bob@example.com", "acct:dave@example.com"} {
		if _, err := h.store.GetSubscriptionSnapshot(context.Background(), aliceUser.ID, "agy", k); err != nil {
			t.Fatalf("acct snapshot %s must be preserved on sign-out, got err=%v", k, err)
		}
	}
}

func TestAgySessionAccountBindingMismatchColdStartAndAck(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	aliceUser, err := h.store.UserByName(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}

	var clockMu sync.Mutex
	t0 := time.Date(2026, 12, 31, 11, 0, 0, 0, time.UTC)
	curTime := t0
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		curTime = curTime.Add(d)
		clockMu.Unlock()
	}
	h.srv.agyQuota.nowFn = clock
	h.store.SetClock(clock)

	const (
		sid1 = "11111111-1111-4111-8111-111111111111"
		sid2 = "22222222-2222-4222-8222-222222222222"
		sid3 = "33333333-3333-4333-8333-333333333333"
	)

	var stateMu sync.Mutex
	activeEmail := "alice@example.com"
	tokenSig := "antigravity-oauth-token:10:1798714800"
	maxTokMtime := t0.Unix()
	procBySID := map[string]agyHostProbeResult{
		sid1: {DirExists: true, Initialized: true, AuthPID: 4100, StartTicks: 1001, ProcStartUnix: t0.Unix() + 10},
		sid2: {DirExists: true, Initialized: true, AuthPID: 4200, StartTicks: 2002, ProcStartUnix: t0.Unix() + 120},
		sid3: {DirExists: true, Initialized: true, AuthPID: 3900, StartTicks: 500, ProcStartUnix: t0.Unix() - 3600},
	}

	srv := h.sshServer(t.TempDir())
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			stateMu.Lock()
			email := activeEmail
			sig := tokenSig
			mt := maxTokMtime
			procs := make(map[string]agyHostProbeResult, len(procBySID))
			for k, v := range procBySID {
				procs[k] = v
			}
			stateMu.Unlock()

			var out []byte
			switch {
			case strings.Contains(cmd, "antigravity-oauth-token-unified-session") && strings.Contains(cmd, "max_token_mtime"):
				// agyHostAuthProbeCommand
				chosen := agyHostProbeResult{DirExists: true, Initialized: true}
				for sid, pr := range procs {
					if strings.Contains(cmd, sid) {
						chosen = pr
						break
					}
				}
				chosen.TokenSig = sig
				chosen.MaxTokenMtime = mt
				out, _ = json.Marshal(chosen)
			case strings.Contains(cmd, "agy login --status") && !strings.Contains(cmd, "agy-usage-asked"):
				if email == "" {
					out = []byte("Not signed in\n")
				} else {
					out = []byte("Signed in as " + email + "\n")
				}
			case strings.Contains(cmd, "agy-usage-asked"):
				if email == "" {
					out = []byte("signed_out\n")
				} else {
					rem := 0.8 // Alice: 20% used
					if email == "bob@example.com" {
						rem = 0.3 // Bob: 70% used
					}
					reset := clock().Add(4 * time.Hour).UTC().Format(time.RFC3339)
					out = []byte(fmt.Sprintf(
						`{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"g-5h","window":"5h","remaining_fraction":%v,"reset_time":%q}]}]}}}`+"\n"+
							`{"status":"SUCCESS","command":{"name":"credits","data":{"plan_name":"Google AI Ultra"}}}`+"\n"+
							`{"status":"SUCCESS","command":{"name":"account","data":{"email":%q}}}`+"\n",
						rem, reset, email,
					))
				}
			}
			if len(out) > 0 {
				_, _ = ch.Write(out)
			}
			_ = ch.CloseWrite()
			_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
		}
	})

	rHost := alice.do("POST", "/api/hosts", map[string]any{
		"name": "bind-box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, rHost, http.StatusCreated, "create host")
	hostID := int64(rHost.json()["id"].(float64))

	rSess := alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, rSess, http.StatusCreated, "open session")
	sessID := rSess.json()["id"].(string)

	// 1. Session 1 started after Alice verified -> binds as confirmed Alice, reports 20% used, no mismatch.
	r1 := alice.do("GET", "/api/sessions/"+sessID+"/conversation/quota?session="+sid1+"&agent=agy", nil)
	mustStatus(t, r1, http.StatusOK, "session 1 under Alice")
	var q1 quotaInfo
	if err := json.Unmarshal(r1.Body, &q1); err != nil {
		t.Fatal(err)
	}
	if !q1.Known || q1.AccountState != "confirmed" || q1.Account != "alice@example.com" || q1.HostAccount != "alice@example.com" || q1.AccountMismatch {
		t.Fatalf("unexpected sid1 under Alice: %+v", q1)
	}
	if len(q1.Groups) != 1 || q1.Groups[0].FiveHour.Used != 20 {
		t.Fatalf("expected Alice 20%% usage, got %+v", q1.Groups)
	}

	// 2. Host switches to Bob (+60s). Session 1 still has PID 4100:1001 -> keeps Alice's 20% quota + account_mismatch=true!
	advance(60 * time.Second)
	stateMu.Lock()
	activeEmail = "bob@example.com"
	tokenSig = "antigravity-oauth-token:12:1798714860"
	maxTokMtime = clock().Unix()
	stateMu.Unlock()

	r1After := alice.do("GET", "/api/sessions/"+sessID+"/conversation/quota?session="+sid1+"&agent=agy", nil)
	mustStatus(t, r1After, http.StatusOK, "session 1 after host switched to Bob")
	var q1After quotaInfo
	if err := json.Unmarshal(r1After.Body, &q1After); err != nil {
		t.Fatal(err)
	}
	if !q1After.Known || q1After.AccountState != "confirmed" || q1After.Account != "alice@example.com" || q1After.HostAccount != "bob@example.com" || !q1After.AccountMismatch {
		t.Fatalf("expected sid1 confirmed Alice with mismatch against Bob, got %+v", q1After)
	}
	if len(q1After.Groups) != 1 || q1After.Groups[0].FiveHour.Used != 20 {
		t.Fatalf("sid1 must keep Alice's 20%% quota (not Bob's 70%%), got %+v", q1After.Groups)
	}

	// 3. Session 2 started after switch to Bob -> binds to Bob, reports 70% usage, account_mismatch=false,
	//    account_count=2, other_accounts contains Alice!
	advance(20 * time.Second)
	r2 := alice.do("GET", "/api/sessions/"+sessID+"/conversation/quota?session="+sid2+"&agent=agy", nil)
	mustStatus(t, r2, http.StatusOK, "session 2 under Bob")
	var q2 quotaInfo
	if err := json.Unmarshal(r2.Body, &q2); err != nil {
		t.Fatal(err)
	}
	if !q2.Known || q2.AccountState != "confirmed" || q2.Account != "bob@example.com" || q2.HostAccount != "bob@example.com" || q2.AccountMismatch {
		t.Fatalf("unexpected sid2 under Bob: %+v", q2)
	}
	if len(q2.Groups) != 1 || q2.Groups[0].FiveHour.Used != 70 {
		t.Fatalf("expected Bob 70%% usage, got %+v", q2.Groups)
	}
	if q2.AccountCount != 2 || len(q2.OtherAccounts) != 1 || q2.OtherAccounts[0].Account != "alice@example.com" || q2.OtherAccounts[0].ActiveOnHost {
		t.Fatalf("expected account_count=2 and other_accounts=[alice(inactive)], got count=%d others=%+v", q2.AccountCount, q2.OtherAccounts)
	}

	// 4. Cold-started pre-switch Session 3 (ProcStartUnix < maxTokenMtime & < verified_since) ->
	//    returns account_state="unknown", account_mismatch=false (never guesses!).
	r3 := alice.do("GET", "/api/sessions/"+sessID+"/conversation/quota?session="+sid3+"&agent=agy", nil)
	mustStatus(t, r3, http.StatusOK, "cold-start session 3")
	var q3 quotaInfo
	if err := json.Unmarshal(r3.Body, &q3); err != nil {
		t.Fatal(err)
	}
	if q3.Known || q3.AccountState != "unknown" || q3.AccountMismatch || q3.HostAccount != "bob@example.com" || q3.AccountCount != 2 {
		t.Fatalf("expected unknown/no-mismatch for pre-switch cold start, got %+v", q3)
	}

	// 5. POST /api/sessions/{id}/conversation/agy-account-ack syncs Session 1 (in-pane /logout+/login
	//    keeping same PID 4100:1001) cleanly to Bob and clears account_mismatch!
	rBad := alice.do("POST", "/api/sessions/"+sessID+"/conversation/agy-account-ack", map[string]any{
		"session": sid1, "action": "bogus",
	})
	mustStatus(t, rBad, http.StatusBadRequest, "bad ack action")

	rAck := alice.do("POST", "/api/sessions/"+sessID+"/conversation/agy-account-ack", map[string]any{
		"session": sid1, "action": "sync_to_host",
	})
	mustStatus(t, rAck, http.StatusOK, "sync_to_host ack")
	if rAck.json()["account"] != "bob@example.com" || rAck.json()["ok"] != true {
		t.Fatalf("unexpected ack response: %s", rAck.Body)
	}
	rec, err := h.store.GetAgySessionAccount(context.Background(), aliceUser.ID, hostID, sid1)
	if err != nil || rec.AuthPID != 4100 || rec.StartTicks != 1001 || rec.AccountEmail != "bob@example.com" || rec.State != "confirmed" {
		t.Fatalf("unexpected persisted agy_session_accounts after ack: rec=%+v err=%v", rec, err)
	}
	r1Synced := alice.do("GET", "/api/sessions/"+sessID+"/conversation/quota?session="+sid1+"&agent=agy", nil)
	mustStatus(t, r1Synced, http.StatusOK, "session 1 after ack")
	var q1Synced quotaInfo
	if err := json.Unmarshal(r1Synced.Body, &q1Synced); err != nil {
		t.Fatal(err)
	}
	if !q1Synced.Known || q1Synced.Account != "bob@example.com" || q1Synced.AccountMismatch {
		t.Fatalf("expected sid1 synced to Bob with account_mismatch=false, got %+v", q1Synced)
	}

	// Signed-out host rejects ack with 409 signed_out.
	stateMu.Lock()
	activeEmail = ""
	tokenSig = "signed_out"
	stateMu.Unlock()
	rAckSO := alice.do("POST", "/api/sessions/"+sessID+"/conversation/agy-account-ack", map[string]any{
		"session": sid1, "action": "sync_to_host",
	})
	mustStatus(t, rAckSO, http.StatusConflict, "ack while signed out")
	if rAckSO.code() != "signed_out" {
		t.Fatalf("expected code=signed_out, got %q", rAckSO.code())
	}
}

func TestAgyRestartRequireIdleAndSharedServerGuard(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	aliceUser, err := h.store.UserByName(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}

	srv := h.sshServer(t.TempDir())
	rHost := alice.do("POST", "/api/hosts", map[string]any{
		"name": "restart-agy-box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, rHost, http.StatusCreated, "create host")
	hostID := int64(rHost.json()["id"].(float64))

	rSess := alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, rSess, http.StatusCreated, "open session")
	sessID := rSess.json()["id"].(string)

	const (
		pane = "w1:p1"
		sid  = "55555555-5555-4555-8555-555555555555"
	)

	// Record host auth state as Bob so successful restart records a pending launch binding to Bob.
	_, _ = h.store.UpsertAgyHostAuthState(context.Background(), aliceUser.ID, hostID, "bob@example.com", false, "sig-bob")

	var stopCalls atomic.Int32
	var startCalls atomic.Int32
	var sharedRestartCalls atomic.Int32
	var fgRunning atomic.Bool
	var sharedMode atomic.Bool
	var sharedTurns atomic.Int32
	fgRunning.Store(true)

	h.srv.restartOps = &restartTestOps{
		herdrSnapshot: func(_ context.Context, _ *term.Session, _ string) (*herdr.Snapshot, error) {
			return &herdr.Snapshot{
				Agents: []herdr.Pane{{ID: pane, WorkspaceID: "w1", Agent: "agy", Label: "agy", Cwd: "/repo"}},
				Panes:  []herdr.Pane{{ID: pane, WorkspaceID: "w1", Agent: "agy", Label: "agy", Cwd: "/repo"}},
			}, nil
		},
		herdrProcInfo: func(_ context.Context, _ *term.Session, _, _ string) (*herdr.PaneProcessInfoResult, error) {
			if fgRunning.Load() {
				return &herdr.PaneProcessInfoResult{
					PaneID:                   pane,
					ShellPID:                 100,
					ForegroundProcessGroupID: 200,
					ForegroundProcesses:      []herdr.ProcessEntry{{PID: 200, Name: "agy", Argv: []string{"agy", "--conversation", sid}, Cwd: "/repo"}},
				}, nil
			}
			return &herdr.PaneProcessInfoResult{PaneID: pane, ShellPID: 100, ForegroundProcessGroupID: 100}, nil
		},
		sendStopKeys: func(_ context.Context, _ *term.Session, _, _ string, _ []string) error {
			stopCalls.Add(1)
			fgRunning.Store(false)
			return nil
		},
		herdrSendInput: func(_ context.Context, _ *term.Session, _, _, _ string, _ []string) error { return nil },
		herdrStartAgent: func(_ context.Context, _ *term.Session, _, _, _, _ string, _ agentStart) (bool, bool, string) {
			startCalls.Add(1)
			fgRunning.Store(true)
			return false, false, ""
		},
		agySharedServerInfo: func(_ context.Context, _ *term.Session, _ string) (bool, int) {
			return sharedMode.Load(), int(sharedTurns.Load())
		},
		restartSharedServer: func(_ context.Context, _ *term.Session) error {
			sharedRestartCalls.Add(1)
			return nil
		},
		graceTimeout: 200 * time.Millisecond,
		pollInterval: 20 * time.Millisecond,
	}

	// Seed convoState with active turn + running subagent + running bg command.
	st := h.srv.convos.get(sessID + "\x00" + pane)
	st.mu.Lock()
	st.agent = "agy"
	st.sid = sid
	st.status = "busy"
	p := convo.NewAgy()
	// Feed a running native subagent and a running background command task.
	p.Feed([]byte(
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-31T10:00:00Z","tool_calls":[{"id":"c1","name":"invoke_subagent","args":{"Role":"Worker","Prompt":"Go"}},{"id":"c2","name":"run_command","args":{"CommandLine":"sleep 30"}}]}` + "\n" +
			`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-12-31T10:00:01Z","content":"Subagent started with conversationId: 66666666-6666-4666-8666-666666666666"}` + "\n" +
			`{"step_index":3,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":"2026-12-31T10:00:02Z","content":"Tool is running as a background task with task id: 55555555-5555-4555-8555-555555555555/task-3"}` + "\n",
	))
	st.parser = p
	st.mu.Unlock()
	st.done()

	// 1. require_idle=true while busy -> 409 agent_busy_confirm with counts and ZERO stops/starts!
	rBusy := alice.do("POST", "/api/sessions/"+sessID+"/agents/restart", map[string]any{
		"pane": pane, "kind": "agy", "session": sid, "require_idle": true,
	})
	mustStatus(t, rBusy, http.StatusConflict, "busy require_idle blocked")
	if rBusy.code() != "agent_busy_confirm" {
		t.Fatalf("expected code=agent_busy_confirm, got %q (%s)", rBusy.code(), rBusy.Body)
	}
	bj, _ := rBusy.json()["extra"].(map[string]any)
	if bj == nil || bj["turn_active"] != true || int(bj["active_subagents"].(float64)) != 1 || int(bj["bg_cmds"].(float64)) != 1 {
		t.Fatalf("expected extra turn_active=true active_subagents=1 bg_cmds=1, got %s", rBusy.Body)
	}
	if stopCalls.Load() != 0 || startCalls.Load() != 0 {
		t.Fatalf("busy guard must not stop/start agent (stops=%d starts=%d)", stopCalls.Load(), startCalls.Load())
	}

	// 2. Make session idle, enable shared_server -> require_idle=true without restart_shared_server returns 409!
	st.mu.Lock()
	st.status = "idle"
	st.parser = convo.NewAgy()
	st.mu.Unlock()
	sharedMode.Store(true)
	sharedTurns.Store(2)

	rShared := alice.do("POST", "/api/sessions/"+sessID+"/agents/restart", map[string]any{
		"pane": pane, "kind": "agy", "session": sid, "require_idle": true,
	})
	mustStatus(t, rShared, http.StatusConflict, "shared_server require_idle blocked")
	if rShared.code() != "agent_busy_confirm" {
		t.Fatalf("expected code=agent_busy_confirm for shared_server, got %q", rShared.code())
	}
	sj, _ := rShared.json()["extra"].(map[string]any)
	if sj == nil || sj["shared_server"] != true || int(sj["shared_server_active_turns"].(float64)) != 2 {
		t.Fatalf("expected extra shared_server=true and shared_server_active_turns=2, got %s", rShared.Body)
	}
	if stopCalls.Load() != 0 || startCalls.Load() != 0 || sharedRestartCalls.Load() != 0 {
		t.Fatalf("shared_server guard must not touch agent/server before confirmation")
	}

	// 3. Confirm restart_shared_server=true with require_idle=true -> restarts shared server AND pane!
	rSharedOK := alice.do("POST", "/api/sessions/"+sessID+"/agents/restart", map[string]any{
		"pane": pane, "kind": "agy", "session": sid, "require_idle": true, "restart_shared_server": true,
	})
	mustStatus(t, rSharedOK, http.StatusOK, "confirmed shared_server restart succeeds")
	if sharedRestartCalls.Load() != 1 || startCalls.Load() != 1 {
		t.Fatalf("expected 1 shared server restart and 1 pane start, got shared=%d start=%d", sharedRestartCalls.Load(), startCalls.Load())
	}
	// Verify pending launch binding was recorded for Bob!
	if email, _, ok := h.srv.agyPendingLaunch.lookup(aliceUser.ID, hostID, sid, pane, h.srv.agyQuota.now(), false); !ok || email != "bob@example.com" {
		t.Fatalf("expected pending launch binding to bob@example.com after restart, got ok=%v email=%q", ok, email)
	}

	// 4. Busy session with require_idle=false overrides guard and succeeds.
	st.mu.Lock()
	st.status = "busy"
	st.mu.Unlock()
	sharedMode.Store(false)
	rForce := alice.do("POST", "/api/sessions/"+sessID+"/agents/restart", map[string]any{
		"pane": pane, "kind": "agy", "session": sid, "require_idle": false,
	})
	mustStatus(t, rForce, http.StatusOK, "require_idle=false overrides busy guard")
	if startCalls.Load() != 2 {
		t.Fatalf("expected 2 total starts, got %d", startCalls.Load())
	}
}

func TestAgySingleAccountLongRunningSessionHealsFromUnknownAndCached(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	aliceUser, err := h.store.UserByName(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 12, 31, 14, 0, 0, 0, time.UTC)
	h.srv.agyQuota.nowFn = func() time.Time { return t0 }
	h.store.SetClock(func() time.Time { return t0 })

	const sidLong = "77777777-7777-4777-8777-777777777777"
	srv := h.sshServer(t.TempDir())
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			var out []byte
			switch {
			case strings.Contains(cmd, "antigravity-oauth-token-unified-session") && strings.Contains(cmd, "max_token_mtime"):
				// Long-running session started 5 hours ago; OAuth token refreshed 5 minutes ago!
				pr := agyHostProbeResult{
					DirExists:     true,
					Initialized:   true,
					TokenSig:      "antigravity-oauth-token-unified:200:1798725300",
					MaxTokenMtime: t0.Add(-5 * time.Minute).Unix(),
					AuthPID:       8800,
					StartTicks:    12345,
					ProcStartUnix: t0.Add(-5 * time.Hour).Unix(),
				}
				out, _ = json.Marshal(pr)
			case strings.Contains(cmd, "agy login --status") && !strings.Contains(cmd, "agy-usage-asked"):
				out = []byte("Signed in as fujigao20@gmail.com\n")
			case strings.Contains(cmd, "agy-usage-asked"):
				reset := t0.Add(4 * time.Hour).UTC().Format(time.RFC3339)
				out = []byte(fmt.Sprintf(
					`{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"g-5h","window":"5h","remaining_fraction":0.75,"reset_time":%q}]}]}}}`+"\n"+
						`{"status":"SUCCESS","command":{"name":"credits","data":{"plan_name":"Google AI Ultra"}}}`+"\n"+
						`{"status":"SUCCESS","command":{"name":"account","data":{"email":"fujigao20@gmail.com"}}}`+"\n",
					reset,
				))
			}
			if len(out) > 0 {
				_, _ = ch.Write(out)
			}
			_ = ch.CloseWrite()
			_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
		}
	})

	rHost := alice.do("POST", "/api/hosts", map[string]any{
		"name": "sv2-box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, rHost, http.StatusCreated, "create host")
	hostID := int64(rHost.json()["id"].(float64))

	rSess := alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, rSess, http.StatusCreated, "open session")
	sessID := rSess.json()["id"].(string)

	// Simulate legacy bad DB state from first migration: stale "unknown" session row
	// + only fujigao20@gmail.com recorded in subscription_snapshots.
	_ = h.srv.recordSubscriptionSnapshot(aliceUser.ID, "agy", "acct:fujigao20@gmail.com", "fujigao20@gmail.com", hostID, "sv2-box", quotaInfo{
		Known:     true,
		UpdatedAt: t0.Add(-10 * time.Minute).Unix(),
		Plan:      "Google AI Ultra",
		Account:   "fujigao20@gmail.com",
		Groups:    []quotaGroup{{Name: "Gemini Models", FiveHour: &quotaWindow{Used: 25, ResetsAt: t0.Add(4 * time.Hour).Unix()}}},
	})
	_, _ = h.store.UpsertAgyHostAuthState(context.Background(), aliceUser.ID, hostID, "fujigao20@gmail.com", false, "antigravity-oauth-token-unified:200:1798725300")
	_ = h.store.UpsertAgySessionAccount(context.Background(), store.AgySessionAccount{
		OwnerID: aliceUser.ID, HostID: hostID, SID: sidLong, AuthPID: 8800, StartTicks: 12345, State: "unknown", UpdatedAt: t0.Unix(),
	})

	// 1. On cold ?cached=1 (no cached probe & stale unknown row), return unknown
	//    so the frontend triggers one live probe to verify login_flag_mtime.
	rCachedCold := alice.do("GET", "/api/sessions/"+sessID+"/conversation/quota?session="+sidLong+"&agent=agy&cached=1", nil)
	mustStatus(t, rCachedCold, http.StatusOK, "cold cached quota returns unknown before live probe")
	var qCachedCold quotaInfo
	if err := json.Unmarshal(rCachedCold.Body, &qCachedCold); err != nil {
		t.Fatal(err)
	}
	if qCachedCold.AccountState != "unknown" {
		t.Fatalf("expected unknown on cold ?cached=1 before live probe, got %+v", qCachedCold)
	}

	// 2. Live quota call heals the DB row from "unknown" to "confirmed" (source="probe")
	//    despite MaxTokenMtime > ProcStartUnix (no login_flag_mtime pre-login violation)!
	rLive := alice.do("GET", "/api/sessions/"+sessID+"/conversation/quota?session="+sidLong+"&agent=agy", nil)
	mustStatus(t, rLive, http.StatusOK, "live quota heals long-running session")
	var qLive quotaInfo
	if err := json.Unmarshal(rLive.Body, &qLive); err != nil {
		t.Fatal(err)
	}
	if !qLive.Known || qLive.AccountState != "confirmed" || qLive.Account != "fujigao20@gmail.com" || len(qLive.OtherAccounts) != 0 {
		t.Fatalf("expected confirmed fujigao20@gmail.com on live fetch, got %+v", qLive)
	}
	rec, err := h.store.GetAgySessionAccount(context.Background(), aliceUser.ID, hostID, sidLong)
	if err != nil || rec.State != "confirmed" || rec.AccountEmail != "fujigao20@gmail.com" || rec.Source != "probe" {
		t.Fatalf("expected persisted session row healed to confirmed (source=probe), got rec=%+v err=%v", rec, err)
	}

	// 3. Subsequent ?cached=1 immediately returns confirmed fujigao20@gmail.com with 0 OtherAccounts!
	rCachedWarm := alice.do("GET", "/api/sessions/"+sessID+"/conversation/quota?session="+sidLong+"&agent=agy&cached=1", nil)
	mustStatus(t, rCachedWarm, http.StatusOK, "warm cached quota on single-account host")
	var qCachedWarm quotaInfo
	if err := json.Unmarshal(rCachedWarm.Body, &qCachedWarm); err != nil {
		t.Fatal(err)
	}
	if !qCachedWarm.Known || qCachedWarm.AccountState != "confirmed" || qCachedWarm.Account != "fujigao20@gmail.com" || qCachedWarm.AccountMismatch {
		t.Fatalf("expected confirmed fujigao20@gmail.com on warm ?cached=1, got %+v", qCachedWarm)
	}
	if len(qCachedWarm.OtherAccounts) != 0 {
		t.Fatalf("expected 0 other_accounts (must not self-list active account), got %+v", qCachedWarm.OtherAccounts)
	}
}

func TestAgyHardeningPendingACPPaneUnverifiedSigAndMissingEmailQuota(t *testing.T) {
	// 1. agyPendingLaunchStore must NEVER share "acp" pane key across ACP sessions.
	var pl agyPendingLaunchStore
	now := time.Date(2026, 12, 31, 15, 0, 0, 0, time.UTC)
	const (
		sidA = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
		sidB = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	)
	pl.set(1, 10, sidA, persistACP, "bob@example.com", "sig-bob", now)
	if email, _, ok := pl.lookup(1, 10, sidB, persistACP, now, true); ok || email != "" {
		t.Fatalf("ACP session B must NOT steal pending launch binding from ACP session A: ok=%v email=%q", ok, email)
	}
	if email, sig, ok := pl.lookup(1, 10, sidA, persistACP, now, true); !ok || email != "bob@example.com" || sig != "sig-bob" {
		t.Fatalf("ACP session A should still receive its own pending launch binding: ok=%v email=%q sig=%q", ok, email, sig)
	}

	// 2. Unverified changed TokenSig must NOT auto-confirm a brand-new PID onto stale hostAuth email.
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	aliceUser, err := h.store.UserByName(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	srv := h.sshServer(t.TempDir())
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			var out []byte
			if strings.Contains(cmd, "agy-usage-asked") {
				// Simulate usage JSON with NO account email block!
				out = []byte(`{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"g-5h","window":"5h","remaining_fraction":0.5,"reset_time":"2026-12-31T20:00:00Z"}]}]}}}` + "\n")
			}
			if len(out) > 0 {
				_, _ = ch.Write(out)
			}
			_ = ch.CloseWrite()
			_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
		}
	})
	rHost := alice.do("POST", "/api/hosts", map[string]any{
		"name": "hard-box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, rHost, http.StatusCreated, "create host")
	hostID := int64(rHost.json()["id"].(float64))
	rSess := alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, rSess, http.StatusCreated, "open session")
	sess, err := h.terms.Get(aliceUser.ID, rSess.json()["id"].(string))
	if err != nil {
		t.Fatal(err)
	}

	staleAuth := &store.AgyHostAuthState{
		OwnerID:       aliceUser.ID,
		HostID:        hostID,
		ActiveEmail:   "alice@example.com",
		SignedOut:     false,
		TokenSig:      "old-token-sig",
		VerifiedSince: 1,
	}
	changedProbe := &agyHostProbeResult{
		DirExists:     true,
		Initialized:   true,
		TokenSig:      "new-unverified-token-sig",
		AuthPID:       9999,
		StartTicks:    777,
		ProcStartUnix: now.Unix(),
	}
	state, email, _, _ := h.srv.resolveAgySessionAccount(context.Background(), sess, sidB, "w1:p9", changedProbe, staleAuth)
	if state != "unknown" || email != "" {
		t.Fatalf("expected unknown when TokenSig changed and login --status failed, got state=%q email=%q", state, email)
	}

	// 2b. Cold ?cached=1 (probe==nil) returns unknown and NEVER locks an unprobed PID in SQLite.
	const sidCached = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	stCached := h.srv.convos.get(sess.ID + "\x00w1:p10")
	stCached.mu.Lock()
	stCached.agent = "agy"
	stCached.sid = sidCached
	stCached.bind = &convoBind{PID: 9998, Start: 888, Session: sidCached}
	stCached.mu.Unlock()
	stCached.done()
	cState, cEmail, _, _ := h.srv.resolveAgySessionAccount(context.Background(), sess, sidCached, "w1:p10", nil, staleAuth)
	if cState != "unknown" || cEmail != "" {
		t.Fatalf("expected cold cached probe==nil to return unknown (defer to live probe), got state=%q email=%q", cState, cEmail)
	}
	if rec, err := h.store.GetAgySessionAccount(context.Background(), aliceUser.ID, hostID, sidCached); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("?cached=1 (probe==nil) must NOT persist permanent PID binding to SQLite, got rec=%+v err=%v", rec, err)
	}
	// Now if a live probe sees a changed unverified TokenSig, sidCached must NOT confirm onto stale Alice!
	changedCachedProbe := &agyHostProbeResult{
		DirExists:     true,
		Initialized:   true,
		TokenSig:      "new-unverified-token-sig",
		AuthPID:       9998,
		StartTicks:    888,
		ProcStartUnix: now.Unix(),
	}
	uState, uEmail, _, _ := h.srv.resolveAgySessionAccount(context.Background(), sess, sidCached, "w1:p10", changedCachedProbe, staleAuth)
	if uState != "unknown" || uEmail != "" {
		t.Fatalf("expected unknown after unverified TokenSig change (not locked by ?cached=1), got state=%q email=%q", uState, uEmail)
	}

	// 2c. Pending launch binding with mismatched unverified TokenSig must NOT confirm.
	h.srv.agyPendingLaunch.set(aliceUser.ID, hostID, sidCached, "w1:p10", "alice@example.com", "old-token-sig", now)
	pState, pEmail, _, _ := h.srv.resolveAgySessionAccount(context.Background(), sess, sidCached, "w1:p10", changedCachedProbe, staleAuth)
	if pState != "unknown" || pEmail != "" {
		t.Fatalf("expected pending launch with unverified TokenSig mismatch to stay unknown, got state=%q email=%q", pState, pEmail)
	}

	// 3. fetchAgyQuotaHost must reject unverified-account quota (q.Account=="") when acct:<email> was requested!
	_, _, _, ferr := h.srv.fetchAgyQuotaHost(context.Background(), sess, "acct:alice@example.com")
	if ferr == nil {
		t.Fatal("expected error when explicit acct:<email> requested but quota response had no verified email")
	}
}

func TestAgyLoginFlagMtimePreLoginBoundaryAndSelfEviction(t *testing.T) {
	// 1. Verify agyHostAuthProbeCommand stats 0-byte antigravity-oauth-token-unified-session
	//    for login_flag_mtime (both python3 and fallback POSIX sh), while ignoring an
	//    orphaned 0-byte session flag when no non-empty token file exists.
	home := t.TempDir()
	agyDir := filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(agyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(agyDir, "installation_id"), []byte("inst-flag\n"), 0o600)
	flagPath := filepath.Join(agyDir, "antigravity-oauth-token-unified-session")
	tokPath := filepath.Join(agyDir, "antigravity-oauth-token-unified")

	loginTime := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	refreshTime := loginTime.Add(2 * time.Hour)

	// Orphaned 0-byte -session file alone must still report signed_out & login_flag_mtime=0.
	if err := os.WriteFile(flagPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(flagPath, loginTime, loginTime)
	outOrphan, err := exec.Command("sh", "-c", agyHostAuthProbeCommand("", 0)).Output()
	_ = outOrphan
	cOrphan := exec.Command("sh", "-c", agyHostAuthProbeCommand("", 0))
	cOrphan.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
	outOrphan, err = cOrphan.Output()
	if err != nil {
		t.Fatalf("orphan probe failed: %v", err)
	}
	var prOrphan agyHostProbeResult
	if err := json.Unmarshal(bytes.TrimSpace(outOrphan), &prOrphan); err != nil {
		t.Fatalf("parse orphan probe: %v (%s)", err, outOrphan)
	}
	if prOrphan.TokenSig != "signed_out" || prOrphan.LoginFlagMtime != 0 {
		t.Fatalf("orphaned 0-byte flag without token must be signed_out, got %+v", prOrphan)
	}

	// Now add non-empty unified token refreshed 2h after login, keeping 0-byte flag at loginTime.
	if err := os.WriteFile(tokPath, []byte("opaque-refreshed-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(tokPath, refreshTime, refreshTime)

	cPy := exec.Command("sh", "-c", agyHostAuthProbeCommand("", 0))
	cPy.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
	outPy, err := cPy.Output()
	if err != nil {
		t.Fatalf("python3 probe failed: %v", err)
	}
	var prPy agyHostProbeResult
	if err := json.Unmarshal(bytes.TrimSpace(outPy), &prPy); err != nil {
		t.Fatalf("parse python3 probe: %v (%s)", err, outPy)
	}
	if prPy.LoginFlagMtime != loginTime.Unix() || prPy.MaxTokenMtime != refreshTime.Unix() || !strings.Contains(prPy.TokenSig, "antigravity-oauth-token-unified-session:0:") {
		t.Fatalf("unexpected python3 login_flag_mtime probe: %+v", prPy)
	}

	// Also verify fallback POSIX sh branch (no python3 in PATH).
	noPyBin := t.TempDir()
	for _, tool := range []string{"stat", "sh"} {
		if p, lerr := exec.LookPath(tool); lerr == nil {
			_ = os.Symlink(p, filepath.Join(noPyBin, tool))
		}
	}
	cSh := exec.Command("/bin/sh", "-c", agyHostAuthProbeCommand("", 0))
	cSh.Env = []string{"HOME=" + home, "PATH=" + noPyBin}
	outSh, err := cSh.Output()
	if err != nil {
		t.Fatalf("fallback sh probe failed: %v", err)
	}
	var prSh agyHostProbeResult
	if err := json.Unmarshal(bytes.TrimSpace(outSh), &prSh); err != nil {
		t.Fatalf("parse fallback sh probe: %v (%s)", err, outSh)
	}
	if prSh.LoginFlagMtime != loginTime.Unix() || prSh.MaxTokenMtime != refreshTime.Unix() || !strings.Contains(prSh.TokenSig, "antigravity-oauth-token-unified-session:0:") {
		t.Fatalf("unexpected fallback sh login_flag_mtime probe: %+v", prSh)
	}

	// 2. End-to-end HTTP test: post-login session confirms fujigao20@gmail.com despite
	//    MaxTokenMtime > procStartUnix, while pre-login session on the SAME single-account
	//    host is NOT falsely bound (AccountState=="unknown", PreLogin==true) AND evicts
	//    a legacy pre-0067 Source=="" confirmed row!
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	aliceUser, err := h.store.UserByName(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}

	tNow := refreshTime.Add(10 * time.Minute)
	h.srv.agyQuota.nowFn = func() time.Time { return tNow }
	h.store.SetClock(func() time.Time { return tNow })

	const (
		sidPostLogin = "11111111-aaaa-4111-8111-111111111111"
		sidPreLogin  = "22222222-bbbb-4222-8222-222222222222"
	)

	tokSig := fmt.Sprintf("antigravity-oauth-token-unified:22:%d,antigravity-oauth-token-unified-session:0:%d", refreshTime.Unix(), loginTime.Unix())
	srv := h.sshServer(t.TempDir())
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			var out []byte
			switch {
			case strings.Contains(cmd, "antigravity-oauth-token-unified-session") && strings.Contains(cmd, "login_flag_mtime"):
				pr := agyHostProbeResult{
					DirExists:      true,
					Initialized:    true,
					TokenSig:       tokSig,
					MaxTokenMtime:  refreshTime.Unix(),
					LoginFlagMtime: loginTime.Unix(),
				}
				if strings.Contains(cmd, sidPreLogin) {
					pr.AuthPID = 5100
					pr.StartTicks = 100
					pr.ProcStartUnix = loginTime.Add(-30 * time.Minute).Unix()
				} else {
					pr.AuthPID = 5200
					pr.StartTicks = 200
					pr.ProcStartUnix = loginTime.Add(10 * time.Second).Unix()
				}
				out, _ = json.Marshal(pr)
			case strings.Contains(cmd, "agy login --status") && !strings.Contains(cmd, "agy-usage-asked"):
				out = []byte("Signed in as fujigao20@gmail.com\n")
			case strings.Contains(cmd, "agy-usage-asked"):
				reset := tNow.Add(4 * time.Hour).UTC().Format(time.RFC3339)
				out = []byte(fmt.Sprintf(
					`{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"g-5h","window":"5h","remaining_fraction":0.67,"reset_time":%q}]}]}}}`+"\n"+
						`{"status":"SUCCESS","command":{"name":"account","data":{"email":"fujigao20@gmail.com"}}}`+"\n",
					reset,
				))
			}
			if len(out) > 0 {
				_, _ = ch.Write(out)
			}
			_ = ch.CloseWrite()
			_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
		}
	})

	rHost := alice.do("POST", "/api/hosts", map[string]any{
		"name": "flag-box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, rHost, http.StatusCreated, "create host")
	hostID := int64(rHost.json()["id"].(float64))
	rSess := alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, rSess, http.StatusCreated, "open session")
	sessID := rSess.json()["id"].(string)

	// Seed a legacy false pre-0067 binding (Source: "") for sidPreLogin -> fujigao20@gmail.com.
	_, _ = h.store.UpsertAgyHostAuthState(context.Background(), aliceUser.ID, hostID, "fujigao20@gmail.com", false, tokSig)
	_ = h.store.UpsertAgySessionAccount(context.Background(), store.AgySessionAccount{
		OwnerID: aliceUser.ID, HostID: hostID, SID: sidPreLogin, AuthPID: 5100, StartTicks: 100,
		AccountEmail: "fujigao20@gmail.com", State: "confirmed", Source: "", UpdatedAt: tNow.Unix(),
	})

	// Cold ?cached=1 must NOT trust legacy Source=="" row.
	rPreCached := alice.do("GET", "/api/sessions/"+sessID+"/conversation/quota?session="+sidPreLogin+"&agent=agy&cached=1", nil)
	mustStatus(t, rPreCached, http.StatusOK, "cold cached pre-login")
	var qPreCached quotaInfo
	_ = json.Unmarshal(rPreCached.Body, &qPreCached)
	if qPreCached.AccountState != "unknown" {
		t.Fatalf("cold ?cached=1 must not sticky-return legacy source='' row, got %+v", qPreCached)
	}

	// Live probe on sidPreLogin evicts the false DB row and returns unknown + pre_login=true!
	rPreLive := alice.do("GET", "/api/sessions/"+sessID+"/conversation/quota?session="+sidPreLogin+"&agent=agy", nil)
	mustStatus(t, rPreLive, http.StatusOK, "live pre-login")
	var qPreLive quotaInfo
	_ = json.Unmarshal(rPreLive.Body, &qPreLive)
	if qPreLive.AccountState != "unknown" || !qPreLive.PreLogin || qPreLive.Account != "" {
		t.Fatalf("expected unknown + pre_login=true for pre-login session, got %+v", qPreLive)
	}
	if _, err := h.store.GetAgySessionAccount(context.Background(), aliceUser.ID, hostID, sidPreLogin); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected false pre-0067 binding evicted from DB, got err=%v", err)
	}

	// Live probe on sidPostLogin (started 10s after login, even though token refreshed 2h later)
	// confirms fujigao20@gmail.com with Source=="probe" and PreLogin==false!
	rPostLive := alice.do("GET", "/api/sessions/"+sessID+"/conversation/quota?session="+sidPostLogin+"&agent=agy", nil)
	mustStatus(t, rPostLive, http.StatusOK, "live post-login")
	var qPostLive quotaInfo
	_ = json.Unmarshal(rPostLive.Body, &qPostLive)
	if !qPostLive.Known || qPostLive.AccountState != "confirmed" || qPostLive.Account != "fujigao20@gmail.com" || qPostLive.PreLogin {
		t.Fatalf("expected confirmed fujigao20@gmail.com for post-login session, got %+v", qPostLive)
	}
	postRec, err := h.store.GetAgySessionAccount(context.Background(), aliceUser.ID, hostID, sidPostLogin)
	if err != nil || postRec.State != "confirmed" || postRec.Source != "probe" {
		t.Fatalf("expected post-login row persisted with source='probe', got rec=%+v err=%v", postRec, err)
	}
}

func TestAgyModelsQuotaScreenParserAndPassiveBind(t *testing.T) {
	now := time.Date(2026, 12, 31, 5, 4, 30, 0, time.UTC)
	screen := `
╵ Models & Quota

  Account: ihainan.ai@gmail.com

  GEMINI MODELS
    Models within this group: Gemini Neon, Gemini Carbon

    Weekly Limit Remaining
      [████░░░░░░░░░░░] 6.70%
      Refreshes in 1d 21h 17m

    Five Hour Limit Remaining
      [██████████████░] 97.59%
      Refreshes in 17m

  CLAUDE AND GPT MODELS
    Models within this group: Claude Opus 5.5, Claude Sonnet 5.5

    Weekly Limit Remaining
      [███████████████] 100.00%
    (1-18 of 33 lines)
`
	email, parsedQ, matched := parseAgyModelsQuotaScreen(screen, now)
	if !matched || email != "ihainan.ai@gmail.com" || !parsedQ.Known || len(parsedQ.Groups) != 2 {
		t.Fatalf("unexpected parseAgyModelsQuotaScreen: matched=%v email=%q q=%+v", matched, email, parsedQ)
	}
	g0 := parsedQ.Groups[0]
	if g0.Name != "Gemini Models" || g0.Weekly == nil || g0.Weekly.Used != 93.3 || g0.FiveHour == nil || g0.FiveHour.Used != 2.4 {
		t.Fatalf("unexpected Gemini group: %+v (w=%+v 5h=%+v)", g0, g0.Weekly, g0.FiveHour)
	}
	wantWeeklyReset := ((now.Unix() + 1*86400 + 21*3600 + 17*60) / 60) * 60
	want5hReset := ((now.Unix() + 17*60) / 60) * 60
	if g0.Weekly.ResetsAt != wantWeeklyReset || g0.FiveHour.ResetsAt != want5hReset {
		t.Fatalf("unexpected reset times: weekly=%d (want %d) 5h=%d (want %d)", g0.Weekly.ResetsAt, wantWeeklyReset, g0.FiveHour.ResetsAt, want5hReset)
	}
	g1 := parsedQ.Groups[1]
	if g1.Name != "Claude and GPT models" || g1.Weekly == nil || g1.Weekly.Used != 0 || g1.FiveHour != nil {
		t.Fatalf("unexpected Claude/GPT group: %+v (w=%+v 5h=%+v)", g1, g1.Weekly, g1.FiveHour)
	}

	// Verify observeAgyModelsQuotaScreen binds Source="screen", non-destructively merges
	// with existing snapshot (preserving Plan & scrolled-off 5h bucket), and flips
	// AccountMismatch=true on /conversation/quota when host is signed into fujigao20@gmail.com!
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	aliceUser, err := h.store.UserByName(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	h.srv.agyQuota.nowFn = func() time.Time { return now }
	h.store.SetClock(func() time.Time { return now })

	srv := h.sshServer(t.TempDir())
	rHost := alice.do("POST", "/api/hosts", map[string]any{
		"name": "screen-box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, rHost, http.StatusCreated, "create host")
	hostID := int64(rHost.json()["id"].(float64))
	rSess := alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, rSess, http.StatusCreated, "open session")
	sessID := rSess.json()["id"].(string)
	sess, err := h.terms.Get(aliceUser.ID, sessID)
	if err != nil {
		t.Fatal(err)
	}

	const sidOld = "33333333-cccc-4333-8333-333333333333"
	// Host is currently signed in as fujigao20@gmail.com.
	_, _ = h.store.UpsertAgyHostAuthState(context.Background(), aliceUser.ID, hostID, "fujigao20@gmail.com", false, "sig-fuji")
	// Pre-seed ihainan.ai@gmail.com snapshot with Plan and Claude/GPT 5h bucket (scrolled off screen).
	_ = h.srv.recordSubscriptionSnapshot(aliceUser.ID, "agy", "acct:ihainan.ai@gmail.com", "ihainan.ai@gmail.com", hostID, "screen-box", quotaInfo{
		Known:     true,
		UpdatedAt: now.Add(-30 * time.Minute).Unix(),
		Plan:      "Google AI Pro",
		Account:   "ihainan.ai@gmail.com",
		Groups: []quotaGroup{
			{Name: "Claude and GPT models", FiveHour: &quotaWindow{Used: 12.5, ResetsAt: now.Add(2 * time.Hour).Unix()}},
		},
	})

	obsEmail, mergedQ, ok := h.srv.observeAgyModelsQuotaScreen(context.Background(), sess, sidOld, "w1:p1", 6100, 300, screen)
	if !ok || obsEmail != "ihainan.ai@gmail.com" || mergedQ == nil || mergedQ.Plan != "Google AI Pro" {
		t.Fatalf("unexpected observeAgyModelsQuotaScreen: ok=%v email=%q q=%+v", ok, obsEmail, mergedQ)
	}
	// Verify scrolled-off Claude/GPT 5h bucket was preserved alongside newly parsed Weekly 0%!
	var claudeGrp *quotaGroup
	for i := range mergedQ.Groups {
		if mergedQ.Groups[i].Name == "Claude and GPT models" {
			claudeGrp = &mergedQ.Groups[i]
		}
	}
	if claudeGrp == nil || claudeGrp.FiveHour == nil || claudeGrp.FiveHour.Used != 12.5 || claudeGrp.Weekly == nil || claudeGrp.Weekly.Used != 0 {
		t.Fatalf("expected non-destructive merge preserving 5h=12.5%% and updating weekly=0%%, got %+v", claudeGrp)
	}

	rec, err := h.store.GetAgySessionAccount(context.Background(), aliceUser.ID, hostID, sidOld)
	if err != nil || rec.State != "confirmed" || rec.AccountEmail != "ihainan.ai@gmail.com" || rec.Source != "screen" {
		t.Fatalf("expected persisted source='screen' binding to ihainan.ai@gmail.com, got rec=%+v err=%v", rec, err)
	}

	// Verify ?cached=1 now immediately reports ihainan.ai@gmail.com with AccountMismatch=true!
	rQ := alice.do("GET", "/api/sessions/"+sessID+"/conversation/quota?session="+sidOld+"&agent=agy&cached=1", nil)
	mustStatus(t, rQ, http.StatusOK, "cached quota after screen bind")
	var gotQ quotaInfo
	if err := json.Unmarshal(rQ.Body, &gotQ); err != nil {
		t.Fatal(err)
	}
	if !gotQ.Known || gotQ.AccountState != "confirmed" || gotQ.Account != "ihainan.ai@gmail.com" || gotQ.HostAccount != "fujigao20@gmail.com" || !gotQ.AccountMismatch {
		t.Fatalf("expected confirmed ihainan.ai@gmail.com with account_mismatch=true against fujigao20@gmail.com, got %+v", gotQ)
	}
}
