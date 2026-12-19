// Package config loads Corral's runtime configuration from environment variables.
//
// Everything deployment-specific (domains, networks, keys) comes from here so the
// code itself never carries site details.
package config

import (
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

type Config struct {
	Listen    string
	DataDir   string
	PublicURL *url.URL
	// More URLs the same site is opened by (another domain for it, as one
	// reached from outside while PublicURL is the inside one): their origins
	// pass the same-site checks too. Links the server makes (invites, the
	// setup link, forwarded ports, VS Code) still use PublicURL.
	ExtraOrigins []string

	MasterKey         []byte
	PreviousMasterKey []byte

	// OIDC: single sign-on with one OpenID Connect provider (nil: none).
	OIDC *OIDCConfig
	// LocalLogin: who may sign in with a password — all, admins or off
	// (off only with OIDC: it removes the way back in without the provider).
	LocalLogin string

	// Targets a user may connect to. Addresses are checked after DNS resolution.
	AllowedNetworks []netip.Prefix
	DeniedNetworks  []netip.Prefix

	// Reverse proxies whose X-Forwarded-For we believe. Empty means trust nobody.
	TrustedProxies []netip.Prefix

	DetachTimeout      time.Duration
	ReconnectWindow    time.Duration
	ReconnectDisabled  bool
	LoginIdleTimeout   time.Duration
	LoginAbsoluteLimit time.Duration
	MaxSessionsPerUser int
	// SSHMaxSessions caps total unfinished SSH "session" channels per
	// *ssh.Client (default 9, leaving 1 headroom below sshd's default 10).
	// Configurable via CORRAL_SSH_MAX_SESSIONS.
	SSHMaxSessions int
	UploadMaxBytes int64

	// Forwarded ports and editors are served from "<label>.<ForwardDomain>".
	// Empty disables both features.
	ForwardDomain string

	// VS Code in the browser: code-server started on a host on demand and
	// served on "code-<id>.<ForwardDomain>". Never shipped with Corral: the
	// host downloads it (CodeServerURL), or the gateway uploads it from
	// CodeServerDir.
	CodeServer        bool
	CodeServerVersion string
	CodeServerURL     string // with {version} and optionally {arch} (amd64, arm64)
	CodeServerDir     string // holds code-server-{version}-linux-{arch}.tar.gz; "" downloads on the host
	// CodeServerSHA256 is the trusted digest of each release archive, by
	// architecture. Archives are checked against it before unpacking.
	CodeServerSHA256 map[string]string

	DefaultLanguage string

	// Session recording (asciicast files under DataDir/recordings): off by
	// default; when on, every session's output is recorded, kept for
	// RecordingDays and cut at RecordingMaxBytes each.
	Recording         bool
	RecordingDays     int
	RecordingMaxBytes int64

	// Host helper daemon (corrald): directory holding linux-amd64/corrald and
	// linux-arm64/corrald (default: corrald/ beside the executable), stable
	// gateway identifier for authorization binding (default: PublicURL hostname),
	// and optional administrator kill-switch.
	CorraldDir              string
	GatewayID               string
	CorraldAdminDisabled    bool
	CorraldAdminDisabledEnv bool // true when CORRAL_CORRALD_DISABLED was explicitly set in env

	// Bundled herdr binaries directory for one-click host installation
	// (<os>-<arch>/herdr, default: herdr/ beside the executable).
	HerdrDir string

	// Organization-level auxiliary model (shared across side-channel tasks such as
	// thinking translation/summarization and future session naming/voice cleanup).
	AuxLLMBaseURL               string
	AuxLLMModel                 string
	AuxLLMAPIKey                string
	AuxLLMAllowUser             bool
	AuxLLMThoughtDefaultEnabled bool
	AuxLLMThoughtDefaultMode    string
	AuxLLMThoughtDefaultLang    string
	AuxLLMRateLimitRPM          int
	AuxLLMDailyChars            int

	// Organization-level speech-to-text configuration (dictation into composer).
	SpeechBaseURL      string
	SpeechModel        string
	SpeechAPIKey       string
	SpeechAllowUser    bool
	SpeechDailyMinutes int

	// Retain exited agent rows (experimental, disabled by default; set
	// CORRAL_EXITED_AGENTS=on to opt in). Normal exits -> "Exited" in the
	// regular list; abnormal -> stays in "Needs you" with an "Error" tag until
	// viewed/marked read.
	ExitedAgents bool

	// Enable v2 call-ID binding and strict CheckDialogReady screen readiness
	// gating (disabled by default; set CORRAL_SCREEN_MATCH_V2=on to opt in).
	ScreenMatchV2 bool

	// Enable server-side approval receipt recording, broadcast, and listing
	// (disabled by default; set CORRAL_APPROVAL_RECEIPTS=on to opt in).
	ApprovalReceipts bool

	// Allowed webhook destination URL prefixes configured via CORRAL_WEBHOOK_PREFIXES.
	WebhookPrefixes []string

	// EnvSet records environment variable names that were explicitly set to a
	// non-empty value when Load() ran. Settings locked by deployment config
	// cannot be overridden from the admin UI.
	EnvSet map[string]bool
}

// IsEnvSet reports whether envName was explicitly set in the process environment.
func (c *Config) IsEnvSet(envName string) bool {
	if c == nil {
		return false
	}
	if c.EnvSet != nil && c.EnvSet[envName] {
		return true
	}
	if envName == "CORRAL_CORRALD_DISABLED" && c.CorraldAdminDisabledEnv {
		return true
	}
	return false
}

const (
	defaultCodeServerVersion = "4.138.0"
	defaultCodeServerURL     = "https://github.com/coder/code-server/releases/download/v{version}/code-server-{version}-linux-{arch}.tar.gz"
)

var (
	semverRE = regexp.MustCompile(`^[0-9]{1,4}\.[0-9]{1,4}\.[0-9]{1,4}$`)
	sha256RE = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// knownCodeServerSHA256 pins the archives of releases Corral knows (the
// digests GitHub publishes for the release assets).
var knownCodeServerSHA256 = map[string]map[string]string{
	"4.138.0": {
		"amd64": "5d63f26c5dabc2acd29610b9b27f413b016aa67019e2cfcdf54031625e18f535",
		"arm64": "fbebf4b18e97a5a48b7b105be0161d411e54ccfb53a1ffb1673c16518024fa30",
	},
}

// CodeServerFile is the release archive name for an architecture.
func (c *Config) CodeServerFile(arch string) string {
	return "code-server-" + c.CodeServerVersion + "-linux-" + arch + ".tar.gz"
}

// CodeServerDownload is the download URL for an architecture.
func (c *Config) CodeServerDownload(arch string) string {
	return strings.NewReplacer("{version}", c.CodeServerVersion, "{arch}", arch).Replace(c.CodeServerURL)
}

func (c *Config) loadCodeServer() error {
	switch v := env("CORRAL_CODE_SERVER", ""); v {
	case "":
		c.CodeServer = c.ForwardDomain != ""
	case "on":
		if c.ForwardDomain == "" {
			return errors.New("CORRAL_CODE_SERVER=on needs CORRAL_FORWARD_DOMAIN: VS Code is served on a forwarding subdomain")
		}
		c.CodeServer = true
	case "off":
		c.CodeServer = false
	default:
		return fmt.Errorf("CORRAL_CODE_SERVER must be on or off, got %q", v)
	}
	c.CodeServerVersion = env("CORRAL_CODE_SERVER_VERSION", defaultCodeServerVersion)
	if !semverRE.MatchString(c.CodeServerVersion) {
		return fmt.Errorf("CORRAL_CODE_SERVER_VERSION must look like 4.138.0, got %q", c.CodeServerVersion)
	}
	c.CodeServerURL = env("CORRAL_CODE_SERVER_URL", defaultCodeServerURL)
	u, err := url.Parse(c.CodeServerURL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || !strings.Contains(c.CodeServerURL, "{version}") ||
		strings.ContainsAny(c.CodeServerURL, "'\"\\$` \t\r\n") {
		return fmt.Errorf("CORRAL_CODE_SERVER_URL must be an https URL containing {version} (and optionally {arch}), got %q", c.CodeServerURL)
	}
	if c.CodeServerDir = env("CORRAL_CODE_SERVER_DIR", ""); c.CodeServerDir != "" {
		if st, err := os.Stat(c.CodeServerDir); err != nil || !st.IsDir() {
			return fmt.Errorf("CORRAL_CODE_SERVER_DIR must be an existing directory, got %q", c.CodeServerDir)
		}
	}
	// Digests: given ones, else the built-in ones for this version; a
	// release without digests is never installed.
	c.CodeServerSHA256 = map[string]string{}
	if v := env("CORRAL_CODE_SERVER_SHA256", ""); v != "" {
		for _, part := range strings.Split(v, ",") {
			arch, sum, ok := strings.Cut(strings.TrimSpace(part), "=")
			sum = strings.ToLower(strings.TrimSpace(sum))
			if arch = strings.TrimSpace(arch); !ok || (arch != "amd64" && arch != "arm64") || !sha256RE.MatchString(sum) {
				return fmt.Errorf("CORRAL_CODE_SERVER_SHA256 must look like amd64=<64 hex digits>,arm64=<64 hex digits>, got %q", v)
			}
			c.CodeServerSHA256[arch] = sum
		}
	} else if known, ok := knownCodeServerSHA256[c.CodeServerVersion]; ok {
		for a, sum := range known {
			c.CodeServerSHA256[a] = sum
		}
	} else if c.CodeServer {
		return fmt.Errorf("code-server %s is not one Corral knows the archive digests of: set CORRAL_CODE_SERVER_SHA256 "+
			"(amd64=<sha256>,arm64=<sha256>) from the release, or use %s", c.CodeServerVersion, defaultCodeServerVersion)
	}
	return nil
}

// SecureCookies reports whether cookies should carry the Secure attribute.
func (c *Config) SecureCookies() bool { return c.PublicURL.Scheme == "https" }

// Origin is the exact Origin header browsers send for the main site.
func (c *Config) Origin() string { return c.PublicURL.Scheme + "://" + c.PublicURL.Host }

// Origins are all the origins the main site is opened by: PublicURL's first.
func (c *Config) Origins() []string { return append([]string{c.Origin()}, c.ExtraOrigins...) }

// SameSite reports whether an Origin header is one of the main site's.
func (c *Config) SameSite(origin string) bool {
	for _, o := range c.Origins() {
		if origin == o {
			return true
		}
	}
	return false
}

// parseExtraURLs reads CORRAL_EXTRA_URLS: comma-separated absolute URLs, as
// CORRAL_PUBLIC_URL is written, each another way to the same site. They
// must use the public URL's scheme: the cookies' Secure attribute and the
// __Host- prefix follow it, and a plain-HTTP way in beside an HTTPS one
// would send the login in the clear. Each is kept as the Origin a browser
// sends for it (extraOrigin), or refused where that cannot be told for sure.
// Not beside forwarded ports over plain HTTP (no __Host- cookie then: a
// forwarded app could plant a login cookie the other way in would take),
// nor under the forward domain (its names are forwarded ports' and VS
// Code's, routed as theirs).
func parseExtraURLs(raw string, public *url.URL, forwardDomain string) ([]string, error) {
	var out []string
	for _, s := range strings.Split(raw, ",") {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		u, err := url.Parse(s)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
			return nil, fmt.Errorf("CORRAL_EXTRA_URLS: each must be an absolute http(s) URL with no path, got %q", s)
		}
		if u.Scheme != public.Scheme {
			return nil, fmt.Errorf("CORRAL_EXTRA_URLS: %q must use %s://, as CORRAL_PUBLIC_URL does", s, public.Scheme)
		}
		if forwardDomain != "" && u.Scheme != "https" {
			return nil, fmt.Errorf("CORRAL_EXTRA_URLS over plain HTTP cannot be used with CORRAL_FORWARD_DOMAIN: " +
				"without __Host- cookies a forwarded app could set the login another way in would take")
		}
		o, host, err := extraOrigin(u)
		if err != nil {
			return nil, fmt.Errorf("CORRAL_EXTRA_URLS: %q: %w", s, err)
		}
		if forwardDomain != "" && (host == forwardDomain || strings.HasSuffix(host, "."+forwardDomain)) {
			return nil, fmt.Errorf("CORRAL_EXTRA_URLS: %q is under CORRAL_FORWARD_DOMAIN (%s), whose names are forwarded ports'", s, forwardDomain)
		}
		if o == public.Scheme+"://"+public.Host || slices.Contains(out, o) {
			continue
		}
		out = append(out, o)
	}
	return out, nil
}

var dnsName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*$`)

// extraOrigin: the Origin a browser sends for u, and its host. An IP address
// as browsers write it (IPv6 shortened, in brackets); a name in ASCII, lower
// case — one in another script must be written as its xn-- form, as the
// browser turns it into that and a lower-cased Unicode name may be another
// name altogether; a name whose last label is all digits (looks like an IPv4
// address) is refused; the port as a number, the scheme's default
// left out.
func extraOrigin(u *url.URL) (origin, host string, err error) {
	h := u.Hostname()
	if a, perr := netip.ParseAddr(h); perr == nil {
		if a.Zone() != "" {
			return "", "", errors.New("an IPv6 zone has no origin")
		}
		// (An IPv4 address within IPv6 is written another way by browsers
		// than here: refused rather than taken for the IPv4 one — review2.)
		if a.Is4In6() {
			return "", "", errors.New("write an IPv4 address as IPv4")
		}
		host = a.String()
		if a.Is6() {
			host = "[" + host + "]"
		}
	} else {
		for _, r := range h {
			if r > 0x7f {
				return "", "", errors.New("write the name in its ASCII (xn--) form")
			}
		}
		// (A name's final dot is kept: the browser keeps it in the origin,
		// another origin than the name without it — review2.)
		h = strings.ToLower(h)
		name := strings.TrimSuffix(h, ".")
		labels := strings.Split(name, ".")
		last := labels[len(labels)-1]
		if !dnsName.MatchString(name) || strings.Trim(last, "0123456789") == "" {
			return "", "", errors.New("not a host name (or one a browser reads as an IPv4 address)")
		}
		host = h
	}
	bare := strings.TrimSuffix(strings.Trim(host, "[]"), ".")
	if p := u.Port(); p != "" {
		n, perr := strconv.Atoi(p)
		if perr != nil || n < 1 || n > 65535 {
			return "", "", fmt.Errorf("bad port %q", p)
		}
		if !(u.Scheme == "https" && n == 443) && !(u.Scheme == "http" && n == 80) {
			host += ":" + strconv.Itoa(n)
		}
	}
	return u.Scheme + "://" + host, bare, nil
}

const (
	// Unset, SSH targets may be anywhere (the public internet too: a VPS is
	// the commonest host of a gateway run for oneself) but loopback
	// (defaultDenied): what listens on the gateway's machine for itself alone
	// is not for its users to reach. (Its other addresses are not refused.) Those who share a gateway narrow it.
	defaultAllowed = "0.0.0.0/0,::/0"
	defaultDenied  = "127.0.0.0/8,::1/128"
	// Never a host, or a cloud's metadata service, whatever is allowed:
	// unspecified, link-local (the metadata of AWS, GCP, Azure, Tencent,
	// Huawei), Alibaba Cloud's metadata (in the shared range 100.64.0.0/10,
	// Tailscale's), Azure's WireServer, AWS's IPv6 metadata (in fc00::/7), multicast,
	// reserved and broadcast, and the ranges kept for documentation.
	alwaysDenied = "0.0.0.0/8,169.254.0.0/16,100.100.100.200/32,168.63.129.16/32,192.0.2.0/24,198.51.100.0/24,203.0.113.0/24,224.0.0.0/4,240.0.0.0/4," +
		"::/128,fe80::/10,fd00:ec2::254/128,2001:db8::/32,3fff::/20,ff00::/8"
)

func Load() (*Config, error) {
	c := &Config{
		Listen:                   env("CORRAL_LISTEN", "127.0.0.1:8080"),
		DataDir:                  env("CORRAL_DATA_DIR", "./data"),
		DefaultLanguage:          env("CORRAL_DEFAULT_LANGUAGE", ""), // "": each browser's own language
		MaxSessionsPerUser:       20,
		SSHMaxSessions:           9,
		UploadMaxBytes:           100 << 20,
		AuxLLMAllowUser:          true,
		AuxLLMThoughtDefaultMode: "translate",
		AuxLLMThoughtDefaultLang: "zh-CN",
		AuxLLMRateLimitRPM:       30,
		AuxLLMDailyChars:         500000,
		SpeechAllowUser:          true,
		SpeechDailyMinutes:       60,
		EnvSet:                   map[string]bool{},
	}
	for _, k := range []string{
		"CORRAL_RECORDING",
		"CORRAL_RECORDING_DAYS",
		"CORRAL_RECORDING_MAX_MB",
		"CORRAL_UPLOAD_MAX_MB",
		"CORRAL_MAX_SESSIONS_PER_USER",
		"CORRAL_SSH_MAX_SESSIONS",
		"CORRAL_DETACH_TIMEOUT",
		"CORRAL_LOGIN_IDLE_TIMEOUT",
		"CORRAL_LOGIN_MAX_AGE",
		"CORRAL_DEFAULT_LANGUAGE",
		"CORRAL_CODE_SERVER",
	} {
		if v, ok := os.LookupEnv(k); ok && v != "" {
			c.EnvSet[k] = true
		}
	}
	for _, k := range []string{
		"CORRAL_CORRALD_DISABLED",
		"CORRAL_AUX_LLM_BASE_URL",
		"CORRAL_AUX_LLM_MODEL",
		"CORRAL_AUX_LLM_API_KEY",
		"CORRAL_AUX_LLM_ALLOW_USER",
		"CORRAL_AUX_LLM_THOUGHT_DEFAULT_ENABLED",
		"CORRAL_AUX_LLM_THOUGHT_DEFAULT_MODE",
		"CORRAL_AUX_LLM_THOUGHT_DEFAULT_LANG",
		"CORRAL_AUX_LLM_RATE_LIMIT_RPM",
		"CORRAL_AUX_LLM_DAILY_CHARS",
		"CORRAL_SPEECH_BASE_URL",
		"CORRAL_SPEECH_MODEL",
		"CORRAL_SPEECH_API_KEY",
		"CORRAL_SPEECH_ALLOW_USER",
		"CORRAL_SPEECH_DAILY_MINUTES",
		"CORRAL_WEBHOOK_PREFIXES",
		"CORRAL_EXITED_AGENTS",
		"CORRAL_SCREEN_MATCH_V2",
		"CORRAL_APPROVAL_RECEIPTS",
	} {
		if raw, ok := os.LookupEnv(k); ok && strings.TrimSpace(raw) != "" {
			c.EnvSet[k] = true
		}
	}
	if raw := strings.TrimSpace(os.Getenv("CORRAL_WEBHOOK_PREFIXES")); raw != "" {
		for _, part := range strings.Split(raw, ",") {
			if p := strings.TrimSpace(part); p != "" {
				c.WebhookPrefixes = append(c.WebhookPrefixes, p)
			}
		}
	}

	var err error
	if c.ForwardDomain, err = parseForwardDomain(env("CORRAL_FORWARD_DOMAIN", "")); err != nil {
		return nil, err
	}

	raw := env("CORRAL_PUBLIC_URL", "")
	if raw == "" {
		return nil, errors.New("CORRAL_PUBLIC_URL is required (e.g. https://ssh.example.com)")
	}
	if c.PublicURL, err = parsePublicURL(raw); err != nil {
		return nil, err
	}
	if c.ExtraOrigins, err = parseExtraURLs(env("CORRAL_EXTRA_URLS", ""), c.PublicURL, c.ForwardDomain); err != nil {
		return nil, err
	}
	// Forwarded ports are sibling subdomains that run arbitrary apps. Only the
	// __Host- cookie prefix, which needs HTTPS, stops one from planting a login
	// cookie for the parent domain that the main site would then accept.
	// A loopback IP address as the main site has no parent domain to share,
	// which keeps local development over plain HTTP possible, but only when
	// the server itself listens on loopback: otherwise the plain-HTTP cookies
	// would be in use on a reachable server.
	if c.ForwardDomain != "" && c.PublicURL.Scheme != "https" {
		if !isLoopbackIP(c.PublicURL.Hostname()) {
			return nil, fmt.Errorf("CORRAL_FORWARD_DOMAIN needs CORRAL_PUBLIC_URL to use https:// (got %q): "+
				"over plain HTTP a forwarded app could set cookies for the main site", raw)
		}
		if h, _, err := net.SplitHostPort(c.Listen); err != nil || !isLoopbackIP(h) {
			return nil, fmt.Errorf("CORRAL_FORWARD_DOMAIN over plain HTTP is only for local development: "+
				"CORRAL_LISTEN must then be a loopback address such as 127.0.0.1:8080 (got %q), or use an https:// CORRAL_PUBLIC_URL", c.Listen)
		}
	}

	if c.MasterKey, err = loadMasterKey(c.DataDir); err != nil {
		return nil, err
	}
	if c.PreviousMasterKey, err = loadPreviousMasterKey(); err != nil {
		return nil, err
	}
	if len(c.PreviousMasterKey) > 0 && subtle.ConstantTimeCompare(c.MasterKey, c.PreviousMasterKey) == 1 {
		return nil, errors.New("CORRAL_MASTER_KEY_PREVIOUS must differ from CORRAL_MASTER_KEY: previous master key is identical to current master key")
	}

	// (Blank, as unset: not a list that allows nothing.)
	allowed := os.Getenv("CORRAL_ALLOWED_NETWORKS")
	if strings.TrimSpace(strings.ReplaceAll(allowed, ",", "")) == "" { // (as parsePrefixes reads it)
		allowed = ""
	}
	denied := alwaysDenied
	if allowed == "" {
		// (Loopback is refused only with the default: a list given names what
		// it allows, 127.0.0.1 too if it is in it.)
		allowed, denied = defaultAllowed, denied+","+defaultDenied
	}
	if c.AllowedNetworks, err = parsePrefixes(allowed); err != nil {
		return nil, fmt.Errorf("CORRAL_ALLOWED_NETWORKS: %w", err)
	}
	if extra := env("CORRAL_DENIED_NETWORKS", ""); extra != "" {
		denied += "," + extra
	}
	if c.DeniedNetworks, err = parsePrefixes(denied); err != nil {
		return nil, fmt.Errorf("CORRAL_DENIED_NETWORKS: %w", err)
	}
	if c.TrustedProxies, err = parsePrefixes(env("CORRAL_TRUSTED_PROXIES", "")); err != nil {
		return nil, fmt.Errorf("CORRAL_TRUSTED_PROXIES: %w", err)
	}

	if c.DetachTimeout, err = envDuration("CORRAL_DETACH_TIMEOUT", 24*time.Hour); err != nil {
		return nil, err
	}
	if c.ReconnectWindow, c.ReconnectDisabled, err = envReconnectWindow("CORRAL_RECONNECT_WINDOW", DefaultReconnectWindow); err != nil {
		return nil, err
	}
	if c.LoginIdleTimeout, err = envDuration("CORRAL_LOGIN_IDLE_TIMEOUT", 7*24*time.Hour); err != nil {
		return nil, err
	}
	if c.LoginAbsoluteLimit, err = envDuration("CORRAL_LOGIN_MAX_AGE", 30*24*time.Hour); err != nil {
		return nil, err
	}
	if v := env("CORRAL_MAX_SESSIONS_PER_USER", ""); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return nil, fmt.Errorf("CORRAL_MAX_SESSIONS_PER_USER: invalid %q", v)
		}
		c.MaxSessionsPerUser = n
	}
	if v := env("CORRAL_SSH_MAX_SESSIONS", ""); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 4 || n > 1000 {
			return nil, fmt.Errorf("CORRAL_SSH_MAX_SESSIONS: invalid %q (expected 4..1000)", v)
		}
		c.SSHMaxSessions = n
	}
	if err := c.loadCodeServer(); err != nil {
		return nil, err
	}
	if err := c.loadRecording(); err != nil {
		return nil, err
	}
	if err := c.loadCorrald(); err != nil {
		return nil, err
	}
	if err := c.loadAuxLLM(); err != nil {
		return nil, err
	}
	if err := c.loadSpeech(); err != nil {
		return nil, err
	}
	if err := c.loadExitedAgents(); err != nil {
		return nil, err
	}
	if err := c.loadScreenMatchV2(); err != nil {
		return nil, err
	}
	if err := c.loadApprovalReceipts(); err != nil {
		return nil, err
	}
	if v := env("CORRAL_UPLOAD_MAX_MB", ""); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return nil, fmt.Errorf("CORRAL_UPLOAD_MAX_MB: invalid %q", v)
		}
		c.UploadMaxBytes = int64(n) << 20
	}
	if c.OIDC, err = loadOIDC(); err != nil {
		return nil, err
	}
	switch c.LocalLogin = strings.ToLower(strings.TrimSpace(env("CORRAL_LOCAL_LOGIN", LocalLoginAll))); c.LocalLogin {
	case LocalLoginAll, LocalLoginAdmins:
	case LocalLoginOff:
		if c.OIDC == nil {
			return nil, errors.New("CORRAL_LOCAL_LOGIN=off needs single sign-on (CORRAL_OIDC_ISSUER): no one could sign in")
		}
	default:
		return nil, fmt.Errorf("CORRAL_LOCAL_LOGIN: all, admins or off, got %q", c.LocalLogin)
	}
	return c, nil
}

// OIDCConfig is single sign-on with an OpenID Connect provider: its
// issuer (discovered from it), the client Corral is registered as, what to
// ask for, and how groups decide who gets in and who is an administrator.
type OIDCConfig struct {
	Issuer              string
	ClientID            string
	ClientSecret        string
	Scopes              []string
	GroupsClaim         string   // a claim's name, or a dotted path to one (realm_access.roles)
	Allowed             []string // groups one must be in to sign in
	AllowedEmailDomains []string // verified email domains allowed to sign in (exact "example.com" or ".example.com" for domain + subdomains)
	OpenSignup          bool     // allow immediate SSO signup without CORRAL_OIDC_ALLOWED_GROUPS or CORRAL_OIDC_ALLOWED_EMAIL_DOMAINS
	Admins              []string // groups whose members are administrators, decided at each sign-in; none: roles kept in Corral
	Button              string   // the sign-in button's words ("": the page's own)
	EndSession          bool     // signing out also signs out at the provider (where it has an end_session_endpoint)
}

// HasAccessRestriction reports whether at least one OIDC allowlist (groups or
// verified email domains) is configured.
func (c *OIDCConfig) HasAccessRestriction() bool {
	return c != nil && (len(c.Allowed) > 0 || len(c.AllowedEmailDomains) > 0)
}

// NeedsApproval reports whether first-time SSO sign-ins should create disabled
// accounts awaiting administrator approval (no allowlist and OPEN_SIGNUP off).
func (c *OIDCConfig) NeedsApproval() bool {
	return c != nil && !c.HasAccessRestriction() && !c.OpenSignup
}

// LocalLogin values.
const (
	LocalLoginAll    = "all"
	LocalLoginAdmins = "admins"
	LocalLoginOff    = "off"
)

// loadOIDC reads CORRAL_OIDC_*: nil where no issuer is set.
func loadOIDC() (*OIDCConfig, error) {
	issuer := strings.TrimSpace(os.Getenv("CORRAL_OIDC_ISSUER"))
	if issuer == "" {
		for _, k := range []string{"CORRAL_OIDC_CLIENT_ID", "CORRAL_OIDC_CLIENT_SECRET", "CORRAL_OIDC_CLIENT_SECRET_FILE"} {
			if os.Getenv(k) != "" {
				return nil, fmt.Errorf("%s is set but CORRAL_OIDC_ISSUER is not", k)
			}
		}
		return nil, nil
	}
	if err := checkIssuer(issuer); err != nil {
		return nil, err
	}
	c := &OIDCConfig{Issuer: issuer, ClientID: strings.TrimSpace(os.Getenv("CORRAL_OIDC_CLIENT_ID"))}
	if c.ClientID == "" {
		return nil, errors.New("CORRAL_OIDC_ISSUER needs CORRAL_OIDC_CLIENT_ID")
	}
	secret, file := os.Getenv("CORRAL_OIDC_CLIENT_SECRET"), os.Getenv("CORRAL_OIDC_CLIENT_SECRET_FILE")
	switch {
	case secret != "" && file != "":
		return nil, errors.New("set CORRAL_OIDC_CLIENT_SECRET or CORRAL_OIDC_CLIENT_SECRET_FILE, not both")
	case file != "":
		b, err := os.ReadFile(file)
		if err != nil {
			return nil, fmt.Errorf("CORRAL_OIDC_CLIENT_SECRET_FILE: %w", err)
		}
		secret = strings.TrimSpace(string(b))
	}
	if secret == "" {
		return nil, errors.New("CORRAL_OIDC_ISSUER needs CORRAL_OIDC_CLIENT_SECRET or CORRAL_OIDC_CLIENT_SECRET_FILE (Corral is a confidential client)")
	}
	c.ClientSecret = secret
	c.Scopes = []string{"openid"}
	for _, sc := range strings.Fields(strings.ReplaceAll(env("CORRAL_OIDC_SCOPES", "openid profile email"), ",", " ")) {
		if sc != "openid" && !slices.Contains(c.Scopes, sc) {
			c.Scopes = append(c.Scopes, sc)
		}
	}
	c.GroupsClaim = strings.TrimSpace(env("CORRAL_OIDC_GROUPS_CLAIM", "groups"))
	c.Allowed = listOf(os.Getenv("CORRAL_OIDC_ALLOWED_GROUPS"))
	var err error
	if c.AllowedEmailDomains, err = parseEmailDomains(os.Getenv("CORRAL_OIDC_ALLOWED_EMAIL_DOMAINS")); err != nil {
		return nil, err
	}
	switch v := strings.ToLower(strings.TrimSpace(os.Getenv("CORRAL_OIDC_OPEN_SIGNUP"))); v {
	case "", "false", "0", "no":
	case "true", "1", "yes":
		c.OpenSignup = true
	default:
		return nil, fmt.Errorf("CORRAL_OIDC_OPEN_SIGNUP: true or false, got %q", v)
	}
	c.Admins = listOf(os.Getenv("CORRAL_OIDC_ADMIN_GROUPS"))
	c.Button = strings.TrimSpace(os.Getenv("CORRAL_OIDC_BUTTON"))
	switch v := strings.ToLower(strings.TrimSpace(os.Getenv("CORRAL_OIDC_END_SESSION"))); v {
	case "", "false", "0", "no":
	case "true", "1", "yes":
		c.EndSession = true
	default:
		return nil, fmt.Errorf("CORRAL_OIDC_END_SESSION: true or false, got %q", v)
	}
	return c, nil
}

// checkIssuer: an issuer is an https:// URL — or, for trying it out on one
// machine, http:// to localhost or a loopback address — with no query, fragment or credentials.
func checkIssuer(issuer string) error {
	u, err := url.Parse(issuer)
	// (A "?" or "#" even with nothing after it: discovery's path would go into the query or fragment.
	// Whitespace of any kind, U+00A0 and U+3000 among it, nowhere.)
	if err != nil || u.Host == "" || strings.ContainsAny(issuer, "?#") || strings.IndexFunc(issuer, unicode.IsSpace) >= 0 || u.User != nil {
		return fmt.Errorf("CORRAL_OIDC_ISSUER: an absolute URL with no query, fragment or credentials, got %q", issuer)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		h := u.Hostname()
		if h == "localhost" || h == "127.0.0.1" || h == "::1" {
			return nil
		}
	}
	return fmt.Errorf("CORRAL_OIDC_ISSUER must be https:// (http:// only to localhost, for development), got %q", issuer)
}

// listOf: a comma-separated list, its items trimmed, empty ones dropped.
func listOf(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// parseEmailDomains reads CORRAL_OIDC_ALLOWED_EMAIL_DOMAINS: comma-separated
// domain names, lowercased. A plain domain ("example.com") matches only that
// exact domain; a leading dot (".example.com") matches that domain and any of
// its subdomains.
func parseEmailDomains(raw string) ([]string, error) {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		p := strings.ToLower(strings.TrimSpace(part))
		if p == "" {
			continue
		}
		host := strings.TrimPrefix(p, ".")
		if host == "" || !strings.Contains(host, ".") || !dnsName.MatchString(host) {
			return nil, fmt.Errorf("CORRAL_OIDC_ALLOWED_EMAIL_DOMAINS: invalid domain %q (expected e.g. example.com or .example.com)", part)
		}
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out, nil
}

// parsePublicURL parses and normalizes CORRAL_PUBLIC_URL using the same origin
// canonicalization rules as CORRAL_EXTRA_URLS so browser Origin headers match
// regardless of input letter case, default port, or IPv6 formatting. Paths,
// query strings, fragments, and embedded credentials are rejected explicitly.
func parsePublicURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, fmt.Errorf("CORRAL_PUBLIC_URL must be an absolute http(s) URL (e.g. https://ssh.example.com), got %q", raw)
	}
	if u.Path != "" && u.Path != "/" {
		return nil, fmt.Errorf("CORRAL_PUBLIC_URL must not include a path (got %q): Corral must be served at the origin root; use a dedicated subdomain such as https://ssh.example.com instead", raw)
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.User != nil {
		return nil, fmt.Errorf("CORRAL_PUBLIC_URL must not include credentials, query string, or fragment, got %q", raw)
	}
	origin, _, err := extraOrigin(u)
	if err != nil {
		return nil, fmt.Errorf("CORRAL_PUBLIC_URL: %q: %w", raw, err)
	}
	host := strings.TrimPrefix(origin, u.Scheme+"://")
	return &url.URL{Scheme: u.Scheme, Host: host}, nil
}

// parseForwardDomain validates and normalizes CORRAL_FORWARD_DOMAIN into a
// bare lowercase ASCII DNS domain (optional leading dot stripped). Wildcards,
// schemes, ports, paths, IP literals, and non-ASCII names are rejected.
func parseForwardDomain(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	for _, r := range s {
		if r > 0x7f {
			return "", fmt.Errorf("CORRAL_FORWARD_DOMAIN must be an ASCII (xn--) DNS domain name (e.g. ports.example.com), got %q", raw)
		}
	}
	d := strings.ToLower(strings.TrimPrefix(s, "."))
	if d == "" || len(d) > 253 || strings.Contains(d, "://") || strings.ContainsAny(d, " \t\r\n*/:?#@[]") {
		return "", fmt.Errorf("CORRAL_FORWARD_DOMAIN must be a bare DNS domain name without wildcard (*), scheme, port, or path (e.g. ports.example.com), got %q", raw)
	}
	if _, err := netip.ParseAddr(d); err == nil {
		return "", fmt.Errorf("CORRAL_FORWARD_DOMAIN must be a DNS domain name, not an IP address (e.g. ports.example.com), got %q", raw)
	}
	if !dnsName.MatchString(d) {
		return "", fmt.Errorf("CORRAL_FORWARD_DOMAIN must be a bare DNS domain name without wildcard (*), scheme, port, or path (e.g. ports.example.com), got %q", raw)
	}
	labels := strings.Split(d, ".")
	for _, lbl := range labels {
		if len(lbl) > 63 {
			return "", fmt.Errorf("CORRAL_FORWARD_DOMAIN has a label longer than 63 characters, got %q", raw)
		}
	}
	last := labels[len(labels)-1]
	if strings.Trim(last, "0123456789") == "" {
		return "", fmt.Errorf("CORRAL_FORWARD_DOMAIN must be a DNS domain name (e.g. ports.example.com), got %q", raw)
	}
	return d, nil
}

func loadMasterKey(dataDir string) ([]byte, error) {
	val := os.Getenv("CORRAL_MASTER_KEY")
	if path := os.Getenv("CORRAL_MASTER_KEY_FILE"); path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("CORRAL_MASTER_KEY_FILE: %w", err)
		}
		val = strings.TrimSpace(string(b))
	}
	if val == "" {
		dbPath := filepath.Join(dataDir, "corral.db")
		if _, err := os.Stat(dbPath); err == nil {
			return nil, fmt.Errorf("a master key is required, and an existing database was found at %s: "+
				"restore the original CORRAL_MASTER_KEY or CORRAL_MASTER_KEY_FILE used by this instance "+
				"(do not run `corral genkey` to create a new key unless the original key is permanently lost, "+
				"as previously saved credentials cannot be decrypted with a different key)", dbPath)
		}
		return nil, errors.New("a master key is required to encrypt stored credentials: set CORRAL_MASTER_KEY " +
			"or CORRAL_MASTER_KEY_FILE to 32 random bytes in base64 (generate one once with `corral genkey`); " +
			"keep it out of database backups")
	}
	key, err := base64.StdEncoding.DecodeString(val)
	if err != nil || len(key) != 32 {
		return nil, errors.New("master key must be exactly 32 bytes, base64-encoded")
	}
	return key, nil
}

// loadPreviousMasterKey loads the optional previous master key used during
// master key rotation (CORRAL_MASTER_KEY_PREVIOUS or CORRAL_MASTER_KEY_PREVIOUS_FILE).
// Symmetric with loadMasterKey: if both are set, the file wins.
func loadPreviousMasterKey() ([]byte, error) {
	val := os.Getenv("CORRAL_MASTER_KEY_PREVIOUS")
	fromFile := false
	if path := os.Getenv("CORRAL_MASTER_KEY_PREVIOUS_FILE"); path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("CORRAL_MASTER_KEY_PREVIOUS_FILE: %w", err)
		}
		val = strings.TrimSpace(string(b))
		fromFile = true
	}
	if val == "" {
		if fromFile {
			return nil, errors.New("CORRAL_MASTER_KEY_PREVIOUS_FILE is empty; must contain 32 bytes, base64-encoded")
		}
		return nil, nil
	}
	key, err := base64.StdEncoding.DecodeString(val)
	if err != nil || len(key) != 32 {
		return nil, errors.New("CORRAL_MASTER_KEY_PREVIOUS must be exactly 32 bytes, base64-encoded")
	}
	return key, nil
}

// RekeyConfig holds the minimal configuration needed by `corral rekey`
// (data directory + current and optional previous master keys).
type RekeyConfig struct {
	DataDir           string
	MasterKey         []byte
	PreviousMasterKey []byte
}

// LoadRekey loads only CORRAL_DATA_DIR and the master key variables so
// `corral rekey` can run without requiring web-server settings like CORRAL_PUBLIC_URL.
func LoadRekey() (*RekeyConfig, error) {
	dataDir := env("CORRAL_DATA_DIR", "./data")
	mk, err := loadMasterKey(dataDir)
	if err != nil {
		return nil, err
	}
	prev, err := loadPreviousMasterKey()
	if err != nil {
		return nil, err
	}
	if len(prev) > 0 && subtle.ConstantTimeCompare(mk, prev) == 1 {
		return nil, errors.New("CORRAL_MASTER_KEY_PREVIOUS must differ from CORRAL_MASTER_KEY: previous master key is identical to current master key")
	}
	return &RekeyConfig{
		DataDir:           dataDir,
		MasterKey:         mk,
		PreviousMasterKey: prev,
	}, nil
}

func parsePrefixes(s string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if !strings.Contains(part, "/") {
			addr, err := netip.ParseAddr(part)
			if err != nil {
				return nil, err
			}
			part = netip.PrefixFrom(addr, addr.BitLen()).String()
		}
		p, err := netip.ParsePrefix(part)
		if err != nil {
			return nil, err
		}
		out = append(out, p.Masked())
	}
	return out, nil
}

// BroadTrustedProxies returns any prefix in prefixes whose mask is shorter than
// /24 for IPv4 (or IPv4-mapped IPv6) or shorter than /64 for IPv6.
func BroadTrustedProxies(prefixes []netip.Prefix) []netip.Prefix {
	var broad []netip.Prefix
	for _, p := range prefixes {
		a := p.Addr()
		switch {
		case a.Is4():
			if p.Bits() < 24 {
				broad = append(broad, p)
			}
		case a.Is4In6():
			if p.Bits() < 120 {
				broad = append(broad, p)
			}
		case a.Is6():
			if p.Bits() < 64 {
				broad = append(broad, p)
			}
		}
	}
	return broad
}

func env(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return def
}

// DefaultReconnectWindow is how long the gateway keeps retrying to reconnect
// recoverable (tmux/herdr) sessions to a host after an unexpected disconnect.
const DefaultReconnectWindow = 12 * time.Hour

// EffectiveReconnectWindow returns the configured reconnect window, or 0 when
// disabled via CORRAL_RECONNECT_WINDOW=0. A zero-valued Config without
// ReconnectDisabled falls back to DefaultReconnectWindow.
func (c *Config) EffectiveReconnectWindow() time.Duration {
	if c == nil {
		return DefaultReconnectWindow
	}
	if c.ReconnectDisabled {
		return 0
	}
	if c.ReconnectWindow > 0 {
		return c.ReconnectWindow
	}
	return DefaultReconnectWindow
}

func envDuration(key string, def time.Duration) (time.Duration, error) {
	v := env(key, "")
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%s: invalid duration %q", key, v)
	}
	return d, nil
}

func envReconnectWindow(key string, def time.Duration) (time.Duration, bool, error) {
	v := env(key, "")
	if v == "" {
		return def, false, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		return 0, false, fmt.Errorf("%s: invalid duration %q", key, v)
	}
	if d == 0 {
		return 0, true, nil
	}
	return d, false, nil
}

func isLoopbackIP(host string) bool {
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

func (c *Config) loadRecording() error {
	switch v := env("CORRAL_RECORDING", "off"); v {
	case "on":
		c.Recording = true
	case "off":
	default:
		return fmt.Errorf("CORRAL_RECORDING must be on or off, got %q", v)
	}
	c.RecordingDays = 30
	if v := env("CORRAL_RECORDING_DAYS", ""); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 3650 {
			return fmt.Errorf("CORRAL_RECORDING_DAYS: a number of days from 1 to 3650, got %q", v)
		}
		c.RecordingDays = n
	}
	c.RecordingMaxBytes = 200 << 20
	if v := env("CORRAL_RECORDING_MAX_MB", ""); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 100000 {
			return fmt.Errorf("CORRAL_RECORDING_MAX_MB: invalid %q", v)
		}
		c.RecordingMaxBytes = int64(n) << 20
	}
	return nil
}

func resolveBundledDir(envKey, subDir, fallback string) string {
	exe, _ := os.Executable()
	return resolveBundledDirWithExe(envKey, subDir, fallback, exe)
}

func resolveBundledDirWithExe(envKey, subDir, fallback, exe string) string {
	if v := env(envKey, ""); v != "" {
		return v
	}
	if exe != "" {
		cand := filepath.Join(filepath.Dir(exe), subDir)
		if st, err := os.Stat(cand); err == nil && st.IsDir() {
			return cand
		}
		if realExe, err := filepath.EvalSymlinks(exe); err == nil && realExe != exe {
			realCand := filepath.Join(filepath.Dir(realExe), subDir)
			if st, err := os.Stat(realCand); err == nil && st.IsDir() {
				return realCand
			}
		}
		if fallback != "" {
			if st, err := os.Stat(fallback); err == nil && st.IsDir() {
				return fallback
			}
		}
		return cand
	}
	if fallback != "" {
		if st, err := os.Stat(fallback); err == nil && st.IsDir() {
			return fallback
		}
	}
	return subDir
}

func (c *Config) loadCorrald() error {
	c.CorraldDir = resolveBundledDir("CORRAL_CORRALD_DIR", "corrald", "/usr/local/share/corral/corrald")
	c.HerdrDir = resolveBundledDir("CORRAL_HERDR_DIR", "herdr", "/usr/local/share/corral/herdr")
	c.GatewayID = strings.TrimSpace(env("CORRAL_GATEWAY_ID", ""))
	if c.GatewayID == "" && c.PublicURL != nil {
		c.GatewayID = c.PublicURL.Hostname()
	}
	if raw, ok := os.LookupEnv("CORRAL_CORRALD_DISABLED"); ok && strings.TrimSpace(raw) != "" {
		c.CorraldAdminDisabledEnv = true
		switch v := strings.ToLower(strings.TrimSpace(raw)); v {
		case "off", "false", "0":
			c.CorraldAdminDisabled = false
		case "on", "true", "1":
			c.CorraldAdminDisabled = true
		default:
			return fmt.Errorf("CORRAL_CORRALD_DISABLED must be on or off, got %q", v)
		}
	} else {
		c.CorraldAdminDisabledEnv = false
		c.CorraldAdminDisabled = false
	}
	return nil
}

func (c *Config) loadExitedAgents() error {
	if raw, ok := os.LookupEnv("CORRAL_EXITED_AGENTS"); ok && strings.TrimSpace(raw) != "" {
		switch v := strings.ToLower(strings.TrimSpace(raw)); v {
		case "off", "false", "0":
			c.ExitedAgents = false
		case "on", "true", "1":
			c.ExitedAgents = true
		default:
			return fmt.Errorf("CORRAL_EXITED_AGENTS must be on or off, got %q", v)
		}
	} else {
		c.ExitedAgents = false
	}
	return nil
}

func (c *Config) loadScreenMatchV2() error {
	if raw, ok := os.LookupEnv("CORRAL_SCREEN_MATCH_V2"); ok && strings.TrimSpace(raw) != "" {
		switch v := strings.ToLower(strings.TrimSpace(raw)); v {
		case "off", "false", "0":
			c.ScreenMatchV2 = false
		case "on", "true", "1":
			c.ScreenMatchV2 = true
		default:
			return fmt.Errorf("CORRAL_SCREEN_MATCH_V2 must be on or off, got %q", v)
		}
	} else {
		c.ScreenMatchV2 = false
	}
	return nil
}

func (c *Config) loadApprovalReceipts() error {
	if raw, ok := os.LookupEnv("CORRAL_APPROVAL_RECEIPTS"); ok && strings.TrimSpace(raw) != "" {
		switch v := strings.ToLower(strings.TrimSpace(raw)); v {
		case "off", "false", "0":
			c.ApprovalReceipts = false
		case "on", "true", "1":
			c.ApprovalReceipts = true
		default:
			return fmt.Errorf("CORRAL_APPROVAL_RECEIPTS must be on or off, got %q", v)
		}
	} else {
		c.ApprovalReceipts = false
	}
	return nil
}

func (c *Config) loadAuxLLM() error {
	if raw := strings.TrimSpace(os.Getenv("CORRAL_AUX_LLM_BASE_URL")); raw != "" {
		if len(raw) > 512 {
			return fmt.Errorf("CORRAL_AUX_LLM_BASE_URL must be at most 512 characters")
		}
		if strings.ContainsAny(raw, "?#") {
			return fmt.Errorf("CORRAL_AUX_LLM_BASE_URL must not include query string or fragment, got %q", raw)
		}
		u, err := url.Parse(raw)
		scheme := ""
		if u != nil {
			scheme = strings.ToLower(u.Scheme)
		}
		if err != nil || (scheme != "http" && scheme != "https") || u.Host == "" || u.Hostname() == "" || u.User != nil {
			return fmt.Errorf("CORRAL_AUX_LLM_BASE_URL must be an http(s) URL without embedded credentials, got %q", raw)
		}
		if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
			return fmt.Errorf("CORRAL_AUX_LLM_BASE_URL must not include query string or fragment, got %q", raw)
		}
		hostname := strings.ToLower(u.Hostname())
		if strings.Contains(hostname, "%") {
			return fmt.Errorf("CORRAL_AUX_LLM_BASE_URL host must not contain an IPv6 zone identifier, got %q", raw)
		}
		port := u.Port()
		if port != "" {
			n, perr := strconv.Atoi(port)
			if perr != nil || n < 1 || n > 65535 {
				return fmt.Errorf("CORRAL_AUX_LLM_BASE_URL has invalid port %q", port)
			}
			if (scheme == "http" && n == 80) || (scheme == "https" && n == 443) {
				port = ""
			} else {
				port = strconv.Itoa(n)
			}
		}
		host := hostname
		if strings.Contains(hostname, ":") {
			host = "[" + hostname + "]"
		}
		if port != "" {
			host += ":" + port
		}
		c.AuxLLMBaseURL = scheme + "://" + host + strings.TrimRight(u.EscapedPath(), "/")
	}
	if raw := strings.TrimSpace(os.Getenv("CORRAL_AUX_LLM_MODEL")); raw != "" {
		if len(raw) > 128 {
			return fmt.Errorf("CORRAL_AUX_LLM_MODEL must be at most 128 characters")
		}
		c.AuxLLMModel = raw
	}
	if raw := strings.TrimSpace(os.Getenv("CORRAL_AUX_LLM_API_KEY")); raw != "" {
		if len(raw) > 4096 {
			return fmt.Errorf("CORRAL_AUX_LLM_API_KEY is too long")
		}
		c.AuxLLMAPIKey = raw
	}
	if raw := strings.TrimSpace(os.Getenv("CORRAL_AUX_LLM_ALLOW_USER")); raw != "" {
		v, ok := parseEnvBool(raw)
		if !ok {
			return fmt.Errorf("CORRAL_AUX_LLM_ALLOW_USER must be on/off or true/false, got %q", raw)
		}
		c.AuxLLMAllowUser = v
	}
	if raw := strings.TrimSpace(os.Getenv("CORRAL_AUX_LLM_THOUGHT_DEFAULT_ENABLED")); raw != "" {
		v, ok := parseEnvBool(raw)
		if !ok {
			return fmt.Errorf("CORRAL_AUX_LLM_THOUGHT_DEFAULT_ENABLED must be on/off or true/false, got %q", raw)
		}
		c.AuxLLMThoughtDefaultEnabled = v
	}
	if raw := strings.TrimSpace(os.Getenv("CORRAL_AUX_LLM_THOUGHT_DEFAULT_MODE")); raw != "" {
		if raw != "translate" && raw != "summarize" {
			return fmt.Errorf("CORRAL_AUX_LLM_THOUGHT_DEFAULT_MODE must be translate or summarize, got %q", raw)
		}
		c.AuxLLMThoughtDefaultMode = raw
	}
	if raw := strings.TrimSpace(os.Getenv("CORRAL_AUX_LLM_THOUGHT_DEFAULT_LANG")); raw != "" {
		switch raw {
		case "zh-CN", "zh-TW", "en", "ja", "ko", "fr", "de", "es":
			c.AuxLLMThoughtDefaultLang = raw
		default:
			return fmt.Errorf("CORRAL_AUX_LLM_THOUGHT_DEFAULT_LANG unsupported language %q", raw)
		}
	}
	if raw := strings.TrimSpace(os.Getenv("CORRAL_AUX_LLM_RATE_LIMIT_RPM")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 || n > 600 {
			return fmt.Errorf("CORRAL_AUX_LLM_RATE_LIMIT_RPM: an integer from 0 to 600, got %q", raw)
		}
		c.AuxLLMRateLimitRPM = n
	}
	if raw := strings.TrimSpace(os.Getenv("CORRAL_AUX_LLM_DAILY_CHARS")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 || n > 50000000 {
			return fmt.Errorf("CORRAL_AUX_LLM_DAILY_CHARS: an integer from 0 to 50000000, got %q", raw)
		}
		c.AuxLLMDailyChars = n
	}
	return nil
}

func normalizeEnvBaseURL(envName, raw string) (string, error) {
	if len(raw) > 512 {
		return "", fmt.Errorf("%s must be at most 512 characters", envName)
	}
	if strings.ContainsAny(raw, "?#") {
		return "", fmt.Errorf("%s must not include query string or fragment, got %q", envName, raw)
	}
	u, err := url.Parse(raw)
	scheme := ""
	if u != nil {
		scheme = strings.ToLower(u.Scheme)
	}
	if err != nil || (scheme != "http" && scheme != "https") || u.Host == "" || u.Hostname() == "" || u.User != nil {
		return "", fmt.Errorf("%s must be an http(s) URL without embedded credentials, got %q", envName, raw)
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", fmt.Errorf("%s must not include query string or fragment, got %q", envName, raw)
	}
	hostname := strings.ToLower(u.Hostname())
	if strings.Contains(hostname, "%") {
		return "", fmt.Errorf("%s host must not contain an IPv6 zone identifier, got %q", envName, raw)
	}
	port := u.Port()
	if port != "" {
		n, perr := strconv.Atoi(port)
		if perr != nil || n < 1 || n > 65535 {
			return "", fmt.Errorf("%s has invalid port %q", envName, port)
		}
		if (scheme == "http" && n == 80) || (scheme == "https" && n == 443) {
			port = ""
		} else {
			port = strconv.Itoa(n)
		}
	}
	host := hostname
	if strings.Contains(hostname, ":") {
		host = "[" + hostname + "]"
	}
	if port != "" {
		host += ":" + port
	}
	return scheme + "://" + host + strings.TrimRight(u.EscapedPath(), "/"), nil
}

func (c *Config) loadSpeech() error {
	if raw := strings.TrimSpace(os.Getenv("CORRAL_SPEECH_BASE_URL")); raw != "" {
		norm, err := normalizeEnvBaseURL("CORRAL_SPEECH_BASE_URL", raw)
		if err != nil {
			return err
		}
		c.SpeechBaseURL = norm
	}
	if raw := strings.TrimSpace(os.Getenv("CORRAL_SPEECH_MODEL")); raw != "" {
		if len(raw) > 128 {
			return fmt.Errorf("CORRAL_SPEECH_MODEL must be at most 128 characters")
		}
		c.SpeechModel = raw
	}
	if raw := strings.TrimSpace(os.Getenv("CORRAL_SPEECH_API_KEY")); raw != "" {
		if len(raw) > 4096 {
			return fmt.Errorf("CORRAL_SPEECH_API_KEY is too long")
		}
		c.SpeechAPIKey = raw
	}
	if raw := strings.TrimSpace(os.Getenv("CORRAL_SPEECH_ALLOW_USER")); raw != "" {
		v, ok := parseEnvBool(raw)
		if !ok {
			return fmt.Errorf("CORRAL_SPEECH_ALLOW_USER must be on/off or true/false, got %q", raw)
		}
		c.SpeechAllowUser = v
	}
	if raw := strings.TrimSpace(os.Getenv("CORRAL_SPEECH_DAILY_MINUTES")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 || n > 1440 {
			return fmt.Errorf("CORRAL_SPEECH_DAILY_MINUTES: an integer from 0 to 1440, got %q", raw)
		}
		c.SpeechDailyMinutes = n
	}
	return nil
}

func parseEnvBool(raw string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "on", "true", "1", "yes":
		return true, true
	case "off", "false", "0", "no":
		return false, true
	default:
		return false, false
	}
}
