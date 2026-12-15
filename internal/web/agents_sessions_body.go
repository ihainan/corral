package web

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/ihainan/corral/internal/sshx"
)

const (
	agentBodySearchOutMax   = 384 << 10
	agentBodySearchMaxBytes = 32 << 20
	agentBodySearchMaxHits  = 40
	agentBodySearchSoftSec  = 5.5
	agentBodySearchTimeout  = 15 * time.Second
)

// agentBodySearchHit is a single conversation matched in full-text body search.
type agentBodySearchHit struct {
	agentOldSession
	Snippet string `json:"snippet"`
	HitRole string `json:"hit_role,omitempty"`
	HitLoc  string `json:"hit_loc,omitempty"`
}

type agentBodySearchCursor struct {
	MS         int64  `json:"ms"`
	Kind       string `json:"k"`
	ID         string `json:"id"`
	Off        int64  `json:"off,omitempty"`
	Seq        int64  `json:"seq,omitempty"`
	ActiveKind string `json:"ak,omitempty"`
	ActiveID   string `json:"aid,omitempty"`
	Checked    int    `json:"chk,omitempty"`
	Oldest     int64  `json:"old,omitempty"`
}

func decodeAgentBodyCursor(s string) (agentBodySearchCursor, bool) {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 1024 {
		return agentBodySearchCursor{}, false
	}
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return agentBodySearchCursor{}, false
	}
	var c agentBodySearchCursor
	if err := json.Unmarshal(b, &c); err != nil {
		return agentBodySearchCursor{}, false
	}
	if c.MS < 0 || c.Off < 0 || c.Seq < 0 || c.Checked < 0 || c.Oldest < 0 {
		return agentBodySearchCursor{}, false
	}
	if c.Kind != "" && !isSearchAgentKind(c.Kind) {
		return agentBodySearchCursor{}, false
	}
	if c.ActiveKind != "" && !isSearchAgentKind(c.ActiveKind) {
		return agentBodySearchCursor{}, false
	}
	return c, true
}

// agentBodySearchHub guarantees at most one active full-text body search per
// host at a time. When the same user starts a new search (or explicitly
// cancels), the previous remote process's stdin pipe is closed and its SSH
// context canceled immediately so the host python3 process exits right away.
type agentBodySearchHub struct {
	mu     sync.Mutex
	active map[int64]*agentBodySearchSlot
}

type agentBodySearchSlot struct {
	userID int64
	cancel func()
	done   chan struct{}
}

func (h *agentBodySearchHub) acquire(ctx context.Context, hostID, userID int64, cancel func()) (release func(), busy bool) {
	for {
		h.mu.Lock()
		if h.active == nil {
			h.active = make(map[int64]*agentBodySearchSlot)
		}
		prev := h.active[hostID]
		if prev == nil {
			slot := &agentBodySearchSlot{
				userID: userID,
				cancel: cancel,
				done:   make(chan struct{}),
			}
			h.active[hostID] = slot
			h.mu.Unlock()
			var once sync.Once
			return func() {
				once.Do(func() {
					h.mu.Lock()
					if h.active[hostID] == slot {
						delete(h.active, hostID)
					}
					h.mu.Unlock()
					close(slot.done)
				})
			}, false
		}
		sameUser := prev.userID == userID
		prevCancel := prev.cancel
		prevDone := prev.done
		h.mu.Unlock()

		if sameUser {
			// Supersede this user's previous search on the host immediately.
			prevCancel()
			select {
			case <-prevDone:
				continue
			case <-ctx.Done():
				return nil, false
			case <-time.After(2 * time.Second):
				// Force slot replacement if old SSH teardown is lagging, while
				// prevCancel has already closed stdin & channel.
				h.mu.Lock()
				if h.active[hostID] == prev {
					slot := &agentBodySearchSlot{
						userID: userID,
						cancel: cancel,
						done:   make(chan struct{}),
					}
					h.active[hostID] = slot
					h.mu.Unlock()
					var once sync.Once
					return func() {
						once.Do(func() {
							h.mu.Lock()
							if h.active[hostID] == slot {
								delete(h.active, hostID)
							}
							h.mu.Unlock()
							close(slot.done)
						})
					}, false
				}
				h.mu.Unlock()
				continue
			}
		}

		// Different user holds this host's single body-search slot: wait briefly.
		select {
		case <-prevDone:
			continue
		case <-ctx.Done():
			return nil, false
		case <-time.After(1500 * time.Millisecond):
			return nil, true
		}
	}
}

func (h *agentBodySearchHub) cancelForUser(hostID, userID int64) bool {
	h.mu.Lock()
	prev := h.active[hostID]
	var fn func()
	if prev != nil && prev.userID == userID {
		fn = prev.cancel
	}
	h.mu.Unlock()
	if fn != nil {
		fn()
		return true
	}
	return false
}

func (h *agentBodySearchHub) cancelAll() {
	h.mu.Lock()
	cancels := make([]func(), 0, len(h.active))
	for _, slot := range h.active {
		if slot != nil && slot.cancel != nil {
			cancels = append(cancels, slot.cancel)
		}
	}
	h.mu.Unlock()
	for _, fn := range cancels {
		fn()
	}
}

type agentSessionsBodyParams struct {
	Query      string                 `json:"q"`
	Kinds      []string               `json:"kinds,omitempty"`
	Dirs       []string               `json:"dirs,omitempty"`
	Project    string                 `json:"project,omitempty"`
	Since      int64                  `json:"since,omitempty"`
	Until      int64                  `json:"until,omitempty"`
	Auto       bool                   `json:"auto,omitempty"`
	MaxHits    int                    `json:"max_hits,omitempty"`
	MaxBytes   int64                  `json:"max_bytes,omitempty"`
	SoftSec    float64                `json:"soft_sec,omitempty"`
	WatchStdin bool                   `json:"watch_stdin,omitempty"`
	Cursor     *agentBodySearchCursor `json:"cursor,omitempty"`
	HardAlarm  int                    `json:"hard_alarm,omitempty"`
}

// GET /api/sessions/{id}/agent-sessions/search?q=…&kind=…&project=…&dir=…&since=…&until=…&auto=0|1&cursor=…
func (s *Server) apiAgentSessionsBodySearch(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.runningSession(w, r)
	if !ok {
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "query is required")
		return
	}
	if len([]rune(q)) > 120 {
		q = string([]rune(q)[:120])
	}
	kinds, kindsOK := parseKindsParam(r.URL.Query()["kind"])
	if !kindsOK {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid agent kind")
		return
	}
	var cleanDirs []string
	seenDirs := make(map[string]struct{})
	for _, raw := range r.URL.Query()["dir"] {
		d := strings.TrimSpace(raw)
		if d == "" {
			continue
		}
		var dirOK bool
		d, dirOK = agentDir(d)
		if !dirOK {
			writeErrorExtra(w, http.StatusBadRequest, "bad_folder", "a folder's full path (or one under ~/) is required", map[string]any{"reason": "format"})
			return
		}
		if _, dup := seenDirs[d]; !dup {
			seenDirs[d] = struct{}{}
			cleanDirs = append(cleanDirs, d)
			if len(cleanDirs) >= 64 {
				break
			}
		}
	}
	project := strings.TrimSpace(r.URL.Query().Get("project"))
	if project != "" {
		var projOK bool
		project, projOK = agentDir(project)
		if !projOK {
			writeErrorExtra(w, http.StatusBadRequest, "bad_folder", "a folder's full path (or one under ~/) is required", map[string]any{"reason": "format"})
			return
		}
	}
	sinceMS, ok1 := parseTimeBoundParam(r.URL.Query().Get("since"))
	untilMS, ok2 := parseTimeBoundParam(r.URL.Query().Get("until"))
	if !ok1 || !ok2 {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid time range")
		return
	}
	autoOnly := r.URL.Query().Get("auto") == "1" || r.URL.Query().Get("auto") == "true"
	var cursor *agentBodySearchCursor
	if rawCur := strings.TrimSpace(r.URL.Query().Get("cursor")); rawCur != "" {
		c, valid := decodeAgentBodyCursor(rawCur)
		if !valid {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid cursor")
			return
		}
		cursor = &c
	}

	userID := currentUser(r).ID
	hostID := sess.HostID

	execCtx, execCancel := context.WithTimeout(r.Context(), agentBodySearchTimeout)
	pr, pw := io.Pipe()
	var closePipeOnce sync.Once
	closePipe := func() {
		closePipeOnce.Do(func() { _ = pw.Close() })
	}
	stopAll := func() {
		closePipe()
		execCancel()
	}
	defer stopAll()

	release, busy := s.agentBodySearch.acquire(execCtx, hostID, userID, stopAll)
	if busy {
		writeError(w, http.StatusTooManyRequests, "busy", "another body search is running on this host")
		return
	}
	if release == nil {
		// Request context was already canceled while waiting.
		return
	}
	defer release()

	stopAfter := context.AfterFunc(execCtx, closePipe)
	defer stopAfter()

	params := agentSessionsBodyParams{
		Query:      q,
		Kinds:      kinds,
		Dirs:       cleanDirs,
		Project:    project,
		Since:      sinceMS,
		Until:      untilMS,
		Auto:       autoOnly,
		MaxHits:    agentBodySearchMaxHits,
		MaxBytes:   agentBodySearchMaxBytes,
		SoftSec:    agentBodySearchSoftSec,
		WatchStdin: true,
		Cursor:     cursor,
		HardAlarm:  14,
	}

	res, err := sshx.Exec(execCtx, sess.Client(), agentSessionsBodyCommand(params), agentBodySearchOutMax, sshx.ExecOptions{
		Stdin:       pr,
		OnLine:      func(string) { closePipe() },
		Interactive: true,
		AwaitSlot:   2 * time.Second,
	})
	closePipe()
	if execCtx.Err() != nil && r.Context().Err() != nil {
		return
	}
	if errors.Is(err, sshx.ErrBusy) {
		writeSSHChannelsBusy(w)
		return
	}
	if err != nil {
		writeError(w, http.StatusBadGateway, "host_error", "the host's body search could not be run")
		return
	}
	resp, errCode, parseErr := parseAgentBodySearchResult(res.Out)
	if errCode == "no_python3" {
		writeError(w, http.StatusUnprocessableEntity, "no_python3", "python3 is not installed on this host")
		return
	}
	if parseErr != nil {
		writeError(w, http.StatusBadGateway, "parse_failed", "the host's body search result could not be parsed")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// POST /api/sessions/{id}/agent-sessions/search/cancel
func (s *Server) apiAgentSessionsBodyCancel(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.runningSession(w, r)
	if !ok {
		return
	}
	canceled := s.agentBodySearch.cancelForUser(sess.HostID, currentUser(r).ID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "canceled": canceled})
}

type agentBodySearchResponse struct {
	Hits        []agentBodySearchHit  `json:"hits"`
	Next        string                `json:"next,omitempty"`
	More        bool                  `json:"more"`
	Checked     int                   `json:"checked"`
	Oldest      int64                 `json:"oldest,omitempty"`
	BytesRead   int64                 `json:"bytes_read,omitempty"`
	SkippedLong bool                  `json:"skipped_long,omitempty"`
	Warnings    []agentSessionWarning `json:"warnings,omitempty"`
}

func parseAgentBodySearchResult(out []byte) (agentBodySearchResponse, string, error) {
	trimmed := strings.TrimSpace(string(out))
	if trimmed == "" {
		return agentBodySearchResponse{}, "", errors.New("empty body search output")
	}
	var env struct {
		Error       string                `json:"error"`
		Hits        []rawBodySearchHit    `json:"hits"`
		Next        string                `json:"next"`
		More        bool                  `json:"more"`
		Checked     int                   `json:"checked"`
		Oldest      int64                 `json:"oldest"`
		BytesRead   int64                 `json:"bytes_read"`
		SkippedLong bool                  `json:"skipped_long"`
		Warnings    []agentSessionWarning `json:"warnings"`
	}
	if err := json.Unmarshal([]byte(trimmed), &env); err != nil {
		return agentBodySearchResponse{}, "", err
	}
	if env.Error == "no_python3" {
		return agentBodySearchResponse{}, "no_python3", nil
	}
	if env.Error != "" {
		return agentBodySearchResponse{}, env.Error, errors.New(env.Error)
	}
	hits := make([]agentBodySearchHit, 0, len(env.Hits))
	for _, h := range env.Hits {
		cleaned := filterAgentOldSessions([]rawAgentOldSession{h.rawAgentOldSession})
		if len(cleaned) != 1 {
			continue
		}
		role := h.HitRole
		if role != "user" && role != "assistant" {
			role = ""
		}
		hits = append(hits, agentBodySearchHit{
			agentOldSession: cleaned[0],
			Snippet:         clipText(strings.TrimSpace(h.Snippet), 200),
			HitRole:         role,
			HitLoc:          clipText(strings.TrimSpace(h.HitLoc), 120),
		})
	}
	return agentBodySearchResponse{
		Hits:        hits,
		Next:        env.Next,
		More:        env.More,
		Checked:     env.Checked,
		Oldest:      env.Oldest,
		BytesRead:   env.BytesRead,
		SkippedLong: env.SkippedLong,
		Warnings:    filterAgentWarnings(env.Warnings),
	}, "", nil
}

type rawBodySearchHit struct {
	rawAgentOldSession
	Snippet string `json:"snippet"`
	HitRole string `json:"hit_role"`
	HitLoc  string `json:"hit_loc"`
}

const agentSessionsBodySh = `command -v python3 >/dev/null 2>&1 || { printf "{\"error\":\"no_python3\"}\n"; exit 0; }
_io=
command -v ionice >/dev/null 2>&1 && ionice -c 3 true 2>/dev/null && _io="ionice -c 3"
_ni=
command -v nice >/dev/null 2>&1 && nice -n 19 true 2>/dev/null && _ni="nice -n 19"
exec $_io $_ni python3 -I -c "$1" "$2"`

func agentSessionsBodyCommand(params agentSessionsBodyParams) string {
	b, _ := json.Marshal(params)
	return "/bin/sh -c " + sshx.QuoteShell(agentSessionsBodySh) + " corral " +
		sshx.QuoteShell(agentSessionsBodyScript) + " " +
		sshx.QuoteShell(string(b))
}

const agentSessionsBodyScript = pyHistoryCommon + `
import signal, threading

t0 = time.monotonic()
try:
    cfg = json.loads(sys.argv[1] or '{}')
except Exception:
    cfg = {}

hard_alarm = int(cfg.get('hard_alarm') or 14)
if hard_alarm > 0 and hasattr(signal, 'alarm'):
    try:
        signal.signal(signal.SIGALRM, lambda *_: os._exit(124))
        signal.alarm(hard_alarm)
    except Exception:
        pass

active_con = [None]
if cfg.get('watch_stdin'):
    def _stdin_watchdog():
        try:
            while True:
                b = os.read(0, 64)
                if not b:
                    break
        except Exception:
            pass
        con = active_con[0]
        if con is not None:
            try:
                con.interrupt()
            except Exception:
                pass
        os._exit(130)
    threading.Thread(target=_stdin_watchdog, daemon=True).start()

def main():
    query = (cfg.get('q') or '').strip().lower()
    tokens = [t for t in query.split() if t]
    if not tokens:
        return {'hits': [], 'more': False, 'checked': 0, 'oldest': 0, 'bytes_read': 0, 'warnings': []}
    byte_rxs = build_token_byte_regexes(tokens)
    want_kinds = set(cfg.get('kinds') or [])
    want_dirs = {norm_dir(d) for d in (cfg.get('dirs') or []) if norm_dir(d)}
    want_project = norm_dir(cfg.get('project') or '')
    since_ms = int(cfg.get('since') or 0)
    until_ms = int(cfg.get('until') or 0)
    want_auto = bool(cfg.get('auto'))
    max_hits = int(cfg.get('max_hits') or 40)
    max_bytes = int(cfg.get('max_bytes') or (32 << 20))
    soft_sec = float(cfg.get('soft_sec') or 5.5)
    cursor = cfg.get('cursor') if isinstance(cfg.get('cursor'), dict) else None

    def want_kind(k):
        return (not want_kinds) or (k in want_kinds)

    def cmp_key(ms, k, sid):
        return (-ms, k, sid)

    cur_key = cmp_key(int(cursor.get('ms') or 0), cursor.get('k') or '', cursor.get('id') or '') if cursor else None
    cur_off = int(cursor.get('off') or 0) if cursor else 0
    cur_seq = int(cursor.get('seq') or 0) if cursor else 0
    cur_ak = (cursor.get('ak') or '') if cursor else ''
    cur_aid = (cursor.get('aid') or '') if cursor else ''

    def time_ok(ms):
        if since_ms > 0 and ms < since_ms:
            return False
        if until_ms > 0 and ms > until_ms:
            return False
        return True

    def dir_proj_ok(d, repo):
        if want_dirs and d not in want_dirs:
            return False
        if want_project and repo != want_project and d != want_project:
            return False
        return True

    warnings = []
    def add_warning(kind_name, code):
        for item in warnings:
            if item['kind'] == kind_name and item['code'] == code:
                return
        warnings.append({'kind': kind_name, 'code': code})

    def check_sqlite_db(kind_name, db_path):
        if sqlite3 is None:
            add_warning(kind_name, 'sqlite3_missing')
            return False
        try:
            st = os.stat(db_path)
        except OSError as e:
            if e.errno in (errno.ENOENT, errno.ENOTDIR):
                return False
            add_warning(kind_name, 'db_error')
            return False
        if not stat.S_ISREG(st.st_mode):
            return False
        if not os.access(db_path, os.R_OK):
            add_warning(kind_name, 'db_error')
            return False
        return True

    # Build lightweight candidate list sorted by (-ms, kind, id).
    # Each entry: (ms, kind, sid, meta_dict)
    cands = []

    # 1. Claude files
    if want_kind('claude'):
        seen_cl = set()
        for cfg_dir in claude_config_dirs():
            base = os.path.join(cfg_dir, 'projects')
            if not os.path.isdir(base):
                continue
            try:
                for proj in os.scandir(base):
                    if not proj.is_dir():
                        continue
                    try:
                        for ent in os.scandir(proj.path):
                            if not ent.is_file() or not ent.name.endswith('.jsonl'):
                                continue
                            sid = ent.name[:-6]
                            if not UUID_RE.match(sid) or sid in seen_cl:
                                continue
                            try:
                                st = ent.stat()
                                if st.st_size > 0:
                                    ms = int(st.st_mtime * 1000)
                                    if time_ok(ms):
                                        seen_cl.add(sid)
                                        cands.append((ms, 'claude', sid, {'path': ent.path, 'size': st.st_size}))
                            except OSError:
                                pass
                    except OSError:
                        pass
            except OSError:
                pass

    # 2. Codex threads
    if want_kind('codex'):
        seen_cx = set()
        checked_any_cx = False
        for home in codex_homes():
            db_path = find_codex_db(home)
            if not checked_any_cx:
                if not check_sqlite_db('codex', db_path):
                    continue
                checked_any_cx = True
            else:
                if sqlite3 is None or not os.path.isfile(db_path):
                    continue
            # Build rollout map lazily if needed
            rollout_by_sid = {}
            sess_root = os.path.join(home, 'sessions')
            con = None
            try:
                con = sqlite3.connect('file:' + urllib.parse.quote(db_path) + '?mode=ro', uri=True, timeout=2)
                active_con[0] = con
                cols = {r[1] for r in con.execute('PRAGMA table_info(threads)')}
                if 'id' not in cols or 'cwd' not in cols:
                    add_warning('codex', 'db_error')
                    continue
                sel_cols = ['id', 'cwd']
                for cname in ('name', 'title', 'first_user_message', 'preview', 'source', 'thread_source', 'updated_at', 'updated_at_ms', 'recency_at', 'rollout_path'):
                    sel_cols.append(cname if cname in cols else 'NULL')
                where_arch = 'WHERE COALESCE(archived, 0) = 0' if 'archived' in cols else ''
                need_glob = 'rollout_path' not in cols
                rows = list(con.execute('SELECT ' + ', '.join(sel_cols) + ' FROM threads ' + where_arch))
                if need_glob and os.path.isdir(sess_root):
                    for root, _, fnames in os.walk(sess_root):
                        for fn in fnames:
                            if fn.startswith('rollout-') and fn.endswith('.jsonl'):
                                m = re.search(r'([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\.jsonl$', fn, re.I)
                                if m:
                                    rollout_by_sid[m.group(1).lower()] = os.path.join(root, fn)
                for r in rows:
                    sid = str(r[0] or '')
                    if not sid or sid in seen_cx or not UUID_RE.match(sid):
                        continue
                    seen_cx.add(sid)
                    d = norm_dir(r[1])
                    if not d:
                        continue
                    ms = to_ms(r[9]) or to_ms(r[10]) or to_ms(r[8])
                    if not time_ok(ms):
                        continue
                    src = (r[6] or '').strip() if isinstance(r[6], str) else ''
                    tsrc = (r[7] or '').strip() if isinstance(r[7], str) else ''
                    is_auto = (src in ('exec', 'subagent') or src.startswith('{') or tsrc in ('subagent', 'guardian_review'))
                    if is_auto != want_auto:
                        continue
                    repo, wt = resolve_repo(d)
                    if not dir_proj_ok(d, repo):
                        continue
                    rp = r[11] if isinstance(r[11], str) and os.path.isfile(r[11]) else rollout_by_sid.get(sid.lower(), '')
                    if not rp and os.path.isdir(sess_root):
                        for cand_p in glob.glob(os.path.join(sess_root, '*', '*', '*', 'rollout-*-' + sid + '.jsonl')):
                            if os.path.isfile(cand_p):
                                rp = cand_p
                                break
                    if not rp:
                        continue
                    name = clean(r[2], 120)
                    title_col = clean(r[3], 120)
                    first_col = clean(r[4], 200)
                    prev_col = clean(r[5], 200)
                    first = first_col or prev_col
                    title = name or title_col or first
                    last = prev_col if (prev_col and prev_col != first) else ''
                    cands.append((ms, 'codex', sid, {
                        'path': rp, 'dir': d, 'repo': repo, 'worktree': wt,
                        'title': title, 'first': first, 'last': last, 'auto': is_auto,
                    }))
            except sqlite3.Error:
                add_warning('codex', 'db_error')
            finally:
                active_con[0] = None
                if con is not None:
                    try:
                        con.close()
                    except Exception:
                        pass

    # 3. Antigravity
    if want_kind('agy') and not want_auto:
        db_path = agy_db_path()
        if check_sqlite_db('agy', db_path):
            con = None
            try:
                con = sqlite3.connect('file:' + urllib.parse.quote(db_path) + '?mode=ro', uri=True, timeout=2)
                active_con[0] = con
                for sid, title_raw, preview_raw, mod, uris_raw in con.execute(
                    """SELECT conversation_id, title, preview, last_modified_time, workspace_uris
                       FROM conversation_summaries
                       WHERE COALESCE(parent_conversation_id, '') = ''
                         AND COALESCE(nesting_depth, 0) = 0
                         AND COALESCE(killed, 0) = 0
                         AND (COALESCE(app_data_dir, '') = '' OR app_data_dir = 'antigravity-cli')"""
                ):
                    if not sid or not UUID_RE.match(str(sid)):
                        continue
                    ms = parse_iso_ms(mod)
                    if not time_ok(ms):
                        continue
                    try:
                        uris = json.loads(uris_raw) if uris_raw else []
                    except Exception:
                        uris = []
                    dirs = [norm_dir(u) for u in uris if isinstance(u, str) and norm_dir(u)]
                    if not dirs:
                        continue
                    chosen_d = dirs[0]
                    chosen_repo, chosen_wt = resolve_repo(chosen_d)
                    for u in dirs:
                        rp, wt = resolve_repo(u)
                        if (want_dirs and u in want_dirs) or (want_project and (rp == want_project or u == want_project)):
                            chosen_d, chosen_repo, chosen_wt = u, rp, wt
                            break
                    if not dir_proj_ok(chosen_d, chosen_repo):
                        continue
                    tp = agy_transcript_path(str(sid))
                    if not tp:
                        continue
                    t = clean(title_raw, 120)
                    f = clean(preview_raw, 200)
                    cands.append((ms, 'agy', str(sid), {
                        'path': tp, 'dir': chosen_d, 'repo': chosen_repo, 'worktree': chosen_wt,
                        'title': t or f, 'first': f, 'last': '', 'auto': False,
                    }))
            except sqlite3.Error:
                add_warning('agy', 'db_error')
            finally:
                active_con[0] = None
                if con is not None:
                    try:
                        con.close()
                    except Exception:
                        pass

    # 4. Devin
    dv_db = devin_db_path()
    if want_kind('devin') and not want_auto:
        if check_sqlite_db('devin', dv_db):
            con = None
            try:
                con = sqlite3.connect('file:' + urllib.parse.quote(dv_db) + '?mode=ro', uri=True, timeout=2)
                active_con[0] = con
                has_ph = con.execute("SELECT 1 FROM sqlite_master WHERE type='table' AND name='prompt_history'").fetchone() is not None
                if has_ph:
                    q_sql = """SELECT id, working_directory, title, last_activity_at,
                                      (SELECT content FROM prompt_history p WHERE p.session_id = s.id AND COALESCE(p.is_shell, 0) = 0 ORDER BY p.id ASC LIMIT 1),
                                      (SELECT content FROM prompt_history p WHERE p.session_id = s.id AND COALESCE(p.is_shell, 0) = 0 ORDER BY p.id DESC LIMIT 1)
                               FROM sessions s WHERE COALESCE(hidden, 0) = 0"""
                else:
                    q_sql = "SELECT id, working_directory, title, last_activity_at, '', '' FROM sessions WHERE COALESCE(hidden, 0) = 0"
                for sid, cwd, title_raw, act, first_raw, last_raw in con.execute(q_sql):
                    if not sid or not DEVIN_ID_RE.match(str(sid)):
                        continue
                    d = norm_dir(cwd)
                    if not d:
                        continue
                    ms = to_ms(act)
                    if not time_ok(ms):
                        continue
                    repo, wt = resolve_repo(d)
                    if not dir_proj_ok(d, repo):
                        continue
                    t = clean(title_raw, 120)
                    f = clean(first_raw, 200)
                    l = clean(last_raw, 200)
                    cands.append((ms, 'devin', str(sid), {
                        'db': dv_db, 'dir': d, 'repo': repo, 'worktree': wt,
                        'title': t or f, 'first': f, 'last': l, 'auto': False,
                    }))
            except sqlite3.Error:
                add_warning('devin', 'db_error')
            finally:
                active_con[0] = None
                if con is not None:
                    try:
                        con.close()
                    except Exception:
                        pass

    # 5. OpenCode
    oc_db = opencode_db_path()
    if want_kind('opencode') and not want_auto:
        if check_sqlite_db('opencode', oc_db):
            con = None
            try:
                con = sqlite3.connect('file:' + urllib.parse.quote(oc_db) + '?mode=ro', uri=True, timeout=2)
                active_con[0] = con
                tbls = {r[0] for r in con.execute("SELECT name FROM sqlite_master WHERE type IN ('table', 'view')")}
                existing_tbls = [t for t in ('session_v2', 'session') if t in tbls]
                if not existing_tbls:
                    add_warning('opencode', 'db_error')
                else:
                    seen_oc = set()
                    for tbl in existing_tbls:
                        try:
                            tcols = {r[1] for r in con.execute('PRAGMA table_info(' + tbl + ')')}
                            where_oc = 'WHERE parent_id IS NULL'
                            if 'time_archived' in tcols:
                                where_oc += ' AND time_archived IS NULL'
                            for sid, cwd, title_raw, upd in con.execute(
                                'SELECT id, directory, title, time_updated FROM ' + tbl + ' ' + where_oc
                            ):
                                if not sid or sid in seen_oc or not OC_ID_RE.match(str(sid)):
                                    continue
                                seen_oc.add(sid)
                                d = norm_dir(cwd)
                                if not d:
                                    continue
                                ms = to_ms(upd)
                                if not time_ok(ms):
                                    continue
                                repo, wt = resolve_repo(d)
                                if not dir_proj_ok(d, repo):
                                    continue
                                cands.append((ms, 'opencode', str(sid), {
                                    'db': oc_db, 'v2': (tbl == 'session_v2'), 'dir': d, 'repo': repo, 'worktree': wt,
                                    'title': clean(title_raw, 120), 'first': '', 'last': '', 'auto': False,
                                }))
                        except sqlite3.Error:
                            add_warning('opencode', 'db_error')
            except sqlite3.Error:
                add_warning('opencode', 'db_error')
            finally:
                active_con[0] = None
                if con is not None:
                    try:
                        con.close()
                    except Exception:
                        pass

    cands.sort(key=lambda x: (-x[0], x[1], x[2]))

    hits = []
    bytes_read = 0
    batch_checked = 0
    probed_count = 0
    skipped_long = False
    oldest = int(cursor.get('old') or 0) if cursor else 0
    prev_checked = int(cursor.get('chk') or 0) if cursor else 0
    more = False
    next_cur = ''

    def add_read(n):
        nonlocal bytes_read
        bytes_read += n

    def encode_cur(ms, k, sid, off, chk, old_ms, ak='', aid='', seq=0):
        cobj = {'ms': ms, 'k': k, 'id': sid, 'chk': chk, 'old': old_ms}
        if off > 0:
            cobj['off'] = off
        if seq > 0:
            cobj['seq'] = seq
        if ak and aid:
            cobj['ak'] = ak
            cobj['aid'] = aid
        return base64.urlsafe_b64encode(json.dumps(cobj, separators=(',', ':')).encode('utf-8')).decode('ascii').rstrip('=')

    def file_has_bytes(fpath, needle):
        try:
            with open(fpath, 'rb') as rf:
                overlap = b''
                nlen = len(needle)
                while True:
                    chunk = rf.read(262144)
                    if not chunk:
                        return False
                    add_read(len(chunk))
                    if needle in (overlap + chunk):
                        return True
                    overlap = chunk[-(nlen - 1):] if nlen > 1 else b''
        except OSError:
            return False

    def codex_rolled_offs_for(fpath):
        if not file_has_bytes(fpath, b'"thread_rolled_back"'):
            return set()
        raw_lines = []
        try:
            with open(fpath, 'rb') as rf:
                off = 0
                while True:
                    ln = rf.readline()
                    if not ln:
                        break
                    add_read(len(ln))
                    if ln and ln[0] == 123:
                        try:
                            raw_lines.append((off, json.loads(ln.decode('utf-8', 'ignore'))))
                        except Exception:
                            pass
                    off += len(ln)
        except OSError:
            return set()
        _, rolled = codex_apply_rollbacks(raw_lines)
        return rolled

    def claude_dead_uuids_for(fpath):
        # Fast pre-check: rewind/retraction only happens when parentUuid or retractedMessageUuids exists.
        try:
            sz = os.path.getsize(fpath)
            if sz > 16 * 1024 * 1024:
                return set()
            objs = []
            with open(fpath, 'rb') as rf:
                while True:
                    ln = rf.readline()
                    if not ln:
                        break
                    add_read(len(ln))
                    if ln and ln[0] == 123:
                        try:
                            objs.append(json.loads(ln.decode('utf-8', 'ignore')))
                        except Exception:
                            pass
            return claude_dead_uuids(objs)
        except OSError:
            return set()

    # Build ordered scan worklist:
    # If cursor pins an active session (ak, aid) — e.g. mid-file or mid-SQLite or
    # paused at off=0 — locate it directly by (kind, id) regardless of mtime changes (#11).
    worklist = []
    pinned_pair = None
    if cur_ak and cur_aid:
        for ms, kind, sid, meta in cands:
            if kind == cur_ak and sid == cur_aid:
                worklist.append((ms, kind, sid, meta, cur_off, cur_seq, True))
                pinned_pair = (kind, sid)
                break
    for ms, kind, sid, meta in cands:
        if pinned_pair is not None and (kind, sid) == pinned_pair:
            continue
        k_tuple = cmp_key(ms, kind, sid)
        if cur_key is not None:
            if k_tuple < cur_key:
                continue
            if k_tuple == cur_key:
                # Legacy cursor without ak/aid: resume if cur_off > 0, else already done.
                if not cur_ak and cur_off > 0:
                    worklist.append((ms, kind, sid, meta, cur_off, 0, True))
                continue
        worklist.append((ms, kind, sid, meta, 0, 0, False))

    dv_con = None
    oc_con = None
    oc_has_p2 = False
    last_done = (int(cursor.get('ms') or 0), cursor.get('k') or '', cursor.get('id') or '') if cursor else None
    try:
        for ms, kind, sid, meta, start_off, start_seq, is_resumed in worklist:
            # Soft deadline & byte budget apply even when 0 sessions matched (e.g. 1,500 auto files) (#15).
            if probed_count > 0:
                if len(hits) >= max_hits or bytes_read >= max_bytes or (time.monotonic() - t0) >= soft_sec:
                    more = True
                    # Pin the unstarted current item at off=0 so it is guaranteed not skipped (#6).
                    wm = last_done if (last_done is not None and last_done[1]) else (ms, kind, sid)
                    next_cur = encode_cur(wm[0], wm[1], wm[2], 0, prev_checked + batch_checked, oldest, ak=kind, aid=sid, seq=0)
                    break

            probed_count += 1

            # Resolve Claude metadata lazily using unified parse_claude_summary() with budget callback (#13/#14/#15).
            if kind == 'claude':
                hm = parse_claude_summary(meta['path'], read_cb=add_read)
                if hm is None:
                    if not is_resumed:
                        last_done = (ms, kind, sid)
                    continue
                cwd, title, first, last, is_auto, long_first = hm
                if not cwd or (not title and not first and not long_first):
                    if not is_resumed:
                        last_done = (ms, kind, sid)
                    continue
                if is_auto != want_auto:
                    if not is_resumed:
                        last_done = (ms, kind, sid)
                    continue
                repo, wt = resolve_repo(cwd)
                if not dir_proj_ok(cwd, repo):
                    if not is_resumed:
                        last_done = (ms, kind, sid)
                    continue
                meta['dir'] = cwd
                meta['repo'] = repo
                meta['worktree'] = wt
                meta['title'] = title
                meta['first'] = first
                meta['last'] = last
                meta['auto'] = is_auto

            if not is_resumed:
                batch_checked += 1
            if ms > 0 and (oldest == 0 or ms < oldest):
                oldest = ms

            if kind in ('claude', 'codex', 'agy'):
                ext_fn = extract_claude_line if kind == 'claude' else (extract_codex_line if kind == 'codex' else extract_agy_line)
                fpath = meta['path']
                paused = False
                paused_off = start_off
                found_hit = None
                rolled_offs = None
                dead_uids = None
                try:
                    cur_sz = os.path.getsize(fpath)
                    # If file was truncated or replaced since previous batch, restart from 0 (#11).
                    if start_off > cur_sz:
                        start_off = 0
                    with open(fpath, 'rb') as f:
                        if start_off > 0:
                            f.seek(start_off)
                        carry = b''
                        body_off = start_off
                        CHUNK = 262144
                        MAX_LINE = 4 << 20
                        lines_in_file = 0
                        while True:
                            rem_bytes = max_bytes - bytes_read
                            # Guarantee at least one complete line of progress on the first item of a batch (#6).
                            must_progress = (probed_count == 1 and lines_in_file == 0 and body_off == start_off)
                            if not must_progress:
                                if rem_bytes <= 0 and bytes_read > 0:
                                    paused = True
                                    paused_off = body_off
                                    break
                                if (time.monotonic() - t0) >= soft_sec and bytes_read > 0:
                                    paused = True
                                    paused_off = body_off
                                    break
                            read_sz = CHUNK if must_progress else min(CHUNK, max(65536, rem_bytes))
                            raw = f.read(read_sz)
                            eof = (len(raw) == 0)
                            add_read(len(raw))
                            buf = carry + raw
                            if not eof:
                                nl = buf.rfind(b'\n')
                                if nl >= 0:
                                    body = buf[:nl + 1]
                                    carry = buf[nl + 1:]
                                else:
                                    if len(buf) > MAX_LINE:
                                        # Oversized single line: mark skipped_long and advance past its newline (#13).
                                        skipped_long = True
                                        body_off += len(buf)
                                        carry = b''
                                        while True:
                                            skip_c = f.read(65536)
                                            if not skip_c:
                                                eof = True
                                                break
                                            add_read(len(skip_c))
                                            snl = skip_c.find(b'\n')
                                            if snl >= 0:
                                                body_off += snl + 1
                                                carry = skip_c[snl + 1:]
                                                break
                                            body_off += len(skip_c)
                                        lines_in_file += 1
                                        if eof:
                                            break
                                    else:
                                        carry = buf
                                    continue
                            else:
                                body = buf
                                carry = b''
                            if body:
                                lines_in_file += 1
                                if all(rx.search(body) for rx in byte_rxs):
                                    pos = 0
                                    blen = len(body)
                                    while pos < blen:
                                        end = body.find(b'\n', pos)
                                        if end < 0:
                                            end = blen
                                        line_b = body[pos:end]
                                        line_off = body_off + pos
                                        pos = end + 1
                                        if len(line_b) > MAX_LINE:
                                            skipped_long = True
                                            continue
                                        if not line_b or line_b[0] != 123:
                                            continue
                                        if not all(rx.search(line_b) for rx in byte_rxs):
                                            continue
                                        try:
                                            obj = json.loads(line_b.decode('utf-8', 'ignore'))
                                        except Exception:
                                            continue
                                        ext = ext_fn(obj)
                                        if not ext:
                                            continue
                                        role, text = ext
                                        if not match_tokens_text(text, tokens):
                                            continue
                                        # Exclude rolled-back Codex turns & rewound/retracted Claude rows (#16).
                                        if kind == 'codex':
                                            if rolled_offs is None:
                                                rolled_offs = codex_rolled_offs_for(fpath)
                                            if line_off in rolled_offs:
                                                continue
                                        elif kind == 'claude':
                                            uid = obj.get('uuid') if isinstance(obj, dict) else None
                                            if isinstance(uid, str) and uid:
                                                if dead_uids is None:
                                                    dead_uids = claude_dead_uuids_for(fpath)
                                                if uid in dead_uids:
                                                    continue
                                        found_hit = (role, make_snippet(text, tokens, 200), 'off:' + str(line_off))
                                        break
                                body_off += len(body)
                            if found_hit is not None or eof:
                                break
                except OSError:
                    if not is_resumed:
                        last_done = (ms, kind, sid)
                    continue

                if found_hit is not None:
                    hits.append({
                        'id': sid, 'kind': kind, 'dir': meta['dir'], 'repo': meta['repo'], 'worktree': meta['worktree'],
                        'ms': ms, 'title': meta['title'], 'first': meta['first'], 'last': meta['last'], 'auto': meta['auto'],
                        'snippet': found_hit[1], 'hit_role': found_hit[0], 'hit_loc': found_hit[2],
                    })
                elif paused:
                    more = True
                    wm = last_done if (is_resumed and last_done is not None and last_done[1]) else (ms, kind, sid)
                    next_cur = encode_cur(wm[0], wm[1], wm[2], paused_off, prev_checked + batch_checked, oldest, ak=kind, aid=sid, seq=0)
                    break

            elif kind == 'devin':
                if dv_con is None:
                    dv_con = sqlite3.connect('file:' + urllib.parse.quote(meta['db']) + '?mode=ro', uri=True, timeout=2)
                    active_con[0] = dv_con
                try:
                    chain = devin_chain_nodes(dv_con, sid)
                    if start_seq > len(chain):
                        start_seq = 0
                    found_hit = None
                    paused = False
                    paused_seq = start_seq
                    msgs_done = 0
                    i = start_seq
                    while i < len(chain):
                        must_progress = (probed_count == 1 and msgs_done == 0)
                        if not must_progress and (bytes_read >= max_bytes or (time.monotonic() - t0) >= soft_sec):
                            paused = True
                            paused_seq = i
                            break
                        part = chain[i:i + 50]
                        q = 'SELECT node_id, chat_message FROM message_nodes WHERE session_id = ? AND node_id IN (' + ','.join('?' * len(part)) + ')'
                        by_id = dict(dv_con.execute(q, [sid] + part))
                        for offset_j, nid in enumerate(part):
                            cur_idx = i + offset_j
                            if not (probed_count == 1 and msgs_done == 0) and (bytes_read >= max_bytes or (time.monotonic() - t0) >= soft_sec):
                                paused = True
                                paused_seq = cur_idx
                                break
                            msgs_done += 1
                            raw_msg = by_id.get(nid)
                            if not isinstance(raw_msg, str):
                                continue
                            raw_b = raw_msg.encode('utf-8', 'ignore')
                            add_read(len(raw_b))
                            if not all(rx.search(raw_b) for rx in byte_rxs):
                                continue
                            try:
                                m = json.loads(raw_msg)
                            except Exception:
                                continue
                            ext = extract_devin_msg(m)
                            if ext and match_tokens_text(ext[1], tokens):
                                found_hit = (ext[0], make_snippet(ext[1], tokens, 200), 'node:' + str(nid))
                                break
                        if found_hit is not None or paused:
                            break
                        i += len(part)
                    if found_hit is not None:
                        hits.append({
                            'id': sid, 'kind': 'devin', 'dir': meta['dir'], 'repo': meta['repo'], 'worktree': meta['worktree'],
                            'ms': ms, 'title': meta['title'], 'first': meta['first'], 'last': meta['last'], 'auto': False,
                            'snippet': found_hit[1], 'hit_role': found_hit[0], 'hit_loc': found_hit[2],
                        })
                    elif paused:
                        more = True
                        wm = last_done if (is_resumed and last_done is not None and last_done[1]) else (ms, kind, sid)
                        next_cur = encode_cur(wm[0], wm[1], wm[2], 0, prev_checked + batch_checked, oldest, ak='devin', aid=sid, seq=paused_seq)
                        break
                except sqlite3.Error:
                    add_warning('devin', 'db_error')

            elif kind == 'opencode':
                if oc_con is None:
                    oc_con = sqlite3.connect('file:' + urllib.parse.quote(meta['db']) + '?mode=ro', uri=True, timeout=2)
                    active_con[0] = oc_con
                    oc_has_p2 = oc_con.execute("SELECT 1 FROM sqlite_master WHERE type='table' AND name='session_part'").fetchone() is not None
                try:
                    found_hit = None
                    paused = False
                    paused_seq = start_seq
                    msgs_done = 0
                    is_v2 = bool(meta.get('v2'))
                    rev_info = opencode_revert_info(oc_con, sid, is_v2)
                    if is_v2:
                        sql = "SELECT id, type, data, seq FROM session_message WHERE session_id = ? AND type IN ('user', 'assistant') ORDER BY seq ASC, time_created ASC LIMIT -1 OFFSET ?"
                        for offset_j, (mid, mtype, mdata, mseq) in enumerate(oc_con.execute(sql, (sid, start_seq))):
                            cur_idx = start_seq + offset_j
                            must_progress = (probed_count == 1 and msgs_done == 0)
                            if not must_progress and (bytes_read >= max_bytes or (time.monotonic() - t0) >= soft_sec):
                                paused = True
                                paused_seq = cur_idx
                                break
                            msgs_done += 1
                            if opencode_is_reverted(mid, mseq, rev_info):
                                continue
                            if not isinstance(mdata, str):
                                continue
                            add_read(len(mdata.encode('utf-8', 'ignore')))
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
                                if oc_has_p2 and not items:
                                    for (pdata,) in oc_con.execute('SELECT data FROM session_part WHERE session_id = ? AND message_id = ? ORDER BY ordinal', (sid, mid)):
                                        if isinstance(pdata, str):
                                            add_read(len(pdata.encode('utf-8', 'ignore')))
                                            try:
                                                items.append(json.loads(pdata))
                                            except Exception:
                                                pass
                                for it in items:
                                    if isinstance(it, dict) and it.get('type') == 'text' and isinstance(it.get('text'), str) and it['text'].strip():
                                        texts.append(it['text'].strip())
                            joined = '\n'.join(texts)
                            if joined and match_tokens_text(joined, tokens):
                                found_hit = (mtype, make_snippet(joined, tokens, 200), 'msg:' + str(mid))
                                break
                    else:
                        sql = 'SELECT id, data FROM message WHERE session_id = ? ORDER BY time_created ASC, id ASC LIMIT -1 OFFSET ?'
                        for offset_j, (mid, mdata) in enumerate(oc_con.execute(sql, (sid, start_seq))):
                            cur_idx = start_seq + offset_j
                            must_progress = (probed_count == 1 and msgs_done == 0)
                            if not must_progress and (bytes_read >= max_bytes or (time.monotonic() - t0) >= soft_sec):
                                paused = True
                                paused_seq = cur_idx
                                break
                            msgs_done += 1
                            if opencode_is_reverted(mid, 0, rev_info):
                                continue
                            try:
                                mo = json.loads(mdata) if isinstance(mdata, str) else {}
                            except Exception:
                                continue
                            role = mo.get('role') if isinstance(mo, dict) else ''
                            if role not in ('user', 'assistant'):
                                continue
                            texts = []
                            for (pdata,) in oc_con.execute('SELECT data FROM part WHERE session_id = ? AND message_id = ? ORDER BY time_created ASC, id ASC', (sid, mid)):
                                if not isinstance(pdata, str):
                                    continue
                                add_read(len(pdata.encode('utf-8', 'ignore')))
                                try:
                                    po = json.loads(pdata)
                                except Exception:
                                    continue
                                if isinstance(po, dict) and po.get('type') == 'text' and isinstance(po.get('text'), str) and po['text'].strip():
                                    texts.append(po['text'].strip())
                            joined = '\n'.join(texts)
                            if joined and match_tokens_text(joined, tokens):
                                found_hit = (role, make_snippet(joined, tokens, 200), 'msg:' + str(mid))
                                break
                    if found_hit is not None:
                        hits.append({
                            'id': sid, 'kind': 'opencode', 'dir': meta['dir'], 'repo': meta['repo'], 'worktree': meta['worktree'],
                            'ms': ms, 'title': meta['title'], 'first': meta['first'], 'last': meta['last'], 'auto': False,
                            'snippet': found_hit[1], 'hit_role': found_hit[0], 'hit_loc': found_hit[2],
                        })
                    elif paused:
                        more = True
                        wm = last_done if (is_resumed and last_done is not None and last_done[1]) else (ms, kind, sid)
                        next_cur = encode_cur(wm[0], wm[1], wm[2], 0, prev_checked + batch_checked, oldest, ak='opencode', aid=sid, seq=paused_seq)
                        break
                except sqlite3.Error:
                    add_warning('opencode', 'db_error')
            if not is_resumed:
                last_done = (ms, kind, sid)
    finally:
        active_con[0] = None
        for c_obj in (dv_con, oc_con):
            if c_obj is not None:
                try:
                    c_obj.close()
                except Exception:
                    pass

    return {
        'hits': hits,
        'next': next_cur,
        'more': more,
        'checked': prev_checked + batch_checked,
        'oldest': oldest,
        'bytes_read': bytes_read,
        'skipped_long': skipped_long,
        'warnings': warnings,
    }

try:
    res = main()
    sys.stdout.write(json.dumps(res, ensure_ascii=False, separators=(',', ':')) + '\n')
    sys.stdout.flush()
except Exception:
    sys.stdout.write('{"error":"internal"}\n')
    sys.stdout.flush()
os._exit(0)
`
