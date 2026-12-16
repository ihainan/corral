package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/ihainan/corral/internal/sshx"
)

const (
	agentPreviewOutMax  = 128 << 10
	agentPreviewTimeout = 10 * time.Second
)

var previewHitLocRE = regexp.MustCompile(`^(?:off:[0-9]{1,14}|node:[0-9]{1,12}|msg:[A-Za-z0-9_.:-]{1,96})$`)

type agentPreviewMessage struct {
	Role      string `json:"role"`
	Text      string `json:"text"`
	IsHit     bool   `json:"is_hit,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

type agentPreviewResponse struct {
	ID            string                `json:"id"`
	Kind          string                `json:"kind"`
	Title         string                `json:"title,omitempty"`
	Dir           string                `json:"dir,omitempty"`
	Repo          string                `json:"repo,omitempty"`
	Worktree      string                `json:"worktree,omitempty"`
	DirExists     bool                  `json:"dir_exists"`
	Modified      int64                 `json:"modified,omitempty"`
	Turns         int                   `json:"turns,omitempty"`
	OmittedTurns  int                   `json:"omitted_turns,omitempty"`
	HasGap        bool                  `json:"has_gap,omitempty"`
	TailOnlyTools bool                  `json:"tail_only_tools,omitempty"`
	First         *agentPreviewMessage  `json:"first,omitempty"`
	Tail          []agentPreviewMessage `json:"tail,omitempty"`
	HitContext    []agentPreviewMessage `json:"hit_context,omitempty"`
	Found         bool                  `json:"found"`
}

type agentSessionsPreviewParams struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Dir    string `json:"dir,omitempty"`
	HitLoc string `json:"hit_loc,omitempty"`
}

// GET /api/sessions/{id}/agent-sessions/preview?kind=…&session=…&dir=…&hit_loc=…
func (s *Server) apiAgentSessionsPreview(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.runningSession(w, r)
	if !ok {
		return
	}
	kind := strings.TrimSpace(r.URL.Query().Get("kind"))
	sid := strings.TrimSpace(r.URL.Query().Get("session"))
	if !isSearchAgentKind(kind) {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid agent kind")
		return
	}
	validID := false
	switch kind {
	case "opencode":
		validID = ocSessionID.MatchString(sid)
	case "devin":
		validID = devinSessionID.MatchString(sid)
	default:
		validID = sessionUUID.MatchString(sid)
	}
	if !validID {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid session id")
		return
	}
	dir := strings.TrimSpace(r.URL.Query().Get("dir"))
	if dir != "" {
		var dirOK bool
		dir, dirOK = agentDir(dir)
		if !dirOK {
			writeErrorExtra(w, http.StatusBadRequest, "bad_folder", "a folder's full path (or one under ~/) is required", map[string]any{"reason": "format"})
			return
		}
	}
	hitLoc := strings.TrimSpace(r.URL.Query().Get("hit_loc"))
	if hitLoc != "" && !previewHitLocRE.MatchString(hitLoc) {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid hit_loc")
		return
	}

	params := agentSessionsPreviewParams{
		Kind:   kind,
		ID:     sid,
		Dir:    dir,
		HitLoc: hitLoc,
	}

	ctx, cancel := context.WithTimeout(r.Context(), agentPreviewTimeout)
	defer cancel()
	res, err := sshx.Exec(ctx, sess.Client(), agentSessionsPreviewCommand(params), agentPreviewOutMax, sshx.ExecOptions{
		Interactive: true,
		AwaitSlot:   2 * time.Second,
	})
	if errors.Is(err, sshx.ErrBusy) {
		writeSSHChannelsBusy(w)
		return
	}
	if err != nil {
		writeError(w, http.StatusBadGateway, "host_error", "the conversation preview could not be read")
		return
	}
	resp, errCode, parseErr := parseAgentPreviewResult(res.Out)
	if errCode == "no_python3" {
		writeError(w, http.StatusUnprocessableEntity, "no_python3", "python3 is not installed on this host")
		return
	}
	if parseErr != nil {
		writeError(w, http.StatusBadGateway, "parse_failed", "the conversation preview could not be parsed")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func parseAgentPreviewResult(out []byte) (agentPreviewResponse, string, error) {
	trimmed := strings.TrimSpace(string(out))
	if trimmed == "" {
		return agentPreviewResponse{}, "", errors.New("empty preview output")
	}
	var env struct {
		Error string `json:"error"`
		agentPreviewResponse
	}
	if err := json.Unmarshal([]byte(trimmed), &env); err != nil {
		return agentPreviewResponse{}, "", err
	}
	if env.Error == "no_python3" {
		return agentPreviewResponse{}, "no_python3", nil
	}
	if env.Error != "" {
		return agentPreviewResponse{}, env.Error, errors.New(env.Error)
	}
	r := env.agentPreviewResponse
	r.Title = clipText(strings.TrimSpace(r.Title), 120)
	if r.Dir != "" {
		if d, ok := agentDir(r.Dir); ok {
			r.Dir = d
		} else {
			r.Dir = ""
		}
	}
	if r.Repo != "" {
		if rp, ok := agentDir(r.Repo); ok {
			r.Repo = rp
		} else {
			r.Repo = ""
		}
	}
	r.Worktree = clipText(strings.TrimSpace(r.Worktree), 120)
	if r.First != nil {
		tx, cut := clipPreviewText(r.First.Text, 800, r.First.Truncated)
		r.First.Text = tx
		r.First.Truncated = r.First.Truncated || cut
		if r.First.Text == "" {
			r.First = nil
		}
	}
	cleanMsgs := func(in []agentPreviewMessage) []agentPreviewMessage {
		if len(in) == 0 {
			return nil
		}
		out := make([]agentPreviewMessage, 0, len(in))
		for _, m := range in {
			if m.Role != "user" && m.Role != "assistant" {
				continue
			}
			tx, cut := clipPreviewText(m.Text, 800, m.Truncated)
			if tx == "" {
				continue
			}
			out = append(out, agentPreviewMessage{
				Role:      m.Role,
				Text:      tx,
				IsHit:     m.IsHit,
				Truncated: m.Truncated || cut,
			})
		}
		return out
	}
	r.Tail = cleanMsgs(r.Tail)
	r.HitContext = cleanMsgs(r.HitContext)
	return r, "", nil
}

func clipPreviewText(s string, maxRunes int, alreadyTruncated bool) (string, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", false
	}
	rs := []rune(s)
	if alreadyTruncated && len(rs) == maxRunes+1 && rs[maxRunes] == '…' {
		return s, true
	}
	if len(rs) > maxRunes {
		return string(rs[:maxRunes]) + "…", true
	}
	return s, alreadyTruncated
}

func agentSessionsPreviewCommand(params agentSessionsPreviewParams) string {
	b, _ := json.Marshal(params)
	return "/bin/sh -c " + sshx.QuoteShell(agentSessionsSearchSh) + " corral " +
		sshx.QuoteShell(agentSessionsPreviewScript) + " " +
		sshx.QuoteShell(string(b))
}

const agentSessionsPreviewScript = pyHistoryCommon + `
try:
    cfg = json.loads(sys.argv[1] or '{}')
except Exception:
    cfg = {}

kind = (cfg.get('kind') or '').strip()
sid = (cfg.get('id') or '').strip()
hint_dir = norm_dir(cfg.get('dir') or '')
hit_loc = (cfg.get('hit_loc') or '').strip()

FULL_LIMIT = 1536 << 10   # 1.5 MiB: cheap to read in full (total always <= 2 MiB)
HEAD_LIMIT = 512 << 10    # 512 KiB
TAIL_LIMIT = 1024 << 10   # 1 MiB
HIT_WINDOW = 128 << 10    # 128 KiB before + 128 KiB after = 256 KiB

def clip_multiline_flag(s, n=800):
    if not isinstance(s, str):
        return '', False
    s = s.replace('\r\n', '\n').replace('\r', '\n')
    s = CTRL_RE.sub(' ', s)
    s = s.strip()
    if len(s) > n:
        return s[:n] + '…', True
    return s, False

def mk_msg(role, text, truncated=False, is_hit=None):
    d = {'role': role, 'text': text}
    if is_hit is not None:
        d['is_hit'] = bool(is_hit)
    if truncated:
        d['truncated'] = True
    return d

def clip_preview_msg(role, text, is_hit=None, n=800):
    t, cut = clip_multiline_flag(text, n)
    if not t:
        return None
    return mk_msg(role, t, cut, is_hit)

def merge_consecutive(msgs):
    out = []
    for role, text in msgs:
        t, t_cut = clip_multiline_flag(text, 800)
        if not t:
            continue
        if out and out[-1][0] == role:
            prev_t, prev_cut = out[-1][1], out[-1][2]
            if prev_cut:
                out[-1] = (role, prev_t, True)
            else:
                combined = prev_t + '\n\n' + t
                c_txt, c_cut = clip_multiline_flag(combined, 800)
                out[-1] = (role, c_txt, t_cut or c_cut)
        else:
            out.append((role, t, t_cut))
    return out

def take_last_turns(msgs, n_turns=3):
    if not msgs:
        return [], 0
    # Find indices where a user turn starts
    user_idxs = [i for i, m in enumerate(msgs) if m[0] == 'user']
    if not user_idxs:
        return msgs[-4:], 0
    if len(user_idxs) <= n_turns:
        return msgs[user_idxs[0]:], len(user_idxs)
    start = user_idxs[-n_turns]
    return msgs[start:], n_turns

def parse_jsonl_chunk(raw_bytes, base_off, ext_fn, drop_first_partial=False, kind_name=''):
    raw_objs = []
    pos = 0
    blen = len(raw_bytes)
    if drop_first_partial:
        nl = raw_bytes.find(b'\n')
        if nl < 0:
            return []
        pos = nl + 1
    retracted = set()
    while pos < blen:
        end = raw_bytes.find(b'\n', pos)
        if end < 0:
            end = blen
        line_b = raw_bytes[pos:end]
        line_off = base_off + pos
        pos = end + 1
        if not line_b or line_b[0] != 123:
            continue
        try:
            obj = json.loads(line_b.decode('utf-8', 'ignore'))
        except Exception:
            continue
        if isinstance(obj, dict):
            raw_objs.append((line_off, obj))
            if kind_name == 'claude':
                ru = obj.get('retractedMessageUuids')
                if isinstance(ru, list):
                    for u in ru:
                        if isinstance(u, str) and u:
                            retracted.add(u)
    msgs = []
    for line_off, obj in raw_objs:
        if retracted:
            uid = obj.get('uuid')
            if isinstance(uid, str) and uid in retracted:
                continue
        ext = ext_fn(obj)
        if ext:
            msgs.append((line_off, ext[0], ext[1]))
    return msgs

def preview_jsonl(fpath, ext_fn, title, cwd, modified):
    try:
        st = os.stat(fpath)
    except OSError:
        return None
    sz = st.st_size
    if not modified:
        modified = int(st.st_mtime * 1000)

    hit_off = -1
    if hit_loc.startswith('off:'):
        try:
            hit_off = int(hit_loc[4:])
        except ValueError:
            hit_off = -1

    first_msg = None
    tail_msgs = []
    hit_ctx = []
    turns = 0
    omitted = 0
    has_gap = False
    tail_only_tools = False

    if sz <= FULL_LIMIT:
        with open(fpath, 'rb') as f:
            raw = f.read(FULL_LIMIT)
        parsed = parse_jsonl_chunk(raw, 0, ext_fn, False, kind)
        if kind == 'claude' and (not title or not cwd):
            # Extract title/cwd from raw if missing
            ct, at, st_t = '', '', ''
            for ln in raw.decode('utf-8', 'ignore').splitlines():
                if not ln or ln[0] != '{':
                    continue
                try:
                    obj = json.loads(ln)
                except Exception:
                    continue
                if not cwd and not obj.get('isSidechain') and isinstance(obj.get('cwd'), str) and obj['cwd']:
                    cwd = norm_dir(obj['cwd'])
                typ = obj.get('type')
                if typ == 'custom-title' and isinstance(obj.get('customTitle'), str):
                    ct = clean(obj['customTitle'], 120) or ct
                elif typ == 'ai-title' and isinstance(obj.get('aiTitle'), str):
                    at = clean(obj['aiTitle'], 120) or at
                elif typ == 'summary' and isinstance(obj.get('summary'), str):
                    st_t = clean(obj['summary'], 120) or st_t
            if not title:
                title = ct or at or st_t

        # Hit context before merging so offset matches exact line
        if hit_off >= 0 and parsed:
            h_idx = -1
            for i, (off, r, tx) in enumerate(parsed):
                if off == hit_off:
                    h_idx = i
                    break
            if h_idx < 0:
                best_i, best_d = -1, 1 << 60
                for i, (off, r, tx) in enumerate(parsed):
                    d = abs(off - hit_off)
                    if d < best_d:
                        best_d, best_i = d, i
                if best_i >= 0 and best_d <= 4096:
                    h_idx = best_i
            if h_idx >= 0:
                for j in range(max(0, h_idx - 1), min(len(parsed), h_idx + 2)):
                    hm = clip_preview_msg(parsed[j][1], parsed[j][2], (j == h_idx))
                    if hm:
                        hit_ctx.append(hm)

        merged = merge_consecutive([(r, tx) for _, r, tx in parsed])
        user_idxs = [i for i, m in enumerate(merged) if m[0] == 'user']
        turns = len(user_idxs)
        if user_idxs:
            fm = merged[user_idxs[0]]
            first_msg = mk_msg('user', fm[1], fm[2])
        t_slice, t_turns = take_last_turns(merged, 3)
        if turns <= 3:
            # Show from beginning without duplicating first
            tail_msgs = [mk_msg(r, tx, cut) for r, tx, cut in t_slice]
            first_msg = None
            has_gap = False
            omitted = 0
        else:
            tail_msgs = [mk_msg(r, tx, cut) for r, tx, cut in t_slice]
            omitted = max(0, turns - t_turns - (1 if first_msg else 0))
            has_gap = omitted > 0
    else:
        with open(fpath, 'rb') as f:
            head_raw = f.read(HEAD_LIMIT)
            t_off = max(0, sz - TAIL_LIMIT)
            f.seek(t_off)
            tail_raw = f.read(TAIL_LIMIT)
            hit_raw = b''
            hit_base = 0
            if hit_off >= 0 and hit_off < sz:
                hit_base = max(0, hit_off - HIT_WINDOW)
                f.seek(hit_base)
                hit_raw = f.read(HIT_WINDOW * 2)

        head_parsed = parse_jsonl_chunk(head_raw, 0, ext_fn, False, kind)
        tail_parsed = parse_jsonl_chunk(tail_raw, t_off, ext_fn, t_off > 0, kind)
        if kind == 'claude' and (not title or not cwd):
            ct, at, st_t = '', '', ''
            for raw_b in (head_raw, tail_raw):
                for ln in raw_b.decode('utf-8', 'ignore').splitlines():
                    if not ln or ln[0] != '{':
                        continue
                    try:
                        obj = json.loads(ln)
                    except Exception:
                        continue
                    if not cwd and not obj.get('isSidechain') and isinstance(obj.get('cwd'), str) and obj['cwd']:
                        cwd = norm_dir(obj['cwd'])
                    typ = obj.get('type')
                    if typ == 'custom-title' and isinstance(obj.get('customTitle'), str):
                        ct = clean(obj['customTitle'], 120) or ct
                    elif typ == 'ai-title' and isinstance(obj.get('aiTitle'), str):
                        at = clean(obj['aiTitle'], 120) or at
                    elif typ == 'summary' and isinstance(obj.get('summary'), str):
                        st_t = clean(obj['summary'], 120) or st_t
            if not title:
                title = ct or at or st_t

        head_merged = merge_consecutive([(r, tx) for _, r, tx in head_parsed])
        for r, tx, cut in head_merged:
            if r == 'user':
                first_msg = mk_msg('user', tx, cut)
                break
        tail_merged = merge_consecutive([(r, tx) for _, r, tx in tail_parsed])
        t_slice, _ = take_last_turns(tail_merged, 3)
        tail_msgs = [mk_msg(r, tx, cut) for r, tx, cut in t_slice]
        has_gap = bool(first_msg and tail_msgs)
        tail_only_tools = bool(not tail_msgs and b'{' in tail_raw)

        if hit_raw and hit_off >= 0:
            hit_parsed = parse_jsonl_chunk(hit_raw, hit_base, ext_fn, hit_base > 0, kind)
            h_idx = -1
            for i, (off, r, tx) in enumerate(hit_parsed):
                if off == hit_off:
                    h_idx = i
                    break
            if h_idx < 0:
                best_i, best_d = -1, 1 << 60
                for i, (off, r, tx) in enumerate(hit_parsed):
                    d = abs(off - hit_off)
                    if d < best_d:
                        best_d, best_i = d, i
                if best_i >= 0 and best_d <= 4096:
                    h_idx = best_i
            if h_idx >= 0:
                for j in range(max(0, h_idx - 1), min(len(hit_parsed), h_idx + 2)):
                    hm = clip_preview_msg(hit_parsed[j][1], hit_parsed[j][2], (j == h_idx))
                    if hm:
                        hit_ctx.append(hm)

    if not cwd:
        cwd = hint_dir
    if not title and first_msg:
        title = clean(first_msg['text'], 120)
    elif not title and tail_msgs:
        title = clean(tail_msgs[0]['text'], 120)
    repo, wt = resolve_repo(cwd) if cwd else ('', '')
    return {
        'found': True, 'id': sid, 'kind': kind, 'title': title, 'dir': cwd,
        'repo': repo, 'worktree': wt, 'dir_exists': bool(cwd and os.path.isdir(cwd)),
        'modified': modified, 'turns': turns, 'omitted_turns': omitted, 'has_gap': has_gap,
        'tail_only_tools': tail_only_tools,
        'first': first_msg, 'tail': tail_msgs, 'hit_context': hit_ctx,
    }

def main():
    if kind == 'claude':
        fpath = ''
        best_mt = -1
        for cfg_dir in claude_config_dirs():
            for cand in glob.glob(os.path.join(cfg_dir, 'projects', '*', sid + '.jsonl')):
                if os.path.isfile(cand):
                    try:
                        mt = int(os.stat(cand).st_mtime)
                    except OSError:
                        mt = 0
                    if fpath == '' or mt > best_mt:
                        fpath = cand
                        best_mt = mt
        if not fpath:
            return {'found': False, 'id': sid, 'kind': kind, 'dir': hint_dir, 'dir_exists': bool(hint_dir and os.path.isdir(hint_dir))}
        res = preview_jsonl(fpath, extract_claude_line, '', hint_dir, 0)
        return res or {'found': False, 'id': sid, 'kind': kind}

    if kind == 'codex':
        title, cwd, modified, fpath = '', hint_dir, 0, ''
        best_key = None
        for home in codex_homes():
            h_title, h_cwd, h_mod, h_path = '', hint_dir, 0, ''
            db_path = find_codex_db(home)
            if sqlite3 is not None and os.path.isfile(db_path):
                con = None
                try:
                    con = sqlite3.connect('file:' + urllib.parse.quote(db_path) + '?mode=ro', uri=True, timeout=2)
                    cols = {r[1] for r in con.execute('PRAGMA table_info(threads)')}
                    sel = ['id', 'cwd']
                    for cname, expr in (
                        ('name', 'substr(name, 1, 256)'),
                        ('title', 'substr(title, 1, 256)'),
                        ('first_user_message', 'substr(first_user_message, 1, 300)'),
                        ('updated_at', 'updated_at'),
                        ('updated_at_ms', 'updated_at_ms'),
                        ('recency_at', 'recency_at'),
                        ('rollout_path', 'rollout_path'),
                    ):
                        sel.append(expr if cname in cols else 'NULL')
                    row = con.execute('SELECT ' + ', '.join(sel) + ' FROM threads WHERE id = ?', (sid,)).fetchone()
                    if row:
                        h_cwd = norm_dir(row[1]) or h_cwd
                        h_title = clean(row[2], 120) or clean(row[3], 120) or clean(row[4], 120)
                        h_mod = to_ms(row[6]) or to_ms(row[7]) or to_ms(row[5])
                        if isinstance(row[8], str) and os.path.isfile(row[8]):
                            h_path = row[8]
                except sqlite3.Error:
                    pass
                finally:
                    if con is not None:
                        try:
                            con.close()
                        except Exception:
                            pass
            if not h_path:
                for cand in glob.glob(os.path.join(home, 'sessions', '*', '*', '*', 'rollout-*-' + sid + '.jsonl')):
                    if os.path.isfile(cand):
                        h_path = cand
                        break
            if not h_path and not h_title and h_mod == 0:
                continue
            f_mt = -1
            if h_path:
                try:
                    f_mt = int(os.stat(h_path).st_mtime)
                except OSError:
                    f_mt = 0
            cand_key = (1 if h_path else 0, f_mt, h_mod)
            if best_key is None or cand_key > best_key:
                best_key = cand_key
                title, cwd, modified, fpath = h_title, h_cwd, h_mod, h_path
        if not fpath:
            repo, wt = resolve_repo(cwd) if cwd else ('', '')
            return {
                'found': bool(title or cwd), 'id': sid, 'kind': kind, 'title': title, 'dir': cwd,
                'repo': repo, 'worktree': wt, 'dir_exists': bool(cwd and os.path.isdir(cwd)), 'modified': modified,
            }
        res = preview_jsonl(fpath, extract_codex_line, title, cwd, modified)
        return res or {'found': False, 'id': sid, 'kind': kind}

    if kind == 'agy':
        title, cwd, modified = '', hint_dir, 0
        db_path = agy_db_path()
        if sqlite3 is not None and os.path.isfile(db_path):
            con = None
            try:
                con = sqlite3.connect('file:' + urllib.parse.quote(db_path) + '?mode=ro', uri=True, timeout=2)
                row = con.execute('SELECT title, preview, last_modified_time, workspace_uris FROM conversation_summaries WHERE conversation_id = ?', (sid,)).fetchone()
                if row:
                    title = clean(row[0], 120) or clean(row[1], 120)
                    modified = parse_iso_ms(row[2])
                    if not cwd and row[3]:
                        try:
                            uris = json.loads(row[3])
                            for u in uris:
                                nd = norm_dir(u)
                                if nd:
                                    cwd = nd
                                    break
                        except Exception:
                            pass
            except sqlite3.Error:
                pass
            finally:
                if con is not None:
                    try:
                        con.close()
                    except Exception:
                        pass
        fpath = agy_transcript_path(sid)
        if not fpath:
            repo, wt = resolve_repo(cwd) if cwd else ('', '')
            return {
                'found': bool(title or cwd), 'id': sid, 'kind': kind, 'title': title, 'dir': cwd,
                'repo': repo, 'worktree': wt, 'dir_exists': bool(cwd and os.path.isdir(cwd)), 'modified': modified,
            }
        res = preview_jsonl(fpath, extract_agy_line, title, cwd, modified)
        return res or {'found': False, 'id': sid, 'kind': kind}

    if kind == 'devin':
        db_path = devin_db_path()
        if sqlite3 is None or not os.path.isfile(db_path):
            return {'found': False, 'id': sid, 'kind': kind, 'dir': hint_dir, 'dir_exists': bool(hint_dir and os.path.isdir(hint_dir))}
        con = None
        try:
            con = sqlite3.connect('file:' + urllib.parse.quote(db_path) + '?mode=ro', uri=True, timeout=2)
            row = con.execute('SELECT working_directory, title, last_activity_at FROM sessions WHERE id = ?', (sid,)).fetchone()
            if not row:
                return {'found': False, 'id': sid, 'kind': kind}
            cwd = norm_dir(row[0]) or hint_dir
            title = clean(row[1], 120)
            modified = to_ms(row[2])
            chain = devin_chain_nodes(con, sid)
            PREVIEW_MAX_BYTES = 2 << 20
            total_bytes = [0]
            def load_devin_node(nid):
                r = con.execute(
                    'SELECT CASE WHEN length(CAST(chat_message AS BLOB)) <= 1048576 THEN chat_message ELSE NULL END '
                    'FROM message_nodes WHERE session_id = ? AND node_id = ?',
                    (sid, nid),
                ).fetchone()
                if not r or not isinstance(r[0], str):
                    return (None, 0)
                raw = r[0]
                blen = len(raw.encode('utf-8', 'ignore'))
                total_bytes[0] += blen
                try:
                    m = json.loads(raw)
                except Exception:
                    return (None, blen)
                return (extract_devin_msg(m), blen)

            # Read first user message from head of chain (bounded).
            first_msg = None
            first_nid = None
            for nid in chain[:200]:
                if total_bytes[0] >= (512 << 10):
                    break
                ext, _ = load_devin_node(nid)
                if ext and ext[0] == 'user':
                    first_msg = clip_preview_msg('user', ext[1])
                    first_nid = nid
                    break

            # Read true tail from END of chain backwards with hard message & byte caps
            # regardless of whether visible text has been seen yet.
            TAIL_MAX_MSGS = 120
            TAIL_MAX_BYTES = (1024 << 10) if hit_loc.startswith('node:') else (1536 << 10)
            tail_rev = []
            tail_nids = set()
            tail_users = 0
            tail_bytes = 0
            tail_scanned = 0
            scanned_all = True
            for nid in reversed(chain):
                if tail_scanned >= TAIL_MAX_MSGS or tail_bytes >= TAIL_MAX_BYTES or total_bytes[0] >= PREVIEW_MAX_BYTES:
                    scanned_all = False
                    break
                tail_scanned += 1
                ext, blen = load_devin_node(nid)
                tail_bytes += blen
                if ext:
                    tail_rev.append((nid, ext[0], ext[1]))
                    tail_nids.add(nid)
                    if ext[0] == 'user':
                        tail_users += 1
                        if tail_users >= 3 and len(chain) > len(tail_rev):
                            if first_nid is not None and first_nid not in tail_nids:
                                scanned_all = False
                                break
            tail_rev.reverse()
            tail_merged = merge_consecutive([(r, tx) for _, r, tx in tail_rev])
            t_slice, t_turns = take_last_turns(tail_merged, 3)

            hit_ctx = []
            if hit_loc.startswith('node:') and total_bytes[0] < PREVIEW_MAX_BYTES:
                try:
                    want_nid = int(hit_loc[5:])
                except ValueError:
                    want_nid = -1
                if want_nid >= 0:
                    try:
                        ci = chain.index(want_nid)
                    except ValueError:
                        ci = -1
                    if ci >= 0:
                        hit_ext, _ = load_devin_node(want_nid)
                        if hit_ext:
                            prev_ext = None
                            for pi in range(ci - 1, max(-1, ci - 60), -1):
                                if total_bytes[0] >= PREVIEW_MAX_BYTES:
                                    break
                                pe, _ = load_devin_node(chain[pi])
                                if pe:
                                    prev_ext = pe
                                    break
                            next_ext = None
                            for ni in range(ci + 1, min(len(chain), ci + 60)):
                                if total_bytes[0] >= PREVIEW_MAX_BYTES:
                                    break
                                ne, _ = load_devin_node(chain[ni])
                                if ne:
                                    next_ext = ne
                                    break
                            if prev_ext:
                                pm = clip_preview_msg(prev_ext[0], prev_ext[1], False)
                                if pm:
                                    hit_ctx.append(pm)
                            hm = clip_preview_msg(hit_ext[0], hit_ext[1], True)
                            if hm:
                                hit_ctx.append(hm)
                            if next_ext:
                                nm = clip_preview_msg(next_ext[0], next_ext[1], False)
                                if nm:
                                    hit_ctx.append(nm)

            turns = sum(1 for m in tail_merged if m[0] == 'user') if scanned_all else 0
            if scanned_all and turns <= 3:
                tail_msgs = [mk_msg(r, tx, cut) for r, tx, cut in t_slice]
                first_msg = None
                omitted, has_gap = 0, False
            else:
                tail_msgs = [mk_msg(r, tx, cut) for r, tx, cut in t_slice]
                omitted = max(0, turns - t_turns - (1 if first_msg else 0)) if turns else 0
                has_gap = bool(omitted > 0 or (not scanned_all and first_msg and tail_msgs and (first_nid not in tail_nids)))
            tail_only_tools = bool(tail_scanned > 0 and not tail_msgs)
            if not title and first_msg:
                title = clean(first_msg['text'], 120)
            repo, wt = resolve_repo(cwd) if cwd else ('', '')
            return {
                'found': True, 'id': sid, 'kind': kind, 'title': title, 'dir': cwd,
                'repo': repo, 'worktree': wt, 'dir_exists': bool(cwd and os.path.isdir(cwd)),
                'modified': modified, 'turns': turns, 'omitted_turns': omitted, 'has_gap': has_gap,
                'tail_only_tools': tail_only_tools,
                'first': first_msg, 'tail': tail_msgs, 'hit_context': hit_ctx,
            }
        except sqlite3.Error:
            return {'found': False, 'id': sid, 'kind': kind}
        finally:
            if con is not None:
                try:
                    con.close()
                except Exception:
                    pass

    if kind == 'opencode':
        db_path = opencode_db_path()
        if sqlite3 is None or not os.path.isfile(db_path):
            return {'found': False, 'id': sid, 'kind': kind, 'dir': hint_dir, 'dir_exists': bool(hint_dir and os.path.isdir(hint_dir))}
        con = None
        try:
            con = sqlite3.connect('file:' + urllib.parse.quote(db_path) + '?mode=ro', uri=True, timeout=2)
            tbls = {r[0] for r in con.execute("SELECT name FROM sqlite_master WHERE type IN ('table', 'view')")}
            is_v2 = False
            row = None
            if 'session_v2' in tbls:
                row = con.execute('SELECT directory, title, time_updated FROM session_v2 WHERE id = ?', (sid,)).fetchone()
                if row:
                    is_v2 = True
            if not row and 'session' in tbls:
                row = con.execute('SELECT directory, title, time_updated FROM session WHERE id = ?', (sid,)).fetchone()
            if not row:
                return {'found': False, 'id': sid, 'kind': kind}
            cwd = norm_dir(row[0]) or hint_dir
            title = clean(row[1], 120)
            modified = to_ms(row[2])
            rev_info = opencode_revert_info(con, sid, is_v2)
            has_p2 = is_v2 and ('session_part' in tbls)
            PREVIEW_MAX_BYTES = 2 << 20
            total_bytes = [0]

            def extract_oc_v2(mid, mtype, mdata, byte_cap):
                if not isinstance(mdata, str):
                    return ('', 0)
                blen = len(mdata.encode('utf-8', 'ignore'))
                total_bytes[0] += blen
                try:
                    dobj = json.loads(mdata)
                except Exception:
                    return ('', blen)
                if not isinstance(dobj, dict):
                    return ('', blen)
                texts = []
                if mtype == 'user':
                    if isinstance(dobj.get('text'), str) and dobj['text'].strip():
                        texts.append(dobj['text'].strip())
                else:
                    items = dobj.get('content') or []
                    if has_p2 and not items:
                        pcur = con.execute(
                            'SELECT CASE WHEN length(CAST(data AS BLOB)) <= 1048576 THEN data ELSE NULL END '
                            'FROM session_part WHERE session_id = ? AND message_id = ? ORDER BY ordinal',
                            (sid, mid),
                        )
                        try:
                            while total_bytes[0] < byte_cap:
                                prow = pcur.fetchone()
                                if prow is None:
                                    break
                                pdata = prow[0]
                                if isinstance(pdata, str):
                                    plen = len(pdata.encode('utf-8', 'ignore'))
                                    blen += plen
                                    total_bytes[0] += plen
                                    try:
                                        items.append(json.loads(pdata))
                                    except Exception:
                                        pass
                        finally:
                            pcur.close()
                    for it in items:
                        if isinstance(it, dict) and it.get('type') == 'text' and isinstance(it.get('text'), str) and it['text'].strip():
                            texts.append(it['text'].strip())
                return ('\n'.join(texts), blen)

            def extract_oc_v1(mid, mdata, byte_cap):
                blen = len(mdata.encode('utf-8', 'ignore')) if isinstance(mdata, str) else 0
                total_bytes[0] += blen
                try:
                    mo = json.loads(mdata) if isinstance(mdata, str) else {}
                except Exception:
                    return ('', '', blen)
                role = mo.get('role') if isinstance(mo, dict) else ''
                if role not in ('user', 'assistant'):
                    return ('', '', blen)
                texts = []
                pcur = con.execute(
                    'SELECT CASE WHEN length(CAST(data AS BLOB)) <= 1048576 THEN data ELSE NULL END '
                    'FROM part WHERE session_id = ? AND message_id = ? ORDER BY time_created ASC, id ASC',
                    (sid, mid),
                )
                try:
                    while total_bytes[0] < byte_cap:
                        prow = pcur.fetchone()
                        if prow is None:
                            break
                        pdata = prow[0]
                        if not isinstance(pdata, str):
                            continue
                        plen = len(pdata.encode('utf-8', 'ignore'))
                        blen += plen
                        total_bytes[0] += plen
                        try:
                            po = json.loads(pdata)
                        except Exception:
                            continue
                        if isinstance(po, dict) and po.get('type') == 'text' and isinstance(po.get('text'), str) and po['text'].strip():
                            texts.append(po['text'].strip())
                finally:
                    pcur.close()
                return (role, '\n'.join(texts), blen)

            first_msg = None
            first_mid = ''
            tail_rev = []
            tail_mids = set()
            hit_ctx = []
            turns = 0
            scanned_all = True
            tail_scanned = 0
            TAIL_MAX_MSGS = 120
            TAIL_MAX_BYTES = (1024 << 10) if hit_loc.startswith('msg:') else (1536 << 10)

            if is_v2 and 'session_message' in tbls:
                # 1. Exact non-reverted user turn count (cheap SQL query, no data payload read).
                try:
                    if rev_info[0]:
                        all_u = con.execute("SELECT id, seq FROM session_message WHERE session_id = ? AND type = 'user'", (sid,)).fetchall()
                        turns = sum(1 for u_id, u_seq in all_u if not opencode_is_reverted(u_id, u_seq, rev_info))
                    else:
                        rc = con.execute("SELECT COUNT(*) FROM session_message WHERE session_id = ? AND type = 'user'", (sid,)).fetchone()
                        turns = int(rc[0]) if rc and rc[0] else 0
                except sqlite3.Error:
                    turns = 0

                # 2. First visible user message (ASC). If > 1 MiB, read only 4 KiB prefix in SQL.
                fcur = con.execute(
                    "SELECT id, type, CASE WHEN length(CAST(data AS BLOB)) <= 1048576 THEN data ELSE substr(data, 1, 4096) END, seq "
                    "FROM session_message WHERE session_id = ? AND type = 'user' ORDER BY seq ASC, time_created ASC LIMIT 20",
                    (sid,),
                )
                try:
                    while total_bytes[0] < (512 << 10):
                        frow = fcur.fetchone()
                        if frow is None:
                            break
                        mid, mtype, mdata, mseq = frow
                        if opencode_is_reverted(mid, mseq, rev_info):
                            continue
                        tx, _ = extract_oc_v2(mid, mtype, mdata, 512 << 10)
                        if not tx and isinstance(mdata, str) and '"text"' in mdata:
                            tm = re.search(r'"text"\s*:\s*"((?:\\.|[^"\\]){1,2000})', mdata)
                            if tm:
                                try:
                                    tx = json.loads('"' + tm.group(1) + '"').strip()
                                except Exception:
                                    tx = tm.group(1).strip()
                        if tx:
                            first_msg = clip_preview_msg('user', tx)
                            first_mid = str(mid)
                            break
                finally:
                    fcur.close()

                # 3. True tail in DESC order with hard message & byte caps regardless of text found.
                tail_bytes = 0
                tail_users = 0
                tail_cap = min(PREVIEW_MAX_BYTES, total_bytes[0] + TAIL_MAX_BYTES)
                tcur = con.execute(
                    "SELECT id, type, CASE WHEN length(CAST(data AS BLOB)) <= 1048576 THEN data ELSE NULL END, seq "
                    "FROM session_message WHERE session_id = ? AND type IN ('user', 'assistant') ORDER BY seq DESC, time_created DESC LIMIT ?",
                    (sid, TAIL_MAX_MSGS + 1),
                )
                try:
                    while True:
                        if tail_scanned >= TAIL_MAX_MSGS or tail_bytes >= TAIL_MAX_BYTES or total_bytes[0] >= tail_cap:
                            scanned_all = False
                            break
                        trow = tcur.fetchone()
                        if trow is None:
                            break
                        mid, mtype, mdata, mseq = trow
                        if opencode_is_reverted(mid, mseq, rev_info):
                            continue
                        tail_scanned += 1
                        tx, blen = extract_oc_v2(mid, mtype, mdata, tail_cap)
                        tail_bytes += blen
                        if tx:
                            tail_rev.append((str(mid), mtype, tx))
                            tail_mids.add(str(mid))
                            if mtype == 'user':
                                tail_users += 1
                                if tail_users >= 3 and turns > 3:
                                    scanned_all = False
                                    break
                finally:
                    tcur.close()

                # 4. Targeted hit_context by msg id (#12), bounded by shared PREVIEW_MAX_BYTES.
                if hit_loc.startswith('msg:') and total_bytes[0] < PREVIEW_MAX_BYTES:
                    want_mid = hit_loc[4:]
                    hr = con.execute(
                        "SELECT id, type, CASE WHEN length(CAST(data AS BLOB)) <= 1048576 THEN data ELSE NULL END, seq "
                        "FROM session_message WHERE session_id = ? AND id = ?",
                        (sid, want_mid),
                    ).fetchone()
                    if hr and not opencode_is_reverted(hr[0], hr[3], rev_info):
                        htx, _ = extract_oc_v2(hr[0], hr[1], hr[2], PREVIEW_MAX_BYTES)
                        if htx:
                            hseq = hr[3]
                            prev_msg = None
                            pcur = con.execute(
                                "SELECT id, type, CASE WHEN length(CAST(data AS BLOB)) <= 1048576 THEN data ELSE NULL END, seq "
                                "FROM session_message WHERE session_id = ? AND type IN ('user', 'assistant') AND seq < ? ORDER BY seq DESC LIMIT 20",
                                (sid, hseq),
                            )
                            try:
                                while total_bytes[0] < PREVIEW_MAX_BYTES:
                                    prow = pcur.fetchone()
                                    if prow is None:
                                        break
                                    pm_id, pm_t, pm_d, pm_s = prow
                                    if opencode_is_reverted(pm_id, pm_s, rev_info):
                                        continue
                                    ptx, _ = extract_oc_v2(pm_id, pm_t, pm_d, PREVIEW_MAX_BYTES)
                                    if ptx:
                                        prev_msg = clip_preview_msg(pm_t, ptx, False)
                                        break
                            finally:
                                pcur.close()
                            next_msg = None
                            ncur = con.execute(
                                "SELECT id, type, CASE WHEN length(CAST(data AS BLOB)) <= 1048576 THEN data ELSE NULL END, seq "
                                "FROM session_message WHERE session_id = ? AND type IN ('user', 'assistant') AND seq > ? ORDER BY seq ASC LIMIT 20",
                                (sid, hseq),
                            )
                            try:
                                while total_bytes[0] < PREVIEW_MAX_BYTES:
                                    nrow = ncur.fetchone()
                                    if nrow is None:
                                        break
                                    nm_id, nm_t, nm_d, nm_s = nrow
                                    if opencode_is_reverted(nm_id, nm_s, rev_info):
                                        continue
                                    ntx, _ = extract_oc_v2(nm_id, nm_t, nm_d, PREVIEW_MAX_BYTES)
                                    if ntx:
                                        next_msg = clip_preview_msg(nm_t, ntx, False)
                                        break
                            finally:
                                ncur.close()
                            if prev_msg:
                                hit_ctx.append(prev_msg)
                            hm = clip_preview_msg(hr[1], htx, True)
                            if hm:
                                hit_ctx.append(hm)
                            if next_msg:
                                hit_ctx.append(next_msg)

            elif (not is_v2) and 'message' in tbls and 'part' in tbls:
                # v1 schema: head ASC for first user message, tail DESC for true end, targeted hit_context.
                fcur = con.execute(
                    'SELECT id, CASE WHEN length(CAST(data AS BLOB)) <= 1048576 THEN data ELSE NULL END '
                    'FROM message WHERE session_id = ? ORDER BY time_created ASC, id ASC LIMIT 40',
                    (sid,),
                )
                try:
                    while total_bytes[0] < (512 << 10):
                        frow = fcur.fetchone()
                        if frow is None:
                            break
                        mid, mdata = frow
                        if opencode_is_reverted(mid, 0, rev_info):
                            continue
                        role, tx, _ = extract_oc_v1(mid, mdata, 512 << 10)
                        if role == 'user' and tx:
                            first_msg = clip_preview_msg('user', tx)
                            first_mid = str(mid)
                            break
                finally:
                    fcur.close()

                tail_bytes = 0
                tail_users = 0
                tail_cap = min(PREVIEW_MAX_BYTES, total_bytes[0] + TAIL_MAX_BYTES)
                tcur = con.execute(
                    'SELECT id, CASE WHEN length(CAST(data AS BLOB)) <= 1048576 THEN data ELSE NULL END '
                    'FROM message WHERE session_id = ? ORDER BY time_created DESC, id DESC LIMIT ?',
                    (sid, TAIL_MAX_MSGS + 1),
                )
                try:
                    while True:
                        if tail_scanned >= TAIL_MAX_MSGS or tail_bytes >= TAIL_MAX_BYTES or total_bytes[0] >= tail_cap:
                            scanned_all = False
                            break
                        trow = tcur.fetchone()
                        if trow is None:
                            break
                        mid, mdata = trow
                        if opencode_is_reverted(mid, 0, rev_info):
                            continue
                        tail_scanned += 1
                        role, tx, blen = extract_oc_v1(mid, mdata, tail_cap)
                        tail_bytes += blen
                        if role and tx:
                            tail_rev.append((str(mid), role, tx))
                            tail_mids.add(str(mid))
                            if role == 'user':
                                tail_users += 1
                                if tail_users >= 3 and first_mid and first_mid not in tail_mids:
                                    scanned_all = False
                                    break
                finally:
                    tcur.close()

                if hit_loc.startswith('msg:') and total_bytes[0] < PREVIEW_MAX_BYTES:
                    want_mid = hit_loc[4:]
                    hr = con.execute(
                        'SELECT id, time_created, CASE WHEN length(CAST(data AS BLOB)) <= 1048576 THEN data ELSE NULL END '
                        'FROM message WHERE session_id = ? AND id = ?',
                        (sid, want_mid),
                    ).fetchone()
                    if hr and not opencode_is_reverted(hr[0], 0, rev_info):
                        hrole, htx, _ = extract_oc_v1(hr[0], hr[2], PREVIEW_MAX_BYTES)
                        if hrole and htx:
                            htc = hr[1]
                            prev_msg = None
                            pcur = con.execute(
                                'SELECT id, CASE WHEN length(CAST(data AS BLOB)) <= 1048576 THEN data ELSE NULL END '
                                'FROM message WHERE session_id = ? AND (time_created < ? OR (time_created = ? AND id < ?)) ORDER BY time_created DESC, id DESC LIMIT 20',
                                (sid, htc, htc, want_mid),
                            )
                            try:
                                while total_bytes[0] < PREVIEW_MAX_BYTES:
                                    prow = pcur.fetchone()
                                    if prow is None:
                                        break
                                    pm_id, pm_d = prow
                                    if opencode_is_reverted(pm_id, 0, rev_info):
                                        continue
                                    pr, ptx, _ = extract_oc_v1(pm_id, pm_d, PREVIEW_MAX_BYTES)
                                    if pr and ptx:
                                        prev_msg = clip_preview_msg(pr, ptx, False)
                                        break
                            finally:
                                pcur.close()
                            next_msg = None
                            ncur = con.execute(
                                'SELECT id, CASE WHEN length(CAST(data AS BLOB)) <= 1048576 THEN data ELSE NULL END '
                                'FROM message WHERE session_id = ? AND (time_created > ? OR (time_created = ? AND id > ?)) ORDER BY time_created ASC, id ASC LIMIT 20',
                                (sid, htc, htc, want_mid),
                            )
                            try:
                                while total_bytes[0] < PREVIEW_MAX_BYTES:
                                    nrow = ncur.fetchone()
                                    if nrow is None:
                                        break
                                    nm_id, nm_d = nrow
                                    if opencode_is_reverted(nm_id, 0, rev_info):
                                        continue
                                    nr, ntx, _ = extract_oc_v1(nm_id, nm_d, PREVIEW_MAX_BYTES)
                                    if nr and ntx:
                                        next_msg = clip_preview_msg(nr, ntx, False)
                                        break
                            finally:
                                ncur.close()
                            if prev_msg:
                                hit_ctx.append(prev_msg)
                            hm = clip_preview_msg(hrole, htx, True)
                            if hm:
                                hit_ctx.append(hm)
                            if next_msg:
                                hit_ctx.append(next_msg)

            tail_rev.reverse()
            tail_merged = merge_consecutive([(r, tx) for _, r, tx in tail_rev])
            t_slice, t_turns = take_last_turns(tail_merged, 3)
            if scanned_all and turns == 0:
                turns = sum(1 for m in tail_merged if m[0] == 'user')
            if turns > 0 and turns <= 3 and scanned_all:
                tail_msgs = [mk_msg(r, tx, cut) for r, tx, cut in t_slice]
                first_msg = None
                omitted, has_gap = 0, False
            else:
                tail_msgs = [mk_msg(r, tx, cut) for r, tx, cut in t_slice]
                omitted = max(0, turns - t_turns - (1 if first_msg else 0)) if turns else 0
                has_gap = bool(omitted > 0 or (not scanned_all and first_msg and tail_msgs and (first_mid not in tail_mids)))
            tail_only_tools = bool(tail_scanned > 0 and not tail_msgs)
            if not title and first_msg:
                title = clean(first_msg['text'], 120)
            repo, wt = resolve_repo(cwd) if cwd else ('', '')
            return {
                'found': True, 'id': sid, 'kind': kind, 'title': title, 'dir': cwd,
                'repo': repo, 'worktree': wt, 'dir_exists': bool(cwd and os.path.isdir(cwd)),
                'modified': modified, 'turns': turns, 'omitted_turns': omitted, 'has_gap': has_gap,
                'tail_only_tools': tail_only_tools,
                'first': first_msg, 'tail': tail_msgs, 'hit_context': hit_ctx,
            }
        except sqlite3.Error:
            return {'found': False, 'id': sid, 'kind': kind}
        finally:
            if con is not None:
                try:
                    con.close()
                except Exception:
                    pass

    return {'found': False, 'id': sid, 'kind': kind}

sys.stdout.write(json.dumps(main(), ensure_ascii=False, separators=(',', ':')) + '\n')
`
