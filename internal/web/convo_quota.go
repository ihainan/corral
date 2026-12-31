package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/term"
)

// The subscription's quota (5-hour and weekly use) of a host's Claude Code, as
// Claude Code itself keeps it in ~/.claude.json (cachedUsageUtilization, the
// account's, with when it was fetched). Its log has none. Only that leaves the host:
// not the rest of the file, not its sign-in, which Anthropic's terms keep to its own
// programs; so no call to its usage endpoint is made from here.
//
// That record is new only when something asks Claude Code: so, where it has grown
// old and someone is looking, its own binary is run, unmodified, to answer its own
// /usage (claude -p /usage): no model is asked (cost 0, no turn: seen on 2.1.318),
// no tools, settings or session; it fetches, as it does for the panel, and keeps
// that. At most once in quotaEvery for an account on a host, however many look,
// on the host, and not where it is not signed in with an account. See plans/3c-quota.md.

const (
	quotaReadMax = 256 << 10 // what quotaReadCommand may print: a few windows
	quotaLimit   = 15 * time.Second
	quotaEvery   = 15 * time.Minute
	quotaRunMax  = 90 * time.Second // (its look over the sessions kept here takes a while)
)

type quotaWindow struct {
	Used        float64 `json:"used"`                   // percent (0..100)
	ResetsAt    int64   `json:"resets_at"`              // unix seconds
	Limited     bool    `json:"limited,omitempty"`      // whether provider marks this window as limited
	At          int64   `json:"at,omitempty"`           // per-window capture time (unix seconds) when distinct from quota.updated_at
	StartsAt    int64   `json:"starts_at,omitempty"`    // optional period start time (unix seconds)
	DurationSec int64   `json:"duration_sec,omitempty"` // optional nominal window length in seconds
}

type quotaScopedLimit struct {
	Name                 string   `json:"name"`
	Used                 float64  `json:"used"`                                  // percent (0..100)
	ResetsAt             int64    `json:"resets_at"`                             // unix seconds
	IsActive             bool     `json:"is_active"`                             // whether this scoped limit is currently active
	AllowancePctOfWeekly *float64 `json:"allowance_percent_of_weekly,omitempty"` // share of weekly allowance (0..100)
}

type quotaCredits struct {
	Used     float64 `json:"used"`
	Limit    float64 `json:"limit"`
	Unit     string  `json:"unit"`                // e.g. "ACU", "USD"
	ResetsAt int64   `json:"resets_at,omitempty"` // unix seconds
}

type quotaGroup struct {
	Name     string       `json:"name"`
	FiveHour *quotaWindow `json:"five_hour,omitempty"`
	Weekly   *quotaWindow `json:"weekly,omitempty"`
}

type agyOtherAccountQuota struct {
	Account      string       `json:"account"`
	Plan         string       `json:"plan,omitempty"`
	ActiveOnHost bool         `json:"active_on_host,omitempty"`
	UpdatedAt    int64        `json:"updated_at,omitempty"`
	Groups       []quotaGroup `json:"groups,omitempty"`
}

type quotaInfo struct {
	Known            bool                   `json:"known"`
	UpdatedAt        int64                  `json:"updated_at,omitempty"` // unix seconds
	Plan             string                 `json:"plan,omitempty"`
	Account          string                 `json:"account,omitempty"`
	AccountState     string                 `json:"account_state,omitempty"`    // "confirmed" | "unknown" (for agy)
	HostAccount      string                 `json:"host_account,omitempty"`     // host's current signed-in agy email
	HostSignedOut    bool                   `json:"host_signed_out,omitempty"`  // true when host agy CLI is signed out
	AccountMismatch  bool                   `json:"account_mismatch,omitempty"` // true ONLY when confirmed & host differs or signed out
	SharedServer     bool                   `json:"shared_server,omitempty"`    // true when session is attached to shared `agy server`
	AccountCount     int                    `json:"account_count,omitempty"`    // count of visible non-hidden agy snapshots for this user
	OtherAccounts    []agyOtherAccountQuota `json:"other_accounts,omitempty"`   // up to 5 other visible agy snapshots for this user
	RemainingCredits *float64               `json:"remaining_credits,omitempty"`
	FiveHour         *quotaWindow           `json:"five_hour,omitempty"`
	Daily            *quotaWindow           `json:"daily,omitempty"`
	Weekly           *quotaWindow           `json:"weekly,omitempty"`
	Monthly          *quotaWindow           `json:"monthly,omitempty"`
	WeeklyScoped     []quotaScopedLimit     `json:"weekly_scoped,omitempty"` // per-model weekly limits (Claude)
	Groups           []quotaGroup           `json:"groups,omitempty"`        // per-model-group quota (agy)
	Credits          *quotaCredits          `json:"credits,omitempty"`       // credits/ACU/spend allowance (Devin)
	ReadFailed       bool                   `json:"read_failed,omitempty"`   // true on response when the latest refresh failed and cached data is served
}

// cleanPlanName normalizes a provider-reported plan display name, dropping
// placeholder/unknown strings and unsafe control characters so callers never
// show "Unknown" or garbage.
func cleanPlanName(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || utf8.RuneCountInString(s) > 80 {
		return ""
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return ""
		}
	}
	s = strings.Join(strings.Fields(s), " ")
	switch strings.ToLower(s) {
	case "", "unknown", "none", "null", "n/a", "unspecified":
		return ""
	}
	return s
}

// quotaAccountOfConfig extracts oauthAccount.accountUuid from quotaReadCommand's
// output so per-account plan lookups can be keyed safely without re-reading the file.
func quotaAccountOfConfig(raw []byte) string {
	var c struct {
		Account *struct {
			UUID string `json:"accountUuid"`
		} `json:"oauthAccount"`
	}
	if json.Unmarshal(raw, &c) != nil || c.Account == nil {
		return ""
	}
	return strings.TrimSpace(c.Account.UUID)
}

// quotaOfConfig reads what quotaReadCommand printed: the quota kept (Known false where
// there is none usable), and whether it is signed in to an account at all (ok false:
// not read). A record
// of another account than the one signed in now says nothing of this one (Claude
// Code drops it too); a window whose reset has passed, nothing of now (as it does).
func quotaOfConfig(raw []byte, now time.Time) (q quotaInfo, signedIn, ok bool) {
	type window struct {
		Utilization *float64 `json:"utilization"`
		ResetsAt    string   `json:"resets_at"`
	}
	var c struct {
		Account *struct {
			UUID string `json:"accountUuid"`
		} `json:"oauthAccount"`
		Cached *struct {
			FetchedAtMs float64 `json:"fetchedAtMs"`
			AccountUUID string  `json:"accountUuid"`
			Utilization *struct {
				FiveHour           *window         `json:"five_hour"`
				SevenDay           *window         `json:"seven_day"`
				Limits             json.RawMessage `json:"limits"`
				WeeklyScopedShares json.RawMessage `json:"weekly_scoped_shares"`
			} `json:"utilization"`
		} `json:"cachedUsageUtilization"`
	}
	if json.Unmarshal(raw, &c) != nil {
		return quotaInfo{}, false, false
	}
	signedIn = c.Account != nil && c.Account.UUID != ""
	if !signedIn || c.Cached == nil || c.Cached.AccountUUID != c.Account.UUID || c.Cached.Utilization == nil {
		return quotaInfo{}, signedIn, true
	}
	of := func(w *window) *quotaWindow {
		if w == nil || w.Utilization == nil || *w.Utilization < 0 || *w.Utilization > 100 || math.IsNaN(*w.Utilization) || math.IsInf(*w.Utilization, 0) {
			return nil
		}
		at, err := time.Parse(time.RFC3339Nano, w.ResetsAt)
		if err != nil || !at.After(now) {
			return nil
		}
		return &quotaWindow{Used: *w.Utilization, ResetsAt: at.Unix()}
	}
	q.FiveHour, q.Weekly = of(c.Cached.Utilization.FiveHour), of(c.Cached.Utilization.SevenDay)
	q.WeeklyScoped = parseClaudeWeeklyScoped(c.Cached.Utilization.Limits, c.Cached.Utilization.WeeklyScopedShares, now)
	if ms := c.Cached.FetchedAtMs; ms > 0 && ms < 1e15 {
		q.UpdatedAt = int64(ms / 1000)
	}
	q.Known = q.FiveHour != nil || q.Weekly != nil || len(q.WeeklyScoped) > 0
	return q, signedIn, true
}

// parseClaudeWeeklyScoped extracts per-model weekly_scoped entries from Claude
// Code's cachedUsageUtilization.utilization.limits and pairs each entry with its
// matching allowance_percent_of_weekly from weekly_scoped_shares via limit_index.
// Malformed or unknown entries are silently skipped so existing rows never break.
func parseClaudeWeeklyScoped(rawLimits, rawShares json.RawMessage, now time.Time) []quotaScopedLimit {
	if len(rawLimits) == 0 {
		return nil
	}
	var limitItems []json.RawMessage
	if json.Unmarshal(rawLimits, &limitItems) != nil || len(limitItems) == 0 {
		return nil
	}
	shareByIdx := map[int]float64{}
	if len(rawShares) > 0 {
		var shareItems []json.RawMessage
		if json.Unmarshal(rawShares, &shareItems) == nil {
			for _, rs := range shareItems {
				var sh struct {
					LimitIndex               *int     `json:"limit_index"`
					AllowancePercentOfWeekly *float64 `json:"allowance_percent_of_weekly"`
				}
				if json.Unmarshal(rs, &sh) != nil || sh.LimitIndex == nil || *sh.LimitIndex < 0 {
					continue
				}
				if sh.AllowancePercentOfWeekly == nil {
					continue
				}
				v := *sh.AllowancePercentOfWeekly
				if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 || v > 100 {
					continue
				}
				shareByIdx[*sh.LimitIndex] = v
			}
		}
	}
	var out []quotaScopedLimit
	for idx, rl := range limitItems {
		var lim struct {
			Kind     string   `json:"kind"`
			Group    string   `json:"group"`
			Percent  *float64 `json:"percent"`
			ResetsAt string   `json:"resets_at"`
			IsActive bool     `json:"is_active"`
			Scope    *struct {
				Model *struct {
					ID          string `json:"id"`
					DisplayName string `json:"display_name"`
				} `json:"model"`
			} `json:"scope"`
		}
		if json.Unmarshal(rl, &lim) != nil {
			continue
		}
		if lim.Kind != "weekly_scoped" {
			continue
		}
		if lim.Group != "" && lim.Group != "weekly" {
			continue
		}
		if lim.Percent == nil || math.IsNaN(*lim.Percent) || math.IsInf(*lim.Percent, 0) || *lim.Percent < 0 || *lim.Percent > 100 {
			continue
		}
		if lim.Scope == nil || lim.Scope.Model == nil {
			continue
		}
		name := cleanPlanName(lim.Scope.Model.DisplayName)
		if name == "" {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, lim.ResetsAt)
		if err != nil || !at.After(now) {
			continue
		}
		entry := quotaScopedLimit{
			Name:     name,
			Used:     *lim.Percent,
			ResetsAt: at.Unix(),
			IsActive: lim.IsActive,
		}
		if allowance, ok := shareByIdx[idx]; ok {
			v := allowance
			entry.AllowancePctOfWeekly = &v
		}
		out = append(out, entry)
	}
	return out
}

// quotaRuns says when claude -p /usage was last set going, for each account on a host.
type quotaRuns struct {
	mu   sync.Mutex
	last map[string]time.Time
}

// due: whether to run it now, and if so it is taken to have been: failed or not,
// not again till quotaEvery has passed.
func (q *quotaRuns) due(key string, now time.Time) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if t, ok := q.last[key]; ok && now.Sub(t) < quotaEvery {
		return false
	}
	if q.last == nil {
		q.last = map[string]time.Time{}
	}
	for k, t := range q.last {
		if now.Sub(t) >= quotaEvery {
			delete(q.last, k)
		}
	}
	q.last[key] = now
	return true
}

// quotaSafeCacheSh defines POSIX shell helpers (compatible with dash, busybox
// sh, bash, and macOS /bin/sh) that verify cache directories and files under
// $HOME/.cache/corral are real (non-symlink) paths owned by the current user
// before touching, redirecting, or removing them.
const quotaSafeCacheSh = `_qdir_ok() { [ ! -L "$1" ] && [ -d "$1" ] && [ -O "$1" ]; }
_qdir_mk() {
  [ ! -L "$1" ] || return 1
  if [ ! -e "$1" ]; then mkdir -m 700 "$1" 2>/dev/null || true; fi
  _qdir_ok "$1"
}
_qfile_ok() {
  [ ! -L "$1" ] || return 1
  [ ! -e "$1" ] || { [ -f "$1" ] && [ -O "$1" ]; }
}
_qrm_file() {
  [ -n "$1" ] && [ ! -L "$1" ] && [ -f "$1" ] && [ -O "$1" ] && rm -f "$1" 2>/dev/null || true
}
`

// quotaRefreshCommand has Claude Code answer its own /usage, as in its terminal,
// which keeps what it fetched in its config. Nothing else of it is used: no tools,
// servers, settings or session; nothing of what it prints is read.
// Before running, it checks purely on the host (never transmitting env/config
// contents back to the gateway; printing only "skipped" when bypassed):
//  1. the login shell's CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC,
//  2. /proc/<pid>/environ for pid when pid > 0, AND always scans all of the
//     current user's running Claude Code processes in /proc (so a stale/dead
//     pid or pid == 0 from the Subscriptions page still honors active sessions),
//  3. ~/.claude/settings{.local,}.json's "env" object (and CLAUDE_CONFIG_DIR).
//
// The limit is kept on the host too (a file's time, ~/.cache/corral).
// Fixed script; only the numeric pid is passed as $1.
func quotaRefreshCommand(pid int64) string {
	if pid < 0 {
		pid = 0
	}
	script := `PATH="$HOME/.local/bin:$HOME/bin:$HOME/.cargo/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"
` + agentSupplementPathBody + `
command -v claude >/dev/null 2>&1 || exit 127
_proc=${CORRAL_TEST_PROC_ROOT:-/proc}
_noness_on() { case "$1" in ''|0|false|FALSE|False) return 1;; *) return 0;; esac; }
_proc_noness() {
  [ -r "$_proc/$1/environ" ] || return 1
  _v=$(tr '\0\n' '\n\001' <"$_proc/$1/environ" 2>/dev/null | sed -n 's/^CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=//p' | head -1)
  _noness_on "$_v"
}
if _noness_on "${CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC:-}"; then
  printf 'skipped\n'; exit 0
fi
if [ "$1" -gt 0 ] 2>/dev/null; then
  if _proc_noness "$1"; then printf 'skipped\n'; exit 0; fi
fi
if [ -d "$_proc" ]; then
  _me=$(id -u 2>/dev/null)
  for _d in "$_proc"/[0-9]*; do
    [ -r "$_d/environ" ] && [ -r "$_d/comm" ] || continue
    if [ -n "$_me" ] && [ -r "$_d/status" ]; then
      _u=$(awk '/^Uid:/{print $2; exit}' "$_d/status" 2>/dev/null)
      [ "$_u" = "$_me" ] || continue
    fi
    _cm=$(head -c 32 "$_d/comm" 2>/dev/null)
    _is_cl=0
    case "$_cm" in
      claude) _is_cl=1;;
      node|bun) tr '\0' ' ' <"$_d/cmdline" 2>/dev/null | grep -q 'claude' && _is_cl=1;;
      [0-9]*.[0-9]*) case "$(readlink "$_d/exe" 2>/dev/null)" in */claude/*) _is_cl=1;; esac;;
    esac
    if [ "$_is_cl" = 1 ] && _proc_noness "${_d##*/}"; then
      printf 'skipped\n'; exit 0
    fi
  done
fi
_cfg=${CLAUDE_CONFIG_DIR:-$HOME/.claude}
for _sf in "$_cfg/settings.local.json" "$_cfg/settings.json" "$HOME/.claude/settings.local.json" "$HOME/.claude/settings.json"; do
  [ -f "$_sf" ] && [ -r "$_sf" ] || continue
  if command -v python3 >/dev/null 2>&1; then
    _sv=$(python3 -I -c '
import json, sys
try:
    with open(sys.argv[1], "r", encoding="utf-8") as f:
        d = json.loads(f.read(65536))
except Exception:
    sys.exit(0)
ev = d.get("env") if isinstance(d, dict) else None
if isinstance(ev, dict):
    v = ev.get("CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC")
    if v is not None and str(v).strip().lower() not in ("", "0", "false"):
        sys.stdout.write("1")
' "$_sf" 2>/dev/null)
  else
    _sv=$(tr '\n' ' ' <"$_sf" 2>/dev/null | head -c 65536 | sed -n 's/.*"env"[ ]*:[ ]*{\([^}]*\)}.*/\1/p' | sed -n 's/.*"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC"[ ]*:[ ]*"\{0,1\}\([^",} ]*\)"\{0,1\}.*/\1/p' | head -c 32)
  fi
  if _noness_on "$_sv"; then printf 'skipped\n'; exit 0; fi
done
[ -d "$HOME" ] && [ -O "$HOME" ] && cd "$HOME" || exit 1
` + quotaSafeCacheSh + `_qdir_mk .cache && _qdir_mk .cache/corral || exit 1
s=.cache/corral/usage-asked
_qfile_ok "$s" || exit 1
[ -f "$s" ] && [ -n "$(find "$s" -mmin -` + strconv.Itoa(int(quotaEvery/time.Minute)) + ` 2>/dev/null)" ] && exit 0
umask 077
touch "$s" 2>/dev/null || exit 1
n=; command -v nice >/dev/null 2>&1 && n=nice
DISABLE_TELEMETRY=1 DISABLE_ERROR_REPORTING=1 DISABLE_AUTOUPDATER=1 CLAUDE_CODE_DISABLE_AUTO_MEMORY=1 exec $n claude -p /usage --output-format json --tools "" --strict-mcp-config --setting-sources "" --no-session-persistence </dev/null >/dev/null 2>&1`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + strconv.FormatInt(pid, 10)
}

// quotaReadCommand prints, of Claude Code's config (a plain file, not a link), only
// the account's id and the quota it keeps, as a JSON object: all else in that file
// stays on the host, keys of servers it may hold above all. It is written with two
// spaces to a level, its top level's keys so at a line's start; written otherwise,
// nothing is found, and no quota is said. A block not ended: exit 3, not read whole.
// Fixed script.
func quotaReadCommand() string {
	script := `f=$HOME/.claude.json
[ -f "$f" ] && [ ! -L "$f" ] || { echo '{}'; exit 0; }
awk '
/^  "oauthAccount": \{/ { a = 1; next }
a && /^  }/ { a = 0; next }
a && /^    "accountUuid": / { u = $0; sub(/,[ \t\r]*$/, "", u); next }
/^  "cachedUsageUtilization": \{/ { c = 1; b = ""; next }
c && /^  }/ { c = 0; got = 1; next }
c { b = b $0 "\n"; next }
END {
  if (a || c) exit 3
  printf "{"
  if (u != "") printf "\"oauthAccount\":{%s}", u
  if (got) { if (u != "") printf ","; printf "\"cachedUsageUtilization\":{%s}", b }
  print "}"
}' "$f"`
	return "sh -c " + sshx.QuoteShell(script)
}

const (
	claudeAuthStatusMax   = 16 << 10
	claudePlanFresh       = 60 * time.Minute
	claudePlanFailBackoff = 5 * time.Minute
	claudePlanFetchLimit  = 10 * time.Second
	claudePlanWaitLimit   = 4 * time.Second
)

// claudeAuthStatusCommand runs Claude Code's own public `claude auth status`
// command, which prints non-secret account/subscription status JSON without
// reading credential tokens or starting a model turn. Fixed script.
func claudeAuthStatusCommand() string {
	script := `PATH="$HOME/.local/bin:$HOME/bin:$HOME/.cargo/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"
` + agentSupplementPathBody + `
command -v claude >/dev/null 2>&1 || exit 127
cd "$HOME" || exit 1
DISABLE_TELEMETRY=1 DISABLE_ERROR_REPORTING=1 DISABLE_AUTOUPDATER=1 CLAUDE_CODE_DISABLE_AUTO_MEMORY=1 exec claude auth status </dev/null 2>/dev/null`
	return "sh -c " + sshx.QuoteShell(script)
}

// claudeLogoutCheckCommand runs Claude Code's public `claude auth status` ONLY
// when ~/.claude.json or ~/.claude exists on the host and `claude` is installed.
// Uninitialized hosts exit 0 with empty output so they never trigger pruning.
// Fixed script.
func claudeLogoutCheckCommand() string {
	script := `PATH="$HOME/.local/bin:$HOME/bin:$HOME/.cargo/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"
` + agentSupplementPathBody + `
[ -f "$HOME/.claude.json" ] || [ -d "$HOME/.claude" ] || exit 0
command -v claude >/dev/null 2>&1 || exit 0
cd "$HOME" || exit 0
DISABLE_TELEMETRY=1 DISABLE_ERROR_REPORTING=1 DISABLE_AUTOUPDATER=1 CLAUDE_CODE_DISABLE_AUTO_MEMORY=1 exec claude auth status </dev/null 2>/dev/null`
	return "sh -c " + sshx.QuoteShell(script)
}

// isClaudeExplicitlySignedOut returns true ONLY when raw is valid JSON from
// `claude auth status` containing a "loggedIn" field that explicitly indicates
// Claude Code is logged out or not using a first-party subscription account.
// Empty or invalid output returns false so offline/uninitialized hosts never prune.
func isClaudeExplicitlySignedOut(raw []byte) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return false
	}
	var doc struct {
		LoggedIn    *bool  `json:"loggedIn"`
		AuthMethod  string `json:"authMethod"`
		APIProvider string `json:"apiProvider"`
	}
	if json.Unmarshal(trimmed, &doc) != nil || doc.LoggedIn == nil {
		return false
	}
	if !*doc.LoggedIn {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(doc.AuthMethod)) {
	case "none", "api_key", "anthropic_api_key", "bedrock", "vertex", "foundry":
		return true
	}
	if p := strings.ToLower(strings.TrimSpace(doc.APIProvider)); p != "" && p != "firstparty" {
		return true
	}
	return false
}

// claudePlanName maps subscriptionType and optional rateLimitTier from
// `claude auth status` to Anthropic's official Claude plan names.
func claudePlanName(subType, rateLimitTier string) string {
	tier := strings.ToLower(strings.TrimSpace(rateLimitTier))
	switch {
	case strings.Contains(tier, "max_20x"):
		return "Claude Max 20x"
	case strings.Contains(tier, "max_5x"):
		return "Claude Max 5x"
	case strings.Contains(tier, "claude_pro"):
		return "Claude Pro"
	case strings.Contains(tier, "claude_team"):
		return "Claude Team"
	case strings.Contains(tier, "claude_enterprise"):
		return "Claude Enterprise"
	}
	switch strings.ToLower(strings.TrimSpace(subType)) {
	case "pro":
		return "Claude Pro"
	case "max":
		return "Claude Max"
	case "max_5x":
		return "Claude Max 5x"
	case "max_20x":
		return "Claude Max 20x"
	case "team":
		return "Claude Team"
	case "enterprise":
		return "Claude Enterprise"
	case "free":
		return "Claude Free"
	default:
		return ""
	}
}

// claudeAuthInfoOfStatus parses the public JSON output of `claude auth status`
// and returns Anthropic's official plan name and non-secret email label, or ""
// when unavailable or not a first-party subscription sign-in.
func claudeAuthInfoOfStatus(raw []byte) (plan, email string) {
	var doc struct {
		LoggedIn         bool   `json:"loggedIn"`
		AuthMethod       string `json:"authMethod"`
		APIProvider      string `json:"apiProvider"`
		Email            string `json:"email"`
		SubscriptionType string `json:"subscriptionType"`
		RateLimitTier    string `json:"rateLimitTier"`
	}
	if json.Unmarshal(raw, &doc) != nil || !doc.LoggedIn {
		return "", ""
	}
	switch strings.ToLower(strings.TrimSpace(doc.AuthMethod)) {
	case "api_key", "anthropic_api_key", "bedrock", "vertex", "foundry", "none":
		return "", ""
	}
	if p := strings.ToLower(strings.TrimSpace(doc.APIProvider)); p != "" && p != "firstparty" {
		return "", ""
	}
	return claudePlanName(doc.SubscriptionType, doc.RateLimitTier), cleanPlanName(doc.Email)
}

// planOfClaudeAuthStatus parses the public JSON output of `claude auth status`
// and returns Anthropic's official plan name, or "" when unavailable or not a
// first-party subscription sign-in.
func planOfClaudeAuthStatus(raw []byte) string {
	plan, _ := claudeAuthInfoOfStatus(raw)
	return plan
}

type claudePlanEntry struct {
	plan  string
	email string
	at    time.Time
}

type claudePlanFlight struct {
	done  chan struct{}
	plan  string
	email string
}

// claudePlanCache caches Claude Code's subscription tier per (owner, host, account)
// with singleflight deduplication and a bounded wait budget so quota responses
// stay fast even if `claude auth status` is unavailable or slow.
type claudePlanCache struct {
	mu     sync.Mutex
	cache  map[string]claudePlanEntry
	flight map[string]*claudePlanFlight
	nowFn  func() time.Time
	wait   time.Duration
}

func (c *claudePlanCache) now() time.Time {
	if c.nowFn != nil {
		return c.nowFn()
	}
	return time.Now()
}

func (c *claudePlanCache) waitLimit() time.Duration {
	if c.wait > 0 {
		return c.wait
	}
	return claudePlanWaitLimit
}

func (c *claudePlanCache) get(ctx context.Context, key string, fetch func(context.Context) (string, error)) string {
	plan, _ := c.getInfo(ctx, key, func(fctx context.Context) (string, string, error) {
		p, err := fetch(fctx)
		return p, "", err
	})
	return plan
}

func (c *claudePlanCache) getInfo(ctx context.Context, key string, fetch func(context.Context) (string, string, error)) (string, string) {
	now := c.now()
	c.mu.Lock()
	if ent, ok := c.cache[key]; ok {
		ttl := claudePlanFresh
		if ent.plan == "" && ent.email == "" {
			ttl = claudePlanFailBackoff
		}
		if now.Sub(ent.at) < ttl {
			c.mu.Unlock()
			return ent.plan, ent.email
		}
	}
	if c.flight == nil {
		c.flight = map[string]*claudePlanFlight{}
	}
	fl, inFlight := c.flight[key]
	if !inFlight {
		fl = &claudePlanFlight{done: make(chan struct{})}
		c.flight[key] = fl
	}
	c.mu.Unlock()

	if !inFlight {
		go func() {
			fctx, cancel := context.WithTimeout(context.Background(), claudePlanFetchLimit)
			plan, email, err := fetch(fctx)
			cancel()
			if err != nil {
				plan, email = "", ""
			}
			at := c.now()
			c.mu.Lock()
			if c.cache == nil {
				c.cache = map[string]claudePlanEntry{}
			}
			if len(c.cache) > 64 {
				for k, v := range c.cache {
					if at.Sub(v.at) >= claudePlanFresh {
						delete(c.cache, k)
					}
				}
			}
			c.cache[key] = claudePlanEntry{plan: plan, email: email, at: at}
			delete(c.flight, key)
			fl.plan, fl.email = plan, email
			close(fl.done)
			c.mu.Unlock()
		}()
	}

	timer := time.NewTimer(c.waitLimit())
	defer timer.Stop()
	select {
	case <-fl.done:
		return fl.plan, fl.email
	case <-timer.C:
		return "", ""
	case <-ctx.Done():
		return "", ""
	}
}

func (s *Server) fetchClaudeAuthInfo(ctx context.Context, sess *term.Session) (string, string, error) {
	if sess == nil || sess.State() != term.StateRunning {
		return "", "", errors.New("session not running")
	}
	res, err := sshx.Exec(ctx, sess.Client(), claudeAuthStatusCommand(), claudeAuthStatusMax, sshx.ExecOptions{})
	if err != nil {
		return "", "", err
	}
	plan, email := claudeAuthInfoOfStatus(res.Out)
	return plan, email, nil
}

func (s *Server) checkClaudeSignedOut(ctx context.Context, sess *term.Session) bool {
	if sess == nil || sess.State() != term.StateRunning || s.closed.Load() {
		return false
	}
	res, err := sshx.Exec(ctx, sess.Client(), claudeLogoutCheckCommand(), claudeAuthStatusMax, sshx.ExecOptions{})
	if err != nil {
		var exitErr *sshx.ExitError
		if !errors.As(err, &exitErr) {
			return false
		}
	}
	return isClaudeExplicitlySignedOut(res.Out)
}

const (
	agyQuotaEvery                   = quotaEvery // 15 * time.Minute — minimum interval per account on a host (including failed attempts)
	agyQuotaFetchLimit              = 30 * time.Second
	agyMaxDistinctAccountsPerWindow = 3
)

func agyQuotaCacheKey(ownerID, hostID int64, accountKey string) string {
	ak := strings.ToLower(strings.TrimSpace(accountKey))
	if ak != "" && strings.HasPrefix(ak, "acct:") {
		return fmt.Sprintf("%d\x00%d\x00%s", ownerID, hostID, ak)
	}
	return fmt.Sprintf("%d\x00%d", ownerID, hostID)
}

func agyCacheKeyHostPrefix(key string) (string, bool) {
	p1 := strings.IndexByte(key, '\x00')
	if p1 < 0 {
		return "", false
	}
	rest := key[p1+1:]
	p2 := strings.IndexByte(rest, '\x00')
	if p2 < 0 {
		return "", false
	}
	return key[:p1+1+p2+1], true
}

type agyQuotaEntry struct {
	q  quotaInfo
	at time.Time
}

type agyQuotaFlight struct {
	done      chan struct{}
	q         quotaInfo
	throttled bool
	nextAt    time.Time
	err       error
}

// agyQuotaCache caches on-demand Antigravity quota per (owner, host) with
// singleflight deduplication and a strict 15-minute minimum interval between
// invocations of `agy -p` (whether the previous attempt succeeded or failed).
// It has no background ticker or warm-up loop: nothing runs unless someone
// opens the conversation quota popover or the Subscriptions page / clicks Refresh.
type agyQuotaCache struct {
	mu         sync.Mutex
	cache      map[string]agyQuotaEntry
	last       map[string]time.Time // last fetch attempt (succeeded, failed, unavailable, or host-throttled)
	lastErr    map[string]error     // non-nil when the last attempt within agyQuotaEvery failed
	flight     map[string]*agyQuotaFlight
	doneGen    atomic.Uint64
	nowFn      func() time.Time
	fetchLimit time.Duration // optional test override; 0 uses agyQuotaFetchLimit
}

func (c *agyQuotaCache) now() time.Time {
	if c.nowFn != nil {
		return c.nowFn()
	}
	return time.Now()
}

func (c *agyQuotaCache) limit() time.Duration {
	if c.fetchLimit > 0 {
		return c.fetchLimit
	}
	return agyQuotaFetchLimit
}

func (c *agyQuotaCache) getCached(key string) (agyQuotaEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ent, ok := c.cache[key]
	return ent, ok
}

func (c *agyQuotaCache) lastRun(key string) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.last[key]
}

func (c *agyQuotaCache) isInFlight(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.flight[key]
	return ok
}

func (c *agyQuotaCache) isAnyInFlightForHost(ownerID, hostID int64) bool {
	base := fmt.Sprintf("%d\x00%d", ownerID, hostID)
	pfx := base + "\x00"
	c.mu.Lock()
	defer c.mu.Unlock()
	for k := range c.flight {
		if k == base || strings.HasPrefix(k, pfx) {
			return true
		}
	}
	return false
}

func (c *agyQuotaCache) distinctLimitedLocked(key string, now time.Time) (bool, time.Time) {
	pfx, hasAcct := agyCacheKeyHostPrefix(key)
	if !hasAcct {
		return false, time.Time{}
	}
	count := 0
	var oldest time.Time
	for k, t := range c.last {
		if k == key || !strings.HasPrefix(k, pfx) {
			continue
		}
		if now.Sub(t) < agyQuotaEvery {
			count++
			if oldest.IsZero() || t.Before(oldest) {
				oldest = t
			}
		}
	}
	if count >= agyMaxDistinctAccountsPerWindow {
		return true, oldest.Add(agyQuotaEvery)
	}
	return false, time.Time{}
}

func (c *agyQuotaCache) nextAllowed(key string, now time.Time) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	var next time.Time
	if t, ok := c.last[key]; ok && now.Sub(t) < agyQuotaEvery {
		next = t.Add(agyQuotaEvery)
	}
	if limited, capNext := c.distinctLimitedLocked(key, now); limited && capNext.After(next) {
		next = capNext
	}
	return next
}

func (c *agyQuotaCache) recordResult(key string, q quotaInfo, at time.Time) {
	if key == "" || !q.Known {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cache == nil {
		c.cache = map[string]agyQuotaEntry{}
	}
	if c.last == nil {
		c.last = map[string]time.Time{}
	}
	c.cache[key] = agyQuotaEntry{q: q, at: at}
	c.last[key] = at
	delete(c.lastErr, key)
}

// evict removes cached Antigravity quota and error state for key (e.g. after
// detecting explicit sign-out on the host) while keeping rate-limit timestamps
// so an open logged-out pane does not trigger repeated polls.
func (c *agyQuotaCache) evict(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.cache, key)
	delete(c.lastErr, key)
}

// reset clears in-memory cache and throttle timestamps (used in tests to
// simulate a gateway restart while keeping on-host marker files intact).
func (c *agyQuotaCache) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cache = nil
	c.last = nil
	c.lastErr = nil
}

func newerQuota(a quotaInfo, aAt time.Time, b *quotaInfo) (quotaInfo, time.Time) {
	best := a
	bestAt := aAt
	if best.Known && best.UpdatedAt > 0 {
		bestAt = time.Unix(best.UpdatedAt, 0)
	}
	if b != nil && b.Known {
		bAt := time.Unix(b.UpdatedAt, 0)
		if !best.Known || (b.UpdatedAt > 0 && bAt.After(bestAt)) {
			best = *b
			bestAt = bAt
		}
		if best.Account == "" {
			if acc := strings.TrimSpace(b.Account); acc != "" && !strings.HasPrefix(acc, "host:") {
				best.Account = acc
			}
		}
		if best.Plan == "" {
			if p := cleanPlanName(b.Plan); p != "" {
				best.Plan = p
			}
		}
	}
	return best, bestAt
}

// startFetchLocked records an in-flight singleflight fetch and launches it with
// an independent timeout context so caller disconnects never abort it.
// Caller must hold c.mu.
func (c *agyQuotaCache) startFetchLocked(
	key string,
	best quotaInfo,
	now time.Time,
	fetch func(context.Context) (q quotaInfo, throttled bool, hostLastRun time.Time, err error),
) *agyQuotaFlight {
	if c.last == nil {
		c.last = map[string]time.Time{}
	}
	if len(c.last) > 64 {
		for k, t := range c.last {
			if now.Sub(t) >= agyQuotaEvery {
				delete(c.last, k)
				delete(c.lastErr, k)
			}
		}
	}
	c.last[key] = now
	if c.flight == nil {
		c.flight = map[string]*agyQuotaFlight{}
	}
	fl := &agyQuotaFlight{done: make(chan struct{})}
	c.flight[key] = fl
	timeout := c.limit()

	go func() {
		fctx, cancel := context.WithTimeout(context.Background(), timeout)
		q, throttled, hostLastRun, err := fetch(fctx)
		cancel()
		doneAt := c.now()
		c.mu.Lock()
		if throttled {
			if !hostLastRun.IsZero() && !hostLastRun.After(doneAt) && doneAt.Sub(hostLastRun) < agyQuotaEvery {
				c.last[key] = hostLastRun
			}
			delete(c.lastErr, key)
			fl.q = best
			fl.throttled = true
			fl.nextAt = c.last[key].Add(agyQuotaEvery)
		} else if err == nil && q.Known {
			if c.cache == nil {
				c.cache = map[string]agyQuotaEntry{}
			}
			c.cache[key] = agyQuotaEntry{q: q, at: doneAt}
			delete(c.lastErr, key)
			fl.q = q
			fl.nextAt = c.last[key].Add(agyQuotaEvery)
		} else if errors.Is(err, errSubscriptionSignedOut) {
			delete(c.cache, key)
			delete(c.lastErr, key)
			fl.q = quotaInfo{}
			fl.err = err
			fl.nextAt = c.last[key].Add(agyQuotaEvery)
		} else if errors.Is(err, errSubscriptionAccountChanged) {
			// The host was signed into a different account; that account's
			// quota and cooldown were already recorded under its own key. Do
			// not overwrite or lock out the requested account's cache entry.
			delete(c.last, key)
			delete(c.lastErr, key)
			fl.q = best
			fl.err = err
		} else if err != nil {
			// Failed attempts still count toward the 15-minute per-host limit on
			// this gateway so a failing host is never probed more than once per
			// 15 minutes. Keep c.last[key] and record lastErr so callers within
			// the window get the last known quota (or 502 if none).
			if c.lastErr == nil {
				c.lastErr = map[string]error{}
			}
			c.lastErr[key] = err
			fl.q = best
			fl.err = err
			fl.nextAt = c.last[key].Add(agyQuotaEvery)
		} else {
			delete(c.lastErr, key)
			fl.q = best
			fl.nextAt = c.last[key].Add(agyQuotaEvery)
		}
		c.doneGen.Add(1)
		delete(c.flight, key)
		close(fl.done)
		c.mu.Unlock()
	}()
	return fl
}

// startAsync starts a non-blocking singleflight fetch if cached quota is stale
// or missing and the 15-minute gateway rate limit (covering both successful and
// failed attempts) allows. Returns true when a fetch for key is currently in
// flight (either newly started or already running).
func (c *agyQuotaCache) startAsync(
	key string,
	persisted *quotaInfo,
	fetch func(context.Context) (q quotaInfo, throttled bool, hostLastRun time.Time, err error),
) bool {
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.flight[key]; ok {
		return true
	}
	ent, hasMem := c.cache[key]
	var memQ quotaInfo
	if hasMem {
		memQ = ent.q
	}
	best, bestAt := newerQuota(memQ, ent.at, persisted)
	if best.Known && !bestAt.IsZero() && now.Sub(bestAt) < agyQuotaEvery {
		return false
	}
	if lastRun, ok := c.last[key]; ok && now.Sub(lastRun) < agyQuotaEvery {
		return false
	}
	if limited, _ := c.distinctLimitedLocked(key, now); limited {
		return false
	}
	c.startFetchLocked(key, best, now, fetch)
	return true
}

// getOrFetch returns cached quota directly if fresher than agyQuotaEvery
// (15 minutes). Otherwise, if gateway memory throttle permits, it runs a single
// deduplicated fetch; if throttled within 15 minutes of a prior attempt
// (whether that attempt succeeded or failed), it returns the best known cached
// quota (and any recorded failure error) without invoking fetch.
func (c *agyQuotaCache) getOrFetch(
	ctx context.Context,
	key string,
	persisted *quotaInfo,
	fetch func(context.Context) (q quotaInfo, throttled bool, hostLastRun time.Time, err error),
) (quotaInfo, bool, time.Time, error) {
	now := c.now()
	c.mu.Lock()
	ent, hasMem := c.cache[key]
	var memQ quotaInfo
	if hasMem {
		memQ = ent.q
	}
	best, bestAt := newerQuota(memQ, ent.at, persisted)
	if best.Known && !bestAt.IsZero() && now.Sub(bestAt) < agyQuotaEvery {
		c.mu.Unlock()
		return best, false, bestAt.Add(agyQuotaEvery), nil
	}
	if fl, ok := c.flight[key]; ok {
		c.mu.Unlock()
		select {
		case <-fl.done:
			return fl.q, fl.throttled, fl.nextAt, fl.err
		case <-ctx.Done():
			return best, false, time.Time{}, ctx.Err()
		}
	}
	if lastRun, ok := c.last[key]; ok && now.Sub(lastRun) < agyQuotaEvery {
		prevErr := c.lastErr[key]
		c.mu.Unlock()
		return best, true, lastRun.Add(agyQuotaEvery), prevErr
	}
	if limited, capNext := c.distinctLimitedLocked(key, now); limited {
		c.mu.Unlock()
		return best, true, capNext, nil
	}
	fl := c.startFetchLocked(key, best, now, fetch)
	c.mu.Unlock()

	select {
	case <-fl.done:
		return fl.q, fl.throttled, fl.nextAt, fl.err
	case <-ctx.Done():
		return best, false, time.Time{}, ctx.Err()
	}
}

// agyQuotaCommand fetches Antigravity quota and credits JSON in parallel on
// the remote host. For usage, it prefers the native silent-auth read-only
// `agy usage --output-format json` (agy >= 1.5.22) and falls back to
// `agy -p /usage --output-format json` (older agy releases) ONLY when
// `agy usage` exits non-zero with an unknown-subcommand stderr error (e.g.
// `Error: unexpected argument "usage".`) or exits 0 without `"groups"` in
// stdout — never on auth or runtime errors, preserving silent-auth boundaries.
// Before fallback, it truncates the temp file so output has no dirty prefix.
// In parallel, it runs `agy -p /credits --output-format json` best-effort for
// plan_name / tier_display_name. Every `agy` invocation sets
// `AGY_CLI_DISABLE_AUTO_UPDATE=true` so background quota checks never block on
// CLI auto-update checks.
//
// Outputs are written to owner-only mktemp files under ~/.cache/corral/ (after
// verifying the cache directories and marker are non-symlinks owned by the
// current user) and printed as usage JSON, a newline, and optional credits
// JSON so quotaOfAgyUsage parsing stays unchanged. A `/credits` failure is
// ignored while usage decides success.
//
// Like quotaRefreshCommand, it enforces the 15-minute minimum interval on the
// host via ~/.cache/corral/agy-usage-asked (touched before running to guard
// against concurrent gateways, and removed on failure/signal via trap so a
// failed or timed-out read does not lock out the host for 15 minutes). Each
// background job enters its own process group without requiring a controlling
// TTY (/dev/tty) via `_pg_exec` (trying `setsid`, then `perl` `setpgrp(0,0)`,
// then `python3` `os.setpgrp()`, falling back in minimal environments lacking
// all three to plain `exec` with `kill_tree` traversal cleanup), keeping job
// control (`set -m`) off so the backgrounded child is not yet a process-group
// leader and `setsid`/`setpgrp` succeeds in-place with pgid == $!. On exit or
// signal, cleanup terminates both any live process tree (via non-recursive BFS
// kill_tree as fallback) and the job's full process group (`kill -TERM -$g`),
// so orphaned descendants (e.g. stdio MCP servers reparented to PID 1 after agy
// exits) are reliably terminated. Compatible with POSIX sh (dash, busybox sh,
// and macOS /bin/sh). Never reads token or credential files directly. If agy
// is absent (exit 127) or ~/.gemini/antigravity-cli does not exist, nothing is
// run. Fixed script.
func agyQuotaCommand() string {
	script := `PATH="$HOME/.local/bin:$HOME/bin:$HOME/.cargo/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"
` + agentSupplementPathBody + `
command -v agy >/dev/null 2>&1 || exit 127
[ -d "$HOME/.gemini/antigravity-cli" ] || exit 0
_has_tok=0
if [ -s "$HOME/.gemini/antigravity-cli/antigravity-oauth-token" ] || [ -s "$HOME/.gemini/antigravity-cli/antigravity-oauth-token-unified" ] || [ -s "$HOME/.gemini/antigravity-cli/antigravity-oauth-token-unified-session" ]; then
  _has_tok=1
fi
if [ -d "$HOME/.gemini/antigravity-cli/conversations" ] || [ -f "$HOME/.gemini/antigravity-cli/installation_id" ] || [ -d "$HOME/.gemini/antigravity-cli/brain" ]; then
  if [ "$_has_tok" = 0 ]; then
    printf 'signed_out\n'
    exit 0
  fi
fi
[ -d "$HOME" ] && [ -O "$HOME" ] && cd "$HOME" || exit 1
` + quotaSafeCacheSh + `_qdir_mk .cache && _qdir_mk .cache/corral || exit 1
umask 077
u=
c=
e=
l1=
l2=
s=
ok=0
touched=0
p1=
p2=
g1=
g2=
_pg_exec() {
  if command -v setsid >/dev/null 2>&1; then
    exec setsid "$@"
  elif command -v perl >/dev/null 2>&1; then
    exec perl -e 'setpgrp(0,0); exec @ARGV' -- "$@"
  elif command -v python3 >/dev/null 2>&1; then
    exec python3 -c 'import os,sys; os.setpgrp(); os.execvp(sys.argv[1],sys.argv[1:])' "$@"
  else
    exec "$@"
  fi
}
kill_tree() {
  [ -n "$1" ] || return 0
  _kt_all=
  _kt_q="$1"
  while [ -n "$_kt_q" ]; do
    _kt_next=
    for _kt_p in $_kt_q; do
      _kt_all="$_kt_all $_kt_p"
      _kt_ch=
      if command -v pgrep >/dev/null 2>&1; then
        _kt_rc=0
        _kt_ch=$(pgrep -P "$_kt_p" 2>/dev/null) || _kt_rc=$?
        [ "$_kt_rc" -lt 2 ] || _kt_ch=$(ps -eo pid=,ppid= 2>/dev/null | awk -v p="$_kt_p" '$2 == p { print $1 }')
      else
        _kt_ch=$(ps -eo pid=,ppid= 2>/dev/null | awk -v p="$_kt_p" '$2 == p { print $1 }')
      fi
      for _kt_c in $_kt_ch; do
        [ "$_kt_c" = "$_kt_p" ] || _kt_next="$_kt_next $_kt_c"
      done
    done
    _kt_q="$_kt_next"
  done
  for _kt_p in $_kt_all; do
    kill "$_kt_p" 2>/dev/null || true
  done
}
cleanup() {
  trap - EXIT
  [ -n "$p1" ] && kill_tree "$p1"
  [ -n "$g1" ] && kill -TERM -"$g1" 2>/dev/null || true
  [ -n "$p2" ] && kill_tree "$p2"
  [ -n "$g2" ] && kill -TERM -"$g2" 2>/dev/null || true
  if _qdir_ok .cache && _qdir_ok .cache/corral; then
    _qrm_file "$u"
    _qrm_file "$c"
    _qrm_file "$e"
    _qrm_file "$l1"
    _qrm_file "$l2"
    [ "$ok" = 1 ] || [ "$touched" != 1 ] || _qrm_file "$s"
  fi
}
trap cleanup EXIT
trap 'exit 143' INT TERM HUP
_acct1_raw=
_acct1=
if [ "$_has_tok" = 1 ]; then
  l1=$(mktemp .cache/corral/agy-login.XXXXXX) || exit 1
  _qfile_ok "$l1" && [ -f "$l1" ] || exit 1
  AGY_CLI_DISABLE_AUTO_UPDATE=true agy login --status </dev/null >"$l1" 2>&1 || true
  _acct1_raw=$(sed -n 's/.*[Ss]igned in as:*[ 	]*\([A-Za-z0-9._%+-][A-Za-z0-9._%+-]*@[A-Za-z0-9.-][A-Za-z0-9.-]*\.[A-Za-z][A-Za-z]*\).*/\1/p' "$l1" 2>/dev/null | head -n 1)
  if [ -z "$_acct1_raw" ] && grep -qi 'not signed in' "$l1" 2>/dev/null; then
    printf 'signed_out\n'
    exit 0
  fi
  if [ -n "$_acct1_raw" ]; then
    _acct1=$(printf '%s' "$_acct1_raw" | tr 'A-Z' 'a-z')
  fi
fi
if [ -n "$_acct1" ]; then
  _h=
  if command -v sha256sum >/dev/null 2>&1; then
    _h=$(printf '%s' "$_acct1" | sha256sum 2>/dev/null | awk '{print substr($1,1,16)}')
  elif command -v shasum >/dev/null 2>&1; then
    _h=$(printf '%s' "$_acct1" | shasum -a 256 2>/dev/null | awk '{print substr($1,1,16)}')
  elif command -v python3 >/dev/null 2>&1; then
    _h=$(python3 -I -c 'import hashlib,sys; sys.stdout.write(hashlib.sha256(sys.argv[1].encode()).hexdigest()[:16])' "$_acct1" 2>/dev/null)
  else
    _h=$(printf '%s' "$_acct1" | cksum 2>/dev/null | awk '{print $1}')
  fi
  _h=$(printf '%s' "$_h" | tr -cd '0-9a-f')
  [ -n "$_h" ] || exit 1
  s=".cache/corral/agy-usage-asked.$_h"
else
  s=.cache/corral/agy-usage-asked
fi
_qfile_ok "$s" || exit 1
if [ -f "$s" ] && [ -n "$(find "$s" -mmin -` + strconv.Itoa(int(agyQuotaEvery/time.Minute)) + ` 2>/dev/null)" ]; then
  mt=$(stat -c %Y "$s" 2>/dev/null || stat -f %m "$s" 2>/dev/null || true)
  printf 'throttled %s\n' "$mt"
  exit 0
fi
if [ -n "$_acct1" ]; then
  _fc=0
  _fmax=0
  for _mf in .cache/corral/agy-usage-asked*; do
    [ "$_mf" != "$s" ] || continue
    [ ! -L "$_mf" ] && [ -f "$_mf" ] && [ -O "$_mf" ] || continue
    [ -n "$(find "$_mf" -mmin -` + strconv.Itoa(int(agyQuotaEvery/time.Minute)) + ` 2>/dev/null)" ] || continue
    _fc=$((_fc + 1))
    _fmt=$(stat -c %Y "$_mf" 2>/dev/null || stat -f %m "$_mf" 2>/dev/null || echo 0)
    case "$_fmt" in ''|*[!0-9]*) _fmt=0;; esac
    if [ "$_fmt" -gt "$_fmax" ]; then
      _fmax=$_fmt
    fi
  done
  if [ "$_fc" -ge ` + strconv.Itoa(agyMaxDistinctAccountsPerWindow) + ` ]; then
    printf 'throttled %s\n' "$_fmax"
    exit 0
  fi
fi
u=$(mktemp .cache/corral/agy-usage.XXXXXX) || exit 1
c=$(mktemp .cache/corral/agy-credits.XXXXXX) || exit 1
e=$(mktemp .cache/corral/agy-err.XXXXXX) || exit 1
_qfile_ok "$u" && [ -f "$u" ] && _qfile_ok "$c" && [ -f "$c" ] && _qfile_ok "$e" && [ -f "$e" ] || exit 1
_qfile_ok "$s" || exit 1
touch "$s" 2>/dev/null || exit 1
touched=1
(
  trap - EXIT INT TERM HUP
  _pg_exec sh -c '
    u=$1; e=$2
    _qfile_ok() { [ ! -L "$1" ] || return 1; [ ! -e "$1" ] || { [ -f "$1" ] && [ -O "$1" ]; }; }
    AGY_CLI_DISABLE_AUTO_UPDATE=true agy usage --output-format json </dev/null >"$u" 2>"$e"
    _rc=$?
    if { [ "$_rc" -ne 0 ] && grep -qiE "unexpected argument|unknown (sub)?command|unrecognized" "$e" 2>/dev/null; } || { [ "$_rc" -eq 0 ] && ! grep -q "\"groups\"" "$u" 2>/dev/null; }; then
      _qfile_ok "$u" || exit 1
      : >"$u"
      AGY_CLI_DISABLE_AUTO_UPDATE=true agy -p /usage --output-format json </dev/null >"$u" 2>/dev/null
      _rc=$?
    fi
    exit "$_rc"
  ' sh "$u" "$e"
) &
p1=$!
g1=$p1
(
  trap - EXIT INT TERM HUP
  AGY_CLI_DISABLE_AUTO_UPDATE=true _pg_exec agy -p /credits --output-format json </dev/null >"$c" 2>/dev/null
) &
p2=$!
g2=$p2
rc=0
wait "$p1" || rc=$?
p1=
if [ "$rc" -ne 0 ]; then
  exit "$rc"
fi
wait "$p2" 2>/dev/null || true
p2=
if ! grep -q '"groups"' "$u" 2>/dev/null; then
  exit 1
fi
if [ -n "$_acct1" ]; then
  l2=$(mktemp .cache/corral/agy-login.XXXXXX) || exit 1
  _qfile_ok "$l2" && [ -f "$l2" ] || exit 1
  AGY_CLI_DISABLE_AUTO_UPDATE=true agy login --status </dev/null >"$l2" 2>&1 || true
  _acct2=$(sed -n 's/.*[Ss]igned in as:*[ 	]*\([A-Za-z0-9._%+-][A-Za-z0-9._%+-]*@[A-Za-z0-9.-][A-Za-z0-9.-]*\.[A-Za-z][A-Za-z]*\).*/\1/p' "$l2" 2>/dev/null | head -n 1 | tr 'A-Z' 'a-z')
  if [ "$_acct2" != "$_acct1" ]; then
    exit 1
  fi
fi
ok=1
cat "$u"
printf '\n'
[ -s "$c" ] && cat "$c" || true
if [ -n "$_acct1_raw" ]; then
  printf '\n{"status":"SUCCESS","command":{"name":"account","data":{"email":"%s"}}}\n' "$_acct1_raw"
fi`
	return "sh -c " + sshx.QuoteShell(script)
}

// agyQuotaClearMarkerCommand removes only Corral's own on-host Antigravity
// rate-limit marker when a fetch times out or fails to parse on the gateway
// side so a failed read does not block retries for 15 minutes. Fixed script.
func agyQuotaClearMarkerCommand() string {
	script := `[ -d "$HOME" ] && [ -O "$HOME" ] && cd "$HOME" || exit 0
[ ! -L .cache ] && [ -d .cache ] && [ -O .cache ] || exit 0
[ ! -L .cache/corral ] && [ -d .cache/corral ] && [ -O .cache/corral ] || exit 0
s=.cache/corral/agy-usage-asked
[ ! -L "$s" ] && [ -f "$s" ] && [ -O "$s" ] && rm -f "$s" 2>/dev/null || true`
	return "sh -c " + sshx.QuoteShell(script)
}

// agyQuotaClearMarkerForHashCommand removes only Corral's per-account marker
// .cache/corral/agy-usage-asked.<hexHash> after validating hexHash strictly.
func agyQuotaClearMarkerForHashCommand(hexHash string) string {
	if !agyHexHash16RE.MatchString(hexHash) {
		return agyQuotaClearMarkerCommand()
	}
	script := `[ -d "$HOME" ] && [ -O "$HOME" ] && cd "$HOME" || exit 0
[ ! -L .cache ] && [ -d .cache ] && [ -O .cache ] || exit 0
[ ! -L .cache/corral ] && [ -d .cache/corral ] && [ -O .cache/corral ] || exit 0
s=".cache/corral/agy-usage-asked.$1"
[ ! -L "$s" ] && [ -f "$s" ] && [ -O "$s" ] && rm -f "$s" 2>/dev/null || true`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(hexHash)
}

func parseAgyThrottled(raw []byte, now time.Time) (time.Time, bool) {
	trimmed := bytes.TrimSpace(raw)
	if !bytes.Equal(trimmed, []byte("throttled")) && !bytes.HasPrefix(trimmed, []byte("throttled ")) {
		return time.Time{}, false
	}
	fields := strings.Fields(string(trimmed))
	if len(fields) >= 2 {
		if ts, err := strconv.ParseInt(fields[1], 10, 64); err == nil && ts > 0 {
			at := time.Unix(ts, 0)
			if !at.After(now) && now.Sub(at) < agyQuotaEvery {
				return at, true
			}
		}
	}
	return time.Time{}, true
}

type agyQuotaBucket struct {
	Window               string   `json:"window"`
	RemainingFraction    *float64 `json:"remaining_fraction"`
	HasRemainingFraction bool     `json:"-"`
	ResetTime            string   `json:"reset_time"`
}

func (b *agyQuotaBucket) UnmarshalJSON(data []byte) error {
	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(data, &rawMap); err != nil {
		return err
	}
	type alias agyQuotaBucket
	var tmp alias
	if err := json.Unmarshal(data, &tmp); err != nil {
		return err
	}
	*b = agyQuotaBucket(tmp)
	_, b.HasRemainingFraction = rawMap["remaining_fraction"]
	return nil
}

// quotaOfAgyUsage parses the JSON output of `agy -p /usage --output-format json`
// (and optional trailing `agy -p /credits --output-format json` for plan_name /
// tier_display_name).
func quotaOfAgyUsage(raw []byte, now time.Time) (quotaInfo, bool) {
	type agyDoc struct {
		Status  string `json:"status"`
		Command *struct {
			Name string `json:"name"`
			Data *struct {
				Email            string   `json:"email"`
				PlanName         string   `json:"plan_name"`
				TierDisplayName  string   `json:"tier_display_name"`
				RemainingCredits *float64 `json:"remaining_credits"`
				Groups           []struct {
					Name    string           `json:"name"`
					Buckets []agyQuotaBucket `json:"buckets"`
				} `json:"groups"`
			} `json:"data"`
		} `json:"command"`
	}
	planOf := func(planName, tierDisplayName string) string {
		if p := cleanPlanName(planName); p != "" {
			return p
		}
		return cleanPlanName(tierDisplayName)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	var q quotaInfo
	var gotUsage bool
	var usagePlan string
	for {
		var doc agyDoc
		if err := dec.Decode(&doc); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			// Trailing garbage after a valid /usage object (e.g. /credits warning)
			// must not discard the quota we already parsed.
			break
		}
		if doc.Command == nil || doc.Command.Data == nil {
			continue
		}
		switch doc.Command.Name {
		case "account":
			if e := cleanAgyEmail(doc.Command.Data.Email); e != "" {
				q.Account = e
			}
		case "credits":
			if p := planOf(doc.Command.Data.PlanName, doc.Command.Data.TierDisplayName); p != "" {
				q.Plan = p
			}
			if doc.Command.Data.RemainingCredits != nil &&
				!math.IsNaN(*doc.Command.Data.RemainingCredits) &&
				!math.IsInf(*doc.Command.Data.RemainingCredits, 0) &&
				*doc.Command.Data.RemainingCredits > 0 {
				rc := *doc.Command.Data.RemainingCredits
				q.RemainingCredits = &rc
			}
		case "usage", "":
			gotUsage = true
			if p := planOf(doc.Command.Data.PlanName, doc.Command.Data.TierDisplayName); p != "" {
				usagePlan = p
			}
			for _, g := range doc.Command.Data.Groups {
				name := g.Name
				if name == "" {
					continue
				}
				var qg quotaGroup
				qg.Name = name
				for _, b := range g.Buckets {
					if b.Window != "5h" && b.Window != "weekly" {
						continue
					}
					var resetSec int64
					if b.ResetTime != "" {
						if at, err := time.Parse(time.RFC3339Nano, b.ResetTime); err == nil {
							resetSec = at.Unix()
						}
					}
					var rem float64
					if b.RemainingFraction == nil {
						// agy 1.6.1 tags remaining_fraction with omitempty, so a 100%
						// exhausted bucket omits the field altogether while retaining
						// window and a valid post-epoch reset_time. Explicit JSON null
						// (HasRemainingFraction == true) or missing/epoch reset_time
						// must still be skipped.
						if b.HasRemainingFraction || resetSec <= 0 {
							continue
						}
						rem = 0
					} else {
						rem = *b.RemainingFraction
						if math.IsNaN(rem) || math.IsInf(rem, 0) {
							continue
						}
						if rem < 0 {
							rem = 0
						} else if rem > 1 {
							rem = 1
						}
					}
					used := math.Round((1-rem)*1000) / 10
					w := &quotaWindow{Used: used, ResetsAt: resetSec}
					switch b.Window {
					case "5h":
						qg.FiveHour = w
					case "weekly":
						qg.Weekly = w
					}
				}
				if qg.FiveHour != nil || qg.Weekly != nil {
					q.Groups = append(q.Groups, qg)
				}
			}
		}
	}
	if !gotUsage {
		return quotaInfo{}, false
	}
	if q.Plan == "" {
		q.Plan = usagePlan
	}
	if len(q.Groups) > 0 {
		q.Known = true
		q.UpdatedAt = now.Unix()
	}
	return q, true
}

func (s *Server) loadPersistedAgyQuotaForAccount(ctx context.Context, ownerID, hostID int64, accountKey string) *quotaInfo {
	if s.store == nil || ownerID <= 0 {
		return nil
	}
	ak := strings.TrimSpace(accountKey)
	if ak == "" {
		if hostID <= 0 {
			return nil
		}
		ak = fmt.Sprintf("host:%d", hostID)
	}
	sn, err := s.store.GetSubscriptionSnapshot(ctx, ownerID, "agy", ak)
	if err != nil {
		return nil
	}
	var q quotaInfo
	if json.Unmarshal(sn.QuotaJSON, &q) != nil {
		return nil
	}
	if q.Plan == "" {
		q.Plan = sn.Plan
	}
	if q.Account == "" {
		if lbl := strings.TrimSpace(sn.AccountLabel); lbl != "" && lbl != fmt.Sprintf("host:%d", hostID) {
			q.Account = lbl
		} else if e := agyEmailFromAccountKey(ak); e != "" {
			q.Account = e
		}
	}
	if q.UpdatedAt == 0 {
		q.UpdatedAt = sn.UpdatedAt
	}
	if !q.Known {
		return nil
	}
	return &q
}

func (s *Server) loadPersistedAgyQuota(ctx context.Context, ownerID, hostID int64) *quotaInfo {
	if s.store == nil || ownerID <= 0 || hostID <= 0 {
		return nil
	}
	if st, err := s.store.GetAgyHostAuthState(ctx, ownerID, hostID); err == nil && st != nil && !st.SignedOut && st.ActiveEmail != "" {
		if q := s.loadPersistedAgyQuotaForAccount(ctx, ownerID, hostID, agyAccountKey(st.ActiveEmail)); q != nil {
			return q
		}
	}
	return s.loadPersistedAgyQuotaForAccount(ctx, ownerID, hostID, fmt.Sprintf("host:%d", hostID))
}

func (s *Server) cachedAgyQuotaForAccount(ctx context.Context, ownerID, hostID int64, accountKey string) quotaInfo {
	key := agyQuotaCacheKey(ownerID, hostID, accountKey)
	ent, hasMem := s.agyQuota.getCached(key)
	var memQ quotaInfo
	if hasMem {
		memQ = ent.q
	}
	best, _ := newerQuota(memQ, ent.at, s.loadPersistedAgyQuotaForAccount(ctx, ownerID, hostID, accountKey))
	return best
}

// cachedAgyQuota returns the newest known Antigravity quota from gateway memory
// or SQLite without ever executing a remote command on the host.
func (s *Server) cachedAgyQuota(ctx context.Context, ownerID, hostID int64) quotaInfo {
	if s.store != nil && ownerID > 0 && hostID > 0 {
		if st, err := s.store.GetAgyHostAuthState(ctx, ownerID, hostID); err == nil && st != nil {
			if st.SignedOut {
				return quotaInfo{}
			}
			if st.ActiveEmail != "" {
				return s.cachedAgyQuotaForAccount(ctx, ownerID, hostID, agyAccountKey(st.ActiveEmail))
			}
		}
	}
	return s.cachedAgyQuotaForAccount(ctx, ownerID, hostID, fmt.Sprintf("host:%d", hostID))
}

func (s *Server) clearAgyQuotaHostMarker(sess *term.Session, accountEmail string) {
	if sess == nil || sess.State() != term.StateRunning {
		return
	}
	cctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client := s.sshClientForAgySession(cctx, sess)
	if client == nil {
		return
	}
	if h := agyMarkerHash(accountEmail); h != "" {
		_, _ = sshx.Exec(cctx, client, agyQuotaClearMarkerForHashCommand(h), 256, sshx.ExecOptions{})
		return
	}
	_, _ = sshx.Exec(cctx, client, agyQuotaClearMarkerCommand(), 256, sshx.ExecOptions{})
}

func (s *Server) fetchAgyQuotaHost(ctx context.Context, sess *term.Session, expectedAccountKey string) (quotaInfo, bool, time.Time, error) {
	if sess == nil || sess.State() != term.StateRunning {
		return quotaInfo{}, false, time.Time{}, errors.New("session not running")
	}
	client := s.sshClientForAgySession(ctx, sess)
	if client == nil {
		return quotaInfo{}, false, time.Time{}, errors.New("ssh client unavailable")
	}
	expectedEmail := agyEmailFromAccountKey(expectedAccountKey)
	res, err := sshx.Exec(ctx, client, agyQuotaCommand(), quotaReadMax, sshx.ExecOptions{})
	if err != nil {
		var exitErr *sshx.ExitError
		if errors.As(err, &exitErr) && exitErr.Status == 127 {
			// agy is not installed on the host: treat as unavailable, not a transport failure.
			return quotaInfo{}, false, time.Time{}, nil
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			// If SSH timed out before the remote trap cleaned up the marker, remove it best-effort.
			s.clearAgyQuotaHostMarker(sess, expectedEmail)
		}
		return quotaInfo{}, false, time.Time{}, err
	}
	now := s.agyQuota.now()
	if hostLast, throttled := parseAgyThrottled(res.Out, now); throttled {
		return quotaInfo{}, true, hostLast, nil
	}
	if bytes.Equal(bytes.TrimSpace(res.Out), []byte("signed_out")) {
		if s.store != nil && sess.OwnerID > 0 && sess.HostID > 0 {
			pctx, pcancel := context.WithTimeout(context.Background(), 3*time.Second)
			_, _ = s.store.UpsertAgyHostAuthState(pctx, sess.OwnerID, sess.HostID, "", true, "signed_out")
			// Preserve all email-keyed acct:<email> snapshots; only prune legacy host:<id> placeholders.
			_, _ = s.store.PruneAgyHostPlaceholder(pctx, sess.OwnerID, sess.HostID)
			pcancel()
		}
		s.agyQuota.evict(fmt.Sprintf("%d\x00%d", sess.OwnerID, sess.HostID))
		return quotaInfo{}, false, time.Time{}, errSubscriptionSignedOut
	}
	if len(bytes.TrimSpace(res.Out)) == 0 {
		// Host has no ~/.gemini/antigravity-cli (not signed in / never initialized).
		return quotaInfo{}, false, time.Time{}, nil
	}
	q, ok := quotaOfAgyUsage(res.Out, now)
	if !ok {
		s.clearAgyQuotaHostMarker(sess, expectedEmail)
		return quotaInfo{}, false, time.Time{}, errors.New("quota parse failed")
	}
	if q.Known {
		if email := cleanAgyEmail(q.Account); email != "" {
			q.Account = email
			actualKey := agyAccountKey(email)
			// CRITICAL: persist the verified fresh snapshot FIRST; only after it
			// succeeds promote any legacy host:<hostID> placeholder onto actualKey.
			if err := s.recordSubscriptionSnapshot(sess.OwnerID, "agy", actualKey, email, sess.HostID, sess.HostName, q); err == nil && s.store != nil && sess.OwnerID > 0 && sess.HostID > 0 {
				pctx, pcancel := context.WithTimeout(context.Background(), 3*time.Second)
				_ = s.store.PromoteSubscriptionPlaceholder(pctx, sess.OwnerID, "agy", fmt.Sprintf("host:%d", sess.HostID), actualKey)
				pcancel()
			}
			if s.store != nil && sess.OwnerID > 0 && sess.HostID > 0 {
				rctx, rcancel := context.WithTimeout(context.Background(), 3*time.Second)
				_, _ = s.store.UpsertAgyHostAuthState(rctx, sess.OwnerID, sess.HostID, email, false, "")
				_ = s.store.RecordAgyAccountRefresh(rctx, sess.OwnerID, sess.HostID, actualKey, now.Unix())
				rcancel()
			}
			s.agyQuota.recordResult(agyQuotaCacheKey(sess.OwnerID, sess.HostID, actualKey), q, now)
			s.subRefreshErrors.clear(sess.OwnerID, "agy", actualKey)
			if expectedAccountKey != "" && strings.HasPrefix(expectedAccountKey, "acct:") && !strings.EqualFold(actualKey, expectedAccountKey) {
				return quotaInfo{}, false, time.Time{}, errSubscriptionAccountChanged
			}
		} else {
			if expectedAccountKey != "" && strings.HasPrefix(expectedAccountKey, "acct:") {
				s.clearAgyQuotaHostMarker(sess, expectedEmail)
				return quotaInfo{}, false, time.Time{}, errors.New("could not verify Antigravity account for quota response")
			}
			s.recordSubscriptionSnapshot(sess.OwnerID, "agy", fmt.Sprintf("host:%d", sess.HostID), "", sess.HostID, sess.HostName, q)
			if s.store != nil && sess.OwnerID > 0 && sess.HostID > 0 {
				rctx, rcancel := context.WithTimeout(context.Background(), 3*time.Second)
				_, _, _, _ = s.store.TryClaimSubscriptionHostRefresh(rctx, sess.OwnerID, sess.HostID, "agy", int64(agyQuotaEvery/time.Second))
				rcancel()
			}
		}
	}
	return q, false, time.Time{}, nil
}

// startAgyQuotaAsyncForAccount triggers an on-demand background singleflight
// fetch for (sess, accountKey) if cached quota is stale/missing and limits allow.
func (s *Server) startAgyQuotaAsyncForAccount(ctx context.Context, sess *term.Session, accountKey string) bool {
	if sess == nil || sess.State() != term.StateRunning {
		return false
	}
	ak := strings.TrimSpace(accountKey)
	if ak == "" {
		ak = fmt.Sprintf("host:%d", sess.HostID)
	}
	cacheKey := agyQuotaCacheKey(sess.OwnerID, sess.HostID, ak)
	persisted := s.loadPersistedAgyQuotaForAccount(ctx, sess.OwnerID, sess.HostID, ak)
	return s.agyQuota.startAsync(cacheKey, persisted, func(fctx context.Context) (quotaInfo, bool, time.Time, error) {
		q, throttled, hostLastRun, err := s.fetchAgyQuotaHost(fctx, sess, ak)
		if err != nil {
			if errors.Is(err, errSubscriptionSignedOut) || errors.Is(err, errSubscriptionAccountChanged) {
				s.subRefreshErrors.clear(sess.OwnerID, "agy", ak)
			} else if !errors.Is(err, context.Canceled) {
				s.subRefreshErrors.set(sess.OwnerID, "agy", ak, "refresh_failed", s.subscriptionNow().Unix())
			}
		} else if q.Known {
			s.subRefreshErrors.clear(sess.OwnerID, "agy", ak)
		}
		return q, throttled, hostLastRun, err
	})
}

// startAgyQuotaAsync triggers an on-demand background singleflight fetch for
// sess if cached quota is stale/missing and limits allow, returning true when
// a fetch is currently in flight (newly started or already running).
func (s *Server) startAgyQuotaAsync(ctx context.Context, sess *term.Session) bool {
	if sess == nil || sess.State() != term.StateRunning {
		return false
	}
	ak := fmt.Sprintf("host:%d", sess.HostID)
	if s.store != nil {
		if st, err := s.store.GetAgyHostAuthState(ctx, sess.OwnerID, sess.HostID); err == nil && st != nil && !st.SignedOut && st.ActiveEmail != "" {
			ak = agyAccountKey(st.ActiveEmail)
		}
	}
	return s.startAgyQuotaAsyncForAccount(ctx, sess, ak)
}

// readAgyQuotaOnDemandForAccount serves cached Antigravity quota for accountKey
// when within 15 minutes, or fetches once on demand subject to both gateway
// memory and on-host marker rate limits.
func (s *Server) readAgyQuotaOnDemandForAccount(ctx context.Context, sess *term.Session, accountKey string, auditReq *http.Request) (quotaInfo, bool, time.Time, error) {
	if sess == nil || sess.State() != term.StateRunning {
		return quotaInfo{}, false, time.Time{}, errors.New("session not running")
	}
	ak := strings.TrimSpace(accountKey)
	if ak == "" {
		ak = fmt.Sprintf("host:%d", sess.HostID)
	}
	cacheKey := agyQuotaCacheKey(sess.OwnerID, sess.HostID, ak)
	persisted := s.loadPersistedAgyQuotaForAccount(ctx, sess.OwnerID, sess.HostID, ak)
	return s.agyQuota.getOrFetch(ctx, cacheKey, persisted, func(fctx context.Context) (quotaInfo, bool, time.Time, error) {
		if auditReq != nil {
			actx, acancel := context.WithTimeout(context.WithoutCancel(auditReq.Context()), 5*time.Second)
			s.audit(auditReq.WithContext(actx), "convo.quota_refresh", sess.HostName, map[string]any{"session": sess.ID, "provider": "agy"})
			acancel()
		}
		return s.fetchAgyQuotaHost(fctx, sess, ak)
	})
}

// readAgyQuotaOnDemand serves cached Antigravity quota when within 15 minutes,
// or fetches once on demand subject to both gateway memory and on-host marker
// rate limits.
func (s *Server) readAgyQuotaOnDemand(ctx context.Context, sess *term.Session, auditReq *http.Request) (quotaInfo, bool, time.Time, error) {
	return s.readAgyQuotaOnDemandForAccount(ctx, sess, fmt.Sprintf("host:%d", sess.HostID), auditReq)
}

// GET /api/sessions/{id}/conversation/quota?session=<session id>[&agent=agy[&cached=1]]
// → quotaInfo ({"known": false} where the host has no such record).
func (s *Server) apiConversationQuota(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.runningSession(w, r)
	if !ok {
		return
	}
	sid := r.URL.Query().Get("session")
	if !convoUUID.MatchString(sid) {
		writeError(w, http.StatusBadRequest, "bad_request", "a session id is required")
		return
	}
	if r.URL.Query().Get("agent") == "agy" {
		s.apiConversationQuotaAgy(w, r, sess, sid)
		return
	}
	now := time.Now()
	ctx, cancel := context.WithTimeout(r.Context(), quotaLimit)
	defer cancel()
	res, err := sshx.Exec(ctx, sess.Client(), quotaReadCommand(), quotaReadMax, sshx.ExecOptions{})
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return
		}
		writeError(w, http.StatusBadGateway, "no_quota", "Claude Code's record could not be read")
		return
	}
	q, signedIn, ok := quotaOfConfig(res.Out, now)
	if !ok {
		// (Not read whole, say: not that there is none. The page keeps what it had.)
		writeError(w, http.StatusBadGateway, "no_quota", "Claude Code's record could not be read")
		return
	}
	var email string
	accUUID := quotaAccountOfConfig(res.Out)
	if signedIn {
		planKey := fmt.Sprintf("%d\x00%d\x00%s", sess.OwnerID, sess.HostID, accUUID)
		q.Plan, email = s.claudePlan.getInfo(r.Context(), planKey, func(fctx context.Context) (string, string, error) {
			return s.fetchClaudeAuthInfo(fctx, sess)
		})
		if acc := strings.TrimSpace(email); acc != "" {
			q.Account = acc
		}
	}
	if q.Known {
		accKey := accUUID
		if accKey == "" {
			accKey = fmt.Sprintf("host:%d", sess.HostID)
		}
		s.recordSubscriptionSnapshot(sess.OwnerID, "claude", accKey, email, sess.HostID, sess.HostName, q)
	}
	// Grown old, or none yet: asked for afresh, for the next look. (Not waited for.)
	old := !q.Known || now.Unix()-q.UpdatedAt >= int64(quotaEvery/time.Second)
	if signedIn && old && s.quotaRuns.due(fmt.Sprintf("%d\x00%d", sess.OwnerID, sess.HostID), now) {
		claudePID := s.convos.claudePID(sess.ID, sid)
		actx, acancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
		s.audit(r.WithContext(actx), "convo.quota_refresh", sess.HostName, map[string]any{"session": sess.ID})
		acancel()
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), quotaRunMax)
			defer cancel()
			_, _ = sshx.Exec(ctx, sess.Client(), quotaRefreshCommand(claudePID), 4<<10, sshx.ExecOptions{})
		}()
	}
	writeJSON(w, http.StatusOK, q)
}
