package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/testutil"
)

func makeFakeHerdrDist(t *testing.T, scriptBody string, platforms ...string) *herdr.Dist {
	t.Helper()
	dir := t.TempDir()
	if len(platforms) == 0 {
		platforms = []string{"linux-amd64", "linux-arm64", "darwin-amd64", "darwin-arm64"}
	}
	for _, plat := range platforms {
		pdir := filepath.Join(dir, plat)
		if err := os.MkdirAll(pdir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pdir, "herdr"), []byte(scriptBody), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "version.json"), []byte(`{"version":"0.9.5"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	dist, err := herdr.LoadDist(dir)
	if err != nil {
		t.Fatalf("LoadDist: %v", err)
	}
	return dist
}

const fakeHerdrOKScript = `#!/bin/sh
if [ "$1" = "--version" ] || [ "$1" = "version" ]; then
  echo "herdr 0.9.5"
  exit 0
fi
if [ "$1" = "session" ] && [ "$2" = "list" ]; then
  echo '{"sessions":[]}'
  exit 0
fi
exit 0
`

func dialHerdrTestSSH(t *testing.T, srv *testutil.SSHServer) *ssh.Client {
	t.Helper()
	cfg := &ssh.ClientConfig{
		User:            "alice",
		Auth:            []ssh.AuthMethod{ssh.Password("alice-pass")},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	}
	c, err := ssh.Dial("tcp", srv.Addr.String(), cfg)
	if err != nil {
		t.Fatalf("ssh.Dial: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// 1. Platform selection: linux amd64/arm64, unknown arch, macOS (present & absent), unreadable arch/OS.
func TestHerdrDistPlatformSelection(t *testing.T) {
	fullDist := makeFakeHerdrDist(t, fakeHerdrOKScript, "linux-amd64", "linux-arm64", "darwin-amd64", "darwin-arm64")
	linuxOnlyDist := makeFakeHerdrDist(t, fakeHerdrOKScript, "linux-amd64", "linux-arm64")

	cases := []struct {
		name     string
		dist     *herdr.Dist
		rawOS    string
		rawMach  string
		wantOS   string
		wantArch string
		wantCode string
	}{
		{"linux amd64", fullDist, "Linux", "x86_64", "linux", "amd64", ""},
		{"linux arm64", fullDist, "Linux", "aarch64", "linux", "arm64", ""},
		{"macos arm64 bundled", fullDist, "Darwin", "arm64", "darwin", "arm64", ""},
		{"macos amd64 bundled", fullDist, "Darwin", "x86_64", "darwin", "amd64", ""},
		{"macos unsupported when linux-only", linuxOnlyDist, "Darwin", "arm64", "", "", herdr.ErrCodeUnsupportedPlatform},
		{"unknown arch riscv64", fullDist, "Linux", "riscv64", "", "", herdr.ErrCodeUnsupportedPlatform},
		{"unknown os freebsd", fullDist, "FreeBSD", "amd64", "", "", herdr.ErrCodeUnsupportedPlatform},
		{"unreadable empty arch", fullDist, "Linux", "", "", "", herdr.ErrCodeUnknownPlatform},
		{"unreadable empty os", fullDist, "", "x86_64", "", "", herdr.ErrCodeUnknownPlatform},
		{"unreadable both empty", fullDist, "", "", "", "", herdr.ErrCodeUnknownPlatform},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bin, ierr := tc.dist.Select(tc.rawOS, tc.rawMach)
			if tc.wantCode != "" {
				if ierr == nil {
					t.Fatalf("expected error %q, got binary %+v", tc.wantCode, bin)
				}
				if ierr.Code != tc.wantCode {
					t.Fatalf("error code = %q, want %q (detail=%q)", ierr.Code, tc.wantCode, ierr.Detail)
				}
				return
			}
			if ierr != nil {
				t.Fatalf("unexpected error: %v", ierr)
			}
			if bin.OS != tc.wantOS || bin.Arch != tc.wantArch {
				t.Fatalf("selected %s/%s, want %s/%s", bin.OS, bin.Arch, tc.wantOS, tc.wantArch)
			}
		})
	}
}

// 2. Upload & atomic placement:
//   - mid-upload disconnect/failure leaves no partial file and no temp residue
//   - existing non-Corral binary is never overwritten unless Replace=true
//   - Corral-managed binary can be upgraded automatically
//   - version verification failure rejects and cleans up temp file
func TestHerdrInstallUploadSafetyAndPolicies(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses local POSIX sh execution")
	}

	t.Run("mid-upload failure leaves no half file or temp file", func(t *testing.T) {
		home := t.TempDir()
		srv := testutil.StartSSHServer(t, "alice", "alice-pass", home)
		srv.HandleExec(testutil.ShellExec(home, func(string) bool { return true }))
		c := dialHerdrTestSSH(t, srv)
		dist := makeFakeHerdrDist(t, fakeHerdrOKScript)

		_, ierr := herdr.Install(context.Background(), c, dist, herdr.InstallOptions{
			TestHookAfterWrite: func(sc *sftp.Client, tmpPath string) error {
				return errors.New("simulated connection drop mid-upload")
			},
		})
		if ierr == nil {
			t.Fatal("expected install failure on simulated mid-upload drop")
		}
		// Neither ~/.local/bin/herdr nor any .herdr.tmp.* file may remain.
		if _, err := os.Stat(filepath.Join(home, ".local", "bin", "herdr")); !os.IsNotExist(err) {
			t.Fatalf("expected no ~/.local/bin/herdr after failed upload, err=%v", err)
		}
		entries, _ := os.ReadDir(filepath.Join(home, ".local", "bin"))
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".herdr.tmp.") {
				t.Fatalf("leftover temp file after failed upload: %s", e.Name())
			}
		}
	})

	t.Run("existing non-Corral herdr is not overwritten unless Replace=true", func(t *testing.T) {
		home := t.TempDir()
		binDir := filepath.Join(home, ".local", "bin")
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			t.Fatal(err)
		}
		userScript := "#!/bin/sh\necho 'herdr 0.9.4'\n"
		finalPath := filepath.Join(binDir, "herdr")
		if err := os.WriteFile(finalPath, []byte(userScript), 0o755); err != nil {
			t.Fatal(err)
		}

		srv := testutil.StartSSHServer(t, "alice", "alice-pass", home)
		srv.HandleExec(testutil.ShellExec(home, func(string) bool { return true }))
		c := dialHerdrTestSSH(t, srv)
		dist := makeFakeHerdrDist(t, fakeHerdrOKScript)

		// Default (Replace: false) must refuse and keep user's file intact.
		_, ierr := herdr.Install(context.Background(), c, dist, herdr.InstallOptions{Replace: false})
		if ierr == nil || ierr.Code != herdr.ErrCodeExistingBinary || !ierr.CanReplace {
			t.Fatalf("want existing_binary with can_replace=true, got %+v", ierr)
		}
		if ierr.ExistingVersion != "0.9.4" {
			t.Fatalf("existing_version = %q, want 0.9.4", ierr.ExistingVersion)
		}
		raw, _ := os.ReadFile(finalPath)
		if string(raw) != userScript {
			t.Fatalf("user binary was modified without Replace=true!")
		}

		// With Replace: true, it replaces atomically and writes Corral metadata.
		res, ierr := herdr.Install(context.Background(), c, dist, herdr.InstallOptions{Replace: true})
		if ierr != nil {
			t.Fatalf("Install(Replace=true) failed: %+v", ierr)
		}
		if res.InstalledVersion != "0.9.5" || !res.Replaced {
			t.Fatalf("unexpected result: %+v", res)
		}
		raw, _ = os.ReadFile(finalPath)
		if string(raw) != fakeHerdrOKScript {
			t.Fatalf("expected replaced script content")
		}

		// Subsequent Corral install succeeds WITHOUT Replace=true because it is now Corral-managed.
		res2, ierr2 := herdr.Install(context.Background(), c, dist, herdr.InstallOptions{Replace: false})
		if ierr2 != nil {
			t.Fatalf("re-install over Corral-managed binary should succeed, got %+v", ierr2)
		}
		if res2.InstalledVersion != "0.9.5" {
			t.Fatalf("unexpected re-install result: %+v", res2)
		}
	})

	t.Run("version check failure reports error, cleans temp, preserves existing file", func(t *testing.T) {
		home := t.TempDir()
		srv := testutil.StartSSHServer(t, "alice", "alice-pass", home)
		srv.HandleExec(testutil.ShellExec(home, func(string) bool { return true }))
		c := dialHerdrTestSSH(t, srv)

		// Bundled binary outputs an unsupported old version (< 0.9.5).
		oldDist := makeFakeHerdrDist(t, "#!/bin/sh\necho 'herdr 0.9.1'\n")
		_, ierr := herdr.Install(context.Background(), c, oldDist, herdr.InstallOptions{})
		if ierr == nil || ierr.Code != herdr.ErrCodeVersionCheckFailed {
			t.Fatalf("want version_check_failed for old version, got %+v", ierr)
		}
		if _, err := os.Stat(filepath.Join(home, ".local", "bin", "herdr")); !os.IsNotExist(err) {
			t.Fatalf("broken binary should not have been placed at ~/.local/bin/herdr")
		}
		entries, _ := os.ReadDir(filepath.Join(home, ".local", "bin"))
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".herdr.tmp.") {
				t.Fatalf("leftover temp file after version check failure: %s", e.Name())
			}
		}

		// Bundled binary exits non-zero.
		brokenDist := makeFakeHerdrDist(t, "#!/bin/sh\necho 'exec format error' >&2\nexit 126\n")
		_, ierr = herdr.Install(context.Background(), c, brokenDist, herdr.InstallOptions{})
		if ierr == nil || ierr.Code != herdr.ErrCodeVersionCheckFailed {
			t.Fatalf("want version_check_failed for failing binary, got %+v", ierr)
		}
		entries, _ = os.ReadDir(filepath.Join(home, ".local", "bin"))
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".herdr.tmp.") {
				t.Fatalf("leftover temp file after exec failure: %s", e.Name())
			}
		}
	})
}

func waitHerdrInstallDone(t *testing.T, c *client, hostID int64) map[string]any {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	path := fmt.Sprintf("/api/hosts/%d/install-herdr", hostID)
	for time.Now().Before(deadline) {
		r := c.do("GET", path, nil)
		mustStatus(t, r, http.StatusOK, "poll install-herdr")
		j := r.json()
		st, _ := j["state"].(string)
		if st == herdrInstallSucceeded || st == herdrInstallFailed {
			return j
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("timed out waiting for herdr install to finish")
	return nil
}

func makeCleanSysPath(t *testing.T) string {
	t.Helper()
	sys := filepath.Join(t.TempDir(), "sys")
	if err := os.MkdirAll(sys, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, bin := range []string{"sh", "uname", "id", "mkdir", "chmod", "mv", "ln", "rm", "head", "find"} {
		if p, err := exec.LookPath(bin); err == nil {
			_ = os.Symlink(p, filepath.Join(sys, bin))
		}
	}
	return sys
}

// 3. HTTP API end-to-end:
//   - non-owner rejected (404 per Corral ownership isolation)
//   - concurrent install on same host rejected (409 install_in_progress)
//   - install refreshes host capability cache & experience_level, and OpenPicker sees herdr
//   - ask-password host requires temporary password, never persists or audits it
//   - audit log records start & completion without leaking password
func TestHerdrInstallAPIAndRefreshAndConcurrency(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses local POSIX sh execution")
	}

	h := newHarness(t)
	h.srv.SetHerdrDist(makeFakeHerdrDist(t, fakeHerdrOKScript))
	admin := h.admin()
	alice := h.member(admin, "alice")
	bob := h.member(admin, "bob")

	home := t.TempDir()
	srv := h.sshServer(home)
	// Clean PATH without host tmux/herdr so probe sees only what Corral installs in ~/.local/bin.
	cleanPath := makeCleanSysPath(t)
	srv.HandleExec(testutil.ShellExec(home, func(string) bool { return true }, "PATH="+cleanPath))

	// Create saved-password host for Alice.
	r := alice.do("POST", "/api/hosts", map[string]any{
		"name": "install-box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
	})
	mustStatus(t, r, http.StatusCreated, "create host")
	hostID := int64(r.json()["id"].(float64))

	// Pre-seed capabilities as missing both tmux & herdr -> experience_level="basic".
	aliceID := int64(alice.do("GET", "/api/me", nil).json()["id"].(float64))
	if err := h.store.SaveHostCapabilities(context.Background(), aliceID, hostID, &store.HostCapabilities{
		Tmux: store.CapMissing, Herdr: store.CapMissing, OS: "Linux", Arch: "amd64", CheckedAt: 1700000000,
	}); err != nil {
		t.Fatal(err)
	}
	r = alice.do("GET", fmt.Sprintf("/api/hosts/%d", hostID), nil)
	mustStatus(t, r, http.StatusOK, "get host before install")
	if r.json()["experience_level"] != LevelBasic {
		t.Fatalf("before install: experience_level=%v, want basic", r.json()["experience_level"])
	}

	// Non-owner (Bob) is rejected (404 per Corral's ownedHost policy).
	r = bob.do("POST", fmt.Sprintf("/api/hosts/%d/install-herdr", hostID), nil)
	if r.Status != http.StatusNotFound {
		t.Fatalf("bob POST install-herdr: status=%d, want 404: %s", r.Status, r.Body)
	}
	r = bob.do("GET", fmt.Sprintf("/api/hosts/%d/install-herdr", hostID), nil)
	if r.Status != http.StatusNotFound {
		t.Fatalf("bob GET install-herdr: status=%d, want 404: %s", r.Status, r.Body)
	}

	// Start install via POST /api/hosts/{id}/install-herdr.
	r = alice.do("POST", fmt.Sprintf("/api/hosts/%d/install-herdr", hostID), map[string]any{})
	mustStatus(t, r, http.StatusAccepted, "start install-herdr")
	done := waitHerdrInstallDone(t, alice, hostID)
	if done["state"] != herdrInstallSucceeded {
		t.Fatalf("install did not succeed: %+v", done)
	}
	if done["installed_version"] != "0.9.5" {
		t.Fatalf("installed_version = %v, want 0.9.5", done["installed_version"])
	}

	// Capability cache & experience level refreshed immediately (basic -> standard).
	r = alice.do("GET", fmt.Sprintf("/api/hosts/%d", hostID), nil)
	mustStatus(t, r, http.StatusOK, "get host after install")
	hj := r.json()
	if hj["experience_level"] != LevelStandard {
		t.Fatalf("after install: experience_level=%v, want standard", hj["experience_level"])
	}
	caps := hj["capabilities"].(map[string]any)
	if caps["herdr"] != store.CapInstalled || caps["herdr_version"] != "0.9.5" {
		t.Fatalf("unexpected refreshed capabilities: %+v", caps)
	}

	// Opening host now shows herdr in OpenPicker choices!
	r = alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID, "cols": 80, "rows": 24, "open": nil})
	mustStatus(t, r, http.StatusOK, "open picker after herdr install")
	choose, ok := r.json()["choose"].(map[string]any)
	if !ok || choose["herdr"] != true {
		t.Fatalf("expected OpenPicker choose.herdr=true after install, got: %s", r.Body)
	}

	// Concurrency test: block SSH auth briefly so first install stays in-flight and second is rejected with 409.
	var gateOnce sync.Once
	inAuth := make(chan struct{})
	releaseAuth := make(chan struct{})
	srv.BeforeAuth(func() {
		gateOnce.Do(func() {
			close(inAuth)
			<-releaseAuth
		})
	})
	r1 := alice.do("POST", fmt.Sprintf("/api/hosts/%d/install-herdr", hostID), map[string]any{})
	mustStatus(t, r1, http.StatusAccepted, "first concurrent install")
	<-inAuth
	r2 := alice.do("POST", fmt.Sprintf("/api/hosts/%d/install-herdr", hostID), map[string]any{})
	if r2.Status != http.StatusConflict || r2.code() != "install_in_progress" {
		close(releaseAuth)
		t.Fatalf("second concurrent install: status=%d code=%q, want 409 install_in_progress", r2.Status, r2.code())
	}
	close(releaseAuth)
	done2 := waitHerdrInstallDone(t, alice, hostID)
	if done2["state"] != herdrInstallSucceeded {
		t.Fatalf("first concurrent install failed: %+v", done2)
	}

	// Ask-password host: missing password -> 409 password_required; with temp password -> succeeds and never stored/audited.
	const tempSecret = "alice-pass"
	homeAsk := t.TempDir()
	srvAsk := h.sshServer(homeAsk)
	srvAsk.HandleExec(testutil.ShellExec(homeAsk, func(string) bool { return true }, "PATH="+cleanPath))
	r = alice.do("POST", "/api/hosts", map[string]any{
		"name": "ask-box", "address": "127.0.0.1", "port": srvAsk.Addr.Port,
		"username": "alice", "auth": "ask",
	})
	mustStatus(t, r, http.StatusCreated, "create ask host")
	askHostID := int64(r.json()["id"].(float64))

	r = alice.do("POST", fmt.Sprintf("/api/hosts/%d/install-herdr", askHostID), map[string]any{})
	if r.Status != http.StatusConflict || r.code() != "password_required" {
		t.Fatalf("ask host without password: status=%d code=%q, want 409 password_required", r.Status, r.code())
	}

	r = alice.do("POST", fmt.Sprintf("/api/hosts/%d/install-herdr", askHostID), map[string]any{"password": tempSecret})
	mustStatus(t, r, http.StatusAccepted, "ask host with temp password")
	doneAsk := waitHerdrInstallDone(t, alice, askHostID)
	if doneAsk["state"] != herdrInstallSucceeded {
		t.Fatalf("ask host install failed: %+v", doneAsk)
	}
	// Verify password was NOT saved on the host.
	askHostRec, err := h.store.Host(context.Background(), aliceID, askHostID)
	if err != nil || askHostRec.Auth != store.AuthAsk || askHostRec.CredentialID != nil {
		t.Fatalf("ask host should not save credential: %+v err=%v", askHostRec, err)
	}

	// Verify audit logs recorded host.install_herdr and contain zero password leaks.
	auditResp := admin.do("GET", "/api/admin/audit", nil)
	mustStatus(t, auditResp, http.StatusOK, "list audit")
	auditBody := string(auditResp.Body)
	if !strings.Contains(auditBody, "host.install_herdr") {
		t.Fatalf("audit log missing host.install_herdr event: %s", auditBody)
	}
	if strings.Contains(auditBody, tempSecret) {
		t.Fatalf("audit log leaked temporary password!")
	}
	// Also verify GET /api/hosts/{id}/install-herdr response contains no password.
	stResp := alice.do("GET", fmt.Sprintf("/api/hosts/%d/install-herdr", askHostID), nil)
	if strings.Contains(string(stResp.Body), tempSecret) {
		t.Fatalf("status response leaked temporary password!")
	}
}

// 4. Build script verification: mismatched SHA-256 MUST fail scripts/fetch-herdr.sh
// and leave no output binary or temp file behind.
func TestFetchHerdrScriptRejectsBadSHA256(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	repoRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	scriptPath := filepath.Join(repoRoot, "scripts", "fetch-herdr.sh")
	rawScript, err := os.ReadFile(scriptPath)
	if err != nil {
		t.Fatalf("read fetch-herdr.sh: %v", err)
	}
	// Verify hardcoded version and 64-hex digests are present for all 4 platforms.
	scriptText := string(rawScript)
	if !strings.Contains(scriptText, `HERDR_VERSION="0.9.5"`) {
		t.Fatalf("fetch-herdr.sh missing pinned HERDR_VERSION=0.9.5")
	}
	for _, key := range []string{"SHA256_linux_amd64=", "SHA256_linux_arm64=", "SHA256_darwin_amd64=", "SHA256_darwin_arm64="} {
		if !strings.Contains(scriptText, key) {
			t.Fatalf("fetch-herdr.sh missing hardcoded digest %s", key)
		}
	}

	// Provide a tampered local asset over file:// and confirm script fails non-zero.
	mirrorDir := t.TempDir()
	outDir := t.TempDir()
	tampered := []byte("tampered-herdr-binary")
	if err := os.WriteFile(filepath.Join(mirrorDir, "herdr-linux-x86_64"), tampered, 0o644); err != nil {
		t.Fatal(err)
	}
	wantGot := sha256.Sum256(tampered)
	wantGotHex := hex.EncodeToString(wantGot[:])

	cmd := exec.Command("sh", scriptPath, "--out", outDir, "--platforms", "linux-amd64")
	cmd.Env = append(os.Environ(), "HERDR_BASE_URL=file://"+mirrorDir)
	out, runErr := cmd.CombinedOutput()
	if runErr == nil {
		t.Fatalf("expected fetch-herdr.sh to fail on sha256 mismatch, but it succeeded:\n%s", out)
	}
	if !strings.Contains(string(out), "sha256 mismatch") || !strings.Contains(string(out), wantGotHex) {
		t.Fatalf("expected sha256 mismatch message with got digest %s, got:\n%s", wantGotHex, out)
	}
	if _, err := os.Stat(filepath.Join(outDir, "linux-amd64", "herdr")); !os.IsNotExist(err) {
		t.Fatalf("tampered binary should not exist at output path")
	}
	entries, _ := os.ReadDir(filepath.Join(outDir, "linux-amd64"))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".herdr.download.") {
			t.Fatalf("leftover download temp file: %s", e.Name())
		}
	}
}

// Verify herdr version parsing and comparison helpers directly.
func TestHerdrVersionParsing(t *testing.T) {
	if got := herdr.ParseVersion("herdr 0.9.5"); got != "0.9.5" {
		t.Fatalf("ParseVersion = %q, want 0.9.5", got)
	}
	if got := herdr.ParseVersion("herdr v0.10.2 (abc1234)"); got != "0.10.2" {
		t.Fatalf("ParseVersion = %q, want 0.10.2", got)
	}
	if got := herdr.ParseVersion("garbage"); got != "" {
		t.Fatalf("ParseVersion(garbage) = %q, want empty", got)
	}
	if !herdr.VersionAtLeast("0.9.5", "0.9.5") || !herdr.VersionAtLeast("0.10.0", "0.9.5") || !herdr.VersionAtLeast("1.0.0", "0.9.5") {
		t.Fatalf("expected >= 0.9.5 to pass")
	}
	if herdr.VersionAtLeast("0.9.4", "0.9.5") || herdr.VersionAtLeast("0.8.9", "0.9.5") || herdr.VersionAtLeast("", "0.9.5") {
		t.Fatalf("expected < 0.9.5 or empty to fail")
	}
	// Verify distro parsing in hostCapsScript.
	const nonce = "abc123"
	caps := parseHostCapabilities(
		nonce+" os=Linux\n"+nonce+" machine=x86_64\n"+nonce+" distro=\"fedora\"\n"+nonce+" tmux=missing\n"+nonce+" herdr=missing\n",
		nonce, 1700000000,
	)
	if caps.Distro != "fedora" {
		t.Fatalf("parsed distro = %q, want fedora", caps.Distro)
	}
	// Avoid unused import warning for strconv.
	_ = strconv.Itoa(0)
}

// Regression (fix1 #1): hostile/arbitrary remote os, machine, and binary error
// output must never leak raw into audit logs or status detail; audit logs must
// contain only allowlisted os/arch tokens ("other" for unknown), and status
// fields are strictly printable ASCII <= 32 bytes with fixed detail text.
func TestHerdrInstallSanitizesRemoteOutputInAuditAndStatus(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses local POSIX sh execution")
	}

	h := newHarness(t)
	h.srv.SetHerdrDist(makeFakeHerdrDist(t, fakeHerdrOKScript))
	admin := h.admin()
	alice := h.member(admin, "alice")

	home := t.TempDir()
	srv := h.sshServer(home)
	const hostileOS = "EvilOS\x1b[31m<script>VERY_LONG_HOSTILE_OS_STRING_OVER_32"
	const hostileMach = "weird\x07arch_中文_VERY_LONG_HOSTILE_MACHINE_NAME_OVER_32"
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		if !strings.Contains(cmd, "uname -s") {
			return nil
		}
		parts := strings.Split(cmd, " ")
		nonce := strings.Trim(parts[len(parts)-1], "'")
		return func(ch ssh.Channel) {
			fmt.Fprintf(ch, "%s os=%s\n%s machine=%s\n%s home=%s\n%s uid=1000\n%s home_writable=1\n%s bin_state=missing\n",
				nonce, hostileOS, nonce, hostileMach, nonce, home, nonce, nonce, nonce)
			ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			ch.Close()
		}
	})

	r := alice.do("POST", "/api/hosts", map[string]any{
		"name": "evil-box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
	})
	mustStatus(t, r, http.StatusCreated, "create host")
	hostID := int64(r.json()["id"].(float64))

	r = alice.do("POST", fmt.Sprintf("/api/hosts/%d/install-herdr", hostID), map[string]any{})
	mustStatus(t, r, http.StatusAccepted, "start install")
	done := waitHerdrInstallDone(t, alice, hostID)
	if done["state"] != herdrInstallFailed || done["error"] != herdr.ErrCodeUnsupportedPlatform {
		t.Fatalf("want failed unsupported_platform, got %+v", done)
	}

	// Status os/arch/machine must strictly be allowlisted ("other" for unknown
	// values, never echoing raw remote strings); detail must be fixed gateway text.
	statusResp := alice.do("GET", fmt.Sprintf("/api/hosts/%d/install-herdr", hostID), nil)
	mustStatus(t, statusResp, http.StatusOK, "get sanitized failed status")
	for _, field := range []string{"os", "arch", "machine"} {
		val, _ := done[field].(string)
		if val != "other" {
			t.Fatalf("status.%s = %q, want %q", field, val, "other")
		}
	}
	if strings.Contains(string(statusResp.Body), "EvilOS") || strings.Contains(string(statusResp.Body), "weird") || strings.Contains(string(statusResp.Body), "script") {
		t.Fatalf("status response leaked raw remote string: %s", string(statusResp.Body))
	}
	if detail, _ := done["detail"].(string); detail != "no bundled herdr binary for this platform" {
		t.Fatalf("unexpected status detail (must be fixed text): %q", detail)
	}

	// Known allowlisted but unsupported platform (e.g. Linux + riscv64) keeps
	// its allowlisted values, while unknown values map to "other".
	if got := herdr.FriendlyOS("EvilOS"); got != "other" {
		t.Fatalf("FriendlyOS(EvilOS) = %q, want other", got)
	}
	if got := herdr.NormalizeArch("mips64el"); got != "other" {
		t.Fatalf("NormalizeArch(mips64el) = %q, want other", got)
	}
	if got := herdr.AllowlistedMachine("mips64el"); got != "other" {
		t.Fatalf("AllowlistedMachine(mips64el) = %q, want other", got)
	}
	if got := herdr.FriendlyOS("Linux"); got != "Linux" {
		t.Fatalf("FriendlyOS(Linux) = %q, want Linux", got)
	}
	if got := herdr.NormalizeArch("riscv64"); got != "riscv64" {
		t.Fatalf("NormalizeArch(riscv64) = %q, want riscv64", got)
	}
	if got := herdr.AllowlistedMachine("x86_64"); got != "x86_64" {
		t.Fatalf("AllowlistedMachine(x86_64) = %q, want x86_64", got)
	}

	// Audit log must ONLY contain allowlisted os="other" and arch="other" (zero hostile strings).
	auditResp := admin.do("GET", "/api/admin/audit", nil)
	mustStatus(t, auditResp, http.StatusOK, "list audit")
	auditBody := string(auditResp.Body)
	if strings.Contains(auditBody, "EvilOS") || strings.Contains(auditBody, "script") || strings.Contains(auditBody, "weird") {
		t.Fatalf("audit log leaked raw remote os/machine string: %s", auditBody)
	}
	if !strings.Contains(auditBody, `"os":"other"`) || !strings.Contains(auditBody, `"arch":"other"`) {
		t.Fatalf("audit log missing allowlisted other values: %s", auditBody)
	}

	// Verify failing remote binary stderr/stdout is never echoed into InstallError.Detail.
	home2 := t.TempDir()
	srv2 := testutil.StartSSHServer(t, "alice", "alice-pass", home2)
	srv2.HandleExec(testutil.ShellExec(home2, func(string) bool { return true }))
	c2 := dialHerdrTestSSH(t, srv2)
	hostileBinDist := makeFakeHerdrDist(t, "#!/bin/sh\necho 'HOSTILE_STDERR_PAYLOAD_12345' >&2\nexit 1\n")
	_, ierr := herdr.Install(context.Background(), c2, hostileBinDist, herdr.InstallOptions{})
	if ierr == nil || ierr.Code != herdr.ErrCodeVersionCheckFailed {
		t.Fatalf("want version_check_failed, got %+v", ierr)
	}
	if strings.Contains(ierr.Detail, "HOSTILE_STDERR_PAYLOAD") || ierr.Detail != "exec failed" {
		t.Fatalf("InstallError.Detail leaked remote output or wasn't fixed: %q", ierr.Detail)
	}
}

// Regression (fix1 #2): when ~/.local/bin/herdr is created AFTER probing and
// BEFORE placement in non-replace mode, atomic placement must NOT overwrite it,
// must return existing_binary, and must clean up the temporary file.
func TestHerdrInstallRaceDoesNotOverwriteConcurrentTarget(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses local POSIX sh execution")
	}
	home := t.TempDir()
	srv := testutil.StartSSHServer(t, "alice", "alice-pass", home)
	srv.HandleExec(testutil.ShellExec(home, func(string) bool { return true }))
	c := dialHerdrTestSSH(t, srv)
	dist := makeFakeHerdrDist(t, fakeHerdrOKScript)

	finalPath := filepath.Join(home, ".local", "bin", "herdr")
	const concurrentUserContent = "#!/bin/sh\necho 'user-custom-herdr 0.9.9'\n"

	_, ierr := herdr.Install(context.Background(), c, dist, herdr.InstallOptions{
		Replace: false,
		TestHookBeforePlace: func() error {
			return os.WriteFile(finalPath, []byte(concurrentUserContent), 0o755)
		},
	})
	if ierr == nil || ierr.Code != herdr.ErrCodeExistingBinary || !ierr.CanReplace {
		t.Fatalf("want existing_binary with can_replace=true, got %+v", ierr)
	}
	got, err := os.ReadFile(finalPath)
	if err != nil {
		t.Fatalf("read finalPath: %v", err)
	}
	if string(got) != concurrentUserContent {
		t.Fatalf("concurrently created target was overwritten! got %q", string(got))
	}
	entries, _ := os.ReadDir(filepath.Join(home, ".local", "bin"))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".herdr.tmp.") {
			t.Fatalf("leftover temp file after race rejection: %s", e.Name())
		}
	}
}

// Regression (fix1 #3): leftover .herdr.tmp.* regular files older than 10 min
// are pruned on the next install run, while fresh temp files, symlinks, and
// unrelated files are untouched.
func TestHerdrInstallPrunesStaleTempFiles(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses local POSIX sh execution")
	}
	home := t.TempDir()
	binDir := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}

	if herdr.StaleTempAgeMinutes != 9 {
		t.Fatalf("StaleTempAgeMinutes = %d, want 9", herdr.StaleTempAgeMinutes)
	}
	staleCmd := herdr.CleanStaleTempCommand("nonce123", binDir, herdr.StaleTempAgeMinutes)
	if !strings.Contains(staleCmd, `-mmin "+$M"`) || !strings.HasSuffix(staleCmd, " '9'") {
		t.Fatalf("CleanStaleTempCommand should pass +9 via -mmin \"+$M\" and arg '9', got: %s", staleCmd)
	}

	oldTime := time.Now().Add(-20 * time.Minute)
	borderlineOldTime := time.Now().Add(-10*time.Minute - 30*time.Second)
	freshTime := time.Now().Add(-1 * time.Minute)

	staleTmp := filepath.Join(binDir, ".herdr.tmp.stale111")
	borderlineTmp := filepath.Join(binDir, ".herdr.tmp.stale10m30s")
	freshTmp := filepath.Join(binDir, ".herdr.tmp.fresh222")
	unrelatedOld := filepath.Join(binDir, "other-tool")
	symlinkTarget := filepath.Join(home, "keep-me")
	staleSymlink := filepath.Join(binDir, ".herdr.tmp.link333")

	for _, f := range []struct {
		p string
		t time.Time
	}{
		{staleTmp, oldTime},
		{borderlineTmp, borderlineOldTime},
		{freshTmp, freshTime},
		{unrelatedOld, oldTime},
		{symlinkTarget, oldTime},
	} {
		if err := os.WriteFile(f.p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(f.p, f.t, f.t); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(symlinkTarget, staleSymlink); err != nil {
		t.Fatal(err)
	}

	srv := testutil.StartSSHServer(t, "alice", "alice-pass", home)
	srv.HandleExec(testutil.ShellExec(home, func(string) bool { return true }))
	c := dialHerdrTestSSH(t, srv)
	dist := makeFakeHerdrDist(t, fakeHerdrOKScript)

	res, ierr := herdr.Install(context.Background(), c, dist, herdr.InstallOptions{})
	if ierr != nil {
		t.Fatalf("Install failed: %+v", ierr)
	}
	if res.InstalledVersion != "0.9.5" {
		t.Fatalf("unexpected installed version: %+v", res)
	}

	if _, err := os.Stat(staleTmp); !os.IsNotExist(err) {
		t.Fatalf("stale temp file %s should have been deleted, err=%v", staleTmp, err)
	}
	if _, err := os.Stat(borderlineTmp); !os.IsNotExist(err) {
		t.Fatalf("10m30s temp file %s should have been deleted under +9, err=%v", borderlineTmp, err)
	}
	if _, err := os.Stat(freshTmp); err != nil {
		t.Fatalf("fresh temp file %s should NOT have been deleted: %v", freshTmp, err)
	}
	if _, err := os.Stat(unrelatedOld); err != nil {
		t.Fatalf("unrelated old file %s should NOT have been deleted: %v", unrelatedOld, err)
	}
	if _, err := os.Lstat(staleSymlink); err != nil {
		t.Fatalf("symlink %s should NOT have been deleted: %v", staleSymlink, err)
	}
}

// Regression (fix1 #5): after a successful install, if herdr is uninstalled on
// the host and capabilities are refreshed, GET /api/hosts/{id}/install-herdr
// resets from succeeded back to idle so the user can install again.
func TestHerdrInstallReinstallAfterUninstallAndRefresh(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses local POSIX sh execution")
	}

	h := newHarness(t)
	h.srv.SetHerdrDist(makeFakeHerdrDist(t, fakeHerdrOKScript))
	alice := h.member(h.admin(), "alice")

	home := t.TempDir()
	srv := h.sshServer(home)
	cleanPath := makeCleanSysPath(t)
	srv.HandleExec(testutil.ShellExec(home, func(string) bool { return true }, "PATH="+cleanPath))

	r := alice.do("POST", "/api/hosts", map[string]any{
		"name": "reinstall-box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
	})
	mustStatus(t, r, http.StatusCreated, "create host")
	hostID := int64(r.json()["id"].(float64))

	// 1. First install succeeds; GET reports succeeded.
	r = alice.do("POST", fmt.Sprintf("/api/hosts/%d/install-herdr", hostID), map[string]any{})
	mustStatus(t, r, http.StatusAccepted, "first install")
	done := waitHerdrInstallDone(t, alice, hostID)
	if done["state"] != herdrInstallSucceeded {
		t.Fatalf("first install failed: %+v", done)
	}
	r = alice.do("GET", fmt.Sprintf("/api/hosts/%d/install-herdr", hostID), nil)
	mustStatus(t, r, http.StatusOK, "get succeeded state")
	if r.json()["state"] != herdrInstallSucceeded {
		t.Fatalf("expected succeeded state before uninstall, got %+v", r.json())
	}

	// 2. User uninstalls herdr on the host, then refreshes host capabilities.
	if err := os.Remove(filepath.Join(home, ".local", "bin", "herdr")); err != nil {
		t.Fatalf("remove herdr: %v", err)
	}
	_ = os.Remove(filepath.Join(home, ".local", "state", "corral", "herdr-install.json"))

	r = alice.do("POST", "/api/hosts/test", map[string]any{
		"id": hostID, "name": "reinstall-box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "",
	})
	mustStatus(t, r, http.StatusOK, "re-check host capabilities after uninstall")
	if caps, _ := r.json()["capabilities"].(map[string]any); caps["herdr"] != store.CapMissing {
		t.Fatalf("expected herdr=missing after uninstall refresh, got %+v", caps)
	}

	// 3. GET /api/hosts/{id}/install-herdr now returns idle (reinstallable!).
	r = alice.do("GET", fmt.Sprintf("/api/hosts/%d/install-herdr", hostID), nil)
	mustStatus(t, r, http.StatusOK, "get state after uninstall refresh")
	if r.json()["state"] != herdrInstallIdle || r.json()["available"] != true {
		t.Fatalf("expected state=idle available=true after uninstall+refresh, got %+v", r.json())
	}

	// 4. Reinstalling succeeds cleanly.
	r = alice.do("POST", fmt.Sprintf("/api/hosts/%d/install-herdr", hostID), map[string]any{})
	mustStatus(t, r, http.StatusAccepted, "second install after uninstall")
	done2 := waitHerdrInstallDone(t, alice, hostID)
	if done2["state"] != herdrInstallSucceeded || done2["installed_version"] != "0.9.5" {
		t.Fatalf("reinstall failed: %+v", done2)
	}
}

// Regression (fix2 #2): when ~/.local/bin/herdr turns into a directory (or
// symlink to a directory) before placement — including right at the moment `ln`
// runs — placement must report target_invalid, leave zero leftover files inside
// the directory, preserve any existing files inside it, and clean up the temp
// file in ~/.local/bin.
func TestHerdrInstallRaceTargetBecomesDirectory(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses local POSIX sh execution")
	}

	t.Run("directory created before placement", func(t *testing.T) {
		home := t.TempDir()
		srv := testutil.StartSSHServer(t, "alice", "alice-pass", home)
		srv.HandleExec(testutil.ShellExec(home, func(string) bool { return true }))
		c := dialHerdrTestSSH(t, srv)
		dist := makeFakeHerdrDist(t, fakeHerdrOKScript)

		finalPath := filepath.Join(home, ".local", "bin", "herdr")
		_, ierr := herdr.Install(context.Background(), c, dist, herdr.InstallOptions{
			TestHookBeforePlace: func() error {
				return os.Mkdir(finalPath, 0o755)
			},
		})
		if ierr == nil || ierr.Code != herdr.ErrCodeTargetInvalid {
			t.Fatalf("want target_invalid, got %+v", ierr)
		}
		dirEntries, err := os.ReadDir(finalPath)
		if err != nil {
			t.Fatalf("readdir %s: %v", finalPath, err)
		}
		if len(dirEntries) != 0 {
			t.Fatalf("expected directory %s to have no leftover files, got %v", finalPath, dirEntries)
		}
		binEntries, _ := os.ReadDir(filepath.Join(home, ".local", "bin"))
		for _, e := range binEntries {
			if strings.HasPrefix(e.Name(), ".herdr.tmp.") {
				t.Fatalf("leftover temp file in ~/.local/bin: %s", e.Name())
			}
		}
	})

	t.Run("TOCTOU directory created right as ln runs", func(t *testing.T) {
		home := t.TempDir()
		realLn, err := exec.LookPath("ln")
		if err != nil {
			t.Skip("ln not found in PATH")
		}
		// Wrap `ln` in PATH so `[ ! -d "$F" ]` passes first, then `$F` becomes
		// a directory containing an existing user file right before real `ln`
		// executes — forcing `ln "$T" "$F"` to create `$F/$(basename "$T")`.
		wrapDir := t.TempDir()
		wrapLn := filepath.Join(wrapDir, "ln")
		script := fmt.Sprintf("#!/bin/sh\nmkdir -p \"$2\"\necho keep > \"$2/user-keep.txt\"\nexec %q \"$@\"\n", realLn)
		if err := os.WriteFile(wrapLn, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		origPath := os.Getenv("PATH")
		srv := testutil.StartSSHServer(t, "alice", "alice-pass", home)
		srv.HandleExec(testutil.ShellExec(home, func(string) bool { return true }, "PATH="+wrapDir+":"+origPath))
		c := dialHerdrTestSSH(t, srv)
		dist := makeFakeHerdrDist(t, fakeHerdrOKScript)

		finalPath := filepath.Join(home, ".local", "bin", "herdr")
		_, ierr := herdr.Install(context.Background(), c, dist, herdr.InstallOptions{})
		if ierr == nil || ierr.Code != herdr.ErrCodeTargetInvalid {
			t.Fatalf("want target_invalid on TOCTOU directory race, got %+v", ierr)
		}
		dirEntries, err := os.ReadDir(finalPath)
		if err != nil {
			t.Fatalf("readdir %s: %v", finalPath, err)
		}
		if len(dirEntries) != 1 || dirEntries[0].Name() != "user-keep.txt" {
			t.Fatalf("expected only user-keep.txt inside %s (no .herdr.tmp.* residue), got %v", finalPath, dirEntries)
		}
		binEntries, _ := os.ReadDir(filepath.Join(home, ".local", "bin"))
		for _, e := range binEntries {
			if strings.HasPrefix(e.Name(), ".herdr.tmp.") {
				t.Fatalf("leftover temp file in ~/.local/bin: %s", e.Name())
			}
		}
	})

	t.Run("TOCTOU symlink to directory created right as ln runs", func(t *testing.T) {
		home := t.TempDir()
		realDir := filepath.Join(home, "some-real-dir")
		if err := os.MkdirAll(realDir, 0o755); err != nil {
			t.Fatal(err)
		}
		realLn, err := exec.LookPath("ln")
		if err != nil {
			t.Skip("ln not found in PATH")
		}
		wrapDir := t.TempDir()
		wrapLn := filepath.Join(wrapDir, "ln")
		script := fmt.Sprintf("#!/bin/sh\nln_real=%q\n\"$ln_real\" -s %q \"$2\" 2>/dev/null || true\nexec \"$ln_real\" \"$@\"\n", realLn, realDir)
		if err := os.WriteFile(wrapLn, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		origPath := os.Getenv("PATH")
		srv := testutil.StartSSHServer(t, "alice", "alice-pass", home)
		srv.HandleExec(testutil.ShellExec(home, func(string) bool { return true }, "PATH="+wrapDir+":"+origPath))
		c := dialHerdrTestSSH(t, srv)
		dist := makeFakeHerdrDist(t, fakeHerdrOKScript)

		_, ierr := herdr.Install(context.Background(), c, dist, herdr.InstallOptions{})
		if ierr == nil || ierr.Code != herdr.ErrCodeTargetInvalid {
			t.Fatalf("want target_invalid on symlink-to-directory race, got %+v", ierr)
		}
		dirEntries, err := os.ReadDir(realDir)
		if err != nil {
			t.Fatalf("readdir %s: %v", realDir, err)
		}
		if len(dirEntries) != 0 {
			t.Fatalf("expected symlink target dir %s to have zero residue, got %v", realDir, dirEntries)
		}
	})
}

// Regression (fix2 #3): a "herdr missing" probe that STARTED BEFORE installation
// completed must NOT clear the newly succeeded install status when it finishes
// late; only a missing probe started AFTER installation completed clears it.
func TestHerdrInstallEarlierMissingProbeDoesNotClearSucceeded(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses local POSIX sh execution")
	}

	h := newHarness(t)
	h.srv.SetHerdrDist(makeFakeHerdrDist(t, fakeHerdrOKScript))
	alice := h.member(h.admin(), "alice")

	home := t.TempDir()
	srv := h.sshServer(home)
	cleanPath := makeCleanSysPath(t)
	srv.HandleExec(testutil.ShellExec(home, func(string) bool { return true }, "PATH="+cleanPath))

	r := alice.do("POST", "/api/hosts", map[string]any{
		"name": "race-probe-box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
	})
	mustStatus(t, r, http.StatusCreated, "create host")
	hostID := int64(r.json()["id"].(float64))

	// Capture a timestamp strictly before the install finishes, simulating a
	// probe that started before installation completed.
	earlierProbeStartedAt := time.Now().Add(-2 * time.Second)

	r = alice.do("POST", fmt.Sprintf("/api/hosts/%d/install-herdr", hostID), map[string]any{})
	mustStatus(t, r, http.StatusAccepted, "start install")
	done := waitHerdrInstallDone(t, alice, hostID)
	if done["state"] != herdrInstallSucceeded {
		t.Fatalf("install failed: %+v", done)
	}

	// Look up the owner & host record so we can exercise maybeCacheHostCapabilities
	// directly with the earlier-started probe returning late after install succeeded.
	users, err := h.store.ListUsers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var aliceID int64
	for _, u := range users {
		if u.Username == "alice" {
			aliceID = u.ID
			break
		}
	}
	hostRec, err := h.store.Host(context.Background(), aliceID, hostID)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Late-arriving missing probe that started BEFORE completion must NOT clear succeeded.
	h.srv.maybeCacheHostCapabilities(context.Background(), aliceID, hostID, hostRec, &store.HostCapabilities{
		Herdr:     store.CapMissing,
		CheckedAt: earlierProbeStartedAt.Unix(),
	}, earlierProbeStartedAt)

	r = alice.do("GET", fmt.Sprintf("/api/hosts/%d/install-herdr", hostID), nil)
	mustStatus(t, r, http.StatusOK, "get status after earlier probe returns late")
	if r.json()["state"] != herdrInstallSucceeded {
		t.Fatalf("earlier-started missing probe must NOT clear succeeded state, got %+v", r.json())
	}

	// Also verify same-second (<= completedAt) cached missing capabilities on GET do not clear it.
	h.srv.herdrInstall.mu.Lock()
	completedAt := h.srv.herdrInstall.jobs[[2]int64{aliceID, hostID}].completedAt
	h.srv.herdrInstall.mu.Unlock()
	if completedAt.IsZero() {
		t.Fatal("expected completedAt to be recorded on succeeded job")
	}
	sameSecEarly := completedAt.Add(-time.Millisecond)
	h.srv.maybeCacheHostCapabilities(context.Background(), aliceID, hostID, hostRec, &store.HostCapabilities{
		Herdr:     store.CapMissing,
		CheckedAt: completedAt.Unix(),
	}, sameSecEarly)

	r = alice.do("GET", fmt.Sprintf("/api/hosts/%d/install-herdr", hostID), nil)
	mustStatus(t, r, http.StatusOK, "get status after same-second earlier probe")
	if r.json()["state"] != herdrInstallSucceeded {
		t.Fatalf("same-second earlier missing probe must NOT clear succeeded state, got %+v", r.json())
	}

	// 2. A missing probe that started AFTER install completed MUST clear succeeded.
	afterProbeStartedAt := completedAt.Add(time.Millisecond)
	h.srv.maybeCacheHostCapabilities(context.Background(), aliceID, hostID, hostRec, &store.HostCapabilities{
		Herdr:     store.CapMissing,
		CheckedAt: afterProbeStartedAt.Unix(),
	}, afterProbeStartedAt)

	r = alice.do("GET", fmt.Sprintf("/api/hosts/%d/install-herdr", hostID), nil)
	mustStatus(t, r, http.StatusOK, "get status after later missing probe")
	if r.json()["state"] != herdrInstallIdle {
		t.Fatalf("missing probe started after install completed must clear succeeded to idle, got %+v", r.json())
	}

	// 3. Verify GET's cached-capability check also clears when CheckedAt is
	// strictly later than completedAt (without calling clearStaleSucceededHerdrInstall).
	r = alice.do("POST", fmt.Sprintf("/api/hosts/%d/install-herdr", hostID), map[string]any{})
	mustStatus(t, r, http.StatusAccepted, "second install")
	done2 := waitHerdrInstallDone(t, alice, hostID)
	if done2["state"] != herdrInstallSucceeded {
		t.Fatalf("second install failed: %+v", done2)
	}
	h.srv.herdrInstall.mu.Lock()
	completedAt2 := h.srv.herdrInstall.jobs[[2]int64{aliceID, hostID}].completedAt
	h.srv.herdrInstall.mu.Unlock()
	if _, err := h.store.SaveHostCapabilitiesIfMatch(context.Background(), aliceID, hostID, hostRec.Address, hostRec.Port, hostRec.Username, hostRec.JumpHostID, hostRec.TmuxSocket, &store.HostCapabilities{
		Herdr:     store.CapMissing,
		CheckedAt: completedAt2.Unix() + 2,
	}); err != nil {
		t.Fatal(err)
	}
	r = alice.do("GET", fmt.Sprintf("/api/hosts/%d/install-herdr", hostID), nil)
	mustStatus(t, r, http.StatusOK, "get status with strictly newer cached missing capabilities")
	if r.json()["state"] != herdrInstallIdle {
		t.Fatalf("GET with newer cached missing capabilities must clear succeeded to idle, got %+v", r.json())
	}
}
