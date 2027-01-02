// Package sshx opens SSH connections to target hosts on behalf of a user.
package sshx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/netguard"
)

// HostKeyChangedError means the target presented a different key than the one
// pinned on first use. The connection is refused until the owner accepts it.
type HostKeyChangedError struct {
	Expected string
	Got      string
}

func (e *HostKeyChangedError) Error() string {
	return fmt.Sprintf("host key changed: expected %s, got %s", e.Expected, e.Got)
}

// HostKeyUnknownError means the target has no pinned key yet and the caller
// required explicit first-use fingerprint verification before sending credentials.
type HostKeyUnknownError struct {
	Got     string
	KeyType string
}

func (e *HostKeyUnknownError) Error() string {
	return fmt.Sprintf("host key not yet trusted: %s", e.Got)
}

// Pinned is the key recorded for a host, or nil on first use.
type Pinned struct {
	KeyType     string
	KeyData     []byte
	Fingerprint string
}

type Target struct {
	Address string
	Port    int
	User    string

	Password   string // used for password and keyboard-interactive auth
	PrivateKey []byte // PEM / OpenSSH private key
	Passphrase []byte

	Pinned *Pinned
	// Accept is a fingerprint the user explicitly accepted after a key change.
	// A different key than the pinned one is allowed only if it matches exactly.
	Accept string
	// Verify, when set, makes the trust decision during the handshake, before
	// any credential is sent; it replaces the Pinned/Accept comparison.
	Verify func(seen *Pinned) error

	// ProbeOnly: no credential is sent — only SSH's "none" method is tried —
	// and its being refused is the host reached as far as signing in (a check
	// of a host whose password is asked each time: ProbeError). Set by the
	// host check only.
	ProbeOnly bool

	// RequireKeySign, when true with PrivateKey set, fails the dial with
	// ErrKeyNotChallenged if the SSH handshake succeeds without invoking the
	// private key signer (e.g. a server accepting SSH "none" auth).
	RequireKeySign bool

	// Jump, when set, is the host this one is reached through: the gateway
	// connects to it, and from there to Address:Port. The network guard
	// applies to the jump host's address; the second hop starts on the jump
	// host and is only refused addresses that are never a host
	// (netguard.CheckLiteral).
	Jump *Target
}

// JumpError is a failure to connect to the jump host, or through it. Its
// text is fixed by kind: what the jump host said (it may echo what it was
// sent) is never part of it; Err keeps the cause for errors.Is and As.
// Through is false when connecting to the jump host itself failed, and true
// when the jump host was reached but could not reach the target host.
type JumpError struct {
	Err     error
	Through bool
}

func (e *JumpError) Error() string {
	var hk *HostKeyChangedError
	var oc *ssh.OpenChannelError
	switch {
	case errors.As(e.Err, &hk):
		return "jump host: its host key changed"
	case errors.Is(e.Err, ErrAuthFailed):
		return "jump host: it rejected the user name or credential"
	case errors.Is(e.Err, netguard.ErrForbidden):
		return "jump host: its address is not allowed"
	case e.Through || errors.As(e.Err, &oc):
		return "jump host: it could not connect to the host"
	}
	return "jump host: cannot connect to the jump host"
}

func (e *JumpError) Unwrap() error { return e.Err }

// Result carries the key we saw, so the caller can pin it after success.
type Result struct {
	Client   *ssh.Client
	SeenKey  *Pinned
	Replaced bool // the host presented the accepted new key instead of the pinned one
}

var ErrAuthFailed = errors.New("authentication failed")

// ErrAuthNotOffered: the host offered none of the ways of signing in tried —
// a password where it takes keys only, say. It is an ErrAuthFailed.
var ErrAuthNotOffered = fmt.Errorf("%w: the host does not offer this way of signing in", ErrAuthFailed)

// ErrInteractiveAuthRequired: the host asked for an interactive verification
// step (such as a one-time verification code or forced password change) that
// Corral does not support. It is an ErrAuthFailed.
var ErrInteractiveAuthRequired = fmt.Errorf("%w: the host requires interactive authentication", ErrAuthFailed)

// ErrKeyNotChallenged: the host allowed authentication to succeed without
// challenging our private key signer (for example, it accepted SSH "none" auth).
var ErrKeyNotChallenged = fmt.Errorf("%w: the host did not verify the SSH key", ErrAuthFailed)

type trackingSigner struct {
	ssh.Signer
	used *atomic.Bool
}

func (s *trackingSigner) Sign(rand io.Reader, data []byte) (*ssh.Signature, error) {
	s.used.Store(true)
	return s.Signer.Sign(rand, data)
}

type algorithmTrackingSigner struct {
	ssh.AlgorithmSigner
	used *atomic.Bool
}

func (s *algorithmTrackingSigner) Sign(rand io.Reader, data []byte) (*ssh.Signature, error) {
	s.used.Store(true)
	return s.AlgorithmSigner.Sign(rand, data)
}

func (s *algorithmTrackingSigner) SignWithAlgorithm(rand io.Reader, data []byte, algorithm string) (*ssh.Signature, error) {
	s.used.Store(true)
	return s.AlgorithmSigner.SignWithAlgorithm(rand, data, algorithm)
}

func wrapTrackingSigner(signer ssh.Signer, used *atomic.Bool) ssh.Signer {
	if alg, ok := signer.(ssh.AlgorithmSigner); ok {
		return &algorithmTrackingSigner{AlgorithmSigner: alg, used: used}
	}
	return &trackingSigner{Signer: signer, used: used}
}

var errInteractiveAuthAbort = errors.New("interactive authentication required")

// ErrProbed: a ProbeOnly dial reached the host as far as signing in (its key
// seen and decided on, no credential sent). Result has the key seen.
var ErrProbed = errors.New("reached the host up to signing in")

// errHandshakeThroughJump: the handshake with a host reached through a jump
// host failed (what the other side said is not kept).
var errHandshakeThroughJump = errors.New("ssh: handshake failed with the host reached through the jump host")

const dialTimeout = 15 * time.Second

// RekeyThreshold overrides how many bytes pass before SSH re-negotiates keys
// (0 keeps the library default). Tests lower it to exercise key re-exchange.
var RekeyThreshold uint64

func Dial(ctx context.Context, guard *netguard.Guard, t Target) (*Result, error) {
	ctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()

	var auths []ssh.AuthMethod
	var keySignUsed atomic.Bool
	if len(t.PrivateKey) > 0 {
		var signer ssh.Signer
		var err error
		if len(t.Passphrase) > 0 {
			signer, err = ssh.ParsePrivateKeyWithPassphrase(t.PrivateKey, t.Passphrase)
		} else {
			signer, err = ssh.ParsePrivateKey(t.PrivateKey)
		}
		if err != nil {
			return nil, fmt.Errorf("cannot use private key: %w", err)
		}
		if t.RequireKeySign {
			signer = wrapTrackingSigner(signer, &keySignUsed)
		}
		auths = append(auths, ssh.PublicKeys(signer))
	}
	interactiveRequired := false
	passwordSent := false
	if t.Password != "" {
		pw := t.Password
		auths = append(auths,
			ssh.Password(pw),
			// Many servers only offer keyboard-interactive; answer a single
			// non-echoed password prompt, and refuse extra interactive steps
			// (OTP / 2FA / forced password change) instead of silently sending
			// the password to them.
			ssh.KeyboardInteractive(func(_, instruction string, questions []string, echos []bool) ([]string, error) {
				if len(questions) == 0 {
					return nil, nil
				}
				if isInteractiveChallenge(instruction, questions, echos, passwordSent) {
					interactiveRequired = true
					return nil, errInteractiveAuthAbort
				}
				passwordSent = true
				return []string{pw}, nil
			}))
	}
	if len(auths) == 0 && !t.ProbeOnly {
		return nil, errors.New("no credentials available for this host")
	}
	if t.ProbeOnly {
		auths = nil // ("none" alone: nothing of the user's is sent)
	}

	seen := &Pinned{}
	replaced := false
	var verified []byte
	cfg := &ssh.ClientConfig{
		User:    t.User,
		Auth:    auths,
		Timeout: dialTimeout,
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			// The callback also runs on every later key exchange of this
			// connection. Those must present the key verified at connect time;
			// they are not re-decided (the deciding request is long gone).
			if verified != nil {
				if !bytes.Equal(verified, key.Marshal()) {
					return &HostKeyChangedError{Expected: seen.Fingerprint, Got: ssh.FingerprintSHA256(key)}
				}
				return nil
			}
			seen.KeyType = key.Type()
			seen.KeyData = key.Marshal()
			seen.Fingerprint = ssh.FingerprintSHA256(key)
			if t.Verify != nil {
				if err := t.Verify(seen); err != nil {
					return err
				}
				verified = seen.KeyData
				return nil
			}
			if t.Pinned != nil && !bytes.Equal(t.Pinned.KeyData, seen.KeyData) {
				if t.Accept != "" && t.Accept == seen.Fingerprint {
					replaced = true
					verified = seen.KeyData
					return nil
				}
				return &HostKeyChangedError{Expected: t.Pinned.Fingerprint, Got: seen.Fingerprint}
			}
			verified = seen.KeyData
			return nil
		},
		// Prefer modern algorithms but keep RSA for older servers.
		HostKeyAlgorithms: nil,
	}
	cfg.RekeyThreshold = RekeyThreshold

	var conn net.Conn
	var jump *ssh.Client
	if t.Jump != nil {
		if t.Jump.Jump != nil {
			return nil, &JumpError{Err: errors.New("a jump host cannot itself be reached through another")}
		}
		if err := netguard.CheckLiteral(t.Address); err != nil {
			return nil, err
		}
		jr, err := Dial(ctx, guard, *t.Jump)
		if err != nil {
			return nil, &JumpError{Err: err, Through: false}
		}
		jump = jr.Client
		ch, err := jump.DialContext(ctx, "tcp", net.JoinHostPort(t.Address, strconv.Itoa(t.Port)))
		if err != nil {
			jump.Close()
			return nil, &JumpError{Err: fmt.Errorf("cannot reach %s from the jump host: %w", t.Address, err), Through: true}
		}
		conn = &jumpConn{Conn: ch, jump: jump}
	} else {
		var err error
		conn, err = guard.DialTCP(ctx, t.Address, t.Port)
		if err != nil {
			return nil, err
		}
	}
	closeAll := func() { conn.Close() } // (through a jump host: both, the jump connection first)
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	// Cancelling (sign-out, disable) during the handshake closes the socket at once.
	stop := context.AfterFunc(ctx, closeAll)
	c, chans, reqs, err := ssh.NewClientConn(conn, net.JoinHostPort(t.Address, strconv.Itoa(t.Port)), cfg)
	if !stop() && err == nil {
		c.Close()
		closeAll()
		return nil, ctx.Err()
	}
	if err != nil {
		closeAll()
		var hk *HostKeyChangedError
		if errors.As(err, &hk) {
			return nil, hk
		}
		var hku *HostKeyUnknownError
		if errors.As(err, &hku) {
			return nil, hku
		}
		if verified != nil && interactiveRequired {
			return nil, ErrInteractiveAuthRequired
		}
		// (Signing in refused only once the host's key was decided on: what a
		// host says before that, or as its own disconnect, is not taken for it.)
		if verified != nil && isAuthError(err) {
			if t.ProbeOnly {
				return &Result{SeenKey: seen}, ErrProbed
			}
			if notOffered(err) {
				return nil, ErrAuthNotOffered
			}
			return nil, ErrAuthFailed
		}
		if jump != nil {
			// Through a jump host, the other side of this handshake may be the
			// jump host itself, which could put what it was sent into its
			// messages: none of them is passed on.
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, errHandshakeThroughJump
		}
		return nil, err
	}
	if t.RequireKeySign && len(t.PrivateKey) > 0 && !keySignUsed.Load() {
		c.Close()
		closeAll()
		return nil, ErrKeyNotChallenged
	}
	_ = conn.SetDeadline(time.Time{})
	client := ssh.NewClient(c, chans, reqs)
	go keepalive(client, keepaliveInterval, keepaliveTimeout, keepaliveMaxMisses)
	if jump != nil {
		// The connection through the jump host lives as long as both: the
		// jump connection ending ends it, and it ending (closed here, or by
		// the host) closes the jump one.
		go func() {
			client.Wait()
			jump.Close()
		}()
		go func() {
			jump.Wait()
			client.Close()
		}()
	}
	return &Result{Client: client, SeenKey: seen, Replaced: replaced}, nil
}

// isAuthError: signing in refused. (Also x/crypto's "unexpected message type
// 51 (expected 60)": an OpenSSH answering a keyboard-interactive try, after a
// password refused, with SSH_MSG_USERAUTH_FAILURE itself — seen against the
// corral-sshd container, 11-18 — which it otherwise calls a failed handshake.)
func isAuthError(err error) bool {
	if err == nil {
		return false
	}
	b := []byte(err.Error())
	// (A disconnect's own words are the host's: never taken for x/crypto's.)
	if bytes.Contains(b, []byte("ssh: disconnect, reason")) {
		return false
	}
	return bytes.Contains(b, []byte("unable to authenticate")) || bytes.Contains(b, []byte("unexpected message type 51 (expected 60)"))
}

// notOffered: of what was tried, the host took none for a try (x/crypto
// tries only what the host lists, and says it attempted "none" alone).
func notOffered(err error) bool {
	return bytes.Contains([]byte(err.Error()), []byte("attempted methods [none]"))
}

// verificationCodeWordRE matches ASCII verification-code / MFA challenge terms
// on word boundaries so substrings like "pin" inside "typing" do not match.
var verificationCodeWordRE = regexp.MustCompile(`(?i)\b(?:code|otp|token|pin|verification|one-time|2fa|mfa|duo|yubikey)\b`)

// isVerificationCodePrompt reports whether a single keyboard-interactive
// question looks like a verification-code / MFA prompt rather than a password.
func isVerificationCodePrompt(q string) bool {
	return verificationCodeWordRE.MatchString(q) ||
		strings.Contains(q, "验证码") ||
		strings.Contains(q, "动态口令")
}

// isInteractiveChallenge reports whether a non-empty keyboard-interactive round
// should be aborted instead of answered with the password. Only a first-round,
// single, non-echoed prompt that does not look like a verification code is
// answered (so localized password prompts such as "Passwort:", "Mot de passe :",
// or "パスワード:" continue to work); verification-code prompts, multiple
// questions, echoed prompts, and any second or later round are refused
// regardless of instruction or name text.
func isInteractiveChallenge(_ string, questions []string, echos []bool, passwordSent bool) bool {
	if passwordSent || len(questions) != 1 || len(echos) != 1 || echos[0] {
		return true
	}
	return isVerificationCodePrompt(questions[0])
}

// keepalive probes the server and closes the client when it stops answering, so
// a dead network path surfaces as a closed session instead of a silent hang.
// With a 15s interval, 10s reply timeout, and 3 consecutive misses, a dead
// connection (host sleep or network loss) is detected within 55s (< 60s).
var (
	keepaliveInterval  = 15 * time.Second
	keepaliveTimeout   = 10 * time.Second
	keepaliveMaxMisses = 3
)

func keepalive(c *ssh.Client, interval, timeout time.Duration, maxMisses int) {
	closed := make(chan struct{})
	go func() {
		_ = c.Wait()
		close(closed)
	}()
	t := time.NewTicker(interval)
	defer t.Stop()
	misses := 0
	for {
		select {
		case <-closed:
			return
		case <-t.C:
		}
		errc := make(chan error, 1)
		go func() {
			_, _, err := c.SendRequest("keepalive@openssh.com", true, nil)
			errc <- err
		}()
		select {
		case <-closed:
			return
		case err := <-errc:
			if err != nil {
				misses++
			} else {
				misses = 0
			}
		case <-time.After(timeout):
			misses++
		}
		if misses >= maxMisses {
			c.Close()
			return
		}
	}
}

// QuoteShell single-quotes s for a POSIX shell. Remote commands are built only
// from constants and values passed through this function.
func QuoteShell(s string) string {
	var b bytes.Buffer
	b.WriteByte('\'')
	for _, r := range []byte(s) {
		if r == '\'' {
			b.WriteString(`'\''`)
		} else {
			b.WriteByte(r)
		}
	}
	b.WriteByte('\'')
	return b.String()
}

// jumpConn is the connection to a host through a jump host: closing it
// closes the jump connection first, so that a jump host that does not
// answer cannot hold the close (or a cancelled handshake) up.
type jumpConn struct {
	net.Conn
	jump *ssh.Client
}

func (c *jumpConn) Close() error {
	c.jump.Close()
	return c.Conn.Close()
}
