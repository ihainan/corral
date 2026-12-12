package web

import (
	"os"
	"os/exec"
	"path/filepath"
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
