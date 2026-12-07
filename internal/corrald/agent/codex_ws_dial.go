package agent

import (
	"context"
	"net"
	"net/http"
	"time"

	"github.com/coder/websocket"
)

// dialCodexUnixWebSocket opens the WebSocket of the per-user Codex app-server
// daemon on its unix control socket. It is the one reviewed place in host code
// that imports net/http (TestHostCodeStaticConstraints): the WebSocket library
// takes an *http.Client for its handshake, and this client's only transport
// dials sockPath over "unix", whatever host the URL names, so it can reach
// nothing but that socket. No server, no default client, no other request.
func dialCodexUnixWebSocket(ctx context.Context, sockPath string, timeout time.Duration) (*websocket.Conn, error) {
	dialCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	nd := &net.Dialer{Timeout: timeout}
	client := &http.Client{
		Transport: &http.Transport{
			Proxy: nil,
			DialContext: func(dctx context.Context, _, _ string) (net.Conn, error) {
				return nd.DialContext(dctx, "unix", sockPath)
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

var errNoTLSToCodexSocket = &net.OpError{Op: "dial", Net: "unix", Err: errNoTLS{}}

type errNoTLS struct{}

func (errNoTLS) Error() string { return "codex control socket is plain unix; no TLS dial" }
