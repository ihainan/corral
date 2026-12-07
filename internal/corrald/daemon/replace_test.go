//go:build linux

package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestInstallReplaceDowngradesSymlinkAndPersistsColdStart verifies the real CLI
// install/serve flow when replacing a higher-release corrald (e.g. from another
// gateway's test build) with a lower-release version:
//  1. Normal install (no --replace) preserves the higher-release symlink.
//  2. `install --replace` switches the shared symlink to the lower release,
//     keeps install.json and README.txt consistent with the symlink, preserves
//     previously installed version dirs in install.json Files, and records
//     kind="replace" in ops/<op>.json.
//  3. Cold-starting via the shared symlink launches the replaced lower release,
//     and continues to do so after restart even if the old higher-release
//     directory is removed.
func shortTestHome(t *testing.T, mid string) string {
	t.Helper()
	if h := t.TempDir(); len(filepath.Join(h, ".local", "state", "corral", "corrald", mid, "corrald.sock")) <= MaxSocketPath {
		return h
	}
	base := os.TempDir()
	for i := 0; i < 64; i++ {
		cand := filepath.Join(base, "r"+RandomHex(2))
		if err := os.Mkdir(cand, 0o700); err == nil {
			t.Cleanup(func() { _ = os.RemoveAll(cand) })
			return cand
		}
	}
	return t.TempDir()
}

func TestInstallReplaceDowngradesSymlinkAndPersistsColdStart(t *testing.T) {
	bins := getTestBinaries(t)
	const mid = "112233aabbcc"
	home := shortTestHome(t, mid)
	env := []string{"CORRALD_TEST_MACHINE_ID=" + mid}

	libDir := filepath.Join(home, ".local", "lib", "corral")
	installedBin := filepath.Join(libDir, "corrald")
	readmePath := filepath.Join(libDir, "README.txt")
	stateDir := filepath.Join(home, ".local", "state", "corral", "corrald", mid)
	installJSON := filepath.Join(stateDir, "install.json")
	metaJSON := filepath.Join(stateDir, "meta.json")

	t.Cleanup(func() {
		_, _ = runCLI(t, installedBin, home, env, "uninstall")
	})

	// 1. Install the higher-release binary (v2: 0.2.0, release 200).
	stageV2 := stageBinary(t, home, mid, "aaaa111100000001", bins.v2)
	if out, code := runCLI(t, filepath.Join(stageV2, "corrald"), home, env,
		"install", "--stage", stageV2, "--op", "aaaa111100000001", "--gateway", "gw.test", "--by", "alice"); code != 0 {
		t.Fatalf("install v2 failed (code=%d): %s", code, out)
	}
	linkTarget, err := os.Readlink(installedBin)
	if err != nil {
		t.Fatalf("readlink after v2 install: %v", err)
	}
	if linkTarget != "corrald-0.2.0-200/corrald" {
		t.Fatalf("symlink after v2 install = %q, want corrald-0.2.0-200/corrald", linkTarget)
	}

	// Start v2 and verify it is running release 200.
	if out, code := runCLI(t, installedBin, home, env, "serve", "--gateway", "gw.test"); code != 0 || parseKV(out)["result"] != "ok" {
		t.Fatalf("serve v2 failed (code=%d): %s", code, out)
	}
	if out, code := runCLI(t, installedBin, home, env, "status"); code != 0 || parseKV(out)["release"] != "200" {
		t.Fatalf("expected running v2 (release 200), got code=%d:\n%s", code, out)
	}

	// 2. Normal install (without --replace) of lower-release v1 (0.1.0, release 100)
	// must NOT downgrade the shared symlink or README.txt.
	stageV1Normal := stageBinary(t, home, mid, "aaaa111100000002", bins.v1)
	if out, code := runCLI(t, filepath.Join(stageV1Normal, "corrald"), home, env,
		"install", "--stage", stageV1Normal, "--op", "aaaa111100000002", "--gateway", "gw.prod", "--by", "bob"); code != 0 {
		t.Fatalf("normal install v1 failed (code=%d): %s", code, out)
	}
	linkTarget, err = os.Readlink(installedBin)
	if err != nil {
		t.Fatalf("readlink after normal v1 install: %v", err)
	}
	if linkTarget != "corrald-0.2.0-200/corrald" {
		t.Fatalf("normal install must not downgrade symlink: got %q, want corrald-0.2.0-200/corrald", linkTarget)
	}
	readmeBefore, err := os.ReadFile(readmePath)
	if err != nil {
		t.Fatalf("read README.txt before replace: %v", err)
	}
	if !strings.Contains(string(readmeBefore), "Version:    0.2.0 (release 200)") {
		t.Fatalf("expected README.txt to still describe v2 before replace, got:\n%s", readmeBefore)
	}

	// 3. Stop v2, then install v1 WITH --replace.
	if out, code := runCLI(t, installedBin, home, env, "stop"); code != 0 {
		t.Fatalf("stop v2 failed (code=%d): %s", code, out)
	}

	const replaceOp = "bbbb222200000003"
	stageV1Replace := stageBinary(t, home, mid, replaceOp, bins.v1)
	out, code := runCLI(t, filepath.Join(stageV1Replace, "corrald"), home, env,
		"install", "--stage", stageV1Replace, "--op", replaceOp, "--gateway", "gw.prod", "--by", "bob", "--replace")
	if code != 0 {
		t.Fatalf("install --replace v1 failed (code=%d): %s", code, out)
	}
	kv := parseKV(out)
	if kv["result"] != "ok" || kv["version"] != "0.1.0" || kv["release"] != "100" {
		t.Fatalf("unexpected replace install output:\n%s", out)
	}

	// Shared symlink MUST now point to v1 (release 100).
	linkTarget, err = os.Readlink(installedBin)
	if err != nil {
		t.Fatalf("readlink after replace: %v", err)
	}
	if linkTarget != "corrald-0.1.0-100/corrald" {
		t.Fatalf("symlink after replace = %q, want corrald-0.1.0-100/corrald", linkTarget)
	}

	// install.json MUST match the replaced version/release and preserve both version dirs in Files.
	rec, err := ReadInstallRecord(installJSON)
	if err != nil {
		t.Fatalf("read install.json: %v", err)
	}
	if rec.Version != "0.1.0" || rec.Release != 100 || rec.Gateway != "gw.prod" || rec.EnabledBy != "bob" {
		t.Fatalf("install.json mismatch: %+v", rec)
	}
	v1Dir := filepath.Join(libDir, "corrald-0.1.0-100")
	v2Dir := filepath.Join(libDir, "corrald-0.2.0-200")
	hasV1, hasV2 := false, false
	for _, f := range rec.Files {
		if f == v1Dir {
			hasV1 = true
		}
		if f == v2Dir {
			hasV2 = true
		}
	}
	if !hasV1 || !hasV2 {
		t.Fatalf("install.json Files should retain both v1 (%v) and v2 (%v), got %v", hasV1, hasV2, rec.Files)
	}

	// README.txt MUST match the replaced version/release.
	readmeAfter, err := os.ReadFile(readmePath)
	if err != nil {
		t.Fatalf("read README.txt after replace: %v", err)
	}
	if !strings.Contains(string(readmeAfter), "版本：0.1.0（release 100）") ||
		!strings.Contains(string(readmeAfter), "Version:    0.1.0 (release 100)") ||
		!strings.Contains(string(readmeAfter), "gw.prod") {
		t.Fatalf("README.txt not updated to replaced version:\n%s", readmeAfter)
	}
	if strings.Contains(string(readmeAfter), "Version:    0.2.0 (release 200)") {
		t.Fatalf("README.txt still mentions old v2 version:\n%s", readmeAfter)
	}

	// ops/<op>.json MUST record kind="replace" and result="ok".
	opRaw, err := os.ReadFile(filepath.Join(stateDir, "ops", replaceOp+".json"))
	if err != nil {
		t.Fatalf("read op record: %v", err)
	}
	var opRec OpRecordFile
	if err := json.Unmarshal(opRaw, &opRec); err != nil {
		t.Fatalf("unmarshal op record: %v", err)
	}
	if opRec.Kind != "replace" || opRec.Version != "0.1.0" || opRec.Release != 100 || opRec.Result != "ok" {
		t.Fatalf("unexpected op record: %+v", opRec)
	}

	// 4. Cold start via the shared symlink MUST start v1 (release 100).
	if out, code := runCLI(t, installedBin, home, env, "serve", "--gateway", "gw.prod"); code != 0 || parseKV(out)["result"] != "ok" {
		t.Fatalf("cold start after replace failed (code=%d): %s", code, out)
	}
	statusOut, statusCode := runCLI(t, installedBin, home, env, "status")
	if statusCode != 0 {
		t.Fatalf("status after cold start failed (code=%d): %s", statusCode, statusOut)
	}
	stKV := parseKV(statusOut)
	if stKV["version"] != "0.1.0" || stKV["release"] != "100" {
		t.Fatalf("cold start launched wrong version: %s", statusOut)
	}
	meta, err := ReadMetaRecord(metaJSON)
	if err != nil {
		t.Fatalf("read meta.json: %v", err)
	}
	if meta.Version != "0.1.0" || meta.Release != 100 {
		t.Fatalf("meta.json mismatch after cold start: %+v", meta)
	}

	// 5. Simulate restart after deleting the old v2 directory: symlink must not
	// be dangling and another cold start MUST still bring up v1 (release 100).
	if out, code := runCLI(t, installedBin, home, env, "stop"); code != 0 {
		t.Fatalf("stop v1 failed (code=%d): %s", code, out)
	}
	if err := os.RemoveAll(v2Dir); err != nil {
		t.Fatalf("remove old v2 dir: %v", err)
	}
	if out, code := runCLI(t, installedBin, home, env, "serve", "--gateway", "gw.prod"); code != 0 || parseKV(out)["result"] != "ok" {
		t.Fatalf("second cold start after removing old v2 dir failed (code=%d): %s", code, out)
	}
	statusOut, statusCode = runCLI(t, installedBin, home, env, "status")
	if statusCode != 0 || parseKV(statusOut)["version"] != "0.1.0" || parseKV(statusOut)["release"] != "100" {
		t.Fatalf("second cold start launched wrong version (code=%d):\n%s", statusCode, statusOut)
	}
}

func TestInstallReplaceRejectsIncompatibleFlags(t *testing.T) {
	bins := getTestBinaries(t)
	home := t.TempDir()
	const mid = "112233ccddee"
	env := []string{"CORRALD_TEST_MACHINE_ID=" + mid}

	stage := stageBinary(t, home, mid, "cccc333300000001", bins.v1)
	out, code := runCLI(t, filepath.Join(stage, "corrald"), home, env,
		"install", "--stage", stage, "--op", "cccc333300000001", "--gateway", "gw.prod", "--by", "bob", "--replace", "--upgrade")
	if code != 2 || parseKV(out)["error"] != "invalid_args" {
		t.Fatalf("expected invalid_args for --replace --upgrade, got code=%d:\n%s", code, out)
	}

	out, code = runCLI(t, filepath.Join(stage, "corrald"), home, env,
		"install", "--stage", stage, "--op", "cccc333300000001", "--gateway", "gw.prod", "--replace", "--for-uninstall-recovery")
	if code != 2 || parseKV(out)["error"] != "invalid_args" {
		t.Fatalf("expected invalid_args for --replace --for-uninstall-recovery, got code=%d:\n%s", code, out)
	}
}
