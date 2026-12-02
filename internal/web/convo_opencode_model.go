package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/term"
)

// OpenCode 2 mode, model, and reasoning-variant switching via the local
// `opencode api` HTTP API surface:
//   - GET  /api/model                      -> list models + reasoning variants
//   - GET  /api/provider                   -> list connected/configured providers
//   - GET  /api/session/{id}               -> current session agent & model ref
//   - POST /api/session/{id}/agent         -> switch primary agent ("build" | "plan")
//   - POST /api/session/{id}/model         -> switch model & optional variant

var (
	ocModes      = map[string]bool{"build": true, "plan": true}
	ocProviderRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	ocModelIDRe  = regexp.MustCompile(`^[A-Za-z0-9._:/-]{1,120}$`)
	ocVariantRe  = regexp.MustCompile(`^(?:default|none|minimal|low|medium|high|xhigh|max)$`)

	ocSettleTries = 5
	ocSettleGap   = 350 * time.Millisecond

	maxOCPickerMove  = 20
	maxOCCleanupStep = 4

	errOCPickerStuck = errors.New("could not close OpenCode's model picker; please check the terminal")

	ocColSplitRe    = regexp.MustCompile(`\s{2,}`)
	ocHeaderModelRe = regexp.MustCompile(`(?i)\b(?:select|switch)\s+model\b`)
	ocHeaderEscRe   = regexp.MustCompile(`(?i)\besc\b`)
)

const (
	ocModelCacheTTL = 10 * time.Minute
)

type ocModelItem struct {
	ID         string   `json:"id"`
	ProviderID string   `json:"providerID"`
	Name       string   `json:"name"`
	Variants   []string `json:"variants,omitempty"`
}

type ocModelCacheEntry struct {
	at            time.Time
	providers     map[string]bool
	providerNames map[string]string
	models        []ocModelItem
}

type storedOCModelCache struct {
	Providers     []string          `json:"providers,omitempty"`
	ProviderNames map[string]string `json:"provider_names,omitempty"`
	Models        []ocModelItem     `json:"models"`
}

func ocModelStoreKey(hostID int64) string {
	return "opencode:" + strconv.FormatInt(hostID, 10)
}

var ocModelCache = struct {
	mu sync.Mutex
	m  map[int64]ocModelCacheEntry
}{m: map[int64]ocModelCacheEntry{}}

func ocAPICommand(method, path, body string) string {
	cmd := `PATH="$HOME/.opencode/bin:$HOME/.local/bin:$HOME/bin:/usr/local/bin:$PATH" opencode api ` +
		sshx.QuoteShell(method) + ` ` + sshx.QuoteShell(path)
	if body != "" {
		cmd += ` -d ` + sshx.QuoteShell(body)
	}
	return cmd
}

const ocDefaultModelScript = "import json, os, re, sys\n" + ocCfgModelPy + "m = cfg_model(sys.argv[1] if len(sys.argv) > 1 else '')\nif m:\n    sys.stdout.write(m + '\\n')\n"

// ocDefaultModelCommand parses OpenCode's config file on the host with
// python3 -I and prints only the configured default model ("provider/model",
// <= 200 chars) so credentials/apiKeys in opencode.json are never returned to
// the gateway. Fixed script; only cwd is quoted.
func ocDefaultModelCommand(cwd string) string {
	sh := `command -v python3 >/dev/null 2>&1 || exit 3
exec python3 -I -c ` + sshx.QuoteShell(ocDefaultModelScript) + ` "$1"`
	return "sh -c " + sshx.QuoteShell(sh) + " corral " + sshx.QuoteShell(cwd)
}

func (s *Server) readOpenCodeDefaultModel(ctx context.Context, sess *term.Session, cwd string) string {
	rctx, rcancel := context.WithTimeout(ctx, 5*time.Second)
	defer rcancel()
	res, err := sshx.Exec(rctx, sess.Client(), ocDefaultModelCommand(cwd), 256, sshx.ExecOptions{})
	if err != nil {
		return ""
	}
	p, id, ok := splitOpenCodeModelRef(strings.TrimSpace(string(res.Out)))
	if !ok {
		return ""
	}
	return p + "/" + id
}

func parseOpenCodeProviders(raw []byte) map[string]bool {
	provs, _ := parseOpenCodeProvidersInfo(raw)
	return provs
}

func parseOpenCodeProvidersInfo(raw []byte) (map[string]bool, map[string]string) {
	var wrap struct {
		Data []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"data"`
	}
	out := map[string]bool{}
	names := map[string]string{}
	if json.Unmarshal(raw, &wrap) == nil {
		for _, p := range wrap.Data {
			if p.ID != "" {
				out[p.ID] = true
				if n := strings.TrimSpace(p.Name); n != "" {
					names[p.ID] = n
				}
			}
		}
	}
	return out, names
}

func parseOpenCodeModels(raw []byte) []ocModelItem {
	var wrap struct {
		Data []struct {
			ID         string `json:"id"`
			ProviderID string `json:"providerID"`
			Name       string `json:"name"`
			Variants   []struct {
				ID string `json:"id"`
			} `json:"variants"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &wrap) != nil {
		return nil
	}
	out := make([]ocModelItem, 0, len(wrap.Data))
	seen := map[string]bool{}
	for _, m := range wrap.Data {
		if m.ID == "" || m.ProviderID == "" {
			continue
		}
		full := m.ProviderID + "/" + m.ID
		if seen[full] {
			continue
		}
		seen[full] = true
		var vars []string
		for _, v := range m.Variants {
			id := strings.ToLower(strings.TrimSpace(v.ID))
			if id != "" && ocVariantRe.MatchString(id) && !slices.Contains(vars, id) {
				vars = append(vars, id)
			}
		}
		out = append(out, ocModelItem{
			ID:         m.ID,
			ProviderID: m.ProviderID,
			Name:       strings.TrimSpace(m.Name),
			Variants:   vars,
		})
	}
	return out
}

type ocSessionRef struct {
	Agent      string
	ProviderID string
	ModelID    string
	Variant    string
}

func parseOpenCodeSession(raw []byte) (ocSessionRef, bool) {
	var wrap struct {
		Data struct {
			Agent string `json:"agent"`
			Model *struct {
				ID         string `json:"id"`
				ProviderID string `json:"providerID"`
				Variant    string `json:"variant"`
			} `json:"model"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &wrap) != nil {
		return ocSessionRef{}, false
	}
	ref := ocSessionRef{Agent: wrap.Data.Agent}
	if wrap.Data.Model != nil {
		ref.ProviderID = wrap.Data.Model.ProviderID
		ref.ModelID = wrap.Data.Model.ID
		ref.Variant = wrap.Data.Model.Variant
	}
	return ref, true
}

func splitOpenCodeModelRef(target string) (providerID, modelID string, ok bool) {
	t := strings.TrimSpace(target)
	i := strings.IndexByte(t, '/')
	if i <= 0 || i == len(t)-1 {
		return "", "", false
	}
	p, id := t[:i], t[i+1:]
	if !ocProviderRe.MatchString(p) || !ocModelIDRe.MatchString(id) {
		return "", "", false
	}
	return p, id, true
}

// ocModelOpts formats OpenCode models for Corral's model picker, keeping the
// current session's provider and OpenCode Go / OpenCode models at the top so
// the list stays focused and easy to pick from.
func ocModelOpts(models []ocModelItem, providers map[string]bool, cur ocSessionRef) []modelOpt {
	curFull := ""
	if cur.ProviderID != "" && cur.ModelID != "" {
		curFull = cur.ProviderID + "/" + cur.ModelID
	}
	rank := func(prov string) int {
		switch {
		case cur.ProviderID != "" && prov == cur.ProviderID:
			return 0
		case prov == "opencode-go":
			return 1
		case prov == "opencode":
			return 2
		case providers[prov]:
			return 3
		default:
			return 4
		}
	}
	// Include models from connected providers or the current session's provider.
	// If provider list was empty, keep all models.
	filtered := make([]ocModelItem, 0, len(models))
	for _, m := range models {
		if len(providers) > 0 && !providers[m.ProviderID] && m.ProviderID != cur.ProviderID {
			continue
		}
		// Keep openrouter out unless the session itself is already on openrouter
		// (openrouter exposes 300+ models and would drown out opencode-go/devin).
		if m.ProviderID == "openrouter" && cur.ProviderID != "openrouter" {
			continue
		}
		filtered = append(filtered, m)
	}
	if len(filtered) == 0 {
		filtered = append(filtered, models...)
	}
	slices.SortStableFunc(filtered, func(a, b ocModelItem) int {
		ra, rb := rank(a.ProviderID), rank(b.ProviderID)
		if ra != rb {
			return ra - rb
		}
		return strings.Compare(strings.ToLower(a.Name+" "+a.ID), strings.ToLower(b.Name+" "+b.ID))
	})
	if len(filtered) > 80 {
		filtered = filtered[:80]
	}
	opts := make([]modelOpt, 0, len(filtered)+1)
	seenCur := false
	for _, m := range filtered {
		full := m.ProviderID + "/" + m.ID
		isCur := curFull != "" && strings.EqualFold(full, curFull)
		if isCur {
			seenCur = true
		}
		desc := m.Name
		if desc == "" {
			desc = m.ProviderID
		}
		opts = append(opts, modelOpt{
			Label:   full,
			Desc:    desc,
			Current: isCur,
			Efforts: m.Variants,
		})
	}
	if curFull != "" && !seenCur {
		opts = append([]modelOpt{{Label: curFull, Desc: cur.ProviderID, Current: true}}, opts...)
	}
	return opts
}

func (s *Server) ocFetchModels(ctx context.Context, sess *term.Session) ([]ocModelItem, map[string]bool, error) {
	ocModelCache.mu.Lock()
	ent, ok := ocModelCache.m[sess.HostID]
	ocModelCache.mu.Unlock()
	if ok && time.Since(ent.at) < ocModelCacheTTL && len(ent.models) > 0 {
		return ent.models, ent.providers, nil
	}
	mctx, mcancel := context.WithTimeout(ctx, 10*time.Second)
	defer mcancel()
	mRes, err := sshx.Exec(mctx, sess.Client(), ocAPICommand("GET", "/api/model", ""), 2<<20, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
	if err != nil {
		return nil, nil, err
	}
	models := parseOpenCodeModels(mRes.Out)
	pRes, perr := sshx.Exec(mctx, sess.Client(), ocAPICommand("GET", "/api/provider", ""), 256<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
	var provs map[string]bool
	var provNames map[string]string
	if perr == nil {
		provs, provNames = parseOpenCodeProvidersInfo(pRes.Out)
	}
	if len(models) > 0 {
		now := time.Now()
		ocModelCache.mu.Lock()
		ocModelCache.m[sess.HostID] = ocModelCacheEntry{at: now, providers: provs, providerNames: provNames, models: models}
		ocModelCache.mu.Unlock()
		if s.store != nil && sess.HostID > 0 {
			var pList []string
			for p := range provs {
				pList = append(pList, p)
			}
			slices.Sort(pList)
			if raw, jerr := json.Marshal(storedOCModelCache{Providers: pList, ProviderNames: provNames, Models: models}); jerr == nil {
				_ = s.store.PutModelList(context.WithoutCancel(ctx), ocModelStoreKey(sess.HostID), now.Unix(), raw)
			}
		}
	}
	return models, provs, nil
}

func (s *Server) ocProviderName(ctx context.Context, hostID int64, providerID string) string {
	if hostID <= 0 || providerID == "" {
		return ""
	}
	ocModelCache.mu.Lock()
	ent, ok := ocModelCache.m[hostID]
	ocModelCache.mu.Unlock()
	if ok && ent.providerNames != nil {
		if n := ent.providerNames[providerID]; n != "" {
			return n
		}
	}
	if s != nil && s.store != nil {
		if _, raw, found, err := s.store.ModelList(ctx, ocModelStoreKey(hostID)); err == nil && found {
			var stored storedOCModelCache
			if json.Unmarshal(raw, &stored) == nil && stored.ProviderNames != nil {
				if n := stored.ProviderNames[providerID]; n != "" {
					return n
				}
			}
		}
	}
	return ""
}

func (s *Server) ocReadSessionRef(ctx context.Context, sess *term.Session, sid string) (ocSessionRef, error) {
	sctx, scancel := context.WithTimeout(ctx, 6*time.Second)
	defer scancel()
	sRes, err := sshx.Exec(sctx, sess.Client(), ocAPICommand("GET", "/api/session/"+sid, ""), 256<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
	if err != nil {
		return ocSessionRef{}, err
	}
	ref, _ := parseOpenCodeSession(sRes.Out)
	return ref, nil
}

func (s *Server) convoOpenCodeMode(w http.ResponseWriter, ctx context.Context, sess *term.Session, sid, target string, outcome, reason *string, release func()) {
	defer release()
	if !ocSessionID.MatchString(sid) || !ocModes[target] {
		*reason = "bad_request"
		writeError(w, http.StatusBadRequest, "bad_request", "invalid OpenCode session or mode")
		return
	}
	body, _ := json.Marshal(map[string]string{"agent": target})
	rctx, rcancel := context.WithTimeout(ctx, 8*time.Second)
	defer rcancel()
	if _, err := sshx.Exec(rctx, sess.Client(), ocAPICommand("POST", "/api/session/"+sid+"/agent", string(body)), 64<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second}); err != nil {
		if errors.Is(err, sshx.ErrBusy) {
			*reason = "ssh_channels_busy"
			writeSSHChannelsBusy(w)
			return
		}
		*reason = "host_error"
		writeError(w, http.StatusBadGateway, "host_error", "failed to switch OpenCode mode")
		return
	}
	*outcome = "typed"
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "mode": target})
}

func (s *Server) ocCachedModels(ctx context.Context, hostID int64) ([]ocModelItem, map[string]bool) {
	if hostID <= 0 {
		return nil, nil
	}
	ocModelCache.mu.Lock()
	ent, ok := ocModelCache.m[hostID]
	ocModelCache.mu.Unlock()
	if ok && time.Since(ent.at) < ocModelCacheTTL && len(ent.models) > 0 {
		return ent.models, ent.providers
	}
	if s == nil || s.store == nil {
		return nil, nil
	}
	atUnix, raw, found, err := s.store.ModelList(ctx, ocModelStoreKey(hostID))
	if err != nil || !found || time.Since(time.Unix(atUnix, 0)) >= lineListFor {
		return nil, nil
	}
	var stored storedOCModelCache
	if json.Unmarshal(raw, &stored) != nil || len(stored.Models) == 0 {
		return nil, nil
	}
	provs := make(map[string]bool, len(stored.Providers))
	for _, p := range stored.Providers {
		provs[p] = true
	}
	return stored.Models, provs
}

func normalizeOCName(s string) string {
	s = strings.NewReplacer("-", " ", "_", " ", "/", " ").Replace(strings.TrimSpace(s))
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

// ocMatchScreenModel maps the model text from OpenCode 2's status line
// (e.g. "DeepSeek V4.1 Flash 1017 OpenCode Go") to a known catalog entry.
func ocMatchScreenModel(rawModel string, models []ocModelItem, provs map[string]bool) (ocModelItem, bool) {
	raw := strings.TrimSpace(rawModel)
	if raw == "" || len(models) == 0 {
		return ocModelItem{}, false
	}
	if p, id, ok := splitOpenCodeModelRef(raw); ok {
		for _, m := range models {
			if strings.EqualFold(m.ProviderID, p) && strings.EqualFold(m.ID, id) {
				return m, true
			}
		}
	}
	lowRaw := strings.ToLower(raw)
	normRaw := normalizeOCName(raw)
	var best ocModelItem
	bestScore := -1
	for _, m := range models {
		name := strings.TrimSpace(m.Name)
		lowName := strings.ToLower(name)
		normName := normalizeOCName(name)
		normProv := normalizeOCName(m.ProviderID)
		normID := normalizeOCName(m.ID)
		score := -1
		switch {
		case name != "" && lowRaw == lowName:
			score = 1000 + len(name)
		case normName != "" && normProv != "" && normRaw == normName+" "+normProv:
			score = 1200 + len(normName)
		case normName != "" && strings.HasPrefix(normRaw, normName+" "):
			rest := strings.TrimSpace(strings.TrimPrefix(normRaw, normName+" "))
			if normProv != "" && (rest == normProv || strings.HasPrefix(rest, normProv) || strings.HasPrefix(normProv, rest)) {
				score = 1100 + len(normName)
			} else {
				score = 500 + len(normName)
			}
		case normID != "" && (normRaw == normID || normRaw == normID+" "+normProv):
			score = 900 + len(normID)
		}
		if score < 0 {
			continue
		}
		if provs[m.ProviderID] {
			score += 50
		}
		if score > bestScore {
			bestScore = score
			best = m
		}
	}
	return best, bestScore >= 0
}

func ocCleanScreenModel(rawModel string) string {
	s := strings.TrimSpace(rawModel)
	for _, suf := range []string{" OpenCode Go", " OpenCode Zen", " OpenCode"} {
		if len(s) > len(suf) && strings.EqualFold(s[len(s)-len(suf):], suf) {
			return strings.TrimSpace(s[:len(s)-len(suf)])
		}
	}
	return s
}

func (s *Server) ocResolveScreenModel(ctx context.Context, hostID int64, rawModel string) string {
	models, provs := s.ocCachedModels(ctx, hostID)
	if m, ok := ocMatchScreenModel(rawModel, models, provs); ok {
		return m.ProviderID + "/" + m.ID
	}
	return ocCleanScreenModel(rawModel)
}

func (s *Server) convoOpenCodeModels(w http.ResponseWriter, ctx context.Context, sess *term.Session, pane, sid, cwd string, outcome, reason *string, release func()) {
	defer release()
	if !ocSessionID.MatchString(sid) && sid != convoNoSession {
		*reason = "bad_request"
		writeError(w, http.StatusBadRequest, "bad_request", "invalid OpenCode session")
		return
	}
	models, provs, err := s.ocFetchModels(ctx, sess)
	if errors.Is(err, sshx.ErrBusy) {
		*reason = "ssh_channels_busy"
		writeSSHChannelsBusy(w)
		return
	}
	if err != nil || len(models) == 0 {
		*reason = "no_models"
		writeError(w, http.StatusBadGateway, "host_error", "could not list OpenCode models")
		return
	}
	var cur ocSessionRef
	if ocSessionID.MatchString(sid) {
		cur, _ = s.ocReadSessionRef(ctx, sess, sid)
	}
	if (cur.ProviderID == "" || cur.ModelID == "") && sid == convoNoSession && pane != "" {
		if scr, ok := s.readFreshAgentScreen(ctx, sess, &convoBind{Agent: "opencode", Pane: pane}); ok && scr != "" {
			if _, rawModel, eff := ocScreenModelEffort(scr); rawModel != "" {
				if m, matched := ocMatchScreenModel(rawModel, models, provs); matched {
					cur.ProviderID, cur.ModelID, cur.Variant = m.ProviderID, m.ID, eff
				}
			}
		}
	}
	if cur.ProviderID == "" || cur.ModelID == "" {
		if dm := s.readOpenCodeDefaultModel(ctx, sess, cwd); dm != "" {
			if p, id, ok := splitOpenCodeModelRef(dm); ok {
				cur.ProviderID, cur.ModelID = p, id
			}
		}
	}
	*outcome = "typed"
	writeJSON(w, http.StatusOK, map[string]any{"models": ocModelOpts(models, provs, cur)})
}

type ocModelTarget struct {
	ProviderID   string
	ProviderName string
	ModelID      string
	Name         string
	Query        string
}

type ocPickerRow struct {
	Name     string
	Provider string
	Current  bool
	Selected bool
}

type ocModelPicker struct {
	Open        bool
	Query       string
	Rows        []ocPickerRow
	Selected    int
	CursorKnown bool
	NoResults   bool
}

type ocModelIO struct {
	look    func() (screen, digest string, err error)
	command func(text, boxDigest string) error    // gated with ofree:<boxDigest> (submits with Enter)
	typeRaw func(text, screenDigest string) error // gated with look:<screenDigest> (paste filter text without Enter)
	key     func(key, digest string) error        // gated with look:<screenDigest> (or ofree:<boxDigest> for ctrl+t)
}

func (io ocModelIO) settle(ok func(string) bool) (string, string, error) {
	var scr, digest string
	var err error
	for i := 0; i < ocSettleTries; i++ {
		if i > 0 {
			time.Sleep(ocSettleGap)
		}
		if scr, digest, err = io.look(); err != nil || ok(scr) {
			return scr, digest, err
		}
	}
	return scr, digest, nil
}

func ocStripScreen(screen string) string {
	return sgr.ReplaceAllString(strings.NewReplacer("\x00", "", "\r", "").Replace(screen), "")
}

func normalizeOCSegment(s string) string {
	s = strings.NewReplacer("-", " ", "_", " ").Replace(strings.TrimSpace(s))
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

// ocProviderMatches strictly checks whether a displayed OpenCode provider
// label (e.g. "OpenCode Go", "Default / OpenCode", "Anthropic") refers to
// providerID / providerName. Never allows an empty provider label to match a
// non-empty providerID, and keeps "opencode" distinct from "opencode-go".
func ocProviderMatches(shownProv, providerID, providerName string) bool {
	wantID := normalizeOCSegment(providerID)
	wantName := normalizeOCSegment(providerName)
	if wantID == "" && wantName == "" {
		return true
	}
	shown := strings.TrimSpace(shownProv)
	if shown == "" {
		return false
	}
	full := normalizeOCSegment(shown)
	if full != "" && ((wantID != "" && full == wantID) || (wantName != "" && full == wantName)) {
		return true
	}
	// OpenCode displays the default built-in provider as "Default / OpenCode".
	if strings.Contains(shown, "/") {
		for _, seg := range strings.Split(shown, "/") {
			n := normalizeOCSegment(seg)
			if n == "" || n == "default" {
				continue
			}
			if (wantID != "" && n == wantID) || (wantName != "" && n == wantName) {
				return true
			}
		}
	}
	return false
}

// sliceRunes returns runes[start:end] clamped safely to [0, len(runes)].
func sliceRunes(s string, start, end int) string {
	r := []rune(s)
	if start < 0 {
		start = 0
	}
	if start >= len(r) {
		return ""
	}
	if end > len(r) {
		end = len(r)
	}
	if end <= start {
		return ""
	}
	return string(r[start:end])
}

// ocModalRowBGSig returns the dominant background/inverse SGR signature for
// visible characters inside rune columns [leftCol, rightCol) of an ANSI line.
func ocModalRowBGSig(rawLine string, leftCol, rightCol int) string {
	bg := ""
	inv := false
	col := 0
	counts := map[string]int{}
	s := rawLine
	for len(s) > 0 {
		if loc := sgr.FindStringIndex(s); loc != nil && loc[0] == 0 {
			params := strings.Split(strings.TrimSuffix(strings.TrimPrefix(s[:loc[1]], "\x1b["), "m"), ";")
			for i := 0; i < len(params); i++ {
				p := params[i]
				switch p {
				case "", "0":
					bg, inv = "", false
				case "7":
					inv = true
				case "27":
					inv = false
				case "49":
					bg = ""
				case "40", "41", "42", "43", "44", "45", "46", "47",
					"100", "101", "102", "103", "104", "105", "106", "107":
					bg = p
				case "48":
					if i+2 < len(params) && params[i+1] == "5" {
						bg = "48;5;" + params[i+2]
						i += 2
					} else if i+4 < len(params) && params[i+1] == "2" {
						bg = "48;2;" + params[i+2] + ";" + params[i+3] + ";" + params[i+4]
						i += 4
					}
				}
			}
			s = s[loc[1]:]
			continue
		}
		r, sz := utf8DecodeFirst(s)
		s = s[sz:]
		if col >= leftCol && col < rightCol && r != ' ' && r != '\t' {
			sig := bg
			if inv {
				sig += "|inv"
			}
			counts[sig]++
		}
		col++
	}
	bestSig := ""
	bestN := 0
	for sig, n := range counts {
		if n > bestN || (n == bestN && sig > bestSig) {
			bestSig, bestN = sig, n
		}
	}
	return bestSig
}

func utf8DecodeFirst(s string) (rune, int) {
	for _, r := range s {
		return r, len(string(r))
	}
	return 0, 0
}

var ocSectionHeaders = map[string]bool{
	"recent":                 true,
	"favorites":              true,
	"connect an integration": true,
	"opencode go":            true,
	"opencode":               true,
	"opencode zen":           true,
	"anthropic":              true,
	"openai":                 true,
	"google":                 true,
	"openrouter":             true,
	"devin":                  true,
	"deepseek":               true,
}

func isOCModalFooterLine(cell string) bool {
	low := strings.ToLower(strings.TrimSpace(cell))
	if low == "" {
		return false
	}
	return strings.Contains(low, "connect an integration") ||
		strings.Contains(low, "ctrl+a") ||
		(strings.Contains(low, "usage") && strings.Contains(low, "favorite"))
}

// parseOCModelPicker parses OpenCode 2's /models dialog from a plain or ANSI
// screen capture. Works even when the filtered modal is short enough that the
// bottom input box remains visible underneath (e.g. 4 filtered rows).
func parseOCModelPicker(screen string) ocModelPicker {
	cleanANSI := strings.NewReplacer("\x00", "", "\r", "").Replace(screen)
	hasANSI := strings.Contains(cleanANSI, "\x1b[")
	plain := sgr.ReplaceAllString(cleanANSI, "")
	for _, w := range ocAsking {
		if strings.Contains(plain, w) {
			return ocModelPicker{Selected: -1}
		}
	}
	plainLines := strings.Split(strings.TrimRight(plain, "\n"), "\n")
	rawLines := strings.Split(strings.TrimRight(cleanANSI, "\n"), "\n")
	useANSI := hasANSI && len(rawLines) == len(plainLines)

	headerIdx := -1
	leftCol, rightCol := 0, 0
	for i, line := range plainLines {
		mloc := ocHeaderModelRe.FindStringIndex(line)
		if mloc == nil {
			continue
		}
		eloc := ocHeaderEscRe.FindStringIndex(line[mloc[1]:])
		if eloc == nil {
			continue
		}
		titleCol := len([]rune(line[:mloc[0]]))
		escEnd := len([]rune(line[:mloc[1]+eloc[1]]))
		headerIdx = i
		leftCol = max(0, titleCol-3)
		rightCol = escEnd + 2
		break
	}
	if headerIdx < 0 || headerIdx+1 >= len(plainLines) {
		return ocModelPicker{Selected: -1}
	}

	footerIdx := -1
	for i := headerIdx + 2; i < len(plainLines) && i <= headerIdx+40; i++ {
		cell := sliceRunes(plainLines[i], leftCol, rightCol)
		if isOCModalFooterLine(cell) {
			footerIdx = i
			break
		}
	}
	// If no action-bar footer was found, accept an explicit "No results found" modal.
	if footerIdx < 0 {
		for i := headerIdx + 2; i < len(plainLines) && i <= headerIdx+12; i++ {
			low := strings.ToLower(strings.TrimSpace(sliceRunes(plainLines[i], leftCol, rightCol)))
			if strings.Contains(low, "no results") || strings.Contains(low, "no models found") {
				footerIdx = i + 1
				break
			}
		}
	}
	if footerIdx < 0 {
		return ocModelPicker{Selected: -1}
	}

	queryCell := strings.TrimSpace(sliceRunes(plainLines[headerIdx+1], leftCol, rightCol))
	query := queryCell
	if strings.EqualFold(query, "search") {
		query = ""
	}
	if strings.HasPrefix(strings.ToLower(query), "search:") {
		query = strings.TrimSpace(query[len("search:"):])
	}

	pk := ocModelPicker{
		Open:     true,
		Query:    query,
		Selected: -1,
	}

	type rawParsedRow struct {
		row    ocPickerRow
		lineNo int
	}
	var parsed []rawParsedRow
	curSection := ""
	explicitSelected := -1
	explicitCount := 0

	for i := headerIdx + 2; i < footerIdx; i++ {
		cell := strings.TrimSpace(sliceRunes(plainLines[i], leftCol, rightCol))
		if cell == "" {
			continue
		}
		low := strings.ToLower(cell)
		if strings.Contains(low, "no results") || strings.Contains(low, "no models found") {
			pk.NoResults = true
			continue
		}
		sel := false
		if strings.HasPrefix(cell, "›") || strings.HasPrefix(cell, "> ") {
			sel = true
			cell = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(cell, "›"), ">"))
		}
		cur := false
		if strings.HasPrefix(cell, "●") {
			cur = true
			cell = strings.TrimSpace(strings.TrimPrefix(cell, "●"))
		}
		if cell == "" {
			continue
		}
		parts := ocColSplitRe.Split(cell, -1)
		if len(parts) == 1 {
			if !cur && !sel && ocSectionHeaders[strings.ToLower(parts[0])] {
				if !strings.EqualFold(parts[0], "recent") && !strings.EqualFold(parts[0], "favorites") {
					curSection = parts[0]
				} else {
					curSection = ""
				}
				continue
			}
			// Single-column row (e.g. under a provider section header).
			parsed = append(parsed, rawParsedRow{
				row:    ocPickerRow{Name: parts[0], Provider: curSection, Current: cur, Selected: sel},
				lineNo: i,
			})
		} else {
			name := strings.TrimSpace(parts[0])
			right := strings.TrimSpace(parts[len(parts)-1])
			prov := right
			if strings.EqualFold(right, "free") {
				prov = curSection
			}
			parsed = append(parsed, rawParsedRow{
				row:    ocPickerRow{Name: name, Provider: prov, Current: cur, Selected: sel},
				lineNo: i,
			})
		}
		if sel {
			explicitSelected = len(parsed) - 1
			explicitCount++
		}
	}

	pk.Rows = make([]ocPickerRow, len(parsed))
	for i, pr := range parsed {
		pk.Rows[i] = pr.row
	}

	if explicitCount == 1 {
		pk.Selected = explicitSelected
		pk.CursorKnown = true
		return pk
	}

	// Detect ANSI highlight row inside modal columns.
	if useANSI && len(parsed) > 0 {
		headerBG := ocModalRowBGSig(rawLines[headerIdx], leftCol, rightCol)
		bgCounts := map[string]int{}
		rowBGs := make([]string, len(parsed))
		for i, pr := range parsed {
			sig := ocModalRowBGSig(rawLines[pr.lineNo], leftCol, rightCol)
			rowBGs[i] = sig
			bgCounts[sig]++
		}
		if len(parsed) == 1 {
			if rowBGs[0] != "" && rowBGs[0] != headerBG {
				pk.Selected = 0
				pk.Rows[0].Selected = true
				pk.CursorKnown = true
			}
		} else {
			// Find the majority/normal background (preferring headerBG when tied).
			normalBG := headerBG
			normalN := -1
			for sig, n := range bgCounts {
				if n > normalN || (n == normalN && sig == headerBG) {
					normalBG, normalN = sig, n
				}
			}
			hiIdx := -1
			hiCount := 0
			for i, sig := range rowBGs {
				if sig != normalBG {
					hiIdx = i
					hiCount++
				}
			}
			if hiCount == 1 && hiIdx >= 0 {
				pk.Selected = hiIdx
				pk.Rows[hiIdx].Selected = true
				pk.CursorKnown = true
			}
		}
	}
	return pk
}

// ocModelPickerOpen reports whether OpenCode 2's /models dialog is open on screen.
func ocModelPickerOpen(screen string) bool {
	return parseOCModelPicker(screen).Open
}

// ocRowMatchesTarget checks whether a parsed /models picker row matches BOTH
// the target model name and its target provider.
func ocRowMatchesTarget(row ocPickerRow, target ocModelTarget) bool {
	normRowName := normalizeOCSegment(row.Name)
	normTargetName := normalizeOCSegment(target.Name)
	normTargetID := normalizeOCSegment(target.ModelID)
	nameOK := (normTargetName != "" && normRowName == normTargetName) ||
		(normTargetID != "" && normRowName == normTargetID)
	if !nameOK {
		return false
	}
	if target.ProviderID != "" || target.ProviderName != "" {
		return ocProviderMatches(row.Provider, target.ProviderID, target.ProviderName)
	}
	return true
}

func findOCModelRow(pk ocModelPicker, target ocModelTarget) int {
	for i, r := range pk.Rows {
		if ocRowMatchesTarget(r, target) {
			return i
		}
	}
	return -1
}

// ocScreenMatchesTarget strictly verifies that OpenCode's idle status bar
// (with no /models modal open) displays BOTH the target model and its provider.
func ocScreenMatchesTarget(screen string, target ocModelTarget) (matched bool, effort string) {
	if ocModelPickerOpen(screen) {
		return false, ""
	}
	_, rawModel, eff := ocScreenModelEffort(screen)
	if rawModel == "" {
		return false, ""
	}
	if target.ProviderID != "" && target.ModelID != "" && strings.EqualFold(strings.TrimSpace(rawModel), target.ProviderID+"/"+target.ModelID) {
		return true, eff
	}
	normRaw := normalizeOCSegment(rawModel)
	normName := normalizeOCSegment(target.Name)
	normID := normalizeOCSegment(target.ModelID)

	var provRest string
	switch {
	case normName != "" && normRaw == normName:
		provRest = ""
	case normName != "" && strings.HasPrefix(normRaw, normName+" "):
		provRest = strings.TrimSpace(strings.TrimPrefix(normRaw, normName+" "))
	case normID != "" && normRaw == normID:
		provRest = ""
	case normID != "" && strings.HasPrefix(normRaw, normID+" "):
		provRest = strings.TrimSpace(strings.TrimPrefix(normRaw, normID+" "))
	default:
		return false, eff
	}
	if target.ProviderID != "" || target.ProviderName != "" {
		if !ocProviderMatches(provRest, target.ProviderID, target.ProviderName) {
			return false, eff
		}
	}
	return true, eff
}

// ocBuildPickerQuery builds the /models search query using ONLY the model name
// (never appending the provider name, because OpenCode's /models search box
// filters only by model name and returns "No results found" if provider is appended).
func ocBuildPickerQuery(target ocModelTarget) string {
	base := strings.TrimSpace(target.Name)
	if base == "" {
		base = strings.TrimSpace(target.ModelID)
	}
	var b strings.Builder
	for _, r := range base {
		if r >= 0x20 && r != 0x7f {
			b.WriteRune(r)
		}
	}
	q := strings.TrimSpace(b.String())
	if q == "" {
		q = target.ModelID
	}
	if len(q) > 64 {
		q = q[:64]
	}
	return q
}

// cleanupOC closes OpenCode's /models dialog with screen-digest-gated Escape
// presses and verifies via screen read that the dialog is actually closed and
// the prompt is idle again. If it cannot confirm closure, wraps errOCPickerStuck.
func cleanupOC(undo ocModelIO, origErr error) error {
	for step := 0; step < maxOCCleanupStep; step++ {
		scr, digest, lerr := undo.look()
		if lerr != nil {
			return fmt.Errorf("%w: %w", errOCPickerStuck, origErr)
		}
		if !ocModelPickerOpen(scr) && ocIdleInput(ocStripScreen(scr)) == nil {
			return origErr
		}
		if !ocModelPickerOpen(scr) {
			return fmt.Errorf("%w: %w", errOCPickerStuck, origErr)
		}
		if kerr := undo.key("esc", digest); kerr != nil {
			if screenRefused(kerr) {
				continue
			}
			return fmt.Errorf("%w: %w", errOCPickerStuck, origErr)
		}
		nextScr, nextDigest, serr := undo.settle(func(s string) bool {
			return !ocModelPickerOpen(s) || lookDigest([]byte(s)) != digest
		})
		if serr != nil {
			return fmt.Errorf("%w: %w", errOCPickerStuck, origErr)
		}
		if !ocModelPickerOpen(nextScr) && ocIdleInput(ocStripScreen(nextScr)) == nil {
			return origErr
		}
		if nextDigest == digest {
			return fmt.Errorf("%w: %w", errOCPickerStuck, origErr)
		}
	}
	if scr, _, lerr := undo.look(); lerr == nil && !ocModelPickerOpen(scr) && ocIdleInput(ocStripScreen(scr)) == nil {
		return origErr
	}
	return fmt.Errorf("%w: %w", errOCPickerStuck, origErr)
}

func ocModelPickerFlow(do, undo ocModelIO, target ocModelTarget, wantEffort string) (string, error) {
	scr, _, err := do.look()
	if err != nil {
		return "", err
	}
	if ocModelPickerOpen(scr) {
		return "", errScreen
	}
	plain := ocStripScreen(scr)
	if err := ocIdleInput(plain); err != nil {
		return "", err
	}
	boxDigest, ok := ocBoxDigest([]byte(plain))
	if !ok {
		return "", errScreen
	}
	out := func(e error) (string, error) {
		return "", cleanupOC(undo, e)
	}
	// Already strictly on the target model + provider? Skip opening /models.
	if matched, curEff := ocScreenMatchesTarget(scr, target); !matched {
		if err := do.command("/models", boxDigest); err != nil {
			return "", err
		}
		var digest string
		scr, digest, err = do.settle(ocModelPickerOpen)
		if err != nil {
			return out(err)
		}
		pk := parseOCModelPicker(scr)
		if !pk.Open {
			return out(errNoPicker)
		}
		q := target.Query
		if q == "" {
			q = ocBuildPickerQuery(target)
		}
		if err := do.typeRaw(q, digest); err != nil {
			return out(err)
		}
		scr, digest, err = do.settle(func(s string) bool {
			p := parseOCModelPicker(s)
			return p.Open && strings.EqualFold(p.Query, q) && (p.NoResults || findOCModelRow(p, target) >= 0)
		})
		if err != nil {
			return out(err)
		}
		pk = parseOCModelPicker(scr)
		if !pk.Open {
			return out(errScreen)
		}
		if pk.NoResults || findOCModelRow(pk, target) < 0 {
			return out(errNoModel)
		}
		if !pk.CursorKnown || pk.Selected < 0 || pk.Selected >= len(pk.Rows) {
			return out(errNoPicker)
		}
		for step := 0; step < maxOCPickerMove; step++ {
			wantIdx := findOCModelRow(pk, target)
			if wantIdx < 0 {
				return out(errNoModel)
			}
			if pk.Selected == wantIdx {
				break
			}
			key := "down"
			nextIdx := pk.Selected + 1
			if wantIdx < pk.Selected {
				key = "up"
				nextIdx = pk.Selected - 1
			}
			prevIdx := pk.Selected
			if err := do.key(key, digest); err != nil {
				return out(err)
			}
			scr, digest, err = do.settle(func(s string) bool {
				p := parseOCModelPicker(s)
				if !p.Open {
					return true
				}
				return p.CursorKnown && p.Selected != prevIdx
			})
			if err != nil {
				return out(err)
			}
			pk = parseOCModelPicker(scr)
			if !pk.Open || !pk.CursorKnown || pk.Selected != nextIdx || nextIdx >= len(pk.Rows) {
				return out(errNotThere)
			}
		}
		if !pk.Open || !pk.CursorKnown || pk.Selected < 0 || pk.Selected >= len(pk.Rows) || !ocRowMatchesTarget(pk.Rows[pk.Selected], target) {
			return out(errNotThere)
		}
		if err := do.key("enter", digest); err != nil {
			return out(err)
		}
		scr, _, err = do.settle(func(s string) bool {
			m, _ := ocScreenMatchesTarget(s, target)
			return m
		})
		if err != nil {
			return out(err)
		}
		if ocModelPickerOpen(scr) {
			return out(errNotTaken)
		}
		if matched, _ = ocScreenMatchesTarget(scr, target); !matched {
			return "", errNotTaken
		}
	} else if wantEffort == "" {
		return curEff, nil
	}
	_, _, curEff := ocScreenModelEffort(scr)
	if wantEffort != "" {
		eff, eerr := ocCycleVariantFlow(do, wantEffort)
		if eerr != nil {
			return "", eerr
		}
		return eff, nil
	}
	return curEff, nil
}

// ocCycleVariantFlow cycles OpenCode 2's thinking variant on an idle prompt
// using Ctrl+T until the bottom status bar shows wantEffort.
func ocCycleVariantFlow(do ocModelIO, wantEffort string) (string, error) {
	want := strings.ToLower(strings.TrimSpace(wantEffort))
	if want == "default" {
		want = ""
	}
	scr, _, err := do.look()
	if err != nil {
		return "", err
	}
	if ocModelPickerOpen(scr) {
		return "", errScreen
	}
	plain := ocStripScreen(scr)
	if err := ocIdleInput(plain); err != nil {
		return "", err
	}
	_, _, startEff := ocScreenModelEffort(plain)
	if startEff == want {
		return startEff, nil
	}
	seen := map[string]bool{startEff: true}
	for step := 0; step < 8; step++ {
		digest, ok := ocBoxDigest([]byte(plain))
		if !ok {
			return "", errScreen
		}
		if err := do.key("ctrl+t", digest); err != nil {
			return "", err
		}
		prev := startEff
		if step > 0 {
			_, _, prev = ocScreenModelEffort(plain)
		}
		scr, _, err = do.settle(func(s string) bool {
			if ocModelPickerOpen(s) {
				return false
			}
			p := ocStripScreen(s)
			if ocIdleInput(p) != nil {
				return false
			}
			_, _, e := ocScreenModelEffort(p)
			return e != prev
		})
		if err != nil {
			return "", err
		}
		if ocModelPickerOpen(scr) {
			return "", errScreen
		}
		plain = ocStripScreen(scr)
		if err := ocIdleInput(plain); err != nil {
			return "", err
		}
		_, _, cur := ocScreenModelEffort(plain)
		if cur == want {
			return cur, nil
		}
		if seen[cur] {
			return "", errNoEffort
		}
		seen[cur] = true
	}
	return "", errNoEffort
}

func (s *Server) makeOCModelIO(ctx context.Context, sess *term.Session, pane, socket string, pid, start int64, sid string, running *sync.WaitGroup, typed *bool) (do, undo ocModelIO) {
	herdrMode := sess.CurrentPersistence() == "herdr"
	keyName := func(k string) string {
		switch k {
		case "enter":
			if herdrMode {
				return "enter"
			}
			return "Enter"
		case "esc":
			if herdrMode {
				return "esc"
			}
			return "Escape"
		case "up":
			if herdrMode {
				return "up"
			}
			return "Up"
		case "down":
			if herdrMode {
				return "down"
			}
			return "Down"
		case "ctrl+t":
			if herdrMode {
				return "ctrl+t"
			}
			return "C-t"
		default:
			return k
		}
	}
	lookWith := func(lctx context.Context) (string, string, error) {
		scr, ok := s.readFreshAgentScreen(lctx, sess, &convoBind{Agent: "opencode", Pane: pane})
		if !ok || scr == "" {
			return "", "", errScreen
		}
		return scr, lookDigest([]byte(scr)), nil
	}
	runWith := func(rctx context.Context, gate, lenSpec string, keys []string, text string) error {
		running.Add(1)
		_, err := s.runGated(rctx, sess, gatedReq{
			Gate:    gate,
			Mode:    sess.CurrentPersistence(),
			Session: sess.CurrentTmuxSession(),
			Pane:    pane,
			Socket:  socket,
			PID:     pid,
			Start:   start,
			SID:     sid,
			LenSpec: lenSpec,
			Keys:    keys,
			Read:    0,
			Text:    text,
			MaxOut:  4096,
			Release: running.Done,
			What:    "model",
		})
		if err == nil && (len(keys) > 0 || text != "") {
			*typed = true
		}
		return err
	}
	do = ocModelIO{
		look:    func() (string, string, error) { return lookWith(ctx) },
		command: func(text, digest string) error { return runWith(ctx, "ofree:"+digest, "", nil, text) },
		typeRaw: func(text, screenDigest string) error {
			return runWith(ctx, "look:"+screenDigest, strconv.Itoa(len(text))+"-", nil, text)
		},
		key: func(k, digest string) error {
			gate := "look:" + digest
			if k == "ctrl+t" {
				gate = "ofree:" + digest
			}
			return runWith(ctx, gate, "", []string{keyName(k)}, "")
		},
	}
	undo = ocModelIO{
		look: func() (string, string, error) {
			running.Wait()
			lctx, lcancel := context.WithTimeout(context.WithoutCancel(ctx), 6*time.Second)
			defer lcancel()
			return lookWith(lctx)
		},
		key: func(k, screenDigest string) error {
			running.Wait()
			lctx, lcancel := context.WithTimeout(context.WithoutCancel(ctx), 6*time.Second)
			defer lcancel()
			return runWith(lctx, "look:"+screenDigest, "", []string{keyName(k)}, "")
		},
	}
	return do, undo
}

func (s *Server) convoOpenCodeModel(w http.ResponseWriter, ctx context.Context, sess *term.Session, pane, socket string, pid, start int64, sid, target, effort string, outcome, reason *string, release func()) {
	if sid == convoNoSession {
		s.convoOpenCodeModelFresh(w, ctx, sess, pane, socket, pid, start, sid, target, effort, outcome, reason, release)
		return
	}
	defer release()
	if !ocSessionID.MatchString(sid) {
		*reason = "bad_request"
		writeError(w, http.StatusBadRequest, "bad_request", "invalid OpenCode session")
		return
	}
	prov, id, ok := splitOpenCodeModelRef(target)
	if !ok {
		*reason = "bad_request"
		writeError(w, http.StatusBadRequest, "bad_request", "model must be provider/id")
		return
	}
	mRef := map[string]string{"providerID": prov, "id": id}
	eff := strings.ToLower(strings.TrimSpace(effort))
	if eff != "" && eff != "default" {
		if !ocVariantRe.MatchString(eff) {
			*reason = "bad_request"
			writeError(w, http.StatusBadRequest, "bad_request", "invalid OpenCode variant")
			return
		}
		mRef["variant"] = eff
	}
	body, _ := json.Marshal(map[string]any{"model": mRef})
	rctx, rcancel := context.WithTimeout(ctx, 8*time.Second)
	defer rcancel()
	if _, err := sshx.Exec(rctx, sess.Client(), ocAPICommand("POST", "/api/session/"+sid+"/model", string(body)), 64<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second}); err != nil {
		if errors.Is(err, sshx.ErrBusy) {
			*reason = "ssh_channels_busy"
			writeSSHChannelsBusy(w)
			return
		}
		*reason = "host_error"
		writeError(w, http.StatusBadGateway, "host_error", "failed to switch OpenCode model")
		return
	}
	*outcome = "typed"
	res := map[string]any{"ok": true, "model": prov + "/" + id}
	if eff != "" {
		res["effort"] = eff
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) convoOpenCodeModelFresh(w http.ResponseWriter, ctx context.Context, sess *term.Session, pane, socket string, pid, start int64, sid, target, effort string, outcome, reason *string, release func()) {
	prov, id, ok := splitOpenCodeModelRef(target)
	if !ok {
		release()
		*reason = "bad_request"
		writeError(w, http.StatusBadRequest, "bad_request", "model must be provider/id")
		return
	}
	eff := strings.ToLower(strings.TrimSpace(effort))
	if eff != "" && !ocVariantRe.MatchString(eff) {
		release()
		*reason = "bad_request"
		writeError(w, http.StatusBadRequest, "bad_request", "invalid OpenCode variant")
		return
	}
	models, _, _ := s.ocFetchModels(ctx, sess)
	mt := ocModelTarget{
		ProviderID:   prov,
		ProviderName: s.ocProviderName(ctx, sess.HostID, prov),
		ModelID:      id,
	}
	for _, m := range models {
		if strings.EqualFold(m.ProviderID, prov) && strings.EqualFold(m.ID, id) {
			mt.Name = m.Name
			break
		}
	}
	mt.Query = ocBuildPickerQuery(mt)

	var running sync.WaitGroup
	defer func() {
		go func() {
			running.Wait()
			release()
		}()
	}()
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	typed := false
	do, undo := s.makeOCModelIO(ctx, sess, pane, socket, pid, start, sid, &running, &typed)
	chosenEff, err := ocModelPickerFlow(do, undo, mt, eff)
	if err != nil {
		if errors.Is(err, errOCPickerStuck) {
			*outcome, *reason = "unknown", "opencode_picker_open"
			writeError(w, http.StatusConflict, "opencode_picker_open", errOCPickerStuck.Error())
			return
		}
		if errors.Is(err, errOcAsks) {
			*outcome, *reason = said(typed), "agent_waiting"
			writeError(w, http.StatusConflict, "agent_waiting", "it waits for an answer, or has a dialog open: answer it first")
			return
		}
		writeSwitchError(w, err, typed, outcome, reason)
		return
	}
	s.rememberFreshModel(sess, pane, pid, start, sid, prov+"/"+id, chosenEff)
	*outcome = "typed"
	res := map[string]any{"ok": true, "model": prov + "/" + id}
	if chosenEff != "" {
		res["effort"] = chosenEff
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) convoOpenCodeEffort(w http.ResponseWriter, ctx context.Context, sess *term.Session, pane, socket string, pid, start int64, sid, effort string, outcome, reason *string, release func()) {
	eff := strings.ToLower(strings.TrimSpace(effort))
	if !ocVariantRe.MatchString(eff) {
		release()
		*reason = "bad_request"
		writeError(w, http.StatusBadRequest, "bad_request", "invalid OpenCode variant")
		return
	}
	if sid == convoNoSession {
		var running sync.WaitGroup
		defer func() {
			go func() {
				running.Wait()
				release()
			}()
		}()
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		typed := false
		do, _ := s.makeOCModelIO(ctx, sess, pane, socket, pid, start, sid, &running, &typed)
		gotEff, err := ocCycleVariantFlow(do, eff)
		if err != nil {
			if errors.Is(err, errOcAsks) {
				*outcome, *reason = said(typed), "agent_waiting"
				writeError(w, http.StatusConflict, "agent_waiting", "it waits for an answer, or has a dialog open: answer it first")
				return
			}
			writeSwitchError(w, err, typed, outcome, reason)
			return
		}
		s.rememberFreshModel(sess, pane, pid, start, sid, "", gotEff)
		*outcome = "typed"
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "effort": gotEff})
		return
	}
	defer release()
	if !ocSessionID.MatchString(sid) {
		*reason = "bad_request"
		writeError(w, http.StatusBadRequest, "bad_request", "invalid OpenCode session")
		return
	}
	cur, err := s.ocReadSessionRef(ctx, sess, sid)
	if errors.Is(err, sshx.ErrBusy) {
		*reason = "ssh_channels_busy"
		writeSSHChannelsBusy(w)
		return
	}
	if err != nil || cur.ProviderID == "" || cur.ModelID == "" {
		*reason = "no_model"
		writeError(w, http.StatusConflict, "unsupported", "current OpenCode model could not be read")
		return
	}
	mRef := map[string]string{"providerID": cur.ProviderID, "id": cur.ModelID}
	if eff != "default" {
		mRef["variant"] = eff
	}
	body, _ := json.Marshal(map[string]any{"model": mRef})
	rctx, rcancel := context.WithTimeout(ctx, 8*time.Second)
	defer rcancel()
	if _, err := sshx.Exec(rctx, sess.Client(), ocAPICommand("POST", "/api/session/"+sid+"/model", string(body)), 64<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second}); err != nil {
		if errors.Is(err, sshx.ErrBusy) {
			*reason = "ssh_channels_busy"
			writeSSHChannelsBusy(w)
			return
		}
		*reason = "host_error"
		writeError(w, http.StatusBadGateway, "host_error", "failed to switch OpenCode thinking variant")
		return
	}
	*outcome = "typed"
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "effort": eff})
}
