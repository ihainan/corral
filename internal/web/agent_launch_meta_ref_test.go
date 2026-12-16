package web

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const (
	agentConfigMaxBytes = 1 << 20 // 1 MiB cap per config file
	agentStateMaxBytes  = 8 << 20 // for the files the CLIs keep their own state in
)

var launchProfileNameRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// splitTrailingModelEffort splits a trailing effort suffix from agy or devin
// model identifiers (e.g. "gemini-4-neon-high" -> ("gemini-4-neon", "high"),
// "Gemini 3.8 Flash (Medium)" -> ("Gemini 3.8 Flash", "medium"),
// "swe-2-high" -> ("swe-2", "high")).
func splitTrailingModelEffort(model string) (base, effort string) {
	s := strings.TrimSpace(model)
	if s == "" {
		return "", ""
	}
	if strings.HasSuffix(s, ")") {
		if idx := strings.LastIndex(s, " ("); idx > 0 {
			inner := sanitizeLaunchEffort(s[idx+2 : len(s)-1])
			if inner != "" {
				return strings.TrimSpace(s[:idx]), inner
			}
		}
	}
	low := strings.ToLower(s)
	for _, lvl := range []string{"xhigh", "minimal", "medium", "ultra", "high", "low", "max"} {
		if strings.HasSuffix(low, "-"+lvl) && len(s) > len(lvl)+1 {
			return s[:len(s)-len(lvl)-1], lvl
		}
	}
	return s, ""
}

// stripJSONC strips // line comments, /* */ block comments, and trailing commas
// while preserving string literals.
func stripJSONC(raw []byte) []byte {
	var out bytes.Buffer
	out.Grow(len(raw))
	inStr := false
	esc := false
	n := len(raw)
	for i := 0; i < n; i++ {
		c := raw[i]
		if inStr {
			out.WriteByte(c)
			if esc {
				esc = false
			} else if c == '\\' {
				esc = true
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		if c == '"' {
			inStr = true
			out.WriteByte(c)
			continue
		}
		if c == '/' && i+1 < n && raw[i+1] == '/' {
			i += 2
			for i < n && raw[i] != '\n' {
				i++
			}
			if i < n {
				out.WriteByte('\n')
			}
			continue
		}
		if c == '/' && i+1 < n && raw[i+1] == '*' {
			i += 2
			for i+1 < n && !(raw[i] == '*' && raw[i+1] == '/') {
				i++
			}
			i++
			continue
		}
		out.WriteByte(c)
	}
	// Strip trailing commas before } or ].
	cleaned := out.Bytes()
	var res bytes.Buffer
	res.Grow(len(cleaned))
	inStr = false
	esc = false
	for i := 0; i < len(cleaned); i++ {
		c := cleaned[i]
		if inStr {
			res.WriteByte(c)
			if esc {
				esc = false
			} else if c == '\\' {
				esc = true
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		if c == '"' {
			inStr = true
			res.WriteByte(c)
			continue
		}
		if c == ',' {
			j := i + 1
			for j < len(cleaned) && (cleaned[j] == ' ' || cleaned[j] == '\t' || cleaned[j] == '\r' || cleaned[j] == '\n') {
				j++
			}
			if j < len(cleaned) && (cleaned[j] == '}' || cleaned[j] == ']') {
				continue
			}
		}
		res.WriteByte(c)
	}
	return res.Bytes()
}

type safeReadStatus int

const (
	safeReadMissing safeReadStatus = iota
	safeReadOK
	safeReadError
)

// readSafeConfigFileEx reads relPath strictly under allowedRoot (which itself
// must remain inside parentRoot when parentRoot is non-empty), distinguishing
// missing files from read/symlink/size errors.
func readSafeConfigFileEx(parentRoot, allowedRoot, relPath string, maxBytes int64) ([]byte, safeReadStatus) {
	if allowedRoot == "" || relPath == "" || strings.Contains(relPath, "..") || filepath.IsAbs(relPath) {
		return nil, safeReadError
	}
	if _, err := os.Lstat(allowedRoot); err != nil {
		if os.IsNotExist(err) {
			return nil, safeReadMissing
		}
		return nil, safeReadError
	}
	rootReal, err := filepath.EvalSymlinks(allowedRoot)
	if err != nil {
		return nil, safeReadError
	}
	rootReal = filepath.Clean(rootReal)
	fiRoot, err := os.Stat(rootReal)
	if err != nil || !fiRoot.IsDir() {
		return nil, safeReadError
	}
	if parentRoot != "" {
		pReal, perr := filepath.EvalSymlinks(parentRoot)
		if perr != nil {
			return nil, safeReadError
		}
		pReal = filepath.Clean(pReal)
		if rootReal != pReal && !strings.HasPrefix(rootReal, pReal+string(filepath.Separator)) {
			return nil, safeReadError
		}
	}
	cand := filepath.Join(allowedRoot, relPath)
	if _, err := os.Lstat(cand); err != nil {
		if os.IsNotExist(err) {
			return nil, safeReadMissing
		}
		return nil, safeReadError
	}
	candReal, err := filepath.EvalSymlinks(cand)
	if err != nil {
		return nil, safeReadError
	}
	candReal = filepath.Clean(candReal)
	if !strings.HasPrefix(candReal, rootReal+string(filepath.Separator)) {
		return nil, safeReadError
	}
	f, err := os.Open(candReal)
	if err != nil {
		return nil, safeReadError
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxBytes {
		return nil, safeReadError
	}
	if fi.Size() <= 0 {
		return nil, safeReadMissing
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil || int64(len(data)) > maxBytes {
		return nil, safeReadError
	}
	return data, safeReadOK
}

func readSafeConfigFile(parentRoot, allowedRoot, relPath string, maxBytes int64) ([]byte, bool) {
	b, st := readSafeConfigFileEx(parentRoot, allowedRoot, relPath, maxBytes)
	return b, st == safeReadOK
}

var (
	// Claude Code built-in alias targets and models whose user-level settings
	// effortLevel does not apply (Opus/Sonnet/Haiku 5.5+ and Fable 5.2+ default
	// to medium). Verified against Claude Code 2.1.348; keep in sync with
	// agentConfigReadPy and newAgentPolicy.ts.
	claudeBuiltinAliasModels = map[string]string{
		"fable":  "claude-fable-5-2",
		"opus":   "claude-opus-5-5",
		"sonnet": "claude-sonnet-5-5",
		"haiku":  "claude-haiku-5-5",
	}
	claudeAliasEnvVars = map[string]string{
		"fable":  "ANTHROPIC_DEFAULT_FABLE_MODEL",
		"opus":   "ANTHROPIC_DEFAULT_OPUS_MODEL",
		"sonnet": "ANTHROPIC_DEFAULT_SONNET_MODEL",
		"haiku":  "ANTHROPIC_DEFAULT_HAIKU_MODEL",
	}
	claudeAliasRE    = regexp.MustCompile(`(?i)^(best|fable|opus|sonnet|haiku)(\[1m\])?$`)
	claudeVerModelRE = regexp.MustCompile(`(?i)(?:^|[/.])claude-(opus|sonnet|haiku|fable)-(\d+)(?:-(\d{1,2}))?(?:$|\[|-|@|:)`)
	claudeSemverRE   = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)(?:[-+].*)?$`)
	claudeEffortRank = map[string]int{
		"low":    0,
		"medium": 1,
		"high":   2,
		"xhigh":  3,
		"max":    4,
	}
	claudeVersionRules = map[string]struct {
		min       [3]int
		allowNone bool
	}{
		"default_model_env":    {min: [3]int{2, 1, 236}, allowNone: false},
		"default_opus":         {min: [3]int{2, 1, 280}, allowNone: true},
		"default_foundry":      {min: [3]int{2, 1, 332}, allowNone: false},
		"alias_opus":           {min: [3]int{2, 1, 280}, allowNone: true},
		"alias_opus_foundry":   {min: [3]int{2, 1, 332}, allowNone: false},
		"alias_sonnet":         {min: [3]int{2, 1, 284}, allowNone: true},
		"alias_sonnet_foundry": {min: [3]int{2, 1, 332}, allowNone: false},
		"alias_haiku":          {min: [3]int{2, 1, 293}, allowNone: true},
		"alias_fable":          {min: [3]int{2, 1, 321}, allowNone: true},
		"alias_best":           {min: [3]int{2, 1, 321}, allowNone: true},
	}
)

func claudeVerRuleOK(ruleKey string, ver [3]int, hasVer bool) bool {
	r := claudeVersionRules[ruleKey]
	if !hasVer {
		return r.allowNone
	}
	return claudeVerAtLeast(ver, r.min)
}

func cleanClaudeEffort(s string) string {
	low := strings.ToLower(strings.TrimSpace(s))
	if _, ok := claudeEffortRank[low]; ok {
		return low
	}
	return ""
}

func claudeSupportedEfforts(model string) ([]string, bool) {
	fam, maj, minor, ok := parseClaudeModelVersion(model)
	if !ok {
		return nil, false
	}
	all5 := []string{"low", "medium", "high", "xhigh", "max"}
	four := []string{"low", "medium", "high", "max"}
	switch fam {
	case "fable":
		return all5, true
	case "opus":
		if maj > 4 || (maj == 4 && minor >= 7) {
			return all5, true
		}
		if maj == 4 && minor == 6 {
			return four, true
		}
		return []string{}, true
	case "sonnet":
		if maj >= 5 {
			return all5, true
		}
		if maj == 4 && minor == 6 {
			return four, true
		}
		return []string{}, true
	case "haiku":
		if maj > 5 || (maj == 5 && minor >= 5) {
			return all5, true
		}
		return []string{}, true
	}
	return []string{}, true
}

func clampClaudeEffort(level, maxEffort, model string) (string, bool) {
	if level == "" {
		return "", false
	}
	capped := false
	cur := level
	if maxEffort != "" {
		cr, ok1 := claudeEffortRank[cur]
		mr, ok2 := claudeEffortRank[maxEffort]
		if ok1 && ok2 && cr > mr {
			cur = maxEffort
			capped = true
		}
	}
	if supported, known := claudeSupportedEfforts(model); known {
		if len(supported) == 0 {
			return "", capped
		}
		found := false
		for _, s := range supported {
			if s == cur {
				found = true
				break
			}
		}
		if !found {
			curRank, ok := claudeEffortRank[cur]
			if !ok {
				return "", capped
			}
			best := ""
			for _, s := range supported {
				if r, ok2 := claudeEffortRank[s]; ok2 && r <= curRank {
					best = s
				}
			}
			cur = best
		}
	}
	return cur, capped
}

func parseClaudeModelVersion(model string) (fam string, maj, minor int, ok bool) {
	m := claudeVerModelRE.FindStringSubmatch(model)
	if m == nil {
		return "", 0, 0, false
	}
	fam = strings.ToLower(m[1])
	maj, _ = strconv.Atoi(m[2])
	if m[3] != "" {
		// Reject 8-digit dates matched greedily if followed immediately by digits.
		idx := claudeVerModelRE.FindStringSubmatchIndex(model)
		endMinor := idx[7]
		if endMinor < len(model) && model[endMinor] >= '0' && model[endMinor] <= '9' {
			minor = 0
		} else {
			minor, _ = strconv.Atoi(m[3])
		}
	}
	return fam, maj, minor, true
}

func claudeIgnoresUserEffort(model string) bool {
	fam, maj, minor, ok := parseClaudeModelVersion(model)
	if !ok {
		return false
	}
	if fam == "fable" {
		return maj > 5 || (maj == 5 && minor >= 2)
	}
	return maj > 5 || (maj == 5 && minor >= 5)
}

func claudeModelDefaultEffort(model string) string {
	if claudeIgnoresUserEffort(model) {
		return "medium"
	}
	fam, maj, minor, ok := parseClaudeModelVersion(model)
	if ok && fam == "opus" && maj == 4 && minor == 7 {
		return "xhigh"
	}
	return "high"
}

func parseSemverTuple(s string) ([3]int, bool) {
	m := claudeSemverRE.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return [3]int{}, false
	}
	a, _ := strconv.Atoi(m[1])
	b, _ := strconv.Atoi(m[2])
	c, _ := strconv.Atoi(m[3])
	return [3]int{a, b, c}, true
}

func claudeVerAtLeast(v [3]int, min [3]int) bool {
	if v[0] != min[0] {
		return v[0] > min[0]
	}
	if v[1] != min[1] {
		return v[1] > min[1]
	}
	return v[2] >= min[2]
}

func detectClaudeVersionFromHome(home string) ([3]int, bool) {
	loc := filepath.Join(home, ".local", "bin", "claude")
	if _, err := os.Lstat(loc); err != nil {
		return [3]int{}, false
	}
	realP, err := filepath.EvalSymlinks(loc)
	if err != nil {
		return [3]int{}, false
	}
	if v, ok := parseSemverTuple(filepath.Base(realP)); ok {
		return v, true
	}
	cur := filepath.Dir(realP)
	for i := 0; i < 2; i++ {
		pkgPath := filepath.Join(cur, "package.json")
		if b, err := os.ReadFile(pkgPath); err == nil && len(b) > 0 && len(b) <= 65536 {
			var pkg struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			}
			if json.Unmarshal(b, &pkg) == nil && pkg.Name == "@anthropic-ai/claude-code" {
				if v, ok := parseSemverTuple(pkg.Version); ok {
					return v, true
				}
			}
		}
		nxt := filepath.Dir(cur)
		if nxt == cur {
			break
		}
		cur = nxt
	}
	return [3]int{}, false
}

type claudeSettingsMerged struct {
	topModel        string
	userEffort      string
	projectEffort   string
	maxEffort       string
	env             map[string]string
	envRaw          map[string]string
	modelEfforts    map[string]string
	readFailed      bool
	managedEnforced bool
	orgBlocks       bool
	cliVer          [3]int
	hasCliVer       bool
}

// mergeClaudeSettingsLayer merges a single Claude Code settings JSON document
// into dst (per-variable env merge and per-model modelSettings merge).
func mergeClaudeSettingsLayer(raw []byte, isUser, isManaged bool, dst *claudeSettingsMerged) {
	var doc map[string]json.RawMessage
	if json.Unmarshal(raw, &doc) != nil || doc == nil {
		dst.readFailed = true
		return
	}
	if isManaged {
		var am []json.RawMessage
		var enf bool
		if v, ok := doc["availableModels"]; ok {
			_ = json.Unmarshal(v, &am)
		}
		if v, ok := doc["enforceAvailableModels"]; ok {
			_ = json.Unmarshal(v, &enf)
		}
		if len(am) > 0 && enf {
			dst.managedEnforced = true
		}
	}
	if v, ok := doc["model"]; ok {
		var s string
		if json.Unmarshal(v, &s) == nil {
			trim := strings.TrimSpace(s)
			if strings.EqualFold(trim, "default") {
				dst.topModel = ""
			} else if trim != "" {
				if clean := sanitizeLaunchModel("claude", trim); clean != "" {
					dst.topModel = clean
				} else {
					dst.readFailed = true
				}
			}
		}
	}
	if v, ok := doc["effortLevel"]; ok {
		var s string
		if json.Unmarshal(v, &s) == nil {
			if clean := sanitizeLaunchEffort(s); clean != "" {
				if isUser {
					dst.userEffort = clean
				} else {
					dst.projectEffort = clean
				}
			}
		}
	}
	if v, ok := doc["maxEffortLevel"]; ok {
		var s string
		if json.Unmarshal(v, &s) == nil {
			if clean := cleanClaudeEffort(s); clean != "" {
				dst.maxEffort = clean
			}
		}
	}
	if v, ok := doc["env"]; ok {
		var envMap map[string]json.RawMessage
		if json.Unmarshal(v, &envMap) == nil && envMap != nil {
			for _, ek := range []string{
				"ANTHROPIC_MODEL",
				"ANTHROPIC_DEFAULT_FABLE_MODEL",
				"ANTHROPIC_DEFAULT_OPUS_MODEL",
				"ANTHROPIC_DEFAULT_SONNET_MODEL",
				"ANTHROPIC_DEFAULT_HAIKU_MODEL",
			} {
				if mv, ok := envMap[ek]; ok {
					var s string
					if json.Unmarshal(mv, &s) == nil {
						if clean := sanitizeLaunchModel("claude", s); clean != "" {
							dst.env[ek] = clean
						}
					}
				}
			}
			for _, ek := range []string{"ANTHROPIC_DEFAULT_MODEL", "CLAUDE_CODE_USE_FOUNDRY", "CLAUDE_CODE_EFFORT_LEVEL"} {
				if mv, ok := envMap[ek]; ok {
					var s string
					if json.Unmarshal(mv, &s) == nil && strings.TrimSpace(s) != "" {
						dst.envRaw[ek] = strings.TrimSpace(s)
					}
				}
			}
		}
	}
	if v, ok := doc["modelSettings"]; ok {
		var ms map[string]struct {
			EffortLevel string `json:"effortLevel"`
		}
		if json.Unmarshal(v, &ms) == nil && ms != nil {
			for mk, entry := range ms {
				cmk := sanitizeLaunchModel("claude", mk)
				me := sanitizeLaunchEffort(entry.EffortLevel)
				if cmk != "" && me != "" {
					dst.modelEfforts[strings.ToLower(cmk)] = me
				}
			}
		}
	}
}

func stripClaude1M(s string) string {
	if strings.HasSuffix(strings.ToLower(s), "[1m]") {
		return s[:len(s)-4]
	}
	return s
}

func isTruthyEnvVal(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func resolveClaudePreview(st claudeSettingsMerged, shellEnv map[string]string) (AgentModelPreview, bool) {
	envModel := func(k string) string {
		if v := st.env[k]; v != "" {
			return v
		}
		if shellEnv != nil {
			return sanitizeLaunchModel("claude", shellEnv[k])
		}
		return ""
	}
	envRaw := func(k string) string {
		if v, ok := st.envRaw[k]; ok {
			return v
		}
		if shellEnv != nil {
			return strings.TrimSpace(shellEnv[k])
		}
		return ""
	}

	var aliasModels map[string]string
	for _, ak := range launchClaudeAliases {
		if av := envModel(claudeAliasEnvVars[ak]); av != "" {
			if aliasModels == nil {
				aliasModels = map[string]string{}
			}
			aliasModels[ak] = av
		}
	}

	useFoundry := isTruthyEnvVal(envRaw("CLAUDE_CODE_USE_FOUNDRY"))

	rawModel := ""
	actualModel := ""
	src := ""
	modelEnv := ""
	if am := envModel("ANTHROPIC_MODEL"); am != "" {
		rawModel = am
		src = "env"
		modelEnv = "ANTHROPIC_MODEL"
	} else if st.topModel != "" {
		rawModel = st.topModel
		src = "config"
	} else if !st.readFailed && !st.orgBlocks && !st.managedEnforced {
		admRaw := envRaw("ANTHROPIC_DEFAULT_MODEL")
		admLow := strings.ToLower(admRaw)
		if admRaw != "" && admLow != "default" && admLow != "inherit" && admLow != "opusplan" && admLow != "haiku" && stripClaude1M(admLow) != "haiku" {
			if claudeVerRuleOK("default_model_env", st.cliVer, st.hasCliVer) {
				if adm := sanitizeLaunchModel("claude", admRaw); adm != "" {
					rawModel = adm
					src = "env"
					modelEnv = "ANTHROPIC_DEFAULT_MODEL"
				}
			}
		} else {
			if useFoundry {
				if target := aliasModels["sonnet"]; target != "" {
					actualModel = target
					src = "env"
					modelEnv = claudeAliasEnvVars["sonnet"]
				} else if claudeVerRuleOK("default_foundry", st.cliVer, st.hasCliVer) {
					actualModel = claudeBuiltinAliasModels["sonnet"]
					src = "default"
				}
			} else {
				if target := aliasModels["opus"]; target != "" {
					actualModel = target
					src = "env"
					modelEnv = claudeAliasEnvVars["opus"]
				} else if claudeVerRuleOK("default_opus", st.cliVer, st.hasCliVer) {
					actualModel = claudeBuiltinAliasModels["opus"]
					src = "default"
				}
			}
		}
	}

	resolvedAlias := ""
	if rawModel != "" {
		actualModel = rawModel
		if m := claudeAliasRE.FindStringSubmatch(rawModel); m != nil {
			ak := strings.ToLower(m[1])
			has1m := m[2] != ""
			if ak == "best" {
				if !claudeVerRuleOK("alias_best", st.cliVer, st.hasCliVer) {
					actualModel = ""
					src = ""
					modelEnv = ""
					ak = ""
				} else {
					ak = "opus"
				}
			}
			if ak != "" {
				resolvedAlias = ak
				if target := aliasModels[ak]; target != "" {
					cand := target
					if has1m && !strings.HasSuffix(strings.ToLower(target), "[1m]") {
						cand = target + "[1m]"
					}
					if clean := sanitizeLaunchModel("claude", cand); clean != "" {
						actualModel = clean
					} else {
						actualModel = target
					}
					src = "env"
					modelEnv = claudeAliasEnvVars[ak]
				} else if useFoundry && ak == "haiku" {
					actualModel = ""
					src = ""
					modelEnv = ""
				} else {
					ruleKey := "alias_" + ak
					if useFoundry && (ak == "opus" || ak == "sonnet") {
						ruleKey += "_foundry"
					}
					if claudeVerRuleOK(ruleKey, st.cliVer, st.hasCliVer) {
						target := claudeBuiltinAliasModels[ak]
						if has1m {
							actualModel = target + "[1m]"
						} else {
							actualModel = target
						}
					} else {
						actualModel = ""
						src = ""
						modelEnv = ""
					}
				}
			}
		}
	}

	eff := ""
	effSrc := ""
	effEnv := ""
	effUnset := false
	effEnvRaw := strings.ToLower(envRaw("CLAUDE_CODE_EFFORT_LEVEL"))
	if effEnvRaw == "auto" || effEnvRaw == "unset" {
		effUnset = true
		effEnv = "CLAUDE_CODE_EFFORT_LEVEL"
	} else if ee := sanitizeLaunchEffort(effEnvRaw); ee != "" {
		eff = ee
		effSrc = "env"
		effEnv = "CLAUDE_CODE_EFFORT_LEVEL"
	} else if actualModel != "" {
		cands := []string{rawModel, stripClaude1M(rawModel)}
		if resolvedAlias != "" {
			cands = append(cands, resolvedAlias)
		}
		cands = append(cands, actualModel, stripClaude1M(actualModel))
		for _, cand := range cands {
			if cand != "" {
				if me := st.modelEfforts[strings.ToLower(cand)]; me != "" {
					eff = me
					effSrc = "config"
					break
				}
			}
		}
		if eff == "" {
			if st.projectEffort != "" {
				eff = st.projectEffort
				effSrc = "config"
			} else if st.userEffort != "" && !claudeIgnoresUserEffort(actualModel) {
				eff = st.userEffort
				effSrc = "config"
			} else {
				eff = claudeModelDefaultEffort(actualModel)
				effSrc = "model"
			}
		}
	}

	if eff != "" && !effUnset {
		clamped, capped := clampClaudeEffort(eff, st.maxEffort, actualModel)
		if clamped == "" {
			eff = ""
			effSrc = ""
			effEnv = ""
		} else {
			eff = clamped
			if capped {
				effSrc = "config"
				effEnv = ""
			}
		}
	}

	var modelEfforts map[string]string
	if len(st.modelEfforts) > 0 {
		modelEfforts = make(map[string]string, len(st.modelEfforts))
		for k, v := range st.modelEfforts {
			modelEfforts[k] = v
		}
	}

	if actualModel == "" && eff == "" && !effUnset && st.maxEffort == "" && st.userEffort == "" && st.projectEffort == "" && len(aliasModels) == 0 && len(modelEfforts) == 0 {
		return AgentModelPreview{}, false
	}
	if src == "" && (effSrc == "config" || effSrc == "env") {
		src = effSrc
	}
	return AgentModelPreview{
		Model:         actualModel,
		Effort:        eff,
		Source:        src,
		ModelEnv:      modelEnv,
		EffortSource:  effSrc,
		EffortEnv:     effEnv,
		TopEffort:     st.userEffort,
		ProjectEffort: st.projectEffort,
		MaxEffort:     st.maxEffort,
		EffortUnset:   effUnset,
		AliasModels:   aliasModels,
		ModelEfforts:  modelEfforts,
	}, true
}

func parseTOMLQuotedValue(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	if v[0] == '"' {
		var out strings.Builder
		esc := false
		for i := 1; i < len(v); i++ {
			c := v[i]
			if esc {
				out.WriteByte(c)
				esc = false
				continue
			}
			if c == '\\' {
				esc = true
				continue
			}
			if c == '"' {
				return out.String()
			}
			out.WriteByte(c)
		}
		return ""
	}
	if v[0] == '\'' {
		end := strings.IndexByte(v[1:], '\'')
		if end < 0 {
			return ""
		}
		return v[1 : 1+end]
	}
	return ""
}

// parseCodexConfigTOML extracts top-level model, model_reasoning_effort, and
// optional profile overrides from Codex's config.toml. Never reads or returns
// any API keys or other sections.
func parseCodexConfigTOML(raw []byte) (model, effort, profile string) {
	topModel, topEffort, topProfile := "", "", ""
	profModels := map[string]string{}
	profEfforts := map[string]string{}
	section := ""
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' {
			continue
		}
		if line[0] == '[' {
			if strings.HasPrefix(line, "[[") {
				section = "__array__"
				continue
			}
			name, _, ok := strings.Cut(line[1:], "]")
			if !ok {
				section = "__bad__"
				continue
			}
			section = strings.TrimSpace(name)
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.Trim(strings.TrimSpace(k), `"'`)
		val := parseTOMLQuotedValue(v)
		if val == "" {
			continue
		}
		if section == "" {
			switch k {
			case "model":
				if clean := sanitizeLaunchModel("codex", val); clean != "" {
					topModel = clean
				}
			case "model_reasoning_effort":
				if clean := sanitizeLaunchEffort(val); clean != "" {
					topEffort = clean
				}
			case "profile":
				if launchProfileNameRE.MatchString(val) {
					topProfile = val
				}
			}
			continue
		}
		if strings.HasPrefix(section, "profiles.") {
			pname := strings.Trim(strings.TrimPrefix(section, "profiles."), `"'`)
			if !launchProfileNameRE.MatchString(pname) {
				continue
			}
			switch k {
			case "model":
				if clean := sanitizeLaunchModel("codex", val); clean != "" {
					profModels[pname] = clean
				}
			case "model_reasoning_effort":
				if clean := sanitizeLaunchEffort(val); clean != "" {
					profEfforts[pname] = clean
				}
			}
		}
	}
	model, effort, profile = topModel, topEffort, topProfile
	if profile != "" {
		if pm := profModels[profile]; pm != "" {
			model = pm
		}
		if pe := profEfforts[profile]; pe != "" {
			effort = pe
		}
	}
	return model, effort, profile
}

// parseOpenCodeConfigJSONC extracts model and reasoning variant from an
// opencode.json / opencode.jsonc document.
func parseOpenCodeConfigJSONC(raw []byte) (model, effort string) {
	var doc map[string]json.RawMessage
	if json.Unmarshal(stripJSONC(raw), &doc) != nil || doc == nil {
		return "", ""
	}
	if v, ok := doc["model"]; ok {
		var s string
		if json.Unmarshal(v, &s) == nil {
			if clean := sanitizeLaunchModel("opencode", s); clean != "" {
				model = clean
			}
		}
	}
	if v, ok := doc["variant"]; ok {
		var s string
		if json.Unmarshal(v, &s) == nil {
			if clean := sanitizeLaunchEffort(s); clean != "" {
				effort = clean
			}
		}
	}
	if v, ok := doc["agent"]; ok {
		var ag map[string]struct {
			Model   string `json:"model"`
			Variant string `json:"variant"`
		}
		if json.Unmarshal(v, &ag) == nil && ag != nil {
			if build, ok := ag["build"]; ok {
				if clean := sanitizeLaunchModel("opencode", build.Model); clean != "" {
					model = clean
				}
				if clean := sanitizeLaunchEffort(build.Variant); clean != "" {
					effort = clean
				}
			}
		}
	}
	return model, effort
}

// parseDevinConfigJSONC extracts agent.model (and optional reasoning effort)
// from a Devin CLI config.json document.
func parseDevinConfigJSONC(raw []byte) (model, effort string) {
	var doc map[string]json.RawMessage
	if json.Unmarshal(stripJSONC(raw), &doc) != nil || doc == nil {
		return "", ""
	}
	if v, ok := doc["agent"]; ok {
		var ag struct {
			Model           string `json:"model"`
			Effort          string `json:"effort"`
			ReasoningEffort string `json:"reasoning_effort"`
		}
		if json.Unmarshal(v, &ag) == nil {
			if clean := sanitizeLaunchModel("devin", ag.Model); clean != "" {
				model = clean
			}
			if clean := sanitizeLaunchEffort(ag.ReasoningEffort); clean != "" {
				effort = clean
			} else if clean := sanitizeLaunchEffort(ag.Effort); clean != "" {
				effort = clean
			}
		}
	}
	if model != "" && effort == "" {
		base, eff := splitTrailingModelEffort(model)
		if eff != "" && sanitizeLaunchModel("devin", base) != "" {
			model, effort = base, eff
		}
	}
	return model, effort
}

// parseAgySettingsJSON extracts model and reasoning effort from
// ~/.gemini/antigravity-cli/settings.json.
func parseAgySettingsJSON(raw []byte) (model, effort string) {
	var doc struct {
		Model  string `json:"model"`
		Effort string `json:"effort"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return "", ""
	}
	if clean := sanitizeLaunchModel("agy", doc.Model); clean != "" {
		model = clean
	}
	if clean := sanitizeLaunchEffort(doc.Effort); clean != "" {
		effort = clean
	}
	if model != "" && effort == "" {
		base, eff := splitTrailingModelEffort(model)
		if eff != "" && sanitizeLaunchModel("agy", base) != "" {
			model, effort = base, eff
		}
	}
	return model, effort
}

// readLocalAgentConfigs reads all supported CLI configs from home and dir using
// strict root containment, 1 MiB cap, and no external symlink following.
// Used directly in unit tests to verify every parsing rule in pure Go.
func readLocalAgentConfigs(home, dir string, env map[string]string) map[string]AgentModelPreview {
	out := map[string]AgentModelPreview{}
	home = filepath.Clean(home)
	if dir != "" {
		dir = filepath.Clean(dir)
	}

	// 1. Claude Code: merge ~/.claude/settings.json -> <dir>/.claude/settings.json -> <dir>/.claude/settings.local.json -> managed-settings.json, then resolve with shell env
	{
		st := claudeSettingsMerged{
			env:          map[string]string{},
			envRaw:       map[string]string{},
			modelEfforts: map[string]string{},
		}
		if v, ok := detectClaudeVersionFromHome(home); ok {
			st.cliVer = v
			st.hasCliVer = true
		}
		layers := []struct {
			parent, root, name string
			isUser, isManaged  bool
		}{
			{home, filepath.Join(home, ".claude"), "settings.json", true, false},
		}
		if dir != "" {
			dirIsHome := dir == home
			if dr, err1 := filepath.EvalSymlinks(dir); err1 == nil {
				if hr, err2 := filepath.EvalSymlinks(home); err2 == nil {
					dirIsHome = filepath.Clean(dr) == filepath.Clean(hr)
				}
			}
			if !dirIsHome {
				layers = append(layers, struct {
					parent, root, name string
					isUser, isManaged  bool
				}{dir, filepath.Join(dir, ".claude"), "settings.json", false, false})
			}
			layers = append(layers, struct {
				parent, root, name string
				isUser, isManaged  bool
			}{dir, filepath.Join(dir, ".claude"), "settings.local.json", false, false})
		}
		managedDir := "/etc/claude-code"
		if env != nil && env["__TEST_CLAUDE_MANAGED_DIR"] != "" {
			managedDir = env["__TEST_CLAUDE_MANAGED_DIR"]
		}
		layers = append(layers, struct {
			parent, root, name string
			isUser, isManaged  bool
		}{managedDir, managedDir, "managed-settings.json", false, true})
		for _, l := range layers {
			b, status := readSafeConfigFileEx(l.parent, l.root, l.name, agentConfigMaxBytes)
			if status == safeReadError {
				st.readFailed = true
				continue
			}
			if status != safeReadOK {
				continue
			}
			mergeClaudeSettingsLayer(b, l.isUser, l.isManaged, &st)
		}
		if b, status := readSafeConfigFileEx(home, home, ".claude.json", agentStateMaxBytes); status == safeReadError {
			st.readFailed = true
		} else if status == safeReadOK {
			var doc map[string]json.RawMessage
			if json.Unmarshal(b, &doc) != nil || doc == nil {
				st.readFailed = true
			} else if raw, ok := doc["orgModelDefaultCache"]; ok {
				trim := strings.TrimSpace(string(raw))
				if trim != "" && trim != "null" {
					st.orgBlocks = true
				}
			}
		}
		if preview, ok := resolveClaudePreview(st, env); ok {
			out["claude"] = preview
		}
	}

	// 2. Codex: ~/.codex/config.toml (+ profile table / <profile>.config.toml) -> <dir>/.codex/config.toml -> ~/.codex/models_cache.json
	{
		var m, e, src, effSrc string
		readFailed := false
		codexHome := filepath.Join(home, ".codex")
		applyCodex := func(parent, root, name string) string {
			b, status := readSafeConfigFileEx(parent, root, name, agentConfigMaxBytes)
			if status == safeReadError {
				readFailed = true
				return ""
			}
			if status != safeReadOK {
				return ""
			}
			lm, le, prof := parseCodexConfigTOML(b)
			if lm != "" {
				m = lm
				src = "config"
			}
			if le != "" {
				e = le
				effSrc = "config"
			}
			return prof
		}
		if prof := applyCodex(home, codexHome, "config.toml"); prof != "" {
			applyCodex(home, codexHome, prof+".config.toml")
		}
		if dir != "" {
			if prof := applyCodex(dir, filepath.Join(dir, ".codex"), "config.toml"); prof != "" {
				applyCodex(home, codexHome, prof+".config.toml")
			}
		}
		if m == "" && !readFailed {
			if b, status := readSafeConfigFileEx(home, codexHome, "models_cache.json", agentStateMaxBytes); status == safeReadOK {
				var doc struct {
					Models []struct {
						Slug                  string `json:"slug"`
						Visibility            string `json:"visibility"`
						Priority              *int   `json:"priority"`
						DefaultReasoningLevel string `json:"default_reasoning_level"`
					} `json:"models"`
				}
				if json.Unmarshal(b, &doc) == nil {
					bestPri := 0
					hasBest := false
					bestSlug, bestEff := "", ""
					for _, item := range doc.Models {
						if !strings.EqualFold(strings.TrimSpace(item.Visibility), "list") {
							continue
						}
						slug := sanitizeLaunchModel("codex", item.Slug)
						if slug == "" {
							continue
						}
						pri := 1000000000
						if item.Priority != nil {
							pri = *item.Priority
						}
						if !hasBest || pri < bestPri {
							hasBest = true
							bestPri = pri
							bestSlug = slug
							bestEff = sanitizeLaunchEffort(item.DefaultReasoningLevel)
						}
					}
					if bestSlug != "" {
						m = bestSlug
						src = "default"
						if e == "" && bestEff != "" {
							e = bestEff
							effSrc = "model"
						}
					}
				}
			}
		}
		if m != "" || e != "" {
			if src == "" && e != "" {
				src = "config"
			}
			out["codex"] = AgentModelPreview{Model: m, Effort: e, Source: src, EffortSource: effSrc}
		}
	}

	// 3. OpenCode: ~/.config/opencode/{config.json,opencode.jsonc,opencode.json} -> <dir>/{opencode.jsonc,opencode.json} -> $XDG_STATE_HOME/opencode/model.json
	{
		var m, e, src, effSrc string
		readFailed := false
		ocRoot := filepath.Join(home, ".config", "opencode")
		ocFiles := []struct{ parent, root, name string }{
			{home, ocRoot, "config.json"},
			{home, ocRoot, "opencode.jsonc"},
			{home, ocRoot, "opencode.json"},
		}
		if dir != "" {
			ocFiles = append(ocFiles,
				struct{ parent, root, name string }{dir, dir, "opencode.jsonc"},
				struct{ parent, root, name string }{dir, dir, "opencode.json"},
			)
		}
		for _, f := range ocFiles {
			b, status := readSafeConfigFileEx(f.parent, f.root, f.name, agentConfigMaxBytes)
			if status == safeReadError {
				readFailed = true
				continue
			}
			if status != safeReadOK {
				continue
			}
			lm, le := parseOpenCodeConfigJSONC(b)
			if lm != "" {
				m = lm
				src = "config"
			}
			if le != "" {
				e = le
				effSrc = "config"
			}
		}
		if m == "" && !readFailed {
			stateParent, stateRoot := home, filepath.Join(home, ".local", "state", "opencode")
			if env != nil {
				if xdg := strings.TrimSpace(env["XDG_STATE_HOME"]); xdg != "" && filepath.IsAbs(xdg) {
					stateParent, stateRoot = xdg, filepath.Join(xdg, "opencode")
				}
			}
			if b, status := readSafeConfigFileEx(stateParent, stateRoot, "model.json", agentStateMaxBytes); status == safeReadOK {
				var doc struct {
					Recent []struct {
						ProviderID string `json:"providerID"`
						ModelID    string `json:"modelID"`
					} `json:"recent"`
					Variant json.RawMessage `json:"variant"`
				}
				if json.Unmarshal(b, &doc) == nil && len(doc.Recent) > 0 {
					pid := strings.TrimSpace(doc.Recent[0].ProviderID)
					mid := strings.TrimSpace(doc.Recent[0].ModelID)
					if pid != "" && mid != "" {
						if cand := sanitizeLaunchModel("opencode", pid+"/"+mid); cand != "" {
							m = cand
							src = "recent"
							if e == "" && len(doc.Variant) > 0 {
								var vmap map[string]string
								var vstr string
								rv := ""
								if json.Unmarshal(doc.Variant, &vmap) == nil && vmap != nil {
									rv = sanitizeLaunchEffort(vmap[cand])
									if rv == "" {
										for vk, vv := range vmap {
											if strings.EqualFold(vk, cand) {
												if c := sanitizeLaunchEffort(vv); c != "" {
													rv = c
													break
												}
											}
										}
									}
								} else if json.Unmarshal(doc.Variant, &vstr) == nil {
									rv = sanitizeLaunchEffort(vstr)
								}
								if rv != "" {
									e = rv
									effSrc = "recent"
								}
							}
						}
					}
				}
			}
		}
		if m != "" || e != "" {
			if src == "" && e != "" {
				src = "config"
			}
			out["opencode"] = AgentModelPreview{Model: m, Effort: e, Source: src, EffortSource: effSrc}
		}
	}

	// 4. Devin: ~/.config/devin/config.json -> <dir>/.devin/config.json -> <dir>/.devin/config.local.json
	{
		var m, e string
		dvRoot := filepath.Join(home, ".config", "devin")
		if b, ok := readSafeConfigFile(home, dvRoot, "config.json", agentConfigMaxBytes); ok {
			lm, le := parseDevinConfigJSONC(b)
			if lm != "" {
				m = lm
			}
			if le != "" {
				e = le
			}
		}
		if dir != "" {
			projDv := filepath.Join(dir, ".devin")
			for _, name := range []string{"config.json", "config.local.json"} {
				if b, ok := readSafeConfigFile(dir, projDv, name, agentConfigMaxBytes); ok {
					lm, le := parseDevinConfigJSONC(b)
					if lm != "" {
						m = lm
					}
					if le != "" {
						e = le
					}
				}
			}
		}
		if m != "" || e != "" {
			out["devin"] = AgentModelPreview{Model: m, Effort: e, Source: "config"}
		}
	}

	// 5. Antigravity (agy): ~/.gemini/antigravity-cli/settings.json
	{
		agyRoot := filepath.Join(home, ".gemini", "antigravity-cli")
		if b, ok := readSafeConfigFile(home, agyRoot, "settings.json", agentConfigMaxBytes); ok {
			lm, le := parseAgySettingsJSON(b)
			if lm != "" || le != "" {
				out["agy"] = AgentModelPreview{Model: lm, Effort: le, Source: "config"}
			}
		}
	}

	return out
}
