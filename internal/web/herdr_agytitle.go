package web

import (
	"context"
	"encoding/json"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

// Antigravity CLI (agy) does not write its conversation topic into the terminal
// pane title (herdr sees only "agy", blank, or the working folder). Without a
// backend title lookup, every Corral restart or page reload shows the working
// directory ("AI") until the user clicks into the conversation, and even then
// only the raw first prompt was shown.
//
// agyTitler mirrors codexTitler: it scans bare agy panes on the host, reads
// their active conversation_summaries.db entry and recent USER_INPUT prompts
// from transcript.jsonl, and produces a concise subtitle:
//   - When the user has thinking-translation LLM configured and enabled, it
//     summarizes the current topic into a short title in cfg.TargetLang and
//     caches it in SQLite (surviving Corral restarts with 0ms cache hits).
//   - Otherwise (or while the LLM call is in flight / on error), it falls back
//     immediately to the latest meaningful user prompt (skipping image paths
//     and trivial acks like "继续"/"确认"/"可以"), then AGY's native title.

const (
	agyTitleEvery       = 2 * time.Minute
	agyTitleSoon        = 2 * time.Second
	agyTitleNudge       = 4 * time.Second
	agyTitleRetryMin    = 3 * time.Second
	agyTitleRetryMax    = 30 * time.Second
	agyTitleScanMax     = 128 << 10
	agyTitleRunes       = 60
	agyTitleFailBackoff = 5 * time.Minute
	agyTitleLLMTimeout  = 15 * time.Second
)

var (
	agyLaunchTitle  = regexp.MustCompile(`^(?i)(?:(?:agy|antigravity)(?:\s+-\S+(?:\s+[^-\s]\S*)?)*|aswap\s+run\b.*)$`)
	reUserReqBlock  = regexp.MustCompile(`(?s)<USER_REQUEST>\s*(.*?)\s*</USER_REQUEST>`)
	reMetaBlock     = regexp.MustCompile(`(?s)<(?:ADDITIONAL_METADATA|CONTEXT_SUMMARY|SYSTEM_INSTRUCTION|USER_SETTINGS_CHANGE)>.*?</(?:ADDITIONAL_METADATA|CONTEXT_SUMMARY|SYSTEM_INSTRUCTION|USER_SETTINGS_CHANGE)>`)
	reUploadPath    = regexp.MustCompile(`(?:file://)?(?:/[^\s"'<>]+)*/\.cache/corral/uploads/[^\s"'<>]+`)
	reAgyImagePlace = regexp.MustCompile(`\[(?:Image #\d+|Attachment:[^\]]*)\]`)
	reTitlePrefix   = regexp.MustCompile(`^(?i)(?:title|标题|主题)\s*[:：]\s*`)
)

// agyTitleParts parses an agy pane's terminal title using the shared terminal
// sanitizer. When an agent prefix like "Antigravity CLI · <Topic>" is stripped
// to leave a real topic, it returns (topic, false). When the title is bare
// (empty, launch command, brand name, generic, or just the project folder), it
// returns ("", true). Custom user titles return ("", false).
func agyTitleParts(agent, title, cwd string) (thread string, bare bool) {
	if !isAgyAgent(agent) {
		return "", false
	}
	cleaned, isBare := convo.CleanTerminalAgentTitle(agent, title)
	if isBare {
		return "", true
	}
	if agyLaunchTitle.MatchString(cleaned) {
		return "", true
	}
	project := ""
	if p := strings.TrimRight(cwd, "/"); p != "" && !homeDir.MatchString(p) {
		project = path.Base(p)
	}
	if project != "" {
		if cleaned == project {
			return "", true
		}
		for _, cut := range []string{"...", "…"} {
			if head, ok := strings.CutSuffix(cleaned, cut); ok && head != "" && strings.HasPrefix(project, head) {
				return "", true
			}
		}
	}
	// If an agent prefix (e.g. "Antigravity CLI · ") was stripped, surface the
	// extracted topic as ThreadTitle.
	rawNoSpin := strings.TrimSpace(strings.TrimLeftFunc(title, func(r rune) bool {
		return unicode.IsSpace(r) || (r >= 0x2800 && r <= 0x28ff) || strings.ContainsRune("·✢✳✶✻✽*◐◑◒◓○●◌", r)
	}))
	if cleaned != "" && !strings.EqualFold(cleaned, rawNoSpin) {
		return cleaned, false
	}
	return "", false
}

// agyTitleBare reports whether an agy pane's terminal title carries no useful
// session name (empty, launch command, "Antigravity", "Antigravity CLI", or
// just the folder name).
func agyTitleBare(agent, title, cwd string) bool {
	_, bare := agyTitleParts(agent, title, cwd)
	return bare
}

type agyPaneTitleInfo struct {
	Pane         string   `json:"pane"`
	SID          string   `json:"sid"`
	PID          int64    `json:"pid,omitempty"`
	Start        int64    `json:"start,omitempty"`
	SummaryTitle string   `json:"summary_title"`
	Preview      string   `json:"preview"`
	First        string   `json:"first"`
	Recent       []string `json:"recent"`
	Model        string   `json:"model,omitempty"`
	SubagentSIDs []string `json:"subagent_sids,omitempty"`
}

func agyTitlesCommand(socket string) string {
	return `command -v python3 >/dev/null 2>&1 || exit 0
exec python3 -I -c ` + sshx.QuoteShell(agyTitlesScript) + ` ` + sshx.QuoteShell(socket)
}

const agyTitlesScript = `import json, os, re, sqlite3, sys, urllib.parse

sock = sys.argv[1]
uid = os.geteuid()
pane_re = re.compile(r'^w[0-9A-Za-z]+:p[0-9A-Z]+$')
uuid_re = re.compile(r'^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$')
lock_re = re.compile(r'^(.*)/presence/([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})\.lock$')
user_req_re = re.compile(r'<USER_REQUEST>\s*(.*?)\s*</USER_REQUEST>', re.S)
noninter_flag_arg = {
    '-i', '--prompt-interactive', '--add-dir', '--agent', '--conversation',
    '--effort', '--input-format', '--json-schema', '--log-file', '--mode',
    '--model', '--output-format', '--print-timeout', '--project', '--settings',
}
noninter_sub = {
    'acp', 'agent', 'agents', 'changelog', 'help', 'install', 'mcp',
    'mic-serve', 'models', 'plugin', 'plugins', 'remote-control', 'update',
}

def is_noninter(argv):
    skip = False
    for a in argv[1:]:
        if skip:
            skip = False
            continue
        if a == '--':
            return False
        if a in ('-p', '--print', '--prompt') or a.startswith('--print=') or a.startswith('--prompt='):
            return True
        if a in noninter_flag_arg:
            skip = True
            continue
        if a.startswith('-'):
            continue
        return a in noninter_sub
    return False

def conv_from_argv(argv):
    for i, a in enumerate(argv[1:], 1):
        if a == '--':
            break
        if a.startswith('--conversation='):
            v = a.split('=', 1)[1].strip()
            if uuid_re.match(v):
                return v.lower()
        elif a == '--conversation' and i + 1 < len(argv):
            v = argv[i + 1].strip()
            if uuid_re.match(v):
                return v.lower()
    return ''

def read_argv(pid):
    try:
        raw_cmd = open(f'/proc/{pid}/cmdline', 'rb').read()
        return [x.decode('utf-8', 'replace') for x in raw_cmd.split(b'\x00') if x]
    except Exception:
        return []

def direct_children(pid):
    out = []
    tdir = f'/proc/{pid}/task'
    try:
        for tid in os.listdir(tdir):
            try:
                data = open(f'{tdir}/{tid}/children', 'rb').read().decode('utf-8', 'replace')
                for tok in data.split():
                    if tok.isdigit():
                        out.append(int(tok))
            except Exception:
                pass
    except Exception:
        pass
    return out

def proc_stat(pid):
    try:
        s = open(f'/proc/{pid}/stat', 'rb').read().decode('utf-8', 'replace')
        rp = s.rfind(')')
        if rp < 0:
            return False, 0
        parts = s[rp+2:].split()
        fg = len(parts) > 5 and parts[2] == parts[5]
        start = int(parts[19]) if len(parts) > 19 and parts[19].isdigit() else 0
        return fg, start
    except Exception:
        return False, 0

def classify_transcript(base, sid):
    logs_dir = os.path.join(base, 'brain', sid, '.system_generated', 'logs')
    tpath = os.path.join(logs_dir, 'transcript.jsonl')
    if not os.path.isfile(tpath):
        tpath = os.path.join(logs_dir, 'transcript_full.jsonl')
    if not os.path.isfile(tpath):
        return 'unknown'
    try:
        sz = os.path.getsize(tpath)
        if sz <= 0:
            return 'unknown'
        first_type = ''
        first_has_user_req = False
        has_user_input = False
        head_cap = 256 * 1024
        with open(tpath, 'rb') as f:
            head = f.read(head_cap)
            for line in head.splitlines():
                if not line.strip():
                    continue
                if first_type and b'"USER_INPUT"' not in line:
                    continue
                try:
                    o = json.loads(line)
                except Exception:
                    continue
                if not isinstance(o, dict):
                    continue
                ot = o.get('type') or ''
                if not first_type and ot:
                    first_type = ot
                    c = o.get('content')
                    if isinstance(c, str) and '<USER_REQUEST>' in c:
                        first_has_user_req = True
                if ot == 'USER_INPUT':
                    has_user_input = True
                    break
            if not has_user_input and sz > head_cap:
                tail_cap = 512 * 1024
                seek_pos = max(head_cap, sz - tail_cap)
                f.seek(seek_pos)
                if seek_pos > head_cap:
                    f.readline()
                for line in f:
                    if b'"USER_INPUT"' not in line:
                        continue
                    try:
                        o = json.loads(line)
                        if isinstance(o, dict) and o.get('type') == 'USER_INPUT':
                            has_user_input = True
                            break
                    except Exception:
                        pass
        if has_user_input:
            return 'user'
        if first_type == 'SYSTEM_MESSAGE' and not first_has_user_req:
            return 'subagent'
    except Exception:
        pass
    return 'unknown'

by_pane = {}
for name in os.listdir('/proc'):
    if not name.isdigit():
        continue
    pid = int(name)
    pdir = '/proc/' + name
    try:
        st = os.stat(pdir)
        if st.st_uid != uid:
            continue
        comm = open(pdir + '/comm', 'rb').read().decode('utf-8', 'replace').strip()
        if comm not in ('agy', 'antigravity'):
            continue
        raw_cmd = open(pdir + '/cmdline', 'rb').read()
        argv = [x.decode('utf-8', 'replace') for x in raw_cmd.split(b'\x00') if x]
        if not argv or is_noninter(argv):
            continue
        raw_env = open(pdir + '/environ', 'rb').read()
    except Exception:
        continue
    env_sock = ''
    env_pane = ''
    env_home = ''
    env_agy_home = ''
    for item in raw_env.split(b'\x00'):
        if item.startswith(b'HERDR_SOCKET_PATH='):
            env_sock = item[18:].decode('utf-8', 'replace')
        elif item.startswith(b'HERDR_PANE_ID='):
            env_pane = item[14:].decode('utf-8', 'replace')
        elif item.startswith(b'HOME='):
            env_home = item[5:].decode('utf-8', 'replace')
        elif item.startswith(b'ANTIGRAVITY_CLI_HOME='):
            env_agy_home = item[21:].decode('utf-8', 'replace')
    if env_sock != sock or not pane_re.match(env_pane):
        continue

    # 1. Inspect /proc/<pid>/cmdline (and direct children) for --conversation FIRST
    #    so a parent AGY session running subagents never gets hijacked by a
    #    subagent's open .lock fd.
    sid = conv_from_argv(argv)
    if not sid:
        for cpid in direct_children(pid):
            cargv = read_argv(cpid)
            if cargv and not is_noninter(cargv):
                csid = conv_from_argv(cargv)
                if csid:
                    sid = csid
                    break

    base = ''
    locks = []
    try:
        fds = sorted((int(x) for x in os.listdir(pdir + '/fd') if x.isdigit()))
        for fd in fds:
            try:
                target = os.readlink(f'{pdir}/fd/{fd}')
            except Exception:
                continue
            m = lock_re.match(target)
            if m:
                locks.append((m.group(1), m.group(2).lower()))
    except Exception:
        pass

    sub_sids = []
    if sid:
        for lb, lsid in locks:
            if lsid == sid:
                if not base:
                    base = lb
            elif classify_transcript(lb, lsid) == 'subagent':
                if lsid not in sub_sids:
                    sub_sids.append(lsid)
        if not base and locks:
            base = locks[0][0]
        if not base:
            if env_agy_home:
                base = env_agy_home
            elif env_home:
                base = os.path.join(env_home, '.gemini', 'antigravity-cli')
            else:
                base = os.path.expanduser('~/.gemini/antigravity-cli')
    elif locks:
        user_pick = None
        unknown_pick = None
        for lb, lsid in locks:
            kind = classify_transcript(lb, lsid)
            if kind == 'subagent':
                if lsid not in sub_sids:
                    sub_sids.append(lsid)
            elif kind == 'user':
                if user_pick is None:
                    user_pick = (lb, lsid)
            else:
                if unknown_pick is None:
                    unknown_pick = (lb, lsid)
        pick = user_pick or unknown_pick
        if pick is not None:
            base, sid = pick

    if not sid:
        continue
    fg, start = proc_stat(pid)
    prev = by_pane.get(env_pane)
    if prev is None or (fg and not prev[0]) or (fg == prev[0] and pid > prev[1]):
        by_pane[env_pane] = (fg, pid, start, sid, base, sub_sids)

db_cache = {}
meta_cache = {}

def read_meta_json(base, sid):
    if base not in meta_cache:
        mpath = os.path.join(base, 'cache', 'conversation_metadata.json')
        parsed = {}
        mtime = 0.0
        if os.path.isfile(mpath):
            try:
                mtime = os.path.getmtime(mpath)
                raw = json.loads(open(mpath, 'rb').read(4 * 1024 * 1024).decode('utf-8', 'replace'))
                if isinstance(raw, dict):
                    if isinstance(raw.get('conversations'), list):
                        for item in raw['conversations']:
                            if isinstance(item, dict):
                                cid = (item.get('conversation_id') or item.get('id') or '').lower()
                                if cid:
                                    parsed[cid] = item
                    else:
                        for k, v in raw.items():
                            if isinstance(v, dict):
                                parsed[k.lower()] = v
                elif isinstance(raw, list):
                    for item in raw:
                        if isinstance(item, dict):
                            cid = (item.get('conversation_id') or item.get('id') or '').lower()
                            if cid:
                                parsed[cid] = item
            except Exception:
                parsed = {}
        meta_cache[base] = (parsed, mtime)
    parsed, mtime = meta_cache[base]
    entry = parsed.get(sid.lower())
    if not isinstance(entry, dict):
        return '', '', 0.0
    title = (entry.get('title') or entry.get('summary') or entry.get('name') or '')
    preview = (entry.get('preview') or entry.get('last_message') or '')
    ts = entry.get('updated_at') or entry.get('updatedAt') or entry.get('last_modified') or mtime
    try:
        ts_val = float(ts)
    except Exception:
        ts_val = mtime
    return str(title)[:200], str(preview)[:200], ts_val

def read_summary(base, sid):
    db_title, db_preview, db_mtime = '', '', 0.0
    if base not in db_cache:
        db_path = os.path.join(base, 'conversation_summaries.db')
        con = None
        dm = 0.0
        if os.path.isfile(db_path):
            try:
                dm = os.path.getmtime(db_path)
                con = sqlite3.connect('file:' + urllib.parse.quote(db_path) + '?mode=ro', uri=True, timeout=2)
            except Exception:
                con = None
        db_cache[base] = (con, dm)
    con, db_mtime = db_cache[base]
    if con is not None:
        try:
            row = con.execute('SELECT title, preview FROM conversation_summaries WHERE conversation_id = ?', (sid,)).fetchone()
            if row:
                db_title = (row[0] or '')[:200]
                db_preview = (row[1] or '')[:200]
        except Exception:
            pass
    m_title, m_preview, m_mtime = read_meta_json(base, sid)
    if m_title.strip() and (not db_title.strip() or m_mtime > db_mtime):
        return m_title, (m_preview or db_preview)
    return (db_title or m_title), (db_preview or m_preview)

def extract_req_text(content):
    m = user_req_re.search(content)
    if m:
        return m.group(1).strip()[:400]
    if '<USER_REQUEST>' in content:
        return content.split('<USER_REQUEST>', 1)[1].strip()[:400]
    if '<CONTEXT_SUMMARY>' in content or '<SYSTEM_MESSAGE>' in content:
        return ''
    return content.strip()[:400]

def extract_user_inputs(base, sid):
    logs_dir = os.path.join(base, 'brain', sid, '.system_generated', 'logs')
    path = os.path.join(logs_dir, 'transcript.jsonl')
    if not os.path.isfile(path):
        path = os.path.join(logs_dir, 'transcript_full.jsonl')
    if not os.path.isfile(path):
        return '', [], ''
    first = ''
    recent = []
    model = ''
    max_tail = 8 * 1024 * 1024
    try:
        sz = os.path.getsize(path)
        with open(path, 'rb') as f:
            if sz > max_tail:
                head = f.read(256 * 1024)
                for line in head.splitlines():
                    if b'"USER_INPUT"' in line:
                        try:
                            o = json.loads(line)
                            if o.get('type') == 'USER_INPUT' and isinstance(o.get('content'), str):
                                txt = extract_req_text(o['content'])
                                if txt:
                                    first = txt
                                    break
                        except Exception:
                            pass
                f.seek(sz - max_tail)
                f.readline()  # skip partial line
            for line in f:
                is_user = b'"USER_INPUT"' in line
                is_planner = b'"PLANNER_RESPONSE"' in line and b'"model"' in line
                if not is_user and not is_planner:
                    continue
                try:
                    o = json.loads(line)
                except Exception:
                    continue
                ot = o.get('type')
                if ot == 'USER_INPUT' and isinstance(o.get('content'), str):
                    txt = extract_req_text(o['content'])
                    if not txt:
                        continue
                    if not first:
                        first = txt
                    recent.append(txt)
                    if len(recent) > 16:
                        recent.pop(0)
                elif ot == 'PLANNER_RESPONSE' and isinstance(o.get('model'), str):
                    m = o['model'].strip()
                    if m:
                        model = m[:128]
    except Exception:
        pass
    return first, recent, model

out = []
for pane, (_, pid, start, sid, base, sub_sids) in by_pane.items():
    stitle, preview = read_summary(base, sid)
    first, recent, model = extract_user_inputs(base, sid)
    row = {
        'pane': pane,
        'sid': sid,
        'pid': pid,
        'start': start,
        'summary_title': stitle,
        'preview': preview,
        'first': first,
        'recent': recent,
        'model': model,
    }
    if sub_sids:
        row['subagent_sids'] = sub_sids
    out.append(row)

for con, _ in db_cache.values():
    if con is not None:
        try:
            con.close()
        except Exception:
            pass

sys.stdout.write(json.dumps(out))
`

func parseAgyTitles(raw []byte) map[string]agyPaneTitleInfo {
	var rows []agyPaneTitleInfo
	if json.Unmarshal(raw, &rows) != nil {
		return nil
	}
	out := make(map[string]agyPaneTitleInfo, len(rows))
	for _, r := range rows {
		if !herdrPane.MatchString(r.Pane) || !sessionUUID.MatchString(r.SID) {
			continue
		}
		out[r.Pane] = r
	}
	return out
}

// cleanAgyPrompt extracts the human-written prompt from an AGY USER_INPUT step,
// stripping XML wrapper tags, Corral upload paths, and collapsing whitespace.
func cleanAgyPrompt(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if m := reUserReqBlock.FindStringSubmatch(s); len(m) == 2 {
		s = m[1]
	} else {
		s = reMetaBlock.ReplaceAllString(s, " ")
		s = strings.ReplaceAll(s, "<USER_REQUEST>", " ")
		s = strings.ReplaceAll(s, "</USER_REQUEST>", " ")
	}
	s = reUploadPath.ReplaceAllString(s, " ")
	s = reAgyImagePlace.ReplaceAllString(s, " ")
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}), " ")
	return strings.TrimSpace(s)
}

func isTrivialAgyPrompt(s string) bool {
	return convo.IsFollowUpPrompt(s)
}

// cleanAgySummaryTitle cleans an AGY native summary title and returns "" if it
// is empty or a generic filler title.
func cleanAgySummaryTitle(raw string) string {
	s := strings.TrimSpace(cleanAgyPrompt(raw))
	s = strings.Trim(s, "\"'“”‘’`《》「」【】")
	s = strings.TrimRight(s, "。.,!！?？;；:：")
	s = strings.TrimSpace(s)
	if s == "" || convo.IsGenericGeneratedTitle(s) {
		return ""
	}
	return s
}

// meaningfulAgyPrompts returns up to the last 3 non-trivial cleaned prompts
// (chronological order), falling back to the cleaned first prompt if needed.
func meaningfulAgyPrompts(recent []string, first string) []string {
	var all []string
	for _, r := range recent {
		c := convo.CleanPromptTitle(r)
		if c == "" || convo.IsGenericGeneratedTitle(c) {
			continue
		}
		if len(all) > 0 && all[len(all)-1] == c {
			continue
		}
		all = append(all, c)
	}
	if len(all) > 3 {
		all = all[len(all)-3:]
	}
	if len(all) == 0 {
		if c := convo.CleanPromptTitle(first); c != "" && !convo.IsGenericGeneratedTitle(c) {
			all = append(all, c)
		}
	}
	return all
}

func clipAgyRunes(s string, maxR int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= maxR {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:maxR-1])) + "…"
}

// agyFallbackTitle picks a stable, readable subtitle without an LLM:
//  1. Native SummaryTitle (cleaned, if non-empty and not generic)
//  2. First substantive prompt (via convo.CleanPromptTitle)
//  3. Recent substantive prompts (walking backwards via convo.CleanPromptTitle)
//  4. Preview
//
// Terse follow-ups ("做吧", "继续", "可以") never overwrite SummaryTitle or First.
func agyFallbackTitle(info agyPaneTitleInfo) string {
	if st := cleanAgySummaryTitle(info.SummaryTitle); st != "" {
		return clipAgyRunes(st, agyTitleRunes)
	}
	if first := convo.CleanPromptTitle(info.First); first != "" && !convo.IsGenericGeneratedTitle(first) {
		return clipAgyRunes(first, agyTitleRunes)
	}
	for i := len(info.Recent) - 1; i >= 0; i-- {
		if c := convo.CleanPromptTitle(info.Recent[i]); c != "" && !convo.IsGenericGeneratedTitle(c) {
			return clipAgyRunes(c, agyTitleRunes)
		}
	}
	if pv := convo.CleanPromptTitle(info.Preview); pv != "" && !convo.IsGenericGeneratedTitle(pv) {
		return clipAgyRunes(pv, agyTitleRunes)
	}
	return ""
}

// agyTitleDigest uniquely identifies the stable topic inputs of an AGY
// conversation. When SummaryTitle is non-empty, the digest is keyed on
// SID + SummaryTitle so follow-up messages do not churn LLM re-titling;
// otherwise it keys on SID + First substantive prompt (falling back to the
// latest substantive prompt or Preview only when First is empty).
func agyTitleDigest(info agyPaneTitleInfo) string {
	var b strings.Builder
	b.WriteString(info.SID)
	if st := cleanAgySummaryTitle(info.SummaryTitle); st != "" {
		b.WriteString("\x00summary\x00")
		b.WriteString(clipAgyRunes(st, 240))
		return translateHash(b.String())
	}
	if first := convo.CleanPromptTitle(info.First); first != "" && !convo.IsGenericGeneratedTitle(first) {
		b.WriteString("\x00first\x00")
		b.WriteString(clipAgyRunes(first, 240))
		return translateHash(b.String())
	}
	for i := len(info.Recent) - 1; i >= 0; i-- {
		if c := convo.CleanPromptTitle(info.Recent[i]); c != "" && !convo.IsGenericGeneratedTitle(c) {
			b.WriteString("\x00recent\x00")
			b.WriteString(clipAgyRunes(c, 240))
			return translateHash(b.String())
		}
	}
	b.WriteString("\x00preview\x00")
	b.WriteString(clipAgyRunes(convo.CleanPromptTitle(info.Preview), 240))
	return translateHash(b.String())
}

func agyTitleSystemPrompt(targetLang string) string {
	name, ok := translateLangNames[targetLang]
	if !ok {
		name = "Simplified Chinese"
	}
	return "Generate a very concise coding session subtitle in " + name + ".\n" +
		"Rules:\n" +
		"- Focus primarily on the most recent user request(s); use the native session title only as background context.\n" +
		"- Keep it very short and scannable (6 to 16 Chinese characters, or 3 to 6 words for alphabetic languages).\n" +
		"- Common technical terms (k8s, nginx, API, UI, SSH, AGY, Corral, Codex, SQLite, etc.) may stay in English.\n" +
		"- Output ONLY the plain title text: no quotes, no prefixes, no markdown, no bullet points, no trailing punctuation."
}

func agyTitleUserPrompt(info agyPaneTitleInfo) string {
	var b strings.Builder
	if st := cleanAgyPrompt(info.SummaryTitle); st != "" {
		b.WriteString("Session native title: ")
		b.WriteString(clipAgyRunes(st, 120))
		b.WriteByte('\n')
	}
	prompts := meaningfulAgyPrompts(info.Recent, info.First)
	if len(prompts) > 0 {
		b.WriteString("Recent user requests (oldest to newest):\n")
		for _, p := range prompts {
			b.WriteString("- ")
			b.WriteString(clipAgyRunes(p, 240))
			b.WriteByte('\n')
		}
	} else if pv := cleanAgyPrompt(info.Preview); pv != "" {
		b.WriteString("Preview: ")
		b.WriteString(clipAgyRunes(pv, 240))
		b.WriteByte('\n')
	}
	return strings.TrimSpace(b.String())
}

func cleanAgyLLMTitle(raw string) string {
	for _, line := range strings.Split(raw, "\n") {
		s := strings.TrimSpace(line)
		if s == "" {
			continue
		}
		s = reTitlePrefix.ReplaceAllString(s, "")
		s = strings.Trim(s, "\"'“”‘’`《》「」【】")
		s = strings.TrimRight(s, "。.,!！?？;；:：")
		s = strings.Join(strings.Fields(s), " ")
		if s != "" && !convo.IsGenericGeneratedTitle(s) && !convo.IsFollowUpPrompt(s) {
			return clipAgyRunes(s, agyTitleRunes)
		}
	}
	return ""
}

// agyTitler periodically scans AGY panes on a herdr server and decorates
// bare panes' herdrAgent.ThreadTitle with a concise cached title and all AGY
// panes' herdrAgent.Model with the latest model from their transcript.
type agyTitler struct {
	mu           sync.Mutex
	want         map[string]bool
	wantModel    map[string]bool              // all live AGY panes (including custom-titled) for model hover
	nextModelGen uint64                       // monotonic generation to discard stale in-flight scans across restarts
	modelGen     map[string]uint64            // pane -> current live-instance generation
	termIDs      map[string]string            // pane -> sanitized terminal_id for proc freshness
	trackSIDs    map[string]string            // pane -> latest normalized session ID seen by track()
	pinnedSIDs   map[string]string            // pane -> explicit --conversation UUID from title
	procs        map[string]herdrPaneProcInfo // pane -> /proc (pid, start, termID, sid) from latest scan
	subagentSIDs map[string]bool              // normalized subagent transcript UUIDs discovered from /proc locks
	found        map[string]string            // pane -> resolved subtitle
	models       map[string]string            // pane -> latest model id
	paneSID      map[string]string            // pane -> last seen conversation UUID
	digest       map[string]string            // pane -> last resolved topic digest
	pendingLLM   map[string]bool              // pane -> last resolve requested LLM generation
	inFlight     map[string]bool              // pane -> async LLM summarization running for digest
	failAt       map[string]time.Time
	soon         bool
	nudged       bool
	retryWait    time.Duration
	wake         chan struct{}
	poke         func()
	scan         func(ctx context.Context) (map[string]agyPaneTitleInfo, error)
	resolve      func(ctx context.Context, pane string, info agyPaneTitleInfo) (title string, needLLM bool)
	genLLM       func(ctx context.Context, pane string, info agyPaneTitleInfo) (string, error)
	seedBySID    func(ctx context.Context, sids []string) map[string]string
	saveBySID    func(ctx context.Context, sid, title string)
	every        time.Duration
}

func newAgyTitler(
	scan func(context.Context) (map[string]agyPaneTitleInfo, error),
	resolve func(context.Context, string, agyPaneTitleInfo) (string, bool),
	genLLM func(context.Context, string, agyPaneTitleInfo) (string, error),
) *agyTitler {
	return &agyTitler{
		want:         map[string]bool{},
		wantModel:    map[string]bool{},
		modelGen:     map[string]uint64{},
		termIDs:      map[string]string{},
		trackSIDs:    map[string]string{},
		pinnedSIDs:   map[string]string{},
		procs:        map[string]herdrPaneProcInfo{},
		subagentSIDs: map[string]bool{},
		found:        map[string]string{},
		models:       map[string]string{},
		paneSID:      map[string]string{},
		digest:       map[string]string{},
		pendingLLM:   map[string]bool{},
		inFlight:     map[string]bool{},
		failAt:       map[string]time.Time{},
		wake:         make(chan struct{}, 1),
		scan:         scan,
		resolve:      resolve,
		genLLM:       genLLM,
		every:        agyTitleEvery,
	}
}

func (s *Server) newServerAgyTitler(sess *term.Session, socket string) *agyTitler {
	userID := sess.OwnerID
	at := newAgyTitler(
		func(ctx context.Context) (map[string]agyPaneTitleInfo, error) {
			res, err := sshx.Exec(ctx, sess.Client(), agyTitlesCommand(socket), agyTitleScanMax, sshx.ExecOptions{})
			if err != nil {
				return nil, err
			}
			return parseAgyTitles(res.Out), nil
		},
		func(ctx context.Context, _ string, info agyPaneTitleInfo) (string, bool) {
			return s.resolveAgyTitleSync(ctx, userID, info)
		},
		func(ctx context.Context, _ string, info agyPaneTitleInfo) (string, error) {
			return s.generateAgyTitleLLM(ctx, userID, info)
		},
	)
	if userID > 0 && s.store != nil {
		at.seedBySID = func(ctx context.Context, sids []string) map[string]string {
			keys := make([]string, 0, len(sids))
			for _, sid := range sids {
				keys = append(keys, "agy-sid:"+strings.ToLower(sid))
			}
			cached, err := s.store.CachedThoughtTranslations(ctx, userID, "_", keys)
			if err != nil || len(cached) == 0 {
				return nil
			}
			out := make(map[string]string, len(cached))
			for k, v := range cached {
				if sid, ok := strings.CutPrefix(k, "agy-sid:"); ok && strings.TrimSpace(v) != "" {
					out[sid] = strings.TrimSpace(v)
				}
			}
			return out
		}
		at.saveBySID = func(ctx context.Context, sid, title string) {
			sid = strings.ToLower(strings.TrimSpace(sid))
			title = strings.TrimSpace(title)
			if sid == "" || title == "" {
				return
			}
			_ = s.store.PutThoughtTranslation(ctx, userID, "agy-sid:"+sid, "_", title)
		}
	}
	return at
}

// resolveAgyTitleSync checks the SQLite cache if the user's LLM config is
// enabled; on hit it returns (cachedTitle, false). On miss with LLM enabled it
// returns (fallback, true) so the caller can trigger async LLM generation.
func (s *Server) resolveAgyTitleSync(ctx context.Context, userID int64, info agyPaneTitleInfo) (string, bool) {
	fb := agyFallbackTitle(info)
	if fb == "" || userID <= 0 || s.store == nil || s.vault == nil {
		return fb, false
	}
	cfg, err := s.effectiveTranslateConfig(ctx, userID)
	if err != nil || !cfg.Enabled {
		return fb, false
	}
	target, err := s.resolveEffectiveAuxLLM(userID, cfg)
	if err != nil || (target.Source == store.AuxSourceUser && target.APIKey == "") {
		return fb, false
	}
	cacheKey := "agy-title:" + agyTitleDigest(info)
	cacheLang := translateCacheKey("translate", cfg.TargetLang, target)
	if cached, err := s.store.CachedThoughtTranslations(ctx, userID, cacheLang, []string{cacheKey}); err == nil {
		if t := strings.TrimSpace(cached[cacheKey]); t != "" {
			return t, false
		}
	}
	return fb, true
}

// generateAgyTitleLLM calls the effective auxiliary model to summarize
// the AGY conversation topic and stores the result in SQLite.
func (s *Server) generateAgyTitleLLM(ctx context.Context, userID int64, info agyPaneTitleInfo) (string, error) {
	cfg, err := s.effectiveTranslateConfig(ctx, userID)
	if err != nil || !cfg.Enabled {
		return "", err
	}
	target, err := s.resolveEffectiveAuxLLM(userID, cfg)
	if err != nil {
		return "", nil
	}
	if target.Source == store.AuxSourceUser && target.APIKey == "" {
		return "", nil
	}
	prompt := agyTitleUserPrompt(info)
	if prompt == "" {
		return "", nil
	}
	digest := agyTitleDigest(info)
	cacheKey := "agy-title:" + digest
	cacheLang := translateCacheKey("translate", cfg.TargetLang, target)
	if cached, err := s.store.CachedThoughtTranslations(ctx, userID, cacheLang, []string{cacheKey}); err == nil {
		if t := strings.TrimSpace(cached[cacheKey]); t != "" {
			return t, nil
		}
	}
	flightKey := strconv.FormatInt(userID, 10) + ":" + cacheLang + ":" + cacheKey
	out, err := s.translateFlight.do(flightKey, func() (string, error) {
		if target.Source == store.AuxSourceOrg {
			if _, qerr := s.checkAndConsumeOrgAuxQuota(ctx, userID, len([]rune(prompt))); qerr != nil {
				return "", qerr
			}
		}
		sem := s.translateFlight.sem(userID)
		select {
		case sem <- struct{}{}:
			defer func() { <-sem }()
		case <-ctx.Done():
			return "", ctx.Err()
		}
		lctx, cancel := context.WithTimeout(ctx, agyTitleLLMTimeout)
		defer cancel()
		raw, err := s.callAuxChatLLM(lctx, target, agyTitleSystemPrompt(cfg.TargetLang), prompt, 0.2)
		if err != nil {
			return "", err
		}
		title := cleanAgyLLMTitle(raw)
		if title == "" {
			return "", nil
		}
		_ = s.store.PutThoughtTranslation(lctx, userID, cacheKey, cacheLang, title)
		return title, nil
	})
	return out, err
}

func (a *agyTitler) setPoke(f func()) {
	a.mu.Lock()
	a.poke = f
	a.mu.Unlock()
}

func cleanAgyModelID(raw string) string {
	m := strings.TrimSpace(raw)
	if m == "" || len(m) > 128 {
		return ""
	}
	for _, r := range m {
		if unicode.IsControl(r) {
			return ""
		}
	}
	return m
}

func (a *agyTitler) track(sum *herdrSummary) {
	a.mu.Lock()
	want := map[string]bool{}
	wantModel := map[string]bool{}
	termIDs := map[string]string{}
	pinnedSIDs := map[string]string{}
	var needSeed []struct{ pane, sid string }
	for _, w := range sum.Workspaces {
		for _, ag := range w.Agents {
			if ag.Exited || !isAgyAgent(ag.Agent) {
				continue
			}
			wantModel[ag.PaneID] = true
			tid := sanitizeTermID(ag.TerminalID)
			termIDs[ag.PaneID] = tid
			if pin := normalizeSessionID(extractPinnedAgyConversationFromTitle(ag.Title)); pin != "" {
				pinnedSIDs[ag.PaneID] = pin
			}
			newSID := normalizeSessionID(ag.Session)
			if !a.wantModel[ag.PaneID] {
				a.nextModelGen++
				a.modelGen[ag.PaneID] = a.nextModelGen
				a.soon = true
			} else if a.termIDs[ag.PaneID] != tid {
				a.nextModelGen++
				a.modelGen[ag.PaneID] = a.nextModelGen
				delete(a.procs, ag.PaneID)
				a.soon = true
			} else if oldSID := a.trackSIDs[ag.PaneID]; oldSID != "" && newSID != "" && oldSID != newSID {
				delete(a.procs, ag.PaneID)
				delete(a.models, ag.PaneID)
				a.nextModelGen++
				a.modelGen[ag.PaneID] = a.nextModelGen
				a.soon = true
			}
			if newSID != "" {
				a.trackSIDs[ag.PaneID] = newSID
			}
			if ag.BareTitle {
				want[ag.PaneID] = true
				if !a.want[ag.PaneID] {
					a.soon = true
				}
				if a.found[ag.PaneID] == "" && ag.Session != "" && a.seedBySID != nil {
					needSeed = append(needSeed, struct{ pane, sid string }{ag.PaneID, strings.ToLower(ag.Session)})
				}
			}
		}
	}
	for p := range a.found {
		if !want[p] {
			delete(a.found, p)
			delete(a.paneSID, p)
			delete(a.digest, p)
			delete(a.pendingLLM, p)
			delete(a.inFlight, p)
		}
	}
	for p := range a.models {
		if !wantModel[p] {
			delete(a.models, p)
		}
	}
	for p := range a.procs {
		if !wantModel[p] {
			delete(a.procs, p)
		}
	}
	for p := range a.modelGen {
		if !wantModel[p] {
			delete(a.modelGen, p)
		}
	}
	for p := range a.trackSIDs {
		if !wantModel[p] {
			delete(a.trackSIDs, p)
		}
	}
	a.want = want
	a.wantModel = wantModel
	a.termIDs = termIDs
	a.pinnedSIDs = pinnedSIDs
	seedFn := a.seedBySID
	soon := a.soon
	a.mu.Unlock()

	// Seed titles immediately from SQLite by Herdr's reported session UUID so
	// AGY panes show their saved topic on the very first frame after restart.
	if len(needSeed) > 0 && seedFn != nil {
		sids := make([]string, 0, len(needSeed))
		for _, ns := range needSeed {
			sids = append(sids, ns.sid)
		}
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		seeded := seedFn(sctx, sids)
		cancel()
		if len(seeded) > 0 {
			a.mu.Lock()
			for _, ns := range needSeed {
				if a.want[ns.pane] && a.found[ns.pane] == "" {
					if title := seeded[ns.sid]; title != "" {
						a.found[ns.pane] = title
						a.paneSID[ns.pane] = ns.sid
					}
				}
			}
			a.mu.Unlock()
		}
	}

	if soon {
		select {
		case a.wake <- struct{}{}:
		default:
		}
	}
}

// nudge wakes the titler after a short throttle when a tracked AGY pane
// transitions state (e.g., user sent a new prompt or a turn completed).
func (a *agyTitler) nudge(paneID string) {
	a.mu.Lock()
	if !a.want[paneID] && !a.wantModel[paneID] {
		a.mu.Unlock()
		return
	}
	a.nudged = true
	a.mu.Unlock()
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

func (a *agyTitler) titleOf(pane string) string {
	if a == nil {
		return ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.found[pane]
}

func (a *agyTitler) snapshotProcs() map[string]herdrPaneProcInfo {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.procs) == 0 {
		return nil
	}
	out := make(map[string]herdrPaneProcInfo, len(a.procs))
	for k, v := range a.procs {
		if v.pid > 0 && v.start > 0 {
			out[k] = v
		}
	}
	return out
}

func (a *agyTitler) snapshotSubagentSIDs() map[string]bool {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.subagentSIDs) == 0 {
		return nil
	}
	out := make(map[string]bool, len(a.subagentSIDs))
	for k, v := range a.subagentSIDs {
		if v {
			out[k] = true
		}
	}
	return out
}

func (a *agyTitler) decorate(sum *herdrSummary) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for i := range sum.Workspaces {
		for j := range sum.Workspaces[i].Agents {
			ag := &sum.Workspaces[i].Agents[j]
			if ag.Exited || !isAgyAgent(ag.Agent) {
				continue
			}
			if ag.BareTitle && ag.ThreadTitle == "" {
				ag.ThreadTitle = a.found[ag.PaneID]
			}
			if ag.Model == "" {
				if m := a.models[ag.PaneID]; m != "" {
					ag.Model = m
				}
			}
		}
	}
}

func (a *agyTitler) run(ctx context.Context) {
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	var last time.Time
	for {
		a.mu.Lock()
		wait := time.Hour
		if len(a.want) > 0 || len(a.wantModel) > 0 {
			wait = max(0, time.Until(last.Add(a.every)))
			if a.retryWait > 0 {
				wait = min(wait, max(0, time.Until(last.Add(a.retryWait))))
			}
			if a.soon {
				wait = min(wait, max(0, time.Until(last.Add(agyTitleSoon))))
			} else if a.nudged {
				wait = min(wait, max(0, time.Until(last.Add(agyTitleNudge))))
			}
		}
		a.mu.Unlock()
		timer.Reset(wait)
		select {
		case <-ctx.Done():
			return
		case <-a.wake:
			continue
		case <-timer.C:
		}
		a.mu.Lock()
		due := len(a.want) > 0 || len(a.wantModel) > 0
		a.soon = false
		a.nudged = false
		scanGens := make(map[string]uint64, len(a.modelGen))
		for k, v := range a.modelGen {
			scanGens[k] = v
		}
		a.mu.Unlock()
		if !due {
			continue
		}
		last = time.Now()
		sctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		got, err := a.scan(sctx)
		cancel()
		if err != nil {
			a.mu.Lock()
			if a.retryWait <= 0 {
				a.retryWait = agyTitleRetryMin
			} else {
				a.retryWait = min(a.retryWait*2, agyTitleRetryMax)
			}
			a.mu.Unlock()
			continue
		}
		a.mu.Lock()
		a.retryWait = 0
		a.mu.Unlock()
		type llmJob struct {
			pane   string
			digest string
			info   agyPaneTitleInfo
			gen    uint64
		}
		var jobs []llmJob
		var panes []string
		var modelPanes []string
		a.mu.Lock()
		for p := range a.want {
			panes = append(panes, p)
		}
		for p := range a.wantModel {
			modelPanes = append(modelPanes, p)
		}
		a.mu.Unlock()

		changed := false
		// Update latest model, subagent SIDs, and /proc (pid, start) for all live AGY panes (including custom-titled panes).
		a.mu.Lock()
		nextSubs := map[string]bool{}
		for _, info := range got {
			for _, sub := range info.SubagentSIDs {
				if ns := normalizeSessionID(sub); ns != "" {
					nextSubs[ns] = true
				}
			}
		}
		a.subagentSIDs = nextSubs
		for _, p := range modelPanes {
			if !a.wantModel[p] || scanGens[p] == 0 || a.modelGen[p] != scanGens[p] {
				continue
			}
			info, ok := got[p]
			if !ok {
				if a.models[p] != "" {
					delete(a.models, p)
					changed = true
				}
				delete(a.procs, p)
				continue
			}
			infoSID := normalizeSessionID(info.SID)
			if pin := a.pinnedSIDs[p]; pin != "" && infoSID != "" && infoSID != pin {
				continue
			}
			if info.PID > 0 && info.Start > 0 {
				a.procs[p] = herdrPaneProcInfo{
					pid:    info.PID,
					start:  info.Start,
					termID: a.termIDs[p],
					sid:    infoSID,
				}
				if infoSID != "" {
					a.trackSIDs[p] = infoSID
				}
			} else {
				delete(a.procs, p)
			}
			m := cleanAgyModelID(info.Model)
			if m != "" && a.models[p] != m {
				a.models[p] = m
				changed = true
			}
		}
		a.mu.Unlock()

		now := time.Now()
		for _, p := range panes {
			gen := scanGens[p]
			info, ok := got[p]
			if !ok {
				a.mu.Lock()
				if gen != 0 && a.modelGen[p] == gen && a.found[p] != "" {
					delete(a.found, p)
					delete(a.paneSID, p)
					delete(a.digest, p)
					delete(a.pendingLLM, p)
					changed = true
				}
				a.mu.Unlock()
				continue
			}
			dig := agyTitleDigest(info)
			infoSID := normalizeSessionID(info.SID)
			a.mu.Lock()
			if !a.want[p] || gen == 0 || a.modelGen[p] != gen {
				a.mu.Unlock()
				continue
			}
			if pin := a.pinnedSIDs[p]; pin != "" && infoSID != "" && infoSID != pin {
				a.mu.Unlock()
				continue
			}
			prevDig := a.digest[p]
			prevSID := a.paneSID[p]
			prevTitle := a.found[p]
			needLLMPrev := a.pendingLLM[p]
			running := a.inFlight[p]
			failedRecently := !a.failAt[dig].IsZero() && now.Sub(a.failAt[dig]) < agyTitleFailBackoff
			a.mu.Unlock()

			// Steady-state skip: when digest is unchanged and we already have a
			// resolved title without pending LLM work (or LLM is running/backed off),
			// skip re-resolving.
			if prevDig == dig && prevTitle != "" && (!needLLMPrev || running || failedRecently) {
				continue
			}

			rctx, rcancel := context.WithTimeout(ctx, 3*time.Second)
			title, needLLM := a.resolve(rctx, p, info)
			rcancel()

			a.mu.Lock()
			if !a.want[p] || gen == 0 || a.modelGen[p] != gen {
				a.mu.Unlock()
				continue
			}
			if pin := a.pinnedSIDs[p]; pin != "" && infoSID != "" && infoSID != pin {
				a.mu.Unlock()
				continue
			}
			sameSID := prevSID == info.SID
			saveSID, saveTitle := "", ""
			if !needLLM {
				// Exact cache hit or LLM disabled: apply immediately.
				if title != a.found[p] {
					if title == "" {
						delete(a.found, p)
					} else {
						a.found[p] = title
					}
					changed = true
				}
				if title != "" {
					saveSID, saveTitle = info.SID, title
				}
				a.paneSID[p] = info.SID
				a.digest[p] = dig
				delete(a.pendingLLM, p)
			} else {
				// Cache miss with LLM enabled: keep existing title for the same
				// conversation while regenerating to avoid flickering, or show
				// fallback immediately if this pane/session has no title yet.
				if (!sameSID || a.found[p] == "") && title != "" && title != a.found[p] {
					a.found[p] = title
					changed = true
					saveSID, saveTitle = info.SID, title
				}
				a.paneSID[p] = info.SID
				a.pendingLLM[p] = true
				if !a.inFlight[p] && !failedRecently && a.genLLM != nil {
					a.inFlight[p] = true
					jobs = append(jobs, llmJob{pane: p, digest: dig, info: info, gen: gen})
				}
			}
			saveFn := a.saveBySID
			a.mu.Unlock()
			if saveFn != nil && saveSID != "" && saveTitle != "" {
				sctx, scancel := context.WithTimeout(ctx, 2*time.Second)
				saveFn(sctx, saveSID, saveTitle)
				scancel()
			}
		}
		if changed {
			a.mu.Lock()
			poke := a.poke
			a.mu.Unlock()
			if poke != nil {
				poke()
			}
		}
		for _, job := range jobs {
			go func(j llmJob) {
				title, err := a.genLLM(ctx, j.pane, j.info)
				a.mu.Lock()
				sameGen := j.gen != 0 && a.modelGen[j.pane] == j.gen
				if sameGen {
					delete(a.inFlight, j.pane)
				}
				poke := a.poke
				saveFn := a.saveBySID
				updated := false
				if err != nil {
					a.failAt[j.digest] = time.Now()
					if len(a.failAt) > 200 {
						a.failAt = map[string]time.Time{j.digest: time.Now()}
					}
				} else if title != "" && sameGen && a.want[j.pane] && a.paneSID[j.pane] == j.info.SID {
					if a.found[j.pane] != title {
						a.found[j.pane] = title
						updated = true
					}
					a.digest[j.pane] = j.digest
					delete(a.pendingLLM, j.pane)
				}
				a.mu.Unlock()
				if err == nil && title != "" && saveFn != nil {
					sctx, scancel := context.WithTimeout(ctx, 2*time.Second)
					saveFn(sctx, j.info.SID, title)
					scancel()
				}
				if updated && poke != nil {
					poke()
				}
			}(job)
		}
	}
}
