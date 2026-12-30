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
	Model         string            `json:"model,omitempty"`
	Effort        string            `json:"effort,omitempty"`
	Source        string            `json:"source,omitempty"`         // "config", "env", "default", or "recent"
	ModelEnv      string            `json:"model_env,omitempty"`      // fixed env var name when model came from env
	EffortSource  string            `json:"effort_source,omitempty"`  // "config", "env", "model", "default", or "recent"
	EffortEnv     string            `json:"effort_env,omitempty"`     // "CLAUDE_CODE_EFFORT_LEVEL" when effort came from env
	TopEffort     string            `json:"top_effort,omitempty"`     // Claude user-level settings effortLevel
	ProjectEffort string            `json:"project_effort,omitempty"` // Claude project/local/managed settings effortLevel
	MaxEffort     string            `json:"max_effort,omitempty"`     // Claude maxEffortLevel cap from settings
	EffortUnset   bool              `json:"effort_unset,omitempty"`   // Claude CLAUDE_CODE_EFFORT_LEVEL=auto|unset
	AliasModels   map[string]string `json:"alias_models,omitempty"`   // Claude alias ("fable"|"opus"|"sonnet"|"haiku") -> env-mapped model
	AliasTargets  map[string]string `json:"alias_targets,omitempty"`  // Claude alias ("default"|"best"|"opus"|"sonnet"|"haiku"|"fable") -> resolved model or "unknown"
	ModelEfforts  map[string]string `json:"model_efforts,omitempty"`  // Claude merged modelSettings[k].effortLevel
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
	AgyACPAvailable    bool                         `json:"agy_acp_available,omitempty"`
	AgyACPReason       string                       `json:"agy_acp_reason,omitempty"`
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
			if len(v.AliasTargets) > 0 {
				cp.AliasTargets = make(map[string]string, len(v.AliasTargets))
				for ak, av := range v.AliasTargets {
					cp.AliasTargets[ak] = av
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
	expiresAt := now.Add(agentLaunchInfoCacheTTL)
	// An answer that repeats an earlier check of the installed agents does not outlive that check.
	if at := info.Preflight.CheckedAt; at > 0 && len(info.Preflight.Agents) > 0 {
		if end := time.Unix(at, 0).Add(agentCapReuseTTL); end.Before(expiresAt) {
			expiresAt = end
		}
	}
	c.entries[key] = agentLaunchCacheEntry{
		info:      cloneAgentLaunchInfo(info),
		expiresAt: expiresAt,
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
		"ANTHROPIC_DEFAULT_MODEL":        true,
		"ANTHROPIC_DEFAULT_FABLE_MODEL":  true,
		"ANTHROPIC_DEFAULT_OPUS_MODEL":   true,
		"ANTHROPIC_DEFAULT_SONNET_MODEL": true,
		"ANTHROPIC_DEFAULT_HAIKU_MODEL":  true,
	}
	launchAllowedClaudeEffortEnvVars = map[string]bool{
		"CLAUDE_CODE_EFFORT_LEVEL": true,
	}
	launchClaudeAliases         = []string{"fable", "opus", "sonnet", "haiku"}
	launchClaudeAliasTargetKeys = []string{"default", "best", "opus", "sonnet", "haiku", "fable"}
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
const agentConfigReadPy = `import json, os, re, shutil, stat, sys
try:
    import tomllib
except Exception:
    tomllib = None

MAX_BYTES = 1048576
# Files the CLIs keep their own state in grow with use.
STATE_MAX_BYTES = 8388608
CLAUDE_MANAGED_DIR = '/etc/claude-code'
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

def safe_read_ex(parent_root, cfg_root, rel_name, limit=MAX_BYTES):
    if not cfg_root or not rel_name or '..' in rel_name or os.path.isabs(rel_name):
        return None, 'error'
    try:
        if not os.path.lexists(cfg_root):
            return None, 'missing'
        root_real = os.path.realpath(cfg_root)
        if not os.path.isdir(root_real):
            return None, 'error'
        if parent_root:
            p_real = os.path.realpath(parent_root)
            if root_real != p_real and not root_real.startswith(p_real + os.sep):
                return None, 'error'
        cand = os.path.join(cfg_root, rel_name)
        if not os.path.lexists(cand):
            return None, 'missing'
        cand_real = os.path.realpath(cand)
        if not cand_real.startswith(root_real + os.sep):
            return None, 'error'
        flags = os.O_RDONLY | getattr(os, 'O_NOFOLLOW', 0)
        fd = os.open(cand_real, flags)
        try:
            st = os.fstat(fd)
            if not stat.S_ISREG(st.st_mode) or st.st_size > limit:
                return None, 'error'
            if st.st_size <= 0:
                return None, 'missing'
            chunks = []
            total = 0
            while total <= limit:
                buf = os.read(fd, limit + 1 - total)
                if not buf:
                    break
                chunks.append(buf)
                total += len(buf)
            if total > limit:
                return None, 'error'
            return b''.join(chunks), 'ok'
        finally:
            os.close(fd)
    except Exception:
        return None, 'error'

def safe_read(parent_root, cfg_root, rel_name):
    raw, _ = safe_read_ex(parent_root, cfg_root, rel_name)
    return raw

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

def parse_toml_string_strict(v):
    """Parse a single-line TOML string with only optional trailing # comment.
    Returns (value, ok). Multi-line strings, unterminated strings, or trailing
    non-comment text return ('', False)."""
    v = v.strip()
    if not v:
        return '', False
    if v.startswith('"""') or v.startswith("'''"):
        return '', False
    if v[0] == '"':
        out = []
        esc = False
        for i in range(1, len(v)):
            ch = v[i]
            if esc:
                out.append(ch)
                esc = False
            elif ch == '\\':
                esc = True
            elif ch == '"':
                rest = v[i+1:].strip()
                if rest and not rest.startswith('#'):
                    return '', False
                return ''.join(out), True
            else:
                out.append(ch)
        return '', False
    if v[0] == "'":
        end = v.find("'", 1)
        if end < 0:
            return '', False
        rest = v[end+1:].strip()
        if rest and not rest.startswith('#'):
            return '', False
        return v[1:end], True
    return '', False

TOML_BARE_KEY_RE = re.compile(r'^[A-Za-z0-9_-]+$')
TOML_NUM_BOOL_RE = re.compile(r'^(?:true|false|[+-]?(?:0x[0-9a-fA-F_]+|0o[0-7_]+|0b[01_]+|\d[\d_]*(?:\.\d[\d_]*)?(?:[eE][+-]?\d[\d_]*)?|inf|nan)|\d{4}-\d{2}-\d{2}(?:[T ]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})?)?)$')

def parse_toml_simple_key(k_raw):
    """Accept a single bare or quoted key; reject dotted keys or odd syntax."""
    k = k_raw.strip()
    if not k:
        return '', False
    if k[0] in ('"', "'"):
        val, ok = parse_toml_string_strict(k)
        return (val, True) if ok else ('', False)
    if not TOML_BARE_KEY_RE.match(k):
        return '', False
    return k, True

def scan_toml_array_line(s, depth):
    """Advance bracket depth across one line of a TOML array (single-line or
    multi-line), respecting quoted strings, nested brackets, and # comments.
    Rejects inline tables ({}) and unterminated strings."""
    in_q = ''
    esc = False
    for i, ch in enumerate(s):
        if in_q == '"':
            if esc:
                esc = False
            elif ch == '\\':
                esc = True
            elif ch == '"':
                in_q = ''
        elif in_q == "'":
            if ch == "'":
                in_q = ''
        else:
            if ch == '#':
                break
            if ch in ('"', "'"):
                in_q = ch
            elif ch in ('{', '}'):
                return -1, False
            elif ch == '[':
                depth += 1
            elif ch == ']':
                depth -= 1
                if depth < 0:
                    return -1, False
                if depth == 0:
                    rest = s[i+1:].strip()
                    if rest and not rest.startswith('#'):
                        return -1, False
                    return 0, True
    if in_q:
        return -1, False
    return depth, True

def toml_value_is_simple(v):
    """Verify an unrelated key's scalar value at top level or in a profile table
    is well-formed (never inline table or unterminated/multi-line value)."""
    v = v.strip()
    if not v or v.startswith('"""') or v.startswith("'''") or v.startswith('{'):
        return False
    if v[0] in ('"', "'"):
        _, ok = parse_toml_string_strict(v)
        return ok
    # Strip trailing comment on bare scalar
    body = v.split('#', 1)[0].strip()
    return bool(body and TOML_NUM_BOOL_RE.match(body))

def parse_toml_header(line):
    """Parse [section] or [[array]]. Returns (kind, name, ok)."""
    is_arr = line.startswith('[[')
    start = 2 if is_arr else 1
    end_tok = ']]' if is_arr else ']'
    in_q = ''
    esc = False
    i = start
    end_idx = -1
    while i < len(line):
        ch = line[i]
        if in_q == '"':
            if esc:
                esc = False
            elif ch == '\\':
                esc = True
            elif ch == '"':
                in_q = ''
        elif in_q == "'":
            if ch == "'":
                in_q = ''
        else:
            if ch in ('"', "'"):
                in_q = ch
            elif is_arr and line[i:i+2] == ']]':
                end_idx = i
                break
            elif not is_arr and ch == ']':
                end_idx = i
                break
        i += 1
    if end_idx < 0 or in_q:
        return '', '', False
    rest = line[end_idx + len(end_tok):].strip()
    if rest and not rest.startswith('#'):
        return '', '', False
    name = line[start:end_idx].strip()
    if not name:
        return '', '', False
    return ('arr' if is_arr else 'tbl'), name, True

def parse_codex_toml(raw):
    # Returns (model, effort, profile, reset_model, read_failed, profile_found_in_file)
    if not raw:
        return '', '', '', False, False, False
    if tomllib is not None:
        try:
            d = tomllib.loads(raw.decode('utf-8'))
        except Exception:
            return '', '', '', False, True, False
        if not isinstance(d, dict):
            return '', '', '', False, True, False
        m, e, p = '', '', ''
        reset_m, bad_m, p_found = False, False, False
        raw_m = d.get('model', '')
        if isinstance(raw_m, str) and raw_m.strip():
            if raw_m.strip().lower() in ('default', 'auto'):
                reset_m = True
            else:
                cm = clean_model('codex', raw_m)
                if cm:
                    m = cm
                else:
                    bad_m = True
        elif 'model' in d and raw_m is not None:
            bad_m = True
        e = clean_effort(d.get('model_reasoning_effort', ''))
        raw_p = d.get('profile', '')
        if isinstance(raw_p, str) and raw_p.strip():
            if PROF_RE.match(raw_p.strip()):
                p = raw_p.strip()
            else:
                bad_m = True
        elif 'profile' in d and raw_p is not None:
            bad_m = True
        if p and isinstance(d.get('profiles'), dict) and isinstance(d['profiles'].get(p), dict):
            p_found = True
            pd = d['profiles'][p]
            raw_pm = pd.get('model', '')
            if isinstance(raw_pm, str) and raw_pm.strip():
                if raw_pm.strip().lower() in ('default', 'auto'):
                    m = ''
                    reset_m = True
                    bad_m = False
                else:
                    pm = clean_model('codex', raw_pm)
                    if pm:
                        m = pm
                        reset_m = False
                        bad_m = False
                    else:
                        bad_m = True
            elif 'model' in pd and raw_pm is not None:
                bad_m = True
            pe = clean_effort(pd.get('model_reasoning_effort', ''))
            if pe:
                e = pe
        return m, e, p, reset_m, bad_m, p_found

    # Fallback parser when tomllib is unavailable (Python < 3.11): understand
    # only simple single-line top-level keys and [profiles.<name>] tables; mark
    # read_failed on anything we cannot reliably parse so we never guess.
    try:
        text = raw.decode('utf-8')
    except Exception:
        return '', '', '', False, True, False
    if '"""' in text or "'''" in text:
        return '', '', '', False, True, False
    m, e, prof = '', '', ''
    reset_m, bad_m = False, False
    pm_map, pe_map, pm_reset, pm_bad = {}, {}, {}, {}
    seen_profiles = set()
    sec = ''
    arr_depth = 0
    for line in text.splitlines():
        line = line.strip()
        if arr_depth > 0:
            if not line or line.startswith('#'):
                continue
            arr_depth, a_ok = scan_toml_array_line(line, arr_depth)
            if not a_ok:
                return '', '', '', False, True, False
            continue
        if not line or line.startswith('#'):
            continue
        if line.startswith('['):
            kind, hname, ok = parse_toml_header(line)
            if not ok:
                return '', '', '', False, True, False
            if kind == 'arr':
                if hname == 'profiles' or hname.startswith('profiles.'):
                    return '', '', '', False, True, False
                sec = '__arr__'
                continue
            if hname == 'profiles':
                sec = '__profiles_root__'
                continue
            if hname.startswith('profiles.'):
                pn_raw = hname[9:].strip()
                pn, pn_ok = parse_toml_simple_key(pn_raw)
                if not pn_ok or not PROF_RE.match(pn):
                    return '', '', '', False, True, False
                sec = 'profiles.' + pn
                seen_profiles.add(pn)
                continue
            sec = '__other__'
            continue
        if sec == '__profiles_root__':
            # Any entry directly under [profiles] (inline table or dotted key)
            # cannot be parsed reliably without tomllib.
            return '', '', '', False, True, False
        if sec in ('', ) or sec.startswith('profiles.'):
            if '=' not in line:
                return '', '', '', False, True, False
            k_raw, v_raw = line.split('=', 1)
            k, k_ok = parse_toml_simple_key(k_raw)
            if not k_ok:
                return '', '', '', False, True, False
            if k in ('model', 'model_reasoning_effort', 'profile'):
                val, v_ok = parse_toml_string_strict(v_raw)
                if not v_ok:
                    return '', '', '', False, True, False
                if sec == '':
                    if k == 'model':
                        if val.strip().lower() in ('default', 'auto'):
                            m = ''
                            reset_m = True
                            bad_m = False
                        elif val.strip():
                            cm = clean_model('codex', val)
                            if cm:
                                m = cm
                                reset_m = False
                                bad_m = False
                            else:
                                bad_m = True
                    elif k == 'model_reasoning_effort':
                        ce = clean_effort(val)
                        if ce:
                            e = ce
                    elif k == 'profile':
                        if val.strip() and PROF_RE.match(val.strip()):
                            prof = val.strip()
                        elif val.strip():
                            return '', '', '', False, True, False
                else:
                    pn = sec[9:]
                    if k == 'model':
                        if val.strip().lower() in ('default', 'auto'):
                            pm_reset[pn] = True
                            pm_map.pop(pn, None)
                            pm_bad.pop(pn, None)
                        elif val.strip():
                            cm = clean_model('codex', val)
                            if cm:
                                pm_map[pn] = cm
                                pm_reset.pop(pn, None)
                                pm_bad.pop(pn, None)
                            else:
                                pm_bad[pn] = True
                    elif k == 'model_reasoning_effort':
                        ce = clean_effort(val)
                        if ce:
                            pe_map[pn] = ce
            else:
                vs = v_raw.strip()
                if vs.startswith('['):
                    arr_depth, a_ok = scan_toml_array_line(vs, 0)
                    if not a_ok:
                        return '', '', '', False, True, False
                elif not toml_value_is_simple(v_raw):
                    return '', '', '', False, True, False
        else:
            # In other tables (e.g. [projects."..."], [mcp_servers.x]), track
            # multi-line arrays and reject unclosed strings that could hide headers.
            if '=' in line:
                _, v_raw = line.split('=', 1)
                vs = v_raw.strip()
                if vs.startswith('['):
                    arr_depth, a_ok = scan_toml_array_line(vs, 0)
                    if not a_ok:
                        return '', '', '', False, True, False
                elif vs.startswith('"') or vs.startswith("'"):
                    _, ok = parse_toml_string_strict(vs)
                    if not ok:
                        return '', '', '', False, True, False
    if arr_depth != 0:
        return '', '', '', False, True, False
    p_found = bool(prof and prof in seen_profiles)
    if prof:
        if prof in pm_map:
            m = pm_map[prof]
            reset_m = False
            bad_m = False
        elif pm_reset.get(prof):
            m = ''
            reset_m = True
            bad_m = False
        elif pm_bad.get(prof):
            bad_m = True
        if prof in pe_map:
            e = pe_map[prof]
    return m, e, prof, reset_m, bad_m, p_found

def emit(k, v):
    if v:
        sys.stdout.write(f'{NONCE} {k}={v}\n')

# 1. Claude Code
# Built-in alias targets and models whose user-level settings effortLevel does
# not apply (Opus 5.5, Sonnet 5.5, Haiku 5.5, Fable 5.2 and newer default to
# medium unless overridden by CLAUDE_CODE_EFFORT_LEVEL, modelSettings, or
# project/local/managed effortLevel). Verified against Claude Code 2.1.348;
# keep in sync with resolveClaudeEffortForModel in web/src/terminal/newAgentPolicy.ts.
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
# Version thresholds from Claude Code model configuration docs (v2.1.348):
# key -> (min_version, allow_when_version_unknown).
CLAUDE_VERSION_RULES = {
    'default_model_env':    ((2, 1, 236), False),
    'default_opus':         ((2, 1, 280), True),
    'default_foundry':      ((2, 1, 332), False),
    'alias_opus':           ((2, 1, 280), True),
    'alias_opus_foundry':   ((2, 1, 332), False),
    'alias_sonnet':         ((2, 1, 284), True),
    'alias_sonnet_foundry': ((2, 1, 332), False),
    'alias_haiku':          ((2, 1, 293), True),
    'alias_fable':          ((2, 1, 321), True),
    'alias_best':           ((2, 1, 321), True),
}
CLAUDE_EFFORT_LEVELS = {'low', 'medium', 'high', 'xhigh', 'max'}
CLAUDE_ALIAS_RE = re.compile(r'^(best|fable|opus|sonnet|haiku)(\[1m\])?$', re.I)
CLAUDE_VER_MODEL_RE = re.compile(r'(?:^|[/.])claude-(opus|sonnet|haiku|fable)-(\d+)(?:-(\d{1,2})(?=$|\[|-|@|:))?(?:$|\[|-|@|:)', re.I)
SEMVER_RE = re.compile(r'^v?(\d+)\.(\d+)\.(\d+)(?:[-+].*)?$')

def strip_1m(s):
    return s[:-4] if s.lower().endswith('[1m]') else s

def claude_ver_ok(rule_key, ver):
    min_ver, allow_none = CLAUDE_VERSION_RULES[rule_key]
    if ver is None:
        return allow_none
    return ver >= min_ver

def clean_claude_effort(v):
    if not isinstance(v, str):
        return ''
    s = v.strip().lower()
    return s if s in CLAUDE_EFFORT_LEVELS else ''

def claude_ignores_user_effort(model):
    m = CLAUDE_VER_MODEL_RE.search(model or '')
    if not m:
        return False
    fam = m.group(1).lower()
    maj = int(m.group(2))
    min_v = int(m.group(3)) if m.group(3) else 0
    if fam == 'fable':
        return maj > 5 or (maj == 5 and min_v >= 2)
    return maj > 5 or (maj == 5 and min_v >= 5)

def claude_model_default_effort(model):
    if claude_ignores_user_effort(model):
        return 'medium'
    m = CLAUDE_VER_MODEL_RE.search(model or '')
    if m and m.group(1).lower() == 'opus' and int(m.group(2)) == 4 and (int(m.group(3)) if m.group(3) else 0) == 7:
        return 'xhigh'
    return 'high'

def parse_semver(s):
    if not isinstance(s, str):
        return None
    m = SEMVER_RE.match(s.strip())
    if not m:
        return None
    return (int(m.group(1)), int(m.group(2)), int(m.group(3)))

def claude_cli_version():
    cands = []
    loc = os.path.join(HOME, '.local', 'bin', 'claude')
    if os.path.lexists(loc):
        cands.append(loc)
    w = shutil.which('claude')
    if w and w not in cands:
        cands.append(w)
    for p in cands:
        try:
            if not os.path.lexists(p):
                continue
            real_p = os.path.realpath(p)
            v = parse_semver(os.path.basename(real_p))
            if v is not None:
                return v
            cur = os.path.dirname(real_p)
            for _ in range(2):
                pkg_path = os.path.join(cur, 'package.json')
                if os.path.isfile(pkg_path) and not os.path.islink(pkg_path):
                    flags = os.O_RDONLY | getattr(os, 'O_NOFOLLOW', 0)
                    fd = os.open(pkg_path, flags)
                    try:
                        st = os.fstat(fd)
                        if stat.S_ISREG(st.st_mode) and 0 < st.st_size <= 65536:
                            raw_pkg = os.read(fd, 65537)
                            if len(raw_pkg) <= 65536:
                                pkg = parse_json(raw_pkg)
                                if pkg and pkg.get('name') == '@anthropic-ai/claude-code':
                                    v = parse_semver(pkg.get('version', ''))
                                    if v is not None:
                                        return v
                    finally:
                        os.close(fd)
                nxt = os.path.dirname(cur)
                if nxt == cur:
                    break
                cur = nxt
        except Exception:
            continue
    return None

def is_truthy_env(v):
    return isinstance(v, str) and v.strip().lower() in ('1', 'true', 'yes', 'on')

c_top_model = ''
c_user_effort = ''
c_proj_effort = ''
c_max_effort = ''
c_set_env = {}
c_set_env_raw = {}
c_model_efforts = {}
c_read_failed = False
c_managed_enforced = False
c_dir_is_home = False
if DIR:
    try:
        c_dir_is_home = os.path.realpath(DIR) == os.path.realpath(HOME)
    except Exception:
        c_dir_is_home = (DIR == HOME)
for parent, root, name, is_user, is_managed in (
    (HOME, os.path.join(HOME, '.claude'), 'settings.json', True, False),
    (DIR, os.path.join(DIR, '.claude'), 'settings.json', False, False) if (DIR and not c_dir_is_home) else (None, None, None, False, False),
    (DIR, os.path.join(DIR, '.claude'), 'settings.local.json', False, False) if DIR else (None, None, None, False, False),
    (CLAUDE_MANAGED_DIR, CLAUDE_MANAGED_DIR, 'managed-settings.json', False, True),
):
    if not root:
        continue
    raw, st = safe_read_ex(parent, root, name)
    if st == 'error':
        c_read_failed = True
        continue
    if st != 'ok':
        continue
    d = parse_json(raw)
    if d is None:
        c_read_failed = True
        continue
    if is_managed:
        am_list = d.get('availableModels')
        if isinstance(am_list, list) and len(am_list) > 0 and d.get('enforceAvailableModels') is True:
            c_managed_enforced = True
    if 'model' in d and isinstance(d['model'], str):
        raw_m = d['model'].strip()
        if raw_m.lower() == 'default':
            c_top_model = ''
        elif raw_m:
            lm = clean_model('claude', raw_m)
            if lm:
                c_top_model = lm
            else:
                c_read_failed = True
    le = clean_effort(d.get('effortLevel', ''))
    if le:
        if is_user:
            c_user_effort = le
        else:
            c_proj_effort = le
    me_cap = clean_claude_effort(d.get('maxEffortLevel', ''))
    if me_cap:
        c_max_effort = me_cap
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
        for ek in ('ANTHROPIC_DEFAULT_MODEL', 'CLAUDE_CODE_USE_FOUNDRY', 'CLAUDE_CODE_EFFORT_LEVEL'):
            rv = env_d.get(ek)
            if isinstance(rv, str) and rv.strip():
                c_set_env_raw[ek] = rv.strip()
    ms = d.get('modelSettings')
    if isinstance(ms, dict):
        for mk, mv in ms.items():
            if not isinstance(mv, dict):
                continue
            cmk = clean_model('claude', mk)
            me = clean_effort(mv.get('effortLevel', ''))
            if cmk and me:
                c_model_efforts[cmk.lower()] = me

c_org_default_blocks = False
cj_raw, cj_st = safe_read_ex(HOME, HOME, '.claude.json', STATE_MAX_BYTES)
if cj_st == 'error':
    c_read_failed = True
elif cj_st == 'ok':
    cj = parse_json(cj_raw)
    if cj is None:
        c_read_failed = True
    elif cj.get('orgModelDefaultCache') is not None:
        c_org_default_blocks = True

def claude_env_model(k):
    return c_set_env.get(k) or clean_model('claude', os.environ.get(k, ''))

def claude_env_raw(k):
    if k in c_set_env_raw:
        return c_set_env_raw[k]
    return os.environ.get(k, '').strip()

c_alias_env = {}
for ak, evar in CLAUDE_ALIAS_ENV_VARS.items():
    av = claude_env_model(evar)
    if av:
        c_alias_env[ak] = av

c_ver = claude_cli_version()
c_use_foundry = is_truthy_env(claude_env_raw('CLAUDE_CODE_USE_FOUNDRY'))

def claude_default_env_model():
    raw = claude_env_raw('ANTHROPIC_DEFAULT_MODEL')
    low = raw.lower()
    return '' if low in ('default', 'inherit', 'opusplan') or strip_1m(low) == 'haiku' else raw

def resolve_claude_alias(raw_alias):
    """Single source of truth for Claude alias and account-default resolution on this host.
    Returns (model, src, model_env, resolved_family), or ('', '', '', '') when unknown."""
    s = (raw_alias or '').strip()
    low = s.lower()
    if low == 'default':
        if c_read_failed or c_org_default_blocks or c_managed_enforced:
            return '', '', '', ''
        adm_raw = claude_default_env_model()
        if adm_raw:
            if not claude_ver_ok('default_model_env', c_ver):
                return '', '', '', ''
            adm = clean_model('claude', adm_raw)
            if not adm:
                return '', '', '', ''
            if CLAUDE_ALIAS_RE.match(adm):
                tm, tsrc, tenv, tfam = resolve_claude_alias(adm)
                if not tm:
                    return '', '', '', ''
                if tsrc == 'env' and tenv:
                    return tm, 'env', tenv, tfam
                return tm, 'env', 'ANTHROPIC_DEFAULT_MODEL', tfam
            return adm, 'env', 'ANTHROPIC_DEFAULT_MODEL', ''
        # Settle which family is the account-type default FIRST (by provider & version).
        # ANTHROPIC_DEFAULT_<FAMILY>_MODEL overrides what a family resolves to, never which
        # family is the default.
        if c_use_foundry:
            if not claude_ver_ok('default_foundry', c_ver):
                return '', '', '', ''
            def_fam = 'sonnet'
        else:
            if not claude_ver_ok('default_opus', c_ver):
                return '', '', '', ''
            def_fam = 'opus'
        return resolve_claude_alias(def_fam)

    if c_read_failed:
        return '', '', '', ''
    m_alias = CLAUDE_ALIAS_RE.match(s)
    if not m_alias:
        return '', '', '', ''
    ak = m_alias.group(1).lower()
    has_1m = bool(m_alias.group(2))
    if ak == 'best':
        if not claude_ver_ok('alias_best', c_ver):
            return '', '', '', ''
        ak = 'opus'
    if ak in c_alias_env:
        target = c_alias_env[ak]
        cand_m = (target + '[1m]') if (has_1m and not target.lower().endswith('[1m]')) else target
        return (clean_model('claude', cand_m) or target), 'env', CLAUDE_ALIAS_ENV_VARS[ak], ak
    if c_use_foundry and ak == 'haiku':
        target = 'claude-haiku-4-5'
        return ((target + '[1m]') if has_1m else target), 'default', '', 'haiku'
    rule_key = f'alias_{ak}_foundry' if (c_use_foundry and ak in ('opus', 'sonnet')) else f'alias_{ak}'
    if claude_ver_ok(rule_key, c_ver):
        target = CLAUDE_BUILTIN_ALIASES[ak]
        return ((target + '[1m]') if has_1m else target), 'default', '', ak
    return '', '', '', ''

c_raw_model = ''
cm = ''
c_src = ''
c_model_env = ''
c_resolved_alias = ''
am_env = claude_env_model('ANTHROPIC_MODEL')
if am_env:
    c_raw_model = am_env
    if CLAUDE_ALIAS_RE.match(am_env):
        tm, tsrc, tenv, tfam = resolve_claude_alias(am_env)
        if tm:
            cm = tm
            c_resolved_alias = tfam
            c_src = 'env'
            c_model_env = tenv if (tsrc == 'env' and tenv) else 'ANTHROPIC_MODEL'
    else:
        cm = am_env
        c_src = 'env'
        c_model_env = 'ANTHROPIC_MODEL'
elif c_top_model:
    c_raw_model = c_top_model
    if CLAUDE_ALIAS_RE.match(c_top_model):
        tm, tsrc, tenv, tfam = resolve_claude_alias(c_top_model)
        if tm:
            cm = tm
            c_resolved_alias = tfam
            if tsrc == 'env' and tenv:
                c_src = 'env'
                c_model_env = tenv
            else:
                c_src = 'config'
    else:
        cm = c_top_model
        c_src = 'config'
else:
    cm, c_src, c_model_env, c_resolved_alias = resolve_claude_alias('default')
    if cm:
        # Keep the name as written ("best", "opus[1m]"): modelSettings may be keyed by it.
        c_raw_model = claude_default_env_model()

c_alias_targets = {}
if not c_read_failed:
    for ak in ('default', 'best', 'opus', 'sonnet', 'haiku', 'fable'):
        tm, _, _, _ = resolve_claude_alias(ak)
        c_alias_targets[ak] = tm if tm else 'unknown'

ce = ''
c_eff_src = ''
c_eff_env = ''
c_eff_unset = False
eff_env_raw = claude_env_raw('CLAUDE_CODE_EFFORT_LEVEL').lower()
if eff_env_raw in ('auto', 'unset'):
    c_eff_unset = True
    c_eff_env = 'CLAUDE_CODE_EFFORT_LEVEL'
elif clean_effort(eff_env_raw):
    ce = clean_effort(eff_env_raw)
    c_eff_src = 'env'
    c_eff_env = 'CLAUDE_CODE_EFFORT_LEVEL'
elif cm:
    cands = [c_raw_model, strip_1m(c_raw_model)]
    if c_resolved_alias:
        cands.append(c_resolved_alias)
    cands.extend([cm, strip_1m(cm)])
    for cand in cands:
        if cand and cand.lower() in c_model_efforts:
            ce = c_model_efforts[cand.lower()]
            c_eff_src = 'config'
            break
    if not ce:
        if c_proj_effort:
            ce = c_proj_effort
            c_eff_src = 'config'
        elif c_user_effort and not claude_ignores_user_effort(cm):
            ce = c_user_effort
            c_eff_src = 'config'
        else:
            ce = claude_model_default_effort(cm)
            c_eff_src = 'model'

if cm or ce or c_eff_unset or c_max_effort or c_user_effort or c_proj_effort or c_alias_env or c_alias_targets or c_model_efforts:
    emit('model_claude', cm)
    emit('effort_claude', ce)
    if c_src:
        emit('src_claude', c_src)
    elif c_eff_src in ('config', 'env'):
        emit('src_claude', c_eff_src)
    emit('model_env_claude', c_model_env)
    emit('effort_src_claude', c_eff_src)
    emit('effort_env_claude', c_eff_env)
    if c_eff_unset:
        emit('effort_unset_claude', '1')
    emit('max_effort_claude', c_max_effort)
    emit('top_effort_claude', c_user_effort)
    emit('proj_effort_claude', c_proj_effort)
    for ak in ('fable', 'opus', 'sonnet', 'haiku'):
        if ak in c_alias_env:
            emit('alias_claude_' + ak, c_alias_env[ak])
    for ak in ('default', 'best', 'opus', 'sonnet', 'haiku', 'fable'):
        if ak in c_alias_targets:
            emit('alias_target_claude_' + ak, c_alias_targets[ak])
    ms_idx = 0
    for mk, me in c_model_efforts.items():
        if ms_idx >= 32:
            break
        emit(f'ms_claude_{ms_idx}', f'{mk} {me}')
        ms_idx += 1

# 2. Codex
xm, xe = '', ''
x_src, x_eff_src = '', ''
x_read_failed = False
cx_home = os.path.join(HOME, '.codex')
def apply_codex_file(parent_root, cfg_root, rel_name):
    global xm, xe, x_src, x_eff_src, x_read_failed
    raw, st = safe_read_ex(parent_root, cfg_root, rel_name)
    if st == 'error':
        x_read_failed = True
        return '', False, False
    if st != 'ok':
        return '', False, False
    lm, le, prof, reset_m, bad_m, p_found = parse_codex_toml(raw)
    if bad_m:
        x_read_failed = True
    if lm:
        xm = lm
        x_src = 'config'
    elif reset_m:
        xm = ''
        x_src = ''
    if le:
        xe = le
        x_eff_src = 'config'
    return prof, p_found, True

prof, p_found, _ = apply_codex_file(HOME, cx_home, 'config.toml')
if prof:
    _, _, prof_file_ok = apply_codex_file(HOME, cx_home, prof + '.config.toml')
    if not p_found and not prof_file_ok:
        x_read_failed = True
if DIR:
    prof, p_found, _ = apply_codex_file(DIR, os.path.join(DIR, '.codex'), 'config.toml')
    if prof:
        _, _, prof_file_ok = apply_codex_file(HOME, cx_home, prof + '.config.toml')
        if not p_found and not prof_file_ok:
            x_read_failed = True
if not xm and not x_read_failed:
    mc_raw, mc_st = safe_read_ex(HOME, cx_home, 'models_cache.json', STATE_MAX_BYTES)
    if mc_st == 'ok':
        mc = parse_json(mc_raw)
        if mc and isinstance(mc.get('models'), list):
            best_pri = None
            best_slug = ''
            best_eff = ''
            for item in mc['models']:
                if not isinstance(item, dict):
                    continue
                vis = item.get('visibility')
                if not isinstance(vis, str) or vis.strip().lower() != 'list':
                    continue
                slug = clean_model('codex', item.get('slug', ''))
                if not slug:
                    continue
                pri = item.get('priority')
                if isinstance(pri, bool) or not isinstance(pri, int):
                    pri = 1000000000
                if best_pri is None or pri < best_pri:
                    best_pri = pri
                    best_slug = slug
                    best_eff = clean_effort(item.get('default_reasoning_level', ''))
            if best_slug:
                xm = best_slug
                x_src = 'default'
                if not xe and best_eff:
                    xe = best_eff
                    x_eff_src = 'model'
if not x_read_failed and (xm or xe):
    emit('model_codex', xm)
    emit('effort_codex', xe)
    emit('src_codex', x_src or ('config' if xe else ''))
    emit('effort_src_codex', x_eff_src)

# 3. OpenCode
om, oe = '', ''
o_src, o_eff_src = '', ''
o_read_failed = False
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
    raw, st = safe_read_ex(parent, root, name)
    if st == 'error':
        o_read_failed = True
        continue
    if st != 'ok':
        continue
    d = parse_json(raw, jsonc=True)
    if d is None:
        o_read_failed = True
        continue
    lm, le = '', ''
    reset_m = False
    if 'model' in d and isinstance(d['model'], str):
        raw_m = d['model'].strip()
        if raw_m.lower() in ('default', 'auto'):
            reset_m = True
        elif raw_m:
            cm_oc = clean_model('opencode', raw_m)
            if cm_oc:
                lm = cm_oc
            else:
                o_read_failed = True
    le = clean_effort(d.get('variant', ''))
    ag = d.get('agent')
    if isinstance(ag, dict) and isinstance(ag.get('build'), dict):
        b = ag['build']
        if 'model' in b and isinstance(b['model'], str):
            raw_bm = b['model'].strip()
            if raw_bm.lower() in ('default', 'auto'):
                lm = ''
                reset_m = True
            elif raw_bm:
                bm = clean_model('opencode', raw_bm)
                if bm:
                    lm = bm
                    reset_m = False
                else:
                    o_read_failed = True
        bv = clean_effort(b.get('variant', ''))
        if bv:
            le = bv
    if lm:
        om = lm
        o_src = 'config'
    elif reset_m:
        om = ''
        o_src = ''
    if le:
        oe = le
        o_eff_src = 'config'
if not om and not o_read_failed:
    xdg_state = os.environ.get('XDG_STATE_HOME', '').strip()
    if xdg_state and os.path.isabs(xdg_state):
        oc_st_parent, oc_st_root = xdg_state, os.path.join(xdg_state, 'opencode')
    else:
        oc_st_parent, oc_st_root = HOME, os.path.join(HOME, '.local', 'state', 'opencode')
    sm_raw, sm_st = safe_read_ex(oc_st_parent, oc_st_root, 'model.json', STATE_MAX_BYTES)
    if sm_st == 'ok':
        sd = parse_json(sm_raw)
        if sd and isinstance(sd.get('recent'), list) and len(sd['recent']) > 0:
            r0 = sd['recent'][0]
            if isinstance(r0, dict):
                pid = r0.get('providerID', '')
                mid = r0.get('modelID', '')
                if isinstance(pid, str) and isinstance(mid, str) and pid.strip() and mid.strip():
                    cand = clean_model('opencode', f'{pid.strip()}/{mid.strip()}')
                    if cand:
                        om = cand
                        o_src = 'recent'
                        if not oe:
                            vmap = sd.get('variant')
                            rv = ''
                            if isinstance(vmap, dict):
                                rv = clean_effort(vmap.get(cand, ''))
                                if not rv:
                                    cand_low = cand.lower()
                                    for vk, vv in vmap.items():
                                        if isinstance(vk, str) and vk.lower() == cand_low:
                                            rv = clean_effort(vv)
                                            if rv:
                                                break
                            elif isinstance(vmap, str):
                                rv = clean_effort(vmap)
                            if rv:
                                oe = rv
                                o_eff_src = 'recent'
if om or oe:
    emit('model_opencode', om)
    emit('effort_opencode', oe)
    emit('src_opencode', o_src or ('config' if oe else ''))
    emit('effort_src_opencode', o_eff_src)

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
lxdg_state=
cenv_m=
cenv_dm=
cenv_fn=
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
      lxdg_state=
      cenv_m=
      cenv_dm=
      cenv_fn=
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
        XDG_STATE_HOME=*) lxdg_state=${lenv_ln#XDG_STATE_HOME=} ;;
        ANTHROPIC_MODEL=*) cenv_m=${lenv_ln#ANTHROPIC_MODEL=} ;;
        ANTHROPIC_DEFAULT_MODEL=*) cenv_dm=${lenv_ln#ANTHROPIC_DEFAULT_MODEL=} ;;
        CLAUDE_CODE_USE_FOUNDRY=*) cenv_fn=${lenv_ln#CLAUDE_CODE_USE_FOUNDRY=} ;;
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
  if [ -n "$lxdg_state" ]; then export XDG_STATE_HOME="$lxdg_state"; else unset XDG_STATE_HOME; fi
  if [ -n "$cenv_m" ]; then export ANTHROPIC_MODEL="$cenv_m"; else unset ANTHROPIC_MODEL; fi
  if [ -n "$cenv_dm" ]; then export ANTHROPIC_DEFAULT_MODEL="$cenv_dm"; else unset ANTHROPIC_DEFAULT_MODEL; fi
  if [ -n "$cenv_fn" ]; then export CLAUDE_CODE_USE_FOUNDRY="$cenv_fn"; else unset CLAUDE_CODE_USE_FOUNDRY; fi
  if [ -n "$cenv_ef" ]; then export CLAUDE_CODE_EFFORT_LEVEL="$cenv_ef"; else unset CLAUDE_CODE_EFFORT_LEVEL; fi
  if [ -n "$cenv_df" ]; then export ANTHROPIC_DEFAULT_FABLE_MODEL="$cenv_df"; else unset ANTHROPIC_DEFAULT_FABLE_MODEL; fi
  if [ -n "$cenv_do" ]; then export ANTHROPIC_DEFAULT_OPUS_MODEL="$cenv_do"; else unset ANTHROPIC_DEFAULT_OPUS_MODEL; fi
  if [ -n "$cenv_ds" ]; then export ANTHROPIC_DEFAULT_SONNET_MODEL="$cenv_ds"; else unset ANTHROPIC_DEFAULT_SONNET_MODEL; fi
  if [ -n "$cenv_dh" ]; then export ANTHROPIC_DEFAULT_HAIKU_MODEL="$cenv_dh"; else unset ANTHROPIC_DEFAULT_HAIKU_MODEL; fi
else
  unset XDG_STATE_HOME ANTHROPIC_MODEL ANTHROPIC_DEFAULT_MODEL CLAUDE_CODE_USE_FOUNDRY CLAUDE_CODE_EFFORT_LEVEL ANTHROPIC_DEFAULT_FABLE_MODEL ANTHROPIC_DEFAULT_OPUS_MODEL ANTHROPIC_DEFAULT_SONNET_MODEL ANTHROPIC_DEFAULT_HAIKU_MODEL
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
	} else {
		info.Preflight.CheckedAt = 0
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
			switch strings.TrimSpace(kv["src_"+k]) {
			case "env", "default", "recent", "config":
				src = strings.TrimSpace(kv["src_"+k])
			}
			effSrc := ""
			switch strings.TrimSpace(kv["effort_src_"+k]) {
			case "config", "env", "model", "default", "recent":
				effSrc = strings.TrimSpace(kv["effort_src_"+k])
			}
			models[k] = AgentModelPreview{
				Model:        m,
				Effort:       e,
				Source:       src,
				EffortSource: effSrc,
			}
			continue
		}
		topEff := sanitizeLaunchEffort(kv["top_effort_claude"])
		projEff := sanitizeLaunchEffort(kv["proj_effort_claude"])
		maxEff := sanitizeLaunchEffort(kv["max_effort_claude"])
		effUnset := strings.TrimSpace(kv["effort_unset_claude"]) == "1"
		var aliasModels map[string]string
		for _, ak := range launchClaudeAliases {
			if av := sanitizeLaunchModel("claude", kv["alias_claude_"+ak]); av != "" {
				if aliasModels == nil {
					aliasModels = map[string]string{}
				}
				aliasModels[ak] = av
			}
		}
		var aliasTargets map[string]string
		for _, ak := range launchClaudeAliasTargetKeys {
			rawT := strings.TrimSpace(kv["alias_target_claude_"+ak])
			if rawT == "" {
				continue
			}
			var cleanT string
			if strings.EqualFold(rawT, "unknown") {
				cleanT = "unknown"
			} else {
				cleanT = sanitizeLaunchModel("claude", rawT)
			}
			if cleanT != "" {
				if aliasTargets == nil {
					aliasTargets = map[string]string{}
				}
				aliasTargets[ak] = cleanT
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
		if m == "" && e == "" && !effUnset && maxEff == "" && topEff == "" && projEff == "" && len(aliasModels) == 0 && len(aliasTargets) == 0 && len(modelEfforts) == 0 {
			continue
		}
		src := ""
		switch strings.TrimSpace(kv["src_claude"]) {
		case "env", "config", "default":
			src = strings.TrimSpace(kv["src_claude"])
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
		case "env", "config", "model", "default":
			effSrc = strings.TrimSpace(kv["effort_src_claude"])
		}
		effEnv := strings.TrimSpace(kv["effort_env_claude"])
		if !launchAllowedClaudeEffortEnvVars[effEnv] {
			effEnv = ""
		}
		models[k] = AgentModelPreview{
			Model:         m,
			Effort:        e,
			Source:        src,
			ModelEnv:      modelEnv,
			EffortSource:  effSrc,
			EffortEnv:     effEnv,
			TopEffort:     topEff,
			ProjectEffort: projEff,
			MaxEffort:     maxEff,
			EffortUnset:   effUnset,
			AliasModels:   aliasModels,
			AliasTargets:  aliasTargets,
			ModelEfforts:  modelEfforts,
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
	var capsCheckedAt int64
	capsFresh := false
	if s.store != nil && sess.HostID > 0 {
		if h, err := s.store.Host(ctx, sess.OwnerID, sess.HostID); err == nil && h != nil {
			cachedAgents, capsFresh = hostAgentCapsFresh(h.Capabilities, now)
			if h.Capabilities != nil && h.Capabilities.CheckedAt > 0 {
				capsCheckedAt = h.Capabilities.CheckedAt
			}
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
			},
		}
		if backend == "none" {
			res.Preflight.BackendError = "no_mux"
		}
		// Never leak stale (>5m) cached "missing" states when live preflight failed,
		// and preserve the cached check's real CheckedAt instead of stamping now.
		if capsFresh && len(cachedAgents) > 0 {
			res.Preflight.CheckedAt = capsCheckedAt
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
	agentsCheckedAt := now.Unix()
	if capsFresh && !checkAgents {
		seedAgents = cachedAgents
		agentsCheckedAt = capsCheckedAt
	}
	info, ok := parseAgentLaunchInfoOutput(string(res.Out), nonce, backend, seedAgents, agentsCheckedAt)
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
	avail, reason := s.agyACPReadinessForHostID(r.Context(), sess.OwnerID, sess.HostID)
	if avail && info.Preflight.Agents["agy"] == store.CapMissing {
		avail, reason = false, "agy_not_installed"
	}
	info.AgyACPAvailable = avail
	info.AgyACPReason = reason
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
	acpAvail, acpReason := s.agyACPReadinessForHostID(r.Context(), sess.OwnerID, sess.HostID)
	if acpAvail && info.Preflight.Agents["agy"] == store.CapMissing {
		acpAvail, acpReason = false, "agy_not_installed"
	}
	if info.Preflight.PreflightFailed {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":                true,
			"skipped":           true,
			"models":            info.Models,
			"agy_acp_available": acpAvail,
			"agy_acp_reason":    acpReason,
		})
		return
	}
	if kind != "terminal" && info.Preflight.Agents[kind] == store.CapMissing {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":                false,
			"reason":            "agent_not_installed",
			"kind":              kind,
			"preflight":         info.Preflight,
			"models":            info.Models,
			"agy_acp_available": acpAvail,
			"agy_acp_reason":    acpReason,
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
			"ok":                false,
			"reason":            reason,
			"dir_error":         info.Preflight.DirError,
			"preflight":         info.Preflight,
			"models":            info.Models,
			"agy_acp_available": acpAvail,
			"agy_acp_reason":    acpReason,
		})
		return
	}
	if !info.Preflight.BackendOK {
		reason := info.Preflight.BackendError
		if reason == "" {
			reason = "backend_unavailable"
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":                false,
			"reason":            reason,
			"backend":           info.Preflight.Backend,
			"backend_error":     info.Preflight.BackendError,
			"preflight":         info.Preflight,
			"models":            info.Models,
			"agy_acp_available": acpAvail,
			"agy_acp_reason":    acpReason,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                true,
		"preflight":         info.Preflight,
		"models":            info.Models,
		"agy_acp_available": acpAvail,
		"agy_acp_reason":    acpReason,
	})
}
