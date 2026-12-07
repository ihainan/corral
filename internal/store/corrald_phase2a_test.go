package store

import (
	"context"
	"testing"
)

func seedTestUserAndHost(t *testing.T, st *Store, username, hostName string) (int64, int64) {
	t.Helper()
	ctx := context.Background()
	u, err := st.CreateUser(ctx, username, username, "hash", RoleMember)
	if err != nil {
		t.Fatalf("CreateUser(%s): %v", username, err)
	}
	h := &Host{
		OwnerID:  u.ID,
		Name:     hostName,
		Address:  "127.0.0.1",
		Port:     22,
		Username: "dev",
		Auth:     "ask",
	}
	created, err := st.CreateHost(ctx, h)
	if err != nil {
		t.Fatalf("CreateHost(%s): %v", hostName, err)
	}
	return u.ID, created.ID
}

func TestCorraldPerfDailyBatchPruneAndHostDelete(t *testing.T) {
	st, err := OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	uid, hid := seedTestUserAndHost(t, st, "alice", "box-1")

	// Batch 1 + unknown host (must be skipped safely without failing the batch).
	err = st.AddCorraldPerfDailyBatch(ctx, []CorraldPerfDailyDelta{
		{HostID: hid, Day: "2026-07-01", Op: "send", Via: "ssh", Count: 5, TotalUs: 5_000_000},
		{HostID: hid, Day: "2026-10-15", Op: "send", Via: "ssh", Count: 12, TotalUs: 24_000_000},
		{HostID: hid, Day: "2026-10-16", Op: "card", Via: "ssh", Count: 10, TotalUs: 18_000_000},
		{HostID: hid, Day: "2026-11-20", Op: "send", Via: "corrald", Count: 25, TotalUs: 7_500_000},
		{HostID: 999999, Day: "2026-11-20", Op: "send", Via: "ssh", Count: 1, TotalUs: 1000},
	})
	if err != nil {
		t.Fatalf("AddCorraldPerfDailyBatch #1: %v", err)
	}

	// Batch 2 adds onto existing (host, day, op, via).
	err = st.AddCorraldPerfDailyBatch(ctx, []CorraldPerfDailyDelta{
		{HostID: hid, Day: "2026-10-15", Op: "send", Via: "ssh", Count: 8, TotalUs: 14_000_000},
	})
	if err != nil {
		t.Fatalf("AddCorraldPerfDailyBatch #2: %v", err)
	}

	// Prune strictly older than 2026-08-30 (90-day cutoff).
	pruned, err := st.PruneCorraldPerfDaily(ctx, "2026-08-30")
	if err != nil {
		t.Fatalf("PruneCorraldPerfDaily: %v", err)
	}
	if pruned != 1 {
		t.Fatalf("expected 1 pruned row, got %d", pruned)
	}

	sshTotals, err := st.CorraldPerfDailyTotals(ctx, hid, "ssh", "2026-10-01", "2026-11-19")
	if err != nil {
		t.Fatalf("CorraldPerfDailyTotals ssh: %v", err)
	}
	if got := sshTotals["send"]; got.Count != 20 || got.TotalUs != 38_000_000 {
		t.Fatalf("unexpected ssh send totals: %+v", got)
	}
	if got := sshTotals["card"]; got.Count != 10 || got.TotalUs != 18_000_000 {
		t.Fatalf("unexpected ssh card totals: %+v", got)
	}

	// Deleting the host must cascade-delete its daily perf rows.
	if err := st.DeleteHost(ctx, uid, hid); err != nil {
		t.Fatalf("DeleteHost: %v", err)
	}
	rows, err := st.CorraldPerfDailyRows(ctx, hid)
	if err != nil {
		t.Fatalf("CorraldPerfDailyRows after delete: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("expected 0 rows after host delete, got %d", len(rows))
	}
}

func TestCorraldUpdateNoticesAndChangelogSeen(t *testing.T) {
	st, err := OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	uidA, hid1 := seedTestUserAndHost(t, st, "alice", "alpha")
	h2 := &Host{OwnerID: uidA, Name: "beta", Address: "127.0.0.1", Port: 2222, Username: "dev", Auth: "ask"}
	created2, err := st.CreateHost(ctx, h2)
	if err != nil {
		t.Fatalf("CreateHost beta: %v", err)
	}
	uidB, hidB := seedTestUserAndHost(t, st, "bob", "bob-box")

	err = st.RecordCorraldUpdateNotices(ctx, []CorraldUpdateNotice{
		{UserID: uidA, HostID: hid1, OldVersion: "0.3.1", NewVersion: "0.3.2", NewRelease: 2000, Success: true},
		{UserID: uidA, HostID: created2.ID, OldVersion: "0.3.1", NewVersion: "0.3.2", NewRelease: 2000, Success: false},
		{UserID: uidB, HostID: hidB, OldVersion: "0.3.1", NewVersion: "0.3.2", NewRelease: 2000, Success: true},
	})
	if err != nil {
		t.Fatalf("RecordCorraldUpdateNotices: %v", err)
	}

	listA, err := st.ListUnseenCorraldUpdateNotices(ctx, uidA)
	if err != nil {
		t.Fatalf("ListUnseen A: %v", err)
	}
	if len(listA) != 2 {
		t.Fatalf("expected 2 notices for A, got %d", len(listA))
	}
	if listA[0].HostName != "alpha" || !listA[0].Success {
		t.Fatalf("unexpected first notice: %+v", listA[0])
	}
	if listA[1].HostName != "beta" || listA[1].Success {
		t.Fatalf("unexpected second notice: %+v", listA[1])
	}

	// Bob attempting to mark Alice's notices seen must not affect Alice.
	if err := st.MarkCorraldUpdateNoticesSeen(ctx, uidB, []int64{listA[0].ID, listA[1].ID}); err != nil {
		t.Fatalf("MarkSeen cross-user: %v", err)
	}
	listA2, _ := st.ListUnseenCorraldUpdateNotices(ctx, uidA)
	if len(listA2) != 2 {
		t.Fatalf("cross-user mark affected Alice: got %d", len(listA2))
	}

	// Alice marks her notices seen.
	if err := st.MarkCorraldUpdateNoticesSeen(ctx, uidA, []int64{listA[0].ID, listA[1].ID}); err != nil {
		t.Fatalf("MarkSeen A: %v", err)
	}
	listA3, _ := st.ListUnseenCorraldUpdateNotices(ctx, uidA)
	if len(listA3) != 0 {
		t.Fatalf("expected 0 unseen notices for A, got %d", len(listA3))
	}

	// Deleting Bob's host cascades its unseen notice.
	if err := st.DeleteHost(ctx, uidB, hidB); err != nil {
		t.Fatalf("DeleteHost B: %v", err)
	}
	listB, _ := st.ListUnseenCorraldUpdateNotices(ctx, uidB)
	if len(listB) != 0 {
		t.Fatalf("expected 0 notices for B after host delete, got %d", len(listB))
	}

	// Changelog seen cursor round-trip.
	seen0, err := st.GetCorraldChangelogSeen(ctx, uidA)
	if err != nil || seen0 != nil {
		t.Fatalf("expected nil initial changelog seen, got (%+v, %v)", seen0, err)
	}
	if err := st.SetCorraldChangelogSeen(ctx, uidA, "0.3.2", 2000); err != nil {
		t.Fatalf("SetCorraldChangelogSeen: %v", err)
	}
	seen1, err := st.GetCorraldChangelogSeen(ctx, uidA)
	if err != nil || seen1 == nil || seen1.LastVersion != "0.3.2" || seen1.LastRelease != 2000 {
		t.Fatalf("unexpected changelog seen: (%+v, %v)", seen1, err)
	}
}

func TestSetAppSettingUpsert(t *testing.T) {
	st, err := OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	if err := st.SetAppSetting(ctx, "corrald_policy", "disabled"); err != nil {
		t.Fatalf("SetAppSetting disabled: %v", err)
	}
	v, ok, err := st.AppSetting(ctx, "corrald_policy")
	if err != nil || !ok || v != "disabled" {
		t.Fatalf("got (%q, %v, %v), want disabled", v, ok, err)
	}
	if err := st.SetAppSetting(ctx, "corrald_policy", "allowed"); err != nil {
		t.Fatalf("SetAppSetting allowed: %v", err)
	}
	v, ok, err = st.AppSetting(ctx, "corrald_policy")
	if err != nil || !ok || v != "allowed" {
		t.Fatalf("got (%q, %v, %v), want allowed", v, ok, err)
	}
}

func TestCorraldAutoAddedScopesAndNotificationDedup(t *testing.T) {
	st, err := OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	uid, hid := seedTestUserAndHost(t, st, "alice", "box-a")

	// Update notice with AddedScope round-trips properly.
	if err := st.RecordCorraldUpdateNotices(ctx, []CorraldUpdateNotice{
		{
			UserID:     uid,
			HostID:     hid,
			OldVersion: "0.3.1",
			NewVersion: "0.3.2",
			NewRelease: 2000,
			Success:    true,
			AddedScope: []string{"reads:agent-logs:pi", "reads:env:PI_CODING_AGENT_DIR"},
		},
	}); err != nil {
		t.Fatalf("RecordCorraldUpdateNotices: %v", err)
	}
	notices, err := st.ListUnseenCorraldUpdateNotices(ctx, uid)
	if err != nil || len(notices) != 1 {
		t.Fatalf("ListUnseenCorraldUpdateNotices = (%+v, %v)", notices, err)
	}
	if len(notices[0].AddedScope) != 2 || notices[0].AddedScope[0] != "reads:agent-logs:pi" {
		t.Fatalf("AddedScope = %v, want 2 items", notices[0].AddedScope)
	}

	// Auto-added scope history records, lists newest-first, and clears.
	if err := st.RecordCorraldAutoAddedScope(ctx, hid, "0.3.1", "0.3.2", []string{"reads:agent-logs:pi"}); err != nil {
		t.Fatalf("RecordCorraldAutoAddedScope: %v", err)
	}
	if err := st.RecordCorraldAutoAddedScope(ctx, hid, "0.3.2", "0.3.3", []string{"reads:env:PI_CODING_AGENT_DIR"}); err != nil {
		t.Fatalf("RecordCorraldAutoAddedScope 2: %v", err)
	}
	hist, err := st.ListCorraldAutoAddedScopes(ctx, hid)
	if err != nil || len(hist) != 2 {
		t.Fatalf("ListCorraldAutoAddedScopes = (%+v, %v)", hist, err)
	}
	if hist[0].ToVersion != "0.3.3" || hist[1].ToVersion != "0.3.2" {
		t.Fatalf("expected newest first, got %+v", hist)
	}
	if err := st.ClearCorraldAutoAddedScopes(ctx, hid); err != nil {
		t.Fatalf("ClearCorraldAutoAddedScopes: %v", err)
	}
	if hist2, _ := st.ListCorraldAutoAddedScopes(ctx, hid); len(hist2) != 0 {
		t.Fatalf("expected empty history after clear, got %+v", hist2)
	}

	// Notification dedup claims once per (user, host, kind, version, manifest_hash)
	// and allows retry after ReleaseCorraldScopeNotification.
	c1, err := st.ClaimCorraldScopeNotification(ctx, uid, hid, "need_consent", "0.4.0", "hash-a")
	if err != nil || !c1 {
		t.Fatalf("first claim = (%v, %v), want (true, nil)", c1, err)
	}
	c2, err := st.ClaimCorraldScopeNotification(ctx, uid, hid, "need_consent", "0.4.0", "hash-a")
	if err != nil || c2 {
		t.Fatalf("duplicate claim = (%v, %v), want (false, nil)", c2, err)
	}
	// Same version string but different manifest_hash must NOT be deduped.
	cDiffHash, err := st.ClaimCorraldScopeNotification(ctx, uid, hid, "need_consent", "0.4.0", "hash-b")
	if err != nil || !cDiffHash {
		t.Fatalf("different manifest_hash claim = (%v, %v), want (true, nil)", cDiffHash, err)
	}
	// Releasing a dropped/failed delivery allows retry on a later check.
	if err := st.ReleaseCorraldScopeNotification(ctx, uid, hid, "need_consent", "0.4.0", "hash-b"); err != nil {
		t.Fatalf("ReleaseCorraldScopeNotification: %v", err)
	}
	cRetry, err := st.ClaimCorraldScopeNotification(ctx, uid, hid, "need_consent", "0.4.0", "hash-b")
	if err != nil || !cRetry {
		t.Fatalf("retry claim after release = (%v, %v), want (true, nil)", cRetry, err)
	}
	c3, err := st.ClaimCorraldScopeNotification(ctx, uid, hid, "need_consent", "0.4.1", "hash-c")
	if err != nil || !c3 {
		t.Fatalf("newer version claim = (%v, %v), want (true, nil)", c3, err)
	}

	// UpdateCorraldManifestIfMatch CAS + binding + rebind refusal + ListUserCorraldHosts.
	if err := st.UpsertCorraldHost(ctx, &CorraldHost{
		HostID:           hid,
		State:            "running",
		BoundFingerprint: "fp-1",
		BoundUsername:    "alice",
		BoundGateway:     "gw-1",
		ManifestJSON:     `{"schema":1,"reads":["proc"]}`,
		Version:          "0.3.1",
		Release:          1000,
	}); err != nil {
		t.Fatalf("UpsertCorraldHost: %v", err)
	}
	ok, err := st.UpdateCorraldManifestIfMatch(ctx, hid, `{"wrong":true}`, `{"schema":1,"reads":["proc","agent-logs:pi"]}`, "fp-1", "alice", "gw-1")
	if err != nil || ok {
		t.Fatalf("mismatched CAS = (%v, %v), want (false, nil)", ok, err)
	}
	ok, err = st.UpdateCorraldManifestIfMatch(ctx, hid, `{"schema":1,"reads":["proc"]}`, `{"schema":1,"reads":["proc","agent-logs:pi"]}`, "fp-other", "alice", "gw-1")
	if err != nil || ok {
		t.Fatalf("changed binding CAS = (%v, %v), want (false, nil)", ok, err)
	}
	ok, err = st.UpdateCorraldManifestIfMatch(ctx, hid, `{"schema":1,"reads":["proc"]}`, `{"schema":1,"reads":["proc","agent-logs:pi"]}`, "fp-1", "alice", "gw-1")
	if err != nil || !ok {
		t.Fatalf("matching CAS = (%v, %v), want (true, nil)", ok, err)
	}
	hosts, states, err := st.ListUserCorraldHosts(ctx, uid)
	if err != nil || len(hosts) != 1 || len(states) != 1 || hosts[0].Name != "box-a" {
		t.Fatalf("ListUserCorraldHosts = (%+v, %+v, %v)", hosts, states, err)
	}
}

func TestApplyCorraldAutoScopeExtension_AtomicTxAndRebindRefusal(t *testing.T) {
	st, err := OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	_, hid := seedTestUserAndHost(t, st, "alice", "box-tx")

	baseMJ := `{"schema":1,"reads":["proc"]}`
	nextMJ := `{"schema":1,"reads":["proc","agent-logs:newagent"]}`
	if err := st.UpsertCorraldHost(ctx, &CorraldHost{
		HostID:           hid,
		State:            "running",
		BoundFingerprint: "fp-1",
		BoundUsername:    "alice",
		BoundGateway:     "gw-1",
		ManifestJSON:     baseMJ,
		Version:          "0.3.1",
		Release:          1000,
	}); err != nil {
		t.Fatalf("UpsertCorraldHost: %v", err)
	}

	// 1. Refuse when host is in rebind.
	if _, err := st.db.ExecContext(ctx, `UPDATE corrald_hosts SET state = 'rebind' WHERE host_id = ?`, hid); err != nil {
		t.Fatal(err)
	}
	ok, err := st.ApplyCorraldAutoScopeExtension(ctx, CorraldAutoScopeExtendParams{
		HostID:               hid,
		HostName:             "box-tx",
		ExpectedManifestJSON: baseMJ,
		NextManifestJSON:     nextMJ,
		BoundFingerprint:     "fp-1",
		BoundUsername:        "alice",
		BoundGateway:         "gw-1",
		FromVersion:          "0.3.1",
		ToVersion:            "0.3.2",
		Added:                []string{"reads:agent-logs:newagent"},
	})
	if err != nil || ok {
		t.Fatalf("rebind ApplyCorraldAutoScopeExtension = (%v, %v), want (false, nil)", ok, err)
	}
	if _, err := st.db.ExecContext(ctx, `UPDATE corrald_hosts SET state = 'running' WHERE host_id = ?`, hid); err != nil {
		t.Fatal(err)
	}

	// 2. Atomicity: force audit_log insert failure via trigger and verify
	// manifest_json and corrald_scope_auto_added are BOTH rolled back.
	if _, err := st.db.ExecContext(ctx, `
		CREATE TEMP TRIGGER fail_audit_once BEFORE INSERT ON audit_log
		WHEN NEW.action = 'corrald.scope_auto_extended'
		BEGIN
			SELECT RAISE(ABORT, 'injected audit failure');
		END`); err != nil {
		t.Fatal(err)
	}
	ok, err = st.ApplyCorraldAutoScopeExtension(ctx, CorraldAutoScopeExtendParams{
		HostID:               hid,
		HostName:             "box-tx",
		ExpectedManifestJSON: baseMJ,
		NextManifestJSON:     nextMJ,
		BoundFingerprint:     "fp-1",
		BoundUsername:        "alice",
		BoundGateway:         "gw-1",
		FromVersion:          "0.3.1",
		ToVersion:            "0.3.2",
		Added:                []string{"reads:agent-logs:newagent"},
	})
	if err == nil || ok {
		t.Fatalf("expected injected audit error, got (%v, %v)", ok, err)
	}
	chAfterFail, err := st.CorraldHostByID(ctx, hid)
	if err != nil {
		t.Fatal(err)
	}
	if chAfterFail.ManifestJSON != baseMJ {
		t.Fatalf("manifest_json committed despite audit rollback: %s", chAfterFail.ManifestJSON)
	}
	if hist, _ := st.ListCorraldAutoAddedScopes(ctx, hid); len(hist) != 0 {
		t.Fatalf("history row committed despite audit rollback: %+v", hist)
	}

	// 3. Drop trigger and verify all three (manifest_json, audit, history) commit together.
	if _, err := st.db.ExecContext(ctx, `DROP TRIGGER fail_audit_once`); err != nil {
		t.Fatal(err)
	}
	ok, err = st.ApplyCorraldAutoScopeExtension(ctx, CorraldAutoScopeExtendParams{
		HostID:               hid,
		HostName:             "box-tx",
		ExpectedManifestJSON: baseMJ,
		NextManifestJSON:     nextMJ,
		BoundFingerprint:     "fp-1",
		BoundUsername:        "alice",
		BoundGateway:         "gw-1",
		FromVersion:          "0.3.1",
		ToVersion:            "0.3.2",
		Added:                []string{"reads:agent-logs:newagent"},
	})
	if err != nil || !ok {
		t.Fatalf("ApplyCorraldAutoScopeExtension = (%v, %v), want (true, nil)", ok, err)
	}
	chAfterOK, _ := st.CorraldHostByID(ctx, hid)
	if chAfterOK.ManifestJSON != nextMJ {
		t.Fatalf("manifest_json = %s, want %s", chAfterOK.ManifestJSON, nextMJ)
	}
	if hist, _ := st.ListCorraldAutoAddedScopes(ctx, hid); len(hist) != 1 || hist[0].ToVersion != "0.3.2" {
		t.Fatalf("unexpected auto-added history: %+v", hist)
	}
	audits, err := st.ListAudit(ctx, AuditQuery{Limit: 10})
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	foundAudit := 0
	for _, a := range audits {
		if a.Action == "corrald.scope_auto_extended" {
			foundAudit++
		}
	}
	if foundAudit != 1 {
		t.Fatalf("expected 1 corrald.scope_auto_extended audit entry, got %d (%+v)", foundAudit, audits)
	}
}
