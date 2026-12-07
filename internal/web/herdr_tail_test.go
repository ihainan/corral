package web

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ihainan/corral/internal/convo"
)

// writeAltScreenHerdr puts a herdr on PATH that answers like the real one for
// a full-screen program: "--source recent" prints nothing and exits 0 (the
// alternate screen has no scrollback), "--source visible" prints screen.
func writeAltScreenHerdr(t *testing.T, recent, screen string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "recent.txt"), []byte(recent), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "visible.txt"), []byte(screen), 0o600); err != nil {
		t.Fatal(err)
	}
	sh := "#!/bin/sh\nd=" + dir + "\nprintf '%s\\n' \"$*\" >>\"$d/asked\"\ncase \"$*\" in\n*'--source recent'*) cat \"$d/recent.txt\";;\n*'--source visible'*) cat \"$d/visible.txt\";;\n*) exit 2;;\nesac\n"
	if err := os.WriteFile(filepath.Join(dir, "herdr"), []byte(sh), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func runWithHerdr(t *testing.T, dir, script string) string {
	t.Helper()
	cmd := exec.Command("sh", "-c", "sock=/nonexistent; "+script)
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "HOME="+dir) // (the scripts put $HOME/.local/bin first)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("script: %v", err)
	}
	return string(out)
}

func TestHerdrTailShReadsVisibleWhenRecentIsBlank(t *testing.T) {
	screen := "the screen\n"
	for _, tc := range []struct{ name, recent, want string }{
		{"nothing", "", screen},
		{"blank lines", "\n \n", screen},
		{"colour resets only", "\x1b[0m\n", screen},
		{"scrollback tail", "tail line\n", "tail line\n"},
	} {
		for _, ansi := range []bool{false, true} {
			dir := writeAltScreenHerdr(t, tc.recent, screen)
			if got := runWithHerdr(t, dir, herdrTailSh(`"w1:p1"`, ansi)); got != tc.want {
				t.Fatalf("%s (ansi %v): got %q want %q", tc.name, ansi, got, tc.want)
			}
			asked, _ := os.ReadFile(filepath.Join(dir, "asked"))
			if ansi && !strings.Contains(string(asked), "--format ansi") {
				t.Fatalf("%s: ansi not asked: %s", tc.name, asked)
			}
		}
	}
}

// TestDevinSendScreenOnAlternateScreen: a real Devin CLI 3000.16 screen, idle
// with its placeholder, behind a herdr whose "recent" is blank. The send gate's
// screen command must still see an idle, empty box (12-07: every message to
// a new Devin conversation was refused as "its input is not seen").
func TestDevinSendScreenOnAlternateScreen(t *testing.T) {
	screen, err := os.ReadFile("testdata/devin-idle-3000.16.ansi")
	if err != nil {
		t.Fatal(err)
	}
	dir := writeAltScreenHerdr(t, "", string(screen))
	script := devinColorScreenCommandWithTmux("herdr", "w1:p1", "/nonexistent", tmuxTargetID{})
	cmd := exec.Command("sh", "-c", script)
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "HOME="+dir) // (the scripts put $HOME/.local/bin first)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if err := devinIdleInput(string(out)); err != nil {
		t.Fatalf("idle Devin seen as %v", err)
	}
	plain := panelSGR.ReplaceAllString(string(out), "")
	if _, ok := convo.DevinBoxDigest([]byte(plain)); !ok {
		t.Fatal("Devin's input box not found")
	}
	// The plain screen command too.
	script = devinScreenCommandWithTmux("herdr", "w1:p1", "/nonexistent", tmuxTargetID{})
	cmd = exec.Command("sh", "-c", script)
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "HOME="+dir) // (the scripts put $HOME/.local/bin first)
	if out, err = cmd.Output(); err != nil || !strings.Contains(string(out), "Ask Devin") {
		t.Fatalf("plain screen: %v %q", err, out)
	}
}
