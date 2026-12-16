package web

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const agentConfigMaxBytes = 1 << 20 // 1 MiB cap per config file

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

// readSafeConfigFile reads relPath strictly under allowedRoot (which itself
// must remain inside parentRoot when parentRoot is non-empty), refusing files
// larger than maxBytes, non-regular files, and symlinks pointing outside the
// allowed config root directory.
func readSafeConfigFile(parentRoot, allowedRoot, relPath string, maxBytes int64) ([]byte, bool) {
	if allowedRoot == "" || relPath == "" || strings.Contains(relPath, "..") || filepath.IsAbs(relPath) {
		return nil, false
	}
	rootReal, err := filepath.EvalSymlinks(allowedRoot)
	if err != nil {
		return nil, false
	}
	rootReal = filepath.Clean(rootReal)
	if parentRoot != "" {
		pReal, perr := filepath.EvalSymlinks(parentRoot)
		if perr != nil {
			return nil, false
		}
		pReal = filepath.Clean(pReal)
		if rootReal != pReal && !strings.HasPrefix(rootReal, pReal+string(filepath.Separator)) {
			return nil, false
		}
	}
	cand := filepath.Join(allowedRoot, relPath)
	candReal, err := filepath.EvalSymlinks(cand)
	if err != nil {
		return nil, false
	}
	candReal = filepath.Clean(candReal)
	if !strings.HasPrefix(candReal, rootReal+string(filepath.Separator)) {
		return nil, false
	}
	f, err := os.Open(candReal)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() <= 0 || fi.Size() > maxBytes {
		return nil, false
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil || int64(len(data)) > maxBytes {
		return nil, false
	}
	return data, true
}

var (
	// Claude Code built-in alias targets and models whose top-level settings
	// effortLevel does not apply (defaulting to medium). Verified against
	// Claude Code 2.1.348; keep in sync with agentConfigReadPy and newAgentPolicy.ts.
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
	claudeAliasRE         = regexp.MustCompile(`(?i)^(fable|opus|sonnet|haiku)(\[1m\])?$`)
	claudeDefaultMediumRE = regexp.MustCompile(`(?i)(?:^|[/.])claude-(?:(?:opus|sonnet|haiku)-5-5|fable-5-2)(?:$|\[|-|@|:)`)
)

type claudeSettingsMerged struct {
	topModel     string
	topEffort    string
	env          map[string]string
	modelEfforts map[string]string
}

// mergeClaudeSettingsLayer merges a single Claude Code settings JSON document
// into dst (per-variable env merge and per-model modelSettings merge).
func mergeClaudeSettingsLayer(raw []byte, dst *claudeSettingsMerged) {
	var doc map[string]json.RawMessage
	if json.Unmarshal(raw, &doc) != nil || doc == nil {
		return
	}
	if v, ok := doc["model"]; ok {
		var s string
		if json.Unmarshal(v, &s) == nil {
			if clean := sanitizeLaunchModel("claude", s); clean != "" {
				dst.topModel = clean
			}
		}
	}
	if v, ok := doc["effortLevel"]; ok {
		var s string
		if json.Unmarshal(v, &s) == nil {
			if clean := sanitizeLaunchEffort(s); clean != "" {
				dst.topEffort = clean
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
			if ev, ok := envMap["CLAUDE_CODE_EFFORT_LEVEL"]; ok {
				var s string
				if json.Unmarshal(ev, &s) == nil {
					if clean := sanitizeLaunchEffort(s); clean != "" {
						dst.env["CLAUDE_CODE_EFFORT_LEVEL"] = clean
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
	envEffort := func(k string) string {
		if v := st.env[k]; v != "" {
			return v
		}
		if shellEnv != nil {
			return sanitizeLaunchEffort(shellEnv[k])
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

	rawModel := ""
	src := ""
	modelEnv := ""
	if am := envModel("ANTHROPIC_MODEL"); am != "" {
		rawModel = am
		src = "env"
		modelEnv = "ANTHROPIC_MODEL"
	} else if st.topModel != "" {
		rawModel = st.topModel
		src = "config"
	}

	actualModel := rawModel
	if rawModel != "" {
		if m := claudeAliasRE.FindStringSubmatch(rawModel); m != nil {
			ak := strings.ToLower(m[1])
			has1m := m[2] != ""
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
			} else {
				target := claudeBuiltinAliasModels[ak]
				if has1m {
					actualModel = target + "[1m]"
				} else {
					actualModel = target
				}
			}
		}
	}

	eff := ""
	effSrc := ""
	effEnv := ""
	if ee := envEffort("CLAUDE_CODE_EFFORT_LEVEL"); ee != "" {
		eff = ee
		effSrc = "env"
		effEnv = "CLAUDE_CODE_EFFORT_LEVEL"
	} else if actualModel != "" {
		for _, cand := range []string{rawModel, stripClaude1M(rawModel), actualModel, stripClaude1M(actualModel)} {
			if cand != "" {
				if me := st.modelEfforts[strings.ToLower(cand)]; me != "" {
					eff = me
					effSrc = "config"
					break
				}
			}
		}
		if eff == "" {
			if claudeDefaultMediumRE.MatchString(actualModel) {
				eff = "medium"
				effSrc = "model"
			} else if st.topEffort != "" {
				eff = st.topEffort
				effSrc = "config"
			}
		}
	} else if st.topEffort != "" {
		eff = st.topEffort
		effSrc = "config"
	}

	var modelEfforts map[string]string
	if len(st.modelEfforts) > 0 {
		modelEfforts = make(map[string]string, len(st.modelEfforts))
		for k, v := range st.modelEfforts {
			modelEfforts[k] = v
		}
	}

	if actualModel == "" && eff == "" && st.topEffort == "" && len(aliasModels) == 0 && len(modelEfforts) == 0 {
		return AgentModelPreview{}, false
	}
	if src == "" && (effSrc == "config" || effSrc == "env") {
		src = effSrc
	}
	return AgentModelPreview{
		Model:        actualModel,
		Effort:       eff,
		Source:       src,
		ModelEnv:     modelEnv,
		EffortSource: effSrc,
		EffortEnv:    effEnv,
		TopEffort:    st.topEffort,
		AliasModels:  aliasModels,
		ModelEfforts: modelEfforts,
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

	// 1. Claude Code: merge ~/.claude/settings.json -> <dir>/.claude/settings.json -> <dir>/.claude/settings.local.json, then resolve with shell env
	{
		st := claudeSettingsMerged{
			env:          map[string]string{},
			modelEfforts: map[string]string{},
		}
		if b, ok := readSafeConfigFile(home, filepath.Join(home, ".claude"), "settings.json", agentConfigMaxBytes); ok {
			mergeClaudeSettingsLayer(b, &st)
		}
		if dir != "" {
			if b, ok := readSafeConfigFile(dir, filepath.Join(dir, ".claude"), "settings.json", agentConfigMaxBytes); ok {
				mergeClaudeSettingsLayer(b, &st)
			}
			if b, ok := readSafeConfigFile(dir, filepath.Join(dir, ".claude"), "settings.local.json", agentConfigMaxBytes); ok {
				mergeClaudeSettingsLayer(b, &st)
			}
		}
		if preview, ok := resolveClaudePreview(st, env); ok {
			out["claude"] = preview
		}
	}

	// 2. Codex: ~/.codex/config.toml (+ profile table / <profile>.config.toml) -> <dir>/.codex/config.toml
	{
		var m, e string
		codexHome := filepath.Join(home, ".codex")
		if b, ok := readSafeConfigFile(home, codexHome, "config.toml", agentConfigMaxBytes); ok {
			lm, le, prof := parseCodexConfigTOML(b)
			if lm != "" {
				m = lm
			}
			if le != "" {
				e = le
			}
			if prof != "" {
				if pb, pok := readSafeConfigFile(home, codexHome, prof+".config.toml", agentConfigMaxBytes); pok {
					pm, pe, _ := parseCodexConfigTOML(pb)
					if pm != "" {
						m = pm
					}
					if pe != "" {
						e = pe
					}
				}
			}
		}
		if dir != "" {
			projCodex := filepath.Join(dir, ".codex")
			if b, ok := readSafeConfigFile(dir, projCodex, "config.toml", agentConfigMaxBytes); ok {
				lm, le, prof := parseCodexConfigTOML(b)
				if lm != "" {
					m = lm
				}
				if le != "" {
					e = le
				}
				if prof != "" {
					if pb, pok := readSafeConfigFile(home, codexHome, prof+".config.toml", agentConfigMaxBytes); pok {
						pm, pe, _ := parseCodexConfigTOML(pb)
						if pm != "" {
							m = pm
						}
						if pe != "" {
							e = pe
						}
					}
				}
			}
		}
		if m != "" || e != "" {
			out["codex"] = AgentModelPreview{Model: m, Effort: e, Source: "config"}
		}
	}

	// 3. OpenCode: ~/.config/opencode/{config.json,opencode.jsonc,opencode.json} -> <dir>/{opencode.jsonc,opencode.json}
	{
		var m, e string
		ocRoot := filepath.Join(home, ".config", "opencode")
		for _, name := range []string{"config.json", "opencode.jsonc", "opencode.json"} {
			if b, ok := readSafeConfigFile(home, ocRoot, name, agentConfigMaxBytes); ok {
				lm, le := parseOpenCodeConfigJSONC(b)
				if lm != "" {
					m = lm
				}
				if le != "" {
					e = le
				}
			}
		}
		if dir != "" {
			for _, name := range []string{"opencode.jsonc", "opencode.json"} {
				if b, ok := readSafeConfigFile(dir, dir, name, agentConfigMaxBytes); ok {
					lm, le := parseOpenCodeConfigJSONC(b)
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
			out["opencode"] = AgentModelPreview{Model: m, Effort: e, Source: "config"}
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
