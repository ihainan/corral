package agent

import (
	"context"
	"errors"
	"net"
	"net/http"
	"syscall"
	"time"

	"github.com/coder/websocket"
)

// dialCodexUnixWebSocket opens the WebSocket of the per-user Codex app-server
// daemon on its resolved unix control socket. It is the one reviewed place in
// host code that imports net/http (TestHostCodeStaticConstraints): the
// WebSocket library takes an *http.Client for its handshake, and this client's
// only transport dials sockPath over "unix", whatever host the URL names, so it
// can reach nothing but that socket. When checkUID is true, SO_PEERCRED is also
// verified against uid on the connected unix socket before the HTTP upgrade.
func dialCodexUnixWebSocket(ctx context.Context, sockPath string, timeout time.Duration, checkUID bool, uid uint32) (*websocket.Conn, error) {
	dialCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	nd := &net.Dialer{Timeout: timeout}
	client := &http.Client{
		Transport: &http.Transport{
			Proxy: nil,
			DialContext: func(dctx context.Context, _, _ string) (net.Conn, error) {
				conn, err := nd.DialContext(dctx, "unix", sockPath)
				if err != nil {
					return nil, err
				}
				if checkUID {
					if err := verifyUnixPeerUID(conn, uid); err != nil {
						_ = conn.Close()
						return nil, err
					}
				}
				return conn, nil
			},
			DialTLSContext: func(context.Context, string, string) (net.Conn, error) {
				return nil, errNoTLSToCodexSocket
			},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	ws, _, err := websocket.Dial(dialCtx, "ws://localhost/", &websocket.DialOptions{HTTPClient: client})
	return ws, err
}

func verifyUnixPeerUID(conn net.Conn, wantUID uint32) error {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return errors.New("codex control connection is not a unix socket")
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return err
	}
	var (
		ucred   *syscall.Ucred
		sockErr error
	)
	if err := raw.Control(func(fd uintptr) {
		ucred, sockErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return err
	}
	if sockErr != nil {
		return sockErr
	}
	if ucred == nil || ucred.Uid != wantUID {
		return errors.New("codex control socket peer not owned by user")
	}
	return nil
}

var errNoTLSToCodexSocket = &net.OpError{Op: "dial", Net: "unix", Err: errNoTLS{}}

type errNoTLS struct{}

func (errNoTLS) Error() string { return "codex control socket is plain unix; no TLS dial" }
