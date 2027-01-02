package web

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestGuardVersionHeader(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	member := h.member(admin, "alice")

	prevVer := Version
	Version = "v1.2.3-test"
	t.Cleanup(func() { Version = prevVer })

	doRaw := func(c *client, method, path string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, h.ts.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Origin", h.cfg.Origin())
		if c != nil && c.cookie != "" {
			req.AddCookie(&http.Cookie{Name: h.srv.cookieName(), Value: c.cookie})
		}
		res, err := h.ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = res.Body.Close() })
		return res
	}

	// Verify apiBootstrap returns the same Version value in JSON and omits the header (Public route).
	boot := admin.do("GET", "/api/bootstrap", nil).json()
	if boot["version"] != Version {
		t.Fatalf("bootstrap version = %v, want %q", boot["version"], Version)
	}
	for _, tc := range []struct {
		name   string
		client *client
		path   string
	}{
		{name: "public bootstrap unauthenticated", client: nil, path: "/api/bootstrap"},
		{name: "public bootstrap signed in", client: admin, path: "/api/bootstrap"},
		{name: "public invite unauthenticated", client: nil, path: "/api/invites/nonexistent"},
	} {
		res := doRaw(tc.client, "GET", tc.path)
		if got := res.Header.Get("X-Corral-Version"); got != "" {
			t.Fatalf("%s: expected no X-Corral-Version header on Public route, got %q", tc.name, got)
		}
	}

	// SignedIn route with signed-in member carries X-Corral-Version.
	resMe := doRaw(member, "GET", "/api/me")
	if resMe.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/me status = %d, want 200", resMe.StatusCode)
	}
	if got := resMe.Header.Get("X-Corral-Version"); got != Version {
		t.Fatalf("GET /api/me X-Corral-Version = %q, want %q", got, Version)
	}

	// SignedIn route without session (401) must not leak X-Corral-Version.
	resUnauth := doRaw(nil, "GET", "/api/me")
	if resUnauth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET /api/me status = %d, want 401", resUnauth.StatusCode)
	}
	if got := resUnauth.Header.Get("X-Corral-Version"); got != "" {
		t.Fatalf("unauthenticated GET /api/me: expected no X-Corral-Version header, got %q", got)
	}

	// AdminOnly route with admin carries X-Corral-Version.
	resAdmin := doRaw(admin, "GET", "/api/admin/users")
	if resAdmin.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/admin/users status = %d, want 200", resAdmin.StatusCode)
	}
	if got := resAdmin.Header.Get("X-Corral-Version"); got != Version {
		t.Fatalf("GET /api/admin/users X-Corral-Version = %q, want %q", got, Version)
	}

	// AdminOnly route with non-admin member (403) does not carry X-Corral-Version.
	resForbidden := doRaw(member, "GET", "/api/admin/users")
	if resForbidden.StatusCode != http.StatusForbidden {
		t.Fatalf("member GET /api/admin/users status = %d, want 403", resForbidden.StatusCode)
	}
	if got := resForbidden.Header.Get("X-Corral-Version"); got != "" {
		t.Fatalf("member GET /api/admin/users: expected no X-Corral-Version header, got %q", got)
	}

	// WebSocket upgrade on a SignedIn route still completes cleanly.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(h.ts.URL, "http") + "/api/events/ws"
	hdr := http.Header{}
	hdr.Set("Origin", h.cfg.Origin())
	hdr.Set("Cookie", h.srv.cookieName()+"="+member.cookie)
	wsConn, wsResp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: hdr})
	if err != nil {
		t.Fatalf("WebSocket dial /api/events/ws failed: %v", err)
	}
	_ = wsConn.Close(websocket.StatusNormalClosure, "done")
	if wsResp != nil && wsResp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("WebSocket handshake status = %d, want 101", wsResp.StatusCode)
	}
}

func TestEventsWSCoverVersion(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	member := h.member(admin, "bob")

	prevVer := Version
	t.Cleanup(func() { Version = prevVer })

	readInitialCover := func(t *testing.T) map[string]any {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		wsURL := "ws" + strings.TrimPrefix(h.ts.URL, "http") + "/api/events/ws"
		hdr := http.Header{}
		hdr.Set("Origin", h.cfg.Origin())
		hdr.Set("Cookie", h.srv.cookieName()+"="+member.cookie)
		wsConn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: hdr})
		if err != nil {
			t.Fatalf("WebSocket dial /api/events/ws failed: %v", err)
		}
		defer wsConn.Close(websocket.StatusNormalClosure, "done")

		_, data, err := wsConn.Read(ctx)
		if err != nil {
			t.Fatalf("read initial cover frame failed: %v", err)
		}
		var raw map[string]any
		if err := json.Unmarshal(data, &raw); err != nil {
			t.Fatalf("unmarshal cover frame %q: %v", string(data), err)
		}
		if raw["t"] != "cover" {
			t.Fatalf("initial frame t = %v, want \"cover\"", raw["t"])
		}
		return raw
	}

	Version = "v1.2.3-ws-test"
	withVer := readInitialCover(t)
	if got, ok := withVer["version"].(string); !ok || got != Version {
		t.Fatalf("cover frame version = %#v, want %q", withVer["version"], Version)
	}

	Version = ""
	withoutVer := readInitialCover(t)
	if _, exists := withoutVer["version"]; exists {
		t.Fatalf("cover frame with empty Version must omit version key, got %#v", withoutVer["version"])
	}
}
