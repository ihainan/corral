package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/term"
)

// Switching an Antigravity CLI (agy) session's model and reasoning effort from
// the agents page, for this session only.
//
// Unlike Claude Code and Codex (whose models are only read by opening an
// interactive picker), agy exposes `agy models` on stdout as TSV
// (`<id>\t<Display Name>`) and accepts `/model <id>` and `/effort <level>`
// directly as slash commands without driving an interactive TUI. Both commands
// persist the chosen model to ~/.gemini/antigravity-cli/settings.json, so
// Corral saves the top-level "model" before switching and restores it via
// compare-and-swap afterward (same contract as Claude Code's settings.json).

const (
	agyModelsCommand = "sh -c 'PATH=\"$HOME/.local/bin:$HOME/bin:/opt/homebrew/bin:/usr/local/bin:$PATH\"\n" + agentSupplementPathBody + "\nexec agy models 2>/dev/null'"

	agySettingsReadCommand = `f="$HOME/.gemini/antigravity-cli/settings.json"
if [ -L "$f" ]; then f=$(readlink -f "$f") && [ -n "$f" ] || exit 5; fi
if [ ! -e "$f" ]; then d=${f%/*}; { [ ! -e "$d" ] || { [ -r "$d" ] && [ -x "$d" ]; }; } && exit 3; exit 5; fi
head -c 1048577 "$f" || exit 5`

	agyModelCacheTTL = 6 * time.Hour
)

func agySettingsWriteCommand(was, now []byte) string {
	script := `f="$HOME/.gemini/antigravity-cli/settings.json"
if [ -L "$f" ]; then f=$(readlink -f "$f") && [ -n "$f" ] || exit 4; fi
[ -f "$f" ] || exit 4
sum() { sha256sum <"$1" | cut -d' ' -f1; }
[ "$(sum "$f")" = "$1" ] || exit 9
t=$(mktemp "$f.corral.XXXXXX") || exit 4
cp -p "$f" "$t" || { rm -f "$t"; exit 4; }
cat >"$t" || { rm -f "$t"; exit 4; }
[ "$(wc -c <"$t" | tr -d ' ')" = "$2" ] && [ "$(sum "$t")" = "$3" ] || { rm -f "$t"; exit 4; }
[ "$(sum "$f")" = "$1" ] || { rm -f "$t"; exit 9; }
mv -f "$t" "$f" || { rm -f "$t"; exit 4; }`
	a, b := sha256.Sum256(was), sha256.Sum256(now)
	return "sh -c " + sshx.QuoteShell(script) + " corral " + hex.EncodeToString(a[:]) + " " + strconv.Itoa(len(now)) + " " + hex.EncodeToString(b[:])
}

var (
	agyModelIDRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9._:/-]{0,78}[a-z0-9]$`)
	agyModelSetRe    = regexp.MustCompile(`Model set to\s+([^\r\n]+)`)
	agyEffortSetRe   = regexp.MustCompile(`Effort set to\s+([a-z-]+)`)
	agyEffortNoRe    = regexp.MustCompile(`has no "([a-z-]+)" effort(?:\s*\([^)]*\))?`)
	agyStatusTaskRe  = regexp.MustCompile(`^\d+\s+task\(s\)$`)
	agyStatusWideGap = regexp.MustCompile(`\s{2,}`)
	agyEffortOrder   = map[string]int{"none": -1, "low": 0, "medium": 1, "high": 2, "xhigh": 3, "max": 4}
)

// agyNormalizeEffort maps agy display/status effort aliases (such as "extra",
// "extra high", "extra-high") to canonical Corral effort names ("xhigh"),
// preserving "none", "low", "medium", "high", "xhigh", and "max".
func agyNormalizeEffort(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "none":
		return "none"
	case "low":
		return "low"
	case "medium":
		return "medium"
	case "high":
		return "high"
	case "xhigh", "extra", "extra high", "extra-high":
		return "xhigh"
	case "max":
		return "max"
	default:
		return ""
	}
}

type agyModelVariant struct {
	id      string
	display string
	effort  string // "" when the model has no effort suffix
}

type agyModelGroup struct {
	baseID   string
	display  string
	variants []agyModelVariant
}

// agySplitEffort splits a trailing effort suffix from an agy model ID and its
// display name when both carry the same effort level (e.g. "gemini-4-neon-high"
// / "Gemini 4 Neon (High)", "gemini-4-neon-xhigh" / "Gemini 4 Neon (Extra)",
// or "gemini-4-neon-none" / "Gemini 4 Neon (None)").
func agySplitEffort(id, display string) (baseID, baseDisplay, effort string, ok bool) {
	if !strings.HasSuffix(display, ")") {
		return id, display, "", false
	}
	idx := strings.LastIndex(display, " (")
	if idx <= 0 {
		return id, display, "", false
	}
	parenEff := agyNormalizeEffort(display[idx+2 : len(display)-1])
	if parenEff == "" {
		return id, display, "", false
	}
	suffixes := []string{parenEff}
	if parenEff == "xhigh" {
		suffixes = append(suffixes, "extra")
	}
	for _, suf := range suffixes {
		if strings.HasSuffix(id, "-"+suf) {
			return strings.TrimSuffix(id, "-"+suf), strings.TrimSpace(display[:idx]), parenEff, true
		}
	}
	return id, display, "", false
}

// isAgyModelID reports whether id looks like a real `agy models` identifier
// (lowercase alphanumerics with - . _ / :, including custom "gemini-api:<id>",
// containing both a letter and a digit or separator so plain prose words and
// numeric status codes are rejected).
func isAgyModelID(id string) bool {
	if !agyModelIDRe.MatchString(id) {
		return false
	}
	if strings.Contains(id, "..") || strings.Contains(id, "//") || strings.Contains(id, "::") {
		return false
	}
	return strings.ContainsAny(id, "abcdefghijklmnopqrstuvwxyz") &&
		strings.ContainsAny(id, "-._/:0123456789")
}

// parseAgyModels parses `agy models` stdout into grouped models preserving
// first-seen order and sorting each group's efforts canonically.
func parseAgyModels(out string) []agyModelGroup {
	var groups []agyModelGroup
	byKey := map[string]int{}
	seenID := map[string]bool{}
	for _, raw := range strings.Split(strings.ReplaceAll(out, "\r", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		var id, display string
		if i := strings.IndexByte(line, '\t'); i > 0 {
			id = strings.TrimSpace(line[:i])
			display = strings.TrimSpace(line[i+1:])
		} else if loc := agyStatusWideGap.FindStringIndex(line); loc != nil {
			id = strings.TrimSpace(line[:loc[0]])
			display = strings.TrimSpace(line[loc[1]:])
		} else {
			continue
		}
		if !isAgyModelID(id) || display == "" || seenID[id] {
			continue
		}
		seenID[id] = true
		baseID, baseDisp, lvl, hasEffort := agySplitEffort(id, display)
		key := id
		if hasEffort {
			key = "base:" + baseID
		}
		idx, exists := byKey[key]
		if !exists {
			idx = len(groups)
			byKey[key] = idx
			gDisp := display
			if hasEffort {
				gDisp = baseDisp
			}
			groups = append(groups, agyModelGroup{baseID: baseID, display: gDisp})
		}
		groups[idx].variants = append(groups[idx].variants, agyModelVariant{
			id:      id,
			display: display,
			effort:  lvl,
		})
	}
	for i := range groups {
		slices.SortStableFunc(groups[i].variants, func(a, b agyModelVariant) int {
			if d := agyEffortOrder[a.effort] - agyEffortOrder[b.effort]; d != 0 {
				return d
			}
			if c := strings.Compare(a.effort, b.effort); c != 0 {
				return c
			}
			return strings.Compare(a.id, b.id)
		})
	}
	return groups
}

// agyModelOpts turns parsed groups into menu rows, marking the current model
// from the live status bar (preferred) or transcript model ID.
func agyModelOpts(groups []agyModelGroup, liveModel string) []modelOpt {
	live := strings.ToLower(strings.TrimSpace(liveModel))
	opts := make([]modelOpt, 0, len(groups))
	for _, g := range groups {
		if len(g.variants) >= 2 {
			effs := make([]string, 0, len(g.variants))
			cur := live != "" && (strings.EqualFold(g.display, live) || strings.EqualFold(g.baseID, live))
			for _, v := range g.variants {
				if v.effort != "" {
					effs = append(effs, v.effort)
				}
				if !cur && live != "" && (strings.EqualFold(v.id, live) || strings.EqualFold(v.display, live)) {
					cur = true
				}
			}
			opts = append(opts, modelOpt{
				Label:   g.display,
				Desc:    g.baseID,
				Current: cur,
				Efforts: effs,
			})
			continue
		}
		if len(g.variants) == 1 {
			v := g.variants[0]
			cur := live != "" && (strings.EqualFold(v.display, live) || strings.EqualFold(g.display, live) || strings.EqualFold(v.id, live))
			opts = append(opts, modelOpt{
				Label:   v.display,
				Desc:    v.id,
				Current: cur,
			})
		}
	}
	return opts
}

// resolveAgyModelID finds the exact agy model variant for (target, effort).
// fallbackEffort is used when target names a multi-effort group without an
// explicit effort (e.g. picking a model without touching the effort pills).
func resolveAgyModelID(groups []agyModelGroup, target, effort, fallbackEffort string) (agyModelVariant, string, bool) {
	t := strings.TrimSpace(target)
	e := agyNormalizeEffort(effort)
	if e == "" {
		e = strings.ToLower(strings.TrimSpace(effort))
	}
	fb := agyNormalizeEffort(fallbackEffort)
	if fb == "" {
		fb = strings.ToLower(strings.TrimSpace(fallbackEffort))
	}
	if t == "" {
		return agyModelVariant{}, "", false
	}
	for _, g := range groups {
		// Exact variant match by ID or full display name.
		for _, v := range g.variants {
			if strings.EqualFold(v.id, t) || strings.EqualFold(v.display, t) {
				if e != "" && len(g.variants) >= 2 {
					for _, alt := range g.variants {
						if alt.effort == e {
							return alt, g.display, true
						}
					}
					return agyModelVariant{}, "", false
				}
				return v, g.display, true
			}
		}
		// Group match by base display name or base ID.
		if strings.EqualFold(g.display, t) || strings.EqualFold(g.baseID, t) {
			if len(g.variants) == 1 {
				if e == "" || g.variants[0].effort == "" || g.variants[0].effort == e {
					return g.variants[0], g.display, true
				}
				return agyModelVariant{}, "", false
			}
			if e != "" {
				for _, v := range g.variants {
					if v.effort == e {
						return v, g.display, true
					}
				}
				return agyModelVariant{}, "", false
			}
			// No explicit effort: prefer current effort, then high/medium, then first.
			for _, want := range []string{fb, "high", "medium"} {
				if want == "" {
					continue
				}
				for _, v := range g.variants {
					if v.effort == want {
						return v, g.display, true
					}
				}
			}
			return g.variants[0], g.display, true
		}
	}
	return agyModelVariant{}, "", false
}

var agyStatusExtraChipRe = regexp.MustCompile(`(?i)^(?:[0-9]+\s+(?:background\s+tasks?|task\(s\)|subagents?)|/(?:tasks|agents)|ai(?:\s+credits)?:\s*[0-9].*|alt\+\[\s*agents|⚑\s*[0-9]+\s+needs\s+you)$`)

// agyStatusModelEffort parses the current model display name and reasoning
// effort from the status bar below agy's input box (including 2-line wrapped
// status bars on 36–53 col screens such as "accept edits · Gemini Carbon\n· high"), e.g.:
//
//	"? for shortcuts   auto · Gemini 4 Neon · high" -> ("Gemini 4 Neon", "high")
//	"esc to cancel     auto · Gemini 4 Neon · high · 1 task(s) · /tasks" -> ("Gemini 4 Neon", "high")
//	"? for shortcuts   auto · Orchestrator (Neon)" -> ("Orchestrator (Neon)", "")
func agyStatusModelEffort(screen string) (modelDisplay, effort string) {
	body, hdrCols := unwrapAgyScreenColsStr(screen)
	_, lines := splitAgyScreenLines(body)
	_, bot, _, ok := agyBoxBoundsWithPromptCols(nil, lines, hdrCols)
	if !ok {
		footerStart, isSurvey := agyFeedbackSurveyFooterStart(lines)
		if !isSurvey {
			return "", ""
		}
		bot = footerStart - 1
	}
	if bot+1 >= len(lines) {
		return "", ""
	}
	var statusLines []string
	var prevRaw string
	for i := bot + 1; i < len(lines); i++ {
		t := strings.TrimSpace(lines[i])
		if t == "" || isAgyDivider(lines[i]) {
			prevRaw = ""
			continue
		}
		if agyActiveItemRowRe.MatchString(lines[i]) || agyFooterMoreRe.MatchString(lines[i]) {
			prevRaw = ""
			continue
		}
		low := strings.ToLower(t)
		isStatus := strings.Contains(t, "·") || strings.Contains(low, "? for shortcuts") || strings.Contains(low, "esc to cancel") || strings.Contains(low, "edit queued messages")
		if isStatus || (prevRaw != "" && isAgyWrappedStatusPair(prevRaw, lines[i])) {
			statusLines = append(statusLines, t)
			prevRaw = lines[i]
		} else {
			prevRaw = ""
		}
	}
	if len(statusLines) == 0 {
		return "", ""
	}
	status := strings.Join(statusLines, " ")
	parts := strings.Split(status, "·")
	segs := make([]string, 0, len(parts))
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			segs = append(segs, s)
		}
	}
	// Strip trailing task/agent/credit/shortcut chips.
	for len(segs) > 0 {
		last := segs[len(segs)-1]
		low := strings.ToLower(last)
		if low == "/tasks" || low == "/agents" || agyStatusTaskRe.MatchString(low) || agyStatusExtraChipRe.MatchString(low) || strings.HasPrefix(low, "ctrl+") || strings.HasPrefix(low, "esc to ") {
			segs = segs[:len(segs)-1]
			continue
		}
		break
	}
	if len(segs) == 0 {
		return "", ""
	}
	// Check if the last segment is an effort level (including "extra" -> "xhigh" and "none").
	if norm := agyNormalizeEffort(segs[len(segs)-1]); norm != "" {
		effort = norm
		segs = segs[:len(segs)-1]
	}
	if len(segs) == 0 {
		return "", effort
	}
	// Model display is now the last remaining segment; strip any left-side hint
	// separated by 2+ spaces (e.g. "? for shortcuts   Gemini 4 Neon" in default mode).
	m := segs[len(segs)-1]
	if chunks := agyStatusWideGap.Split(m, -1); len(chunks) > 1 {
		m = strings.TrimSpace(chunks[len(chunks)-1])
	}
	for _, prefix := range []string{"? for shortcuts ", "esc to cancel ", "press up to edit queued messages ", "press ↑ to edit queued messages "} {
		if strings.HasPrefix(strings.ToLower(m), prefix) {
			m = strings.TrimSpace(m[len(prefix):])
		}
	}
	// Handle parenthesized effort in status bar display names such as
	// "Gemini 4 Neon (Extra)" -> ("Gemini 4 Neon", "xhigh") while keeping
	// non-effort parentheticals like "Orchestrator (Neon)" intact.
	if effort == "" && strings.HasSuffix(m, ")") {
		if idx := strings.LastIndex(m, " ("); idx > 0 {
			if norm := agyNormalizeEffort(m[idx+2 : len(m)-1]); norm != "" {
				effort = norm
				m = strings.TrimSpace(m[:idx])
			}
		}
	}
	lowM := strings.ToLower(m)
	if lowM == "auto" || lowM == "plan" || lowM == "accept-edits" || lowM == "accept edits" || lowM == "default" || lowM == "? for shortcuts" || lowM == "esc to cancel" {
		return "", effort
	}
	return m, effort
}

// agyModelSetResult returns the last "Model set to <name>" confirmation shown
// above the input box, or "".
func agyModelSetResult(screen string) string {
	plain := panelSGR.ReplaceAllString(screen, "")
	all := agyModelSetRe.FindAllStringSubmatch(plain, -1)
	if len(all) == 0 {
		return ""
	}
	return strings.TrimSpace(all[len(all)-1][1])
}

// agyEffortSetResult inspects the latest /effort output on screen.
func agyEffortSetResult(screen string) (setTo, unsupported string) {
	plain := panelSGR.ReplaceAllString(screen, "")
	lines := strings.Split(plain, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		l := lines[i]
		if m := agyEffortNoRe.FindStringSubmatch(l); m != nil {
			return "", strings.TrimSpace(l)
		}
		if m := agyEffortSetRe.FindStringSubmatch(l); m != nil {
			if norm := agyNormalizeEffort(m[1]); norm != "" {
				return norm, ""
			}
			return strings.ToLower(m[1]), ""
		}
	}
	return "", ""
}

type agyModelCacheEntry struct {
	groups []agyModelGroup
	at     time.Time
	gen    uint64
}

type agyModelFlightCall struct {
	done       chan struct{}
	fresh      bool
	groups     []agyModelGroup
	cachedAt   time.Time
	updated    bool
	recheckErr error
	err        error
}

type storedAgyVariant struct {
	ID      string `json:"id"`
	Display string `json:"display"`
	Effort  string `json:"effort,omitempty"`
}

type storedAgyGroup struct {
	BaseID   string             `json:"base_id"`
	Display  string             `json:"display"`
	Variants []storedAgyVariant `json:"variants"`
}

var (
	agyModelsCacheMu     sync.Mutex
	agyModelsCache       = map[int64]agyModelCacheEntry{}
	agyModelsCacheGen    uint64
	agyModelsFlight      = map[int64]*agyModelFlightCall{}
	agyModelsRecheckDone = map[int64]chan struct{}{}
	agyModelFronts       sync.Map // modelFrontKey → time.Time

	agyModelsFetchTimeout   = 20 * time.Second
	errAgyModelsEmpty       = errors.New("agy models returned empty output")
	errAgyModelsParseFailed = errors.New("agy models output could not be parsed")

	agySettingsMu  sync.Mutex
	agySettingsSem = map[int64]chan struct{}{}
)

func agyModelStoreKey(hostID int64) string {
	return "agy:" + strconv.FormatInt(hostID, 10)
}

func noteAgyModelFront(key string, at time.Time) {
	agyModelFronts.Range(func(k, v any) bool {
		if at.Sub(v.(time.Time)) > agyModelCacheTTL {
			agyModelFronts.Delete(k)
		}
		return true
	})
	agyModelFronts.Store(key, at)
}

func isAgyModelFront(key string) bool {
	v, ok := agyModelFronts.Load(key)
	if !ok {
		return false
	}
	if time.Since(v.(time.Time)) > agyModelCacheTTL {
		agyModelFronts.Delete(key)
		return false
	}
	return true
}

func marshalAgyGroups(groups []agyModelGroup) ([]byte, error) {
	out := make([]storedAgyGroup, 0, len(groups))
	for _, g := range groups {
		vs := make([]storedAgyVariant, 0, len(g.variants))
		for _, v := range g.variants {
			vs = append(vs, storedAgyVariant{ID: v.id, Display: v.display, Effort: v.effort})
		}
		out = append(out, storedAgyGroup{BaseID: g.baseID, Display: g.display, Variants: vs})
	}
	return json.Marshal(out)
}

func unmarshalAgyGroups(raw []byte) ([]agyModelGroup, bool) {
	var in []storedAgyGroup
	if err := json.Unmarshal(raw, &in); err != nil || len(in) == 0 {
		return nil, false
	}
	out := make([]agyModelGroup, 0, len(in))
	for _, g := range in {
		vs := make([]agyModelVariant, 0, len(g.Variants))
		for _, v := range g.Variants {
			vs = append(vs, agyModelVariant{id: v.ID, display: v.Display, effort: v.Effort})
		}
		out = append(out, agyModelGroup{baseID: g.BaseID, display: g.Display, variants: vs})
	}
	return out, true
}

func agySettingsTurn(ctx context.Context, key int64) (func(), bool) {
	agySettingsMu.Lock()
	ch := agySettingsSem[key]
	if ch == nil {
		ch = make(chan struct{}, 1)
		agySettingsSem[key] = ch
	}
	agySettingsMu.Unlock()
	select {
	case ch <- struct{}{}:
		var once sync.Once
		return func() { once.Do(func() { <-ch }) }, true
	case <-ctx.Done():
		return nil, false
	}
}

func (s *Server) agyCachedModels(ctx context.Context, hostID int64) ([]agyModelGroup, time.Time, bool) {
	agyModelsCacheMu.Lock()
	ent, ok := agyModelsCache[hostID]
	agyModelsCacheMu.Unlock()
	if ok && time.Since(ent.at) < agyModelCacheTTL && len(ent.groups) > 0 {
		return ent.groups, ent.at, true
	}
	if s.store == nil {
		return nil, time.Time{}, false
	}
	atUnix, raw, found, err := s.store.ModelList(ctx, agyModelStoreKey(hostID))
	if err != nil || !found {
		return nil, time.Time{}, false
	}
	at := time.Unix(atUnix, 0)
	if time.Since(at) >= agyModelCacheTTL {
		return nil, time.Time{}, false
	}
	groups, ok := unmarshalAgyGroups(raw)
	if !ok {
		return nil, time.Time{}, false
	}
	agyModelsCacheMu.Lock()
	if cur, exists := agyModelsCache[hostID]; !exists || cur.at.Before(at) {
		agyModelsCacheGen++
		agyModelsCache[hostID] = agyModelCacheEntry{groups: groups, at: at, gen: agyModelsCacheGen}
	}
	agyModelsCacheMu.Unlock()
	return groups, at, true
}

func agyModelIDSet(groups []agyModelGroup) map[string]struct{} {
	ids := make(map[string]struct{})
	for _, g := range groups {
		for _, v := range g.variants {
			if v.id != "" {
				ids[v.id] = struct{}{}
			}
		}
	}
	return ids
}

// agyIsStrictSubset reports whether candidate is a strict subset of cached
// (some cached models are missing and no new models were added).
func agyIsStrictSubset(candidate, cached []agyModelGroup) bool {
	candIDs := agyModelIDSet(candidate)
	cachedIDs := agyModelIDSet(cached)
	if len(candIDs) == 0 || len(candIDs) >= len(cachedIDs) {
		return false
	}
	for id := range candIDs {
		if _, ok := cachedIDs[id]; !ok {
			return false
		}
	}
	return true
}

// agySameModelIDs reports whether a and b contain the exact same model IDs.
func agySameModelIDs(a, b []agyModelGroup) bool {
	aIDs := agyModelIDSet(a)
	bIDs := agyModelIDSet(b)
	if len(aIDs) != len(bIDs) {
		return false
	}
	for id := range aIDs {
		if _, ok := bIDs[id]; !ok {
			return false
		}
	}
	return true
}

func agyModelsFreshTotalCap() time.Duration {
	extra := agyModelsFetchTimeout / 2
	if extra > 5*time.Second {
		extra = 5 * time.Second
	}
	return agyModelsFetchTimeout + extra
}

func execAgyModelsWithTimeout(sess *term.Session, timeout time.Duration) ([]agyModelGroup, error) {
	if timeout <= 0 {
		return nil, context.DeadlineExceeded
	}
	mctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	res, err := sshx.Exec(mctx, sess.Client(), agyModelsCommand, 128<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
	out := res.Out
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(out)) == 0 {
		return nil, errAgyModelsEmpty
	}
	groups := parseAgyModels(string(out))
	if len(groups) == 0 {
		return nil, errAgyModelsParseFailed
	}
	return groups, nil
}

func execAgyModels(sess *term.Session) ([]agyModelGroup, error) {
	return execAgyModelsWithTimeout(sess, agyModelsFetchTimeout)
}

// agyLastCachedEntry returns the last cached Antigravity model list for hostID
// (from memory or SQLite, regardless of TTL) for strict-subset comparison.
func (s *Server) agyLastCachedEntry(ctx context.Context, hostID int64) (agyModelCacheEntry, bool) {
	agyModelsCacheMu.Lock()
	ent, ok := agyModelsCache[hostID]
	agyModelsCacheMu.Unlock()
	if ok && len(ent.groups) > 0 {
		return ent, true
	}
	if s.store == nil {
		return agyModelCacheEntry{}, false
	}
	atUnix, raw, found, err := s.store.ModelList(ctx, agyModelStoreKey(hostID))
	if err != nil || !found {
		return agyModelCacheEntry{}, false
	}
	groups, ok := unmarshalAgyGroups(raw)
	if !ok {
		return agyModelCacheEntry{}, false
	}
	at := time.Unix(atUnix, 0)
	agyModelsCacheMu.Lock()
	if cur, exists := agyModelsCache[hostID]; exists && len(cur.groups) > 0 {
		agyModelsCacheMu.Unlock()
		return cur, true
	}
	agyModelsCacheGen++
	ent = agyModelCacheEntry{groups: groups, at: at, gen: agyModelsCacheGen}
	agyModelsCache[hostID] = ent
	agyModelsCacheMu.Unlock()
	return ent, true
}

func (s *Server) storeAgyModels(hostID int64, groups []agyModelGroup, now time.Time) {
	agyModelsCacheMu.Lock()
	agyModelsCacheGen++
	agyModelsCache[hostID] = agyModelCacheEntry{groups: groups, at: now, gen: agyModelsCacheGen}
	agyModelsCacheMu.Unlock()
	if s.store != nil && hostID > 0 {
		if raw, merr := marshalAgyGroups(groups); merr == nil {
			_ = s.store.PutModelList(context.Background(), agyModelStoreKey(hostID), now.Unix(), raw)
		}
	}
}

func (s *Server) storeAgyModelsIfGen(hostID int64, expectedGen uint64, groups []agyModelGroup, now time.Time) {
	agyModelsCacheMu.Lock()
	cur, ok := agyModelsCache[hostID]
	if !ok || cur.gen != expectedGen {
		agyModelsCacheMu.Unlock()
		return
	}
	agyModelsCacheGen++
	agyModelsCache[hostID] = agyModelCacheEntry{groups: groups, at: now, gen: agyModelsCacheGen}
	agyModelsCacheMu.Unlock()
	if s.store != nil && hostID > 0 {
		if raw, merr := marshalAgyGroups(groups); merr == nil {
			_ = s.store.PutModelList(context.Background(), agyModelStoreKey(hostID), now.Unix(), raw)
		}
	}
}

// startAgyModelsRecheck verifies a strict-subset Antigravity model list once in
// the background without blocking the UI. The cache is updated only if the
// re-fetch is complete / has additions (not a strict subset of cached) or if
// both fetches are missing the exact same set of models.
func (s *Server) startAgyModelsRecheck(hostID int64, sess *term.Session, prev agyModelCacheEntry, firstSubset []agyModelGroup) {
	agyModelsCacheMu.Lock()
	if agyModelsRecheckDone[hostID] != nil {
		agyModelsCacheMu.Unlock()
		return
	}
	done := make(chan struct{})
	agyModelsRecheckDone[hostID] = done
	agyModelsCacheMu.Unlock()

	go func() {
		defer func() {
			agyModelsCacheMu.Lock()
			if agyModelsRecheckDone[hostID] == done {
				delete(agyModelsRecheckDone, hostID)
			}
			agyModelsCacheMu.Unlock()
			close(done)
		}()
		second, err := execAgyModels(sess)
		if err != nil {
			return
		}
		if !agyIsStrictSubset(second, prev.groups) || agySameModelIDs(second, firstSubset) {
			s.storeAgyModelsIfGen(hostID, prev.gen, second, time.Now())
		}
	}()
}

func (s *Server) fetchAgyModelsMeta(ctx context.Context, sess *term.Session, fresh bool) ([]agyModelGroup, time.Time, bool, error, error) {
	key := sess.HostID
	if !fresh {
		if groups, at, ok := s.agyCachedModels(ctx, key); ok {
			return groups, at, false, nil, nil
		}
	}
	// Singleflight per host so warm-up and concurrent UI opens share one `agy models` call.
	var call *agyModelFlightCall
	for {
		agyModelsCacheMu.Lock()
		if cur, ok := agyModelsFlight[key]; ok {
			agyModelsCacheMu.Unlock()
			select {
			case <-cur.done:
				if !fresh || cur.fresh {
					return cur.groups, cur.cachedAt, cur.updated, cur.recheckErr, cur.err
				}
				continue
			case <-ctx.Done():
				return nil, time.Time{}, false, nil, ctx.Err()
			}
		}
		call = &agyModelFlightCall{done: make(chan struct{}), fresh: fresh}
		agyModelsFlight[key] = call
		agyModelsCacheMu.Unlock()
		break
	}

	go func() {
		defer func() {
			agyModelsCacheMu.Lock()
			if agyModelsFlight[key] == call {
				delete(agyModelsFlight, key)
			}
			agyModelsCacheMu.Unlock()
			close(call.done)
		}()
		started := time.Now()
		groups, err := execAgyModelsWithTimeout(sess, agyModelsFetchTimeout)
		if err != nil {
			call.err = err
			return
		}
		if prev, hasPrev := s.agyLastCachedEntry(context.Background(), key); hasPrev && agyIsStrictSubset(groups, prev.groups) {
			if !fresh {
				call.groups = prev.groups
				call.cachedAt = prev.at
				call.updated = false
				s.startAgyModelsRecheck(key, sess, prev, groups)
				return
			}
			rem := agyModelsFreshTotalCap() - time.Since(started)
			if rem > agyModelsFetchTimeout {
				rem = agyModelsFetchTimeout
			}
			second, err2 := execAgyModelsWithTimeout(sess, rem)
			if err2 == nil && (!agyIsStrictSubset(second, prev.groups) || agySameModelIDs(second, groups)) {
				now := time.Now()
				s.storeAgyModels(key, second, now)
				call.groups = second
				call.cachedAt = now
				call.updated = true
				return
			}
			call.groups = prev.groups
			call.cachedAt = prev.at
			call.updated = false
			call.recheckErr = err2
			return
		}
		now := time.Now()
		s.storeAgyModels(key, groups, now)
		call.groups = groups
		call.cachedAt = now
		call.updated = true
	}()

	select {
	case <-call.done:
		return call.groups, call.cachedAt, call.updated, call.recheckErr, call.err
	case <-ctx.Done():
		return nil, time.Time{}, false, nil, ctx.Err()
	}
}

func (s *Server) fetchAgyModels(ctx context.Context, sess *term.Session, fresh bool) ([]agyModelGroup, error) {
	groups, _, _, _, err := s.fetchAgyModelsMeta(ctx, sess, fresh)
	return groups, err
}

// keptAgyModels serves cached Antigravity models immediately without any SSH
// round-trip (neither locateScan nor `agy models`), mirroring Claude Code's
// keptModelsOf. `agy models` is only invoked on demand when the user opens the
// model picker after the cache expires (never pre-warmed in the background).
func (s *Server) keptAgyModels(w http.ResponseWriter, ctx context.Context, sess *term.Session, pane string, pid, start int64, sid string, outcome, reason *string) bool {
	if !isAgyModelFront(modelFrontKey(sess.ID, pane, pid, start, sid)) && !s.isAgyHerdrPane(sess.ID, pane) {
		return false
	}
	groups, _, ok := s.agyCachedModels(ctx, sess.HostID)
	if !ok {
		return false
	}
	opts := agyModelOpts(groups, "")
	*outcome, *reason = "kept", "list_kept"
	writeJSON(w, http.StatusOK, map[string]any{"models": opts, "kept": true})
	return true
}

func readAgySettings(ctx context.Context, sess *term.Session) (doc []byte, none bool, err error) {
	res, err := sshx.Exec(ctx, sess.Client(), agySettingsReadCommand, maxSettings+16, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
	out := res.Out
	var exitErr *sshx.ExitError
	switch {
	case errors.As(err, &exitErr) && exitErr.Status == 3:
		return nil, true, nil
	case err != nil:
		return nil, false, err
	case len(out) > maxSettings:
		return nil, false, errors.New("settings too long")
	}
	return out, false, nil
}

// convoAgyModels handles POST /conversation/models for agy on a cold cache:
// runs `agy models` (cached per host with singleflight) and reads the live
// status bar in parallel to mark the current model and effort.
// execAgyPlainScreen reads an agy pane's plain screen (herdr --source recent
// tail or tmux capture-pane -p) via the single reviewed agyScreenForSession
// call site, stripping any leading CORRAL_PCOLS= header.
func (s *Server) execAgyPlainScreen(sctx context.Context, sess *term.Session, pane, socket string) ([]byte, error) {
	if sess.CurrentPersistence() == "tmux" {
		s.ensureTmuxTarget(sctx, sess)
	}
	scrRes, serr := sshx.Exec(sctx, sess.Client(), agyScreenForSession(sess, pane, socket), 512<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
	scr, _ := s.unwrapAndNoteAgyScreen(sess, pane, scrRes.Out)
	return scr, serr
}

func (s *Server) convoAgyModels(w http.ResponseWriter, ctx context.Context, sess *term.Session, pane, socket string, pid, start int64, sid string, outcome, reason *string, release func()) {
	defer release()
	noteAgyModelFront(modelFrontKey(sess.ID, pane, pid, start, sid), time.Now())

	var (
		groups     []agyModelGroup
		err        error
		liveModel  string
		liveEffort string
		wg         sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		groups, err = s.fetchAgyModels(ctx, sess, false)
	}()
	go func() {
		defer wg.Done()
		sctx, scancel := context.WithTimeout(ctx, 8*time.Second)
		defer scancel()
		scr, serr := s.execAgyPlainScreen(sctx, sess, pane, socket)
		if serr == nil {
			liveModel, liveEffort = agyStatusModelEffort(string(scr))
		}
	}()
	wg.Wait()

	if err != nil {
		if errors.Is(err, sshx.ErrBusy) {
			*reason = "ssh_channels_busy"
			writeSSHChannelsBusy(w)
			return
		}
		*reason = "models_failed"
		writeError(w, http.StatusBadGateway, "models_failed", "could not list Antigravity models")
		return
	}
	opts := agyModelOpts(groups, liveModel)
	*outcome = "read"
	resp := map[string]any{"models": opts}
	if liveEffort != "" {
		resp["effort"] = liveEffort
	}
	writeJSON(w, http.StatusOK, resp)
}

// convoAgySwitch sends `/model <id>` or `/effort <level>` to an idle agy pane,
// verifies the status bar updated, and restores ~/.gemini/antigravity-cli/settings.json
// so the change applies to this session only.
func (s *Server) convoAgyModel(w http.ResponseWriter, ctx context.Context, sess *term.Session, pane, socket string, pid, start int64, sid, target, effort string, outcome, reason *string, release func()) {
	doneLock, ok := agySettingsTurn(ctx, sess.HostID)
	if !ok {
		release()
		*reason = "busy"
		writeError(w, http.StatusTooManyRequests, "busy", "another Antigravity model switch is under way")
		return
	}
	defer func() { doneLock(); release() }()

	groups, err := s.fetchAgyModels(ctx, sess, false)
	if err != nil {
		if errors.Is(err, sshx.ErrBusy) {
			*reason = "ssh_channels_busy"
			writeSSHChannelsBusy(w)
			return
		}
		*reason = "models_failed"
		writeError(w, http.StatusBadGateway, "models_failed", "could not list Antigravity models")
		return
	}
	// Read live colored screen once to verify idle + empty input AND learn current effort.
	sctx, scancel := context.WithTimeout(ctx, 10*time.Second)
	rawAnsi, paneCols, _, err := s.readAgyColorScreenWithCols(sctx, sess, pane, socket)
	scancel()
	if err != nil {
		if errors.Is(err, sshx.ErrBusy) {
			*reason = "ssh_channels_busy"
			writeSSHChannelsBusy(w)
			return
		}
		*reason = "cannot_verify"
		writeError(w, http.StatusConflict, "cannot_verify", "could not read Antigravity's screen: nothing sent")
		return
	}
	if sd, _, _, okSurvey := agyDetectFeedbackSurveyFromRaw(rawAnsi, paneCols); okSurvey {
		if newRaw, newCols, skipped := s.autoSkipAgySurveyIfPresent(ctx, sess, pane, socket, pid, start, sid, "", rawAnsi, paneCols, nil); skipped {
			rawAnsi, paneCols = newRaw, newCols
		} else {
			*outcome, *reason = "refused", "proactive_feedback"
			writeErrorExtra(w, http.StatusConflict, "proactive_feedback", "Antigravity CLI is showing an experience survey; skip it to continue.", map[string]any{
				"survey_digest": sd,
			})
			return
		}
	}
	plain := panelSGR.ReplaceAllString(strings.NewReplacer("\x00", "", "\r", "").Replace(string(rawAnsi)), "")
	if ierr := agyIdleInputColorWithCols(string(rawAnsi), paneCols); ierr != nil && !errors.Is(ierr, errAgyModePrompt) {
		switch {
		case errors.Is(ierr, errAgyAsks):
			*outcome, *reason = "refused", "agent_waiting"
			writeError(w, http.StatusConflict, "agent_waiting", "it waits for an answer, or has a dialog open: answer it first")
		case errors.Is(ierr, errAgyPicker):
			*outcome, *reason = "refused", "picker"
			writeError(w, http.StatusConflict, "picker", "an interactive panel is open in the terminal")
		case errors.Is(ierr, errDraft):
			*outcome, *reason = "refused", "draft"
			writeError(w, http.StatusConflict, "draft", "its input holds text: clear it in the terminal first")
		default:
			*outcome, *reason = "refused", "cannot_verify"
			writeError(w, http.StatusConflict, "cannot_verify", "could not see Antigravity's input box: nothing sent")
		}
		return
	}
	digest, okBox := agyBoxDigestWithCols(rawAnsi, paneCols)
	if !okBox || digest == "" {
		*outcome, *reason = "refused", "cannot_verify"
		writeError(w, http.StatusConflict, "cannot_verify", "could not verify Antigravity's input box: nothing sent")
		return
	}
	_, curEffort := agyStatusModelEffort(plain)

	variant, groupDisp, found := resolveAgyModelID(groups, target, effort, curEffort)
	if !found || !isAgyModelID(variant.id) {
		*outcome, *reason = "refused", "no_such_model"
		writeError(w, http.StatusBadRequest, "bad_request", "no such Antigravity model or effort")
		return
	}

	s.runAgySlashSwitch(w, ctx, sess, pane, socket, pid, start, sid, digest, "/model "+variant.id, func(scr string) (done bool, failMsg string) {
		mDisp, mEff := agyStatusModelEffort(scr)
		if mDisp != "" && (strings.EqualFold(mDisp, groupDisp) || strings.EqualFold(mDisp, variant.display)) &&
			(variant.effort == "" || mEff == variant.effort) {
			return true, ""
		}
		if set := agyModelSetResult(scr); set != "" && strings.EqualFold(set, variant.display) {
			return true, ""
		}
		return false, ""
	}, variant.id, variant.effort, outcome, reason)
}

func (s *Server) convoAgyEffort(w http.ResponseWriter, ctx context.Context, sess *term.Session, pane, socket string, pid, start int64, sid, level string, outcome, reason *string, release func()) {
	if norm := agyNormalizeEffort(level); norm != "" {
		level = norm
	}
	if !agyEffortLevelOK(level) {
		release()
		*outcome, *reason = "refused", "no_such_effort"
		writeError(w, http.StatusBadRequest, "bad_request", "no such effort level")
		return
	}
	doneLock, ok := agySettingsTurn(ctx, sess.HostID)
	if !ok {
		release()
		*reason = "busy"
		writeError(w, http.StatusTooManyRequests, "busy", "another Antigravity model switch is under way")
		return
	}
	defer func() { doneLock(); release() }()

	sctx, scancel := context.WithTimeout(ctx, 10*time.Second)
	rawAnsi, paneCols, _, err := s.readAgyColorScreenWithCols(sctx, sess, pane, socket)
	scancel()
	if err != nil {
		if errors.Is(err, sshx.ErrBusy) {
			*reason = "ssh_channels_busy"
			writeSSHChannelsBusy(w)
			return
		}
		*reason = "cannot_verify"
		writeError(w, http.StatusConflict, "cannot_verify", "could not read Antigravity's screen: nothing sent")
		return
	}
	if sd, _, _, okSurvey := agyDetectFeedbackSurveyFromRaw(rawAnsi, paneCols); okSurvey {
		if newRaw, newCols, skipped := s.autoSkipAgySurveyIfPresent(ctx, sess, pane, socket, pid, start, sid, "", rawAnsi, paneCols, nil); skipped {
			rawAnsi, paneCols = newRaw, newCols
		} else {
			*outcome, *reason = "refused", "proactive_feedback"
			writeErrorExtra(w, http.StatusConflict, "proactive_feedback", "Antigravity CLI is showing an experience survey; skip it to continue.", map[string]any{
				"survey_digest": sd,
			})
			return
		}
	}
	plain := panelSGR.ReplaceAllString(strings.NewReplacer("\x00", "", "\r", "").Replace(string(rawAnsi)), "")
	if ierr := agyIdleInputColorWithCols(string(rawAnsi), paneCols); ierr != nil && !errors.Is(ierr, errAgyModePrompt) {
		switch {
		case errors.Is(ierr, errAgyAsks):
			*outcome, *reason = "refused", "agent_waiting"
			writeError(w, http.StatusConflict, "agent_waiting", "it waits for an answer, or has a dialog open: answer it first")
		case errors.Is(ierr, errAgyPicker):
			*outcome, *reason = "refused", "picker"
			writeError(w, http.StatusConflict, "picker", "an interactive panel is open in the terminal")
		case errors.Is(ierr, errDraft):
			*outcome, *reason = "refused", "draft"
			writeError(w, http.StatusConflict, "draft", "its input holds text: clear it in the terminal first")
		default:
			*outcome, *reason = "refused", "cannot_verify"
			writeError(w, http.StatusConflict, "cannot_verify", "could not see Antigravity's input box: nothing sent")
		}
		return
	}
	digest, okBox := agyBoxDigestWithCols(rawAnsi, paneCols)
	if !okBox || digest == "" {
		*outcome, *reason = "refused", "cannot_verify"
		writeError(w, http.StatusConflict, "cannot_verify", "could not verify Antigravity's input box: nothing sent")
		return
	}

	beforeNo := strings.Count(plain, `has no "`+level+`" effort`)
	s.runAgySlashSwitch(w, ctx, sess, pane, socket, pid, start, sid, digest, "/effort "+level, func(scr string) (done bool, failMsg string) {
		plain := panelSGR.ReplaceAllString(scr, "")
		if strings.Count(plain, `has no "`+level+`" effort`) > beforeNo {
			if _, unsup := agyEffortSetResult(plain); unsup != "" {
				return false, unsup
			}
			return false, `this model does not support "` + level + `" effort`
		}
		if _, mEff := agyStatusModelEffort(plain); mEff == level {
			return true, ""
		}
		if setTo, _ := agyEffortSetResult(plain); setTo == level {
			return true, ""
		}
		return false, ""
	}, "", level, outcome, reason)
}

func (s *Server) runAgySlashSwitch(
	w http.ResponseWriter, ctx context.Context, sess *term.Session,
	pane, socket string, pid, start int64, sid, digest, slashCmd string,
	check func(screen string) (done bool, failMsg string),
	resModel, resEffort string, outcome, reason *string,
) {
	// Snapshot ~/.gemini/antigravity-cli/settings.json "model" before typing.
	rctx, rcancel := context.WithTimeout(ctx, 10*time.Second)
	saved, none, err := readAgySettings(rctx, sess)
	rcancel()
	was, had, perr := settingsModel(saved, none)
	if errors.Is(err, sshx.ErrBusy) {
		*reason = "ssh_channels_busy"
		writeSSHChannelsBusy(w)
		return
	}
	if err != nil || perr != nil {
		*reason = "settings"
		writeError(w, http.StatusBadGateway, "settings", "Antigravity's settings could not be read: nothing done")
		return
	}

	restore := func() (changed bool, rerr error) {
		ctx2, cancel2 := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel2()
		for try := 0; try < 2; try++ {
			now, gone, err := readAgySettings(ctx2, sess)
			if err != nil {
				return true, err
			}
			cur, has, err := settingsModel(now, gone)
			if err != nil {
				return true, err
			}
			if has == had && (!has || jsonSame(cur, was)) {
				return changed, nil
			}
			changed = true
			if gone {
				return true, errors.New("settings file is gone")
			}
			fixed, err := withModel(now, was, had)
			if err != nil {
				return true, err
			}
			_, werr := sshx.Exec(ctx2, sess.Client(), agySettingsWriteCommand(now, fixed), 4096, sshx.ExecOptions{Stdin: bytes.NewReader(fixed), Interactive: true, AwaitSlot: 2 * time.Second})
			var exitErr *sshx.ExitError
			if errors.As(werr, &exitErr) && exitErr.Status == 9 {
				continue
			}
			if werr != nil {
				return true, werr
			}
			return true, nil
		}
		return true, errors.New("settings kept changing")
	}

	// Send the slash command through the standard afree:<digest> gate.
	perfWhat := "effort"
	if resModel != "" {
		perfWhat = "model"
	}
	var refusalMeta *gatedRefusalMeta
	_, err = s.runGated(ctx, sess, gatedReq{
		Gate:       "afree:" + digest,
		Mode:       sess.CurrentPersistence(),
		Session:    sess.CurrentTmuxSession(),
		Pane:       pane,
		Socket:     socket,
		PID:        pid,
		Start:      start,
		SID:        sid,
		Text:       slashCmd,
		MaxOut:     sendOut,
		AwaitSlot:  pressSlotWait("model"),
		RefusalOut: &refusalMeta,
		What:       perfWhat,
	})
	var exitErr *sshx.ExitError
	switch {
	case err == nil:
	case errors.Is(err, gw.ErrUnknownResult):
		if ctx.Err() == nil {
			if _, rerr := restore(); rerr != nil {
				defaultChanged.Store(sess.ID, time.Now())
				*outcome, *reason = "default_changed", "default_changed"
				writeError(w, http.StatusInternalServerError, "default_changed", "Antigravity's default model in settings.json changed and could not be restored")
				return
			}
		}
		*outcome, *reason = "unknown", "corrald_unknown_result"
		writeCorraldUnknownResult(w)
		return
	case errors.Is(err, sshx.ErrBusy):
		*reason = "ssh_channels_busy"
		writeSSHChannelsBusy(w)
		return
	case errors.As(err, &exitErr) && exitErr.Status == exitCheckFailed:
		*reason = "check_failed"
		writeError(w, http.StatusConflict, "check_failed", "could not verify the agent in this pane; nothing was sent")
		return
	case errors.As(err, &exitErr) && (exitErr.Status == exitCheckFailedTyped || exitErr.Status == exitPartialSent || exitErr.Status == 5):
		stage := gatedErrorStage(err, refusalMeta)
		// Restore Antigravity's default model ONLY if the submitting key may
		// have been sent (stage == "after_enter" or partial_sent). Before the
		// submitting key (after_type / before_enter), Antigravity cannot have
		// rewritten settings.json, so skip restore just like exit 22.
		if ctx.Err() == nil && (exitErr.Status == exitPartialSent || stage == "after_enter") {
			if _, rerr := restore(); rerr != nil {
				defaultChanged.Store(sess.ID, time.Now())
				*outcome, *reason = "default_changed", "default_changed"
				writeError(w, http.StatusInternalServerError, "default_changed", "Antigravity's default model in settings.json changed and could not be restored")
				return
			}
		}
		*outcome, *reason = "unknown", "typed_check_failed"
		writeTypedCheckFailed(w, stage, "input was already typed into the pane, but the agent could not be verified before submitting; check the terminal")
		return
	case errors.As(err, &exitErr) && exitErr.Status == 3:
		*reason = "agent_changed"
		writeError(w, http.StatusConflict, "agent_changed", "that pane no longer runs this agent")
		return
	case errors.As(err, &exitErr) && exitErr.Status == 9:
		*reason = "agent_waiting"
		writeError(w, http.StatusConflict, "agent_waiting", "it waits for an answer, or has a dialog open: answer it first")
		return
	default:
		*reason = "send_failed"
		writeError(w, http.StatusBadGateway, "send_failed", "could not send command to Antigravity")
		return
	}

	// Poll the live status bar / confirmation line for up to ~3.5s.
	confirmed := false
	var failMsg string
	deadline := time.Now().Add(3500 * time.Millisecond)
poll:
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			break poll
		case <-time.After(200 * time.Millisecond):
		}
		pctx, pcancel := context.WithTimeout(ctx, 5*time.Second)
		// Fast 200ms confirmation poll inside the 3.5s deadline: intentionally
		// AwaitSlot: 0 so a busy connection skips this tick and retries on the
		// next iteration instead of burning 2s of the confirmation window.
		scrRes, serr := sshx.Exec(pctx, sess.Client(), agyScreenForSession(sess, pane, socket), 512<<10, sshx.ExecOptions{Interactive: true})
		scr, _ := s.unwrapAndNoteAgyScreen(sess, pane, scrRes.Out)
		pcancel()
		if serr != nil {
			continue
		}
		ok, bad := check(string(scr))
		if bad != "" {
			failMsg = bad
			break
		}
		if ok {
			confirmed = true
			break
		}
	}

	restored, rerr := restore()
	if rerr != nil {
		defaultChanged.Store(sess.ID, time.Now())
		*outcome, *reason = "default_changed", "default_changed"
		writeError(w, http.StatusInternalServerError, "default_changed", "Antigravity's default model in settings.json changed and could not be restored")
		return
	}
	if failMsg != "" {
		*outcome, *reason = "refused", "unsupported"
		writeError(w, http.StatusConflict, "unsupported", failMsg)
		return
	}
	*outcome = "switched"
	resp := map[string]any{"ok": true}
	if resModel != "" {
		resp["model"] = resModel
	}
	if resEffort != "" {
		resp["effort"] = resEffort
	}
	if restored {
		resp["restored"] = true
	}
	if !confirmed {
		resp["unconfirmed"] = true
	}
	writeJSON(w, http.StatusOK, resp)
}
