// Package notify delivers "an agent needs you" style alerts to a user's devices.
//
// Detection happens on the server (a phone suspends background tabs, so the
// browser cannot be relied on to notice anything). Delivery is Web Push to every
// browser the user enabled, plus an optional webhook the administrator allowed.
package notify

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"

	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/vault"
)

// maxPushPayloadBytes caps plaintext JSON payloads before RFC 8291 aes128gcm
// encryption. Web Push services (Apple APNs, FCM, Mozilla Autopush) enforce a
// 4096-byte encrypted body limit; aes128gcm adds ~86 bytes of salt/header plus
// a 16-byte AEAD tag and padding, so 3000 bytes guarantees safe headroom and
// prevents oversized optional fields (such as summary Targets) from making an
// entire alert undeliverable.
const maxPushPayloadBytes = 3000

// EndpointHash returns the canonical lowercase SHA-256 hex digest of a Web Push
// subscription endpoint, used to identify a browser subscription when matching
// per-device focus state without passing raw push endpoint URLs around.
func EndpointHash(endpoint string) string {
	if endpoint == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(endpoint))
	return hex.EncodeToString(sum[:])
}

func isDoneOrQuietKind(kind string) bool {
	switch kind {
	case "done", "handled", "session_ended":
		return true
	default:
		return false
	}
}

// marshalPushPayload marshals note to JSON while guaranteeing the plaintext
// stays within maxPushPayloadBytes so Web Push encryption never fails with a
// 4096-byte overflow. When over budget, optional fields are shed first
// (in-page enrichment -> Targets -> Actions/Answer -> Body truncation -> Title truncation).
func marshalPushPayload(note Note) []byte {
	payload, _ := json.Marshal(note)
	if len(payload) <= maxPushPayloadBytes {
		return payload
	}
	trimmed := note
	if trimmed.Detail != "" || trimmed.DetailZh != "" || trimmed.Host != "" ||
		trimmed.Agent != "" || trimmed.AgentZh != "" || trimmed.Parent != "" ||
		trimmed.ParentZh != "" || trimmed.At != 0 {
		trimmed.Detail, trimmed.DetailZh = "", ""
		trimmed.Host = ""
		trimmed.Agent, trimmed.AgentZh = "", ""
		trimmed.Parent, trimmed.ParentZh = "", ""
		trimmed.At = 0
		payload, _ = json.Marshal(trimmed)
		if len(payload) <= maxPushPayloadBytes {
			return payload
		}
	}
	if len(trimmed.Targets) > 0 {
		trimmed.Targets = nil
		payload, _ = json.Marshal(trimmed)
		if len(payload) <= maxPushPayloadBytes {
			return payload
		}
	}
	if len(trimmed.Actions) > 0 || trimmed.Answer != "" {
		trimmed.Actions = nil
		trimmed.Answer = ""
		payload, _ = json.Marshal(trimmed)
		if len(payload) <= maxPushPayloadBytes {
			return payload
		}
	}
	for _, limit := range []int{200, 80, 0} {
		if limit == 0 {
			trimmed.Body, trimmed.BodyZh = "", ""
		} else {
			trimmed.Body = clipRunes(trimmed.Body, limit)
			trimmed.BodyZh = clipRunes(trimmed.BodyZh, limit)
		}
		payload, _ = json.Marshal(trimmed)
		if len(payload) <= maxPushPayloadBytes {
			return payload
		}
	}
	for _, limit := range []int{120, 60} {
		trimmed.Title = clipRunes(trimmed.Title, limit)
		trimmed.TitleZh = clipRunes(trimmed.TitleZh, limit)
		payload, _ = json.Marshal(trimmed)
		if len(payload) <= maxPushPayloadBytes {
			return payload
		}
	}
	trimmed.TitleZh, trimmed.BodyZh = "", ""
	payload, _ = json.Marshal(trimmed)
	if len(payload) <= maxPushPayloadBytes {
		return payload
	}
	trimmed.URL = "/"
	payload, _ = json.Marshal(trimmed)
	return payload
}

// Note is one alert.
type Note struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	// The same in Chinese: each device shows the language it uses.
	TitleZh string `json:"title_zh,omitempty"`
	BodyZh  string `json:"body_zh,omitempty"`
	// Rich in-page alert fields for focused browser cards. Ignored by OS/mobile
	// system notifications and webhooks, and shed first by marshalPushPayload
	// if over the Web Push payload budget.
	Host     string   `json:"host,omitempty"`
	Agent    string   `json:"agent,omitempty"`
	AgentZh  string   `json:"agent_zh,omitempty"`
	Parent   string   `json:"parent,omitempty"`
	ParentZh string   `json:"parent_zh,omitempty"`
	Detail   string   `json:"detail,omitempty"`
	DetailZh string   `json:"detail_zh,omitempty"`
	At       int64    `json:"at,omitempty"`      // Unix milliseconds when the alert was emitted
	URL      string   `json:"url"`               // path inside Corral to open on tap
	Targets  []string `json:"targets,omitempty"` // covered target URLs for rate-limit summary alerts
	Tag      string   `json:"tag"`               // same tag replaces the previous alert on the device
	Quiet    bool     `json:"quiet"`             // informational: no banner on platforms that support it
	Kind     string   `json:"kind,omitempty"`    // "needs", "failed", "done", "handled", "session_ended", "test"
	// Buttons, on the platforms that show them (not iOS): each answers with
	// its Action, using Answer.
	Actions []Action `json:"actions,omitempty"`
	Answer  string   `json:"answer,omitempty"` // a single-use token the buttons answer with
	// Replace takes the place of an earlier alert with the same tag that is
	// no longer true (an agent that stopped waiting): devices only, never
	// collapsed or limited. Serialized only when true so sw.js can dismiss
	// any matching in-page alert.
	Replace bool `json:"replace,omitempty"`
	// Distinct is not collapsed with the last alert of its tag (another
	// wait of the same agent); it still counts against the limit.
	Distinct bool `json:"-"`
	// Task / TaskZh optionally carry the agent or session display name for
	// rate-limit summary notifications (not serialized to push payloads).
	Task   string `json:"-"`
	TaskZh string `json:"-"`
	// SummaryKind classifies whether a rate-limited alert belongs in the
	// end-of-window summary (SummaryNeeds / SummaryFailed). Other alerts
	// (SummaryNone: done, terminal alerts, session ended) are dropped on limit.
	SummaryKind SummaryKind `json:"-"`
	// Subagent marks alerts originating from a dispatched sub-agent pane so
	// summary filtering can re-apply user preferences before flushing.
	Subagent bool `json:"-"`
	// HeldToken optionally tags a rate-limited summary item with a caller-owned
	// monotonic round/generation token so CancelHeldRefs can cancel only a
	// specific wait round without affecting a newer round on the same Tag.
	HeldToken uint64 `json:"-"`
	// SummaryCount records how many rate-limited items were aggregated into a
	// summary note so ApplyTitleOnly can produce fixed-copy counts without
	// parsing or keeping agent/session names.
	SummaryCount int `json:"-"`
	// Seq orders the alerts of a tag (set by Send): a device that gets an
	// older one after a newer one (pushes can overtake each other) keeps
	// showing the newer.
	Seq int64 `json:"seq"`
	// Badge: how many agents wait for the person as this goes (set by
	// Send, where the Notifier is told how to count): the app icon's
	// number on the devices, till the page itself says.
	Badge    *int  `json:"badge,omitempty"`
	BadgeFor int64 `json:"badge_for,omitempty"` // (whose: a device signed in to another account since leaves it)
}

// Action is a button on an alert.
type Action struct {
	Action  string `json:"action"` // the key it presses (see Reply)
	Title   string `json:"title"`
	TitleZh string `json:"title_zh,omitempty"`
}

// Push services browsers hand out endpoints for. The gateway only ever POSTs to
// these, so a crafted subscription cannot point it at an internal address.
var defaultPushHosts = []string{".push.apple.com", "fcm.googleapis.com", ".push.services.mozilla.com", ".notify.windows.com"}

type Notifier struct {
	store         *store.Store
	vault         *vault.Vault
	log           *slog.Logger
	vapidPublic   string
	vapidPrivate  string
	subscriber    string
	publicURL     string
	pushHosts     []string
	webhookMu     sync.RWMutex
	webhookPrefix []webhookPrefix
	webhookZh     atomic.Bool // site default webhooks in Chinese (Options.WebhookChinese)
	http          *http.Client
	nowFn         func() time.Time
	mu            sync.Mutex
	recent        map[string]recentEntry // per user+tag, to collapse bursts
	minGap        time.Duration
	sent          map[int64][]time.Time  // per user, the alerts of the last rateWindow
	rateMax       int                    // at most this many per user in rateWindow
	rateWindow    time.Duration          // sliding window for per-user rate limit
	held          map[int64]*heldSummary // per user, alerts held past rateMax until window ends
	nextHeldID    uint64                 // monotonic identity for each heldSummary instance
	stopped       bool
	lastSeq       int64 // the last Note.Seq given
	// Per user, the notes waiting to be delivered, in the order sent: one
	// at a time, so a push service that keeps only the last note of a
	// topic for an offline device keeps the newest. Webhooks have a line of
	// their own, so a slow one does not hold up the devices.
	pushes, hooks lines
	revoked       map[int64]uint64 // per user, bumped when access ends; older queued notes are dropped
	sending       map[*sending]struct{}
	badgeOf       func(userID int64) int                       // (SetBadges; nil: no badge said)
	summaryFilter func(userID int64, item SummaryItem) bool    // (SetSummaryFilter; nil: keep all)
	titleOnlyOf   func(userID int64) bool                      // (SetTitleOnlyCheck; nil: reads UserSettings)
	userLangOf    func(userID int64) string                    // (SetUserLangCheck; nil: reads UserSettings)
	skipSub       func(userID int64, endpointHash string) bool // (SetSkipFocusedSubscription; nil: never skip)
	onSkipReplace func(userID int64, endpointHash, tag string, seq int64)
	onInPageAlert func(userID int64, note Note) map[string]struct{} // (SetInPageAlert; returns subscription hashes that received WS inpage_alert)
	loginValid    func(ctx context.Context, loginHash string) (bool, error)
}

type recentEntry struct {
	at   time.Time
	kind string
}

// sending is one delivery in progress: a push to one registration of a
// device (cancelled when its login or user loses access, or the endpoint is
// registered again), or a webhook (loginHash and endpoint empty; cancelled
// when the user loses access).
type sending struct {
	userID    int64
	loginHash string
	endpoint  string
	version   int64
	cancel    context.CancelFunc
}

type Options struct {
	Subscriber      string       // contact for push services, e.g. "https://ssh.example.com"
	PublicURL       string       // CORRAL_PUBLIC_URL origin for building full links in webhook notifications
	Vault           *vault.Vault // master-key vault for decrypting user_webhook_config credentials
	ExtraPushHosts  []string     // host suffixes to allow besides the major push services
	WebhookPrefixes []string     // URL prefixes users may send webhooks to; empty disables webhooks
	// LoginValid reports whether the browser login a subscription belongs to
	// is still in force, or an error if that could not be checked; nil
	// treats every login as ended.
	LoginValid func(ctx context.Context, loginHash string) (bool, error)
	// WebhookChinese sends webhooks in Chinese (a webhook has no device
	// language to go by).
	WebhookChinese bool
	// RateMax and RateWindow override the default per-user rate limit
	// (10 alerts per minute) when > 0.
	RateMax    int
	RateWindow time.Duration
	// Transport optionally overrides the HTTP transport used for push and
	// webhook requests (primarily for TLS test servers).
	Transport http.RoundTripper
}

func New(ctx context.Context, st *store.Store, log *slog.Logger, opt Options) (*Notifier, error) {
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	prefixes, err := parseWebhookPrefixes(opt.WebhookPrefixes)
	if err != nil {
		return nil, err
	}
	pub, priv, err := vapidKeys(ctx, st, opt.Vault, log)
	if err != nil {
		return nil, err
	}
	rateMax := opt.RateMax
	if rateMax <= 0 {
		rateMax = 10
	}
	rateWin := opt.RateWindow
	if rateWin <= 0 {
		rateWin = defaultRateWindow
	}
	tr := opt.Transport
	if tr == nil {
		tr = &http.Transport{Proxy: http.ProxyFromEnvironment}
	}
	n := &Notifier{
		store: st, vault: opt.Vault, log: log, vapidPublic: pub, vapidPrivate: priv,
		subscriber: opt.Subscriber, publicURL: strings.TrimRight(strings.TrimSpace(opt.PublicURL), "/"),
		pushHosts: append(append([]string{}, defaultPushHosts...), opt.ExtraPushHosts...), webhookPrefix: prefixes,
		// Never follow redirects, for push and webhooks alike: an allowed
		// endpoint must not be able to bounce the gateway to another address.
		http: &http.Client{Timeout: 15 * time.Second, Transport: tr,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		recent: map[string]recentEntry{}, minGap: 20 * time.Second, sent: map[int64][]time.Time{}, rateMax: rateMax, rateWindow: rateWin, held: map[int64]*heldSummary{}, revoked: map[int64]uint64{}, sending: map[*sending]struct{}{}, loginValid: opt.LoginValid,
	}
	n.webhookZh.Store(opt.WebhookChinese)
	return n, nil
}

// SetWebhookChinese updates whether webhooks use Chinese copy at runtime.
func (n *Notifier) SetWebhookChinese(zh bool) {
	if n != nil {
		n.webhookZh.Store(zh)
	}
}

// WebhookChinese reports whether webhooks currently use Chinese copy.
func (n *Notifier) WebhookChinese() bool {
	if n == nil {
		return false
	}
	return n.webhookZh.Load()
}

// webhookPrefix is an allowed webhook destination: exact scheme and host
// (with port), and a path prefix matched on whole segments.
type webhookPrefix struct {
	scheme, host, path string // path always ends with "/"
}

func parseWebhookPrefixes(raw []string) ([]webhookPrefix, error) {
	var out []webhookPrefix
	for _, p := range raw {
		u, err := url.Parse(p)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil ||
			u.Opaque != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || hasDotSegment(u.Path) {
			return nil, fmt.Errorf("webhook prefix %q must be an http(s) URL with a host and an optional path, nothing else", p)
		}
		path := u.EscapedPath()
		if !strings.HasSuffix(path, "/") {
			path += "/" // "https://hooks.example.com" means the whole host, never "hooks.example.com.evil"
		}
		out = append(out, webhookPrefix{scheme: u.Scheme, host: strings.ToLower(u.Host), path: path})
	}
	return out, nil
}

// hasDotSegment reports "." or ".." path segments, which a server may resolve
// to a path outside the allowed prefix.
func hasDotSegment(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if seg == "." || seg == ".." {
			return true
		}
	}
	return false
}

type pushSubscriptionKeysPayload struct {
	P256dh string `json:"p256dh"`
	Auth   string `json:"auth"`
}

// PushSubscriptionAAD returns the vault associated data binding a push
// subscription's encrypted keys to its owning user and endpoint.
// Must stay identical to store.SealedSecret.AAD() for SealedKindPushSubscription.
func PushSubscriptionAAD(userID int64, endpoint string) []byte {
	return []byte("push-sub:" + strconv.FormatInt(userID, 10) + ":" + endpoint)
}

func vapidPrivateAAD() []byte {
	return []byte("system-secret:" + store.SystemSecretVAPIDPrivate)
}

// SealPushSubscriptionKeys encrypts a subscription's p256dh and auth secrets
// with v, bound to (userID, endpoint).
func SealPushSubscriptionKeys(v *vault.Vault, userID int64, endpoint, p256dh, auth string) (vault.Sealed, error) {
	if v == nil {
		return vault.Sealed{}, errors.New("vault is required to seal push subscription keys")
	}
	raw, err := json.Marshal(pushSubscriptionKeysPayload{P256dh: p256dh, Auth: auth})
	if err != nil {
		return vault.Sealed{}, err
	}
	defer clear(raw)
	return v.Seal(raw, PushSubscriptionAAD(userID, endpoint))
}

// OpenPushSubscriptionKeys decrypts a vault-sealed push subscription's keys, or
// falls back to legacy plaintext p256dh/auth columns when not yet migrated.
func OpenPushSubscriptionKeys(v *vault.Vault, s *store.PushSubscription) (p256dh, auth string, err error) {
	if s == nil {
		return "", "", errors.New("push subscription is nil")
	}
	if len(s.KeysCiphertext) == 0 {
		return s.P256dh, s.Auth, nil
	}
	if v == nil {
		return "", "", errors.New("vault is required to decrypt push subscription keys")
	}
	plain, err := v.Open(vault.Sealed{
		Ciphertext: s.KeysCiphertext,
		WrappedKey: s.KeysWrappedKey,
		KeyID:      s.KeysKeyID,
	}, PushSubscriptionAAD(s.UserID, s.Endpoint))
	if err != nil {
		return "", "", err
	}
	defer clear(plain)
	var keys pushSubscriptionKeysPayload
	if err := json.Unmarshal(plain, &keys); err != nil {
		return "", "", fmt.Errorf("decode push subscription keys: %w", err)
	}
	return keys.P256dh, keys.Auth, nil
}

// MigratePushSecrets runs idempotently at startup (once Vault is available) to
// encrypt any legacy plaintext VAPID private key in app_settings and any legacy
// plaintext p256dh/auth columns in push_subscriptions, then removes the
// plaintext copies and runs VACUUM + WAL checkpoint(TRUNCATE) if anything changed.
func MigratePushSecrets(ctx context.Context, st *store.Store, v *vault.Vault, log *slog.Logger) error {
	if st == nil || v == nil {
		return nil
	}
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	cleanedCount := 0

	// 1. Legacy plaintext VAPID private key in app_settings.
	if legacyPriv, ok, err := st.AppSetting(ctx, "vapid_private"); err != nil {
		return fmt.Errorf("read legacy vapid_private: %w", err)
	} else if ok {
		if legacyPriv != "" {
			if _, serr := st.GetSystemSecret(ctx, store.SystemSecretVAPIDPrivate); errors.Is(serr, store.ErrNotFound) {
				sealed, err := v.Seal([]byte(legacyPriv), vapidPrivateAAD())
				if err != nil {
					return fmt.Errorf("seal legacy vapid_private: %w", err)
				}
				if _, err := st.SetSystemSecretOnce(ctx, &store.SystemSecretRow{
					Name:       store.SystemSecretVAPIDPrivate,
					Ciphertext: sealed.Ciphertext,
					WrappedKey: sealed.WrappedKey,
					KeyID:      sealed.KeyID,
				}); err != nil {
					return fmt.Errorf("store sealed vapid_private: %w", err)
				}
			} else if serr != nil {
				return fmt.Errorf("check sealed vapid_private: %w", serr)
			}
		}
		if err := st.DeleteAppSetting(ctx, "vapid_private"); err != nil {
			return fmt.Errorf("delete legacy vapid_private: %w", err)
		}
		cleanedCount++
		log.Info("migrated legacy plaintext VAPID private key to encrypted storage")
	}

	// 2. Legacy plaintext push_subscriptions (p256dh / auth).
	subs, err := st.ListPlaintextPushSubscriptions(ctx)
	if err != nil {
		return fmt.Errorf("list plaintext push subscriptions: %w", err)
	}
	for _, sub := range subs {
		sealed, err := SealPushSubscriptionKeys(v, sub.UserID, sub.Endpoint, sub.P256dh, sub.Auth)
		if err != nil {
			return fmt.Errorf("seal push subscription %d: %w", sub.ID, err)
		}
		updated, err := st.SealPushSubscriptionKeys(ctx, sub.ID, sub.Version, sealed.Ciphertext, sealed.WrappedKey, sealed.KeyID)
		if err != nil {
			return fmt.Errorf("update push subscription %d: %w", sub.ID, err)
		}
		if updated {
			cleanedCount++
		}
	}
	if len(subs) > 0 && cleanedCount > 0 {
		log.Info("migrated legacy plaintext push subscription keys to encrypted storage", "count", len(subs))
	}

	if cleanedCount > 0 {
		if err := st.Vacuum(ctx); err != nil {
			return fmt.Errorf("vacuum after push secrets migration: %w", err)
		}
		log.Info("vacuumed database after encrypting legacy push secrets", "count", cleanedCount)
	}
	return nil
}

func vapidKeys(ctx context.Context, st *store.Store, v *vault.Vault, log *slog.Logger) (string, string, error) {
	if pub, ok, err := st.AppSetting(ctx, "vapid_public"); err != nil {
		return "", "", err
	} else if ok {
		if sec, serr := st.GetSystemSecret(ctx, store.SystemSecretVAPIDPrivate); serr == nil {
			if v == nil {
				return "", "", errors.New("vault is required to decrypt VAPID private key")
			}
			plain, err := v.Open(vault.Sealed{
				Ciphertext: sec.Ciphertext,
				WrappedKey: sec.WrappedKey,
				KeyID:      sec.KeyID,
			}, vapidPrivateAAD())
			if err != nil {
				if errors.Is(err, vault.ErrDecrypt) {
					// Distinguish this system key from ordinary user credentials:
					// never block gateway startup, and never silently overwrite
					// the stored key in case the wrong CORRAL_MASTER_KEY was set
					// by mistake. Disable Web Push and log explicit recovery steps.
					if log != nil {
						log.Error("system VAPID private key cannot be decrypted with current or previous master key; starting with Web Push disabled — restore the original CORRAL_MASTER_KEY (or set CORRAL_MASTER_KEY_PREVIOUS and run `corral rekey`), or run `corral reset-vapid` to generate a new VAPID keypair and re-enable Web Push on devices")
					}
					return "", "", nil
				}
				return "", "", fmt.Errorf("decrypt vapid private key: %w", err)
			}
			priv := string(plain)
			clear(plain)
			// Clean up any leftover legacy plaintext row if one remains.
			_ = st.DeleteAppSetting(ctx, "vapid_private")
			return pub, priv, nil
		} else if !errors.Is(serr, store.ErrNotFound) {
			return "", "", serr
		}
		// Backward-compatible read of legacy plaintext vapid_private in app_settings.
		priv, _, err := st.AppSetting(ctx, "vapid_private")
		if err != nil {
			return "", "", err
		}
		if priv != "" && v != nil {
			sealed, err := v.Seal([]byte(priv), vapidPrivateAAD())
			if err != nil {
				return "", "", err
			}
			if _, err := st.SetSystemSecretOnce(ctx, &store.SystemSecretRow{
				Name:       store.SystemSecretVAPIDPrivate,
				Ciphertext: sealed.Ciphertext,
				WrappedKey: sealed.WrappedKey,
				KeyID:      sealed.KeyID,
			}); err != nil {
				return "", "", err
			}
			_ = st.DeleteAppSetting(ctx, "vapid_private")
			if log != nil {
				log.Info("migrated legacy plaintext VAPID private key to encrypted storage")
			}
		}
		return pub, priv, nil
	}
	priv, pub, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		return "", "", err
	}
	if v != nil {
		sealed, err := v.Seal([]byte(priv), vapidPrivateAAD())
		if err != nil {
			return "", "", err
		}
		// Insert-once so concurrent first starts agree on the stored private key.
		if _, err := st.SetSystemSecretOnce(ctx, &store.SystemSecretRow{
			Name:       store.SystemSecretVAPIDPrivate,
			Ciphertext: sealed.Ciphertext,
			WrappedKey: sealed.WrappedKey,
			KeyID:      sealed.KeyID,
		}); err != nil {
			return "", "", err
		}
		sec, err := st.GetSystemSecret(ctx, store.SystemSecretVAPIDPrivate)
		if err != nil {
			return "", "", err
		}
		plain, err := v.Open(vault.Sealed{
			Ciphertext: sec.Ciphertext,
			WrappedKey: sec.WrappedKey,
			KeyID:      sec.KeyID,
		}, vapidPrivateAAD())
		if err != nil {
			if errors.Is(err, vault.ErrDecrypt) {
				if log != nil {
					log.Error("system VAPID private key cannot be decrypted with current or previous master key; starting with Web Push disabled — restore the original CORRAL_MASTER_KEY (or set CORRAL_MASTER_KEY_PREVIOUS and run `corral rekey`), or run `corral reset-vapid` to generate a new VAPID keypair and re-enable Web Push on devices")
				}
				return "", "", nil
			}
			return "", "", fmt.Errorf("decrypt vapid private key: %w", err)
		}
		priv = string(plain)
		clear(plain)
	} else {
		// Fallback for unit tests running without a vault.
		if priv, err = st.SetAppSettingOnce(ctx, "vapid_private", priv); err != nil {
			return "", "", err
		}
	}
	if pub, err = st.SetAppSettingOnce(ctx, "vapid_public", pub); err != nil {
		return "", "", err
	}
	return pub, priv, nil
}

// ParseWebhookPrefixes validates raw webhook prefixes and returns their
// canonical normalized form ("scheme://host/path/").
func ParseWebhookPrefixes(raw []string) ([]string, error) {
	parsed, err := parseWebhookPrefixes(raw)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(parsed))
	for _, p := range parsed {
		out = append(out, p.scheme+"://"+p.host+p.path)
	}
	return out, nil
}

// SetWebhookPrefixes validates and atomically updates the allowed webhook URL
// prefixes at runtime (used when administrators edit webhook_prefixes in
// System Settings without restarting the gateway).
func (n *Notifier) SetWebhookPrefixes(raw []string) error {
	if n == nil {
		return nil
	}
	parsed, err := parseWebhookPrefixes(raw)
	if err != nil {
		return err
	}
	n.webhookMu.Lock()
	n.webhookPrefix = parsed
	n.webhookMu.Unlock()
	return nil
}

func (n *Notifier) prefixesSnapshot() []webhookPrefix {
	if n == nil {
		return nil
	}
	n.webhookMu.RLock()
	out := n.webhookPrefix
	n.webhookMu.RUnlock()
	return out
}

// PublicKey is the VAPID public key browsers subscribe against (empty when Web
// Push is disabled, e.g. because the stored VAPID private key could not be
// decrypted with the configured master key).
func (n *Notifier) PublicKey() string { return n.vapidPublic }

// PushEnabled reports whether Web Push has a usable VAPID keypair.
func (n *Notifier) PushEnabled() bool {
	return n != nil && n.vapidPublic != "" && n.vapidPrivate != ""
}

// ResetVAPID generates a new VAPID keypair sealed with v, stores it atomically
// in st, and removes existing push subscriptions that were bound to the old key.
func ResetVAPID(ctx context.Context, st *store.Store, v *vault.Vault) (int64, error) {
	if st == nil {
		return 0, errors.New("store is required")
	}
	if v == nil {
		return 0, errors.New("vault is required to seal VAPID private key")
	}
	priv, pub, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		return 0, fmt.Errorf("generate VAPID keys: %w", err)
	}
	privBytes := []byte(priv)
	defer clear(privBytes)
	sealed, err := v.Seal(privBytes, vapidPrivateAAD())
	if err != nil {
		return 0, fmt.Errorf("seal VAPID private key: %w", err)
	}
	return st.ResetVAPIDTx(ctx, pub, &store.SystemSecretRow{
		Name:       store.SystemSecretVAPIDPrivate,
		Ciphertext: sealed.Ciphertext,
		WrappedKey: sealed.WrappedKey,
		KeyID:      sealed.KeyID,
	})
}

func (n *Notifier) WebhooksEnabled() bool { return len(n.prefixesSnapshot()) > 0 }

// WebhookPrefixes returns the normalized administrator-allowed webhook URL prefixes.
// Full prefixes may contain path-scoped credentials and must ONLY be exposed to
// administrators. Non-admin endpoints should use WebhookAllowedOrigins and
// WebhookAllowedChannels instead.
func (n *Notifier) WebhookPrefixes() []string {
	prefixes := n.prefixesSnapshot()
	out := make([]string, 0, len(prefixes))
	for _, p := range prefixes {
		out = append(out, p.scheme+"://"+p.host+p.path)
	}
	return out
}

// WebhookAllowedOrigins returns the deduplicated "scheme://host[:port]" origins
// permitted by CORRAL_WEBHOOK_PREFIXES, without exposing any path prefix that
// might contain path-embedded credentials.
func (n *Notifier) WebhookAllowedOrigins() []string {
	prefixes := n.prefixesSnapshot()
	out := make([]string, 0, len(prefixes))
	seen := make(map[string]struct{}, len(prefixes))
	for _, p := range prefixes {
		origin := p.scheme + "://" + p.host
		if _, dup := seen[origin]; dup {
			continue
		}
		seen[origin] = struct{}{}
		out = append(out, origin)
	}
	return out
}

// WebhookAllowedChannels reports, for each supported webhook channel, whether
// the administrator's CORRAL_WEBHOOK_PREFIXES currently permits that channel's
// official endpoint (or, for generic, whether webhooks are enabled at all).
// Computed strictly server-side so full path prefixes never leave the server.
func (n *Notifier) WebhookAllowedChannels() map[string]bool {
	prefixes := n.prefixesSnapshot()
	out := make(map[string]bool, len(AllWebhookChannels))
	for _, ch := range AllWebhookChannels {
		out[ch] = isChannelAllowedForPrefixes(prefixes, ch)
	}
	return out
}

func isChannelAllowedForPrefixes(prefixes []webhookPrefix, ch string) bool {
	if len(prefixes) == 0 {
		return false
	}
	switch ch {
	case ChannelGeneric:
		return true
	case ChannelBark:
		for _, p := range prefixes {
			if p.scheme == "https" && p.host == "api.day.app" {
				return true
			}
		}
		return false
	case ChannelDingTalk:
		for _, p := range prefixes {
			if p.scheme == "https" && p.host == "oapi.dingtalk.com" &&
				(p.path == "/" || strings.HasPrefix("/robot/send/", p.path) || strings.HasPrefix(p.path, "/robot/send/")) {
				return true
			}
		}
		return false
	case ChannelWeCom:
		for _, p := range prefixes {
			if p.scheme == "https" && p.host == "qyapi.weixin.qq.com" &&
				(p.path == "/" || strings.HasPrefix("/cgi-bin/webhook/send/", p.path) || strings.HasPrefix(p.path, "/cgi-bin/webhook/send/")) {
				return true
			}
		}
		return false
	case ChannelFeishu:
		for _, p := range prefixes {
			if p.scheme == "https" && p.host == "open.feishu.cn" &&
				(p.path == "/" || strings.HasPrefix("/open-apis/bot/v2/hook/", p.path) || strings.HasPrefix(p.path, "/open-apis/bot/v2/hook/")) {
				return true
			}
		}
		return false
	case ChannelTelegram:
		for _, p := range prefixes {
			if p.scheme == "https" && p.host == "api.telegram.org" &&
				(p.path == "/" || strings.HasPrefix(p.path, "/bot")) {
				return true
			}
		}
		return false
	case ChannelNtfy:
		for _, p := range prefixes {
			if p.scheme == "https" && p.host == "ntfy.sh" {
				return true
			}
		}
		return false
	case ChannelSlack:
		for _, p := range prefixes {
			if p.scheme == "https" && p.host == "hooks.slack.com" &&
				(p.path == "/" || strings.HasPrefix("/services/", p.path) || strings.HasPrefix(p.path, "/services/")) {
				return true
			}
		}
		return false
	case ChannelDiscord:
		for _, p := range prefixes {
			if p.scheme == "https" && p.host == "discord.com" &&
				(p.path == "/" || strings.HasPrefix("/api/webhooks/", p.path) || strings.HasPrefix(p.path, "/api/webhooks/")) {
				return true
			}
		}
		return false
	default:
		return false
	}
}

var ErrEndpointNotAllowed = errors.New("push endpoint is not a known push service")

// CheckEndpoint validates a browser-provided push endpoint before we store it.
func (n *Notifier) CheckEndpoint(endpoint string) error {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return ErrEndpointNotAllowed
	}
	host := strings.ToLower(u.Hostname())
	for _, h := range n.pushHosts {
		h = strings.ToLower(h)
		if strings.HasPrefix(h, ".") && strings.HasSuffix(host, h) || host == h {
			return nil
		}
	}
	return ErrEndpointNotAllowed
}

var ErrWebhookNotAllowed = errors.New("webhook URL is not allowed by the administrator")

func (n *Notifier) CheckWebhook(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.Opaque != "" ||
		hasDotSegment(u.Path) {
		return ErrWebhookNotAllowed
	}
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	host := strings.ToLower(u.Host)
	for _, p := range n.prefixesSnapshot() {
		if u.Scheme == p.scheme && host == p.host && (path+"/" == p.path || strings.HasPrefix(path, p.path)) {
			return nil
		}
	}
	return ErrWebhookNotAllowed
}

// SummaryKind classifies whether a rate-limited alert belongs in the
// end-of-window summary (and how it is labelled there).
type SummaryKind string

const (
	SummaryNone   SummaryKind = ""       // not summarized when rate-limited (done, terminal alert, session ended)
	SummaryNeeds  SummaryKind = "needs"  // agent waiting for user action
	SummaryFailed SummaryKind = "failed" // agent stopped with an error
)

// SendOutcome reports how Notifier handled a SendWithOutcome call.
type SendOutcome int

const (
	SendDropped SendOutcome = iota // suppressed by minGap, rate limit (non-summarizable), or stopped
	SendSent                       // enqueued for immediate delivery
	SendHeld                       // rate-limited and queued into the end-of-window summary
)

// SummaryItem describes one rate-limited alert queued for the end-of-window
// summary (passed to the SetSummaryFilter callback before flushing).
type SummaryItem struct {
	Tag       string
	HeldToken uint64
	URL       string
	NameEn    string
	NameZh    string
	Kind      SummaryKind
	Subagent  bool
}

// HeldRef identifies a pending rate-limited summary item by Tag and an optional
// HeldToken. When Token != 0, CancelHeldRefs removes the item only if its
// HeldToken equals Token; when Token == 0, any item with Tag matches.
type HeldRef struct {
	Tag   string
	Token uint64
}

// defaultRateWindow is the window of the per-user limit (rateMax alerts in it).
const (
	defaultRateWindow = time.Minute
	summaryMaxNames   = 5
	summaryNameMax    = 24
)

type heldSummary struct {
	id       uint64
	items    []SummaryItem
	gen      uint64
	flushing bool
	timer    *time.Timer
}

func clipRunes(s string, max int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= max || max <= 0 {
		return string(r)
	}
	if max == 1 {
		return "…"
	}
	return string(r[:max-1]) + "…"
}

func splitTitleTask(title string) string {
	title = strings.TrimSpace(title)
	if _, rest, ok := strings.Cut(title, "："); ok && strings.TrimSpace(rest) != "" {
		return strings.TrimSpace(rest)
	}
	if _, rest, ok := strings.Cut(title, ": "); ok && strings.TrimSpace(rest) != "" {
		return strings.TrimSpace(rest)
	}
	return title
}

func noteSummaryNames(note Note) (en, zh string) {
	en = strings.TrimSpace(note.Task)
	if en == "" {
		en = splitTitleTask(note.Title)
	}
	if en == "" {
		en = strings.TrimSpace(note.Tag)
	}
	zh = strings.TrimSpace(note.TaskZh)
	if zh == "" {
		zh = splitTitleTask(note.TitleZh)
	}
	if zh == "" {
		zh = en
	}
	if en == "" {
		en = zh
	}
	return clipRunes(en, summaryNameMax), clipRunes(zh, summaryNameMax)
}

func buildSummaryNote(items []SummaryItem) Note {
	n := len(items)
	hasNeeds, hasFailed := false, false
	for _, it := range items {
		switch it.Kind {
		case SummaryFailed:
			hasFailed = true
		case SummaryNeeds:
			hasNeeds = true
		}
	}
	allFailed := hasFailed && !hasNeeds

	// Deduplicate by raw display name (without type suffix). When the same
	// display name has both SummaryNeeds and SummaryFailed, merge into one
	// entry whose kind is SummaryFailed.
	type nameEntry struct {
		name string
		kind SummaryKind
	}
	mergeNames := func(pick func(SummaryItem) string) []nameEntry {
		out := make([]nameEntry, 0, n)
		idx := make(map[string]int, n)
		for _, it := range items {
			name := pick(it)
			if pos, ok := idx[name]; ok {
				if it.Kind == SummaryFailed {
					out[pos].kind = SummaryFailed
				}
				continue
			}
			idx[name] = len(out)
			out = append(out, nameEntry{name: name, kind: it.Kind})
		}
		return out
	}
	mergedEn := mergeNames(func(it SummaryItem) string { return it.NameEn })
	mergedZh := mergeNames(func(it SummaryItem) string { return it.NameZh })

	uniqueEn := make([]string, 0, len(mergedEn))
	for _, e := range mergedEn {
		label := e.name
		if !allFailed && e.kind == SummaryFailed {
			label += " (error)"
		}
		uniqueEn = append(uniqueEn, label)
	}
	uniqueZh := make([]string, 0, len(mergedZh))
	for _, e := range mergedZh {
		label := e.name
		if !allFailed && e.kind == SummaryFailed {
			label += "（出错停止）"
		}
		uniqueZh = append(uniqueZh, label)
	}

	var prefixEn, prefixZh string
	if allFailed {
		if n == 1 {
			prefixEn = "1 agent stopped with an error"
		} else {
			prefixEn = fmt.Sprintf("%d agents stopped with an error", n)
		}
		prefixZh = fmt.Sprintf("%d 个智能体出错停止", n)
	} else {
		if n == 1 {
			prefixEn = "1 agent needs you"
		} else {
			prefixEn = fmt.Sprintf("%d agents need you", n)
		}
		prefixZh = fmt.Sprintf("%d 个智能体需要你", n)
	}

	var titleEn, titleZh string
	if len(uniqueEn) <= summaryMaxNames {
		titleEn = fmt.Sprintf("%s: %s", prefixEn, strings.Join(uniqueEn, ", "))
	} else {
		titleEn = fmt.Sprintf("%s: %s and %d more", prefixEn, strings.Join(uniqueEn[:summaryMaxNames], ", "), len(uniqueEn)-summaryMaxNames)
	}
	if len(uniqueZh) <= summaryMaxNames {
		titleZh = fmt.Sprintf("%s：%s", prefixZh, strings.Join(uniqueZh, "、"))
	} else {
		titleZh = fmt.Sprintf("%s：%s 等 %d 个", prefixZh, strings.Join(uniqueZh[:summaryMaxNames], "、"), n)
	}
	noteKind := "needs"
	if allFailed {
		noteKind = "failed"
	}
	var targets []string
	seenTarget := make(map[string]struct{}, len(items))
	targetsComplete := len(items) > 0
	for _, it := range items {
		u := strings.TrimSpace(it.URL)
		if u == "" {
			targetsComplete = false
			break
		}
		if _, dup := seenTarget[u]; !dup {
			seenTarget[u] = struct{}{}
			targets = append(targets, u)
		}
	}
	if !targetsComplete {
		targets = nil
	}
	return Note{
		Title:        titleEn,
		TitleZh:      titleZh,
		Body:         "Tap to view agents needing your attention.",
		BodyZh:       "点击查看需要你处理的智能体。",
		URL:          "/agents?group=needs",
		Targets:      targets,
		Tag:          "summary",
		Quiet:        false,
		Kind:         noteKind,
		SummaryCount: n,
	}
}

func (n *Notifier) window() time.Duration {
	if n.rateWindow > 0 {
		return n.rateWindow
	}
	return defaultRateWindow
}

// SetBadges tells how many agents wait for a person: each note sent says
// it (Note.Badge). Set once, before any is sent. It is called under n.mu
// (and whatever Send's caller holds): it must take only locks that are
// never held while calling Send.
func (n *Notifier) SetBadges(count func(userID int64) int) { n.badgeOf = count }

// SetTitleOnlyCheck registers a fast lookup for whether a user enabled
// "title-only" privacy mode. When unset, Notifier reads notifyTitleOnly from
// store.UserSettings.
func (n *Notifier) SetTitleOnlyCheck(fn func(userID int64) bool) {
	n.mu.Lock()
	n.titleOnlyOf = fn
	n.mu.Unlock()
}

// SetUserLangCheck registers a fast lookup for a user's preferred UI language
// ("zh-CN", "en", or "" when unset). When unset, Notifier reads lang from
// store.UserSettings and falls back to the site default (Options.WebhookChinese).
func (n *Notifier) SetUserLangCheck(fn func(userID int64) string) {
	n.mu.Lock()
	n.userLangOf = fn
	n.mu.Unlock()
}

func (n *Notifier) isWebhookChinese(ctx context.Context, userID int64) bool {
	if n == nil {
		return false
	}
	if userID > 0 {
		n.mu.Lock()
		fn := n.userLangOf
		n.mu.Unlock()
		var lang string
		if fn != nil {
			lang = strings.TrimSpace(fn(userID))
		} else if n.store != nil {
			if raw, err := n.store.UserSettings(ctx, userID); err == nil && strings.TrimSpace(raw) != "" {
				var prefs struct {
					Lang string `json:"lang"`
				}
				if json.Unmarshal([]byte(raw), &prefs) == nil {
					lang = strings.TrimSpace(prefs.Lang)
				}
			}
		}
		if lang != "" {
			return strings.HasPrefix(strings.ToLower(lang), "zh")
		}
	}
	return n.webhookZh.Load()
}

func (n *Notifier) now() time.Time {
	if n != nil && n.nowFn != nil {
		return n.nowFn()
	}
	return time.Now()
}

func (n *Notifier) isTitleOnly(ctx context.Context, userID int64) bool {
	if n == nil || userID <= 0 {
		return true // fail closed when privacy preference cannot be evaluated
	}
	n.mu.Lock()
	fn := n.titleOnlyOf
	n.mu.Unlock()
	if fn != nil {
		return fn(userID)
	}
	if n.store == nil {
		return true
	}
	raw, err := n.store.UserSettings(ctx, userID)
	if err != nil {
		return true // fail closed when user settings cannot be read
	}
	if strings.TrimSpace(raw) == "" {
		return false
	}
	var prefs struct {
		NotifyTitleOnly bool `json:"notifyTitleOnly"`
	}
	if json.Unmarshal([]byte(raw), &prefs) != nil {
		return true // fail closed on unreadable settings JSON
	}
	return prefs.NotifyTitleOnly
}

// deliveryTitleFor returns the sanitized fixed status title recorded in
// push_deliveries in the user's preferred language (falling back to site default).
// It ALWAYS runs through ApplyTitleOnly so raw pane labels, session titles,
// workspace names, prompts, or commands are never written to the delivery log.
func (n *Notifier) deliveryTitleFor(ctx context.Context, userID int64, note Note) string {
	safe := ApplyTitleOnly(note)
	title := strings.TrimSpace(safe.Title)
	if n != nil && n.isWebhookChinese(ctx, userID) && strings.TrimSpace(safe.TitleZh) != "" {
		title = strings.TrimSpace(safe.TitleZh)
	}
	return clipRunes(title, 120)
}

func isSilentDismissReplace(note Note) bool {
	return note.Replace && (note.Kind == "handled" || note.Kind == "session_ended")
}

func (n *Notifier) recordDelivery(ctx context.Context, userID int64, channel, target, kind, title, status, reason string) {
	if n == nil || n.store == nil || userID <= 0 {
		return
	}
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	_ = n.store.RecordPushDelivery(dctx, &store.PushDelivery{
		UserID:  userID,
		Channel: channel,
		Target:  clipRunes(target, 80),
		Kind:    clipRunes(kind, 32),
		Title:   clipRunes(title, 120),
		Status:  status,
		Reason:  clipRunes(reason, 200),
	}, store.MaxPushDeliveriesPerUser)
}

// RecordSuppression records a pre-dispatch suppressed notification attempt
// (e.g. viewing, disabled_by_pref, cooldown) into the user's delivery log.
// The stored title is always derived from fixed status copy + trusted agent
// program type (never raw pane labels or session titles).
func (n *Notifier) RecordSuppression(ctx context.Context, userID int64, channel, target, kind, agent, reason string) {
	if channel == "" {
		channel = "all"
	}
	safeTitle := n.deliveryTitleFor(ctx, userID, Note{Kind: kind, Agent: agent})
	n.recordDelivery(ctx, userID, channel, target, kind, safeTitle, store.DeliverySuppressed, reason)
}

// SetSummaryFilter registers a predicate called outside n.mu before flushing
// an end-of-window summary, so changes to user notification settings during
// the rate-limit window take effect before the summary is delivered.
func (n *Notifier) SetSummaryFilter(fn func(userID int64, item SummaryItem) bool) {
	n.mu.Lock()
	n.summaryFilter = fn
	n.mu.Unlock()
}

// SetSkipFocusedSubscription configures per-device suppression for completion
// and quiet replacement alerts ("done", "handled", "session_ended"): when
// skip(userID, EndpointHash(endpoint)) returns true, that single subscription
// is skipped while all other devices of the user still receive the push.
// Whenever a Replace alert is skipped for a subscription, onSkipReplace is
// invoked with (userID, endpointHash, tag, seq) so the focused browser can
// dismiss its pill and inform its Service Worker not to show older pushes.
func (n *Notifier) SetSkipFocusedSubscription(
	skip func(userID int64, endpointHash string) bool,
	onSkipReplace func(userID int64, endpointHash, tag string, seq int64),
) {
	n.mu.Lock()
	n.skipSub = skip
	n.onSkipReplace = onSkipReplace
	n.mu.Unlock()
}

// SetInPageAlert registers a callback invoked on delivery (after minGap,
// rate-limit, and summary coalescing) so focused browser tabs receive
// real-time in-page alerts even when Web Push is skipped or unsubscribed.
// The callback returns the set of subscription endpoint hashes for which at
// least one focused WebSocket tab actually received the in-page alert; for
// done/handled/session_ended notes, Web Push skips ONLY those subscriptions so
// a focus transition between WS delivery and push dispatch can never drop both.
func (n *Notifier) SetInPageAlert(fn func(userID int64, note Note) map[string]struct{}) {
	n.mu.Lock()
	n.onInPageAlert = fn
	n.mu.Unlock()
}

// stampBadge says on a note how many agents wait for its person, where
// that is counted (0 included: the number on the icon goes).
func (n *Notifier) stampBadge(userID int64, note *Note) {
	if n.badgeOf != nil {
		b := n.badgeOf(userID)
		note.Badge, note.BadgeFor = &b, userID
	}
}

// Send delivers a note to every channel the user set up and returns true when
// it was enqueued for immediate delivery (false when collapsed, dropped, or
// held for end-of-window summary). Callers that need to distinguish held from
// dropped should use SendWithOutcome.
func (n *Notifier) Send(ctx context.Context, userID int64, note Note) bool {
	return n.SendWithOutcome(ctx, userID, note) == SendSent
}

// SendWithOutcome delivers a note and reports whether it was sent immediately
// (SendSent), held for end-of-window summary (SendHeld), or dropped
// (SendDropped). Only SummaryNeeds and SummaryFailed alerts enter the summary;
// lower-priority alerts (SummaryNone: done, terminal alerts, session ended)
// are dropped when rate-limited.
func (n *Notifier) SendWithOutcome(ctx context.Context, userID int64, note Note) SendOutcome {
	key := fmt.Sprintf("%d|%s", userID, note.Tag)
	curDone := isDoneOrQuietKind(note.Kind)

	// Before accounting (recent/sent), when no real-time in-page channel is
	// wired, check whether a completion/quiet alert would be skipped for ALL
	// of the user's push subscriptions because every subscribed device is
	// currently focused. If so, drop without consuming rate-limit quota or
	// recording recent. When an in-page channel IS wired, focused tabs still
	// receive the alert over WebSocket, so minGap/rate-limit/seq accounting
	// must run normally and per-device push skipping happens in deliver().
	var skippedSubHashes []string
	allSubsSkipped := false
	if curDone && n.PushEnabled() {
		n.mu.Lock()
		skipSub := n.skipSub
		hasInPage := n.onInPageAlert != nil
		n.mu.Unlock()
		if skipSub != nil && !hasInPage {
			if subs, err := n.store.PushSubscriptions(ctx, userID); err == nil && len(subs) > 0 {
				all := true
				hashes := make([]string, 0, len(subs))
				for _, s := range subs {
					h := EndpointHash(s.Endpoint)
					if h == "" || !skipSub(userID, h) {
						all = false
						break
					}
					hashes = append(hashes, h)
				}
				if all {
					allSubsSkipped = true
					skippedSubHashes = hashes
				}
			}
		}
	}

	n.mu.Lock()
	now := time.Now()
	win := n.window()
	if note.Replace {
		// If this tag is still held in the pending summary (never pushed to
		// devices), do NOT send a replacement push:
		// - SummaryFailed upgrade: update the held item's kind in place and
		//   return SendHeld so it ships with the summary (push + webhook).
		// - Plain Handled / Done / SessionEnded (SummaryNone): remove from the
		//   pending summary and drop without pushing a phantom replacement.
		if h := n.held[userID]; h != nil && note.Tag != "" {
			for i, it := range h.items {
				if it.Tag == note.Tag {
					if note.SummaryKind == SummaryFailed {
						nameEn, nameZh := noteSummaryNames(note)
						h.items[i].Kind = SummaryFailed
						h.items[i].Subagent = note.Subagent
						if note.URL != "" {
							h.items[i].URL = note.URL
						}
						if nameEn != "" {
							h.items[i].NameEn = nameEn
						}
						if nameZh != "" {
							h.items[i].NameZh = nameZh
						}
						n.mu.Unlock()
						return SendHeld
					}
					h.items = append(h.items[:i:i], h.items[i+1:]...)
					if len(h.items) == 0 && !h.flushing {
						if h.timer != nil {
							h.timer.Stop()
						}
						delete(n.held, userID)
					}
					n.mu.Unlock()
					return SendDropped
				}
			}
		}
		if allSubsSkipped {
			onSkipReplace := n.onSkipReplace
			isDismissReplace := note.Kind != "done" && note.Kind != "failed"
			var seq int64
			if isDismissReplace && note.Tag != "" && onSkipReplace != nil {
				seq = n.nextSeqLocked(now)
			}
			n.mu.Unlock()
			if isDismissReplace && note.Tag != "" && onSkipReplace != nil {
				for _, h := range skippedSubHashes {
					onSkipReplace(userID, h, note.Tag, seq)
				}
			}
			return SendDropped
		}
	} else {
		if allSubsSkipped {
			n.mu.Unlock()
			if !isSilentDismissReplace(note) {
				n.recordDelivery(ctx, userID, "webpush", "", note.Kind, n.deliveryTitleFor(ctx, userID, note), store.DeliverySuppressed, "viewing")
			}
			return SendDropped
		}
		// Completion/quiet alerts must never block a subsequent same-tag
		// "needs" or "failed" alert within minGap (nor should a prior "needs"
		// block an error stop on the same tag).
		if last, ok := n.recent[key]; ok && now.Sub(last.at) < n.minGap && !note.Distinct {
			lastDone := isDoneOrQuietKind(last.kind)
			blocked := !(lastDone && !curDone) && !(note.Kind == "failed" && last.kind != "failed")
			if blocked {
				n.mu.Unlock()
				n.recordDelivery(ctx, userID, "all", "", note.Kind, n.deliveryTitleFor(ctx, userID, note), store.DeliverySuppressed, "cooldown")
				return SendDropped
			}
		}
		recent := n.sent[userID][:0]
		for _, t := range n.sent[userID] {
			if now.Sub(t) < win {
				recent = append(recent, t)
			}
		}
		if len(recent) >= n.rateMax {
			n.sent[userID] = recent
			if note.SummaryKind == SummaryNeeds || note.SummaryKind == SummaryFailed {
				held := n.holdRateLimitedLocked(userID, note, now, recent[0].Add(win))
				n.mu.Unlock()
				n.recordDelivery(ctx, userID, "all", "", note.Kind, n.deliveryTitleFor(ctx, userID, note), store.DeliverySuppressed, "rate_limited")
				if held {
					n.log.Info("push: rate limited, queued for summary", "user", userID, "tag", note.Tag, "kind", note.SummaryKind)
					return SendHeld
				}
				return SendDropped
			}
			n.mu.Unlock()
			n.recordDelivery(ctx, userID, "all", "", note.Kind, n.deliveryTitleFor(ctx, userID, note), store.DeliverySuppressed, "rate_limited")
			n.log.Info("push: rate limited, dropped", "user", userID, "tag", note.Tag)
			return SendDropped
		}
		n.sent[userID] = append(recent, now)
		n.recent[key] = recentEntry{at: now, kind: note.Kind}
	}
	if len(n.recent) > 5000 {
		for k, e := range n.recent {
			if now.Sub(e.at) > time.Hour {
				delete(n.recent, k)
			}
		}
		for u, ts := range n.sent {
			if len(ts) == 0 || now.Sub(ts[len(ts)-1]) > win {
				delete(n.sent, u)
			}
		}
	}
	gen := n.revoked[userID]
	pushIdle, hookIdle := n.enqueueLocked(ctx, userID, gen, now, note)
	n.mu.Unlock()
	n.startDrains(userID, pushIdle, hookIdle)
	return SendSent
}

// holdRateLimitedLocked records a rate-limited SummaryNeeds/SummaryFailed note
// for the end-of-window summary (n.mu held).
func (n *Notifier) holdRateLimitedLocked(userID int64, note Note, now, windowEnd time.Time) bool {
	if n.stopped {
		return false
	}
	if n.held == nil {
		n.held = map[int64]*heldSummary{}
	}
	nameEn, nameZh := noteSummaryNames(note)
	h := n.held[userID]
	if h == nil {
		n.nextHeldID++
		h = &heldSummary{id: n.nextHeldID, gen: n.revoked[userID]}
		n.held[userID] = h
	}
	item := SummaryItem{
		Tag:       note.Tag,
		HeldToken: note.HeldToken,
		URL:       note.URL,
		NameEn:    nameEn,
		NameZh:    nameZh,
		Kind:      note.SummaryKind,
		Subagent:  note.Subagent,
	}
	updated := false
	if note.Tag != "" {
		for i := range h.items {
			if h.items[i].Tag == note.Tag {
				if h.items[i].HeldToken != 0 && note.HeldToken != 0 && note.HeldToken < h.items[i].HeldToken {
					return false
				}
				h.items[i] = item
				updated = true
				break
			}
		}
	}
	if !updated {
		h.items = append(h.items, item)
	}
	if h.timer == nil {
		delay := windowEnd.Sub(now)
		if delay < time.Millisecond {
			delay = time.Millisecond
		}
		target := h
		h.timer = time.AfterFunc(delay, func() {
			n.flushHeld(userID, target)
		})
	}
	return true
}

// flushHeld sends the end-of-window summary note for userID if target is still
// the active heldSummary instance, the user was not revoked meanwhile, and at
// least one item passes the current summaryFilter. Items stay in n.held[userID]
// while summaryFilter runs outside n.mu so concurrent replacements still remove
// or upgrade their held items cleanly without pushing phantom replacements.
func (n *Notifier) flushHeld(userID int64, target *heldSummary) {
	n.mu.Lock()
	h := n.held[userID]
	if n.stopped || h == nil || h != target || h.id != target.id || h.flushing || n.revoked[userID] != target.gen || len(h.items) == 0 {
		n.mu.Unlock()
		return
	}
	h.flushing = true
	gen := target.gen
	filter := n.summaryFilter
	snap := append([]SummaryItem(nil), h.items...)
	n.mu.Unlock()

	type filterKey struct {
		tag      string
		kind     SummaryKind
		subagent bool
	}
	filterRes := map[filterKey]bool{}
	runFilter := func(list []SummaryItem) {
		if filter == nil {
			return
		}
		for _, it := range list {
			k := filterKey{tag: it.Tag, kind: it.Kind, subagent: it.Subagent}
			if _, done := filterRes[k]; !done {
				filterRes[k] = filter(userID, it)
			}
		}
	}
	runFilter(snap)

	snapTags := make(map[string]bool, len(snap))
	for _, it := range snap {
		snapTags[it.Tag] = true
	}

	for {
		n.mu.Lock()
		if n.stopped || n.held[userID] != target || target.id != h.id || n.revoked[userID] != gen {
			n.mu.Unlock()
			return
		}
		// If a concurrent replacement upgraded an item in-place to SummaryFailed
		// while we were outside n.mu, filter the updated item before committing.
		var needFilter []SummaryItem
		if filter != nil {
			for _, cur := range target.items {
				if !snapTags[cur.Tag] {
					continue
				}
				k := filterKey{tag: cur.Tag, kind: cur.Kind, subagent: cur.Subagent}
				if _, done := filterRes[k]; !done {
					needFilter = append(needFilter, cur)
				}
			}
		}
		if len(needFilter) > 0 {
			n.mu.Unlock()
			runFilter(needFilter)
			continue
		}

		var final []SummaryItem
		var leftover []SummaryItem
		for _, cur := range target.items {
			if !snapTags[cur.Tag] {
				leftover = append(leftover, cur)
				continue
			}
			if filter == nil || filterRes[filterKey{tag: cur.Tag, kind: cur.Kind, subagent: cur.Subagent}] {
				final = append(final, cur)
			}
		}
		delete(n.held, userID)

		now := time.Now()
		win := n.window()
		if len(leftover) > 0 && !n.stopped {
			n.nextHeldID++
			next := &heldSummary{id: n.nextHeldID, items: leftover, gen: gen}
			n.held[userID] = next
			delay := win
			if len(n.sent[userID]) > 0 {
				if d := n.sent[userID][0].Add(win).Sub(now); d > 0 {
					delay = d
				}
			}
			if delay < time.Millisecond {
				delay = time.Millisecond
			}
			next.timer = time.AfterFunc(delay, func() {
				n.flushHeld(userID, next)
			})
		}
		if len(final) == 0 {
			n.mu.Unlock()
			return
		}
		recent := n.sent[userID][:0]
		for _, t := range n.sent[userID] {
			if now.Sub(t) < win {
				recent = append(recent, t)
			}
		}
		n.sent[userID] = append(recent, now)
		note := buildSummaryNote(final)
		pushIdle, hookIdle := n.enqueueLocked(context.Background(), userID, gen, now, note)
		n.mu.Unlock()
		n.startDrains(userID, pushIdle, hookIdle)
		return
	}
}

func (n *Notifier) nextSeqLocked(now time.Time) int64 {
	// (Under the lock: the alerts get increasing numbers, in microseconds,
	// which a browser's numbers hold exactly.)
	if t := now.UnixMicro(); t > n.lastSeq {
		n.lastSeq = t
	} else {
		n.lastSeq++
	}
	return n.lastSeq
}

// NextSeq allocates a monotonically increasing microsecond sequence number in
// the same domain as Note.Seq for out-of-band WebSocket alert_dismiss events.
func (n *Notifier) NextSeq() int64 {
	if n == nil {
		return time.Now().UnixMicro()
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.nextSeqLocked(n.now())
}

func (n *Notifier) enqueueLocked(ctx context.Context, userID int64, gen uint64, now time.Time, note Note) (pushIdle, hookIdle bool) {
	note.Seq = n.nextSeqLocked(now)
	if note.At == 0 {
		note.At = now.UnixMilli()
	}
	n.stampBadge(userID, &note) // (with its number: a later note says a count no older)
	item := queued{ctx: context.WithoutCancel(ctx), gen: gen, note: note}
	pushIdle = n.pushes.add(userID, item)
	// Quiet dismissal replacements ("handled" / "session_ended") are for push
	// devices only; waiting -> done/failed upgrades are emitted to webhooks as
	// independent completion/failure events. Mark the webhook copy noCoalesce
	// while keeping Replace intact so queued completions for the same pane are
	// never merged in lines.add AND retain eviction protection under backlog
	// (push channels keep Replace coalescing unchanged).
	hookEligible := !note.Replace || note.Kind == "done" || note.Kind == "failed"
	if hookEligible {
		hookItem := item
		hookItem.noCoalesce = true
		hookIdle = n.hooks.add(userID, hookItem)
	}
	return pushIdle, hookIdle
}

func (n *Notifier) startDrains(userID int64, pushIdle, hookIdle bool) {
	if pushIdle {
		go n.drain(&n.pushes, userID, func(q queued) { n.deliver(q.ctx, userID, q.gen, q.note) })
	}
	if hookIdle {
		go n.drain(&n.hooks, userID, func(q queued) {
			if !n.stale(userID, q.gen) {
				n.sendWebhook(q.ctx, userID, q.gen, q.note)
			}
		})
	}
}

// Stop cancels pending end-of-window summary timers (used on shutdown and in tests).
func (n *Notifier) Stop() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.stopped = true
	for u, h := range n.held {
		if h.timer != nil {
			h.timer.Stop()
		}
		delete(n.held, u)
	}
}

// CancelHeld silently removes any pending rate-limited summary items for userID
// matching tags without sending any notification. If removing them leaves the
// user's pending summary empty (and not currently flushing), its timer is
// stopped and cleared. Returns the number of items removed.
func (n *Notifier) CancelHeld(userID int64, tags ...string) int {
	if n == nil || userID <= 0 || len(tags) == 0 {
		return 0
	}
	refs := make([]HeldRef, 0, len(tags))
	for _, tag := range tags {
		if tag != "" {
			refs = append(refs, HeldRef{Tag: tag})
		}
	}
	return n.CancelHeldRefs(userID, refs...)
}

// CancelHeldRefs silently removes pending rate-limited summary items for userID
// matching refs without sending any notification. A ref with Token != 0 matches
// only an item whose HeldToken equals Token, preventing a stale cleanup from
// dropping a newer round that reused the same Tag; a ref with Token == 0 matches
// any item with that Tag. If removing them leaves the user's pending summary
// empty (and not currently flushing), its timer is stopped and cleared. Returns
// the number of items removed.
func (n *Notifier) CancelHeldRefs(userID int64, refs ...HeldRef) int {
	if n == nil || userID <= 0 || len(refs) == 0 {
		return 0
	}
	var wantAny map[string]struct{}
	var wantExact map[HeldRef]struct{}
	for _, ref := range refs {
		if ref.Tag == "" {
			continue
		}
		if ref.Token == 0 {
			if wantAny == nil {
				wantAny = make(map[string]struct{})
			}
			wantAny[ref.Tag] = struct{}{}
		} else {
			if wantExact == nil {
				wantExact = make(map[HeldRef]struct{})
			}
			wantExact[ref] = struct{}{}
		}
	}
	if len(wantAny) == 0 && len(wantExact) == 0 {
		return 0
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	h := n.held[userID]
	if h == nil || len(h.items) == 0 {
		return 0
	}
	kept := h.items[:0]
	removed := 0
	for _, it := range h.items {
		_, dropAny := wantAny[it.Tag]
		_, dropExact := wantExact[HeldRef{Tag: it.Tag, Token: it.HeldToken}]
		if dropAny || dropExact {
			removed++
			continue
		}
		kept = append(kept, it)
	}
	if removed == 0 {
		return 0
	}
	h.items = kept
	if len(h.items) == 0 && !h.flushing {
		if h.timer != nil {
			h.timer.Stop()
		}
		delete(n.held, userID)
	}
	return removed
}

// lines are the notes waiting per user, oldest first (guarded by n.mu); a
// user with a line has a drain running.
type lines map[int64][]queued

// add puts a note in the user's line and says whether no drain runs for it.
func (l *lines) add(userID int64, q queued) bool {
	if *l == nil {
		*l = lines{}
	}
	line, busy := (*l)[userID]
	if q.note.Replace && !q.noCoalesce {
		// A replacement waiting for the same alert is replaced by this one.
		for i, w := range line {
			if w.note.Replace && !w.noCoalesce && w.note.Tag == q.note.Tag {
				line = append(line[:i:i], line[i+1:]...)
				break
			}
		}
	}
	if len(line) >= queueMax {
		// This slow: the oldest note waiting gives way, a plain one first
		// (a replacement or webhook completion/failure event is protected up to
		// twice the bound), and any past twice the bound.
		isProtected := func(w queued) bool {
			return w.note.Replace || (w.noCoalesce && (w.note.Kind == "done" || w.note.Kind == "failed"))
		}
		dropped := false
		for i, w := range line {
			if !isProtected(w) {
				line, dropped = append(line[:i:i], line[i+1:]...), true
				break
			}
		}
		if !dropped && len(line) >= 2*queueMax {
			line = line[1:]
		}
	}
	(*l)[userID] = append(line, q)
	return !busy
}

// queueMax is how many of a user's notes may wait to be delivered.
const queueMax = 30

type queued struct {
	ctx        context.Context
	gen        uint64
	note       Note
	noCoalesce bool
}

// drain sends a user's notes of a line in order until none is left.
func (n *Notifier) drain(l *lines, userID int64, send func(queued)) {
	for {
		n.mu.Lock()
		line := (*l)[userID]
		if len(line) == 0 {
			delete(*l, userID)
			n.mu.Unlock()
			return
		}
		(*l)[userID] = line[1:]
		n.mu.Unlock()
		send(line[0])
	}
}

// Revoke drops notes for a user that are queued but not yet sent and cancels
// pushes in progress, for when their access ends (disabled, signed out
// everywhere).
func (n *Notifier) Revoke(userID int64) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.revoked[userID]++
	if h := n.held[userID]; h != nil {
		if h.timer != nil {
			h.timer.Stop()
		}
		delete(n.held, userID)
	}
	n.cancelSending(func(sd *sending) bool { return sd.userID == userID })
}

// RevokeLogin cancels pushes in progress to the devices of one browser login
// (signed out). Their subscriptions go with the login row.
func (n *Notifier) RevokeLogin(userID int64, loginHash string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.cancelSending(func(sd *sending) bool { return sd.userID == userID && sd.loginHash != "" && sd.loginHash == loginHash })
}

// RevokeOtherLogins is RevokeLogin for every login of the user but keep
// (after a password change).
func (n *Notifier) RevokeOtherLogins(userID int64, keep string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.cancelSending(func(sd *sending) bool { return sd.userID == userID && sd.loginHash != "" && sd.loginHash != keep })
}

// Rebound cancels deliveries to earlier registrations of an endpoint that was
// just registered again (perhaps by another user or login): they must not
// reach the device with the previous owner's notes. Versions only grow, so
// only strictly older ones are cancelled: a late call for an older
// registration leaves newer deliveries alone.
func (n *Notifier) Rebound(endpoint string, version int64) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.cancelSending(func(sd *sending) bool { return sd.endpoint == endpoint && sd.version < version })
}

// cancelSending is called with mu held.
func (n *Notifier) cancelSending(match func(*sending) bool) {
	for sd := range n.sending {
		if match(sd) {
			sd.cancel()
		}
	}
}

// begin registers a delivery so revocations cancel it; false when the
// user's access ended since the note was queued. Callers re-check what they
// rely on after this, so a revocation is either seen or cancels them.
func (n *Notifier) begin(ctx context.Context, sd *sending, gen uint64) (context.Context, func(), bool) {
	ctx, cancel := context.WithCancel(ctx)
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.revoked[sd.userID] != gen {
		cancel()
		return nil, nil, false
	}
	sd.cancel = cancel
	n.sending[sd] = struct{}{}
	return ctx, func() {
		n.mu.Lock()
		delete(n.sending, sd)
		n.mu.Unlock()
		cancel()
	}, true
}

func (n *Notifier) stale(userID int64, gen uint64) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.revoked[userID] != gen
}

func (n *Notifier) deliver(ctx context.Context, userID int64, gen uint64, note Note) {
	if n.stale(userID, gen) {
		return
	}
	if n.isTitleOnly(ctx, userID) {
		note = ApplyTitleOnly(note)
	}
	n.mu.Lock()
	skipSub := n.skipSub
	onSkipReplace := n.onSkipReplace
	onInPage := n.onInPageAlert
	n.mu.Unlock()
	var deliveredSubs map[string]struct{}
	if onInPage != nil {
		deliveredSubs = onInPage(userID, note)
	}
	if !n.PushEnabled() {
		return
	}
	payload := marshalPushPayload(note)
	subs, err := n.store.PushSubscriptions(ctx, userID)
	if err != nil {
		n.log.Error("push: list subscriptions", "err", err)
	}
	if note.Kind == "test" && len(subs) == 0 && !n.UserHasWebhook(ctx, userID) {
		n.recordDelivery(ctx, userID, "all", "", note.Kind, n.deliveryTitleFor(ctx, userID, note), store.DeliverySuppressed, "no_channel")
		return
	}
	isDoneKind := isDoneOrQuietKind(note.Kind)
	isDismissReplace := note.Replace && note.Kind != "failed" && note.Kind != "done"

	// The devices at once: a note takes as long as its slowest device, not
	// their sum. (The webhook goes in its own line, see Send.)
	var wg sync.WaitGroup
	for _, s := range subs {
		if isDoneKind {
			subHash := EndpointHash(s.Endpoint)
			skip := false
			if subHash != "" {
				if onInPage != nil {
					_, skip = deliveredSubs[subHash]
				} else if skipSub != nil {
					skip = skipSub(userID, subHash)
				}
			}
			if skip {
				if isDismissReplace && note.Tag != "" && onSkipReplace != nil {
					onSkipReplace(userID, subHash, note.Tag, note.Seq)
				}
				if !isSilentDismissReplace(note) {
					n.recordDelivery(ctx, userID, "webpush", SummarizeUserAgent(s.UserAgent), note.Kind, n.deliveryTitleFor(ctx, userID, note), store.DeliverySuppressed, "viewing")
				}
				continue
			}
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			n.pushOne(ctx, userID, gen, s, payload, note)
		}()
	}
	wg.Wait()
}

// pushOne delivers to one registration of a device; false when the user's
// access ended (the rest of the note is dropped).
func (n *Notifier) pushOne(ctx context.Context, userID int64, gen uint64, s *store.PushSubscription, payload []byte, note Note) bool {
	ok, _ := n.pushOneResult(ctx, userID, gen, s, payload, note)
	return ok
}

func (n *Notifier) pushOneResult(ctx context.Context, userID int64, gen uint64, s *store.PushSubscription, payload []byte, note Note) (bool, *TestDeliveryResult) {
	if !n.PushEnabled() {
		return true, nil
	}
	sctx, end, ok := n.begin(ctx, &sending{userID: userID, loginHash: s.LoginHash, endpoint: s.Endpoint, version: s.Version}, gen)
	if !ok {
		return false, nil
	}
	defer end()
	// Checked after registering, so a sign-out or the endpoint being
	// registered again from here on cancels the send.
	if cur, err := n.store.PushSubscriptionCurrent(sctx, s.ID, s.Version); err != nil || !cur {
		return true, nil // registered again (maybe by someone else), or cannot tell: not this note's device now
	}
	// A device whose login ended (expired, signed out, password changed) gets
	// nothing more, even before the login row is cleaned up. Only a login
	// known to be over removes it; one that could not be checked is skipped.
	valid, err := false, error(nil)
	if s.LoginHash != "" && n.loginValid != nil {
		valid, err = n.loginValid(sctx, s.LoginHash)
	}
	if err != nil {
		return true, nil
	}
	if !valid || n.CheckEndpoint(s.Endpoint) != nil {
		_ = n.store.DeletePushSubscriptionHard(ctx, s.ID, s.Version)
		return true, nil
	}
	target := SummarizeUserAgent(s.UserAgent)
	noteTitle := n.deliveryTitleFor(ctx, userID, note)
	res, err := n.push(sctx, s, payload, note)
	if err != nil {
		if sctx.Err() == nil {
			reason := ClassifyTransportError(err)
			n.log.Warn("push: send failed", "user", userID, "reason", reason)
			_ = n.store.MarkPushResult(ctx, s.ID, s.Version, false)
			if !isSilentDismissReplace(note) {
				n.recordDelivery(ctx, userID, "webpush", target, note.Kind, noteTitle, store.DeliveryFailed, reason)
			}
			return true, &TestDeliveryResult{Channel: "webpush", Target: target, Status: store.DeliveryFailed, Reason: reason}
		}
		return true, &TestDeliveryResult{Channel: "webpush", Target: target, Status: store.DeliveryFailed, Reason: "timeout"}
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == http.StatusGone || res.StatusCode == http.StatusNotFound:
		n.log.Info("push: subscription gone, deleting",
			"user", userID,
			"status", res.StatusCode,
			"kind", note.Kind,
		)
		_ = n.store.DeletePushSubscriptionHard(ctx, s.ID, s.Version)
		reason := fmt.Sprintf("HTTP %d (subscription expired)", res.StatusCode)
		if !isSilentDismissReplace(note) {
			n.recordDelivery(ctx, userID, "webpush", target, note.Kind, noteTitle, store.DeliveryFailed, reason)
		}
		return true, &TestDeliveryResult{Channel: "webpush", Target: target, Status: store.DeliveryFailed, Reason: reason}
	case res.StatusCode >= 200 && res.StatusCode < 300:
		_ = n.store.MarkPushResult(ctx, s.ID, s.Version, true)
		if !isSilentDismissReplace(note) {
			n.recordDelivery(ctx, userID, "webpush", target, note.Kind, noteTitle, store.DeliverySent, "")
		}
		return true, &TestDeliveryResult{Channel: "webpush", Target: target, Status: store.DeliverySent}
	default:
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
		n.log.Warn("push: rejected",
			"user", userID,
			"status", res.StatusCode,
			"reason", classifyPushRejectStatus(res.StatusCode),
			"kind", note.Kind,
			"payload_bytes", len(payload),
			"topic", topic(note.Tag),
		)
		_ = n.store.MarkPushResult(ctx, s.ID, s.Version, false)
		reason := fmt.Sprintf("HTTP %d", res.StatusCode)
		if !isSilentDismissReplace(note) {
			n.recordDelivery(ctx, userID, "webpush", target, note.Kind, noteTitle, store.DeliveryFailed, reason)
		}
		return true, &TestDeliveryResult{Channel: "webpush", Target: target, Status: store.DeliveryFailed, Reason: reason}
	}
}

// classifyPushRejectStatus maps a non-2xx Web Push HTTP status code to a fixed
// local category so WARN logs never retain upstream response bodies (which
// could echo subscription credentials or tokens).
func classifyPushRejectStatus(statusCode int) string {
	switch {
	case statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden:
		return "auth_error"
	case statusCode == http.StatusRequestEntityTooLarge:
		return "payload_too_large"
	case statusCode == http.StatusTooManyRequests:
		return "rate_limited"
	case statusCode >= 400 && statusCode < 500:
		return "client_error"
	case statusCode >= 500 && statusCode < 600:
		return "server_error"
	default:
		return "unexpected_status"
	}
}

// push sends one encrypted message to one browser.
func (n *Notifier) push(ctx context.Context, s *store.PushSubscription, payload []byte, note Note) (*http.Response, error) {
	if !n.PushEnabled() {
		return nil, errors.New("web push disabled: VAPID private key is unavailable")
	}
	p256dh, auth, err := OpenPushSubscriptionKeys(n.vault, s)
	if err != nil {
		return nil, err
	}
	urgency := webpush.UrgencyHigh
	if note.Quiet {
		urgency = webpush.UrgencyNormal
	}
	// The library pads by appending to the message it is given: capped at its
	// length, it must copy, and the registrations of one user (pushed at once,
	// sharing this payload) never write into the same array.
	return webpush.SendNotificationWithContext(ctx, payload[:len(payload):len(payload)], &webpush.Subscription{
		Endpoint: s.Endpoint, Keys: webpush.Keys{P256dh: p256dh, Auth: auth},
	}, &webpush.Options{
		HTTPClient: n.http, Subscriber: n.subscriber, VAPIDPublicKey: n.vapidPublic, VAPIDPrivateKey: n.vapidPrivate,
		TTL: 3600, Urgency: urgency, Topic: topic(note.Tag),
	})
}

// topic must be URL-safe base64 alphabet and at most 32 characters.
func topic(tag string) string {
	var b strings.Builder
	for _, r := range tag {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
		if b.Len() == 32 {
			break
		}
	}
	return b.String()
}

func webhookVaultAAD(userID int64) []byte {
	return (store.SealedSecret{
		Table: store.SealedKindWebhook,
		ID:    userID,
	}).AAD()
}

// resolveWebhookTarget loads the user's configured webhook channel from
// user_webhook_config (decrypting vault-sealed credentials), falling back to
// legacy plaintext users.settings.webhook treated as ChannelGeneric.
func (n *Notifier) resolveWebhookTarget(ctx context.Context, userID int64) (WebhookTarget, bool, error) {
	if n == nil || n.store == nil || userID <= 0 {
		return WebhookTarget{}, false, nil
	}
	cfg, err := n.store.WebhookConfigOf(ctx, userID)
	if err != nil {
		return WebhookTarget{}, false, err
	}
	if cfg != nil && cfg.HasSaved {
		ch := NormalizeChannel(cfg.Channel)
		var sec WebhookSecrets
		if len(cfg.Ciphertext) > 0 {
			if n.vault == nil {
				return WebhookTarget{Channel: ch}, true, errors.New("vault is not initialized")
			}
			plain, err := n.vault.Open(vault.Sealed{
				Ciphertext: cfg.Ciphertext,
				WrappedKey: cfg.WrappedKey,
				KeyID:      cfg.KeyID,
			}, webhookVaultAAD(userID))
			if err != nil {
				return WebhookTarget{Channel: ch}, true, err
			}
			uerr := json.Unmarshal(plain, &sec)
			clear(plain)
			if uerr != nil {
				return WebhookTarget{Channel: ch}, true, uerr
			}
		}
		targetURL := strings.TrimSpace(sec.URL)
		if targetURL == "" {
			switch ch {
			case ChannelTelegram:
				targetURL = DefaultTelegramBaseURL
			case ChannelNtfy:
				targetURL = DefaultNtfyBaseURL
			}
		}
		return WebhookTarget{
			Channel:     ch,
			URL:         targetURL,
			SignSecret:  sec.SignSecret,
			BotToken:    sec.BotToken,
			ChatID:      cfg.ChatID,
			Topic:       strings.TrimSpace(sec.Topic),
			AccessToken: sec.AccessToken,
		}, true, nil
	}

	// Legacy fallback: plaintext webhook stored in users.settings is treated as generic JSON.
	raw, err := n.store.UserSettings(ctx, userID)
	if err != nil || raw == "" {
		return WebhookTarget{}, false, err
	}
	var prefs struct {
		Webhook string `json:"webhook"`
	}
	if json.Unmarshal([]byte(raw), &prefs) != nil || strings.TrimSpace(prefs.Webhook) == "" {
		return WebhookTarget{}, false, nil
	}
	return WebhookTarget{
		Channel: ChannelGeneric,
		URL:     strings.TrimSpace(prefs.Webhook),
	}, true, nil
}

// UserHasWebhook reports whether userID has an active webhook channel whose
// final destination URL passes the administrator's CORRAL_WEBHOOK_PREFIXES.
func (n *Notifier) UserHasWebhook(ctx context.Context, userID int64) bool {
	if n == nil || !n.WebhooksEnabled() {
		return false
	}
	target, ok, err := n.resolveWebhookTarget(ctx, userID)
	if !ok || err != nil {
		return false
	}
	finalURL, err := target.FinalURL(n.now())
	if err != nil {
		return false
	}
	return n.CheckWebhook(finalURL) == nil
}

func (n *Notifier) sendWebhook(ctx context.Context, userID int64, gen uint64, note Note) {
	_, _ = n.sendWebhookResult(ctx, userID, gen, note)
}

func (n *Notifier) sendWebhookResult(ctx context.Context, userID int64, gen uint64, note Note) (bool, *TestDeliveryResult) {
	if !n.WebhooksEnabled() {
		return false, nil
	}
	// Registered like a push, so disabling the user cancels it; the account
	// is checked after registering.
	ctx, end, ok := n.begin(ctx, &sending{userID: userID}, gen)
	if !ok {
		return false, nil
	}
	defer end()
	if u, err := n.store.UserByID(ctx, userID); err != nil || u.Disabled {
		return false, nil
	}
	target, configured, err := n.resolveWebhookTarget(ctx, userID)
	if !configured {
		return false, nil
	}
	if n.isTitleOnly(ctx, userID) {
		note = ApplyTitleOnly(note)
	}
	ch := NormalizeChannel(target.Channel)
	targetLabel := target.SafeTargetLabel()
	zh := n.isWebhookChinese(ctx, userID)
	noteTitle := n.deliveryTitleFor(ctx, userID, note)
	if err != nil {
		n.log.Warn("webhook credentials unreadable", "user", userID, "channel", ch)
		n.recordDelivery(ctx, userID, ch, targetLabel, note.Kind, noteTitle, store.DeliveryFailed, "credentials unreadable")
		return true, &TestDeliveryResult{Channel: ch, Target: targetLabel, Status: store.DeliveryFailed, Reason: "credentials unreadable"}
	}
	req, err := BuildWebhookRequest(ctx, target, note, n.publicURL, zh, n.now())
	if err != nil {
		n.log.Warn("webhook build failed", "user", userID, "channel", ch, "reason", "invalid_config")
		n.recordDelivery(ctx, userID, ch, targetLabel, note.Kind, noteTitle, store.DeliveryFailed, "invalid_config")
		return true, &TestDeliveryResult{Channel: ch, Target: targetLabel, Status: store.DeliveryFailed, Reason: "invalid_config"}
	}
	if n.CheckWebhook(req.URL.String()) != nil {
		n.recordDelivery(ctx, userID, ch, targetLabel, note.Kind, noteTitle, store.DeliveryFailed, "prefix_not_allowed")
		return true, &TestDeliveryResult{Channel: ch, Target: targetLabel, Status: store.DeliveryFailed, Reason: "prefix_not_allowed"}
	}
	res, err := n.http.Do(req) // does not follow redirects
	if err != nil {
		if ctx.Err() == nil {
			reason := ClassifyTransportError(err)
			n.log.Warn("webhook failed", "user", userID, "channel", ch, "reason", reason)
			n.recordDelivery(ctx, userID, ch, targetLabel, note.Kind, noteTitle, store.DeliveryFailed, reason)
			return true, &TestDeliveryResult{Channel: ch, Target: targetLabel, Status: store.DeliveryFailed, Reason: reason}
		}
		return true, &TestDeliveryResult{Channel: ch, Target: targetLabel, Status: store.DeliveryFailed, Reason: "timeout"}
	}
	body, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
	res.Body.Close()
	if okResp, reason := CheckWebhookResponse(ch, res.StatusCode, body); !okResp {
		n.log.Warn("webhook rejected", "user", userID, "channel", ch, "reason", reason)
		n.recordDelivery(ctx, userID, ch, targetLabel, note.Kind, noteTitle, store.DeliveryFailed, reason)
		return true, &TestDeliveryResult{Channel: ch, Target: targetLabel, Status: store.DeliveryFailed, Reason: reason}
	}
	n.recordDelivery(ctx, userID, ch, targetLabel, note.Kind, noteTitle, store.DeliverySent, "")
	return true, &TestDeliveryResult{Channel: ch, Target: targetLabel, Status: store.DeliverySent}
}

const (
	TestTargetAll     = "all"
	TestTargetWebPush = "webpush"
	TestTargetWebhook = "webhook"
)

// TestDeliveryResult reports the actual delivery outcome for one channel/device
// during a synchronous POST /api/push/test call.
type TestDeliveryResult struct {
	Channel string `json:"channel"`
	Target  string `json:"target,omitempty"`
	Status  string `json:"status"`
	Reason  string `json:"reason,omitempty"`
}

// SendTest synchronously delivers a test notification to the requested target
// ("all", "webpush", or "webhook") and returns per-channel delivery results.
// When target is "webpush" and endpoint is non-empty, only that browser
// subscription is tested.
func (n *Notifier) SendTest(ctx context.Context, userID int64, target, endpoint string, note Note) []TestDeliveryResult {
	if n == nil || userID <= 0 {
		return nil
	}
	switch target {
	case "", TestTargetAll:
		target = TestTargetAll
	case TestTargetWebPush, TestTargetWebhook:
	default:
		target = TestTargetAll
	}

	n.mu.Lock()
	if n.stopped {
		n.mu.Unlock()
		return nil
	}
	now := time.Now()
	win := n.window()
	recent := n.sent[userID][:0]
	for _, t := range n.sent[userID] {
		if now.Sub(t) < win {
			recent = append(recent, t)
		}
	}
	if len(recent) >= n.rateMax {
		n.sent[userID] = recent
		n.mu.Unlock()
		n.recordDelivery(ctx, userID, target, "", note.Kind, n.deliveryTitleFor(ctx, userID, note), store.DeliverySuppressed, "rate_limited")
		return []TestDeliveryResult{{Channel: target, Status: store.DeliverySuppressed, Reason: "rate_limited"}}
	}
	n.sent[userID] = append(recent, now)
	n.stampBadge(userID, &note)
	note.Seq = n.nextSeqLocked(now)
	gen := n.revoked[userID]
	n.mu.Unlock()

	pushNote := note
	if n.isTitleOnly(ctx, userID) {
		pushNote = ApplyTitleOnly(pushNote)
	}

	var (
		mu      sync.Mutex
		results []TestDeliveryResult
		wg      sync.WaitGroup
	)
	addRes := func(r TestDeliveryResult) {
		mu.Lock()
		results = append(results, r)
		mu.Unlock()
	}

	if target == TestTargetAll || target == TestTargetWebPush {
		if !n.PushEnabled() {
			if target == TestTargetWebPush {
				n.recordDelivery(ctx, userID, "webpush", "", note.Kind, n.deliveryTitleFor(ctx, userID, note), store.DeliveryFailed, "push_disabled")
				addRes(TestDeliveryResult{Channel: "webpush", Status: store.DeliveryFailed, Reason: "push_disabled"})
			}
		} else {
			subs, err := n.store.PushSubscriptions(ctx, userID)
			if err != nil {
				n.log.Error("push: list subscriptions", "err", err)
			}
			if target == TestTargetWebPush && strings.TrimSpace(endpoint) != "" {
				var filtered []*store.PushSubscription
				for _, s := range subs {
					if s.Endpoint == endpoint {
						filtered = append(filtered, s)
					}
				}
				subs = filtered
			}
			if len(subs) > 0 {
				payload := marshalPushPayload(pushNote)
				for _, sub := range subs {
					wg.Add(1)
					go func(s *store.PushSubscription) {
						defer wg.Done()
						if _, r := n.pushOneResult(ctx, userID, gen, s, payload, pushNote); r != nil {
							addRes(*r)
						}
					}(sub)
				}
			} else if target == TestTargetWebPush {
				reason := "no_channel"
				if strings.TrimSpace(endpoint) != "" {
					reason = "not_subscribed"
				}
				n.recordDelivery(ctx, userID, "webpush", "", note.Kind, n.deliveryTitleFor(ctx, userID, note), store.DeliverySuppressed, reason)
				addRes(TestDeliveryResult{Channel: "webpush", Status: store.DeliverySuppressed, Reason: reason})
			}
		}
	}

	if target == TestTargetAll || target == TestTargetWebhook {
		if target == TestTargetWebhook && !n.WebhooksEnabled() {
			n.recordDelivery(ctx, userID, "webhook", "", note.Kind, n.deliveryTitleFor(ctx, userID, note), store.DeliveryFailed, "webhooks_disabled")
			addRes(TestDeliveryResult{Channel: "webhook", Status: store.DeliveryFailed, Reason: "webhooks_disabled"})
		} else if n.WebhooksEnabled() {
			wg.Add(1)
			go func() {
				defer wg.Done()
				configured, r := n.sendWebhookResult(ctx, userID, gen, note)
				if r != nil {
					addRes(*r)
				} else if target == TestTargetWebhook && !configured {
					n.recordDelivery(ctx, userID, "webhook", "", note.Kind, n.deliveryTitleFor(ctx, userID, note), store.DeliverySuppressed, "no_channel")
					addRes(TestDeliveryResult{Channel: "webhook", Status: store.DeliverySuppressed, Reason: "no_channel"})
				}
			}()
		}
	}

	wg.Wait()

	if target == TestTargetAll && len(results) == 0 {
		if !n.PushEnabled() {
			n.recordDelivery(ctx, userID, "webpush", "", note.Kind, n.deliveryTitleFor(ctx, userID, note), store.DeliveryFailed, "push_disabled")
			results = append(results, TestDeliveryResult{Channel: "webpush", Status: store.DeliveryFailed, Reason: "push_disabled"})
		} else {
			n.recordDelivery(ctx, userID, "all", "", note.Kind, n.deliveryTitleFor(ctx, userID, note), store.DeliverySuppressed, "no_channel")
			results = append(results, TestDeliveryResult{Channel: "all", Status: store.DeliverySuppressed, Reason: "no_channel"})
		}
	}
	return results
}
