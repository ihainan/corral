package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/term"
)

const (
	devinQuotaReadMax           = 32 << 10
	devinQuotaPassive           = 5 * time.Minute
	devinQuotaTimeout           = 10 * time.Second
	opencodeQuotaMax            = 64 << 10
	opencodeHostSeenTTL         = 10 * time.Minute
	opencodeNotRunningExitCode  = 75 // sentinel exit code when opencode service is not running on host
	opencodeUnsupportedExitCode = 76 // sentinel exit code when host lacks working coreutils `timeout`
)

var (
	errOpenCodeNotRunning  = errors.New("opencode service is not running on this host")
	errOpenCodeUnsupported = errors.New("opencode refresh is not supported on this host")
)

// devinQuotaReadScript passively reads the newest regular non-symlink
// user_status.*.bin cache file written by Devin CLI itself strictly under
// $HOME/.cache/devin/cli (XDG_CACHE_HOME is ignored). $HOME is opened once and
// ".cache", "devin", "cli" are walked one component at a time via dir_fd with
// O_DIRECTORY|O_NOFOLLOW, checking st_uid == getuid() on every directory. Each
// candidate file is opened via dir_fd with O_NOFOLLOW|O_NONBLOCK and verified
// via fstat: regular file, st_nlink == 1 (no hard links), st_uid == getuid(),
// and size within CAP; bytes are read directly from that descriptor up to CAP.
// Only numeric/boolean plan & quota fields plus email and user_id leave the
// host; all other strings and fields stay on the host.
const devinQuotaReadScript = `import base64, json, os, stat, struct, sys

CAP = 4 * 1024 * 1024
O_NOFOLLOW = getattr(os, "O_NOFOLLOW", 0)
O_DIRECTORY = getattr(os, "O_DIRECTORY", 0)
O_NONBLOCK = getattr(os, "O_NONBLOCK", 0)
UID = os.getuid()

home = os.environ.get("HOME", "")
if not home or not os.path.isabs(home):
    print("{}")
    sys.exit(0)

try:
    dfd = os.open(home, os.O_RDONLY | O_DIRECTORY | O_NOFOLLOW)
except OSError:
    print("{}")
    sys.exit(0)

try:
    st = os.fstat(dfd)
    if not stat.S_ISDIR(st.st_mode) or st.st_uid != UID:
        os.close(dfd)
        print("{}")
        sys.exit(0)
    for comp in (".cache", "devin", "cli"):
        try:
            nfd = os.open(comp, os.O_RDONLY | O_DIRECTORY | O_NOFOLLOW, dir_fd=dfd)
        except OSError:
            os.close(dfd)
            print("{}")
            sys.exit(0)
        os.close(dfd)
        dfd = nfd
        st = os.fstat(dfd)
        if not stat.S_ISDIR(st.st_mode) or st.st_uid != UID:
            os.close(dfd)
            print("{}")
            sys.exit(0)
except Exception:
    try:
        os.close(dfd)
    except OSError:
        pass
    print("{}")
    sys.exit(0)

best_mtime = None
best_fd = -1
try:
    try:
        names = os.listdir(dfd)
    except OSError:
        names = []
    for name in names:
        if not (name == "user_status.bin" or (name.startswith("user_status.") and name.endswith(".bin"))):
            continue
        try:
            ffd = os.open(name, os.O_RDONLY | O_NOFOLLOW | O_NONBLOCK, dir_fd=dfd)
        except OSError:
            continue
        try:
            st = os.fstat(ffd)
            if (
                not stat.S_ISREG(st.st_mode)
                or st.st_nlink != 1
                or st.st_uid != UID
                or st.st_size <= 0
                or st.st_size > CAP
            ):
                os.close(ffd)
                continue
            if best_mtime is None or st.st_mtime > best_mtime:
                if best_fd >= 0:
                    os.close(best_fd)
                best_mtime = st.st_mtime
                best_fd = ffd
            else:
                os.close(ffd)
        except OSError:
            os.close(ffd)
finally:
    os.close(dfd)

if best_fd < 0:
    print("{}")
    sys.exit(0)

try:
    chunks = []
    total = 0
    while total <= CAP:
        chunk = os.read(best_fd, min(65536, CAP + 1 - total))
        if not chunk:
            break
        chunks.append(chunk)
        total += len(chunk)
finally:
    os.close(best_fd)

if total <= 0 or total > CAP:
    print("{}")
    sys.exit(0)

try:
    wrapper = json.loads(b"".join(chunks).decode("utf-8"))
    if not isinstance(wrapper, dict):
        print("{}")
        sys.exit(0)
    payload_b64 = wrapper.get("payload")
    if not isinstance(payload_b64, str) or not payload_b64:
        print("{}")
        sys.exit(0)
    buf = base64.b64decode(payload_b64, validate=True)
except Exception:
    print("{}")
    sys.exit(0)

def iter_pb(b):
    pos = 0
    n = len(b)
    while pos < n:
        shift = 0
        tag = 0
        while pos < n:
            x = b[pos]; pos += 1
            tag |= (x & 0x7f) << shift
            if not (x & 0x80):
                break
            shift += 7
            if shift > 63:
                return
        field = tag >> 3
        wire = tag & 7
        if wire == 0:
            shift = 0
            val = 0
            while pos < n:
                x = b[pos]; pos += 1
                val |= (x & 0x7f) << shift
                if not (x & 0x80):
                    break
                shift += 7
                if shift > 63:
                    return
            if val >= (1 << 63):
                val -= (1 << 64)
            yield field, 0, val
        elif wire == 1:
            if pos + 8 > n:
                return
            yield field, 1, struct.unpack("<d", b[pos:pos+8])[0]
            pos += 8
        elif wire == 2:
            shift = 0
            ln = 0
            while pos < n:
                x = b[pos]; pos += 1
                ln |= (x & 0x7f) << shift
                if not (x & 0x80):
                    break
                shift += 7
                if shift > 63:
                    return
            if pos + ln > n:
                return
            yield field, 2, b[pos:pos+ln]
            pos += ln
        elif wire == 5:
            if pos + 4 > n:
                return
            pos += 4
            yield field, 5, None
        else:
            return

def parse_ts(b):
    for f, w, v in iter_pb(b):
        if f == 1 and w == 0:
            return int(v)
    return 0

def safe_str(b):
    try:
        return b.decode("utf-8")
    except Exception:
        return ""

out = {}
if isinstance(wrapper.get("fetched_at_secs"), (int, float)):
    out["fetched_at"] = int(wrapper["fetched_at_secs"])

plan_status_raw = None
for f, w, v in iter_pb(buf):
    if f == 36 and w == 2:
        out["user_id"] = safe_str(v)
    elif f == 13 and w == 2:
        plan_status_raw = v

if plan_status_raw:
    for f, w, v in iter_pb(plan_status_raw):
        if f == 1 and w == 2:
            for pf, pw, pv in iter_pb(v):
                if pf == 1 and pw == 0:
                    out["teams_tier"] = int(pv)
                elif pf == 34 and pw == 0:
                    out["is_devin"] = bool(pv)
                elif pf == 36 and pw == 0:
                    out["hide_daily_quota"] = bool(pv)
                elif pf == 37 and pw == 0:
                    out["hide_weekly_quota"] = bool(pv)
        elif f == 3 and w == 2:
            out["plan_end"] = parse_ts(v)
        elif f == 14 and w == 0:
            out["has_daily_remaining"] = True
            out["daily_remaining_percent"] = int(v)
        elif f == 15 and w == 0:
            out["has_weekly_remaining"] = True
            out["weekly_remaining_percent"] = int(v)
        elif f == 17 and w == 0:
            out["daily_reset_at"] = int(v)
        elif f == 18 and w == 0:
            out["weekly_reset_at"] = int(v)
        elif f == 19 and w == 1:
            out["acu_consumed"] = v
        elif f == 20 and w == 1:
            out["acu_limit"] = v
        elif f == 21 and w == 1:
            out["dollars_consumed"] = v
        elif f == 22 and w == 1:
            out["dollars_limit"] = v

print(json.dumps(out, ensure_ascii=False, separators=(",", ":")))
`

// devinQuotaReadCommand builds the fixed read-only host command that extracts
// non-secret quota fields from Devin CLI's own user_status.*.bin cache. Runs
// python3 in isolated mode (-I: ignores PYTHONPATH, user site, and script dir)
// from a fixed safe cwd (/) so planted local modules on the host cannot run.
func devinQuotaReadCommand() string {
	script := `cd / || exit 1
command -v python3 >/dev/null 2>&1 || { echo '{}'; exit 0; }
exec python3 -I -c ` + sshx.QuoteShell(devinQuotaReadScript) + ` </dev/null 2>/dev/null`
	return "sh -c " + sshx.QuoteShell(script)
}

func cleanAccountKey(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || utf8.RuneCountInString(s) > 128 {
		return ""
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == ' ' {
			return ""
		}
	}
	return s
}

func validFiniteNonNeg(p *float64) (float64, bool) {
	if p == nil || math.IsNaN(*p) || math.IsInf(*p, 0) || *p < 0 {
		return 0, false
	}
	return *p, true
}

// devinPlanName maps numeric PlanInfo.teams_tier enum values to display plan
// labels purely in Go so no arbitrary plan string ever leaves the host.
func devinPlanName(teamsTier int, isDevin bool) string {
	switch teamsTier {
	case 12:
		return "Devin Enterprise"
	case 14, 15:
		return "Devin Teams"
	case 16:
		return "Devin Pro"
	case 17:
		return "Devin Max"
	case 19:
		return "Devin Free"
	case 20:
		return "Devin Trial"
	case 1:
		if isDevin {
			return "Devin Teams"
		}
		return "Teams"
	case 2:
		if isDevin {
			return "Devin Pro"
		}
		return "Pro"
	case 3, 5, 10, 11:
		if isDevin {
			return "Devin Enterprise"
		}
		return "Enterprise"
	case 7:
		return "Teams Ultimate"
	case 8:
		return "Pro Ultimate"
	case 9:
		if isDevin {
			return "Devin Trial"
		}
		return "Trial"
	case 18:
		if isDevin {
			return "Devin Max"
		}
		return "Max"
	default:
		return ""
	}
}

// quotaOfDevinStatus parses the non-secret JSON emitted by devinQuotaReadCommand.
// Unknown/missing/garbled fields are ignored so partial payloads degrade safely.
// Email is never exported from the host or stored; accounts are keyed by user_id.
func quotaOfDevinStatus(raw []byte, now time.Time) (q quotaInfo, accountKey string, ok bool) {
	var doc struct {
		FetchedAt              int64    `json:"fetched_at"`
		UserID                 string   `json:"user_id"`
		TeamsTier              int      `json:"teams_tier"`
		IsDevin                bool     `json:"is_devin"`
		HideDailyQuota         bool     `json:"hide_daily_quota"`
		HideWeeklyQuota        bool     `json:"hide_weekly_quota"`
		HasDailyRemaining      bool     `json:"has_daily_remaining"`
		DailyRemainingPercent  int      `json:"daily_remaining_percent"`
		DailyResetAt           int64    `json:"daily_reset_at"`
		HasWeeklyRemaining     bool     `json:"has_weekly_remaining"`
		WeeklyRemainingPercent int      `json:"weekly_remaining_percent"`
		WeeklyResetAt          int64    `json:"weekly_reset_at"`
		PlanEnd                int64    `json:"plan_end"`
		ACUConsumed            *float64 `json:"acu_consumed"`
		ACULimit               *float64 `json:"acu_limit"`
		DollarsConsumed        *float64 `json:"dollars_consumed"`
		DollarsLimit           *float64 `json:"dollars_limit"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return quotaInfo{}, "", false
	}
	accountKey = cleanAccountKey(doc.UserID)
	q.Plan = devinPlanName(doc.TeamsTier, doc.IsDevin)
	if doc.FetchedAt > 0 && doc.FetchedAt < 1e12 {
		q.UpdatedAt = doc.FetchedAt
	}

	if !doc.HideDailyQuota && (doc.HasDailyRemaining || doc.DailyResetAt > 0) {
		if doc.DailyRemainingPercent >= 0 && doc.DailyRemainingPercent <= 100 {
			var resetAt int64
			if doc.DailyResetAt > 0 && doc.DailyResetAt < 1e12 {
				resetAt = doc.DailyResetAt
			}
			q.Daily = &quotaWindow{
				Used:     float64(100 - doc.DailyRemainingPercent),
				ResetsAt: resetAt,
			}
		}
	}

	if !doc.HideWeeklyQuota && (doc.HasWeeklyRemaining || doc.WeeklyResetAt > 0) {
		if doc.WeeklyRemainingPercent >= 0 && doc.WeeklyRemainingPercent <= 100 {
			var resetAt int64
			if doc.WeeklyResetAt > 0 && doc.WeeklyResetAt < 1e12 {
				resetAt = doc.WeeklyResetAt
			}
			q.Weekly = &quotaWindow{
				Used:     float64(100 - doc.WeeklyRemainingPercent),
				ResetsAt: resetAt,
			}
		}
	}

	var planEnd int64
	if doc.PlanEnd > 0 && doc.PlanEnd < 1e12 {
		planEnd = doc.PlanEnd
	}
	if limit, okLim := validFiniteNonNeg(doc.ACULimit); okLim && limit > 0 {
		used, _ := validFiniteNonNeg(doc.ACUConsumed)
		q.Credits = &quotaCredits{
			Used:     math.Round(used*100) / 100,
			Limit:    math.Round(limit*100) / 100,
			Unit:     "ACU",
			ResetsAt: planEnd,
		}
	} else if limit, okLim := validFiniteNonNeg(doc.DollarsLimit); okLim && limit > 0 {
		used, _ := validFiniteNonNeg(doc.DollarsConsumed)
		q.Credits = &quotaCredits{
			Used:     math.Round(used*100) / 100,
			Limit:    math.Round(limit*100) / 100,
			Unit:     "USD",
			ResetsAt: planEnd,
		}
	}

	q.Known = q.Daily != nil || q.Weekly != nil || q.Credits != nil
	if q.Known && q.UpdatedAt == 0 {
		q.UpdatedAt = now.Unix()
	}
	return q, accountKey, true
}

// opencodeQuotaCommand queries OpenCode's already-running background service
// via `opencode api experimental.usage.limits`. Requires a working coreutils
// `timeout -k` on the host (exits 76 without running opencode if missing) so
// both calls are hard-bounded on the host (`timeout -k 5 30`). Never uses
// `--standalone`; verifies `opencode service status` prints a local loopback
// URL (`http(s)://127.0.0.1:<port>` or `http(s)://localhost:<port>`, port
// 1..65535), exiting 75 otherwise.
//
// Note on `--server`: OpenCode v2.2.6's `opencode api --server <url>` skips
// `Nt.ensure`, but only reads Basic auth from `OPENCODE_PASSWORD` and does not
// read its own `service.json`, so passing `--server` against a standard
// password-protected OpenCode background service fails with "requires a
// password; set OPENCODE_PASSWORD" unless credentials were read from
// `service.json` (which is forbidden). OpenCode v2.2.6 exposes no CLI flag or
// env var to forbid auto-start while using `service.json` auth. Fixed script.
func opencodeQuotaCommand() string {
	script := `PATH="$HOME/.opencode/bin:$HOME/.local/bin:$HOME/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"
` + agentSupplementPathBody + `
command -v timeout >/dev/null 2>&1 && timeout -k 1 1 true >/dev/null 2>&1 || exit 76
command -v opencode >/dev/null 2>&1 || exit 75
st=$(timeout -k 5 30 opencode service status </dev/null 2>/dev/null) || exit 75
case "$st" in
  http://127.0.0.1:[0-9]*|https://127.0.0.1:[0-9]*|http://localhost:[0-9]*|https://localhost:[0-9]*)
    port=${st##*:}
    case "$port" in
      ''|*[!0-9]*) exit 75 ;;
    esac
    [ "$port" -ge 1 ] && [ "$port" -le 65535 ] || exit 75
    out=$(timeout -k 5 30 opencode api experimental.usage.limits </dev/null 2>/dev/null) || exit $?
    printf '%s\n' "$out"
    case "$out" in
      *'"data":null'*|*'"data": null'*|*'"data" : null'*)
        ig=$(timeout -k 5 10 opencode api integration.get opencode </dev/null 2>/dev/null || true)
        if [ -n "$ig" ]; then
          printf '%s\n%s\n' '===CORRAL_OPENCODE_INTEGRATION===' "$ig"
        fi
        ;;
    esac
    ;;
  *) exit 75 ;;
esac`
	return "sh -c " + sshx.QuoteShell(script)
}

// opencodeWorkspaceKey hashes OpenCode's workspace.id into an opaque snapshot
// key ("ws:<16 hex>") so workspaces never collide or overwrite each other and
// the raw workspace ID never needs to be displayed.
func opencodeWorkspaceKey(wsID string) string {
	wsID = strings.TrimSpace(wsID)
	if wsID == "" || utf8.RuneCountInString(wsID) > 256 {
		return ""
	}
	for _, r := range wsID {
		if r < 0x20 || r == 0x7f {
			return ""
		}
	}
	sum := sha256.Sum256([]byte(wsID))
	return "ws:" + hex.EncodeToString(sum[:8])
}

func parseOpenCodeMeter(raw json.RawMessage) *quotaWindow {
	if len(raw) == 0 {
		return nil
	}
	var m struct {
		Percent  *float64 `json:"percent"`
		Limited  bool     `json:"limited"`
		ResetsAt *float64 `json:"resetsAt"`
	}
	if json.Unmarshal(raw, &m) != nil || m.Percent == nil {
		return nil
	}
	pct := *m.Percent
	if math.IsNaN(pct) || math.IsInf(pct, 0) || pct < 0 || pct > 100 {
		return nil
	}
	var resetSec int64
	if m.ResetsAt != nil && !math.IsNaN(*m.ResetsAt) && !math.IsInf(*m.ResetsAt, 0) && *m.ResetsAt > 0 {
		v := *m.ResetsAt
		if v >= 1e11 && v < 1e15 {
			resetSec = int64(v / 1000)
		} else if v < 1e11 {
			resetSec = int64(v)
		}
	}
	return &quotaWindow{
		Used:     math.Round(pct*10) / 10,
		Limited:  m.Limited,
		ResetsAt: resetSec,
	}
}

// quotaOfOpenCodeUsage parses `opencode api experimental.usage.limits` JSON
// output, keeping ONLY Go usage numbers (percent, limited flag, resetsAt for
// rolling/weekly/monthly) and deriving an opaque hashed workspace key from
// workspace.id. All other fields (including workspace.name, location, usageURL,
// budgets) are ignored. When workspace.id is missing, nothing is returned.
func quotaOfOpenCodeUsage(raw []byte, now time.Time) (q quotaInfo, wsKey string, ok bool) {
	var root struct {
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(raw, &root) != nil {
		return quotaInfo{}, "", false
	}
	if len(root.Data) == 0 || string(root.Data) == "null" {
		return quotaInfo{}, "", true
	}
	var data struct {
		Workspace json.RawMessage `json:"workspace"`
		Go        json.RawMessage `json:"go"`
	}
	if json.Unmarshal(root.Data, &data) != nil {
		return quotaInfo{}, "", false
	}
	if len(data.Workspace) > 0 {
		var ws struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(data.Workspace, &ws) == nil {
			wsKey = opencodeWorkspaceKey(ws.ID)
		}
	}
	if wsKey == "" {
		return quotaInfo{}, "", true
	}
	if len(data.Go) == 0 || string(data.Go) == "null" {
		return quotaInfo{}, wsKey, true
	}
	var goLim struct {
		Rolling json.RawMessage `json:"rolling"`
		Weekly  json.RawMessage `json:"weekly"`
		Monthly json.RawMessage `json:"monthly"`
	}
	if json.Unmarshal(data.Go, &goLim) != nil {
		return quotaInfo{}, wsKey, false
	}
	q.FiveHour = parseOpenCodeMeter(goLim.Rolling)
	q.Weekly = parseOpenCodeMeter(goLim.Weekly)
	q.Monthly = parseOpenCodeMeter(goLim.Monthly)
	q.Known = q.FiveHour != nil || q.Weekly != nil || q.Monthly != nil
	if q.Known {
		q.Plan = "OpenCode Go"
		q.UpdatedAt = now.Unix()
	}
	return q, wsKey, true
}

const (
	opencodeIntegrationMarker = "===CORRAL_OPENCODE_INTEGRATION==="
	codexStatusSectionMarker  = "===CORRAL_CODEX_STATUS==="
)

func splitOpenCodeQuotaOutput(raw []byte) (usageJSON, integrationJSON []byte) {
	if idx := bytes.Index(raw, []byte(opencodeIntegrationMarker)); idx >= 0 {
		return bytes.TrimSpace(raw[:idx]), bytes.TrimSpace(raw[idx+len(opencodeIntegrationMarker):])
	}
	return bytes.TrimSpace(raw), nil
}

// isOpenCodeUsageDataNull returns true ONLY when `opencode api experimental.usage.limits`
// returns a valid JSON object with an explicit `"data": null` field.
func isOpenCodeUsageDataNull(raw []byte) bool {
	var rawMap map[string]json.RawMessage
	if json.Unmarshal(bytes.TrimSpace(raw), &rawMap) != nil {
		return false
	}
	d, hasData := rawMap["data"]
	if !hasData {
		return false
	}
	return bytes.Equal(bytes.TrimSpace(d), []byte("null"))
}

// isOpenCodeIntegrationSignedOut returns true ONLY when `opencode api integration.get opencode`
// returns valid non-secret integration metadata (`data.id == "opencode"` and `data.connections`
// is a JSON array) with zero `method == "oauth"` connections remaining (either empty `[]` or
// API-key/env-only without any saved OAuth credential). When an OAuth connection still exists
// (user merely switched active connection to an API key/env/external credential without orgID)
// or the output is missing/unparseable (e.g. older OpenCode CLI), it returns false.
func isOpenCodeIntegrationSignedOut(raw []byte) bool {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return false
	}
	var root struct {
		Data *struct {
			ID          string          `json:"id"`
			Connections json.RawMessage `json:"connections"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &root) != nil || root.Data == nil || root.Data.ID != "opencode" {
		return false
	}
	trimmedConns := bytes.TrimSpace(root.Data.Connections)
	if len(trimmedConns) == 0 || trimmedConns[0] != '[' {
		return false
	}
	var conns []struct {
		Type   string `json:"type"`
		Method string `json:"method"`
	}
	if json.Unmarshal(trimmedConns, &conns) != nil {
		return false
	}
	for _, c := range conns {
		if strings.EqualFold(strings.TrimSpace(c.Method), "oauth") {
			return false
		}
	}
	return true
}

// isOpenCodeSignedOut returns true ONLY when `experimental.usage.limits`
// explicitly returns `"data": null` AND `integration.get opencode` confirms no
// saved OAuth connection remains on the host.
func isOpenCodeSignedOut(raw []byte) bool {
	usageOut, integrationOut := splitOpenCodeQuotaOutput(raw)
	return isOpenCodeUsageDataNull(usageOut) && isOpenCodeIntegrationSignedOut(integrationOut)
}

// codexLogoutCheckCommand checks whether Codex CLI has been explicitly signed
// out (or switched to an API key) across $HOME/.codex and any existing custom
// CODEX_HOME directories observed in the current user's readable
// /proc/[0-9]*/environ processes sharing the exact same $HOME (deduplicated,
// capped at 8). Hosts with no existing Codex home directory exit 0 with empty
// output so they never trigger pruning. Fixed script.
func codexLogoutCheckCommand() string {
	script := `PATH="$HOME/.local/bin:$HOME/bin:$HOME/.cargo/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"
` + agentSupplementPathBody + `
command -v codex >/dev/null 2>&1 || exit 0
cd "$HOME" || exit 0
nl=$(printf '\nx'); nl=${nl%x}
dirs=
count=0
add_dir() {
  d=${1%/}
  [ -n "$d" ] || return 0
  [ -d "$d" ] || return 0
  case "$nl$dirs$nl" in
    *"$nl$d$nl"*) return 0 ;;
  esac
  [ "$count" -lt 8 ] || return 0
  if [ -n "$dirs" ]; then
    dirs="$dirs$nl$d"
  else
    dirs=$d
  fi
  count=$((count + 1))
}
[ -d "$HOME/.codex" ] && add_dir "$HOME/.codex"
if [ -d /proc ]; then
  found=$(for e in /proc/[0-9]*/environ; do
    [ -r "$e" ] || continue
    tr '\0' '\001' <"$e" 2>/dev/null | awk -v want_home="$HOME" '
      BEGIN { RS = "\001"; h = ""; c = "" }
      /^HOME=/ { sub(/^HOME=/, ""); h = $0 }
      /^CODEX_HOME=/ { sub(/^CODEX_HOME=/, ""); c = $0 }
      END { if (h == want_home && c != "") print c }
    '
  done)
  while IFS= read -r line; do
    [ -n "$line" ] || continue
    add_dir "$line"
    [ "$count" -lt 8 ] || break
  done <<EOF
$found
EOF
fi
[ "$count" -gt 0 ] || exit 0
while IFS= read -r dir; do
  [ -n "$dir" ] || continue
  printf '%s\n' '` + codexStatusSectionMarker + `'
  CODEX_HOME="$dir" codex login status </dev/null 2>&1 || true
done <<EOF
$dirs
EOF`
	return "sh -c " + sshx.QuoteShell(script)
}

func isCodexSingleStatusSignedOut(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	if strings.Contains(s, "Logged in using ChatGPT") {
		return false
	}
	return strings.Contains(s, "Not logged in") || strings.Contains(s, "Logged in using an API key")
}

// isCodexExplicitlySignedOut returns true ONLY when at least one candidate
// CODEX_HOME was checked and EVERY checked status explicitly reports
// "Not logged in" or "Logged in using an API key" (and none reports
// "Logged in using ChatGPT" or empty/unrecognized output).
func isCodexExplicitlySignedOut(raw []byte) bool {
	s := strings.TrimSpace(string(raw))
	if s == "" {
		return false
	}
	if !strings.Contains(s, codexStatusSectionMarker) {
		return isCodexSingleStatusSignedOut(s)
	}
	parts := strings.Split(s, codexStatusSectionMarker)
	checked := 0
	for _, part := range parts[1:] {
		checked++
		if !isCodexSingleStatusSignedOut(part) {
			return false
		}
	}
	return checked > 0
}

func (s *Server) checkCodexSignedOut(ctx context.Context, sess *term.Session) bool {
	if sess == nil || sess.State() != term.StateRunning || s.closed.Load() {
		return false
	}
	res, err := sshx.Exec(ctx, sess.Client(), codexLogoutCheckCommand(), claudeAuthStatusMax, sshx.ExecOptions{})
	if err != nil {
		var exitErr *sshx.ExitError
		if !errors.As(err, &exitErr) {
			return false
		}
	}
	return isCodexExplicitlySignedOut(res.Out)
}

const (
	subscriptionAuthSweepEvery   = 60 * time.Second
	subscriptionAuthSweepTimeout = 10 * time.Second
)

type subAuthSweepFlight struct {
	done chan struct{}
}

// subAuthSweepTracker runs lightweight 60-second throttled singleflight logout
// checks per (owner, host) on Subscriptions page views.
type subAuthSweepTracker struct {
	mu      sync.Mutex
	last    map[string]time.Time
	flight  map[string]*subAuthSweepFlight
	doneGen atomic.Uint64
}

func (t *subAuthSweepTracker) isInFlight(key string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, ok := t.flight[key]
	return ok
}

func (t *subAuthSweepTracker) startAsync(key string, now time.Time, run func(context.Context)) bool {
	t.mu.Lock()
	if _, ok := t.flight[key]; ok {
		t.mu.Unlock()
		return true
	}
	if last, ok := t.last[key]; ok && now.Sub(last) < subscriptionAuthSweepEvery {
		t.mu.Unlock()
		return false
	}
	if t.last == nil {
		t.last = map[string]time.Time{}
	}
	if len(t.last) > 256 {
		for k, ts := range t.last {
			if now.Sub(ts) >= subscriptionAuthSweepEvery {
				delete(t.last, k)
			}
		}
	}
	t.last[key] = now
	if t.flight == nil {
		t.flight = map[string]*subAuthSweepFlight{}
	}
	fl := &subAuthSweepFlight{done: make(chan struct{})}
	t.flight[key] = fl
	t.mu.Unlock()
	go func() {
		fctx, cancel := context.WithTimeout(context.Background(), subscriptionAuthSweepTimeout)
		run(fctx)
		cancel()
		t.mu.Lock()
		t.doneGen.Add(1)
		delete(t.flight, key)
		close(fl.done)
		t.mu.Unlock()
	}()
	return true
}

func (t *subAuthSweepTracker) drain(key string) {
	t.mu.Lock()
	fl := t.flight[key]
	t.mu.Unlock()
	if fl != nil {
		<-fl.done
	}
}

// hostThrottle deduplicates passive host probes and SQLite host-seen writes.
type hostThrottle struct {
	mu   sync.Mutex
	last map[string]time.Time
}

func (h *hostThrottle) allow(key string, ttl time.Duration, now time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if t, ok := h.last[key]; ok && now.Sub(t) < ttl {
		return false
	}
	if h.last == nil {
		h.last = map[string]time.Time{}
	}
	if len(h.last) > 256 {
		for k, t := range h.last {
			if now.Sub(t) >= ttl {
				delete(h.last, k)
			}
		}
	}
	h.last[key] = now
	return true
}

type subRefreshErrorEntry struct {
	code string
	at   int64
}

// subRefreshErrorStore keeps the latest background refresh error code per
// (owner, provider, account_key) so failures surface in item status without
// popping error banners or toasts.
type subRefreshErrorStore struct {
	mu      sync.Mutex
	entries map[string]subRefreshErrorEntry
}

func subRefreshErrorKey(ownerID int64, provider, accountKey string) string {
	return fmt.Sprintf("%d\x00%s\x00%s", ownerID, provider, accountKey)
}

func (e *subRefreshErrorStore) set(ownerID int64, provider, accountKey, code string, at int64) {
	if ownerID <= 0 || provider == "" || accountKey == "" || code == "" {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.entries == nil {
		e.entries = map[string]subRefreshErrorEntry{}
	}
	if len(e.entries) > 256 {
		clear(e.entries)
	}
	e.entries[subRefreshErrorKey(ownerID, provider, accountKey)] = subRefreshErrorEntry{code: code, at: at}
}

func (e *subRefreshErrorStore) clear(ownerID int64, provider, accountKey string) {
	if ownerID <= 0 || provider == "" || accountKey == "" {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.entries, subRefreshErrorKey(ownerID, provider, accountKey))
}

func (e *subRefreshErrorStore) get(ownerID int64, provider, accountKey string, snapshotUpdatedAt int64) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	ent, ok := e.entries[subRefreshErrorKey(ownerID, provider, accountKey)]
	if !ok || ent.code == "" {
		return ""
	}
	if snapshotUpdatedAt > ent.at {
		return ""
	}
	return ent.code
}

type devinQuotaFlight struct {
	done   chan struct{}
	q      quotaInfo
	accKey string
	err    error
}

// devinQuotaTracker enforces the per-(owner, host) 5-minute rate limit and
// singleflight deduplication across passive (convo/herdr), Subscriptions-view
// background, and manual Devin local cache reads.
type devinQuotaTracker struct {
	mu      sync.Mutex
	last    map[string]time.Time
	flight  map[string]*devinQuotaFlight
	doneGen atomic.Uint64
}

func (d *devinQuotaTracker) lastRun(key string) time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.last[key]
}

func (d *devinQuotaTracker) isInFlight(key string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, ok := d.flight[key]
	return ok
}

func (d *devinQuotaTracker) nextAllowed(key string, now time.Time) time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	if t, ok := d.last[key]; ok && now.Sub(t) < devinQuotaPassive {
		return t.Add(devinQuotaPassive)
	}
	return time.Time{}
}

func (d *devinQuotaTracker) joinFlight(key string) *devinQuotaFlight {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.flight[key]
}

func (d *devinQuotaTracker) startLocked(key string, now time.Time, fetch func(context.Context) (quotaInfo, string, error)) *devinQuotaFlight {
	if d.last == nil {
		d.last = map[string]time.Time{}
	}
	if len(d.last) > 256 {
		for k, t := range d.last {
			if now.Sub(t) >= devinQuotaPassive {
				delete(d.last, k)
			}
		}
	}
	d.last[key] = now
	if d.flight == nil {
		d.flight = map[string]*devinQuotaFlight{}
	}
	fl := &devinQuotaFlight{done: make(chan struct{})}
	d.flight[key] = fl
	go func() {
		fctx, cancel := context.WithTimeout(context.Background(), devinQuotaTimeout)
		q, accKey, err := fetch(fctx)
		cancel()
		d.mu.Lock()
		fl.q, fl.accKey, fl.err = q, accKey, err
		d.doneGen.Add(1)
		delete(d.flight, key)
		close(fl.done)
		d.mu.Unlock()
	}()
	return fl
}

// startAsync starts a non-blocking singleflight Devin cache read if no read is
// in flight and the 5-minute per-host interval allows. Returns true when a read
// for key is in flight (newly started or already running).
func (d *devinQuotaTracker) startAsync(key string, now time.Time, fetch func(context.Context) (quotaInfo, string, error)) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, ok := d.flight[key]; ok {
		return true
	}
	if t, ok := d.last[key]; ok && now.Sub(t) < devinQuotaPassive {
		return false
	}
	d.startLocked(key, now, fetch)
	return true
}

// runSync executes or joins a singleflight Devin cache read, enforcing the
// 5-minute per-host rate limit.
func (d *devinQuotaTracker) runSync(
	ctx context.Context,
	key string,
	now time.Time,
	fetch func(context.Context) (quotaInfo, string, error),
) (quotaInfo, string, bool, time.Time, error) {
	d.mu.Lock()
	if fl, ok := d.flight[key]; ok {
		d.mu.Unlock()
		select {
		case <-fl.done:
			return fl.q, fl.accKey, false, time.Time{}, fl.err
		case <-ctx.Done():
			return quotaInfo{}, "", false, time.Time{}, ctx.Err()
		}
	}
	if t, ok := d.last[key]; ok && now.Sub(t) < devinQuotaPassive {
		nextAt := t.Add(devinQuotaPassive)
		d.mu.Unlock()
		return quotaInfo{}, "", true, nextAt, nil
	}
	fl := d.startLocked(key, now, fetch)
	d.mu.Unlock()
	select {
	case <-fl.done:
		return fl.q, fl.accKey, false, time.Time{}, fl.err
	case <-ctx.Done():
		return quotaInfo{}, "", false, time.Time{}, ctx.Err()
	}
}

type openCodeRefreshFlight struct {
	done        chan struct{}
	expectedKey string
	resolvedKey string
	err         error
}

// openCodeRefreshTracker singleflights OpenCode quota refreshes per
// (owner, host) across manual Refresh clicks and Subscriptions page views.
type openCodeRefreshTracker struct {
	mu      sync.Mutex
	flight  map[string]*openCodeRefreshFlight
	doneGen atomic.Uint64
}

func (o *openCodeRefreshTracker) inFlightAccount(hostKey string) (string, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if fl, ok := o.flight[hostKey]; ok {
		return fl.expectedKey, true
	}
	return "", false
}

// claimAndStart atomically checks for an existing flight, runs claim to acquire
// SQLite cooldowns, and registers a new flight under o.mu so no concurrent
// reader (such as GET /api/subscriptions) can observe a claimed cooldown before
// the flight is visible. When joinAny is true, any active flight on hostKey is
// returned without running claim; when joinAny is false, only a flight for
// expectedKey short-circuits claim.
func (o *openCodeRefreshTracker) claimAndStart(
	hostKey, expectedKey string,
	joinAny bool,
	claim func() (bool, error),
	run func(context.Context) (string, error),
) (fl *openCodeRefreshFlight, started bool, err error) {
	o.mu.Lock()
	if cur, ok := o.flight[hostKey]; ok && (joinAny || cur.expectedKey == expectedKey) {
		o.mu.Unlock()
		return cur, false, nil
	}
	allowed, err := claim()
	if err != nil || !allowed {
		o.mu.Unlock()
		return nil, false, err
	}
	if cur, ok := o.flight[hostKey]; ok {
		o.mu.Unlock()
		return cur, false, nil
	}
	if o.flight == nil {
		o.flight = map[string]*openCodeRefreshFlight{}
	}
	fl = &openCodeRefreshFlight{done: make(chan struct{}), expectedKey: expectedKey}
	o.flight[hostKey] = fl
	o.mu.Unlock()
	go func() {
		fctx, cancel := context.WithTimeout(context.Background(), subscriptionManualTimeout)
		resolved, runErr := run(fctx)
		cancel()
		o.mu.Lock()
		fl.resolvedKey, fl.err = resolved, runErr
		o.doneGen.Add(1)
		delete(o.flight, hostKey)
		close(fl.done)
		o.mu.Unlock()
	}()
	return fl, true, nil
}

// readDevinQuotaCache performs the single read-only SSH probe of Devin CLI's
// local user_status.*.bin cache file. Never invokes any provider API, reads
// credentials, or executes the devin binary.
func (s *Server) readDevinQuotaCache(ctx context.Context, sess *term.Session) (quotaInfo, string, error) {
	if sess == nil || sess.State() != term.StateRunning {
		return quotaInfo{}, "", errors.New("session not running")
	}
	res, err := sshx.Exec(ctx, sess.Client(), devinQuotaReadCommand(), devinQuotaReadMax, sshx.ExecOptions{})
	if err != nil {
		return quotaInfo{}, "", err
	}
	q, accKey, ok := quotaOfDevinStatus(res.Out, s.subscriptionNow())
	if !ok {
		return quotaInfo{}, "", errors.New("devin cache parse failed")
	}
	if !q.Known {
		return quotaInfo{}, "", nil
	}
	if accKey == "" {
		accKey = fmt.Sprintf("host:%d", sess.HostID)
	}
	return q, accKey, nil
}

// readDevinQuotaPassive reads Devin CLI's local user_status.*.bin cache on the
// host in the background (at most once per devinQuotaPassive per owner/host)
// and persists the non-secret quota snapshot in SQLite. Never invokes any
// provider API or reads credentials.
func (s *Server) readDevinQuotaPassive(sess *term.Session) {
	if s.store == nil || sess == nil || sess.State() != term.StateRunning || sess.OwnerID <= 0 || sess.HostID <= 0 {
		return
	}
	key := fmt.Sprintf("%d\x00%d", sess.OwnerID, sess.HostID)
	s.devinQuota.startAsync(key, s.subscriptionNow(), func(ctx context.Context) (quotaInfo, string, error) {
		q, accKey, err := s.readDevinQuotaCache(ctx, sess)
		if err == nil && q.Known {
			s.recordSubscriptionSnapshot(sess.OwnerID, "devin", accKey, "", sess.HostID, sess.HostName, q)
			s.subRefreshErrors.clear(sess.OwnerID, "devin", accKey)
		}
		return q, accKey, err
	})
}

// recordOpenCodeHostSeen passively records that an OpenCode agent is present on
// sess's host so the Subscriptions page can offer a Refresh card without
// running any OpenCode CLI or provider calls in the background.
func (s *Server) recordOpenCodeHostSeen(sess *term.Session) {
	if s.store == nil || sess == nil || sess.OwnerID <= 0 || sess.HostID <= 0 {
		return
	}
	key := fmt.Sprintf("%d\x00%d", sess.OwnerID, sess.HostID)
	if !s.opencodeHostSeen.allow(key, opencodeHostSeenTTL, s.subscriptionNow()) {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = s.store.EnsureSubscriptionHost(ctx, sess.OwnerID, "opencode", fmt.Sprintf("host:%d", sess.HostID), sess.HostID, sess.HostName)
	}()
}

// fetchOpenCodeQuota executes OpenCode's own CLI command against an already
// running OpenCode service and persists the parsed Go usage snapshot under the
// hashed workspace key ("ws:<16 hex>"). Returns the resolved workspace account
// key on success.
func (s *Server) fetchOpenCodeQuota(ctx context.Context, sess *term.Session, expectedAccountKey string) (string, error) {
	if sess == nil || sess.State() != term.StateRunning {
		return "", errors.New("session not running")
	}
	res, err := sshx.Exec(ctx, sess.Client(), opencodeQuotaCommand(), opencodeQuotaMax, sshx.ExecOptions{})
	if err != nil {
		var exitErr *sshx.ExitError
		if errors.As(err, &exitErr) {
			switch exitErr.Status {
			case opencodeNotRunningExitCode:
				return "", errOpenCodeNotRunning
			case opencodeUnsupportedExitCode:
				return "", errOpenCodeUnsupported
			}
		}
		return "", err
	}
	usageOut, integrationOut := splitOpenCodeQuotaOutput(res.Out)
	if isOpenCodeUsageDataNull(usageOut) {
		if isOpenCodeIntegrationSignedOut(integrationOut) {
			if s.store != nil {
				pctx, pcancel := context.WithTimeout(context.Background(), 3*time.Second)
				_, _ = s.store.PruneSubscriptionHost(pctx, sess.OwnerID, "opencode", sess.HostID)
				pcancel()
			}
			return "", errSubscriptionSignedOut
		}
		// Either a saved OAuth connection still exists (user temporarily switched active
		// connection to an API key / env / external credential without orgID) or older
		// OpenCode CLI did not return integration metadata: never prune existing ws:* rows.
		if strings.HasPrefix(expectedAccountKey, "host:") {
			if s.store != nil {
				pctx, pcancel := context.WithTimeout(context.Background(), 3*time.Second)
				_ = s.store.DeleteSubscriptionSnapshot(pctx, sess.OwnerID, "opencode", expectedAccountKey)
				pcancel()
			}
			return "", errSubscriptionSignedOut
		}
		return "", errSubscriptionAccountChanged
	}
	q, wsKey, ok := quotaOfOpenCodeUsage(usageOut, s.subscriptionNow())
	if !ok || !q.Known || wsKey == "" {
		return "", errors.New("opencode go usage unavailable")
	}
	// Label the card by the host name the gateway already knows; never store workspace.name.
	label := strings.TrimSpace(sess.HostName)
	cooldownSec := int64(subscriptionRefreshCooldown / time.Second)

	if strings.HasPrefix(expectedAccountKey, "host:") {
		// Promote the unfetched host placeholder to the real workspace key while
		// preserving any hide/unhide state applied to the placeholder during refresh.
		s.recordSubscriptionSnapshot(sess.OwnerID, "opencode", wsKey, label, sess.HostID, sess.HostName, q)
		if s.store != nil {
			rctx, rcancel := context.WithTimeout(context.Background(), 3*time.Second)
			_, _, _, _ = s.store.TryClaimSubscriptionRefresh(rctx, sess.OwnerID, "opencode", wsKey, cooldownSec)
			_ = s.store.PromoteSubscriptionPlaceholder(rctx, sess.OwnerID, "opencode", expectedAccountKey, wsKey)
			rcancel()
		}
		return wsKey, nil
	}
	if wsKey != expectedAccountKey {
		// Host switched to a different workspace: never overwrite expectedAccountKey.
		// Record the active workspace under its own key and report account_changed.
		s.recordSubscriptionSnapshot(sess.OwnerID, "opencode", wsKey, label, sess.HostID, sess.HostName, q)
		if s.store != nil {
			rctx, rcancel := context.WithTimeout(context.Background(), 3*time.Second)
			_, _, _, _ = s.store.TryClaimSubscriptionRefresh(rctx, sess.OwnerID, "opencode", wsKey, cooldownSec)
			rcancel()
		}
		return "", errSubscriptionAccountChanged
	}
	s.recordSubscriptionSnapshot(sess.OwnerID, "opencode", wsKey, label, sess.HostID, sess.HostName, q)
	return wsKey, nil
}
