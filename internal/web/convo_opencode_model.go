package web

import (
	"context"
	"encoding/json"
	"errors"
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
	at        time.Time
	providers map[string]bool
	models    []ocModelItem
}

type storedOCModelCache struct {
	Providers []string      `json:"providers,omitempty"`
	Models    []ocModelItem `json:"models"`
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
	var wrap struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	out := map[string]bool{}
	if json.Unmarshal(raw, &wrap) == nil {
		for _, p := range wrap.Data {
			if p.ID != "" {
				out[p.ID] = true
			}
		}
	}
	return out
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
	if perr == nil {
		provs = parseOpenCodeProviders(pRes.Out)
	}
	if len(models) > 0 {
		now := time.Now()
		ocModelCache.mu.Lock()
		ocModelCache.m[sess.HostID] = ocModelCacheEntry{at: now, providers: provs, models: models}
		ocModelCache.mu.Unlock()
		if s.store != nil && sess.HostID > 0 {
			var pList []string
			for p := range provs {
				pList = append(pList, p)
			}
			slices.Sort(pList)
			if raw, jerr := json.Marshal(storedOCModelCache{Providers: pList, Models: models}); jerr == nil {
				_ = s.store.PutModelList(context.WithoutCancel(ctx), ocModelStoreKey(sess.HostID), now.Unix(), raw)
			}
		}
	}
	return models, provs, nil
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
	ProviderID string
	ModelID    string
	Name       string
	Query      string
}

type ocModelIO struct {
	look    func() (string, error)
	command func(text, digest string) error // gated with ofree:<digest> (submits with Enter)
	typeRaw func(text string) error         // paste filter text without Enter inside open modal
	key     func(key, digest string) error  // send key ("enter", "esc", "ctrl+t"); gated with ofree:<digest> when digest != ""
}

func (io ocModelIO) settle(ok func(string) bool) (string, error) {
	var scr string
	var err error
	for i := 0; i < ocSettleTries; i++ {
		if i > 0 {
			time.Sleep(ocSettleGap)
		}
		if scr, err = io.look(); err != nil || ok(scr) {
			return scr, err
		}
	}
	return scr, nil
}

func ocStripScreen(screen string) string {
	return sgr.ReplaceAllString(strings.NewReplacer("\x00", "", "\r", "").Replace(screen), "")
}

// ocModelPickerOpen reports whether OpenCode 2's /models dialog is open on screen.
func ocModelPickerOpen(screen string) bool {
	plain := ocStripScreen(screen)
	if _, hasBox := ocBox([]byte(plain)); hasBox {
		return false
	}
	for _, w := range ocAsking {
		if strings.Contains(plain, w) {
			return false
		}
	}
	low := strings.ToLower(plain)
	return strings.Contains(low, "select model") ||
		strings.Contains(low, "switch model") ||
		(strings.Contains(low, "search") && strings.Contains(low, "esc"))
}

// ocModelPickerHasTarget checks that the filtered /models modal still displays
// the target model and did not narrow down to an empty result set.
func ocModelPickerHasTarget(screen string, target ocModelTarget) bool {
	if !ocModelPickerOpen(screen) {
		return false
	}
	low := strings.ToLower(ocStripScreen(screen))
	if strings.Contains(low, "no results") || strings.Contains(low, "no models found") {
		return false
	}
	if target.Name != "" && strings.Contains(low, strings.ToLower(target.Name)) {
		return true
	}
	if target.ModelID != "" && strings.Contains(low, strings.ToLower(target.ModelID)) {
		return true
	}
	return false
}

// ocScreenMatchesTarget checks whether OpenCode's idle status bar reflects target.
func ocScreenMatchesTarget(screen string, target ocModelTarget) (matched bool, effort string) {
	_, rawModel, eff := ocScreenModelEffort(screen)
	if rawModel == "" {
		return false, ""
	}
	normRaw := normalizeOCName(rawModel)
	normClean := normalizeOCName(ocCleanScreenModel(rawModel))
	normName := normalizeOCName(target.Name)
	normID := normalizeOCName(target.ModelID)
	normProv := normalizeOCName(target.ProviderID)
	if normName != "" && (normClean == normName || normRaw == normName || strings.HasPrefix(normRaw, normName+" ")) {
		if normProv == "" || normClean == normName || strings.Contains(normRaw, normProv) {
			return true, eff
		}
	}
	if normID != "" && (normClean == normID || normRaw == normID || strings.HasPrefix(normRaw, normID+" ")) {
		return true, eff
	}
	if strings.EqualFold(strings.TrimSpace(rawModel), target.ProviderID+"/"+target.ModelID) {
		return true, eff
	}
	return false, eff
}

func ocBuildPickerQuery(target ocModelTarget, models []ocModelItem) string {
	base := strings.TrimSpace(target.Name)
	if base == "" {
		base = strings.TrimSpace(target.ModelID)
	}
	// Strip control characters and keep query concise for TUI search input.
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
	// If multiple catalog models share the exact same display name across
	// providers, append the provider name to disambiguate in /models search.
	sameName := 0
	for _, m := range models {
		if strings.EqualFold(strings.TrimSpace(m.Name), q) {
			sameName++
		}
	}
	if sameName > 1 && target.ProviderID != "" {
		q = q + " " + strings.ReplaceAll(target.ProviderID, "-", " ")
	}
	if len(q) > 64 {
		q = q[:64]
	}
	return q
}

func ocModelPickerFlow(do, undo ocModelIO, target ocModelTarget, wantEffort string) (string, error) {
	scr, err := do.look()
	if err != nil {
		return "", err
	}
	plain := ocStripScreen(scr)
	if err := ocIdleInput(plain); err != nil {
		return "", err
	}
	digest, ok := ocBoxDigest([]byte(plain))
	if !ok {
		return "", errScreen
	}
	out := func(e error) (string, error) {
		s, lerr := undo.look()
		for i := 0; i < 2 && lerr == nil && ocModelPickerOpen(s); i++ {
			if kerr := undo.key("esc", ""); kerr != nil {
				break
			}
			s, lerr = undo.settle(func(x string) bool { return !ocModelPickerOpen(x) })
		}
		return "", e
	}
	// Already on the target model? Skip opening /models unless model differs.
	if matched, curEff := ocScreenMatchesTarget(scr, target); !matched {
		if err := do.command("/models", digest); err != nil {
			return "", err
		}
		scr, err = do.settle(ocModelPickerOpen)
		if err != nil {
			return out(err)
		}
		if !ocModelPickerOpen(scr) {
			return out(errNoPicker)
		}
		q := target.Query
		if q == "" {
			q = target.Name
			if q == "" {
				q = target.ModelID
			}
		}
		if err := do.typeRaw(q); err != nil {
			return out(err)
		}
		scr, err = do.settle(func(s string) bool { return ocModelPickerHasTarget(s, target) })
		if err != nil {
			return out(err)
		}
		if !ocModelPickerHasTarget(scr, target) {
			return out(errNoModel)
		}
		if err := do.key("enter", ""); err != nil {
			return out(err)
		}
		scr, err = do.settle(func(s string) bool {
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
	scr, err := do.look()
	if err != nil {
		return "", err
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
		scr, err = do.settle(func(s string) bool {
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
		case "ctrl+t":
			if herdrMode {
				return "ctrl+t"
			}
			return "C-t"
		default:
			return k
		}
	}
	lookWith := func(lctx context.Context) (string, error) {
		scr, ok := s.readFreshAgentScreen(lctx, sess, &convoBind{Agent: "opencode", Pane: pane})
		if !ok {
			return "", errScreen
		}
		return scr, nil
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
		look:    func() (string, error) { return lookWith(ctx) },
		command: func(text, digest string) error { return runWith(ctx, "ofree:"+digest, "", nil, text) },
		typeRaw: func(text string) error {
			return runWith(ctx, "", strconv.Itoa(len(text))+"-", nil, text)
		},
		key: func(k, digest string) error {
			gate := ""
			if digest != "" {
				gate = "ofree:" + digest
			}
			return runWith(ctx, gate, "", []string{keyName(k)}, "")
		},
	}
	undo = ocModelIO{
		look: func() (string, error) {
			running.Wait()
			lctx, lcancel := context.WithTimeout(context.WithoutCancel(ctx), 6*time.Second)
			defer lcancel()
			return lookWith(lctx)
		},
		key: func(k, digest string) error {
			running.Wait()
			lctx, lcancel := context.WithTimeout(context.WithoutCancel(ctx), 6*time.Second)
			defer lcancel()
			return runWith(lctx, "", "", []string{keyName(k)}, "")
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
	mt := ocModelTarget{ProviderID: prov, ModelID: id}
	for _, m := range models {
		if strings.EqualFold(m.ProviderID, prov) && strings.EqualFold(m.ID, id) {
			mt.Name = m.Name
			break
		}
	}
	mt.Query = ocBuildPickerQuery(mt, models)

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
