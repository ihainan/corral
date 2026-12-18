package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/term"
)

const (
	errCodeApprovalTerminalOnly = "approval_terminal_only"
	msgApprovalTerminalOnlyEn   = "This agent requires approving prompts in the terminal."
	msgApprovalTerminalOnlyZh   = "请在终端处理"
	exitApprovalTerminalOnly    = 28

	agyReadonlyTailBytes = 512 << 10
	dvPendingReadMax     = 256 << 10
)

type readonlyApprovalSummary struct {
	Complete bool   `json:"complete"`
	ToolName string `json:"tool_name,omitempty"`
	Command  string `json:"command,omitempty"`
	CWD      string `json:"cwd,omitempty"`
	Source   string `json:"source"`
}

func writeApprovalTerminalOnly(w http.ResponseWriter) {
	writeErrorExtra(w, http.StatusConflict, errCodeApprovalTerminalOnly, msgApprovalTerminalOnlyEn, map[string]any{
		"detail":     errCodeApprovalTerminalOnly,
		"message_zh": msgApprovalTerminalOnlyZh,
	})
}

func isDisabledApprovalGate(gate string) bool {
	return strings.HasPrefix(gate, "areply:") || strings.HasPrefix(gate, "dreply:")
}

func (s *Server) hasActiveOpenCodeBridgeRequest(sess *term.Session, pane string, ocService bool, ocSID string) bool {
	if s == nil || sess == nil || !ocService || ocSID == "" || ocSID == convoNoSession {
		return false
	}
	if !s.openCodePermissionAllowed(sess.OwnerID, sess.HostID) {
		return false
	}
	pctx := s.permSessionCtx(sess, pane)
	pctx.OCService = true
	pctx.OCSessionID = ocSID
	reqs, _ := s.permHooks.matchAllForConversation(pctx, proto.PermissionAgentOpenCode, "")
	return len(reqs) > 0
}

func (s *Server) shouldRefuseOpenCodeHerdrReply(sess *term.Session, pane, sid string) bool {
	if ro, _ := s.readonlyApprovalPolicy(sess, pane, "opencode", sid); ro {
		return true
	}
	if s == nil || sess == nil {
		return false
	}
	if st := s.convos.peek(convoStateKey(sess, pane)); st != nil {
		st.mu.Lock()
		stService := st.ocService
		stSID := strings.TrimSpace(st.sid)
		if stSID == "" && st.bind != nil {
			stSID = strings.TrimSpace(st.bind.Session)
		}
		st.mu.Unlock()
		if s.hasActiveOpenCodeBridgeRequest(sess, pane, stService, stSID) {
			return true
		}
	}
	return false
}

// readonlyApprovalPolicy determines whether approval cards for (sess, pane, agent)
// must be rendered as read-only A+ cards and refused for server-side key
// submission.
//
// Scope (screenmatch-no-id-agents-decision-v4 §2):
//   - Antigravity (agy): always A+.
//   - Devin (devin): always A+ in Phase A.
//   - OpenCode:
//   - with an active answerable Bridge structured request -> structured RPC (handled separately, never terminal key replay);
//   - 2.0-2.4 standalone (or lacking Bridge) -> A+;
//   - 2.5+ or 1.x standalone (verified schema "v25" or "v1") -> out of scope, unchanged;
//   - unverified version or evidence conflict -> A+.
//   - Claude Code / Codex: unchanged unless explicit conflict.
//   - Unknown / unverified agent: A+.
func (s *Server) readonlyApprovalPolicy(sess *term.Session, pane, agent, sid string) (readonly bool, reason string) {
	kind := canonicalAgentKind(agent)
	switch kind {
	case "agy":
		return true, "agy"
	case "devin":
		if sess != nil && pane != "" {
			if st := s.convos.peek(convoStateKey(sess, pane)); st != nil {
				st.mu.Lock()
				stReason := st.reason
				st.mu.Unlock()
				if stReason == convoNotTold {
					return true, "evidence_conflict"
				}
			}
		}
		return true, "devin"
	case "opencode":
		if s == nil || sess == nil {
			return true, "unverified_version"
		}
		st := s.convos.peek(convoStateKey(sess, pane))
		if st == nil {
			return true, "unverified_version"
		}
		st.mu.Lock()
		stAgent := st.agent
		stReason := st.reason
		stService := st.ocService
		stSID := strings.TrimSpace(st.sid)
		if stSID == "" && st.bind != nil {
			stSID = strings.TrimSpace(st.bind.Session)
		}
		var ocSchema string
		if oc, ok := st.parser.(*convo.OpenCode); ok && oc != nil {
			ocSchema = oc.Schema()
		}
		st.mu.Unlock()
		if stAgent != "" && stAgent != "opencode" {
			return true, "evidence_conflict"
		}
		if stReason != "" && stReason != convoNoLog {
			return true, "evidence_conflict"
		}
		if stService && s.hasActiveOpenCodeBridgeRequest(sess, pane, stService, stSID) {
			return false, ""
		}
		switch ocSchema {
		case "v20_24":
			return true, "opencode_standalone_v20_24"
		case "v25", "v1":
			return false, ""
		default:
			return true, "unverified_version"
		}
	case "claude", "codex":
		return false, ""
	default:
		if kind == "" {
			return false, ""
		}
		return true, "unverified_version"
	}
}

// agyReadonlyTailCommand reads the last tailBytes of an Antigravity CLI
// transcript_full.jsonl file (refusing symlinks on the file and parent dir).
func agyReadonlyTailCommand(logPath string, tailBytes int) string {
	if tailBytes <= 0 {
		tailBytes = agyReadonlyTailBytes
	}
	return "sh -c " + sshx.QuoteShell(`[ -f "$1" ] && [ ! -L "$1" ] && [ ! -L "${1%/*}" ] && tail -c `+strconv.Itoa(tailBytes)+` "$1" 2>/dev/null; exit 0`) + " corral " + sshx.QuoteShell(logPath)
}

func (s *Server) readAgyReadonlySummary(ctx context.Context, sess *term.Session, pane, logPath, cwd string) readonlyApprovalSummary {
	empty := readonlyApprovalSummary{Complete: false, Source: "none"}
	if s == nil || sess == nil {
		return empty
	}
	if st := s.convos.peek(convoStateKey(sess, pane)); st != nil {
		st.mu.Lock()
		if st.agent == "agy" {
			if logPath == "" {
				logPath = st.log
			}
			if cwd == "" && st.bind != nil {
				cwd = st.bind.cwd
			}
		}
		st.mu.Unlock()
	}
	if cwd == "" && sess.CurrentPersistence() == "herdr" && pane != "" {
		if hp, ok := s.herdrSocks.paneOf(sess.ID, pane); ok {
			cwd = hp.WorkCwd()
		}
	}
	logPath = strings.TrimSpace(logPath)
	if logPath == "" || sess.Client() == nil {
		return empty
	}
	tctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	res, err := sshx.Exec(tctx, sess.Client(), agyReadonlyTailCommand(logPath, agyReadonlyTailBytes), agyReadonlyTailBytes+64, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
	if err != nil || len(bytes.TrimSpace(res.Out)) == 0 {
		return empty
	}
	got := convo.ExtractAgyPendingApproval(res.Out)
	if !got.Complete {
		return empty
	}
	if got.CWD == "" {
		got.CWD = strings.TrimSpace(cwd)
	}
	return readonlyApprovalSummary{
		Complete: true,
		ToolName: got.ToolName,
		Command:  got.Command,
		CWD:      got.CWD,
		Source:   "agy_log",
	}
}

// dvPendingToolQueryScript opens Devin CLI's sessions.db strictly read-only
// (mode=ro) and inspects ONLY the latest assistant message's pending tool_calls
// on sessions.main_chain_id. Returns {"complete":true,...} ONLY when exactly
// one unfinished tool_call exists and carries a non-empty command/target.
const dvPendingToolQueryScript = `import sys
try:
    import sqlite3
except ImportError:
    sys.stdout.write('{"complete":false}\n'); sys.exit(0)
import json, os
from urllib.parse import quote
db, sid = sys.argv[1], sys.argv[2]
if not db:
    base = os.environ.get('XDG_DATA_HOME') or os.path.expanduser('~/.local/share')
    db = os.path.join(base, 'devin', 'cli', 'sessions.db')
def out(o):
    sys.stdout.write(json.dumps(o, ensure_ascii=False, separators=(',', ':')) + '\n')
def num(x):
    return x if isinstance(x, int) and not isinstance(x, bool) else None
if not os.path.isfile(db) or os.path.islink(db):
    out({'complete': False}); sys.exit(0)
TOOL_MAP = {
    'exec': 'Bash',
    'read': 'Read',
    'edit': 'Edit',
    'write': 'Write',
    'grep': 'Grep',
    'find_file_by_name': 'Glob',
    'web_search': 'WebSearch',
    'todo_write': 'TodoWrite',
    'get_output': 'BashOutput',
    'kill_shell': 'KillShell',
}
try:
    c = sqlite3.connect('file:' + quote(db) + '?mode=ro', uri=True, timeout=5, isolation_level=None)
    c.execute('PRAGMA busy_timeout = 5000')
    c.execute('begin')
    cols = [r[1] for r in c.execute('PRAGMA table_info(sessions)').fetchall()]
    want_cols = ['main_chain_id']
    cwd_cols = [col for col in ('working_directory', 'cwd', 'workspace_path', 'directory') if col in cols]
    has_meta = 'metadata' in cols
    sel = want_cols + cwd_cols + (['metadata'] if has_meta else [])
    r = c.execute('select ' + ','.join(sel) + ' from sessions where id = ?', (sid,)).fetchone()
    if not r:
        out({'complete': False}); sys.exit(0)
    tip = num(r[0])
    if tip is None:
        out({'complete': False}); sys.exit(0)
    sess_cwd = ''
    idx = 1
    for _ in cwd_cols:
        if not sess_cwd and isinstance(r[idx], str) and r[idx].strip():
            sess_cwd = r[idx].strip()
        idx += 1
    if not sess_cwd and has_meta and isinstance(r[idx], str) and r[idx]:
        try:
            smd = json.loads(r[idx])
            if isinstance(smd, dict):
                for k in ('working_directory', 'cwd', 'workspace_path', 'directory'):
                    v = smd.get(k)
                    if isinstance(v, str) and v.strip():
                        sess_cwd = v.strip()
                        break
        except ValueError:
            pass
    nodes = {}
    for n, p in c.execute('select node_id, parent_node_id from message_nodes where session_id = ?', (sid,)):
        nodes[n] = num(p)
    done_ids = set()
    seen = set()
    n = tip
    asst_msg = None
    while n is not None and len(seen) < 256:
        if n not in nodes or n in seen:
            out({'complete': False}); sys.exit(0)
        seen.add(n)
        row = c.execute('select length(chat_message), chat_message from message_nodes where session_id = ? and node_id = ?', (sid, n)).fetchone()
        if not row or not isinstance(row[1], str) or (isinstance(row[0], int) and row[0] > (2 << 20)):
            out({'complete': False}); sys.exit(0)
        try:
            m = json.loads(row[1])
        except ValueError:
            out({'complete': False}); sys.exit(0)
        if not isinstance(m, dict):
            out({'complete': False}); sys.exit(0)
        role = m.get('role')
        if role == 'tool':
            cid = m.get('tool_call_id')
            if isinstance(cid, str) and cid:
                done_ids.add(cid)
            n = nodes[n]
            continue
        if role == 'assistant':
            asst_msg = m
            break
        out({'complete': False}); sys.exit(0)
    if not asst_msg:
        out({'complete': False}); sys.exit(0)
    tcs = asst_msg.get('tool_calls')
    if not isinstance(tcs, list) or not tcs:
        out({'complete': False}); sys.exit(0)
    pending = []
    for tc in tcs:
        if not isinstance(tc, dict):
            continue
        cid = tc.get('id')
        if isinstance(cid, str) and cid and cid in done_ids:
            continue
        pending.append(tc)
    if len(pending) != 1:
        out({'complete': False}); sys.exit(0)
    tc = pending[0]
    raw_name = tc.get('name') if isinstance(tc.get('name'), str) else ''
    name = TOOL_MAP.get(raw_name, raw_name).strip()
    args = tc.get('arguments')
    if isinstance(args, str):
        try:
            args = json.loads(args)
        except ValueError:
            args = None
    if not name or not isinstance(args, dict):
        out({'complete': False}); sys.exit(0)
    def pick(*keys):
        for k in keys:
            v = args.get(k)
            if isinstance(v, str) and v.strip():
                return v
        return ''
    cwd = pick('workdir', 'cwd', 'working_directory', 'directory').strip() or sess_cwd
    if name == 'Bash':
        cmd = pick('command')
    elif name in ('Read', 'Write', 'Edit'):
        cmd = pick('path', 'file_path', 'target_file')
    elif name == 'Grep':
        cmd = pick('pattern', 'query')
    elif name == 'Glob':
        cmd = pick('pattern')
    else:
        cmd = pick('command', 'path', 'file_path', 'query', 'pattern', 'url')
    if not cmd.strip():
        out({'complete': False}); sys.exit(0)
    out({'complete': True, 'tool_name': name[:128], 'command': cmd[:65536], 'cwd': cwd[:4096]})
except sqlite3.Error:
    out({'complete': False})
`

func dvPendingToolCommand(db, sid string) string {
	sh := `command -v python3 >/dev/null 2>&1 || { printf '{"complete":false}\n'; exit 0; }
exec python3 -I -c ` + sshx.QuoteShell(dvPendingToolQueryScript) + ` "$@"`
	return "sh -c " + sshx.QuoteShell(sh) + " corral " + sshx.QuoteShell(db) + " " + sshx.QuoteShell(sid)
}

func (s *Server) readDevinReadonlySummary(ctx context.Context, sess *term.Session, pane, dbPath, sid, cwd string) readonlyApprovalSummary {
	empty := readonlyApprovalSummary{Complete: false, Source: "none"}
	if s == nil || sess == nil {
		return empty
	}
	if st := s.convos.peek(convoStateKey(sess, pane)); st != nil {
		st.mu.Lock()
		if st.agent == "devin" {
			if st.reason == convoNotTold {
				st.mu.Unlock()
				return empty
			}
			if dbPath == "" {
				dbPath = st.log
			}
			if sid == "" {
				sid = st.sid
			}
			if cwd == "" && st.bind != nil {
				cwd = st.bind.cwd
			}
		}
		st.mu.Unlock()
	}
	if sess.CurrentPersistence() == "herdr" && pane != "" {
		if hp, ok := s.herdrSocks.paneOf(sess.ID, pane); ok {
			if cwd == "" {
				cwd = hp.WorkCwd()
			}
			if herdrSID := strings.TrimSpace(agentSession(hp)); devinSessionID.MatchString(herdrSID) {
				if sid != "" && sid != convoNoSession && sid != herdrSID {
					// Evidence conflict between located session lock and herdr metadata.
					return empty
				}
				if sid == "" || sid == convoNoSession {
					sid = herdrSID
				}
			}
		}
	}
	if !devinSessionID.MatchString(sid) || sess.Client() == nil {
		return empty
	}
	qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	res, err := sshx.Exec(qctx, sess.Client(), dvPendingToolCommand(dbPath, sid), dvPendingReadMax, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
	if err != nil || len(bytes.TrimSpace(res.Out)) == 0 {
		return empty
	}
	var parsed struct {
		Complete bool   `json:"complete"`
		ToolName string `json:"tool_name"`
		Command  string `json:"command"`
		CWD      string `json:"cwd"`
	}
	if json.Unmarshal(bytes.TrimSpace(res.Out), &parsed) != nil || !parsed.Complete || strings.TrimSpace(parsed.ToolName) == "" || strings.TrimSpace(parsed.Command) == "" {
		return empty
	}
	resCWD := strings.TrimSpace(parsed.CWD)
	if resCWD == "" {
		resCWD = strings.TrimSpace(cwd)
	}
	return readonlyApprovalSummary{
		Complete: true,
		ToolName: parsed.ToolName,
		Command:  parsed.Command,
		CWD:      resCWD,
		Source:   "devin_db",
	}
}

func (s *Server) attachReadonlyApprovalFields(ctx context.Context, sess *term.Session, pane, agent, logPath, sid, cwd string, resp map[string]any) bool {
	readonly, reason := s.readonlyApprovalPolicy(sess, pane, agent, sid)
	if !readonly {
		return false
	}
	var summary readonlyApprovalSummary
	switch reason {
	case "agy":
		summary = s.readAgyReadonlySummary(ctx, sess, pane, logPath, cwd)
	case "devin":
		summary = s.readDevinReadonlySummary(ctx, sess, pane, logPath, sid, cwd)
	default:
		summary = readonlyApprovalSummary{Complete: false, Source: "none"}
	}
	resp["approval_readonly"] = true
	resp["approval_readonly_reason"] = reason
	resp["approval_summary"] = summary
	return true
}
