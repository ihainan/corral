package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPublicURLNormalizationAndValidation(t *testing.T) {
	t.Setenv("CORRAL_MASTER_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	t.Setenv("CORRAL_FORWARD_DOMAIN", "")
	t.Setenv("CORRAL_EXTRA_URLS", "")

	valid := []struct {
		name       string
		raw        string
		wantOrigin string
		wantHost   string
	}{
		{name: "uppercase host", raw: "https://SSH.Example.COM", wantOrigin: "https://ssh.example.com", wantHost: "ssh.example.com"},
		{name: "uppercase host with default port and slash", raw: "HTTPS://SSH.Example.com:443/", wantOrigin: "https://ssh.example.com", wantHost: "ssh.example.com"},
		{name: "leading zero default port", raw: "https://SSH.Example.com:0443", wantOrigin: "https://ssh.example.com", wantHost: "ssh.example.com"},
		{name: "leading zero custom port", raw: "https://SSH.Example.com:08443", wantOrigin: "https://ssh.example.com:8443", wantHost: "ssh.example.com"},
		{name: "ipv6 canonicalized", raw: "https://[2001:0db8:0:0:0:0:0:1]:443/", wantOrigin: "https://[2001:db8::1]", wantHost: "2001:db8::1"},
		{name: "http loopback", raw: "http://127.0.0.1:8080/", wantOrigin: "http://127.0.0.1:8080", wantHost: "127.0.0.1"},
		{name: "punycode", raw: "https://XN--FSQU00A.XN--0ZWM56D", wantOrigin: "https://xn--fsqu00a.xn--0zwm56d", wantHost: "xn--fsqu00a.xn--0zwm56d"},
		{name: "0x-prefixed TLD", raw: "https://ssh.0xlab", wantOrigin: "https://ssh.0xlab", wantHost: "ssh.0xlab"},
		{name: "0x-prefixed uppercase TLD", raw: "https://PORTS.0XLAB:8443/", wantOrigin: "https://ports.0xlab:8443", wantHost: "ports.0xlab"},
	}
	for _, tc := range valid {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			t.Setenv("CORRAL_PUBLIC_URL", tc.raw)
			c, err := Load()
			if err != nil {
				t.Fatalf("Load(%q): unexpected error: %v", tc.raw, err)
			}
			if c.Origin() != tc.wantOrigin {
				t.Errorf("Origin() = %q, want %q", c.Origin(), tc.wantOrigin)
			}
			if !c.SameSite(tc.wantOrigin) {
				t.Errorf("SameSite(%q) = false, want true", tc.wantOrigin)
			}
			if c.PublicURL.Hostname() != tc.wantHost {
				t.Errorf("PublicURL.Hostname() = %q, want %q", c.PublicURL.Hostname(), tc.wantHost)
			}
		})
	}

	invalid := []struct {
		name        string
		raw         string
		wantContain string
	}{
		{name: "subpath", raw: "https://example.com/corral", wantContain: "subdomain"},
		{name: "nested subpath", raw: "https://example.com/a/b", wantContain: "path"},
		{name: "query string", raw: "https://example.com/?a=1", wantContain: "query"},
		{name: "empty query", raw: "https://example.com/?", wantContain: "query"},
		{name: "fragment", raw: "https://example.com/#frag", wantContain: "fragment"},
		{name: "credentials", raw: "https://user:pass@example.com", wantContain: "credentials"},
		{name: "non-ascii host", raw: "https://例子.测试", wantContain: "xn--"},
		{name: "bad port", raw: "https://example.com:99999", wantContain: "port"},
		{name: "ipv4 in ipv6", raw: "https://[::ffff:192.0.2.1]", wantContain: "IPv4"},
		{name: "all-digit last label shorthand IP", raw: "https://127.1", wantContain: "host name"},
		{name: "all-digit last label", raw: "https://ssh.1234", wantContain: "host name"},
	}
	for _, tc := range invalid {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			t.Setenv("CORRAL_PUBLIC_URL", tc.raw)
			if _, err := Load(); err == nil {
				t.Fatalf("Load(%q): expected error, got nil", tc.raw)
			} else if !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(tc.wantContain)) {
				t.Errorf("Load(%q): err = %q, want substring %q", tc.raw, err.Error(), tc.wantContain)
			}
		})
	}
}

func TestForwardDomainValidation(t *testing.T) {
	t.Setenv("CORRAL_MASTER_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	t.Setenv("CORRAL_PUBLIC_URL", "https://ssh.example.com")
	t.Setenv("CORRAL_EXTRA_URLS", "")

	valid := []struct {
		raw  string
		want string
	}{
		{"", ""},
		{"ports.example.com", "ports.example.com"},
		{".ports.example.com", "ports.example.com"},
		{"  PORTS.Example.COM  ", "ports.example.com"},
		{"fwd.test", "fwd.test"},
		{"ports.0xlab", "ports.0xlab"},
		{".PORTS.0XLAB", "ports.0xlab"},
		{"0xlab", "0xlab"},
	}
	for _, tc := range valid {
		t.Run("valid/"+tc.raw, func(t *testing.T) {
			t.Setenv("CORRAL_FORWARD_DOMAIN", tc.raw)
			c, err := Load()
			if err != nil {
				t.Fatalf("Load(CORRAL_FORWARD_DOMAIN=%q): %v", tc.raw, err)
			}
			if c.ForwardDomain != tc.want {
				t.Errorf("ForwardDomain = %q, want %q", c.ForwardDomain, tc.want)
			}
		})
	}

	invalid := []string{
		"*.ports.example.com",
		"https://ports.example.com",
		"http://ports.example.com",
		"ports.example.com:8443",
		"ports.example.com/sub",
		"ports.example.com?a=1",
		"127.0.0.1",
		"::1",
		"[::1]",
		"127.1",
		"0x7f.0.0.1",
		"ports.1234",
		"ports.example.com.",
		"..ports.example.com",
		"bad_label.example.com",
		"例子.测试",
		".",
	}
	for _, bad := range invalid {
		t.Run("invalid/"+bad, func(t *testing.T) {
			t.Setenv("CORRAL_FORWARD_DOMAIN", bad)
			if _, err := Load(); err == nil {
				t.Fatalf("CORRAL_FORWARD_DOMAIN=%q was accepted, want error", bad)
			} else if !strings.Contains(err.Error(), "CORRAL_FORWARD_DOMAIN") || !strings.Contains(err.Error(), "ports.example.com") {
				t.Errorf("CORRAL_FORWARD_DOMAIN=%q error %q should name var and show example", bad, err.Error())
			}
		})
	}
}

func TestMissingMasterKeyErrorDistinguishesExistingDB(t *testing.T) {
	t.Setenv("CORRAL_PUBLIC_URL", "https://ssh.example.com")
	t.Setenv("CORRAL_MASTER_KEY", "")
	t.Setenv("CORRAL_MASTER_KEY_FILE", "")

	// 1. Fresh data dir without corral.db: suggest `corral genkey`.
	freshDir := t.TempDir()
	t.Setenv("CORRAL_DATA_DIR", freshDir)
	_, err := Load()
	if err == nil {
		t.Fatal("expected missing master key error for fresh dir")
	}
	if !strings.Contains(err.Error(), "corral genkey") {
		t.Fatalf("fresh dir error should mention corral genkey: %v", err)
	}
	if strings.Contains(err.Error(), "existing database") {
		t.Fatalf("fresh dir error should not mention existing database: %v", err)
	}

	// 2. Existing data dir with corral.db: warn to restore original key.
	existingDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(existingDir, "corral.db"), []byte("sqlite"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CORRAL_DATA_DIR", existingDir)
	for _, fn := range []struct {
		name string
		call func() error
	}{
		{"Load", func() error { _, err := Load(); return err }},
		{"LoadRekey", func() error { _, err := LoadRekey(); return err }},
	} {
		t.Run(fn.name, func(t *testing.T) {
			err := fn.call()
			if err == nil {
				t.Fatalf("%s: expected error when master key is missing", fn.name)
			}
			if !strings.Contains(err.Error(), "existing database") || !strings.Contains(err.Error(), "restore the original") {
				t.Fatalf("%s: error should warn about existing database and restoring original key, got: %v", fn.name, err)
			}
		})
	}
}
