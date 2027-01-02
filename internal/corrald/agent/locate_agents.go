//go:build linux

package agent

import (
	"bytes"
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/corrald/proto"
)

const zeroSessionID = "00000000-0000-0000-0000-000000000000"

var (
	codexSubNameRe      = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	codexSubagentRe     = regexp.MustCompile(`"thread_source": *"(subagent|guardian_review)"|"source": *\{ *"subagent"[ ]*:`)
	codexExecOrigRe     = regexp.MustCompile(`"originator": *"codex_exec"`)
	codexRolloutFileRe  = regexp.MustCompile(`^rollout-([^_/]+)-([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})(?:_[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})?$`)
	payloadStartRe      = regexp.MustCompile(`"payload"[ ]*:[ ]*\{`)
	urlSchemeRe         = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*://`)
	settingEnvObjRe     = regexp.MustCompile(`"env"[ ]*:[ ]*\{([^}]*)\}`)
	nonCompactModelChar = regexp.MustCompile(`[^A-Za-z0-9._:-]`)
	codexMPArgRe        = regexp.MustCompile(`^model_provider[ \t]*=`)
	codexCfgMPArgRe     = regexp.MustCompile(`^--config=model_provider[ \t]*=`)
	piSessionFileRe     = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}-[0-9]{2}-[0-9]{2}(?:-[0-9]{1,9})?Z_([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})\.jsonl$`)
)

// --- Claude Code helpers (claudeConfigDirSh, emit_claude, claude_ep) ---

// claudeConfigDirFromEnv resolves CLAUDE_CONFIG_DIR from already-read
// environment entries, returning an error if reading /proc/<pid>/cwd fails for
// a relative CLAUDE_CONFIG_DIR.
func (l *Locator) claudeConfigDirFromEnv(pidDir string, kvs []envKV) (string, error) {
	defaultDir := l.home + "/.claude"
	clcfg := defaultDir
	raw := firstEnvVal(kvs, "CLAUDE_CONFIG_DIR")
	if raw != "" && !strings.ContainsRune(raw, '\x01') {
		if strings.HasPrefix(raw, "/") {
			clcfg = raw
		} else {
			cwd, err := l.rd.readLink(proto.ReadProc, filepath.Join(pidDir, "cwd"))
			if err != nil {
				return "", err
			}
			if strings.HasPrefix(cwd, "/") {
				clcfg = cwd + "/" + raw
			}
		}
		if clcfg != defaultDir && l.rd.isDir(proto.ReadAgentLogsClaude, clcfg) {
			if realPath, err := l.rd.evalSymlinks(proto.ReadAgentLogsClaude, clcfg); err == nil && realPath != "" {
				clcfg = realPath
			}
		}
	}
	for clcfg != "/" && strings.HasSuffix(clcfg, "/") {
		clcfg = strings.TrimSuffix(clcfg, "/")
	}
	return clcfg, nil
}

// claudeConfigDir mirrors claude_cfg_dir <procdir> in claudeConfigDirSh.
func (l *Locator) claudeConfigDir(pidDir string) string {
	defaultDir := l.home + "/.claude"
	kvs, err := l.rd.readProcEnv(pidDir, proto.ReadEnvClaudeConfigDir)
	if err != nil {
		clcfg := defaultDir
		for clcfg != "/" && strings.HasSuffix(clcfg, "/") {
			clcfg = strings.TrimSuffix(clcfg, "/")
		}
		return clcfg
	}
	clcfg, err := l.claudeConfigDirFromEnv(pidDir, kvs)
	if err != nil {
		clcfg = defaultDir
		for clcfg != "/" && strings.HasSuffix(clcfg, "/") {
			clcfg = strings.TrimSuffix(clcfg, "/")
		}
		return clcfg
	}
	return clcfg
}

// jsonAfter mirrors json_after in convoLocateWith.
func jsonAfter(c, key string) (string, bool) {
	needle := `"` + key + `"`
	idx := strings.Index(c, needle)
	if idx < 0 {
		return "", false
	}
	r := c[idx+len(needle):]
	for strings.HasPrefix(r, " ") {
		r = r[1:]
	}
	if !strings.HasPrefix(r, ":") {
		return "", false
	}
	r = r[1:]
	for strings.HasPrefix(r, " ") {
		r = r[1:]
	}
	return r, true
}

func jsonStr(c, key string) string {
	r, ok := jsonAfter(c, key)
	if !ok || !strings.HasPrefix(r, `"`) {
		return ""
	}
	r = r[1:]
	end := strings.IndexByte(r, '"')
	if end < 0 {
		return ""
	}
	return r[:end]
}

func jsonNum(c, key string) string {
	r, ok := jsonAfter(c, key)
	if !ok {
		return ""
	}
	for strings.HasPrefix(r, `"`) {
		r = r[1:]
	}
	i := 0
	for i < len(r) && r[i] >= '0' && r[i] <= '9' {
		i++
	}
	return r[:i]
}

func (l *Locator) isSideCopy(pidDir string) bool {
	kvs, err := l.rd.readProcEnv(pidDir, proto.ReadEnvCorralSideCopy)
	if err != nil {
		return false
	}
	for _, kv := range kvs {
		if kv.key == "CORRAL_SIDE_COPY" && kv.val == "1" {
			return true
		}
	}
	return false
}

// parseClaudeSession reads and validates a Claude session JSON file against
// /proc/<pid>/stat. Returns:
//   - ok=1: valid interactive/normal Claude Code session (with optional message name)
//   - ok=2: Corral side-question copy (sdk-cli + CORRAL_SIDE_COPY=1) to ignore
//   - ok=0: invalid or mismatched process
func (l *Locator) parseClaudeSession(pid, sessionFile string) (st procStat, sid, ps, name string, ok int) {
	pidDir := filepath.Join(l.procRoot, pid)
	if !l.rd.isRegularFile(proto.ReadAgentLogsClaude, sessionFile) ||
		!l.rd.isReadableFile(proto.ReadProc, filepath.Join(pidDir, "environ")) {
		return procStat{}, "", "", "", 0
	}
	st, statOK := l.readProcStat(pid)
	if !statOK {
		return procStat{}, "", "", "", 0
	}
	raw, err := l.rd.readFileLimit(proto.ReadAgentLogsClaude, sessionFile, 65536)
	if err != nil {
		return procStat{}, "", "", "", 0
	}
	c := strings.ReplaceAll(string(raw), "\n", "")
	sid = jsonStr(c, "sessionId")
	ps = jsonNum(c, "procStart")
	if !isAllDigits(ps) || ps != st.start || !isUUID(sid) {
		return procStat{}, "", "", "", 0
	}
	if jsonStr(c, "entrypoint") == "sdk-cli" && l.isSideCopy(pidDir) {
		return st, sid, ps, "", 2
	}
	var sf struct {
		Name json.RawMessage `json:"name"`
	}
	if json.Unmarshal(raw, &sf) == nil && len(sf.Name) > 0 {
		var rawName string
		if json.Unmarshal(sf.Name, &rawName) == nil {
			name = sanitizeClaudeSessionName(rawName)
		}
	}
	return st, sid, ps, name, 1
}

// clipUTF8Bytes truncates s to at most maxBytes bytes on a UTF-8 character
// boundary so no multi-byte rune is split.
func clipUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	end := 0
	for i, r := range s {
		w := utf8.RuneLen(r)
		if w < 0 {
			w = 1
		}
		if i+w > maxBytes {
			break
		}
		end = i + w
	}
	return s[:end]
}

// sanitizeClaudeSessionName trims and removes control characters from Claude
// Code's sessions/<pid>.json "name" field, clipping to at most 200 UTF-8 bytes.
func sanitizeClaudeSessionName(s string) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s))
	if s == "" {
		return ""
	}
	return clipUTF8Bytes(s, 200)
}

func encodeSingleLineJSONString(s string) string {
	if s == "" {
		return ""
	}
	for s != "" {
		b, err := json.Marshal(s)
		if err != nil || len(b) < 2 {
			return ""
		}
		enc := string(b[1 : len(b)-1])
		if len(enc) <= 200 {
			return enc
		}
		_, size := utf8.DecodeLastRuneInString(s)
		if size <= 0 {
			return ""
		}
		s = s[:len(s)-size]
	}
	return ""
}

// resolveClaudeLog finds the unambiguous log file for a Claude session, using
// literal directory reads (so glob metacharacters like [, *, ? in cfgDir are
// treated literally) and /proc/<pid>/fd/* to disambiguate when multiple
// projects contain <sid>.jsonl.
func (l *Locator) resolveClaudeLog(pid, cfgDir, sid string) string {
	projectsDir := cfgDir + "/projects"
	projEntries, err := l.rd.readDirNames(proto.ReadAgentLogsClaude, projectsDir)
	if err != nil {
		return ""
	}
	sort.Strings(projEntries)
	logPath := ""
	count := 0
	for _, name := range projEntries {
		if strings.HasPrefix(name, ".") {
			continue
		}
		m := projectsDir + "/" + name + "/" + sid + ".jsonl"
		if strings.ContainsRune(m, '\n') {
			continue
		}
		if !l.rd.isRegularFile(proto.ReadAgentLogsClaude, m) {
			continue
		}
		count++
		if count == 1 {
			logPath = m
		} else {
			logPath = ""
		}
	}
	if count <= 1 {
		return logPath
	}

	realCfg, _ := l.rd.evalSymlinks(proto.ReadAgentLogsClaude, cfgDir)
	fdMatches := 0
	pidDir := filepath.Join(l.procRoot, pid)
	for _, target := range l.listFDLinks(pidDir) {
		if strings.ContainsRune(target, '\n') {
			continue
		}
		matched := matchesClaudeProjectLog(target, cfgDir, sid)
		if !matched && realCfg != "" {
			matched = matchesClaudeProjectLog(target, realCfg, sid)
		}
		if !matched || !l.rd.isRegularFile(proto.ReadAgentLogsClaude, target) {
			continue
		}
		if fdMatches == 0 {
			logPath = target
			fdMatches = 1
		} else if logPath != target {
			logPath = ""
			fdMatches = 2
			break
		}
	}
	return logPath
}

// matchesClaudeProjectLog mimics shell case `"$base"/projects/*/"$sid".jsonl`.
func matchesClaudeProjectLog(target, base, sid string) bool {
	prefix := base + "/projects/"
	suffix := "/" + sid + ".jsonl"
	if !strings.HasPrefix(target, prefix) || !strings.HasSuffix(target, suffix) {
		return false
	}
	return len(target) >= len(prefix)+len(suffix)
}

// hostOf mirrors host_of in convoEndpointSh.
func hostOf(rawURL string) string {
	loc := urlSchemeRe.FindStringIndex(rawURL)
	if loc == nil {
		return ""
	}
	s := rawURL[loc[1]:]
	if i := strings.IndexAny(s, "/?#"); i >= 0 {
		s = s[:i]
	}
	if at := strings.IndexByte(s, '@'); at >= 0 {
		s = s[at+1:]
	}
	if len(s) > 120 {
		s = s[:120]
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '.' || c == ':' || c == '_' || c == '-') {
			return ""
		}
	}
	return s
}

type claudeSettingsSubset struct {
	ModelSettings     json.RawMessage `json:"modelSettings"`
	AutoCompactWindow json.RawMessage `json:"autoCompactWindow"`
	Env               *struct {
		BaseURL        json.RawMessage `json:"ANTHROPIC_BASE_URL"`
		AuthToken      json.RawMessage `json:"ANTHROPIC_AUTH_TOKEN"`
		APIKey         json.RawMessage `json:"ANTHROPIC_API_KEY"`
		AutoCompactPct json.RawMessage `json:"CLAUDE_AUTOCOMPACT_PCT_OVERRIDE"`
	} `json:"env"`
}

// rawJSONNonEmptyString inspects a raw JSON value slice directly and reports
// whether it encodes a non-empty JSON string, without unmarshaling or copying
// secret contents into a Go string.
func rawJSONNonEmptyString(raw json.RawMessage) bool {
	b := bytes.TrimSpace(raw)
	if len(b) < 3 || b[0] != '"' || b[len(b)-1] != '"' {
		return false
	}
	return true
}

// bytesLastEnvFieldSpan locates the byte span [start, end) of the last string
// value for key inside the last `"env": { ... }` object in raw (matching
// setting_env's sed fallback without ever allocating a Go string for secrets).
func bytesLastEnvFieldSpan(raw []byte, key string) (int, int, bool) {
	flat := make([]byte, len(raw))
	for i, c := range raw {
		if c == '\n' {
			flat[i] = ' '
		} else {
			flat[i] = c
		}
	}
	defer clear(flat)

	allObjs := settingEnvObjRe.FindAllSubmatchIndex(flat, -1)
	if len(allObjs) == 0 {
		return 0, 0, false
	}
	objStart, objEnd := allObjs[len(allObjs)-1][2], allObjs[len(allObjs)-1][3]
	body := flat[objStart:objEnd]
	needle := []byte(`"` + key + `"`)

	found := false
	bestStart, bestEnd := 0, 0
	for pos := 0; pos < len(body); {
		idx := bytes.Index(body[pos:], needle)
		if idx < 0 {
			break
		}
		p := pos + idx + len(needle)
		for p < len(body) && body[p] == ' ' {
			p++
		}
		if p >= len(body) || body[p] != ':' {
			pos = pos + idx + len(needle)
			continue
		}
		p++
		for p < len(body) && body[p] == ' ' {
			p++
		}
		if p >= len(body) || body[p] != '"' {
			pos = p
			continue
		}
		p++
		end := bytes.IndexByte(body[p:], '"')
		if end < 0 {
			break
		}
		bestStart = objStart + p
		bestEnd = objStart + p + end
		found = true
		pos = p + end + 1
	}
	return bestStart, bestEnd, found
}

// readClaudeSettingEP extracts non-secret ANTHROPIC_BASE_URL and boolean
// presence flags for ANTHROPIC_AUTH_TOKEN / ANTHROPIC_API_KEY from settings
// file sf without ever storing secret values as Go strings.
func (l *Locator) readClaudeSettingEP(sf string) (baseURL string, hasAuthToken, hasAPIKey bool) {
	raw, err := l.rd.readFileLimit(proto.ReadAgentLogsClaude, sf, 65536)
	if err != nil || len(raw) == 0 {
		return "", false, false
	}
	defer clear(raw)

	var sub claudeSettingsSubset
	if err := json.Unmarshal(raw, &sub); err == nil && sub.Env != nil {
		if len(sub.Env.BaseURL) > 0 {
			var bu string
			if json.Unmarshal(sub.Env.BaseURL, &bu) == nil {
				if len(bu) > 400 {
					bu = bu[:400]
				}
				baseURL = bu
			}
		}
		hasAuthToken = rawJSONNonEmptyString(sub.Env.AuthToken)
		hasAPIKey = rawJSONNonEmptyString(sub.Env.APIKey)
		// Clear any raw slices that pointed into raw (already covered by defer clear(raw)).
		return baseURL, hasAuthToken, hasAPIKey
	}

	// Fallback for truncated or non-strict settings files: byte-only scan.
	if s, e, ok := bytesLastEnvFieldSpan(raw, "ANTHROPIC_BASE_URL"); ok && e > s {
		val := raw[s:e]
		if len(val) > 400 {
			val = val[:400]
		}
		baseURL = string(val)
	}
	if s, e, ok := bytesLastEnvFieldSpan(raw, "ANTHROPIC_AUTH_TOKEN"); ok && e > s {
		hasAuthToken = true
	}
	if s, e, ok := bytesLastEnvFieldSpan(raw, "ANTHROPIC_API_KEY"); ok && e > s {
		hasAPIKey = true
	}
	return baseURL, hasAuthToken, hasAPIKey
}

// claudeEndpoint mirrors claude_ep in convoEndpointSh (including the Python
// autoCompactWindow/pct extraction, implemented natively in Go). Secret auth
// variables (ANTHROPIC_AUTH_TOKEN, ANTHROPIC_API_KEY) are checked strictly for
// non-empty presence and are never extracted as strings.
func (l *Locator) claudeEndpoint(pid, cwd string) (ep, auth, ac string) {
	pidDir := filepath.Join(l.procRoot, pid)
	kvs, _ := l.rd.readProcEnv(
		pidDir,
		proto.ReadEnvAnthropicBaseURL,
		proto.ReadEnvClaudeCodeUseBedrock,
		proto.ReadEnvClaudeCodeUseVertex,
		proto.ReadEnvClaudeConfigDir,
		proto.ReadEnvClaudeAutoCompactPctOverride,
	)

	// Cap filtered non-secret env lines at 4096 bytes like claude_ep's `head -c 4096`.
	kvs = capEnvKVs(kvs, 4096)

	cfgd := firstEnvVal(kvs, "CLAUDE_CONFIG_DIR")
	if cfgd == "" || strings.ContainsRune(cfgd, '\x01') {
		cfgd = ""
	} else if !strings.HasPrefix(cfgd, "/") {
		if strings.HasPrefix(cwd, "/") {
			cfgd = cwd + "/" + cfgd
		} else {
			cfgd = ""
		}
	}
	if cfgd == "" {
		cfgd = l.home + "/.claude"
	}

	settingsFiles := []string{
		"/etc/claude-code/managed-settings.json",
		cwd + "/.claude/settings.local.json",
		cwd + "/.claude/settings.json",
		cfgd + "/settings.local.json",
		cfgd + "/settings.json",
	}

	var bu, au string
	for _, sf := range settingsFiles {
		if !l.rd.isReadableFile(proto.ReadAgentLogsClaude, sf) {
			continue
		}
		if bu != "" && au != "" {
			break
		}
		sbu, hasTok, hasKey := l.readClaudeSettingEP(sf)
		if bu == "" {
			bu = sbu
		}
		if au == "" {
			if hasTok {
				au = "token"
			} else if hasKey {
				au = "key"
			}
		}
	}
	if bu == "" {
		bu = firstEnvVal(kvs, "ANTHROPIC_BASE_URL")
	}
	if au == "" {
		if l.rd.readProcEnvHasNonEmpty(pidDir, proto.ReadEnvAnthropicAuthToken) {
			au = "token"
		} else if l.rd.readProcEnvHasNonEmpty(pidDir, proto.ReadEnvAnthropicAPIKey) {
			au = "key"
		}
	}
	switch firstEnvVal(kvs, "CLAUDE_CODE_USE_BEDROCK") {
	case "", "0", "false":
	default:
		au = "bedrock"
		bu = ""
	}
	switch firstEnvVal(kvs, "CLAUDE_CODE_USE_VERTEX") {
	case "", "0", "false":
	default:
		au = "vertex"
		bu = ""
	}
	if au == "" {
		au = "login"
	}
	auth = au
	if bu != "" {
		ep = hostOf(bu)
	}

	acp := firstEnvVal(kvs, "CLAUDE_AUTOCOMPACT_PCT_OVERRIDE")
	ac = l.computeClaudeAutoCompact(acp, settingsFiles)
	return ep, auth, ac
}

func capEnvKVs(kvs []envKV, limit int) []envKV {
	if len(kvs) == 0 {
		return nil
	}
	var b strings.Builder
	for _, kv := range kvs {
		b.WriteString(kv.key)
		b.WriteByte('=')
		b.WriteString(kv.val)
		b.WriteByte('\n')
		if b.Len() >= limit {
			break
		}
	}
	s := b.String()
	if len(s) > limit {
		s = s[:limit]
	}
	var out []envKV
	for _, line := range strings.Split(strings.TrimRight(s, "\n"), "\n") {
		if line == "" {
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok {
			out = append(out, envKV{key: k, val: v})
		}
	}
	return out
}

func (l *Locator) computeClaudeAutoCompact(envPct string, settingsFiles []string) string {
	type modelEntry struct {
		key string
		val int
	}
	seenModels := map[string]bool{}
	var models []modelEntry
	globalWindow := 0
	pct := 0

	for _, sf := range settingsFiles {
		raw, err := l.rd.readFile(proto.ReadAgentLogsClaude, sf)
		if err != nil {
			continue
		}
		// Decode only the targeted fields via json.RawMessage so unrelated
		// secrets inside "env" are skipped without being unmarshaled into
		// Go strings.
		var sub claudeSettingsSubset
		err = json.Unmarshal(raw, &sub)
		if err != nil {
			clear(raw)
			continue
		}
		if len(sub.ModelSettings) > 0 {
			for _, kv := range parseOrderedJSONObject(sub.ModelSettings) {
				var entry struct {
					AutoCompactWindow json.RawMessage `json:"autoCompactWindow"`
				}
				if err := json.Unmarshal(kv.val, &entry); err != nil || len(entry.AutoCompactWindow) == 0 {
					continue
				}
				var v any
				dec := json.NewDecoder(bytes.NewReader(entry.AutoCompactWindow))
				dec.UseNumber()
				if err := dec.Decode(&v); err != nil {
					continue
				}
				if w, ok := jsonPosInt(v); ok {
					lk := nonCompactModelChar.ReplaceAllString(strings.ToLower(kv.key), "")
					if len(lk) > 64 {
						lk = lk[:64]
					}
					if lk != "" && !seenModels[lk] {
						seenModels[lk] = true
						models = append(models, modelEntry{key: lk, val: w})
					}
				}
			}
		}
		if globalWindow == 0 && len(sub.AutoCompactWindow) > 0 {
			var v any
			dec := json.NewDecoder(bytes.NewReader(sub.AutoCompactWindow))
			dec.UseNumber()
			if err := dec.Decode(&v); err == nil {
				if w, ok := jsonPosInt(v); ok {
					globalWindow = w
				}
			}
		}
		if pct == 0 && sub.Env != nil && len(sub.Env.AutoCompactPct) > 0 {
			var v any
			dec := json.NewDecoder(bytes.NewReader(sub.Env.AutoCompactPct))
			dec.UseNumber()
			if err := dec.Decode(&v); err == nil {
				if n, ok := parseCompactPct(v); ok {
					pct = n
				}
			}
		}
		clear(raw)
	}

	if pct == 0 && envPct != "" {
		if n, err := strconv.Atoi(strings.TrimSpace(envPct)); err == nil && n >= 1 && n <= 100 {
			pct = n
		}
	}

	parts := make([]string, 0, len(models)+2)
	for _, m := range models {
		parts = append(parts, m.key+"="+strconv.Itoa(m.val))
	}
	if globalWindow > 0 {
		parts = append(parts, "global="+strconv.Itoa(globalWindow))
	}
	if pct > 0 {
		parts = append(parts, "pct="+strconv.Itoa(pct))
	}
	res := strings.Join(parts, ",")
	if len(res) > 512 {
		res = res[:512]
	}
	return res
}

type orderedRawKV struct {
	key string
	val json.RawMessage
}

func parseOrderedJSONObject(raw json.RawMessage) []orderedRawKV {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return nil
	}
	var out []orderedRawKV
	for dec.More() {
		ktok, err := dec.Token()
		if err != nil {
			break
		}
		key, ok := ktok.(string)
		if !ok {
			break
		}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			break
		}
		out = append(out, orderedRawKV{key: key, val: val})
	}
	return out
}

func jsonPosInt(v any) (int, bool) {
	switch n := v.(type) {
	case json.Number:
		if i, err := n.Int64(); err == nil {
			if i > 0 {
				return int(i), true
			}
			return 0, false
		}
		if f, err := n.Float64(); err == nil {
			if int(f) > 0 {
				return int(f), true
			}
		}
	case float64:
		if int(n) > 0 {
			return int(n), true
		}
	}
	return 0, false
}

func parseCompactPct(v any) (int, bool) {
	var s string
	switch x := v.(type) {
	case string:
		s = x
	case json.Number:
		s = x.String()
	default:
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n < 1 || n > 100 {
		return 0, false
	}
	return n, true
}

// --- Codex helpers (codexArgsAwk, codexFdsSh, codex_ep, meta_of) ---

var codexSkipNextArg = map[string]bool{
	"-c": true, "-m": true, "-p": true, "-s": true, "-a": true, "-C": true, "-i": true,
	"--config": true, "--model": true, "--profile": true, "--sandbox": true,
	"--ask-for-approval": true, "--cd": true, "--image": true, "--add-dir": true,
	"--local-provider": true, "--remote": true, "--remote-auth-token-env": true,
	"--enable": true, "--disable": true,
}

var codexNonInteractiveSubs = map[string]bool{
	"exec": true, "e": true, "exec-server": true, "review": true,
	"apply": true, "a": true, "login": true, "logout": true,
	"mcp": true, "mcp-server": true, "app-server": true,
	"completion": true, "sandbox": true, "debug": true, "cloud": true, "features": true,
}

// parseCodexArgs mirrors codexArgsAwk for both want=sub and want=resume/fork.
func parseCodexArgs(args []string) (sub string, second string) {
	skip := false
	var pos [2]string
	n := 0
	for i := 1; i < len(args); i++ {
		a := args[i]
		if skip {
			skip = false
			continue
		}
		if a == "--" {
			break
		}
		if strings.HasPrefix(a, "-") {
			if codexSkipNextArg[a] {
				skip = true
			}
			continue
		}
		pos[n] = a
		n++
		if n == 2 {
			break
		}
	}
	s := pos[0]
	if s != "" && !codexSubNameRe.MatchString(s) {
		s = ""
	}
	return s, pos[1]
}

func (l *Locator) codexSub(pid string) string {
	sub, _ := parseCodexArgs(l.readCmdlineArgs(pid))
	return sub
}

func (l *Locator) codexResumeOf(pid string) string {
	sub, arg2 := parseCodexArgs(l.readCmdlineArgs(pid))
	if sub == "resume" && isUUIDOrHyphenChars(arg2) {
		return strings.ToLower(arg2)
	}
	return ""
}

func (l *Locator) codexHomeErr(pidDir string) (string, error) {
	kvs, err := l.rd.readProcEnv(pidDir, proto.ReadEnvCodexHome)
	if err != nil {
		return "", err
	}
	cxhome := firstEnvVal(kvs, "CODEX_HOME")
	if cxhome == "" {
		cxhome = l.home + "/.codex"
	}
	return strings.TrimSuffix(cxhome, "/"), nil
}

func (l *Locator) codexHome(pidDir string) string {
	cxhome, err := l.codexHomeErr(pidDir)
	if err != nil {
		return strings.TrimSuffix(l.home+"/.codex", "/")
	}
	return cxhome
}

func (l *Locator) codexIsSubagent(logPath string) bool {
	head, err := l.rd.readFileLimit(proto.ReadAgentLogsCodex, logPath, 4096)
	if err != nil {
		return false
	}
	return codexSubagentRe.Match(head)
}

func codexLogSID(logPath string) string {
	base := path.Base(logPath)
	if !strings.HasPrefix(base, "rollout-") || !strings.HasSuffix(base, ".jsonl") {
		return ""
	}
	stem := strings.TrimSuffix(base, ".jsonl")
	m := codexRolloutFileRe.FindStringSubmatch(stem)
	if m == nil {
		return ""
	}
	return m[2]
}

func matchesCodexSessionRollout(link, cxhome string) bool {
	prefix := cxhome + "/sessions/"
	rest, ok := strings.CutPrefix(link, prefix)
	if !ok {
		return false
	}
	slash := strings.LastIndexByte(rest, '/')
	if slash < 0 {
		return false
	}
	base := rest[slash+1:]
	return strings.HasPrefix(base, "rollout-") && strings.HasSuffix(base, ".jsonl")
}

func matchesCodexWriterLock(link, cxhome string) (string, bool) {
	prefix := cxhome + "/thread-writer-locks/"
	if !strings.HasPrefix(link, prefix) || !strings.HasSuffix(link, ".lock") {
		return "", false
	}
	base := path.Base(link)
	id := strings.TrimSuffix(base, ".lock")
	if !isUUID(id) {
		return "", false
	}
	return id, true
}

func isAnyRolloutLink(link string) bool {
	if !strings.ContainsRune(link, '/') {
		return false
	}
	base := path.Base(link)
	return strings.HasPrefix(base, "rollout-") && strings.HasSuffix(base, ".jsonl")
}

type codexFdsResult struct {
	cxlog  string
	cxany  bool
	cxpend string
	cxnew  bool
}

// codexFds mirrors codex_fds in codexFdsSh.
func (l *Locator) codexFds(pidDir string, nowSec int64) codexFdsResult {
	cxhome := l.codexHome(pidDir)
	return l.codexFdsFrom(cxhome, l.listFDLinks(pidDir), nowSec)
}

func (l *Locator) codexFdsFrom(cxhome string, links []string, nowSec int64) codexFdsResult {
	var res codexFdsResult

	type lockInfo struct {
		id string
		t  int64
	}
	var locks []lockInfo
	var openLogs []string
	var bestLogMtime time.Time

	for _, link := range links {
		if link == "" || strings.ContainsRune(link, '\n') {
			continue
		}
		if isAnyRolloutLink(link) {
			res.cxany = true
		}
		if matchesCodexSessionRollout(link, cxhome) {
			openLogs = append(openLogs, strings.TrimSuffix(link, ".jsonl"))
			if l.codexIsSubagent(link) {
				continue
			}
			info, err := l.rd.stat(proto.ReadAgentLogsCodex, link)
			if res.cxlog == "" {
				res.cxlog = link
				if err == nil {
					bestLogMtime = info.ModTime()
				}
			} else if err == nil && (bestLogMtime.IsZero() || info.ModTime().After(bestLogMtime)) {
				res.cxlog = link
				bestLogMtime = info.ModTime()
			}
		} else if id, ok := matchesCodexWriterLock(link, cxhome); ok {
			if info, err := l.rd.stat(proto.ReadAgentLogsCodex, link); err == nil {
				locks = append(locks, lockInfo{id: id, t: info.ModTime().Unix()})
			}
		}
	}

	var hasRef bool
	var refT int64
	if res.cxlog != "" {
		stem := strings.TrimSuffix(res.cxlog, ".jsonl")
		for _, lk := range locks {
			if strings.HasSuffix(stem, "-"+lk.id) || strings.HasSuffix(stem, "_"+lk.id) {
				refT = lk.t
				hasRef = true
			}
		}
	}

	var pend string
	var hasPend bool
	var pt int64
	var tie bool
	for _, lk := range locks {
		if logListHasID(openLogs, lk.id) {
			continue
		}
		if res.cxlog != "" {
			if !hasRef {
				tie = true
				continue
			}
			if lk.t < refT {
				continue
			}
			if lk.t == refT {
				tie = true
				continue
			}
		}
		if nowSec-lk.t < 3 {
			res.cxnew = true
			continue
		}
		if !hasPend || lk.t > pt {
			pend = lk.id
			pt = lk.t
			hasPend = true
			tie = false
		} else if lk.t == pt {
			tie = true
		}
	}
	if tie {
		res.cxnew = true
	} else {
		res.cxpend = pend
	}
	return res
}

func logListHasID(stems []string, id string) bool {
	dash := "-" + id
	under := "_" + id
	for _, s := range stems {
		if strings.HasSuffix(s, dash) || strings.HasSuffix(s, under) {
			return true
		}
	}
	return false
}

// metaOf mirrors meta_of in convoLocateWith (first line, max 8192 bytes,
// substring after "payload":{, first "key":"value").
func (l *Locator) metaOf(logPath, key string) string {
	raw, err := l.rd.readFileLimit(proto.ReadAgentLogsCodex, logPath, 8192)
	if err != nil || len(raw) == 0 {
		return ""
	}
	if nl := bytes.IndexByte(raw, '\n'); nl >= 0 {
		raw = raw[:nl]
	}
	loc := payloadStartRe.FindIndex(raw)
	if loc == nil {
		return ""
	}
	return jsonStr(string(raw[loc[1]:]), key)
}

func (l *Locator) tomlOf(path, section, key string) string {
	raw, err := l.rd.readFile(proto.ReadAgentLogsCodex, path)
	if err != nil {
		return ""
	}
	curSec := ""
	for _, line := range strings.Split(string(raw), "\n") {
		trimLeft := strings.TrimLeft(line, " \t")
		if strings.HasPrefix(trimLeft, "[") {
			sec := strings.TrimPrefix(trimLeft, "[")
			sec = strings.TrimRight(sec, " \t\r")
			sec = strings.TrimSuffix(sec, "]")
			curSec = sec
			continue
		}
		trimmed := strings.Trim(line, " \t\r")
		if curSec != section {
			continue
		}
		if !strings.HasPrefix(trimmed, key) {
			continue
		}
		afterKey := strings.TrimLeft(trimmed[len(key):], " \t")
		if !strings.HasPrefix(afterKey, "=") {
			continue
		}
		rhs := strings.TrimLeft(afterKey[1:], " \t")
		rhs = strings.TrimPrefix(rhs, `"`)
		rhs = strings.TrimSuffix(rhs, `"`)
		if len(rhs) > 200 {
			rhs = rhs[:200]
		}
		return rhs
	}
	return ""
}

// codexEndpoint mirrors codex_ep in convoEndpointSh.
func (l *Locator) codexEndpoint(pid string) (ep, auth string) {
	pidDir := filepath.Join(l.procRoot, pid)
	kvs, _ := l.rd.readProcEnv(pidDir, proto.ReadEnvCodexHome, proto.ReadEnvOpenAIBaseURL)
	kvs = capEnvKVs(kvs, 2048)

	cfgd := firstEnvVal(kvs, "CODEX_HOME")
	if cfgd == "" {
		cfgd = l.home + "/.codex"
	}
	sf := cfgd + "/config.toml"

	args := l.readCmdlineArgs(pid)
	want := ""
	p := ""
	for _, arg := range args {
		if want == "c" {
			if codexMPArgRe.MatchString(arg) {
				_, rhs, _ := strings.Cut(arg, "=")
				rhs = strings.TrimLeft(rhs, " \t")
				rhs = strings.TrimPrefix(rhs, `"`)
				rhs = strings.TrimSuffix(rhs, `"`)
				p = "p=" + rhs
			}
			want = ""
			continue
		}
		if want == "p" {
			p = "f=" + arg
			want = ""
			continue
		}
		switch {
		case arg == "-c" || arg == "--config":
			want = "c"
		case arg == "-p" || arg == "--profile":
			want = "p"
		case codexCfgMPArgRe.MatchString(arg):
			rest := strings.TrimPrefix(arg, "--config=")
			_, rhs, _ := strings.Cut(rest, "=")
			rhs = strings.TrimLeft(rhs, " \t")
			rhs = strings.TrimPrefix(rhs, `"`)
			rhs = strings.TrimSuffix(rhs, `"`)
			p = "p=" + rhs
		case strings.HasPrefix(arg, "--profile="):
			p = "f=" + strings.TrimPrefix(arg, "--profile=")
		}
	}

	var au string
	if v, ok := strings.CutPrefix(p, "p="); ok {
		au = v
	} else if v, ok := strings.CutPrefix(p, "f="); ok {
		au = l.tomlOf(sf, "profiles."+v, "model_provider")
	}
	if au == "" {
		if prof := l.tomlOf(sf, "", "profile"); prof != "" {
			au = l.tomlOf(sf, "profiles."+prof, "model_provider")
		}
	}
	if au == "" {
		au = l.tomlOf(sf, "", "model_provider")
	}

	var bu string
	switch au {
	case "", "openai", "oss":
		bu = firstEnvVal(kvs, "OPENAI_BASE_URL")
	default:
		bu = l.tomlOf(sf, "model_providers."+au, "base_url")
	}
	if bu != "" {
		ep = hostOf(bu)
	}
	return ep, ""
}

// --- OpenCode helpers (oc_sub, oc_db, svdb, ocports) ---

var ocSkipNextArg = map[string]bool{
	"-m": true, "-s": true, "-p": true,
	"--model": true, "--session": true, "--prompt": true, "--agent": true,
	"--port": true, "--hostname": true, "--log-level": true, "--mdns-domain": true,
	"--cors": true, "--server": true, "--completions": true,
}

var ocNonInteractiveSubs = map[string]bool{
	"run": true, "serve": true, "web": true, "acp": true, "mcp": true,
	"auth": true, "agent": true, "upgrade": true, "update": true, "uninstall": true,
	"models": true, "stats": true, "export": true, "import": true, "github": true,
	"pr": true, "debug": true, "session": true, "completion": true, "generate": true,
	"attach": true, "api": true, "plugin": true, "service": true, "reload": true, "pair": true,
}

func ocSubFromArgs(args []string) string {
	skip := false
	for i := 1; i < len(args); i++ {
		a := args[i]
		if skip {
			skip = false
			continue
		}
		if a == "--" {
			return ""
		}
		if ocSkipNextArg[a] {
			skip = true
			continue
		}
		if ocNonInteractiveSubs[a] {
			return a
		}
	}
	return ""
}

func (l *Locator) ocSub(pid string) string {
	return ocSubFromArgs(l.readCmdlineArgs(pid))
}

func (l *Locator) ocDB(pidDir string) string {
	for _, link := range l.listFDLinks(pidDir) {
		if strings.ContainsRune(link, '\n') {
			continue
		}
		if strings.HasSuffix(link, "/opencode/opencode.db") {
			return link
		}
	}
	return ""
}

type ocServerInfo struct {
	pid  string
	ppid string
	db   string
}

type ocPortEntry struct {
	pid  string
	kind byte // 'L' or 'C'
	port uint64
}

func (l *Locator) readOCPorts(inodeOwner map[string]string) []ocPortEntry {
	var out []ocPortEntry
	for _, name := range []string{"tcp", "tcp6"} {
		raw, err := l.rd.readFile(proto.ReadProc, filepath.Join(l.procRoot, "net", name))
		if err != nil {
			continue
		}
		lines := strings.Split(string(raw), "\n")
		for i := 1; i < len(lines); i++ {
			fields := strings.Fields(lines[i])
			if len(fields) < 10 {
				continue
			}
			owner, ok := inodeOwner[fields[9]]
			if !ok {
				continue
			}
			state := fields[3]
			if state == "0A" {
				if _, hexPort, ok := strings.Cut(fields[1], ":"); ok {
					if port, err := strconv.ParseUint(hexPort, 16, 64); err == nil {
						out = append(out, ocPortEntry{pid: owner, kind: 'L', port: port})
					}
				}
			} else if state == "01" {
				if remAddr, hexPort, ok := strings.Cut(fields[2], ":"); ok && isLoopbackProcHex(remAddr) {
					if port, err := strconv.ParseUint(hexPort, 16, 64); err == nil {
						out = append(out, ocPortEntry{pid: owner, kind: 'C', port: port})
					}
				}
			}
		}
	}
	return out
}

func isLoopbackProcHex(r string) bool {
	if len(r) == 8 && r[6:8] == "7F" {
		return true
	}
	if r == "00000000000000000000000001000000" {
		return true
	}
	if len(r) == 32 && r[:24] == "0000000000000000FFFF0000" && r[30:32] == "7F" {
		return true
	}
	return false
}

func matchOCServiceDB(pid string, ports []ocPortEntry, svdb []ocServerInfo) string {
	dbByPID := make(map[string]string, len(svdb))
	for _, sv := range svdb {
		dbByPID[sv.pid] = sv.db
	}
	want := map[uint64]bool{}
	listenAt := map[uint64]string{}
	listenTwo := map[uint64]bool{}
	for _, e := range ports {
		if e.pid == pid && e.kind == 'C' {
			want[e.port] = true
			continue
		}
		if e.kind == 'L' {
			if prev, exists := listenAt[e.port]; exists && prev != e.pid {
				listenTwo[e.port] = true
			}
			listenAt[e.port] = e.pid
		}
	}
	got := ""
	for q := range want {
		if listenTwo[q] {
			continue
		}
		lp, ok := listenAt[q]
		if !ok {
			continue
		}
		d, ok := dbByPID[lp]
		if !ok {
			continue
		}
		if got != "" && got != d {
			got = ""
			break
		}
		got = d
	}
	if got != "" {
		return got
	}
	for _, sv := range svdb {
		if sv.ppid == pid {
			return sv.db
		}
	}
	return ""
}

// --- Agy helpers (agyFdsSh) ---

var agySkipNextArg = map[string]bool{
	"-i": true, "--prompt-interactive": true, "-r": true, "--resume": true,
	"--add-dir": true, "--agent": true, "--conversation": true, "--effort": true,
	"--hub-port": true, "--input-format": true, "--json-schema": true,
	"--log-file": true, "--mode": true, "--model": true, "--output-format": true,
	"--print-timeout": true, "--project": true, "--settings": true,
}

var agyNonInteractiveSubs = map[string]bool{
	"acp": true, "agent": true, "agents": true, "agentview": true, "changelog": true,
	"conversations": true, "help": true, "install": true, "login": true, "logout": true,
	"mcp": true, "mic-serve": true, "models": true, "plugin": true, "plugins": true,
	"remote-control": true, "server": true, "update": true, "usage": true,
}

func agyNonInterFromArgs(args []string) bool {
	skip := false
	for i := 1; i < len(args); i++ {
		a := args[i]
		if skip {
			skip = false
			continue
		}
		if a == "--" {
			return false
		}
		if a == "-p" || a == "--print" || a == "--prompt" || a == "--hub" ||
			strings.HasPrefix(a, "--print=") || strings.HasPrefix(a, "--prompt=") || strings.HasPrefix(a, "--hub=") {
			return true
		}
		if agySkipNextArg[a] {
			skip = true
			continue
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		return agyNonInteractiveSubs[a]
	}
	return false
}

func (l *Locator) agyNonInter(pid string) bool {
	return agyNonInterFromArgs(l.readCmdlineArgs(pid))
}

func agyConvHintFromArgs(args []string) string {
	var hint string
	skip := false
	want := false
	for i := 1; i < len(args); i++ {
		a := args[i]
		if want {
			want = false
			if isUUID(a) {
				hint = strings.ToLower(a)
			}
			continue
		}
		if skip {
			skip = false
			continue
		}
		if a == "--" {
			break
		}
		if a == "--conversation" || a == "--resume" || a == "-r" {
			want = true
			continue
		}
		for _, pfx := range []string{"--conversation=", "--resume=", "-r="} {
			if strings.HasPrefix(a, pfx) {
				val := a[len(pfx):]
				if isUUID(val) {
					hint = strings.ToLower(val)
				}
				goto nextArg
			}
		}
		if agySkipNextArg[a] {
			skip = true
			continue
		}
	nextArg:
	}
	return hint
}

func agyParsePresenceLock(link string) (sid, agyBase string, ok bool) {
	if strings.ContainsRune(link, '\n') {
		return "", "", false
	}
	idx := strings.LastIndex(link, "/presence/")
	if idx < 0 || !strings.HasSuffix(link, ".lock") {
		return "", "", false
	}
	name := link[idx+len("/presence/"):]
	if strings.ContainsRune(name, '/') {
		return "", "", false
	}
	id := strings.TrimSuffix(name, ".lock")
	if !isUUID(id) {
		return "", "", false
	}
	return strings.ToLower(id), link[:idx], true
}

func agyHoldsSID(links []string, wantSID string) bool {
	want := strings.ToLower(strings.TrimSpace(wantSID))
	if !isUUID(want) {
		return false
	}
	for _, link := range links {
		if sid, _, ok := agyParsePresenceLock(link); ok && sid == want {
			return true
		}
	}
	return false
}

func (l *Locator) agyFdsFromLinksHint(links []string, hintSID string) (sid, logPath string) {
	want := strings.ToLower(strings.TrimSpace(hintSID))
	if !isUUID(want) || want == zeroSessionID {
		want = ""
	}
	var bestSID, bestBase string
	for _, link := range links {
		lsid, lbase, ok := agyParsePresenceLock(link)
		if !ok {
			continue
		}
		if want != "" && lsid == want {
			bestSID, bestBase = lsid, lbase
			break
		}
		if bestSID == "" {
			bestSID, bestBase = lsid, lbase
			if want == "" {
				break
			}
		}
	}
	if bestSID == "" {
		return "", ""
	}
	cand := bestBase + "/brain/" + bestSID + "/.system_generated/logs/transcript_full.jsonl"
	if l.rd.isRegularFile(proto.ReadAgentLogsAgy, cand) {
		logPath = cand
	}
	return bestSID, logPath
}

func (l *Locator) agyFdsFromLinks(links []string) (sid, logPath string) {
	return l.agyFdsFromLinksHint(links, "")
}

func (l *Locator) agyFds(pidDir string) (sid, logPath string) {
	links := l.listFDLinks(pidDir)
	hint := agyConvHintFromArgs(l.readCmdlineArgsDir(pidDir))
	return l.agyFdsFromLinksHint(links, hint)
}

// --- Devin helpers (devinFdsSh, devinLocateSh) ---

var dvSkipValArg = map[string]bool{
	"--prompt-file": true, "--config": true, "--permission-mode": true,
	"--process-model": true, "--model": true, "--verbosity": true,
}

var dvSkipOptValArg = map[string]bool{
	"-r": true, "--resume": true, "--export": true, "--respect-workspace-trust": true,
}

func dvInterFromArgs(args []string) bool {
	skip := 0
	for i := 1; i < len(args); i++ {
		a := args[i]
		if skip == 1 {
			skip = 0
			continue
		}
		if skip == 2 {
			skip = 0
			if !strings.HasPrefix(a, "-") {
				continue
			}
		}
		if a == "--" {
			return true
		}
		if a == "-p" || a == "--print" || strings.HasPrefix(a, "--print=") {
			return false
		}
		if dvSkipValArg[a] {
			skip = 1
			continue
		}
		if dvSkipOptValArg[a] {
			skip = 2
			continue
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		return false
	}
	return true
}

func (l *Locator) dvInter(pid string) bool {
	return dvInterFromArgs(l.readCmdlineArgs(pid))
}

func dvFdsFromLinks(links []string) (dvsid, dvdb, dvdir string) {
	dvn := 0
	for _, link := range links {
		if strings.ContainsRune(link, '\n') {
			continue
		}
		if idx := strings.LastIndex(link, "/devin/cli/session_locks/"); idx >= 0 && strings.HasSuffix(link, ".lock") {
			name := link[idx+len("/devin/cli/session_locks/"):]
			if strings.ContainsRune(name, '/') {
				continue
			}
			id := strings.TrimSuffix(name, ".lock")
			if !isDevinLockID(id) {
				continue
			}
			if id != dvsid {
				dvsid = id
				dvdir = link[:idx+len("/devin/cli")]
				dvn++
			}
		} else if strings.HasSuffix(link, "/devin/cli/sessions.db") {
			dvdb = link
		}
	}
	if dvn > 1 {
		dvsid = ""
		dvdir = ""
	}
	return dvsid, dvdb, dvdir
}

func (l *Locator) dvFds(pidDir string) (dvsid, dvdb, dvdir string) {
	return dvFdsFromLinks(l.listFDLinks(pidDir))
}

func isDevinLockID(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
			return false
		}
	}
	return true
}

func (l *Locator) xdgDataHome() string {
	if l.xdgDataHomeOverride != nil {
		return *l.xdgDataHomeOverride
	}
	return l.rd.readSelfEnv(proto.ReadEnvXDGDataHome)
}

func (l *Locator) selfClaudeConfigDir() string {
	if l.claudeConfigDirOverride != nil {
		return *l.claudeConfigDirOverride
	}
	return l.rd.readSelfEnv(proto.ReadEnvClaudeConfigDir)
}

// --- pi coding agent helpers (piFdsSh, piLocateSh) ---

// isPiExePath reports whether /proc/<pid>/exe resolves to node, bun, or pi
// (stripping Linux's " (deleted)" suffix when an executable is replaced).
func isPiExePath(exe string) bool {
	if exe == "" {
		return false
	}
	exe = strings.TrimSuffix(exe, " (deleted)")
	switch path.Base(exe) {
	case "node", "bun", "pi":
		return true
	}
	return false
}

func piTrimTrailingSlash(p string) string {
	for p != "/" && strings.HasSuffix(p, "/") {
		p = strings.TrimSuffix(p, "/")
	}
	return p
}

// piNormPath mirrors pi_norm_path in piFdsSh.
func piNormPath(raw, cwd, home string) (string, bool) {
	if raw == "" || strings.ContainsAny(raw, "\n\t\x01\x1f") {
		return "", false
	}
	home = piTrimTrailingSlash(home)
	p := raw
	switch {
	case p == "~":
		p = home
	case strings.HasPrefix(p, "~/"):
		p = home + "/" + strings.TrimPrefix(p, "~/")
	case strings.HasPrefix(p, "/"):
	default:
		if !strings.HasPrefix(cwd, "/") {
			return "", false
		}
		p = cwd + "/" + p
	}
	for strings.Contains(p, "//") {
		p = strings.ReplaceAll(p, "//", "/")
	}
	p = piTrimTrailingSlash(p)
	if strings.Contains("/"+p+"/", "/../") || strings.Contains("/"+p+"/", "/./") {
		return "", false
	}
	return p, true
}

// piRealPath resolves p's canonical path (following symlinks via EvalSymlinks)
// and strips trailing slashes except "/".
func (l *Locator) piRealPath(p string) (string, bool) {
	if p == "" {
		return "", false
	}
	real, err := l.rd.evalSymlinks(proto.ReadAgentLogsPi, p)
	if err != nil || real == "" || !strings.HasPrefix(real, "/") {
		return "", false
	}
	return piTrimTrailingSlash(real), true
}

func piPathUnder(child, parent string) bool {
	if child == "" || parent == "" || !strings.HasPrefix(child, "/") || !strings.HasPrefix(parent, "/") {
		return false
	}
	if parent == "/" {
		return child != "/" && strings.HasPrefix(child, "/")
	}
	return strings.HasPrefix(child, parent+"/")
}

// piProjDir mirrors pi_proj_dir in piFdsSh and session-manager.ts:595.
func piProjDir(cwd string) string {
	s := piTrimTrailingSlash(cwd)
	if strings.HasPrefix(s, "/") || strings.HasPrefix(s, `\`) {
		s = s[1:]
	}
	s = strings.NewReplacer("/", "-", `\`, "-", ":", "-").Replace(s)
	return "--" + s + "--"
}

func piFileSID(name string) (string, bool) {
	m := piSessionFileRe.FindStringSubmatch(name)
	if m == nil {
		return "", false
	}
	return m[1], true
}

func (l *Locator) piHeaderCwd(filePath string) (string, bool) {
	head, err := l.rd.readFileLimit(proto.ReadAgentLogsPi, filePath, 8192)
	if err != nil || len(head) == 0 {
		return "", false
	}
	if i := bytes.IndexByte(head, '\n'); i >= 0 {
		head = head[:i]
	}
	var hdr struct {
		Type string `json:"type"`
		Cwd  string `json:"cwd"`
	}
	if json.Unmarshal(head, &hdr) != nil || hdr.Type != "session" {
		return "", false
	}
	cwd := piTrimTrailingSlash(hdr.Cwd)
	if cwd == "" {
		return "", false
	}
	return cwd, true
}

func (l *Locator) piSettingsSessionDir(agentDir, cwd string) (string, bool) {
	realHome, ok := l.piRealPath(l.home)
	if !ok {
		return "", false
	}
	dirInfo, err := l.rd.stat(proto.ReadAgentLogsPi, agentDir)
	if err != nil || !dirInfo.IsDir() || !l.rd.ownedByUID(proto.ReadAgentLogsPi, agentDir, l.uid) {
		return "", false
	}
	realAgent, ok := l.piRealPath(agentDir)
	if !ok || !piPathUnder(realAgent, realHome) {
		return "", false
	}
	sf := agentDir + "/settings.json"
	info, err := l.rd.lstat(proto.ReadAgentLogsPi, sf)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || !l.rd.ownedByUID(proto.ReadAgentLogsPi, sf, l.uid) {
		return "", false
	}
	realSF, ok := l.piRealPath(sf)
	if !ok || !piPathUnder(realSF, realAgent) {
		return "", false
	}
	raw, err := l.rd.readFileLimit(proto.ReadAgentLogsPi, realSF, 65536)
	if err != nil || len(raw) == 0 {
		return "", false
	}
	defer clear(raw)
	// Read ONLY the "sessionDir" key.
	c := strings.NewReplacer("\r", " ", "\n", " ", "\t", " ").Replace(string(raw))
	v := jsonStr(c, "sessionDir")
	if v == "" || strings.ContainsRune(v, '\\') {
		return "", false
	}
	return piNormPath(v, cwd, l.home)
}

func (l *Locator) piResolveDir(pidDir, cwd string) (sessDir string, flat bool) {
	kvs, _ := l.rd.readProcEnv(pidDir, proto.ReadEnvPiCodingAgentSessionDir, proto.ReadEnvPiCodingAgentDir)
	kvs = capEnvKVs(kvs, 4096)
	senv := firstEnvVal(kvs, "PI_CODING_AGENT_SESSION_DIR")
	aenv := firstEnvVal(kvs, "PI_CODING_AGENT_DIR")

	home := piTrimTrailingSlash(l.home)
	if senv != "" {
		if p, ok := piNormPath(senv, cwd, home); ok {
			return p, true
		}
		return "", false
	}
	agentDir := home + "/.pi/agent"
	if aenv != "" {
		p, ok := piNormPath(aenv, cwd, home)
		if !ok {
			return "", false
		}
		agentDir = p
	}
	if sd, ok := l.piSettingsSessionDir(agentDir, cwd); ok {
		return sd, true
	}
	if cwd == "" {
		return "", false
	}
	return agentDir + "/sessions/" + piProjDir(cwd), false
}

func (l *Locator) piNewestFile(sessDir string, flat bool, cwd string) (bestPath, bestSID, bestMsStr string) {
	dirInfo, err := l.rd.stat(proto.ReadAgentLogsPi, sessDir)
	if err != nil || !dirInfo.IsDir() || !l.rd.ownedByUID(proto.ReadAgentLogsPi, sessDir, l.uid) {
		return "", "", ""
	}
	realHome, ok := l.piRealPath(l.home)
	if !ok {
		return "", "", ""
	}
	realDir, ok := l.piRealPath(sessDir)
	if !ok || !piPathUnder(realDir, realHome) {
		return "", "", ""
	}
	names, err := l.rd.readDirNames(proto.ReadAgentLogsPi, sessDir)
	if err != nil {
		return "", "", ""
	}
	sort.Strings(names)
	normCwd := piTrimTrailingSlash(cwd)
	if normCwd == "" {
		return "", "", ""
	}

	var bestSec int64
	var bestMs int
	var bestName string
	for _, name := range names {
		sid, ok := piFileSID(name)
		if !ok {
			continue
		}
		full := sessDir + "/" + name
		info, err := l.rd.lstat(proto.ReadAgentLogsPi, full)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			continue
		}
		if !l.rd.ownedByUID(proto.ReadAgentLogsPi, full, l.uid) {
			continue
		}
		realFile, ok := l.piRealPath(full)
		if !ok || !piPathUnder(realFile, realDir) {
			continue
		}
		hcwd, ok := l.piHeaderCwd(realFile)
		if !ok || hcwd != normCwd {
			continue
		}
		mt := info.ModTime()
		sec := mt.Unix()
		ms := mt.Nanosecond() / 1e6
		if bestPath == "" || sec > bestSec || (sec == bestSec && ms > bestMs) || (sec == bestSec && ms == bestMs && name > bestName) {
			bestPath = realFile
			bestSID = sid
			bestSec = sec
			bestMs = ms
			bestName = name
		}
	}
	if bestPath != "" {
		bestMsStr = strconv.FormatInt(bestSec, 10) + leftPad3(bestMs)
	}
	return bestPath, bestSID, bestMsStr
}

func leftPad3(n int) string {
	if n < 0 {
		n = 0
	}
	if n > 999 {
		n = 999
	}
	s := strconv.Itoa(n)
	for len(s) < 3 {
		s = "0" + s
	}
	return s
}
