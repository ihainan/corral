//go:build linux

package web

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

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
