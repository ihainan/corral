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
	Role  string `json:"role"`
	Text  string `json:"text"`
	IsHit bool   `json:"is_hit,omitempty"`
}

type agentPreviewResponse struct {
	ID           string                `json:"id"`
	Kind         string                `json:"kind"`
	Title        string                `json:"title,omitempty"`
	Dir          string                `json:"dir,omitempty"`
	Repo         string                `json:"repo,omitempty"`
	Worktree     string                `json:"worktree,omitempty"`
	DirExists    bool                  `json:"dir_exists"`
	Modified     int64                 `json:"modified,omitempty"`
	Turns        int                   `json:"turns,omitempty"`
	OmittedTurns int                   `json:"omitted_turns,omitempty"`
	HasGap       bool                  `json:"has_gap,omitempty"`
	First        *agentPreviewMessage  `json:"first,omitempty"`
	Tail         []agentPreviewMessage `json:"tail,omitempty"`
	HitContext   []agentPreviewMessage `json:"hit_context,omitempty"`
	Found        bool                  `json:"found"`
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
		r.First.Text = clipPreviewText(r.First.Text, 800)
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
			tx := clipPreviewText(m.Text, 800)
			if tx == "" {
				continue
			}
			out = append(out, agentPreviewMessage{Role: m.Role, Text: tx, IsHit: m.IsHit})
		}
		return out
	}
	r.Tail = cleanMsgs(r.Tail)
	r.HitContext = cleanMsgs(r.HitContext)
	return r, "", nil
}

func clipPreviewText(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	rs := []rune(s)
	if len(rs) > maxRunes {
		return string(rs[:maxRunes]) + "…"
	}
	return s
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

def merge_consecutive(msgs):
    out = []
    for role, text in msgs:
        t = clean_multiline(text, 800)
        if not t:
            continue
        if out and out[-1][0] == role:
            combined = out[-1][1] + '\n\n' + t
            out[-1] = (role, clean_multiline(combined, 800))
        else:
            out.append((role, t))
    return out

def take_last_turns(msgs, n_turns=3):
    if not msgs:
        return [], 0
    # Find indices where a user turn starts
    user_idxs = [i for i, (r, _) in enumerate(msgs) if r == 'user']
    if not user_idxs:
        return msgs[-4:], 0
    if len(user_idxs) <= n_turns:
        return msgs[user_idxs[0]:], len(user_idxs)
    start = user_idxs[-n_turns]
    return msgs[start:], n_turns

def parse_jsonl_chunk(raw_bytes, base_off, ext_fn, drop_first_partial=False):
    msgs = []
    pos = 0
    blen = len(raw_bytes)
    if drop_first_partial:
        nl = raw_bytes.find(b'\n')
        if nl < 0:
            return msgs
        pos = nl + 1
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

    if sz <= FULL_LIMIT:
        with open(fpath, 'rb') as f:
            raw = f.read(FULL_LIMIT)
        parsed = parse_jsonl_chunk(raw, 0, ext_fn, False)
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
                    hit_ctx.append({'role': parsed[j][1], 'text': clean_multiline(parsed[j][2], 800), 'is_hit': (j == h_idx)})

        merged = merge_consecutive([(r, tx) for _, r, tx in parsed])
        user_idxs = [i for i, (r, _) in enumerate(merged) if r == 'user']
        turns = len(user_idxs)
        if user_idxs:
            first_msg = {'role': 'user', 'text': merged[user_idxs[0]][1]}
        t_slice, t_turns = take_last_turns(merged, 3)
        if turns <= 3:
            # Show from beginning without duplicating first
            tail_msgs = [{'role': r, 'text': tx} for r, tx in t_slice]
            first_msg = None
            has_gap = False
            omitted = 0
        else:
            tail_msgs = [{'role': r, 'text': tx} for r, tx in t_slice]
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

        head_parsed = parse_jsonl_chunk(head_raw, 0, ext_fn, False)
        tail_parsed = parse_jsonl_chunk(tail_raw, t_off, ext_fn, t_off > 0)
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
        for r, tx in head_merged:
            if r == 'user':
                first_msg = {'role': 'user', 'text': tx}
                break
        tail_merged = merge_consecutive([(r, tx) for _, r, tx in tail_parsed])
        t_slice, _ = take_last_turns(tail_merged, 3)
        tail_msgs = [{'role': r, 'text': tx} for r, tx in t_slice]
        has_gap = bool(first_msg and tail_msgs)

        if hit_raw and hit_off >= 0:
            hit_parsed = parse_jsonl_chunk(hit_raw, hit_base, ext_fn, hit_base > 0)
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
                    hit_ctx.append({'role': hit_parsed[j][1], 'text': clean_multiline(hit_parsed[j][2], 800), 'is_hit': (j == h_idx)})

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
        'first': first_msg, 'tail': tail_msgs, 'hit_context': hit_ctx,
    }

def main():
    if kind == 'claude':
        fpath = ''
        for cfg_dir in claude_config_dirs():
            for cand in glob.glob(os.path.join(cfg_dir, 'projects', '*', sid + '.jsonl')):
                if os.path.isfile(cand):
                    fpath = cand
                    break
            if fpath:
                break
        if not fpath:
            return {'found': False, 'id': sid, 'kind': kind, 'dir': hint_dir, 'dir_exists': bool(hint_dir and os.path.isdir(hint_dir))}
        res = preview_jsonl(fpath, extract_claude_line, '', hint_dir, 0)
        return res or {'found': False, 'id': sid, 'kind': kind}

    if kind == 'codex':
        title, cwd, modified, fpath = '', hint_dir, 0, ''
        for home in codex_homes():
            db_path = find_codex_db(home)
            if sqlite3 is not None and os.path.isfile(db_path):
                con = None
                try:
                    con = sqlite3.connect('file:' + urllib.parse.quote(db_path) + '?mode=ro', uri=True, timeout=2)
                    cols = {r[1] for r in con.execute('PRAGMA table_info(threads)')}
                    sel = ['id', 'cwd']
                    for c in ('name', 'title', 'first_user_message', 'updated_at', 'updated_at_ms', 'recency_at', 'rollout_path'):
                        sel.append(c if c in cols else 'NULL')
                    row = con.execute('SELECT ' + ', '.join(sel) + ' FROM threads WHERE id = ?', (sid,)).fetchone()
                    if row:
                        cwd = norm_dir(row[1]) or cwd
                        title = clean(row[2], 120) or clean(row[3], 120) or clean(row[4], 120)
                        modified = to_ms(row[6]) or to_ms(row[7]) or to_ms(row[5])
                        if isinstance(row[8], str) and os.path.isfile(row[8]):
                            fpath = row[8]
                except sqlite3.Error:
                    pass
                finally:
                    if con is not None:
                        try:
                            con.close()
                        except Exception:
                            pass
            if not fpath:
                for cand in glob.glob(os.path.join(home, 'sessions', '*', '*', '*', 'rollout-*-' + sid + '.jsonl')):
                    if os.path.isfile(cand):
                        fpath = cand
                        break
            if fpath:
                break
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
            msgs_with_id = []
            read_bytes = 0
            for i in range(0, len(chain), 200):
                if read_bytes >= (2 << 20):
                    break
                part = chain[i:i + 200]
                q = 'SELECT node_id, chat_message FROM message_nodes WHERE session_id = ? AND node_id IN (' + ','.join('?' * len(part)) + ')'
                by_id = dict(con.execute(q, [sid] + part))
                for nid in part:
                    raw = by_id.get(nid)
                    if not isinstance(raw, str):
                        continue
                    read_bytes += len(raw.encode('utf-8', 'ignore'))
                    try:
                        m = json.loads(raw)
                    except Exception:
                        continue
                    ext = extract_devin_msg(m)
                    if ext:
                        msgs_with_id.append((nid, ext[0], ext[1]))
            hit_ctx = []
            if hit_loc.startswith('node:'):
                try:
                    want_nid = int(hit_loc[5:])
                except ValueError:
                    want_nid = -1
                h_idx = next((i for i, x in enumerate(msgs_with_id) if x[0] == want_nid), -1)
                if h_idx >= 0:
                    for j in range(max(0, h_idx - 1), min(len(msgs_with_id), h_idx + 2)):
                        hit_ctx.append({'role': msgs_with_id[j][1], 'text': clean_multiline(msgs_with_id[j][2], 800), 'is_hit': (j == h_idx)})
            merged = merge_consecutive([(r, tx) for _, r, tx in msgs_with_id])
            user_idxs = [i for i, (r, _) in enumerate(merged) if r == 'user']
            turns = len(user_idxs) if read_bytes < (2 << 20) else 0
            first_msg = {'role': 'user', 'text': merged[user_idxs[0]][1]} if user_idxs else None
            t_slice, t_turns = take_last_turns(merged, 3)
            if turns and turns <= 3:
                tail_msgs = [{'role': r, 'text': tx} for r, tx in t_slice]
                first_msg = None
                omitted, has_gap = 0, False
            else:
                tail_msgs = [{'role': r, 'text': tx} for r, tx in t_slice]
                omitted = max(0, turns - t_turns - (1 if first_msg else 0)) if turns else 0
                has_gap = bool(omitted > 0 or (not turns and first_msg and tail_msgs))
            if not title and first_msg:
                title = clean(first_msg['text'], 120)
            repo, wt = resolve_repo(cwd) if cwd else ('', '')
            return {
                'found': True, 'id': sid, 'kind': kind, 'title': title, 'dir': cwd,
                'repo': repo, 'worktree': wt, 'dir_exists': bool(cwd and os.path.isdir(cwd)),
                'modified': modified, 'turns': turns, 'omitted_turns': omitted, 'has_gap': has_gap,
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
            msgs_with_id = []
            read_bytes = 0
            if is_v2 and 'session_message' in tbls:
                has_p2 = 'session_part' in tbls
                for mid, mtype, mdata in con.execute(
                    "SELECT id, type, data FROM session_message WHERE session_id = ? AND type IN ('user', 'assistant') ORDER BY seq ASC, time_created ASC",
                    (sid,),
                ):
                    if read_bytes >= (2 << 20):
                        break
                    if not isinstance(mdata, str):
                        continue
                    read_bytes += len(mdata.encode('utf-8', 'ignore'))
                    try:
                        dobj = json.loads(mdata)
                    except Exception:
                        continue
                    if not isinstance(dobj, dict):
                        continue
                    texts = []
                    if mtype == 'user':
                        if isinstance(dobj.get('text'), str) and dobj['text'].strip():
                            texts.append(dobj['text'].strip())
                    else:
                        items = dobj.get('content') or []
                        if has_p2 and not items:
                            for (pdata,) in con.execute('SELECT data FROM session_part WHERE session_id = ? AND message_id = ? ORDER BY ordinal', (sid, mid)):
                                if isinstance(pdata, str):
                                    read_bytes += len(pdata.encode('utf-8', 'ignore'))
                                    try:
                                        items.append(json.loads(pdata))
                                    except Exception:
                                        pass
                        for it in items:
                            if isinstance(it, dict) and it.get('type') == 'text' and isinstance(it.get('text'), str) and it['text'].strip():
                                texts.append(it['text'].strip())
                    if texts:
                        msgs_with_id.append((str(mid), mtype, '\n'.join(texts)))
            elif (not is_v2) and 'message' in tbls and 'part' in tbls:
                for mid, mdata in con.execute('SELECT id, data FROM message WHERE session_id = ? ORDER BY time_created ASC, id ASC', (sid,)):
                    if read_bytes >= (2 << 20):
                        break
                    try:
                        mo = json.loads(mdata) if isinstance(mdata, str) else {}
                    except Exception:
                        continue
                    role = mo.get('role') if isinstance(mo, dict) else ''
                    if role not in ('user', 'assistant'):
                        continue
                    texts = []
                    for (pdata,) in con.execute('SELECT data FROM part WHERE session_id = ? AND message_id = ? ORDER BY time_created ASC, id ASC', (sid, mid)):
                        if not isinstance(pdata, str):
                            continue
                        read_bytes += len(pdata.encode('utf-8', 'ignore'))
                        try:
                            po = json.loads(pdata)
                        except Exception:
                            continue
                        if isinstance(po, dict) and po.get('type') == 'text' and isinstance(po.get('text'), str) and po['text'].strip():
                            texts.append(po['text'].strip())
                    if texts:
                        msgs_with_id.append((str(mid), role, '\n'.join(texts)))
            hit_ctx = []
            if hit_loc.startswith('msg:'):
                want_mid = hit_loc[4:]
                h_idx = next((i for i, x in enumerate(msgs_with_id) if x[0] == want_mid), -1)
                if h_idx >= 0:
                    for j in range(max(0, h_idx - 1), min(len(msgs_with_id), h_idx + 2)):
                        hit_ctx.append({'role': msgs_with_id[j][1], 'text': clean_multiline(msgs_with_id[j][2], 800), 'is_hit': (j == h_idx)})
            merged = merge_consecutive([(r, tx) for _, r, tx in msgs_with_id])
            user_idxs = [i for i, (r, _) in enumerate(merged) if r == 'user']
            turns = len(user_idxs) if read_bytes < (2 << 20) else 0
            first_msg = {'role': 'user', 'text': merged[user_idxs[0]][1]} if user_idxs else None
            t_slice, t_turns = take_last_turns(merged, 3)
            if turns and turns <= 3:
                tail_msgs = [{'role': r, 'text': tx} for r, tx in t_slice]
                first_msg = None
                omitted, has_gap = 0, False
            else:
                tail_msgs = [{'role': r, 'text': tx} for r, tx in t_slice]
                omitted = max(0, turns - t_turns - (1 if first_msg else 0)) if turns else 0
                has_gap = bool(omitted > 0 or (not turns and first_msg and tail_msgs))
            if not title and first_msg:
                title = clean(first_msg['text'], 120)
            repo, wt = resolve_repo(cwd) if cwd else ('', '')
            return {
                'found': True, 'id': sid, 'kind': kind, 'title': title, 'dir': cwd,
                'repo': repo, 'worktree': wt, 'dir_exists': bool(cwd and os.path.isdir(cwd)),
                'modified': modified, 'turns': turns, 'omitted_turns': omitted, 'has_gap': has_gap,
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
