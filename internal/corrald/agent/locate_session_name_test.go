//go:build linux

package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/corrald/proto"
)

func TestParseClaudeSessionExtractsMessageName(t *testing.T) {
	procRoot := t.TempDir()
	home := t.TempDir()
	uid := uint32(os.Getuid())

	if err := os.MkdirAll(filepath.Join(procRoot, "self"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(procRoot, "self", "stat"), []byte("1 (self) S 0 1 1 0 1 0 0 0 0 0 0 0 0 0 20 0 1 0 1 0 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	mkProc := func(pid string, start string, sessionBody string) string {
		pdir := filepath.Join(procRoot, pid)
		if err := os.MkdirAll(pdir, 0o755); err != nil {
			t.Fatal(err)
		}
		statLine := fmt.Sprintf("%s (claude) S 1 100 100 0 100 0 0 0 0 0 0 0 0 0 20 0 1 0 %s 0 0\n", pid, start)
		if err := os.WriteFile(filepath.Join(pdir, "stat"), []byte(statLine), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pdir, "comm"), []byte("claude\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pdir, "environ"), []byte("HERDR_PANE_ID=w1:p1\x00"), 0o600); err != nil {
			t.Fatal(err)
		}
		sessDir := filepath.Join(home, ".claude", "sessions")
		if err := os.MkdirAll(sessDir, 0o755); err != nil {
			t.Fatal(err)
		}
		sf := filepath.Join(sessDir, pid+".json")
		if err := os.WriteFile(sf, []byte(sessionBody), 0o600); err != nil {
			t.Fatal(err)
		}
		return sf
	}

	loc, err := NewLocator(LocatorOptions{
		Home:     home,
		UID:      &uid,
		ProcRoot: procRoot,
		Now:      func() time.Time { return time.Unix(1700000000, 0) },
	})
	if err != nil {
		t.Fatal(err)
	}

	sid1 := "11111111-2222-4333-8444-555555555501"
	sf1 := mkProc("101", "12345", fmt.Sprintf(
		`{"pid":101,"sessionId":%q,"procStart":12345,"name":"接口方案评审 \"v2\"","nameSource":"user","nameSince":"2026-12-13T01:00:00Z"}`,
		sid1,
	))
	_, gotSID, _, gotName, status := loc.parseClaudeSession("101", sf1)
	if status != 1 || gotSID != sid1 {
		t.Fatalf("status=%d sid=%q, want 1, %q", status, gotSID, sid1)
	}
	if gotName != `接口方案评审 "v2"` {
		t.Fatalf("name = %q, want %q", gotName, `接口方案评审 "v2"`)
	}

	// Session without "name" returns empty name.
	sid2 := "11111111-2222-4333-8444-555555555502"
	sf2 := mkProc("102", "23456", fmt.Sprintf(`{"pid":102,"sessionId":%q,"procStart":23456}`, sid2))
	_, _, _, gotName2, status2 := loc.parseClaudeSession("102", sf2)
	if status2 != 1 || gotName2 != "" {
		t.Fatalf("status=%d name=%q, want 1, empty", status2, gotName2)
	}

	// Full Locate emits sname= for the named session and omits sname= for the unnamed one.
	out := string(loc.Locate(context.Background(), proto.AgentLocateParams{Mode: "herdr"}))
	if !strings.Contains(out, `sname=接口方案评审 \"v2\"`+"\n") {
		t.Fatalf("Locate output missing encoded sname: %q", out)
	}
	for _, rec := range strings.Split(out, "\x00") {
		if strings.Contains(rec, "sid="+sid2+"\n") && strings.Contains(rec, "sname=") {
			t.Fatalf("unnamed session should not emit sname=: %q", rec)
		}
	}
}
