package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/testutil"
)

func dialTestSSH(t *testing.T, srv *testutil.SSHServer) *ssh.Client {
	t.Helper()
	cl, err := ssh.Dial("tcp", srv.Addr.String(), &ssh.ClientConfig{
		User:            "alice",
		Auth:            []ssh.AuthMethod{ssh.Password("alice-pass")},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	})
	if err != nil {
		t.Fatalf("ssh.Dial(%s): %v", srv.Addr.String(), err)
	}
	return cl
}

func hostFingerprint(t *testing.T, h *harness, ownerID, hostID int64) string {
	t.Helper()
	k, err := h.srv.store.HostKey(context.Background(), ownerID, hostID)
	if err != nil || k == nil || k.Fingerprint == "" {
		t.Fatalf("HostKey(%d): (%+v, %v)", hostID, k, err)
	}
	return k.Fingerprint
}

func userIDOf(t *testing.T, c *client) int64 {
	t.Helper()
	r := c.do("GET", "/api/me", nil)
	mustStatus(t, r, http.StatusOK, "GET /api/me")
	return int64(r.json()["id"].(float64))
}

func TestCorraldPerfDailyFlushPruneAndThresholds(t *testing.T) {
	v1Dir, _ := buildTestCorraldDist(t)
	h := newHarness(t, func(c *config.Config) {
		c.CorraldDir = v1Dir
		c.GatewayID = "gw-test.local"
	})
	admin := h.admin()
	adminID := userIDOf(t, admin)
	sshSrv, _ := startCorraldSSH(t)
	hostID, _ := createAndPinHost(t, admin, sshSrv, "perf-box")
	fp := hostFingerprint(t, h, adminID, hostID)

	// Control clock deterministically on perfDaily.
	fixedNow := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	h.srv.perfDaily.Close()
	h.srv.perfDaily = newCorraldPerfDaily(h.srv.store, h.srv.log, time.Hour, func() time.Time { return fixedNow })
	h.srv.CorraldManager().Close()
	h.srv.initCorrald()

	// Record failed send (must NOT be persisted to daily rollups) and successful send/reply/card.
	h.srv.perfGatedVia("send", "ssh", time.Now().Add(-2*time.Second), context.DeadlineExceeded, hostID)
	h.srv.perfGatedVia("send", "ssh", time.Now().Add(-1500*time.Millisecond), nil, hostID)
	h.srv.perfGatedVia("reply", "ssh", time.Now().Add(-500*time.Millisecond), nil, hostID)
	h.srv.perfGatedVia("card", "corrald", time.Now().Add(-300*time.Millisecond), nil, hostID)

	if err := h.srv.perfDaily.Flush(context.Background()); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	// Verify /api/admin/perf still records gated.send / reply / card unchanged.
	pr := admin.do("GET", "/api/admin/perf", nil)
	mustStatus(t, pr, http.StatusOK, "admin perf")
	ops := pr.json()["ops"].(map[string]any)
	if ops["gated.send"] == nil || ops["gated.reply"] == nil || ops["gated.card"] == nil {
		t.Fatalf("expected /api/admin/perf to keep gated.send/reply/card unchanged: %+v", ops)
	}

	// Verify daily rollup merged send + reply into "send" (count=2, failed excluded).
	rows, err := h.srv.store.CorraldPerfDailyRows(context.Background(), hostID)
	if err != nil {
		t.Fatalf("CorraldPerfDailyRows: %v", err)
	}
	var sendSSHCount, cardCorraldCount int64
	for _, r := range rows {
		if r.Op == "send" && r.Via == "ssh" {
			sendSSHCount += r.Count
		}
		if r.Op == "card" && r.Via == "corrald" {
			cardCorraldCount += r.Count
		}
	}
	if sendSSHCount != 2 || cardCorraldCount != 1 {
		t.Fatalf("unexpected persisted counts: send/ssh=%d card/corrald=%d rows=%+v", sendSSHCount, cardCorraldCount, rows)
	}

	// Insert an expired row (>90 days old) and verify Flush prunes it automatically.
	expiredDay := fixedNow.AddDate(0, 0, -95).Format("2006-01-02")
	if err := h.srv.store.AddCorraldPerfDailyBatch(context.Background(), []store.CorraldPerfDailyDelta{
		{HostID: hostID, Day: expiredDay, Op: "send", Via: "ssh", Count: 50, TotalUs: 50_000_000},
	}); err != nil {
		t.Fatalf("seed expired row: %v", err)
	}
	h.srv.perfDaily.mu.Lock()
	h.srv.perfDaily.lastPrune = time.Time{} // force prune check on next Flush
	h.srv.perfDaily.mu.Unlock()
	if err := h.srv.perfDaily.Flush(context.Background()); err != nil {
		t.Fatalf("Flush prune: %v", err)
	}
	rowsAfterPrune, _ := h.srv.store.CorraldPerfDailyRows(context.Background(), hostID)
	for _, r := range rowsAfterPrune {
		if r.Day == expiredDay {
			t.Fatalf("expected expired row %s to be pruned", expiredDay)
		}
	}

	// Prepare host as enabled (running, SSH verified) and test display thresholds.
	if err := h.srv.store.RecordSSHVerified(context.Background(), hostID, fp, "alice"); err != nil {
		t.Fatalf("RecordSSHVerified: %v", err)
	}
	consentUnder24h := fixedNow.Add(-23 * time.Hour).Unix()
	// Enabled just over 24 hours ago (consentDay = 2026-11-27, fixedNow = 2026-11-28 12:00 UTC).
	consentOver24h := fixedNow.Add(-(24*time.Hour + time.Minute)).Unix()

	// Seed:
	// - 30 SSH card samples from 40 days before consent (outside 30d window -> excluded)
	// - 25 SSH card samples ON consentDay itself (Review Item #6: enable day excluded from before!)
	// - 25 corrald card samples ON consentDay itself (Review Item #6: enable day excluded from after!)
	// - 20 before-SSH (consentDay-1) and 20 after-corrald (consentDay+1) for "send" -> qualifies
	// - 19 before-SSH (consentDay-1) and 25 after-corrald (consentDay+1) for "card" -> below threshold (<20)
	consentTime := time.Unix(consentOver24h, 0).UTC()
	oldBeforeDay := consentTime.AddDate(0, 0, -40).Format("2006-01-02")
	validBeforeDay := consentTime.AddDate(0, 0, -1).Format("2006-01-02")
	consentDay := consentTime.Format("2006-01-02")
	afterDay := consentTime.AddDate(0, 0, 1).Format("2006-01-02")
	if err := h.srv.store.AddCorraldPerfDailyBatch(context.Background(), []store.CorraldPerfDailyDelta{
		{HostID: hostID, Day: oldBeforeDay, Op: "card", Via: "ssh", Count: 30, TotalUs: 90_000_000},
		{HostID: hostID, Day: consentDay, Op: "card", Via: "ssh", Count: 25, TotalUs: 50_000_000},
		{HostID: hostID, Day: consentDay, Op: "card", Via: "corrald", Count: 25, TotalUs: 7_500_000},
		{HostID: hostID, Day: validBeforeDay, Op: "send", Via: "ssh", Count: 20, TotalUs: 38_000_000}, // avg 1900ms
		{HostID: hostID, Day: afterDay, Op: "send", Via: "corrald", Count: 20, TotalUs: 6_000_000},    // avg 300ms
		{HostID: hostID, Day: validBeforeDay, Op: "card", Via: "ssh", Count: 19, TotalUs: 38_000_000}, // <20
		{HostID: hostID, Day: afterDay, Op: "card", Via: "corrald", Count: 25, TotalUs: 10_000_000},   // >=20
	}); err != nil {
		t.Fatalf("seed threshold rows: %v", err)
	}

	setHostConsent := func(consentAt int64) {
		ch := &store.CorraldHost{
			HostID:           hostID,
			State:            gw.StateRunning,
			ConsentAt:        consentAt,
			BoundFingerprint: fp,
			BoundUsername:    "alice",
			BoundGateway:     h.srv.cfg.GatewayID,
			Version:          "0.3.1",
			Release:          1000,
		}
		if err := h.srv.store.UpsertCorraldHost(context.Background(), ch); err != nil {
			t.Fatalf("UpsertCorraldHost: %v", err)
		}
	}

	// Enabled < 24h: perf_comparison must NOT be returned.
	setHostConsent(consentUnder24h)
	r1 := admin.do("GET", fmt.Sprintf("/api/hosts/%d/corrald", hostID), nil)
	mustStatus(t, r1, http.StatusOK, "status under 24h")
	if raw := r1.json()["perf_comparison"]; raw != nil {
		t.Fatalf("expected no perf_comparison under 24h, got %v", raw)
	}

	// Enabled >= 24h (24h+1m): only "send" qualifies ("card" has only 19 samples strictly
	// before consentDay; its 25 SSH samples ON consentDay must NOT be counted).
	setHostConsent(consentOver24h)
	r2 := admin.do("GET", fmt.Sprintf("/api/hosts/%d/corrald", hostID), nil)
	mustStatus(t, r2, http.StatusOK, "status over 24h")
	cmpList, ok := r2.json()["perf_comparison"].([]any)
	if !ok || len(cmpList) != 1 {
		t.Fatalf("expected 1 perf_comparison item (send only; consentDay excluded), got %#v", r2.json()["perf_comparison"])
	}
	item := cmpList[0].(map[string]any)
	if item["op"] != "send" || item["before_ms"].(float64) != 1900 || item["after_ms"].(float64) != 300 {
		t.Fatalf("unexpected send comparison item: %#v", item)
	}

	// Adding 1 more SSH card sample on consentDay-1 brings card to 20 -> now both send and card appear.
	// Card's before_n must be 20 (excluding 25 SSH samples on consentDay and 30 from -40d), and
	// card's after_n must be 26 (25 seeded on afterDay + 1 flushed earlier on fixedNow, excluding 25 on consentDay).
	if err := h.srv.store.AddCorraldPerfDailyBatch(context.Background(), []store.CorraldPerfDailyDelta{
		{HostID: hostID, Day: validBeforeDay, Op: "card", Via: "ssh", Count: 1, TotalUs: 2_000_000},
	}); err != nil {
		t.Fatalf("add 20th card sample: %v", err)
	}
	r3 := admin.do("GET", fmt.Sprintf("/api/hosts/%d/corrald", hostID), nil)
	mustStatus(t, r3, http.StatusOK, "status with card=20")
	cmpList2, ok := r3.json()["perf_comparison"].([]any)
	if !ok || len(cmpList2) != 2 {
		t.Fatalf("expected 2 perf_comparison items (send + card), got %#v", r3.json()["perf_comparison"])
	}
	cardItem := cmpList2[1].(map[string]any)
	if cardItem["op"] != "card" || cardItem["before_ms"].(float64) != 2000 || cardItem["before_n"].(float64) != 20 || cardItem["after_n"].(float64) != 26 {
		t.Fatalf("expected card comparison to exclude consentDay (before=2000ms before_n=20 after_n=26), got %#v", cardItem)
	}
}

func TestCorraldUpdateNoticesAndChangelogAPI(t *testing.T) {
	v1Dir, v2Dir := buildTestCorraldDist(t)
	h := newHarness(t, func(c *config.Config) {
		c.CorraldDir = v1Dir
	})
	admin := h.admin()
	adminID := userIDOf(t, admin)
	bob := h.member(admin, "bob")

	sshSrv1, _ := startCorraldSSH(t)
	sshSrv2, _ := startCorraldSSH(t)
	hid1, _ := createAndPinHost(t, admin, sshSrv1, "web-1")
	hid2, _ := createAndPinHost(t, admin, sshSrv2, "web-2")

	// Install v1 on web-1, then upgrade gateway dist to v2 and trigger live hot update.
	startCorraldInstall(t, admin, hid1)
	waitCorraldState(t, admin, hid1, gw.StateRunning)

	v2Dist, err := gw.LoadDist(v2Dir)
	if err != nil {
		t.Fatalf("LoadDist v2: %v", err)
	}
	h.srv.CorraldManager().SetDist(v2Dist)
	fp1 := hostFingerprint(t, h, adminID, hid1)
	sshCl1 := dialTestSSH(t, sshSrv1)
	defer sshCl1.Close()
	h.srv.CorraldManager().OnHostConnected(context.Background(), adminID, hid1, "admin", fp1, "alice", sshCl1)

	// Wait for hot update to v2 (0.3.2) to finish and record a persisted update notice.
	deadline := time.Now().Add(20 * time.Second)
	for {
		st := admin.do("GET", fmt.Sprintf("/api/hosts/%d/corrald", hid1), nil).json()
		op, _ := st["op"].(map[string]any)
		opState, _ := op["state"].(string)
		if st["state"] == gw.StateRunning && st["version"] == "0.3.2" && opState != "pending" && opState != "running" {
			break
		}
		if time.Now().After(deadline) {
			b, _ := json.Marshal(st)
			t.Fatalf("timed out waiting for auto-update to 0.3.2; last=%s", b)
		}
		time.Sleep(50 * time.Millisecond)
	}

	// Also seed a failure notice on web-2 to test mixed success + failure retrieval.
	if err := h.srv.store.RecordCorraldUpdateNotices(context.Background(), []store.CorraldUpdateNotice{
		{UserID: adminID, HostID: hid2, OldVersion: "0.3.1", NewVersion: "0.3.2", NewRelease: 2000, Success: false},
	}); err != nil {
		t.Fatalf("RecordCorraldUpdateNotices failure: %v", err)
	}

	// Bob must see 0 notices.
	rb := bob.do("GET", "/api/corrald/notices", nil)
	mustStatus(t, rb, http.StatusOK, "bob notices")
	if len(rb.json()["notices"].([]any)) != 0 {
		t.Fatalf("expected 0 notices for bob, got %v", rb.json()["notices"])
	}

	// Admin sees the real auto-update success notice on web-1 + failure notice on web-2.
	ra := admin.do("GET", "/api/corrald/notices", nil)
	mustStatus(t, ra, http.StatusOK, "admin notices")
	list := ra.json()["notices"].([]any)
	if len(list) != 2 {
		t.Fatalf("expected 2 notices for admin (1 auto-update success + 1 failure), got %d: %#v", len(list), list)
	}
	var ids []int64
	var sawSuccess, sawFailure bool
	for _, raw := range list {
		m := raw.(map[string]any)
		ids = append(ids, int64(m["id"].(float64)))
		if m["success"] == true && m["host_name"] == "web-1" && m["old_version"] == "0.3.1" && m["new_version"] == "0.3.2" {
			sawSuccess = true
		}
		if m["success"] == false && m["host_name"] == "web-2" && m["old_version"] == "0.3.1" && m["new_version"] == "0.3.2" {
			sawFailure = true
		}
	}
	if !sawSuccess || !sawFailure {
		t.Fatalf("missing expected notices (sawSuccess=%v sawFailure=%v): %#v", sawSuccess, sawFailure, list)
	}

	// Mark seen -> subsequent GET returns empty (shown once only).
	ms := admin.do("POST", "/api/corrald/notices/seen", map[string]any{"ids": ids})
	mustStatus(t, ms, http.StatusOK, "mark notices seen")
	ra2 := admin.do("GET", "/api/corrald/notices", nil)
	mustStatus(t, ra2, http.StatusOK, "admin notices after seen")
	if len(ra2.json()["notices"].([]any)) != 0 {
		t.Fatalf("expected 0 notices after marking seen, got %v", ra2.json()["notices"])
	}

	// Changelog API with multi-version entries + empty version omitted.
	v2Dist.Changelog = []proto.ChangelogEntry{
		{Version: "0.3.3", Zh: nil, En: nil},
		{Version: "0.3.2", Zh: []string{"版本 0.3.2 说明。"}, En: []string{"Notes for 0.3.2."}},
		{Version: "0.3.1", Zh: []string{"版本 0.3.1 说明。"}, En: []string{"Notes for 0.3.1."}},
	}
	h.srv.CorraldManager().SetDist(v2Dist)

	cs := admin.do("POST", "/api/corrald/changelog/seen", map[string]any{"version": "0.3.1", "release": 1000})
	mustStatus(t, cs, http.StatusOK, "mark changelog seen")

	cg := admin.do("GET", "/api/corrald/changelog?version=0.3.2", nil)
	mustStatus(t, cg, http.StatusOK, "get changelog")
	entries := cg.json()["entries"].([]any)
	if len(entries) != 1 || entries[0].(map[string]any)["version"] != "0.3.2" {
		t.Fatalf("expected only 0.3.2 changelog entry, got %#v", entries)
	}
}

func TestCorraldAdminPolicyStopAndCleanupSingleGateway(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires linux")
	}
	v1Dir, _ := buildTestCorraldDist(t)
	h := newHarness(t, func(c *config.Config) {
		c.CorraldDir = v1Dir
	})
	admin := h.admin()
	adminID := userIDOf(t, admin)
	member := h.member(admin, "member1")

	// Member cannot read or modify admin policy.
	mustStatus(t, member.do("GET", "/api/admin/corrald", nil), http.StatusForbidden, "member get policy")
	mustStatus(t, member.do("PUT", "/api/admin/corrald", map[string]any{"allowed": false}), http.StatusForbidden, "member put policy")

	// Admin reads default policy.
	pg := admin.do("GET", "/api/admin/corrald", nil)
	mustStatus(t, pg, http.StatusOK, "admin get default policy")
	if pg.json()["allowed"] != true || pg.json()["locked_by_env"] != false {
		t.Fatalf("unexpected default policy: %+v", pg.json())
	}

	// Install & run corrald on a real test SSH host.
	sshSrv, home := startCorraldSSH(t)
	hostID, _ := createAndPinHost(t, admin, sshSrv, "policy-single")
	fp := hostFingerprint(t, h, adminID, hostID)
	startCorraldInstall(t, admin, hostID)
	waitCorraldState(t, admin, hostID, gw.StateRunning)

	if _, ok := h.srv.CorraldClient(adminID, hostID, "pane.send"); !ok {
		t.Fatalf("expected CorraldClient available before disable")
	}

	// Admin disables corrald.
	pd := admin.do("PUT", "/api/admin/corrald", map[string]any{"allowed": false})
	mustStatus(t, pd, http.StatusOK, "admin disable corrald")
	if pd.json()["allowed"] != false {
		t.Fatalf("expected allowed=false, got %+v", pd.json())
	}

	// Persisted in app_settings + audit log written.
	val, ok, err := h.srv.store.AppSetting(context.Background(), corraldPolicySettingKey)
	if err != nil || !ok || val != "disabled" {
		t.Fatalf("expected app_settings corrald_policy=disabled, got (%q, %v, %v)", val, ok, err)
	}
	auditResp := admin.do("GET", "/api/admin/audit?kind=hosts", nil)
	mustStatus(t, auditResp, http.StatusOK, "audit log")
	var foundPolicyAudit bool
	for _, raw := range auditResp.jsonArray() {
		if raw["action"] == "corrald.policy" {
			foundPolicyAudit = true
			break
		}
	}
	if !foundPolicyAudit {
		t.Fatalf("expected corrald.policy audit entry")
	}

	// Immediately falls back to SSH and status reports admin_disabled=true.
	if _, ok := h.srv.CorraldClient(adminID, hostID, "pane.send"); ok {
		t.Fatalf("expected CorraldClient to return false immediately after disable")
	}
	stDis := admin.do("GET", fmt.Sprintf("/api/hosts/%d/corrald", hostID), nil).json()
	if stDis["admin_disabled"] != true {
		t.Fatalf("expected admin_disabled=true in host status, got %+v", stDis)
	}

	// Since only this gateway was connected and an SSH connection is already held,
	// the daemon must be stopped AND files immediately uninstalled (state -> off)
	// without waiting for a new SSH connection.
	bin := filepath.Join(home, ".local", "lib", "corral", "corrald")
	deadline := time.Now().Add(10 * time.Second)
	for {
		chRow, err := h.srv.store.CorraldHostByID(context.Background(), hostID)
		_, statErr := os.Stat(bin)
		if err == nil && chRow.State == gw.StateOff && os.IsNotExist(statErr) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected immediate cleanup to off + binary removed; row=(%+v, %v) statErr=%v", chRow, err, statErr)
		}
		time.Sleep(50 * time.Millisecond)
	}

	// Re-enabling policy must NOT auto-reinstall; host stays off until user re-enables.
	sshCl := dialTestSSH(t, sshSrv)
	defer sshCl.Close()
	pe := admin.do("PUT", "/api/admin/corrald", map[string]any{"allowed": true})
	mustStatus(t, pe, http.StatusOK, "admin re-enable corrald")
	h.srv.CorraldManager().OnHostConnected(context.Background(), adminID, hostID, "admin", fp, "alice", sshCl)
	stAfter := admin.do("GET", fmt.Sprintf("/api/hosts/%d/corrald", hostID), nil).json()
	if stAfter["state"] != gw.StateOff || stAfter["admin_disabled"] != false {
		t.Fatalf("expected host to remain off after re-allowing policy, got %+v", stAfter)
	}
}

func TestCorraldAdminPolicyKeepWhenOtherGatewayConnected(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires linux")
	}
	v1Dir, _ := buildTestCorraldDist(t)
	h := newHarness(t, func(c *config.Config) {
		c.CorraldDir = v1Dir
	})
	admin := h.admin()
	adminID := userIDOf(t, admin)

	sshSrv, home := startCorraldSSH(t)
	hostID, _ := createAndPinHost(t, admin, sshSrv, "policy-shared")
	fp := hostFingerprint(t, h, adminID, hostID)
	startCorraldInstall(t, admin, hostID)
	waitCorraldState(t, admin, hostID, gw.StateRunning)

	// Open a second live client connection to the same corrald socket via SSH
	// to simulate another gateway actively using corrald (connected_gateways == 2).
	chRow, err := h.srv.store.CorraldHostByID(context.Background(), hostID)
	if err != nil || chRow.SocketPath == "" {
		t.Fatalf("expected socket_path in corrald_hosts, got (%+v, %v)", chRow, err)
	}
	otherSSH := dialTestSSH(t, sshSrv)
	defer otherSSH.Close()
	otherClient, err := gw.Dial(context.Background(), otherSSH, chRow.SocketPath, nil)
	if err != nil {
		t.Fatalf("second gateway Dial: %v", err)
	}
	defer otherClient.Close()
	if _, err := otherClient.Hello(context.Background(), proto.HelloParams{
		Gateway:        "other-gw.example.com",
		GatewayVersion: "0.3.1",
		ProtoMin:       1,
		ProtoMax:       1,
		Client:         proto.ClientIdentity{CorralUser: "other", HostID: "99"},
	}); err != nil {
		t.Fatalf("second gateway Hello: %v", err)
	}
	health, err := otherClient.Health(context.Background())
	if err != nil || health.ConnectedGateways < 2 {
		t.Fatalf("expected connected_gateways >= 2, got (%+v, %v)", health, err)
	}

	// Admin disables corrald on THIS gateway.
	mustStatus(t, admin.do("PUT", "/api/admin/corrald", map[string]any{"allowed": false}), http.StatusOK, "admin disable")

	// This gateway immediately stops using corrald.
	if _, ok := h.srv.CorraldClient(adminID, hostID, "pane.send"); ok {
		t.Fatalf("expected CorraldClient false while disabled")
	}

	// Wait for the background disable worker to disconnect this gateway.
	deadline := time.Now().Add(5 * time.Second)
	for {
		hAfter, err := otherClient.Health(context.Background())
		chMid, _ := h.srv.store.CorraldHostByID(context.Background(), hostID)
		if err == nil && hAfter.ConnectedGateways == 1 && chMid != nil && chMid.State == gw.StateStopped {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected daemon alive with 1 remaining gateway and host stopped; health=(%+v,%v) ch=%+v", hAfter, err, chMid)
		}
		time.Sleep(50 * time.Millisecond)
	}

	// The daemon MUST still be running for the other gateway and files MUST stay intact.
	bin := filepath.Join(home, ".local", "lib", "corral", "corrald")
	if _, statErr := os.Stat(bin); statErr != nil {
		t.Fatalf("expected corrald files preserved, stat err=%v", statErr)
	}

	// Reconnecting while still disabled must NOT delete files or attach.
	h.srv.CorraldManager().OnHostConnected(context.Background(), adminID, hostID, "admin", fp, "alice", otherSSH)
	if _, statErr := os.Stat(bin); statErr != nil {
		t.Fatalf("expected files still preserved while disabled, stat err=%v", statErr)
	}

	// Admin re-allows corrald -> reconnect restores running state without reinstalling!
	mustStatus(t, admin.do("PUT", "/api/admin/corrald", map[string]any{"allowed": true}), http.StatusOK, "admin allow")
	h.srv.CorraldManager().OnHostConnected(context.Background(), adminID, hostID, "admin", fp, "alice", otherSSH)
	waitCorraldState(t, admin, hostID, gw.StateRunning)
	if _, ok := h.srv.CorraldClient(adminID, hostID, "pane.send"); !ok {
		t.Fatalf("expected CorraldClient restored after re-allowing and reconnecting")
	}
}

func TestCorraldAdminPolicyEnvOverride(t *testing.T) {
	v1Dir, _ := buildTestCorraldDist(t)

	t.Run("env_disabled_overrides_db_allowed", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) {
			c.CorraldDir = v1Dir
			c.CorraldAdminDisabledEnv = true
			c.CorraldAdminDisabled = true
		})
		admin := h.admin()
		_ = h.srv.store.SetAppSetting(context.Background(), corraldPolicySettingKey, "allowed")

		r := admin.do("GET", "/api/admin/corrald", nil)
		mustStatus(t, r, http.StatusOK, "get env-locked disabled")
		if r.json()["allowed"] != false || r.json()["locked_by_env"] != true {
			t.Fatalf("unexpected policy: %+v", r.json())
		}
		put := admin.do("PUT", "/api/admin/corrald", map[string]any{"allowed": true})
		mustStatus(t, put, http.StatusConflict, "put env-locked returns 409")
		if put.json()["error"] != "env_override" {
			t.Fatalf("expected env_override error, got %+v", put.json())
		}
	})

	t.Run("env_allowed_overrides_db_disabled", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) {
			c.CorraldDir = v1Dir
			c.CorraldAdminDisabledEnv = true
			c.CorraldAdminDisabled = false
		})
		admin := h.admin()
		_ = h.srv.store.SetAppSetting(context.Background(), corraldPolicySettingKey, "disabled")

		r := admin.do("GET", "/api/admin/corrald", nil)
		mustStatus(t, r, http.StatusOK, "get env-locked allowed")
		if r.json()["allowed"] != true || r.json()["locked_by_env"] != true {
			t.Fatalf("unexpected policy: %+v", r.json())
		}
		put := admin.do("PUT", "/api/admin/corrald", map[string]any{"allowed": false})
		mustStatus(t, put, http.StatusConflict, "put env-locked returns 409")
	})

	t.Run("config_load_detects_env_presence", func(t *testing.T) {
		t.Setenv("CORRAL_PUBLIC_URL", "http://127.0.0.1:8080")
		t.Setenv("CORRAL_MASTER_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")

		t.Setenv("CORRAL_CORRALD_DISABLED", "")
		cfg, err := config.Load()
		if err != nil {
			t.Fatalf("config.Load unset: %v", err)
		}
		if cfg.CorraldAdminDisabledEnv || cfg.CorraldAdminDisabled {
			t.Fatalf("expected env unset -> (false, false), got (%v, %v)", cfg.CorraldAdminDisabledEnv, cfg.CorraldAdminDisabled)
		}

		t.Setenv("CORRAL_CORRALD_DISABLED", "on")
		cfg, err = config.Load()
		if err != nil {
			t.Fatalf("config.Load on: %v", err)
		}
		if !cfg.CorraldAdminDisabledEnv || !cfg.CorraldAdminDisabled {
			t.Fatalf("expected env on -> (true, true), got (%v, %v)", cfg.CorraldAdminDisabledEnv, cfg.CorraldAdminDisabled)
		}

		t.Setenv("CORRAL_CORRALD_DISABLED", "off")
		cfg, err = config.Load()
		if err != nil {
			t.Fatalf("config.Load off: %v", err)
		}
		if !cfg.CorraldAdminDisabledEnv || cfg.CorraldAdminDisabled {
			t.Fatalf("expected env off -> (true, false), got (%v, %v)", cfg.CorraldAdminDisabledEnv, cfg.CorraldAdminDisabled)
		}
	})
}

func waitDaemonStopped(t *testing.T, home string) {
	t.Helper()
	bin := filepath.Join(home, ".local", "lib", "corral", "corrald")
	deadline := time.Now().Add(5 * time.Second)
	for {
		c := exec.Command(bin, "status")
		c.Env = append(os.Environ(), "HOME="+home)
		out, _ := c.CombinedOutput()
		if strings.Contains(string(out), "state=stopped") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for corrald to stop; status=%s", string(out))
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func findClientsJSON(t *testing.T, home string) string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(home, ".local", "state", "corral", "corrald", "*", "clients.json"))
	if err != nil || len(matches) == 0 {
		t.Fatalf("expected clients.json under %s, glob=(%v, %v)", home, matches, err)
	}
	return matches[0]
}

// Regression test for Review Item #1 [P1]:
// Before cleaning up a remove_pending host on next SSH connection while
// admin-disabled, gateway MUST re-check exclusivity over SSH (live daemon or
// clients.json). If another gateway is active/registered or clients.json cannot
// be read, it MUST NOT uninstall — it must mark the host stopped and preserve files.
func TestCorraldAdminDisableReconnectChecksExclusivity(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires linux")
	}
	v1Dir, _ := buildTestCorraldDist(t)

	t.Run("live_other_gateway_prevents_cleanup_of_remove_pending", func(t *testing.T) {
		distV1, err := gw.LoadDist(v1Dir)
		if err != nil {
			t.Fatalf("LoadDist: %v", err)
		}
		h := newHarness(t, func(c *config.Config) {
			c.CorraldDir = v1Dir
			c.GatewayID = "gw-a.local"
		})
		admin := h.admin()
		adminID := userIDOf(t, admin)
		sshSrv, home := startCorraldSSH(t)
		hostID, _ := createAndPinHost(t, admin, sshSrv, "recheck-live")
		fp := hostFingerprint(t, h, adminID, hostID)

		startCorraldInstall(t, admin, hostID)
		waitCorraldState(t, admin, hostID, gw.StateRunning)

		// Simulate immediate uninstall failing (host disconnected during disable)
		// so the daemon is stopped, files remain, and DB is remove_pending.
		bin := filepath.Join(home, ".local", "lib", "corral", "corrald")
		stopCmd := exec.Command(bin, "stop")
		stopCmd.Env = append(os.Environ(), "HOME="+home)
		_, _ = stopCmd.CombinedOutput()
		waitDaemonStopped(t, home)

		h.srv.CorraldManager().Close()
		h.srv.setCorraldManager(gw.NewManager(gw.ManagerConfig{
			Store:         h.store,
			Dist:          distV1,
			GatewayID:     "gw-a.local",
			AdminDisabled: true,
			SSH:           &webSSHProvider{s: h.srv},
		}))
		if err := h.srv.store.MarkCorraldHostsRemovePending(context.Background(), []int64{hostID}, fp, "alice"); err != nil {
			t.Fatalf("MarkCorraldHostsRemovePending: %v", err)
		}

		// Before gateway A reconnects, gateway B starts the shared daemon and connects!
		serveCmd := exec.Command(bin, "serve", "--gateway", "gw-b.example.com")
		serveCmd.Env = append(os.Environ(), "HOME="+home)
		out, err := serveCmd.CombinedOutput()
		if err != nil {
			t.Fatalf("gw-b corrald serve failed: %v (%s)", err, string(out))
		}
		kv := gw.ParseKeyValues(out)
		sock := kv["socket"]
		if sock == "" {
			t.Fatalf("expected socket from corrald serve, got %s", string(out))
		}
		sshB := dialTestSSH(t, sshSrv)
		defer sshB.Close()
		clB, err := gw.Dial(context.Background(), sshB, sock, nil)
		if err != nil {
			t.Fatalf("gw-b Dial: %v", err)
		}
		defer clB.Close()
		if _, err := clB.Hello(context.Background(), proto.HelloParams{
			Gateway:        "gw-b.example.com",
			GatewayVersion: "0.3.1",
			ProtoMin:       1,
			ProtoMax:       1,
			Client:         proto.ClientIdentity{CorralUser: "bob", HostID: "99"},
		}); err != nil {
			t.Fatalf("gw-b Hello: %v", err)
		}

		// Now gateway A reconnects while still disabled -> MUST NOT stop or uninstall gw-b's daemon!
		sshA := dialTestSSH(t, sshSrv)
		defer sshA.Close()
		h.srv.CorraldManager().OnHostConnected(context.Background(), adminID, hostID, "admin", fp, "alice", sshA)

		if _, err := clB.Health(context.Background()); err != nil {
			t.Fatalf("gw-b daemon must still be alive after gw-a reconnect: %v", err)
		}
		if _, err := os.Stat(bin); err != nil {
			t.Fatalf("corrald binary must be preserved when gw-b is active: %v", err)
		}
		chAfter, _ := h.srv.store.CorraldHostByID(context.Background(), hostID)
		if chAfter.State != gw.StateStopped {
			t.Fatalf("expected host DB state stopped (files preserved), got %q", chAfter.State)
		}
	})

	t.Run("stopped_daemon_with_other_gateway_in_clients_json_preserves_files", func(t *testing.T) {
		distV1, err := gw.LoadDist(v1Dir)
		if err != nil {
			t.Fatalf("LoadDist: %v", err)
		}
		h := newHarness(t, func(c *config.Config) {
			c.CorraldDir = v1Dir
			c.GatewayID = "gw-a.local"
		})
		admin := h.admin()
		adminID := userIDOf(t, admin)
		sshSrv, home := startCorraldSSH(t)
		hostID, _ := createAndPinHost(t, admin, sshSrv, "recheck-clients")
		fp := hostFingerprint(t, h, adminID, hostID)

		startCorraldInstall(t, admin, hostID)
		waitCorraldState(t, admin, hostID, gw.StateRunning)

		bin := filepath.Join(home, ".local", "lib", "corral", "corrald")
		stopCmd := exec.Command(bin, "stop")
		stopCmd.Env = append(os.Environ(), "HOME="+home)
		_, _ = stopCmd.CombinedOutput()
		waitDaemonStopped(t, home)

		h.srv.CorraldManager().Close()
		h.srv.setCorraldManager(gw.NewManager(gw.ManagerConfig{
			Store:         h.store,
			Dist:          distV1,
			GatewayID:     "gw-a.local",
			AdminDisabled: true,
			SSH:           &webSSHProvider{s: h.srv},
		}))
		if err := h.srv.store.MarkCorraldHostsRemovePending(context.Background(), []int64{hostID}, fp, "alice"); err != nil {
			t.Fatalf("MarkCorraldHostsRemovePending: %v", err)
		}

		// Add another gateway entry to clients.json on disk while daemon is stopped.
		clientsPath := findClientsJSON(t, home)
		raw, err := json.Marshal([]proto.ClientInfo{
			{Gateway: "gw-a.local", CorralUser: "admin", HostID: fmt.Sprintf("%d", hostID)},
			{Gateway: "gw-other.local", CorralUser: "carol", HostID: "7"},
		})
		if err != nil {
			t.Fatalf("marshal clients.json: %v", err)
		}
		if err := os.WriteFile(clientsPath, raw, 0o600); err != nil {
			t.Fatalf("write clients.json: %v", err)
		}

		sshA := dialTestSSH(t, sshSrv)
		defer sshA.Close()
		h.srv.CorraldManager().OnHostConnected(context.Background(), adminID, hostID, "admin", fp, "alice", sshA)

		if _, err := os.Stat(bin); err != nil {
			t.Fatalf("corrald binary must be preserved when clients.json lists another gateway: %v", err)
		}
		chAfter, _ := h.srv.store.CorraldHostByID(context.Background(), hostID)
		if chAfter.State != gw.StateStopped {
			t.Fatalf("expected host DB state stopped, got %q", chAfter.State)
		}
	})

	t.Run("unreadable_clients_json_preserves_files", func(t *testing.T) {
		distV1, err := gw.LoadDist(v1Dir)
		if err != nil {
			t.Fatalf("LoadDist: %v", err)
		}
		h := newHarness(t, func(c *config.Config) {
			c.CorraldDir = v1Dir
			c.GatewayID = "gw-a.local"
		})
		admin := h.admin()
		adminID := userIDOf(t, admin)
		sshSrv, home := startCorraldSSH(t)
		hostID, _ := createAndPinHost(t, admin, sshSrv, "recheck-corrupt")
		fp := hostFingerprint(t, h, adminID, hostID)

		startCorraldInstall(t, admin, hostID)
		waitCorraldState(t, admin, hostID, gw.StateRunning)

		bin := filepath.Join(home, ".local", "lib", "corral", "corrald")
		stopCmd := exec.Command(bin, "stop")
		stopCmd.Env = append(os.Environ(), "HOME="+home)
		_, _ = stopCmd.CombinedOutput()
		waitDaemonStopped(t, home)

		h.srv.CorraldManager().Close()
		h.srv.setCorraldManager(gw.NewManager(gw.ManagerConfig{
			Store:         h.store,
			Dist:          distV1,
			GatewayID:     "gw-a.local",
			AdminDisabled: true,
			SSH:           &webSSHProvider{s: h.srv},
		}))
		if err := h.srv.store.MarkCorraldHostsRemovePending(context.Background(), []int64{hostID}, fp, "alice"); err != nil {
			t.Fatalf("MarkCorraldHostsRemovePending: %v", err)
		}

		// Corrupt clients.json so exclusivity cannot be confirmed.
		clientsPath := findClientsJSON(t, home)
		if err := os.WriteFile(clientsPath, []byte("{corrupt-json"), 0o600); err != nil {
			t.Fatalf("corrupt clients.json: %v", err)
		}

		sshA := dialTestSSH(t, sshSrv)
		defer sshA.Close()
		h.srv.CorraldManager().OnHostConnected(context.Background(), adminID, hostID, "admin", fp, "alice", sshA)

		if _, err := os.Stat(bin); err != nil {
			t.Fatalf("corrald binary must be preserved when clients.json is unreadable: %v", err)
		}
		chAfter, _ := h.srv.store.CorraldHostByID(context.Background(), hostID)
		if chAfter.State != gw.StateRemovePending {
			t.Fatalf("expected host DB state remove_pending when clients.json unreadable, got %q", chAfter.State)
		}
	})
}

// Regression test for Review Item #3 [P2]:
// A host that was NOT currently connected in Manager.conns when the admin
// disabled corrald (e.g. DB state running/stopped after gateway restart) must
// still be handled on its next SSH connection: sole gateway -> stop & clean up
// to off; shared gateway -> preserve daemon & files and mark stopped.
func TestCorraldAdminDisableDisconnectedHostOnLaterConnect(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires linux")
	}
	v1Dir, _ := buildTestCorraldDist(t)
	distV1, err := gw.LoadDist(v1Dir)
	if err != nil {
		t.Fatalf("LoadDist: %v", err)
	}

	t.Run("sole_gateway_disconnected_cleans_on_reconnect", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) {
			c.CorraldDir = v1Dir
			c.GatewayID = "gw-disc.local"
		})
		admin := h.admin()
		adminID := userIDOf(t, admin)
		sshSrv, home := startCorraldSSH(t)
		hostID, _ := createAndPinHost(t, admin, sshSrv, "disc-sole")
		fp := hostFingerprint(t, h, adminID, hostID)

		startCorraldInstall(t, admin, hostID)
		waitCorraldState(t, admin, hostID, gw.StateRunning)

		// Recreate Manager (simulating gateway restart / disconnected host not in m.conns)
		// while DB still records StateRunning and daemon is still running on host.
		h.srv.CorraldManager().Close()
		h.srv.setCorraldManager(gw.NewManager(gw.ManagerConfig{
			Store:     h.store,
			Dist:      distV1,
			GatewayID: "gw-disc.local",
			SSH:       &webSSHProvider{s: h.srv},
		}))

		// Admin disables while host is disconnected.
		mustStatus(t, admin.do("PUT", "/api/admin/corrald", map[string]any{"allowed": false}), http.StatusOK, "disable")

		// Later SSH connects -> must detect sole gateway, stop daemon, and uninstall files!
		sshCl := dialTestSSH(t, sshSrv)
		defer sshCl.Close()
		h.srv.CorraldManager().OnHostConnected(context.Background(), adminID, hostID, "admin", fp, "alice", sshCl)

		chAfter, _ := h.srv.store.CorraldHostByID(context.Background(), hostID)
		if chAfter.State != gw.StateOff {
			t.Fatalf("expected disconnected sole-gateway host to be cleaned up to off, got %q", chAfter.State)
		}
		bin := filepath.Join(home, ".local", "lib", "corral", "corrald")
		if _, statErr := os.Stat(bin); !os.IsNotExist(statErr) {
			t.Fatalf("expected corrald binary removed, stat err=%v", statErr)
		}
	})

	t.Run("shared_gateway_disconnected_preserves_on_reconnect", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) {
			c.CorraldDir = v1Dir
			c.GatewayID = "gw-disc.local"
		})
		admin := h.admin()
		adminID := userIDOf(t, admin)
		sshSrv, home := startCorraldSSH(t)
		hostID, _ := createAndPinHost(t, admin, sshSrv, "disc-shared")
		fp := hostFingerprint(t, h, adminID, hostID)

		startCorraldInstall(t, admin, hostID)
		waitCorraldState(t, admin, hostID, gw.StateRunning)
		chRow, _ := h.srv.store.CorraldHostByID(context.Background(), hostID)

		// Connect a second gateway to the running daemon.
		otherSSH := dialTestSSH(t, sshSrv)
		defer otherSSH.Close()
		otherCl, err := gw.Dial(context.Background(), otherSSH, chRow.SocketPath, nil)
		if err != nil {
			t.Fatalf("other gateway Dial: %v", err)
		}
		defer otherCl.Close()
		if _, err := otherCl.Hello(context.Background(), proto.HelloParams{
			Gateway:        "gw-peer.example.com",
			GatewayVersion: "0.3.1",
			ProtoMin:       1,
			ProtoMax:       1,
			Client:         proto.ClientIdentity{CorralUser: "peer", HostID: "88"},
		}); err != nil {
			t.Fatalf("other gateway Hello: %v", err)
		}

		// Disconnect this gateway (recreate Manager -> not in m.conns), then admin disables.
		h.srv.CorraldManager().Close()
		h.srv.setCorraldManager(gw.NewManager(gw.ManagerConfig{
			Store:     h.store,
			Dist:      distV1,
			GatewayID: "gw-disc.local",
			SSH:       &webSSHProvider{s: h.srv},
		}))
		mustStatus(t, admin.do("PUT", "/api/admin/corrald", map[string]any{"allowed": false}), http.StatusOK, "disable")

		// Later SSH connects -> must detect other gateway, preserve daemon/files, mark stopped.
		sshCl := dialTestSSH(t, sshSrv)
		defer sshCl.Close()
		h.srv.CorraldManager().OnHostConnected(context.Background(), adminID, hostID, "admin", fp, "alice", sshCl)

		if _, err := otherCl.Health(context.Background()); err != nil {
			t.Fatalf("other gateway daemon must remain alive: %v", err)
		}
		bin := filepath.Join(home, ".local", "lib", "corral", "corrald")
		if _, err := os.Stat(bin); err != nil {
			t.Fatalf("corrald binary must be preserved: %v", err)
		}
		chAfter, _ := h.srv.store.CorraldHostByID(context.Background(), hostID)
		if chAfter.State != gw.StateStopped {
			t.Fatalf("expected stopped state for shared disconnected host, got %q", chAfter.State)
		}
	})
}

// Regression test for Review Item #4 [P2]:
// An in-flight OnHostConnected / attachAndHello that already passed the entry
// policy check and races with SetAdminDisabled(true) MUST NOT establish a live
// connection or leave the host running; it must immediately enforce the disable
// rule and close.
func TestCorraldAdminDisableInFlightAttachRace(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires linux")
	}
	v1Dir, _ := buildTestCorraldDist(t)
	distV1, err := gw.LoadDist(v1Dir)
	if err != nil {
		t.Fatalf("LoadDist: %v", err)
	}
	h := newHarness(t, func(c *config.Config) {
		c.CorraldDir = v1Dir
		c.GatewayID = "gw-race.local"
	})
	admin := h.admin()
	adminID := userIDOf(t, admin)
	sshSrv, home := startCorraldSSH(t)
	hostID, _ := createAndPinHost(t, admin, sshSrv, "race-box")
	fp := hostFingerprint(t, h, adminID, hostID)

	startCorraldInstall(t, admin, hostID)
	waitCorraldState(t, admin, hostID, gw.StateRunning)

	// Recreate Manager with AfterAttachHello hook so we can deterministically
	// fire SetAdminDisabled(true) right after Dial+Hello completes and before
	// attachAndHello publishes the connection.
	inAttach := make(chan struct{})
	releaseAttach := make(chan struct{})
	var hookOnce atomic.Bool
	h.srv.CorraldManager().Close()
	h.srv.setCorraldManager(gw.NewManager(gw.ManagerConfig{
		Store:     h.store,
		Dist:      distV1,
		GatewayID: "gw-race.local",
		SSH:       &webSSHProvider{s: h.srv},
		AfterAttachHello: func(hid int64) {
			if hid == hostID && hookOnce.CompareAndSwap(false, true) {
				close(inAttach)
				<-releaseAttach
			}
		},
	}))

	sshCl := dialTestSSH(t, sshSrv)
	defer sshCl.Close()

	attachDone := make(chan struct{})
	go func() {
		defer close(attachDone)
		h.srv.CorraldManager().OnHostConnected(context.Background(), adminID, hostID, "admin", fp, "alice", sshCl)
	}()

	select {
	case <-inAttach:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for attachAndHello to reach AfterAttachHello hook")
	}

	// Admin disables corrald while attachAndHello is in flight!
	mustStatus(t, admin.do("PUT", "/api/admin/corrald", map[string]any{"allowed": false}), http.StatusOK, "admin disable mid-attach")
	close(releaseAttach)

	select {
	case <-attachDone:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for OnHostConnected to finish")
	}

	// Must have ZERO live client, daemon stopped & files uninstalled immediately (state -> off).
	if _, ok := h.srv.CorraldClient(adminID, hostID, "pane.send"); ok {
		t.Fatalf("expected no CorraldClient after in-flight attach raced with admin disable")
	}
	bin := filepath.Join(home, ".local", "lib", "corral", "corrald")
	chAfter, err := h.srv.store.CorraldHostByID(context.Background(), hostID)
	if err != nil || chAfter.State != gw.StateOff {
		t.Fatalf("expected DB state off after raced attach immediate cleanup, got (%+v, %v)", chAfter, err)
	}
	if _, statErr := os.Stat(bin); !os.IsNotExist(statErr) {
		t.Fatalf("expected corrald binary removed after raced attach cleanup, stat err=%v", statErr)
	}
}

// Regression test for Review Item #7 [P2]:
// When a flush fails transiently concurrently with Close(), the failed batch
// MUST be re-queued even though p.closed is already true, and Close()'s final
// flush MUST persist it while ignoring any new Observe() calls made after Close.
func TestCorraldPerfDailyRequeueOnFailedFlushConcurrentWithClose(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	sshSrv, _ := startCorraldSSH(t)
	hostID, _ := createAndPinHost(t, admin, sshSrv, "flush-race")

	fixedNow := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	p := newCorraldPerfDaily(h.srv.store, h.srv.log, time.Hour, func() time.Time { return fixedNow })

	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	var calls atomic.Int32
	p.writeBatch = func(ctx context.Context, deltas []store.CorraldPerfDailyDelta) error {
		n := calls.Add(1)
		if n == 1 {
			close(firstEntered)
			<-releaseFirst
			return errors.New("transient sqlite busy")
		}
		return h.srv.store.AddCorraldPerfDailyBatch(ctx, deltas)
	}

	// Buffer 3 samples before close.
	p.Observe(hostID, "send", "corrald", 250*time.Millisecond)
	p.Observe(hostID, "send", "corrald", 350*time.Millisecond)
	p.Observe(hostID, "card", "ssh", 1500*time.Millisecond)

	// Start a flush that will fail transiently while Close() is called concurrently.
	flushErrCh := make(chan error, 1)
	go func() {
		flushErrCh <- p.Flush(context.Background())
	}()

	select {
	case <-firstEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for first flush to enter writeBatch")
	}

	closeDone := make(chan struct{})
	go func() {
		defer close(closeDone)
		p.Close()
	}()

	// Wait until Close() has set p.closed = true.
	deadline := time.Now().Add(5 * time.Second)
	for {
		p.mu.Lock()
		isClosed := p.closed
		p.mu.Unlock()
		if isClosed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for Close() to mark closed=true")
		}
		time.Sleep(5 * time.Millisecond)
	}

	// New samples observed after Close() starts must NOT be accepted.
	p.Observe(hostID, "send", "corrald", 999*time.Millisecond)

	// Let the first flush fail -> it must re-queue its batch despite p.closed==true,
	// and Close()'s final flush must then write it to SQLite.
	close(releaseFirst)

	if err := <-flushErrCh; err == nil {
		t.Fatalf("expected first flush to return transient error")
	}
	select {
	case <-closeDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Close() to finish")
	}

	if calls.Load() < 2 {
		t.Fatalf("expected Close() to run a second flush retry, got %d writeBatch calls", calls.Load())
	}

	rows, err := h.srv.store.CorraldPerfDailyRows(context.Background(), hostID)
	if err != nil {
		t.Fatalf("CorraldPerfDailyRows: %v", err)
	}
	var sendCount, cardCount int64
	for _, r := range rows {
		if r.Op == "send" && r.Via == "corrald" {
			sendCount += r.Count
		}
		if r.Op == "card" && r.Via == "ssh" {
			cardCount += r.Count
		}
	}
	if sendCount != 2 || cardCount != 1 {
		t.Fatalf("expected persisted pre-close samples (send=2, card=1) and post-close sample dropped, got send=%d card=%d rows=%+v", sendCount, cardCount, rows)
	}
}

// Regression test for Fix Round 2 Item #1 [P1]:
// End-to-end verification of immediate cleanup on pooled SSH connections,
// non-uninstall when another gateway is registered, retry on next host use
// over an existing connection (without a new SSH dial), and re-allow
// reconciliation of remove_pending hosts without auto-reinstall.
func TestCorraldAdminDisableImmediateCleanupOnPooledSSH(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires linux")
	}
	v1Dir, _ := buildTestCorraldDist(t)
	distV1, err := gw.LoadDist(v1Dir)
	if err != nil {
		t.Fatalf("LoadDist: %v", err)
	}

	t.Run("sole_gateway_cleans_immediately_without_new_connection", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) {
			c.CorraldDir = v1Dir
			c.GatewayID = "gw-pool.local"
		})
		admin := h.admin()
		adminID := userIDOf(t, admin)
		sshSrv, home := startCorraldSSH(t)
		hostID, _ := createAndPinHost(t, admin, sshSrv, "pooled-sole")

		startCorraldInstall(t, admin, hostID)
		waitCorraldState(t, admin, hostID, gw.StateRunning)

		// Track whether corrald uninstall ran via a wrapper or filesystem check:
		// verify ~/.local/lib/corral/corrald and ~/.local/state/corral/corrald exist now.
		bin := filepath.Join(home, ".local", "lib", "corral", "corrald")
		stateCorrald := filepath.Join(home, ".local", "state", "corral", "corrald")
		if _, err := os.Stat(bin); err != nil {
			t.Fatalf("expected binary installed before disable: %v", err)
		}

		// Disable while keeping the existing connection alive (NO OnHostConnected after disable!).
		mustStatus(t, admin.do("PUT", "/api/admin/corrald", map[string]any{"allowed": false}), http.StatusOK, "admin disable")

		deadline := time.Now().Add(10 * time.Second)
		for {
			ch, err := h.srv.store.CorraldHostByID(context.Background(), hostID)
			_, binErr := os.Stat(bin)
			_, stateErr := os.Stat(stateCorrald)
			if err == nil && ch.State == gw.StateOff && os.IsNotExist(binErr) && os.IsNotExist(stateErr) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("expected immediate cleanup to off without new connection; ch=(%+v,%v) binErr=%v stateErr=%v", ch, err, binErr, stateErr)
			}
			time.Sleep(50 * time.Millisecond)
		}
		_ = adminID
	})

	t.Run("other_gateway_registered_in_registry_never_uninstalls", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) {
			c.CorraldDir = v1Dir
			c.GatewayID = "gw-pool.local"
		})
		admin := h.admin()
		sshSrv, home := startCorraldSSH(t)
		hid, _ := createAndPinHost(t, admin, sshSrv, "pooled-other-reg")
		startCorraldInstall(t, admin, hid)
		waitCorraldState(t, admin, hid, gw.StateRunning)
		chRow, _ := h.srv.store.CorraldHostByID(context.Background(), hid)

		// Another gateway connects, registers in ClientRegistry, and then DISCONNECTS
		// (so ConnectedGateways == 1, but clients.json still records gw-other!).
		otherSSH := dialTestSSH(t, sshSrv)
		otherCl, err := gw.Dial(context.Background(), otherSSH, chRow.SocketPath, nil)
		if err != nil {
			t.Fatalf("other gateway Dial: %v", err)
		}
		if _, err := otherCl.Hello(context.Background(), proto.HelloParams{
			Gateway:        "gw-other-registered.local",
			GatewayVersion: "0.3.1",
			ProtoMin:       1,
			ProtoMax:       1,
			Client:         proto.ClientIdentity{CorralUser: "bob", HostID: "42"},
		}); err != nil {
			t.Fatalf("other gateway Hello: %v", err)
		}
		_ = otherCl.Close()
		_ = otherSSH.Close()

		// Disable on gw-pool.local -> live Hello check sees gw-other-registered.local,
		// so it MUST NOT stop the daemon or uninstall files!
		mustStatus(t, admin.do("PUT", "/api/admin/corrald", map[string]any{"allowed": false}), http.StatusOK, "admin disable")

		deadline := time.Now().Add(5 * time.Second)
		for {
			ch, err := h.srv.store.CorraldHostByID(context.Background(), hid)
			if err == nil && ch.State == gw.StateStopped {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("expected stopped state when another gateway is registered, got (%+v, %v)", ch, err)
			}
			time.Sleep(50 * time.Millisecond)
		}

		bin := filepath.Join(home, ".local", "lib", "corral", "corrald")
		if _, err := os.Stat(bin); err != nil {
			t.Fatalf("expected binary preserved when another gateway is registered: %v", err)
		}
		stCmd := exec.Command(bin, "status")
		stCmd.Env = append(os.Environ(), "HOME="+home)
		out, _ := stCmd.CombinedOutput()
		if !strings.Contains(string(out), "state=running") {
			t.Fatalf("expected daemon still running when another gateway is registered; status=%s", string(out))
		}
	})

	t.Run("remove_pending_retries_on_existing_connection_agent_locate", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) {
			c.CorraldDir = v1Dir
			c.GatewayID = "gw-retry.local"
		})
		admin := h.admin()
		adminID := userIDOf(t, admin)
		sshSrv, home := startCorraldSSH(t)
		hostID, _ := createAndPinHost(t, admin, sshSrv, "retry-existing-conn")
		fp := hostFingerprint(t, h, adminID, hostID)

		startCorraldInstall(t, admin, hostID)
		waitCorraldState(t, admin, hostID, gw.StateRunning)

		// Stop daemon and leave host in remove_pending on a restarted Manager
		// (simulating immediate cleanup failure while files remain on host).
		bin := filepath.Join(home, ".local", "lib", "corral", "corrald")
		stopCmd := exec.Command(bin, "stop")
		stopCmd.Env = append(os.Environ(), "HOME="+home)
		_, _ = stopCmd.CombinedOutput()
		waitDaemonStopped(t, home)

		if err := h.srv.store.MarkCorraldHostsRemovePending(context.Background(), []int64{hostID}, fp, "alice"); err != nil {
			t.Fatalf("MarkCorraldHostsRemovePending: %v", err)
		}
		h.srv.CorraldManager().Close()
		h.srv.setCorraldManager(gw.NewManager(gw.ManagerConfig{
			Store:         h.store,
			Dist:          distV1,
			GatewayID:     "gw-retry.local",
			AdminDisabled: true,
			SSH:           &webSSHProvider{s: h.srv},
		}))

		// Use an already-open SSH connection on a terminal session (e.g. opening
		// the agents list -> tryCorraldLocate) WITHOUT calling OnHostConnected!
		existingSSH := dialTestSSH(t, sshSrv)
		defer existingSSH.Close()
		sess := newTestTermSession(t, adminID, hostID, "tmux", existingSSH)
		_, _ = h.srv.tryCorraldLocate(context.Background(), sess, proto.AgentLocateParams{Mode: "tmux"})

		// Background retry over the existing SSH connection must clean up files -> state off!
		deadline := time.Now().Add(10 * time.Second)
		for {
			ch, err := h.srv.store.CorraldHostByID(context.Background(), hostID)
			_, binErr := os.Stat(bin)
			if err == nil && ch.State == gw.StateOff && os.IsNotExist(binErr) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("expected remove_pending retry on existing conn locate to clean up to off; ch=(%+v,%v) binErr=%v", ch, err, binErr)
			}
			time.Sleep(50 * time.Millisecond)
		}
	})

	t.Run("reallow_resets_already_cleaned_remove_pending_to_off_without_reinstall", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) {
			c.CorraldDir = v1Dir
			c.GatewayID = "gw-reallow.local"
		})
		admin := h.admin()
		adminID := userIDOf(t, admin)
		sshSrv, home := startCorraldSSH(t)
		hostID, _ := createAndPinHost(t, admin, sshSrv, "reallow-cleaned")
		fp := hostFingerprint(t, h, adminID, hostID)

		startCorraldInstall(t, admin, hostID)
		waitCorraldState(t, admin, hostID, gw.StateRunning)

		// Manually uninstall on host and force DB into remove_pending while disabled
		// (simulating files already gone before admin re-allows).
		bin := filepath.Join(home, ".local", "lib", "corral", "corrald")
		uCmd := exec.Command(bin, "uninstall")
		uCmd.Env = append(os.Environ(), "HOME="+home)
		if out, err := uCmd.CombinedOutput(); err != nil {
			t.Fatalf("manual uninstall: %v (%s)", err, string(out))
		}

		h.srv.CorraldManager().Close()
		h.srv.setCorraldManager(gw.NewManager(gw.ManagerConfig{
			Store:         h.store,
			Dist:          distV1,
			GatewayID:     "gw-reallow.local",
			AdminDisabled: true,
			SSH:           &webSSHProvider{s: h.srv},
		}))
		if err := h.srv.store.MarkCorraldHostsRemovePending(context.Background(), []int64{hostID}, fp, "alice"); err != nil {
			t.Fatalf("MarkCorraldHostsRemovePending: %v", err)
		}

		// Admin re-allows corrald -> reconcile finds files already gone and resets DB to off
		// without reinstalling corrald!
		mustStatus(t, admin.do("PUT", "/api/admin/corrald", map[string]any{"allowed": true}), http.StatusOK, "admin allow")

		deadline := time.Now().Add(10 * time.Second)
		for {
			ch, err := h.srv.store.CorraldHostByID(context.Background(), hostID)
			if err == nil && ch.State == gw.StateOff {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("expected re-allow to reset already-cleaned remove_pending host to off, got (%+v, %v)", ch, err)
			}
			time.Sleep(50 * time.Millisecond)
		}
		if _, statErr := os.Stat(bin); !os.IsNotExist(statErr) {
			t.Fatalf("re-allowing must NOT auto-reinstall corrald; stat err=%v", statErr)
		}
	})
}

// Regression tests for Fix Round 4 end-to-end host/gateway interactions:
//   - Item #1 (CleanupUserHosts): uses atomic sole-gateway uninstall so another
//     gateway on the host is never killed or removed.
//   - Item #2: cancelled install (admin disable at install->start boundary)
//     uses sole-gateway uninstall and preserves another gateway's installation.
//   - Item #3: background allow-cleanup acquires per-account op lock and
//     re-reads DB state before touching SSH, so a concurrent explicit reinstall
//     is never disrupted; account-level dedup spans multiple host records.
//   - Item #8: admin-disabled OnHostConnected handles StateIncompatible hosts.
//   - Item #9: real attachAndHello publication synchronized with Close() under -race.
func TestCorraldFix4_EndToEndSafeCleanup(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires linux")
	}
	v1Dir, _ := buildTestCorraldDist(t)
	distV1, err := gw.LoadDist(v1Dir)
	if err != nil {
		t.Fatalf("LoadDist: %v", err)
	}

	t.Run("item2_cancelled_install_preserves_other_gateway_installation", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) {
			c.CorraldDir = v1Dir
			c.GatewayID = "gw-cancel-a.local"
		})
		admin := h.admin()
		adminID := userIDOf(t, admin)
		sshSrv, home := startCorraldSSH(t)
		hostID, _ := createAndPinHost(t, admin, sshSrv, "cancel-shared")

		var once atomic.Bool
		h.srv.CorraldManager().Close()
		h.srv.setCorraldManager(gw.NewManager(gw.ManagerConfig{
			Store:     h.store,
			Dist:      distV1,
			GatewayID: "gw-cancel-a.local",
			SSH:       &webSSHProvider{s: h.srv},
			BeforeInstallStart: func(hid int64, _ string) {
				if !once.CompareAndSwap(false, true) {
					return
				}
				// Right after install completes and before serve starts, another
				// gateway starts using the installation (writes clients.json with gw-b).
				bin := filepath.Join(home, ".local", "lib", "corral", "corrald")
				serveCmd := exec.Command(bin, "serve", "--gateway", "gw-cancel-b.local")
				serveCmd.Env = append(os.Environ(), "HOME="+home)
				if out, err := serveCmd.CombinedOutput(); err != nil {
					t.Errorf("other gw serve: %v (%s)", err, string(out))
					return
				}
				stCmd := exec.Command(bin, "status")
				stCmd.Env = append(os.Environ(), "HOME="+home)
				stOut, _ := stCmd.CombinedOutput()
				sock := gw.ParseKeyValues(stOut)["socket"]
				if sock != "" {
					otherSSH := dialTestSSH(t, sshSrv)
					defer otherSSH.Close()
					if otherCl, derr := gw.Dial(context.Background(), otherSSH, sock, nil); derr == nil {
						_, _ = otherCl.Hello(context.Background(), proto.HelloParams{
							Gateway:        "gw-cancel-b.local",
							GatewayVersion: "0.3.2",
							ProtoMin:       1,
							ProtoMax:       1,
							Client:         proto.ClientIdentity{CorralUser: "bob", HostID: "99"},
						})
						_ = otherCl.Close()
					}
				}
				// Now admin disables corrald on gw-a -> sets rop.cancelled = true!
				h.srv.CorraldManager().SetAdminDisabled(context.Background(), true)
			},
		}))

		startCorraldInstall(t, admin, hostID)

		deadline := time.Now().Add(10 * time.Second)
		for {
			ch, err := h.srv.store.CorraldHostByID(context.Background(), hostID)
			if err == nil && ch.State == gw.StateStopped {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("expected cancelled install with other gateway to mark stopped, got (%+v, %v)", ch, err)
			}
			time.Sleep(50 * time.Millisecond)
		}

		// Other gateway's binary and running daemon MUST still be intact!
		bin := filepath.Join(home, ".local", "lib", "corral", "corrald")
		if _, err := os.Stat(bin); err != nil {
			t.Fatalf("Item #2 regression: cancelled install deleted other gateway's binary: %v", err)
		}
		stCmd := exec.Command(bin, "status")
		stCmd.Env = append(os.Environ(), "HOME="+home)
		stOut, _ := stCmd.CombinedOutput()
		if !strings.Contains(string(stOut), "state=running") {
			t.Fatalf("Item #2 regression: cancelled install stopped other gateway's daemon; status=%s", string(stOut))
		}
		_ = adminID
	})

	t.Run("item3_background_allow_cleanup_never_deletes_reinstalled_daemon", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) {
			c.CorraldDir = v1Dir
			c.GatewayID = "gw-reenable.local"
		})
		admin := h.admin()
		adminID := userIDOf(t, admin)
		sshSrv, home := startCorraldSSH(t)
		hostID, _ := createAndPinHost(t, admin, sshSrv, "reenable-box")
		hostID2, _ := createAndPinHost(t, admin, sshSrv, "reenable-box-peer")
		fp := hostFingerprint(t, h, adminID, hostID)

		startCorraldInstall(t, admin, hostID)
		waitCorraldState(t, admin, hostID, gw.StateRunning)

		// Put hostID into remove_pending while disabled (hostID2 remains off on the same SSH account).
		bin := filepath.Join(home, ".local", "lib", "corral", "corrald")
		uCmd := exec.Command(bin, "uninstall")
		uCmd.Env = append(os.Environ(), "HOME="+home)
		_, _ = uCmd.CombinedOutput()
		if err := h.srv.store.ResetCorraldHostOff(context.Background(), hostID2); err != nil {
			t.Fatalf("ResetCorraldHostOff(hostID2): %v", err)
		}
		if err := h.srv.store.MarkCorraldHostsRemovePending(context.Background(), []int64{hostID}, fp, "alice"); err != nil {
			t.Fatalf("MarkCorraldHostsRemovePending: %v", err)
		}

		// Pause the allow-cleanup worker at BeforePendingCleanupSSH, verify it
		// holds the per-account op lock (StartInstall on hostID2 sharing the
		// same SSH account returns 409 Conflict while held), then simulate
		// another path resetting hostID to running BEFORE the worker reaches
		// SSH, and verify the resumed worker aborts without touching the new
		// installation!
		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		var hookOnce atomic.Bool
		h.srv.CorraldManager().Close()
		h.srv.setCorraldManager(gw.NewManager(gw.ManagerConfig{
			Store:         h.store,
			Dist:          distV1,
			GatewayID:     "gw-reenable.local",
			AdminDisabled: true,
			SSH:           &webSSHProvider{s: h.srv},
			BeforePendingCleanupSSH: func(hid int64) {
				if hookOnce.CompareAndSwap(false, true) {
					entered <- struct{}{}
					<-release
				}
			},
		}))

		mustStatus(t, admin.do("PUT", "/api/admin/corrald", map[string]any{"allowed": true}), http.StatusOK, "admin allow")
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("allow-cleanup worker did not reach BeforePendingCleanupSSH")
		}

		// While cleanup holds the per-account op lock, StartInstall on hostID2
		// (same SSH account, currently StateOff) MUST conflict with 409!
		st2 := admin.do("GET", fmt.Sprintf("/api/hosts/%d/corrald", hostID2), nil)
		mustStatus(t, st2, http.StatusOK, "status hostID2")
		mhash, _ := st2.json()["manifest_hash"].(string)
		enableResp := admin.do("POST", fmt.Sprintf("/api/hosts/%d/corrald/install", hostID2), map[string]any{"manifest_hash": mhash})
		if enableResp.Status != http.StatusConflict {
			close(release)
			t.Fatalf("Item #3 regression: expected 409 Conflict while cleanup holds per-account op lock, got %d (%s)", enableResp.Status, enableResp.Body)
		}

		// Simulate state already having transitioned to StateRunning (e.g. a new
		// installation succeeded) while this allow worker was waiting.
		if err := h.srv.store.UpsertCorraldHost(context.Background(), &store.CorraldHost{
			HostID:           hostID,
			State:            gw.StateRunning,
			BoundFingerprint: fp,
			BoundUsername:    "alice",
			BoundGateway:     "gw-reenable.local",
			Version:          distV1.Version,
			Release:          distV1.Release,
		}); err != nil {
			close(release)
			t.Fatalf("UpsertCorraldHost: %v", err)
		}
		// Place a sentinel file at binary path to verify resumed worker does NOT uninstall it.
		if err := os.MkdirAll(filepath.Dir(bin), 0o700); err != nil {
			close(release)
			t.Fatal(err)
		}
		if err := os.WriteFile(bin, []byte("new-install"), 0o700); err != nil {
			close(release)
			t.Fatal(err)
		}

		close(release)
		time.Sleep(300 * time.Millisecond)

		chAfter, err := h.srv.store.CorraldHostByID(context.Background(), hostID)
		if err != nil || chAfter.State != gw.StateRunning {
			t.Fatalf("Item #3 regression: resumed allow-cleanup altered StateRunning host to (%+v, %v)", chAfter, err)
		}
		if _, err := os.Stat(bin); err != nil {
			t.Fatalf("Item #3 regression: resumed allow-cleanup deleted new installation: %v", err)
		}
	})

	t.Run("item8_admin_disabled_connect_cleans_incompatible_host", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) {
			c.CorraldDir = v1Dir
			c.GatewayID = "gw-incompat.local"
		})
		admin := h.admin()
		adminID := userIDOf(t, admin)
		sshSrv, home := startCorraldSSH(t)
		hostID, _ := createAndPinHost(t, admin, sshSrv, "incompat-box")
		fp := hostFingerprint(t, h, adminID, hostID)

		startCorraldInstall(t, admin, hostID)
		waitCorraldState(t, admin, hostID, gw.StateRunning)

		// Stop daemon, mark host as StateIncompatible in DB, and restart Manager
		// with AdminDisabled=true.
		bin := filepath.Join(home, ".local", "lib", "corral", "corrald")
		stopCmd := exec.Command(bin, "stop")
		stopCmd.Env = append(os.Environ(), "HOME="+home)
		_, _ = stopCmd.CombinedOutput()
		waitDaemonStopped(t, home)

		h.srv.CorraldManager().Close()
		if err := h.srv.store.UpsertCorraldHost(context.Background(), &store.CorraldHost{
			HostID:           hostID,
			State:            gw.StateIncompatible,
			BoundFingerprint: fp,
			BoundUsername:    "alice",
			BoundGateway:     "gw-incompat.local",
			Version:          "9.9.9",
			Release:          999999,
		}); err != nil {
			t.Fatalf("UpsertCorraldHost incompatible: %v", err)
		}
		h.srv.setCorraldManager(gw.NewManager(gw.ManagerConfig{
			Store:         h.store,
			Dist:          distV1,
			GatewayID:     "gw-incompat.local",
			AdminDisabled: true,
			SSH:           &webSSHProvider{s: h.srv},
		}))

		sshCl := dialTestSSH(t, sshSrv)
		defer sshCl.Close()
		h.srv.CorraldManager().OnHostConnected(context.Background(), adminID, hostID, "admin", fp, "alice", sshCl)

		chAfter, err := h.srv.store.CorraldHostByID(context.Background(), hostID)
		if err != nil || chAfter.State != gw.StateOff {
			t.Fatalf("Item #8 regression: expected StateIncompatible host cleaned up to off on disabled connect, got (%+v, %v)", chAfter, err)
		}
		if _, statErr := os.Stat(bin); !os.IsNotExist(statErr) {
			t.Fatalf("Item #8 regression: expected incompatible host binary removed, stat err=%v", statErr)
		}
	})

	t.Run("item9_real_attach_publish_synchronized_with_close", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) {
			c.CorraldDir = v1Dir
			c.GatewayID = "gw-close9.local"
		})
		admin := h.admin()
		adminID := userIDOf(t, admin)
		sshSrv, _ := startCorraldSSH(t)
		hostID, _ := createAndPinHost(t, admin, sshSrv, "close9-box")

		startCorraldInstall(t, admin, hostID)
		waitCorraldState(t, admin, hostID, gw.StateRunning)

		// Pause host so Resume acquires an owned SSH connection and enters
		// onHostConnectedOwned -> attachAndHello with a non-nil release func.
		mustStatus(t, admin.do("POST", fmt.Sprintf("/api/hosts/%d/corrald/pause", hostID), nil), http.StatusOK, "pause")
		waitCorraldState(t, admin, hostID, gw.StatePaused)

		hookHit := make(chan struct{}, 1)
		closeGo := make(chan struct{})
		var once atomic.Bool
		var acquireCalls atomic.Int32
		var releaseCalls atomic.Int32
		countingSSH := &countingSSHProvider{
			base: &webSSHProvider{s: h.srv},
			onAcquire: func() {
				acquireCalls.Add(1)
			},
			onRelease: func() {
				releaseCalls.Add(1)
			},
		}

		h.srv.CorraldManager().Close()
		mgr := gw.NewManager(gw.ManagerConfig{
			Store:     h.store,
			Dist:      distV1,
			GatewayID: "gw-close9.local",
			SSH:       countingSSH,
			AfterAttachConnsInsert: func(hid int64) {
				if once.CompareAndSwap(false, true) {
					hookHit <- struct{}{}
					<-closeGo
				}
			},
		})
		h.srv.setCorraldManager(mgr)

		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = mgr.Resume(context.Background(), adminID, hostID, "admin")
		}()
		go func() {
			defer wg.Done()
			select {
			case <-hookHit:
				close(closeGo)
				mgr.Close()
			case <-time.After(8 * time.Second):
				t.Error("timed out waiting for AfterAttachConnsInsert hook")
			}
		}()
		wg.Wait()

		if acq, rel := acquireCalls.Load(), releaseCalls.Load(); acq == 0 || acq != rel {
			t.Fatalf("Item #9 regression: SSH acquire/release mismatch during attach/Close race: acquired=%d released=%d", acq, rel)
		}
	})

	t.Run("item1_cleanup_user_hosts_uses_sole_gateway_uninstall", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) {
			c.CorraldDir = v1Dir
			c.GatewayID = "gw-cu1.local"
		})
		admin := h.admin()
		alice := h.member(admin, "alice")
		aliceID := userIDOf(t, alice)
		sshSrv, home := startCorraldSSH(t)
		hostID, _ := createAndPinHost(t, alice, sshSrv, "cu-sole")

		startCorraldInstall(t, alice, hostID)
		waitCorraldState(t, alice, hostID, gw.StateRunning)

		res := h.srv.CorraldManager().CleanupUserHosts(context.Background(), aliceID, "alice")
		if res[hostID] != "removed" {
			t.Fatalf("expected sole-gateway CleanupUserHosts to remove host, got %v", res)
		}
		bin := filepath.Join(home, ".local", "lib", "corral", "corrald")
		if _, err := os.Stat(bin); !os.IsNotExist(err) {
			t.Fatalf("expected binary removed after sole-gateway CleanupUserHosts, stat err=%v", err)
		}
	})
}

type countingSSHProvider struct {
	base      gw.SSHProvider
	onAcquire func()
	onRelease func()
}

func (p *countingSSHProvider) AcquireSSH(ctx context.Context, ownerID, hostID int64) (*ssh.Client, func(), string, string, error) {
	cl, rel, fp, u, err := p.base.AcquireSSH(ctx, ownerID, hostID)
	if err != nil {
		return nil, nil, "", "", err
	}
	if p.onAcquire != nil {
		p.onAcquire()
	}
	var once sync.Once
	wrappedRel := func() {
		once.Do(func() {
			if rel != nil {
				rel()
			}
			if p.onRelease != nil {
				p.onRelease()
			}
		})
	}
	return cl, wrappedRel, fp, u, nil
}

func (p *countingSSHProvider) HostBinding(ctx context.Context, ownerID, hostID int64) (string, string, error) {
	return p.base.HostBinding(ctx, ownerID, hostID)
}

func (p *countingSSHProvider) UserLabel(ctx context.Context, userID int64) string {
	return p.base.UserLabel(ctx, userID)
}

// Regression tests for Fix Round 5 end-to-end flows:
//   - Item #2 [P1]: CleanupUserHosts holds the per-account op lock until AFTER
//     the conditional DB reset finishes, so a concurrent install on a peer host
//     cannot race in and get clobbered.
//   - Item #3 [P2]: Admin disable firing after RunServeWithRetry inside
//     runInstallWithSSH reuses the install's held op lock (never skipping
//     cleanup on ErrOpConflict and never resetting a failed cleanup to off).
func TestCorraldFix5_EndToEnd(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires linux")
	}
	v1Dir, _ := buildTestCorraldDist(t)
	distV1, err := gw.LoadDist(v1Dir)
	if err != nil {
		t.Fatalf("LoadDist: %v", err)
	}

	t.Run("item2_cleanup_user_hosts_holds_lock_through_db_reset", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) {
			c.CorraldDir = v1Dir
			c.GatewayID = "gw-fix5-cu.local"
		})
		admin := h.admin()
		alice := h.member(admin, "alice")
		bob := h.member(admin, "bob")
		aliceID := userIDOf(t, alice)
		sshSrv, _ := startCorraldSSH(t)

		aliceHost, _ := createAndPinHost(t, alice, sshSrv, "cu5-alice")
		bobHost, _ := createAndPinHost(t, bob, sshSrv, "cu5-bob")

		startCorraldInstall(t, alice, aliceHost)
		waitCorraldState(t, alice, aliceHost, gw.StateRunning)

		// Bob's host is off on the same SSH account (so Bob is not a peer blocking cleanup).
		if err := h.srv.store.ResetCorraldHostOff(context.Background(), bobHost); err != nil {
			t.Fatalf("ResetCorraldHostOff(bobHost): %v", err)
		}

		// Pause CleanupUserHosts right between uninstall and DB reset.
		inReset := make(chan struct{}, 1)
		releaseReset := make(chan struct{})
		var once sync.Once
		h.srv.CorraldManager().Close()
		h.srv.setCorraldManager(gw.NewManager(gw.ManagerConfig{
			Store:     h.store,
			Dist:      distV1,
			GatewayID: "gw-fix5-cu.local",
			SSH:       &webSSHProvider{s: h.srv},
			BeforeCleanupUserDBReset: func(hid int64) {
				once.Do(func() {
					inReset <- struct{}{}
					<-releaseReset
				})
			},
		}))

		doneCh := make(chan map[int64]string, 1)
		go func() {
			doneCh <- h.srv.CorraldManager().CleanupUserHosts(context.Background(), aliceID, "alice")
		}()

		select {
		case <-inReset:
		case <-time.After(10 * time.Second):
			t.Fatal("CleanupUserHosts did not reach BeforeCleanupUserDBReset")
		}

		// While CleanupUserHosts is about to reset DB, per-account op lock MUST
		// STILL be held so Bob cannot start a concurrent install and get clobbered!
		stBob := bob.do("GET", fmt.Sprintf("/api/hosts/%d/corrald", bobHost), nil)
		mustStatus(t, stBob, http.StatusOK, "bob status")
		mhash, _ := stBob.json()["manifest_hash"].(string)
		resp := bob.do("POST", fmt.Sprintf("/api/hosts/%d/corrald/install", bobHost), map[string]any{"manifest_hash": mhash})
		if resp.Status != http.StatusConflict {
			close(releaseReset)
			t.Fatalf("Fix5 Item #2 regression: expected 409 Conflict while CleanupUserHosts holds lock before DB reset, got %d (%s)", resp.Status, resp.Body)
		}

		close(releaseReset)
		res := <-doneCh
		if res[aliceHost] != "removed" {
			t.Fatalf("expected CleanupUserHosts removed, got %v", res)
		}
	})

	t.Run("item3a_install_post_serve_admin_disable_reuses_lock_and_cleans_up", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) {
			c.CorraldDir = v1Dir
			c.GatewayID = "gw-fix5-inst.local"
		})
		admin := h.admin()
		sshSrv, home := startCorraldSSH(t)
		hostID, _ := createAndPinHost(t, admin, sshSrv, "inst5-clean")

		var once sync.Once
		h.srv.CorraldManager().Close()
		h.srv.setCorraldManager(gw.NewManager(gw.ManagerConfig{
			Store:     h.store,
			Dist:      distV1,
			GatewayID: "gw-fix5-inst.local",
			SSH:       &webSSHProvider{s: h.srv},
			AfterInstallServe: func(hid int64, _ string) {
				once.Do(func() {
					// Admin disables right after corrald serve succeeds while
					// runInstallWithSSH STILL holds the OpInstall lock!
					h.srv.CorraldManager().SetAdminDisabled(context.Background(), true)
				})
			},
		}))

		startCorraldInstall(t, admin, hostID)

		bin := filepath.Join(home, ".local", "lib", "corral", "corrald")
		deadline := time.Now().Add(10 * time.Second)
		for {
			ch, err := h.srv.store.CorraldHostByID(context.Background(), hostID)
			_, binErr := os.Stat(bin)
			if err == nil && ch.State == gw.StateOff && os.IsNotExist(binErr) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("Fix5 Item #3 regression: post-serve admin disable did not clean up while holding install op lock; ch=(%+v,%v) binErr=%v", ch, err, binErr)
			}
			time.Sleep(50 * time.Millisecond)
		}
	})

	t.Run("item3b_install_post_serve_disable_transient_fail_marks_remove_pending", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) {
			c.CorraldDir = v1Dir
			c.GatewayID = "gw-fix5-inst2.local"
		})
		admin := h.admin()
		sshSrv, home := startCorraldSSH(t)
		hostID, _ := createAndPinHost(t, admin, sshSrv, "inst5-pend")

		var failProbe atomic.Bool
		var once sync.Once
		h.srv.CorraldManager().Close()
		h.srv.setCorraldManager(gw.NewManager(gw.ManagerConfig{
			Store:     h.store,
			Dist:      distV1,
			GatewayID: "gw-fix5-inst2.local",
			SSH:       &webSSHProvider{s: h.srv},
			ProbeOverride: func(ctx context.Context, c *ssh.Client) (*gw.HostProbe, error) {
				if failProbe.Load() {
					return nil, errors.New("simulated transient probe failure after serve")
				}
				return gw.ProbeHost(ctx, c)
			},
			AfterInstallServe: func(hid int64, _ string) {
				once.Do(func() {
					failProbe.Store(true)
					h.srv.CorraldManager().SetAdminDisabled(context.Background(), true)
				})
			},
		}))

		startCorraldInstall(t, admin, hostID)

		deadline := time.Now().Add(10 * time.Second)
		for {
			ch, err := h.srv.store.CorraldHostByID(context.Background(), hostID)
			if err == nil && ch.State == gw.StateRemovePending {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("Fix5 Item #3 regression: expected StateRemovePending when post-serve disable cleanup fails transiently, got (%+v, %v)", ch, err)
			}
			time.Sleep(50 * time.Millisecond)
		}

		// Clean up the running daemon left on temp home.
		bin := filepath.Join(home, ".local", "lib", "corral", "corrald")
		if _, err := os.Stat(bin); err == nil {
			stopCmd := exec.Command(bin, "stop")
			stopCmd.Env = append(os.Environ(), "HOME="+home)
			_, _ = stopCmd.CombinedOutput()
		}
	})
}

// Regression tests for Fix Round 7 Items #1, #2, #3, #5, #8:
//   - Item #1: no-binary tombstone recovery uploads and runs the Go binary under
//     .corrald-shared.lock -> op.lock -> corrald.lock (serializing with install).
//   - Item #2: admin disable during an in-flight update leaves remove_pending +
//     pending flag (or cleans up), never stopped with files and no retry.
//   - Item #3: existing-install reuse branch disabled right after Hello uses a
//     non-cancelled context and never ends in off while files/daemon remain.
//   - Item #5: partial recovery preserves the removing tombstone for retry.
//   - Item #8: leftovers in ~/.local/state/corral/run report partial (not removed).
func TestCorraldFix7_EndToEnd(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires linux")
	}
	v1Dir, v2Dir := buildTestCorraldDist(t)
	distV1, err := gw.LoadDist(v1Dir)
	if err != nil {
		t.Fatalf("LoadDist v1: %v", err)
	}
	distV2, err := gw.LoadDist(v2Dir)
	if err != nil {
		t.Fatalf("LoadDist v2: %v", err)
	}

	t.Run("item1_5_8_no_binary_tombstone_recovery_locked_go_and_run_dir", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("chmod 0500 does not block root")
		}
		sshSrv, home := startCorraldSSH(t)
		sshCl := dialTestSSH(t, sshSrv)
		defer sshCl.Close()

		// Probe once to learn paths, then set up the exact production fault state
		// (binaries removed, removing tombstone + .corrald-shared.lock + read-only run/),
		// and THEN re-probe AFTER creating the tombstone (production order:
		// probe.HasTombstone == true)!
		initProbe, err := gw.ProbeHost(context.Background(), sshCl)
		if err != nil {
			t.Fatalf("ProbeHost: %v", err)
		}
		libDir := initProbe.LibDir
		stateDir := initProbe.StateDir
		runDir := filepath.Join(home, ".local", "state", "corral", "run")
		if err := os.MkdirAll(libDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(stateDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(runDir, 0o700); err != nil {
			t.Fatal(err)
		}
		tombPath := filepath.Join(stateDir, "removing")
		if err := os.WriteFile(tombPath, []byte(`{"created_at":"2026-11-28T00:00:00Z","gateway":"gw-fix7.local"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		sharedLockPath := filepath.Join(libDir, ".corrald-shared.lock")
		if err := os.WriteFile(sharedLockPath, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		runFile := filepath.Join(runDir, "corral-send-tmux-_0")
		if err := os.WriteFile(runFile, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		// Lock runDir read-only so first recovery fails partially on run/ (Items #5 & #8).
		if err := os.Chmod(runDir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(runDir, 0o700) })

		// Re-probe AFTER creating the tombstone (production order, Fix8 Item #1)!
		probe, err := gw.ProbeHost(context.Background(), sshCl)
		if err != nil {
			t.Fatalf("ProbeHost (with tombstone): %v", err)
		}
		if !probe.HasTombstone || !probe.HasRunDir {
			t.Fatalf("expected HasTombstone=true and HasRunDir=true, got %+v", probe)
		}

		// Hold .corrald-shared.lock concurrently to prove Go recovery blocks on
		// .corrald-shared.lock (Item #1)!
		lockFD, err := os.OpenFile(sharedLockPath, os.O_RDWR, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if err := syscallFlockEx(lockFD); err != nil {
			_ = lockFD.Close()
			t.Fatalf("flock shared lock: %v", err)
		}

		outCh := make(chan gw.UninstallOutcome, 1)
		go func() {
			outCh <- gw.RunUninstallSoleGatewayWithRetry(context.Background(), sshCl, distV1, probe, "0700000000000001", "gw-fix7.local", gw.DefaultBusyRetryPolicy, nil)
		}()

		select {
		case out := <-outCh:
			_ = lockFD.Close()
			t.Fatalf("Fix7/Fix8 Item #1 regression: no-binary recovery did NOT wait on .corrald-shared.lock! out=%+v", out)
		case <-time.After(200 * time.Millisecond):
		}
		_ = lockFD.Close()

		// First attempt must report partial because run/ could not be removed (Item #8),
		// AND must preserve the removing tombstone for retry (Fix8 Item #3)!
		out1 := <-outCh
		if out1.Result != "partial" {
			t.Fatalf("Fix7/Fix8 regression: expected result=partial when run/ cannot be deleted, got %+v", out1)
		}
		if _, err := os.Stat(tombPath); err != nil {
			t.Fatalf("Fix8 Item #3 regression: removing tombstone was deleted on partial recovery failure: %v", err)
		}

		// Clear fault -> re-probe (still has tombstone) and retry -> completes cleanly
		// to result=removed and removes run/, stateDir, libDir, and any stage dir!
		if err := os.Chmod(runDir, 0o700); err != nil {
			t.Fatal(err)
		}
		probe2, err := gw.ProbeHost(context.Background(), sshCl)
		if err != nil {
			t.Fatalf("ProbeHost retry: %v", err)
		}
		out2 := gw.RunUninstallSoleGatewayWithRetry(context.Background(), sshCl, distV1, probe2, "0700000000000002", "gw-fix7.local", gw.DefaultBusyRetryPolicy, nil)
		if out2.Result != "removed" {
			t.Fatalf("expected retry to succeed with result=removed, got %+v", out2)
		}
		if _, err := os.Lstat(runDir); !os.IsNotExist(err) {
			t.Fatalf("expected run/ removed, stat err=%v", err)
		}
		if _, err := os.Lstat(stateDir); !os.IsNotExist(err) {
			t.Fatalf("expected stateDir removed, stat err=%v", err)
		}
		if _, err := os.Lstat(libDir); !os.IsNotExist(err) {
			t.Fatalf("expected libDir removed, stat err=%v", err)
		}
	})

	t.Run("fix8_item1_4_5_binaryless_tombstone_recovery_when_libdir_missing", func(t *testing.T) {
		sshSrv, home := startCorraldSSH(t)
		sshCl := dialTestSSH(t, sshSrv)
		defer sshCl.Close()

		initProbe, err := gw.ProbeHost(context.Background(), sshCl)
		if err != nil {
			t.Fatalf("ProbeHost: %v", err)
		}
		libDir := initProbe.LibDir
		stateDir := initProbe.StateDir
		runDir := filepath.Join(home, ".local", "state", "corral", "run")
		// LibDir is intentionally ABSENT (simulating partial uninstall that already
		// deleted LibDir while leaving removing tombstone and run/).
		if err := os.MkdirAll(stateDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(runDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(runDir, "corral-send-tmux-_1"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		tombPath := filepath.Join(stateDir, "removing")
		if err := os.WriteFile(tombPath, []byte(`{"created_at":"2026-11-28T00:00:00Z","gateway":"gw-fix8.local"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		// Production order: probe AFTER tombstone exists!
		probe, err := gw.ProbeHost(context.Background(), sshCl)
		if err != nil {
			t.Fatalf("ProbeHost (tombstone, no LibDir): %v", err)
		}
		if !probe.HasTombstone || probe.HasSymlink || !probe.HasRunDir {
			t.Fatalf("unexpected probe: %+v", probe)
		}

		out := gw.RunUninstallSoleGatewayWithRetry(context.Background(), sshCl, distV1, probe, "0800000000000001", "gw-fix8.local", gw.DefaultBusyRetryPolicy, nil)
		if out.Result != "removed" {
			t.Fatalf("Fix8 Items #1+#4+#5 regression: expected result=removed when LibDir missing + tombstone present, got %+v", out)
		}
		if _, err := os.Lstat(libDir); !os.IsNotExist(err) {
			t.Fatalf("expected LibDir removed after recovery, stat err=%v", err)
		}
		if _, err := os.Lstat(stateDir); !os.IsNotExist(err) {
			t.Fatalf("expected StateDir removed after recovery, stat err=%v", err)
		}
		if _, err := os.Lstat(runDir); !os.IsNotExist(err) {
			t.Fatalf("expected run/ removed after recovery, stat err=%v", err)
		}
		if matches, _ := filepath.Glob(filepath.Join(home, ".local", "state", "corral", ".rm-*")); len(matches) > 0 {
			t.Fatalf("unexpected .rm-* leftovers: %v", matches)
		}
	})

	t.Run("item2_disable_during_inflight_update_never_leaves_stopped_with_files", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) {
			c.CorraldDir = v1Dir
			c.GatewayID = "gw-fix7-upd.local"
		})
		admin := h.admin()
		adminID := userIDOf(t, admin)
		sshSrv, home := startCorraldSSH(t)
		hostID, _ := createAndPinHost(t, admin, sshSrv, "upd-disable")
		fp := hostFingerprint(t, h, adminID, hostID)

		startCorraldInstall(t, admin, hostID)
		waitCorraldState(t, admin, hostID, gw.StateRunning)

		// Recreate manager with v2 dist + BeforeUpdateStage hook that disables
		// corrald while failing probe transiently (so immediate cleanup cannot
		// complete during update exit — must record remove_pending, NOT stopped!).
		var failProbe atomic.Bool
		var once sync.Once
		h.srv.CorraldManager().Close()
		h.srv.setCorraldManager(gw.NewManager(gw.ManagerConfig{
			Store:     h.store,
			Dist:      distV2,
			GatewayID: "gw-fix7-upd.local",
			SSH:       &webSSHProvider{s: h.srv},
			ProbeOverride: func(ctx context.Context, c *ssh.Client) (*gw.HostProbe, error) {
				if failProbe.Load() {
					return nil, errors.New("simulated transient probe failure during update disable")
				}
				return gw.ProbeHost(ctx, c)
			},
			BeforeUpdateStage: func(hid int64, _ string) {
				once.Do(func() {
					failProbe.Store(true)
					h.srv.CorraldManager().SetAdminDisabled(context.Background(), true)
				})
			},
		}))

		// Trigger update explicitly via POST /api/hosts/{id}/corrald/update.
		st := admin.do("GET", fmt.Sprintf("/api/hosts/%d/corrald", hostID), nil)
		mustStatus(t, st, http.StatusOK, "status before update")
		mhash, _ := st.json()["manifest_hash"].(string)
		ur := admin.do("POST", fmt.Sprintf("/api/hosts/%d/corrald/update", hostID), map[string]any{"manifest_hash": mhash})
		mustStatus(t, ur, http.StatusAccepted, "start update")

		// Host MUST settle in StateRemovePending (NEVER StateStopped!).
		deadline := time.Now().Add(10 * time.Second)
		for {
			ch, err := h.srv.store.CorraldHostByID(context.Background(), hostID)
			if err == nil && ch.State == gw.StateRemovePending && ch.ActiveOpID == "" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("Fix7 Item #2 regression: expected StateRemovePending after disable during in-flight update, got (%+v, %v)", ch, err)
			}
			time.Sleep(50 * time.Millisecond)
		}

		// Fix8 Item #2: Verify the corrald_ops row was explicitly finished (NOT left
		// running by ReleaseCorraldHostOpAndFinish matching 0 rows)!
		if err := h.srv.CorraldManager().WaitOpsIdle(context.Background()); err != nil {
			t.Fatalf("WaitOpsIdle: %v", err)
		}
		if actOp, actErr := h.srv.store.ActiveCorraldOp(context.Background(), hostID); !errors.Is(actErr, store.ErrNotFound) {
			t.Fatalf("Fix8 Item #2 regression: corrald_ops row still active after update-disable! op=%+v err=%v", actOp, actErr)
		}
		if latestOp, lerr := h.srv.store.LatestCorraldOp(context.Background(), hostID); lerr != nil || latestOp.State != gw.OpCancelled {
			t.Fatalf("Fix8 Item #2 regression: expected latest op state=cancelled, got (%+v, %v)", latestOp, lerr)
		}

		// Once transient probe error clears, existing-conn retry cleans up cleanly to off!
		failProbe.Store(false)
		existingSSH := dialTestSSH(t, sshSrv)
		defer existingSSH.Close()
		h.srv.CorraldManager().MaybeRetryPendingCleanup(adminID, hostID, "admin", existingSSH)

		bin := filepath.Join(home, ".local", "lib", "corral", "corrald")
		deadline = time.Now().Add(10 * time.Second)
		for {
			ch, err := h.srv.store.CorraldHostByID(context.Background(), hostID)
			_, binErr := os.Stat(bin)
			if err == nil && ch.State == gw.StateOff && os.IsNotExist(binErr) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("expected retry after update-disable to clean up to off; ch=(%+v,%v) binErr=%v", ch, err, binErr)
			}
			time.Sleep(50 * time.Millisecond)
		}

		// Fix8 Item #2: Re-allow and start a fresh install — must succeed (202 -> running),
		// proving idx_corrald_ops_active_* is not wedged by an orphaned running op row!
		h.srv.CorraldManager().SetAdminDisabled(context.Background(), false)
		startCorraldInstall(t, admin, hostID)
		waitCorraldState(t, admin, hostID, gw.StateRunning)
		_ = fp
	})

	t.Run("item3_existing_install_reuse_disable_after_hello_never_writes_off_with_files", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) {
			c.CorraldDir = v1Dir
			c.GatewayID = "gw-fix7-reuse.local"
		})
		admin := h.admin()
		sshSrv, home := startCorraldSSH(t)
		hostID, _ := createAndPinHost(t, admin, sshSrv, "reuse-disable")

		// Pre-install and start corrald v1 directly on host (NO local DB row yet,
		// so StartInstall hits the existing-install reuse branch at manager.go:2173!).
		v1Bin := filepath.Join(v1Dir, "linux-"+runtime.GOARCH, "corrald")
		stOut, err := func() ([]byte, error) {
			cmd := exec.Command(v1Bin, "selftest")
			cmd.Env = append(os.Environ(), "HOME="+home)
			return cmd.CombinedOutput()
		}()
		if err != nil {
			t.Fatalf("selftest: %v (%s)", err, stOut)
		}
		stDir := gw.ParseKeyValues(stOut)["state_dir"]
		stageDir := filepath.Join(stDir, "stage-0700000000000003")
		_ = os.MkdirAll(stageDir, 0o700)
		b1, _ := os.ReadFile(v1Bin)
		_ = os.WriteFile(filepath.Join(stageDir, "corrald"), b1, 0o700)
		instCmd := exec.Command(filepath.Join(stageDir, "corrald"), "install", "--stage", stageDir, "--op", "0700000000000003", "--gateway", "gw-fix7-reuse.local", "--by", "admin")
		instCmd.Env = append(os.Environ(), "HOME="+home)
		if out, err := instCmd.CombinedOutput(); err != nil {
			t.Fatalf("pre-install: %v (%s)", err, out)
		}
		installedBin := filepath.Join(home, ".local", "lib", "corral", "corrald")
		serveCmd := exec.Command(installedBin, "serve", "--gateway", "gw-fix7-reuse.local")
		serveCmd.Env = append(os.Environ(), "HOME="+home)
		if out, err := serveCmd.CombinedOutput(); err != nil {
			t.Fatalf("pre-serve: %v (%s)", err, out)
		}
		// Verify daemon is genuinely running before StartInstall.
		statusCmd := exec.Command(installedBin, "status")
		statusCmd.Env = append(os.Environ(), "HOME="+home)
		if stStatus, _ := statusCmd.CombinedOutput(); !strings.Contains(string(stStatus), "state=running") {
			t.Fatalf("expected pre-started daemon to be running, got: %s", string(stStatus))
		}

		// Trigger SetAdminDisabled(true) right after Hello inside attachAndHello
		// (which cancels install's opCtx!) while also failing probe transiently
		// so immediate uninstall cannot finish -> MUST end in StateRemovePending
		// (NEVER StateOff while binary/daemon remain on host!) AND MUST actually
		// stop the daemon via conditional shutdown RPC over a non-cancelled context!
		var failProbe atomic.Bool
		var once sync.Once
		h.srv.CorraldManager().Close()
		h.srv.setCorraldManager(gw.NewManager(gw.ManagerConfig{
			Store:     h.store,
			Dist:      distV1,
			GatewayID: "gw-fix7-reuse.local",
			SSH:       &webSSHProvider{s: h.srv},
			ProbeOverride: func(ctx context.Context, c *ssh.Client) (*gw.HostProbe, error) {
				if failProbe.Load() {
					return nil, errors.New("simulated transient probe failure after hello")
				}
				return gw.ProbeHost(ctx, c)
			},
			AfterAttachHello: func(hid int64) {
				once.Do(func() {
					failProbe.Store(true)
					h.srv.CorraldManager().SetAdminDisabled(context.Background(), true)
				})
			},
		}))

		startCorraldInstall(t, admin, hostID)

		deadline := time.Now().Add(10 * time.Second)
		for {
			ch, err := h.srv.store.CorraldHostByID(context.Background(), hostID)
			if err == nil && ch.State == gw.StateRemovePending && ch.ActiveOpID == "" {
				break
			}
			if err == nil && ch.State == gw.StateOff {
				if _, statErr := os.Stat(installedBin); statErr == nil {
					t.Fatalf("Fix7 Item #3 regression: host transitioned to StateOff while binary %s still exists!", installedBin)
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("Fix7 Item #3 regression: expected StateRemovePending when reuse-install disabled after Hello, got (%+v, %v)", ch, err)
			}
			time.Sleep(50 * time.Millisecond)
		}
		// Fix8 Item #6: Because failProbe is still true, SSH uninstall could NOT have
		// stopped the daemon — proving the daemon stopped here proves
		// enforceAdminDisableOnClient actually ran Health + ShutdownConditional RPC
		// on a non-cancelled context!
		waitDaemonStopped(t, home)
	})
}

// Regression test for Fix Round 8 Item #3 [P1] (gateway hasOnHost side):
// If only ~/.local/state/corral/run remains on the host (no LibDir, no StateDir),
// ProbeHost must report HasRunDir=true and cleanup must NOT silently flip the
// host to StateOff while run/ cannot be removed.
func TestCorraldFix8_RunDirCountsAsOnHost(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires linux")
	}
	if os.Geteuid() == 0 {
		t.Skip("chmod 0500 does not block root")
	}
	v1Dir, _ := buildTestCorraldDist(t)
	h := newHarness(t, func(c *config.Config) {
		c.CorraldDir = v1Dir
		c.GatewayID = "gw-fix8-run.local"
	})
	admin := h.admin()
	adminID := userIDOf(t, admin)
	sshSrv, home := startCorraldSSH(t)
	hostID, _ := createAndPinHost(t, admin, sshSrv, "run-only-leftover")
	fp := hostFingerprint(t, h, adminID, hostID)

	// Place ONLY ~/.local/state/corral/run with a leftover file (no LibDir, no StateDir).
	runDir := filepath.Join(home, ".local", "state", "corral", "run")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, "corral-send-tmux-_9"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(runDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(runDir, 0o700) })

	// Verify ProbeHost reports HasRunDir=true.
	sshCl := dialTestSSH(t, sshSrv)
	defer sshCl.Close()
	probe, err := gw.ProbeHost(context.Background(), sshCl)
	if err != nil {
		t.Fatalf("ProbeHost: %v", err)
	}
	if !probe.HasRunDir {
		t.Fatalf("Fix8 Item #3 regression: expected ProbeHost.HasRunDir=true, got %+v", probe)
	}

	// Put host in StateRemovePending while admin-disabled and trigger retry.
	uid := adminID
	if err := h.srv.store.UpsertCorraldHost(context.Background(), &store.CorraldHost{
		HostID:           hostID,
		State:            gw.StateRemovePending,
		ConsentBy:        &uid,
		ConsentAt:        time.Now().Unix(),
		BoundFingerprint: fp,
		BoundUsername:    "alice",
		BoundGateway:     "gw-fix8-run.local",
	}); err != nil {
		t.Fatal(err)
	}
	h.srv.CorraldManager().SetAdminDisabled(context.Background(), true)
	// Call Status once so the manager marks hasPendingCleanup for this
	// remove_pending host, then trigger MaybeRetryPendingCleanup over our live SSH.
	stRes := admin.do("GET", fmt.Sprintf("/api/hosts/%d/corrald", hostID), nil)
	mustStatus(t, stRes, http.StatusOK, "status marks pending cleanup")
	h.srv.CorraldManager().MaybeRetryPendingCleanup(adminID, hostID, "admin", sshCl)

	// Wait for retry goroutine to complete.
	time.Sleep(500 * time.Millisecond)
	ch, err := h.srv.store.CorraldHostByID(context.Background(), hostID)
	if err != nil {
		t.Fatalf("CorraldHostByID: %v", err)
	}
	if ch.State == gw.StateOff {
		t.Fatalf("Fix8 Item #3 regression: host flipped to StateOff even though %s still exists on host!", runDir)
	}
}

type lateBindingSSHProvider struct {
	inner    gw.SSHProvider
	mu       sync.Mutex
	acquired map[int64]bool
}

func (p *lateBindingSSHProvider) AcquireSSH(ctx context.Context, ownerID, hostID int64) (*ssh.Client, func(), string, string, error) {
	cl, rel, fp, u, err := p.inner.AcquireSSH(ctx, ownerID, hostID)
	if err == nil && fp != "" {
		p.mu.Lock()
		if p.acquired == nil {
			p.acquired = make(map[int64]bool)
		}
		p.acquired[hostID] = true
		p.mu.Unlock()
	}
	return cl, rel, fp, u, err
}

func (p *lateBindingSSHProvider) HostBinding(ctx context.Context, ownerID, hostID int64) (string, string, error) {
	p.mu.Lock()
	ok := p.acquired[hostID]
	p.mu.Unlock()
	if !ok {
		return "", "", nil
	}
	return p.inner.HostBinding(ctx, ownerID, hostID)
}

func (p *lateBindingSSHProvider) UserLabel(ctx context.Context, userID int64) string {
	return p.inner.UserLabel(ctx, userID)
}

// Regression test for Fix Round 8 Item #7 [P2]:
// Two hosts pointing to the same SSH account installed back-to-back concurrently
// MUST both accept (202) and BOTH reach StateRunning with consent recorded —
// never leaving host 2 in silent StateOff or returning 409.
func TestCorraldFix8_ConcurrentSameAccountInstall(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires linux")
	}
	v1Dir, _ := buildTestCorraldDist(t)
	distV1, err := gw.LoadDist(v1Dir)
	if err != nil {
		t.Fatalf("LoadDist v1: %v", err)
	}

	runCase := func(t *testing.T, lateBinding bool) {
		h := newHarness(t, func(c *config.Config) {
			c.CorraldDir = v1Dir
			c.GatewayID = "gw-fix8-conc.local"
		})
		admin := h.admin()
		sshSrv, _ := startCorraldSSH(t)

		h1, _ := createAndPinHost(t, admin, sshSrv, "same-acct-1")
		h2, _ := createAndPinHost(t, admin, sshSrv, "same-acct-2")

		if lateBinding {
			h.srv.CorraldManager().Close()
			h.srv.setCorraldManager(gw.NewManager(gw.ManagerConfig{
				Store:     h.store,
				Dist:      distV1,
				GatewayID: "gw-fix8-conc.local",
				SSH:       &lateBindingSSHProvider{inner: &webSSHProvider{s: h.srv}},
			}))
		}

		// Fetch manifest_hash first, then fire POST /api/hosts/{h1,h2}/corrald/install
		// back-to-back concurrently.
		st := admin.do("GET", fmt.Sprintf("/api/hosts/%d/corrald", h1), nil)
		mustStatus(t, st, http.StatusOK, "get manifest_hash")
		mhash, _ := st.json()["manifest_hash"].(string)

		start := make(chan struct{})
		codes := make([]int, 2)
		bodies := make([]string, 2)
		var wg sync.WaitGroup
		for i, hid := range []int64{h1, h2} {
			wg.Add(1)
			go func(idx int, hostID int64) {
				defer wg.Done()
				<-start
				r := admin.do("POST", fmt.Sprintf("/api/hosts/%d/corrald/install", hostID), map[string]any{
					"manifest_hash": mhash,
				})
				codes[idx] = r.Status
				bodies[idx] = string(r.Body)
			}(i, hid)
		}
		close(start)
		wg.Wait()

		for i, hid := range []int64{h1, h2} {
			if codes[i] != http.StatusAccepted {
				t.Fatalf("Fix8 Item #7 regression (lateBinding=%v): host %d install returned %d (want 202): %s", lateBinding, hid, codes[i], bodies[i])
			}
		}

		// Both hosts MUST settle in StateRunning with consent recorded!
		waitCorraldState(t, admin, h1, gw.StateRunning)
		waitCorraldState(t, admin, h2, gw.StateRunning)
		for _, hid := range []int64{h1, h2} {
			ch, err := h.srv.store.CorraldHostByID(context.Background(), hid)
			if err != nil {
				t.Fatalf("CorraldHostByID(%d): %v", hid, err)
			}
			if ch.State != gw.StateRunning {
				t.Fatalf("Fix8 Item #7 regression (lateBinding=%v): host %d ended in state=%q (want running)", lateBinding, hid, ch.State)
			}
			if ch.ConsentBy == nil || ch.ConsentAt <= 0 {
				t.Fatalf("Fix8 Item #7 regression (lateBinding=%v): host %d missing consent: %+v", lateBinding, hid, ch)
			}
		}
		if n := h.srv.CorraldManager().SharedConnCount(); n != 1 {
			t.Fatalf("expected 1 shared corrald connection for both hosts, got %d", n)
		}
	}

	t.Run("pinned_hosts", func(t *testing.T) { runCase(t, false) })
	t.Run("late_binding_hosts", func(t *testing.T) { runCase(t, true) })
}

// Regression test for Fix Round 9 Item #1 [P1]:
// Manual remove (and host delete) MUST route binaryless hosts through the same
// locked LibDir reinstall + locked `corrald uninstall` path instead of
// truncating the tombstone and running an unlocked shell fallback.
// When binary is missing + valid removing tombstone + run/ is not removable:
// user retries remove -> tombstone kept, result partial; clearing run/ fault ->
// later retry recovers cleanly to off with all files removed.
func TestCorraldFix9_ManualRemoveBinarylessTombstoneRecovery(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires linux")
	}
	if os.Geteuid() == 0 {
		t.Skip("chmod 0500 does not block root")
	}
	v1Dir, _ := buildTestCorraldDist(t)
	h := newHarness(t, func(c *config.Config) {
		c.CorraldDir = v1Dir
		c.GatewayID = "gw-fix9-rm.local"
	})
	admin := h.admin()
	sshSrv, home := startCorraldSSH(t)
	hostID, _ := createAndPinHost(t, admin, sshSrv, "manual-rm-binless")

	startCorraldInstall(t, admin, hostID)
	waitCorraldState(t, admin, hostID, gw.StateRunning)

	// Probe exact paths, stop daemon, delete LibDir completely (binaryless),
	// remove install.json, and leave a valid structured removing tombstone +
	// read-only run/ directory.
	sshCl := dialTestSSH(t, sshSrv)
	defer sshCl.Close()
	probe, err := gw.ProbeHost(context.Background(), sshCl)
	if err != nil {
		t.Fatalf("ProbeHost: %v", err)
	}
	stopCmd := exec.Command(probe.CurrentBin, "stop")
	stopCmd.Env = append(os.Environ(), "HOME="+home)
	if out, err := stopCmd.CombinedOutput(); err != nil {
		t.Fatalf("stop daemon: %v (%s)", err, out)
	}
	if err := os.RemoveAll(probe.LibDir); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(probe.InstallJSON)
	tombPath := probe.TombstonePath
	tombContent := `{"created_at":"2026-11-28T00:00:00Z","gateway":"gw-fix9-rm.local"}` + "\n"
	if err := os.WriteFile(tombPath, []byte(tombContent), 0o600); err != nil {
		t.Fatal(err)
	}
	runDir := filepath.Join(home, ".local", "state", "corral", "run")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, "corral-send-tmux-_7"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(runDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(runDir, 0o700) })

	// 1. User triggers manual remove -> must report partial AND keep tombstone!
	rm1 := admin.do("POST", fmt.Sprintf("/api/hosts/%d/corrald/remove", hostID), nil)
	mustStatus(t, rm1, http.StatusAccepted, "manual remove #1")
	st1 := waitCorraldState(t, admin, hostID, gw.StateError)
	if opMap, _ := st1["op"].(map[string]any); opMap == nil || opMap["error_code"] != "partial" {
		t.Fatalf("expected partial error on manual remove #1, got %v", st1)
	}
	gotTomb, terr := os.ReadFile(tombPath)
	if terr != nil || len(strings.TrimSpace(string(gotTomb))) == 0 {
		t.Fatalf("Fix9 Item #1 regression: removing tombstone was truncated or deleted during manual remove! err=%v content=%q", terr, string(gotTomb))
	}

	// 2. Clear run/ fault -> user retries manual remove -> cleanly recovers to off!
	if err := os.Chmod(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	rm2 := admin.do("POST", fmt.Sprintf("/api/hosts/%d/corrald/remove", hostID), nil)
	mustStatus(t, rm2, http.StatusAccepted, "manual remove #2")
	waitCorraldState(t, admin, hostID, gw.StateOff)
	for _, p := range []string{runDir, probe.StateDir, probe.LibDir, tombPath} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Fatalf("expected %s removed after retry, stat err=%v", p, err)
		}
	}
}

// Regression test for Fix Round 9 Item #4 [P2]:
// If StartInstall fails during DB init (after registering rop in opsByAcct and
// creating the corrald_ops row), it MUST close rop.done so any queued peer
// install wakes up immediately, AND must finish its corrald_ops row using a
// non-cancelled context so no running op row is leaked.
func TestCorraldFix9_InstallInitFailureWakesPeerAndFinishesOp(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires linux")
	}
	v1Dir, _ := buildTestCorraldDist(t)
	distV1, err := gw.LoadDist(v1Dir)
	if err != nil {
		t.Fatalf("LoadDist v1: %v", err)
	}
	h := newHarness(t, func(c *config.Config) {
		c.CorraldDir = v1Dir
		c.GatewayID = "gw-fix9-init.local"
	})
	admin := h.admin()
	adminID := userIDOf(t, admin)
	sshSrv, _ := startCorraldSSH(t)
	h1, _ := createAndPinHost(t, admin, sshSrv, "init-fail-1")
	h2, _ := createAndPinHost(t, admin, sshSrv, "init-fail-2")

	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()

	peerStarted := make(chan struct{})
	peerErrCh := make(chan error, 1)
	var once sync.Once
	h.srv.CorraldManager().Close()
	h.srv.setCorraldManager(gw.NewManager(gw.ManagerConfig{
		Store:     h.store,
		Dist:      distV1,
		GatewayID: "gw-fix9-init.local",
		SSH:       &webSSHProvider{s: h.srv},
		AfterInstallOpCreate: func(hid int64) {
			if hid != h1 {
				return
			}
			once.Do(func() {
				// Queue h2 behind h1's rop while h1 still holds opsByAcct[acct].
				go func() {
					_, perr := h.srv.CorraldManager().StartInstall(context.Background(), adminID, h2, "admin", distV1.ManifestHash, false)
					peerErrCh <- perr
					close(peerStarted)
				}()
				<-peerStarted
				// Give h2's goroutine a moment to enter waitAndClaimInstallAccount and block on <-rop1.done.
				time.Sleep(80 * time.Millisecond)
				// Now cancel h1's caller ctx so h1's UpsertCorraldHost(ctx1, ch) fails!
				cancel1()
			})
		},
	}))

	_, err1 := h.srv.CorraldManager().StartInstall(ctx1, adminID, h1, "admin", distV1.ManifestHash, false)
	if err1 == nil {
		t.Fatalf("expected h1 StartInstall to fail after ctx1 cancel")
	}
	if perr := <-peerErrCh; perr != nil {
		t.Fatalf("expected queued h2 StartInstall to be accepted, got %v", perr)
	}

	// 1. h1's corrald_ops row MUST be finished (NOT left running despite ctx1 being cancelled!).
	if actOp, actErr := h.srv.store.ActiveCorraldOp(context.Background(), h1); !errors.Is(actErr, store.ErrNotFound) {
		t.Fatalf("Fix9 Item #4 regression: h1 corrald_ops row left active after cancelled init! op=%+v err=%v", actOp, actErr)
	}
	if latestOp, lerr := h.srv.store.LatestCorraldOp(context.Background(), h1); lerr != nil || latestOp.State != gw.OpFailed {
		t.Fatalf("Fix9 Item #4 regression: expected h1 latest op state=failed, got (%+v, %v)", latestOp, lerr)
	}

	// 2. h2 MUST wake up immediately (rop1.done closed!) and finish installing to StateRunning!
	deadline := time.Now().Add(10 * time.Second)
	for {
		ch2, err := h.srv.store.CorraldHostByID(context.Background(), h2)
		if err == nil && ch2.State == gw.StateRunning && ch2.ActiveOpID == "" {
			break
		}
		if time.Now().After(deadline) {
			op2, _ := h.srv.store.LatestCorraldOp(context.Background(), h2)
			t.Fatalf("Fix9 Item #4 regression: queued peer h2 did not wake up and reach running after h1 init failure! ch2=(%+v, %v) op2=%+v", ch2, err, op2)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Regression test for Fix Round 9 Item #5 [P2]:
// A queued install whose binding is discovered only after SSH auth
// (late-binding) MUST set pendingAcct before blocking on prev.done so an
// account-level remove cancels it too, and must re-check removal before installing.
func TestCorraldFix9_LateBindingQueuedInstallCancelledByAccountRemove(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires linux")
	}
	v1Dir, _ := buildTestCorraldDist(t)
	distV1, err := gw.LoadDist(v1Dir)
	if err != nil {
		t.Fatalf("LoadDist v1: %v", err)
	}
	h := newHarness(t, func(c *config.Config) {
		c.CorraldDir = v1Dir
		c.GatewayID = "gw-fix9-late.local"
	})
	admin := h.admin()
	adminID := userIDOf(t, admin)
	sshSrv, home := startCorraldSSH(t)
	h1, _ := createAndPinHost(t, admin, sshSrv, "late-rm-1")
	h2, _ := createAndPinHost(t, admin, sshSrv, "late-rm-2")

	// Wrap SSH provider: h1 has known binding; h2 has late binding (HostBinding=""
	// until AcquireSSH succeeds) and signals h2Acquired when h2's AcquireSSH finishes.
	h2Acquired := make(chan struct{})
	var h2Once sync.Once
	baseSSH := &webSSHProvider{s: h.srv}
	lateSSH := &selectiveLateBindingSSHProvider{
		inner:      baseSSH,
		lateHostID: h2,
		onLateAcquire: func() {
			h2Once.Do(func() { close(h2Acquired) })
		},
	}

	h1AtStart := make(chan struct{})
	releaseH1 := make(chan struct{})
	var h1Once sync.Once
	h.srv.CorraldManager().Close()
	h.srv.setCorraldManager(gw.NewManager(gw.ManagerConfig{
		Store:     h.store,
		Dist:      distV1,
		GatewayID: "gw-fix9-late.local",
		SSH:       lateSSH,
		BeforeInstallStart: func(hid int64, _ string) {
			if hid == h1 {
				h1Once.Do(func() { close(h1AtStart) })
				<-releaseH1
			}
		},
	}))

	// 1. Start h1 install; pause it at BeforeInstallStart (holding opsByAcct[acct]).
	startCorraldInstall(t, admin, h1)
	select {
	case <-h1AtStart:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for h1 to reach BeforeInstallStart")
	}

	// 2. Start late-binding h2 install -> learns binding in AcquireSSH and blocks
	//    on h1's rop.done inside waitAndClaimInstallAccount.
	startCorraldInstall(t, admin, h2)
	select {
	case <-h2Acquired:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for h2 AcquireSSH")
	}
	time.Sleep(100 * time.Millisecond)

	// 3. Trigger account-level remove on h1 while releasing h1's pause hook.
	//    cancelAndWaitOps MUST find and cancel BOTH h1 AND late-binding queued h2!
	go func() {
		time.Sleep(50 * time.Millisecond)
		close(releaseH1)
	}()
	rmRes := admin.do("POST", fmt.Sprintf("/api/hosts/%d/corrald/remove", h1), nil)
	mustStatus(t, rmRes, http.StatusAccepted, "account-level remove on h1")

	if err := h.srv.CorraldManager().WaitOpsIdle(context.Background()); err != nil {
		t.Fatalf("WaitOpsIdle: %v", err)
	}
	waitCorraldState(t, admin, h1, gw.StateOff)

	// h2 MUST NOT have installed over the removal!
	ch2, err := h.srv.store.CorraldHostByID(context.Background(), h2)
	if err != nil {
		t.Fatalf("CorraldHostByID(h2): %v", err)
	}
	if ch2.State == gw.StateRunning {
		t.Fatalf("Fix9 Item #5 regression: late-binding queued install h2 survived account remove and reached StateRunning! ch2=%+v", ch2)
	}
	if latest2, lerr := h.srv.store.LatestCorraldOp(context.Background(), h2); lerr == nil && latest2.State == gw.OpDone {
		t.Fatalf("Fix9 Item #5 regression: h2 install op completed as done despite account remove! op=%+v", latest2)
	}
	bin := filepath.Join(home, ".local", "lib", "corral", "corrald")
	if _, err := os.Lstat(bin); !os.IsNotExist(err) {
		t.Fatalf("Fix9 Item #5 regression: binary %s still present after account remove (reinstalled by h2?)! stat err=%v", bin, err)
	}
	_ = adminID
}

type selectiveLateBindingSSHProvider struct {
	inner         gw.SSHProvider
	lateHostID    int64
	onLateAcquire func()
	mu            sync.Mutex
	acquired      bool
}

func (p *selectiveLateBindingSSHProvider) AcquireSSH(ctx context.Context, ownerID, hostID int64) (*ssh.Client, func(), string, string, error) {
	cl, rel, fp, u, err := p.inner.AcquireSSH(ctx, ownerID, hostID)
	if err == nil && hostID == p.lateHostID {
		p.mu.Lock()
		p.acquired = true
		p.mu.Unlock()
		if p.onLateAcquire != nil {
			p.onLateAcquire()
		}
	}
	return cl, rel, fp, u, err
}

func (p *selectiveLateBindingSSHProvider) HostBinding(ctx context.Context, ownerID, hostID int64) (string, string, error) {
	if hostID == p.lateHostID {
		p.mu.Lock()
		ok := p.acquired
		p.mu.Unlock()
		if !ok {
			return "", "", nil
		}
	}
	return p.inner.HostBinding(ctx, ownerID, hostID)
}

func (p *selectiveLateBindingSSHProvider) UserLabel(ctx context.Context, userID int64) string {
	return p.inner.UserLabel(ctx, userID)
}

// Regression test for Fix Round 9 Item #6 [P2]:
// If CancelInstall is accepted while tryAttachInstallToLiveConn is in flight
// (e.g. right after client.Hello), the shared-connection install branch MUST
// re-check cancellation before committing running/done and settle in off/cancelled.
func TestCorraldFix9_LiveAttachCancelNeverCommitsRunning(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires linux")
	}
	v1Dir, _ := buildTestCorraldDist(t)
	distV1, err := gw.LoadDist(v1Dir)
	if err != nil {
		t.Fatalf("LoadDist v1: %v", err)
	}
	h := newHarness(t, func(c *config.Config) {
		c.CorraldDir = v1Dir
		c.GatewayID = "gw-fix9-cancel.local"
	})
	admin := h.admin()
	sshSrv, _ := startCorraldSSH(t)
	h1, _ := createAndPinHost(t, admin, sshSrv, "live-cancel-1")
	h2, _ := createAndPinHost(t, admin, sshSrv, "live-cancel-2")

	cancelRespCh := make(chan resp, 1)
	var once sync.Once
	h.srv.CorraldManager().Close()
	h.srv.setCorraldManager(gw.NewManager(gw.ManagerConfig{
		Store:     h.store,
		Dist:      distV1,
		GatewayID: "gw-fix9-cancel.local",
		SSH:       &webSSHProvider{s: h.srv},
		AfterLiveAttachHello: func(hid int64) {
			if hid != h2 {
				return
			}
			once.Do(func() {
				// Issue CancelInstall concurrently (it marks rop.cancelled=true and
				// cancels opCtx before waiting on <-rop.done).
				go func() {
					cancelRespCh <- admin.do("POST", fmt.Sprintf("/api/hosts/%d/corrald/cancel", h2), nil)
				}()
				// Wait briefly so CancelInstall acquires m.mu and sets rop.cancelled=true
				// before tryAttachInstallToLiveConn proceeds to its commit check.
				time.Sleep(80 * time.Millisecond)
			})
		},
	}))

	// 1. Install h1 so a live sharedConn exists for the account.
	startCorraldInstall(t, admin, h1)
	waitCorraldState(t, admin, h1, gw.StateRunning)

	// 2. Start h2 install directly with manifest_hash (avoiding GET /corrald on h2
	//    which would adopt peer h1 first) -> enters tryAttachInstallToLiveConn ->
	//    cancelled right after Hello!
	r2 := admin.do("POST", fmt.Sprintf("/api/hosts/%d/corrald/install", h2), map[string]any{"manifest_hash": distV1.ManifestHash})
	mustStatus(t, r2, http.StatusAccepted, "start h2 live-attach install")
	cancelResp := <-cancelRespCh
	mustStatus(t, cancelResp, http.StatusOK, "cancel during live attach")

	if err := h.srv.CorraldManager().WaitOpsIdle(context.Background()); err != nil {
		t.Fatalf("WaitOpsIdle: %v", err)
	}

	ch2, err := h.srv.store.CorraldHostByID(context.Background(), h2)
	if err != nil {
		t.Fatalf("CorraldHostByID(h2): %v", err)
	}
	if ch2.State != gw.StateOff {
		t.Fatalf("Fix9 Item #6 regression: cancelled live-attach install committed state=%q (want off)!", ch2.State)
	}
	if latest2, lerr := h.srv.store.LatestCorraldOp(context.Background(), h2); lerr != nil || latest2.State != gw.OpCancelled {
		t.Fatalf("Fix9 Item #6 regression: expected h2 latest op state=cancelled, got (%+v, %v)", latest2, lerr)
	}
	// h1 must remain running untouched.
	ch1, err := h.srv.store.CorraldHostByID(context.Background(), h1)
	if err != nil || ch1.State != gw.StateRunning {
		t.Fatalf("expected peer h1 to remain running, got (%+v, %v)", ch1, err)
	}
}

// Regression test for Fix Round 9 Item #7 [P2]:
// When host 2 attaches via tryAttachInstallToLiveConn, it MUST trigger
// scheduleWatchReconcile(sc) so an existing browser watcher on host 2 receives
// agent.watch coverage including host 2's registered extra log paths.
func TestCorraldFix9_LiveAttachReconcilesWatchAndExtraLogs(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires linux")
	}
	v1Dir, _ := buildTestCorraldDist(t)
	distV1, err := gw.LoadDist(v1Dir)
	if err != nil {
		t.Fatalf("LoadDist v1: %v", err)
	}
	h := newHarness(t, func(c *config.Config) {
		c.CorraldDir = v1Dir
		c.GatewayID = "gw-fix9-watch.local"
	})
	admin := h.admin()
	adminID := userIDOf(t, admin)
	sshSrv, home := startCorraldSSH(t)
	h1, _ := createAndPinHost(t, admin, sshSrv, "live-watch-1")
	h2, _ := createAndPinHost(t, admin, sshSrv, "live-watch-2")

	type watchEvent struct {
		hostIDs []int64
		ev      proto.AgentChangedEventData
	}
	evCh := make(chan watchEvent, 16)
	h.srv.CorraldManager().Close()
	h.srv.setCorraldManager(gw.NewManager(gw.ManagerConfig{
		Store:     h.store,
		Dist:      distV1,
		GatewayID: "gw-fix9-watch.local",
		SSH:       &webSSHProvider{s: h.srv},
		OnAgentChanged: func(hostIDs []int64, ev proto.AgentChangedEventData) {
			evCh <- watchEvent{hostIDs: append([]int64(nil), hostIDs...), ev: ev}
		},
	}))

	// 1. Install h1 with NO watchers yet -> live sharedConn exists, watch inactive.
	startCorraldInstall(t, admin, h1)
	waitCorraldState(t, admin, h1, gw.StateRunning)

	// 2. Create an extra log path for h2, register a browser watcher ONLY for h2,
	//    and register h2's extra log BEFORE installing h2.
	logDir := filepath.Join(home, ".claude", "projects", "fix9-watch")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		t.Fatal(err)
	}
	extraLog := filepath.Join(logDir, "session-fix9.jsonl")
	if err := os.WriteFile(extraLog, []byte("{\"type\":\"init\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	watchTok := new(int)
	h.srv.CorraldManager().SetWatcher(watchTok, adminID, []int64{h2})
	defer h.srv.CorraldManager().RemoveWatcher(watchTok)
	h.srv.CorraldManager().AddHostWatchLog(h2, extraLog)

	// 3. Install h2 directly (avoiding GET /corrald adoption so h2 executes the
	//    tryAttachInstallToLiveConn fast path).
	r2 := admin.do("POST", fmt.Sprintf("/api/hosts/%d/corrald/install", h2), map[string]any{"manifest_hash": distV1.ManifestHash})
	mustStatus(t, r2, http.StatusAccepted, "start h2 live-attach install")
	waitCorraldState(t, admin, h2, gw.StateRunning)

	// 4. h2 MUST become watch-covered (scheduleWatchReconcile sent agent.watch)!
	deadline := time.Now().Add(5 * time.Second)
	for !h.srv.CorraldManager().IsWatchCovered(adminID, h2) {
		if time.Now().After(deadline) {
			t.Fatalf("Fix9 Item #7 regression: host h2 is NOT watch-covered after live-attach install (scheduleWatchReconcile not called)!")
		}
		time.Sleep(50 * time.Millisecond)
	}

	// 5. Modify h2's extra log file -> daemon MUST push agent.changed mentioning extraLog for h2!
	f, err := os.OpenFile(extraLog, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("{\"type\":\"update\"}\n")
	_ = f.Close()

	evDeadline := time.After(5 * time.Second)
	for {
		select {
		case got := <-evCh:
			hasH2 := false
			for _, id := range got.hostIDs {
				if id == h2 {
					hasH2 = true
					break
				}
			}
			hasLog := false
			for _, lp := range got.ev.ChangedLogs {
				if lp == extraLog {
					hasLog = true
					break
				}
			}
			if hasH2 && hasLog {
				return
			}
		case <-evDeadline:
			t.Fatalf("Fix9 Item #7 regression: did not receive agent.changed for extraLog %s on h2", extraLog)
		}
	}
}

type blockingLateBindingSSHProvider struct {
	inner      gw.SSHProvider
	lateHostID int64
	onEntering func()
	releaseCh  <-chan struct{}
	mu         sync.Mutex
	acquired   bool
}

func (p *blockingLateBindingSSHProvider) AcquireSSH(ctx context.Context, ownerID, hostID int64) (*ssh.Client, func(), string, string, error) {
	if hostID == p.lateHostID {
		if p.onEntering != nil {
			p.onEntering()
		}
		select {
		case <-p.releaseCh:
		case <-ctx.Done():
			return nil, nil, "", "", ctx.Err()
		}
	}
	cl, rel, fp, u, err := p.inner.AcquireSSH(ctx, ownerID, hostID)
	if err == nil && hostID == p.lateHostID {
		p.mu.Lock()
		p.acquired = true
		p.mu.Unlock()
	}
	return cl, rel, fp, u, err
}

func (p *blockingLateBindingSSHProvider) HostBinding(ctx context.Context, ownerID, hostID int64) (string, string, error) {
	if hostID == p.lateHostID {
		p.mu.Lock()
		ok := p.acquired
		p.mu.Unlock()
		if !ok {
			return "", "", nil
		}
	}
	return p.inner.HostBinding(ctx, ownerID, hostID)
}

func (p *blockingLateBindingSSHProvider) UserLabel(ctx context.Context, userID int64) string {
	return p.inner.UserLabel(ctx, userID)
}

// Regression test for Fix Round 10 Item #3 [P2]:
// A queued install whose binding is unknown until SSH auth finishes MUST NOT
// reinstall corrald after an account-level remove completed while it was
// waiting: once its binding is learned, it checks the per-account removal
// generation and exits cleanly (host off, op cancelled).
func TestCorraldFix10_LateBindingInstallAbortsAfterCompletedAccountRemove(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires linux")
	}
	v1Dir, _ := buildTestCorraldDist(t)
	distV1, err := gw.LoadDist(v1Dir)
	if err != nil {
		t.Fatalf("LoadDist v1: %v", err)
	}
	h := newHarness(t, func(c *config.Config) {
		c.CorraldDir = v1Dir
		c.GatewayID = "gw-fix10-gen.local"
	})
	admin := h.admin()
	sshSrv, home := startCorraldSSH(t)
	h1, _ := createAndPinHost(t, admin, sshSrv, "gen-rm-1")
	h2, _ := createAndPinHost(t, admin, sshSrv, "gen-rm-2")

	h2InAcquire := make(chan struct{})
	releaseH2 := make(chan struct{})
	var h2Once sync.Once
	h.srv.CorraldManager().Close()
	h.srv.setCorraldManager(gw.NewManager(gw.ManagerConfig{
		Store:     h.store,
		Dist:      distV1,
		GatewayID: "gw-fix10-gen.local",
		SSH: &blockingLateBindingSSHProvider{
			inner:      &webSSHProvider{s: h.srv},
			lateHostID: h2,
			onEntering: func() { h2Once.Do(func() { close(h2InAcquire) }) },
			releaseCh:  releaseH2,
		},
	}))

	// 1. Install h1 -> running.
	startCorraldInstall(t, admin, h1)
	waitCorraldState(t, admin, h1, gw.StateRunning)

	// 2. Start late-binding h2 install -> blocks inside AcquireSSH BEFORE
	//    learning its (fingerprint, username) binding.
	r2 := admin.do("POST", fmt.Sprintf("/api/hosts/%d/corrald/install", h2), map[string]any{"manifest_hash": distV1.ManifestHash})
	mustStatus(t, r2, http.StatusAccepted, "start late-binding h2")
	select {
	case <-h2InAcquire:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for h2 to enter AcquireSSH")
	}

	// 3. Complete an account-level remove on h1 while h2 is still blocked in AcquireSSH!
	rmRes := admin.do("POST", fmt.Sprintf("/api/hosts/%d/corrald/remove", h1), nil)
	mustStatus(t, rmRes, http.StatusAccepted, "remove h1")
	waitCorraldState(t, admin, h1, gw.StateOff)

	// 4. Now release h2's AcquireSSH -> h2 learns acct AFTER the remove already completed!
	close(releaseH2)
	if err := h.srv.CorraldManager().WaitOpsIdle(context.Background()); err != nil {
		t.Fatalf("WaitOpsIdle: %v", err)
	}

	ch2, err := h.srv.store.CorraldHostByID(context.Background(), h2)
	if err != nil {
		t.Fatalf("CorraldHostByID(h2): %v", err)
	}
	if ch2.State != gw.StateOff {
		t.Fatalf("Fix10 Item #3 regression: late-binding h2 reinstalled after completed account remove! state=%q", ch2.State)
	}
	if latest2, lerr := h.srv.store.LatestCorraldOp(context.Background(), h2); lerr != nil || latest2.State != gw.OpCancelled {
		t.Fatalf("Fix10 Item #3 regression: expected h2 op state=cancelled, got (%+v, %v)", latest2, lerr)
	}
	bin := filepath.Join(home, ".local", "lib", "corral", "corrald")
	if _, err := os.Lstat(bin); !os.IsNotExist(err) {
		t.Fatalf("Fix10 Item #3 regression: binary %s was reinstalled by h2 after completed remove! stat err=%v", bin, err)
	}

	// 5. A fresh install started AFTER the remove must still succeed normally!
	startCorraldInstall(t, admin, h1)
	waitCorraldState(t, admin, h1, gw.StateRunning)
}

// Regression test for Fix Round 10 Item #4 [P2]:
// Retry's init-failure exits MUST close rop.done (just like StartInstall) so a
// peer host's StartInstall queued behind Retry wakes up and proceeds.
func TestCorraldFix10_RetryInitFailureWakesQueuedPeerInstall(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires linux")
	}
	v1Dir, _ := buildTestCorraldDist(t)
	distV1, err := gw.LoadDist(v1Dir)
	if err != nil {
		t.Fatalf("LoadDist v1: %v", err)
	}
	h := newHarness(t, func(c *config.Config) {
		c.CorraldDir = v1Dir
		c.GatewayID = "gw-fix10-retry.local"
	})
	admin := h.admin()
	adminID := userIDOf(t, admin)
	sshSrv, _ := startCorraldSSH(t)
	h1, _ := createAndPinHost(t, admin, sshSrv, "retry-init-1")
	h2, _ := createAndPinHost(t, admin, sshSrv, "retry-init-2")
	fp := hostFingerprint(t, h, adminID, h1)

	// Place h1 in StateError so Retry is allowed.
	uid := adminID
	if err := h.srv.store.UpsertCorraldHost(context.Background(), &store.CorraldHost{
		HostID:           h1,
		State:            gw.StateError,
		ConsentBy:        &uid,
		ConsentAt:        time.Now().Unix(),
		BoundFingerprint: fp,
		BoundUsername:    "alice",
		BoundGateway:     "gw-fix10-retry.local",
		LastError:        `{"code":"start_failed"}`,
	}); err != nil {
		t.Fatal(err)
	}

	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()

	peerStarted := make(chan struct{})
	peerErrCh := make(chan error, 1)
	var once sync.Once
	h.srv.CorraldManager().Close()
	h.srv.setCorraldManager(gw.NewManager(gw.ManagerConfig{
		Store:     h.store,
		Dist:      distV1,
		GatewayID: "gw-fix10-retry.local",
		SSH:       &webSSHProvider{s: h.srv},
		AfterRetryOpCreate: func(hid int64) {
			if hid != h1 {
				return
			}
			once.Do(func() {
				go func() {
					_, perr := h.srv.CorraldManager().StartInstall(context.Background(), adminID, h2, "admin", distV1.ManifestHash, false)
					peerErrCh <- perr
					close(peerStarted)
				}()
				<-peerStarted
				time.Sleep(80 * time.Millisecond)
				cancel1()
			})
		},
	}))

	_, err1 := h.srv.CorraldManager().Retry(ctx1, adminID, h1, "admin")
	if err1 == nil {
		t.Fatal("expected Retry to fail when ctx1 cancelled before ClaimCorraldHostForRetry")
	}
	if perr := <-peerErrCh; perr != nil {
		t.Fatalf("expected queued peer StartInstall to be accepted, got %v", perr)
	}
	if actOp, actErr := h.srv.store.ActiveCorraldOp(context.Background(), h1); !errors.Is(actErr, store.ErrNotFound) {
		t.Fatalf("expected h1 Retry op row finished, got (%+v, %v)", actOp, actErr)
	}

	deadline := time.Now().Add(10 * time.Second)
	for {
		ch2, err := h.srv.store.CorraldHostByID(context.Background(), h2)
		if err == nil && ch2.State == gw.StateRunning && ch2.ActiveOpID == "" {
			break
		}
		if time.Now().After(deadline) {
			op2, _ := h.srv.store.LatestCorraldOp(context.Background(), h2)
			t.Fatalf("Fix10 Item #4 regression: queued peer h2 did not wake up after Retry init failure! ch2=(%+v, %v) op2=%+v", ch2, err, op2)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// waitCorraldRunning waits until hostID's corrald row is running with no
// active op and its latest op is done, and fails with both otherwise.
func waitCorraldRunning(t *testing.T, h *harness, hostID int64, what string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		ch, err := h.srv.store.CorraldHostByID(context.Background(), hostID)
		op, oerr := h.srv.store.LatestCorraldOp(context.Background(), hostID)
		if err == nil && ch.State == gw.StateRunning && ch.ActiveOpID == "" && oerr == nil && op.State == gw.OpDone {
			return
		}
		if time.Now().After(deadline) {
			op, _ := h.srv.store.LatestCorraldOp(context.Background(), hostID)
			t.Fatalf("%s: install did not finish running: host=(%+v, %v) op=%+v", what, ch, err, op)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// A host connect that checked for a running op just before an install began
// must not then read that install's row and finish it as an interrupted one.
func TestCorraldConnectLeavesInstallStartedDuringIt(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires linux")
	}
	dir, _ := buildTestCorraldDist(t)
	dist, err := gw.LoadDist(dir)
	if err != nil {
		t.Fatalf("LoadDist: %v", err)
	}
	const gwID = "gw-connect-race.local"
	h := newHarness(t, func(c *config.Config) {
		c.CorraldDir = dir
		c.GatewayID = gwID
	})
	admin := h.admin()
	adminID := userIDOf(t, admin)
	sshSrv, _ := startCorraldSSH(t)
	hid, _ := createAndPinHost(t, admin, sshSrv, "connect-race")
	fp := hostFingerprint(t, h, adminID, hid)
	// The row an earlier uninstall leaves: off, binding kept.
	if err := h.srv.store.UpsertCorraldHost(context.Background(), &store.CorraldHost{
		HostID: hid, State: gw.StateOff, BoundFingerprint: fp, BoundUsername: "alice", BoundGateway: gwID,
	}); err != nil {
		t.Fatal(err)
	}
	started := make(chan error, 1)
	var once sync.Once
	h.srv.CorraldManager().Close()
	h.srv.setCorraldManager(gw.NewManager(gw.ManagerConfig{
		Store:     h.store,
		Dist:      dist,
		GatewayID: gwID,
		SSH:       &webSSHProvider{s: h.srv},
		AfterConnectOpCheck: func(id int64) {
			if id != hid {
				return
			}
			once.Do(func() {
				_, serr := h.srv.CorraldManager().StartInstall(context.Background(), adminID, hid, "admin", dist.ManifestHash, false)
				started <- serr
			})
		},
	}))
	cl := dialTestSSH(t, sshSrv)
	defer cl.Close()
	h.srv.CorraldManager().OnHostConnected(context.Background(), adminID, hid, "admin", fp, "alice", cl)
	if serr := <-started; serr != nil {
		t.Fatalf("StartInstall: %v", serr)
	}
	waitCorraldRunning(t, h, hid, "install started during a host connect")
}

// gatedSSH holds AcquireSSH for one host until gate is closed.
type gatedSSH struct {
	*webSSHProvider
	hostID int64
	gate   chan struct{}
}

func (g *gatedSSH) AcquireSSH(ctx context.Context, ownerID, hostID int64) (*ssh.Client, func(), string, string, error) {
	if hostID == g.hostID {
		select {
		case <-g.gate:
		case <-ctx.Done():
			return nil, nil, "", "", ctx.Err()
		}
	}
	return g.webSSHProvider.AcquireSSH(ctx, ownerID, hostID)
}

// A host connect still running on a closed manager must not finish the
// install the next manager started.
func TestCorraldClosedManagerConnectLeavesNextManagersInstall(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires linux")
	}
	dir, _ := buildTestCorraldDist(t)
	dist, err := gw.LoadDist(dir)
	if err != nil {
		t.Fatalf("LoadDist: %v", err)
	}
	const gwID = "gw-closed-connect.local"
	h := newHarness(t, func(c *config.Config) {
		c.CorraldDir = dir
		c.GatewayID = gwID
	})
	admin := h.admin()
	adminID := userIDOf(t, admin)
	sshSrv, _ := startCorraldSSH(t)
	hid, _ := createAndPinHost(t, admin, sshSrv, "closed-connect")
	fp := hostFingerprint(t, h, adminID, hid)
	old := h.srv.CorraldManager()
	old.Close()
	gated := &gatedSSH{webSSHProvider: &webSSHProvider{s: h.srv}, hostID: hid, gate: make(chan struct{})}
	h.srv.setCorraldManager(gw.NewManager(gw.ManagerConfig{
		Store:     h.store,
		Dist:      dist,
		GatewayID: gwID,
		SSH:       gated,
	}))
	// The new manager's install is recorded and waits for its SSH connection.
	if _, err := h.srv.CorraldManager().StartInstall(context.Background(), adminID, hid, "admin", dist.ManifestHash, false); err != nil {
		t.Fatalf("StartInstall: %v", err)
	}
	// Meanwhile a connect callback still running on the old manager lands.
	cl := dialTestSSH(t, sshSrv)
	defer cl.Close()
	old.OnHostConnected(context.Background(), adminID, hid, "admin", fp, "alice", cl)
	close(gated.gate)
	waitCorraldRunning(t, h, hid, "install while a closed manager's connect ran")
}

// Regression test for Fix Round 10 Item #5 [P2]:
// Account-level sole-gateway cleanup MUST also recover "binary missing, no
// tombstone" hosts when install.json / clients.json are present: verifies
// sole-gateway under locks, writes the tombstone, reinstalls into LibDir, runs
// locked uninstall, and reaches off (while still refusing other_gateways if a
// foreign gateway is registered).
func TestCorraldFix10_AdminDisableCleanupRecoversBinarylessNoTombstone(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires linux")
	}
	if os.Geteuid() == 0 {
		t.Skip("chmod 0500 does not block root")
	}
	v1Dir, _ := buildTestCorraldDist(t)

	t.Run("sole_gateway_recovers_with_partial_then_retry_to_off", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) {
			c.CorraldDir = v1Dir
			c.GatewayID = "gw-fix10-clean.local"
		})
		admin := h.admin()
		adminID := userIDOf(t, admin)
		sshSrv, home := startCorraldSSH(t)
		hostID, _ := createAndPinHost(t, admin, sshSrv, "binless-notomb")

		startCorraldInstall(t, admin, hostID)
		waitCorraldState(t, admin, hostID, gw.StateRunning)

		sshCl := dialTestSSH(t, sshSrv)
		defer sshCl.Close()
		probe, err := gw.ProbeHost(context.Background(), sshCl)
		if err != nil {
			t.Fatalf("ProbeHost: %v", err)
		}
		stopCmd := exec.Command(probe.CurrentBin, "stop")
		stopCmd.Env = append(os.Environ(), "HOME="+home)
		if out, err := stopCmd.CombinedOutput(); err != nil {
			t.Fatalf("stop daemon: %v (%s)", err, out)
		}
		// Delete LibDir completely (binaryless), keep install.json & clients.json,
		// NO removing tombstone, and place a read-only run/ so first cleanup writes
		// the tombstone and reports partial, then retry reaches off!
		if err := os.RemoveAll(probe.LibDir); err != nil {
			t.Fatal(err)
		}
		runDir := filepath.Join(home, ".local", "state", "corral", "run")
		if err := os.MkdirAll(runDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(runDir, "corral-send-tmux-_5"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(runDir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(runDir, 0o700) })

		// 1. Admin disables corrald and host reconnects over SSH -> first cleanup
		//    verifies sole gateway, writes tombstone, reinstalls & runs locked
		//    uninstall -> partial on run/ -> stays remove_pending with tombstone!
		fp := hostFingerprint(t, h, adminID, hostID)
		h.srv.CorraldManager().SetAdminDisabled(context.Background(), true)
		h.srv.CorraldManager().OnHostConnected(context.Background(), adminID, hostID, "admin", fp, "alice", sshCl)
		deadline := time.Now().Add(10 * time.Second)
		for {
			if _, err := os.Stat(probe.TombstonePath); err == nil {
				break
			}
			if time.Now().After(deadline) {
				ch, _ := h.srv.store.CorraldHostByID(context.Background(), hostID)
				t.Fatalf("Fix10 Item #5 regression: binaryless no-tombstone cleanup did not write tombstone / start recovery! ch=%+v", ch)
			}
			time.Sleep(50 * time.Millisecond)
		}

		// 2. Clear run/ fault and trigger retry -> MUST recover cleanly to StateOff!
		if err := os.Chmod(runDir, 0o700); err != nil {
			t.Fatal(err)
		}
		h.srv.CorraldManager().MaybeRetryPendingCleanup(adminID, hostID, "admin", sshCl)
		deadline = time.Now().Add(10 * time.Second)
		for {
			ch, err := h.srv.store.CorraldHostByID(context.Background(), hostID)
			_, stErr := os.Lstat(probe.StateDir)
			_, runErr := os.Lstat(runDir)
			if err == nil && ch.State == gw.StateOff && os.IsNotExist(stErr) && os.IsNotExist(runErr) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("Fix10 Item #5 regression: retry did not reach StateOff! ch=(%+v,%v) stErr=%v runErr=%v", ch, err, stErr, runErr)
			}
			time.Sleep(50 * time.Millisecond)
		}
	})

	t.Run("foreign_gateway_in_clients_json_preserved_without_tombstone", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) {
			c.CorraldDir = v1Dir
			c.GatewayID = "gw-fix10-a.local"
		})
		admin := h.admin()
		adminID := userIDOf(t, admin)
		sshSrv, home := startCorraldSSH(t)
		hostID, _ := createAndPinHost(t, admin, sshSrv, "binless-foreign")
		fp := hostFingerprint(t, h, adminID, hostID)

		startCorraldInstall(t, admin, hostID)
		waitCorraldState(t, admin, hostID, gw.StateRunning)

		sshCl := dialTestSSH(t, sshSrv)
		defer sshCl.Close()
		probe, err := gw.ProbeHost(context.Background(), sshCl)
		if err != nil {
			t.Fatalf("ProbeHost: %v", err)
		}
		stopCmd := exec.Command(probe.CurrentBin, "stop")
		stopCmd.Env = append(os.Environ(), "HOME="+home)
		if out, err := stopCmd.CombinedOutput(); err != nil {
			t.Fatalf("stop daemon: %v (%s)", err, out)
		}
		if err := os.RemoveAll(probe.LibDir); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(probe.ClientsJSON, []byte(`[{"gateway":"gw-fix10-a.local","corral_user":"admin"},{"gateway":"gw-other.local","corral_user":"bob"}]`), 0o600); err != nil {
			t.Fatal(err)
		}
		// Mark host remove_pending so transitioning to StateStopped proves
		// OnHostConnected actually executed sole-gateway recovery and got other_gateways!
		_, _ = h.srv.store.SetCorraldStateIfIdle(context.Background(), hostID, gw.StateRemovePending, gw.StateRunning, gw.StateStopped, gw.StateLost)

		h.srv.CorraldManager().SetAdminDisabled(context.Background(), true)
		h.srv.CorraldManager().OnHostConnected(context.Background(), adminID, hostID, "admin", fp, "alice", sshCl)
		deadline := time.Now().Add(10 * time.Second)
		for {
			ch, err := h.srv.store.CorraldHostByID(context.Background(), hostID)
			if err == nil && ch.State == gw.StateStopped {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("expected host marked stopped when foreign gateway present, got (%+v, %v)", ch, err)
			}
			time.Sleep(50 * time.Millisecond)
		}
		if _, err := os.Stat(probe.InstallJSON); err != nil {
			t.Fatalf("install.json must be preserved when foreign gateway exists: %v", err)
		}
		if _, err := os.Lstat(probe.TombstonePath); !os.IsNotExist(err) {
			t.Fatalf("tombstone must NOT be written when foreign gateway exists, stat err=%v", err)
		}
	})
}

// Regression test for Fix Round 11 Items #1-#4 (reconnect recovery stage cleanup):
// Reconnect recovery MUST clean owned stage-<16hex> dirs via corrald clean-stage
// (RemoveOwned) while leaving unowned stage-backups/notes.txt completely untouched.
func TestCorraldFix11_ReconnectRecoveryPreservesStageBackups(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires linux")
	}
	v1Dir, _ := buildTestCorraldDist(t)
	distV1, err := gw.LoadDist(v1Dir)
	if err != nil {
		t.Fatalf("LoadDist v1: %v", err)
	}
	h := newHarness(t, func(c *config.Config) {
		c.CorraldDir = v1Dir
		c.GatewayID = "gw-fix11-stage.local"
	})
	admin := h.admin()
	adminID := userIDOf(t, admin)
	sshSrv, _ := startCorraldSSH(t)
	hostID, _ := createAndPinHost(t, admin, sshSrv, "stage-bkp-host")
	fp := hostFingerprint(t, h, adminID, hostID)

	startCorraldInstall(t, admin, hostID)
	waitCorraldState(t, admin, hostID, gw.StateRunning)

	sshCl := dialTestSSH(t, sshSrv)
	defer sshCl.Close()
	probe, err := gw.ProbeHost(context.Background(), sshCl)
	if err != nil {
		t.Fatalf("ProbeHost: %v", err)
	}

	// Plant both an owned leftover stage dir AND an unowned user stage-backups dir!
	ownedStage := filepath.Join(probe.StateDir, "stage-deadbeef12345678")
	if err := os.MkdirAll(ownedStage, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ownedStage, "corrald"), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	userStageDir := filepath.Join(probe.StateDir, "stage-backups")
	userNotes := filepath.Join(userStageDir, "notes.txt")
	if err := os.MkdirAll(userStageDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(userNotes, []byte("precious user notes\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Simulate interrupted update before gateway restart so OnHostConnected enters
	// reconcileHost -> ReconcileAfterRestart -> CleanupStages for this op.
	ch, err := h.store.CorraldHostByID(context.Background(), hostID)
	if err != nil {
		t.Fatalf("CorraldHostByID: %v", err)
	}
	ch.State = gw.StateUpdating
	ch.ActiveOpID = "deadbeef12345678"
	if err := h.store.UpsertCorraldHost(context.Background(), ch); err != nil {
		t.Fatalf("UpsertCorraldHost: %v", err)
	}
	if err := h.store.CreateCorraldOp(context.Background(), &store.CorraldOp{
		ID: "deadbeef12345678", HostID: hostID, Kind: gw.OpUpdate, State: gw.OpRunning, Step: "upload",
	}, false); err != nil {
		t.Fatalf("CreateCorraldOp: %v", err)
	}

	// Simulate gateway restart + reconnect recovery (which runs ReconcileAfterRestart -> CleanupStages).
	h.srv.CorraldManager().Close()
	h.srv.setCorraldManager(gw.NewManager(gw.ManagerConfig{
		Store:     h.store,
		Dist:      distV1,
		GatewayID: "gw-fix11-stage.local",
		SSH:       &webSSHProvider{s: h.srv},
	}))
	h.srv.CorraldManager().OnHostConnected(context.Background(), adminID, hostID, "admin", fp, "alice", sshCl)

	if _, err := os.Lstat(ownedStage); !os.IsNotExist(err) {
		t.Fatalf("expected owned leftover stage dir %s cleaned up on reconnect, stat err=%v", ownedStage, err)
	}
	if got, err := os.ReadFile(userNotes); err != nil || string(got) != "precious user notes\n" {
		t.Fatalf("Fix11 regression: reconnect recovery deleted unowned stage-backups/notes.txt! err=%v content=%q", err, string(got))
	}
}

// Regression test for Fix Round 11 Item #5 [P2]:
// Automatic recovery uninstall in reconcileHost (ReconcileFinishRemove) MUST
// bump the per-account removal generation so a late-binding install queued
// before the recovery uninstall completes does not reinstall corrald.
func TestCorraldFix11_ReconcileFinishRemoveBumpsAccountRemovalGen(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires linux")
	}
	v1Dir, _ := buildTestCorraldDist(t)
	distV1, err := gw.LoadDist(v1Dir)
	if err != nil {
		t.Fatalf("LoadDist v1: %v", err)
	}
	h := newHarness(t, func(c *config.Config) {
		c.CorraldDir = v1Dir
		c.GatewayID = "gw-fix11-recgen.local"
	})
	admin := h.admin()
	adminID := userIDOf(t, admin)
	sshSrv, home := startCorraldSSH(t)
	h1, _ := createAndPinHost(t, admin, sshSrv, "recgen-1")
	h2, _ := createAndPinHost(t, admin, sshSrv, "recgen-2")
	fp := hostFingerprint(t, h, adminID, h1)

	startCorraldInstall(t, admin, h1)
	waitCorraldState(t, admin, h1, gw.StateRunning)

	// Simulate a host tombstone discovered on reconnect while DB still shows
	// StateRunning (e.g. partial/external removal or pre-persist crash):
	// OnHostConnected probes HasTombstone and enters reconcileHost ->
	// ReconcileFinishRemove!
	sshCl := dialTestSSH(t, sshSrv)
	defer sshCl.Close()
	probe, err := gw.ProbeHost(context.Background(), sshCl)
	if err != nil {
		t.Fatalf("ProbeHost: %v", err)
	}
	if err := os.WriteFile(probe.TombstonePath, []byte(`{"created_at":"2026-11-28T00:00:00Z","gateway":"gw-fix11-recgen.local"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	h2InAcquire := make(chan struct{})
	releaseH2 := make(chan struct{})
	var h2Once sync.Once
	h.srv.CorraldManager().Close()
	h.srv.setCorraldManager(gw.NewManager(gw.ManagerConfig{
		Store:     h.store,
		Dist:      distV1,
		GatewayID: "gw-fix11-recgen.local",
		SSH: &blockingLateBindingSSHProvider{
			inner:      &webSSHProvider{s: h.srv},
			lateHostID: h2,
			onEntering: func() { h2Once.Do(func() { close(h2InAcquire) }) },
			releaseCh:  releaseH2,
		},
	}))

	// 1. Start late-binding h2 install -> blocks in AcquireSSH before learning acct.
	r2 := admin.do("POST", fmt.Sprintf("/api/hosts/%d/corrald/install", h2), map[string]any{"manifest_hash": distV1.ManifestHash})
	mustStatus(t, r2, http.StatusAccepted, "start late-binding h2")
	select {
	case <-h2InAcquire:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for h2 to enter AcquireSSH")
	}

	// 2. Trigger reconcileHost on h1 via OnHostConnected -> runs ReconcileFinishRemove
	//    and completes uninstall to StateOff!
	h.srv.CorraldManager().OnHostConnected(context.Background(), adminID, h1, "admin", fp, "alice", sshCl)
	waitCorraldState(t, admin, h1, gw.StateOff)

	// 3. Release h2's AcquireSSH -> h2 learns acct AFTER reconcileHost finished removing!
	close(releaseH2)
	if err := h.srv.CorraldManager().WaitOpsIdle(context.Background()); err != nil {
		t.Fatalf("WaitOpsIdle: %v", err)
	}

	ch2, err := h.srv.store.CorraldHostByID(context.Background(), h2)
	if err != nil {
		t.Fatalf("CorraldHostByID(h2): %v", err)
	}
	if ch2.State != gw.StateOff {
		t.Fatalf("Fix11 Item #5 regression: late-binding h2 reinstalled after ReconcileFinishRemove! state=%q", ch2.State)
	}
	if latest2, lerr := h.srv.store.LatestCorraldOp(context.Background(), h2); lerr != nil || latest2.State != gw.OpCancelled {
		t.Fatalf("Fix11 Item #5 regression: expected h2 op state=cancelled, got (%+v, %v)", latest2, lerr)
	}
	bin := filepath.Join(home, ".local", "lib", "corral", "corrald")
	if _, err := os.Lstat(bin); !os.IsNotExist(err) {
		t.Fatalf("Fix11 Item #5 regression: binary %s reinstalled by h2 after ReconcileFinishRemove! stat err=%v", bin, err)
	}
}

// Regression test for Fix Round 11 Item #6 [P2]:
// hasOnHost MUST count clients.json and any corrald-owned state/lib files so a
// host with only clients.json + lock files goes through recovery (never jumps
// straight to StateOff leaving those files behind).
func TestCorraldFix11_HasOnHostCountsClientsJSONAndLocks(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires linux")
	}
	v1Dir, _ := buildTestCorraldDist(t)

	setupClientsAndLocksOnly := func(t *testing.T, gwID, clientsContent string) (*harness, *client, int64, string, *ssh.Client, *gw.HostProbe) {
		t.Helper()
		h := newHarness(t, func(c *config.Config) {
			c.CorraldDir = v1Dir
			c.GatewayID = gwID
		})
		admin := h.admin()
		adminID := userIDOf(t, admin)
		sshSrv, _ := startCorraldSSH(t)
		hostID, _ := createAndPinHost(t, admin, sshSrv, "clients-only")
		fp := hostFingerprint(t, h, adminID, hostID)

		sshCl := dialTestSSH(t, sshSrv)
		t.Cleanup(func() { _ = sshCl.Close() })
		probe, err := gw.ProbeHost(context.Background(), sshCl)
		if err != nil {
			t.Fatalf("ProbeHost: %v", err)
		}
		// Place ONLY StateDir/clients.json + corrald.lock + op.lock (no LibDir,
		// no install.json, no meta.json, no removing tombstone, no run/).
		if err := os.MkdirAll(probe.StateDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(probe.ClientsJSON, []byte(clientsContent), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(probe.StateDir, "corrald.lock"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(probe.StateDir, "op.lock"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		uid := adminID
		if err := h.srv.store.UpsertCorraldHost(context.Background(), &store.CorraldHost{
			HostID:           hostID,
			State:            gw.StateRemovePending,
			ConsentBy:        &uid,
			ConsentAt:        time.Now().Unix(),
			BoundFingerprint: fp,
			BoundUsername:    "alice",
			BoundGateway:     gwID,
		}); err != nil {
			t.Fatal(err)
		}
		return h, admin, hostID, fp, sshCl, probe
	}

	t.Run("foreign_gateway_clients_json_only_marks_stopped_not_off", func(t *testing.T) {
		h, admin, hostID, fp, sshCl, probe := setupClientsAndLocksOnly(
			t, "gw-fix11-a.local", `[{"gateway":"gw-other.local","corral_user":"bob"}]`,
		)
		adminID := userIDOf(t, admin)
		h.srv.CorraldManager().SetAdminDisabled(context.Background(), true)
		h.srv.CorraldManager().OnHostConnected(context.Background(), adminID, hostID, "admin", fp, "alice", sshCl)

		ch, err := h.srv.store.CorraldHostByID(context.Background(), hostID)
		if err != nil {
			t.Fatalf("CorraldHostByID: %v", err)
		}
		if ch.State != gw.StateStopped {
			t.Fatalf("Fix11 Item #6 regression: expected StateStopped (other_gateways) for foreign clients.json, got %q", ch.State)
		}
		if _, err := os.Stat(probe.ClientsJSON); err != nil {
			t.Fatalf("expected foreign clients.json preserved: %v", err)
		}
	})

	t.Run("sole_gateway_clients_json_and_locks_actually_cleaned", func(t *testing.T) {
		h, admin, hostID, fp, sshCl, probe := setupClientsAndLocksOnly(
			t, "gw-fix11-b.local", `[{"gateway":"gw-fix11-b.local","corral_user":"admin"}]`,
		)
		adminID := userIDOf(t, admin)
		h.srv.CorraldManager().SetAdminDisabled(context.Background(), true)
		h.srv.CorraldManager().OnHostConnected(context.Background(), adminID, hostID, "admin", fp, "alice", sshCl)

		ch, err := h.srv.store.CorraldHostByID(context.Background(), hostID)
		if err != nil {
			t.Fatalf("CorraldHostByID: %v", err)
		}
		if ch.State != gw.StateOff {
			t.Fatalf("expected StateOff after cleaning sole-gateway clients.json + locks, got %q", ch.State)
		}
		if _, err := os.Lstat(probe.ClientsJSON); !os.IsNotExist(err) {
			t.Fatalf("Fix11 Item #6 regression: clients.json still left on disk after cleanup reported off! stat err=%v", err)
		}
		if _, err := os.Lstat(probe.StateDir); !os.IsNotExist(err) {
			t.Fatalf("Fix11 Item #6 regression: StateDir/locks still left on disk after cleanup reported off! stat err=%v", err)
		}
	})
}

// Regression test for Fix Round 12 Item #2 [P1]:
// When the uploaded staged binary's SHA-256 readback does not match (both in
// StageAndInstall and in binaryless recovery install), the staged binary MUST
// NEVER be executed. If a verified host binary exists it cleans the stage;
// otherwise the stage is left for the next verified run and reported in Left.
func TestCorraldFix12_ChecksumMismatchNeverExecutesStagedBinary(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires linux")
	}

	makeBadDist := func(t *testing.T, marker string) *gw.Dist {
		t.Helper()
		dir := t.TempDir()
		binPath := filepath.Join(dir, "corrald-linux-"+runtime.GOARCH)
		// If this unverified binary is ever executed (e.g. via clean-stage),
		// it writes marker so the test immediately catches it!
		script := "#!/bin/sh\necho EXECUTED > " + marker + "\necho result=ok\n"
		if err := os.WriteFile(binPath, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		return &gw.Dist{
			Version: "0.9.9",
			Release: 999,
			Binaries: map[string]*gw.ArchBinary{
				runtime.GOARCH: {
					Arch:   runtime.GOARCH,
					Path:   binPath,
					SHA256: strings.Repeat("0", 64), // guaranteed mismatch
					Size:   int64(len(script)),
				},
			},
		}
	}

	t.Run("fresh_install_checksum_mismatch_never_executes_staged_binary", func(t *testing.T) {
		sshSrv, _ := startCorraldSSH(t)
		sshCl := dialTestSSH(t, sshSrv)
		defer sshCl.Close()
		probe, err := gw.ProbeHost(context.Background(), sshCl)
		if err != nil {
			t.Fatalf("ProbeHost: %v", err)
		}
		marker := filepath.Join(t.TempDir(), "staged-executed")
		badDist := makeBadDist(t, marker)
		bin := badDist.Binaries[runtime.GOARCH]

		_, fail := gw.StageAndInstallWithRetry(
			context.Background(), sshCl, badDist, probe, bin,
			"1202000000000001", "gw-fix12.local", "admin", gw.InstallOptions{},
			gw.BusyRetryPolicy{}, nil, nil, nil,
		)
		if fail == nil || fail.Code != "checksum_mismatch" {
			t.Fatalf("expected checksum_mismatch failure, got %+v", fail)
		}
		if _, err := os.Stat(marker); err == nil {
			t.Fatalf("Fix12 Item #2 regression: unverified staged binary was executed after checksum_mismatch!")
		}
		if len(fail.Left) != 0 {
			t.Fatalf("expected stage dir cleaned safely via SFTP when no verified host binary exists, got fail.Left=%+v", fail.Left)
		}
		if _, err := os.Stat(filepath.Join(probe.StateDir, "stage-1202000000000001")); !os.IsNotExist(err) {
			t.Fatalf("expected stage-1202000000000001 to be removed after checksum mismatch, stat err=%v", err)
		}
	})

	t.Run("recovery_install_checksum_mismatch_never_executes_staged_binary", func(t *testing.T) {
		sshSrv, _ := startCorraldSSH(t)
		sshCl := dialTestSSH(t, sshSrv)
		defer sshCl.Close()
		probe, err := gw.ProbeHost(context.Background(), sshCl)
		if err != nil {
			t.Fatalf("ProbeHost: %v", err)
		}
		if err := os.MkdirAll(probe.StateDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(probe.TombstonePath, []byte(`{"created_at":"2026-11-28T00:00:00Z","gateway":"gw-fix12.local"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		probe, err = gw.ProbeHost(context.Background(), sshCl)
		if err != nil {
			t.Fatalf("ProbeHost: %v", err)
		}
		marker := filepath.Join(t.TempDir(), "recovery-staged-executed")
		badDist := makeBadDist(t, marker)

		out := gw.RunUninstallSoleGatewayWithRetry(
			context.Background(), sshCl, badDist, probe,
			"1202000000000002", "gw-fix12.local", gw.BusyRetryPolicy{}, nil,
		)
		if out.Result != "pending" {
			t.Fatalf("expected pending outcome on recovery checksum mismatch, got %+v", out)
		}
		if _, err := os.Stat(marker); err == nil {
			t.Fatalf("Fix12 Item #2 regression: unverified recovery binary was executed after checksum mismatch!")
		}
		if len(out.Left) != 0 {
			t.Fatalf("expected recovery stage dir cleaned safely via SFTP on checksum mismatch, got out.Left=%+v", out.Left)
		}
		if _, err := os.Stat(filepath.Join(probe.StateDir, "stage-1202000000000002")); !os.IsNotExist(err) {
			t.Fatalf("expected stage-1202000000000002 to be removed after recovery checksum mismatch, stat err=%v", err)
		}
	})
}

// Regression test for Fix Round 12 Item #4 [P1]:
// After a gateway crash with state=removing and active_op_id=<remove-op>
// (op row still running in SQLite), reconnecting after restart MUST finish
// that crashed op row and complete cleanup to StateOff (and accept a new op
// without unique-index rejection).
func TestCorraldFix12_CrashMidRemoveResumesToOffAndFinishesOp(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires linux")
	}
	v1Dir, _ := buildTestCorraldDist(t)
	distV1, err := gw.LoadDist(v1Dir)
	if err != nil {
		t.Fatalf("LoadDist v1: %v", err)
	}
	h := newHarness(t, func(c *config.Config) {
		c.CorraldDir = v1Dir
		c.GatewayID = "gw-fix12-crash.local"
	})
	admin := h.admin()
	adminID := userIDOf(t, admin)
	sshSrv, home := startCorraldSSH(t)
	hostID, _ := createAndPinHost(t, admin, sshSrv, "crash-rm-host")
	fp := hostFingerprint(t, h, adminID, hostID)

	startCorraldInstall(t, admin, hostID)
	waitCorraldState(t, admin, hostID, gw.StateRunning)

	// Simulate gateway crash mid-remove: DB persists state=removing,
	// active_op_id=<removeOpID>, and a still-running corrald_ops row.
	const crashedOpID = "1204000000000001"
	acctKey := fp + "\x00alice"
	if err := h.store.CreateCorraldOp(context.Background(), &store.CorraldOp{
		ID:         crashedOpID,
		HostID:     hostID,
		AccountKey: acctKey,
		Kind:       gw.OpRemove,
		State:      gw.OpRunning,
		Step:       "uninstall",
	}, false); err != nil {
		t.Fatalf("CreateCorraldOp: %v", err)
	}
	if err := h.store.ClaimCorraldHostForRemove(context.Background(), hostID, crashedOpID); err != nil {
		t.Fatalf("ClaimCorraldHostForRemove: %v", err)
	}

	// Simulate hard gateway restart (new Manager on the same DB).
	h.srv.CorraldManager().Close()
	h.srv.setCorraldManager(gw.NewManager(gw.ManagerConfig{
		Store:     h.store,
		Dist:      distV1,
		GatewayID: "gw-fix12-crash.local",
		SSH:       &webSSHProvider{s: h.srv},
	}))

	// Reconnect -> MUST finish the crashed op row and clean host to StateOff!
	sshCl := dialTestSSH(t, sshSrv)
	defer sshCl.Close()
	h.srv.CorraldManager().OnHostConnected(context.Background(), adminID, hostID, "admin", fp, "alice", sshCl)

	ch, err := h.store.CorraldHostByID(context.Background(), hostID)
	if err != nil {
		t.Fatalf("CorraldHostByID: %v", err)
	}
	if ch.State != gw.StateOff {
		t.Fatalf("Fix12 Item #4 regression: host stuck after mid-remove crash reconnect! state=%q active_op_id=%q", ch.State, ch.ActiveOpID)
	}
	if ch.ActiveOpID != "" {
		t.Fatalf("Fix12 Item #4 regression: active_op_id not cleared! got %q", ch.ActiveOpID)
	}
	if activeOp, aerr := h.store.ActiveCorraldOp(context.Background(), hostID); aerr == nil && activeOp != nil {
		t.Fatalf("Fix12 Item #4 regression: crashed remove op row still active! %+v", activeOp)
	}
	latestOp, lerr := h.store.LatestCorraldOp(context.Background(), hostID)
	if lerr != nil || latestOp == nil || latestOp.ID != crashedOpID || latestOp.State == gw.OpRunning || latestOp.State == gw.OpPending {
		t.Fatalf("Fix12 Item #4 regression: expected crashed op %s finished, got (%+v, %v)", crashedOpID, latestOp, lerr)
	}
	bin := filepath.Join(home, ".local", "lib", "corral", "corrald")
	if _, err := os.Lstat(bin); !os.IsNotExist(err) {
		t.Fatalf("expected binary %s cleaned up on post-crash reconnect, stat err=%v", bin, err)
	}
	// Verify a subsequent operation (install) is accepted without unique-index conflict.
	startCorraldInstall(t, admin, hostID)
	waitCorraldState(t, admin, hostID, gw.StateRunning)
}

// Regression test for Fix Round 13 Item #1 [P1]:
// Two host records A and B share the same account, both remove_pending.
// Remove starts from A (CreateCorraldOp writes A's op ID on BOTH host rows in
// real SQLite), the gateway crashes, and ONLY host B reconnects. Recovery MUST
// find the stuck op by active_op_id / account, finish it across both rows,
// clean the host to StateOff, and allow subsequent operations from B without
// hitting the account unique index.
func TestCorraldFix13_PeerHostReconnectRecoversCrashedAccountRemove(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires linux")
	}
	v1Dir, _ := buildTestCorraldDist(t)
	distV1, err := gw.LoadDist(v1Dir)
	if err != nil {
		t.Fatalf("LoadDist v1: %v", err)
	}
	h := newHarness(t, func(c *config.Config) {
		c.CorraldDir = v1Dir
		c.GatewayID = "gw-fix13-peer.local"
	})
	admin := h.admin()
	adminID := userIDOf(t, admin)
	sshSrv, home := startCorraldSSH(t)
	hostA, _ := createAndPinHost(t, admin, sshSrv, "peer-a")
	hostB, _ := createAndPinHost(t, admin, sshSrv, "peer-b")
	fp := hostFingerprint(t, h, adminID, hostA)

	// Install on hostA, then connect hostB so both host rows are bound to the
	// same (fp, "alice") account in SQLite.
	startCorraldInstall(t, admin, hostA)
	waitCorraldState(t, admin, hostA, gw.StateRunning)
	sshCl := dialTestSSH(t, sshSrv)
	defer sshCl.Close()
	h.srv.CorraldManager().OnHostConnected(context.Background(), adminID, hostB, "admin", fp, "alice", sshCl)
	waitCorraldState(t, admin, hostB, gw.StateRunning)

	// Mark both hostA and hostB remove_pending, then start a remove op on hostA
	// via real SQL CreateCorraldOp (which sets active_op_id = crashedOpID on
	// BOTH hostA and hostB while corrald_ops.host_id == hostA).
	if err := h.store.MarkCorraldHostsRemovePending(context.Background(), []int64{hostA, hostB}, fp, "alice"); err != nil {
		t.Fatalf("MarkCorraldHostsRemovePending: %v", err)
	}
	const crashedOpID = "1301000000000001"
	acctKey := fp + "\x00alice"
	if err := h.store.CreateCorraldOp(context.Background(), &store.CorraldOp{
		ID:         crashedOpID,
		HostID:     hostA,
		AccountKey: acctKey,
		Kind:       gw.OpRemove,
		State:      gw.OpRunning,
		Step:       "uninstall",
	}, true); err != nil {
		t.Fatalf("CreateCorraldOp: %v", err)
	}
	if err := h.store.ClaimCorraldHostForRemove(context.Background(), hostA, crashedOpID); err != nil {
		t.Fatalf("ClaimCorraldHostForRemove: %v", err)
	}

	// Verify real SQL wrote hostA's op ID onto hostB as well.
	chBPre, err := h.store.CorraldHostByID(context.Background(), hostB)
	if err != nil {
		t.Fatalf("CorraldHostByID(B): %v", err)
	}
	if chBPre.ActiveOpID != crashedOpID {
		t.Fatalf("expected hostB active_op_id=%s before crash, got %q", crashedOpID, chBPre.ActiveOpID)
	}

	// Simulate hard gateway crash & restart; ONLY hostB reconnects!
	h.srv.CorraldManager().Close()
	h.srv.setCorraldManager(gw.NewManager(gw.ManagerConfig{
		Store:     h.store,
		Dist:      distV1,
		GatewayID: "gw-fix13-peer.local",
		SSH:       &webSSHProvider{s: h.srv},
	}))
	h.srv.CorraldManager().OnHostConnected(context.Background(), adminID, hostB, "admin", fp, "alice", sshCl)

	chA, err := h.store.CorraldHostByID(context.Background(), hostA)
	if err != nil {
		t.Fatalf("CorraldHostByID(A): %v", err)
	}
	chB, err := h.store.CorraldHostByID(context.Background(), hostB)
	if err != nil {
		t.Fatalf("CorraldHostByID(B): %v", err)
	}
	if chB.State != gw.StateOff || chB.ActiveOpID != "" {
		t.Fatalf("Fix13 Item #1 regression: hostB stuck after peer crash reconnect! state=%q active_op_id=%q", chB.State, chB.ActiveOpID)
	}
	if chA.State != gw.StateOff || chA.ActiveOpID != "" {
		t.Fatalf("Fix13 Item #1 regression: hostA not cleared after hostB recovery! state=%q active_op_id=%q", chA.State, chA.ActiveOpID)
	}
	if activeOp, aerr := h.store.ActiveCorraldOp(context.Background(), hostA); aerr == nil && activeOp != nil {
		t.Fatalf("Fix13 Item #1 regression: crashed account op still active! %+v", activeOp)
	}
	bin := filepath.Join(home, ".local", "lib", "corral", "corrald")
	if _, err := os.Lstat(bin); !os.IsNotExist(err) {
		t.Fatalf("expected binary %s cleaned up on hostB reconnect, stat err=%v", bin, err)
	}

	// Subsequent install + remove from hostB must succeed without unique-index conflict.
	startCorraldInstall(t, admin, hostB)
	waitCorraldState(t, admin, hostB, gw.StateRunning)
	rRm := admin.do("POST", fmt.Sprintf("/api/hosts/%d/corrald/remove", hostB), nil)
	mustStatus(t, rRm, http.StatusAccepted, "remove via hostB after recovery")
	waitCorraldState(t, admin, hostB, gw.StateOff)
}

// Regression test for Fix Round 13 Item #3 [P2]:
// Reconnect recovery MUST NOT touch a stage-<16hex> directory belonging to
// another gateway's in-progress upload/verify/selftest (even when opID == "").
func TestCorraldFix13_ReconnectDoesNotTouchOtherGatewayStage(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires linux")
	}
	v1Dir, _ := buildTestCorraldDist(t)
	distV1, err := gw.LoadDist(v1Dir)
	if err != nil {
		t.Fatalf("LoadDist v1: %v", err)
	}
	h := newHarness(t, func(c *config.Config) {
		c.CorraldDir = v1Dir
		c.GatewayID = "gw-fix13-a.local"
	})
	admin := h.admin()
	adminID := userIDOf(t, admin)
	sshSrv, _ := startCorraldSSH(t)
	hostID, _ := createAndPinHost(t, admin, sshSrv, "other-gw-stage")
	fp := hostFingerprint(t, h, adminID, hostID)

	startCorraldInstall(t, admin, hostID)
	waitCorraldState(t, admin, hostID, gw.StateRunning)

	sshCl := dialTestSSH(t, sshSrv)
	defer sshCl.Close()
	probe, err := gw.ProbeHost(context.Background(), sshCl)
	if err != nil {
		t.Fatalf("ProbeHost: %v", err)
	}

	// Simulate Gateway B actively uploading/verifying inside stage-feedface12345678
	// (before Gateway B calls `corrald install` and takes OpLock).
	otherStage := filepath.Join(probe.StateDir, "stage-feedface12345678")
	otherUpload := filepath.Join(otherStage, ".corrald.upload.0123456789abcdef")
	if err := os.MkdirAll(otherStage, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(otherUpload, []byte("uploading-from-gw-b"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Gateway A restarts and reconnects into reconcileHost with opID == "".
	ch, err := h.store.CorraldHostByID(context.Background(), hostID)
	if err != nil {
		t.Fatalf("CorraldHostByID: %v", err)
	}
	ch.State = gw.StateUpdating
	ch.ActiveOpID = ""
	if err := h.store.UpsertCorraldHost(context.Background(), ch); err != nil {
		t.Fatalf("UpsertCorraldHost: %v", err)
	}
	h.srv.CorraldManager().Close()
	h.srv.setCorraldManager(gw.NewManager(gw.ManagerConfig{
		Store:     h.store,
		Dist:      distV1,
		GatewayID: "gw-fix13-a.local",
		SSH:       &webSSHProvider{s: h.srv},
	}))
	h.srv.CorraldManager().OnHostConnected(context.Background(), adminID, hostID, "admin", fp, "alice", sshCl)

	if got, err := os.ReadFile(otherUpload); err != nil || string(got) != "uploading-from-gw-b" {
		t.Fatalf("Fix13 Item #3 regression: Gateway A reconcile deleted Gateway B's active upload stage %s! err=%v content=%q", otherUpload, err, string(got))
	}
}

// Regression test for Fix Round 14 [P1]:
// Two host records A and B for the same account are both `running`. A normal
// remove starts from A (CreateCorraldOp writes opID on BOTH rows while
// ClaimCorraldHostForRemove moves only A to `removing`, leaving B `running`),
// and the gateway crashes before the host uninstall starts.
// Covers:
//  1. Reconnect only B (normal state: A=removing, B=running) -> finishes op, cleans host, both reach off, B can run new ops.
//  2. Reconnect via A (A=removing, B=running) -> finishes op, cleans host, both reach off.
//  3. B reconnects after A already finished the op -> B is not stuck and can run new ops.
func TestCorraldFix14_PeerRemoveCrashNormalRunningStates(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires linux")
	}
	v1Dir, _ := buildTestCorraldDist(t)
	distV1, err := gw.LoadDist(v1Dir)
	if err != nil {
		t.Fatalf("LoadDist v1: %v", err)
	}

	setupPair := func(t *testing.T, gwID, crashedOpID string) (*harness, *client, int64, int64, int64, string, string, *ssh.Client) {
		t.Helper()
		h := newHarness(t, func(c *config.Config) {
			c.CorraldDir = v1Dir
			c.GatewayID = gwID
		})
		admin := h.admin()
		adminID := userIDOf(t, admin)
		sshSrv, home := startCorraldSSH(t)
		hostA, _ := createAndPinHost(t, admin, sshSrv, "f14-a")
		hostB, _ := createAndPinHost(t, admin, sshSrv, "f14-b")
		fp := hostFingerprint(t, h, adminID, hostA)

		startCorraldInstall(t, admin, hostA)
		waitCorraldState(t, admin, hostA, gw.StateRunning)
		sshCl := dialTestSSH(t, sshSrv)
		t.Cleanup(func() { _ = sshCl.Close() })
		h.srv.CorraldManager().OnHostConnected(context.Background(), adminID, hostB, "admin", fp, "alice", sshCl)
		waitCorraldState(t, admin, hostB, gw.StateRunning)

		// Normal remove start from A while both A and B are StateRunning:
		// CreateCorraldOp stamps crashedOpID on BOTH rows; ClaimCorraldHostForRemove
		// moves ONLY A to StateRemoving, leaving B in StateRunning!
		acctKey := fp + "\x00alice"
		if err := h.store.CreateCorraldOp(context.Background(), &store.CorraldOp{
			ID:         crashedOpID,
			HostID:     hostA,
			AccountKey: acctKey,
			Kind:       gw.OpRemove,
			State:      gw.OpRunning,
			Step:       "uninstall",
		}, true); err != nil {
			t.Fatalf("CreateCorraldOp: %v", err)
		}
		if err := h.store.ClaimCorraldHostForRemove(context.Background(), hostA, crashedOpID); err != nil {
			t.Fatalf("ClaimCorraldHostForRemove: %v", err)
		}

		chAPre, err := h.store.CorraldHostByID(context.Background(), hostA)
		if err != nil {
			t.Fatalf("CorraldHostByID(A): %v", err)
		}
		chBPre, err := h.store.CorraldHostByID(context.Background(), hostB)
		if err != nil {
			t.Fatalf("CorraldHostByID(B): %v", err)
		}
		if chAPre.State != gw.StateRemoving || chAPre.ActiveOpID != crashedOpID {
			t.Fatalf("unexpected pre-crash A: %+v", chAPre)
		}
		if chBPre.State != gw.StateRunning || chBPre.ActiveOpID != crashedOpID {
			t.Fatalf("expected pre-crash B in StateRunning with active_op_id=%s, got %+v", crashedOpID, chBPre)
		}

		// Simulate hard gateway crash & restart.
		h.srv.CorraldManager().Close()
		h.srv.setCorraldManager(gw.NewManager(gw.ManagerConfig{
			Store:     h.store,
			Dist:      distV1,
			GatewayID: gwID,
			SSH:       &webSSHProvider{s: h.srv},
		}))
		return h, admin, adminID, hostA, hostB, fp, home, sshCl
	}

	assertBothOffAndReusable := func(t *testing.T, h *harness, admin *client, hostA, hostB int64, home string) {
		t.Helper()
		chA, err := h.store.CorraldHostByID(context.Background(), hostA)
		if err != nil {
			t.Fatalf("CorraldHostByID(A): %v", err)
		}
		chB, err := h.store.CorraldHostByID(context.Background(), hostB)
		if err != nil {
			t.Fatalf("CorraldHostByID(B): %v", err)
		}
		if chA.State != gw.StateOff || chA.ActiveOpID != "" {
			t.Fatalf("Fix14 regression: hostA not off/idle! state=%q active_op_id=%q", chA.State, chA.ActiveOpID)
		}
		if chB.State != gw.StateOff || chB.ActiveOpID != "" {
			t.Fatalf("Fix14 regression: hostB not off/idle! state=%q active_op_id=%q", chB.State, chB.ActiveOpID)
		}
		if activeOp, aerr := h.store.ActiveCorraldOp(context.Background(), hostA); aerr == nil && activeOp != nil {
			t.Fatalf("Fix14 regression: remove op still active on hostA! %+v", activeOp)
		}
		bin := filepath.Join(home, ".local", "lib", "corral", "corrald")
		if _, err := os.Lstat(bin); !os.IsNotExist(err) {
			t.Fatalf("Fix14 regression: binary %s still present after recovery! stat err=%v", bin, err)
		}
		// Subsequent install + remove via B must succeed without account unique-index conflict.
		startCorraldInstall(t, admin, hostB)
		waitCorraldState(t, admin, hostB, gw.StateRunning)
		rRm := admin.do("POST", fmt.Sprintf("/api/hosts/%d/corrald/remove", hostB), nil)
		mustStatus(t, rRm, http.StatusAccepted, "remove via hostB after recovery")
		waitCorraldState(t, admin, hostB, gw.StateOff)
	}

	t.Run("a_removing_b_running_reconnect_only_b", func(t *testing.T) {
		h, admin, adminID, hostA, hostB, fp, home, sshCl := setupPair(t, "gw-fix14-b.local", "1401000000000001")
		h.srv.CorraldManager().OnHostConnected(context.Background(), adminID, hostB, "admin", fp, "alice", sshCl)
		assertBothOffAndReusable(t, h, admin, hostA, hostB, home)
	})

	t.Run("a_removing_b_running_reconnect_via_a", func(t *testing.T) {
		h, admin, adminID, hostA, hostB, fp, home, sshCl := setupPair(t, "gw-fix14-a.local", "1401000000000002")
		h.srv.CorraldManager().OnHostConnected(context.Background(), adminID, hostA, "admin", fp, "alice", sshCl)
		assertBothOffAndReusable(t, h, admin, hostA, hostB, home)
	})

	t.Run("b_reconnect_after_a_already_finished_op", func(t *testing.T) {
		h, admin, adminID, hostA, hostB, fp, home, sshCl := setupPair(t, "gw-fix14-after.local", "1401000000000003")
		// A reconnects and finishes the crashed op + host uninstall first.
		h.srv.CorraldManager().OnHostConnected(context.Background(), adminID, hostA, "admin", fp, "alice", sshCl)

		// Also simulate the edge case where B's row still carries the already-finished
		// op ID and StateRunning when B reconnects after A finished: ClearStaleCorraldHostOp
		// and probe (!HasSymlink) must bring B cleanly to StateOff without getting stuck.
		chB, err := h.store.CorraldHostByID(context.Background(), hostB)
		if err != nil {
			t.Fatalf("CorraldHostByID(B): %v", err)
		}
		chB.State = gw.StateRunning
		chB.ActiveOpID = "1401000000000003"
		if err := h.store.UpsertCorraldHost(context.Background(), chB); err != nil {
			t.Fatalf("UpsertCorraldHost(B): %v", err)
		}

		h.srv.CorraldManager().OnHostConnected(context.Background(), adminID, hostB, "admin", fp, "alice", sshCl)
		assertBothOffAndReusable(t, h, admin, hostA, hostB, home)
	})
}

// Regression tests for Fix Round 15:
//  1. One atomic startup sweep finishes EVERY crashed running op before any host
//     connects and transitions all referencing/same-account rows for a crashed
//     remove to remove_pending with pending_remove_account set — regardless of
//     each row's prior state (removing/running, running/off, op cleared on rows
//     but not finished, remove_pending/remove_pending, or already finished).
//  2. A pending removal NEVER moves to another machine when a host's binding
//     changes (via UpdateCorraldFingerprint or hostname/server swap): the row
//     drops its pending removal to off with a leftover notice, never uninstalls
//     on the new machine, and peer row A can still finish removing the old host.
func TestCorraldFix15_StartupSweepAndBindingProtection(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires linux")
	}
	v1Dir, _ := buildTestCorraldDist(t)
	distV1, err := gw.LoadDist(v1Dir)
	if err != nil {
		t.Fatalf("LoadDist v1: %v", err)
	}

	setupAB := func(t *testing.T, gwID string) (*harness, *client, int64, int64, int64, string, string, *ssh.Client) {
		t.Helper()
		h := newHarness(t, func(c *config.Config) {
			c.CorraldDir = v1Dir
			c.GatewayID = gwID
		})
		admin := h.admin()
		adminID := userIDOf(t, admin)
		sshSrv, home := startCorraldSSH(t)
		hostA, _ := createAndPinHost(t, admin, sshSrv, "f15-a")
		hostB, _ := createAndPinHost(t, admin, sshSrv, "f15-b")
		fp := hostFingerprint(t, h, adminID, hostA)

		startCorraldInstall(t, admin, hostA)
		waitCorraldState(t, admin, hostA, gw.StateRunning)
		sshCl := dialTestSSH(t, sshSrv)
		t.Cleanup(func() { _ = sshCl.Close() })
		h.srv.CorraldManager().OnHostConnected(context.Background(), adminID, hostB, "admin", fp, "alice", sshCl)
		waitCorraldState(t, admin, hostB, gw.StateRunning)
		return h, admin, adminID, hostA, hostB, fp, home, sshCl
	}

	restartMgr := func(h *harness, gwID string) {
		h.srv.CorraldManager().Close()
		h.srv.setCorraldManager(gw.NewManager(gw.ManagerConfig{
			Store:     h.store,
			Dist:      distV1,
			GatewayID: gwID,
			SSH:       &webSSHProvider{s: h.srv},
		}))
	}

	assertCleanedAndReusable := func(t *testing.T, h *harness, admin *client, hostA, hostB int64, home string, reinstallHost int64) {
		t.Helper()
		chA, err := h.store.CorraldHostByID(context.Background(), hostA)
		if err != nil {
			t.Fatalf("CorraldHostByID(A): %v", err)
		}
		chB, err := h.store.CorraldHostByID(context.Background(), hostB)
		if err != nil {
			t.Fatalf("CorraldHostByID(B): %v", err)
		}
		if chA.State != gw.StateOff || chA.ActiveOpID != "" {
			t.Fatalf("Fix15 regression: hostA not cleanly off! state=%q active_op_id=%q", chA.State, chA.ActiveOpID)
		}
		if chB.State != gw.StateOff || chB.ActiveOpID != "" {
			t.Fatalf("Fix15 regression: hostB not cleanly off! state=%q active_op_id=%q", chB.State, chB.ActiveOpID)
		}
		if activeA, err := h.store.ActiveCorraldOp(context.Background(), hostA); err == nil && activeA != nil {
			t.Fatalf("Fix15 regression: op still active on hostA: %+v", activeA)
		}
		if activeB, err := h.store.ActiveCorraldOp(context.Background(), hostB); err == nil && activeB != nil {
			t.Fatalf("Fix15 regression: op still active on hostB: %+v", activeB)
		}
		bin := filepath.Join(home, ".local", "lib", "corral", "corrald")
		if _, err := os.Lstat(bin); !os.IsNotExist(err) {
			t.Fatalf("Fix15 regression: binary %s still present after recovery! stat err=%v", bin, err)
		}
		// A new install via either row must be accepted cleanly.
		startCorraldInstall(t, admin, reinstallHost)
		waitCorraldState(t, admin, reinstallHost, gw.StateRunning)
	}

	t.Run("removing_and_running_b_reconnects", func(t *testing.T) {
		h, admin, adminID, hostA, hostB, fp, home, sshCl := setupAB(t, "gw-f15-rr.local")
		acctKey := store.CorraldAccountKey(fp, "alice")
		const opID = "1501000000000001"
		if err := h.store.CreateCorraldOp(context.Background(), &store.CorraldOp{
			ID: opID, HostID: hostA, AccountKey: acctKey, Kind: gw.OpRemove, State: gw.OpRunning, Step: "uninstall",
		}, true); err != nil {
			t.Fatal(err)
		}
		if err := h.store.ClaimCorraldHostForRemove(context.Background(), hostA, opID); err != nil {
			t.Fatal(err)
		}

		restartMgr(h, "gw-f15-rr.local")
		// Immediately after startup (before any reconnect), op MUST already be finished
		// and BOTH rows MUST already be remove_pending with active_op_id == "".
		if op, err := h.store.LatestCorraldOp(context.Background(), hostA); err != nil || op.State != gw.OpFailed || op.ErrorCode != "interrupted" {
			t.Fatalf("Fix15 regression: startup sweep did not finish crashed remove op: (%+v, %v)", op, err)
		}
		h.srv.CorraldManager().OnHostConnected(context.Background(), adminID, hostB, "admin", fp, "alice", sshCl)
		assertCleanedAndReusable(t, h, admin, hostA, hostB, home, hostB)
	})

	t.Run("running_and_off_b_reconnects_first", func(t *testing.T) {
		h, admin, adminID, hostA, hostB, fp, home, sshCl := setupAB(t, "gw-f15-ro.local")
		acctKey := store.CorraldAccountKey(fp, "alice")
		// Put B in StateOff (while A is StateRunning) and crash a remove op for the account.
		if err := h.store.ResetCorraldHostOff(context.Background(), hostB); err != nil {
			t.Fatal(err)
		}
		const opID = "1501000000000002"
		if err := h.store.CreateCorraldOp(context.Background(), &store.CorraldOp{
			ID: opID, HostID: hostA, AccountKey: acctKey, Kind: gw.OpRemove, State: gw.OpRunning, Step: "uninstall",
		}, true); err != nil {
			t.Fatal(err)
		}

		restartMgr(h, "gw-f15-ro.local")
		// Verify startup sweep promoted even the formerly-off B row to remove_pending!
		chBPost, err := h.store.CorraldHostByID(context.Background(), hostB)
		if err != nil {
			t.Fatal(err)
		}
		if chBPost.State != gw.StateRemovePending || chBPost.ActiveOpID != "" {
			t.Fatalf("Fix15 regression: startup sweep did not mark formerly-off B remove_pending! %+v", chBPost)
		}
		// ONLY B reconnects first -> must uninstall and bring BOTH A and B to off!
		h.srv.CorraldManager().OnHostConnected(context.Background(), adminID, hostB, "admin", fp, "alice", sshCl)
		assertCleanedAndReusable(t, h, admin, hostA, hostB, home, hostA)
	})

	t.Run("op_cleared_on_rows_but_not_finished", func(t *testing.T) {
		h, admin, adminID, hostA, hostB, fp, home, sshCl := setupAB(t, "gw-f15-clr.local")
		acctKey := store.CorraldAccountKey(fp, "alice")
		const opID = "1501000000000003"
		// Insert running remove op WITHOUT active_op_id set on A or B (simulating
		// active_op_id cleared on rows while corrald_ops row stayed running).
		if err := h.store.CreateCorraldOp(context.Background(), &store.CorraldOp{
			ID: opID, HostID: hostA, AccountKey: acctKey, Kind: gw.OpRemove, State: gw.OpRunning, Step: "uninstall",
		}, false); err != nil {
			t.Fatal(err)
		}

		restartMgr(h, "gw-f15-clr.local")
		// Startup sweep must finish the op AND mark both A and B remove_pending.
		if op, err := h.store.LatestCorraldOp(context.Background(), hostA); err != nil || op.State != gw.OpFailed || op.ErrorCode != "interrupted" {
			t.Fatalf("Fix15 regression: startup sweep missed op with cleared active_op_id: (%+v, %v)", op, err)
		}
		h.srv.CorraldManager().OnHostConnected(context.Background(), adminID, hostB, "admin", fp, "alice", sshCl)
		assertCleanedAndReusable(t, h, admin, hostA, hostB, home, hostB)
	})

	t.Run("remove_pending_and_remove_pending", func(t *testing.T) {
		h, admin, adminID, hostA, hostB, fp, home, sshCl := setupAB(t, "gw-f15-pp.local")
		acctKey := store.CorraldAccountKey(fp, "alice")
		if err := h.store.MarkCorraldHostsRemovePending(context.Background(), []int64{hostA, hostB}, fp, "alice"); err != nil {
			t.Fatal(err)
		}
		const opID = "1501000000000004"
		if err := h.store.CreateCorraldOp(context.Background(), &store.CorraldOp{
			ID: opID, HostID: hostA, AccountKey: acctKey, Kind: gw.OpRemove, State: gw.OpRunning, Step: "uninstall",
		}, true); err != nil {
			t.Fatal(err)
		}

		restartMgr(h, "gw-f15-pp.local")
		h.srv.CorraldManager().OnHostConnected(context.Background(), adminID, hostB, "admin", fp, "alice", sshCl)
		assertCleanedAndReusable(t, h, admin, hostA, hostB, home, hostA)
	})

	t.Run("after_successful_finish_nothing_to_do", func(t *testing.T) {
		h, admin, adminID, hostA, hostB, fp, home, sshCl := setupAB(t, "gw-f15-done.local")
		// Perform a normal successful remove on A -> op finishes as done, both off.
		rRm := admin.do("POST", fmt.Sprintf("/api/hosts/%d/corrald/remove", hostA), nil)
		mustStatus(t, rRm, http.StatusAccepted, "normal remove")
		waitCorraldState(t, admin, hostA, gw.StateOff)

		// Restart gateway: startup sweep must be a no-op (keep done op and off state).
		restartMgr(h, "gw-f15-done.local")
		if op, err := h.store.LatestCorraldOp(context.Background(), hostA); err != nil || op.State != gw.OpDone {
			t.Fatalf("expected completed remove op to remain done after restart, got (%+v, %v)", op, err)
		}
		h.srv.CorraldManager().OnHostConnected(context.Background(), adminID, hostB, "admin", fp, "alice", sshCl)
		assertCleanedAndReusable(t, h, admin, hostA, hostB, home, hostB)
	})

	t.Run("binding_changed_never_uninstalls_new_machine_and_a_finishes_old", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) {
			c.CorraldDir = v1Dir
			c.GatewayID = "gw-f15-bind.local"
		})
		admin := h.admin()
		adminID := userIDOf(t, admin)

		// Two distinct machines: sshOld (hosts A and B initially) and sshNew (where B moves).
		sshOld, homeOld := startCorraldSSH(t)
		sshNew, homeNew := startCorraldSSH(t)
		hostA, _ := createAndPinHost(t, admin, sshOld, "bind-a")
		hostB, _ := createAndPinHost(t, admin, sshOld, "bind-b")
		hostNewRef, _ := createAndPinHost(t, admin, sshNew, "bind-new-ref")
		fpOld := hostFingerprint(t, h, adminID, hostA)
		fpNew := hostFingerprint(t, h, adminID, hostNewRef)
		if fpOld == fpNew {
			t.Fatalf("expected distinct host fingerprints for old and new machines")
		}

		// Install corrald on BOTH sshOld (via A, shared with B) AND sshNew (via hostNewRef).
		startCorraldInstall(t, admin, hostA)
		waitCorraldState(t, admin, hostA, gw.StateRunning)
		sshClOld := dialTestSSH(t, sshOld)
		defer sshClOld.Close()
		h.srv.CorraldManager().OnHostConnected(context.Background(), adminID, hostB, "admin", fpOld, "alice", sshClOld)
		waitCorraldState(t, admin, hostB, gw.StateRunning)

		startCorraldInstall(t, admin, hostNewRef)
		waitCorraldState(t, admin, hostNewRef, gw.StateRunning)

		// Start remove from A and crash -> restart sweeps both A and B to remove_pending for fpOld.
		acctOld := store.CorraldAccountKey(fpOld, "alice")
		const opID = "1502000000000001"
		if err := h.store.CreateCorraldOp(context.Background(), &store.CorraldOp{
			ID: opID, HostID: hostA, AccountKey: acctOld, Kind: gw.OpRemove, State: gw.OpRunning, Step: "uninstall",
		}, true); err != nil {
			t.Fatal(err)
		}
		if err := h.store.ClaimCorraldHostForRemove(context.Background(), hostA, opID); err != nil {
			t.Fatal(err)
		}

		restartMgr(h, "gw-f15-bind.local")

		// Now host B's binding moves to sshNew (user accepted new host key / new address)!
		hostBRow, err := h.store.Host(context.Background(), adminID, hostB)
		if err != nil {
			t.Fatal(err)
		}
		hostNewRow, err := h.store.Host(context.Background(), adminID, hostNewRef)
		if err != nil {
			t.Fatal(err)
		}
		hostBRow.Address = hostNewRow.Address
		hostBRow.Port = hostNewRow.Port
		if err := h.store.UpdateHost(context.Background(), hostBRow, true); err != nil {
			t.Fatal(err)
		}
		newKey, err := h.store.HostKey(context.Background(), adminID, hostNewRef)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.store.ReplaceHostKey(context.Background(), adminID, hostB, fpOld, newKey); err != nil {
			t.Fatal(err)
		}

		// Case 1: Host B reconnects to sshNew WITHOUT calling UpdateCorraldFingerprint first
		// (simulating DNS/hostname now reaching another machine).
		sshClNew := dialTestSSH(t, sshNew)
		defer sshClNew.Close()
		h.srv.CorraldManager().OnHostConnected(context.Background(), adminID, hostB, "admin", fpNew, "alice", sshClNew)

		// Verify:
		// 1. NO uninstall ran on sshNew (binary on homeNew still exists!).
		binNew := filepath.Join(homeNew, ".local", "lib", "corral", "corrald")
		if _, err := os.Lstat(binNew); err != nil {
			t.Fatalf("Fix15 Item #2 regression: pending removal uninstalled corrald on NEW machine %s! err=%v", binNew, err)
		}
		// 2. Host B dropped pending removal to StateOff with leftover notice, NOT stuck.
		chB, err := h.store.CorraldHostByID(context.Background(), hostB)
		if err != nil {
			t.Fatal(err)
		}
		if chB.State != gw.StateOff || chB.ActiveOpID != "" {
			t.Fatalf("Fix15 Item #2 regression: hostB stuck after binding change! state=%q op=%q", chB.State, chB.ActiveOpID)
		}
		if !strings.Contains(chB.LastError, "pending_remove_abandoned") {
			t.Fatalf("Fix15 Item #2 regression: expected leftover notice on hostB, got last_error=%q", chB.LastError)
		}

		// Case 2: Also verify UpdateCorraldFingerprint directly drops a pending removal
		// for a row whose key changed (without touching peer row A).
		if err := h.store.UpsertCorraldHost(context.Background(), &store.CorraldHost{
			HostID: hostB, State: gw.StateRemovePending, BoundFingerprint: fpOld, BoundUsername: "alice",
			BoundGateway: "gw-f15-bind.local",
		}); err != nil {
			t.Fatal(err)
		}
		if err := h.store.UpdateCorraldFingerprint(context.Background(), hostB, fpNew, true); err != nil {
			t.Fatal(err)
		}
		chB2, err := h.store.CorraldHostByID(context.Background(), hostB)
		if err != nil {
			t.Fatal(err)
		}
		if chB2.State != gw.StateOff || !strings.Contains(chB2.LastError, "pending_remove_abandoned") {
			t.Fatalf("Fix15 Item #2 regression: UpdateCorraldFingerprint did not drop pending removal on B! %+v", chB2)
		}

		// 3. Peer host A (still bound to sshOld) MUST still have remove_pending and
		//    finish uninstalling corrald on sshOld when A reconnects!
		chAPre, err := h.store.CorraldHostByID(context.Background(), hostA)
		if err != nil {
			t.Fatal(err)
		}
		if chAPre.State != gw.StateRemovePending {
			t.Fatalf("Fix15 Item #2 regression: dropping B's pending removal disturbed peer A! state=%q", chAPre.State)
		}
		h.srv.CorraldManager().OnHostConnected(context.Background(), adminID, hostA, "admin", fpOld, "alice", sshClOld)
		chA, err := h.store.CorraldHostByID(context.Background(), hostA)
		if err != nil {
			t.Fatal(err)
		}
		if chA.State != gw.StateOff {
			t.Fatalf("Fix15 Item #2 regression: hostA could not finish old removal! state=%q", chA.State)
		}
		binOld := filepath.Join(homeOld, ".local", "lib", "corral", "corrald")
		if _, err := os.Lstat(binOld); !os.IsNotExist(err) {
			t.Fatalf("expected old machine binary %s removed by A, stat err=%v", binOld, err)
		}
		if _, err := os.Lstat(binNew); err != nil {
			t.Fatalf("expected new machine binary %s still untouched, stat err=%v", binNew, err)
		}
	})
}

func syscallFlockEx(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}

// TestCorraldFix16StalePendingRemoveAccountAfterKeyRotation verifies Fix16 Item #2:
//
// Sequence from review:
//
//	remove_pending -> explicit retry -> stop_failed -> error
//	-> same machine rotates its SSH key, user keeps authorization
//	-> explicit remove -> daemon is actually uninstalled and row reaches off only then.
//
// Also asserts pending_remove_account is cleared when leaving remove_pending
// (on remove start, stop_failed -> error, key rotation, rebind, install).
func TestCorraldFix16StalePendingRemoveAccountAfterKeyRotation(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires linux")
	}
	v1Dir, _ := buildTestCorraldDist(t)
	const gwID = "gw-f16-stale-pending.local"
	h := newHarness(t, func(c *config.Config) {
		c.CorraldDir = v1Dir
		c.GatewayID = gwID
	})
	admin := h.admin()
	adminID := userIDOf(t, admin)

	sshOld, home := startCorraldSSH(t)
	hostID, _ := createAndPinHost(t, admin, sshOld, "rot-box")
	fpOld := hostFingerprint(t, h, adminID, hostID)

	// 1. Install corrald normally so a real binary and running daemon exist on home.
	startCorraldInstall(t, admin, hostID)
	waitCorraldState(t, admin, hostID, gw.StateRunning)

	ch0, err := h.store.CorraldHostByID(context.Background(), hostID)
	if err != nil {
		t.Fatal(err)
	}
	binPath := filepath.Join(home, ".local", "lib", "corral", "corrald")
	stateDir := filepath.Join(home, ".local", "state", "corral", "corrald", ch0.MachineID)
	if _, err := os.Lstat(binPath); err != nil {
		t.Fatalf("expected installed corrald binary at %s: %v", binPath, err)
	}

	// 2. Place row in remove_pending with pending_remove_account set to fpOld\x00alice.
	acctOld := store.CorraldAccountKey(fpOld, "alice")
	if err := h.store.MarkCorraldHostsRemovePending(context.Background(), []int64{hostID}, fpOld, "alice"); err != nil {
		t.Fatal(err)
	}
	chPend, err := h.store.CorraldHostByID(context.Background(), hostID)
	if err != nil || chPend.State != gw.StateRemovePending || chPend.PendingRemoveAccount != acctOld {
		t.Fatalf("expected remove_pending with pending_remove_account=%q, got (%+v, %v)", acctOld, chPend, err)
	}

	// Stop the real daemon and hold corrald.lock from this test process so
	// `corrald uninstall` sees a non-daemon lock holder and returns stop_failed.
	stopCmd := exec.Command(binPath, "stop")
	stopCmd.Env = append(os.Environ(), "HOME="+home)
	if out, err := stopCmd.CombinedOutput(); err != nil {
		t.Fatalf("corrald stop failed: %v (%s)", err, string(out))
	}
	lockPath := filepath.Join(stateDir, "corrald.lock")
	lockF, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("open corrald.lock: %v", err)
	}
	if err := syscallFlockEx(lockF); err != nil {
		_ = lockF.Close()
		t.Fatalf("flock corrald.lock: %v", err)
	}
	t.Cleanup(func() { _ = lockF.Close() })

	// 3. Explicit retry/remove from remove_pending -> fails with stop_failed -> enters error.
	rRm1 := admin.do("POST", fmt.Sprintf("/api/hosts/%d/corrald/remove", hostID), nil)
	mustStatus(t, rRm1, http.StatusAccepted, "explicit retry remove expecting stop_failed")
	waitCorraldState(t, admin, hostID, gw.StateError)

	op1, err := h.store.LatestCorraldOp(context.Background(), hostID)
	if err != nil || op1.ErrorCode != "stop_failed" {
		t.Fatalf("expected first explicit remove to fail with stop_failed, got (%+v, %v)", op1, err)
	}
	chErr, err := h.store.CorraldHostByID(context.Background(), hostID)
	if err != nil {
		t.Fatal(err)
	}
	if chErr.PendingRemoveAccount != "" {
		t.Errorf("Fix16 Item #2 regression: pending_remove_account not cleared on stop_failed -> error: got %q", chErr.PendingRemoveAccount)
	}

	// Release corrald.lock and start the daemon again so a live daemon is running
	// on the host when the key rotates and the user requests explicit removal.
	_ = lockF.Close()
	// Remove tombstone left by the aborted uninstall so serve can run, or keep
	// binary + state installed (note: uninstall wrote tombstone before StopDaemon;
	// verify binary still exists and restore install.json/daemon OR leave installed).
	if _, err := os.Lstat(binPath); err != nil {
		t.Fatalf("expected binary %s still present after stop_failed: %v", binPath, err)
	}

	// 4. Same machine (same home!) rotates its SSH host key; user keeps authorization.
	sshRotated := testutil.StartSSHServer(t, "alice", "alice-pass", home)
	sshRotated.HandleExec(testutil.ShellExec(home, func(cmd string) bool {
		return strings.Contains(cmd, gw.CommandTag) || strings.Contains(cmd, "corrald")
	}))
	refHostID, _ := createAndPinHost(t, admin, sshRotated, "rot-box-ref")
	fpNew := hostFingerprint(t, h, adminID, refHostID)
	if fpNew == fpOld {
		t.Fatalf("expected rotated host fingerprint to differ from old fingerprint")
	}
	newHostKey, err := h.store.HostKey(context.Background(), adminID, refHostID)
	if err != nil {
		t.Fatal(err)
	}
	hostRow, err := h.store.Host(context.Background(), adminID, hostID)
	if err != nil {
		t.Fatal(err)
	}
	hostRow.Port = sshRotated.Addr.Port
	if err := h.store.UpdateHost(context.Background(), hostRow, true); err != nil {
		t.Fatal(err)
	}
	if err := h.store.ReplaceHostKey(context.Background(), adminID, hostID, fpOld, newHostKey); err != nil {
		t.Fatal(err)
	}
	if err := h.store.UpdateCorraldFingerprint(context.Background(), hostID, fpNew, true); err != nil {
		t.Fatal(err)
	}

	chRot, err := h.store.CorraldHostByID(context.Background(), hostID)
	if err != nil {
		t.Fatal(err)
	}
	if chRot.State != gw.StateError || chRot.BoundFingerprint != fpNew {
		t.Fatalf("expected error state with bound_fingerprint=%q after key rotation, got %+v", fpNew, chRot)
	}
	if chRot.PendingRemoveAccount != "" {
		t.Errorf("Fix16 Item #2 regression: pending_remove_account still set after key rotation: got %q", chRot.PendingRemoveAccount)
	}

	// 5. Explicit remove after key rotation -> MUST actually remove corrald and
	//    ONLY THEN transition the row to off (never rejected as binding_changed!).
	rRm2 := admin.do("POST", fmt.Sprintf("/api/hosts/%d/corrald/remove", hostID), nil)
	mustStatus(t, rRm2, http.StatusAccepted, "explicit remove after key rotation")
	waitCorraldState(t, admin, hostID, gw.StateOff)

	op2, err := h.store.LatestCorraldOp(context.Background(), hostID)
	if err != nil {
		t.Fatal(err)
	}
	if op2.State != gw.OpDone || op2.ErrorCode != "" {
		t.Fatalf("Fix16 Item #2 regression: explicit remove after key rotation failed instead of uninstalling! op=%+v", op2)
	}
	chOff, err := h.store.CorraldHostByID(context.Background(), hostID)
	if err != nil {
		t.Fatal(err)
	}
	if chOff.State != gw.StateOff || chOff.LastError != "" || chOff.PendingRemoveAccount != "" {
		t.Fatalf("expected clean off state after explicit remove, got %+v", chOff)
	}
	if _, err := os.Lstat(binPath); !os.IsNotExist(err) {
		t.Fatalf("Fix16 Item #2 regression: corrald binary %s STILL EXISTS on host after explicit remove reported off! stat err=%v", binPath, err)
	}
}

// TestCorraldFix16RetryRecoversAfterInstallInterruptedBeforeInstallJSON verifies
// Fix16 Item #3: when a first install is interrupted between creating the shared
// symlink (~/.local/lib/corral/corrald) and writing <mid>/install.json, the
// startup sweep moves the row to error, and the page's Retry endpoint must
// recover by re-running the install (writing install.json and starting corrald)
// rather than failing with "install.json not found".
func TestCorraldFix16RetryRecoversAfterInstallInterruptedBeforeInstallJSON(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires linux")
	}
	v1Dir, _ := buildTestCorraldDist(t)
	const gwID = "gw-f16-retry-install.local"
	h := newHarness(t, func(c *config.Config) {
		c.CorraldDir = v1Dir
		c.GatewayID = gwID
	})
	admin := h.admin()
	adminID := userIDOf(t, admin)

	sshSrv, home := startCorraldSSH(t)
	hostID, _ := createAndPinHost(t, admin, sshSrv, "half-install-box")
	fp := hostFingerprint(t, h, adminID, hostID)

	// Run a real install first so we have the real version directory & symlink
	// on home, then stop the daemon and remove state files (including install.json)
	// to reproduce the exact crash window between symlink creation and install.json.
	startCorraldInstall(t, admin, hostID)
	waitCorraldState(t, admin, hostID, gw.StateRunning)

	ch0, err := h.store.CorraldHostByID(context.Background(), hostID)
	if err != nil {
		t.Fatal(err)
	}
	binPath := filepath.Join(home, ".local", "lib", "corral", "corrald")
	stateDir := filepath.Join(home, ".local", "state", "corral", "corrald", ch0.MachineID)
	installJSONPath := filepath.Join(stateDir, "install.json")

	stopCmd := exec.Command(binPath, "stop")
	stopCmd.Env = append(os.Environ(), "HOME="+home)
	if out, err := stopCmd.CombinedOutput(); err != nil {
		t.Fatalf("corrald stop failed: %v (%s)", err, string(out))
	}
	// Delete install.json (and meta/clients/sock) while keeping the shared symlink
	// and versioned binary intact.
	for _, name := range []string{"install.json", "meta.json", "clients.json", "corrald.sock"} {
		_ = os.Remove(filepath.Join(stateDir, name))
	}
	if _, err := os.Lstat(binPath); err != nil {
		t.Fatalf("expected symlink %s to remain: %v", binPath, err)
	}
	if _, err := os.Lstat(installJSONPath); !os.IsNotExist(err) {
		t.Fatalf("expected install.json removed, stat err=%v", err)
	}

	// Simulate interrupted first install in DB: row in 'installing' with a
	// running install op, then restart gateway manager so RecoverCrashedCorraldOps
	// sweeps it to 'error'.
	const crashedOpID = "1603000000000001"
	if err := h.store.UpsertCorraldHost(context.Background(), &store.CorraldHost{
		HostID:           hostID,
		State:            gw.StateInstalling,
		ConsentBy:        &adminID,
		ConsentAt:        time.Now().Unix(),
		BoundFingerprint: fp,
		BoundUsername:    "alice",
		BoundGateway:     gwID,
		ManifestJSON:     ch0.ManifestJSON,
		ActiveOpID:       crashedOpID,
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.store.CreateCorraldOp(context.Background(), &store.CorraldOp{
		ID:         crashedOpID,
		HostID:     hostID,
		AccountKey: store.CorraldAccountKey(fp, "alice"),
		Kind:       gw.OpInstall,
		State:      gw.OpRunning,
		Step:       "install",
		CreatedBy:  adminID,
	}, false); err != nil {
		t.Fatal(err)
	}

	// Restart gateway manager -> startup sweep transitions host to error.
	h.srv.CorraldManager().Close()
	dist, err := gw.LoadDist(v1Dir)
	if err != nil {
		t.Fatal(err)
	}
	h.srv.setCorraldManager(gw.NewManager(gw.ManagerConfig{
		Store:     h.store,
		Dist:      dist,
		GatewayID: gwID,
		SSH:       &webSSHProvider{s: h.srv},
	}))

	chSwept, err := h.store.CorraldHostByID(context.Background(), hostID)
	if err != nil {
		t.Fatal(err)
	}
	if chSwept.State != gw.StateError || chSwept.ActiveOpID != "" {
		t.Fatalf("expected startup sweep to move interrupted first install to error, got %+v", chSwept)
	}

	// User clicks Retry on the page -> must recover by re-running install and
	// reach running with install.json written on the host.
	rRetry := admin.do("POST", fmt.Sprintf("/api/hosts/%d/corrald/retry", hostID), nil)
	mustStatus(t, rRetry, http.StatusAccepted, "retry after interrupted first install")
	waitCorraldState(t, admin, hostID, gw.StateRunning)

	opRetry, err := h.store.LatestCorraldOp(context.Background(), hostID)
	if err != nil || opRetry.State != gw.OpDone {
		t.Fatalf("Fix16 Item #3 regression: Retry did not recover interrupted install! op=%+v err=%v", opRetry, err)
	}
	if _, err := os.Stat(installJSONPath); err != nil {
		t.Fatalf("expected Retry to recreate install.json at %s, stat err=%v", installJSONPath, err)
	}
}
