package config

import (
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestForwardDomainRequiresHTTPS(t *testing.T) {
	t.Setenv("CORRAL_MASTER_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	t.Setenv("CORRAL_FORWARD_DOMAIN", "fwd.example.com")

	t.Setenv("CORRAL_PUBLIC_URL", "http://ssh.example.com")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("forwarding over plain HTTP was accepted: %v", err)
	}

	// A loopback IP shares no parent domain with the forwards: allowed for
	// local development, when the server also listens on loopback only. A
	// loopback name is still refused.
	t.Setenv("CORRAL_PUBLIC_URL", "http://127.0.0.1:8080")
	for _, listen := range []string{"127.0.0.1:8080", "[::1]:8080"} {
		t.Setenv("CORRAL_LISTEN", listen)
		if _, err := Load(); err != nil {
			t.Fatalf("loopback development setup on %s refused: %v", listen, err)
		}
	}
	for _, listen := range []string{"0.0.0.0:8080", ":8080", "10.1.2.3:8080", "localhost:8080"} {
		t.Setenv("CORRAL_LISTEN", listen)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "CORRAL_LISTEN") {
			t.Fatalf("plain-HTTP forwarding listening on %s accepted: %v", listen, err)
		}
	}
	t.Setenv("CORRAL_LISTEN", "127.0.0.1:8080")
	t.Setenv("CORRAL_PUBLIC_URL", "http://localhost:8080")
	if _, err := Load(); err == nil {
		t.Fatal("forwarding over plain HTTP on a host name was accepted")
	}

	t.Setenv("CORRAL_PUBLIC_URL", "https://ssh.example.com")
	t.Setenv("CORRAL_LISTEN", "0.0.0.0:8080") // behind a TLS proxy: any address is fine
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.ForwardDomain != "fwd.example.com" || !c.SecureCookies() {
		t.Fatalf("unexpected config: %+v", c)
	}

	// Without forwarding, plain HTTP stays allowed (local development).
	t.Setenv("CORRAL_FORWARD_DOMAIN", "")
	t.Setenv("CORRAL_PUBLIC_URL", "http://127.0.0.1:8080")
	if _, err := Load(); err != nil {
		t.Fatal(err)
	}
}

func TestSSHMaxSessionsConfig(t *testing.T) {
	t.Setenv("CORRAL_MASTER_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	t.Setenv("CORRAL_PUBLIC_URL", "https://ssh.example.com")

	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.SSHMaxSessions != 9 {
		t.Fatalf("default SSHMaxSessions = %d, want 9", c.SSHMaxSessions)
	}

	t.Setenv("CORRAL_SSH_MAX_SESSIONS", "4")
	c, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.SSHMaxSessions != 4 {
		t.Fatalf("min SSHMaxSessions = %d, want 4", c.SSHMaxSessions)
	}

	t.Setenv("CORRAL_SSH_MAX_SESSIONS", "20")
	c, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.SSHMaxSessions != 20 {
		t.Fatalf("custom SSHMaxSessions = %d, want 20", c.SSHMaxSessions)
	}

	for _, bad := range []string{"0", "-1", "1", "2", "3", "1001", "abc"} {
		t.Setenv("CORRAL_SSH_MAX_SESSIONS", bad)
		if _, err := Load(); err == nil {
			t.Errorf("CORRAL_SSH_MAX_SESSIONS=%q was accepted", bad)
		}
	}
}

func TestCodeServerConfig(t *testing.T) {
	t.Setenv("CORRAL_MASTER_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	t.Setenv("CORRAL_PUBLIC_URL", "https://ssh.example.com")
	t.Setenv("CORRAL_FORWARD_DOMAIN", "fwd.example.com")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !c.CodeServer || c.CodeServerVersion != "4.138.0" || len(c.CodeServerSHA256["amd64"]) != 64 || len(c.CodeServerSHA256["arm64"]) != 64 ||
		c.CodeServerDownload("amd64") != "https://github.com/coder/code-server/releases/download/v4.138.0/code-server-4.138.0-linux-amd64.tar.gz" ||
		c.CodeServerFile("arm64") != "code-server-4.138.0-linux-arm64.tar.gz" {
		t.Fatalf("defaults: %+v %s", c, c.CodeServerDownload("amd64"))
	}
	t.Setenv("CORRAL_FORWARD_DOMAIN", "")
	if c, _ := Load(); c == nil || c.CodeServer {
		t.Fatal("code-server on without a forward domain")
	}
	t.Setenv("CORRAL_CODE_SERVER", "on")
	if _, err := Load(); err == nil {
		t.Fatal("CORRAL_CODE_SERVER=on accepted without a forward domain")
	}
	t.Setenv("CORRAL_FORWARD_DOMAIN", "fwd.example.com")
	for k, bad := range map[string][]string{
		"CORRAL_CODE_SERVER":         {"yes", "1"},
		"CORRAL_CODE_SERVER_VERSION": {"latest", "4.138", "4.138.0-rc1", "4.138.0; rm -rf ~", "v4.138.0"},
		"CORRAL_CODE_SERVER_URL": {"http://mirror.example/code-server-{version}.tar.gz", "https://mirror.example/latest.tar.gz",
			"https://mirror.example/{version}/$(id).tar.gz", "ftp://mirror.example/{version}"},
		"CORRAL_CODE_SERVER_DIR": {"/nonexistent/corral-code-server"},
	} {
		for _, v := range bad {
			t.Setenv(k, v)
			if _, err := Load(); err == nil {
				t.Errorf("%s=%q accepted", k, v)
			}
			t.Setenv(k, "")
		}
	}
	dir := t.TempDir()
	t.Setenv("CORRAL_CODE_SERVER_DIR", dir)
	t.Setenv("CORRAL_CODE_SERVER_URL", "https://mirror.example/cs/{version}/{arch}.tgz")
	t.Setenv("CORRAL_CODE_SERVER_VERSION", "4.100.2")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "CORRAL_CODE_SERVER_SHA256") {
		t.Fatalf("a version without digests was accepted: %v", err)
	}
	for _, bad := range []string{"amd64=xyz", "amd64", "x86=" + strings.Repeat("a", 64), "amd64=" + strings.Repeat("a", 63)} {
		t.Setenv("CORRAL_CODE_SERVER_SHA256", bad)
		if _, err := Load(); err == nil {
			t.Errorf("CORRAL_CODE_SERVER_SHA256=%q accepted", bad)
		}
	}
	t.Setenv("CORRAL_CODE_SERVER_SHA256", "amd64="+strings.Repeat("A", 64)+", arm64="+strings.Repeat("b", 64))
	c, err = Load()
	if err != nil || c.CodeServerDir != dir || c.CodeServerDownload("arm64") != "https://mirror.example/cs/4.100.2/arm64.tgz" ||
		c.CodeServerSHA256["amd64"] != strings.Repeat("a", 64) || c.CodeServerSHA256["arm64"] != strings.Repeat("b", 64) {
		t.Fatalf("custom: %+v %v", c, err)
	}
	t.Setenv("CORRAL_CODE_SERVER", "off")
	if c, _ := Load(); c == nil || c.CodeServer {
		t.Fatal("off ignored")
	}
}

// Browsers omit the default port from Origin; so must the configured origin.
func TestPublicURLDefaultPortIsDropped(t *testing.T) {
	t.Setenv("CORRAL_MASTER_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	t.Setenv("CORRAL_FORWARD_DOMAIN", "")
	for raw, want := range map[string]string{
		"https://ssh.example.com:443":  "https://ssh.example.com",
		"http://127.0.0.1:80/":         "http://127.0.0.1",
		"http://[::1]:80":              "http://[::1]",
		"https://ssh.example.com:8443": "https://ssh.example.com:8443",
		"http://ssh.example.com:443":   "http://ssh.example.com:443",
	} {
		t.Setenv("CORRAL_PUBLIC_URL", raw)
		c, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if c.Origin() != want {
			t.Errorf("%s: origin %q, want %q", raw, c.Origin(), want)
		}
	}
}

// CORRAL_EXTRA_URLS: more ways to the same site, written as the public URL
// is; same scheme only, the default port dropped, the public one and repeats
// left out.
func TestExtraURLs(t *testing.T) {
	t.Setenv("CORRAL_MASTER_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	t.Setenv("CORRAL_FORWARD_DOMAIN", "")
	t.Setenv("CORRAL_PUBLIC_URL", "https://ssh.inner.example.com")
	t.Setenv("CORRAL_EXTRA_URLS", " https://SSH.example.com:443/ , https://ssh.inner.example.com,https://ssh.example.com, https://alt.example.com:8443")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"https://ssh.inner.example.com", "https://ssh.example.com", "https://alt.example.com:8443"}
	if got := c.Origins(); strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("origins %q, want %q", got, want)
	}
	for o, ok := range map[string]bool{"https://ssh.example.com": true, "https://ssh.inner.example.com": true, "http://ssh.example.com": false, "https://evil.example.com": false, "": false} {
		if c.SameSite(o) != ok {
			t.Errorf("SameSite(%q) = %v", o, !ok)
		}
	}
	// (As the browser writes the origin: review-extraurls #2.)
	for raw, want := range map[string]string{
		"https://[2001:0db8:0:0:0:0:0:1]": "https://[2001:db8::1]",
		"https://ssh.example.com:0443":    "https://ssh.example.com",
		"https://ssh.example.com:08443":   "https://ssh.example.com:8443",
		"https://ssh.example.com:":        "https://ssh.example.com",
		"https://xn--fsqu00a.xn--0zwm56d": "https://xn--fsqu00a.xn--0zwm56d",
		"https://Ssh.Example.com.":        "https://ssh.example.com.",
		"https://10.0.0.1:8443":           "https://10.0.0.1:8443",
	} {
		t.Setenv("CORRAL_EXTRA_URLS", raw)
		c, err := Load()
		if err != nil {
			t.Errorf("%s: %v", raw, err)
			continue
		}
		if got := c.Origins(); len(got) != 2 || got[1] != want {
			t.Errorf("%s: %q, want %q", raw, got, want)
		}
	}
	for _, bad := range []string{"http://ssh.example.com", "ssh.example.com", "https://ssh.example.com/path", "https://u@ssh.example.com", "https://ssh.example.com/?a=1",
		"https://İ.example.com", "https://例子.测试", "https://127.1", "https://0x7f.0.0.1", "https://ssh.example.com:99999", "https://[fe80::1%25eth0]", "https://a_b.example.com", "https://[::ffff:192.0.2.1]"} {
		t.Setenv("CORRAL_EXTRA_URLS", bad)
		if _, err := Load(); err == nil {
			t.Errorf("%q: accepted", bad)
		}
	}
	t.Setenv("CORRAL_EXTRA_URLS", "")
	if c, err := Load(); err != nil || len(c.Origins()) != 1 {
		t.Fatalf("none: %v %v", c, err)
	}
}

// Not under the forward domain (its names are forwarded ports'), and not over
// plain HTTP beside forwarded ports (review-extraurls #1, #4).
func TestExtraURLsAndForwardDomain(t *testing.T) {
	t.Setenv("CORRAL_MASTER_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	t.Setenv("CORRAL_PUBLIC_URL", "https://ssh.inner.example.com")
	t.Setenv("CORRAL_FORWARD_DOMAIN", "inner.example.com")
	for raw, ok := range map[string]bool{"https://ssh.example.com": true, "https://8080-abcd.inner.example.com": false, "https://inner.example.com": false, "https://code-abcd.INNER.example.com": false, "https://8080-abcd.inner.example.com.": false} {
		t.Setenv("CORRAL_EXTRA_URLS", raw)
		if _, err := Load(); (err == nil) != ok {
			t.Errorf("%s: err %v", raw, err)
		}
	}
	t.Setenv("CORRAL_PUBLIC_URL", "http://127.0.0.1:8080")
	t.Setenv("CORRAL_LISTEN", "127.0.0.1:8080")
	t.Setenv("CORRAL_EXTRA_URLS", "http://ssh.example.test:8080")
	if _, err := Load(); err == nil {
		t.Error("plain HTTP beside forwarded ports: accepted")
	}
}

// SSH targets: unset, anywhere but loopback and what is always refused; a
// list given, what it names (loopback too), and the always-refused still.
func TestNetworkDefaults(t *testing.T) {
	t.Setenv("CORRAL_MASTER_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	t.Setenv("CORRAL_PUBLIC_URL", "https://ssh.example.com")
	t.Setenv("CORRAL_ALLOWED_NETWORKS", "")
	t.Setenv("CORRAL_DENIED_NETWORKS", "")
	has := func(ps []netip.Prefix, s string) bool {
		for _, p := range ps {
			if p == netip.MustParsePrefix(s) {
				return true
			}
		}
		return false
	}
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !has(c.AllowedNetworks, "0.0.0.0/0") || !has(c.AllowedNetworks, "::/0") {
		t.Errorf("default allowed %v, want everywhere", c.AllowedNetworks)
	}
	for _, p := range []string{"127.0.0.0/8", "::1/128", "169.254.0.0/16", "100.100.100.200/32", "fd00:ec2::254/128"} {
		if !has(c.DeniedNetworks, p) {
			t.Errorf("default denied lacks %s: %v", p, c.DeniedNetworks)
		}
	}
	t.Setenv("CORRAL_ALLOWED_NETWORKS", " ,\n,\t") // (blank: as unset)
	if c, err = Load(); err != nil || !has(c.AllowedNetworks, "0.0.0.0/0") {
		t.Fatalf("blank allowed: %v %v, want the default", c.AllowedNetworks, err)
	}
	t.Setenv("CORRAL_ALLOWED_NETWORKS", "127.0.0.1/32,10.0.0.0/8")
	if c, err = Load(); err != nil {
		t.Fatal(err)
	}
	if has(c.DeniedNetworks, "127.0.0.0/8") || !has(c.DeniedNetworks, "169.254.0.0/16") {
		t.Errorf("with a list given, denied %v: want the always-refused only", c.DeniedNetworks)
	}
}

func TestOIDCConfig(t *testing.T) {
	for _, c := range []struct {
		issuer string
		ok     bool
	}{
		{"https://id.example.com/realms/corral", true},
		{"http://localhost:8080/realms/x", true},
		{"http://127.0.0.1:8080", true},
		{"http://id.example.com", false},
		{"https://id.example.com?x=1", false},
		{"https://u:p@id.example.com", false},
		{"ftp://id.example.com", false},
		{"https://id.example.com/realms/x?", false},
		{"https://id.example.com/realms/x#", false},
		{"https://id.example.com/realms/x ", false},
		{"https://id.example.com/realms/x\u00a0", false},
		{"https://id.example.com/re\u3000alms/x", false},
		{"https://id.example.com/realms/x\u2003", false},
	} {
		if err := checkIssuer(c.issuer); (err == nil) != c.ok {
			t.Errorf("%s: %v", c.issuer, err)
		}
	}
	t.Setenv("CORRAL_OIDC_ISSUER", "https://id.example.com")
	t.Setenv("CORRAL_OIDC_CLIENT_ID", "corral")
	if _, err := loadOIDC(); err == nil {
		t.Errorf("no secret taken")
	}
	t.Setenv("CORRAL_OIDC_CLIENT_SECRET", "s")
	t.Setenv("CORRAL_OIDC_CLIENT_SECRET_FILE", "/x")
	if _, err := loadOIDC(); err == nil {
		t.Errorf("both secrets taken")
	}
	t.Setenv("CORRAL_OIDC_CLIENT_SECRET_FILE", "")
	t.Setenv("CORRAL_OIDC_SCOPES", "profile, email groups")
	c, err := loadOIDC()
	if err != nil || strings.Join(c.Scopes, " ") != "openid profile email groups" || c.GroupsClaim != "groups" {
		t.Errorf("%+v %v", c, err)
	}
}

func TestPreviousMasterKeyConfig(t *testing.T) {
	k1 := "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
	k2 := "AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE="
	k3 := "AgICAgICAgICAgICAgICAgICAgICAgICAgICAgICAgI="

	t.Setenv("CORRAL_PUBLIC_URL", "https://ssh.example.com")
	t.Setenv("CORRAL_MASTER_KEY", k1)
	t.Setenv("CORRAL_MASTER_KEY_FILE", "")
	t.Setenv("CORRAL_MASTER_KEY_PREVIOUS", "")
	t.Setenv("CORRAL_MASTER_KEY_PREVIOUS_FILE", "")

	// Unset previous key is optional.
	c, err := Load()
	if err != nil {
		t.Fatalf("load without previous key: %v", err)
	}
	if c.PreviousMasterKey != nil {
		t.Fatalf("want nil PreviousMasterKey, got %d bytes", len(c.PreviousMasterKey))
	}

	// Env variable loads 32-byte previous key.
	t.Setenv("CORRAL_MASTER_KEY_PREVIOUS", k2)
	c, err = Load()
	if err != nil {
		t.Fatalf("load with previous env: %v", err)
	}
	if len(c.PreviousMasterKey) != 32 || c.PreviousMasterKey[0] != 1 {
		t.Fatalf("unexpected PreviousMasterKey: %v", c.PreviousMasterKey)
	}

	// File wins over env (symmetric with CORRAL_MASTER_KEY_FILE).
	f := t.TempDir() + "/prev.key"
	if err := os.WriteFile(f, []byte(k3+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CORRAL_MASTER_KEY_PREVIOUS_FILE", f)
	c, err = Load()
	if err != nil {
		t.Fatalf("load with previous file: %v", err)
	}
	if len(c.PreviousMasterKey) != 32 || c.PreviousMasterKey[0] != 2 {
		t.Fatalf("expected file key to win, got byte 0 = %d", c.PreviousMasterKey[0])
	}

	// Empty previous key file is rejected cleanly without leaking anything.
	emptyFile := t.TempDir() + "/empty.key"
	if err := os.WriteFile(emptyFile, []byte("  \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CORRAL_MASTER_KEY_PREVIOUS_FILE", emptyFile)
	if _, err := Load(); err == nil {
		t.Fatal("expected error for empty CORRAL_MASTER_KEY_PREVIOUS_FILE")
	}

	// Invalid previous key env is rejected and error never echoes the raw value.
	badSecret := "not-valid-base64-secret-value-xyz"
	t.Setenv("CORRAL_MASTER_KEY_PREVIOUS_FILE", "")
	t.Setenv("CORRAL_MASTER_KEY_PREVIOUS", badSecret)
	if _, err := Load(); err == nil || strings.Contains(err.Error(), badSecret) {
		t.Fatalf("bad previous key: err=%v", err)
	}

	// Missing current master key still refuses to start even if previous is set.
	t.Setenv("CORRAL_MASTER_KEY", "")
	t.Setenv("CORRAL_MASTER_KEY_PREVIOUS", k2)
	if _, err := Load(); err == nil {
		t.Fatal("missing CORRAL_MASTER_KEY must still fail even when previous key is set")
	}

	// LoadRekey works without CORRAL_PUBLIC_URL.
	t.Setenv("CORRAL_PUBLIC_URL", "")
	t.Setenv("CORRAL_MASTER_KEY", k1)
	t.Setenv("CORRAL_MASTER_KEY_PREVIOUS", k2)
	rc, err := LoadRekey()
	if err != nil {
		t.Fatalf("LoadRekey without PUBLIC_URL: %v", err)
	}
	if len(rc.MasterKey) != 32 || len(rc.PreviousMasterKey) != 32 {
		t.Fatalf("LoadRekey keys missing: %+v", rc)
	}

	// Identical current and previous master keys must be rejected by both Load and LoadRekey.
	t.Setenv("CORRAL_PUBLIC_URL", "https://ssh.example.com")
	t.Setenv("CORRAL_MASTER_KEY", k1)
	t.Setenv("CORRAL_MASTER_KEY_PREVIOUS", k1)
	if _, err := Load(); err == nil {
		t.Fatal("Load must reject identical current and previous master key")
	} else if strings.Contains(err.Error(), k1) {
		t.Fatalf("error leaked master key: %v", err)
	}
	if _, err := LoadRekey(); err == nil {
		t.Fatal("LoadRekey must reject identical current and previous master key")
	} else if strings.Contains(err.Error(), k1) {
		t.Fatalf("LoadRekey error leaked master key: %v", err)
	}
}

func TestLoadEnvSetTracking(t *testing.T) {
	t.Setenv("CORRAL_PUBLIC_URL", "https://ssh.example.com")
	t.Setenv("CORRAL_MASTER_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	t.Setenv("CORRAL_FORWARD_DOMAIN", "fwd.example.com")
	t.Setenv("CORRAL_RECORDING", "off")
	t.Setenv("CORRAL_UPLOAD_MAX_MB", "64")
	t.Setenv("CORRAL_CORRALD_DISABLED", "off")
	t.Setenv("CORRAL_RECORDING_DAYS", "")
	t.Setenv("CORRAL_DEFAULT_LANGUAGE", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.IsEnvSet("CORRAL_RECORDING") {
		t.Fatal("expected CORRAL_RECORDING to be marked env-set even when matching default")
	}
	if !cfg.IsEnvSet("CORRAL_UPLOAD_MAX_MB") {
		t.Fatal("expected CORRAL_UPLOAD_MAX_MB to be marked env-set")
	}
	if !cfg.IsEnvSet("CORRAL_CORRALD_DISABLED") {
		t.Fatal("expected CORRAL_CORRALD_DISABLED to be marked env-set")
	}
	if cfg.IsEnvSet("CORRAL_RECORDING_DAYS") {
		t.Fatal("expected unset CORRAL_RECORDING_DAYS not to be marked env-set")
	}
	if cfg.IsEnvSet("CORRAL_DEFAULT_LANGUAGE") {
		t.Fatal("expected unset CORRAL_DEFAULT_LANGUAGE not to be marked env-set")
	}
}

func TestLoadAuxLLMEnvVars(t *testing.T) {
	t.Setenv("CORRAL_PUBLIC_URL", "https://ssh.example.com")
	t.Setenv("CORRAL_MASTER_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	t.Setenv("CORRAL_AUX_LLM_BASE_URL", "http://10.0.0.8:8080/v1/")
	t.Setenv("CORRAL_AUX_LLM_MODEL", "qwen3-8b")
	t.Setenv("CORRAL_AUX_LLM_API_KEY", "sk-internal-1234")
	t.Setenv("CORRAL_AUX_LLM_ALLOW_USER", "off")
	t.Setenv("CORRAL_AUX_LLM_THOUGHT_DEFAULT_ENABLED", "on")
	t.Setenv("CORRAL_AUX_LLM_THOUGHT_DEFAULT_MODE", "summarize")
	t.Setenv("CORRAL_AUX_LLM_THOUGHT_DEFAULT_LANG", "en")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.AuxLLMBaseURL != "http://10.0.0.8:8080/v1" || cfg.AuxLLMModel != "qwen3-8b" || cfg.AuxLLMAPIKey != "sk-internal-1234" {
		t.Fatalf("unexpected aux llm config: %+v", cfg)
	}
	if cfg.AuxLLMAllowUser != false || cfg.AuxLLMThoughtDefaultEnabled != true || cfg.AuxLLMThoughtDefaultMode != "summarize" || cfg.AuxLLMThoughtDefaultLang != "en" {
		t.Fatalf("unexpected aux llm policy config: %+v", cfg)
	}
	for _, k := range []string{
		"CORRAL_AUX_LLM_BASE_URL",
		"CORRAL_AUX_LLM_MODEL",
		"CORRAL_AUX_LLM_API_KEY",
		"CORRAL_AUX_LLM_ALLOW_USER",
		"CORRAL_AUX_LLM_THOUGHT_DEFAULT_ENABLED",
		"CORRAL_AUX_LLM_THOUGHT_DEFAULT_MODE",
		"CORRAL_AUX_LLM_THOUGHT_DEFAULT_LANG",
	} {
		if !cfg.IsEnvSet(k) {
			t.Errorf("expected %s to be marked env-set", k)
		}
	}

	// Reject embedded credentials in CORRAL_AUX_LLM_BASE_URL.
	t.Setenv("CORRAL_AUX_LLM_BASE_URL", "http://user:pass@10.0.0.8/v1")
	if _, err := Load(); err == nil {
		t.Fatal("expected Load to reject embedded credentials in CORRAL_AUX_LLM_BASE_URL")
	}

	// Reject IPv6 zone identifier in CORRAL_AUX_LLM_BASE_URL.
	t.Setenv("CORRAL_AUX_LLM_BASE_URL", "http://[::1%25lo]:8080/v1")
	if _, err := Load(); err == nil {
		t.Fatal("expected Load to reject IPv6 zone identifier in CORRAL_AUX_LLM_BASE_URL")
	}

	// Reject query strings and fragments (including bare '?' or '#').
	for _, bad := range []string{
		"https://api.openai.com/v1?",
		"https://api.openai.com/v1?foo=bar",
		"https://api.openai.com/v1#frag",
		"https://api.openai.com/v1#",
	} {
		t.Setenv("CORRAL_AUX_LLM_BASE_URL", bad)
		if _, err := Load(); err == nil {
			t.Fatalf("expected Load to reject CORRAL_AUX_LLM_BASE_URL=%q", bad)
		}
	}

	// Canonicalizes uppercase scheme/host, default port, and trailing slash.
	t.Setenv("CORRAL_AUX_LLM_BASE_URL", "HTTPS://API.OpenAI.COM:443/v1/")
	cfgNorm, err := Load()
	if err != nil {
		t.Fatalf("Load normalized URL: %v", err)
	}
	if cfgNorm.AuxLLMBaseURL != "https://api.openai.com/v1" {
		t.Fatalf("expected normalized URL https://api.openai.com/v1, got %q", cfgNorm.AuxLLMBaseURL)
	}
}

func TestResolveBundledDir(t *testing.T) {
	root := t.TempDir()
	binDir := filepath.Join(root, "release")
	fallbackDir := filepath.Join(root, "share", "corrald")
	siblingDir := filepath.Join(binDir, "corrald")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	exePath := filepath.Join(binDir, "corral")
	if err := os.WriteFile(exePath, []byte("stub"), 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Neither sibling nor fallback exists -> returns sibling candidate path.
	t.Setenv("CORRAL_TEST_BUNDLED_DIR", "")
	if got := resolveBundledDirWithExe("CORRAL_TEST_BUNDLED_DIR", "corrald", fallbackDir, exePath); got != siblingDir {
		t.Fatalf("missing both: got %q, want %q", got, siblingDir)
	}

	// 2. Fallback exists while sibling does not -> returns fallback (Docker/system layout).
	if err := os.MkdirAll(fallbackDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := resolveBundledDirWithExe("CORRAL_TEST_BUNDLED_DIR", "corrald", fallbackDir, exePath); got != fallbackDir {
		t.Fatalf("fallback only: got %q, want %q", got, fallbackDir)
	}

	// 3. Sibling exists alongside fallback -> sibling wins (standalone release tarball).
	if err := os.MkdirAll(siblingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := resolveBundledDirWithExe("CORRAL_TEST_BUNDLED_DIR", "corrald", fallbackDir, exePath); got != siblingDir {
		t.Fatalf("sibling + fallback: got %q, want %q", got, siblingDir)
	}

	// 4. Symlink to executable finds sibling next to symlink target.
	linkDir := filepath.Join(root, "usr-local-bin")
	if err := os.MkdirAll(linkDir, 0o755); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(linkDir, "corral")
	if err := os.Symlink(exePath, linkPath); err != nil {
		t.Fatal(err)
	}
	if got := resolveBundledDirWithExe("CORRAL_TEST_BUNDLED_DIR", "corrald", fallbackDir, linkPath); got != siblingDir {
		t.Fatalf("symlink exe: got %q, want %q", got, siblingDir)
	}

	// 5. Explicit env var always wins.
	customDir := filepath.Join(root, "custom")
	t.Setenv("CORRAL_TEST_BUNDLED_DIR", customDir)
	if got := resolveBundledDirWithExe("CORRAL_TEST_BUNDLED_DIR", "corrald", fallbackDir, exePath); got != customDir {
		t.Fatalf("env override: got %q, want %q", got, customDir)
	}
}

func TestOIDCAllowedEmailDomainsAndOpenSignup(t *testing.T) {
	t.Setenv("CORRAL_OIDC_ISSUER", "https://id.example.com")
	t.Setenv("CORRAL_OIDC_CLIENT_ID", "corral")
	t.Setenv("CORRAL_OIDC_CLIENT_SECRET", "secret")
	t.Setenv("CORRAL_OIDC_CLIENT_SECRET_FILE", "")
	t.Setenv("CORRAL_OIDC_ALLOWED_GROUPS", "")
	t.Setenv("CORRAL_OIDC_ALLOWED_EMAIL_DOMAINS", "")
	t.Setenv("CORRAL_OIDC_OPEN_SIGNUP", "")

	c, err := loadOIDC()
	if err != nil {
		t.Fatalf("default OIDC load failed: %v", err)
	}
	if c.OpenSignup || c.HasAccessRestriction() || !c.NeedsApproval() {
		t.Fatalf("default OIDC should need approval: %+v", c)
	}

	t.Setenv("CORRAL_OIDC_OPEN_SIGNUP", "true")
	c, err = loadOIDC()
	if err != nil || !c.OpenSignup || c.NeedsApproval() {
		t.Fatalf("OPEN_SIGNUP=true: %+v err=%v", c, err)
	}

	t.Setenv("CORRAL_OIDC_OPEN_SIGNUP", "maybe")
	if _, err := loadOIDC(); err == nil {
		t.Fatalf("invalid CORRAL_OIDC_OPEN_SIGNUP accepted")
	}

	t.Setenv("CORRAL_OIDC_OPEN_SIGNUP", "false")
	t.Setenv("CORRAL_OIDC_ALLOWED_EMAIL_DOMAINS", " Example.COM , .Sub.Example.org, example.com ")
	c, err = loadOIDC()
	if err != nil {
		t.Fatalf("valid email domains failed: %v", err)
	}
	if strings.Join(c.AllowedEmailDomains, ",") != "example.com,.sub.example.org" {
		t.Fatalf("AllowedEmailDomains = %v", c.AllowedEmailDomains)
	}
	if !c.HasAccessRestriction() || c.NeedsApproval() {
		t.Fatalf("email domain allowlist should satisfy access restriction: %+v", c)
	}

	for _, bad := range []string{"@example.com", "com", ".com", "https://example.com", "a b.com", "*.example.com", "..example.com"} {
		t.Setenv("CORRAL_OIDC_ALLOWED_EMAIL_DOMAINS", bad)
		if _, err := loadOIDC(); err == nil {
			t.Errorf("invalid email domain %q was accepted", bad)
		}
	}
}

func TestBroadTrustedProxies(t *testing.T) {
	prefixes, err := parsePrefixes("127.0.0.1/32,172.30.0.0/29,10.0.0.0/24,172.16.0.0/12,10.0.0.0/23,::1/128,2001:db8::/64,2001:db8::/48,::ffff:172.16.0.0/108,::ffff:192.0.2.0/120")
	if err != nil {
		t.Fatalf("parsePrefixes: %v", err)
	}
	broad := BroadTrustedProxies(prefixes)
	var got []string
	for _, p := range broad {
		got = append(got, p.String())
	}
	want := "172.16.0.0/12,10.0.0.0/23,2001:db8::/48,::ffff:172.16.0.0/108"
	if strings.Join(got, ",") != want {
		t.Fatalf("BroadTrustedProxies = %q, want %q", strings.Join(got, ","), want)
	}
}

func TestReconnectWindowConfig(t *testing.T) {
	t.Setenv("CORRAL_RECONNECT_WINDOW", "")
	d, disabled, err := envReconnectWindow("CORRAL_RECONNECT_WINDOW", DefaultReconnectWindow)
	if err != nil || disabled || d != 12*time.Hour {
		t.Fatalf("default: d=%v disabled=%v err=%v", d, disabled, err)
	}
	if got := (&Config{ReconnectWindow: d, ReconnectDisabled: disabled}).EffectiveReconnectWindow(); got != 12*time.Hour {
		t.Fatalf("EffectiveReconnectWindow default = %v, want 12h", got)
	}

	t.Setenv("CORRAL_RECONNECT_WINDOW", "30m")
	d, disabled, err = envReconnectWindow("CORRAL_RECONNECT_WINDOW", DefaultReconnectWindow)
	if err != nil || disabled || d != 30*time.Minute {
		t.Fatalf("custom: d=%v disabled=%v err=%v", d, disabled, err)
	}

	for _, zero := range []string{"0", "0s", "0h"} {
		t.Setenv("CORRAL_RECONNECT_WINDOW", zero)
		d, disabled, err = envReconnectWindow("CORRAL_RECONNECT_WINDOW", DefaultReconnectWindow)
		if err != nil || !disabled || d != 0 {
			t.Fatalf("zero %q: d=%v disabled=%v err=%v", zero, d, disabled, err)
		}
		if got := (&Config{ReconnectWindow: d, ReconnectDisabled: disabled}).EffectiveReconnectWindow(); got != 0 {
			t.Fatalf("EffectiveReconnectWindow(%q) = %v, want 0", zero, got)
		}
	}

	for _, bad := range []string{"-1h", "notaduration"} {
		t.Setenv("CORRAL_RECONNECT_WINDOW", bad)
		if _, _, err := envReconnectWindow("CORRAL_RECONNECT_WINDOW", DefaultReconnectWindow); err == nil {
			t.Fatalf("invalid %q accepted", bad)
		}
	}
}

func TestExitedAgentsConfig(t *testing.T) {
	t.Setenv("CORRAL_MASTER_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	t.Setenv("CORRAL_PUBLIC_URL", "https://ssh.example.com")
	t.Setenv("CORRAL_EXITED_AGENTS", "")

	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !c.ExitedAgents {
		t.Fatal("CORRAL_EXITED_AGENTS must default to on (true)")
	}

	for _, truthy := range []string{"on", "true", "yes", "1", "ON", ""} {
		t.Setenv("CORRAL_EXITED_AGENTS", truthy)
		c, err = Load()
		if err != nil || !c.ExitedAgents {
			t.Fatalf("CORRAL_EXITED_AGENTS=%q -> (%v, %v), want (true, nil)", truthy, c != nil && c.ExitedAgents, err)
		}
	}
	for _, falsy := range []string{"off", "false", "no", "0", "OFF"} {
		t.Setenv("CORRAL_EXITED_AGENTS", falsy)
		c, err = Load()
		if err != nil || c.ExitedAgents {
			t.Fatalf("CORRAL_EXITED_AGENTS=%q -> (%v, %v), want (false, nil)", falsy, c != nil && c.ExitedAgents, err)
		}
	}
	t.Setenv("CORRAL_EXITED_AGENTS", "maybe")
	if _, err := Load(); err == nil {
		t.Fatal("invalid CORRAL_EXITED_AGENTS=maybe was accepted")
	}
}

func TestScreenMatchV2Config(t *testing.T) {
	t.Setenv("CORRAL_MASTER_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	t.Setenv("CORRAL_PUBLIC_URL", "https://ssh.example.com")
	t.Setenv("CORRAL_SCREEN_MATCH_V2", "")

	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !c.ScreenMatchV2 {
		t.Fatal("CORRAL_SCREEN_MATCH_V2 must default to on (true)")
	}

	for _, truthy := range []string{"on", "true", "yes", "1", "ON", ""} {
		t.Setenv("CORRAL_SCREEN_MATCH_V2", truthy)
		c, err = Load()
		if err != nil || !c.ScreenMatchV2 {
			t.Fatalf("CORRAL_SCREEN_MATCH_V2=%q -> (%v, %v), want (true, nil)", truthy, c != nil && c.ScreenMatchV2, err)
		}
	}
	for _, falsy := range []string{"off", "false", "no", "0", "OFF"} {
		t.Setenv("CORRAL_SCREEN_MATCH_V2", falsy)
		c, err = Load()
		if err != nil || c.ScreenMatchV2 {
			t.Fatalf("CORRAL_SCREEN_MATCH_V2=%q -> (%v, %v), want (false, nil)", falsy, c != nil && c.ScreenMatchV2, err)
		}
	}
	t.Setenv("CORRAL_SCREEN_MATCH_V2", "maybe")
	if _, err := Load(); err == nil {
		t.Fatal("invalid CORRAL_SCREEN_MATCH_V2=maybe was accepted")
	}
}

func TestApprovalReceiptsConfig(t *testing.T) {
	t.Setenv("CORRAL_MASTER_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	t.Setenv("CORRAL_PUBLIC_URL", "https://ssh.example.com")
	t.Setenv("CORRAL_APPROVAL_RECEIPTS", "")

	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !c.ApprovalReceipts {
		t.Fatal("CORRAL_APPROVAL_RECEIPTS must default to on (true)")
	}
	if c.IsEnvSet("CORRAL_APPROVAL_RECEIPTS") {
		t.Fatal("unset CORRAL_APPROVAL_RECEIPTS must not be marked in EnvSet")
	}

	for _, truthy := range []string{"on", "true", "yes", "1", "ON"} {
		t.Setenv("CORRAL_APPROVAL_RECEIPTS", truthy)
		c, err = Load()
		if err != nil || !c.ApprovalReceipts || !c.IsEnvSet("CORRAL_APPROVAL_RECEIPTS") {
			t.Fatalf("CORRAL_APPROVAL_RECEIPTS=%q -> (enabled=%v, envSet=%v, err=%v), want (true, true, nil)", truthy, c != nil && c.ApprovalReceipts, c != nil && c.IsEnvSet("CORRAL_APPROVAL_RECEIPTS"), err)
		}
	}
	for _, falsy := range []string{"off", "false", "no", "0", "OFF"} {
		t.Setenv("CORRAL_APPROVAL_RECEIPTS", falsy)
		c, err = Load()
		if err != nil || c.ApprovalReceipts || !c.IsEnvSet("CORRAL_APPROVAL_RECEIPTS") {
			t.Fatalf("CORRAL_APPROVAL_RECEIPTS=%q -> (enabled=%v, envSet=%v, err=%v), want (false, true, nil)", falsy, c != nil && c.ApprovalReceipts, c != nil && c.IsEnvSet("CORRAL_APPROVAL_RECEIPTS"), err)
		}
	}
	t.Setenv("CORRAL_APPROVAL_RECEIPTS", "maybe")
	if _, err := Load(); err == nil {
		t.Fatal("invalid CORRAL_APPROVAL_RECEIPTS=maybe was accepted")
	}
}
