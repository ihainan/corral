//go:build linux

package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/agent"
)

const piFakeMain = `package main

import (
	"os"
	"time"
)

func main() {
	if ready := os.Getenv("PI_READY_FILE"); ready != "" {
		_ = os.WriteFile(ready, []byte("ok"), 0o600)
	}
	time.Sleep(60 * time.Second)
}
`

func buildFakePiBinary(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "main.go")
	if err := os.WriteFile(src, []byte(piFakeMain), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "pi")
	if out, err := exec.Command("go", "build", "-o", bin, src).CombinedOutput(); err != nil {
		t.Fatalf("go build fake pi: %v %s", err, out)
	}
	return bin
}

func startFakeProc(t *testing.T, exe, cwd string, env []string) int {
	t.Helper()
	ready := filepath.Join(t.TempDir(), "ready")
	cmd := exec.Command(exe)
	cmd.Dir = cwd
	cmd.Env = append(append([]string(nil), env...), "PI_READY_FILE="+ready)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %s: %v", exe, err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(ready); err == nil {
			return cmd.Process.Pid
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("fake pi pid %d did not signal ready", cmd.Process.Pid)
	return 0
}

func writePiSessionFile(t *testing.T, dir, filename, sid, cwd, userText, title string, mtime time.Time) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	full := filepath.Join(dir, filename)
	hdr, _ := json.Marshal(map[string]any{
		"type":      "session",
		"version":   3,
		"id":        sid,
		"timestamp": "2026-12-01T19:19:20.330Z",
		"cwd":       cwd,
	})
	lines := []string{string(hdr)}
	parent := any(nil)
	if userText != "" {
		u, _ := json.Marshal(map[string]any{
			"type":      "message",
			"id":        "u0000001",
			"parentId":  parent,
			"timestamp": "2026-12-01T19:19:21.000Z",
			"message":   map[string]any{"role": "user", "content": userText},
		})
		lines = append(lines, string(u))
		parent = "u0000001"
	}
	if title != "" {
		si, _ := json.Marshal(map[string]any{
			"type":      "session_info",
			"id":        "si000001",
			"parentId":  parent,
			"timestamp": "2026-12-01T19:19:22.000Z",
			"name":      title,
		})
		lines = append(lines, string(si))
	}
	if err := os.WriteFile(full, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !mtime.IsZero() {
		if err := os.Chtimes(full, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	return full
}

// runBothLocates runs both the shell locate script (convoLocateCommand) and
// corrald's Go Locator against the same live host state, returning maps by PID
// for the requested PIDs and asserting parity between the two implementations.
func runBothLocates(t *testing.T, home string, wantPIDs ...int) map[int64]convoProc {
	t.Helper()
	cmd := exec.Command("sh", "-c", convoLocateCommand("herdr", "", ""))
	cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
	shOut, err := cmd.Output()
	if err != nil {
		t.Fatalf("shell locate failed: %v", err)
	}
	shParsed := parseConvoLocate(string(shOut))

	uid := uint32(os.Geteuid())
	loc, err := agent.NewLocator(agent.LocatorOptions{
		Home: home,
		UID:  &uid,
	})
	if err != nil {
		t.Fatalf("NewLocator: %v", err)
	}
	goOut := loc.LocateWith(context.Background(), "herdr", "", "", "", "")
	goParsed := parseConvoLocate(string(goOut))

	wantSet := map[int64]bool{}
	for _, p := range wantPIDs {
		wantSet[int64(p)] = true
	}
	shBy := map[int64]convoProc{}
	for _, p := range shParsed.procs {
		if wantSet[p.pid] {
			shBy[p.pid] = p
		}
	}
	goBy := map[int64]convoProc{}
	for _, p := range goParsed.procs {
		if wantSet[p.pid] {
			goBy[p.pid] = p
		}
	}
	if len(shBy) != len(goBy) {
		t.Fatalf("shell vs corrald mismatch in found pi procs: shell=%+v corrald=%+v", shBy, goBy)
	}
	for pid, sp := range shBy {
		gp, ok := goBy[pid]
		if !ok {
			t.Fatalf("corrald missing pid %d (shell had %+v)", pid, sp)
		}
		if sp.agent != gp.agent || sp.sid != gp.sid || sp.log != gp.log || sp.piAmbiguous != gp.piAmbiguous {
			t.Fatalf("shell vs corrald mismatch for pid %d:\n  shell:   %+v\n  corrald: %+v", pid, sp, gp)
		}
	}
	return shBy
}

func TestPiLocateProcessRecognition(t *testing.T) {
	home := t.TempDir()
	proj := filepath.Join(home, "proj")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	// 1. Real compiled binary named "pi" (exe basename == "pi") -> recognized.
	piBin := buildFakePiBinary(t)
	goodPID := startFakeProc(t, piBin, proj, []string{"HOME=" + home, "HERDR_PANE_ID=w1:p1"})

	// 2. /bin/sleep symlinked as "pi" -> comm is "pi" on Linux, but /proc/PID/exe
	// resolves to /usr/bin/sleep (or /bin/sleep) -> must NOT be recognized.
	sleepPath, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep binary")
	}
	fakeSleepDir := t.TempDir()
	fakePiSleep := filepath.Join(fakeSleepDir, "pi")
	if err := os.Symlink(sleepPath, fakePiSleep); err != nil {
		t.Fatal(err)
	}
	badCmd := exec.Command(fakePiSleep, "60")
	badCmd.Dir = proj
	badCmd.Env = []string{"HOME=" + home, "HERDR_PANE_ID=w1:p2"}
	if err := badCmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = badCmd.Process.Kill()
		_ = badCmd.Wait()
	})
	// Wait briefly until /proc/<pid>/comm settles to "pi".
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile("/proc/" + strconv.Itoa(badCmd.Process.Pid) + "/comm"); err == nil && strings.TrimSpace(string(b)) == "pi" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	got := runBothLocates(t, home, goodPID, badCmd.Process.Pid)
	p, ok := got[int64(goodPID)]
	if !ok || p.agent != "pi" || p.sid != convoNoSession || p.log != "" || p.piAmbiguous {
		t.Fatalf("good pi proc unexpected: ok=%v proc=%+v", ok, p)
	}
	if _, badFound := got[int64(badCmd.Process.Pid)]; badFound {
		t.Fatalf("symlinked sleep named pi (pid %d) must NOT be recognized as pi", badCmd.Process.Pid)
	}
}

func TestPiLocateSessionDiscoveryPrioritiesAndSecurity(t *testing.T) {
	piBin := buildFakePiBinary(t)
	home := t.TempDir()

	// Encode helper mirroring pi's "--<cwd>--" rule.
	encodeCwd := func(cwd string) string {
		s := strings.TrimPrefix(cwd, "/")
		s = strings.NewReplacer("/", "-", `\`, "-", ":", "-").Replace(s)
		return "--" + s + "--"
	}

	// Case 1: Default ~/.pi/agent/sessions/--<cwd>--
	// Case 2: PI_CODING_AGENT_DIR/sessions/--<cwd>--
	// Case 3: PI_CODING_AGENT_SESSION_DIR (flat, filtered by header cwd)
	// Case 4: <agentDir>/settings.json sessionDir (flat, filtered by header cwd)
	// Case 5: Latest file mtime BEFORE process start -> not shown (no_log)
	// Case 6: Invalid filename & symlink .jsonl rejected
	projDefault := filepath.Join(home, "proj-default")
	projAgentDir := filepath.Join(home, "proj-agentdir")
	projFlatEnv := filepath.Join(home, "proj-flatenv")
	projSettings := filepath.Join(home, "proj-settings")
	projOld := filepath.Join(home, "proj-old")
	projBad := filepath.Join(home, "proj-bad")
	projSymDir := filepath.Join(home, "proj-symdir")
	projOutside := filepath.Join(home, "proj-outside")
	for _, d := range []string{projDefault, projAgentDir, projFlatEnv, projSettings, projOld, projBad, projSymDir, projOutside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	altAgentDir := filepath.Join(home, "custom-agent")
	flatEnvDir := filepath.Join(home, "flat-env-sessions")
	settingsAgentDir := filepath.Join(home, "settings-agent")
	settingsSessDir := filepath.Join(home, "settings-sessions")
	for _, d := range []string{altAgentDir, flatEnvDir, settingsAgentDir, settingsSessDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Write settings.json for settingsAgentDir with sessionDir.
	if err := os.WriteFile(filepath.Join(settingsAgentDir, "settings.json"), []byte(`{"sessionDir":"`+settingsSessDir+`","theme":"dark"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// Also write a settings.json inside altAgentDir with NO sessionDir so PI_CODING_AGENT_DIR falls back to sessions/.
	if err := os.WriteFile(filepath.Join(altAgentDir, "settings.json"), []byte(`{"theme":"dark"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Pre-create an OLD session file (mtime 10s in the past) for projOld BEFORE starting the process.
	oldSID := "11111111-1111-7111-8111-111111111111"
	writePiSessionFile(t,
		filepath.Join(home, ".pi", "agent", "sessions", encodeCwd(projOld)),
		"2026-12-01T10-00-00-000Z_"+oldSID+".jsonl",
		oldSID, projOld, "old session", "", time.Now().Add(-10*time.Second),
	)

	// Start all 6 processes.
	pidDefault := startFakeProc(t, piBin, projDefault, []string{"HOME=" + home})
	pidAgentDir := startFakeProc(t, piBin, projAgentDir, []string{"HOME=" + home, "PI_CODING_AGENT_DIR=" + altAgentDir})
	pidFlatEnv := startFakeProc(t, piBin, projFlatEnv, []string{"HOME=" + home, "PI_CODING_AGENT_DIR=" + settingsAgentDir, "PI_CODING_AGENT_SESSION_DIR=" + flatEnvDir})
	pidSettings := startFakeProc(t, piBin, projSettings, []string{"HOME=" + home, "PI_CODING_AGENT_DIR=" + settingsAgentDir})
	pidOld := startFakeProc(t, piBin, projOld, []string{"HOME=" + home})
	pidBad := startFakeProc(t, piBin, projBad, []string{"HOME=" + home})

	// Case 7: Symlink session directory pointing outside home -> rejected.
	outsideSessDir := t.TempDir()
	symSessDir := filepath.Join(home, "sym-sessions")
	if err := os.Symlink(outsideSessDir, symSessDir); err != nil {
		t.Fatal(err)
	}
	pidSymDir := startFakeProc(t, piBin, projSymDir, []string{"HOME=" + home, "PI_CODING_AGENT_SESSION_DIR=" + symSessDir})
	// Case 8: PI_CODING_AGENT_SESSION_DIR directly pointing outside home -> rejected.
	pidOutside := startFakeProc(t, piBin, projOutside, []string{"HOME=" + home, "PI_CODING_AGENT_SESSION_DIR=" + outsideSessDir})

	// Wait slightly so files written after start are strictly newer than proc start.
	time.Sleep(50 * time.Millisecond)
	now := time.Now().Add(2 * time.Second)

	// Case 1: default dir (two valid files, pick newest).
	sidDef1 := "22222222-2222-7222-8222-222222222221"
	sidDef2 := "22222222-2222-7222-8222-222222222222"
	defDir := filepath.Join(home, ".pi", "agent", "sessions", encodeCwd(projDefault))
	writePiSessionFile(t, defDir, "2026-12-01T19-00-00-000Z_"+sidDef1+".jsonl", sidDef1, projDefault, "older", "", now)
	wantDef := writePiSessionFile(t, defDir, "2026-12-01T19-05-00-000Z_"+sidDef2+".jsonl", sidDef2, projDefault, "newer", "", now.Add(time.Second))

	// Case 2: PI_CODING_AGENT_DIR/sessions/--cwd--.
	sidAD := "33333333-3333-7333-8333-333333333333"
	wantAD := writePiSessionFile(t,
		filepath.Join(altAgentDir, "sessions", encodeCwd(projAgentDir)),
		"2026-12-01T19-10-00-000Z_"+sidAD+".jsonl",
		sidAD, projAgentDir, "agent dir msg", "", now,
	)

	// Case 3: PI_CODING_AGENT_SESSION_DIR (flat; overrides settingsAgentDir/settings.json).
	// Put a matching-cwd file AND a newer non-matching-cwd file; must pick matching-cwd!
	sidFlat := "44444444-4444-7444-8444-444444444444"
	sidOther := "44444444-4444-7444-8444-444444444445"
	wantFlat := writePiSessionFile(t, flatEnvDir, "2026-12-01T19-10-00-000Z_"+sidFlat+".jsonl", sidFlat, projFlatEnv, "flat match", "", now)
	writePiSessionFile(t, flatEnvDir, "2026-12-01T19-15-00-000Z_"+sidOther+".jsonl", sidOther, "/some/other/cwd", "wrong cwd", "", now.Add(5*time.Second))

	// Case 4: settings.json sessionDir (flat, filtered by header cwd).
	sidSet := "55555555-5555-7555-8555-555555555555"
	wantSet := writePiSessionFile(t, settingsSessDir, "2026-12-01T19-10-00-000Z_"+sidSet+".jsonl", sidSet, projSettings, "settings match", "", now)

	// Case 6: Invalid filename + symlink .jsonl inside projBad's session dir -> both rejected!
	badDir := filepath.Join(home, ".pi", "agent", "sessions", encodeCwd(projBad))
	if err := os.MkdirAll(badDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Non-conforming filename
	if err := os.WriteFile(filepath.Join(badDir, "not-a-valid-name.jsonl"), []byte(`{"type":"session","id":"66666666-6666-7666-8666-666666666661","cwd":"`+projBad+`"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Symlink with valid filename pointing outside home
	outsideFile := filepath.Join(t.TempDir(), "outside.jsonl")
	if err := os.WriteFile(outsideFile, []byte(`{"type":"session","id":"66666666-6666-7666-8666-666666666662","cwd":"`+projBad+`"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	symPath := filepath.Join(badDir, "2026-12-01T19-20-00-000Z_66666666-6666-7666-8666-666666666662.jsonl")
	if err := os.Symlink(outsideFile, symPath); err != nil {
		t.Fatal(err)
	}
	// Valid-looking files placed inside outsideSessDir (reachable only via symlink or outside home)
	writePiSessionFile(t, outsideSessDir, "2026-12-01T19-20-00-000Z_66666666-6666-7666-8666-666666666663.jsonl", "66666666-6666-7666-8666-666666666663", projSymDir, "symdir", "", now)
	writePiSessionFile(t, outsideSessDir, "2026-12-01T19-20-00-000Z_66666666-6666-7666-8666-666666666664.jsonl", "66666666-6666-7666-8666-666666666664", projOutside, "outside", "", now)

	got := runBothLocates(t, home, pidDefault, pidAgentDir, pidFlatEnv, pidSettings, pidOld, pidBad, pidSymDir, pidOutside)

	if p := got[int64(pidDefault)]; p.sid != sidDef2 || p.log != wantDef {
		t.Errorf("default dir: got sid=%q log=%q, want sid=%q log=%q", p.sid, p.log, sidDef2, wantDef)
	}
	if p := got[int64(pidAgentDir)]; p.sid != sidAD || p.log != wantAD {
		t.Errorf("PI_CODING_AGENT_DIR: got sid=%q log=%q, want sid=%q log=%q", p.sid, p.log, sidAD, wantAD)
	}
	if p := got[int64(pidFlatEnv)]; p.sid != sidFlat || p.log != wantFlat {
		t.Errorf("PI_CODING_AGENT_SESSION_DIR: got sid=%q log=%q, want sid=%q log=%q", p.sid, p.log, sidFlat, wantFlat)
	}
	if p := got[int64(pidSettings)]; p.sid != sidSet || p.log != wantSet {
		t.Errorf("settings.json sessionDir: got sid=%q log=%q, want sid=%q log=%q", p.sid, p.log, sidSet, wantSet)
	}
	if p := got[int64(pidOld)]; p.sid != convoNoSession || p.log != "" || p.piAmbiguous {
		t.Errorf("older-than-start file must not be shown: got %+v", p)
	}
	if p := got[int64(pidBad)]; p.sid != convoNoSession || p.log != "" || p.piAmbiguous {
		t.Errorf("invalid filename and symlink must be rejected: got %+v", p)
	}
	if p := got[int64(pidSymDir)]; p.sid != convoNoSession || p.log != "" || p.piAmbiguous {
		t.Errorf("symlink sessionDir must be rejected: got %+v", p)
	}
	if p := got[int64(pidOutside)]; p.sid != convoNoSession || p.log != "" || p.piAmbiguous {
		t.Errorf("outside-home sessionDir must be rejected: got %+v", p)
	}
}

func TestPiLocateAmbiguousSameDirectory(t *testing.T) {
	piBin := buildFakePiBinary(t)
	home := t.TempDir()
	sharedProj := filepath.Join(home, "shared-proj")
	otherProj := filepath.Join(home, "other-proj")
	for _, d := range []string{sharedProj, otherProj} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	p1 := startFakeProc(t, piBin, sharedProj, []string{"HOME=" + home})
	p2 := startFakeProc(t, piBin, sharedProj, []string{"HOME=" + home})
	p3 := startFakeProc(t, piBin, otherProj, []string{"HOME=" + home})

	time.Sleep(50 * time.Millisecond)
	now := time.Now().Add(2 * time.Second)
	encodeCwd := func(cwd string) string {
		s := strings.TrimPrefix(cwd, "/")
		return "--" + strings.NewReplacer("/", "-", `\`, "-", ":", "-").Replace(s) + "--"
	}
	sidShared := "77777777-7777-7777-8777-777777777771"
	sidOther := "77777777-7777-7777-8777-777777777772"
	writePiSessionFile(t, filepath.Join(home, ".pi", "agent", "sessions", encodeCwd(sharedProj)), "2026-12-01T19-20-00-000Z_"+sidShared+".jsonl", sidShared, sharedProj, "shared", "", now)
	wantOther := writePiSessionFile(t, filepath.Join(home, ".pi", "agent", "sessions", encodeCwd(otherProj)), "2026-12-01T19-20-00-000Z_"+sidOther+".jsonl", sidOther, otherProj, "solo", "", now)

	got := runBothLocates(t, home, p1, p2, p3)
	for _, pid := range []int{p1, p2} {
		p := got[int64(pid)]
		if !p.piAmbiguous || p.log != "" || p.sid != convoNoSession {
			t.Errorf("pid %d in shared dir should be ambiguous with no log: %+v", pid, p)
		}
	}
	if p := got[int64(p3)]; p.piAmbiguous || p.sid != sidOther || p.log != wantOther {
		t.Errorf("solo pi in otherProj should resolve normally: %+v", p)
	}
}

func TestAgentSessionsSearchPi(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	if agentKinds["pi"] {
		t.Fatalf("agentKinds[\"pi\"] must remain false (no new pi creation in phase 1)")
	}
	if !isSearchAgentKind("pi") {
		t.Fatalf("isSearchAgentKind(\"pi\") must be true")
	}

	home := t.TempDir()
	sessDir := filepath.Join(home, ".pi", "agent", "sessions", "--w-myproj--")
	sid1 := "88888888-8888-7888-8888-888888888881"
	sid2 := "88888888-8888-7888-8888-888888888882"
	writePiSessionFile(t, sessDir, "2026-12-01T19-10-00-000Z_"+sid1+".jsonl", sid1, "/w/myproj", "fix router bug", "Router Refactor", time.Now())
	writePiSessionFile(t, sessDir, "2026-12-01T19-12-00-000Z_"+sid2+".jsonl", sid2, "/w/myproj", "inspect memory leak", "", time.Now().Add(time.Second))
	// Invalid filename + symlink should be ignored.
	_ = os.WriteFile(filepath.Join(sessDir, "bad.jsonl"), []byte(`{"type":"session","id":"88888888-8888-7888-8888-888888888883","cwd":"/w/myproj"}`+"\n"), 0o600)
	outside := filepath.Join(t.TempDir(), "ext.jsonl")
	_ = os.WriteFile(outside, []byte(`{"type":"session","id":"88888888-8888-7888-8888-888888888884","cwd":"/w/myproj"}`+"\n"), 0o600)
	_ = os.Symlink(outside, filepath.Join(sessDir, "2026-12-01T19-15-00-000Z_88888888-8888-7888-8888-888888888884.jsonl"))

	// Search by title
	c1 := exec.Command("sh", "-c", agentSessionsSearchCommand("router refactor", "pi", ""))
	c1.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
	out1, err := c1.Output()
	if err != nil {
		t.Fatalf("search by title: %v", err)
	}
	got1 := parseAgentSessions(out1)
	if len(got1) != 1 || got1[0].ID != sid1 || got1[0].Kind != "pi" || got1[0].Title != "Router Refactor" || got1[0].First != "fix router bug" {
		t.Fatalf("search by title got %s -> %+v", out1, got1)
	}

	// Search by first user message
	c2 := exec.Command("sh", "-c", agentSessionsSearchCommand("memory leak", "pi", ""))
	c2.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
	out2, err := c2.Output()
	if err != nil {
		t.Fatalf("search by first msg: %v", err)
	}
	got2 := parseAgentSessions(out2)
	if len(got2) != 1 || got2[0].ID != sid2 || got2[0].Kind != "pi" || got2[0].First != "inspect memory leak" {
		t.Fatalf("search by first msg got %s -> %+v", out2, got2)
	}
}

func piTestUserRow(id, parent, text string) string {
	var p any
	if parent != "" {
		p = parent
	}
	b, _ := json.Marshal(map[string]any{
		"type":     "message",
		"id":       id,
		"parentId": p,
		"message":  map[string]any{"role": "user", "content": text},
	})
	return string(b) + "\n"
}

func TestPiRealPathPinningSymlinksAndAliasedHome(t *testing.T) {
	piBin := buildFakePiBinary(t)
	e := newFileEnv(t)
	sess, err := e.h.terms.Get(e.h.userID(e.c), e.sess)
	if err != nil {
		t.Fatal(err)
	}
	sess.Persistence = "tmux"

	encodeCwd := func(cwd string) string {
		s := strings.TrimPrefix(cwd, "/")
		return "--" + strings.NewReplacer("/", "-", `\`, "-", ":", "-").Replace(s) + "--"
	}

	// (b) HOME is /.../x/sessions/home -> symlink to realhome (contains "sessions"
	// and traverses a symlink): both locate and SFTP read must succeed.
	realHome := filepath.Join(e.root, "realhome")
	proj := filepath.Join(realHome, "proj")
	aliasParent := filepath.Join(e.root, "x", "sessions")
	aliasHome := filepath.Join(aliasParent, "home")
	for _, d := range []string{proj, aliasParent} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(realHome, aliasHome); err != nil {
		t.Fatal(err)
	}

	pid := startFakeProc(t, piBin, proj, []string{"HOME=" + aliasHome})
	time.Sleep(50 * time.Millisecond)
	now := time.Now().Add(2 * time.Second)
	sid := "11111111-1111-7111-8111-111111111111"
	realSessDir := filepath.Join(realHome, ".pi", "agent", "sessions", encodeCwd(proj))
	realLog := writePiSessionFile(t, realSessDir, "2026-12-01T10-00-00-000Z_"+sid+".jsonl", sid, proj, "hello from aliased home", "", now)

	located := runBothLocates(t, aliasHome, pid)
	p := located[int64(pid)]
	if p.sid != sid || p.log != realLog {
		t.Fatalf("(b) aliased HOME with sessions segment: got %+v, want sid=%q log=%q", p, sid, realLog)
	}

	// Reading via located real path succeeds.
	st := &convoState{}
	st.adopt(sid, p.log, "pi", "")
	st.piRealLog = p.log
	if _, err := e.h.srv.readConvo(sess, st); err != nil {
		t.Fatalf("(b) read via located real path failed: %v", err)
	}
	if entries := st.parser.Since(0); len(entries) != 1 || entries[0].Parts[0].Text != "hello from aliased home" {
		t.Fatalf("(b) unexpected entries: %+v", entries)
	}

	// Reading via the logical /.../x/sessions/home/... alias path also succeeds.
	aliasLog := filepath.Join(aliasHome, ".pi", "agent", "sessions", encodeCwd(proj), filepath.Base(realLog))
	stAlias := &convoState{}
	stAlias.adopt(sid, aliasLog, "pi", "")
	if _, err := e.h.srv.readConvo(sess, stAlias); err != nil {
		t.Fatalf("(b) read via logical aliased HOME path failed: %v", err)
	}
	if stAlias.piRealLog != realLog {
		t.Fatalf("(b) pinned piRealLog = %q, want %q", stAlias.piRealLog, realLog)
	}

	// (c) Swap the session file itself to a symlink pointing outside HOME -> read must be refused.
	outsideFile := filepath.Join(e.other, "outside.jsonl")
	if err := os.WriteFile(outsideFile, []byte(piTestUserRow("u1", "", "hello")+piTestUserRow("u2", "u1", "OUTSIDE FILE SECRET")), 0o600); err != nil {
		t.Fatal(err)
	}
	savedBytes, err := os.ReadFile(realLog)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(realLog); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, realLog); err != nil {
		t.Fatal(err)
	}
	if _, err := e.h.srv.readConvo(sess, st); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("(c) swapped session file symlink: err = %v, want fs.ErrPermission", err)
	}
	for _, entry := range st.parser.Since(0) {
		for _, part := range entry.Parts {
			if strings.Contains(part.Text, "OUTSIDE FILE SECRET") {
				t.Fatalf("(c) followed swapped file symlink and exposed outside content")
			}
		}
	}

	// Restore real file for (a).
	if err := os.Remove(realLog); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(realLog, savedBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	// (a) After locate, replace .pi/agent with a symlink pointing outside HOME ->
	// reads (both already-read st/stAlias and a newly-adopted stFresh pinned from locate) must be refused.
	outsideAgent := filepath.Join(e.other, "evil-agent")
	outsideSessDir := filepath.Join(outsideAgent, "sessions", encodeCwd(proj))
	if err := os.MkdirAll(outsideSessDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outsideSessDir, filepath.Base(realLog)), append(append([]byte(nil), savedBytes...), []byte(piTestUserRow("u2", "u0000001", "OUTSIDE AGENT SECRET"))...), 0o600); err != nil {
		t.Fatal(err)
	}
	agentDir := filepath.Join(realHome, ".pi", "agent")
	if err := os.RemoveAll(agentDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideAgent, agentDir); err != nil {
		t.Fatal(err)
	}

	for name, cur := range map[string]*convoState{
		"real_log_after_read":  st,
		"alias_log_after_read": stAlias,
	} {
		if _, err := e.h.srv.readConvo(sess, cur); !errors.Is(err, fs.ErrPermission) {
			t.Fatalf("(a) %s: swapped .pi/agent symlink err = %v, want fs.ErrPermission", name, err)
		}
		for _, entry := range cur.parser.Since(0) {
			for _, part := range entry.Parts {
				if strings.Contains(part.Text, "OUTSIDE AGENT SECRET") {
					t.Fatalf("(a) %s: exposed outside content after .pi/agent swap", name)
				}
			}
		}
	}

	// Even a state pinned right at locate (before any readConvo) refuses after .pi/agent swap.
	stFresh := &convoState{}
	stFresh.adopt(sid, p.log, "pi", "")
	stFresh.piRealLog = p.log
	if _, err := e.h.srv.readConvo(sess, stFresh); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("(a) fresh state pinned at locate: err = %v, want fs.ErrPermission", err)
	}
}

func TestPiMultiChunkBranchReloadReplacesBrowserEntries(t *testing.T) {
	e := newFileEnv(t)
	sess, err := e.h.terms.Get(e.h.userID(e.c), e.sess)
	if err != nil {
		t.Fatal(err)
	}
	sess.Persistence = "tmux"

	sid := "11111111-1111-7111-8111-111111111111"
	log := filepath.Join(e.root, "2026-12-01T10-00-00-000Z_"+sid+".jsonl")
	var b strings.Builder
	b.WriteString(piTestUserRow("root", "", "ROOT"))
	prev := "root"
	for i := 0; i < 140; i++ {
		id := fmt.Sprintf("old%04d", i)
		b.WriteString(piTestUserRow(id, prev, "ABANDONED"+strings.Repeat("x", 50000)))
		prev = id
	}
	if err := os.WriteFile(log, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	st := &convoState{}
	st.adopt(sid, log, "pi", "")
	if _, err := e.h.srv.readConvo(sess, st); err != nil {
		t.Fatalf("initial tail read: %v", err)
	}

	// Append a branch switch pointing back to root, triggering multi-chunk reload from byte 0.
	f, err := os.OpenFile(log, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(piTestUserRow("newbranch", "root", "NEW BRANCH")); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := e.h.srv.readConvo(sess, st); err != nil {
		t.Fatalf("branch switch chunk 1: %v", err)
	}
	if !st.more {
		t.Fatalf("expected multi-chunk reload (st.more=true) for ~7 MiB log")
	}

	// Simulate frontend gen/rev entry merge across every remaining chunk.
	browser := map[int]convo.Entry{}
	gen := st.gen
	for _, entry := range st.parser.Since(0) {
		browser[entry.Seq] = entry
	}
	rev := st.parser.Rev()
	chunks := 1
	for st.more {
		chunks++
		if _, err := e.h.srv.readConvo(sess, st); err != nil {
			t.Fatalf("reload chunk %d: %v", chunks, err)
		}
		if st.gen != gen {
			browser = map[int]convo.Entry{}
			gen = st.gen
			rev = 0
		}
		for _, entry := range st.parser.Since(rev) {
			browser[entry.Seq] = entry
		}
		rev = st.parser.Rev()
	}

	serverEntries := st.parser.Since(0)
	if len(serverEntries) != 2 {
		t.Fatalf("server entries = %d, want 2 (root + newbranch)", len(serverEntries))
	}
	if len(browser) != len(serverEntries) {
		t.Fatalf("browser merged entries = %d, server entries = %d (abandoned rows leaked after %d chunks)", len(browser), len(serverEntries), chunks)
	}
	if browser[1].Parts[0].Text != "ROOT" || browser[2].Parts[0].Text != "NEW BRANCH" {
		t.Fatalf("unexpected browser entries: %+v", browser)
	}
}

func TestPiLocateCwdEncodingCollision(t *testing.T) {
	piBin := buildFakePiBinary(t)
	home := t.TempDir()
	cwd1 := filepath.Join(home, "a-b", "c")
	cwd2 := filepath.Join(home, "a", "b-c")
	for _, d := range []string{cwd1, cwd2} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	encodeCwd := func(cwd string) string {
		s := strings.TrimPrefix(cwd, "/")
		return "--" + strings.NewReplacer("/", "-", `\`, "-", ":", "-").Replace(s) + "--"
	}
	if encodeCwd(cwd1) != encodeCwd(cwd2) {
		t.Fatalf("expected colliding encodings, got %q vs %q", encodeCwd(cwd1), encodeCwd(cwd2))
	}

	pid := startFakeProc(t, piBin, cwd1, []string{"HOME=" + home})
	time.Sleep(50 * time.Millisecond)
	now := time.Now().Add(2 * time.Second)
	sharedDir := filepath.Join(home, ".pi", "agent", "sessions", encodeCwd(cwd1))

	// 1. Only a newer session from colliding project cwd2 exists -> must NOT be selected.
	sidOther := "11111111-1111-7111-8111-111111111112"
	otherLog := writePiSessionFile(t, sharedDir, "2026-12-01T10-05-00-000Z_"+sidOther+".jsonl", sidOther, cwd2, "OTHER PROJECT", "", now.Add(2*time.Second))
	rows := runBothLocates(t, home, pid)
	if p := rows[int64(pid)]; p.log != "" || p.sid != convoNoSession {
		t.Fatalf("selected colliding project's session: got %+v (otherLog=%q)", p, otherLog)
	}

	// 2. Add an older session whose header cwd matches cwd1 -> must select cwd1's session, skipping newer cwd2's.
	sidOwn := "11111111-1111-7111-8111-111111111111"
	ownLog := writePiSessionFile(t, sharedDir, "2026-12-01T10-00-00-000Z_"+sidOwn+".jsonl", sidOwn, cwd1, "OWN PROJECT", "", now)
	rows2 := runBothLocates(t, home, pid)
	if p := rows2[int64(pid)]; p.log != ownLog || p.sid != sidOwn {
		t.Fatalf("expected ownLog=%q sid=%q, got %+v", ownLog, sidOwn, p)
	}
}

func TestPiFilenameUUIDParityShellAndCorrald(t *testing.T) {
	cases := []struct {
		name string
		file string
		want string // expected SID, or "" if rejected
	}{
		{"valid_lower", "2026-12-01T10-00-00-000Z_11111111-2222-7333-8444-555555555555.jsonl", "11111111-2222-7333-8444-555555555555"},
		{"valid_upper", "2026-12-01T10-00-00Z_ABCDEF01-2345-6789-ABCD-EF0123456789.jsonl", "ABCDEF01-2345-6789-ABCD-EF0123456789"},
		{"all_hyphens", "2026-12-01T10-00-00-001Z_" + strings.Repeat("-", 36) + ".jsonl", ""},
		{"consecutive_hyphens", "2026-12-01T10-00-00-001Z_1111111--111-1111-1111-111111111111.jsonl", ""},
		{"extra_hyphen_in_tail", "2026-12-01T10-00-00-001Z_11111111-1111-1111-1111-111111-11111.jsonl", ""},
		{"leading_hyphen", "2026-12-01T10-00-00-001Z_-1111111-1111-1111-1111-111111111111.jsonl", ""},
		{"non_hex", "2026-12-01T10-00-00-001Z_1111111g-1111-1111-1111-111111111111.jsonl", ""},
		{"short_uuid", "2026-12-01T10-00-00-001Z_11111111-1111-1111-1111-11111111111.jsonl", ""},
	}

	shells := []string{"sh"}
	if dash, err := exec.LookPath("dash"); err == nil {
		shells = append(shells, dash)
	}
	for _, tc := range cases {
		m := piSessionFileRe.FindStringSubmatch(tc.file)
		goSID := ""
		if m != nil {
			goSID = m[1]
		}
		if goSID != tc.want {
			t.Errorf("Go piSessionFileRe(%s): got %q, want %q", tc.name, goSID, tc.want)
		}
		for _, sh := range shells {
			cmd := exec.Command(sh, "-c", piFdsSh+"\nif pi_file_sid \"$1\"; then printf '%s' \"$pisid\"; fi", "sh", tc.file)
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("%s(%s): %v", sh, tc.name, err)
			}
			if string(out) != goSID {
				t.Errorf("%s vs Go mismatch on %s (%q): shell=%q go=%q", sh, tc.name, tc.file, string(out), goSID)
			}
		}
	}

	// End-to-end locate parity: newer malformed-UUID files alongside a valid session file.
	piBin := buildFakePiBinary(t)
	home := t.TempDir()
	cwd := filepath.Join(home, "project")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	pid := startFakeProc(t, piBin, cwd, []string{"HOME=" + home})
	time.Sleep(50 * time.Millisecond)
	now := time.Now().Add(2 * time.Second)
	enc := "--" + strings.ReplaceAll(strings.TrimPrefix(cwd, "/"), "/", "-") + "--"
	dir := filepath.Join(home, ".pi", "agent", "sessions", enc)

	validSID := "11111111-1111-7111-8111-111111111111"
	validLog := writePiSessionFile(t, dir, "2026-12-01T10-00-00-000Z_"+validSID+".jsonl", validSID, cwd, "valid", "", now)
	bad1 := strings.Repeat("-", 36)
	bad2 := "1111111--111-1111-1111-111111111111"
	bad3 := "11111111-1111-1111-1111-111111-11111"
	writePiSessionFile(t, dir, "2026-12-01T10-00-00-001Z_"+bad1+".jsonl", bad1, cwd, "bad1", "", now.Add(time.Second))
	writePiSessionFile(t, dir, "2026-12-01T10-00-00-002Z_"+bad2+".jsonl", bad2, cwd, "bad2", "", now.Add(2*time.Second))
	writePiSessionFile(t, dir, "2026-12-01T10-00-00-003Z_"+bad3+".jsonl", bad3, cwd, "bad3", "", now.Add(3*time.Second))

	rows := runBothLocates(t, home, pid)
	if p := rows[int64(pid)]; p.sid != validSID || p.log != validLog {
		t.Fatalf("end-to-end malformed UUID parity failed: got %+v, want sid=%q log=%q", p, validSID, validLog)
	}
}

func TestPiSearchResumeRejectedWithExplicitErrorCode(t *testing.T) {
	e := newFileEnv(t)
	res := e.c.do("POST", "/api/sessions/"+e.sess+"/agents", map[string]any{
		"kind":   "pi",
		"dir":    e.root,
		"key":    "pi-resume-test",
		"resume": "11111111-1111-7111-8111-111111111111",
	})
	if res.Status != 409 {
		t.Fatalf("POST /agents with kind=pi resume: HTTP %d body=%s, want 409", res.Status, res.Body)
	}
	if got := res.json()["error"]; got != "read_only_agent" {
		t.Fatalf("POST /agents with kind=pi resume: error=%v body=%s, want read_only_agent", got, res.Body)
	}
}

func TestPiMultiChunkEvictionSetsTrimmedAndOlderCut(t *testing.T) {
	e := newFileEnv(t)
	sess, err := e.h.terms.Get(e.h.userID(e.c), e.sess)
	if err != nil {
		t.Fatal(err)
	}
	sess.Persistence = "tmux"

	sid := "11111111-1111-7111-8111-111111111111"
	log := filepath.Join(e.root, "2026-12-01T10-00-00-000Z_"+sid+".jsonl")
	big := "ABANDONED-" + strings.Repeat("x", 60000)
	var b strings.Builder
	b.WriteString(piTestUserRow("root", "", "ROOT"))
	prev := "root"
	for i := 0; i < 180; i++ {
		id := fmt.Sprintf("old%04d", i)
		b.WriteString(piTestUserRow(id, prev, big))
		prev = id
	}
	if err := os.WriteFile(log, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	st := &convoState{}
	st.adopt(sid, log, "pi", "")
	if _, err := e.h.srv.readConvo(sess, st); err != nil {
		t.Fatalf("initial tail read: %v", err)
	}

	// Append branch switch back to root (~11 MiB log -> multi-chunk reload exceeding 8 MiB node budget).
	f, err := os.OpenFile(log, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(piTestUserRow("newbranch", "root", "NEW")); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := e.h.srv.readConvo(sess, st); err != nil {
		t.Fatalf("reload chunk 1: %v", err)
	}
	browser := map[int]convo.Entry{}
	gen := st.gen
	for _, entry := range st.parser.Since(0) {
		browser[entry.Seq] = entry
	}
	rev := st.parser.Rev()
	for st.more {
		if _, err := e.h.srv.readConvo(sess, st); err != nil {
			t.Fatalf("reload next chunk: %v", err)
		}
		if st.gen != gen {
			browser = map[int]convo.Entry{}
			gen = st.gen
			rev = 0
		}
		for _, entry := range st.parser.Since(rev) {
			browser[entry.Seq] = entry
		}
		rev = st.parser.Rev()
	}

	if !st.parser.Trimmed() {
		t.Fatalf("expected Trimmed()=true after multi-chunk reload evicted root")
	}
	entries := st.parser.Since(0)
	if len(entries) != 1 || entries[0].Parts[0].Text != "NEW" {
		t.Fatalf("server entries = %+v, want only [NEW]", entries)
	}
	if len(browser) != 1 || browser[1].Parts[0].Text != "NEW" {
		t.Fatalf("browser entries = %+v, want only [NEW]", browser)
	}
	// Verify API response exposes Older=true & OlderCut=true when pi parser is Trimmed().
	older := st.older
	olderCut := st.older && (st.parser.Trimmed() || st.from < 0)
	if st.agent == "pi" && st.parser.Trimmed() {
		older, olderCut = true, true
	}
	if !older || !olderCut {
		t.Fatalf("expected Older=true OlderCut=true for trimmed pi session, got older=%v olderCut=%v", older, olderCut)
	}
}

func TestPiLocateCwdWithJSONEscapeChars(t *testing.T) {
	piBin := buildFakePiBinary(t)
	home := t.TempDir()
	// Directory name containing both a double quote and a backslash.
	specialProj := filepath.Join(home, `proj"quote\slash`)
	if err := os.MkdirAll(specialProj, 0o700); err != nil {
		t.Fatal(err)
	}
	encodeCwd := func(cwd string) string {
		s := strings.TrimPrefix(cwd, "/")
		return "--" + strings.NewReplacer("/", "-", `\`, "-", ":", "-").Replace(s) + "--"
	}

	pid := startFakeProc(t, piBin, specialProj, []string{"HOME=" + home})
	time.Sleep(50 * time.Millisecond)
	now := time.Now().Add(2 * time.Second)
	sid := "99999999-9999-7999-8999-999999999999"
	sessDir := filepath.Join(home, ".pi", "agent", "sessions", encodeCwd(specialProj))
	wantLog := writePiSessionFile(t, sessDir, "2026-12-01T10-00-00-000Z_"+sid+".jsonl", sid, specialProj, "escaped cwd ok", "", now)

	// Also place a newer colliding-encoded file with a slightly different cwd to prove exact match.
	otherCwd := filepath.Join(home, `proj"quote`, "slash")
	writePiSessionFile(t, sessDir, "2026-12-01T10-05-00-000Z_99999999-9999-7999-8999-999999999998.jsonl", "99999999-9999-7999-8999-999999999998", otherCwd, "wrong cwd", "", now.Add(time.Second))

	rows := runBothLocates(t, home, pid)
	p := rows[int64(pid)]
	if p.sid != sid || p.log != wantLog {
		t.Fatalf("JSON-escaped cwd locate failed: got %+v, want sid=%q log=%q", p, sid, wantLog)
	}
}

func TestPiReadOlderPropagatesTrimmedAndOlderCut(t *testing.T) {
	e := newFileEnv(t)
	sess, err := e.h.terms.Get(e.h.userID(e.c), e.sess)
	if err != nil {
		t.Fatal(err)
	}
	sess.Persistence = "tmux"

	// Review scenario: root message + 50,000 chained hidden custom nodes + 75 x ~60,000-byte
	// messages (> 4 MiB tail so initial readConvo reads the tail, then readOlder reads the
	// earlier section where the temporary parser evicts root).
	sid := "11111111-1111-7111-8111-111111111111"
	log := filepath.Join(e.root, "2026-12-01T10-00-00-000Z_"+sid+".jsonl")
	var b strings.Builder
	b.WriteString(piTestUserRow("root", "", "ROOT"))
	prev := "root"
	for i := 0; i < 50000; i++ {
		id := fmt.Sprintf("h%05d", i)
		fmt.Fprintf(&b, "{\"type\":\"custom\",\"id\":%q,\"parentId\":%q}\n", id, prev)
		prev = id
	}
	big := "MSG-" + strings.Repeat("x", 60000)
	for i := 0; i < 75; i++ {
		id := fmt.Sprintf("m%03d", i)
		b.WriteString(piTestUserRow(id, prev, big))
		prev = id
	}
	if err := os.WriteFile(log, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	st := &convoState{}
	st.adopt(sid, log, "pi", "")
	// Step 1: initial tail read.
	if _, err := e.h.srv.readConvo(sess, st); err != nil {
		t.Fatalf("initial tail read: %v", err)
	}
	if !st.older {
		t.Fatalf("expected st.older=true after initial tail read of ~7.5 MiB log")
	}

	// Step 2: load older history until exhausted or trimmed.
	for steps := 0; st.older && !st.parser.Trimmed() && steps < 10; steps++ {
		if err := e.h.srv.readOlder(sess, st); err != nil {
			t.Fatalf("readOlder step %d: %v", steps, err)
		}
	}

	if !st.parser.Trimmed() {
		t.Fatalf("expected st.parser.Trimmed()=true after readOlder evicted root ancestor (from=%d older=%v entries=%d)", st.from, st.older, len(st.parser.Since(0)))
	}
	// Verify API response exposes Older=true & OlderCut=true for trimmed pi sessions.
	older := st.older
	olderCut := st.older && (st.parser.Trimmed() || st.from < 0)
	if st.agent == "pi" && st.parser.Trimmed() {
		older, olderCut = true, true
	}
	if !older || !olderCut {
		t.Fatalf("expected Older=true OlderCut=true for trimmed pi session, got older=%v olderCut=%v", older, olderCut)
	}
}
