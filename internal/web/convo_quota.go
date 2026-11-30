package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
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
	Used     float64 `json:"used"`              // percent (0..100)
	ResetsAt int64   `json:"resets_at"`         // unix seconds
	Limited  bool    `json:"limited,omitempty"` // whether provider marks this window as limited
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

type quotaInfo struct {
	Known        bool               `json:"known"`
	UpdatedAt    int64              `json:"updated_at,omitempty"` // unix seconds
	Plan         string             `json:"plan,omitempty"`
	FiveHour     *quotaWindow       `json:"five_hour,omitempty"`
	Daily        *quotaWindow       `json:"daily,omitempty"`
	Weekly       *quotaWindow       `json:"weekly,omitempty"`
	Monthly      *quotaWindow       `json:"monthly,omitempty"`
	WeeklyScoped []quotaScopedLimit `json:"weekly_scoped,omitempty"` // per-model weekly limits (Claude)
	Credits      *quotaCredits      `json:"credits,omitempty"`       // credits/ACU/spend allowance (Devin)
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
command -v claude >/dev/null 2>&1 || exit 127
_noness_on() { case "$1" in ''|0|false|FALSE|False) return 1;; *) return 0;; esac; }
_proc_noness() {
  [ -r "/proc/$1/environ" ] || return 1
  _v=$(tr '\0\n' '\n\001' <"/proc/$1/environ" 2>/dev/null | sed -n 's/^CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=//p' | head -1)
  _noness_on "$_v"
}
if _noness_on "${CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC:-}"; then
  printf 'skipped\n'; exit 0
fi
if [ "$1" -gt 0 ] 2>/dev/null; then
  if _proc_noness "$1"; then printf 'skipped\n'; exit 0; fi
fi
if [ -d /proc ]; then
  _me=$(id -u 2>/dev/null)
  for _d in /proc/[0-9]*; do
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
    if [ "$_is_cl" = 1 ] && _proc_noness "${_d#/proc/}"; then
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
cd "$HOME" || exit 1
mkdir -p .cache/corral 2>/dev/null
s=.cache/corral/usage-asked
[ -n "$(find "$s" -mmin -` + strconv.Itoa(int(quotaEvery/time.Minute)) + ` 2>/dev/null)" ] && exit 0
touch "$s" 2>/dev/null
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
command -v claude >/dev/null 2>&1 || exit 127
cd "$HOME" || exit 1
DISABLE_TELEMETRY=1 DISABLE_ERROR_REPORTING=1 DISABLE_AUTOUPDATER=1 CLAUDE_CODE_DISABLE_AUTO_MEMORY=1 exec claude auth status </dev/null 2>/dev/null`
	return "sh -c " + sshx.QuoteShell(script)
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

// GET /api/sessions/{id}/conversation/quota?session=<session id>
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
		// Antigravity quota is not fetched (never runs agy -p).
		writeJSON(w, http.StatusOK, quotaInfo{})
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
