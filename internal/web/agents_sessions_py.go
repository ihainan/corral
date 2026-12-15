package web

// Shared read-only Python 3 helpers used by agent history list, body search,
// and preview commands. All database opens use ?mode=ro and all file access is
// strictly read-only.
const pyHistoryCommon = `import base64, datetime, errno, glob, json, os, re, stat, sys, time, urllib.parse
try:
    import sqlite3
except Exception:
    sqlite3 = None

UUID_RE = re.compile(r'^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$', re.I)
OC_ID_RE = re.compile(r'^ses_[A-Za-z0-9]{8,64}$')
DEVIN_ID_RE = re.compile(r'^[a-z][a-z0-9]{0,30}(?:-[a-z0-9]{1,30}){1,5}$')
CTRL_RE = re.compile(r'[\x00-\x08\x0b\x0c\x0e-\x1f\x7f]')
ENV_TAG_RE = re.compile(r'^\s*<([a-z][a-z0-9_-]*)>')
SKIP_USER_TAGS = {
    'system-reminder', 'local-command-caveat', 'user-memory-input',
    'agent-message', 'task-notification', 'cross-session-message',
    'local-command-stdout', 'local-command-stderr', 'bash-stdout', 'bash-stderr',
}
SYS_REMINDER_RE = re.compile(r'<system-reminder>[\s\S]*?</system-reminder>')
CMD_NAME_RE = re.compile(r'<command-name>([\s\S]*?)</command-name>')
CMD_ARGS_RE = re.compile(r'<command-args>([\s\S]*?)</command-args>')
BASH_IN_RE = re.compile(r'<bash-input>([\s\S]*?)</bash-input>')
DV_REF_RE = re.compile(r'<ref_(?:file|snippet)\s+file="([^"<>\n]{1,1000})"(?:\s+lines="([0-9]{1,9}(?:-[0-9]{1,9})?)")?\s*/?>')
AGY_REQ_RE = re.compile(r'<USER_REQUEST>([\s\S]*?)</USER_REQUEST>')
AGY_META_RE = re.compile(r'<ADDITIONAL_METADATA>[\s\S]*?</ADDITIONAL_METADATA>')
CODEX_IMPORT_MARK = '[corral:imported]'
CLAUDE_CONTINUED = 'This session is being continued from a previous conversation'

def norm_dir(p):
    if not p or not isinstance(p, str):
        return ''
    p = p.strip()
    if p.startswith('file://'):
        p = urllib.parse.unquote(p[7:])
    if p == '~' or p.startswith('~/'):
        p = os.path.expanduser(p)
    if not p.startswith('/'):
        return ''
    return p.rstrip('/') or '/'

def clean(s, n=200):
    if not isinstance(s, str):
        return ''
    s = CTRL_RE.sub(' ', s)
    s = ' '.join(s.split())
    if len(s) > n:
        return s[:n] + '…'
    return s

def clean_multiline(s, n=800):
    if not isinstance(s, str):
        return ''
    s = s.replace('\r\n', '\n').replace('\r', '\n')
    s = CTRL_RE.sub(' ', s)
    s = s.strip()
    if len(s) > n:
        return s[:n] + '…'
    return s

def to_ms(v):
    if v is None:
        return 0
    if isinstance(v, (int, float)):
        if v <= 0:
            return 0
        return int(v * 1000) if v < 1e12 else int(v)
    return parse_iso_ms(v)

ISO_RE = re.compile(
    r'^(\d{4})-(\d{2})-(\d{2})(?:[T ](\d{2}):(\d{2})(?::(\d{2})(?:\.(\d+))?)?)?(Z|[+-]\d{2}:?\d{2})?$'
)

def parse_iso_ms(s):
    if not s:
        return 0
    s = str(s).strip()
    if s.isdigit():
        iv = int(s)
        return iv * 1000 if iv < 1e12 else iv
    m = ISO_RE.match(s)
    if not m:
        return 0
    try:
        yr, mo, dy = int(m.group(1)), int(m.group(2)), int(m.group(3))
        hh = int(m.group(4) or 0)
        mm = int(m.group(5) or 0)
        ss = int(m.group(6) or 0)
        frac = m.group(7) or ''
        us = int((frac + '000000')[:6]) if frac else 0
        tzs = m.group(8)
        if tzs == 'Z':
            tz = datetime.timezone.utc
        elif tzs:
            sign = 1 if tzs[0] == '+' else -1
            tz_clean = tzs[1:].replace(':', '')
            tzh, tzm = int(tz_clean[:2]), int(tz_clean[2:4])
            tz = datetime.timezone(datetime.timedelta(minutes=sign * (tzh * 60 + tzm)))
        else:
            tz = None
        dt = datetime.datetime(yr, mo, dy, hh, mm, ss, us, tzinfo=tz)
        return int(dt.timestamp() * 1000)
    except Exception:
        return 0

_repo_cache = {}
def resolve_repo(d):
    if not d:
        return ('', '')
    hit = _repo_cache.get(d)
    if hit is not None:
        return hit
    cur = d
    repo = d
    wt = ''
    found_git = False
    for _ in range(20):
        gp = os.path.join(cur, '.git')
        try:
            st = os.lstat(gp)
        except OSError:
            parent = os.path.dirname(cur)
            if parent == cur:
                break
            cur = parent
            continue
        found_git = True
        if stat.S_ISDIR(st.st_mode):
            repo = cur
            wt = ''
            break
        if stat.S_ISREG(st.st_mode):
            try:
                with open(gp, 'r', encoding='utf-8', errors='ignore') as f:
                    line = f.readline(4096).strip()
                if line.startswith('gitdir:'):
                    gd = line[7:].strip()
                    gd = os.path.normpath(gd if os.path.isabs(gd) else os.path.join(cur, gd))
                    main_git = ''
                    cd_path = os.path.join(gd, 'commondir')
                    if os.path.isfile(cd_path):
                        with open(cd_path, 'r', encoding='utf-8', errors='ignore') as cf:
                            cd = cf.readline(4096).strip()
                        if cd:
                            main_git = os.path.normpath(cd if os.path.isabs(cd) else os.path.join(gd, cd))
                    elif '/.git/worktrees/' in gd:
                        main_git = gd.split('/.git/worktrees/', 1)[0] + '/.git'
                    if main_git and os.path.basename(main_git) == '.git':
                        repo = os.path.dirname(main_git)
                        wt = os.path.basename(cur)
                    else:
                        repo = cur
            except OSError:
                repo = cur
            break
        break
    if not found_git and '/.claude/worktrees/' in d:
        left, right = d.split('/.claude/worktrees/', 1)
        if left and right:
            repo = left.rstrip('/') or '/'
            wt = right.split('/', 1)[0]
    res = (repo, wt)
    _repo_cache[d] = res
    return res

def claude_config_dirs():
    out = []
    env_d = (os.environ.get('CLAUDE_CONFIG_DIR') or '').strip()
    if env_d:
        p = os.path.expanduser(env_d).rstrip('/')
        if p and p not in out:
            out.append(p)
    def_d = os.path.expanduser('~/.claude').rstrip('/')
    if def_d and def_d not in out:
        out.append(def_d)
    return out

def codex_homes():
    homes = []
    env_h = (os.environ.get('CODEX_HOME') or '').strip()
    if env_h:
        p = os.path.expanduser(env_h).rstrip('/')
        if p and p not in homes:
            homes.append(p)
    def_h = os.path.expanduser('~/.codex').rstrip('/')
    if def_h and def_h not in homes:
        homes.append(def_h)
    try:
        uid = os.getuid()
        for p in os.listdir('/proc'):
            if not p.isdigit():
                continue
            try:
                if os.stat('/proc/' + p).st_uid != uid:
                    continue
                with open('/proc/' + p + '/comm') as f:
                    if f.read().strip() != 'codex':
                        continue
                with open('/proc/' + p + '/environ', 'rb') as f:
                    for kv in f.read().split(b'\0'):
                        if kv.startswith(b'CODEX_HOME='):
                            h = kv[11:].decode('utf-8', 'replace').rstrip('/')
                            if h and h not in homes:
                                homes.append(h)
            except OSError:
                continue
    except OSError:
        pass
    return homes[:8]

def find_codex_db(home):
    best, n = None, -1
    try:
        names = os.listdir(home)
    except OSError:
        return os.path.join(home, 'state_5.sqlite')
    for name in names:
        m = re.fullmatch(r'state_(\d+)\.sqlite', name)
        if m and int(m.group(1)) > n:
            best, n = os.path.join(home, name), int(m.group(1))
    return best or os.path.join(home, 'state_5.sqlite')

def devin_db_path():
    return os.path.join(os.environ.get('XDG_DATA_HOME') or os.path.expanduser('~/.local/share'), 'devin', 'cli', 'sessions.db')

def opencode_db_path():
    p = os.path.join(os.environ.get('XDG_DATA_HOME') or os.path.expanduser('~/.local/share'), 'opencode', 'opencode.db')
    if os.path.exists(p):
        return p
    return os.path.expanduser('~/.local/share/opencode/opencode.db')

def agy_db_path():
    return os.path.expanduser('~/.gemini/antigravity-cli/conversation_summaries.db')

def agy_transcript_path(sid):
    base = os.path.expanduser('~/.gemini/antigravity-cli/brain')
    p1 = os.path.join(base, sid, '.system_generated', 'logs', 'transcript_full.jsonl')
    if os.path.isfile(p1):
        return p1
    p2 = os.path.join(base, sid, '.system_generated', 'logs', 'transcript.jsonl')
    if os.path.isfile(p2):
        return p2
    return ''

def slash_cmd(s):
    nm = CMD_NAME_RE.search(s)
    if not nm:
        return ''
    name = nm.group(1).strip()
    if not name:
        return ''
    am = CMD_ARGS_RE.search(s)
    args = am.group(1).strip() if am else ''
    return (name + ' ' + args).strip()

def claude_user_text(s):
    if not isinstance(s, str):
        return ''
    t = s.strip()
    if not t:
        return ''
    if t.startswith('[Request interrupted by user') and t.endswith(']') and len(t) < 80:
        return ''
    m = ENV_TAG_RE.match(t)
    if m:
        tag = m.group(1)
        if tag in SKIP_USER_TAGS:
            return ''
        if tag == 'bash-input':
            bm = BASH_IN_RE.search(t)
            return ('! ' + bm.group(1).strip()) if bm else ''
        if tag in ('command-name', 'command-message'):
            return slash_cmd(t)
    cleaned = SYS_REMINDER_RE.sub('', t).strip()
    return cleaned

def extract_claude_line(obj):
    if not isinstance(obj, dict) or obj.get('isSidechain') or obj.get('isMeta') or obj.get('isCompactSummary'):
        return None
    typ = obj.get('type')
    if typ == 'user':
        if obj.get('promptSource') == 'system':
            return None
        orig = obj.get('origin')
        if isinstance(orig, dict) and (orig.get('kind') == 'peer' or orig.get('type') == 'peer'):
            return None
        msg = obj.get('message')
        if not isinstance(msg, dict):
            return None
        c = msg.get('content')
        if isinstance(c, str):
            tx = claude_user_text(c)
            return ('user', tx) if tx else None
        if isinstance(c, list):
            parts = []
            for b in c:
                if isinstance(b, dict) and b.get('type') == 'text' and isinstance(b.get('text'), str):
                    tx = claude_user_text(b['text'])
                    if tx:
                        parts.append(tx)
            if parts:
                return ('user', '\n'.join(parts))
        return None
    if typ == 'assistant':
        msg = obj.get('message')
        if not isinstance(msg, dict):
            return None
        c = msg.get('content')
        if isinstance(c, str):
            tx = c.strip()
            return ('assistant', tx) if tx else None
        if isinstance(c, list):
            parts = []
            for b in c:
                if isinstance(b, dict) and b.get('type') == 'text' and isinstance(b.get('text'), str):
                    tx = b['text'].strip()
                    if tx:
                        parts.append(tx)
            if parts:
                return ('assistant', '\n'.join(parts))
        return None
    if typ == 'attachment':
        att = obj.get('attachment')
        if isinstance(att, dict) and att.get('type') == 'queued_command' and not att.get('isMeta'):
            for k in ('prompt', 'command', 'text'):
                v = att.get(k)
                if isinstance(v, str):
                    tx = claude_user_text(v)
                    if tx:
                        return ('user', tx)
        return None
    if typ == 'system' and obj.get('subtype') == 'local_command':
        c = obj.get('content')
        if isinstance(c, str):
            tx = slash_cmd(c)
            if tx:
                return ('user', tx)
    return None

def extract_codex_line(obj):
    if not isinstance(obj, dict):
        return None
    typ = obj.get('type')
    p = obj.get('payload')
    if not isinstance(p, dict):
        return None
    if typ == 'event_msg':
        pt = p.get('type')
        if pt == 'item_completed':
            it = p.get('item')
            if isinstance(it, dict) and it.get('type') == 'UserMessage':
                tid = p.get('turn_id') or ''
                content = it.get('content')
                parts = []
                if isinstance(content, list):
                    for b in content:
                        if isinstance(b, dict) and b.get('type') in ('text', 'input_text') and isinstance(b.get('text'), str):
                            tx = b['text'].strip()
                            if not tx:
                                continue
                            if isinstance(tid, str) and tid.startswith('external-import-turn-'):
                                if tx.startswith(CLAUDE_CONTINUED):
                                    continue
                                tx = claude_user_text(tx)
                                if not tx:
                                    continue
                            parts.append(tx)
                if parts:
                    return ('user', '\n'.join(parts))
        elif pt == 'user_message':
            m = p.get('message')
            if isinstance(m, str) and m.strip():
                return ('user', m.strip())
        return None
    if typ == 'response_item':
        if p.get('type') == 'message' and p.get('role') == 'assistant':
            content = p.get('content')
            parts = []
            if isinstance(content, list):
                for b in content:
                    if isinstance(b, dict) and b.get('type') in ('output_text', 'text') and isinstance(b.get('text'), str):
                        tx = b['text'].strip()
                        if not tx or tx == CODEX_IMPORT_MARK:
                            continue
                        parts.append(tx)
            elif isinstance(content, str) and content.strip() and content.strip() != CODEX_IMPORT_MARK:
                parts.append(content.strip())
            if parts:
                return ('assistant', '\n'.join(parts))
    return None

def extract_agy_line(obj):
    if not isinstance(obj, dict):
        return None
    typ = obj.get('type')
    if typ == 'USER_INPUT':
        c = obj.get('content')
        if not isinstance(c, str):
            return None
        m = AGY_REQ_RE.search(c)
        tx = m.group(1).strip() if m else AGY_META_RE.sub('', c).strip()
        return ('user', tx) if tx else None
    if typ == 'PLANNER_RESPONSE':
        c = obj.get('content')
        if isinstance(c, str) and c.strip():
            return ('assistant', c.strip())
    return None

def dv_refs(s):
    if '<ref_' not in s:
        return s
    def repl(m):
        f = os.path.basename(m.group(1)) or m.group(1)
        return (f + ':' + m.group(2)) if m.group(2) else f
    return DV_REF_RE.sub(repl, s)

def extract_devin_msg(m):
    if not isinstance(m, dict):
        return None
    role = m.get('role')
    md = m.get('metadata') if isinstance(m.get('metadata'), dict) else {}
    if role == 'user':
        if md.get('is_user_input') is not True:
            return None
        c = m.get('content')
        if isinstance(c, str) and c.strip():
            return ('user', c.strip())
        return None
    if role == 'assistant':
        c = m.get('content')
        if isinstance(c, str) and c.strip():
            return ('assistant', dv_refs(c.strip()))
    return None

def build_token_byte_regexes(tokens):
    rxs = []
    for tok in tokens:
        parts = []
        for ch in tok:
            cp = ord(ch)
            if cp < 128:
                if ch == '"':
                    parts.append(b'(?:\\\\"|\\\\u0022|")')
                elif ch == '\\':
                    parts.append(b'(?:\\\\\\\\|\\\\u005c|\\\\)')
                elif ch == '/':
                    parts.append(b'(?:\\\\/|/)')
                elif ch in '<>&':
                    esc = ('\\\\u%04x' % cp).encode('ascii')
                    parts.append(b'(?:' + re.escape(ch.encode('ascii')) + b'|' + esc + b')')
                else:
                    parts.append(re.escape(ch.encode('ascii')))
            elif cp <= 0xFFFF:
                u8 = re.escape(ch.encode('utf-8'))
                esc = ('\\\\u%04x' % cp).encode('ascii')
                parts.append(b'(?:' + u8 + b'|' + esc + b')')
            else:
                u8 = re.escape(ch.encode('utf-8'))
                u16 = ch.encode('utf-16-be')
                hi = (u16[0] << 8) | u16[1]
                lo = (u16[2] << 8) | u16[3]
                esc = ('\\\\u%04x\\\\u%04x' % (hi, lo)).encode('ascii')
                parts.append(b'(?:' + u8 + b'|' + esc + b')')
        rxs.append(re.compile(b''.join(parts), re.IGNORECASE))
    return rxs

def match_tokens_text(text, tokens):
    if not tokens:
        return True
    low = text.lower()
    return all(tok in low for tok in tokens)

def make_snippet(text, tokens, max_len=200):
    s = CTRL_RE.sub(' ', text)
    s = ' '.join(s.split())
    low = s.lower()
    pos = -1
    for tok in tokens:
        i = low.find(tok)
        if i >= 0 and (pos < 0 or i < pos):
            pos = i
    if pos < 0:
        if len(s) <= max_len:
            return s
        return s[:max_len - 1] + '…'
    # Keep at most 10 leading chars before the first match so narrow viewports
    # (390px phone rows with single-line ellipsis) always display the match in full.
    max_lead = 10
    if pos <= max_lead and len(s) <= max_len:
        return s
    start = max(0, pos - max_lead)
    # Prefer starting on a word boundary when trimming ASCII words.
    if start > 0 and start < pos:
        sp = s.find(' ', start, pos)
        if sp > start and (pos - sp - 1) >= 2:
            start = sp + 1
    end = min(len(s), start + max_len)
    frag = s[start:end]
    if start > 0:
        frag = '…' + frag
    if end < len(s):
        frag = frag + '…'
    if len(frag) > max_len:
        frag = frag[:max_len - 1] + '…'
    return frag

EP_BYTES_RE = re.compile(rb'"entrypoint"\s*:\s*"([^"\\]{1,64})"')

def parse_claude_summary(path, read_cb=None, max_head_line=524288):
    cwd = ''
    custom_title = ''
    ai_title = ''
    summary_title = ''
    first = ''
    last_prompt = ''
    last_user = ''
    long_first = False
    entrypoints = set()
    def _read(f, n):
        data = f.read(n)
        if read_cb is not None and data:
            read_cb(len(data))
        return data
    try:
        sz = os.path.getsize(path)
        with open(path, 'rb') as f:
            head = _read(f, 32768)
            # If the first line exceeds 32 KiB, keep reading until newline (up to max_head_line)
            # so long first messages are parsed instead of silently hiding the conversation.
            if sz > len(head) and b'\n' not in head:
                while len(head) < max_head_line:
                    more = _read(f, 32768)
                    if not more:
                        break
                    head += more
                    if b'\n' in more:
                        break
                if b'\n' not in head:
                    long_first = True
                    # Advance past the oversized first line (bounded) to see subsequent lines for cwd/title.
                    skipped = len(head)
                    while skipped < 2 * 1024 * 1024:
                        more = _read(f, 65536)
                        if not more:
                            break
                        skipped += len(more)
                        nl = more.find(b'\n')
                        if nl >= 0:
                            head = more[nl + 1:]
                            break
            tail = b''
            head_end = f.tell()
            tail_win = 65536
            if sz > head_end:
                t_off = max(head_end, sz - tail_win)
                f.seek(t_off)
                tail = _read(f, tail_win)
                nl = tail.find(b'\n')
                if nl >= 0 and t_off > head_end:
                    tail = tail[nl + 1:]
        def scan_lines(raw_bytes, is_tail):
            nonlocal cwd, custom_title, ai_title, summary_title, first, last_prompt, last_user
            text = raw_bytes.decode('utf-8', 'ignore')
            lines = text.splitlines()
            if not is_tail:
                lines = lines[:120]
            for line in lines:
                if not line or line[0] != '{':
                    continue
                try:
                    obj = json.loads(line)
                except Exception:
                    continue
                if not isinstance(obj, dict):
                    continue
                ep = obj.get('entrypoint')
                if isinstance(ep, str) and ep:
                    entrypoints.add(ep)
                if not cwd and not obj.get('isSidechain') and isinstance(obj.get('cwd'), str) and obj['cwd']:
                    cwd = norm_dir(obj['cwd'])
                typ = obj.get('type')
                if typ == 'custom-title' and isinstance(obj.get('customTitle'), str):
                    ct = clean(obj['customTitle'], 120)
                    if ct:
                        custom_title = ct
                elif typ == 'ai-title' and isinstance(obj.get('aiTitle'), str):
                    at = clean(obj['aiTitle'], 120)
                    if at:
                        ai_title = at
                elif typ == 'summary' and isinstance(obj.get('summary'), str):
                    st_t = clean(obj['summary'], 120)
                    if st_t:
                        summary_title = st_t
                elif typ == 'last-prompt' and isinstance(obj.get('lastPrompt'), str):
                    lp = clean(claude_user_text(obj['lastPrompt']), 200)
                    if lp:
                        last_prompt = lp
                elif typ in ('user', 'attachment', 'system'):
                    ext = extract_claude_line(obj)
                    if ext and ext[0] == 'user':
                        ut = clean(ext[1], 200)
                        if ut:
                            if not is_tail and not first:
                                first = ut
                            last_user = ut
        scan_lines(head, False)
        if tail:
            scan_lines(tail, True)
        # Fallback: if cwd or first was still beyond head, read one extra chunk after head_end.
        if (not cwd or not first) and sz > head_end:
            with open(path, 'rb') as f:
                f.seek(head_end)
                mid = _read(f, 32768)
            nl = mid.find(b'\n')
            if nl >= 0 and head_end > 0:
                mid = mid[nl + 1:]
            scan_lines(mid, False)
        # Unified "prefer showing over hiding" auto classification:
        # If sdk-cli was seen and no human entrypoint appeared in head/tail yet,
        # inspect up to 512 KiB of the remaining file bytes for any non-sdk-cli entrypoint
        # (e.g. a human resuming an sdk-cli conversation mid-file).
        if ('sdk-cli' in entrypoints) and not any(e != 'sdk-cli' for e in entrypoints):
            # Check raw head+tail bytes first (handles truncated lines with entrypoint).
            for raw_b in (head, tail):
                for m in EP_BYTES_RE.finditer(raw_b):
                    ev = m.group(1).decode('ascii', 'ignore')
                    if ev and ev != 'sdk-cli':
                        entrypoints.add(ev)
            if not any(e != 'sdk-cli' for e in entrypoints) and sz > len(head) + len(tail):
                scan_start = head_end
                scan_end = max(head_end, sz - tail_win)
                if scan_end > scan_start:
                    mid_budget = 524288
                    with open(path, 'rb') as f:
                        if scan_end - scan_start <= mid_budget:
                            f.seek(scan_start)
                            probe = _read(f, scan_end - scan_start)
                        else:
                            # Sample up to 256 KiB from start of middle and 256 KiB before tail.
                            f.seek(scan_start)
                            p1 = _read(f, 262144)
                            f.seek(max(scan_start + 262144, scan_end - 262144))
                            p2 = _read(f, 262144)
                            probe = p1 + b'\n' + p2
                    for m in EP_BYTES_RE.finditer(probe):
                        ev = m.group(1).decode('ascii', 'ignore')
                        if ev and ev != 'sdk-cli':
                            entrypoints.add(ev)
                            break
    except OSError:
        return None
    title = custom_title or ai_title or summary_title or first
    last = last_prompt or last_user
    if not title and not first and long_first:
        title = '(first message too long)'
    is_auto = ('sdk-cli' in entrypoints) and not any(e != 'sdk-cli' for e in entrypoints)
    return (cwd, title, first, last, is_auto, long_first)

def opencode_revert_info(con, sid, is_v2):
    rev_id = ''
    rev_part = False
    rev_seq = 0
    try:
        tbl = 'session_v2' if is_v2 else 'session'
        r = con.execute('SELECT revert FROM ' + tbl + ' WHERE id = ?', (sid,)).fetchone()
        if r and r[0]:
            rv = json.loads(r[0]) if isinstance(r[0], str) else None
            if isinstance(rv, dict) and isinstance(rv.get('messageID'), str) and rv['messageID']:
                rev_id = rv['messageID']
                rev_part = bool(rv.get('partID'))
                if is_v2:
                    o = con.execute('SELECT seq FROM session_message WHERE id = ? AND session_id = ?', (rev_id, sid)).fetchone()
                    if o and isinstance(o[0], int) and not isinstance(o[0], bool) and o[0] > 0:
                        rev_seq = o[0]
    except Exception:
        pass
    return (rev_id, rev_part, rev_seq)

def opencode_is_reverted(mid, seq, rev_info):
    rev_id, rev_part, rev_seq = rev_info
    if not rev_id:
        return False
    if rev_seq > 0 and isinstance(seq, int) and seq > 0:
        return seq > rev_seq or (mid == rev_id and not rev_part)
    return mid > rev_id or (mid == rev_id and not rev_part)

# Matches internal/convo/codex.go backtrack(): task_started opens a turn; the first
# entry emitted after task_started (or standalone user message) starts a turn;
# event_msg/thread_rolled_back with num_turns=N marks the last N turns gone.
def codex_apply_rollbacks(raw_lines):
    # raw_lines: list of (off, obj)
    # Returns set of rolled-back offsets (and filtered list of (off, role, text)).
    entries = []  # list of [off, role, text, gone]
    turns = []    # indices into entries where each turn started
    turn_open = False
    for off, obj in raw_lines:
        if not isinstance(obj, dict):
            continue
        typ = obj.get('type')
        p = obj.get('payload')
        if typ == 'event_msg' and isinstance(p, dict):
            pt = p.get('type')
            if pt == 'task_started':
                turn_open = True
                continue
            if pt == 'thread_rolled_back':
                n = p.get('num_turns')
                if isinstance(n, int) and not isinstance(n, bool) and n > 0:
                    if n <= len(turns):
                        cut = turns[len(turns) - n]
                        turns = turns[:len(turns) - n]
                        for k in range(cut, len(entries)):
                            entries[k][3] = True
                    else:
                        turns = []
                        for k in range(len(entries)):
                            entries[k][3] = True
                continue
        ext = extract_codex_line(obj)
        if ext is None:
            continue
        idx = len(entries)
        entries.append([off, ext[0], ext[1], False])
        if turn_open:
            turn_open = False
            turns.append(idx)
        elif ext[0] == 'user' and not turns:
            turns.append(idx)
    kept = []
    rolled_offs = set()
    for off, role, text, gone in entries:
        if gone:
            rolled_offs.add(off)
        else:
            kept.append((off, role, text))
    return kept, rolled_offs

# Matches internal/convo/claude_tree.go: tracks parentUuid/logicalParentUuid tree
# cuts made by non-isMeta user rewinds plus retractedMessageUuids.
def claude_dead_uuids(objs):
    at = {}
    up = []
    ids = []
    dead = set()
    again = {}
    for obj in objs:
        if not isinstance(obj, dict):
            continue
        retracted = obj.get('retractedMessageUuids')
        if isinstance(retracted, list):
            for ru in retracted:
                if isinstance(ru, str) and ru:
                    dead.add(ru)
        uid = obj.get('uuid')
        if not isinstance(uid, str) or not uid:
            continue
        parent = obj.get('parentUuid')
        if not isinstance(parent, str) or not parent:
            lp = obj.get('logicalParentUuid')
            parent = lp if isinstance(lp, str) else ''
        cur_ord = at.get(uid)
        if cur_ord is None:
            cur_ord = len(ids)
            at[uid] = cur_ord
            ids.append(uid)
            up.append(parent)
        if parent and parent in dead:
            dead.add(uid)
            continue
        # Non-isMeta user message hanging on an earlier row cuts rows already written below that row.
        if obj.get('type') == 'user' and not obj.get('isMeta') and not obj.get('isSidechain'):
            p_ord = -1
            if parent:
                p_ord = at.get(parent, -2)
            elif 'parentUuid' in obj and obj.get('parentUuid') is None:
                p_ord = -1
            else:
                p_ord = -2
            if p_ord >= -1:
                key = parent if p_ord >= 0 else ''
                lo = again.get(key, p_ord)
                if cur_ord > lo + 1:
                    branch = set()
                    if p_ord >= 0:
                        branch.add(parent)
                    for i in range(lo + 1, cur_ord):
                        u_i = ids[i]
                        p_i = up[i]
                        if (p_ord < 0 and not p_i) or (p_i and p_i in branch):
                            branch.add(u_i)
                            dead.add(u_i)
                    again[key] = cur_ord
    return dead

def devin_chain_nodes(con, sid):
    r = con.execute('SELECT main_chain_id FROM sessions WHERE id = ?', (sid,)).fetchone()
    if not r or r[0] is None:
        return []
    tip = r[0]
    nodes = {}
    for n, p, md in con.execute('SELECT node_id, parent_node_id, metadata FROM message_nodes WHERE session_id = ?', (sid,)):
        sf = None
        if isinstance(md, str) and 'summarized_from' in md:
            try:
                v = json.loads(md).get('summarized_from')
                if isinstance(v, int) and not isinstance(v, bool):
                    sf = v
            except Exception:
                pass
        nodes[n] = (p, sf)
    chain, seen, n = [], set(), tip
    while n is not None and n in nodes and n not in seen and len(chain) < 500000:
        seen.add(n)
        chain.append(n)
        p, sf = nodes[n]
        n = sf if (sf is not None and sf in nodes and sf not in seen) else p
    chain.reverse()
    return chain
`
