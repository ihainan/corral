package sshx

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"sync/atomic"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/testutil"
)

func TestIsInteractiveChallenge(t *testing.T) {
	cases := []struct {
		name         string
		instruction  string
		questions    []string
		echos        []bool
		passwordSent bool
		want         bool
	}{
		{
			name:      "standard password prompt",
			questions: []string{"Password: "},
			echos:     []bool{false},
			want:      false,
		},
		{
			name:        "password prompt with MFA keyword in instruction is still filled",
			instruction: "MFA is disabled; sign in with your account password (no token needed).",
			questions:   []string{"Password: "},
			echos:       []bool{false},
			want:        false,
		},
		{
			name:      "passphrase prompt",
			questions: []string{"Passphrase: "},
			echos:     []bool{false},
			want:      false,
		},
		{
			name:      "chinese password prompt",
			questions: []string{"密码："},
			echos:     []bool{false},
			want:      false,
		},
		{
			name:      "german password prompt",
			questions: []string{"Passwort:"},
			echos:     []bool{false},
			want:      false,
		},
		{
			name:      "french password prompt",
			questions: []string{"Mot de passe :"},
			echos:     []bool{false},
			want:      false,
		},
		{
			name:      "japanese password prompt",
			questions: []string{"パスワード:"},
			echos:     []bool{false},
			want:      false,
		},
		{
			name:      "pin does not match inside typing",
			questions: []string{"Continue typing your secret:"},
			echos:     []bool{false},
			want:      false,
		},
		{
			name:      "user host password prompt",
			questions: []string{"alice@example's password: "},
			echos:     []bool{false},
			want:      false,
		},
		{
			name:      "first-round PIN prompt aborts",
			questions: []string{"PIN:"},
			echos:     []bool{false},
			want:      true,
		},
		{
			name:      "verification code prompt aborts",
			questions: []string{"Verification code:"},
			echos:     []bool{false},
			want:      true,
		},
		{
			name:      "totp token prompt aborts",
			questions: []string{"Enter TOTP token:"},
			echos:     []bool{false},
			want:      true,
		},
		{
			name:      "one-time prompt aborts",
			questions: []string{"One-time password:"},
			echos:     []bool{false},
			want:      true,
		},
		{
			name:      "duo prompt aborts",
			questions: []string{"Duo passcode:"},
			echos:     []bool{false},
			want:      true,
		},
		{
			name:      "yubikey prompt aborts",
			questions: []string{"Touch YubiKey:"},
			echos:     []bool{false},
			want:      true,
		},
		{
			name:      "2fa prompt aborts",
			questions: []string{"2FA:"},
			echos:     []bool{false},
			want:      true,
		},
		{
			name:      "mfa prompt aborts",
			questions: []string{"MFA:"},
			echos:     []bool{false},
			want:      true,
		},
		{
			name:      "chinese dynamic token prompt aborts",
			questions: []string{"请输入动态口令："},
			echos:     []bool{false},
			want:      true,
		},
		{
			name:         "second round new password prompt aborts",
			questions:    []string{"New password: "},
			echos:        []bool{false},
			passwordSent: true,
			want:         true,
		},
		{
			name:         "second round code after password already sent aborts",
			questions:    []string{"Code: "},
			echos:        []bool{false},
			passwordSent: true,
			want:         true,
		},
		{
			name:      "multiple questions at once abort",
			questions: []string{"Password: ", "Verification code: "},
			echos:     []bool{false, false},
			want:      true,
		},
		{
			name:      "echoed password prompt aborts",
			questions: []string{"Password: "},
			echos:     []bool{true},
			want:      true,
		},
		{
			name:      "otp prompt aborts",
			questions: []string{"Enter OTP: "},
			echos:     []bool{false},
			want:      true,
		},
		{
			name:      "chinese verification code prompt aborts",
			questions: []string{"请输入验证码："},
			echos:     []bool{false},
			want:      true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := isInteractiveChallenge(tc.instruction, tc.questions, tc.echos, tc.passwordSent)
			if got != tc.want {
				t.Fatalf("isInteractiveChallenge(%q, %v, %v, %v) = %v, want %v",
					tc.instruction, tc.questions, tc.echos, tc.passwordSent, got, tc.want)
			}
		})
	}
}

func startKeyboardInteractiveServer(t *testing.T, cb func(conn ssh.ConnMetadata, client ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error)) int {
	t.Helper()
	_, sk, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(sk)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{
		KeyboardInteractiveCallback: cb,
	}
	cfg.AddHostKey(signer)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(nc net.Conn) {
				defer nc.Close()
				sc, chans, reqs, err := ssh.NewServerConn(nc, cfg)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(reqs)
				for ch := range chans {
					_ = ch.Reject(ssh.Prohibited, "test")
				}
				_ = sc.Wait()
			}(c)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

func TestDialInteractiveAuthRequired(t *testing.T) {
	guard := loopbackGuard()

	t.Run("single password round succeeds", func(t *testing.T) {
		port := startKeyboardInteractiveServer(t, func(conn ssh.ConnMetadata, client ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
			ans, err := client("", "", []string{"Password: "}, []bool{false})
			if err != nil || len(ans) != 1 || ans[0] != "secret" {
				return nil, errors.New("denied")
			}
			return nil, nil
		})
		res, err := Dial(context.Background(), guard, Target{
			Address: "127.0.0.1", Port: port, User: "alice", Password: "secret",
		})
		if err != nil {
			t.Fatalf("expected normal keyboard-interactive password login to succeed, got %v", err)
		}
		res.Client.Close()
	})

	t.Run("password plus second OTP round reports ErrInteractiveAuthRequired", func(t *testing.T) {
		var secondRoundReceived atomic.Bool
		port := startKeyboardInteractiveServer(t, func(conn ssh.ConnMetadata, client ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
			ans, err := client("", "", []string{"Password: "}, []bool{false})
			if err != nil || len(ans) != 1 || ans[0] != "secret" {
				return nil, errors.New("denied")
			}
			otpAns, err := client("", "", []string{"Verification code: "}, []bool{false})
			if err == nil && len(otpAns) > 0 && otpAns[0] != "" {
				secondRoundReceived.Store(true)
			}
			return nil, errors.New("denied")
		})
		_, err := Dial(context.Background(), guard, Target{
			Address: "127.0.0.1", Port: port, User: "alice", Password: "secret",
		})
		if !errors.Is(err, ErrInteractiveAuthRequired) {
			t.Fatalf("expected ErrInteractiveAuthRequired, got %v", err)
		}
		if secondRoundReceived.Load() {
			t.Fatal("password must not be sent as an answer to a second OTP challenge round")
		}
	})

	t.Run("password round with MFA text in instruction succeeds", func(t *testing.T) {
		port := startKeyboardInteractiveServer(t, func(conn ssh.ConnMetadata, client ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
			ans, err := client("SSH Login (MFA)", "MFA is disabled; enter your password", []string{"Password: "}, []bool{false})
			if err != nil || len(ans) != 1 || ans[0] != "secret" {
				return nil, errors.New("denied")
			}
			return nil, nil
		})
		res, err := Dial(context.Background(), guard, Target{
			Address: "127.0.0.1", Port: port, User: "alice", Password: "secret",
		})
		if err != nil {
			t.Fatalf("expected password prompt with MFA instruction to succeed, got %v", err)
		}
		res.Client.Close()
	})

	t.Run("first-round PIN challenge reports ErrInteractiveAuthRequired without sending password", func(t *testing.T) {
		var received atomic.Bool
		port := startKeyboardInteractiveServer(t, func(conn ssh.ConnMetadata, client ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
			ans, err := client("", "", []string{"PIN: "}, []bool{false})
			if err == nil && len(ans) > 0 && ans[0] != "" {
				received.Store(true)
			}
			return nil, errors.New("denied")
		})
		_, err := Dial(context.Background(), guard, Target{
			Address: "127.0.0.1", Port: port, User: "alice", Password: "secret",
		})
		if !errors.Is(err, ErrInteractiveAuthRequired) {
			t.Fatalf("expected ErrInteractiveAuthRequired, got %v", err)
		}
		if received.Load() {
			t.Fatal("password must not be sent to a PIN prompt")
		}
	})

	t.Run("first-round OTP challenge reports ErrInteractiveAuthRequired without sending password", func(t *testing.T) {
		var received atomic.Bool
		port := startKeyboardInteractiveServer(t, func(conn ssh.ConnMetadata, client ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
			ans, err := client("", "", []string{"Verification code: "}, []bool{false})
			if err == nil && len(ans) > 0 && ans[0] != "" {
				received.Store(true)
			}
			return nil, errors.New("denied")
		})
		_, err := Dial(context.Background(), guard, Target{
			Address: "127.0.0.1", Port: port, User: "alice", Password: "secret",
		})
		if !errors.Is(err, ErrInteractiveAuthRequired) {
			t.Fatalf("expected ErrInteractiveAuthRequired, got %v", err)
		}
		if received.Load() {
			t.Fatal("password must not be sent to a verification code prompt")
		}
	})
}

func TestJumpErrorThroughDistinguishesHops(t *testing.T) {
	jumpSrv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	guard := loopbackGuard()
	ctx := context.Background()

	// Closed port helper
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedPort := ln.Addr().(*net.TCPAddr).Port
	ln.Close()

	cases := []struct {
		name        string
		target      Target
		wantThrough bool
	}{
		{
			name: "hop 1 jump host port refused",
			target: Target{
				Address: "127.0.0.1", Port: 22, User: "bob", Password: "bob",
				Jump: &Target{Address: "127.0.0.1", Port: closedPort, User: "alice", Password: "alice-pass"},
			},
			wantThrough: false,
		},
		{
			name: "hop 1 jump host auth refused",
			target: Target{
				Address: "127.0.0.1", Port: 22, User: "bob", Password: "bob",
				Jump: &Target{Address: "127.0.0.1", Port: jumpSrv.Addr.Port, User: "alice", Password: "wrong"},
			},
			wantThrough: false,
		},
		{
			name: "hop 2 target port refused from jump host",
			target: Target{
				Address: "127.0.0.1", Port: closedPort, User: "bob", Password: "bob",
				Jump: &Target{Address: "127.0.0.1", Port: jumpSrv.Addr.Port, User: "alice", Password: "alice-pass"},
			},
			wantThrough: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Dial(ctx, guard, tc.target)
			var je *JumpError
			if !errors.As(err, &je) {
				t.Fatalf("expected *JumpError, got %v", err)
			}
			if je.Through != tc.wantThrough {
				t.Fatalf("JumpError.Through = %v, want %v (err=%v)", je.Through, tc.wantThrough, err)
			}
		})
	}
}
