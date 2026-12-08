//go:build linux

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/corrald/proto"
)

func TestInstanceTokenValidationAndConstantTimeCompare(t *testing.T) {
	t1, err := GenerateInstanceToken()
	if err != nil {
		t.Fatalf("GenerateInstanceToken #1: %v", err)
	}
	t2, err := GenerateInstanceToken()
	if err != nil {
		t.Fatalf("GenerateInstanceToken #2: %v", err)
	}
	if len(t1) < 32 || len(t2) < 32 {
		t.Fatalf("expected >= 128-bit hex token (len >= 32), got len %d and %d", len(t1), len(t2))
	}
	if t1 == t2 {
		t.Fatalf("two generated tokens must differ")
	}

	// Normalization accepts 128-bit..512-bit hex with surrounding whitespace/uppercase.
	if norm, ok := NormalizeInstanceToken("  " + strings.ToUpper(t1) + "\n"); !ok || norm != t1 {
		t.Fatalf("NormalizeInstanceToken uppercase+ws: got (%q, %v), want (%q, true)", norm, ok, t1)
	}
	min128 := strings.Repeat("a", 32)
	if norm, ok := NormalizeInstanceToken(min128); !ok || norm != min128 {
		t.Fatalf("NormalizeInstanceToken 128-bit: got (%q, %v)", norm, ok)
	}

	// Reject empty, too short (<128 bits), too long, and non-hex inputs.
	for _, bad := range []string{
		"",
		"   ",
		strings.Repeat("a", 31),
		strings.Repeat("a", 129),
		strings.Repeat("g", 64),
		strings.Repeat("a", 32) + "-extra",
	} {
		if _, ok := NormalizeInstanceToken(bad); ok {
			t.Fatalf("expected NormalizeInstanceToken(%q) to fail", bad)
		}
	}

	if !InstanceTokensEqual(t1, strings.ToUpper(t1)+"\n") {
		t.Fatal("expected equal tokens to match")
	}
	if InstanceTokensEqual(t1, t2) {
		t.Fatal("expected distinct tokens not to match")
	}
	if InstanceTokensEqual("", "") {
		t.Fatal("expected empty tokens not to match")
	}
	if InstanceTokensEqual(t1, "") || InstanceTokensEqual("", t1) {
		t.Fatal("expected empty token not to match valid token")
	}
}

func TestServerServeWritesInstanceTokenAtomic0600AndRegenerates(t *testing.T) {
	home := t.TempDir()
	tmpBase, err := os.MkdirTemp("", "tb*")
	if err != nil {
		t.Fatalf("MkdirTemp tmpBase: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpBase) })

	uid := uint32(os.Geteuid())
	layout, err := ResolveLayout(PathOptions{
		Home:              home,
		UID:               &uid,
		MachineID:         "aabbccddeeff",
		VerifiedMachineID: "aabbccddeeff00112233445566778899",
		TmpBase:           tmpBase,
	})
	if err != nil {
		t.Fatalf("ResolveLayout: %v", err)
	}
	if err := layout.EnsureStateDir(); err != nil {
		t.Fatalf("EnsureStateDir: %v", err)
	}

	// Pre-populate a stale instance-token file with loose permissions; Serve
	// MUST overwrite it atomically with a fresh token and mode 0600 (never reuse).
	staleToken := strings.Repeat("f", 64)
	if err := os.WriteFile(layout.InstanceTokenPath, []byte(staleToken+"\n"), 0o644); err != nil {
		t.Fatalf("write stale token: %v", err)
	}

	runServerAndHello := func(t *testing.T) (tokenFromHello, tokenFromDisk, logs string) {
		t.Helper()
		var logBuf bytes.Buffer
		readyCh := make(chan struct{})
		srv, err := NewServer(ServerConfig{
			Layout:      layout,
			Build:       proto.BuildInfo{Version: "0.3.2", Release: 2000},
			Gateway:     "gw-tok.local",
			Logger:      NewLogger(&logBuf),
			IdleTimeout: time.Minute,
			OnReady: func() {
				close(readyCh)
			},
		})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}

		ctx, cancel := context.WithCancel(context.Background())
		doneCh := make(chan error, 1)
		go func() {
			doneCh <- srv.Serve(ctx)
		}()

		select {
		case <-readyCh:
		case err := <-doneCh:
			t.Fatalf("Serve exited before ready: %v", err)
		case <-time.After(5 * time.Second):
			cancel()
			t.Fatal("timed out waiting for server ready")
		}

		info, err := os.Lstat(layout.InstanceTokenPath)
		if err != nil {
			cancel()
			<-doneCh
			t.Fatalf("lstat instance-token: %v", err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			cancel()
			<-doneCh
			t.Fatalf("instance-token must be a regular file, mode=%v", info.Mode())
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			cancel()
			<-doneCh
			t.Fatalf("instance-token perm = %04o, want 0600", perm)
		}
		diskTok, err := ReadInstanceToken(layout.InstanceTokenPath)
		if err != nil {
			cancel()
			<-doneCh
			t.Fatalf("ReadInstanceToken: %v", err)
		}

		conn, err := net.DialTimeout("unix", layout.SocketPath, 2*time.Second)
		if err != nil {
			cancel()
			<-doneCh
			t.Fatalf("dial unix socket: %v", err)
		}
		params, _ := json.Marshal(proto.HelloParams{
			Gateway:  "gw-tok.local",
			ProtoMin: proto.ProtoMin,
			ProtoMax: proto.ProtoMax,
			Client:   proto.ClientIdentity{CorralUser: "alice", HostID: "1"},
		})
		if err := proto.WriteJSON(conn, proto.Request{ID: 1, Method: proto.MethodDaemonHello, Params: params}); err != nil {
			_ = conn.Close()
			cancel()
			<-doneCh
			t.Fatalf("write hello: %v", err)
		}
		var resp proto.Response
		if err := proto.ReadJSON(conn, &resp); err != nil {
			_ = conn.Close()
			cancel()
			<-doneCh
			t.Fatalf("read hello resp: %v", err)
		}
		_ = conn.Close()
		if resp.Error != nil {
			cancel()
			<-doneCh
			t.Fatalf("hello rpc error: %v", resp.Error)
		}
		var hello proto.HelloResult
		if err := json.Unmarshal(resp.Result, &hello); err != nil {
			cancel()
			<-doneCh
			t.Fatalf("unmarshal hello: %v", err)
		}

		cancel()
		if err := <-doneCh; err != nil {
			t.Fatalf("Serve exit error: %v", err)
		}
		return hello.InstanceToken, diskTok, logBuf.String()
	}

	tok1, disk1, logs1 := runServerAndHello(t)
	if len(tok1) < 32 {
		t.Fatalf("run #1 token too short: len=%d", len(tok1))
	}
	if tok1 == staleToken {
		t.Fatal("Serve reused stale instance-token file instead of regenerating")
	}
	if !InstanceTokensEqual(tok1, disk1) {
		t.Fatal("hello instance_token does not match on-disk instance-token")
	}
	if strings.Contains(logs1, tok1) {
		t.Fatal("server logs must NOT contain instance token value")
	}
	// Clean stop must remove instance-token.
	if _, err := os.Lstat(layout.InstanceTokenPath); !os.IsNotExist(err) {
		t.Fatalf("expected instance-token removed on clean exit, lstat err=%v", err)
	}

	// Second start MUST generate a fresh distinct token.
	tok2, disk2, logs2 := runServerAndHello(t)
	if !InstanceTokensEqual(tok2, disk2) {
		t.Fatal("run #2 hello instance_token does not match on-disk instance-token")
	}
	if InstanceTokensEqual(tok1, tok2) {
		t.Fatal("second Serve run must generate a new token distinct from run #1")
	}
	if strings.Contains(logs2, tok2) {
		t.Fatal("run #2 server logs must NOT contain instance token value")
	}

	// Owned state removal must remove instance-token and its atomic temp files cleanly.
	if err := WriteInstanceToken(layout.InstanceTokenPath, tok2); err != nil {
		t.Fatalf("WriteInstanceToken: %v", err)
	}
	tmpPath := filepath.Join(layout.StateDir, ".instance-token.tmp.1234.01234567")
	if err := os.WriteFile(tmpPath, []byte("tmp"), 0o600); err != nil {
		t.Fatalf("write tmp token: %v", err)
	}
	if left := RemoveOwned(layout, OwnedRemoveStateEntries, layout.StateDir, nil); len(left) > 0 {
		t.Fatalf("RemoveOwned left instance-token entries behind: %+v", left)
	}
	for _, p := range []string{layout.InstanceTokenPath, tmpPath} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Fatalf("expected %s removed by RemoveOwned, err=%v", p, err)
		}
	}
}

func TestCutoverBackupRestoresInstanceTokenOnRollback(t *testing.T) {
	home := t.TempDir()
	uid := uint32(os.Geteuid())
	layout, err := ResolveLayout(PathOptions{
		Home:      home,
		UID:       &uid,
		MachineID: "112233445566",
		TmpBase:   t.TempDir(),
	})
	if err != nil {
		t.Fatalf("ResolveLayout: %v", err)
	}
	if err := layout.EnsureLibDir(); err != nil {
		t.Fatalf("EnsureLibDir: %v", err)
	}
	if err := layout.EnsureStateDir(); err != nil {
		t.Fatalf("EnsureStateDir: %v", err)
	}

	tokV1, err := GenerateInstanceToken()
	if err != nil {
		t.Fatal(err)
	}
	tokV2, err := GenerateInstanceToken()
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteInstanceToken(layout.InstanceTokenPath, tokV1); err != nil {
		t.Fatalf("write v1 token: %v", err)
	}

	bk, err := captureCutoverBackup(layout)
	if err != nil {
		t.Fatalf("captureCutoverBackup: %v", err)
	}
	if err := WriteInstanceToken(layout.InstanceTokenPath, tokV2); err != nil {
		t.Fatalf("write v2 token: %v", err)
	}
	if err := restoreCutoverBackup(layout, bk, nil); err != nil {
		t.Fatalf("restoreCutoverBackup: %v", err)
	}
	got, err := ReadInstanceToken(layout.InstanceTokenPath)
	if err != nil {
		t.Fatalf("ReadInstanceToken after rollback: %v", err)
	}
	if !InstanceTokensEqual(got, tokV1) {
		t.Fatal("rollback did not restore v1 instance-token")
	}
}

func TestReview1Item6_CutoverBackupRestoresRuntimeTokenOnRollback(t *testing.T) {
	home := t.TempDir()
	uid := uint32(os.Geteuid())
	layout, err := ResolveLayout(PathOptions{
		Home:      home,
		UID:       &uid,
		MachineID: "112233445566",
		TmpBase:   t.TempDir(),
	})
	if err != nil {
		t.Fatalf("ResolveLayout: %v", err)
	}
	if err := layout.EnsureLibDir(); err != nil {
		t.Fatalf("EnsureLibDir: %v", err)
	}
	if err := layout.EnsureStateDir(); err != nil {
		t.Fatalf("EnsureStateDir: %v", err)
	}
	if layout.RuntimeTokenPath == "" {
		t.Fatal("expected non-empty RuntimeTokenPath")
	}
	if layout.RuntimeTokenDir != "" {
		if err := os.MkdirAll(layout.RuntimeTokenDir, 0o700); err != nil {
			t.Fatalf("MkdirAll RuntimeTokenDir: %v", err)
		}
	}

	tokV1, err := GenerateInstanceToken()
	if err != nil {
		t.Fatal(err)
	}
	tokV2, err := GenerateInstanceToken()
	if err != nil {
		t.Fatal(err)
	}

	// Case 1: v1 had a runtime token, v2 overwrote it before failing prior to READY.
	if err := WriteInstanceToken(layout.InstanceTokenPath, tokV1); err != nil {
		t.Fatalf("write v1 home token: %v", err)
	}
	if err := WriteInstanceToken(layout.RuntimeTokenPath, tokV1); err != nil {
		t.Fatalf("write v1 runtime token: %v", err)
	}

	bk, err := captureCutoverBackup(layout)
	if err != nil {
		t.Fatalf("captureCutoverBackup: %v", err)
	}
	if err := WriteInstanceToken(layout.InstanceTokenPath, tokV2); err != nil {
		t.Fatalf("write v2 home token: %v", err)
	}
	if err := WriteInstanceToken(layout.RuntimeTokenPath, tokV2); err != nil {
		t.Fatalf("write v2 runtime token: %v", err)
	}

	if err := restoreCutoverBackup(layout, bk, nil); err != nil {
		t.Fatalf("restoreCutoverBackup: %v", err)
	}
	gotRT, err := ReadInstanceToken(layout.RuntimeTokenPath)
	if err != nil {
		t.Fatalf("ReadInstanceToken(RuntimeTokenPath) after rollback: %v", err)
	}
	if !InstanceTokensEqual(gotRT, tokV1) {
		t.Fatalf("rollback did not restore v1 runtime token: got %q, want %q", gotRT, tokV1)
	}

	// Case 2: v1 had no runtime token on disk, v2 wrote one before failing prior to READY.
	if err := os.Remove(layout.RuntimeTokenPath); err != nil {
		t.Fatal(err)
	}
	bk2, err := captureCutoverBackup(layout)
	if err != nil {
		t.Fatalf("captureCutoverBackup #2: %v", err)
	}
	if err := WriteInstanceToken(layout.RuntimeTokenPath, tokV2); err != nil {
		t.Fatalf("write v2 runtime token #2: %v", err)
	}
	if err := restoreCutoverBackup(layout, bk2, nil); err != nil {
		t.Fatalf("restoreCutoverBackup #2: %v", err)
	}
	if _, err := os.Lstat(layout.RuntimeTokenPath); !os.IsNotExist(err) {
		t.Fatalf("expected v2 runtime token removed on rollback when v1 had none, stat err=%v", err)
	}
}

func TestServerServeWritesNonSharedRuntimeIdentityAndCleansUp(t *testing.T) {
	home := t.TempDir()
	tmpBase, err := os.MkdirTemp("", "rt*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpBase) })

	uid := uint32(os.Geteuid())
	layout, err := ResolveLayout(PathOptions{
		Home:              home,
		UID:               &uid,
		MachineID:         "112233445566",
		VerifiedMachineID: "11223344556600112233445566778899",
		TmpBase:           tmpBase,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := layout.EnsureStateDir(); err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(layout.RuntimeTokenPath, layout.StateDir) {
		t.Fatalf("RuntimeTokenPath %q must not live inside StateDir %q", layout.RuntimeTokenPath, layout.StateDir)
	}

	readyCh := make(chan struct{})
	srv, err := NewServer(ServerConfig{
		Layout:      layout,
		Build:       proto.BuildInfo{Version: "0.3.2", Release: 2000},
		Gateway:     "gw-rt.local",
		IdleTimeout: time.Minute,
		OnReady:     func() { close(readyCh) },
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx) }()
	select {
	case <-readyCh:
	case err := <-done:
		t.Fatalf("Serve exited early: %v", err)
	}

	conn, err := net.Dial("unix", layout.SocketPath)
	if err != nil {
		cancel()
		<-done
		t.Fatalf("dial: %v", err)
	}
	if err := proto.WriteJSON(conn, proto.Request{
		ID:     1,
		Method: proto.MethodDaemonHello,
		Params: json.RawMessage(`{"gateway":"gw-rt.local","gateway_version":"dev","proto_min":1,"proto_max":1,"client":{"corral_user":"alice","host_id":"1"}}`),
	}); err != nil {
		t.Fatal(err)
	}
	var resp proto.Response
	if err := proto.ReadJSON(conn, &resp); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if resp.Error != nil {
		t.Fatalf("hello error: %+v", resp.Error)
	}
	var hr proto.HelloResult
	if err := json.Unmarshal(resp.Result, &hr); err != nil {
		t.Fatal(err)
	}
	if hr.RuntimeTokenPath != layout.RuntimeTokenPath {
		t.Fatalf("HelloResult.RuntimeTokenPath = %q, want %q", hr.RuntimeTokenPath, layout.RuntimeTokenPath)
	}
	if hr.BootID == "" {
		t.Fatal("expected non-empty HelloResult.BootID on Linux")
	}
	if hr.Hostname == "" {
		t.Fatal("expected non-empty HelloResult.Hostname")
	}
	rtTok, err := ReadInstanceToken(layout.RuntimeTokenPath)
	if err != nil {
		t.Fatalf("ReadInstanceToken(RuntimeTokenPath): %v", err)
	}
	if !InstanceTokensEqual(rtTok, hr.InstanceToken) {
		t.Fatalf("runtime token mismatch: disk=%q hello=%q", rtTok, hr.InstanceToken)
	}

	cancel()
	<-done
	if _, err := os.Stat(layout.RuntimeTokenPath); !os.IsNotExist(err) {
		t.Fatalf("expected RuntimeTokenPath removed on clean shutdown, stat err=%v", err)
	}
}
