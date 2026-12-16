package web

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/term"
)

// Switching a Devin CLI session's model and reasoning effort from the agents
// page, through Devin's own /model picker, for this session only.
//
// Model list sources (never runs `devin models list` or touches network):
//   1. CLI local cache: $HOME/.cache/devin/cli/model_configs_v7.*.bin
//      (JSON wrapper + base64 protobuf, read strictly with O_NOFOLLOW/uid checks)
//   2. Live /model picker screen (opened when idle with empty input, closed with Esc)
//   3. Known models seen in sessions.db (read-only sqlite3 query)
//
// Current model & effort always come from sessions.db `sessions.model`.
//
// Switching uses Alt+Enter (`alt+↵ this session only` in Devin's picker footer)
// so the user's global default model is never modified. Every keypress verifies
// PID + start time + session lock on the host AND the exact screen digest;
// any unexpected screen aborts with Esc. Success is confirmed only when
// sessions.db `sessions.model` updates to the target value before timeout.

const (
	devinModelCacheTTL    = 6 * time.Hour
	devinModelDBCacheTTL  = 2 * time.Minute
	devinModelCacheOutMax = 512 << 10
	maxDevinPickerMove    = 20
	maxDevinEffortSteps   = 6
	maxDevinCleanupSteps  = 4
)

var (
	devinSettleTries   = 5
	devinSettleGap     = 300 * time.Millisecond
	devinVerifyTimeout = 5 * time.Second
	devinVerifyPollGap = 250 * time.Millisecond

	errDevinVerifyTimeout    = errors.New("timed out waiting for Devin's session model to update")
	errDevinCheckTerminal    = errors.New("could not confirm Devin's terminal returned to an idle state; please check the terminal")
	errDevinConfirmUncertain = errors.New("not sure whether Devin switched models; please check the terminal")
)

var devinEffortCanonOrder = map[string]int{
	"none":    0,
	"minimal": 1,
	"low":     2,
	"medium":  3,
	"high":    4,
	"xhigh":   5,
	"max":     6,
}

type devinModelVariant struct {
	Slug   string   `json:"slug"`
	Alts   []string `json:"alts,omitempty"`
	Effort string   `json:"effort,omitempty"`
}

type devinModelGroup struct {
	Name        string              `json:"name"`
	BaseSlug    string              `json:"base_slug"`
	DefaultSlug string              `json:"default_slug"`
	Recommended bool                `json:"recommended,omitempty"`
	Variants    []devinModelVariant `json:"variants"`
}

type devinModelCatalog struct {
	Groups []devinModelGroup `json:"groups"`
	Source string            `json:"source"` // "cache", "picker", or "db"
}

// devinModelsCacheScript passively reads the newest regular non-symlink
// model_configs_v7.*.bin cache written by Devin CLI strictly under
// $HOME/.cache/devin/cli. Uses dir_fd + O_DIRECTORY|O_NOFOLLOW + st_uid == getuid()
// + st_nlink == 1 + size <= 8 MiB, identical to devinQuotaReadScript.
// Only non-secret model group metadata leaves the host.
const devinModelsCacheScript = `import base64, json, os, stat, struct, sys

CAP = 8 * 1024 * 1024
O_NOFOLLOW = getattr(os, "O_NOFOLLOW", 0)
O_DIRECTORY = getattr(os, "O_DIRECTORY", 0)
O_NONBLOCK = getattr(os, "O_NONBLOCK", 0)
UID = os.getuid()

def fail():
    print("{}")
    sys.exit(0)

home = os.environ.get("HOME", "")
if not home or not os.path.isabs(home):
    fail()

try:
    dfd = os.open(home, os.O_RDONLY | O_DIRECTORY | O_NOFOLLOW)
except OSError:
    fail()

try:
    st = os.fstat(dfd)
    if not stat.S_ISDIR(st.st_mode) or st.st_uid != UID:
        os.close(dfd)
        fail()
    for comp in (".cache", "devin", "cli"):
        try:
            nfd = os.open(comp, os.O_RDONLY | O_DIRECTORY | O_NOFOLLOW, dir_fd=dfd)
        except OSError:
            os.close(dfd)
            fail()
        os.close(dfd)
        dfd = nfd
        st = os.fstat(dfd)
        if not stat.S_ISDIR(st.st_mode) or st.st_uid != UID:
            os.close(dfd)
            fail()
except Exception:
    try:
        os.close(dfd)
    except OSError:
        pass
    fail()

best_mtime = None
best_fd = -1
try:
    try:
        names = os.listdir(dfd)
    except OSError:
        names = []
    for name in names:
        if not (name == "model_configs_v7.bin" or (name.startswith("model_configs_v7.") and name.endswith(".bin"))):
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
    fail()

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
    fail()

try:
    wrapper = json.loads(b"".join(chunks).decode("utf-8"))
    if not isinstance(wrapper, dict):
        fail()
    payload_b64 = wrapper.get("payload")
    if not isinstance(payload_b64, str) or not payload_b64:
        fail()
    buf = base64.b64decode(payload_b64, validate=True)
except Exception:
    fail()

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
        if field == 0:
            return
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
            yield field, 0, val
        elif wire == 1:
            if pos + 8 > n:
                return
            pos += 8
            yield field, 1, None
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

def safe_str(b):
    try:
        return b.decode("utf-8")
    except Exception:
        return ""

def norm_effort(s):
    low = s.strip().lower()
    if low in ("no thinking", "none"):
        return "none"
    if low in ("minimal", "low", "medium", "high", "xhigh", "max"):
        return low
    if low in ("extra high", "extra-high"):
        return "xhigh"
    return ""

def parse_attr(b):
    ak = ""
    av = {}
    for f, w, v in iter_pb(b):
        if f == 1 and w == 2:
            ak = safe_str(v)
        elif f == 2 and w == 2:
            for vf, vw, vv in iter_pb(v):
                if vw == 2:
                    av[vf] = safe_str(vv)
                elif vw == 0:
                    av[vf] = int(vv)
    return ak, av

groups = {}
order = []
for f, w, v in iter_pb(buf):
    if f != 1 or w != 2:
        continue
    label = ""
    slug = ""
    gname = ""
    f11 = 0
    f31 = 0
    gdef = 0
    attrs = {}
    for ef, ew, ev in iter_pb(v):
        if ef == 1 and ew == 2:
            label = safe_str(ev)[:120]
        elif ef == 11 and ew == 0:
            f11 = int(ev)
        elif ef == 22 and ew == 2:
            slug = safe_str(ev)[:120]
        elif ef == 31 and ew == 0:
            f31 = int(ev)
        elif ef == 30 and ew == 2:
            for gf, gw, gv in iter_pb(ev):
                if gf == 1 and gw == 2:
                    gname = safe_str(gv)[:120]
                elif gf == 3 and gw == 0:
                    gdef = int(gv)
                elif gf == 2 and gw == 2:
                    ak, av = parse_attr(gv)
                    if ak:
                        attrs[ak] = av
    if not slug:
        continue
    key = gname or label
    if not key:
        continue
    if key not in groups:
        groups[key] = []
        order.append(key)
    groups[key].append({
        "label": label,
        "slug": slug,
        "f11": f11,
        "f31": f31,
        "gdef": gdef,
        "gname": gname,
        "attrs": attrs,
    })

def non_effort_sig(attrs):
    sig = []
    for k, v in sorted(attrs.items()):
        if k in ("Reasoning Effort", "Effort"):
            continue
        sig.append((k, v.get(1, 0), v.get(2, "")))
    return tuple(sig)

def base_slug_of(slug):
    s = slug.lower().strip()
    if "-sidekick-" in s:
        return "fusion"
    for suf in ("-xhigh", "-high", "-medium", "-low", "-max", "-minimal", "-none"):
        if s.endswith(suf) and len(s) > len(suf):
            return s[:-len(suf)]
    return s

out_groups = []
for g in order:
    items = groups[g]
    primary = next((x for x in items if x["f31"] == 1 or x["gdef"] == 1), None)
    if primary is None:
        primary = next((x for x in items if x["f11"] == 1 and not x["gname"]), None)
    if primary is None:
        continue
    psig = non_effort_sig(primary["attrs"])
    by_eff = {}
    for it in items:
        if non_effort_sig(it["attrs"]) != psig:
            continue
        ea = it["attrs"].get("Reasoning Effort") or it["attrs"].get("Effort")
        eff = norm_effort(ea.get(2, "")) if ea else ""
        eord = ea.get(1, 0) if ea else 0
        slug = it["slug"]
        if eff not in by_eff:
            by_eff[eff] = {"ord": eord, "effort": eff, "slug": slug, "alts": []}
        else:
            cur = by_eff[eff]
            # Prefer the slug that explicitly carries the -<effort> suffix as canonical.
            if eff and slug.lower().endswith("-" + eff) and not cur["slug"].lower().endswith("-" + eff):
                cur["alts"].append(cur["slug"])
                cur["slug"] = slug
            elif slug != cur["slug"] and slug not in cur["alts"]:
                cur["alts"].append(slug)
    variants = sorted(by_eff.values(), key=lambda x: x["ord"])
    if not variants:
        continue
    vlist = []
    for v in variants:
        item = {"slug": v["slug"]}
        if v["effort"]:
            item["effort"] = v["effort"]
        if v["alts"]:
            item["alts"] = v["alts"]
        vlist.append(item)
    out_groups.append({
        "name": g,
        "base_slug": base_slug_of(primary["slug"]),
        "default_slug": primary["slug"],
        "recommended": bool(primary["f11"] == 1),
        "variants": vlist,
    })

out = {"groups": out_groups}
if isinstance(wrapper.get("fetched_at_secs"), (int, float)):
    out["fetched_at"] = int(wrapper["fetched_at_secs"])
print(json.dumps(out, ensure_ascii=False, separators=(",", ":")))
`

func devinModelsCacheCommand() string {
	script := `cd / || exit 1
command -v python3 >/dev/null 2>&1 || { echo '{}'; exit 0; }
exec python3 -I -c ` + sshx.QuoteShell(devinModelsCacheScript) + ` </dev/null 2>/dev/null`
	return "sh -c " + sshx.QuoteShell(script)
}

const devinDBModelQueryScript = `import sqlite3, json, sys
from urllib.parse import quote
db, mode = sys.argv[1], sys.argv[2]
try:
    c = sqlite3.connect('file:' + quote(db) + '?mode=ro', uri=True, timeout=5, isolation_level=None)
    if mode == 'current':
        r = c.execute('select model from sessions where id = ?', (sys.argv[3],)).fetchone()
        m = r[0] if r and isinstance(r[0], str) else ''
        print(json.dumps({'model': m[:200]}, ensure_ascii=False, separators=(',', ':')))
    elif mode == 'known':
        rows = c.execute("select model from sessions where model != '' group by model order by max(last_activity_at) desc limit 64").fetchall()
        ms = [r[0][:200] for r in rows if r and isinstance(r[0], str) and r[0].strip()]
        print(json.dumps({'models': ms}, ensure_ascii=False, separators=(',', ':')))
    else:
        print('{}')
except sqlite3.Error:
    print('{}')
`

func devinDBModelCommand(db, mode string, args ...string) string {
	sh := `command -v python3 >/dev/null 2>&1 || { echo '{}'; exit 0; }
exec python3 -I -c ` + sshx.QuoteShell(devinDBModelQueryScript) + ` "$@"`
	cmd := "sh -c " + sshx.QuoteShell(sh) + " corral " + sshx.QuoteShell(db) + " " + sshx.QuoteShell(mode)
	for _, a := range args {
		cmd += " " + sshx.QuoteShell(a)
	}
	return cmd
}

const (
	devinModelMaxEntries  = 4096
	devinModelMaxPBFields = 250000
)

var (
	errDevinModelCacheEmpty   = errors.New("devin model cache empty")
	errDevinModelCacheInvalid = errors.New("devin model cache invalid")
	errDevinModelCacheTooMany = errors.New("devin model cache exceeds entry limit")
)

// parseDevinModelConfigsBin decodes Devin CLI's on-disk model_configs_v7.*.bin
// cache file (JSON wrapper with base64-encoded protobuf payload) in pure Go so
// it can be read directly over SFTP without invoking any remote command.
// Any truncation, malformed protobuf framing, cancellation, or entry limit
// violation fails the entire parse with an error rather than returning partial
// results.
func parseDevinModelConfigsBin(ctx context.Context, raw []byte) ([]devinModelGroup, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, errDevinModelCacheEmpty
	}
	if len(raw) > 8<<20 {
		return nil, errDevinModelCacheInvalid
	}
	var wrapper struct {
		Payload string `json:"payload"`
	}
	if err := json.Unmarshal(raw, &wrapper); err != nil {
		return nil, errDevinModelCacheInvalid
	}
	if wrapper.Payload == "" {
		return nil, errDevinModelCacheEmpty
	}
	buf, err := base64.StdEncoding.DecodeString(wrapper.Payload)
	if err != nil {
		return nil, errDevinModelCacheInvalid
	}
	if len(buf) == 0 {
		return nil, errDevinModelCacheEmpty
	}

	var ctxChecks int
	checkCtx := func() error {
		ctxChecks++
		if ctxChecks&0xff == 0 {
			return ctx.Err()
		}
		return nil
	}

	type pbField struct {
		field uint64
		wire  byte
		val   uint64
		bytes []byte
	}
	var totalFields int
	iterPB := func(b []byte) ([]pbField, error) {
		var out []pbField
		pos, n := 0, len(b)
		readVarint := func() (uint64, bool) {
			var v uint64
			var shift uint
			for pos < n {
				x := b[pos]
				pos++
				if shift == 63 && x > 1 {
					return 0, false
				}
				v |= uint64(x&0x7f) << shift
				if x&0x80 == 0 {
					return v, true
				}
				shift += 7
				if shift > 63 {
					return 0, false
				}
			}
			return 0, false
		}
		for pos < n {
			if err := checkCtx(); err != nil {
				return nil, err
			}
			totalFields++
			if totalFields > devinModelMaxPBFields {
				return nil, errDevinModelCacheTooMany
			}
			tag, ok := readVarint()
			if !ok {
				return nil, errDevinModelCacheInvalid
			}
			field := tag >> 3
			wire := byte(tag & 7)
			if field == 0 {
				return nil, errDevinModelCacheInvalid
			}
			switch wire {
			case 0:
				v, ok := readVarint()
				if !ok {
					return nil, errDevinModelCacheInvalid
				}
				out = append(out, pbField{field: field, wire: 0, val: v})
			case 1:
				if pos+8 > n {
					return nil, errDevinModelCacheInvalid
				}
				pos += 8
				out = append(out, pbField{field: field, wire: 1})
			case 2:
				ln, ok := readVarint()
				if !ok || ln > uint64(n-pos) {
					return nil, errDevinModelCacheInvalid
				}
				out = append(out, pbField{field: field, wire: 2, bytes: b[pos : pos+int(ln)]})
				pos += int(ln)
			case 5:
				if pos+4 > n {
					return nil, errDevinModelCacheInvalid
				}
				pos += 4
				out = append(out, pbField{field: field, wire: 5})
			default:
				return nil, errDevinModelCacheInvalid
			}
		}
		return out, nil
	}

	safeStr := func(b []byte, maxLen int) string {
		if !utf8.Valid(b) {
			return ""
		}
		s := string(b)
		if maxLen > 0 && len(s) > maxLen {
			r := []rune(s)
			if len(r) > maxLen {
				s = string(r[:maxLen])
			}
		}
		return s
	}

	normEffort := func(s string) string {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "no thinking", "none":
			return "none"
		case "minimal", "low", "medium", "high", "xhigh", "max":
			return strings.ToLower(strings.TrimSpace(s))
		case "extra high", "extra-high":
			return "xhigh"
		default:
			return ""
		}
	}

	type attrVal struct {
		ord  int64
		text string
	}
	parseAttr := func(b []byte) (string, attrVal, error) {
		var ak string
		var av attrVal
		fields, err := iterPB(b)
		if err != nil {
			return "", attrVal{}, err
		}
		for _, f := range fields {
			if f.field == 1 && f.wire == 2 {
				ak = safeStr(f.bytes, 120)
			} else if f.field == 2 && f.wire == 2 {
				vfields, err := iterPB(f.bytes)
				if err != nil {
					return "", attrVal{}, err
				}
				for _, vf := range vfields {
					if vf.field == 1 && vf.wire == 0 {
						av.ord = int64(vf.val)
					} else if vf.field == 2 && vf.wire == 2 {
						av.text = safeStr(vf.bytes, 120)
					}
				}
			}
		}
		return ak, av, nil
	}

	type rawEntry struct {
		label string
		slug  string
		gname string
		f11   uint64
		f31   uint64
		gdef  uint64
		attrs map[string]attrVal
	}

	topFields, err := iterPB(buf)
	if err != nil {
		return nil, err
	}
	groupsMap := map[string][]rawEntry{}
	var order []string
	entryCount := 0
	for _, f := range topFields {
		if err := checkCtx(); err != nil {
			return nil, err
		}
		if f.field != 1 || f.wire != 2 {
			continue
		}
		entryCount++
		if entryCount > devinModelMaxEntries {
			return nil, errDevinModelCacheTooMany
		}
		efields, err := iterPB(f.bytes)
		if err != nil {
			return nil, err
		}
		ent := rawEntry{attrs: map[string]attrVal{}}
		for _, ef := range efields {
			switch {
			case ef.field == 1 && ef.wire == 2:
				ent.label = safeStr(ef.bytes, 120)
			case ef.field == 11 && ef.wire == 0:
				ent.f11 = ef.val
			case ef.field == 22 && ef.wire == 2:
				ent.slug = safeStr(ef.bytes, 120)
			case ef.field == 31 && ef.wire == 0:
				ent.f31 = ef.val
			case ef.field == 30 && ef.wire == 2:
				gfields, err := iterPB(ef.bytes)
				if err != nil {
					return nil, err
				}
				for _, gf := range gfields {
					switch {
					case gf.field == 1 && gf.wire == 2:
						ent.gname = safeStr(gf.bytes, 120)
					case gf.field == 3 && gf.wire == 0:
						ent.gdef = gf.val
					case gf.field == 2 && gf.wire == 2:
						ak, av, err := parseAttr(gf.bytes)
						if err != nil {
							return nil, err
						}
						if ak != "" {
							ent.attrs[ak] = av
						}
					}
				}
			}
		}
		if ent.slug == "" {
			continue
		}
		key := ent.gname
		if key == "" {
			key = ent.label
		}
		if key == "" {
			continue
		}
		if _, exists := groupsMap[key]; !exists {
			order = append(order, key)
		}
		groupsMap[key] = append(groupsMap[key], ent)
	}

	nonEffortSig := func(attrs map[string]attrVal) string {
		if len(attrs) == 0 {
			return ""
		}
		keys := make([]string, 0, len(attrs))
		for k := range attrs {
			if k == "Reasoning Effort" || k == "Effort" {
				continue
			}
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var b strings.Builder
		for _, k := range keys {
			v := attrs[k]
			b.WriteString(k)
			b.WriteByte('\x00')
			b.WriteString(strconv.FormatInt(v.ord, 10))
			b.WriteByte('\x00')
			b.WriteString(v.text)
			b.WriteByte('\x01')
		}
		return b.String()
	}

	type effVariant struct {
		ord    int64
		effort string
		slug   string
		alts   []string
		altSet map[string]struct{}
	}
	var outGroups []devinModelGroup
	for _, g := range order {
		if err := checkCtx(); err != nil {
			return nil, err
		}
		items := groupsMap[g]
		var primary *rawEntry
		for i := range items {
			if items[i].f31 == 1 || items[i].gdef == 1 {
				primary = &items[i]
				break
			}
		}
		if primary == nil {
			for i := range items {
				if items[i].f11 == 1 && items[i].gname == "" {
					primary = &items[i]
					break
				}
			}
		}
		if primary == nil {
			continue
		}
		psig := nonEffortSig(primary.attrs)
		byEff := map[string]*effVariant{}
		for _, it := range items {
			if err := checkCtx(); err != nil {
				return nil, err
			}
			if nonEffortSig(it.attrs) != psig {
				continue
			}
			ea, hasEA := it.attrs["Reasoning Effort"]
			if !hasEA {
				ea, hasEA = it.attrs["Effort"]
			}
			eff := ""
			var eord int64
			if hasEA {
				eff = normEffort(ea.text)
				eord = ea.ord
			}
			cur, exists := byEff[eff]
			if !exists {
				byEff[eff] = &effVariant{ord: eord, effort: eff, slug: it.slug}
			} else if it.slug != cur.slug {
				if eff != "" && strings.HasSuffix(strings.ToLower(it.slug), "-"+eff) && !strings.HasSuffix(strings.ToLower(cur.slug), "-"+eff) {
					if cur.altSet == nil {
						cur.altSet = make(map[string]struct{})
					}
					if _, dup := cur.altSet[cur.slug]; !dup {
						cur.altSet[cur.slug] = struct{}{}
						cur.alts = append(cur.alts, cur.slug)
					}
					cur.slug = it.slug
				} else {
					if cur.altSet == nil {
						cur.altSet = make(map[string]struct{})
					}
					if _, dup := cur.altSet[it.slug]; !dup {
						cur.altSet[it.slug] = struct{}{}
						cur.alts = append(cur.alts, it.slug)
					}
				}
			}
		}
		if len(byEff) == 0 {
			continue
		}
		variants := make([]*effVariant, 0, len(byEff))
		for _, v := range byEff {
			variants = append(variants, v)
		}
		slices.SortStableFunc(variants, func(a, b *effVariant) int {
			switch {
			case a.ord < b.ord:
				return -1
			case a.ord > b.ord:
				return 1
			default:
				return strings.Compare(a.effort, b.effort)
			}
		})
		vlist := make([]devinModelVariant, 0, len(variants))
		for _, v := range variants {
			vlist = append(vlist, devinModelVariant{
				Slug:   v.slug,
				Alts:   v.alts,
				Effort: v.effort,
			})
		}
		outGroups = append(outGroups, devinModelGroup{
			Name:        g,
			BaseSlug:    devinBaseSlug(primary.slug),
			DefaultSlug: primary.slug,
			Recommended: primary.f11 == 1,
			Variants:    vlist,
		})
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(outGroups) == 0 {
		return nil, errDevinModelCacheEmpty
	}
	// Normalize via parseDevinModelsCacheJSON rules (dedup/trim/baseSlug).
	rawJSON, err := json.Marshal(struct {
		Groups []devinModelGroup `json:"groups"`
	}{Groups: outGroups})
	if err != nil {
		return nil, errDevinModelCacheInvalid
	}
	groups, ok := parseDevinModelsCacheJSON(rawJSON)
	if !ok || len(groups) == 0 {
		return nil, errDevinModelCacheEmpty
	}
	return groups, nil
}

func parseDevinModelsCacheJSON(raw []byte) ([]devinModelGroup, bool) {
	var doc struct {
		Groups []devinModelGroup `json:"groups"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &doc) != nil || len(doc.Groups) == 0 {
		return nil, false
	}
	out := make([]devinModelGroup, 0, len(doc.Groups))
	seen := map[string]bool{}
	for _, g := range doc.Groups {
		g.Name = strings.TrimSpace(g.Name)
		g.BaseSlug = strings.TrimSpace(g.BaseSlug)
		g.DefaultSlug = strings.TrimSpace(g.DefaultSlug)
		if g.Name == "" || len(g.Variants) == 0 {
			continue
		}
		key := strings.ToLower(g.Name)
		if seen[key] {
			continue
		}
		seen[key] = true
		if g.BaseSlug == "" {
			g.BaseSlug = devinBaseSlug(g.DefaultSlug)
		}
		if g.DefaultSlug == "" {
			g.DefaultSlug = g.Variants[0].Slug
		}
		out = append(out, g)
	}
	return out, len(out) > 0
}

func devinBaseSlug(slug string) string {
	s := strings.ToLower(strings.TrimSpace(slug))
	if s == "" {
		return ""
	}
	if strings.Contains(s, "-sidekick-") {
		return "fusion"
	}
	for _, tail := range []string{"-lightning", "-priority", "-fast", "-1m"} {
		s = strings.TrimSuffix(s, tail)
	}
	for _, suf := range []string{"-xhigh", "-high", "-medium", "-low", "-max", "-minimal", "-none"} {
		if strings.HasSuffix(s, suf) && len(s) > len(suf) {
			return s[:len(s)-len(suf)]
		}
	}
	return s
}

func devinNameFromSlug(baseSlug string) string {
	s := strings.TrimSpace(baseSlug)
	if s == "" {
		return ""
	}
	low := strings.ToLower(s)
	if low == "adaptive" {
		return "Adaptive"
	}
	if low == "fusion" {
		return "Fusion"
	}
	parts := strings.Split(s, "-")
	var words []string
	for i := 0; i < len(parts); i++ {
		p := parts[i]
		if p == "" {
			continue
		}
		lp := strings.ToLower(p)
		switch lp {
		case "swe":
			if i+1 < len(parts) && isDigits(parts[i+1]) {
				ver := parts[i+1]
				i++
				if i+1 < len(parts) && isDigits(parts[i+1]) {
					ver += "." + parts[i+1]
					i++
				}
				words = append(words, "SWE-"+ver)
				continue
			}
			words = append(words, "SWE")
		case "gpt":
			if i+1 < len(parts) && isDigits(parts[i+1]) {
				ver := parts[i+1]
				i++
				if i+1 < len(parts) && isDigits(parts[i+1]) {
					ver += "." + parts[i+1]
					i++
				}
				words = append(words, "GPT-"+ver)
				continue
			}
			words = append(words, "GPT")
		case "glm":
			if i+1 < len(parts) && isDigits(parts[i+1]) {
				ver := parts[i+1]
				i++
				if i+1 < len(parts) && isDigits(parts[i+1]) {
					ver += "." + parts[i+1]
					i++
				}
				words = append(words, "GLM-"+ver)
				continue
			}
			words = append(words, "GLM")
		default:
			if isDigits(p) && i+1 < len(parts) && isDigits(parts[i+1]) {
				words = append(words, p+"."+parts[i+1])
				i++
				continue
			}
			words = append(words, strings.ToUpper(p[:1])+p[1:])
		}
	}
	return strings.Join(words, " ")
}

func devinSlugFromName(name, effort string) string {
	var b strings.Builder
	prevDash := true
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash {
			b.WriteByte('-')
			prevDash = true
		}
	}
	base := strings.TrimRight(b.String(), "-")
	if effort != "" && base != "" {
		return base + "-" + effort
	}
	return base
}

// devinGroupsFromPicker converts visible rows read off Devin's /model picker
// screen into model groups (fallback source 2 when v7 bin cache is unavailable).
func devinGroupsFromPicker(pk convo.DevinModelPicker) []devinModelGroup {
	if !pk.Open || len(pk.Rows) == 0 {
		return nil
	}
	out := make([]devinModelGroup, 0, len(pk.Rows))
	seen := map[string]bool{}
	for _, row := range pk.Rows {
		name := strings.TrimSpace(row.Name)
		if name == "" {
			continue
		}
		key := strings.ToLower(name)
		if seen[key] {
			continue
		}
		seen[key] = true
		base := devinSlugFromName(name, "")
		effs := inferDevinPickerEfforts(row.EffortTotal, row.Effort)
		var variants []devinModelVariant
		if len(effs) == 0 {
			variants = []devinModelVariant{{Slug: base}}
		} else {
			for _, e := range effs {
				variants = append(variants, devinModelVariant{
					Slug:   devinSlugFromName(name, e),
					Effort: e,
				})
			}
		}
		defSlug := variants[0].Slug
		if row.Effort != "" {
			defSlug = devinSlugFromName(name, row.Effort)
		}
		out = append(out, devinModelGroup{
			Name:        name,
			BaseSlug:    base,
			DefaultSlug: defSlug,
			Variants:    variants,
		})
	}
	return out
}

func inferDevinPickerEfforts(total int, cur string) []string {
	switch total {
	case 0:
		if cur != "" {
			return []string{cur}
		}
		return nil
	case 2:
		if cur == "none" {
			return []string{"none", "high"}
		}
		if cur == "medium" {
			return []string{"medium", "max"}
		}
		return []string{"high", "max"}
	case 3:
		if cur == "max" {
			return []string{"medium", "high", "max"}
		}
		if cur == "none" {
			return []string{"none", "medium", "high"}
		}
		return []string{"low", "medium", "high"}
	case 4:
		return []string{"low", "medium", "high", "xhigh"}
	case 5:
		return []string{"low", "medium", "high", "xhigh", "max"}
	case 6:
		if cur == "minimal" {
			return []string{"minimal", "low", "medium", "high", "xhigh", "max"}
		}
		return []string{"none", "low", "medium", "high", "xhigh", "max"}
	default:
		if cur != "" {
			return []string{cur}
		}
		return nil
	}
}

// devinGroupsFromDBSlugs builds model groups from distinct sessions.model slugs
// seen in sessions.db (fallback source 3).
func devinGroupsFromDBSlugs(slugs []string) []devinModelGroup {
	var groups []devinModelGroup
	byBase := map[string]int{}
	seenSlug := map[string]bool{}
	for _, raw := range slugs {
		slug := strings.TrimSpace(raw)
		if slug == "" {
			continue
		}
		low := strings.ToLower(slug)
		if seenSlug[low] {
			continue
		}
		seenSlug[low] = true
		base := devinBaseSlug(slug)
		eff := convo.DevinEffortOfModel(slug)
		idx, ok := byBase[base]
		if !ok {
			idx = len(groups)
			byBase[base] = idx
			groups = append(groups, devinModelGroup{
				Name:        devinNameFromSlug(base),
				BaseSlug:    base,
				DefaultSlug: slug,
			})
		}
		dupEff := false
		for i := range groups[idx].Variants {
			if groups[idx].Variants[i].Effort == eff {
				groups[idx].Variants[i].Alts = append(groups[idx].Variants[i].Alts, slug)
				dupEff = true
				break
			}
		}
		if !dupEff {
			groups[idx].Variants = append(groups[idx].Variants, devinModelVariant{
				Slug:   slug,
				Effort: eff,
			})
		}
	}
	for i := range groups {
		slices.SortStableFunc(groups[i].Variants, func(a, b devinModelVariant) int {
			if d := devinEffortCanonOrder[a.Effort] - devinEffortCanonOrder[b.Effort]; d != 0 {
				return d
			}
			if c := strings.Compare(a.Effort, b.Effort); c != 0 {
				return c
			}
			return strings.Compare(a.Slug, b.Slug)
		})
	}
	return groups
}

// devinModelOpts converts Devin model groups into Corral's shared []modelOpt,
// marking Current from sessions.db `sessions.model`.
func devinModelOpts(groups []devinModelGroup, currentSlug string) []modelOpt {
	curLow := strings.ToLower(strings.TrimSpace(currentSlug))
	curBase := devinBaseSlug(curLow)
	opts := make([]modelOpt, 0, len(groups)+1)
	matchedCur := false
	for _, g := range groups {
		isCur := false
		if curLow != "" {
			if strings.EqualFold(g.DefaultSlug, curLow) || (g.BaseSlug != "" && strings.EqualFold(g.BaseSlug, curBase)) || strings.EqualFold(g.Name, curLow) {
				isCur = true
			}
			if !isCur {
				for _, v := range g.Variants {
					if strings.EqualFold(v.Slug, curLow) {
						isCur = true
						break
					}
					for _, alt := range v.Alts {
						if strings.EqualFold(alt, curLow) {
							isCur = true
							break
						}
					}
					if isCur {
						break
					}
				}
			}
		}
		if isCur {
			matchedCur = true
		}
		var effs []string
		for _, v := range g.Variants {
			if v.Effort != "" && !slices.Contains(effs, v.Effort) {
				effs = append(effs, v.Effort)
			}
		}
		if len(effs) < 2 {
			effs = nil
		}
		opts = append(opts, modelOpt{
			Label:   g.Name,
			Slug:    g.DefaultSlug,
			Desc:    g.BaseSlug,
			Current: isCur,
			Efforts: effs,
		})
	}
	if curLow != "" && !matchedCur {
		opts = append([]modelOpt{{
			Label:   devinNameFromSlug(curBase),
			Slug:    currentSlug,
			Desc:    curBase,
			Current: true,
		}}, opts...)
	}
	return opts
}

type devinSwitchTarget struct {
	GroupName   string
	BaseSlug    string
	Effort      string
	AllowedEffs []string
	WantSlugs   []string
}

func resolveDevinSwitchTarget(groups []devinModelGroup, target, effort, fallbackEffort string) (devinSwitchTarget, bool) {
	t := strings.TrimSpace(target)
	e := convo.NormalizeDevinEffort(effort)
	if effort != "" && e == "" {
		return devinSwitchTarget{}, false
	}
	fb := convo.NormalizeDevinEffort(fallbackEffort)
	if t == "" {
		return devinSwitchTarget{}, false
	}
	tLow := strings.ToLower(t)
	tBase := devinBaseSlug(tLow)

	for _, g := range groups {
		matchedGroup := strings.EqualFold(g.Name, t) ||
			strings.EqualFold(g.BaseSlug, t) ||
			strings.EqualFold(g.DefaultSlug, t)
		var matchedVar *devinModelVariant
		for i := range g.Variants {
			v := &g.Variants[i]
			if strings.EqualFold(v.Slug, t) || slices.ContainsFunc(v.Alts, func(a string) bool { return strings.EqualFold(a, t) }) {
				matchedGroup = true
				matchedVar = v
				break
			}
		}
		if !matchedGroup && g.BaseSlug != "" && g.BaseSlug == tBase {
			matchedGroup = true
		}
		if !matchedGroup {
			continue
		}

		var effs []string
		for _, v := range g.Variants {
			if v.Effort != "" && !slices.Contains(effs, v.Effort) {
				effs = append(effs, v.Effort)
			}
		}

		// Determine desired effort & matching variant.
		wantEff := e
		if wantEff == "" && matchedVar != nil {
			wantEff = matchedVar.Effort
		}
		if len(effs) == 0 {
			if wantEff != "" {
				return devinSwitchTarget{}, false
			}
			var slugs []string
			for _, v := range g.Variants {
				slugs = append(slugs, v.Slug)
				slugs = append(slugs, v.Alts...)
			}
			return devinSwitchTarget{
				GroupName: g.Name,
				BaseSlug:  g.BaseSlug,
				WantSlugs: slugs,
			}, true
		}

		pickVar := func(eff string) (devinModelVariant, bool) {
			for _, v := range g.Variants {
				if v.Effort == eff {
					return v, true
				}
			}
			return devinModelVariant{}, false
		}

		var chosen devinModelVariant
		foundVar := false
		if wantEff != "" {
			chosen, foundVar = pickVar(wantEff)
			if !foundVar {
				return devinSwitchTarget{}, false
			}
		} else {
			for _, cand := range []string{fb, convo.DevinEffortOfModel(g.DefaultSlug), "high", "medium"} {
				if cand == "" {
					continue
				}
				if v, ok := pickVar(cand); ok {
					chosen, foundVar = v, true
					break
				}
			}
			if !foundVar {
				chosen = g.Variants[0]
			}
			wantEff = chosen.Effort
		}

		slugs := append([]string{chosen.Slug}, chosen.Alts...)
		return devinSwitchTarget{
			GroupName:   g.Name,
			BaseSlug:    g.BaseSlug,
			Effort:      wantEff,
			AllowedEffs: effs,
			WantSlugs:   slugs,
		}, true
	}

	// Fallback if catalog did not contain the model name directly (e.g. picker-only).
	if len(groups) == 0 {
		return devinSwitchTarget{
			GroupName: t,
			BaseSlug:  tBase,
			Effort:    e,
		}, true
	}
	return devinSwitchTarget{}, false
}

func devinSessionModelMatches(gotSlug string, target devinSwitchTarget) bool {
	got := strings.ToLower(strings.TrimSpace(gotSlug))
	if got == "" {
		return false
	}
	for _, want := range target.WantSlugs {
		if want != "" && strings.EqualFold(got, want) {
			return true
		}
	}
	// Strip fast-mode suffixes (-fast/-lightning/-priority/-1m) when comparing
	// against the base slug + effort so fast-mode sessions still confirm cleanly.
	gotBase := devinBaseSlug(got)
	gotEff := convo.DevinEffortOfModel(got)
	if target.BaseSlug != "" && strings.EqualFold(gotBase, target.BaseSlug) {
		if target.Effort == "" || strings.EqualFold(gotEff, target.Effort) {
			return true
		}
	}
	return false
}

func devinEffortRank(eff string, allowed []string) int {
	if idx := slices.Index(allowed, eff); idx >= 0 {
		return idx
	}
	if r, ok := devinEffortCanonOrder[eff]; ok {
		return r
	}
	return -1
}

func findDevinModelRow(pk convo.DevinModelPicker, targetName string) int {
	for i, r := range pk.Rows {
		if strings.EqualFold(r.Name, targetName) {
			return i
		}
	}
	return -1
}

// devinIO abstracts host screen reading, gated keypress/text injection, and
// read-only sessions.db model verification so devinModelFlow can be thoroughly
// unit-tested against sample screens and synthetic databases.
type devinIO struct {
	look             func() (rawScreen string, digest string, err error)
	pasteModel       func(boxDigest string) error
	typeFilter       func(query, screenDigest string) error
	pressKeys        func(keys []string, screenDigest string) error
	readSessionModel func() (string, error)
}

func (io devinIO) settle(ok func(string) bool) (string, string, error) {
	var scr, d string
	var err error
	for i := 0; i < devinSettleTries; i++ {
		if i > 0 {
			time.Sleep(devinSettleGap)
		}
		if scr, d, err = io.look(); err != nil || ok(scr) {
			return scr, d, err
		}
	}
	return scr, d, nil
}

// devinPreSendRefused reports whether err proves that ZERO bytes or keys were
// delivered to the terminal pane (e.g. identity check exit 3, initial gate
// refusal exit 9/10/11/17, busy lock exit 7 / sshx.ErrBusy, bad args exit 4).
// Exit 5 (pasted text, then enter gate failed), exit 6, ErrUnknownResult, and
// transport/timeout errors intentionally return false so callers always run
// screen-verified cleanup.
func devinPreSendRefused(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, sshx.ErrBusy) {
		return true
	}
	var e *sshx.ExitError
	if !errors.As(err, &e) {
		return false
	}
	switch e.Status {
	case 3, 4, 7, 9, 10, 11, 17, exitCheckFailed:
		return true
	default:
		return false
	}
}

// devinHasExactSlashModel reports whether Devin's input box currently holds
// strictly "/model" (one line, no extra text, not idle, not working).
func devinHasExactSlashModel(screen string) bool {
	s := convo.ParseDevinScreen(screen)
	return s.State == convo.DevinStateDraft && len(s.DraftLines) == 1 && s.DraftLines[0] == "/model" && s.Draft == "/model"
}

// cleanupDevin restores a Devin pane to an idle empty input box after any
// failure once at least one paste or keypress has been attempted. Before every
// Esc press it re-reads the screen and gates on PID + start time + session +
// exact screen digest; it presses Esc ONLY when the model picker is open or
// the input box holds leftover "/model". If the terminal cannot be safely
// confirmed back to idle, returns errDevinCheckTerminal wrapping origErr.
func cleanupDevin(undo devinIO, origErr error) error {
	for step := 0; step < maxDevinCleanupSteps; step++ {
		scr, d, lerr := undo.look()
		if lerr != nil {
			return fmt.Errorf("%w: %w", errDevinCheckTerminal, origErr)
		}
		if devinIdleInput(scr) == nil {
			return origErr
		}
		pickerOpen := convo.ParseDevinModelPicker(scr).Open
		hasSlashModel := devinHasExactSlashModel(scr)
		if !pickerOpen && !hasSlashModel {
			return fmt.Errorf("%w: %w", errDevinCheckTerminal, origErr)
		}
		if perr := undo.pressKeys([]string{"esc"}, d); perr != nil {
			if screenRefused(perr) {
				// Screen changed right before Esc; re-read on next iteration.
				continue
			}
			return fmt.Errorf("%w: %w", errDevinCheckTerminal, origErr)
		}
		nextScr, nextDigest, serr := undo.settle(func(s string) bool {
			return devinIdleInput(s) == nil || lookDigest([]byte(s)) != d
		})
		if serr != nil {
			return fmt.Errorf("%w: %w", errDevinCheckTerminal, origErr)
		}
		if devinIdleInput(nextScr) == nil {
			return origErr
		}
		if nextDigest == d {
			// Esc had no visible effect; stop rather than looping blindly.
			return fmt.Errorf("%w: %w", errDevinCheckTerminal, origErr)
		}
	}
	if scr, _, lerr := undo.look(); lerr == nil && devinIdleInput(scr) == nil {
		return origErr
	}
	return fmt.Errorf("%w: %w", errDevinCheckTerminal, origErr)
}

// openDevinModelPicker opens Devin's /model picker via TWO separate verified
// gated sends:
//  1. Paste "/model" (noenter) gated by dfree:<boxDigest> (PID + start + session + empty box)
//  2. Read screen and verify input box holds strictly "/model"
//  3. Send single "enter" gated by look:<screenDigest> (PID + start + session + exact /model screen)
//  4. Wait until the /model picker is visibly open on screen.
func openDevinModelPicker(do devinIO, boxDigest string, sentAny *bool) (convo.DevinModelPicker, string, error) {
	if err := do.pasteModel(boxDigest); err != nil {
		if !devinPreSendRefused(err) {
			*sentAny = true
		}
		return convo.DevinModelPicker{}, "", err
	}
	*sentAny = true

	scr, digest, err := do.settle(func(s string) bool {
		if devinHasExactSlashModel(s) || convo.ParseDevinModelPicker(s).Open {
			return true
		}
		st := convo.ParseDevinScreen(s).State
		return st == convo.DevinStateApproval || st == convo.DevinStateWorking
	})
	if err != nil {
		return convo.DevinModelPicker{}, "", err
	}
	if !devinHasExactSlashModel(scr) {
		return convo.DevinModelPicker{}, "", errScreen
	}
	if err := do.pressKeys([]string{"enter"}, digest); err != nil {
		return convo.DevinModelPicker{}, "", err
	}
	scr, digest, err = do.settle(func(s string) bool { return convo.ParseDevinModelPicker(s).Open })
	if err != nil {
		return convo.DevinModelPicker{}, "", err
	}
	pk := convo.ParseDevinModelPicker(scr)
	if !pk.Open {
		return convo.DevinModelPicker{}, "", errNoPicker
	}
	return pk, digest, nil
}

func pollDevinSessionModel(read func() (string, error), target devinSwitchTarget) (string, bool) {
	if read == nil {
		return "", false
	}
	deadline := time.Now().Add(devinVerifyTimeout)
	for {
		if got, rerr := read(); rerr == nil && devinSessionModelMatches(got, target) {
			return got, true
		}
		if !time.Now().Before(deadline) {
			return "", false
		}
		time.Sleep(devinVerifyPollGap)
	}
}

// devinListPickerFlow opens /model on an idle Devin pane, reads visible rows,
// and closes the picker with Esc. Used as fallback source 2 when
// model_configs_v7.*.bin is absent or unreadable.
func devinListPickerFlow(do, undo devinIO) ([]devinModelGroup, error) {
	raw, _, err := do.look()
	if err != nil {
		return nil, err
	}
	if ierr := devinIdleInput(raw); ierr != nil {
		return nil, ierr
	}
	plain := panelSGR.ReplaceAllString(strings.NewReplacer("\x00", "", "\r", "").Replace(raw), "")
	boxDigest, ok := convo.DevinBoxDigest([]byte(plain))
	if !ok || boxDigest == "" {
		return nil, errScreen
	}
	sentAny := false
	fail := func(e error) ([]devinModelGroup, error) {
		if !sentAny {
			return nil, e
		}
		return nil, cleanupDevin(undo, e)
	}
	pk, digest, err := openDevinModelPicker(do, boxDigest, &sentAny)
	if err != nil {
		return fail(err)
	}
	if len(pk.Rows) == 0 {
		return fail(errNoPicker)
	}
	groups := devinGroupsFromPicker(pk)
	if err := do.pressKeys([]string{"esc"}, digest); err != nil {
		return fail(err)
	}
	after, _, aerr := do.settle(func(s string) bool { return devinIdleInput(s) == nil })
	if aerr != nil {
		return fail(aerr)
	}
	if devinIdleInput(after) != nil {
		return fail(errScreen)
	}
	return groups, nil
}

// devinModelFlow switches Devin's active model and reasoning effort via /model
// using Alt+Enter (this session only), verifying the live screen and process
// identity before every single paste or keypress and confirming the resulting
// sessions.model in SQLite.
func devinModelFlow(do, undo devinIO, target devinSwitchTarget) (string, error) {
	// If the session DB already holds the requested model & effort, do nothing.
	if do.readSessionModel != nil {
		if cur, err := do.readSessionModel(); err == nil && devinSessionModelMatches(cur, target) {
			return cur, nil
		}
	}

	raw, _, err := do.look()
	if err != nil {
		return "", err
	}
	if ierr := devinIdleInput(raw); ierr != nil {
		return "", ierr
	}
	plain := panelSGR.ReplaceAllString(strings.NewReplacer("\x00", "", "\r", "").Replace(raw), "")
	boxDigest, ok := convo.DevinBoxDigest([]byte(plain))
	if !ok || boxDigest == "" {
		return "", errScreen
	}

	sentAny := false
	out := func(e error) (string, error) {
		if !sentAny {
			return "", e
		}
		return "", cleanupDevin(undo, e)
	}

	// Step 1: Paste "/model", verify input holds strictly "/model", then press Enter.
	pk, digest, err := openDevinModelPicker(do, boxDigest, &sentAny)
	if err != nil {
		return out(err)
	}

	onTarget := func(p convo.DevinModelPicker) bool {
		return p.Open && p.Selected >= 0 && p.Selected < len(p.Rows) && strings.EqualFold(p.Rows[p.Selected].Name, target.GroupName)
	}

	// Step 2: Filter via the search box if cursor is not already on target model,
	// then step cursor one arrow key at a time with full screen verification.
	if !onTarget(pk) {
		if err := do.typeFilter(target.GroupName, digest); err != nil {
			return out(err)
		}
		var scr string
		scr, digest, err = do.settle(func(s string) bool {
			p := convo.ParseDevinModelPicker(s)
			return p.Open && (strings.EqualFold(p.Query, target.GroupName) || findDevinModelRow(p, target.GroupName) >= 0)
		})
		if err != nil {
			return out(err)
		}
		pk = convo.ParseDevinModelPicker(scr)
		if !pk.Open {
			return out(errScreen)
		}
		if findDevinModelRow(pk, target.GroupName) < 0 {
			return out(errNoModel)
		}
		if pk.Selected < 0 || pk.Selected >= len(pk.Rows) {
			return out(errNotThere)
		}
		for step := 0; step < maxDevinPickerMove && !onTarget(pk); step++ {
			idx := findDevinModelRow(pk, target.GroupName)
			if idx < 0 {
				return out(errNoModel)
			}
			if pk.Selected < 0 || pk.Selected >= len(pk.Rows) {
				return out(errNotThere)
			}
			if idx == pk.Selected {
				break
			}
			key := "down"
			wantIdx := pk.Selected + 1
			if idx < pk.Selected {
				key = "up"
				wantIdx = pk.Selected - 1
			}
			if wantIdx < 0 || wantIdx >= len(pk.Rows) {
				return out(errNotThere)
			}
			prevIdx := pk.Selected
			wantName := pk.Rows[wantIdx].Name
			if err := do.pressKeys([]string{key}, digest); err != nil {
				return out(err)
			}
			scr, digest, err = do.settle(func(s string) bool {
				p := convo.ParseDevinModelPicker(s)
				if !p.Open {
					return true
				}
				return p.Selected != prevIdx
			})
			if err != nil {
				return out(err)
			}
			pk = convo.ParseDevinModelPicker(scr)
			if !pk.Open || pk.Selected != wantIdx || wantIdx >= len(pk.Rows) || !strings.EqualFold(pk.Rows[wantIdx].Name, wantName) {
				return out(errNotThere)
			}
		}
	}

	if !onTarget(pk) {
		return out(errNotThere)
	}

	// Step 3: Adjust reasoning effort with ← / → one verified step at a time.
	if target.Effort != "" {
		curRow := pk.Rows[pk.Selected]
		if curRow.EffortTotal == 0 && curRow.Effort == "" {
			return out(errNoEffort)
		}
		for step := 0; step < maxDevinEffortSteps && curRow.Effort != target.Effort; step++ {
			curRank := devinEffortRank(curRow.Effort, target.AllowedEffs)
			wantRank := devinEffortRank(target.Effort, target.AllowedEffs)
			if curRank < 0 || wantRank < 0 {
				return out(errEffortWhere)
			}
			key := "right"
			if wantRank < curRank {
				key = "left"
			}
			prevEff := curRow.Effort
			if err := do.pressKeys([]string{key}, digest); err != nil {
				return out(err)
			}
			var scr string
			scr, digest, err = do.settle(func(s string) bool {
				p := convo.ParseDevinModelPicker(s)
				if !onTarget(p) {
					return true // stop settling immediately on unexpected screen change
				}
				return p.Rows[p.Selected].Effort != prevEff
			})
			if err != nil {
				return out(err)
			}
			pk = convo.ParseDevinModelPicker(scr)
			if !onTarget(pk) {
				return out(errNotThere)
			}
			curRow = pk.Rows[pk.Selected]
			if curRow.Effort == prevEff {
				return out(errEffortWhere)
			}
		}
		if pk.Rows[pk.Selected].Effort != target.Effort {
			return out(errEffortWhere)
		}
	}

	// Step 4: Confirm with Alt+Enter (this session only).
	if !onTarget(pk) || (target.Effort != "" && pk.Rows[pk.Selected].Effort != target.Effort) {
		return out(errNotThere)
	}
	if err := do.pressKeys([]string{"alt+enter"}, digest); err != nil {
		if devinPreSendRefused(err) {
			return out(err)
		}
		// Uncertain delivery (disconnect, timeout, exit 6, ErrUnknownResult):
		// NEVER resend alt+enter. Inspect screen and sessions.db instead.
		if scr, _, lerr := undo.look(); lerr == nil && convo.ParseDevinModelPicker(scr).Open {
			return out(err)
		}
		readFn := undo.readSessionModel
		if readFn == nil {
			readFn = do.readSessionModel
		}
		if got, ok := pollDevinSessionModel(readFn, target); ok {
			return got, nil
		}
		return "", fmt.Errorf("%w: %w", errDevinConfirmUncertain, err)
	}

	// Step 5: Verify sessions.model in SQLite matches the target value.
	if got, ok := pollDevinSessionModel(do.readSessionModel, target); ok {
		return got, nil
	}

	// Timed out without seeing the target model in sessions.db.
	if scr, _, lerr := undo.look(); lerr == nil && (convo.ParseDevinModelPicker(scr).Open || devinHasExactSlashModel(scr)) {
		return out(errNotTaken)
	}
	return "", errDevinVerifyTimeout
}

type devinModelCacheEntry struct {
	catalog devinModelCatalog
	at      time.Time
}

var (
	devinModelsCacheMu sync.Mutex
	devinModelsCache   = map[int64]devinModelCacheEntry{}
)

func devinModelStoreKey(hostID int64) string {
	return "devin:" + strconv.FormatInt(hostID, 10)
}

func (s *Server) devinCachedCatalog(ctx context.Context, hostID int64) (devinModelCatalog, bool) {
	devinModelsCacheMu.Lock()
	ent, ok := devinModelsCache[hostID]
	devinModelsCacheMu.Unlock()
	if ok && len(ent.catalog.Groups) > 0 {
		ttl := devinModelCacheTTL
		if ent.catalog.Source == "db" {
			ttl = devinModelDBCacheTTL
		}
		if time.Since(ent.at) < ttl {
			return ent.catalog, true
		}
	}
	if s.store == nil {
		return devinModelCatalog{}, false
	}
	atUnix, raw, found, err := s.store.ModelList(ctx, devinModelStoreKey(hostID))
	if err != nil || !found {
		return devinModelCatalog{}, false
	}
	at := time.Unix(atUnix, 0)
	var cat devinModelCatalog
	if json.Unmarshal(raw, &cat) != nil || len(cat.Groups) == 0 {
		return devinModelCatalog{}, false
	}
	ttl := devinModelCacheTTL
	if cat.Source == "db" {
		ttl = devinModelDBCacheTTL
	}
	if time.Since(at) >= ttl {
		return devinModelCatalog{}, false
	}
	devinModelsCacheMu.Lock()
	devinModelsCache[hostID] = devinModelCacheEntry{catalog: cat, at: at}
	devinModelsCacheMu.Unlock()
	return cat, true
}

func (s *Server) storeDevinCatalog(ctx context.Context, hostID int64, cat devinModelCatalog) {
	if len(cat.Groups) == 0 {
		return
	}
	now := time.Now()
	devinModelsCacheMu.Lock()
	devinModelsCache[hostID] = devinModelCacheEntry{catalog: cat, at: now}
	devinModelsCacheMu.Unlock()
	if s.store != nil && hostID > 0 {
		persist := cat.Source != "db"
		if !persist {
			// Persist DB-derived catalogs only when no richer cache/picker
			// catalog is already stored, so hosts without a cache file still
			// keep their discovered models across gateway restarts without
			// downgrading a richer catalog.
			if _, existingRaw, found, err := s.store.ModelList(ctx, devinModelStoreKey(hostID)); err == nil {
				if !found {
					persist = true
				} else {
					var existing devinModelCatalog
					if json.Unmarshal(existingRaw, &existing) != nil || len(existing.Groups) == 0 || existing.Source == "db" {
						persist = true
					}
				}
			}
		}
		if persist {
			if raw, err := json.Marshal(cat); err == nil {
				_ = s.store.PutModelList(context.WithoutCancel(ctx), devinModelStoreKey(hostID), now.Unix(), raw)
			}
		}
	}
}

func (s *Server) readDevinCurrentModel(ctx context.Context, sess *term.Session, db, sid string) (string, error) {
	if db == "" || !devinSessionID.MatchString(sid) {
		return "", errors.New("missing Devin database or session id")
	}
	rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	res, err := sshx.Exec(rctx, sess.Client(), devinDBModelCommand(db, "current", sid), 4096, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
	if err != nil {
		return "", err
	}
	var doc struct {
		Model string `json:"model"`
	}
	if json.Unmarshal(res.Out, &doc) != nil {
		return "", errors.New("unreadable Devin model response")
	}
	return strings.TrimSpace(doc.Model), nil
}

func (s *Server) readDevinKnownDBModels(ctx context.Context, sess *term.Session, db string) ([]string, error) {
	if db == "" {
		return nil, errors.New("missing Devin database")
	}
	rctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	res, err := sshx.Exec(rctx, sess.Client(), devinDBModelCommand(db, "known"), 64<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
	if err != nil {
		return nil, err
	}
	var doc struct {
		Models []string `json:"models"`
	}
	if json.Unmarshal(res.Out, &doc) != nil {
		return nil, errors.New("unreadable Devin known models response")
	}
	return doc.Models, nil
}

func (s *Server) readDevinCacheCatalog(ctx context.Context, sess *term.Session) (devinModelCatalog, bool) {
	cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	res, err := sshx.Exec(cctx, sess.Client(), devinModelsCacheCommand(), devinModelCacheOutMax, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
	if err != nil {
		return devinModelCatalog{}, false
	}
	groups, ok := parseDevinModelsCacheJSON(res.Out)
	if !ok {
		return devinModelCatalog{}, false
	}
	return devinModelCatalog{Groups: groups, Source: "cache"}, true
}

func devinKeyName(persistence, key string) string {
	if persistence == "herdr" {
		switch key {
		case "up":
			return "up"
		case "down":
			return "down"
		case "left":
			return "left"
		case "right":
			return "right"
		case "esc":
			return "esc"
		case "alt+enter":
			return "alt+enter"
		case "enter":
			return "enter"
		}
		return key
	}
	switch key {
	case "up":
		return "Up"
	case "down":
		return "Down"
	case "left":
		return "Left"
	case "right":
		return "Right"
	case "esc":
		return "Escape"
	case "alt+enter":
		return "M-Enter"
	case "enter":
		return "Enter"
	}
	return key
}

// devinScreenModelSlug resolves the idle Devin status bar (e.g. "SWE-2 High")
// into a catalog slug so fresh sessions without a sessions.db row can identify
// and confirm model switches from the live screen.
func devinScreenModelSlug(scr string, groups []devinModelGroup) (slug, effort string) {
	model, eff := devinScreenModelEffort(scr)
	if model == "" {
		return "", ""
	}
	if sw, ok := resolveDevinSwitchTarget(groups, model, eff, ""); ok && len(sw.WantSlugs) > 0 {
		return sw.WantSlugs[0], eff
	}
	return devinSlugFromName(model, eff), eff
}

func (s *Server) makeDevinIO(ctx context.Context, sess *term.Session, pane, socket string, pid, start int64, sid, db string, groups []devinModelGroup, running *sync.WaitGroup, typed *bool) (do, undo devinIO) {
	readScreen := func(rctx context.Context) (string, string, error) {
		running.Add(1)
		res, err := sshx.Exec(rctx, sess.Client(), convoColorScreenForSession(sess, pane, socket), 512<<10, sshx.ExecOptions{Release: running.Done, Interactive: true, AwaitSlot: 2 * time.Second})
		if err != nil {
			return "", "", err
		}
		return string(res.Out), lookDigest(res.Out), nil
	}

	readModel := func(rctx context.Context) (string, error) {
		if devinSessionID.MatchString(sid) && db != "" {
			if m, err := s.readDevinCurrentModel(rctx, sess, db, sid); err == nil && m != "" {
				return m, nil
			}
		}
		// Fresh Devin sessions (either sid == convoNoSession or a session ID
		// whose row has not been written to sessions.db before the first
		// message) confirm the active model from the idle bottom status bar.
		scr, _, err := readScreen(rctx)
		if err != nil {
			return "", err
		}
		slug, _ := devinScreenModelSlug(scr, groups)
		return slug, nil
	}

	press := func(rctx context.Context, keys []string, screenDigest string) error {
		mapped := make([]string, 0, len(keys))
		for _, k := range keys {
			mapped = append(mapped, devinKeyName(sess.CurrentPersistence(), k))
		}
		running.Add(1)
		_, err := s.runGated(rctx, sess, gatedReq{
			Gate:    "look:" + screenDigest,
			Mode:    sess.CurrentPersistence(),
			Session: sess.CurrentTmuxSession(),
			Pane:    pane,
			Socket:  socket,
			PID:     pid,
			Start:   start,
			SID:     sid,
			Keys:    mapped,
			Read:    0,
			MaxOut:  64 << 10,
			Release: running.Done,
			What:    "model",
		})
		if !devinPreSendRefused(err) && len(mapped) > 0 {
			*typed = true
			s.devinPressed(sess, pane)
		}
		return err
	}

	do = devinIO{
		look: func() (string, string, error) {
			return readScreen(ctx)
		},
		pasteModel: func(boxDigest string) error {
			running.Add(1)
			_, err := s.runGated(ctx, sess, gatedReq{
				Gate:    "dfree:" + boxDigest,
				Mode:    sess.CurrentPersistence(),
				Session: sess.CurrentTmuxSession(),
				Pane:    pane,
				Socket:  socket,
				PID:     pid,
				Start:   start,
				SID:     sid,
				LenSpec: strconv.Itoa(len("/model")) + "-",
				Text:    "/model",
				Read:    0,
				MaxOut:  64 << 10,
				Release: running.Done,
				What:    "model",
			})
			if !devinPreSendRefused(err) {
				*typed = true
				s.devinPressed(sess, pane)
			}
			return err
		},
		typeFilter: func(query, screenDigest string) error {
			running.Add(1)
			_, err := s.runGated(ctx, sess, gatedReq{
				Gate:    "look:" + screenDigest,
				Mode:    sess.CurrentPersistence(),
				Session: sess.CurrentTmuxSession(),
				Pane:    pane,
				Socket:  socket,
				PID:     pid,
				Start:   start,
				SID:     sid,
				LenSpec: strconv.Itoa(len(query)) + "-",
				Text:    query,
				Read:    0,
				MaxOut:  64 << 10,
				Release: running.Done,
				What:    "model",
			})
			if !devinPreSendRefused(err) {
				*typed = true
				s.devinPressed(sess, pane)
			}
			return err
		},
		pressKeys: func(keys []string, screenDigest string) error {
			return press(ctx, keys, screenDigest)
		},
		readSessionModel: func() (string, error) {
			return readModel(ctx)
		},
	}

	undo = devinIO{
		look: func() (string, string, error) {
			lctx, lcancel := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second)
			defer lcancel()
			if err := waitGroupCtx(lctx, running); err != nil {
				return "", "", err
			}
			return readScreen(lctx)
		},
		pressKeys: func(keys []string, screenDigest string) error {
			lctx, lcancel := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second)
			defer lcancel()
			if err := waitGroupCtx(lctx, running); err != nil {
				return err
			}
			return press(lctx, keys, screenDigest)
		},
		readSessionModel: func() (string, error) {
			lctx, lcancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer lcancel()
			if err := waitGroupCtx(lctx, running); err != nil {
				return "", err
			}
			return readModel(lctx)
		},
	}
	return do, undo
}

func (s *Server) loadDevinCatalog(ctx context.Context, sess *term.Session, pane, socket string, pid, start int64, sid, db string, allowPicker bool, running *sync.WaitGroup, typed *bool) (devinModelCatalog, bool) {
	if cat, ok := s.devinCachedCatalog(ctx, sess.HostID); ok {
		return cat, true
	}
	// Source 1: CLI local cache ~/.cache/devin/cli/model_configs_v7.*.bin.
	if cat, ok := s.readDevinCacheCatalog(ctx, sess); ok {
		s.storeDevinCatalog(ctx, sess.HostID, cat)
		return cat, true
	}
	// Source 2: Live /model picker screen (only when requested and idle).
	if allowPicker {
		do, undo := s.makeDevinIO(ctx, sess, pane, socket, pid, start, sid, db, nil, running, typed)
		if groups, err := devinListPickerFlow(do, undo); err == nil && len(groups) > 0 {
			cat := devinModelCatalog{Groups: groups, Source: "picker"}
			s.storeDevinCatalog(ctx, sess.HostID, cat)
			return cat, true
		} else if err != nil {
			slog.Debug("devin model list picker fallback failed", "session", sess.ID, "err", err)
		}
	}
	// Source 3: Known models seen in sessions.db.
	if slugs, err := s.readDevinKnownDBModels(ctx, sess, db); err == nil && len(slugs) > 0 {
		groups := devinGroupsFromDBSlugs(slugs)
		if len(groups) > 0 {
			cat := devinModelCatalog{Groups: groups, Source: "db"}
			s.storeDevinCatalog(ctx, sess.HostID, cat)
			return cat, true
		}
	}
	return devinModelCatalog{}, false
}

// convoDevinModels handles POST /conversation/models for Devin CLI.
func (s *Server) convoDevinModels(w http.ResponseWriter, ctx context.Context, sess *term.Session, pane, socket string, pid, start int64, sid, db string, outcome, reason *string, release func()) {
	var running sync.WaitGroup
	defer func() {
		go func() {
			running.Wait()
			release()
		}()
	}()

	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	typed := false
	cat, ok := s.loadDevinCatalog(ctx, sess, pane, socket, pid, start, sid, db, true, &running, &typed)
	curSlug, _ := s.readDevinCurrentModel(ctx, sess, db, sid)
	curEffort := convo.DevinEffortOfModel(curSlug)
	if curSlug == "" {
		do, _ := s.makeDevinIO(ctx, sess, pane, socket, pid, start, sid, db, cat.Groups, &running, &typed)
		if scr, _, serr := do.look(); serr == nil {
			if m, eff := devinScreenModelEffort(scr); m != "" {
				curSlug, curEffort = m, eff
			}
		}
	}
	if !ok && curSlug != "" {
		cat = devinModelCatalog{Groups: devinGroupsFromDBSlugs([]string{devinSlugFromName(curSlug, curEffort)}), Source: "db"}
		ok = len(cat.Groups) > 0
	}
	if !ok {
		*outcome, *reason = said(typed), "models_failed"
		writeError(w, http.StatusBadGateway, "models_failed", "could not list Devin models")
		return
	}
	opts := devinModelOpts(cat.Groups, curSlug)
	*outcome, *reason = "read", "devin_"+cat.Source
	resp := map[string]any{
		"models": opts,
		"source": cat.Source,
	}
	if curEffort != "" {
		resp["effort"] = curEffort
	}
	writeJSON(w, http.StatusOK, resp)
}

// convoDevinModel handles POST /conversation/model for Devin CLI.
func (s *Server) convoDevinModel(w http.ResponseWriter, ctx context.Context, sess *term.Session, pane, socket string, pid, start int64, sid, db, target, effort string, outcome, reason *string, release func()) {
	var running sync.WaitGroup
	defer func() {
		go func() {
			running.Wait()
			release()
		}()
	}()

	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()

	typed := false
	cat, _ := s.loadDevinCatalog(ctx, sess, pane, socket, pid, start, sid, db, false, &running, &typed)
	curSlug, _ := s.readDevinCurrentModel(ctx, sess, db, sid)
	curEffort := convo.DevinEffortOfModel(curSlug)
	if curSlug == "" {
		doLook, _ := s.makeDevinIO(ctx, sess, pane, socket, pid, start, sid, db, cat.Groups, &running, &typed)
		if scr, _, serr := doLook.look(); serr == nil {
			_, curEffort = devinScreenModelEffort(scr)
		}
	}

	sw, found := resolveDevinSwitchTarget(cat.Groups, target, effort, curEffort)
	if !found {
		*outcome, *reason = "refused", "no_such_model"
		writeError(w, http.StatusBadRequest, "bad_request", "no such Devin model or reasoning effort")
		return
	}

	do, undo := s.makeDevinIO(ctx, sess, pane, socket, pid, start, sid, db, cat.Groups, &running, &typed)
	gotSlug, err := devinModelFlow(do, undo, sw)
	if err != nil {
		writeDevinSwitchError(w, err, typed, outcome, reason)
		return
	}
	resEff := convo.DevinEffortOfModel(gotSlug)
	if resEff == "" {
		resEff = sw.Effort
	}
	s.rememberFreshModel(sess, pane, pid, start, sid, gotSlug, resEff)
	*outcome = "typed"
	res := map[string]any{
		"ok":    true,
		"model": gotSlug,
	}
	if resEff != "" {
		res["effort"] = resEff
	}
	writeJSON(w, http.StatusOK, res)
}

// convoDevinEffort handles POST /conversation/effort for Devin CLI (adjusting
// reasoning effort on the session's current model).
func (s *Server) convoDevinEffort(w http.ResponseWriter, ctx context.Context, sess *term.Session, pane, socket string, pid, start int64, sid, db, level string, outcome, reason *string, release func()) {
	norm := convo.NormalizeDevinEffort(level)
	if norm == "" {
		release()
		*outcome, *reason = "refused", "no_such_effort"
		writeError(w, http.StatusBadRequest, "bad_request", "no such reasoning effort level")
		return
	}
	curSlug, err := s.readDevinCurrentModel(ctx, sess, db, sid)
	if err != nil || curSlug == "" {
		var running sync.WaitGroup
		typed := false
		doLook, _ := s.makeDevinIO(ctx, sess, pane, socket, pid, start, sid, db, nil, &running, &typed)
		scr, _, serr := doLook.look()
		running.Wait()
		if serr == nil {
			if m, _ := devinScreenModelEffort(scr); m != "" {
				curSlug, err = m, nil
			}
		} else if err == nil {
			err = serr
		}
	}
	if err != nil || curSlug == "" {
		release()
		if errors.Is(err, sshx.ErrBusy) {
			*reason = "ssh_channels_busy"
			writeSSHChannelsBusy(w)
			return
		}
		*outcome, *reason = "refused", "no_model"
		writeError(w, http.StatusConflict, "cannot_verify", "current Devin session model could not be read from sessions.db")
		return
	}
	s.convoDevinModel(w, ctx, sess, pane, socket, pid, start, sid, db, curSlug, norm, outcome, reason, release)
}

func writeDevinSwitchError(w http.ResponseWriter, err error, typed bool, outcome, reason *string) {
	switch {
	case errors.Is(err, errDevinCheckTerminal):
		*outcome, *reason = "unknown", "cleanup_failed"
		writeError(w, http.StatusConflict, "devin_check_terminal", err.Error())
	case errors.Is(err, errDevinConfirmUncertain):
		*outcome, *reason = "unknown", "confirm_uncertain"
		writeError(w, http.StatusBadGateway, "devin_confirm_uncertain", err.Error())
	case errors.Is(err, errDevinAsks):
		*outcome, *reason = said(typed), "agent_waiting"
		writeError(w, http.StatusConflict, "agent_waiting", err.Error())
	case errors.Is(err, errDevinPicker):
		*outcome, *reason = said(typed), "picker"
		writeError(w, http.StatusConflict, "picker", err.Error())
	case errors.Is(err, errDevinVerifyTimeout):
		*outcome, *reason = "unknown", "verify_timeout"
		writeError(w, http.StatusBadGateway, "timeout", err.Error())
	default:
		writeSwitchError(w, err, typed, outcome, reason)
	}
}
