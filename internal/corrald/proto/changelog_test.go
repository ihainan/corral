package proto

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestDefaultChangelogHasCurrentEntry(t *testing.T) {
	entries := Changelog()
	if len(entries) == 0 {
		t.Fatalf("expected at least one default changelog entry")
	}
	if len(entries[0].Zh) == 0 || len(entries[0].En) == 0 {
		t.Fatalf("expected bilingual notes on newest changelog entry: %+v", entries[0])
	}
}

func TestFilterChangelog(t *testing.T) {
	sample := []ChangelogEntry{
		{Version: "0.3.3", Zh: nil, En: nil}, // empty version must be omitted
		{Version: "0.3.2", Zh: []string{"修复连接断开后的恢复速度。"}, En: []string{"Faster recovery after reconnect."}},
		{Version: "0.3.1", Zh: []string{"发送消息和回答卡片改由辅助进程执行。"}, En: []string{"Sending and card answers use the helper daemon."}},
		{Version: "0.3.0", Zh: []string{"初始版本。"}, En: []string{"Initial release."}},
	}

	// Never viewed: returns all non-empty entries up to current (omitting empty 0.3.3).
	got := FilterChangelog(sample, "0.3.3", "")
	if len(got) != 3 || got[0].Version != "0.3.2" || got[1].Version != "0.3.1" || got[2].Version != "0.3.0" {
		t.Fatalf("first view at 0.3.3: got %+v", got)
	}

	// Viewed 0.3.0 earlier, upgraded to 0.3.2 -> shows 0.3.2 and 0.3.1 only.
	got = FilterChangelog(sample, "v0.3.2-4-g1f9a7f0", "0.3.0")
	if len(got) != 2 || got[0].Version != "0.3.2" || got[1].Version != "0.3.1" {
		t.Fatalf("upgrade from 0.3.0 to 0.3.2: got %+v", got)
	}

	// Already viewed 0.3.2, reopened at 0.3.2 -> shows current version 0.3.2.
	got = FilterChangelog(sample, "0.3.2", "0.3.2")
	if len(got) != 1 || got[0].Version != "0.3.2" {
		t.Fatalf("reopen at 0.3.2: got %+v", got)
	}

	// Current version 0.3.3 has no notes, already viewed 0.3.2 -> returns empty (no empty item for 0.3.3).
	got = FilterChangelog(sample, "0.3.3", "0.3.2")
	if len(got) != 0 {
		t.Fatalf("empty current 0.3.3 after seeing 0.3.2: expected 0 entries, got %+v", got)
	}

	// Undocumented dev version reopened after already viewing dev -> returns only latest documented version.
	got = FilterChangelog(sample, "dev", "dev")
	if len(got) != 1 || got[0].Version != "0.3.2" {
		t.Fatalf("reopen undocumented dev: got %+v", got)
	}
}

func TestFilterChangelogDatedBuilds(t *testing.T) {
	sample := []ChangelogEntry{
		{Version: "2026-12-07", Zh: []string{"七"}, En: []string{"seven"}},
		{Version: "2026-12-05", Zh: []string{"五"}, En: []string{"five"}},
		{Version: "2026-11-28", Zh: []string{"一"}, En: []string{"one"}},
	}
	if d := BuildDate("v0.2.0-workbench-20261207-111238-23113366"); d != "2026-12-07" {
		t.Fatalf("BuildDate: %q", d)
	}
	// A build on 12-06 shows the 12-05 entry and older, never the 12-07 one.
	got := FilterChangelog(sample, "v0.2.0-workbench-20261206-090000-abcdef12", "")
	if len(got) != 2 || got[0].Version != "2026-12-05" {
		t.Fatalf("build of 12-06: got %+v", got)
	}
	// Seen on a 12-02 build, now on 12-07: the two newer entries.
	got = FilterChangelog(sample, "v0.2.0-workbench-20261207-111238-23113366", "v0.2.0-workbench-20261202-062333-ed86330")
	if len(got) != 2 || got[0].Version != "2026-12-07" || got[1].Version != "2026-12-05" {
		t.Fatalf("12-02 -> 12-07: got %+v", got)
	}
	// Reopened on the same build (or another build of the same day): the current entry.
	got = FilterChangelog(sample, "v0.2.0-workbench-20261207-111238-23113366", "v0.2.0-workbench-20261207-103448-e1d70ea8")
	if len(got) != 1 || got[0].Version != "2026-12-07" {
		t.Fatalf("reopen on 12-07: got %+v", got)
	}
}

func TestDefaultChangelogDatedNewestFirst(t *testing.T) {
	prev := "9999-12-31"
	for _, e := range Changelog() {
		if !entryDate.MatchString(e.Version) || e.Version >= prev {
			t.Fatalf("entries must be dated YYYY-MM-DD, newest first, one per date: %q after %q", e.Version, prev)
		}
		if len(e.Zh) == 0 || len(e.Zh) != len(e.En) {
			t.Fatalf("entry %s needs matching zh and en notes", e.Version)
		}
		prev = e.Version
	}
}

// The release notes must cover the newest change to the helper daemon's code: every build was once shown the same
// first notes because nothing asked for new ones. Needs the git history (skipped in a shallow clone or without git).
func TestChangelogCoversLatestCorraldChange(t *testing.T) {
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Skip("no git checkout")
	}
	dir := strings.TrimSpace(string(root))
	if out, _ := exec.Command("git", "-C", dir, "rev-parse", "--is-shallow-repository").Output(); strings.TrimSpace(string(out)) != "false" {
		t.Skip("shallow clone: history unavailable")
	}
	cmd := exec.Command("git", "-C", dir, "log", "-1", "--no-merges", "--format=%cd", "--date=format-local:%Y-%m-%d", "--",
		"internal/corrald", "cmd/corrald", ":(exclude)*_test.go", ":(exclude)internal/corrald/gw", ":(exclude)internal/corrald/proto/changelog.go")
	cmd.Env = append(os.Environ(), "TZ=Asia/Shanghai")
	out, err := cmd.Output()
	if err != nil {
		t.Skipf("git log: %v", err)
	}
	last := strings.TrimSpace(string(out))
	if last == "" {
		return
	}
	if newest := Changelog()[0].Version; newest < last {
		t.Fatalf("helper daemon code changed on %s but the newest release notes are %s: add or extend the %s entry in internal/corrald/proto/changelog.go (user-facing, zh and en)", last, newest, last)
	}
}
