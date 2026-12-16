package web

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

const (
	agentLaunchInfoTimeout  = 3 * time.Second
	agentLaunchInfoCacheTTL = 60 * time.Second
	agentCapReuseTTL        = 5 * time.Minute
	agentLaunchInfoOutMax   = 8 << 10
	agentLaunchCacheMaxEnt  = 256
)

var launchInfoAgentKinds = []string{"claude", "codex", "opencode", "agy", "devin"}

// AgentModelPreview is the sanitized model + reasoning effort inferred for a
// startable agent CLI from its host config files (or shell env when available).
type AgentModelPreview struct {
	Model        string            `json:"model,omitempty"`
	Effort       string            `json:"effort,omitempty"`
	Source       string            `json:"source,omitempty"`        // "config" or "env"
	ModelEnv     string            `json:"model_env,omitempty"`     // fixed env var name when model came from env
	EffortSource string            `json:"effort_source,omitempty"` // "config", "env", or "model"
	EffortEnv    string            `json:"effort_env,omitempty"`    // "CLAUDE_CODE_EFFORT_LEVEL" when effort came from env
	TopEffort    string            `json:"top_effort,omitempty"`    // Claude top-level settings effortLevel
	AliasModels  map[string]string `json:"alias_models,omitempty"`  // Claude alias ("fable"|"opus"|"sonnet"|"haiku") -> env-mapped model
	ModelEfforts map[string]string `json:"model_efforts,omitempty"` // Claude merged modelSettings[k].effortLevel
}

// AgentPreflightResult summarizes pre-launch readiness for a (session, dir) pair.
type AgentPreflightResult struct {
	DirOK           bool              `json:"dir_ok"`
	DirError        string            `json:"dir_error,omitempty"` // "not_found", "not_dir", "not_accessible", "bad_format"
	Agents          map[string]string `json:"agents,omitempty"`    // kind -> "installed" | "missing" | "unknown"
	Backend         string            `json:"backend,omitempty"`   // "herdr" | "tmux"
	BackendOK       bool              `json:"backend_ok"`
	BackendError    string            `json:"backend_error,omitempty"` // "herdr_unavailable" | "tmux_unavailable" | "not_running"
	PreflightFailed bool              `json:"preflight_failed,omitempty"`
	CheckedAt       int64             `json:"checked_at,omitempty"`
}

// AgentLaunchInfo is returned by GET /api/sessions/{id}/agent-launch-info.
type AgentLaunchInfo struct {
	Models             map[string]AgentModelPreview `json:"models,omitempty"`
	Preflight          AgentPreflightResult         `json:"preflight"`
	InferredFromConfig bool                         `json:"inferred_from_config"`
	ClaudeEnvUnknown   bool                         `json:"claude_env_unknown,omitempty"`
}

type agentLaunchCacheKey struct {
	ownerID int64
	hostID  int64
	sessID  string
	dir     string
}

type agentLaunchCacheEntry struct {
	info      AgentLaunchInfo
	expiresAt time.Time
}

type agentLaunchFlight struct {
	done chan struct{}
	info AgentLaunchInfo
	ok   bool
}

type agentLaunchMetaCache struct {
	mu      sync.Mutex
	entries map[agentLaunchCacheKey]agentLaunchCacheEntry
	flights map[agentLaunchCacheKey]*agentLaunchFlight
}

func cloneAgentLaunchInfo(in AgentLaunchInfo) AgentLaunchInfo {
	out := in
	if len(in.Models) > 0 {
		out.Models = make(map[string]AgentModelPreview, len(in.Models))
		for k, v := range in.Models {
			cp := v
			if len(v.AliasModels) > 0 {
				cp.AliasModels = make(map[string]string, len(v.AliasModels))
				for ak, av := range v.AliasModels {
					cp.AliasModels[ak] = av
				}
			}
			if len(v.ModelEfforts) > 0 {
				cp.ModelEfforts = make(map[string]string, len(v.ModelEfforts))
				for mk, mv := range v.ModelEfforts {
					cp.ModelEfforts[mk] = mv
				}
			}
			out.Models[k] = cp
		}
	}
	if len(in.Preflight.Agents) > 0 {
		out.Preflight.Agents = make(map[string]string, len(in.Preflight.Agents))
		for k, v := range in.Preflight.Agents {
			out.Preflight.Agents[k] = v
		}
	}
	return out
}

func (c *agentLaunchMetaCache) get(key agentLaunchCacheKey, now time.Time) (AgentLaunchInfo, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		return AgentLaunchInfo{}, false
	}
	e, ok := c.entries[key]
	if !ok {
		return AgentLaunchInfo{}, false
	}
	if now.After(e.expiresAt) {
		delete(c.entries, key)
		return AgentLaunchInfo{}, false
	}
	return cloneAgentLaunchInfo(e.info), true
}

func (c *agentLaunchMetaCache) put(key agentLaunchCacheKey, info AgentLaunchInfo, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[agentLaunchCacheKey]agentLaunchCacheEntry{}
	}
	for k, e := range c.entries {
		if now.After(e.expiresAt) {
			delete(c.entries, k)
		}
	}
	if len(c.entries) >= agentLaunchCacheMaxEnt {
		c.entries = map[agentLaunchCacheKey]agentLaunchCacheEntry{}
	}
	c.entries[key] = agentLaunchCacheEntry{
		info:      cloneAgentLaunchInfo(info),
		expiresAt: now.Add(agentLaunchInfoCacheTTL),
	}
}

func (c *agentLaunchMetaCache) invalidateSession(sessID string) {
	if sessID == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for k := range c.entries {
		if k.sessID == sessID {
			delete(c.entries, k)
		}
	}
}

var (
	launchModelStdRE     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@\[\]-]{0,119}$`)
	launchModelDisplayRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@\[\] ()-]{0,119}$`)
	launchPureAlnumRE    = regexp.MustCompile(`^[a-z0-9]+$`)
	launchTokenSepRE     = regexp.MustCompile(`[-_./:@ ]`)
	launchAllowedEfforts = map[string]bool{
		"none":    true,
		"minimal": true,
		"low":     true,
		"medium":  true,
		"high":    true,
		"xhigh":   true,
		"max":     true,
		"ultra":   true,
	}
	launchSecretPrefixes = []string{
		"sk-", "sk_", "pk_", "ghp_", "gho_", "github_pat_",
		"xox", "akia", "aiza", "eyj", "ant-", "api_", "tok_", "secret",
	}
	launchAllowedClaudeModelEnvVars = map[string]bool{
		"ANTHROPIC_MODEL":                true,
		"ANTHROPIC_DEFAULT_FABLE_MODEL":  true,
		"ANTHROPIC_DEFAULT_OPUS_MODEL":   true,
		"ANTHROPIC_DEFAULT_SONNET_MODEL": true,
		"ANTHROPIC_DEFAULT_HAIKU_MODEL":  true,
	}
	launchAllowedClaudeEffortEnvVars = map[string]bool{
		"CLAUDE_CODE_EFFORT_LEVEL": true,
	}
	launchClaudeAliases = []string{"fable", "opus", "sonnet", "haiku"}
)

// sanitizeLaunchEffort validates a reasoning effort level against the strict
// allowlist, returning "" for unknown or "default" values.
func sanitizeLaunchEffort(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if launchAllowedEfforts[s] {
		return s
	}
	return ""
}

// sanitizeLaunchModel validates an extracted model string and rejects defaults,
// URLs, credential-like tokens, and control characters so secrets from malformed
// configs can never leak to the browser.
func sanitizeLaunchModel(kind, raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 120 {
		return ""
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return ""
		}
	}
	low := strings.ToLower(s)
	if low == "default" || low == "auto" {
		return ""
	}
	if strings.Contains(low, "://") || strings.ContainsAny(s, "?&=;\"'\\") ||
		strings.HasPrefix(low, "bearer ") || strings.HasPrefix(low, "basic ") {
		return ""
	}
	if strings.Contains(s, "@") && strings.Contains(s, ":") {
		return ""
	}
	for _, p := range launchSecretPrefixes {
		if strings.HasPrefix(low, p) {
			return ""
		}
	}
	if kind == "agy" {
		if !launchModelDisplayRE.MatchString(s) {
			return ""
		}
	} else {
		if !launchModelStdRE.MatchString(s) {
			return ""
		}
		if kind == "opencode" && !strings.Contains(s, "/") {
			return ""
		}
	}
	for _, seg := range launchTokenSepRE.Split(low, -1) {
		if len(seg) >= 32 && launchPureAlnumRE.MatchString(seg) {
			return ""
		}
	}
	return s
}

// agentConfigReadPy runs on the remote host under `python3 -I` (isolated mode).
// It reads ONLY fixed config file paths under $HOME and the target directory,
// enforces a strict 1 MiB cap (a settings.json with a long permission list passes 64 KiB), refuses symlinks resolving outside their config
// root directory, parses only model and reasoning effort, rejects secrets and
// "default", and prints nonce-tagged lines to stdout. Raw config bytes and
// secret fields never leave the host.
const agentConfigReadPy = `import json, os, re, stat, sys
try:
    import tomllib
except Exception:
    tomllib = None

MAX_BYTES = 1048576
NONCE = sys.argv[1]
DIR = sys.argv[2] if len(sys.argv) > 2 else ''
HOME = os.path.expanduser('~')

EFFORTS = {'none', 'minimal', 'low', 'medium', 'high', 'xhigh', 'max', 'ultra'}
STD_RE = re.compile(r'^[A-Za-z0-9][A-Za-z0-9._:/@\[\]-]{0,119}$')
DISP_RE = re.compile(r'^[A-Za-z0-9][A-Za-z0-9._:/@\[\] ()-]{0,119}$')
ALNUM_RE = re.compile(r'^[a-z0-9]+$')
PROF_RE = re.compile(r'^[A-Za-z0-9._-]{1,64}$')
SECRET_PRE = ('sk-', 'sk_', 'pk_', 'ghp_', 'gho_', 'github_pat_', 'xox', 'akia', 'aiza', 'eyj', 'ant-', 'api_', 'tok_', 'secret')

def clean_effort(v):
    if not isinstance(v, str):
        return ''
    s = v.strip().lower()
    return s if s in EFFORTS else ''

def clean_model(kind, v):
    if not isinstance(v, str):
        return ''
    s = v.strip()
    if not s or len(s) > 120:
        return ''
    for ch in s:
        o = ord(ch)
        if o < 32 or o > 126:
            return ''
    low = s.lower()
    if low in ('default', 'auto'):
        return ''
    if '://' in low or any(c in s for c in '?&=;"\'\\') or low.startswith('bearer ') or low.startswith('basic '):
        return ''
    if '@' in s and ':' in s:
        return ''
    if any(low.startswith(p) for p in SECRET_PRE):
        return ''
    if kind == 'agy':
        if not DISP_RE.match(s):
            return ''
    else:
        if not STD_RE.match(s):
            return ''
        if kind == 'opencode' and '/' not in s:
            return ''
    for seg in re.split(r'[-_./:@ ]', low):
        if len(seg) >= 32 and ALNUM_RE.match(seg):
            return ''
    return s

def split_effort(model):
    s = model.strip()
    if s.endswith(')'):
        idx = s.rfind(' (')
        if idx > 0:
            eff = clean_effort(s[idx+2:-1])
            if eff:
                return s[:idx].strip(), eff
    low = s.lower()
    for lvl in ('xhigh', 'minimal', 'medium', 'ultra', 'high', 'low', 'max'):
        if low.endswith('-' + lvl) and len(s) > len(lvl) + 1:
            return s[:-len(lvl)-1], lvl
    return s, ''

def safe_read(parent_root, cfg_root, rel_name):
    if not cfg_root or not rel_name or '..' in rel_name or os.path.isabs(rel_name):
        return None
    try:
        root_real = os.path.realpath(cfg_root)
        if not os.path.isdir(root_real):
            return None
        if parent_root:
            p_real = os.path.realpath(parent_root)
            if root_real != p_real and not root_real.startswith(p_real + os.sep):
                return None
        cand = os.path.join(cfg_root, rel_name)
        cand_real = os.path.realpath(cand)
        if not cand_real.startswith(root_real + os.sep):
            return None
        flags = os.O_RDONLY | getattr(os, 'O_NOFOLLOW', 0)
        fd = os.open(cand_real, flags)
        try:
            st = os.fstat(fd)
            if not stat.S_ISREG(st.st_mode) or st.st_size <= 0 or st.st_size > MAX_BYTES:
                return None
            chunks = []
            total = 0
            while total <= MAX_BYTES:
                buf = os.read(fd, MAX_BYTES + 1 - total)
                if not buf:
                    break
                chunks.append(buf)
                total += len(buf)
            if total > MAX_BYTES:
                return None
            return b''.join(chunks)
        finally:
            os.close(fd)
    except Exception:
        return None

def strip_jsonc(text):
    text = re.sub(r'"(?:\\.|[^"\\])*"|//[^\n]*|/\*[\s\S]*?\*/', lambda m: m.group(0) if m.group(0).startswith('"') else '', text)
    return re.sub(r',(\s*[}\]])', r'\1', text)

def parse_json(raw, jsonc=False):
    if not raw:
        return None
    try:
        s = raw.decode('utf-8')
        if jsonc:
            s = strip_jsonc(s)
        d = json.loads(s)
        return d if isinstance(d, dict) else None
    except Exception:
        return None

def parse_toml_value(v):
    v = v.strip()
    if not v:
        return ''
    if v[0] == '"':
        out = []
        esc = False
        for ch in v[1:]:
            if esc:
                out.append(ch)
                esc = False
            elif ch == '\\':
                esc = True
            elif ch == '"':
                return ''.join(out)
            else:
                out.append(ch)
        return ''
    if v[0] == "'":
        end = v.find("'", 1)
        return v[1:end] if end > 0 else ''
    return ''

def parse_codex_toml(raw):
    if not raw:
        return '', '', ''
    if tomllib is not None:
        try:
            d = tomllib.loads(raw.decode('utf-8'))
            if isinstance(d, dict):
                m = clean_model('codex', d.get('model', ''))
                e = clean_effort(d.get('model_reasoning_effort', ''))
                p = d.get('profile', '')
                p = p if isinstance(p, str) and PROF_RE.match(p) else ''
                if p and isinstance(d.get('profiles'), dict) and isinstance(d['profiles'].get(p), dict):
                    pd = d['profiles'][p]
                    pm = clean_model('codex', pd.get('model', ''))
                    pe = clean_effort(pd.get('model_reasoning_effort', ''))
                    if pm:
                        m = pm
                    if pe:
                        e = pe
                return m, e, p
        except Exception:
            pass
    m, e, prof = '', '', ''
    pm_map, pe_map = {}, {}
    sec = ''
    try:
        lines = raw.decode('utf-8', errors='replace').splitlines()
    except Exception:
        return '', '', ''
    for line in lines:
        line = line.strip()
        if not line or line.startswith('#'):
            continue
        if line.startswith('['):
            if line.startswith('[['):
                sec = '__arr__'
            elif ']' in line:
                sec = line[1:line.index(']')].strip()
            else:
                sec = '__bad__'
            continue
        if '=' not in line:
            continue
        k, v = line.split('=', 1)
        k = k.strip().strip('"\'')
        val = parse_toml_value(v)
        if not val:
            continue
        if sec == '':
            if k == 'model':
                cm = clean_model('codex', val)
                if cm:
                    m = cm
            elif k == 'model_reasoning_effort':
                ce = clean_effort(val)
                if ce:
                    e = ce
            elif k == 'profile' and PROF_RE.match(val):
                prof = val
        elif sec.startswith('profiles.'):
            pn = sec[9:].strip('"\'')
            if not PROF_RE.match(pn):
                continue
            if k == 'model':
                cm = clean_model('codex', val)
                if cm:
                    pm_map[pn] = cm
            elif k == 'model_reasoning_effort':
                ce = clean_effort(val)
                if ce:
                    pe_map[pn] = ce
    if prof:
        if prof in pm_map:
            m = pm_map[prof]
        if prof in pe_map:
            e = pe_map[prof]
    return m, e, prof

def emit(k, v):
    if v:
        sys.stdout.write(f'{NONCE} {k}={v}\n')

# 1. Claude Code
# Built-in alias targets and models whose top-level settings effortLevel does
# not apply (they default to medium unless overridden by CLAUDE_CODE_EFFORT_LEVEL
# or modelSettings). Verified against Claude Code 2.1.348; update this block
# when Claude Code bumps its default alias targets.
CLAUDE_BUILTIN_ALIASES = {
    'fable': 'claude-fable-5-2',
    'opus': 'claude-opus-5-5',
    'sonnet': 'claude-sonnet-5-5',
    'haiku': 'claude-haiku-5-5',
}
CLAUDE_ALIAS_ENV_VARS = {
    'fable': 'ANTHROPIC_DEFAULT_FABLE_MODEL',
    'opus': 'ANTHROPIC_DEFAULT_OPUS_MODEL',
    'sonnet': 'ANTHROPIC_DEFAULT_SONNET_MODEL',
    'haiku': 'ANTHROPIC_DEFAULT_HAIKU_MODEL',
}
CLAUDE_ALIAS_RE = re.compile(r'^(fable|opus|sonnet|haiku)(\[1m\])?$', re.I)
CLAUDE_DEFAULT_MEDIUM_RE = re.compile(r'(?:^|[/.])claude-(?:(?:opus|sonnet|haiku)-5-5|fable-5-2)(?:$|\[|-|@|:)', re.I)

c_top_model = ''
c_top_effort = ''
c_set_env = {}
c_model_efforts = {}
for parent, root, name in (
    (HOME, os.path.join(HOME, '.claude'), 'settings.json'),
    (DIR, os.path.join(DIR, '.claude'), 'settings.json') if DIR else (None, None, None),
    (DIR, os.path.join(DIR, '.claude'), 'settings.local.json') if DIR else (None, None, None),
):
    if not root:
        continue
    d = parse_json(safe_read(parent, root, name))
    if not d:
        continue
    lm = clean_model('claude', d.get('model', ''))
    if lm:
        c_top_model = lm
    le = clean_effort(d.get('effortLevel', ''))
    if le:
        c_top_effort = le
    env_d = d.get('env')
    if isinstance(env_d, dict):
        for ek in (
            'ANTHROPIC_MODEL',
            'ANTHROPIC_DEFAULT_FABLE_MODEL',
            'ANTHROPIC_DEFAULT_OPUS_MODEL',
            'ANTHROPIC_DEFAULT_SONNET_MODEL',
            'ANTHROPIC_DEFAULT_HAIKU_MODEL',
        ):
            ev = clean_model('claude', env_d.get(ek, ''))
            if ev:
                c_set_env[ek] = ev
        ee = clean_effort(env_d.get('CLAUDE_CODE_EFFORT_LEVEL', ''))
        if ee:
            c_set_env['CLAUDE_CODE_EFFORT_LEVEL'] = ee
    ms = d.get('modelSettings')
    if isinstance(ms, dict):
        for mk, mv in ms.items():
            if not isinstance(mv, dict):
                continue
            cmk = clean_model('claude', mk)
            me = clean_effort(mv.get('effortLevel', ''))
            if cmk and me:
                c_model_efforts[cmk.lower()] = me

def claude_env_model(k):
    return c_set_env.get(k) or clean_model('claude', os.environ.get(k, ''))

def claude_env_effort(k):
    return c_set_env.get(k) or clean_effort(os.environ.get(k, ''))

c_alias_env = {}
for ak, evar in CLAUDE_ALIAS_ENV_VARS.items():
    av = claude_env_model(evar)
    if av:
        c_alias_env[ak] = av

c_raw_model = ''
c_src = ''
c_model_env = ''
am_env = claude_env_model('ANTHROPIC_MODEL')
if am_env:
    c_raw_model = am_env
    c_src = 'env'
    c_model_env = 'ANTHROPIC_MODEL'
elif c_top_model:
    c_raw_model = c_top_model
    c_src = 'config'

cm = c_raw_model
if c_raw_model:
    m_alias = CLAUDE_ALIAS_RE.match(c_raw_model)
    if m_alias:
        ak = m_alias.group(1).lower()
        has_1m = bool(m_alias.group(2))
        if ak in c_alias_env:
            target = c_alias_env[ak]
            cand_m = (target + '[1m]') if (has_1m and not target.lower().endswith('[1m]')) else target
            cm = clean_model('claude', cand_m) or target
            c_src = 'env'
            c_model_env = CLAUDE_ALIAS_ENV_VARS[ak]
        else:
            target = CLAUDE_BUILTIN_ALIASES[ak]
            cm = (target + '[1m]') if has_1m else target

def strip_1m(s):
    return s[:-4] if s.lower().endswith('[1m]') else s

ce = ''
c_eff_src = ''
c_eff_env = ''
eff_env_val = claude_env_effort('CLAUDE_CODE_EFFORT_LEVEL')
if eff_env_val:
    ce = eff_env_val
    c_eff_src = 'env'
    c_eff_env = 'CLAUDE_CODE_EFFORT_LEVEL'
elif cm:
    for cand in (c_raw_model, strip_1m(c_raw_model), cm, strip_1m(cm)):
        if cand and cand.lower() in c_model_efforts:
            ce = c_model_efforts[cand.lower()]
            c_eff_src = 'config'
            break
    if not ce:
        if CLAUDE_DEFAULT_MEDIUM_RE.search(cm):
            ce = 'medium'
            c_eff_src = 'model'
        elif c_top_effort:
            ce = c_top_effort
            c_eff_src = 'config'
# (No model configured: Claude Code picks one itself, and the newest models
# ignore the top-level effortLevel, so no level is claimed here.)

if cm or ce or c_top_effort or c_alias_env or c_model_efforts:
    emit('model_claude', cm)
    emit('effort_claude', ce)
    if c_src:
        emit('src_claude', c_src)
    elif c_eff_src in ('config', 'env'):
        emit('src_claude', c_eff_src)
    emit('model_env_claude', c_model_env)
    emit('effort_src_claude', c_eff_src)
    emit('effort_env_claude', c_eff_env)
    emit('top_effort_claude', c_top_effort)
    for ak in ('fable', 'opus', 'sonnet', 'haiku'):
        if ak in c_alias_env:
            emit('alias_claude_' + ak, c_alias_env[ak])
    ms_idx = 0
    for mk, me in c_model_efforts.items():
        if ms_idx >= 32:
            break
        emit(f'ms_claude_{ms_idx}', f'{mk} {me}')
        ms_idx += 1

# 2. Codex
xm, xe = '', ''
cx_home = os.path.join(HOME, '.codex')
lm, le, prof = parse_codex_toml(safe_read(HOME, cx_home, 'config.toml'))
if lm:
    xm = lm
if le:
    xe = le
if prof:
    pm, pe, _ = parse_codex_toml(safe_read(HOME, cx_home, prof + '.config.toml'))
    if pm:
        xm = pm
    if pe:
        xe = pe
if DIR:
    lm, le, prof = parse_codex_toml(safe_read(DIR, os.path.join(DIR, '.codex'), 'config.toml'))
    if lm:
        xm = lm
    if le:
        xe = le
    if prof:
        pm, pe, _ = parse_codex_toml(safe_read(HOME, cx_home, prof + '.config.toml'))
        if pm:
            xm = pm
        if pe:
            xe = pe
if xm or xe:
    emit('model_codex', xm)
    emit('effort_codex', xe)
    emit('src_codex', 'config')

# 3. OpenCode
om, oe = '', ''
oc_root = os.path.join(HOME, '.config', 'opencode')
for parent, root, name in (
    (HOME, oc_root, 'config.json'),
    (HOME, oc_root, 'opencode.jsonc'),
    (HOME, oc_root, 'opencode.json'),
    (DIR, DIR, 'opencode.jsonc') if DIR else (None, None, None),
    (DIR, DIR, 'opencode.json') if DIR else (None, None, None),
):
    if not root:
        continue
    d = parse_json(safe_read(parent, root, name), jsonc=True)
    if not d:
        continue
    lm = clean_model('opencode', d.get('model', ''))
    le = clean_effort(d.get('variant', ''))
    ag = d.get('agent')
    if isinstance(ag, dict) and isinstance(ag.get('build'), dict):
        bm = clean_model('opencode', ag['build'].get('model', ''))
        if bm:
            lm = bm
        bv = clean_effort(ag['build'].get('variant', ''))
        if bv:
            le = bv
    if lm:
        om = lm
    if le:
        oe = le
if om or oe:
    emit('model_opencode', om)
    emit('effort_opencode', oe)
    emit('src_opencode', 'config')

# 4. Devin
dm, de = '', ''
for parent, root, name in (
    (HOME, os.path.join(HOME, '.config', 'devin'), 'config.json'),
    (DIR, os.path.join(DIR, '.devin'), 'config.json') if DIR else (None, None, None),
    (DIR, os.path.join(DIR, '.devin'), 'config.local.json') if DIR else (None, None, None),
):
    if not root:
        continue
    d = parse_json(safe_read(parent, root, name), jsonc=True)
    if not d or not isinstance(d.get('agent'), dict):
        continue
    ag = d['agent']
    lm = clean_model('devin', ag.get('model', ''))
    le = clean_effort(ag.get('reasoning_effort', '')) or clean_effort(ag.get('effort', ''))
    if lm and not le:
        base, eff = split_effort(lm)
        if eff and clean_model('devin', base):
            lm, le = base, eff
    if lm:
        dm = lm
    if le:
        de = le
if dm or de:
    emit('model_devin', dm)
    emit('effort_devin', de)
    emit('src_devin', 'config')

# 5. Antigravity (agy)
ad = parse_json(safe_read(HOME, os.path.join(HOME, '.gemini', 'antigravity-cli'), 'settings.json'))
if ad:
    am = clean_model('agy', ad.get('model', ''))
    ae = clean_effort(ad.get('effort', ''))
    if am and not ae:
        base, eff = split_effort(am)
        if eff and clean_model('agy', base):
            am, ae = base, eff
    if am or ae:
        emit('model_agy', am)
        emit('effort_agy', ae)
        emit('src_agy', 'config')
`

// agentLaunchInfoScript runs a single fast read-only remote pass to verify
// directory existence/accessibility, optional agent CLI presence, backend
// availability (herdr or tmux), and parsed CLI model/effort settings.
const agentLaunchInfoScript = `N=$1
raw_dir=$2
backend=$3
tsock=$4
hsock=$5
chk_agents=$6
py_src=$7
shbase=${SHELL:-/bin/sh}
shbase=${shbase##*/}
lenv_b="__CORRAL_LENV_B_9e4a__"
lenv_e="__CORRAL_LENV_E_9e4a__"
lenv_out=
lenv_ok=0
lpath=
cenv_m=
cenv_ef=
cenv_df=
cenv_do=
cenv_ds=
cenv_dh=
case "$shbase" in
  bash|zsh|sh|dash|ksh|ash|fish)
    if command -v timeout >/dev/null 2>&1; then
      lenv_out=$(timeout 2 "${SHELL:-/bin/sh}" -lc 'echo; echo __CORRAL_LENV_B_9e4a__; env; echo __CORRAL_LENV_E_9e4a__' </dev/null 2>/dev/null || true)
    else
      lenv_out=$("${SHELL:-/bin/sh}" -lc 'echo; echo __CORRAL_LENV_B_9e4a__; env; echo __CORRAL_LENV_E_9e4a__' </dev/null 2>/dev/null || true)
    fi
    ;;
esac
if [ -n "$lenv_out" ]; then
  lenv_in=0
  while IFS= read -r lenv_ln; do
    if [ "$lenv_ln" = "$lenv_b" ]; then
      lenv_in=1
      lpath=
      cenv_m=
      cenv_ef=
      cenv_df=
      cenv_do=
      cenv_ds=
      cenv_dh=
    elif [ "$lenv_ln" = "$lenv_e" ]; then
      if [ "$lenv_in" = 1 ]; then
        lenv_ok=1
        break
      fi
    elif [ "$lenv_in" = 1 ]; then
      case "$lenv_ln" in
        PATH=*) lpath=${lenv_ln#PATH=} ;;
        ANTHROPIC_MODEL=*) cenv_m=${lenv_ln#ANTHROPIC_MODEL=} ;;
        CLAUDE_CODE_EFFORT_LEVEL=*) cenv_ef=${lenv_ln#CLAUDE_CODE_EFFORT_LEVEL=} ;;
        ANTHROPIC_DEFAULT_FABLE_MODEL=*) cenv_df=${lenv_ln#ANTHROPIC_DEFAULT_FABLE_MODEL=} ;;
        ANTHROPIC_DEFAULT_OPUS_MODEL=*) cenv_do=${lenv_ln#ANTHROPIC_DEFAULT_OPUS_MODEL=} ;;
        ANTHROPIC_DEFAULT_SONNET_MODEL=*) cenv_ds=${lenv_ln#ANTHROPIC_DEFAULT_SONNET_MODEL=} ;;
        ANTHROPIC_DEFAULT_HAIKU_MODEL=*) cenv_dh=${lenv_ln#ANTHROPIC_DEFAULT_HAIKU_MODEL=} ;;
      esac
    fi
  done <<EOF_LENV
$lenv_out
EOF_LENV
fi
if [ "$lenv_ok" = 1 ] && [ -n "$lpath" ]; then
  PATH="` + sshx.CommonUserPath + `:$lpath:$PATH"
else
  PATH="` + sshx.CommonUserPath + `:$PATH"
fi
` + agentSupplementPathBody + `
export PATH
say() { printf '\n%s %s=%s\n' "$N" "$1" "$2"; }
if [ "$lenv_ok" = 1 ]; then
  if [ -n "$cenv_m" ]; then export ANTHROPIC_MODEL="$cenv_m"; else unset ANTHROPIC_MODEL; fi
  if [ -n "$cenv_ef" ]; then export CLAUDE_CODE_EFFORT_LEVEL="$cenv_ef"; else unset CLAUDE_CODE_EFFORT_LEVEL; fi
  if [ -n "$cenv_df" ]; then export ANTHROPIC_DEFAULT_FABLE_MODEL="$cenv_df"; else unset ANTHROPIC_DEFAULT_FABLE_MODEL; fi
  if [ -n "$cenv_do" ]; then export ANTHROPIC_DEFAULT_OPUS_MODEL="$cenv_do"; else unset ANTHROPIC_DEFAULT_OPUS_MODEL; fi
  if [ -n "$cenv_ds" ]; then export ANTHROPIC_DEFAULT_SONNET_MODEL="$cenv_ds"; else unset ANTHROPIC_DEFAULT_SONNET_MODEL; fi
  if [ -n "$cenv_dh" ]; then export ANTHROPIC_DEFAULT_HAIKU_MODEL="$cenv_dh"; else unset ANTHROPIC_DEFAULT_HAIKU_MODEL; fi
else
  unset ANTHROPIC_MODEL CLAUDE_CODE_EFFORT_LEVEL ANTHROPIC_DEFAULT_FABLE_MODEL ANTHROPIC_DEFAULT_OPUS_MODEL ANTHROPIC_DEFAULT_SONNET_MODEL ANTHROPIC_DEFAULT_HAIKU_MODEL
  say claude_env_unknown 1
fi
d=$raw_dir
case "$d" in
  "~") d=$HOME ;;
  "~/"*) d="$HOME/${d#\~/}" ;;
esac
if [ -z "$d" ]; then
  d=$HOME
fi
case "$d" in
  /*)
    if [ ! -e "$d" ]; then
      say dir not_found
    elif [ ! -d "$d" ]; then
      say dir not_dir
    elif [ ! -x "$d" ] || [ ! -r "$d" ]; then
      say dir not_accessible
    else
      say dir ok
    fi
    ;;
  *)
    say dir bad_format
    d=
    ;;
esac
if [ "$chk_agents" = 1 ]; then
  for a in claude codex opencode agy devin; do
    p=$(command -v "$a" 2>/dev/null)
    if [ -n "$p" ] && [ -f "$p" ] && [ -x "$p" ]; then
      say "agent_$a" installed
    else
      say "agent_$a" missing
    fi
  done
fi
case "$backend" in
  herdr)
    if command -v herdr >/dev/null 2>&1 && { [ -z "$hsock" ] || [ -S "$hsock" ]; }; then
      say backend ok
    else
      say backend herdr_unavailable
    fi
    ;;
  tmux)
    if command -v tmux >/dev/null 2>&1; then
      case "$tsock" in
        "") tmux -u ls >/dev/null 2>&1 && say backend ok || say backend tmux_unavailable ;;
        /*) tmux -u -S "$tsock" ls >/dev/null 2>&1 && say backend ok || say backend tmux_unavailable ;;
        *) tmux -u -L "$tsock" ls >/dev/null 2>&1 && say backend ok || say backend tmux_unavailable ;;
      esac
    else
      say backend tmux_unavailable
    fi
    ;;
  none)
    say backend no_mux
    ;;
esac
if command -v python3 >/dev/null 2>&1; then
  python3 -I -c "$py_src" "$N" "$d" 2>/dev/null || true
fi
say done 1
exit 0
`

// agentLaunchInfoCommand builds the fixed read-only command executed over SSH.
func agentLaunchInfoCommand(dir, backend, tmuxSock, herdrSock string, checkAgents bool, nonce string) string {
	tmuxSock = sanitizeTmuxSocketArg(tmuxSock)
	if backend != "herdr" && backend != "tmux" && backend != "none" {
		backend = ""
	}
	chk := "0"
	if checkAgents {
		chk = "1"
	}
	return "sh -c " + sshx.QuoteShell(agentLaunchInfoScript) +
		" corral " + sshx.QuoteShell(nonce) +
		" " + sshx.QuoteShell(dir) +
		" " + sshx.QuoteShell(backend) +
		" " + sshx.QuoteShell(tmuxSock) +
		" " + sshx.QuoteShell(herdrSock) +
		" " + sshx.QuoteShell(chk) +
		" " + sshx.QuoteShell(agentConfigReadPy)
}

// parseAgentLaunchInfoOutput parses nonce-tagged lines from agentLaunchInfoScript
// and re-sanitizes every model/effort field on the gateway side.
func parseAgentLaunchInfoOutput(out, nonce, backend string, cachedAgents map[string]string, checkedAt int64) (AgentLaunchInfo, bool) {
	prefix := nonce + " "
	kv := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		rest, ok := strings.CutPrefix(line, prefix)
		if !ok {
			continue
		}
		k, v, hasEq := strings.Cut(rest, "=")
		if !hasEq {
			continue
		}
		if len(v) > 256 {
			v = v[:256]
		}
		kv[k] = v
	}
	done := strings.TrimSpace(kv["done"]) == "1"
	if !done {
		return AgentLaunchInfo{}, false
	}
	dirVal := strings.TrimSpace(kv["dir"])
	if dirVal == "" {
		return AgentLaunchInfo{}, false
	}
	if (backend == "herdr" || backend == "tmux") && strings.TrimSpace(kv["backend"]) == "" {
		return AgentLaunchInfo{}, false
	}

	info := AgentLaunchInfo{
		InferredFromConfig: true,
		ClaudeEnvUnknown:   strings.TrimSpace(kv["claude_env_unknown"]) == "1",
		Preflight: AgentPreflightResult{
			Backend:   backend,
			CheckedAt: checkedAt,
		},
	}

	switch dirVal {
	case "ok":
		info.Preflight.DirOK = true
	case "not_found", "not_dir", "not_accessible", "bad_format":
		info.Preflight.DirOK = false
		info.Preflight.DirError = dirVal
	default:
		return AgentLaunchInfo{}, false
	}

	switch strings.TrimSpace(kv["backend"]) {
	case "ok":
		info.Preflight.BackendOK = true
	case "herdr_unavailable", "tmux_unavailable", "no_mux":
		info.Preflight.BackendOK = false
		info.Preflight.BackendError = strings.TrimSpace(kv["backend"])
	default:
		if backend == "none" {
			info.Preflight.BackendOK = false
			info.Preflight.BackendError = "no_mux"
		} else {
			info.Preflight.BackendOK = true
		}
	}

	agents := map[string]string{}
	for k, v := range cachedAgents {
		if agentKinds[k] && (v == store.CapInstalled || v == store.CapMissing || v == store.CapUnknown) {
			agents[k] = v
		}
	}
	for _, a := range launchInfoAgentKinds {
		if raw, ok := kv["agent_"+a]; ok {
			agents[a] = parseCapState(raw)
		}
	}
	if len(agents) > 0 {
		info.Preflight.Agents = agents
	}

	models := map[string]AgentModelPreview{}
	for _, k := range launchInfoAgentKinds {
		m := sanitizeLaunchModel(k, kv["model_"+k])
		e := sanitizeLaunchEffort(kv["effort_"+k])
		if k != "claude" {
			if m == "" && e == "" {
				continue
			}
			src := "config"
			if strings.TrimSpace(kv["src_"+k]) == "env" {
				src = "env"
			}
			models[k] = AgentModelPreview{
				Model:  m,
				Effort: e,
				Source: src,
			}
			continue
		}
		topEff := sanitizeLaunchEffort(kv["top_effort_claude"])
		var aliasModels map[string]string
		for _, ak := range launchClaudeAliases {
			if av := sanitizeLaunchModel("claude", kv["alias_claude_"+ak]); av != "" {
				if aliasModels == nil {
					aliasModels = map[string]string{}
				}
				aliasModels[ak] = av
			}
		}
		var modelEfforts map[string]string
		for key, rawVal := range kv {
			if !strings.HasPrefix(key, "ms_claude_") {
				continue
			}
			mkRaw, meRaw, hasSp := strings.Cut(strings.TrimSpace(rawVal), " ")
			if !hasSp {
				continue
			}
			mk := sanitizeLaunchModel("claude", mkRaw)
			me := sanitizeLaunchEffort(meRaw)
			if mk != "" && me != "" {
				if modelEfforts == nil {
					modelEfforts = map[string]string{}
				}
				modelEfforts[strings.ToLower(mk)] = me
			}
		}
		if m == "" && e == "" && topEff == "" && len(aliasModels) == 0 && len(modelEfforts) == 0 {
			continue
		}
		src := ""
		switch strings.TrimSpace(kv["src_claude"]) {
		case "env":
			src = "env"
		case "config":
			src = "config"
		default:
			if m != "" || e != "" {
				src = "config"
			}
		}
		modelEnv := strings.TrimSpace(kv["model_env_claude"])
		if !launchAllowedClaudeModelEnvVars[modelEnv] {
			modelEnv = ""
		}
		effSrc := ""
		switch strings.TrimSpace(kv["effort_src_claude"]) {
		case "env", "config", "model":
			effSrc = strings.TrimSpace(kv["effort_src_claude"])
		}
		effEnv := strings.TrimSpace(kv["effort_env_claude"])
		if !launchAllowedClaudeEffortEnvVars[effEnv] {
			effEnv = ""
		}
		models[k] = AgentModelPreview{
			Model:        m,
			Effort:       e,
			Source:       src,
			ModelEnv:     modelEnv,
			EffortSource: effSrc,
			EffortEnv:    effEnv,
			TopEffort:    topEff,
			AliasModels:  aliasModels,
			ModelEfforts: modelEfforts,
		}
	}
	if len(models) > 0 {
		info.Models = models
	}
	return info, true
}

func hostAgentCapsFresh(caps *store.HostCapabilities, now time.Time) (map[string]string, bool) {
	if caps == nil || caps.CheckedAt <= 0 || len(caps.Agents) == 0 {
		return nil, false
	}
	if now.Sub(time.Unix(caps.CheckedAt, 0)) > agentCapReuseTTL {
		return caps.Agents, false
	}
	for _, k := range launchInfoAgentKinds {
		st := caps.Agents[k]
		if st != store.CapInstalled && st != store.CapMissing {
			return caps.Agents, false
		}
	}
	return caps.Agents, true
}

func (s *Server) fetchAgentLaunchInfo(ctx context.Context, sess *term.Session, dir string, forceRefresh bool) AgentLaunchInfo {
	now := time.Now()
	backend := sess.CurrentPersistence()
	if backend != "herdr" && backend != "tmux" {
		backend = "none"
	}
	normDir := strings.TrimSpace(dir)
	if normDir == "" {
		normDir = "~"
	}

	// Read cached host capabilities to decide whether CLI presence needs re-checking.
	var cachedAgents map[string]string
	capsFresh := false
	if s.store != nil && sess.HostID > 0 {
		if h, err := s.store.Host(ctx, sess.OwnerID, sess.HostID); err == nil && h != nil {
			cachedAgents, capsFresh = hostAgentCapsFresh(h.Capabilities, now)
		}
	}

	fallbackFailed := func() AgentLaunchInfo {
		res := AgentLaunchInfo{
			InferredFromConfig: true,
			Preflight: AgentPreflightResult{
				DirOK:           true,
				Backend:         backend,
				BackendOK:       backend != "none",
				PreflightFailed: true,
				CheckedAt:       now.Unix(),
			},
		}
		if backend == "none" {
			res.Preflight.BackendError = "no_mux"
		}
		// Never leak stale (>5m) cached "missing" states when live preflight failed.
		if capsFresh && len(cachedAgents) > 0 {
			res.Preflight.Agents = make(map[string]string, len(cachedAgents))
			for k, v := range cachedAgents {
				if agentKinds[k] {
					res.Preflight.Agents[k] = v
				}
			}
		}
		return res
	}

	if normDir != "~" {
		if clean, ok := agentDir(normDir); !ok {
			res := fallbackFailed()
			res.Preflight.PreflightFailed = false
			res.Preflight.DirOK = false
			res.Preflight.DirError = "bad_format"
			return res
		} else {
			normDir = clean
		}
	}

	key := agentLaunchCacheKey{
		ownerID: sess.OwnerID,
		hostID:  sess.HostID,
		sessID:  sess.ID,
		dir:     normDir,
	}
	if !forceRefresh {
		if cached, ok := s.agentLaunchMeta.get(key, now); ok {
			return cached
		}
	}

	// Singleflight concurrent requests for the same (owner, host, session, dir).
	s.agentLaunchMeta.mu.Lock()
	if s.agentLaunchMeta.flights == nil {
		s.agentLaunchMeta.flights = map[agentLaunchCacheKey]*agentLaunchFlight{}
	}
	if fl, exists := s.agentLaunchMeta.flights[key]; exists && !forceRefresh {
		s.agentLaunchMeta.mu.Unlock()
		select {
		case <-fl.done:
			if fl.ok {
				return cloneAgentLaunchInfo(fl.info)
			}
			return fallbackFailed()
		case <-ctx.Done():
			return fallbackFailed()
		}
	}
	fl := &agentLaunchFlight{done: make(chan struct{})}
	s.agentLaunchMeta.flights[key] = fl
	s.agentLaunchMeta.mu.Unlock()

	defer func() {
		s.agentLaunchMeta.mu.Lock()
		if s.agentLaunchMeta.flights[key] == fl {
			delete(s.agentLaunchMeta.flights, key)
		}
		close(fl.done)
		s.agentLaunchMeta.mu.Unlock()
	}()

	checkAgents := forceRefresh || !capsFresh
	herdrSock := ""
	if backend == "herdr" {
		herdrSock = s.herdrSocks.get(sess.ID)
	}
	tmuxSock := ""
	if backend == "tmux" {
		tmuxSock = tmuxSocketOf(sess)
	}
	nonce := installNonce()
	rctx, cancel := context.WithTimeout(ctx, agentLaunchInfoTimeout)
	defer cancel()
	cmd := agentLaunchInfoCommand(normDir, backend, tmuxSock, herdrSock, checkAgents, nonce)
	res, err := sshx.Exec(rctx, sess.Client(), cmd, agentLaunchInfoOutMax, sshx.ExecOptions{
		Interactive: true,
		AwaitSlot:   1500 * time.Millisecond,
	})
	if err != nil {
		return fallbackFailed()
	}
	var seedAgents map[string]string
	if capsFresh && !checkAgents {
		seedAgents = cachedAgents
	}
	info, ok := parseAgentLaunchInfoOutput(string(res.Out), nonce, backend, seedAgents, now.Unix())
	if !ok {
		return fallbackFailed()
	}
	fl.info = info
	fl.ok = true
	s.agentLaunchMeta.put(key, info, now)
	return cloneAgentLaunchInfo(info)
}

// GET /api/sessions/{id}/agent-launch-info?dir=<dir>[&refresh=1]
// Returns inferred default models/efforts and pre-launch readiness for a
// running session and directory. Bounded to 3 seconds with a 60-second cache;
// failures degrade gracefully without blocking launch.
func (s *Server) apiAgentLaunchInfo(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.runningSession(w, r)
	if !ok {
		return
	}
	dir := strings.TrimSpace(r.URL.Query().Get("dir"))
	refresh := r.URL.Query().Get("refresh") == "1"
	info := s.fetchAgentLaunchInfo(r.Context(), sess, dir, refresh)
	writeJSON(w, http.StatusOK, info)
}

// POST /api/sessions/{id}/agents/preflight {"dir": "...", "kind": "...", "refresh": false}
// Runs pre-launch checks (agent CLI installed, directory exists & accessible,
// session backend available). If the preflight itself cannot reach the host,
// returns ok=true with skipped=true so launch is never blocked by transient
// network issues.
func (s *Server) apiPreflightNewAgent(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Dir     string `json:"dir"`
		Kind    string `json:"kind"`
		Refresh bool   `json:"refresh"`
	}
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid request body")
		return
	}
	kind := strings.TrimSpace(b.Kind)
	if !agentKinds[kind] && kind != "terminal" {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid agent kind")
		return
	}
	sess, ok := s.runningSession(w, r)
	if !ok {
		return
	}
	dir := strings.TrimSpace(b.Dir)
	if dir == "" {
		dir = "~"
	}
	if _, valid := agentDir(dir); !valid {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":        false,
			"reason":    "bad_folder",
			"dir_ok":    false,
			"dir_error": "bad_format",
		})
		return
	}
	info := s.fetchAgentLaunchInfo(r.Context(), sess, dir, b.Refresh)
	if info.Preflight.PreflightFailed {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"skipped": true,
			"models":  info.Models,
		})
		return
	}
	if kind != "terminal" && info.Preflight.Agents[kind] == store.CapMissing {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":        false,
			"reason":    "agent_not_installed",
			"kind":      kind,
			"preflight": info.Preflight,
			"models":    info.Models,
		})
		return
	}
	if !info.Preflight.DirOK {
		reason := "bad_folder"
		switch info.Preflight.DirError {
		case "not_found":
			reason = "dir_not_found"
		case "not_dir":
			reason = "dir_not_dir"
		case "not_accessible":
			reason = "dir_not_accessible"
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":        false,
			"reason":    reason,
			"dir_error": info.Preflight.DirError,
			"preflight": info.Preflight,
			"models":    info.Models,
		})
		return
	}
	if !info.Preflight.BackendOK {
		reason := info.Preflight.BackendError
		if reason == "" {
			reason = "backend_unavailable"
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":            false,
			"reason":        reason,
			"backend":       info.Preflight.Backend,
			"backend_error": info.Preflight.BackendError,
			"preflight":     info.Preflight,
			"models":        info.Models,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"preflight": info.Preflight,
		"models":    info.Models,
	})
}
