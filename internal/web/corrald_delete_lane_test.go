package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/store"
)

type webDeleteFakeDaemon struct {
	sockPath string
	ln       net.Listener
	mu       sync.Mutex
	conns    []net.Conn
}

func startWebDeleteFakeDaemon(t *testing.T, stateDir, mid string) *webDeleteFakeDaemon {
	t.Helper()
	dir, err := os.MkdirTemp("", "wdel*")
	if err != nil {
		t.Fatal(err)
	}
	if len(filepath.Join(dir, "d.sock")) > 95 {
		_ = os.RemoveAll(dir)
		dir, err = os.MkdirTemp("/tmp", "wdel*")
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	sock := filepath.Join(dir, "d.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var b [32]byte
	_, _ = rand.Read(b[:])
	tok := hex.EncodeToString(b[:])
	if err := os.WriteFile(filepath.Join(stateDir, "instance-token"), []byte(tok+"\n"), 0o600); err != nil {
		_ = ln.Close()
		t.Fatal(err)
	}
	d := &webDeleteFakeDaemon{sockPath: sock, ln: ln}
	t.Cleanup(func() {
		_ = ln.Close()
		d.mu.Lock()
		for _, c := range d.conns {
			_ = c.Close()
		}
		d.mu.Unlock()
	})
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			d.mu.Lock()
			d.conns = append(d.conns, c)
			d.mu.Unlock()
			go func(conn net.Conn) {
				defer conn.Close()
				for {
					var req proto.Request
					if err := proto.ReadJSON(conn, &req); err != nil {
						return
					}
					switch req.Method {
					case proto.MethodDaemonHello:
						res, _ := json.Marshal(proto.HelloResult{
							Version: "0.3.2", Release: 2000, Protocol: proto.Protocol,
							Epoch: "ep-wdel", PID: os.Getpid(), Manifest: proto.DefaultManifest(),
							State: proto.StateRunning, Features: proto.DefaultFeatures(),
							MachineID: mid, InstanceToken: tok,
						})
						_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: res})
					case proto.MethodDaemonResume:
						res, _ := json.Marshal(proto.ResumeResult{Epoch: "ep-wdel"})
						_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: res})
					case proto.MethodDaemonHealth:
						res, _ := json.Marshal(proto.HealthResult{
							Caps: map[string]string{"locate": "ok", "tails": "ok", "watch": "ok"},
							PID:  os.Getpid(), ConnectedGateways: 1,
						})
						_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: res})
					case proto.MethodDaemonForget:
						res, _ := json.Marshal(proto.ForgetResult{RemainingClients: 0})
						_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: res})
					default:
						_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Error: &proto.RPCError{Code: proto.ErrMethodNotFound, Message: req.Method}})
					}
				}
			}(c)
		}
	}()
	return d
}

// Amendment 4: DELETE /api/hosts/{id} detaches in the lane after store.DeleteHost
// succeeds (so an attach between DeleteHostCleanup and DeleteHost never stays
// attached), while a failed DeleteHost (jump host in use) leaves the host usable.
func TestConnLaneDeleteHost(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux test")
	}

	setup := func(t *testing.T, label string) (*harness, *client, int64, int64, *ssh.Client, string, *gw.Manager) {
		t.Helper()
		h := newHarness(t)
		admin := h.admin()
		home := t.TempDir()
		uidStr := strconv.Itoa(os.Getuid())
		mid := "d4" + strings.Repeat("c", 30)
		libDir := filepath.Join(home, ".local", "lib", "corral")
		stateDir := filepath.Join(home, ".local", "state", "corral", "corrald", mid)
		if err := os.MkdirAll(stateDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(libDir, "corrald-0.3.2-2000"), 0o700); err != nil {
			t.Fatal(err)
		}
		d := startWebDeleteFakeDaemon(t, stateDir, mid)
		srv := h.sshServer(home)

		r := admin.do("POST", "/api/hosts", map[string]any{
			"name": "box-" + label, "address": "127.0.0.1", "port": srv.Addr.Port,
			"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
		})
		mustStatus(t, r, 201, "create host")
		hostID := int64(r.json()["id"].(float64))

		// Open a real SSH client to pin host key and attach corrald.
		sshClient, err := ssh.Dial("tcp", srv.Addr.String(), &ssh.ClientConfig{
			User:            "alice",
			Auth:            []ssh.AuthMethod{ssh.Password("alice-pass")},
			HostKeyCallback: ssh.InsecureIgnoreHostKey(),
			Timeout:         5 * time.Second,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sshClient.Close() })

		ctx := context.Background()
		u, err := h.srv.store.UserByName(ctx, "root")
		if err != nil {
			t.Fatal(err)
		}
		fp := "fp-web-del-" + label
		if err := h.srv.store.PinHostKey(ctx, u.ID, hostID, &store.HostKey{KeyType: "ssh-ed25519", KeyData: []byte("k"), Fingerprint: fp}); err != nil {
			t.Fatal(err)
		}
		if err := h.srv.store.RecordSSHVerified(ctx, hostID, fp, "alice"); err != nil {
			t.Fatal(err)
		}
		mfBytes, _ := proto.MarshalManifest(proto.DefaultManifest())
		if err := h.srv.store.UpsertCorraldHost(ctx, &store.CorraldHost{
			HostID: hostID, State: gw.StateRunning, BoundFingerprint: fp, BoundUsername: "alice",
			BoundGateway: "gw-web-del", ManifestJSON: string(mfBytes), Version: "0.3.2", Release: 2000,
			MachineID: mid, SocketPath: d.sockPath,
		}); err != nil {
			t.Fatal(err)
		}

		distM := proto.DefaultManifest()
		distHash, _ := proto.ManifestSHA256(distM)
		mgr := gw.NewManager(gw.ManagerConfig{
			Store:          h.srv.store,
			Dist:           &gw.Dist{Version: "0.3.2", Release: 2000, Manifest: distM, ManifestHash: distHash},
			GatewayID:      "gw-web-del",
			HealthInterval: time.Hour,
			SSH:            &webSSHProvider{s: h.srv},
			ProbeOverride: func(context.Context, *ssh.Client) (*gw.HostProbe, error) {
				return &gw.HostProbe{
					OS: "Linux", Machine: "x86_64", Arch: "amd64", UID: uidStr,
					Home: home, HomeWritable: true, FreeKB: 100000, MachineID: mid,
					HasSymlink: true, CurrentTarget: "corrald-0.3.2-2000/corrald",
					Versions: []string{"corrald-0.3.2-2000"}, LibDir: libDir,
					CurrentBin: filepath.Join(libDir, "corrald"), StateDir: stateDir,
					FailedJSON: filepath.Join(stateDir, "failed.json"), SocketPath: d.sockPath,
				}, nil
			},
		})
		t.Cleanup(mgr.Close)
		h.srv.setCorraldManager(mgr)

		mgr.OnHostConnected(ctx, u.ID, hostID, u.Username, fp, "alice", sshClient)
		if mgr.SharedConnCount() != 1 {
			t.Fatalf("expected 1 sharedConn after initial attach, got %d", mgr.SharedConnCount())
		}
		return h, admin, u.ID, hostID, sshClient, fp, mgr
	}

	t.Run("attach_between_cleanup_and_delete_is_detached", func(t *testing.T) {
		h, admin, uid, hostID, sshClient, fp, mgr := setup(t, "between")
		ctx := context.Background()

		// Trigger OnHostConnected right after DeleteHostCleanup releases the lane
		// and before apiDeleteHost calls store.DeleteHost: it still finds the row
		// and re-attaches, then post-delete DetachHostAccount detaches it in the lane.
		var reattached atomic.Bool
		reattachedCount := 0
		mgr.SetWatchCallbacks(nil, func(_ []int64) {
			if reattached.CompareAndSwap(false, true) {
				mgr.OnHostConnected(ctx, uid, hostID, "root", fp, "alice", sshClient)
				reattachedCount = mgr.SharedConnCount()
			}
		})

		delResp := admin.do("DELETE", fmt.Sprintf("/api/hosts/%d", hostID), map[string]any{"remove_corrald": false})
		mustStatus(t, delResp, 200, "delete host")

		if reattachedCount != 1 {
			t.Fatalf("expected attach between DeleteHostCleanup and DeleteHost to attach (1 conn), got %d", reattachedCount)
		}
		if mgr.SharedConnCount() != 0 {
			t.Fatalf("host remained attached after DELETE /api/hosts/{id}: SharedConnCount=%d", mgr.SharedConnCount())
		}
		// A late attach arriving after DeleteHost must also stay detached.
		mgr.OnHostConnected(ctx, uid, hostID, "root", fp, "alice", sshClient)
		if mgr.SharedConnCount() != 0 {
			t.Fatalf("late attach attached a deleted host: SharedConnCount=%d", mgr.SharedConnCount())
		}
		_ = h
	})

	t.Run("failed_delete_jump_in_use_leaves_host_usable", func(t *testing.T) {
		h, admin, uid, jumpID, sshClient, fp, mgr := setup(t, "jump-in-use")
		ctx := context.Background()

		// Create a second host that uses jumpID as its jump host so DeleteHost fails with ErrInUse.
		r := admin.do("POST", "/api/hosts", map[string]any{
			"name": "behind-jump", "address": "127.0.0.1", "port": 2222,
			"username": "alice", "auth": "password", "password": "alice-pass",
			"persistence": "none", "jump_host_id": jumpID,
		})
		mustStatus(t, r, 201, "create inner host")

		delResp := admin.do("DELETE", fmt.Sprintf("/api/hosts/%d", jumpID), map[string]any{"remove_corrald": false})
		mustStatus(t, delResp, 409, "delete jump host in use")
		if delResp.code() != "jump_in_use" {
			t.Fatalf("expected jump_in_use error, got %s", delResp.Body)
		}

		// Host must still be usable: re-attaching succeeds and Status reports running.
		mgr.OnHostConnected(ctx, uid, jumpID, "root", fp, "alice", sshClient)
		st, err := mgr.Status(ctx, uid, jumpID)
		if err != nil || st.State != gw.StateRunning || st.Running == nil {
			t.Fatalf("expected jump host still usable after failed delete, got st=%+v err=%v", st, err)
		}
		_ = h
	})
}
