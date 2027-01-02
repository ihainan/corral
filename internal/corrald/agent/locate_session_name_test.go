//go:build linux

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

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

	// Non-string "name" is ignored without failing session parsing.
	sid3 := "11111111-2222-4333-8444-555555555503"
	sf3 := mkProc("103", "34567", fmt.Sprintf(`{"pid":103,"sessionId":%q,"procStart":34567,"name":{"bad":true}}`, sid3))
	_, gotSID3, _, gotName3, status3 := loc.parseClaudeSession("103", sf3)
	if status3 != 1 || gotSID3 != sid3 || gotName3 != "" {
		t.Fatalf("non-string name: status=%d sid=%q name=%q", status3, gotSID3, gotName3)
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

func TestCorraldLocateLongClaudeSessionNamesStayWithinLimit(t *testing.T) {
	procRoot := t.TempDir()
	home := t.TempDir()
	uid := uint32(os.Getuid())

	if err := os.MkdirAll(filepath.Join(procRoot, "self"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(procRoot, "self", "stat"), []byte("1 (self) S 0 1 1 0 1 0 0 0 0 0 0 0 0 0 20 0 1 0 1 0 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sessDir := filepath.Join(home, ".claude", "sessions")
	if err := os.MkdirAll(sessDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Create 20 Claude sessions with 30 KiB UTF-8 + quote names each (600 KiB raw).
	longNames := []string{
		strings.Repeat("超长中文会话名称", 1250),
		strings.Repeat(`quote"test`, 3000),
		"a" + strings.Repeat("🚀", 7000),
	}
	for i := 0; i < 20; i++ {
		pid := fmt.Sprintf("%d", 200+i)
		start := fmt.Sprintf("%d", 50000+i)
		sid := fmt.Sprintf("11111111-2222-4333-8444-%012d", i+1)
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
		if err := os.WriteFile(filepath.Join(pdir, "environ"), []byte(fmt.Sprintf("HERDR_PANE_ID=w%d:p1\x00", i+1)), 0o600); err != nil {
			t.Fatal(err)
		}
		body, _ := json.Marshal(map[string]any{
			"pid":       200 + i,
			"sessionId": sid,
			"procStart": 50000 + i,
			"name":      longNames[i%len(longNames)],
		})
		if err := os.WriteFile(filepath.Join(sessDir, pid+".json"), body, 0o600); err != nil {
			t.Fatal(err)
		}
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

	out := loc.Locate(context.Background(), proto.AgentLocateParams{Mode: "herdr"})
	const locateLimit = 256 << 10
	if len(out) >= locateLimit {
		t.Fatalf("Locate output %d bytes exceeds limit %d", len(out), locateLimit)
	}
	snameCount := 0
	for _, rec := range strings.Split(string(out), "\x00") {
		for _, line := range strings.Split(rec, "\n") {
			if val, ok := strings.CutPrefix(line, "sname="); ok {
				snameCount++
				if len(val) > 200 {
					t.Fatalf("sname wire length = %d, want <= 200", len(val))
				}
				if !utf8.ValidString(val) {
					t.Fatalf("sname is not valid UTF-8: %q", val)
				}
				var dec string
				if err := json.Unmarshal([]byte(`"`+val+`"`), &dec); err != nil {
					t.Fatalf("sname invalid JSON string: %v (%q)", err, val)
				}
			}
		}
	}
	if snameCount != 20 {
		t.Fatalf("got %d sname lines, want 20", snameCount)
	}
}

func TestCorraldLocateEmitsCorralParentEnv(t *testing.T) {
	procRoot := t.TempDir()
	home := t.TempDir()
	uid := uint32(os.Getuid())

	if err := os.MkdirAll(filepath.Join(procRoot, "self"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(procRoot, "self", "stat"), []byte("1 (self) S 0 1 1 0 1 0 0 0 0 0 0 0 0 0 20 0 1 0 1 0 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pdir := filepath.Join(procRoot, "301")
	if err := os.MkdirAll(pdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pdir, "stat"), []byte("301 (claude) S 1 100 100 0 100 0 0 0 0 0 0 0 0 0 20 0 1 0 12345 0 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pdir, "comm"), []byte("claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	envBytes := strings.Join([]string{
		"HERDR_PANE_ID=w1:p2",
		"HERDR_SOCKET_PATH=/run/herdr/default.sock",
		"CORRAL_PARENT_PANE=w1:p1",
		"CORRAL_PARENT_TERM=term-1",
		"CORRAL_PARENT_SESSION=11111111-2222-4333-8444-555555555501",
		"ANTHROPIC_API_KEY=sk-secret-must-not-appear",
	}, "\x00") + "\x00"
	if err := os.WriteFile(filepath.Join(pdir, "environ"), []byte(envBytes), 0o600); err != nil {
		t.Fatal(err)
	}
	sessDir := filepath.Join(home, ".claude", "sessions")
	if err := os.MkdirAll(sessDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessDir, "301.json"), []byte(`{"pid":301,"sessionId":"22222222-2222-4333-8444-555555555502","procStart":12345}`), 0o600); err != nil {
		t.Fatal(err)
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
	out := string(loc.Locate(context.Background(), proto.AgentLocateParams{Mode: "herdr"}))
	for _, want := range []string{
		"CORRAL_PARENT_PANE=w1:p1",
		"CORRAL_PARENT_TERM=term-1",
		"CORRAL_PARENT_SESSION=11111111-2222-4333-8444-555555555501",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("Locate output missing %q: %q", want, out)
		}
	}
	if strings.Contains(out, "sk-secret-must-not-appear") {
		t.Fatalf("Locate output leaked secret env var")
	}
}
