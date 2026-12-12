package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/store"
)

var (
	errAuxLLMNotConfigured = errors.New("auxiliary model is not configured")
	errAuxAddrBlocked      = errors.New("destination address is blocked")
	errAuxRedirectBlocked  = errors.New("redirect is not allowed for auxiliary model requests")
)

// auxLLMTarget is a fully resolved auxiliary model connection ready to call.
// Construction is strictly split between resolveOrgAuxLLMFromSnap and
// resolveUserAuxLLM so organization API keys can never be paired with a
// user-supplied URL.
type auxLLMTarget struct {
	Source         string // store.AuxSourceOrg ("org") or store.AuxSourceUser ("user")
	BaseURL        string
	Model          string
	APIKey         string
	KeyFingerprint string // 64-bit irreversible fingerprint (or "none") for cache isolation
	ConfigVersion  string // org snapshot version ("o<N>") or user config updated_at ("u<T>")
	ConnVersion    string // opaque version tag matching GET /api/me/translate conn_version
	AdminRules     bool   // true only for organization / admin-tested connections
	EndUser        string // OpenAI standard "user" field; set only for org connections
}

type auxLLMCallError struct {
	Kind       string // "timeout", "dns", "conn_refused", "tls", "blocked", "redirect", "network", "upstream_status", "invalid_response", "empty_response"
	StatusCode int
	Detail     string // raw upstream body or transport message; NEVER shown raw to regular users
	Err        error
}

func (e *auxLLMCallError) Error() string {
	return formatAuxErrorForUser(e)
}

func (e *auxLLMCallError) Unwrap() error {
	return e.Err
}

func auxEndUserID(userID int64) string {
	if userID <= 0 {
		return ""
	}
	return fmt.Sprintf("corral-user-%d", userID)
}

// nonPublicGlobalPrefixes lists address ranges that netip.Addr.IsGlobalUnicast()
// reports as true, yet are NOT routable public Internet addresses ("this network"
// 0.0.0.0/8, CGNAT/shared, Azure WireServer, documentation, benchmarking,
// deprecated IPv6 site-local, reserved/future-use, discard-only, and
// IPv4-embedding transition prefixes). Well-known NAT64 (64:ff9b::/96) is
// handled separately in userAuxAddrBlocked by checking its embedded IPv4 address.
var nonPublicGlobalPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),        // RFC 1122 "this network" (incl. 0.0.0.1)
	netip.MustParsePrefix("100.64.0.0/10"),    // RFC 6598 Shared Address Space / CGNAT (incl. 100.100.100.200)
	netip.MustParsePrefix("168.63.129.16/32"), // Azure WireServer
	netip.MustParsePrefix("192.0.0.0/24"),     // IETF Protocol Assignments
	netip.MustParsePrefix("192.0.2.0/24"),     // TEST-NET-1
	netip.MustParsePrefix("198.18.0.0/15"),    // Benchmarking
	netip.MustParsePrefix("198.51.100.0/24"),  // TEST-NET-2
	netip.MustParsePrefix("203.0.113.0/24"),   // TEST-NET-3
	netip.MustParsePrefix("240.0.0.0/4"),      // Reserved / Future Use (incl. broadcast)
	netip.MustParsePrefix("100::/64"),         // RFC 6666 Discard-Only
	netip.MustParsePrefix("2001:10::/28"),     // ORCHID
	netip.MustParsePrefix("2001:20::/28"),     // ORCHIDv2
	netip.MustParsePrefix("2001:db8::/32"),    // Documentation
	netip.MustParsePrefix("3fff::/20"),        // RFC 9637 Documentation
	netip.MustParsePrefix("5f00::/16"),        // SRv6
	netip.MustParsePrefix("fec0::/10"),        // Deprecated IPv6 Site-Local
	netip.MustParsePrefix("64:ff9b::/96"),     // NAT64 well-known (allowed only via embedded public IPv4 in userAuxAddrBlocked)
	netip.MustParsePrefix("64:ff9b:1::/48"),   // NAT64 local-use
	netip.MustParsePrefix("::ffff:0:0:0/96"),  // SIIT
	netip.MustParsePrefix("2002::/16"),        // 6to4
	netip.MustParsePrefix("2001::/32"),        // Teredo
}

// Blocked address prefixes for admin-configured auxiliary model endpoints.
// Private/internal/loopback addresses are intentionally permitted for self-hosted
// gateways, while unspecified, link-local, cloud metadata, reserved, and multicast
// addresses remain blocked.
var blockedAdminAuxPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.100.100.200/32"),
	netip.MustParsePrefix("168.63.129.16/32"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("::/128"),
	netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("fd00:ec2::254/128"),
	netip.MustParsePrefix("ff00::/8"),
}

var (
	auxNAT64      = netip.MustParsePrefix("64:ff9b::/96")
	auxNAT64Local = netip.MustParsePrefix("64:ff9b:1::/48")
	auxSIIT       = netip.MustParsePrefix("::ffff:0:0:0/96")
	auxSixToFour  = netip.MustParsePrefix("2002::/16")
	auxTeredo     = netip.MustParsePrefix("2001::/32")
	auxCompat4    = netip.MustParsePrefix("::/96")
)

func auxEmbedded4(a netip.Addr) []netip.Addr {
	if !a.Is6() {
		return nil
	}
	b := a.As16()
	v4 := func(x, y, z, w byte) netip.Addr { return netip.AddrFrom4([4]byte{x, y, z, w}) }
	switch {
	case auxNAT64.Contains(a), auxSIIT.Contains(a):
		return []netip.Addr{v4(b[12], b[13], b[14], b[15])}
	case auxCompat4.Contains(a):
		if b[12] == 0 {
			return nil
		}
		return []netip.Addr{v4(b[12], b[13], b[14], b[15])}
	case auxNAT64Local.Contains(a):
		var out []netip.Addr
		for _, c := range []netip.Addr{
			v4(b[6], b[7], b[9], b[10]),
			v4(b[7], b[9], b[10], b[11]),
			v4(b[9], b[10], b[11], b[12]),
			v4(b[12], b[13], b[14], b[15]),
		} {
			if c.As4()[0] != 0 {
				out = append(out, c)
			}
		}
		return out
	case auxSixToFour.Contains(a):
		return []netip.Addr{v4(b[2], b[3], b[4], b[5])}
	case auxTeredo.Contains(a):
		return []netip.Addr{v4(b[4], b[5], b[6], b[7]), v4(^b[12], ^b[13], ^b[14], ^b[15])}
	}
	return nil
}

// userAuxAddrAllowedOne enforces a strict global-unicast public IP allowlist
// for user-supplied auxiliary model endpoints. Any address with an IPv6 zone,
// non-global-unicast address, RFC1918/ULA private address, or special/reserved
// range is rejected.
func userAuxAddrAllowedOne(a netip.Addr) bool {
	if !a.IsValid() || a.Zone() != "" {
		return false
	}
	a = a.Unmap()
	if !a.IsGlobalUnicast() || a.IsPrivate() {
		return false
	}
	for _, p := range nonPublicGlobalPrefixes {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

func userAuxAddrBlocked(a netip.Addr) bool {
	if !a.IsValid() || a.Zone() != "" {
		return true
	}
	a = a.Unmap()
	if auxNAT64.Contains(a) {
		// Well-known NAT64 (64:ff9b::/96): permit only when the embedded IPv4
		// address is itself a routable public global-unicast address.
		v4s := auxEmbedded4(a)
		if len(v4s) == 0 {
			return true
		}
		for _, v4 := range v4s {
			if !userAuxAddrAllowedOne(v4) {
				return true
			}
		}
		return false
	}
	if !userAuxAddrAllowedOne(a) {
		return true
	}
	for _, v4 := range auxEmbedded4(a) {
		if !userAuxAddrAllowedOne(v4) {
			return true
		}
	}
	return false
}

func adminAuxAddrBlocked(a netip.Addr) bool {
	if !a.IsValid() || a.Zone() != "" {
		return true
	}
	a = a.Unmap()
	for _, p := range blockedAdminAuxPrefixes {
		if p.Contains(a) {
			return true
		}
	}
	for _, v4 := range auxEmbedded4(a) {
		for _, p := range blockedAdminAuxPrefixes {
			if p.Contains(v4) {
				return true
			}
		}
	}
	return false
}

func validateAuxHost(ctx context.Context, host string, blocked func(netip.Addr) bool, resolver *net.Resolver) ([]netip.Addr, error) {
	if host == "" {
		return nil, errAuxAddrBlocked
	}
	// Reject any IPv6 zone identifier (e.g. ::1%lo or fe80::1%eth0).
	if strings.Contains(host, "%") {
		return nil, errAuxAddrBlocked
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if blocked(ip) {
			return nil, errAuxAddrBlocked
		}
		return []netip.Addr{ip.Unmap()}, nil
	}
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	ips, err := resolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, errors.New("no addresses resolved")
	}
	out := make([]netip.Addr, 0, len(ips))
	for _, ip := range ips {
		if blocked(ip) {
			return nil, errAuxAddrBlocked
		}
		out = append(out, ip.Unmap())
	}
	return out, nil
}

// auxValidatingTransport enforces target IP policy for auxiliary model and
// speech outbound requests:
//   - Personal (user) connections ALWAYS connect directly (never via an
//     HTTP(S) proxy) using DialContext IP pinning against the strict public
//     global-unicast allowlist while preserving the original hostname for TLS
//     SNI and certificate verification.
//   - Organization (admin) connections may use an outbound proxy when
//     configured: IP literals and IPv6 zones are validated locally (blocking
//     metadata, link-local, multicast, unspecified), while domain names are
//     delegated to the proxy without forcing local DNS so environments where
//     only the proxy can resolve external/internal names work. Without a proxy,
//     organization connections also connect directly with IP pinning.
type auxValidatingTransport struct {
	blocked func(netip.Addr) bool
	proxyFn func(*http.Request) (*url.URL, error)
	direct  *http.Transport
	proxied *http.Transport
}

func (t *auxValidatingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL == nil || (req.URL.Scheme != "http" && req.URL.Scheme != "https") {
		return nil, errAuxAddrBlocked
	}
	host := req.URL.Hostname()
	if host == "" || strings.Contains(host, "%") {
		return nil, errAuxAddrBlocked
	}
	var proxyURL *url.URL
	if t.proxyFn != nil && t.proxied != nil {
		var err error
		proxyURL, err = t.proxyFn(req)
		if err != nil {
			return nil, err
		}
	}
	if proxyURL != nil {
		if ip, err := netip.ParseAddr(host); err == nil {
			if t.blocked(ip) {
				return nil, errAuxAddrBlocked
			}
			return t.proxied.RoundTrip(req)
		}
		return t.proxied.RoundTrip(req)
	}
	return t.direct.RoundTrip(req)
}

func newAuxHTTPClientWithProxy(
	blocked func(netip.Addr) bool,
	adminRules bool,
	proxyFn func(*http.Request) (*url.URL, error),
	resolver *net.Resolver,
) *http.Client {
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	directTr := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := validateAuxHost(ctx, host, blocked, resolver)
			if err != nil {
				return nil, err
			}
			var lastErr error
			for _, ip := range ips {
				conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
				if err == nil {
					return conn, nil
				}
				lastErr = err
			}
			if lastErr == nil {
				lastErr = errors.New("no addresses resolved")
			}
			return nil, lastErr
		},
	}
	// Personal (user-supplied) connections must always connect directly with
	// IP-pinned dialing and never route through an outbound proxy.
	var effectiveProxyFn func(*http.Request) (*url.URL, error)
	var proxiedTr *http.Transport
	if adminRules && proxyFn != nil {
		effectiveProxyFn = proxyFn
		proxiedTr = &http.Transport{
			Proxy:       proxyFn,
			DialContext: dialer.DialContext,
		}
	}
	checkRedirect := func(*http.Request, []*http.Request) error {
		return errAuxRedirectBlocked
	}
	if adminRules {
		checkRedirect = func(req *http.Request, via []*http.Request) error {
			if len(via) == 0 {
				return errAuxRedirectBlocked
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return errAuxRedirectBlocked
			}
			orig := via[0].URL
			if !strings.EqualFold(req.URL.Host, orig.Host) || !strings.EqualFold(req.URL.Scheme, orig.Scheme) {
				return errAuxRedirectBlocked
			}
			if len(via) >= 3 {
				return errAuxRedirectBlocked
			}
			return nil
		}
	}
	return &http.Client{
		Timeout: translateUpstreamTime,
		Transport: &auxValidatingTransport{
			blocked: blocked,
			proxyFn: effectiveProxyFn,
			direct:  directTr,
			proxied: proxiedTr,
		},
		CheckRedirect: checkRedirect,
	}
}

func newAuxHTTPClient(blocked func(netip.Addr) bool, adminRules bool) *http.Client {
	var proxyFn func(*http.Request) (*url.URL, error)
	if adminRules {
		proxyFn = http.ProxyFromEnvironment
	}
	return newAuxHTTPClientWithProxy(blocked, adminRules, proxyFn, net.DefaultResolver)
}

func (s *Server) userAuxHTTP() *http.Client {
	if s.translateClient != nil {
		return s.translateClient
	}
	s.translateClientOnce.Do(func() {
		s.translateDefaultClient = newAuxHTTPClient(userAuxAddrBlocked, false)
	})
	return s.translateDefaultClient
}

func (s *Server) adminAuxHTTP() *http.Client {
	if s.adminAuxClient != nil {
		return s.adminAuxClient
	}
	s.adminAuxClientOnce.Do(func() {
		s.adminAuxDefaultClient = newAuxHTTPClient(adminAuxAddrBlocked, true)
	})
	return s.adminAuxDefaultClient
}

func (s *Server) auxHTTPClient(adminRules bool) *http.Client {
	if adminRules {
		return s.adminAuxHTTP()
	}
	return s.userAuxHTTP()
}

// canonicalAuxURL normalizes scheme, hostname, default port, and trailing slash
// on path while rejecting query strings, fragments, embedded credentials, and
// IPv6 zone identifiers.
func canonicalAuxURL(raw string) (string, bool) {
	norm, err := normalizeTranslateBaseURL(raw)
	if err != nil {
		return "", false
	}
	return norm, true
}

// sameNormalizedAuxURL returns true only when both URLs are valid canonical
// auxiliary base URLs with identical scheme, host, effective port, and path.
func sameNormalizedAuxURL(rawA, rawB string) bool {
	ca, okA := canonicalAuxURL(rawA)
	cb, okB := canonicalAuxURL(rawB)
	return okA && okB && ca == cb
}

func auxUserConnVersion(cfg *store.TranslateConfig) string {
	keyTag := "none"
	if len(cfg.Ciphertext) > 0 {
		ks := sha256.Sum256(cfg.Ciphertext)
		keyTag = hex.EncodeToString(ks[:8])
	}
	normURL, ok := canonicalAuxURL(cfg.BaseURL)
	if !ok {
		normURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("user|%d|%s|%s|%s", cfg.UpdatedAt, normURL, cfg.Model, keyTag)))
	return "user:" + hex.EncodeToString(sum[:8])
}

// effectiveTranslateConfig returns the user's thinking-translation preferences,
// applying organization defaults for new users who have never saved settings.
func (s *Server) effectiveTranslateConfig(ctx context.Context, userID int64) (*store.TranslateConfig, error) {
	cfg, err := s.store.TranslateConfigOf(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !cfg.HasSaved && s.sysSettings != nil {
		cfg.Enabled = s.sysSettings.AuxLLMThoughtDefaultEnabled()
		cfg.Mode = s.sysSettings.AuxLLMThoughtDefaultMode()
		cfg.TargetLang = s.sysSettings.AuxLLMThoughtDefaultLang()
	}
	return cfg, nil
}

// resolveOrgAuxLLMFromSnap builds an auxLLMTarget strictly from a single
// immutable organization snapshot so URL, model, key, and version always match.
func resolveOrgAuxLLMFromSnap(snap orgAuxLLMSnapshot, userID int64) (*auxLLMTarget, error) {
	if !snap.Configured {
		return nil, errAuxLLMNotConfigured
	}
	if snap.DecryptErr != nil {
		return nil, snap.DecryptErr
	}
	baseURL, err := normalizeTranslateBaseURL(snap.BaseURL)
	if err != nil {
		return nil, err
	}
	model := strings.TrimSpace(snap.Model)
	if model == "" {
		return nil, errAuxLLMNotConfigured
	}
	return &auxLLMTarget{
		Source:         store.AuxSourceOrg,
		BaseURL:        baseURL,
		Model:          model,
		APIKey:         snap.APIKey,
		KeyFingerprint: snap.KeyFingerprint,
		ConfigVersion:  fmt.Sprintf("o%d", snap.Version),
		ConnVersion:    "org:" + snap.ConfigTag,
		AdminRules:     true,
		EndUser:        auxEndUserID(userID),
	}, nil
}

// resolveOrgAuxLLM builds an auxLLMTarget strictly from one organization snapshot.
func (s *Server) resolveOrgAuxLLM(userID int64) (*auxLLMTarget, error) {
	if s.sysSettings == nil {
		return nil, errAuxLLMNotConfigured
	}
	return resolveOrgAuxLLMFromSnap(s.sysSettings.AuxOrgSnapshot(), userID)
}

// resolveUserAuxLLM builds an auxLLMTarget strictly from the user's own config.
// It never reads organization settings or organization API keys.
func (s *Server) resolveUserAuxLLM(cfg *store.TranslateConfig) (*auxLLMTarget, error) {
	baseURL, err := normalizeTranslateBaseURL(cfg.BaseURL)
	if err != nil {
		return nil, err
	}
	model := strings.TrimSpace(cfg.Model)
	if model == "" || len(model) > translateMaxModelLen {
		return nil, errors.New("model is required")
	}
	apiKey, err := s.openTranslateKey(cfg)
	if err != nil {
		return nil, err
	}
	return &auxLLMTarget{
		Source:         store.AuxSourceUser,
		BaseURL:        baseURL,
		Model:          model,
		APIKey:         apiKey,
		KeyFingerprint: auxKeyFingerprint(apiKey),
		ConfigVersion:  fmt.Sprintf("u%d", cfg.UpdatedAt),
		ConnVersion:    auxUserConnVersion(cfg),
		AdminRules:     false,
		EndUser:        "",
	}, nil
}

// resolveEffectiveAuxLLM selects the active auxiliary model target for userID
// from a single organization snapshot.
func (s *Server) resolveEffectiveAuxLLM(userID int64, cfg *store.TranslateConfig) (*auxLLMTarget, error) {
	var snap orgAuxLLMSnapshot
	if s.sysSettings != nil {
		snap = s.sysSettings.AuxOrgSnapshot()
	} else {
		snap.AllowUser = true
	}

	if !snap.AllowUser {
		if !snap.Configured {
			return nil, errAuxLLMNotConfigured
		}
		return resolveOrgAuxLLMFromSnap(snap, userID)
	}
	if snap.Configured && cfg.AuxSource != store.AuxSourceUser {
		return resolveOrgAuxLLMFromSnap(snap, userID)
	}
	return s.resolveUserAuxLLM(cfg)
}

// translateCacheKey namespaces cached thought translations/summaries by
// effective connection (source + config version + model + 64-bit URL hash +
// irreversible key fingerprint), mode, and target language so switching
// connections, models, URLs, or API keys never reuses another connection's cache.
func translateCacheKey(mode, targetLang string, target *auxLLMTarget) string {
	base := translateCacheLang(mode, targetLang)
	normURL, ok := canonicalAuxURL(target.BaseURL)
	if !ok {
		normURL = strings.TrimRight(strings.TrimSpace(target.BaseURL), "/")
	}
	sum := sha256.Sum256([]byte(normURL))
	urlTag := hex.EncodeToString(sum[:8]) // 64-bit URL hash
	ver := target.ConfigVersion
	if ver == "" {
		ver = "0"
	}
	keyTag := target.KeyFingerprint
	if keyTag == "" {
		keyTag = "none"
	}
	return "v3|" + target.Source + "|" + ver + "|" + target.Model + "|" + urlTag + "|" + keyTag + "|" + base
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n >= maxRunes {
			b.WriteString("…")
			break
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

func auxStatusCategory(code int) string {
	switch {
	case code == http.StatusUnauthorized:
		return "authentication failed"
	case code == http.StatusForbidden:
		return "access forbidden"
	case code == http.StatusNotFound:
		return "model or endpoint not found"
	case code == http.StatusTooManyRequests:
		return "rate limited"
	case code >= 500:
		return "upstream server error"
	default:
		return "request rejected"
	}
}

// formatAuxErrorForUser returns a safe category + status message for regular
// users (including personal connection tests) with zero raw transport errors,
// zero resolver addresses or internal hostnames, and zero upstream response bodies.
func formatAuxErrorForUser(err error) string {
	var ce *auxLLMCallError
	if errors.As(err, &ce) {
		switch ce.Kind {
		case "timeout":
			return "connection timed out"
		case "dns":
			return "could not resolve hostname"
		case "conn_refused":
			return "connection refused by remote host"
		case "tls":
			return "TLS handshake or certificate verification failed"
		case "blocked":
			return "destination address is blocked by policy"
		case "redirect":
			return "redirect is not allowed"
		case "network":
			return "network connection failed"
		case "upstream_status":
			return fmt.Sprintf("upstream service returned %d: %s", ce.StatusCode, auxStatusCategory(ce.StatusCode))
		case "invalid_response":
			return "unexpected upstream response format"
		case "empty_response":
			return "empty upstream response"
		}
	}
	if errors.Is(err, errAuxAddrBlocked) {
		return "destination address is blocked by policy"
	}
	if errors.Is(err, errAuxRedirectBlocked) {
		return "redirect is not allowed"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "connection timed out"
	}
	return "upstream request failed"
}

var reAuxAPIKey = regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{8,}\b`)

func redactAuxDetail(raw, secretToRedact string) string {
	detail := strings.TrimSpace(raw)
	if detail == "" {
		return ""
	}
	if secretToRedact != "" {
		detail = strings.ReplaceAll(detail, secretToRedact, "…")
	}
	detail = reAuxAPIKey.ReplaceAllString(detail, "…")
	detail = maskSecrets(detail)
	detail = strings.Join(strings.Fields(detail), " ")
	return truncateRunes(detail, 200)
}

func (s *Server) logPersonalConnectionTestError(endpoint string, userID int64, err error, secretToRedact string) {
	if s.log == nil || err == nil {
		return
	}
	kind := "unknown"
	rawDetail := err.Error()
	var ace *auxLLMCallError
	if errors.As(err, &ace) {
		kind = ace.Kind
		if ace.Detail != "" {
			rawDetail = ace.Detail
		}
	}
	s.log.Warn("personal connection test failed",
		"endpoint", endpoint,
		"user_id", userID,
		"kind", kind,
		"detail", redactAuxDetail(rawDetail, secretToRedact),
	)
}

// formatAuxErrorForAdminOrSelfTest returns a diagnostic message with secrets
// masked and truncated, suitable ONLY for the admin test endpoints.
func formatAuxErrorForAdminOrSelfTest(err error, secretToRedact string) string {
	var ce *auxLLMCallError
	if !errors.As(err, &ce) {
		return formatAuxErrorForUser(err)
	}
	detail := redactAuxDetail(ce.Detail, secretToRedact)
	switch ce.Kind {
	case "upstream_status":
		if detail != "" {
			return fmt.Sprintf("auxiliary model returned %d (%s): %s", ce.StatusCode, auxStatusCategory(ce.StatusCode), detail)
		}
		return fmt.Sprintf("auxiliary model returned %d: %s", ce.StatusCode, auxStatusCategory(ce.StatusCode))
	case "timeout", "dns", "conn_refused", "tls", "blocked", "redirect", "network":
		base := formatAuxErrorForUser(ce)
		if detail != "" {
			return base + ": " + detail
		}
		return base
	default:
		return formatAuxErrorForUser(ce)
	}
}

func (s *Server) callAuxChatLLM(ctx context.Context, target *auxLLMTarget, systemPrompt, text string, temperature float64) (string, error) {
	out, retryNoReasoning, err := s.callAuxChatLLMOnce(ctx, target, systemPrompt, text, temperature, true)
	if err != nil && retryNoReasoning {
		out, _, err = s.callAuxChatLLMOnce(ctx, target, systemPrompt, text, temperature, false)
	}
	return out, err
}

func isAuxTLSError(err error) bool {
	var recErr tls.RecordHeaderError
	if errors.As(err, &recErr) {
		return true
	}
	var verErr *tls.CertificateVerificationError
	if errors.As(err, &verErr) {
		return true
	}
	var alertErr tls.AlertError
	if errors.As(err, &alertErr) {
		return true
	}
	var unkAuth x509.UnknownAuthorityError
	if errors.As(err, &unkAuth) {
		return true
	}
	var certInv x509.CertificateInvalidError
	if errors.As(err, &certInv) {
		return true
	}
	var hostErr x509.HostnameError
	if errors.As(err, &hostErr) {
		return true
	}
	var sysRoots x509.SystemRootsError
	if errors.As(err, &sysRoots) {
		return true
	}
	var constraintErr x509.ConstraintViolationError
	return errors.As(err, &constraintErr)
}

func classifyAuxTransportErr(err error) *auxLLMCallError {
	if errors.Is(err, errAuxAddrBlocked) {
		return &auxLLMCallError{Kind: "blocked", Detail: err.Error(), Err: err}
	}
	if errors.Is(err, errAuxRedirectBlocked) {
		return &auxLLMCallError{Kind: "redirect", Detail: err.Error(), Err: err}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &auxLLMCallError{Kind: "timeout", Detail: err.Error(), Err: err}
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return &auxLLMCallError{Kind: "timeout", Detail: err.Error(), Err: err}
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return &auxLLMCallError{Kind: "dns", Detail: err.Error(), Err: err}
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return &auxLLMCallError{Kind: "conn_refused", Detail: err.Error(), Err: err}
	}
	if isAuxTLSError(err) {
		return &auxLLMCallError{Kind: "tls", Detail: err.Error(), Err: err}
	}
	return &auxLLMCallError{Kind: "network", Detail: err.Error(), Err: err}
}

func (s *Server) callAuxChatLLMOnce(ctx context.Context, target *auxLLMTarget, systemPrompt, text string, temperature float64, withReasoningOff bool) (string, bool, error) {
	payload := map[string]any{
		"model": target.Model,
		"messages": []map[string]string{
			{"role": "system", "content": systemPrompt},
			{"role": "user", "content": text},
		},
		"temperature": temperature,
	}
	if withReasoningOff {
		payload["reasoning_effort"] = "none"
	}
	// Send OpenAI standard "user" identifier only for organization connections so
	// gateways can attribute usage per Corral user.
	if target.Source == store.AuxSourceOrg && target.EndUser != "" {
		payload["user"] = target.EndUser
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return "", false, err
	}
	endpoint, err := translateEndpointURL(target.BaseURL)
	if err != nil {
		return "", false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return "", false, err
	}
	req.Header.Set("Content-Type", "application/json")
	if target.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+target.APIKey)
	}
	resp, err := s.auxHTTPClient(target.AdminRules).Do(req)
	if err != nil {
		return "", false, classifyAuxTransportErr(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, translateMaxRespBytes))
	if err != nil {
		return "", false, classifyAuxTransportErr(err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(raw))
		if len(msg) > 512 {
			msg = msg[:512]
		}
		callErr := &auxLLMCallError{
			Kind:       "upstream_status",
			StatusCode: resp.StatusCode,
			Detail:     msg,
		}
		// Some OpenAI-compatible proxies reject reasoning_effort with HTTP 400; retry once without it.
		if withReasoningOff && resp.StatusCode == http.StatusBadRequest && strings.Contains(strings.ToLower(msg), "reasoning_effort") {
			return "", true, callErr
		}
		return "", false, callErr
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || len(parsed.Choices) == 0 {
		return "", false, &auxLLMCallError{Kind: "invalid_response"}
	}
	out := strings.TrimSpace(parsed.Choices[0].Message.Content)
	if out == "" {
		return "", false, &auxLLMCallError{Kind: "empty_response"}
	}
	return out, false, nil
}

// POST /api/admin/settings/aux-llm/test
func (s *Server) apiAdminTestAuxLLM(w http.ResponseWriter, r *http.Request) {
	var b struct {
		BaseURL    string `json:"base_url"`
		Model      string `json:"model"`
		APIKey     string `json:"api_key"`
		ClearKey   bool   `json:"clear_key"`
		Mode       string `json:"mode"`
		TargetLang string `json:"target_lang"`
	}
	if r.ContentLength != 0 {
		if err := readJSON(r, &b); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
	}

	// Read one immutable organization snapshot so saved URL, model, and API key
	// always belong to the exact same committed configuration.
	snap := s.sysSettings.AuxOrgSnapshot()

	mode := s.sysSettings.AuxLLMThoughtDefaultMode()
	if strings.TrimSpace(b.Mode) != "" {
		var ok bool
		mode, ok = normalizeTranslateMode(b.Mode)
		if !ok {
			writeError(w, http.StatusBadRequest, "bad_request", "unsupported translation mode")
			return
		}
	}
	targetLang := s.sysSettings.AuxLLMThoughtDefaultLang()
	if strings.TrimSpace(b.TargetLang) != "" {
		targetLang = strings.TrimSpace(b.TargetLang)
	}
	if _, ok := translateLangNames[targetLang]; !ok {
		writeError(w, http.StatusBadRequest, "bad_request", "unsupported target language")
		return
	}

	baseURL := snap.BaseURL
	if raw := strings.TrimSpace(b.BaseURL); raw != "" {
		norm, err := normalizeTranslateBaseURL(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		if s.sysSettings.lockReason(SettingAuxLLMBaseURL) == SettingLockEnv && !sameNormalizedAuxURL(norm, snap.BaseURL) {
			writeErrorExtra(w, http.StatusConflict, "env_override", "aux_llm_base_url is controlled by deployment configuration (CORRAL_AUX_LLM_BASE_URL)", map[string]any{
				"field": SettingAuxLLMBaseURL,
				"env":   "CORRAL_AUX_LLM_BASE_URL",
			})
			return
		}
		baseURL = norm
	}
	if baseURL == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "base URL is required")
		return
	}

	model := snap.Model
	if raw := strings.TrimSpace(b.Model); raw != "" {
		if len(raw) > translateMaxModelLen {
			writeError(w, http.StatusBadRequest, "bad_request", "model must be at most 128 characters")
			return
		}
		if s.sysSettings.lockReason(SettingAuxLLMModel) == SettingLockEnv && raw != snap.Model {
			writeErrorExtra(w, http.StatusConflict, "env_override", "aux_llm_model is controlled by deployment configuration (CORRAL_AUX_LLM_MODEL)", map[string]any{
				"field": SettingAuxLLMModel,
				"env":   "CORRAL_AUX_LLM_MODEL",
			})
			return
		}
		model = raw
	}
	if model == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "model is required")
		return
	}

	apiKey := strings.TrimSpace(b.APIKey)
	if len(apiKey) > translateMaxKeyLen {
		writeError(w, http.StatusBadRequest, "bad_request", "API key is too long")
		return
	}
	if apiKey != "" && s.sysSettings.lockReason(SettingAuxLLMAPIKey) == SettingLockEnv {
		writeErrorExtra(w, http.StatusConflict, "env_override", "aux_llm_api_key is controlled by deployment configuration (CORRAL_AUX_LLM_API_KEY)", map[string]any{
			"field": SettingAuxLLMAPIKey,
			"env":   "CORRAL_AUX_LLM_API_KEY",
		})
		return
	}
	// Only reuse the stored/env organization API key when the normalized full URL
	// (scheme, host, effective port, path, and query) matches the saved endpoint.
	// If the admin changed the URL (e.g. /tenant-a/v1 -> /tenant-b/v1) without
	// entering a key while a saved key exists, require re-entering the key.
	if apiKey == "" && !b.ClearKey {
		if snap.BaseURL != "" && sameNormalizedAuxURL(baseURL, snap.BaseURL) {
			if snap.DecryptErr != nil {
				s.internalError(w, r, snap.DecryptErr)
				return
			}
			apiKey = snap.APIKey
		} else if snap.KeySet {
			writeError(w, http.StatusBadRequest, "api_key_required", "API key is required when testing a different endpoint URL")
			return
		}
	}

	sampleIn := "Checking the cache lookup before returning a response.\n\n- Verify `cache.get(key)` returns a fresh entry.\n- Fall back to the upstream API if the entry has expired."
	if targetLang == "en" {
		sampleIn = "先检查缓存命中情况，再返回结果。\n\n- 确认 `cache.get(key)` 返回的是有效条目。\n- 如果缓存已过期，则回退请求上游接口。"
	}

	var uid int64
	if me := currentUser(r); me != nil {
		uid = me.ID
	}
	target := &auxLLMTarget{
		Source:         store.AuxSourceOrg,
		BaseURL:        baseURL,
		Model:          model,
		APIKey:         apiKey,
		KeyFingerprint: auxKeyFingerprint(apiKey),
		ConfigVersion:  fmt.Sprintf("o%d", snap.Version),
		AdminRules:     true,
		EndUser:        auxEndUserID(uid),
	}
	t0 := time.Now()
	tctx, cancel := context.WithTimeout(r.Context(), translateUpstreamTime)
	defer cancel()
	out, err := s.callTranslateLLM(tctx, target, targetLang, mode, sampleIn)
	if err != nil {
		writeError(w, http.StatusBadGateway, "translate_failed", formatAuxErrorForAdminOrSelfTest(err, target.APIKey))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"mode":       mode,
		"original":   sampleIn,
		"sample":     out,
		"latency_ms": time.Since(t0).Milliseconds(),
	})
}

const (
	auxModelsMaxRespBytes = 2 << 20
	auxModelsMaxItems     = 2000
)

var auxModelsTimeout = 15 * time.Second

type auxModelItem struct {
	ID string `json:"id"`
}

func auxModelsEndpointURL(baseURL string) (string, error) {
	norm, err := normalizeTranslateBaseURL(baseURL)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(norm)
	if err != nil {
		return "", err
	}
	u.Path = strings.TrimSuffix(u.Path, "/chat/completions")
	if strings.HasSuffix(u.Path, "/models") {
		return u.String(), nil
	}
	return url.JoinPath(u.String(), "models")
}

func (s *Server) fetchAuxModels(ctx context.Context, baseURL, apiKey string, adminRules bool) ([]auxModelItem, error) {
	endpoint, err := auxModelsEndpointURL(baseURL)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := s.auxHTTPClient(adminRules).Do(req)
	if err != nil {
		return nil, classifyAuxTransportErr(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, auxModelsMaxRespBytes))
	if err != nil {
		return nil, classifyAuxTransportErr(err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(raw))
		if len(msg) > 512 {
			msg = msg[:512]
		}
		return nil, &auxLLMCallError{
			Kind:       "upstream_status",
			StatusCode: resp.StatusCode,
			Detail:     msg,
		}
	}
	var parsed struct {
		Data []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"data"`
		Models []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, &auxLLMCallError{Kind: "invalid_response"}
	}
	seen := make(map[string]struct{})
	ids := make([]string, 0, len(parsed.Data)+len(parsed.Models))
	add := func(rawID string) {
		id := strings.TrimSpace(rawID)
		if id == "" || len(id) > translateMaxModelLen {
			return
		}
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	for _, m := range parsed.Data {
		if m.ID != "" {
			add(m.ID)
		} else {
			add(m.Name)
		}
	}
	if len(ids) == 0 {
		for _, m := range parsed.Models {
			if m.ID != "" {
				add(m.ID)
			} else {
				add(m.Name)
			}
		}
	}
	sort.Strings(ids)
	if len(ids) > auxModelsMaxItems {
		ids = ids[:auxModelsMaxItems]
	}
	out := make([]auxModelItem, len(ids))
	for i, id := range ids {
		out[i] = auxModelItem{ID: id}
	}
	return out, nil
}

// POST /api/admin/settings/aux-llm/models
func (s *Server) apiAdminListAuxLLMModels(w http.ResponseWriter, r *http.Request) {
	var b struct {
		BaseURL  string `json:"base_url"`
		APIKey   string `json:"api_key"`
		ClearKey bool   `json:"clear_key"`
	}
	if r.ContentLength != 0 {
		if err := readJSON(r, &b); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
	}

	snap := s.sysSettings.AuxOrgSnapshot()
	baseURL := snap.BaseURL
	if raw := strings.TrimSpace(b.BaseURL); raw != "" {
		norm, err := normalizeTranslateBaseURL(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		if s.sysSettings.lockReason(SettingAuxLLMBaseURL) == SettingLockEnv && !sameNormalizedAuxURL(norm, snap.BaseURL) {
			writeErrorExtra(w, http.StatusConflict, "env_override", "aux_llm_base_url is controlled by deployment configuration (CORRAL_AUX_LLM_BASE_URL)", map[string]any{
				"field": SettingAuxLLMBaseURL,
				"env":   "CORRAL_AUX_LLM_BASE_URL",
			})
			return
		}
		baseURL = norm
	}
	if baseURL == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "base URL is required")
		return
	}

	apiKey := strings.TrimSpace(b.APIKey)
	if len(apiKey) > translateMaxKeyLen {
		writeError(w, http.StatusBadRequest, "bad_request", "API key is too long")
		return
	}
	if apiKey != "" && s.sysSettings.lockReason(SettingAuxLLMAPIKey) == SettingLockEnv {
		writeErrorExtra(w, http.StatusConflict, "env_override", "aux_llm_api_key is controlled by deployment configuration (CORRAL_AUX_LLM_API_KEY)", map[string]any{
			"field": SettingAuxLLMAPIKey,
			"env":   "CORRAL_AUX_LLM_API_KEY",
		})
		return
	}
	if apiKey == "" && !b.ClearKey {
		if snap.BaseURL != "" && sameNormalizedAuxURL(baseURL, snap.BaseURL) {
			if snap.DecryptErr != nil {
				s.internalError(w, r, snap.DecryptErr)
				return
			}
			apiKey = snap.APIKey
		} else if snap.KeySet {
			writeError(w, http.StatusBadRequest, "api_key_required", "API key is required when querying a different endpoint URL")
			return
		}
	}

	tctx, cancel := context.WithTimeout(r.Context(), auxModelsTimeout)
	defer cancel()
	models, err := s.fetchAuxModels(tctx, baseURL, apiKey, true)
	if err != nil {
		writeError(w, http.StatusBadGateway, "models_fetch_failed", formatAuxErrorForAdminOrSelfTest(err, apiKey))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"models": models,
	})
}

// POST /api/me/translate/models
func (s *Server) apiListUserTranslateModels(w http.ResponseWriter, r *http.Request) {
	var b struct {
		BaseURL  string `json:"base_url"`
		APIKey   string `json:"api_key"`
		ClearKey bool   `json:"clear_key"`
	}
	if r.ContentLength != 0 {
		if err := readJSON(r, &b); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
	}

	var snap orgAuxLLMSnapshot
	if s.sysSettings != nil {
		snap = s.sysSettings.AuxOrgSnapshot()
	} else {
		snap.AllowUser = true
	}
	if !snap.AllowUser {
		writeError(w, http.StatusConflict, "aux_llm_locked", "auxiliary model connection is managed by the administrator")
		return
	}

	uid := currentUser(r).ID
	cfg, err := s.effectiveTranslateConfig(r.Context(), uid)
	if err != nil {
		s.internalError(w, r, err)
		return
	}

	baseURL := cfg.BaseURL
	if raw := strings.TrimSpace(b.BaseURL); raw != "" {
		baseURL, err = normalizeTranslateBaseURL(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
	} else {
		baseURL, err = normalizeTranslateBaseURL(baseURL)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
	}

	apiKey := strings.TrimSpace(b.APIKey)
	if len(apiKey) > translateMaxKeyLen {
		writeError(w, http.StatusBadRequest, "bad_request", "API key is too long")
		return
	}
	if apiKey == "" && !b.ClearKey {
		if sameNormalizedAuxURL(baseURL, cfg.BaseURL) {
			apiKey, err = s.openTranslateKey(cfg)
			if err != nil {
				s.internalError(w, r, err)
				return
			}
		} else if len(cfg.Ciphertext) > 0 {
			writeError(w, http.StatusBadRequest, "api_key_required", "API key is required when querying a different endpoint URL")
			return
		}
	}

	tctx, cancel := context.WithTimeout(r.Context(), auxModelsTimeout)
	defer cancel()
	models, err := s.fetchAuxModels(tctx, baseURL, apiKey, false)
	if err != nil {
		s.logPersonalConnectionTestError("translate_models", uid, err, apiKey)
		writeError(w, http.StatusBadGateway, "models_fetch_failed", formatAuxErrorForUser(err))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"models": models,
	})
}
