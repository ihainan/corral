//go:build linux

package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ocLoopbackClient is the one reviewed place in host code allowed to make HTTP
// requests to the per-user OpenCode 2.x shared service (TestHostCodeStaticConstraints).
// Its dedicated *http.Client disables proxies, disables TLS, rejects redirects,
// enforces timeouts, and its DialContext dials verified loopback IPs only.
type ocLoopbackClient struct {
	client *http.Client
}

type ocVerifyPIDKey struct{}

func withOpenCodeVerifyPID(ctx context.Context, pid int) context.Context {
	return context.WithValue(ctx, ocVerifyPIDKey{}, pid)
}

var errNoTLSToOpenCodeService = &net.OpError{Op: "dial", Net: "tcp", Err: errOpenCodeNoTLS{}}

type errOpenCodeNoTLS struct{}

func (errOpenCodeNoTLS) Error() string { return "opencode service is plain loopback HTTP; no TLS dial" }

func newOpenCodeLoopbackClient(requestTimeout, dialTimeout, responseHeaderTimeout time.Duration) *ocLoopbackClient {
	return newOpenCodeLoopbackClientWithVerifier(requestTimeout, dialTimeout, responseHeaderTimeout, nil)
}

func newOpenCodeLoopbackClientWithVerifier(
	requestTimeout, dialTimeout, responseHeaderTimeout time.Duration,
	verifyListener func(ip net.IP, port int, wantPID int) error,
) *ocLoopbackClient {
	if dialTimeout <= 0 {
		dialTimeout = 3 * time.Second
	}
	nd := &net.Dialer{Timeout: dialTimeout}
	client := &http.Client{
		Timeout: requestTimeout,
		Transport: &http.Transport{
			Proxy: nil,
			DialContext: func(dctx context.Context, _, addr string) (net.Conn, error) {
				return dialOpenCodeLoopback(dctx, nd, addr, verifyListener)
			},
			DialTLSContext: func(context.Context, string, string) (net.Conn, error) {
				return nil, errNoTLSToOpenCodeService
			},
			ResponseHeaderTimeout: responseHeaderTimeout,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return &ocLoopbackClient{client: client}
}

func dialOpenCodeLoopback(
	ctx context.Context,
	nd *net.Dialer,
	addr string,
	verifyListener func(ip net.IP, port int, wantPID int) error,
) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("invalid opencode loopback address: %w", err)
	}
	portInt, err := strconv.Atoi(port)
	if err != nil || portInt < 1 || portInt > 65535 {
		return nil, errors.New("invalid opencode loopback port")
	}
	lowerHost := strings.ToLower(strings.TrimSpace(host))
	if lowerHost != "127.0.0.1" && lowerHost != "::1" && lowerHost != "localhost" {
		return nil, errors.New("opencode dial refused: non-loopback host")
	}

	var wantPID int
	if verifyListener != nil {
		pid, ok := ctx.Value(ocVerifyPIDKey{}).(int)
		if !ok || pid <= 0 {
			return nil, errors.New("opencode dial refused: missing target service pid")
		}
		wantPID = pid
	}

	var ips []net.IP
	if ip := net.ParseIP(lowerHost); ip != nil {
		if !ip.IsLoopback() {
			return nil, errors.New("opencode dial refused: IP is not loopback")
		}
		ips = []net.IP{ip}
	} else {
		addrs, err := net.DefaultResolver.LookupIPAddr(ctx, lowerHost)
		if err != nil {
			return nil, err
		}
		if len(addrs) == 0 {
			return nil, errors.New("opencode dial refused: localhost resolved to no addresses")
		}
		for _, a := range addrs {
			if !a.IP.IsLoopback() {
				return nil, errors.New("opencode dial refused: localhost resolved to non-loopback IP")
			}
			ips = append(ips, a.IP)
		}
	}

	var lastErr error
	for _, ip := range ips {
		if !ip.IsLoopback() {
			return nil, errors.New("opencode dial refused: IP is not loopback")
		}
		if verifyListener != nil {
			if err := verifyListener(ip, portInt, wantPID); err != nil {
				lastErr = err
				continue
			}
		}
		conn, err := nd.DialContext(ctx, "tcp", net.JoinHostPort(ip.String(), port))
		if err != nil {
			lastErr = err
			continue
		}
		tcpAddr, ok := conn.RemoteAddr().(*net.TCPAddr)
		if !ok || tcpAddr == nil || !tcpAddr.IP.IsLoopback() {
			_ = conn.Close()
			return nil, errors.New("opencode dial refused: peer address is not loopback")
		}
		if verifyListener != nil {
			if err := verifyListener(tcpAddr.IP, tcpAddr.Port, wantPID); err != nil {
				_ = conn.Close()
				return nil, err
			}
		}
		return conn, nil
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, errors.New("opencode loopback dial failed")
}

// parseLoopbackHTTPURL validates that raw is an http:// URL targeting
// 127.0.0.1, ::1, or localhost with no userinfo, query, or fragment.
func parseLoopbackHTTPURL(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u == nil {
		return "", false
	}
	if u.Scheme != "http" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	if host != "127.0.0.1" && host != "::1" && host != "localhost" {
		return "", false
	}
	if portStr := u.Port(); portStr != "" {
		if p, err := strconv.Atoi(portStr); err != nil || p < 1 || p > 65535 {
			return "", false
		}
	}
	base := &url.URL{
		Scheme: "http",
		Host:   u.Host,
	}
	return base.String(), true
}

func (c *ocLoopbackClient) doJSON(ctx context.Context, baseURL, password, method, path string, reqBody []byte, maxRespBytes int64) (int, []byte, error) {
	cleanBase, ok := parseLoopbackHTTPURL(baseURL)
	if !ok {
		return 0, nil, errors.New("opencode service url is not loopback http")
	}
	if !strings.HasPrefix(path, "/") {
		return 0, nil, errors.New("opencode request path must start with /")
	}
	var bodyReader io.Reader
	if reqBody != nil {
		bodyReader = bytes.NewReader(reqBody)
	}
	req, err := http.NewRequestWithContext(ctx, method, cleanBase+path, bodyReader)
	if err != nil {
		return 0, nil, err
	}
	if password != "" {
		req.SetBasicAuth("opencode", password)
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	if maxRespBytes <= 0 {
		maxRespBytes = ocMaxResponseBytes
	}
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxRespBytes))
	if readErr != nil {
		return resp.StatusCode, nil, readErr
	}
	return resp.StatusCode, data, nil
}

func (c *ocLoopbackClient) openStream(ctx context.Context, baseURL, password, path string) (int, io.ReadCloser, error) {
	cleanBase, ok := parseLoopbackHTTPURL(baseURL)
	if !ok {
		return 0, nil, errors.New("opencode service url is not loopback http")
	}
	if !strings.HasPrefix(path, "/") {
		return 0, nil, errors.New("opencode stream path must start with /")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cleanBase+path, nil)
	if err != nil {
		return 0, nil, err
	}
	if password != "" {
		req.SetBasicAuth("opencode", password)
	}
	req.Header.Set("Accept", "text/event-stream")
	resp, err := c.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// Close immediately instead of draining resp.Body: the stream client
		// has no overall request timeout, so a wedged non-2xx body would hang
		// the bridge indefinitely.
		_ = resp.Body.Close()
		return resp.StatusCode, nil, fmt.Errorf("opencode %s status %d", path, resp.StatusCode)
	}
	return resp.StatusCode, resp.Body, nil
}
