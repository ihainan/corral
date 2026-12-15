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

def parse_iso_ms(s):
    if not s:
        return 0
    s = str(s).strip()
    if s.isdigit():
        iv = int(s)
        return iv * 1000 if iv < 1e12 else iv
    if '.' in s:
        head, tail = s.split('.', 1)
        tz = ''
        for sep in ('+', '-', 'Z'):
            idx = tail.find(sep)
            if idx >= 0:
                tz = tail[idx:]
                tail = tail[:idx]
                break
        s = head + '.' + tail[:6] + tz
    s = s.replace('Z', '+00:00')
    try:
        return int(datetime.datetime.fromisoformat(s).timestamp() * 1000)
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
    if len(s) <= max_len:
        return s
    low = s.lower()
    pos = -1
    for tok in tokens:
        i = low.find(tok)
        if i >= 0 and (pos < 0 or i < pos):
            pos = i
    if pos < 0:
        return s[:max_len - 1] + '…'
    lead = min(pos, max_len // 3)
    start = max(0, pos - lead)
    end = start + max_len
    if end > len(s):
        end = len(s)
        start = max(0, end - max_len)
    frag = s[start:end]
    if start > 0:
        frag = '…' + frag[1:] if len(frag) >= max_len else '…' + frag
    if end < len(s):
        frag = frag[:-1] + '…' if len(frag) >= max_len else frag + '…'
    return frag[:max_len]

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
