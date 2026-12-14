package web

import (
	"slices"
	"testing"
	"time"
)

func TestCmdsForPaneDeterministicOrder(t *testing.T) {
	const (
		s1 = "11111111-1111-4111-8111-111111111111"
		s2 = "22222222-2222-4222-8222-222222222222"
		s3 = "33333333-3333-4333-8333-333333333333"
	)
	p := &cmdProber{}
	pane := cmdPane{session: s1, aliases: []string{s2, s3}}
	since := time.Now().UnixMilli()
	allCmds := map[string][]bgCmd{
		s1: {{Task: "task-d", Since: since, ownerSID: s1, sessionKey: s1}},
		s2: {{Task: "task-b", Since: since, ownerSID: s2, sessionKey: s2}, {Task: "task-e", Since: since, ownerSID: s2, sessionKey: s2}},
		s3: {{Task: "task-a", Since: since, ownerSID: s3, sessionKey: s3}, {Task: "task-c", Since: since, ownerSID: s3, sessionKey: s3}},
	}
	want := []string{"task-a", "task-b", "task-c", "task-d", "task-e"}
	for round := 0; round < 30; round++ {
		got := p.cmdsForPaneInLocked(pane, allCmds)
		gotTasks := make([]string, len(got))
		for i, c := range got {
			gotTasks[i] = c.Task
		}
		if !slices.Equal(gotTasks, want) {
			t.Fatalf("round %d: cmdsForPaneInLocked = %v, want %v", round, gotTasks, want)
		}
	}
}

func TestSubsForPaneDeterministicOrder(t *testing.T) {
	const (
		s1 = "11111111-1111-4111-8111-111111111111"
		s2 = "22222222-2222-4222-8222-222222222222"
		s3 = "33333333-3333-4333-8333-333333333333"
	)
	p := &cmdProber{}
	pane := cmdPane{session: s1, pid: 100, start: 500}
	since := time.Now().UnixMilli()
	allCmds := map[string][]bgCmd{
		s2: {{Task: "t2", ownerPID: 100, ownerStart: 500}},
		s3: {{Task: "t3", ownerPID: 100, ownerStart: 500}},
	}
	// Within each session, same-second subagents must preserve scan order (not ID order).
	// Across extra sessions discovered from allCmds map, extraSIDs are sorted deterministically (s2 before s3).
	allSubs := map[string][]bgAgent{
		s1: {{ID: "sub-z", Since: since}, {ID: "sub-a", Since: since}},
		s2: {{ID: "sub-d", Since: since}, {ID: "sub-b", Since: since}},
		s3: {{ID: "sub-c", Since: since}},
	}
	want := []string{"sub-z", "sub-a", "sub-d", "sub-b", "sub-c"}
	for round := 0; round < 30; round++ {
		got := p.subsForPaneLocked(pane, allSubs, allCmds)
		gotIDs := make([]string, len(got))
		for i, a := range got {
			gotIDs[i] = a.ID
		}
		if !slices.Equal(gotIDs, want) {
			t.Fatalf("round %d: subsForPaneLocked = %v, want %v", round, gotIDs, want)
		}
	}
}

func TestParseBgSubScanPreservesScanOrderOnSameSecond(t *testing.T) {
	ts := "1700000100"
	newerInScan := "sub\t" + cmdSess + "\tzzzzzzzz22\t" + ts + "\t2.1.331\t{\"description\":\"Newer sub-second\"}\n"
	olderInScan := "sub\t" + cmdSess + "\taaaaaaaa11\t" + ts + "\t2.1.331\t{\"description\":\"Older sub-second\"}\n"

	// Remote scan emits newer sub-second mtime first: zzzzzzzz22 must stay ahead of aaaaaaaa11
	// so subsShown(..., n=1) keeps the genuinely newer subagent.
	got1 := parseBgSubScan(newerInScan + olderInScan)[cmdSess]
	if len(got1) != 2 || got1[0].ID != "zzzzzzzz22" || got1[1].ID != "aaaaaaaa11" {
		t.Fatalf("scan order [z,a] not preserved: %+v", got1)
	}
	if kept := subsShown(got1, "idle", bgRunning, 1); len(kept) != 1 || kept[0].ID != "zzzzzzzz22" {
		t.Fatalf("subsShown(1) dropped newer scanned subagent: %+v", kept)
	}

	// Reversing the remote scan order flips which same-second subagent is kept.
	got2 := parseBgSubScan(olderInScan + newerInScan)[cmdSess]
	if len(got2) != 2 || got2[0].ID != "aaaaaaaa11" || got2[1].ID != "zzzzzzzz22" {
		t.Fatalf("scan order [a,z] not preserved: %+v", got2)
	}
	if kept := subsShown(got2, "idle", bgRunning, 1); len(kept) != 1 || kept[0].ID != "aaaaaaaa11" {
		t.Fatalf("subsShown(1) dropped newer scanned subagent (reversed): %+v", kept)
	}
}

func TestCmdsForPaneMergeSameTaskDeterministic(t *testing.T) {
	const (
		sA = "11111111-1111-4111-8111-111111111111"
		sB = "22222222-2222-4222-8222-222222222222"
	)
	p := &cmdProber{}
	pane := cmdPane{session: sA, aliases: []string{sB}, pid: 100, start: 500}

	// Case 1: same Task across two session keys with different Since -> newer Since wins, Desc & CLIs merged.
	cli1 := bgCLI{Agent: "codex", Session: "c1"}
	cli2 := bgCLI{Agent: "claude", Session: "c2"}
	allCmdsNewer := map[string][]bgCmd{
		sA: {{Task: "t-shared", Title: "older-title", Since: 1000, Desc: "kept-desc", ownerPID: 100, ownerStart: 500, sessionKey: sA, clis: []bgCLI{cli1}}},
		sB: {{Task: "t-shared", Title: "newer-title", Since: 2000, Desc: "", ownerPID: 100, ownerStart: 500, sessionKey: sB, clis: []bgCLI{cli2}}},
	}
	for round := 0; round < 30; round++ {
		got := p.cmdsForPaneInLocked(pane, allCmdsNewer)
		if len(got) != 1 || got[0].Title != "newer-title" || got[0].Since != 2000 || got[0].Desc != "kept-desc" || len(got[0].clis) != 2 {
			t.Fatalf("round %d: newer-Since merge = %+v", round, got)
		}
	}

	// Case 2: same Task across two session keys with identical Since -> smaller sessionKey wins deterministically.
	allCmdsTie := map[string][]bgCmd{
		sA: {{Task: "t-shared", Title: "from-sA", Since: 1500, ownerPID: 100, ownerStart: 500, sessionKey: sA}},
		sB: {{Task: "t-shared", Title: "from-sB", Since: 1500, Desc: "from-sB-desc", ownerPID: 100, ownerStart: 500, sessionKey: sB}},
	}
	for round := 0; round < 30; round++ {
		got := p.cmdsForPaneInLocked(pane, allCmdsTie)
		if len(got) != 1 || got[0].Title != "from-sA" || got[0].Desc != "from-sB-desc" {
			t.Fatalf("round %d: tie merge = %+v", round, got)
		}
	}
}

func TestParseCmdScanDetailNumericPIDTieBreak(t *testing.T) {
	if comparePIDStr("999", "1000") >= 0 || comparePIDStr("1000", "999") <= 0 {
		t.Fatalf("comparePIDStr did not sort numerically: 999 vs 1000 = %d", comparePIDStr("999", "1000"))
	}
	outPath := "/tmp/claude-1000/proj/" + cmdSess + "/tasks/b1task.output"
	line1000 := "cmd\t1000\t500\t" + outPath + "\tcmd-from-1000\n"
	line999 := "cmd\t999\t500\t" + outPath + "\tcmd-from-999\n"
	header := "clock\t1700000000\t100\n"

	got1, _, _ := parseCmdScanDetail(header + line1000 + line999)
	got2, _, _ := parseCmdScanDetail(header + line999 + line1000)
	for i, got := range []map[string][]bgCmd{got1, got2} {
		l := got[cmdSess]
		if len(l) != 1 || l[0].Title != "cmd-from-999" {
			t.Fatalf("case %d: expected PID 999 to beat PID 1000 on same start tick, got %+v", i, l)
		}
	}
}

func TestModelSortDeterministicTieBreak(t *testing.T) {
	// Devin DB slugs with unknown/equal canonical effort rank.
	g1 := devinGroupsFromDBSlugs([]string{"model-z", "model-a"})
	g2 := devinGroupsFromDBSlugs([]string{"model-a", "model-z"})
	if len(g1) != 2 || len(g2) != 2 {
		t.Fatalf("unexpected devin groups: %+v / %+v", g1, g2)
	}

	// OpenCode models with equal rank, name, and ID across different providers.
	m1 := ocModelItem{ProviderID: "prov-b", ID: "same", Name: "Same"}
	m2 := ocModelItem{ProviderID: "prov-a", ID: "same", Name: "Same"}
	o1 := ocModelOpts([]ocModelItem{m1, m2}, map[string]bool{"prov-a": true, "prov-b": true}, ocSessionRef{})
	o2 := ocModelOpts([]ocModelItem{m2, m1}, map[string]bool{"prov-a": true, "prov-b": true}, ocSessionRef{})
	if len(o1) != 2 || len(o2) != 2 || o1[0].Label != "prov-a/same" || o2[0].Label != "prov-a/same" {
		t.Fatalf("ocModelOpts tie order mismatch: o1=%+v o2=%+v", o1, o2)
	}
}

func TestEvictionSortsDeterministicTieBreak(t *testing.T) {
	now := time.Now().Truncate(time.Second)

	// 1. gitCalls.sweep with identical timestamps evicts lowest keys first.
	for round := 0; round < 30; round++ {
		gc := &gitCalls{m: make(map[string]*gitCall)}
		for _, k := range []string{"k-d", "k-a", "k-c", "k-b"} {
			gc.m[k] = &gitCall{at: now, ttl: time.Hour, b: []byte("x")}
			gc.bytes++
		}
		gc.sweep(2)
		var kept []string
		for k := range gc.m {
			kept = append(kept, k)
		}
		slices.Sort(kept)
		if !slices.Equal(kept, []string{"k-c", "k-d"}) {
			t.Fatalf("round %d: gitCalls.sweep kept %v, want [k-c k-d]", round, kept)
		}
	}

	// 2. waitAlerts.pruneExpiredLocked with identical timestamps evicts lowest tags first.
	for round := 0; round < 30; round++ {
		wa := &waitAlerts{
			waiting: map[string]uint64{},
			cancels: map[string]chan struct{}{},
			sent:    map[string]*waitAlert{},
			tokens:  map[string]*waitAlert{},
			maxSent: 2,
		}
		for _, tag := range []string{"t-d", "t-a", "t-c", "t-b"} {
			wa.sent[tag] = &waitAlert{at: now, wait: 1}
		}
		wa.pruneExpiredLocked(now)
		var kept []string
		for tag := range wa.sent {
			kept = append(kept, tag)
		}
		slices.Sort(kept)
		if !slices.Equal(kept, []string{"t-c", "t-d"}) {
			t.Fatalf("round %d: waitAlerts kept %v, want [t-c t-d]", round, kept)
		}
	}

	// 3. corraldNotifier.pruneEphemeralLocked with identical timestamps evicts lowest keys first.
	origMax := corraldStoppedPaneMax
	corraldStoppedPaneMax = 2
	defer func() { corraldStoppedPaneMax = origMax }()
	for round := 0; round < 30; round++ {
		cn := &corraldNotifier{
			stoppedPanes: map[corraldAgentKey]stoppedPaneWatermark{},
			closedLooks:  map[string]closedSessionLook{},
		}
		for _, pid := range []string{"p-d", "p-a", "p-c", "p-b"} {
			k := corraldAgentKey{userID: 1, acct: hostAccountID{fingerprint: "fp", username: "u"}, socket: "/s", paneID: pid}
			cn.stoppedPanes[k] = stoppedPaneWatermark{stoppedAt: now}
		}
		cn.pruneEphemeralLocked(now)
		var kept []string
		for k := range cn.stoppedPanes {
			kept = append(kept, k.paneID)
		}
		slices.Sort(kept)
		if !slices.Equal(kept, []string{"p-c", "p-d"}) {
			t.Fatalf("round %d: stoppedPanes kept %v, want [p-c p-d]", round, kept)
		}
	}
}
