package herdr

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestParseKeys(t *testing.T) {
	got := ParseKeys(`onboarding = false
[theme]
name = "nord"
[ "keys" ]
# prefix = "ctrl+b"
prefix = "ctrl+a"   # comment after
previous_workspace = "prefix+up"
workspace_picker = ["prefix+w", "ctrl+w"]
rename_tab = ""
rename_pane = 'prefix+T'
help = "prefix+#"
settings = []
close_tab = [
  "prefix+shift+x",
]
close_pane = "prefix+x"
goto = "prefix+$(reboot)"
toggle_sidebar = prefix+b
[keys.indexed]
tabs = "ctrl"
[[keys.command]]
key = "prefix+alt+g"
[ui]
resize_mode = "prefix+s"
`)
	want := map[string]string{"prefix": "ctrl+a", "previous_workspace": "prefix+up", "workspace_picker": "prefix+w", "rename_tab": "",
		"rename_pane": "prefix+T", "help": "prefix+#", "settings": "", "close_tab": "", "goto": "prefix+$(reboot)", "toggle_sidebar": ""} // (goto: data only; the browser cannot press it and leaves it out)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if len(ParseKeys("")) != 0 {
		t.Fatal("empty file: no bindings")
	}
}

// KeysCommand tells a config that is not there (success, nothing) from one
// that cannot be read, or cannot be told there or not (failure).
func TestKeysCommandFailsWhenUnreadable(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil || os.Geteuid() == 0 {
		t.Skip("needs sh, and permissions that apply (not root)")
	}
	dir := t.TempDir()
	run := func(path string) (string, error) {
		args := strings.TrimSuffix(strings.TrimPrefix(KeysCommand, "sh -c '"), "'")
		cmd := exec.Command("sh", "-c", args)
		cmd.Env = append(os.Environ(), "HERDR_CONFIG_PATH="+path)
		out, err := cmd.Output()
		return string(out), err
	}
	os.WriteFile(filepath.Join(dir, "ok.toml"), []byte("[keys]\n"), 0o600)
	if out, err := run(filepath.Join(dir, "ok.toml")); err != nil || out != "[keys]\n" {
		t.Fatalf("readable: %q %v", out, err)
	}
	if out, err := run(filepath.Join(dir, "none", "herdr", "config.toml")); err != nil || out != "" {
		t.Fatalf("not there: %q %v", out, err)
	}
	os.WriteFile(filepath.Join(dir, "locked.toml"), []byte("x"), 0)
	if _, err := run(filepath.Join(dir, "locked.toml")); err == nil {
		t.Fatal("unreadable file: no failure")
	}
	os.MkdirAll(filepath.Join(dir, "shut", "inner"), 0o700)
	os.Chmod(filepath.Join(dir, "shut"), 0)
	defer os.Chmod(filepath.Join(dir, "shut"), 0o700)
	if _, err := run(filepath.Join(dir, "shut", "inner", "herdr", "config.toml")); err == nil {
		t.Fatal("under a folder that cannot be searched: no failure")
	}
}

func keysCommandBody(t *testing.T) string {
	t.Helper()
	if !strings.HasPrefix(KeysCommand, "sh -c '") || !strings.HasSuffix(KeysCommand, "'") {
		t.Fatalf("unexpected KeysCommand wrapper: %q", KeysCommand)
	}
	return strings.TrimSuffix(strings.TrimPrefix(KeysCommand, "sh -c '"), "'")
}

func runInOwnPGID(ctx context.Context, bin string, args []string, dir string, env []string) (out []byte, pgid int, err error) {
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Start(); err != nil {
		return nil, 0, err
	}
	pgid = cmd.Process.Pid
	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()
	select {
	case err := <-done:
		return stdout.Bytes(), pgid, err
	case <-ctx.Done():
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		<-done
		return stdout.Bytes(), pgid, ctx.Err()
	}
}

func TestKeysCommandCases(t *testing.T) {
	shPath, err := exec.LookPath("sh")
	if err != nil || os.Geteuid() == 0 {
		t.Skip("needs sh, and permissions that apply (not root)")
	}
	body := keysCommandBody(t)
	dir := t.TempDir()

	okFile := filepath.Join(dir, "ok.toml")
	if err := os.WriteFile(okFile, []byte("[keys]\nprefix = \"ctrl+a\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bigContent := bytes.Repeat([]byte("a"), 70*1024)
	bigFile := filepath.Join(dir, "big.toml")
	if err := os.WriteFile(bigFile, bigContent, 0o600); err != nil {
		t.Fatal(err)
	}
	lockedFile := filepath.Join(dir, "locked.toml")
	if err := os.WriteFile(lockedFile, []byte("x"), 0); err != nil {
		t.Fatal(err)
	}
	shutDir := filepath.Join(dir, "shut")
	if err := os.MkdirAll(filepath.Join(shutDir, "inner"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shutDir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(shutDir, 0o700) })

	shutRelHome := filepath.Join(dir, "shut_home")
	if err := os.MkdirAll(shutRelHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shutRelHome, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(shutRelHome, 0o700) })

	deepMissing := dir
	for i := 0; i < 70; i++ {
		deepMissing = filepath.Join(deepMissing, "d")
	}
	deepMissing = filepath.Join(deepMissing, "config.toml")

	sysPath := os.Getenv("PATH")
	_, rootCfgErr := os.Stat("/.config/herdr/config.toml")

	cases := []struct {
		name    string
		env     []string
		wantErr bool
		wantOut []byte
	}{
		{
			name:    "file_exists",
			env:     []string{"PATH=" + sysPath, "HOME=" + dir, "HERDR_CONFIG_PATH=" + okFile},
			wantOut: []byte("[keys]\nprefix = \"ctrl+a\"\n"),
		},
		{
			name:    "file_exists_capped_64k",
			env:     []string{"PATH=" + sysPath, "HOME=" + dir, "HERDR_CONFIG_PATH=" + bigFile},
			wantOut: bigContent[:keysLimit],
		},
		{
			name:    "file_unreadable",
			env:     []string{"PATH=" + sysPath, "HOME=" + dir, "HERDR_CONFIG_PATH=" + lockedFile},
			wantErr: true,
		},
		{
			name: "missing_file_existing_dir",
			env:  []string{"PATH=" + sysPath, "HOME=" + dir, "HERDR_CONFIG_PATH=" + filepath.Join(dir, "missing.toml")},
		},
		{
			name: "missing_file_nested_dirs",
			env:  []string{"PATH=" + sysPath, "HOME=" + dir, "HERDR_CONFIG_PATH=" + filepath.Join(dir, "a", "b", "c", "config.toml")},
		},
		{
			name:    "unsearchable_ancestor_dir",
			env:     []string{"PATH=" + sysPath, "HOME=" + dir, "HERDR_CONFIG_PATH=" + filepath.Join(shutDir, "inner", "herdr", "config.toml")},
			wantErr: true,
		},
		{
			name: "empty_path_missing_file",
			env:  []string{"PATH=", "HOME=" + dir, "HERDR_CONFIG_PATH=" + filepath.Join(dir, "none", "herdr", "config.toml")},
		},
		{
			name:    "empty_path_unsearchable_dir",
			env:     []string{"PATH=", "HOME=" + dir, "HERDR_CONFIG_PATH=" + filepath.Join(shutDir, "inner", "herdr", "config.toml")},
			wantErr: true,
		},
		{
			name:    "empty_path_existing_file",
			env:     []string{"PATH=", "HOME=" + dir, "HERDR_CONFIG_PATH=" + okFile},
			wantErr: true,
		},
		{
			name:    "empty_home",
			env:     []string{"PATH=" + sysPath, "HOME=", "XDG_CONFIG_HOME=", "HERDR_CONFIG_PATH="},
			wantErr: rootCfgErr == nil,
		},
		{
			name: "relative_home_missing",
			env:  []string{"PATH=" + sysPath, "HOME=relhome", "XDG_CONFIG_HOME=", "HERDR_CONFIG_PATH="},
		},
		{
			name:    "relative_home_unsearchable",
			env:     []string{"PATH=" + sysPath, "HOME=shut_home", "XDG_CONFIG_HOME=", "HERDR_CONFIG_PATH="},
			wantErr: true,
		},
		{
			name: "relative_herdr_config_no_slash",
			env:  []string{"PATH=" + sysPath, "HOME=" + dir, "HERDR_CONFIG_PATH=missing.toml"},
		},
		{
			name: "relative_herdr_config_nested",
			env:  []string{"PATH=" + sysPath, "HOME=" + dir, "HERDR_CONFIG_PATH=no/such/herdr/config.toml"},
		},
		{
			name:    "relative_herdr_config_exists",
			env:     []string{"PATH=" + sysPath, "HOME=" + dir, "HERDR_CONFIG_PATH=ok.toml"},
			wantOut: []byte("[keys]\nprefix = \"ctrl+a\"\n"),
		},
		{
			name: "trailing_slash_missing",
			env:  []string{"PATH=" + sysPath, "HOME=" + dir, "HERDR_CONFIG_PATH=" + filepath.Join(dir, "missing", "sub") + "/"},
		},
		{
			name: "trailing_double_slash_missing",
			env:  []string{"PATH=" + sysPath, "HOME=" + dir, "HERDR_CONFIG_PATH=" + filepath.Join(dir, "missing") + "//sub//"},
		},
		{
			name: "leading_and_middle_double_slash",
			env:  []string{"PATH=" + sysPath, "HOME=" + dir, "HERDR_CONFIG_PATH=//" + strings.TrimPrefix(dir, "/") + "//missing//sub//"},
		},
		{
			name: "relative_trailing_slash_missing",
			env:  []string{"PATH=" + sysPath, "HOME=" + dir, "HERDR_CONFIG_PATH=missing/sub/"},
		},
		{
			name:    "trailing_slash_existing_dir",
			env:     []string{"PATH=" + sysPath, "HOME=" + dir, "HERDR_CONFIG_PATH=" + dir + "/"},
			wantErr: true,
		},
		{
			name:    "trailing_slash_unsearchable_ancestor",
			env:     []string{"PATH=" + sysPath, "HOME=" + dir, "HERDR_CONFIG_PATH=" + filepath.Join(shutDir, "missing") + "/"},
			wantErr: true,
		},
		{
			name:    "deep_missing_path_over_64",
			env:     []string{"PATH=" + sysPath, "HOME=" + dir, "HERDR_CONFIG_PATH=" + deepMissing},
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "empty_home" && rootCfgErr == nil {
				t.Skip("/.config/herdr/config.toml exists on host")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			start := time.Now()
			out, pgid, err := runInOwnPGID(ctx, shPath, []string{"-c", body}, dir, tc.env)
			elapsed := time.Since(start)
			if errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("timed out after %v (possible infinite loop)", elapsed)
			}
			if elapsed >= 2*time.Second {
				t.Fatalf("took %v, want < 2s", elapsed)
			}
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil (out=%q)", out)
				}
			} else {
				if err != nil {
					t.Fatalf("unexpected error: %v (out=%q)", err, out)
				}
				if !bytes.Equal(out, tc.wantOut) {
					t.Fatalf("out = %q, want %q", out, tc.wantOut)
				}
			}
			if pgid > 0 && !errors.Is(syscall.Kill(-pgid, 0), syscall.ESRCH) {
				_ = syscall.Kill(-pgid, syscall.SIGKILL)
				t.Fatalf("process group %d still has surviving processes", pgid)
			}
		})
	}
}

func TestKeysCommandEmptyPathNoLeakedProcesses(t *testing.T) {
	shPath, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("needs sh")
	}
	home := t.TempDir()
	onlyShDir := t.TempDir()
	if err := os.Symlink(shPath, filepath.Join(onlyShDir, "sh")); err != nil {
		t.Fatal(err)
	}

	subcases := []struct {
		name    string
		args    []string
		env     []string
		wantErr bool
	}{
		{
			name: "inner_body_empty_path",
			args: []string{"-c", keysCommandBody(t)},
			env:  []string{"PATH=", "HOME=" + home},
		},
		{
			name: "full_command_only_sh_on_path",
			args: []string{"-c", KeysCommand},
			env:  []string{"PATH=" + onlyShDir, "HOME=" + home},
		},
		{
			name:    "full_command_empty_path",
			args:    []string{"-c", KeysCommand},
			env:     []string{"PATH=", "HOME=" + home},
			wantErr: true,
		},
	}

	for _, sc := range subcases {
		t.Run(sc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			start := time.Now()
			out, pgid, err := runInOwnPGID(ctx, shPath, sc.args, home, sc.env)
			elapsed := time.Since(start)
			if errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("timed out after %v with env %v", elapsed, sc.env)
			}
			if elapsed >= 2*time.Second {
				t.Fatalf("took %v, want < 2s", elapsed)
			}
			if sc.wantErr && err == nil {
				t.Fatalf("expected error, got nil (out=%q)", out)
			}
			if !sc.wantErr && (err != nil || len(out) != 0) {
				t.Fatalf("got out=%q err=%v, want empty output and nil err", out, err)
			}
			if pgid <= 0 {
				t.Fatalf("invalid pgid %d", pgid)
			}
			if kerr := syscall.Kill(-pgid, 0); !errors.Is(kerr, syscall.ESRCH) {
				_ = syscall.Kill(-pgid, syscall.SIGKILL)
				t.Fatalf("leaked child process in pgid %d (kill 0 err=%v)", pgid, kerr)
			}
		})
	}
}
