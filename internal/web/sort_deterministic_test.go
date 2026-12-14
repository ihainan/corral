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
	allSubs := map[string][]bgAgent{
		s1: {{ID: "sub-c", Since: since}},
		s2: {{ID: "sub-a", Since: since}, {ID: "sub-d", Since: since}},
		s3: {{ID: "sub-b", Since: since}},
	}
	want := []string{"sub-a", "sub-b", "sub-c", "sub-d"}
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

func TestParseBgSubScanDeterministicTieBreak(t *testing.T) {
	ts := "1700000100"
	a := "sub\t" + cmdSess + "\taaaaaaaa11\t" + ts + "\t2.1.331\t{\"description\":\"A\"}\n"
	b := "sub\t" + cmdSess + "\tbbbbbbbb22\t" + ts + "\t2.1.331\t{\"description\":\"B\"}\n"
	c := "sub\t" + cmdSess + "\tcccccccc33\t" + ts + "\t2.1.331\t{\"description\":\"C\"}\n"

	got1 := parseBgSubScan(c + a + b)[cmdSess]
	got2 := parseBgSubScan(b + c + a)[cmdSess]
	want := []string{"aaaaaaaa11", "bbbbbbbb22", "cccccccc33"}
	for idx, got := range [][]bgAgent{got1, got2} {
		ids := make([]string, len(got))
		for i, it := range got {
			ids[i] = it.ID
		}
		if !slices.Equal(ids, want) {
			t.Fatalf("case %d: parseBgSubScan tie order = %v, want %v", idx, ids, want)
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
