package web

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/term"
)

// Fresh-session (pre-first-message) model detection in priority order:
//  1. Live screen ("screen"): Antigravity status bar, Claude Code startup
//     banner, Codex bottom status line. Confirmed; never reads files.
//  2. Process argv ("cmdline"): /proc/<pid>/cmdline --model / -m / -c model=...
//     parsed on the host; only the model value (<= 200 chars) is returned.
//  3. Process config ("config"): host-side python3 -I reads only the model
//     field from the process's own config directory (/proc/<pid>/environ
//     CLAUDE_CONFIG_DIR / CODEX_HOME resolved on-host, never returned) and
//     Codex profile; speculative ("model (default)").
//  4. None found: nil Meta; frontend displays "Default model" with explanation.

const (
	freshModelMaxLen      = 200
	freshMetaConfirmedTTL = 30 * time.Second
	freshMetaRetryTTL     = 4 * time.Second
)

var (
	claudeBannerVerRe  = regexp.MustCompile(`\bClaude Code v\d`)
	codexScreenModelRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._:/ -]{0,119}$`)

	freshEffortAllowed = map[string]bool{
		"minimal": true,
		"low":     true,
		"medium":  true,
		"high":    true,
		"xhigh":   true,
		"max":     true,
		"ultra":   true,
	}

	codexNonModelWords = map[string]bool{
		"context":      true,
		"ready":        true,
		"working":      true,
		"fast":         true,
		"waiting":      true,
		"paused":       true,
		"stopped":      true,
		"error":        true,
		"connected":    true,
		"disconnected": true,
		"git":          true,
		"branch":       true,
		"plan":         true,
		"default":      true,
		"auto":         true,
		"shortcuts":    true,
		"esc":          true,
		"ctrl":         true,
	}
)

func sanitizeFreshModel(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > freshModelMaxLen {
		return ""
	}
	if strings.HasSuffix(s, "…") || strings.HasSuffix(s, "...") {
		return ""
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return ""
		}
	}
	return s
}

func sanitizeFreshEffort(s string) string {
	low := strings.ToLower(strings.TrimSpace(s))
	if freshEffortAllowed[low] {
		return low
	}
	return ""
}

// agyScreenModelEffort wraps agyStatusModelEffort with truncation/length guards
// so partial status lines never surface as a confirmed model.
func agyScreenModelEffort(screen string) (model, effort string) {
	m, eff := agyStatusModelEffort(screen)
	m = sanitizeFreshModel(m)
	if m == "" {
		return "", ""
	}
	return m, sanitizeFreshEffort(eff)
}

func trimClaudeBannerPrefix(line string) string {
	// Strip leading whitespace, Unicode Block Elements (U+2580..U+259F used by
	// Claude Code's mascot), and optional box-drawing borders.
	s := strings.TrimLeftFunc(line, func(r rune) bool {
		return unicode.IsSpace(r) || (r >= 0x2580 && r <= 0x259F) || r == '│' || r == '┃'
	})
	return strings.TrimRightFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || r == '│' || r == '┃'
	})
}

// claudeScreenModel extracts only the model name from Claude Code's startup
// banner (the line immediately following "Claude Code vX.Y.Z", formatted as
// "<Model> · <Plan/Billing>"). Billing/org/email/path segments are never returned.
func claudeScreenModel(screen string) string {
	plain := sgr.ReplaceAllString(strings.NewReplacer("\x00", "", "\r", "").Replace(screen), "")
	lines := strings.Split(strings.TrimRight(plain, "\n"), "\n")
	for i := 0; i+1 < len(lines); i++ {
		if !claudeBannerVerRe.MatchString(lines[i]) {
			continue
		}
		rest := trimClaudeBannerPrefix(lines[i+1])
		dot := strings.IndexRune(rest, '·')
		if dot <= 0 {
			continue
		}
		cand := sanitizeFreshModel(rest[:dot])
		if cand == "" {
			continue
		}
		low := strings.ToLower(cand)
		if strings.HasPrefix(low, "new sessions:") {
			continue
		}
		if strings.HasPrefix(cand, "/") || strings.HasPrefix(cand, "~/") || strings.HasPrefix(cand, "./") {
			continue
		}
		if strings.ContainsRune(cand, '@') {
			continue
		}
		first := cand[0]
		if !((first >= 'A' && first <= 'Z') || (first >= 'a' && first <= 'z') || (first >= '0' && first <= '9')) {
			continue
		}
		return cand
	}
	return ""
}

// codexScreenModelEffort extracts the model display name and optional reasoning
// effort from Codex's bottom status line under its input prompt, matching the
// observed Codex CLI captures in internal/web/testdata/codex-shapes/ and
// internal/web/testdata/codex/modelset.txt (e.g. "GPT-6.1-Sol high · ~/proj",
// "GPT-6.1-Sol high Fast · ~/proj · Fast · Context 100% left",
// "GPT-6.1-Sol · 0.167.2 · Ready"). Paths, versions, thread IDs, and hints are
// never returned.
func codexScreenModelEffort(screen string) (model, effort string) {
	plain := sgr.ReplaceAllString(strings.NewReplacer("\x00", "", "\r", "").Replace(screen), "")
	lines := strings.Split(strings.TrimRight(plain, "\n"), "\n")
	_, foot, footed, ok := codexInputSpan(lines)
	if !ok || !footed || foot >= len(lines) {
		return "", ""
	}
	for _, raw := range lines[foot:] {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		lowLine := strings.ToLower(line)
		if strings.HasPrefix(lowLine, "← for agents") ||
			strings.HasPrefix(lowLine, "? for shortcuts") ||
			strings.HasPrefix(lowLine, "esc again") ||
			strings.HasPrefix(lowLine, "ctrl + c") ||
			strings.HasPrefix(line, "⚠") {
			continue
		}
		dot := strings.IndexRune(line, '·')
		if dot <= 0 {
			return "", ""
		}
		seg0 := strings.TrimSpace(line[:dot])
		if seg0 == "" || strings.Contains(seg0, "…") || strings.Contains(seg0, "...") {
			return "", ""
		}
		if strings.HasPrefix(seg0, "~") || strings.HasPrefix(seg0, "/") || strings.HasPrefix(seg0, ".") ||
			strings.ContainsAny(seg0, "@%()") {
			return "", ""
		}
		words := strings.Fields(seg0)
		if len(words) == 0 {
			return "", ""
		}
		if len(words) >= 2 && words[len(words)-1] == "Fast" {
			words = words[:len(words)-1]
		}
		var eff string
		if len(words) >= 2 {
			lastLow := strings.ToLower(words[len(words)-1])
			if freshEffortAllowed[lastLow] {
				eff = lastLow
				words = words[:len(words)-1]
			} else if lastLow == "default" {
				words = words[:len(words)-1]
			}
		}
		cand := sanitizeFreshModel(strings.Join(words, " "))
		if cand == "" || !codexScreenModelRe.MatchString(cand) || convoUUID.MatchString(cand) {
			return "", ""
		}
		if codexNonModelWords[strings.ToLower(cand)] || codexNonModelWords[strings.ToLower(words[0])] {
			return "", ""
		}
		return cand, eff
	}
	return "", ""
}

// agyEffortFromModelID extracts a trailing effort suffix from an agy model ID
// (e.g. "gemini-4-neon-high" -> "high"), matching internal/convo/agy.go.
func agyEffortFromModelID(model string) string {
	low := strings.ToLower(strings.TrimSpace(model))
	for _, lvl := range []string{"xhigh", "medium", "high", "low", "max"} {
		if strings.HasSuffix(low, "-"+lvl) {
			return lvl
		}
	}
	return ""
}

// freshProcModelScript runs on the host under `python3 -I` (isolated mode).
// It inspects ONLY the bound process's /proc/<pid>/cmdline (Source 2) and, if
// no CLI flag sets the model, reads ONLY the configured model field from that
// process's config file using CLAUDE_CONFIG_DIR / CODEX_HOME from
// /proc/<pid>/environ (Source 3). Environment variables, secrets, and raw
// config contents are never printed — stdout is at most one short line:
//
//	<source>\t<model>[\t<effort>]\n
//
// where <source> is "cmdline" or "config" and <model> is <= 200 chars.
const freshProcModelScript = `import json, os, re, sys
` + ocCfgModelPy + `
EFFORTS = {'minimal', 'low', 'medium', 'high', 'xhigh', 'max', 'ultra'}

def clean(s):
    if not isinstance(s, str):
        return ''
    s = s.strip()
    if not s or len(s) > 200:
        return ''
    for ch in s:
        o = ord(ch)
        if o < 32 or o == 127:
            return ''
    return s

def unquote(s):
    s = s.strip()
    if len(s) >= 2 and s[0] == s[-1] and s[0] in ('"', "'"):
        return s[1:-1]
    return s

def proc_matches(pid, want_start):
    if pid <= 0:
        return False
    if want_start <= 0:
        return True
    try:
        with open(f'/proc/{pid}/stat', 'r', encoding='utf-8', errors='replace') as f:
            s = f.read(4096)
        r = s.rfind(')')
        if r < 0:
            return False
        fields = s[r + 2:].split()
        return len(fields) > 19 and int(fields[19]) == want_start
    except Exception:
        return False

def parse_cmdline(argv, agent):
    model = ''
    effort = ''
    profile = ''
    i = 1
    n = len(argv)
    while i < n:
        a = argv[i]
        if a == '--':
            break
        if a in ('--model', '-m'):
            if i + 1 < n and not argv[i + 1].startswith('-'):
                v = clean(argv[i + 1])
                if v:
                    model = v
                i += 2
                continue
        elif a.startswith('--model='):
            v = clean(a[8:])
            if v:
                model = v
        elif a.startswith('-m='):
            v = clean(a[3:])
            if v:
                model = v
        elif a in ('-c', '--config') and i + 1 < n:
            kv = argv[i + 1]
            if '=' in kv:
                k, v = kv.split('=', 1)
                k = k.strip()
                v = clean(unquote(v))
                if k == 'model' and v:
                    model = v
                elif agent == 'codex' and k == 'model_reasoning_effort' and v.lower() in EFFORTS:
                    effort = v.lower()
                elif agent == 'codex' and k == 'profile' and v:
                    profile = v
            i += 2
            continue
        elif a.startswith('-c=') or a.startswith('--config='):
            kv = a.split('=', 1)[1]
            if '=' in kv:
                k, v = kv.split('=', 1)
                k = k.strip()
                v = clean(unquote(v))
                if k == 'model' and v:
                    model = v
                elif agent == 'codex' and k == 'model_reasoning_effort' and v.lower() in EFFORTS:
                    effort = v.lower()
                elif agent == 'codex' and k == 'profile' and v:
                    profile = v
        elif agent == 'codex' and a in ('-p', '--profile'):
            if i + 1 < n and not argv[i + 1].startswith('-'):
                v = clean(argv[i + 1])
                if v:
                    profile = v
                i += 2
                continue
        elif agent == 'codex' and (a.startswith('--profile=') or a.startswith('-p=')):
            v = clean(a.split('=', 1)[1])
            if v:
                profile = v
        i += 1
    return model, effort, profile

def read_cmdline(pid):
    try:
        with open(f'/proc/{pid}/cmdline', 'rb') as f:
            raw = f.read(65536)
    except Exception:
        return []
    if not raw:
        return []
    parts = raw.split(b'\x00')
    if parts and parts[-1] == b'':
        parts = parts[:-1]
    return [p.decode('utf-8', 'replace') for p in parts]

def proc_env_dir(pid, key, default_dir):
    if pid > 0:
        try:
            with open(f'/proc/{pid}/environ', 'rb') as f:
                raw = f.read(262144)
            prefix = key.encode('ascii') + b'='
            for item in raw.split(b'\x00'):
                if item.startswith(prefix):
                    val = item[len(prefix):].decode('utf-8', 'replace')
                    if not val or '\n' in val or '\r' in val or '\x00' in val:
                        return default_dir
                    if os.path.isabs(val):
                        return val
                    try:
                        pcwd = os.readlink(f'/proc/{pid}/cwd')
                        if os.path.isabs(pcwd):
                            return os.path.join(pcwd, val)
                    except Exception:
                        pass
                    return default_dir
        except Exception:
            pass
    return default_dir

def strip_toml_comment(s):
    in_dq = False
    in_sq = False
    esc = False
    for idx, ch in enumerate(s):
        if esc:
            esc = False
            continue
        if in_dq:
            if ch == '\\':
                esc = True
            elif ch == '"':
                in_dq = False
        elif in_sq:
            if ch == "'":
                in_sq = False
        else:
            if ch == '"':
                in_dq = True
            elif ch == "'":
                in_sq = True
            elif ch == '#':
                return s[:idx]
    return s

def parse_toml_basic(raw):
    top = {}
    profiles = {}
    cur_prof = None
    in_top = True
    for line in raw.splitlines():
        s = strip_toml_comment(line).strip()
        if not s:
            continue
        if s.startswith('[') and s.endswith(']'):
            hdr = s[1:-1].strip()
            in_top = False
            cur_prof = None
            m = re.match(r'^profiles\.(.+)$', hdr)
            if m:
                pk = m.group(1).strip()
                if '.' not in pk or (len(pk) >= 2 and pk[0] == pk[-1] and pk[0] in ('"', "'")):
                    cur_prof = unquote(pk)
                    profiles.setdefault(cur_prof, {})
            continue
        if '=' not in s:
            continue
        k, v = s.split('=', 1)
        k = k.strip()
        if k not in ('model', 'profile', 'model_reasoning_effort'):
            continue
        v = v.strip()
        if len(v) >= 2 and ((v[0] == '"' and v[-1] == '"') or (v[0] == "'" and v[-1] == "'")):
            if v[0] == '"':
                try:
                    val = json.loads(v)
                except Exception:
                    val = v[1:-1]
            else:
                val = v[1:-1]
        else:
            continue
        if in_top:
            top[k] = val
        elif cur_prof is not None:
            profiles[cur_prof][k] = val
    top['profiles'] = profiles
    return top

def parse_codex_toml(path):
    try:
        with open(path, 'r', encoding='utf-8', errors='replace') as f:
            raw = f.read(262144)
    except Exception:
        return {}
    try:
        import tomllib
        d = tomllib.loads(raw)
        if isinstance(d, dict):
            return d
    except Exception:
        pass
    return parse_toml_basic(raw)

def read_json_model(path):
    try:
        with open(path, 'r', encoding='utf-8', errors='replace') as f:
            raw = f.read(262144)
        d = json.loads(raw)
    except Exception:
        return ''
    if not isinstance(d, dict):
        return ''
    m = clean(d.get('model'))
    if not m or m.lower() == 'default':
        return ''
    return m

def emit(src, model, effort=''):
    if not model:
        return
    if effort and effort.lower() in EFFORTS:
        sys.stdout.write(f'{src}\t{model}\t{effort.lower()}\n')
    else:
        sys.stdout.write(f'{src}\t{model}\n')

def main():
    agent = sys.argv[1] if len(sys.argv) > 1 else ''
    pid = int(sys.argv[2]) if len(sys.argv) > 2 and sys.argv[2].isdigit() else 0
    start = int(sys.argv[3]) if len(sys.argv) > 3 and sys.argv[3].isdigit() else 0
    cwd = sys.argv[4] if len(sys.argv) > 4 else ''

    if pid > 0 and not proc_matches(pid, start):
        return

    cmd_model, cmd_effort, cmd_profile = ('', '', '')
    if pid > 0:
        argv = read_cmdline(pid)
        if argv:
            cmd_model, cmd_effort, cmd_profile = parse_cmdline(argv, agent)
            if cmd_model:
                if agent != 'opencode' or '/' in cmd_model:
                    emit('cmdline', cmd_model, cmd_effort)
                    return

    if agent == 'claude':
        cfg_dir = proc_env_dir(pid, 'CLAUDE_CONFIG_DIR', os.path.expanduser('~/.claude'))
        paths = []
        if cwd:
            paths += [os.path.join(cwd, '.claude', 'settings.local.json'), os.path.join(cwd, '.claude', 'settings.json')]
        paths += [os.path.join(cfg_dir, 'settings.local.json'), os.path.join(cfg_dir, 'settings.json')]
        for p in paths:
            m = read_json_model(p)
            if m:
                emit('config', m)
                return
    elif agent == 'codex':
        codex_home = proc_env_dir(pid, 'CODEX_HOME', os.path.expanduser('~/.codex'))
        data = parse_codex_toml(os.path.join(codex_home, 'config.toml'))
        if isinstance(data, dict):
            prof = cmd_profile or clean(data.get('profile'))
            psec = None
            profs = data.get('profiles')
            if prof and isinstance(profs, dict) and isinstance(profs.get(prof), dict):
                psec = profs[prof]
            m = (clean(psec.get('model')) if psec else '') or clean(data.get('model'))
            e = cmd_effort or (clean(psec.get('model_reasoning_effort')) if psec else '') or clean(data.get('model_reasoning_effort'))
            if m:
                emit('config', m, e)
                return
    elif agent == 'agy':
        m = read_json_model(os.path.expanduser('~/.gemini/antigravity-cli/settings.json'))
        if m:
            emit('config', m)
            return
    elif agent == 'opencode':
        m = clean(cfg_model(cwd))
        if m and '/' in m:
            emit('config', m)
            return

main()
`

// freshProcModelCommand builds a fixed read-only host command that uses
// python3 -I to read /proc/<pid>/cmdline and, if needed, only the model field
// of the process's config file (resolving CLAUDE_CONFIG_DIR / CODEX_HOME on the
// host without ever returning env vars or config contents).
func freshProcModelCommand(agent string, pid, start int64, cwd string) string {
	switch agent {
	case "claude", "codex", "agy", "opencode":
	default:
		return ""
	}
	sh := `command -v python3 >/dev/null 2>&1 || exit 3
exec python3 -I -c ` + sshx.QuoteShell(freshProcModelScript) + ` "$1" "$2" "$3" "$4"`
	return "sh -c " + sshx.QuoteShell(sh) + " corral " +
		sshx.QuoteShell(agent) + " " +
		sshx.QuoteShell(strconv.FormatInt(pid, 10)) + " " +
		sshx.QuoteShell(strconv.FormatInt(start, 10)) + " " +
		sshx.QuoteShell(cwd)
}

func parseFreshProcModelOutput(agent string, raw []byte) *convo.Meta {
	line := strings.TrimSpace(string(raw))
	if line == "" {
		return nil
	}
	if nl := strings.IndexByte(line, '\n'); nl >= 0 {
		line = line[:nl]
	}
	parts := strings.Split(line, "\t")
	if len(parts) < 2 || len(parts) > 3 {
		return nil
	}
	src := parts[0]
	if src != "cmdline" && src != "config" {
		return nil
	}
	model := sanitizeFreshModel(parts[1])
	if model == "" {
		return nil
	}
	if agent == "opencode" {
		p, id, ok := splitOpenCodeModelRef(model)
		if !ok {
			return nil
		}
		model = p + "/" + id
	}
	var effort string
	if len(parts) == 3 {
		effort = sanitizeFreshEffort(parts[2])
	}
	if agent == "agy" && effort == "" {
		effort = agyEffortFromModelID(model)
	}
	return &convo.Meta{
		Model:       model,
		ModelSource: src,
		Effort:      effort,
	}
}

func (s *Server) readFreshAgentScreen(ctx context.Context, sess *term.Session, b *convoBind) (string, bool) {
	if b.Pane == "" {
		return "", false
	}
	if sess.Persistence == "herdr" {
		socket := s.herdrSocks.get(sess.ID)
		if socket == "" {
			return "", false
		}
		c, err := herdr.DialWait(ctx, sess.Client(), socket, 2*time.Second)
		if err != nil {
			return "", false
		}
		if b.Agent == "agy" {
			scr, rerr := c.ReadPaneSource(ctx, b.Pane, "recent", 60)
			c.Close()
			if rerr == nil {
				return scr, true
			}
			c2, derr := herdr.DialWait(ctx, sess.Client(), socket, 2*time.Second)
			if derr != nil {
				return "", false
			}
			scr, rerr = c2.ReadPane(ctx, b.Pane, 0)
			c2.Close()
			return scr, rerr == nil
		}
		scr, rerr := c.ReadPane(ctx, b.Pane, 0)
		c.Close()
		return scr, rerr == nil
	}
	if b.Agent == "agy" {
		res, err := sshx.Exec(ctx, sess.Client(), agyScreenCommand(sess.Persistence, b.Pane, ""), 256<<10, sshx.ExecOptions{})
		if err != nil {
			return "", false
		}
		return string(res.Out), true
	}
	res, err := sshx.Exec(ctx, sess.Client(), convoScreenCommand(sess.Persistence, b.Pane, ""), 256<<10, sshx.ExecOptions{})
	if err != nil {
		return "", false
	}
	return string(res.Out), true
}

func (s *Server) resolveFreshScreenMeta(ctx context.Context, sess *term.Session, b *convoBind) *convo.Meta {
	switch b.Agent {
	case "agy", "claude", "codex":
	default:
		return nil
	}
	scr, ok := s.readFreshAgentScreen(ctx, sess, b)
	if !ok || scr == "" {
		return nil
	}
	var model, effort string
	switch b.Agent {
	case "agy":
		model, effort = agyScreenModelEffort(scr)
	case "claude":
		model = claudeScreenModel(scr)
	case "codex":
		model, effort = codexScreenModelEffort(scr)
	}
	if model == "" {
		return nil
	}
	return &convo.Meta{
		Model:       model,
		ModelSource: "screen",
		Effort:      effort,
	}
}

func (s *Server) readFreshProcModel(ctx context.Context, sess *term.Session, b *convoBind) *convo.Meta {
	cmd := freshProcModelCommand(b.Agent, b.PID, b.Start, b.cwd)
	if cmd == "" {
		return nil
	}
	res, err := sshx.Exec(ctx, sess.Client(), cmd, 256, sshx.ExecOptions{})
	if err != nil {
		return nil
	}
	return parseFreshProcModelOutput(b.Agent, res.Out)
}
