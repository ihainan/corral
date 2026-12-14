package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/ihainan/corral/internal/sshx"
)

// agentSessionWarning reports a per-agent non-fatal read issue during history search.
type agentSessionWarning struct {
	Kind string `json:"kind"`
	Code string `json:"code"`
}

// agentOldSession is one resumable conversation returned by
// GET /api/sessions/{id}/agent-sessions across all folders and agent kinds.
type agentOldSession struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Dir      string `json:"dir"`
	Modified int64  `json:"modified"`
	Title    string `json:"title,omitempty"`
	First    string `json:"first,omitempty"`
}

// GET /api/sessions/{id}/agent-sessions?q=…&kind=…&dir=…
// Searches past conversations across all folders (or one optional dir) and all
// supported agent kinds (claude, codex, opencode, agy, devin, pi).
func isSearchAgentKind(kind string) bool {
	return agentKinds[kind] || kind == "pi"
}

func (s *Server) apiAgentSessions(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.runningSession(w, r)
	if !ok {
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if len(q) > 120 {
		q = q[:120]
	}
	kind := strings.TrimSpace(r.URL.Query().Get("kind"))
	if kind != "" && !isSearchAgentKind(kind) {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid agent kind")
		return
	}
	rawDirs := r.URL.Query()["dir"]
	var cleanDirs []string
	seenDirs := make(map[string]struct{}, len(rawDirs))
	for _, raw := range rawDirs {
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
	dir := strings.Join(cleanDirs, "\n")
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	res, err := sshx.Exec(ctx, sess.Client(), agentSessionsSearchCommand(q, kind, dir), 512<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
	out := res.Out
	if errors.Is(err, sshx.ErrBusy) {
		writeSSHChannelsBusy(w)
		return
	}
	if err != nil {
		writeError(w, http.StatusBadGateway, "host_error", "the host's session list could not be read")
		return
	}
	sessions, errCode, warnings, parseErr := parseAgentSessionsResult(out)
	if errCode == "no_python3" {
		writeError(w, http.StatusUnprocessableEntity, "no_python3", "python3 is not installed on this host")
		return
	}
	if parseErr != nil {
		writeError(w, http.StatusBadGateway, "parse_failed", "the host's session list could not be parsed")
		return
	}
	resp := map[string]any{"sessions": sessions}
	if len(warnings) > 0 {
		resp["warnings"] = warnings
	}
	writeJSON(w, http.StatusOK, resp)
}

const agentSessionsSearchSh = `command -v python3 >/dev/null 2>&1 || { printf "{\"error\":\"no_python3\"}\n"; exit 0; }
exec python3 -I -c "$1" "$2" "$3" "$4"`

func agentSessionsSearchCommand(q, kind, dir string) string {
	return "/bin/sh -c " + sshx.QuoteShell(agentSessionsSearchSh) + " corral " +
		sshx.QuoteShell(agentSessionsSearchScript) + " " +
		sshx.QuoteShell(q) + " " +
		sshx.QuoteShell(kind) + " " +
		sshx.QuoteShell(dir)
}

const agentSessionsSearchScript = `import datetime, errno, glob, json, os, re, stat, sys, urllib.parse
try:
    import sqlite3
except Exception:
    sqlite3 = None

query = (sys.argv[1] or '').strip().lower()
tokens = [t for t in query.split() if t]
want_kind = (sys.argv[2] or '').strip()
raw_dirs = [x.strip() for x in (sys.argv[3] or '').split('\n') if x.strip()]
want_dirs = set()
for wd in raw_dirs:
    if wd == '~' or wd.startswith('~/'):
        wd = os.path.expanduser(wd)
    if wd:
        want_dirs.add(wd.rstrip('/') or '/')

def norm_dir(p):
    if not p or not isinstance(p, str):
        return ''
    p = p.strip()
    if p.startswith('file://'):
        p = urllib.parse.unquote(p[7:])
    return p.rstrip('/') or '/'

def dir_ok(d):
    if not want_dirs:
        return True
    return norm_dir(d) in want_dirs

def match_query(kind, d, title, first, sid):
    if not tokens:
        return True
    hay = ' '.join((kind, d or '', title or '', first or '', sid or '')).lower()
    return all(tok in hay for tok in tokens)

def clean(s, n=200):
    if not isinstance(s, str):
        return ''
    s = ' '.join(s.split())
    return s[:n]

def parse_iso_ms(s):
    if not s:
        return 0
    s = str(s).strip()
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

results = []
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

uuid_re = re.compile(r'^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$')

# 1. Claude Code (~/.claude/projects/*/*.jsonl)
if want_kind in ('', 'claude'):
    base = os.path.expanduser('~/.claude/projects')
    if os.path.isdir(base):
        files = []
        try:
            for proj in os.scandir(base):
                if not proj.is_dir():
                    continue
                try:
                    for ent in os.scandir(proj.path):
                        if not ent.is_file() or not ent.name.endswith('.jsonl'):
                            continue
                        sid = ent.name[:-6]
                        if not uuid_re.match(sid):
                            continue
                        try:
                            st = ent.stat()
                            if st.st_size > 0:
                                files.append((st.st_mtime, ent.path, sid))
                        except OSError:
                            pass
                except OSError:
                    pass
        except OSError:
            pass
        files.sort(reverse=True)
        scan_limit = 300 if tokens else 120
        for mtime, path, sid in files[:scan_limit]:
            cwd = ''
            title = ''
            first = ''
            try:
                with open(path, 'rb') as f:
                    head = f.read(32768).decode('utf-8', 'ignore')
                for line in head.splitlines()[:80]:
                    if not line or line[0] != '{':
                        continue
                    try:
                        obj = json.loads(line)
                    except Exception:
                        continue
                    if not cwd and isinstance(obj.get('cwd'), str) and obj['cwd']:
                        cwd = norm_dir(obj['cwd'])
                    typ = obj.get('type')
                    if typ == 'custom-title' and isinstance(obj.get('customTitle'), str):
                        title = clean(obj['customTitle'], 120)
                    elif typ == 'summary' and isinstance(obj.get('summary'), str) and not title:
                        title = clean(obj['summary'], 120)
                    elif typ == 'user' and not first and not obj.get('isMeta'):
                        msg = obj.get('message') or {}
                        c = msg.get('content')
                        if isinstance(c, str):
                            t = clean(c, 200)
                            if t and not t.startswith('<'):
                                first = t
                        elif isinstance(c, list):
                            for part in c:
                                if isinstance(part, dict) and part.get('type') == 'text' and isinstance(part.get('text'), str):
                                    t = clean(part['text'], 200)
                                    if t and not t.startswith('<'):
                                        first = t
                                        break
                # Check tail for newer custom-title rename
                try:
                    sz = os.path.getsize(path)
                    if sz > 32768:
                        with open(path, 'rb') as f:
                            f.seek(max(0, sz - 16384))
                            tail = f.read(16384).decode('utf-8', 'ignore')
                        for line in tail.splitlines():
                            if '"custom-title"' in line:
                                try:
                                    obj = json.loads(line)
                                    if obj.get('type') == 'custom-title' and isinstance(obj.get('customTitle'), str):
                                        title = clean(obj['customTitle'], 120)
                                except Exception:
                                    pass
                except OSError:
                    pass
            except OSError:
                continue
            if not cwd or not dir_ok(cwd):
                continue
            if not (title or first):
                continue
            if not match_query('claude', cwd, title, first, sid):
                continue
            results.append({'id': sid, 'kind': 'claude', 'dir': cwd, 'ms': int(mtime * 1000), 'title': title, 'first': first})

# 2. Codex (~/.codex/state_5.sqlite)
if want_kind in ('', 'codex'):
    db = os.path.expanduser(os.environ.get('CODEX_HOME') or '~/.codex')
    db_path = os.path.join(db, 'state_5.sqlite')
    if check_sqlite_db('codex', db_path):
        con = None
        try:
            con = sqlite3.connect('file:' + urllib.parse.quote(db_path) + '?mode=ro', uri=True, timeout=2)
            rows = con.execute(
                """SELECT id, cwd, title, first_user_message, updated_at
                   FROM threads
                   WHERE COALESCE(archived, 0) = 0
                   ORDER BY updated_at DESC, id ASC LIMIT 400"""
            )
            for sid, cwd, title, first, upd in rows:
                d = norm_dir(cwd)
                if not sid or not d or not dir_ok(d):
                    continue
                t = clean(title, 120)
                f = clean(first, 200)
                if not match_query('codex', d, t, f, sid):
                    continue
                ms = int(upd * 1000) if isinstance(upd, (int, float)) and upd < 1e12 else int(upd or 0)
                results.append({'id': sid, 'kind': 'codex', 'dir': d, 'ms': ms, 'title': t, 'first': f})
        except sqlite3.Error:
            add_warning('codex', 'db_error')
        finally:
            if con is not None:
                try:
                    con.close()
                except Exception:
                    pass

# 3. Antigravity CLI (~/.gemini/antigravity-cli/conversation_summaries.db)
if want_kind in ('', 'agy'):
    db_path = os.path.expanduser('~/.gemini/antigravity-cli/conversation_summaries.db')
    if check_sqlite_db('agy', db_path):
        con = None
        try:
            con = sqlite3.connect('file:' + urllib.parse.quote(db_path) + '?mode=ro', uri=True, timeout=2)
            rows = con.execute(
                """SELECT conversation_id, title, preview, last_modified_time, workspace_uris
                   FROM conversation_summaries
                   WHERE COALESCE(parent_conversation_id, '') = ''
                     AND COALESCE(nesting_depth, 0) = 0
                     AND COALESCE(killed, 0) = 0
                     AND (COALESCE(app_data_dir, '') = '' OR app_data_dir = 'antigravity-cli')
                   ORDER BY last_modified_time DESC, conversation_id ASC LIMIT 400"""
            )
            for sid, title, preview, mod, uris_raw in rows:
                try:
                    uris = json.loads(uris_raw) if uris_raw else []
                except Exception:
                    uris = []
                dirs = [norm_dir(u) for u in uris if isinstance(u, str) and norm_dir(u)]
                if not dirs:
                    continue
                if want_dirs:
                    matched = next((u for u in dirs if u in want_dirs), None)
                    if not matched:
                        continue
                    d = matched
                else:
                    d = dirs[0]
                t = clean(title, 120)
                f = clean(preview, 200)
                if not match_query('agy', d, t, f, sid):
                    continue
                results.append({'id': sid, 'kind': 'agy', 'dir': d, 'ms': parse_iso_ms(mod), 'title': t, 'first': f})
        except sqlite3.Error:
            add_warning('agy', 'db_error')
        finally:
            if con is not None:
                try:
                    con.close()
                except Exception:
                    pass

# 4. Devin CLI (~/.local/share/devin/cli/sessions.db): its sessions, the
# first message of each from its prompt history.
if want_kind in ('', 'devin'):
    db_path = os.path.join(os.environ.get('XDG_DATA_HOME') or os.path.expanduser('~/.local/share'), 'devin', 'cli', 'sessions.db')
    if check_sqlite_db('devin', db_path):
        con = None
        try:
            con = sqlite3.connect('file:' + urllib.parse.quote(db_path) + '?mode=ro', uri=True, timeout=2)
            rows = con.execute(
                """SELECT id, working_directory, title, last_activity_at,
                          (SELECT content FROM prompt_history p WHERE p.session_id = s.id AND COALESCE(p.is_shell, 0) = 0 ORDER BY p.id LIMIT 1)
                   FROM sessions s
                   WHERE COALESCE(hidden, 0) = 0
                   ORDER BY last_activity_at DESC, id ASC LIMIT 300"""
            )
            for sid, cwd, title, act, first in rows:
                d = norm_dir(cwd)
                if not sid or not d or not dir_ok(d):
                    continue
                t = clean(title, 120)
                f = clean(first, 200)
                if not (t or f):
                    continue
                if not match_query('devin', d, t, f, sid):
                    continue
                ms = int(act * 1000) if isinstance(act, (int, float)) and act < 1e12 else int(act or 0)
                results.append({'id': sid, 'kind': 'devin', 'dir': d, 'ms': ms, 'title': t, 'first': f})
        except sqlite3.Error:
            add_warning('devin', 'db_error')
        finally:
            if con is not None:
                try:
                    con.close()
                except Exception:
                    pass

# 5. OpenCode (~/.local/share/opencode/opencode.db)
if want_kind in ('', 'opencode'):
    db_path = os.path.expanduser('~/.local/share/opencode/opencode.db')
    if check_sqlite_db('opencode', db_path):
        con = None
        try:
            con = sqlite3.connect('file:' + urllib.parse.quote(db_path) + '?mode=ro', uri=True, timeout=2)
            existing_tbls = {
                r[0] for r in con.execute(
                    "SELECT name FROM sqlite_master WHERE type IN ('table', 'view') AND name IN ('session_v2', 'session')"
                )
            }
            if not existing_tbls:
                add_warning('opencode', 'db_error')
            else:
                seen_oc = set()
                for tbl in ('session_v2', 'session'):
                    if tbl not in existing_tbls:
                        continue
                    try:
                        rows = con.execute(
                            'SELECT id, directory, title, time_updated FROM ' + tbl +
                            ' WHERE parent_id IS NULL AND time_archived IS NULL ORDER BY time_updated DESC, id ASC LIMIT 300'
                        )
                        for sid, cwd, title, upd in rows:
                            if not sid or sid in seen_oc:
                                continue
                            seen_oc.add(sid)
                            d = norm_dir(cwd)
                            if not d or not dir_ok(d):
                                continue
                            t = clean(title, 120)
                            if not match_query('opencode', d, t, '', sid):
                                continue
                            ms = int(upd * 1000) if isinstance(upd, (int, float)) and upd < 1e12 else int(upd or 0)
                            results.append({'id': sid, 'kind': 'opencode', 'dir': d, 'ms': ms, 'title': t, 'first': ''})
                    except sqlite3.Error:
                        add_warning('opencode', 'db_error')
        except sqlite3.Error:
            add_warning('opencode', 'db_error')
        finally:
            if con is not None:
                try:
                    con.close()
                except Exception:
                    pass

# 6. pi (~/.pi/agent/sessions, or PI_CODING_AGENT_SESSION_DIR / PI_CODING_AGENT_DIR / settings.json sessionDir)
if want_kind in ('', 'pi'):
    pi_file_re = re.compile(r'^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}-[0-9]{2}-[0-9]{2}(?:-[0-9]{1,9})?Z_([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})\.jsonl$')
    home_dir = os.path.expanduser('~').rstrip('/') or '/'
    my_uid = os.geteuid() if hasattr(os, 'geteuid') else None

    def pi_safe_under_home(p, want_dir):
        if not p or '\n' in p or '\x00' in p:
            return False
        if p == '~':
            p = home_dir
        elif p.startswith('~/'):
            p = home_dir + p[1:]
        if not os.path.isabs(p):
            return False
        p = os.path.normpath(p)
        if not (p.startswith(home_dir + '/') if home_dir != '/' else p.startswith('/')):
            return False
        rel = p[len(home_dir) + 1:] if home_dir != '/' else p[1:]
        cur = home_dir
        for seg in rel.split('/'):
            if not seg or seg in ('.', '..'):
                return False
            cur = os.path.join(cur, seg)
            try:
                if os.path.islink(cur):
                    return False
            except OSError:
                return False
        try:
            st = os.lstat(p)
        except OSError:
            return False
        if my_uid is not None and st.st_uid != my_uid:
            return False
        return os.path.isdir(p) if want_dir else os.path.isfile(p)

    def pi_resolve_root():
        senv = (os.environ.get('PI_CODING_AGENT_SESSION_DIR') or '').strip()
        if senv:
            p = os.path.normpath(os.path.expanduser(senv))
            return (p, True) if pi_safe_under_home(p, True) else (None, True)
        aenv = (os.environ.get('PI_CODING_AGENT_DIR') or '').strip()
        adir = os.path.normpath(os.path.expanduser(aenv)) if aenv else os.path.join(home_dir, '.pi', 'agent')
        sf = os.path.join(adir, 'settings.json')
        if pi_safe_under_home(sf, False):
            try:
                with open(sf, 'rb') as f:
                    cfg = json.loads(f.read(65536).decode('utf-8', 'ignore'))
                if isinstance(cfg, dict) and isinstance(cfg.get('sessionDir'), str) and cfg['sessionDir'].strip():
                    sd = os.path.normpath(os.path.expanduser(cfg['sessionDir'].strip()))
                    return (sd, True) if pi_safe_under_home(sd, True) else (None, True)
            except Exception:
                pass
        sdir = os.path.join(adir, 'sessions')
        return (sdir, False) if pi_safe_under_home(sdir, True) else (None, False)

    pi_root, pi_flat = pi_resolve_root()
    if pi_root:
        pi_files = []
        def collect_pi_dir(d):
            try:
                for ent in os.scandir(d):
                    if ent.is_symlink() or not ent.is_file(follow_symlinks=False):
                        continue
                    m = pi_file_re.match(ent.name)
                    if not m:
                        continue
                    try:
                        st = ent.stat(follow_symlinks=False)
                        if my_uid is not None and st.st_uid != my_uid:
                            continue
                        if st.st_size > 0:
                            pi_files.append((st.st_mtime, ent.path, m.group(1)))
                    except OSError:
                        pass
            except OSError:
                pass

        if pi_flat:
            collect_pi_dir(pi_root)
        else:
            try:
                for proj in os.scandir(pi_root):
                    if proj.is_symlink() or not proj.is_dir(follow_symlinks=False):
                        continue
                    collect_pi_dir(proj.path)
            except OSError:
                pass

        pi_files.sort(reverse=True)
        scan_limit = 300 if tokens else 120
        for mtime, path, sid in pi_files[:scan_limit]:
            cwd = ''
            title = ''
            first = ''
            try:
                with open(path, 'rb') as f:
                    head = f.read(131072).decode('utf-8', 'ignore')
                for line in head.splitlines()[:120]:
                    if not line or line[0] != '{':
                        continue
                    try:
                        obj = json.loads(line)
                    except Exception:
                        continue
                    typ = obj.get('type')
                    if typ == 'session' and not cwd and isinstance(obj.get('cwd'), str) and obj['cwd']:
                        cwd = norm_dir(obj['cwd'])
                    elif typ == 'session_info' and isinstance(obj.get('name'), str) and obj['name'].strip():
                        title = clean(obj['name'], 120)
                    elif typ == 'message' and not first:
                        msg = obj.get('message') or {}
                        if isinstance(msg, dict) and msg.get('role') == 'user':
                            c = msg.get('content')
                            if isinstance(c, str):
                                t = clean(c, 200)
                                if t:
                                    first = t
                            elif isinstance(c, list):
                                has_img = False
                                for part in c:
                                    if not isinstance(part, dict):
                                        continue
                                    if part.get('type') == 'text' and isinstance(part.get('text'), str):
                                        t = clean(part['text'], 200)
                                        if t:
                                            first = t
                                            break
                                    elif part.get('type') == 'image':
                                        has_img = True
                                if not first and has_img:
                                    first = '[图片]'
                try:
                    sz = os.path.getsize(path)
                    if sz > 131072:
                        with open(path, 'rb') as f:
                            f.seek(max(0, sz - 16384))
                            tail = f.read(16384).decode('utf-8', 'ignore')
                        for line in tail.splitlines():
                            if '"session_info"' in line:
                                try:
                                    obj = json.loads(line)
                                    if obj.get('type') == 'session_info' and isinstance(obj.get('name'), str) and obj['name'].strip():
                                        title = clean(obj['name'], 120)
                                except Exception:
                                    pass
                except OSError:
                    pass
            except OSError:
                continue
            if not cwd or not dir_ok(cwd):
                continue
            if not (title or first):
                continue
            if not match_query('pi', cwd, title, first, sid):
                continue
            results.append({'id': sid, 'kind': 'pi', 'dir': cwd, 'ms': int(mtime * 1000), 'title': title, 'first': first})

results.sort(key=lambda r: (-r.get('ms', 0), r.get('kind', ''), r.get('id', '')))
sys.stdout.write(json.dumps({'sessions': results[:80], 'warnings': warnings}, ensure_ascii=False))
`

type rawAgentOldSession struct {
	ID, Kind, Dir, Title, First string
	MS                          int64
}

func filterAgentOldSessions(rows []rawAgentOldSession) []agentOldSession {
	res := make([]agentOldSession, 0, len(rows))
	for _, r := range rows {
		if !isSearchAgentKind(r.Kind) {
			continue
		}
		if r.Kind == "opencode" {
			if !ocSessionID.MatchString(r.ID) {
				continue
			}
		} else if r.Kind == "devin" {
			if !devinSessionID.MatchString(r.ID) {
				continue
			}
		} else if !sessionUUID.MatchString(r.ID) {
			continue
		}
		d, ok := agentDir(r.Dir)
		if !ok {
			continue
		}
		res = append(res, agentOldSession{
			ID:       r.ID,
			Kind:     r.Kind,
			Dir:      d,
			Modified: r.MS,
			Title:    clipText(strings.TrimSpace(r.Title), 120),
			First:    clipText(strings.TrimSpace(r.First), 200),
		})
	}
	return res
}

func parseAgentSessionsResult(out []byte) ([]agentOldSession, string, []agentSessionWarning, error) {
	trimmed := strings.TrimSpace(string(out))
	if trimmed == "" {
		return nil, "", nil, errors.New("empty session search output")
	}
	if strings.HasPrefix(trimmed, "{") {
		var env struct {
			Error    string                `json:"error"`
			Sessions []rawAgentOldSession  `json:"sessions"`
			Warnings []agentSessionWarning `json:"warnings"`
		}
		if err := json.Unmarshal([]byte(trimmed), &env); err != nil {
			return nil, "", nil, err
		}
		if env.Error == "no_python3" {
			return nil, "no_python3", nil, nil
		}
		if env.Error != "" {
			return nil, env.Error, nil, errors.New(env.Error)
		}
		var warnings []agentSessionWarning
		for _, w := range env.Warnings {
			if !isSearchAgentKind(w.Kind) {
				continue
			}
			if w.Code != "db_error" && w.Code != "sqlite3_missing" {
				continue
			}
			warnings = append(warnings, w)
		}
		return filterAgentOldSessions(env.Sessions), "", warnings, nil
	}
	var rows []rawAgentOldSession
	if err := json.Unmarshal([]byte(trimmed), &rows); err != nil {
		return nil, "", nil, err
	}
	return filterAgentOldSessions(rows), "", nil, nil
}

func parseAgentSessions(out []byte) []agentOldSession {
	sessions, _, _, err := parseAgentSessionsResult(out)
	if err != nil || sessions == nil {
		return []agentOldSession{}
	}
	return sessions
}
