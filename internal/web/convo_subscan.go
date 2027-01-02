package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/term"
)

// What a Claude Code session's subagents are doing, for the list of what it
// set going. Its log tells only of those it sent off itself; those they sent
// off in turn are told of in theirs. So each one's log is looked at from the
// end, on the host: whether it has ended, and (with detail: only while the
// list is opened) what it does now and how much it has in hand. Read when
// asked, at most every subScanFresh; nothing of it is kept but that answer.

const (
	subScanMax     = 120      // logs looked at, the newest first
	agySubScanMax  = 32       // latest dispatched agy subagents scanned per request
	subScanOutMax  = 6 << 20  // what a scan may print
	subScanRowsMax = 64 << 10 // of one log's last rows (detail): more is left out
	// (Of how many (detail): so that the frames and all those fit subScanOutMax.)
	subScanDetailMax = 60
	// (A command may keep a subagent quiet for long, so this is long.)
	subScanGone = 2 * time.Hour
)

var subScanFresh = map[bool]time.Duration{false: 10 * time.Second, true: 3 * time.Second}

// subScanCommand prints, for each subagent's log in the session's folder
// (not through a link, as apiConversationSubagent's), the newest first, a
// frame: \001F <id>, \001M its meta file, \001T the time on its first row,
// \001E 1 if it has ended; and with detail, of one not ended, \001R its last
// rows. A row is one line, and control characters in a row are escaped, so
// \001 starts only these. One untouched for subScanGone is not looked at, nor
// any older: taken for gone (its session stopped under it).
// Ended: its last row of its own is its handback (Claude Code's call ending a
// subagent), or an answer where it has none: not an earlier one, a subagent
// being taken up again.
func subScanCommand(home string, detail bool) string {
	script := `d=$1/subagents; det=$2
[ -L "$1" ] || [ -L "$d" ] && exit 0
cd "$d" 2>/dev/null || exit 0
now=$(date +%s); soh=$(printf '\001'); told=0
ls -t 2>/dev/null | grep -E '^agent-[A-Za-z0-9_-]+\.jsonl$' | head -n ` + strconv.Itoa(subScanMax) + ` | while IFS= read -r f; do
  [ -f "$f" ] && [ ! -L "$f" ] || continue
  a=${f%.jsonl}; a=${a#agent-}
  mt=$(date -r "$f" +%s 2>/dev/null || echo 0)
  [ "$mt" -gt 0 ] && [ $((now - mt)) -gt ` + strconv.Itoa(int(subScanGone/time.Second)) + ` ] && break
  printf '\001F %s\n' "$a"
  if [ -f "agent-$a.meta.json" ] && [ ! -L "agent-$a.meta.json" ]; then printf '\001M %s\n' "$(head -c 2048 "agent-$a.meta.json" | tr -d '\n\001')"; fi
  printf '\001T %s\n' "$(head -n 1 "$f" | grep -o '"timestamp":"[^"]*"' | head -n 1)"
  e=0
  tail -c 262144 "$f" | grep '"type":"assistant"' | tail -n 1 | grep -qE '"name":"SubagentHandback"|"stop_reason":"end_turn"' && e=1
  printf '\001E %s\n' "$e"
  if [ "$det" = 1 ] && [ "$e" = 0 ] && [ "$told" -lt ` + strconv.Itoa(subScanDetailMax) + ` ]; then
    told=$((told + 1))
    tail -c 262144 "$f" | tail -n +2 | grep -E '"type":"(assistant|user)"' | tail -n 4 | tail -c ` + strconv.Itoa(subScanRowsMax) + ` | sed "s/^/${soh}R /"
  fi
done`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(home) + " " + sshx.QuoteShell(map[bool]string{false: "0", true: "1"}[detail])
}

// subScanAgent is one subagent as a scan found it.
type subScanAgent struct {
	ID        string      `json:"id"`
	What      string      `json:"what,omitempty"`   // what it was sent for
	Depth     int         `json:"depth,omitempty"`  // 1: the session's own; 2 and on: sent off by a subagent
	Time      string      `json:"ts,omitempty"`     // when it began
	Model     string      `json:"model,omitempty"`  // (detail) model answering this subagent, when reported
	Tool      *convo.Tool `json:"tool,omitempty"`   // (detail) what it does, or did last
	Tokens    int64       `json:"tokens,omitempty"` // (detail) what its last request carried
	rows      []byte
	ended     bool
	endedUnix int64
}

// parseSubScan reads what subScanCommand printed.
func parseSubScan(out []byte) []subScanAgent {
	var list []subScanAgent
	var cur *subScanAgent
	for _, l := range strings.Split(string(out), "\n") {
		if len(l) < 3 || l[0] != 1 || l[2] != ' ' {
			continue
		}
		v := l[3:]
		switch l[1] {
		case 'F':
			cur = nil
			if convo.SubagentID(v) {
				list = append(list, subScanAgent{ID: v, Depth: 1})
				cur = &list[len(list)-1]
			}
		case 'M':
			if cur != nil {
				var m struct {
					Description string `json:"description"`
					SpawnDepth  int    `json:"spawnDepth"`
				}
				if json.Unmarshal([]byte(v), &m) == nil {
					cur.What = strings.ToValidUTF8(clipStr(m.Description, 200), "")
					if m.SpawnDepth > 0 {
						cur.Depth = m.SpawnDepth
					}
				}
			}
		case 'T':
			if cur != nil {
				cur.Time = clipStr(strings.TrimSuffix(strings.TrimPrefix(v, `"timestamp":"`), `"`), 64)
			}
		case 'E':
			if cur != nil {
				cur.ended = v == "1"
			}
		case 'R':
			if cur != nil {
				cur.rows = append(append(cur.rows, v...), '\n')
			}
		}
	}
	going := list[:0]
	for _, a := range list {
		if a.ended {
			continue
		}
		if len(a.rows) > 0 {
			a.Tool, a.Tokens = subScanNow(a.rows)
			a.rows = nil
		}
		going = append(going, a)
	}
	return going
}

// subScanNow: from a subagent's last rows, the call it made last (as the
// conversation shows a call: only what says what it is) and what its last
// request carried, as Claude Code counts one: all it read and wrote.
func subScanNow(rows []byte) (*convo.Tool, int64) {
	var tokens int64
	for _, l := range strings.Split(string(rows), "\n") {
		var r struct {
			Type    string `json:"type"`
			Message struct {
				Usage struct {
					In     int64 `json:"input_tokens"`
					Cached int64 `json:"cache_read_input_tokens"`
					Made   int64 `json:"cache_creation_input_tokens"`
					Out    int64 `json:"output_tokens"`
				} `json:"usage"`
			} `json:"message"`
		}
		if json.Unmarshal([]byte(l), &r) == nil && r.Type == "assistant" {
			if n := r.Message.Usage.In + r.Message.Usage.Cached + r.Message.Usage.Made + r.Message.Usage.Out; n > 0 {
				tokens = n
			}
		}
	}
	p := convo.NewClaudeSub()
	p.Feed(rows)
	entries := p.Since(-1)
	for i := len(entries) - 1; i >= 0; i-- {
		parts := entries[i].Parts
		for j := len(parts) - 1; j >= 0; j-- {
			if t := parts[j].Tool; t != nil {
				return &convo.Tool{Name: t.Name, Title: t.Title, Detail: strings.ToValidUTF8(clipStr(t.Detail, 300), ""), Done: t.Done}, tokens
			}
		}
	}
	return nil, tokens
}

// agySubScanCommand inspects an Antigravity parent session's transcript and
// known dispatched subagents on the host, strictly validating every UUID and
// rejecting any symlink component under <base>/brain/. It emits the same \001
// frame protocol as subScanCommand (\001F, \001M, \001T, \001E, and with detail
// \001R tail JSONL rows for active children).
func agySubScanCommand(root string, knownSpecs []string, detail bool) string {
	script := `import errno, json, os, re, stat, sys, time
from datetime import datetime

root = sys.argv[1]
det = sys.argv[2] == '1'
known_args = sys.argv[3:]
uuid_re = re.compile(r'^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$')
sub_id_re = re.compile(r'(?:conversation[_\s]?id\s*[:=]\s*"?|["\s(])([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})(?:$|[^0-9a-f/_-])', re.I)
msg_sender_re = re.compile(r'^\[Message\]\s+[^\n]*?\bsender=([^\s]+)', re.M)
bg_start_re = re.compile(r'^Tool is running as a background task with task id:\s*(\S+)', re.M)
bg_desc_re = re.compile(r'^Task Description:[ \t]*([^\r\n]+)', re.M)
dur_token_re = re.compile(r'(\d+)\s*(h(?:ours?|rs?)?|m(?:in(?:ute)?s?)?|s(?:ec(?:ond)?s?)?)', re.I)
bg_done_re = re.compile(r'Task (?:id )?"([^"]+)" (?:finished with result:|cancelled|canceled|killed|stopped|terminated|failed|timed out)', re.I)
bg_done_prefix_re = re.compile(r'^Task (?:id )?"([^"]+)"\s+[^\n]+', re.I)
bg_cancel_re = re.compile(r'Task (?:id )?"([^"]+)" (?:cancelled|canceled|killed|stopped|terminated)', re.I)
task_not_running_re = re.compile(r'Task (?:id )?"([^"]+)" is not running', re.I)
global_stop_re = re.compile(r'^\[Notice\]\s+All your (subagents and )?background tasks have been stopped\b', re.I)
timer_expired_re = re.compile(r'^Scheduled timer of\b[^\n]*\bhas expired\.?', re.I)
cron_triggered_re = re.compile(r'^Cron schedule triggered \(iteration (\d+)\)\.?', re.I)
cron_done_re = re.compile(r'^Cron schedule (?:completed|cancelled|canceled) after\b', re.I)
invalid_tool_re = re.compile(r'(?:Incorrect argument format for tool|Invalid arguments? for tool|Failed to parse arguments? for tool|Error (?:executing|calling) tool)\s+["\']?([A-Za-z0-9_.-]+)["\']?', re.I)
gone_sec = ` + strconv.Itoa(int(subScanGone/time.Second)) + `
max_subs = ` + strconv.Itoa(agySubScanMax) + `
rows_cap = ` + strconv.Itoa(subScanRowsMax) + `
detail_max = ` + strconv.Itoa(subScanDetailMax) + `

def lstat_kind(p):
    try:
        st = os.lstat(p)
        m = st.st_mode
        if stat.S_ISLNK(m):
            return 'lnk', None
        if stat.S_ISDIR(m):
            return 'dir', st
        if stat.S_ISREG(m):
            return 'reg', st
        return 'other', None
    except OSError as e:
        if e.errno in (errno.ENOENT, errno.ENOTDIR):
            return 'miss', None
        return 'err', None

def lstat_dir(p):
    return lstat_kind(p)[0] == 'dir'

bi = root.rfind('/brain/')
if bi < 0:
    sys.exit(0)
brain = root[:bi] + '/brain'
if not lstat_dir(brain):
    sys.exit(0)

rest = root[bi + 7:]
parent_sid = rest.split('/', 1)[0].lower()
if not uuid_re.match(parent_sid):
    sys.exit(0)

def safe_log(sid):
    sdir = os.path.join(brain, sid)
    sysd = os.path.join(sdir, '.system_generated')
    logd = os.path.join(sysd, 'logs')
    for d in (sdir, sysd, logd):
        k, _ = lstat_kind(d)
        if k == 'lnk' or k == 'other':
            return None, None, 'lnk'
        if k == 'err':
            return None, None, 'err'
        if k != 'dir':
            return None, None, 'miss'
    saw_err = False
    for name in ('transcript_full.jsonl', 'transcript.jsonl'):
        lf = os.path.join(logd, name)
        k, st = lstat_kind(lf)
        if k == 'lnk' or k == 'other':
            return None, None, 'lnk'
        if k == 'reg':
            return lf, st, 'ok'
        if k == 'err':
            saw_err = True
    return None, None, ('err' if saw_err else 'miss')

def unquote_arg(v):
    if not isinstance(v, str):
        return ''
    if len(v) >= 2 and v[0] == '"' and v[-1] == '"':
        try:
            u = json.loads(v)
            if isinstance(u, str):
                return u
        except Exception:
            pass
    return v

def arg_str(args, *keys):
    if not isinstance(args, dict):
        return ''
    for k in keys:
        u = unquote_arg(args.get(k))
        if u:
            return u
    return ''

def arg_list(args, *keys):
    if not isinstance(args, dict):
        return []
    for k in keys:
        v = args.get(k)
        if isinstance(v, list):
            return [unquote_arg(x).strip().lower() for x in v if isinstance(x, str)]
        if isinstance(v, str) and v.strip():
            s = v.strip()
            for cand in (s, unquote_arg(s).strip()):
                try:
                    arr = json.loads(cand)
                    if isinstance(arr, list):
                        return [unquote_arg(x).strip().lower() for x in arr if isinstance(x, str)]
                except Exception:
                    pass
    return []

def generic_failed(r, content):
    st_u = (r.get('status') or '').strip().upper()
    if st_u in ('ERROR', 'REJECTED', 'DENIED'):
        return True
    if (r.get('error') or '').strip():
        return True
    if st_u != 'DONE':
        low = (content or '').lower()
        if 'permission denied' in low or 'rejected by' in low or 'denied by' in low:
            return True
    return False

def error_named_tool(r, content):
    st_u = (r.get('status') or '').strip().upper()
    err_s = (r.get('error') or '').strip()
    if st_u != 'ERROR' and not err_s:
        return ''
    for s in (err_s, content or ''):
        m = invalid_tool_re.search(s)
        if m and m.group(1):
            return m.group(1)
    return ''

def pop_pending_item(pending, r, content, name_fn):
    if not pending:
        return None
    if len(pending) > 1:
        named = error_named_tool(r, content)
        if named and name_fn(pending[0]) != named:
            for i in range(1, len(pending)):
                if name_fn(pending[i]) == named:
                    return pending.pop(i)
    return pending.pop(0)

def arg_bool(args, *keys):
    if not isinstance(args, dict):
        return False
    for k in keys:
        v = args.get(k)
        if isinstance(v, bool):
            return v
        if isinstance(v, str):
            u = unquote_arg(v).strip().lower()
            if u == 'true':
                return True
            if u == 'false':
                return False
    return False

def arg_int(args, *keys):
    if not isinstance(args, dict):
        return 0
    for k in keys:
        v = args.get(k)
        if isinstance(v, bool):
            continue
        if isinstance(v, (int, float)) and v > 0:
            return int(v)
        if isinstance(v, str):
            u = unquote_arg(v).strip()
            try:
                n = int(float(u))
                if n > 0:
                    return n
            except Exception:
                pass
    return 0

def sender_matches(a, b):
    la, lb = (a or '').strip().lower(), (b or '').strip().lower()
    if not la or not lb:
        return False
    if la == lb:
        return True
    if '/' not in la and lb.endswith('/' + la):
        return True
    if '/' not in lb and la.endswith('/' + lb):
        return True
    return False

def parse_ts_sec(s, fallback):
    if isinstance(s, str) and s:
        try:
            return int(datetime.fromisoformat(s.replace('Z', '+00:00')).timestamp())
        except Exception:
            pass
    return int(fallback)

def parse_sched_desc(desc):
    s = (desc or '').strip()
    if not s:
        return False, False, 0
    low = s.lower()
    if low.startswith('cron:'):
        return True, True, 0
    if low.startswith('timer:'):
        rest = s[6:].strip()
        ci = rest.find(',')
        if ci >= 0:
            rest = rest[:ci]
        pi = rest.lower().find('prompt:')
        if pi >= 0:
            rest = rest[:pi]
        total = 0
        for m in dur_token_re.finditer(rest):
            n = int(m.group(1))
            u = m.group(2)[:1].lower()
            if u == 'h':
                total += n * 3600
            elif u == 'm':
                total += n * 60
            elif u == 's':
                total += n
        if total > 0:
            return True, False, total
        return False, False, 0
    return False, False, 0

def is_bg_still_running(body):
    return (body or '').strip().lower().startswith('background command is still running after ')

def find_standalone_open_tag(raw, tag):
    off = 0
    tlen = len(tag)
    while True:
        pos = raw.find(tag, off)
        if pos < 0:
            return -1
        line_start = raw.rfind('\n', 0, pos) + 1
        if not raw[line_start:pos].strip(' \t\r'):
            return pos
        off = pos + tlen

def extract_sys_msg(raw):
    if not isinstance(raw, str):
        return ''
    open_tag = '<SYSTEM_MESSAGE>'
    close_tag = '</SYSTEM_MESSAGE>'
    start = find_standalone_open_tag(raw, open_tag)
    if start >= 0:
        open_end = start + len(open_tag)
        end = raw.rfind(close_tag, open_end)
        if end >= 0:
            return raw[open_end:end].strip()
        return raw[open_end:].strip()
    end = raw.rfind(close_tag)
    if end >= 0:
        start = raw.find(open_tag, 0, end)
        if start >= 0:
            return raw[start + len(open_tag):end].strip()
    return ''

def parse_sys_envelope(inner):
    if not inner:
        return '', '', False
    m = msg_sender_re.search(inner)
    if not m:
        return '', '', False
    sender = m.group(1).strip()
    start = m.start()
    nl = inner.find('\n', start)
    hdr = inner[start:nl] if nl >= 0 else inner[start:]
    ci = hdr.find('content=')
    body = inner[start + ci + 8:].strip() if ci >= 0 else ''
    return sender, body, True

def match_global_stop(r, content):
    sys_inner = extract_sys_msg(content)
    sender, body, has_env = parse_sys_envelope(sys_inner)
    if has_env:
        if sender.lower() != 'system':
            return None
        return global_stop_re.match(body.strip())
    if (r.get('source') or '').strip().upper() == 'SYSTEM':
        src = sys_inner.strip()
        if not src and r.get('type') == 'SYSTEM_MESSAGE' and '<SYSTEM_MESSAGE>' not in (content or ''):
            src = (content or '').strip()
        return global_stop_re.match(src)
    return None

def read_tail_lines(path, limit):
    try:
        sz = os.path.getsize(path)
        truncated = sz > limit
        with open(path, 'rb') as f:
            if truncated:
                f.seek(sz - limit)
                f.readline()
            return f.read().splitlines(), truncated
    except OSError:
        return [], False

def read_initial_sys_sender(log_path):
    if not log_path:
        return ''
    try:
        with open(log_path, 'rb') as f:
            seen = 0
            rem = 65536
            while seen < 3 and rem > 0:
                line = f.readline(rem)
                if not line:
                    break
                rem -= len(line)
                if not line.strip():
                    continue
                seen += 1
                try:
                    r = json.loads(line)
                except Exception:
                    if not line.endswith(b'\n'):
                        txt = line.decode('utf-8', 'replace')
                        ci = txt.find('"content":')
                        frag = txt[ci + 10:] if ci >= 0 else txt
                        unesc = frag.replace('\\r\\n', '\n').replace('\\n', '\n')
                        u_pos = unesc.find('<USER_REQUEST>')
                        s_pos = unesc.find('<SYSTEM_MESSAGE>')
                        if u_pos >= 0 and (s_pos < 0 or u_pos < s_pos):
                            return ''
                        if s_pos >= 0 or '"SYSTEM_MESSAGE"' in txt[:ci if ci >= 0 else len(txt)]:
                            inner = extract_sys_msg(unesc) or unesc
                            sender, _, has_env = parse_sys_envelope(inner)
                            if has_env and '/' not in sender:
                                tok = sender.strip().lower()
                                if uuid_re.match(tok):
                                    return tok
                    return ''
                if not isinstance(r, dict):
                    continue
                rt = r.get('type') or ''
                content = r.get('content') or ''
                if rt == 'USER_INPUT':
                    u_pos = find_standalone_open_tag(content, '<USER_REQUEST>')
                    s_pos = find_standalone_open_tag(content, '<SYSTEM_MESSAGE>')
                    if u_pos >= 0 and (s_pos < 0 or u_pos < s_pos):
                        return ''
                    if '<SYSTEM_MESSAGE>' in content:
                        inner = extract_sys_msg(content)
                        sender, _, has_env = parse_sys_envelope(inner)
                        if has_env and '/' not in sender:
                            tok = sender.strip().lower()
                            if uuid_re.match(tok):
                                return tok
                    return ''
                if rt == 'SYSTEM_MESSAGE':
                    if not content.strip():
                        continue
                    inner = extract_sys_msg(content) or content
                    sender, _, has_env = parse_sys_envelope(inner)
                    if has_env and '/' not in sender:
                        tok = sender.strip().lower()
                        if uuid_re.match(tok):
                            return tok
                    return ''
                if rt in ('PLANNER_RESPONSE', 'GENERIC', 'ERROR_MESSAGE'):
                    return ''
    except OSError:
        return ''
    return ''

def first_created_at(path):
    try:
        with open(path, 'rb') as f:
            for _ in range(5):
                line = f.readline(65536)
                if not line:
                    break
                try:
                    r = json.loads(line)
                    ts = r.get('created_at') or ''
                    if isinstance(ts, str) and ts:
                        return ts.replace('\r', '').replace('\n', '').replace('\x01', '')[:64]
                except Exception:
                    continue
    except OSError:
        pass
    return ''

now = time.time()
now_sec = int(now)
roles = {}
cand_order = {}
from_invoke = set()
ended_in_parent = set()
saw_kill_all = False

known_args_set = set()
for ka in known_args:
    ksid, _, _ = ka.strip().partition(':')
    ksid = ksid.lower()
    if uuid_re.match(ksid) and ksid != parent_sid:
        known_args_set.add(ksid)

own_parent_sid = ''
plog, _, pstate = safe_log(parent_sid)
if pstate == 'ok' and plog is not None:
    own_parent_sid = read_initial_sys_sender(plog)
    recip_parent_cache = {}
    pending = []
    plines, _ = read_tail_lines(plog, 524288)
    for raw in plines:
        if not raw.strip():
            continue
        try:
            r = json.loads(raw)
        except Exception:
            continue
        rt = r.get('type') or ''
        content = r.get('content') or ''
        if rt == 'USER_INPUT':
            if '<USER_REQUEST>' not in content and '<SYSTEM_MESSAGE>' in content:
                sys_inner = extract_sys_msg(content)
                sender, _, has_env = parse_sys_envelope(sys_inner)
                if has_env and '/' not in sender:
                    tok = sender.lower()
                    if uuid_re.match(tok):
                        if tok != own_parent_sid:
                            cand_order.pop(tok, None)
                            ended_in_parent.add(tok)
                        continue
                gm = match_global_stop(r, content)
                if gm and gm.group(1):
                    saw_kill_all = True
                    for aid in list(cand_order.keys()):
                        ended_in_parent.add(aid)
                    cand_order.clear()
                continue
            pending = []
        elif rt == 'PLANNER_RESPONSE':
            tcs = r.get('tool_calls') or []
            pending = list(tcs) if tcs else []
        elif rt == 'GENERIC':
            tc = pop_pending_item(pending, r, content, lambda x: (x.get('name') or '') if isinstance(x, dict) else '')
            if not tc:
                continue
            if generic_failed(r, content):
                continue
            tname = tc.get('name') or ''
            args = tc.get('args') if isinstance(tc.get('args'), dict) else {}
            if tname == 'invoke_subagent':
                m = sub_id_re.search(content)
                if m:
                    sid = m.group(1).lower()
                    if uuid_re.match(sid) and sid != parent_sid:
                        role = arg_str(args, 'Role', 'role', 'TypeName', 'type_name', 'description', 'Description')
                        if role:
                            roles[sid] = role
                        from_invoke.add(sid)
                        cand_order.pop(sid, None)
                        cand_order[sid] = parse_ts_sec(r.get('created_at'), now)
                        ended_in_parent.discard(sid)
            elif tname == 'send_message':
                recip = arg_str(args, 'Recipient', 'to').strip().lower()
                if not uuid_re.match(recip) or recip == parent_sid or (own_parent_sid and recip == own_parent_sid):
                    continue
                if recip not in from_invoke and recip not in known_args_set:
                    if recip not in recip_parent_cache:
                        rlf, _, rstate = safe_log(recip)
                        recip_parent_cache[recip] = read_initial_sys_sender(rlf) if (rstate == 'ok' and rlf is not None) else ''
                    if recip_parent_cache[recip] != parent_sid:
                        continue
                cand_order.pop(recip, None)
                cand_order[recip] = parse_ts_sec(r.get('created_at'), now)
                ended_in_parent.discard(recip)
            elif tname == 'manage_subagents':
                act = arg_str(args, 'Action', 'action').strip().lower()
                if act == 'kill':
                    kids = arg_list(args, 'ConversationIds', 'conversation_ids')
                    single = arg_str(args, 'ConversationId', 'conversation_id').strip().lower()
                    if single:
                        kids.append(single)
                    for kid in kids:
                        if uuid_re.match(kid):
                            cand_order.pop(kid, None)
                            ended_in_parent.add(kid)
                elif act == 'kill_all':
                    saw_kill_all = True
                    for aid in list(cand_order.keys()):
                        ended_in_parent.add(aid)
                    cand_order.clear()
        elif rt == 'SYSTEM_MESSAGE':
            sys_inner = extract_sys_msg(content)
            sender, _, has_env = parse_sys_envelope(sys_inner)
            if has_env and '/' not in sender:
                tok = sender.lower()
                if uuid_re.match(tok):
                    if tok != own_parent_sid:
                        cand_order.pop(tok, None)
                        ended_in_parent.add(tok)
                    continue
            gm = match_global_stop(r, content)
            if gm and gm.group(1):
                saw_kill_all = True
                for aid in list(cand_order.keys()):
                    ended_in_parent.add(aid)
                cand_order.clear()

known_meta = {}
known_tail = []
for ka in known_args:
    sid, _, meta = ka.strip().partition(':')
    sid = sid.lower()
    if not uuid_re.match(sid) or sid == parent_sid:
        continue
    k_start = 0
    k_idle = False
    if meta == 'idle':
        k_idle = True
    elif meta.isdigit():
        k_start = int(meta)
    known_meta[sid] = (k_start, k_idle)
    if saw_kill_all and sid not in cand_order:
        ended_in_parent.add(sid)
    elif sid not in ended_in_parent and sid not in cand_order:
        known_tail.append(sid)

# Emit parent-confirmed terminations directly without filesystem access.
for sid in sorted(ended_in_parent):
    sys.stdout.write('\x01F %s\n\x01E 1\n\x01D %d\n' % (sid, now_sec))

# Inspect at most max_subs (32) most-recently-activated candidates before any child lstat/open.
active_cands = list(reversed(list(cand_order.keys())))
for sid in known_tail:
    if sid not in cand_order:
        active_cands.append(sid)
cands = active_cands[:max_subs]

told = 0
for sid in cands:
    clf, cst, state = safe_log(sid)
    if state in ('lnk', 'err'):
        continue
    if state == 'miss' or clf is None or cst is None:
        ts_sec = cand_order.get(sid, 0)
        k_start, k_idle = known_meta.get(sid, (0, False))
        missing_confirmed = False
        if sid in from_invoke and ts_sec > 0 and now - ts_sec > 30:
            missing_confirmed = True
        elif sid in known_meta and (k_idle or (k_start > 0 and now - k_start > 30)):
            missing_confirmed = True
        if missing_confirmed:
            sys.stdout.write('\x01F %s\n\x01E 1\n\x01D %d\n' % (sid, now_sec))
        continue
    age = now - cst.st_mtime
    if age > gone_sec:
        sys.stdout.write('\x01F %s\n\x01E 1\n\x01D %d\n' % (sid, now_sec))
        continue
    tail, truncated = read_tail_lines(clf, 262144)
    pend_tools = []
    bg_ids = set()
    sched_meta = {}
    cron_iters = {}
    last_row_ts = 0
    last_type = ''
    last_has_tc = False
    last_err = False
    kept = []

    def discard_bg(tid):
        if not tid:
            return
        for bid in list(bg_ids):
            if sender_matches(tid, bid):
                bg_ids.discard(bid)
        for sk in list(sched_meta.keys()):
            if sender_matches(tid, sk):
                sched_meta.pop(sk, None)
                cron_iters.pop(sk, None)

    def cancel_timers(sender_val):
        s_low = (sender_val or '').strip().lower()
        for sk, (is_cron, tcond, _max_it, _st_ts, _dur_s) in list(sched_meta.items()):
            if is_cron:
                continue
            cond = (tcond or '').strip().lower()
            if cond == 'any':
                if not s_low or not sender_matches(sk, s_low):
                    discard_bg(sk)
            elif cond and cond != 'never' and s_low and sender_matches(cond, s_low):
                discard_bg(sk)

    def handle_child_sys(row_obj, raw_content):
        if (row_obj.get('source') or '') == 'SYSTEM_SDK' and not (raw_content or '').strip():
            return
        sys_inner = extract_sys_msg(raw_content)
        sender, body, has_env = parse_sys_envelope(sys_inner)
        if not has_env and sys_inner:
            first_l = sys_inner.splitlines()[0].strip() if sys_inner.splitlines() else ''
            if first_l.startswith('Reminder:'):
                return
        if sys_inner:
            cancel_timers(sender)
        if match_global_stop(row_obj, raw_content):
            bg_ids.clear()
            sched_meta.clear()
            cron_iters.clear()
            return
        if has_env and body:
            if timer_expired_re.match(body):
                discard_bg(sender)
                return
            cm = cron_triggered_re.match(body)
            if cm:
                it = int(cm.group(1))
                for sk, (_ic, _tc, max_it, _st_ts, _dur_s) in list(sched_meta.items()):
                    if sender_matches(sk, sender):
                        if it > cron_iters.get(sk, 0):
                            cron_iters[sk] = it
                        if max_it > 0 and it >= max_it:
                            discard_bg(sk)
                return
            if cron_done_re.match(body):
                discard_bg(sender)
                return
            matched_sk = None
            for sk in list(sched_meta.keys()):
                if sender_matches(sk, sender):
                    matched_sk = sk
                    break
            if matched_sk is not None:
                if bg_done_prefix_re.match(body.strip()):
                    discard_bg(matched_sk)
                    return
                if is_bg_still_running(body):
                    return
                is_cron, _tc, max_it, _st_ts, _dur_s = sched_meta[matched_sk]
                if not is_cron:
                    discard_bg(matched_sk)
                    return
                it = cron_iters.get(matched_sk, 0) + 1
                cron_iters[matched_sk] = it
                if max_it > 0 and it >= max_it:
                    discard_bg(matched_sk)
                return
            if '/task-' in sender or any(sender_matches(sender, bid) for bid in bg_ids):
                pm = bg_done_prefix_re.match(body.strip())
                if pm:
                    discard_bg(pm.group(1).strip() or sender)
                return
        if not has_env:
            for did in bg_done_re.findall(raw_content):
                discard_bg(did)

    for raw in tail:
        if not raw.strip():
            continue
        try:
            r = json.loads(raw)
        except Exception:
            continue
        rt = r.get('type') or ''
        content = r.get('content') or ''
        row_ts = parse_ts_sec(r.get('created_at'), 0)
        if row_ts > last_row_ts:
            last_row_ts = row_ts
        if rt in ('USER_INPUT', 'PLANNER_RESPONSE', 'GENERIC', 'SYSTEM_MESSAGE', 'ERROR_MESSAGE'):
            kept.append(raw)
        if rt == 'USER_INPUT':
            if '<USER_REQUEST>' not in content and '<SYSTEM_MESSAGE>' in content:
                handle_child_sys(r, content)
                continue
            cancel_timers('')
            pend_tools = []
            last_type = rt
            last_err = False
        elif rt == 'PLANNER_RESPONSE':
            tcs = r.get('tool_calls') or []
            pend_tools = []
            for tc in tcs:
                tname = (tc.get('name') or '') if isinstance(tc, dict) else ''
                args = tc.get('args') if isinstance(tc, dict) and isinstance(tc.get('args'), dict) else {}
                mt_act = ''
                kill_tid = ''
                is_daemon = False
                is_cron = False
                tcond = ''
                max_it = 0
                dur_sec = 0
                if tname == 'manage_task':
                    mt_act = arg_str(args, 'Action', 'action').strip().lower()
                    if mt_act in ('kill', 'cancel', 'stop'):
                        kill_tid = arg_str(args, 'TaskId', 'task_id').strip()
                elif tname == 'run_command':
                    is_daemon = arg_bool(args, 'IsDaemon', 'is_daemon')
                elif tname == 'schedule':
                    is_daemon = arg_bool(args, 'IsDaemon', 'is_daemon')
                    is_cron = bool(arg_str(args, 'CronExpression', 'cron_expression').strip())
                    tcond = arg_str(args, 'TimerCondition', 'timer_condition').strip()
                    max_it = arg_int(args, 'MaxIterations', 'max_iterations')
                    if not is_cron:
                        dur_sec = arg_int(args, 'DurationSeconds', 'duration_seconds')
                pend_tools.append((tname, mt_act, kill_tid, is_daemon, is_cron, tcond, max_it, dur_sec))
            last_type = rt
            last_has_tc = bool(tcs)
            last_err = (r.get('status') == 'ERROR') or bool((r.get('error') or '').strip())
        elif rt == 'GENERIC':
            item = pop_pending_item(pend_tools, r, content, lambda x: x[0])
            tname, mt_act, kill_tid, is_daemon, is_cron, tcond, max_it, dur_sec = item if item else ('', '', '', False, False, '', 0, 0)
            failed = generic_failed(r, content)
            st_up = (r.get('status') or '').strip().upper()
            if not failed:
                dm = bg_desc_re.search(content)
                desc = dm.group(1).strip() if dm else ''
                d_sched, d_cron, d_dur = parse_sched_desc(desc)
                if tname == 'schedule' or (item is None and d_sched and st_up == 'RUNNING'):
                    if (not is_daemon and st_up == 'RUNNING'
                            and 'Timer cancelled early:' not in content
                            and 'Scheduled timer' not in content):
                        m = bg_start_re.search(content)
                        if m:
                            tid = m.group(1).strip()
                            eff_cron = (is_cron or d_cron) if tname == 'schedule' else d_cron
                            eff_dur = dur_sec if dur_sec > 0 else d_dur
                            bg_ids.add(tid)
                            sched_meta[tid] = (eff_cron, tcond, max_it, row_ts, eff_dur)
                elif not is_daemon and (st_up == 'RUNNING' or 'Tool is running as a background task with task id:' in content):
                    m = bg_start_re.search(content)
                    if m:
                        bg_ids.add(m.group(1).strip())
                    elif st_up == 'RUNNING':
                        bg_ids.add('run-%s' % r.get('step_index', 0))
                for cid in bg_cancel_re.findall(content):
                    discard_bg(cid)
                if tname == 'manage_task':
                    if mt_act == 'list' and 'No background tasks are currently running.' in content:
                        bg_ids.clear()
                        sched_meta.clear()
                        cron_iters.clear()
                    elif kill_tid:
                        discard_bg(kill_tid)
            elif tname == 'manage_task' and kill_tid:
                not_run = task_not_running_re.findall(content)
                if not_run:
                    discard_bg(kill_tid)
                    for nr in not_run:
                        discard_bg(nr)
            last_type = rt
        elif rt == 'SYSTEM_MESSAGE':
            handle_child_sys(r, content)
        elif rt == 'ERROR_MESSAGE':
            pend_tools = []
            last_type = rt
            last_err = True
    ref_ts = max(last_row_ts, now)
    for sk, (is_cron, _tc, _max_it, started_ts, dur_sec) in list(sched_meta.items()):
        if not is_cron and dur_sec > 0 and started_ts > 0 and ref_ts >= started_ts + dur_sec + 120:
            discard_bg(sk)
    ended = False
    if last_err and age > 30:
        ended = True
    elif not truncated and last_type == 'PLANNER_RESPONSE' and not last_has_tc and len(pend_tools) == 0 and len(bg_ids) == 0 and age > 90:
        ended = True
    sys.stdout.write('\x01F %s\n' % sid)
    role = (roles.get(sid) or '')[:200]
    if role:
        meta = json.dumps({'description': role}, ensure_ascii=False, separators=(',', ':')).replace('\x01', '')
        sys.stdout.write('\x01M %s\n' % meta)
    ts = first_created_at(clf)
    if ts:
        sys.stdout.write('\x01T %s\n' % ts)
    sys.stdout.write('\x01E %s\n' % ('1' if ended else '0'))
    if ended:
        sys.stdout.write('\x01D %d\n' % now_sec)
    if det and not ended and told < detail_max:
        told += 1
        sel = kept[-8:]
        out_bytes = 0
        emit = []
        for raw in reversed(sel):
            clean_b = raw.replace(b'\r', b'').replace(b'\n', b'').replace(b'\x01', b'')
            if out_bytes + len(clean_b) + 4 > rows_cap:
                break
            out_bytes += len(clean_b) + 4
            emit.append(clean_b)
        for clean_b in reversed(emit):
            sys.stdout.write('\x01R ' + clean_b.decode('utf-8', 'replace') + '\n')
`
	cmd := "command -v python3 >/dev/null 2>&1 || exit 0; exec python3 -I -c " + sshx.QuoteShell(script) + " " + sshx.QuoteShell(root) + " " + sshx.QuoteShell(map[bool]string{false: "0", true: "1"}[detail])
	n := 0
	for _, spec := range knownSpecs {
		if n >= agySubScanMax {
			break
		}
		if clean, ok := cleanAgyKnownSpec(spec); ok {
			cmd += " " + sshx.QuoteShell(clean)
			n++
		}
	}
	return cmd
}

func cleanAgyKnownSpec(spec string) (string, bool) {
	id, meta, hasMeta := strings.Cut(strings.TrimSpace(spec), ":")
	low := strings.ToLower(id)
	if !convoUUID.MatchString(low) {
		return "", false
	}
	if !hasMeta || meta == "" {
		return low, true
	}
	if meta == "idle" {
		return low + ":idle", true
	}
	if n, err := strconv.ParseInt(meta, 10, 64); err == nil && n > 0 && n < 1<<40 {
		return low + ":" + strconv.FormatInt(n, 10), true
	}
	return low, true
}

// parseAgySubScan reads what agySubScanCommand printed, merging known role
// titles from the parent parser and parsing active children's tail rows via
// convo.NewAgy().
func parseAgySubScan(out []byte, knownRoles map[string]string) []subScanAgent {
	going, _ := parseAgySubScanDetailed(out, knownRoles)
	return going
}

func parseAgySubScanDetailed(out []byte, knownRoles map[string]string) ([]subScanAgent, map[string]int64) {
	var list []subScanAgent
	var cur *subScanAgent
	for _, l := range strings.Split(string(out), "\n") {
		if len(l) < 3 || l[0] != 1 || l[2] != ' ' {
			continue
		}
		v := l[3:]
		switch l[1] {
		case 'F':
			cur = nil
			low := strings.ToLower(strings.TrimSpace(v))
			if convoUUID.MatchString(low) {
				list = append(list, subScanAgent{ID: low, Depth: 1, What: strings.ToValidUTF8(clipStr(knownRoles[low], 200), "")})
				cur = &list[len(list)-1]
			}
		case 'M':
			if cur != nil {
				var m struct {
					Description string `json:"description"`
				}
				if json.Unmarshal([]byte(v), &m) == nil && m.Description != "" {
					cur.What = strings.ToValidUTF8(clipStr(m.Description, 200), "")
				}
			}
		case 'T':
			if cur != nil {
				cur.Time = clipStr(strings.TrimSpace(v), 64)
			}
		case 'E':
			if cur != nil {
				cur.ended = v == "1"
			}
		case 'D':
			if cur != nil {
				if t, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil && t > 0 && t < 1<<40 {
					cur.endedUnix = t
				}
			}
		case 'R':
			if cur != nil {
				cur.rows = append(append(cur.rows, v...), '\n')
			}
		}
	}
	var ended map[string]int64
	going := list[:0]
	for _, a := range list {
		if a.ended {
			if a.endedUnix > 0 {
				if ended == nil {
					ended = map[string]int64{}
				}
				ended[a.ID] = a.endedUnix
			}
			continue
		}
		if len(a.rows) > 0 {
			a.Tool, a.Tokens, a.Model = subScanAgyNow(a.rows)
			a.rows = nil
		}
		going = append(going, a)
	}
	return going, ended
}

// subScanAgyNow parses the tail rows of an Antigravity subagent transcript to
// extract its latest tool call, token usage, and answering model.
func subScanAgyNow(rows []byte) (*convo.Tool, int64, string) {
	p := convo.NewAgy()
	p.Feed(rows)
	meta := p.Meta()
	tokens := meta.Context
	if meta.Answer != nil {
		tokens += meta.Answer.Out
	}
	entries := p.Since(-1)
	for i := len(entries) - 1; i >= 0; i-- {
		parts := entries[i].Parts
		for j := len(parts) - 1; j >= 0; j-- {
			if t := parts[j].Tool; t != nil {
				return &convo.Tool{Name: t.Name, Title: t.Title, Detail: strings.ToValidUTF8(clipStr(t.Detail, 300), ""), Done: t.Done}, tokens, meta.Model
			}
		}
	}
	return nil, tokens, meta.Model
}

// subScanSeen keeps a scan's answer for a moment: several tabs, or a tab
// reading again, do not each go to the host.
type subScanSeen struct {
	mu    sync.Mutex
	seen  map[string]subScanEntry
	going map[string]*subScanCall
}

// subScanCall is a scan under way, which others asking meanwhile wait for: each
// holds one of the connection's few places, wanted for the keys pressed too.
type subScanCall struct {
	done  chan struct{}
	list  []subScanAgent
	ended map[string]int64
	err   error
}

type subScanEntry struct {
	at    time.Time
	list  []subScanAgent
	ended map[string]int64
}

func (c *subScanSeen) get(key string, fresh time.Duration, now time.Time) ([]subScanAgent, bool) {
	list, _, ok := c.getDetailed(key, fresh, now)
	return list, ok
}

func (c *subScanSeen) getDetailed(key string, fresh time.Duration, now time.Time) ([]subScanAgent, map[string]int64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.seen[key]
	if !ok || now.Sub(e.at) >= fresh {
		return nil, nil, false
	}
	return e.list, e.ended, true
}

// join: the scan under way for key, or a new one to make (true).
func (c *subScanSeen) join(key string) (*subScanCall, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if g, ok := c.going[key]; ok {
		return g, false
	}
	if c.going == nil {
		c.going = map[string]*subScanCall{}
	}
	g := &subScanCall{done: make(chan struct{})}
	c.going[key] = g
	return g, true
}

func (c *subScanSeen) leave(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.going, key)
}

func (c *subScanSeen) put(key string, list []subScanAgent, now time.Time) {
	c.putDetailed(key, list, nil, now)
}

func (c *subScanSeen) putDetailed(key string, list []subScanAgent, ended map[string]int64, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.seen == nil {
		c.seen = map[string]subScanEntry{}
	}
	for k, e := range c.seen {
		if now.Sub(e.at) > time.Minute {
			delete(c.seen, k)
		}
	}
	c.seen[key] = subScanEntry{at: now, list: list, ended: ended}
}

func (c *subScanSeen) forget(sessID, root string) {
	if c == nil || sessID == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if root != "" {
		delete(c.seen, root+"\x00true\x00"+sessID)
		delete(c.seen, root+"\x00false\x00"+sessID)
		return
	}
	suffix := "\x00" + sessID
	for k := range c.seen {
		if strings.HasSuffix(k, suffix) {
			delete(c.seen, k)
		}
	}
}

// GET /api/sessions/{id}/conversation/subagents?pane=…&detail=1 → {"agents": […]}:
// the subagents of the session the conversation reads now, none where it is
// not Claude Code's. Only of that log, as apiConversationSubagent.
func (s *Server) apiConversationSubagents(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.runningSession(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	pane, detail := q.Get("pane"), q.Get("detail") == "1"
	if pane != "" && !validSessionPane(sess.CurrentPersistence(), pane) {
		writeError(w, http.StatusBadRequest, "bad_request", "bad pane")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	key := convoStateKey(sess, pane)
	if sess.CurrentPersistence() == "tmux" {
		checkPane := pane
		if checkPane == "" {
			if st := s.convos.peek(key); st != nil {
				st.mu.Lock()
				if st.bind != nil {
					checkPane = st.bind.Pane
				}
				st.mu.Unlock()
			}
		}
		if checkPane != "" {
			if err := s.verifyTmuxPaneAccess(r.Context(), sess, checkPane); err != nil {
				if errors.Is(err, errPaneForbidden) {
					writeError(w, http.StatusForbidden, "pane_not_in_session", "pane does not belong to this tmux session")
					return
				}
				if errors.Is(err, errPaneMissing) {
					writeJSON(w, http.StatusOK, map[string]any{"agents": []subScanAgent{}})
					return
				}
				if errors.Is(err, sshx.ErrBusy) {
					writeSSHChannelsBusy(w)
					return
				}
				writeError(w, http.StatusBadGateway, "host_error", "the host did not answer")
				return
			}
		}
	}
	main := s.convos.peek(key)
	if main == nil || main.relocAfter.Load() != 0 {
		writeJSON(w, http.StatusOK, map[string]any{"agents": []subScanAgent{}})
		return
	}
	main.mu.Lock()
	root, agentKind, reason := main.log, main.agent, main.reason
	sub := main.sub
	mainSID := main.sid
	mainPane := pane
	if main.bind != nil {
		if main.bind.Session != "" {
			mainSID = main.bind.Session
		}
		if mainPane == "" {
			mainPane = main.bind.Pane
		}
	}
	var agySubs []convo.AgySubagent
	var agyIdle bool
	if agentKind == "agy" && !sub {
		if ag, ok := main.parser.(*convo.Agy); ok {
			agySubs = ag.Subagents()
			agyIdle = ag.Status() == "idle"
		}
	}
	main.mu.Unlock()
	if root == "" || reason != "" || (agentKind != "claude" && agentKind != "agy") || sub || !strings.HasSuffix(root, ".jsonl") {
		writeJSON(w, http.StatusOK, map[string]any{"agents": []subScanAgent{}})
		return
	}
	if agentKind == "agy" && !sub {
		var p *cmdProber
		if sess.CurrentPersistence() == "herdr" {
			p = s.herdrSocks.cmdsOf(sess.ID)
		} else if sess.CurrentPersistence() == "tmux" {
			p = s.tmuxCmdsOf(sess)
		}
		if p != nil {
			seen := make(map[string]bool, len(agySubs))
			for _, as := range agySubs {
				if id := strings.ToLower(strings.TrimSpace(as.ID)); id != "" {
					seen[id] = true
				}
			}
			for _, ns := range p.nativeSubsOf(mainPane, mainSID) {
				id := strings.ToLower(strings.TrimSpace(ns.ID))
				if !convoUUID.MatchString(id) || seen[id] {
					continue
				}
				seen[id] = true
				agySubs = append(agySubs, convo.AgySubagent{
					ID:          id,
					Title:       ns.What,
					StartedUnix: ns.Since / 1000,
					Alive:       true,
				})
			}
		}
	}
	var (
		list []subScanAgent
		err  error
	)
	if agentKind == "agy" {
		if !strings.Contains(root, "/brain/") {
			writeJSON(w, http.StatusOK, map[string]any{"agents": []subScanAgent{}})
			return
		}
		var ended map[string]int64
		list, ended, err = s.subScanAgy(r.Context(), sess, root, agySubs, agyIdle, detail)
		if err == nil && len(ended) > 0 {
			main.mu.Lock()
			if main.log == root {
				if ag, ok := main.parser.(*convo.Agy); ok {
					for subID, endedUnix := range ended {
						ag.ReconcileSubagentEnded(subID, endedUnix)
					}
				}
			}
			main.mu.Unlock()
		}
	} else {
		list, err = s.subScan(r.Context(), sess, root, detail)
	}
	if err != nil {
		writeError(w, http.StatusBadGateway, "no_scan", "the subagents' logs could not be read")
		return
	}
	if list == nil {
		list = []subScanAgent{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"agents": list})
}

func (s *Server) subScanAgy(ctx context.Context, sess *term.Session, root string, known []convo.AgySubagent, parentIdle, detail bool) ([]subScanAgent, map[string]int64, error) {
	key := root + "\x00" + strconv.FormatBool(detail) + "\x00" + sess.ID
	now := time.Now()
	if list, ended, ok := s.subScans.getDetailed(key, subScanFresh[detail], now); ok {
		return list, ended, nil
	}
	c, first := s.subScans.join(key)
	if first {
		knownIDs := make([]string, 0, len(known))
		knownRoles := make(map[string]string, len(known))
		// Pass only Alive subagents (newest first, up to agySubScanMax) with
		// their start unix timestamp (or ":idle" when unknown and parent is idle)
		// so missing scrolled-out subagents are reconciled cleanly while
		// historical completed/killed subagents are never resurrected.
		for i := len(known) - 1; i >= 0; i-- {
			id := strings.ToLower(strings.TrimSpace(known[i].ID))
			if !convoUUID.MatchString(id) {
				continue
			}
			if known[i].Title != "" && knownRoles[id] == "" {
				knownRoles[id] = known[i].Title
			}
			if known[i].Alive && len(knownIDs) < agySubScanMax {
				spec := id
				if known[i].StartedUnix > 0 {
					spec = id + ":" + strconv.FormatInt(known[i].StartedUnix, 10)
				} else if parentIdle {
					spec = id + ":idle"
				}
				knownIDs = append(knownIDs, spec)
			}
		}
		go func() {
			if list, ended, ok := s.subScans.getDetailed(key, subScanFresh[detail], time.Now()); ok {
				c.list, c.ended = list, ended
				s.subScans.leave(key)
				close(c.done)
				return
			}
			xctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			defer cancel()
			res, err := sshx.Exec(xctx, sess.Client(), agySubScanCommand(root, knownIDs, detail), subScanOutMax, sshx.ExecOptions{})
			if err == nil {
				c.list, c.ended = parseAgySubScanDetailed(res.Out, knownRoles)
				s.subScans.putDetailed(key, c.list, c.ended, now)
			} else {
				s.recordCorraldHintSessionError(sess, HintOpStatus, err)
			}
			c.err = err
			s.subScans.leave(key)
			close(c.done)
		}()
	}
	select {
	case <-c.done:
		return c.list, c.ended, c.err
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
}

func (s *Server) subScan(ctx context.Context, sess *term.Session, root string, detail bool) ([]subScanAgent, error) {
	key := root + "\x00" + strconv.FormatBool(detail) + "\x00" + sess.ID
	now := time.Now()
	if list, ok := s.subScans.get(key, subScanFresh[detail], now); ok {
		return list, nil
	}
	c, first := s.subScans.join(key)
	if first {
		// (Not of the one asking only: others wait on it, whoever goes away.)
		go func() {
			// (One made meanwhile, between looking and joining: that one.)
			if list, ok := s.subScans.get(key, subScanFresh[detail], time.Now()); ok {
				c.list = list
				s.subScans.leave(key)
				close(c.done)
				return
			}
			xctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			defer cancel()
			res, err := sshx.Exec(xctx, sess.Client(), subScanCommand(strings.TrimSuffix(root, ".jsonl"), detail), subScanOutMax, sshx.ExecOptions{})
			if err == nil {
				c.list = parseSubScan(res.Out)
				s.subScans.put(key, c.list, now)
			} else {
				s.recordCorraldHintSessionError(sess, HintOpStatus, err)
			}
			c.err = err
			s.subScans.leave(key)
			close(c.done)
		}()
	}
	select {
	case <-c.done:
		return c.list, c.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
