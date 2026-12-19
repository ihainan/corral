package web

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ihainan/corral/internal/convo"
)

const (
	// countdownEntryTTL is how long the gateway remembers a countdown screen's
	// masked digest and read time before falling back to strict reply:<digest>.
	countdownEntryTTL = 10 * time.Minute
	// maxCountdownEntries bounds gateway memory for remembered countdown screens.
	maxCountdownEntries = 512
	// countdownMarginSecs accounts for pre-read, SSH/network RTT, host
	// pane-lock wait (up to 10s), and host execution latency when computing
	// the minimum allowed seconds.
	countdownMarginSecs = 30
	// countdownUpperSlackSecs accounts for minor clock/rounding skew when
	// tightening the maximum allowed seconds as time elapses.
	countdownUpperSlackSecs = 2
)

// countdownAwk is convo.MaskSteadyCountdown as a POSIX awk program (bytes:
// LC_ALL=C; works on awk, mawk, gawk, nawk, busybox awk; no single quotes).
// Reads steadyScreen output on stdin. If exactly one complete Claude Code
// auto-deny/auto-block countdown sentence is present, prints the parsed
// countdown seconds on line 1 followed by the masked screen lines; otherwise
// prints -1.
const countdownAwk = `function parse_cd(t,  np, tp, k, s, rem, tok, u, num, mul) {
  if (t ~ /^about/) {
    np = split(t, tp, "[ \t\r\n]+")
    if (np != 3 || length(tp[2]) > 6) return -1
    if (substr(tp[3], 1, 6) == "minute") s = (tp[2] + 0) * 60
    else if (substr(tp[3], 1, 6) == "second") s = tp[2] + 0
    else return -1
    if (s < 0 || s > 86400) return -1
    return s
  }
  if (index(t, ":") > 0) {
    np = split(t, tp, ":")
    s = 0
    for (k = 1; k <= np; k++) {
      if (length(tp[k]) == 0 || length(tp[k]) > 6) return -1
      s = s * 60 + (tp[k] + 0)
      if (s > 86400) return -1
    }
    return s
  }
  s = 0; rem = t
  while (match(rem, /[0-9]+[ \t]*[hms]/)) {
    tok = substr(rem, RSTART, RLENGTH)
    u = substr(tok, length(tok), 1)
    num = substr(tok, 1, length(tok) - 1)
    gsub(/[ \t]+/, "", num)
    if (length(num) == 0 || length(num) > 6) return -1
    mul = (u == "h" ? 3600 : (u == "m" ? 60 : 1))
    s += (num + 0) * mul
    if (s > 86400) return -1
    rem = substr(rem, RSTART + RLENGTH)
  }
  return s
}
BEGIN {
  W = "([ \t]+|[ \t]*\r?\n[ \t]*)"
  W0 = "([ \t]*|[ \t]*\r?\n[ \t]*)"
  T = "([0-9]+(:[0-9][0-9])+|[0-9]+[ \t]*[hms](" W0 "[0-9]+[ \t]*[hms])*|about" W "[0-9]+" W "(minute|second)s?)"
  PRE = "^[ \t]*(\342\232\240[ \t]*)?Claude" W "Code" W "will" W "automatically" W "(deny|block)" W "this" W "request" W "in" W
  SENT = PRE T "," W "to" W "avoid" W "(blocking" W "progress" W "on|holding" W "up)" W "an" W "unattended" W "session\\.?[ \t]*\r?\n"
  VBLOCK = "automatically" W "block"
  RHOLD = "avoid" W "holding"
}
{ L[NR] = $0 }
END {
  if (NR == 0) { print -1; exit }
  hits = 0; hitStart = 0; hitEnd = 0; hitSecs = -1; hitRep = ""
  for (i = 1; i <= NR; i++) {
    if (L[i] !~ /^[ \t]*(\342\232\240[ \t]*)?Claude([ \t\r]|$)/) continue
    lim = i + 15
    if (lim > NR) lim = NR
    chunk = ""
    for (j = i; j <= lim; j++) chunk = chunk L[j] "\n"
    if (!match(chunk, SENT) || RSTART != 1) continue
    matched = substr(chunk, 1, RLENGTH)
    if (!match(matched, PRE)) continue
    after = substr(matched, RLENGTH + 1)
    cpos = index(after, ",")
    if (cpos <= 1) continue
    tstr = substr(after, 1, cpos - 1)
    secs = parse_cd(tstr)
    if (secs < 0) continue
    tmp = matched
    span = gsub(/\n/, "\n", tmp)
    end = i + span - 1
    hits++
    if (hits > 1) { print -1; exit }
    match(L[i], /^[ \t]*/)
    lead = substr(L[i], 1, RLENGTH)
    hasWarn = (index(matched, "\342\232\240") > 0)
    verb = (matched ~ VBLOCK ? "block" : "deny")
    reason = (matched ~ RHOLD ? "holding up" : "blocking progress on")
    hasDot = (matched ~ /session\.[ \t]*\r?\n$/)
    hitStart = i; hitEnd = end; hitSecs = secs
    hitRep = lead (hasWarn ? "\342\232\240 " : "") "Claude Code will automatically " verb " this request in <CD>, to avoid " reason " an unattended session" (hasDot ? "." : "")
    i = end
  }
  if (hits != 1) { print -1; exit }
  k = hitEnd + 1
  bl = 0
  while (k <= NR && bl < 2 && L[k] ~ /^[ \t]*\r?$/) { k++; bl++ }
  if (k <= NR && L[k] ~ /^[ \t]*Do you want to /) {
    if (L[k] ~ /\?[ \t]*\r?$/) {
      k++
      if (k <= NR && L[k] ~ /^[ \t]*\r?$/) k++
    } else if (k + 1 <= NR && L[k+1] !~ /^[ \t]*\r?$/ && L[k+1] !~ /^[ \t]*(\342\235\257[ \t]*)?1\.[ \t]/ && L[k+1] ~ /\?[ \t]*\r?$/) {
      k += 2
      if (k <= NR && L[k] ~ /^[ \t]*\r?$/) k++
    }
  }
  if (k > NR || L[k] !~ /^[ \t]*(\342\235\257[ \t]*)?1\.[ \t]/) { print -1; exit }
  hasCur = 0
  for (j = k; j <= NR; j++) {
    if (j > k && L[j] ~ /^[ \t]*(\342\235\257[ \t]*)?1\.[ \t]/) { print -1; exit }
    if (L[j] ~ /^[ \t]*\342\235\257[ \t]*[1-9][0-9]?\.[ \t]/) hasCur = 1
  }
  if (!hasCur) { print -1; exit }
  print hitSecs
  for (i = 1; i <= NR; i++) {
    if (i == hitStart) {
      print hitRep
      i = hitEnd
      continue
    }
    print L[i]
  }
}`

const countdownPipe = `LC_ALL=C awk '` + countdownAwk + `'`

type screenCountdownEntry struct {
	info convo.CountdownInfo
	at   time.Time
}

type screenRawEntry struct {
	text string
	at   time.Time
}

// screenCountdowns remembers countdown metadata and raw clicked screens keyed
// by the original screen digest so replies can use a host-checked
// replycd:<masked>:<min>:<max> gate and anchor clicked-screen verification even
// if per-agent caches were evicted. Bounded by maxCountdownEntries and
// countdownEntryTTL.
type screenCountdowns struct {
	mu  sync.Mutex
	m   map[string]screenCountdownEntry
	raw map[string]screenRawEntry
}

func (c *screenCountdowns) remember(digest string, raw []byte) {
	c.rememberAt(digest, raw, time.Now())
}

func (c *screenCountdowns) rememberAt(digest string, raw []byte, now time.Time) {
	if c != nil && digest != "" && len(raw) > 0 {
		c.rememberRawAt(digest, string(raw), now)
	}
	c.rememberNormalizedAt(digest, steadyScreen(raw), now)
}

func (c *screenCountdowns) rememberRawAt(digest, text string, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.raw == nil {
		c.raw = make(map[string]screenRawEntry)
	}
	for k, e := range c.raw {
		if now.Sub(e.at) > countdownEntryTTL {
			delete(c.raw, k)
		}
	}
	c.raw[digest] = screenRawEntry{text: text, at: now}
	for len(c.raw) > maxCountdownEntries {
		var oldestKey string
		var oldestAt time.Time
		first := true
		for k, e := range c.raw {
			if first || e.at.Before(oldestAt) {
				oldestKey = k
				oldestAt = e.at
				first = false
			}
		}
		if oldestKey != "" {
			delete(c.raw, oldestKey)
		} else {
			break
		}
	}
}

func (c *screenCountdowns) screenForDigest(digest string) (string, bool) {
	if c == nil || digest == "" {
		return "", false
	}
	now := time.Now()
	c.mu.Lock()
	e, found := c.raw[digest]
	if found && now.Sub(e.at) > countdownEntryTTL {
		delete(c.raw, digest)
		found = false
	}
	c.mu.Unlock()
	if !found || e.text == "" {
		return "", false
	}
	return e.text, true
}

func (c *screenCountdowns) rememberNormalized(digest string, normalized []byte) {
	c.rememberNormalizedAt(digest, normalized, time.Now())
}

func (c *screenCountdowns) rememberNormalizedAt(digest string, normalized []byte, now time.Time) {
	if c == nil || digest == "" {
		return
	}
	info, ok := convo.SteadyCountdownInfo(normalized)
	if !ok {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = make(map[string]screenCountdownEntry)
	}
	for k, e := range c.m {
		if now.Sub(e.at) > countdownEntryTTL {
			delete(c.m, k)
		}
	}
	if _, exists := c.m[digest]; exists {
		return
	}
	c.m[digest] = screenCountdownEntry{info: info, at: now}
	for len(c.m) > maxCountdownEntries {
		var oldestKey string
		var oldestAt time.Time
		first := true
		for k, e := range c.m {
			if first || e.at.Before(oldestAt) {
				oldestKey = k
				oldestAt = e.at
				first = false
			}
		}
		if oldestKey != "" {
			delete(c.m, oldestKey)
		} else {
			break
		}
	}
}

func (c *screenCountdowns) bounds(digest string, now time.Time) (masked string, minSecs, maxSecs int, ok bool) {
	if c == nil || digest == "" {
		return "", 0, 0, false
	}
	c.mu.Lock()
	e, found := c.m[digest]
	if found && now.Sub(e.at) > countdownEntryTTL {
		delete(c.m, digest)
		found = false
	}
	c.mu.Unlock()
	if !found {
		return "", 0, 0, false
	}
	elapsed := int(math.Ceil(now.Sub(e.at).Seconds()))
	if elapsed < 0 {
		elapsed = 0
	}
	// Tighten maxSecs as time elapses so an expired prompt redrawn with the
	// same screen (e.g. initial 2:00, new 1:59 after 125s) cannot match.
	// When maxSecs < 0 or maxSecs < minSecs, the original prompt has expired;
	// fall back to strict reply:<digest> matching.
	maxSecs = min(e.info.Secs, e.info.Secs-elapsed+e.info.Step+countdownUpperSlackSecs)
	minSecs = max(0, e.info.Secs-elapsed-e.info.Step-countdownMarginSecs)
	if maxSecs < 0 || maxSecs < minSecs {
		return "", 0, 0, false
	}
	return e.info.MaskedDigest, minSecs, maxSecs, true
}

// gateWithPrefix returns a <prefix>:<masked>:<min>:<max> gate for digest if it
// was remembered with a unique countdown sentence and has not expired.
func (c *screenCountdowns) gateWithPrefix(prefix, digest string, now time.Time) (string, bool) {
	masked, minSecs, maxSecs, ok := c.bounds(digest, now)
	if !ok {
		return "", false
	}
	return fmt.Sprintf("%s:%s:%d:%d", prefix, masked, minSecs, maxSecs), true
}

// gate returns a replycd:<masked>:<min>:<max> gate for digest if it was
// remembered with a unique countdown sentence and has not expired.
func (c *screenCountdowns) gate(digest string, now time.Time) (string, bool) {
	return c.gateWithPrefix("replycd", digest, now)
}

// matchesNormalized reports whether curNormalized is the same countdown prompt
// remembered under wantDigest with its countdown still within [minSecs, maxSecs].
func (c *screenCountdowns) matchesNormalized(wantDigest string, curNormalized []byte, now time.Time) bool {
	masked, minSecs, maxSecs, ok := c.bounds(wantDigest, now)
	if !ok {
		return false
	}
	cur, ok := convo.SteadyCountdownInfo(curNormalized)
	if !ok {
		return false
	}
	return cur.MaskedDigest == masked && cur.Secs >= minSecs && cur.Secs <= maxSecs
}

// matches reports whether curRaw is the same countdown prompt remembered under
// wantDigest with its countdown still within [minSecs, maxSecs].
func (c *screenCountdowns) matches(wantDigest string, curRaw []byte, now time.Time) bool {
	return c.matchesNormalized(wantDigest, steadyScreen(curRaw), now)
}

// countdownGateFromRaw builds a fresh replycd:<masked>:<min>:<max> gate from
// a just-read screen (used between nav keys and Enter in multi-step replies).
func countdownGateFromRaw(raw []byte) (string, bool) {
	info, ok := convo.SteadyCountdownInfo(steadyScreen(raw))
	if !ok {
		return "", false
	}
	minSecs := info.Secs - (info.Step + countdownMarginSecs)
	if minSecs < 0 {
		minSecs = 0
	}
	return fmt.Sprintf("replycd:%s:%d:%d", info.MaskedDigest, minSecs, info.Secs), true
}

// parseReplyCDGate splits "replycd:<masked>:<min>:<max>[:<hexTarget>]" into
// its verified components.
func parseReplyCDGate(gate string) (masked string, minSecs, maxSecs int, hexTarget string, ok bool) {
	if !strings.HasPrefix(gate, "replycd:") {
		return "", 0, 0, "", false
	}
	parts := strings.Split(strings.TrimPrefix(gate, "replycd:"), ":")
	if len(parts) != 3 && len(parts) != 4 {
		return "", 0, 0, "", false
	}
	if !hexDigest.MatchString(parts[0]) {
		return "", 0, 0, "", false
	}
	mn, err1 := strconv.Atoi(parts[1])
	mx, err2 := strconv.Atoi(parts[2])
	if err1 != nil || err2 != nil || mn < 0 || mx < mn {
		return "", 0, 0, "", false
	}
	if len(parts) == 4 {
		hexTarget = parts[3]
	}
	return parts[0], mn, mx, hexTarget, true
}
