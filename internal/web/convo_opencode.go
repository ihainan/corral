package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/term"
)

// OpenCode keeps no log: its sessions are rows of a SQLite database
// (…/opencode/opencode.db), written over as they go on. Its conversation is
// read by a query on the host (python3's sqlite3: the sqlite3 command is
// often not there), rows written since the last look, fed to
// convo.OpenCode; reading back is the messages before the oldest read.
//
// Which session the OpenCode in a pane is at: herdr's integration for it
// says (the pane's agent session, "ses_…"); in tmux, or without it, the
// latest one begun where it runs and written since it started (two in one
// place are not told apart).

// ocSessionID: an OpenCode session's id.
var ocSessionID = regexp.MustCompile(`^ses_[A-Za-z0-9]{8,64}$`)

const (
	convoNoReader = "no_reader"  // (OpenCode/Devin) the host has no python3 to read its database with
	convoNoSQLite = "no_sqlite3" // (OpenCode/Devin) python3 is installed but lacks the sqlite3 module
	ocTail        = 100          // messages read when a session is first opened, and each time back
	ocReadMax     = 8 << 20      // what one query may print
)

// ocQueryScript prints, one JSON line each, what is read of a session (see
// convo.OpenCodeRow), then {"k":"cur","u":…}: where the next look goes on
// from (the latest time a row printed was written: rows are printed in the
// order they were written, so one left out for want of room is read next
// time). With tail and older, {"k":"floor","c":…,"id":…}, the first message
// printed (what is before it is read next, by older), and {"k":"older","n":…},
// how many messages are before it. The session's line ("s") says what /undo
// went back to, if anything; with since, where fewer messages from the
// first read (fc, fid) and made at or before cursor are there than the
// gateway knows of (known; -1: name them whatever their count),
// {"k":"ids","u":cursor,"ids":[…]} names those there (the rest were deleted). All in one read of the database (a
// snapshot: a row written meanwhile is in the next look). Long fields are
// cut and a file's data left out, and no more than ocBudget is printed:
// what is read goes over the wire.
//
//	since     <sid> <cursor> <k> <id> <fc> <fid> <known>
//	                                   rows written at or after cursor (unix ms); with an id,
//	                                   in its millisecond only those after (k, id)
//	tail      <sid> <n>                the last n messages, with their parts
//	older     <sid> <c> <id> <n>       the n messages before (c, id), with theirs
//	find      <cwd> <since>            the latest top-level session begun in cwd and written since
//	callcheck <sid> [want_call_id]     read-only pending tail tool check & exact part outcome lookup
//
// ocCfgModelPy is shared by ocQueryScript and ocDefaultModelScript so both
// extract only the configured default model ("provider/model") on the host
// without ever transmitting opencode.json / config.json (which may hold API
// keys) back to the gateway.
const ocCfgModelPy = `def cfg_model(cwd):
    paths = []
    if isinstance(cwd, str) and cwd:
        paths += [os.path.join(cwd, 'opencode.json'), os.path.join(cwd, 'opencode.jsonc')]
    xdg = os.environ.get('XDG_CONFIG_HOME') or os.path.expanduser('~/.config')
    for n in ('opencode.json', 'opencode.jsonc', 'config.json'):
        paths.append(os.path.join(xdg, 'opencode', n))
    for p in paths:
        try:
            with open(p, 'r', encoding='utf-8') as f:
                raw = f.read(65536)
        except Exception:
            continue
        raw = re.sub(r'"(?:\\.|[^"\\])*"|//[^\n]*|/\*[\s\S]*?\*/', lambda m: m.group(0) if m.group(0).startswith('"') else '', raw)
        raw = re.sub(r',(\s*[}\]])', r'\1', raw)
        try:
            d = json.loads(raw)
        except Exception:
            continue
        if isinstance(d, dict):
            m = d.get('model')
            if isinstance(m, str) and '/' in m and len(m.strip()) <= 200:
                return m.strip()
            ag = d.get('agent')
            if isinstance(ag, dict) and isinstance(ag.get('build'), dict):
                bm = ag['build'].get('model')
                if isinstance(bm, str) and '/' in bm and len(bm.strip()) <= 200:
                    return bm.strip()
    return ''
`

const ocQueryScript = `import sys
try:
    import sqlite3
except ImportError:
    sys.stdout.write('{"k":"nosqlite"}\n'); sys.exit(0)
import json, os, re, time
from urllib.parse import quote
db, mode = sys.argv[1], sys.argv[2]
BUDGET = 6 << 20
c = sqlite3.connect('file:' + quote(db) + '?mode=ro', uri=True, timeout=5, isolation_level=None)
c.execute('begin')
out = sys.stdout
` + ocCfgModelPy + `def cut(s, n):
    return s[:n] if isinstance(s, str) and len(s) > n else s
def slim_msg(d):
    try:
        m = json.loads(d)
    except Exception:
        return d
    if isinstance(m.get('summary'), dict):
        m['summary'].pop('diffs', None)
    return json.dumps(m, ensure_ascii=False, separators=(',', ':'))
def slim(d):
    try:
        p = json.loads(d)
    except Exception:
        return None
    t = p.get('type')
    if t in ('text', 'reasoning'):
        p['text'] = cut(p.get('text', ''), 65536)
    elif t == 'file':
        p.pop('url', None); p.pop('source', None)
    elif t == 'tool':
        st = p.get('state') or {}
        st['output'] = cut(st.get('output'), 8192)
        st['error'] = cut(st.get('error'), 8192)
        inp = st.get('input')
        if isinstance(inp, dict):
            room = 65536
            for k, v in list(inp.items()):
                if isinstance(v, str):
                    v = cut(v, 16384)
                elif not isinstance(v, (int, float, bool)) and len(json.dumps(v)) > 16384:
                    v = None
                n = len(json.dumps({k: v}, ensure_ascii=False).encode())
                if n > room:
                    del inp[k]  # (no room left in all of it)
                    continue
                inp[k] = v; room -= n
        md = st.get('metadata')
        if isinstance(md, dict):
            keep = {}
            if isinstance(md.get('exit'), int): keep['exit'] = md['exit']
            if isinstance(md.get('diff'), str): keep['diff'] = cut(md['diff'], 32768)
            fd = md.get('filediff')
            if isinstance(fd, dict) and isinstance(fd.get('patch'), str): keep['filediff'] = {'patch': cut(fd['patch'], 32768)}
            st['metadata'] = keep
        st.pop('attachments', None)
        p['state'] = st
    elif t not in ('step-start', 'step-finish'):
        return None
    return json.dumps(p, ensure_ascii=False, separators=(',', ':'))
def line(o):
    return json.dumps(o, ensure_ascii=False, separators=(',', ':')) + '\n'
if mode == 'find':
    # (The latest begun there of OpenCode 2's sessions or of 1's, whichever
    # was written last: a database 2 took over keeps 1's too.)
    best = None
    for t in ('session_v2', 'session'):
        try:
            r = c.execute('select id, time_updated from ' + t + ' where directory = ? and parent_id is null and time_updated >= ? order by time_updated desc limit 1', (sys.argv[3], int(sys.argv[4]))).fetchone()
        except sqlite3.OperationalError:
            continue  # (no such table: an OpenCode before 2)
        if r and (best is None or (r[1] or 0) > (best[1] or 0)):
            best = r
    out.write(line({'k': 'sid', 'id': best[0] if best else '', 'now': int(time.time() * 1000)}))
    sys.exit()
if mode == 'find_title':
    # (Disambiguate an OpenCode pane by its exact OSC terminal title "OC | <title>"
    # when multiple OpenCodes share a directory: only returns a session id when
    # exactly one distinct top-level session in that directory has that title.)
    seen = set()
    for t in ('session_v2', 'session'):
        try:
            for r in c.execute('select id from ' + t + ' where directory = ? and parent_id is null and title = ? limit 2', (sys.argv[3], sys.argv[4])):
                if r and r[0]:
                    seen.add(r[0])
        except sqlite3.OperationalError:
            continue
    out.write(line({'k': 'sid', 'id': next(iter(seen)) if len(seen) == 1 else '', 'n': len(seen), 'now': int(time.time() * 1000)}))
    sys.exit()
sid = sys.argv[3]
# OpenCode 2 keeps its sessions apart (session_v2, session_message: a row
# for each message, a step of an answer one, what it holds in it; no part
# rows till 2.5, see P2), each message read as 1's are: a message row and one for each of
# what it holds, those numbered after it ("prt_" its id's, and where it is
# in it). With its order (o: 2's own, seq) and how many it holds (np).
try:
    V2 = c.execute('select 1 from session_v2 where id = ?', (sid,)).fetchone() is not None
except sqlite3.OperationalError:
    V2 = False
# (OpenCode 2.5 on: what an answer holds is no longer in its message's
# content but a row each in session_part, in order (ordinal), shaped as
# content's items were; its message's content left empty.)
P2 = V2 and c.execute("select 1 from sqlite_master where type = 'table' and name = 'session_part'").fetchone() is not None
def num(x):
    return x if isinstance(x, int) and not isinstance(x, bool) else 0
sess_dir = ''
sess_updated = 0
if V2:
    try:
        r = c.execute('select title, revert, time_busy, time_idle, model, agent, directory, time_updated from session_v2 where id = ?', (sid,)).fetchone()
        if r and len(r) > 6 and isinstance(r[6], str):
            sess_dir = r[6]
        if r and len(r) > 7:
            sess_updated = num(r[7])
    except sqlite3.OperationalError:
        try:
            r0 = c.execute('select title, revert, time_busy, time_idle, directory, time_updated from session_v2 where id = ?', (sid,)).fetchone()
        except sqlite3.OperationalError:
            r0 = c.execute('select title, revert, time_busy, time_idle, directory from session_v2 where id = ?', (sid,)).fetchone()
        if r0 and len(r0) > 4 and isinstance(r0[4], str):
            sess_dir = r0[4]
        if r0 and len(r0) > 5:
            sess_updated = num(r0[5])
        r = (r0[:4] + (None, None)) if r0 else None
else:
    has_v1_sess = c.execute("select 1 from sqlite_master where type = 'table' and name = 'session'").fetchone() is not None
    if not has_v1_sess:
        r = None
    else:
        try:
            r = c.execute('select title, revert, directory, time_updated from session where id = ?', (sid,)).fetchone()
            if r and len(r) > 2 and isinstance(r[2], str):
                sess_dir = r[2]
            if r and len(r) > 3:
                sess_updated = num(r[3])
        except sqlite3.OperationalError:  # (an OpenCode without /undo's or time_updated's column)
            try:
                r = c.execute('select title, revert, directory from session where id = ?', (sid,)).fetchone()
                if r and len(r) > 2 and isinstance(r[2], str):
                    sess_dir = r[2]
            except sqlite3.OperationalError:
                r = c.execute('select title, null from session where id = ?', (sid,)).fetchone()
if not r:
    if mode == 'callcheck':
        out.write(line({'k': 'cc', 'sc': '', 'sid': sid, 'found': False}))
    elif mode == 'zero_check':
        out.write(line({'k': 'zc', 'found': False}))
    else:
        out.write(line({'k': 'none'}))
    sys.exit()
if mode == 'zero_check':
    now_ms = int(time.time() * 1000)
    tbl = 'session_v2' if V2 else 'session'
    tcols = {row[1] for row in c.execute('PRAGMA table_info(' + tbl + ')')}
    sel_c = 'time_created' if 'time_created' in tcols else '0'
    sel_u = 'time_updated' if 'time_updated' in tcols else '0'
    sel_p = 'parent_id' if 'parent_id' in tcols else 'null'
    sel_rv = 'revert' if 'revert' in tcols else 'null'
    srow = c.execute('select ' + sel_c + ', ' + sel_u + ', ' + sel_p + ', ' + sel_rv + ' from ' + tbl + ' where id = ?', (sid,)).fetchone()
    if not srow:
        out.write(line({'k': 'zc', 'found': False}))
        sys.exit()
    sc = num(srow[0])
    su = num(srow[1])
    is_child = bool(srow[2])
    is_rev = False
    if srow[3]:
        try:
            rv_v = json.loads(srow[3]) if isinstance(srow[3], str) else srow[3]
            is_rev = bool(rv_v)
        except ValueError:
            is_rev = True
    if V2:
        msgs = num(c.execute("select count(*) from session_message where session_id = ? and type in ('user', 'assistant')", (sid,)).fetchone()[0])
        ib = 0
        if c.execute("select 1 from sqlite_master where type = 'table' and name = 'session_inbox'").fetchone() is not None:
            ib = num(c.execute("select count(*) from session_inbox where session_id = ? and type = 'user'", (sid,)).fetchone()[0])
    else:
        msgs = num(c.execute('select count(*) from message where session_id = ?', (sid,)).fetchone()[0])
        ib = 0
    out.write(line({'k': 'zc', 'found': True, 'msgs': msgs, 'inbox': ib, 'reverted': is_rev, 'child': is_child, 'created': sc, 'updated': su, 'now': now_ms}))
    sys.exit()
if mode == 'callcheck':
    sc = ('v25' if P2 else 'v20_24') if V2 else 'v1'
    if sc == 'v20_24':
        out.write(line({'k': 'cc', 'sc': sc, 'sid': sid, 'found': True}))
        sys.exit()
    want_cid = sys.argv[4] if len(sys.argv) > 4 else ''
    try:
        rv = json.loads(r[1]) if r[1] else None
    except ValueError:
        rv = None
    rv_msg = rv.get('messageID') if isinstance(rv, dict) and isinstance(rv.get('messageID'), str) else ''
    rv_part = rv.get('partID') if isinstance(rv, dict) and isinstance(rv.get('partID'), str) else ''
    rv_seq = 0
    rv_part_ord = None
    if V2 and rv_msg:
        o = c.execute('select seq from session_message where id = ? and session_id = ?', (rv_msg, sid)).fetchone()
        if o and num(o[0]) > 0:
            rv_seq = o[0]
        if rv_part:
            sp_cols_rv = {row[1] for row in c.execute('PRAGMA table_info(session_part)')}
            sel_pid_rv = 'id' if 'id' in sp_cols_rv else 'null'
            for pr_rv in c.execute('select ordinal, ' + sel_pid_rv + ', data from session_part where session_id = ? and message_id = ? order by ordinal', (sid, rv_msg)):
                ord_rv = num(pr_rv[0])
                pid_rv = pr_rv[1] if isinstance(pr_rv[1], str) else ''
                if pid_rv and pid_rv == rv_part:
                    rv_part_ord = ord_rv
                    break
                try:
                    pd_rv = json.loads(pr_rv[2]) if pr_rv[2] else {}
                except ValueError:
                    pd_rv = {}
                if isinstance(pd_rv, dict) and pd_rv.get('id') == rv_part:
                    rv_part_ord = ord_rv
                    break
            if rv_part_ord is None:
                head = 'prt_' + (rv_msg[4:] if rv_msg.startswith('msg_') else rv_msg)
                if rv_part.startswith(head) and len(rv_part) == len(head) + 4 and rv_part[len(head):].isdigit():
                    rv_part_ord = int(rv_part[len(head):])
    def cc_msg_reverted(mid, mseq):
        if not rv_msg:
            return False
        if V2 and rv_seq > 0 and mseq > 0:
            return mseq > rv_seq or (mid == rv_msg and not rv_part)
        return mid > rv_msg or (mid == rv_msg and not rv_part)
    def cc_part_reverted(mid, mseq, pid, ordinal, data_id=''):
        if cc_msg_reverted(mid, mseq):
            return True
        if rv_msg and rv_part and mid == rv_msg:
            if pid and pid >= rv_part:
                return True
            if data_id and data_id == rv_part:
                return True
            if V2 and ordinal is not None and rv_part_ord is not None and ordinal >= rv_part_ord:
                return True
        return False
    def cc_msg_aborted(md, is_v2):
        e = md.get('error') if isinstance(md, dict) else None
        if not isinstance(e, dict):
            return False
        if is_v2 and e.get('type') == 'aborted':
            return True
        return e.get('name') == 'MessageAbortedError'
    def cc_tool_fields(pd, col_cid):
        cid = col_cid if isinstance(col_cid, str) and col_cid != '' else ''
        if not cid:
            v = pd.get('callID')
            if isinstance(v, str) and v != '':
                cid = v
            else:
                v = pd.get('id')
                if isinstance(v, str) and v != '':
                    cid = v
        tool = pd.get('name') if isinstance(pd.get('name'), str) and pd.get('name') else (pd.get('tool') if isinstance(pd.get('tool'), str) else '')
        st = pd.get('state') if isinstance(pd.get('state'), dict) else {}
        status = st.get('status') if isinstance(st.get('status'), str) else ''
        err_v = st.get('error')
        if isinstance(err_v, dict) and isinstance(err_v.get('message'), str):
            err_s = cut(err_v['message'], 2048)
        elif isinstance(err_v, str):
            err_s = cut(err_v, 2048)
        else:
            err_s = ''
        inp = st.get('input') if isinstance(st.get('input'), dict) else {}
        cmd = ''
        paths = []
        qs = []
        summary = ''
        if isinstance(inp.get('command'), str) and inp['command'].strip():
            cmd = cut(inp['command'], 4096)
            summary = cmd
        for pk in ('filePath', 'file_path', 'path', 'target_file'):
            pv = inp.get(pk)
            if isinstance(pv, str) and pv.strip() and pv.strip() not in paths:
                paths.append(cut(pv.strip(), 1024))
        pt = inp.get('patchText') if isinstance(inp.get('patchText'), str) else (inp.get('patch') if isinstance(inp.get('patch'), str) else '')
        if pt:
            for mm in re.finditer(r'(?m)^(?:\*\*\* (?:Update|Add|Delete|Move to) File:|\+\+\+ b/|--- a/)\s*(\S+)', pt):
                pv = mm.group(1).strip()
                if pv and pv != '/dev/null' and pv not in paths:
                    paths.append(cut(pv, 1024))
        if isinstance(inp.get('questions'), list):
            for qi in inp['questions'][:8]:
                if isinstance(qi, dict) and isinstance(qi.get('question'), str) and qi['question'].strip():
                    qs.append(cut(qi['question'].strip(), 512))
        if not summary:
            if paths:
                summary = paths[0]
            elif qs:
                summary = qs[0]
            else:
                for sk in ('url', 'pattern', 'query', 'description'):
                    sv = inp.get(sk)
                    if isinstance(sv, str) and sv.strip():
                        summary = cut(sv.strip(), 1024)
                        break
        tm = st.get('time') if isinstance(st.get('time'), dict) else {}
        t_fb = num(tm.get('end')) or num(tm.get('start'))
        return cid, tool, status, err_s, cmd, paths, qs, summary, t_fb
    parts_out = []
    last_role = ''
    aborted = False
    target = None
    if V2:
        sp_cols = {row[1] for row in c.execute('PRAGMA table_info(session_part)')}
        sel_cid = 'call_id' if 'call_id' in sp_cols else 'null'
        sel_pid = 'id' if 'id' in sp_cols else 'null'
        sel_typ = 'type' if 'type' in sp_cols else 'null'
        last_m = None
        for m in c.execute("select id, type, seq, time_created, time_updated, data from session_message where session_id = ? and type in ('user', 'assistant') order by seq desc, time_created desc, id desc", (sid,)):
            if not cc_msg_reverted(m[0], num(m[2])):
                last_m = m
                break
        if last_m:
            try:
                md = json.loads(last_m[5]) if last_m[5] else {}
            except ValueError:
                md = {}
            if not isinstance(md, dict):
                md = {}
            last_role = last_m[1] or ''
            aborted = (last_role == 'assistant') and cc_msg_aborted(md, True)
            if last_role == 'assistant' and not aborted:
                q_parts = 'select ordinal, ' + sel_typ + ', ' + sel_cid + ', ' + sel_pid + ', time_updated, data from session_part where session_id = ? and message_id = ? order by ordinal'
                for pr in c.execute(q_parts, (sid, last_m[0])):
                    ord_n = num(pr[0])
                    pid = pr[3] if isinstance(pr[3], str) else ''
                    try:
                        pd = json.loads(pr[5]) if pr[5] else {}
                    except ValueError:
                        pd = {}
                    if not isinstance(pd, dict):
                        continue
                    data_id = pd.get('id') if isinstance(pd.get('id'), str) else ''
                    if cc_part_reverted(last_m[0], num(last_m[2]), pid, ord_n, data_id):
                        continue
                    pt = pd.get('type') if isinstance(pd.get('type'), str) else (pr[1] if isinstance(pr[1], str) else '')
                    if pt == 'tool':
                        cid, tool, status, err_s, cmd, paths, qs, summary, t_fb = cc_tool_fields(pd, pr[2])
                        tu = num(pr[4]) or t_fb
                        parts_out.append({'part_id': pid, 'message_id': last_m[0], 'call_id': cid, 'type': 'tool', 'tool': tool, 'status': status, 'error': err_s, 'time_updated': tu, 'command': cmd, 'paths': paths, 'questions': qs, 'input_summary': summary})
                    elif pt in ('text', 'reasoning'):
                        ht = isinstance(pd.get('text'), str) and bool(pd['text'].strip()) and not pd.get('synthetic') and not pd.get('ignored')
                        parts_out.append({'part_id': pid, 'message_id': last_m[0], 'type': pt, 'has_text': ht})
                    elif pt in ('step-finish', 'step-start'):
                        parts_out.append({'part_id': pid, 'message_id': last_m[0], 'type': pt})
        if want_cid != '':
            target = {'found': False}
            q_all = 'select message_id, ordinal, ' + sel_typ + ', ' + sel_cid + ', ' + sel_pid + ', time_updated, data from session_part where session_id = ? order by time_updated desc, ordinal desc'
            for pr in c.execute(q_all, (sid,)):
                try:
                    pd = json.loads(pr[6]) if pr[6] else {}
                except ValueError:
                    pd = {}
                if not isinstance(pd, dict):
                    continue
                pt = pd.get('type') if isinstance(pd.get('type'), str) else (pr[2] if isinstance(pr[2], str) else '')
                if pt != 'tool':
                    continue
                cid, tool, status, err_s, _cmd, _paths, _qs, _summary, t_fb = cc_tool_fields(pd, pr[3])
                if cid != want_cid:
                    continue
                mid = pr[0]
                ord_n = num(pr[1])
                pid = pr[4] if isinstance(pr[4], str) else ''
                tu = num(pr[5]) or t_fb
                mrow_t = c.execute('select seq, data from session_message where id = ? and session_id = ?', (mid, sid)).fetchone()
                mseq = num(mrow_t[0]) if mrow_t else 0
                try:
                    tmd = json.loads(mrow_t[1]) if mrow_t and mrow_t[1] else {}
                except ValueError:
                    tmd = {}
                data_id = pd.get('id') if isinstance(pd.get('id'), str) else ''
                target = {'found': True, 'session_id': sid, 'message_id': mid, 'part_id': pid, 'call_id': cid, 'tool': tool, 'status': status, 'error': err_s, 'time_updated': tu, 'reverted': cc_part_reverted(mid, mseq, pid, ord_n, data_id), 'aborted': cc_msg_aborted(tmd, True)}
                break
    else:
        last_m = None
        for m in c.execute('select id, time_created, time_updated, data from message where session_id = ? order by time_created desc, id desc', (sid,)):
            if not cc_msg_reverted(m[0], 0):
                last_m = m
                break
        if last_m:
            try:
                md = json.loads(last_m[3]) if last_m[3] else {}
            except ValueError:
                md = {}
            if not isinstance(md, dict):
                md = {}
            last_role = md.get('role') if isinstance(md.get('role'), str) else ''
            aborted = (last_role == 'assistant') and cc_msg_aborted(md, False)
            if last_role == 'assistant' and not aborted:
                for pr in c.execute('select id, time_updated, data from part where session_id = ? and message_id = ? order by id', (sid, last_m[0])):
                    pid = pr[0] if isinstance(pr[0], str) else ''
                    if cc_part_reverted(last_m[0], 0, pid, None):
                        continue
                    try:
                        pd = json.loads(pr[2]) if pr[2] else {}
                    except ValueError:
                        pd = {}
                    if not isinstance(pd, dict):
                        continue
                    pt = pd.get('type') if isinstance(pd.get('type'), str) else ''
                    if pt == 'tool':
                        cid, tool, status, err_s, cmd, paths, qs, summary, t_fb = cc_tool_fields(pd, '')
                        tu = num(pr[1]) or t_fb
                        parts_out.append({'part_id': pid, 'message_id': last_m[0], 'call_id': cid, 'type': 'tool', 'tool': tool, 'status': status, 'error': err_s, 'time_updated': tu, 'command': cmd, 'paths': paths, 'questions': qs, 'input_summary': summary})
                    elif pt in ('text', 'reasoning'):
                        ht = isinstance(pd.get('text'), str) and bool(pd['text'].strip()) and not pd.get('synthetic') and not pd.get('ignored')
                        parts_out.append({'part_id': pid, 'message_id': last_m[0], 'type': pt, 'has_text': ht})
                    elif pt in ('step-finish', 'step-start'):
                        parts_out.append({'part_id': pid, 'message_id': last_m[0], 'type': pt})
        if want_cid != '':
            target = {'found': False}
            for pr in c.execute('select id, message_id, time_updated, data from part where session_id = ? order by time_updated desc, id desc', (sid,)):
                try:
                    pd = json.loads(pr[3]) if pr[3] else {}
                except ValueError:
                    pd = {}
                if not isinstance(pd, dict) or pd.get('type') != 'tool':
                    continue
                cid, tool, status, err_s, _cmd, _paths, _qs, _summary, t_fb = cc_tool_fields(pd, '')
                if cid != want_cid:
                    continue
                pid = pr[0] if isinstance(pr[0], str) else ''
                mid = pr[1]
                tu = num(pr[2]) or t_fb
                mrow_t = c.execute('select data from message where id = ? and session_id = ?', (mid, sid)).fetchone()
                try:
                    tmd = json.loads(mrow_t[0]) if mrow_t and mrow_t[0] else {}
                except ValueError:
                    tmd = {}
                target = {'found': True, 'session_id': sid, 'message_id': mid, 'part_id': pid, 'call_id': cid, 'tool': tool, 'status': status, 'error': err_s, 'time_updated': tu, 'reverted': cc_part_reverted(mid, 0, pid, None), 'aborted': cc_msg_aborted(tmd, False)}
                break
    newer_sid = ''
    sess_title = r[0] if isinstance(r[0], str) else ''
    dir_sids = set()
    title_sids = set()
    if sess_dir:
        for t in ('session_v2', 'session'):
            if c.execute("select 1 from sqlite_master where type = 'table' and name = ?", (t,)).fetchone() is None:
                continue
            tcols = {row[1] for row in c.execute('PRAGMA table_info(' + t + ')')}
            arch_w = ' and (time_archived is null or time_archived = 0)' if 'time_archived' in tcols else ''
            try:
                for sr in c.execute('select id, title, time_updated from ' + t + ' where directory = ? and parent_id is null' + arch_w, (sess_dir,)):
                    if not sr or not isinstance(sr[0], str) or not sr[0]:
                        continue
                    dir_sids.add(sr[0])
                    if sess_title and isinstance(sr[1], str) and sr[1] == sess_title:
                        title_sids.add(sr[0])
                    if sess_updated > 0 and sr[0] != sid and num(sr[2]) > sess_updated:
                        if not newer_sid:
                            newer_sid = sr[0]
            except sqlite3.OperationalError:
                continue
    def cc_other_session_open(osid, is_v2_other):
        if is_v2_other:
            orow = c.execute('select revert from session_v2 where id = ?', (osid,)).fetchone()
            if not orow:
                return False
            try:
                orv = json.loads(orow[0]) if orow[0] else None
            except ValueError:
                orv = None
            orv_msg = orv.get('messageID') if isinstance(orv, dict) and isinstance(orv.get('messageID'), str) else ''
            orv_part = orv.get('partID') if isinstance(orv, dict) and isinstance(orv.get('partID'), str) else ''
            orv_seq = 0
            orv_part_ord = None
            if orv_msg:
                oo = c.execute('select seq from session_message where id = ? and session_id = ?', (orv_msg, osid)).fetchone()
                if oo and num(oo[0]) > 0:
                    orv_seq = oo[0]
                if orv_part:
                    sp_cols_o = {row[1] for row in c.execute('PRAGMA table_info(session_part)')}
                    sel_pid_o = 'id' if 'id' in sp_cols_o else 'null'
                    for opr in c.execute('select ordinal, ' + sel_pid_o + ', data from session_part where session_id = ? and message_id = ? order by ordinal', (osid, orv_msg)):
                        oord = num(opr[0])
                        opid = opr[1] if isinstance(opr[1], str) else ''
                        if opid and opid == orv_part:
                            orv_part_ord = oord
                            break
                        try:
                            opd = json.loads(opr[2]) if opr[2] else {}
                        except ValueError:
                            opd = {}
                        if isinstance(opd, dict) and opd.get('id') == orv_part:
                            orv_part_ord = oord
                            break
            last_om = None
            for om in c.execute("select id, type, seq, data from session_message where session_id = ? and type in ('user', 'assistant') order by seq desc, time_created desc, id desc", (osid,)):
                mseq = num(om[2])
                if orv_msg and ((orv_seq > 0 and mseq > 0 and mseq > orv_seq) or (orv_seq == 0 and om[0] > orv_msg) or (om[0] == orv_msg and not orv_part)):
                    continue
                last_om = om
                break
            if not last_om or last_om[1] != 'assistant':
                return False
            try:
                omd = json.loads(last_om[3]) if last_om[3] else {}
            except ValueError:
                omd = {}
            if cc_msg_aborted(omd, True):
                return False
            sp_cols_o = {row[1] for row in c.execute('PRAGMA table_info(session_part)')}
            sel_pid_o = 'id' if 'id' in sp_cols_o else 'null'
            sel_typ_o = 'type' if 'type' in sp_cols_o else 'null'
            has_open = False
            for opr in c.execute('select ordinal, ' + sel_typ_o + ', ' + sel_pid_o + ', data from session_part where session_id = ? and message_id = ? order by ordinal', (osid, last_om[0])):
                oord = num(opr[0])
                opid = opr[2] if isinstance(opr[2], str) else ''
                try:
                    opd = json.loads(opr[3]) if opr[3] else {}
                except ValueError:
                    opd = {}
                if not isinstance(opd, dict):
                    continue
                odata_id = opd.get('id') if isinstance(opd.get('id'), str) else ''
                if orv_msg and orv_part and last_om[0] == orv_msg:
                    if (opid and opid >= orv_part) or (odata_id and odata_id == orv_part) or (orv_part_ord is not None and oord >= orv_part_ord):
                        continue
                opt = opd.get('type') if isinstance(opd.get('type'), str) else (opr[1] if isinstance(opr[1], str) else '')
                if opt == 'tool':
                    ost = opd.get('state') if isinstance(opd.get('state'), dict) else {}
                    if ost.get('status') in ('pending', 'running'):
                        has_open = True
                elif opt == 'step-finish':
                    has_open = False
                elif opt in ('text', 'reasoning'):
                    if isinstance(opd.get('text'), str) and bool(opd['text'].strip()) and not opd.get('synthetic') and not opd.get('ignored'):
                        has_open = False
            return has_open
        orow = c.execute('select revert from session where id = ?', (osid,)).fetchone()
        if not orow:
            return False
        try:
            orv = json.loads(orow[0]) if orow[0] else None
        except ValueError:
            orv = None
        orv_msg = orv.get('messageID') if isinstance(orv, dict) and isinstance(orv.get('messageID'), str) else ''
        orv_part = orv.get('partID') if isinstance(orv, dict) and isinstance(orv.get('partID'), str) else ''
        last_om = None
        for om in c.execute('select id, data from message where session_id = ? order by time_created desc, id desc', (osid,)):
            if orv_msg and (om[0] > orv_msg or (om[0] == orv_msg and not orv_part)):
                continue
            last_om = om
            break
        if not last_om:
            return False
        try:
            omd = json.loads(last_om[1]) if last_om[1] else {}
        except ValueError:
            omd = {}
        if not isinstance(omd, dict) or omd.get('role') != 'assistant' or cc_msg_aborted(omd, False):
            return False
        has_open = False
        for opr in c.execute('select id, data from part where session_id = ? and message_id = ? order by id', (osid, last_om[0])):
            opid = opr[0] if isinstance(opr[0], str) else ''
            if orv_msg and orv_part and last_om[0] == orv_msg and opid and opid >= orv_part:
                continue
            try:
                opd = json.loads(opr[1]) if opr[1] else {}
            except ValueError:
                opd = {}
            if not isinstance(opd, dict):
                continue
            opt = opd.get('type') if isinstance(opd.get('type'), str) else ''
            if opt == 'tool':
                ost = opd.get('state') if isinstance(opd.get('state'), dict) else {}
                if ost.get('status') in ('pending', 'running'):
                    has_open = True
            elif opt == 'step-finish':
                has_open = False
            elif opt in ('text', 'reasoning'):
                if isinstance(opd.get('text'), str) and bool(opd['text'].strip()) and not opd.get('synthetic') and not opd.get('ignored'):
                    has_open = False
        return has_open
    other_open = []
    if c.execute("select 1 from sqlite_master where type = 'table' and name = 'session_part'").fetchone() is not None and c.execute("select 1 from sqlite_master where type = 'table' and name = 'session_v2'").fetchone() is not None:
        v2cols = {row[1] for row in c.execute('PRAGMA table_info(session_v2)')}
        v2arch = ' and (s.time_archived is null or s.time_archived = 0)' if 'time_archived' in v2cols else ''
        try:
            scanned = 0
            for cand in c.execute("select p.session_id from session_part p join session_v2 s on s.id = p.session_id where p.session_id != ? and (p.data like '%\"pending\"%' or p.data like '%\"running\"%')" + v2arch + ' group by p.session_id order by max(p.time_updated) desc limit 512', (sid,)):
                osid = cand[0] if cand and isinstance(cand[0], str) else ''
                if not osid:
                    continue
                scanned += 1
                if cc_other_session_open(osid, True):
                    other_open.append(osid)
                    break
            if not other_open and scanned >= 512:
                other_open.append('__truncated__')
        except sqlite3.OperationalError:
            pass
    if not other_open and c.execute("select 1 from sqlite_master where type = 'table' and name = 'part'").fetchone() is not None and c.execute("select 1 from sqlite_master where type = 'table' and name = 'session'").fetchone() is not None:
        v1cols = {row[1] for row in c.execute('PRAGMA table_info(session)')}
        v1arch = ' and (s.time_archived is null or s.time_archived = 0)' if 'time_archived' in v1cols else ''
        try:
            scanned = 0
            for cand in c.execute("select p.session_id from part p join session s on s.id = p.session_id where p.session_id != ? and (p.data like '%\"pending\"%' or p.data like '%\"running\"%')" + v1arch + ' group by p.session_id order by max(p.time_updated) desc limit 512', (sid,)):
                osid = cand[0] if cand and isinstance(cand[0], str) else ''
                if not osid:
                    continue
                scanned += 1
                if cc_other_session_open(osid, False):
                    other_open.append(osid)
                    break
            if not other_open and scanned >= 512:
                other_open.append('__truncated__')
        except sqlite3.OperationalError:
            pass
    res_obj = {'k': 'cc', 'sc': sc, 'sid': sid, 'found': True, 'title': sess_title[:256], 'dir': sess_dir[:1024], 'dir_session_count': len(dir_sids), 'title_match_count': len(title_sids), 'aborted': aborted, 'last_role': last_role, 'parts': parts_out}
    if other_open:
        res_obj['other_open_tool_sids'] = other_open
    if newer_sid:
        res_obj['newer_sid'] = newer_sid
    if target is not None:
        res_obj['target'] = target
    out.write(line(res_obj))
    sys.exit()
s = {'k': 's', 'title': r[0], 'sc': ('v25' if P2 else 'v20_24') if V2 else 'v1'}
try:
    rv = json.loads(r[1]) if r[1] else None
except ValueError:
    rv = None
if isinstance(rv, dict) and isinstance(rv.get('messageID'), str):
    s['rv'] = rv['messageID'][:200]
    s['rvp'] = bool(rv.get('partID'))
    if V2:
        o = c.execute('select seq from session_message where id = ? and session_id = ?', (rv['messageID'], sid)).fetchone()
        if o and num(o[0]) > 0:
            s['rvo'] = o[0]
if V2:
    # (At work from when it was set going till it came to rest: steps and
    # waits for an answer between them included.)
    s['busy'] = num(r[2]) > num(r[3])
    if len(r) > 5 and isinstance(r[5], str) and r[5]:
        s['agent'] = r[5][:64]
    if len(r) > 4 and isinstance(r[4], str) and r[4]:
        try:
            sm = json.loads(r[4])
        except ValueError:
            sm = None
        if isinstance(sm, dict):
            mid = sm.get('id') if isinstance(sm.get('id'), str) else ''
            pid = sm.get('providerID') if isinstance(sm.get('providerID'), str) else ''
            if mid:
                s['model'] = ((pid + '/' + mid) if pid else mid)[:200]
            if isinstance(sm.get('variant'), str) and sm.get('variant'):
                s['variant'] = sm['variant'][:64]
if 'model' not in s:
    dm = cfg_model(sess_dir)
    if dm:
        s['dm'] = dm
out.write(line(s))
def mrow(m):
    return line({'k': 'm', 'id': m[0], 'c': m[1], 'u': m[2], 'd': slim_msg(m[3])})
def prow(p):
    d = slim(p[4])
    return line({'k': 'p', 'id': p[0], 'm': p[1], 'c': p[2], 'u': p[3], 'd': d}) if d is not None else ''
def v2tool(it):
    st = it.get('state') if isinstance(it.get('state'), dict) else {}
    md = st.get('metadata') if isinstance(st.get('metadata'), dict) else {}
    said = ''.join(x['text'] for x in (st.get('content') or []) if isinstance(x, dict) and x.get('type') == 'text' and isinstance(x.get('text'), str))
    got = md['output'] if isinstance(md.get('output'), str) else said
    o = {'status': st.get('status'), 'input': st.get('input') if isinstance(st.get('input'), dict) else {}}
    if o['status'] == 'completed':
        o['output'] = got
    elif o['status'] == 'error':
        e = st.get('error')
        o['error'] = e['message'] if isinstance(e, dict) and isinstance(e.get('message'), str) else (e if isinstance(e, str) else got or 'error')
    o['metadata'] = {k: md[k] for k in ('exit', 'diff', 'filediff') if k in md}
    return {'type': 'tool', 'tool': it['name'] if isinstance(it.get('name'), str) else '', 'callID': it['id'] if isinstance(it.get('id'), str) else '', 'state': o}
def v2rows(m):
    # (A message of 2's, (id, created, updated, data, type, seq): its rows
    # as 1's, (updated, 0 or 1, id, line), the message's first.)
    try:
        d = json.loads(m[3])
    except ValueError:
        d = {}
    if not isinstance(d, dict):
        d = {}
    t = d['time'] if isinstance(d.get('time'), dict) else {}
    o = {'role': m[4], 'time': {'created': num(t.get('created')) or m[1]}}
    held = []
    up = m[2]  # (when it was last written: a part of it written after it, then)
    items = d.get('content') or []
    if P2 and m[4] == 'assistant' and not items:
        items = []
        for pr in c.execute('select data, time_updated from session_part where session_id = ? and message_id = ? order by ordinal', (sid, m[0])):
            try:
                items.append(json.loads(pr[0]))
            except ValueError:
                items.append({})
            up = max(up, num(pr[1]))
    if m[4] == 'user':
        if isinstance(d.get('text'), str):
            held.append({'type': 'text', 'text': d['text']})
        for f in d.get('files') or []:
            mime = (f.get('mime') or f.get('mediaType')) if isinstance(f, dict) else None
            if isinstance(mime, str):
                held.append({'type': 'file', 'mime': mime[:100]})
    else:
        if num(t.get('completed')):
            o['time']['completed'] = t['completed']
        md = d.get('model')
        if isinstance(md, dict):
            if isinstance(md.get('id'), str): o['modelID'] = md['id'][:200]
            if isinstance(md.get('providerID'), str): o['providerID'] = md['providerID'][:200]
            if isinstance(md.get('variant'), str): o['variant'] = md['variant'][:64]
        if isinstance(d.get('agent'), str): o['agent'] = d['agent'][:64]
        if isinstance(d.get('finish'), str): o['finish'] = d['finish'][:64]
        if isinstance(d.get('tokens'), dict): o['tokens'] = d['tokens']
        e = d.get('error')
        if isinstance(e, dict):
            if e.get('type') == 'aborted':
                o['error'] = {'name': 'MessageAbortedError'}
            else:
                o['error'] = {'name': str(e.get('type') or 'error')[:200], 'data': {'message': cut(str(e.get('message') or ''), 8192)}}
                if isinstance(e.get('statusCode'), int): o['error']['data']['statusCode'] = e['statusCode']
        for it in items:
            if not isinstance(it, dict):
                continue
            k = it.get('type')
            if k in ('text', 'reasoning'):
                held.append({'type': k, 'text': it['text'] if isinstance(it.get('text'), str) else ''})
            elif k == 'tool':
                held.append(v2tool(it))
            else:
                held.append({'type': 'other'})  # (kept in its place: what follows keeps its number)
    o['np'] = len(held)  # (in what it says too: written over in the same millisecond, fewer, it is read again)
    rows = [(up, 0, m[0], line({'k': 'm', 'id': m[0], 'c': m[1], 'u': up, 'o': m[5], 'np': len(held), 'd': json.dumps(o, ensure_ascii=False, separators=(',', ':'))}))]
    for i, h in enumerate(held):
        pid = 'prt_' + m[0][4:] + '%04d' % i
        d = slim(json.dumps(h, ensure_ascii=False))
        if d is not None:
            rows.append((up, 1, pid, line({'k': 'p', 'id': pid, 'm': m[0], 'c': m[1], 'u': up, 'd': d})))
    return rows
V2M = "select id, time_created, time_updated, data, type, seq from session_message where type in ('user', 'assistant') and "
def inbox():
    # (What was sent while it worked, not taken in yet: all of it, each look.)
    q = []
    for i in c.execute("select id, time_created, payload from session_inbox where session_id = ? and type = 'user' order by time_created, id limit 20", (sid,)):
        try:
            p = json.loads(i[2])
        except ValueError:
            p = {}
        q.append({'id': i[0], 'c': i[1], 't': cut(p['text'], 16384) if isinstance(p, dict) and isinstance(p.get('text'), str) else ''})
    out.write(line({'k': 'q', 'q': q}))
if mode == 'since':
    # (From cursor: all rows written in its millisecond and after; or, where
    # the last look stopped for want of room in one millisecond (ck, cid),
    # those after the last it printed.)
    cur, ck, cid = int(sys.argv[4]), int(sys.argv[5]), sys.argv[6]
    if len(sys.argv) > 9 and sys.argv[8]:
        # (Messages deleted since the last look: what /undo took back, once
        # the next was sent. Counted, and named where the count is not the
        # one known, or always while /undo's state is on: known is -1.)
        fc, fid, known = int(sys.argv[7]), sys.argv[8], int(sys.argv[9])
        w = 'session_id = ? and (time_created > ? or (time_created = ? and id >= ?)) and time_created <= ?'
        a = (sid, fc, fc, fid, cur)
        mt = "session_message where type in ('user', 'assistant') and " if V2 else 'message where '
        if known < 0 or c.execute('select count(*) from ' + mt + w, a).fetchone()[0] != known:
            out.write(line({'k': 'ids', 'u': cur, 'ids': [m[0] for m in c.execute('select id from ' + mt + w, a)]}))
    if V2:
        if P2:
            # (A message whose parts were written since, itself not: read too.)
            q = c.execute(V2M + 'session_id = ? and (time_updated >= ? or id in (select message_id from session_part where session_id = ? and time_updated >= ?))', (sid, cur, sid, cur)).fetchall()
        else:
            q = c.execute(V2M + 'session_id = ? and time_updated >= ?', (sid, cur)).fetchall()
        rows = [r for m in q for r in v2rows(m)]
        inbox()
    else:
        rows = [(m[2], 0, m[0], mrow(m)) for m in c.execute('select id, time_created, time_updated, data from message where session_id = ? and time_updated >= ?', (sid, cur))]
        rows += [(p[3], 1, p[0], prow(p)) for p in c.execute('select id, message_id, time_created, time_updated, data from part where session_id = ? and time_updated >= ?', (sid, cur))]
    rows.sort()
    if cid:
        rows = [r for r in rows if (r[0], r[1], r[2]) > (cur, ck, cid)]
    size, last, cut = 0, None, False
    for r in rows:
        n = len(r[3].encode())
        if n > BUDGET:
            last = r; continue  # (a row too long to send at all: passed over)
        if size + n > BUDGET:
            cut = True
            break
        out.write(r[3]); size += n; last = r
    top = max([cur] + [r[0] for r in rows])
    if cut or (cid and top == cur):
        # (Within a millisecond still: on from the last row read in it, not
        # all of it again.)
        last = last or (cur, ck, cid)
        out.write(line({'k': 'cur', 'u': last[0], 'ck': last[1], 'cid': last[2]}))
    else:
        out.write(line({'k': 'cur', 'u': top}))
    sys.exit()
if mode == 'tail':
    n = int(sys.argv[4])
    if V2:
        q = c.execute(V2M + 'session_id = ? order by time_created desc, id desc limit ?', (sid, n))
    else:
        q = c.execute('select id, time_created, time_updated, data from message where session_id = ? order by time_created desc, id desc limit ?', (sid, n))
    if V2:
        inbox()
else:
    n = int(sys.argv[6])
    fc, fid = int(sys.argv[4]), sys.argv[5]
    if V2:
        q = c.execute(V2M + 'session_id = ? and (time_created < ? or (time_created = ? and id < ?)) order by time_created desc, id desc limit ?', (sid, fc, fc, fid, n))
    else:
        q = c.execute('select id, time_created, time_updated, data from message where session_id = ? and (time_created < ? or (time_created = ? and id < ?)) order by time_created desc, id desc limit ?', (sid, fc, fc, fid, n))
took, size, cur = [], 0, 0
for m in q.fetchall():
    if V2:
        rs = v2rows(m)
        ls, k = [rs[0][3]], 0
        parts = [r[3] for r in rs[1:]]
    else:
        ls, k = [mrow(m)], 0
        parts = (prow(p) for p in c.execute('select id, message_id, time_created, time_updated, data from part where message_id = ? order by id', (m[0],)))
    for l in parts:
        if not took and k + len(l.encode()) > BUDGET:
            break  # (one message alone more than there is room for: what fits of it)
        ls.append(l); k += len(l.encode())
    k += len(ls[0].encode())
    if took and size + k > BUDGET:
        break
    took.append((m, ls)); size += k
took.reverse()
if took:
    f = took[0][0]
    out.write(line({'k': 'floor', 'c': f[1], 'id': f[0]}))
    mt = "session_message where type in ('user', 'assistant') and " if V2 else 'message where '
    left = c.execute('select count(*) from ' + mt + 'session_id = ? and (time_created < ? or (time_created = ? and id < ?))', (sid, f[1], f[1], f[0])).fetchone()[0]
else:
    left = 0
out.write(line({'k': 'older', 'n': left}))
for m, ls in took:
    for l in ls:
        out.write(l)
    cur = max(cur, m[2], *[int(json.loads(l)['u']) for l in ls if l])
out.write(line({'k': 'cur', 'u': cur}))
`

// ocQueryCommand: fixed, the database's path (one locating found open by
// an OpenCode of the user's), the mode and its validated arguments.
func ocQueryCommand(db, mode string, args ...string) string {
	sh := `command -v python3 >/dev/null 2>&1 || { printf '{"k":"nopy"}\n'; exit 0; }
exec python3 -c ` + sshx.QuoteShell(ocQueryScript) + ` "$@"`
	cmd := "sh -c " + sshx.QuoteShell(sh) + " corral " + sshx.QuoteShell(db) + " " + sshx.QuoteShell(mode)
	for _, a := range args {
		cmd += " " + sshx.QuoteShell(a)
	}
	return cmd
}

// ocTitleFromPane extracts the session title OpenCode writes to its terminal
// title ("OC | <title>"). Generic placeholder titles and control characters
// are rejected so ambiguous or brand-new sessions fall through safely.
func ocTitleFromPane(raw string) (string, bool) {
	if !strings.HasPrefix(raw, "OC | ") {
		return "", false
	}
	title := strings.TrimSpace(strings.TrimPrefix(raw, "OC | "))
	if title == "" || strings.ContainsAny(title, "\r\n\x00") || len(title) > 256 {
		return "", false
	}
	switch title {
	case "OpenCode", "New session":
		return "", false
	}
	return title, true
}

func ocPaneTitleFromHerdrSnap(snap *herdr.Snapshot, pane, cwd string) (string, bool) {
	if snap == nil || pane == "" {
		return "", false
	}
	var target herdr.Pane
	found := false
	for _, list := range [][]herdr.Pane{snap.Agents, snap.Panes} {
		for _, hp := range list {
			if hp.ID == pane {
				target, found = hp, true
				break
			}
		}
		if found {
			break
		}
	}
	if !found {
		return "", false
	}
	title, ok := ocTitleFromPane(target.Title)
	if !ok {
		return "", false
	}
	// Reject if another OpenCode pane in the same folder displays the exact same title.
	seenPanes := map[string]bool{pane: true}
	for _, list := range [][]herdr.Pane{snap.Agents, snap.Panes} {
		for _, hp := range list {
			if hp.ID == "" || seenPanes[hp.ID] {
				continue
			}
			seenPanes[hp.ID] = true
			if merged, ok := herdrPaneSnapshot(snap, hp.ID); ok {
				hp = merged
			}
			if hpCwd := hp.WorkCwd(); hpCwd != cwd && hpCwd != "" {
				continue
			}
			if other, ok := ocTitleFromPane(hp.Title); ok && other == title {
				return "", false
			}
		}
	}
	return title, true
}

func (s *Server) ocPaneTitleWithHerdrSnap(sess *term.Session, pane, cwd string, l convoLocated, liveSnap *herdr.Snapshot) (string, bool) {
	if sess.CurrentPersistence() == "herdr" {
		snap := liveSnap
		if snap == nil {
			var ok bool
			snap, ok = s.herdrSocks.snapshotOf(sess.ID)
			if !ok || snap == nil {
				return "", false
			}
		}
		return ocPaneTitleFromHerdrSnap(snap, pane, cwd)
	}
	if sess.CurrentPersistence() == "tmux" {
		if pane != "" && l.paneTitle != "" {
			return ocTitleFromPane(l.paneTitle)
		}
		if pane == "" || pane == l.tmuxActive {
			return ocTitleFromPane(l.tmuxTitle)
		}
	}
	return "", false
}

// ocSessionOf is the session the OpenCode p runs in pane is at: what
// herdr says of the pane, else an unambiguous "OC | <title>" match in its
// database, else the latest begun where it runs since it started;
// convoNoSession while it has none (a new one, nothing sent yet).
// why, where it cannot be told: convoNoReader (no python3 on the host), or
// convoNotTold (another OpenCode of the user's runs in the same place, and
// neither herdr nor a unique pane title disambiguates them).
// l is what locating found of the host's processes.
func (s *Server) ocSessionOf(ctx context.Context, sess *term.Session, p *convoProc, pane string, l convoLocated) (sid, why string, err error) {
	return s.ocSessionOfInteractive(ctx, sess, p, pane, l, false)
}

func (s *Server) ocSessionOfInteractive(ctx context.Context, sess *term.Session, p *convoProc, pane string, l convoLocated, interactive bool) (sid, why string, err error) {
	return s.ocSessionOfInteractiveWithHerdrSnap(ctx, sess, p, pane, l, nil, interactive)
}

func (s *Server) ocSessionOfInteractiveWithHerdrSnap(ctx context.Context, sess *term.Session, p *convoProc, pane string, l convoLocated, liveSnap *herdr.Snapshot, interactive bool) (sid, why string, err error) {
	// (OpenCode 2's: herdr is told by its background service, as the pane
	// that began it — another's session, maybe: not taken.)
	if sess.CurrentPersistence() == "herdr" && !p.ocService {
		if v := s.herdrSocks.sid(sess.ID, pane); ocSessionID.MatchString(v) {
			return v, "", nil
		}
	}
	if p.cwd == "" || strings.ContainsAny(p.cwd, "\n\x00") {
		return convoNoSession, "", nil
	}
	// (Its database not told — of several servers, which it talks to not
	// seen —: none of its sessions is, nor that of another where it runs.)
	if p.log == "" {
		return convoNoSession, convoNotTold, nil
	}
	key := strconv.FormatInt(sess.HostID, 10) + "\x00" + p.cwd
	contested := false
	for _, q := range l.procs {
		// (Another where it runs, of the same database or of one not told:
		// a database of its own, its sessions are not these.)
		if q.agent == "opencode" && q.pid != p.pid && q.cwd == p.cwd && (q.log == "" || q.log == p.log) {
			contested = true
			s.ocContested.note(key, true)
			break
		}
	}
	// Try exact terminal title ("OC | <title>") disambiguation first: works
	// both when two OpenCode 2 panes share a directory and when a single pane
	// resumed an older session whose time_updated predates p.started.
	var await time.Duration
	if interactive {
		await = 2 * time.Second
	}
	if title, ok := s.ocPaneTitleWithHerdrSnap(sess, pane, p.cwd, l, liveSnap); ok {
		res, qerr := sshx.Exec(ctx, sess.Client(), ocQueryCommand(p.log, "find_title", p.cwd, title), 4096, sshx.ExecOptions{Interactive: interactive, AwaitSlot: await})
		out := res.Out
		if errors.Is(qerr, sshx.ErrBusy) {
			return convoNoSession, "", qerr
		}
		if qerr == nil {
			var r struct {
				K  string `json:"k"`
				ID string `json:"id"`
			}
			if json.Unmarshal(bytes.TrimSpace(out), &r) == nil {
				if r.K == "nopy" {
					return convoNoSession, convoNoReader, nil
				}
				if r.K == "nosqlite" {
					return convoNoSession, convoNoSQLite, nil
				}
				if r.K == "sid" && ocSessionID.MatchString(r.ID) {
					return r.ID, "", nil
				}
			}
		}
	}
	if contested {
		return convoNoSession, convoNotTold, nil
	}
	since := p.started - 2000 // (the host's clock, read twice)
	if p.started <= 0 {
		since = 0
	}
	// (Another was there till lately: what was written before it went may
	// be its own. Only what is written since; just gone, nothing yet: when
	// is read off the host.)
	ended, justEnded, seen := s.ocContested.note(key, false)
	since = max(since, ended)
	res, qerr := sshx.Exec(ctx, sess.Client(), ocQueryCommand(p.log, "find", p.cwd, strconv.FormatInt(since, 10)), 4096, sshx.ExecOptions{Interactive: interactive, AwaitSlot: await})
	out := res.Out
	if qerr != nil {
		return convoNoSession, "", qerr
	}
	var r struct {
		K   string `json:"k"`
		ID  string `json:"id"`
		Now int64  `json:"now"`
	}
	switch {
	case json.Unmarshal(bytes.TrimSpace(out), &r) != nil:
		return convoNoSession, "", nil
	case r.K == "nopy":
		return convoNoSession, convoNoReader, nil
	case r.K == "nosqlite":
		return convoNoSession, convoNoSQLite, nil
	case justEnded:
		if r.Now > 0 {
			s.ocContested.ended(key, r.Now, seen)
		}
		return convoNoSession, "", nil
	case r.K != "sid" || !ocSessionID.MatchString(r.ID):
		return convoNoSession, "", nil
	}
	return r.ID, "", nil
}

// ocContests: the folders where two OpenCodes of a user ran at once (by
// host and folder): while they do, and when that was seen to end, by the
// host's own clock (what the database's times are by). Kept for the
// gateway's life: a session left by one that went is never taken for the
// other's, however long after.
type ocContests struct {
	mu sync.Mutex
	m  map[string]ocContest
}

type ocContest struct {
	open  bool
	ended int64 // (unix ms, the host's clock; 0 until it is read)
	seen  int64 // (each time it is seen contested: an end read before that is not its end)
}

func (c *ocContests) isOpen(key string) bool {
	if c == nil || key == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.m[key].open
}

// note says the folder is contested now, or not; it returns when the last
// contest there ended (0: none), and open, it has just ended and when is to
// be read off the host (see ended), as of seen.
func (c *ocContests) note(key string, now bool) (ended int64, open bool, seen int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]ocContest{}
	}
	e, ok := c.m[key]
	if now {
		c.m[key] = ocContest{open: true, seen: e.seen + 1}
		return 0, false, 0
	}
	if !ok {
		return 0, false, 0
	}
	return e.ended, e.open, e.seen
}

// ended says when the contest there, as of seen, was seen to end, by the
// host's clock. (Contested again since: not this one's end.)
func (c *ocContests) ended(key string, at, seen int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.m[key]; ok && e.open && e.seen == seen {
		c.m[key] = ocContest{ended: at, seen: e.seen}
	}
}

func (c *ocContests) forgetHost(hostID int64) {
	if c == nil || hostID <= 0 {
		return
	}
	prefix := strconv.FormatInt(hostID, 10) + "\x00"
	c.mu.Lock()
	defer c.mu.Unlock()
	for k := range c.m {
		if strings.HasPrefix(k, prefix) {
			delete(c.m, k)
		}
	}
}

// readOpenCodeWithCtx reads what is new of the session st is of: at first its last
// ocTail messages, then the rows written since the last look.
func (s *Server) readOpenCodeWithCtx(parentCtx context.Context, sess *term.Session, st *convoState, interactive bool) error {
	if !ocSessionID.MatchString(st.sid) {
		return nil
	}
	if st.size < 0 {
		return s.ocReadCtx(parentCtx, sess, st, "tail", true, strconv.Itoa(ocTail))
	}
	args := []string{strconv.FormatInt(st.ocCursor, 10), strconv.Itoa(st.ocCursorK), st.ocCursorID}
	// (With the first message read and how many of those read are made
	// before the cursor: what was deleted since is told.)
	if oc, ok := st.parser.(*convo.OpenCode); ok {
		if fc, fid, ok := oc.Floor(); ok && ocMessageID.MatchString(fid) {
			args = append(args, strconv.FormatInt(fc, 10), fid, strconv.Itoa(oc.KnownBefore(st.ocCursor)))
		}
	}
	return s.ocReadCtx(parentCtx, sess, st, "since", interactive, args...)
}

// readOlderOpenCodeCtx reads in the messages before the first read.
func (s *Server) readOlderOpenCodeCtx(parentCtx context.Context, sess *term.Session, st *convoState) error {
	oc, ok := st.parser.(*convo.OpenCode)
	if !st.older || !ok || oc.Trimmed() || !ocSessionID.MatchString(st.sid) {
		return nil
	}
	fc, fid, ok := oc.Floor()
	if !ok || !ocMessageID.MatchString(fid) {
		return nil
	}
	return s.ocReadCtx(parentCtx, sess, st, "older", true, strconv.FormatInt(fc, 10), fid, strconv.Itoa(ocTail))
}

// ocMessageID: an OpenCode message's id; ocRowID: a message's or a part's.
var (
	ocMessageID = regexp.MustCompile(`^msg_[A-Za-z0-9]{8,64}$`)
	ocRowID     = regexp.MustCompile(`^(msg|prt)_[A-Za-z0-9]{8,64}$`)
)

func (s *Server) ocExec(ctx context.Context, sess *term.Session, db, mode string, maxBytes int, interactive bool, args ...string) ([]byte, error) {
	if sess == nil || sess.Client() == nil {
		return nil, errors.New("no ssh client")
	}
	var await time.Duration
	if interactive {
		await = 2 * time.Second
	}
	res, err := sshx.Exec(ctx, sess.Client(), ocQueryCommand(db, mode, args...), maxBytes, sshx.ExecOptions{Interactive: interactive, AwaitSlot: await})
	return res.Out, err
}

// ocCallCheck runs the read-only SQLite `callcheck` subcommand against db for
// (sid, wantCallID) and decodes the compact OpenCodeCallCheckSnapshot.
func (s *Server) ocCallCheck(ctx context.Context, sess *term.Session, db, sid, wantCallID string) (convo.OpenCodeCallCheckSnapshot, error) {
	if strings.TrimSpace(db) == "" || !ocSessionID.MatchString(sid) {
		return convo.OpenCodeCallCheckSnapshot{}, errors.New("invalid opencode callcheck args")
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	args := []string{sid}
	if wantCallID != "" {
		args = append(args, wantCallID)
	}
	out, err := s.ocExec(cctx, sess, db, "callcheck", 512<<10, true, args...)
	if err != nil {
		return convo.OpenCodeCallCheckSnapshot{}, err
	}
	var raw struct {
		K string `json:"k"`
		convo.OpenCodeCallCheckSnapshot
	}
	trimmed := bytes.TrimSpace(out)
	if len(trimmed) == 0 {
		return convo.OpenCodeCallCheckSnapshot{}, errors.New("empty opencode callcheck output")
	}
	if idx := bytes.IndexByte(trimmed, '\n'); idx >= 0 {
		trimmed = trimmed[:idx]
	}
	if err := json.Unmarshal(trimmed, &raw); err != nil {
		return convo.OpenCodeCallCheckSnapshot{}, err
	}
	if raw.K == "nopy" || raw.K == "nosqlite" {
		return convo.OpenCodeCallCheckSnapshot{}, errors.New(raw.K)
	}
	if raw.K != "cc" {
		return convo.OpenCodeCallCheckSnapshot{}, errors.New("unexpected opencode callcheck response")
	}
	return raw.OpenCodeCallCheckSnapshot, nil
}

type ocZeroCheckResp struct {
	K        string `json:"k"`
	Found    bool   `json:"found"`
	Msgs     int    `json:"msgs"`
	Inbox    int    `json:"inbox"`
	Reverted bool   `json:"reverted"`
	Child    bool   `json:"child"`
	Created  int64  `json:"created"`
	Updated  int64  `json:"updated"`
	Now      int64  `json:"now"`
}

func parseOpenCodeZeroCheck(raw []byte, procStartedMS int64) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return false
	}
	if idx := bytes.IndexByte(trimmed, '\n'); idx >= 0 {
		trimmed = trimmed[:idx]
	}
	var resp ocZeroCheckResp
	if err := json.Unmarshal(trimmed, &resp); err != nil {
		return false
	}
	if resp.K != "zc" || !resp.Found || resp.Msgs != 0 || resp.Inbox != 0 || resp.Reverted || resp.Child {
		return false
	}
	if procStartedMS > 0 {
		if resp.Created <= 0 && resp.Updated <= 0 {
			return false
		}
		if resp.Created > 0 && resp.Created+5000 < procStartedMS {
			return false
		}
		if resp.Updated > 0 && resp.Updated+5000 < procStartedMS {
			return false
		}
	}
	return true
}

// verifyOpenCodeZeroTurnInitialSession checks OpenCode's SQLite store read-only
// via the reviewed ocExec call site (or initialSessionLogReaderHook in tests)
// to prove front.sid is a fresh top-level 0-message session created/updated no
// earlier than front.started - 5000ms.
func (s *Server) verifyOpenCodeZeroTurnInitialSession(ctx context.Context, sess *term.Session, front *convoProc) bool {
	if front == nil || !ocSessionID.MatchString(front.sid) || strings.TrimSpace(front.log) == "" {
		return false
	}
	initialSessionLogReaderMu.RLock()
	hook := initialSessionLogReaderHook
	initialSessionLogReaderMu.RUnlock()
	if hook != nil {
		raw, ok := hook(ctx, sess, "opencode", front.log)
		if !ok {
			return false
		}
		return parseOpenCodeZeroCheck(raw, front.started)
	}
	if sess == nil || sess.Client() == nil {
		return false
	}
	tctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, err := s.ocExec(tctx, sess, front.log, "zero_check", 4096, true, front.sid)
	if err != nil {
		return false
	}
	return parseOpenCodeZeroCheck(out, front.started)
}

func (s *Server) ocReadCtx(parentCtx context.Context, sess *term.Session, st *convoState, mode string, interactive bool, args ...string) error {
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	ctx, cancel := context.WithTimeout(parentCtx, convoReadLimit)
	defer cancel()
	interactive = interactive || mode == "older" || mode == "tail"
	out, err := s.ocExec(ctx, sess, st.log, mode, ocReadMax, interactive, append([]string{st.sid}, args...)...)
	if err != nil {
		return err
	}
	s.recordOpenCodeHostSeen(sess)
	var rows bytes.Buffer
	cursor, cursorK, cursorID := st.ocCursor, st.ocCursorK, st.ocCursorID
	var floorC int64
	floorID := ""
	for _, line := range bytes.Split(out, []byte("\n")) {
		var r struct {
			K   string `json:"k"`
			U   int64  `json:"u"`
			N   int64  `json:"n"`
			C   int64  `json:"c"`
			ID  string `json:"id"`
			CK  int    `json:"ck"`
			CID string `json:"cid"`
		}
		if len(line) == 0 || json.Unmarshal(line, &r) != nil {
			continue
		}
		switch r.K {
		case "nopy":
			st.reason, st.noReaderAt = convoNoReader, time.Now()
			return nil
		case "nosqlite":
			st.reason, st.noReaderAt = convoNoSQLite, time.Now()
			return nil
		case "cur":
			// (Stopped for want of room within a millisecond: on from the
			// last row printed in it.)
			if mode != "older" && (r.U > cursor || (r.U == cursor && r.CID != "")) && (r.CID == "" || ocRowID.MatchString(r.CID)) {
				cursor, cursorK, cursorID = r.U, r.CK, r.CID
			}
		case "floor":
			floorC, floorID = r.C, r.ID
		case "older":
			st.older = r.N > 0
		case "s", "m", "p", "ids", "q":
			rows.Write(line)
			rows.WriteByte('\n')
		}
	}
	// (The first message read, before what is fed: one before it, written
	// over meanwhile, is read back in its turn, not taken for new.)
	if mode == "older" {
		o := convo.NewOpenCode()
		if floorID != "" {
			o.SetFloor(floorC, floorID)
		}
		o.Feed(rows.Bytes())
		st.parser.Prepend(o)
	} else {
		if oc, ok := st.parser.(*convo.OpenCode); ok && floorID != "" {
			oc.SetFloor(floorC, floorID)
		}
		if rows.Len() > 0 {
			st.parser.Feed(rows.Bytes())
		}
		if mode == "since" && cursor > st.ocCursor {
			st.grewAt = time.Now() // (rows written since the last look; at first, not known)
		}
	}
	if st.size < 0 {
		st.size = 0 // (the first read made)
	}
	st.ocCursor, st.ocCursorK, st.ocCursorID, st.mtime = cursor, cursorK, cursorID, time.Now()
	if oc, ok := st.parser.(*convo.OpenCode); ok {
		st.status = oc.Status()
	}
	return nil
}
