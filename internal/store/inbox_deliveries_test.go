package store

import "testing"

func TestMergeNonDestructiveDeliveryTitleQualityPriority(t *testing.T) {
	const cwd = "/home/ihainan/tmp/inboxv2_1798849481/Projects/Corral-Inbox-Core"
	const launchCmd = "cd /home/ihainan/tmp/inboxv2_1798849481/Projects/Corral-Inbox-Core && exec ag"

	// 1. Short semantic title upgrades long shell launch command regardless of length.
	cur := InboxDelivery{Title: launchCmd, Cwd: cwd}
	merged, changed := mergeNonDestructiveDelivery(cur, InboxDelivery{Title: "修复登录 403"})
	if !changed || merged.Title != "修复登录 403" {
		t.Fatalf("expected short semantic title to replace shell launch title, got changed=%v title=%q", changed, merged.Title)
	}

	// 2. Short semantic title upgrades longer cwd directory fallback regardless of length.
	curDir := InboxDelivery{Title: "Corral-Inbox-Core", Cwd: cwd}
	mergedDir, changedDir := mergeNonDestructiveDelivery(curDir, InboxDelivery{Title: "Fix 403"})
	if !changedDir || mergedDir.Title != "Fix 403" {
		t.Fatalf("expected short semantic title to replace cwd fallback dir, got changed=%v title=%q", changedDir, mergedDir.Title)
	}

	// 3. Shell launch command or longer cwd fallback must NOT overwrite a semantic title.
	curGood := InboxDelivery{Title: "Fix 403", Cwd: cwd}
	if m, ch := mergeNonDestructiveDelivery(curGood, InboxDelivery{Title: launchCmd}); ch || m.Title != "Fix 403" {
		t.Fatalf("shell launch command must not overwrite semantic title, got changed=%v title=%q", ch, m.Title)
	}
	if m, ch := mergeNonDestructiveDelivery(curGood, InboxDelivery{Title: "Corral-Inbox-Core"}); ch || m.Title != "Fix 403" {
		t.Fatalf("cwd fallback must not downgrade semantic title, got changed=%v title=%q", ch, m.Title)
	}

	// 4. Empty title must never adopt a bare shell launch command.
	if m, ch := mergeNonDestructiveDelivery(InboxDelivery{Cwd: cwd}, InboxDelivery{Title: launchCmd}); ch || m.Title != "" {
		t.Fatalf("empty title must ignore shell launch command, got changed=%v title=%q", ch, m.Title)
	}

	// 5. Two real semantic titles still prefer the longer one.
	curSem := InboxDelivery{Title: "Pool", Cwd: cwd}
	if m, ch := mergeNonDestructiveDelivery(curSem, InboxDelivery{Title: "Refactor connection pool"}); !ch || m.Title != "Refactor connection pool" {
		t.Fatalf("expected longer semantic title to win, got changed=%v title=%q", ch, m.Title)
	}
}
