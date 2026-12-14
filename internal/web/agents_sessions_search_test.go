package web

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseAgentSessions(t *testing.T) {
	raw := `[
		{"id":"6490c7d4-0626-4ed8-a158-da789586d5b1","kind":"agy","dir":"/home/u/proj","ms":1795000000000,"title":"Agy task","first":"preview"},
		{"id":"ses_e79a6b922ffefvqldnQZeW0t7K","kind":"opencode","dir":"/home/u/oc","ms":1794000000000,"title":"OpenCode task","first":""},
		{"id":"not-a-uuid","kind":"claude","dir":"/home/u/bad","ms":1794000000000,"title":"skip"},
		{"id":"6490c7d4-0626-4ed8-a158-da789586d5b2","kind":"claude","dir":"relative/path","ms":1794000000000,"title":"skip bad dir"}
	]`
	got := parseAgentSessions([]byte(raw))
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2: %+v", len(got), got)
	}
	if got[0].Kind != "agy" || got[0].Dir != "/home/u/proj" || got[0].Title != "Agy task" {
		t.Fatalf("got[0] = %+v", got[0])
	}
	if got[1].Kind != "opencode" || got[1].ID != "ses_e79a6b922ffefvqldnQZeW0t7K" || got[1].Dir != "/home/u/oc" {
		t.Fatalf("got[1] = %+v", got[1])
	}
}

func TestParseAgentSessionsResult(t *testing.T) {
	cases := []struct {
		name      string
		raw       string
		wantCode  string
		wantErr   bool
		wantLen   int
		wantWarns []agentSessionWarning
	}{
		{
			name:    "empty output fails parse",
			raw:     "   \n",
			wantErr: true,
		},
		{
			name:    "garbage output fails parse",
			raw:     "Traceback (most recent call last):\n",
			wantErr: true,
		},
		{
			name:     "missing python3 sentinel",
			raw:      `{"error":"no_python3"}`,
			wantCode: "no_python3",
		},
		{
			name: "envelope with sessions and warnings",
			raw: `{
				"sessions": [
					{"id":"6490c7d4-0626-4ed8-a158-da789586d5b1","kind":"claude","dir":"/home/u/proj","ms":1795000000000,"title":"Fix bug","first":"hello"}
				],
				"warnings": [
					{"kind":"codex","code":"db_error"},
					{"kind":"devin","code":"sqlite3_missing"},
					{"kind":"unknown","code":"db_error"},
					{"kind":"codex","code":"unknown_code"}
				]
			}`,
			wantLen: 1,
			wantWarns: []agentSessionWarning{
				{Kind: "codex", Code: "db_error"},
				{Kind: "devin", Code: "sqlite3_missing"},
			},
		},
		{
			name:    "legacy array format still accepted",
			raw:     `[{"id":"6490c7d4-0626-4ed8-a158-da789586d5b1","kind":"codex","dir":"/home/u/p","ms":1795000000000,"title":"Legacy","first":"hi"}]`,
			wantLen: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sessions, code, warns, err := parseAgentSessionsResult([]byte(tc.raw))
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got sessions=%+v code=%q warns=%+v", sessions, code, warns)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if code != tc.wantCode {
				t.Fatalf("code = %q, want %q", code, tc.wantCode)
			}
			if len(sessions) != tc.wantLen {
				t.Fatalf("len(sessions) = %d, want %d (%+v)", len(sessions), tc.wantLen, sessions)
			}
			if len(warns) != len(tc.wantWarns) {
				t.Fatalf("warns = %+v, want %+v", warns, tc.wantWarns)
			}
			for i := range tc.wantWarns {
				if warns[i] != tc.wantWarns[i] {
					t.Fatalf("warns[%d] = %+v, want %+v", i, warns[i], tc.wantWarns[i])
				}
			}
		})
	}
}

func TestAgentSessionsSearchNoPython3(t *testing.T) {
	emptyBin := t.TempDir()
	cmd := exec.Command("/bin/sh", "-c", agentSessionsSearchCommand("", "", ""))
	cmd.Env = []string{"HOME=" + t.TempDir(), "PATH=" + emptyBin}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("command failed: %v", err)
	}
	_, code, _, perr := parseAgentSessionsResult(out)
	if perr != nil || code != "no_python3" {
		t.Fatalf("out=%q -> code=%q err=%v, want no_python3", out, code, perr)
	}
}

func TestAgentSessionsSearchCorruptCodexDB(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available in test environment")
	}
	home := t.TempDir()
	codexDir := filepath.Join(home, ".codex")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexDir, "state_5.sqlite"), []byte("not a valid sqlite database"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", "-c", agentSessionsSearchCommand("", "codex", ""))
	cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("command failed: %v", err)
	}
	sessions, code, warns, perr := parseAgentSessionsResult(out)
	if perr != nil || code != "" {
		t.Fatalf("parse failed: code=%q err=%v out=%q", code, perr, out)
	}
	if len(sessions) != 0 {
		t.Fatalf("expected 0 sessions, got %+v", sessions)
	}
	if len(warns) != 1 || warns[0].Kind != "codex" || (warns[0].Code != "db_error" && warns[0].Code != "sqlite3_missing") {
		t.Fatalf("warns = %+v, want codex db_error/sqlite3_missing", warns)
	}
}

func TestAgentArgsOpenCodeResume(t *testing.T) {
	args := agentArgs("opencode", agentStart{resume: "ses_e79a6b922ffefvqldnQZeW0t7K"})
	if len(args) != 2 || args[0] != "--session" || args[1] != "ses_e79a6b922ffefvqldnQZeW0t7K" {
		t.Fatalf("opencode resume args = %v", args)
	}
}

func TestAgentSessionsSearchCommandFishSafeWrapper(t *testing.T) {
	cmdStr := agentSessionsSearchCommand("fix 'bug'", "codex", "/srv/app")
	if !strings.HasPrefix(cmdStr, "/bin/sh -c '") {
		t.Fatalf("command must be wrapped in explicit /bin/sh -c '...': got %.60q", cmdStr)
	}
	// Verify no unquoted POSIX-only command groups or newlines exist outside single quotes.
	inSingle := false
	for i := 0; i < len(cmdStr); i++ {
		c := cmdStr[i]
		if !inSingle && c == '\\' && i+1 < len(cmdStr) {
			i++ // skip backslash-escaped char outside single quotes (e.g. \' in QuoteShell)
			continue
		}
		if c == '\'' {
			inSingle = !inSingle
			continue
		}
		if !inSingle && (c == '{' || c == '}' || c == ';' || c == '\n' || c == '|') {
			t.Fatalf("found unquoted POSIX metachar %q at index %d in command: %s", c, i, cmdStr)
		}
	}
	// Execute across every installed shell among sh, bash, dash, zsh, fish.
	emptyBin := t.TempDir()
	home := t.TempDir()
	shells := []string{"/bin/sh", "bash", "dash", "zsh", "fish"}
	ran := 0
	for _, sh := range shells {
		shPath, err := exec.LookPath(sh)
		if err != nil {
			continue
		}
		ran++
		t.Run(filepath.Base(shPath), func(t *testing.T) {
			c := exec.Command(shPath, "-c", cmdStr)
			c.Env = []string{"HOME=" + home, "PATH=" + emptyBin}
			out, err := c.Output()
			if err != nil {
				t.Fatalf("%s failed: %v (out=%q)", shPath, err, out)
			}
			_, code, _, perr := parseAgentSessionsResult(out)
			if perr != nil || code != "no_python3" {
				t.Fatalf("%s out=%q -> code=%q err=%v, want no_python3", shPath, out, code, perr)
			}
		})
	}
	if ran == 0 {
		t.Fatal("expected at least /bin/sh to run")
	}
}

func TestAgentSessionsSearchMissingSqlite3BeforeFileCheck(t *testing.T) {
	realPy, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available in test environment")
	}
	fakeBin := t.TempDir()
	// Wrapper invokes real python3 but forces `import sqlite3` to fail even with -I.
	wrapper := "#!/bin/sh\n" +
		"shift\n" + // -I
		"shift\n" + // -c
		"script=\"$1\"; shift\n" +
		"exec " + realPy + " -I -c \"import sys; code = sys.argv[1]; sys.argv = [sys.argv[0]] + sys.argv[2:]; sys.modules['sqlite3'] = None; exec(code)\" \"$script\" \"$@\"\n"
	if err := os.WriteFile(filepath.Join(fakeBin, "python3"), []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	// Empty HOME with NO codex DB file present: missing sqlite3 must still warn.
	home := t.TempDir()
	c := exec.Command("/bin/sh", "-c", agentSessionsSearchCommand("", "codex", ""))
	c.Env = []string{"HOME=" + home, "PATH=" + fakeBin + ":/usr/bin:/bin"}
	out, err := c.Output()
	if err != nil {
		t.Fatalf("command failed: %v (out=%q)", err, out)
	}
	sessions, code, warns, perr := parseAgentSessionsResult(out)
	if perr != nil || code != "" {
		t.Fatalf("parse failed: code=%q err=%v out=%q", code, perr, out)
	}
	if len(sessions) != 0 {
		t.Fatalf("expected 0 sessions, got %+v", sessions)
	}
	if len(warns) != 1 || warns[0] != (agentSessionWarning{Kind: "codex", Code: "sqlite3_missing"}) {
		t.Fatalf("warns = %+v, want codex sqlite3_missing even when DB does not exist", warns)
	}
}

func TestAgentSessionsSearchUnreadableParentDir(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available in test environment")
	}
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permission checks")
	}
	home := t.TempDir()
	codexDir := filepath.Join(home, ".codex")
	if err := os.MkdirAll(codexDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(codexDir, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(codexDir, 0o700) })

	c := exec.Command("/bin/sh", "-c", agentSessionsSearchCommand("", "codex", ""))
	c.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
	out, err := c.Output()
	if err != nil {
		t.Fatalf("command failed: %v", err)
	}
	_, code, warns, perr := parseAgentSessionsResult(out)
	if perr != nil || code != "" {
		t.Fatalf("parse failed: code=%q err=%v out=%q", code, perr, out)
	}
	if len(warns) != 1 || warns[0].Kind != "codex" || (warns[0].Code != "db_error" && warns[0].Code != "sqlite3_missing") {
		t.Fatalf("warns = %+v, want codex db_error for unreadable parent dir", warns)
	}
}

func TestAgentSessionsSearchOpenCodePartialTableError(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available in test environment")
	}
	home := t.TempDir()
	ocDir := filepath.Join(home, ".local", "share", "opencode")
	if err := os.MkdirAll(ocDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(ocDir, "opencode.db")
	// Create DB where session_v2 exists with a broken/missing column while legacy session is valid.
	setup := exec.Command(py, "-c", `
import sqlite3, sys
con = sqlite3.connect(sys.argv[1])
con.execute("CREATE TABLE session_v2 (id TEXT, directory TEXT)")
con.execute("CREATE TABLE session (id TEXT, directory TEXT, title TEXT, time_updated INTEGER, parent_id TEXT, time_archived INTEGER)")
con.execute("INSERT INTO session VALUES ('ses_e79a6b922ffefvqldnQZeW0t7K', '/home/u/oc', 'Valid legacy row', 1794000000000, NULL, NULL)")
con.commit()
con.close()
`, dbPath)
	if out, err := setup.CombinedOutput(); err != nil {
		t.Skipf("sqlite3 unavailable in python3: %v (%s)", err, out)
	}

	c := exec.Command("/bin/sh", "-c", agentSessionsSearchCommand("", "opencode", ""))
	c.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
	out, err := c.Output()
	if err != nil {
		t.Fatalf("command failed: %v", err)
	}
	sessions, code, warns, perr := parseAgentSessionsResult(out)
	if perr != nil || code != "" {
		t.Fatalf("parse failed: code=%q err=%v out=%q", code, perr, out)
	}
	if len(sessions) != 1 || sessions[0].ID != "ses_e79a6b922ffefvqldnQZeW0t7K" {
		t.Fatalf("sessions = %+v, want 1 valid row from session table", sessions)
	}
	if len(warns) != 1 || warns[0] != (agentSessionWarning{Kind: "opencode", Code: "db_error"}) {
		t.Fatalf("warns = %+v, want opencode db_error when session_v2 query fails", warns)
	}

	// Healthy DB with only legacy session table (no session_v2) must produce 0 warnings.
	homeClean := t.TempDir()
	ocDirClean := filepath.Join(homeClean, ".local", "share", "opencode")
	if err := os.MkdirAll(ocDirClean, 0o755); err != nil {
		t.Fatal(err)
	}
	dbClean := filepath.Join(ocDirClean, "opencode.db")
	setupClean := exec.Command(py, "-c", `
import sqlite3, sys
con = sqlite3.connect(sys.argv[1])
con.execute("CREATE TABLE session (id TEXT, directory TEXT, title TEXT, time_updated INTEGER, parent_id TEXT, time_archived INTEGER)")
con.execute("INSERT INTO session VALUES ('ses_e79a6b922ffefvqldnQZeW0t7K', '/home/u/oc', 'Clean row', 1794000000000, NULL, NULL)")
con.commit()
con.close()
`, dbClean)
	if out, err := setupClean.CombinedOutput(); err != nil {
		t.Fatalf("setup clean db failed: %v (%s)", err, out)
	}
	cClean := exec.Command("/bin/sh", "-c", agentSessionsSearchCommand("", "opencode", ""))
	cClean.Env = []string{"HOME=" + homeClean, "PATH=/usr/bin:/bin"}
	outClean, err := cClean.Output()
	if err != nil {
		t.Fatalf("clean command failed: %v", err)
	}
	sessionsClean, codeClean, warnsClean, perrClean := parseAgentSessionsResult(outClean)
	if perrClean != nil || codeClean != "" || len(sessionsClean) != 1 || len(warnsClean) != 0 {
		t.Fatalf("clean db -> sessions=%+v code=%q warns=%+v err=%v", sessionsClean, codeClean, warnsClean, perrClean)
	}
}

func TestAgentSessionsSearchDeterministicTieBreak(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	home := t.TempDir()
	codexDir := filepath.Join(home, ".codex")
	ocDir := filepath.Join(home, ".local", "share", "opencode")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(ocDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Insert rows with identical timestamps in reverse ID order across both SQLite DBs.
	setup := exec.Command(py, "-c", `
import sqlite3, sys
c1 = sqlite3.connect(sys.argv[1])
c1.execute("CREATE TABLE threads (id TEXT, cwd TEXT, title TEXT, first_user_message TEXT, updated_at INTEGER, archived INTEGER)")
for sid in ("33333333-3333-4333-8333-333333333333", "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"):
    c1.execute("INSERT INTO threads VALUES (?, '/home/u/proj', 'Codex tie', 'hi', 1794000000, 0)", (sid,))
c1.commit()
c1.close()

c2 = sqlite3.connect(sys.argv[2])
c2.execute("CREATE TABLE session (id TEXT, directory TEXT, title TEXT, time_updated INTEGER, parent_id TEXT, time_archived INTEGER)")
for sid in ("ses_c0000000000000000000000003", "ses_a0000000000000000000000001", "ses_b0000000000000000000000002"):
    c2.execute("INSERT INTO session VALUES (?, '/home/u/proj', 'OC tie', 1794000000000, NULL, NULL)", (sid,))
c2.commit()
c2.close()
`, filepath.Join(codexDir, "state_5.sqlite"), filepath.Join(ocDir, "opencode.db"))
	if out, err := setup.CombinedOutput(); err != nil {
		t.Skipf("sqlite3 unavailable in python3: %v (%s)", err, out)
	}

	c := exec.Command("/bin/sh", "-c", agentSessionsSearchCommand("", "", ""))
	c.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
	out, err := c.Output()
	if err != nil {
		t.Fatalf("command failed: %v", err)
	}
	sessions, code, warns, perr := parseAgentSessionsResult(out)
	if perr != nil || code != "" || len(warns) != 0 {
		t.Fatalf("parse failed: code=%q warns=%+v err=%v out=%q", code, warns, perr, out)
	}
	want := []string{
		"codex:11111111-1111-4111-8111-111111111111",
		"codex:22222222-2222-4222-8222-222222222222",
		"codex:33333333-3333-4333-8333-333333333333",
		"opencode:ses_a0000000000000000000000001",
		"opencode:ses_b0000000000000000000000002",
		"opencode:ses_c0000000000000000000000003",
	}
	if len(sessions) != len(want) {
		t.Fatalf("len=%d, want %d (%+v)", len(sessions), len(want), sessions)
	}
	for i, w := range want {
		got := sessions[i].Kind + ":" + sessions[i].ID
		if got != w {
			t.Fatalf("sessions[%d] = %q, want %q (all=%+v)", i, got, w, sessions)
		}
	}
}
