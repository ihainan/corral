package web

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sftplite"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/term"
)

const (
	agyDBErrorsMax         = 512 << 10
	agyDBTurnStepsMax      = 512 << 10
	agyWaitSubMax          = 64 << 10
	agyDBBusyEvery         = 15 * time.Second
	agyDBIdleEvery         = 15 * time.Second
	agyDBForceQueryEvery   = 45 * time.Second
	agyDBGrewStopMinEvery  = 3 * time.Second
	agyDBStatTimeout       = 3 * time.Second
	agyDBQueryTimeout      = 5 * time.Second
	agyWaitSubBusyEvery    = 3 * time.Second
	agyWaitSubIdleEvery    = 15 * time.Second
	agyWaitSubCacheCeiling = 15 * time.Second
)

const agyDBErrorsScript = `import os, sqlite3, sys, urllib.parse
db, lo = sys.argv[1], int(sys.argv[2])
if not os.path.exists(db):
    sys.exit(0)
if not os.path.isfile(db):
    sys.exit(2)
try:
    con = sqlite3.connect('file:' + urllib.parse.quote(db) + '?mode=ro', uri=True, timeout=2)
    try:
        rows = con.execute('SELECT idx, hex(step_payload) FROM steps WHERE step_type = 17 AND idx >= ? ORDER BY idx DESC LIMIT 64', (lo,)).fetchall()
    finally:
        con.close()
except FileNotFoundError:
    sys.exit(0)
except Exception:
    sys.exit(2)
for idx, hx in reversed(rows):
    if hx:
        print(f"{idx}\t{hx}")
`

// agyDBPathFromLog derives ~/.gemini/antigravity-cli/conversations/<sid>.db
// from st.log (~/.gemini/antigravity-cli/brain/<sid>/.system_generated/logs/transcript_full.jsonl).
func agyDBPathFromLog(logPath, sid string) string {
	sid = strings.ToLower(strings.TrimSpace(sid))
	if !convoUUID.MatchString(sid) || logPath == "" {
		return ""
	}
	needle := "/brain/" + sid + "/"
	i := strings.Index(strings.ToLower(logPath), needle)
	if i < 0 {
		return ""
	}
	return logPath[:i] + "/conversations/" + sid + ".db"
}

func agyDBErrorsCommand(dbPath string, minIdx int) string {
	if minIdx < 0 {
		minIdx = 0
	}
	return "python3 -c " + sshx.QuoteShell(agyDBErrorsScript) + " " + sshx.QuoteShell(dbPath) + " " + strconv.Itoa(minIdx)
}

const agyDBTurnStepsScript = `import os, sqlite3, sys, urllib.parse
db, lo = sys.argv[1], int(sys.argv[2])
if not os.path.exists(db):
    sys.exit(0)
if not os.path.isfile(db):
    sys.exit(2)
try:
    con = sqlite3.connect('file:' + urllib.parse.quote(db) + '?mode=ro', uri=True, timeout=1.5)
    try:
        rows = con.execute('SELECT idx, step_type, status, hex(step_payload) FROM steps WHERE idx >= ? AND step_type IN (15, 132) ORDER BY idx ASC LIMIT 128', (lo,)).fetchall()
    finally:
        con.close()
except FileNotFoundError:
    sys.exit(0)
except Exception:
    sys.exit(2)
for idx, stype, status, hx in rows:
    print(f"{idx}\t{stype}\t{status}\t{hx or ''}")
`

func agyDBTurnStepsCommand(dbPath string, plannerStepIdx int) string {
	if plannerStepIdx < 0 {
		plannerStepIdx = 0
	}
	return "python3 -I -c " + sshx.QuoteShell(agyDBTurnStepsScript) + " " + sshx.QuoteShell(dbPath) + " " + strconv.Itoa(plannerStepIdx)
}

func parseAgyDBTurnSteps(out []byte, plannerStepIdx int) *convo.AgyDBTurnSteps {
	var rows []convo.AgyRawDBStep
	for _, line := range bytes.Split(out, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		parts := bytes.SplitN(line, []byte("\t"), 4)
		if len(parts) < 4 {
			continue
		}
		idx, err1 := strconv.Atoi(string(parts[0]))
		stype, err2 := strconv.Atoi(string(parts[1]))
		status, err3 := strconv.Atoi(string(parts[2]))
		if err1 != nil || err2 != nil || err3 != nil || idx <= 0 {
			continue
		}
		var payload []byte
		if len(parts[3]) > 0 {
			dec, derr := hex.DecodeString(string(parts[3]))
			if derr != nil {
				continue
			}
			payload = dec
		}
		rows = append(rows, convo.AgyRawDBStep{
			Idx:      idx,
			StepType: stype,
			Status:   status,
			Payload:  payload,
		})
	}
	return convo.DecodeAgyDBTurnSteps(rows, plannerStepIdx)
}

var (
	agyDBTurnStepsHookMu sync.RWMutex
	agyDBTurnStepsHook   func(ctx context.Context, sess *term.Session, dbPath string, plannerStepIdx int) *convo.AgyDBTurnSteps
)

// readAgyDBTurnSteps reads step_type IN (15, 132) rows starting at
// plannerStepIdx from conversations/<sid>.db in read-only mode (?mode=ro,
// never immutable=1). Missing DB files exit 0 cleanly and return nil.
func (s *Server) readAgyDBTurnSteps(ctx context.Context, sess *term.Session, logPath, sid string, plannerStepIdx int) *convo.AgyDBTurnSteps {
	if plannerStepIdx <= 0 {
		return nil
	}
	dbPath := agyDBPathFromLog(logPath, sid)
	if dbPath == "" {
		return nil
	}
	agyDBTurnStepsHookMu.RLock()
	hook := agyDBTurnStepsHook
	agyDBTurnStepsHookMu.RUnlock()
	if hook != nil {
		return hook(ctx, sess, dbPath, plannerStepIdx)
	}
	if sess == nil || sess.Client() == nil {
		return nil
	}
	qctx, cancel := context.WithTimeout(ctx, agyDBQueryTimeout)
	defer cancel()
	res, err := sshx.Exec(qctx, sess.Client(), agyDBTurnStepsCommand(dbPath, plannerStepIdx), agyDBTurnStepsMax, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
	if err != nil || len(bytes.TrimSpace(res.Out)) == 0 {
		return nil
	}
	return parseAgyDBTurnSteps(res.Out, plannerStepIdx)
}

type convoWaitingSubagent struct {
	ID        string `json:"id"`
	AgentName string `json:"agent_name,omitempty"`
	Title     string `json:"title,omitempty"`
	Pane      string `json:"pane,omitempty"`
	SessionID string `json:"session_id,omitempty"`
}

// agySummariesDBPathFromLog derives <base>/conversation_summaries.db from
// st.log (<base>/brain/<sid>/.system_generated/logs/transcript_full.jsonl).
func agySummariesDBPathFromLog(logPath, sid string) string {
	sid = strings.ToLower(strings.TrimSpace(sid))
	if !convoUUID.MatchString(sid) || logPath == "" {
		return ""
	}
	needle := "/brain/" + sid + "/"
	i := strings.Index(strings.ToLower(logPath), needle)
	if i < 0 {
		return ""
	}
	return logPath[:i] + "/conversation_summaries.db"
}

const agyWaitingSubagentsScript = `import json, os, sqlite3, sys, urllib.parse
db, parent_sid = sys.argv[1], sys.argv[2].strip().lower()
if not parent_sid or not os.path.exists(db):
    sys.exit(0)
if not os.path.isfile(db):
    sys.exit(2)
try:
    con = sqlite3.connect('file:' + urllib.parse.quote(db) + '?mode=ro', uri=True, timeout=1.5)
    try:
        tables = {r[0] for r in con.execute("SELECT name FROM sqlite_master WHERE type='table'").fetchall()}
        if 'conversation_summaries' not in tables:
            sys.exit(0)
        cols = {r[1] for r in con.execute("PRAGMA table_info(conversation_summaries)").fetchall()}
        if 'has_waiting_steps' not in cols or 'conversation_id' not in cols:
            sys.exit(0)
        has_parent_col = 'parent_conversation_id' in cols
        has_spawner_col = 'spawner_conversation_id' in cols
        has_agent_name = 'agent_name' in cols
        has_title = 'title' in cols
        has_killed = 'killed' in cols
        has_lmt = 'last_modified_time' in cols
        has_parents_tbl = 'conversation_parents' in tables
        if has_parents_tbl:
            pcols = {r[1] for r in con.execute("PRAGMA table_info(conversation_parents)").fetchall()}
            if not ({'conversation_id', 'parent_conversation_id'} <= pcols):
                has_parents_tbl = False

        seen = {parent_sid}
        frontier = {parent_sid}
        descendants = set()
        for _ in range(3):
            if not frontier:
                break
            nxt = set()
            ph = ','.join('?' for _ in frontier)
            params = list(frontier)
            if has_parent_col or has_spawner_col:
                conds = []
                qparams = []
                if has_parent_col:
                    conds.append(f"lower(coalesce(parent_conversation_id, '')) IN ({ph})")
                    qparams.extend(params)
                if has_spawner_col:
                    conds.append(f"lower(coalesce(spawner_conversation_id, '')) IN ({ph})")
                    qparams.extend(params)
                for (cid,) in con.execute(f"SELECT lower(conversation_id) FROM conversation_summaries WHERE {' OR '.join(conds)}", qparams).fetchall():
                    if cid and cid not in seen:
                        nxt.add(cid)
            if has_parents_tbl:
                for (cid,) in con.execute(f"SELECT lower(conversation_id) FROM conversation_parents WHERE lower(coalesce(parent_conversation_id, '')) IN ({ph})", params).fetchall():
                    if cid and cid not in seen:
                        nxt.add(cid)
            descendants |= nxt
            seen |= nxt
            frontier = nxt

        if not descendants:
            sys.exit(0)
        ph = ','.join('?' for _ in descendants)
        sel_agent = "coalesce(agent_name, '')" if has_agent_name else "''"
        sel_title = "coalesce(title, '')" if has_title else "''"
        where_killed = "AND coalesce(killed, 0) = 0" if has_killed else ""
        order_col = "ORDER BY last_modified_time DESC" if has_lmt else ""
        sql = f"SELECT conversation_id, {sel_agent}, {sel_title} FROM conversation_summaries WHERE lower(conversation_id) IN ({ph}) AND has_waiting_steps = 1 {where_killed} {order_col} LIMIT 8"
        rows = con.execute(sql, list(descendants)).fetchall()
    finally:
        con.close()
except FileNotFoundError:
    sys.exit(0)
except Exception:
    sys.exit(2)
out = []
for cid, aname, title in rows:
    cid = (cid or '').strip().lower()
    if cid:
        out.append({'id': cid, 'agent_name': (aname or '').strip(), 'title': (title or '').strip()})
if out:
    print(json.dumps(out, ensure_ascii=False))
`

func agyWaitingSubagentsCommand(dbPath, parentSID string) string {
	return "python3 -I -c " + sshx.QuoteShell(agyWaitingSubagentsScript) + " " + sshx.QuoteShell(dbPath) + " " + sshx.QuoteShell(strings.ToLower(strings.TrimSpace(parentSID)))
}

func parseAgyWaitingSubagents(out []byte) []convoWaitingSubagent {
	trimmed := bytes.TrimSpace(out)
	if len(trimmed) == 0 {
		return nil
	}
	var raw []convoWaitingSubagent
	if json.Unmarshal(trimmed, &raw) != nil || len(raw) == 0 {
		return nil
	}
	outSubs := make([]convoWaitingSubagent, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, it := range raw {
		id := strings.ToLower(strings.TrimSpace(it.ID))
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		outSubs = append(outSubs, convoWaitingSubagent{
			ID:        id,
			AgentName: strings.TrimSpace(it.AgentName),
			Title:     strings.TrimSpace(it.Title),
		})
	}
	if len(outSubs) == 0 {
		return nil
	}
	return outSubs
}

func (s *Server) readAgyWaitingSubagents(ctx context.Context, sess *term.Session, dbPath, parentSID string) ([]convoWaitingSubagent, bool) {
	if sess == nil || sess.Client() == nil || dbPath == "" || !convoUUID.MatchString(strings.ToLower(strings.TrimSpace(parentSID))) {
		return nil, false
	}
	qctx, cancel := context.WithTimeout(ctx, agyDBQueryTimeout)
	defer cancel()
	out, err := sshx.Output(qctx, sess.Client(), agyWaitingSubagentsCommand(dbPath, parentSID), agyWaitSubMax)
	if err != nil {
		return nil, false
	}
	if len(bytes.TrimSpace(out)) == 0 {
		return nil, true
	}
	return parseAgyWaitingSubagents(out), true
}

func (s *Server) resolveAgyWaitingSubagentPanes(sess *term.Session, st *convoState, raw []convoWaitingSubagent) []convoWaitingSubagent {
	if len(raw) == 0 {
		return nil
	}
	out := make([]convoWaitingSubagent, len(raw))
	for i, it := range raw {
		out[i] = convoWaitingSubagent{
			ID:        it.ID,
			AgentName: it.AgentName,
			Title:     it.Title,
		}
	}
	if s == nil || sess == nil || sess.OwnerID <= 0 || sess.HostID <= 0 {
		return out
	}
	parentSessID := sess.ID
	parentPane := ""
	if st != nil {
		parentPane = st.pane
		if parentPane == "" && st.bind != nil {
			parentPane = st.bind.Pane
		}
	}
	hc := peerHostConfig(sess)
	running := s.runningInPeerScope(sess, sess.OwnerID, sess.HostID, hc)

	type paneRef struct {
		sessionID string
		pane      string
	}
	matchesBySID := map[string][]paneRef{}
	seenMatch := map[string]bool{}
	addMatch := func(sid, sessionID, pane string) {
		sid = strings.ToLower(normalizeRealSID(sid))
		if sid == "" || sessionID == "" {
			return
		}
		if sessionID == parentSessID && pane == parentPane {
			return
		}
		key := sid + "\x00" + sessionID + "\x00" + pane
		if seenMatch[key] {
			return
		}
		seenMatch[key] = true
		matchesBySID[sid] = append(matchesBySID[sid], paneRef{sessionID: sessionID, pane: pane})
	}

	now := s.peers.now()
	for _, rs := range running {
		if rs == nil {
			continue
		}
		if rs.CurrentPersistence() == "herdr" {
			snap, hasSnap := s.herdrSocks.snapshotOf(rs.ID)
			if hasSnap && snap != nil {
				idx := indexHerdrSnapshot(snap)
				for paneID, hp := range idx.panes {
					if hp.AgentStatus == herdr.StatusGone {
						continue
					}
					loc, hasLoc := s.herdrSocks.locatedProcOf(rs.ID, paneID)
					locAgent := ""
					if hasLoc {
						locAgent = canonicalAgentKind(loc.agent)
					}
					hpAgent := canonicalAgentKind(hp.Agent)
					if locAgent != "" && locAgent != "agy" {
						continue
					}
					if locAgent == "" && hpAgent != "agy" {
						continue
					}
					procSID := ""
					if hasLoc {
						procSID = normalizeRealSID(loc.sid)
					}
					if procSID == "" {
						procSID = normalizeRealSID(agentSession(hp))
					}
					addMatch(procSID, rs.ID, paneID)
				}
			} else {
				for _, paneID := range s.herdrSocks.locatedPanesOf(rs.ID) {
					loc, hasLoc := s.herdrSocks.locatedProcOf(rs.ID, paneID)
					if !hasLoc || canonicalAgentKind(loc.agent) != "agy" {
						continue
					}
					addMatch(loc.sid, rs.ID, paneID)
				}
			}
		}
	}

	s.peers.mu.Lock()
	for _, rs := range running {
		if rs == nil || rs.CurrentPersistence() == "herdr" {
			continue
		}
		cur := s.peers.bySess[rs.ID]
		if cur == nil || cur.ownerID != sess.OwnerID || cur.hostID != sess.HostID || cur.hostConfig != hc {
			continue
		}
		for paneKey, slot := range cur.panes {
			if slot == nil || !slot.has || slot.scanAt.IsZero() || now.Sub(slot.scanAt) > peerSlotMaxAge {
				continue
			}
			if normalizePeerProgram(slot.entry.program) != "agy" {
				continue
			}
			p := slot.entry.info.Pane
			if p == "" {
				p = paneKey
			}
			addMatch(slot.entry.agentSID, rs.ID, p)
		}
	}
	s.peers.mu.Unlock()

	for i := range out {
		hits := matchesBySID[strings.ToLower(strings.TrimSpace(out[i].ID))]
		if len(hits) == 1 {
			out[i].SessionID = hits[0].sessionID
			out[i].Pane = hits[0].pane
		}
	}
	return out
}

// agyWaitingSubagents queries conversation_summaries.db (throttled and gated by
// SFTP Stat + WAL metadata) for non-killed descendant subagents of st.sid with
// has_waiting_steps = 1, and resolves live Corral panes in memory.
func (s *Server) agyWaitingSubagents(ctx context.Context, sess *term.Session, st *convoState, hasActiveSubagents bool) []convoWaitingSubagent {
	if s == nil || sess == nil || st == nil || st.agent != "agy" || st.sub || st.sid == "" || st.log == "" {
		return nil
	}
	if !hasActiveSubagents && len(st.agyWaitingSubs) == 0 {
		return nil
	}
	sumDBPath := agySummariesDBPathFromLog(st.log, st.sid)
	if sumDBPath == "" {
		return nil
	}

	now := time.Now()
	isBusyOrWaiting := st.status == "busy" || strings.HasPrefix(st.status, "waiting:") || len(st.agyWaitingSubs) > 0
	if !isBusyOrWaiting {
		if ag, ok := st.parser.(*convo.Agy); ok && ag.Status() == "busy" {
			isBusyOrWaiting = true
		}
	}
	every := agyWaitSubIdleEvery
	if isBusyOrWaiting {
		every = agyWaitSubBusyEvery
	}
	if !st.agyWaitSubStatAt.IsZero() && now.Sub(st.agyWaitSubStatAt) < every {
		return s.resolveAgyWaitingSubagentPanes(sess, st, st.agyWaitingSubs)
	}

	meta, statOK, notExist := s.statAgyDB(ctx, sess, sumDBPath)
	if notExist {
		st.agyWaitSubStatAt = now
		st.agyWaitSubQueriedAt = now
		st.agyWaitSubChecked = false
		st.agyWaitingSubs = nil
		return nil
	}
	if statOK && st.agyWaitSubChecked &&
		!st.agyWaitSubQueriedAt.IsZero() &&
		now.Sub(st.agyWaitSubQueriedAt) < agyWaitSubCacheCeiling &&
		meta.size == st.agyWaitSubSize && meta.mtime.Equal(st.agyWaitSubMtime) &&
		meta.walExists == st.agyWaitSubWalExist &&
		meta.walSize == st.agyWaitSubWalSize && meta.walMtime.Equal(st.agyWaitSubWalMtime) {
		st.agyWaitSubStatAt = now
		return s.resolveAgyWaitingSubagentPanes(sess, st, st.agyWaitingSubs)
	}

	st.agyWaitSubStatAt = now
	subs, queryOK := s.readAgyWaitingSubagents(ctx, sess, sumDBPath, st.sid)
	if !queryOK {
		st.agyWaitSubChecked = false
		return s.resolveAgyWaitingSubagentPanes(sess, st, st.agyWaitingSubs)
	}
	st.agyWaitSubQueriedAt = now
	st.agyWaitingSubs = subs
	if statOK {
		st.agyWaitSubChecked = true
		st.agyWaitSubSize = meta.size
		st.agyWaitSubMtime = meta.mtime
		st.agyWaitSubWalExist = meta.walExists
		st.agyWaitSubWalSize = meta.walSize
		st.agyWaitSubWalMtime = meta.walMtime
	} else {
		st.agyWaitSubChecked = false
	}
	return s.resolveAgyWaitingSubagentPanes(sess, st, st.agyWaitingSubs)
}

func parseAgyDBErrors(out []byte) []convo.AgyErrorStep {
	var steps []convo.AgyErrorStep
	for _, line := range bytes.Split(out, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		tab := bytes.IndexByte(line, '\t')
		if tab <= 0 {
			continue
		}
		idx, err := strconv.Atoi(string(line[:tab]))
		if err != nil || idx <= 0 {
			continue
		}
		raw, err := hex.DecodeString(string(line[tab+1:]))
		if err != nil || len(raw) == 0 {
			continue
		}
		if step, ok := convo.DecodeAgyErrorStep(idx, raw); ok {
			steps = append(steps, step)
		}
	}
	return steps
}

type agyDBStatMeta struct {
	size      int64
	mtime     time.Time
	walExists bool
	walSize   int64
	walMtime  time.Time
}

// statAgyDB performs a lightweight Stat(dbPath) (and optional -wal sidecar)
// over the session's shared SFTP channel so unchanged SQLite files never spawn
// remote python3 processes or consume SessionAux SSH exec channels.
// Any WAL Stat error other than explicit os.ErrNotExist fails statOK so callers
// never treat permission/transport errors as "no WAL".
func (s *Server) statAgyDB(ctx context.Context, sess *term.Session, dbPath string) (meta agyDBStatMeta, ok bool, notExist bool) {
	if s == nil || s.files == nil || sess == nil || sess.Client() == nil || dbPath == "" {
		return agyDBStatMeta{}, false, false
	}
	err := s.withSFTPBackground(ctx, sess, agyDBStatTimeout, func(c *sftplite.Client) error {
		fi, serr := c.Stat(dbPath)
		if serr != nil {
			if errors.Is(serr, os.ErrNotExist) {
				notExist = true
				return nil
			}
			return serr
		}
		meta.size = fi.Size()
		meta.mtime = fi.ModTime()
		wfi, werr := c.Stat(dbPath + "-wal")
		if werr == nil {
			meta.walExists = true
			meta.walSize = wfi.Size()
			meta.walMtime = wfi.ModTime()
		} else if !errors.Is(werr, os.ErrNotExist) {
			return werr
		}
		ok = true
		return nil
	})
	if err != nil {
		return agyDBStatMeta{}, false, false
	}
	return meta, ok, notExist
}

// readAgyDBErrors queries step_type = 17 (ERROR_MESSAGE) rows with idx >= minIdx
// from agy's per-conversation SQLite database in read-only mode.
// It returns (steps, true) only when the query explicitly succeeded (exit 0);
// lock contention, operational errors, or SSH errors return (nil, false).
func (s *Server) readAgyDBErrors(ctx context.Context, sess *term.Session, dbPath string, minIdx int) ([]convo.AgyErrorStep, bool) {
	if sess == nil || sess.Client() == nil || dbPath == "" {
		return nil, false
	}
	qctx, cancel := context.WithTimeout(ctx, agyDBQueryTimeout)
	defer cancel()
	out, err := sshx.Output(qctx, sess.Client(), agyDBErrorsCommand(dbPath, minIdx), agyDBErrorsMax)
	if err != nil {
		return nil, false
	}
	if len(out) == 0 {
		return nil, true
	}
	return parseAgyDBErrors(out), true
}

// agyMergeDBErrors reads step_type = 17 (ERROR_MESSAGE) rows from agy's
// per-conversation SQLite database and merges them into st.parser. Antigravity
// CLI omits ERROR_MESSAGE steps from transcript_full.jsonl, so without this
// quota exhaustion, rate limits, auth/network/5xx errors, and safety refusals
// would be invisible in Chat Mode.
func (s *Server) agyMergeDBErrors(ctx context.Context, sess *term.Session, st *convoState, grew bool) {
	if st.agent != "agy" || st.sub || st.log == "" || st.sid == "" {
		return
	}
	ag, ok := st.parser.(*convo.Agy)
	if !ok {
		return
	}
	dbPath := agyDBPathFromLog(st.log, st.sid)
	if dbPath == "" {
		return
	}
	now := time.Now()
	minIdx := ag.MinStepIndex()
	isBusy := st.status == "busy" || ag.Status() == "busy"
	becameIdle := st.agyDBWasBusy && !isBusy
	grewStopped := st.agyDBWasGrew && !grew
	st.agyDBWasBusy = isBusy
	st.agyDBWasGrew = grew

	// Force a real SQLite query (bypassing second-resolution SFTP Stat dedup)
	// on first load, backward pagination, busy->idle turn completion, or once
	// the force-requery ceiling (45s since last successful query) has elapsed.
	forceRequery := st.agyDBQueriedAt.IsZero() ||
		minIdx < st.agyDBMinIdx ||
		becameIdle ||
		now.Sub(st.agyDBQueriedAt) >= agyDBForceQueryEvery

	// Streaming pause (grew -> !grew) checks promptly, guarded by a 3s minimum
	// interval since the last successful query so bursty streaming does not
	// repeatedly spawn python3.
	grewStopDue := grewStopped &&
		(st.agyDBQueriedAt.IsZero() || now.Sub(st.agyDBQueriedAt) >= agyDBGrewStopMinEvery)

	due := forceRequery || grewStopDue
	if !due {
		every := agyDBIdleEvery
		if isBusy {
			every = agyDBBusyEvery
		}
		if !st.agyDBStatAt.IsZero() && now.Sub(st.agyDBStatAt) < every {
			return
		}
	}

	meta, statOK, notExist := s.statAgyDB(ctx, sess, dbPath)
	if notExist {
		st.agyDBStatAt = now
		st.agyDBQueriedAt = now
		st.agyDBMinIdx = minIdx
		st.agyDBChecked = false
		return
	}
	if !forceRequery && statOK && st.agyDBChecked &&
		meta.size == st.agyDBSize && meta.mtime.Equal(st.agyDBMtime) &&
		meta.walExists == st.agyDBWalExist &&
		meta.walSize == st.agyDBWalSize && meta.walMtime.Equal(st.agyDBWalMtime) &&
		minIdx >= st.agyDBMinIdx {
		st.agyDBStatAt = now
		return
	}

	st.agyDBStatAt = now
	errs, queryOK := s.readAgyDBErrors(ctx, sess, dbPath, minIdx)
	if !queryOK {
		// Leave agyDBQueriedAt / cached stat metadata / agyDBMinIdx untouched
		// and invalidate agyDBChecked so lock contention or transient errors
		// never poison the stat cache.
		st.agyDBChecked = false
		return
	}
	st.agyDBQueriedAt = now
	st.agyDBMinIdx = minIdx
	if statOK {
		st.agyDBChecked = true
		st.agyDBSize = meta.size
		st.agyDBMtime = meta.mtime
		st.agyDBWalExist = meta.walExists
		st.agyDBWalSize = meta.walSize
		st.agyDBWalMtime = meta.walMtime
	} else {
		st.agyDBChecked = false
	}
	if len(errs) == 0 {
		return
	}
	added, spliced := ag.MergeDBErrors(errs)
	if spliced {
		st.gen = convoGens.Add(1)
	}
	if added && ag.Status() == "idle" && st.status == "busy" {
		st.status = "idle"
		st.agyDBWasBusy = false
	}
}

// agyRunningOnHost reconciles agy's log-tracked background tasks against the
// host process scan (cmdProber), mirroring codexRunningOnHost so tasks that
// exited or were killed without a SYSTEM_MESSAGE do not linger forever.
func (s *Server) agyRunningOnHost(sess *term.Session, st *convoState) {
	if st.agent != "agy" || st.sub || st.bind == nil || !convoUUID.MatchString(st.bind.Session) {
		return
	}
	ag, ok := st.parser.(*convo.Agy)
	if !ok {
		return
	}
	var p *cmdProber
	switch sess.CurrentPersistence() {
	case "herdr":
		p = s.herdrSocks.cmdsOf(sess.ID)
	case "tmux":
		p = s.tmuxCmdsOf(sess)
	}
	if p == nil {
		return
	}
	sid := strings.ToLower(st.bind.Session)
	var cmdIDs []string
	var allIDs []string
	hasAgent := false
	for _, r := range ag.Running() {
		if r.Kind == "cmd" {
			cmdIDs = append(cmdIDs, r.ID)
			allIDs = append(allIDs, "cmd:"+r.ID)
		} else if r.Kind == "agent" {
			hasAgent = true
			allIDs = append(allIDs, "agent:"+r.ID)
		}
	}
	p.readAt(sid, len(allIDs) > 0 && ag.Status() == "idle", strings.Join(allIDs, " "))
	if hasAgent {
		if endedSubs := p.endedSubagents(sid); len(endedSubs) > 0 {
			for subID, endedUnix := range endedSubs {
				ag.ReconcileSubagentEnded(subID, endedUnix)
			}
		}
	}
	n := len(cmdIDs)
	live, ok, treeBudgetCut := p.readSeenDetail(sid)
	if !ok || n == 0 {
		return
	}
	all := ag.Running()
	ag.EndedOnHost(func(r convo.Running) bool { return agyRunGoneWithBudget(r, live, n, all, treeBudgetCut) })
}

var agyTaskHandleRe = regexp.MustCompile(`(?:^|/)(task-\d+)(?:\.log)?$`)

func agyTaskHandle(id, outPath string) string {
	for _, raw := range []string{outPath, id} {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if strings.Contains(raw, "/.system_generated/tasks/") {
			base := path.Base(raw)
			if m := agyTaskHandleRe.FindStringSubmatch(base); m != nil {
				return strings.ToLower(m[1])
			}
		}
		if m := agyTaskHandleRe.FindStringSubmatch(raw); m != nil {
			return strings.ToLower(m[1])
		}
	}
	return ""
}

func agyHostCmdMatchText(l bgCmd) (text string, truncated bool) {
	if l.matchCut {
		return "", true
	}
	if strings.TrimSpace(l.matchCmd) != "" {
		return l.matchCmd, false
	}
	t := strings.TrimSpace(l.Title)
	if t == "" {
		return "", true
	}
	// Never match on an 80-rune truncated display title when full matchCmd is absent.
	if utf8.RuneCountInString(t) >= 80 || strings.HasSuffix(t, "…") {
		return "", true
	}
	return t, false
}

func agyRunGone(r convo.Running, live []bgCmd, n int, all []convo.Running) bool {
	return agyRunGoneWithBudget(r, live, n, all, false)
}

func agyRunGoneWithBudget(r convo.Running, live []bgCmd, n int, all []convo.Running, treeBudgetCut bool) bool {
	if r.Kind != "cmd" {
		return false
	}
	if treeBudgetCut {
		return false
	}
	for _, l := range live {
		if l.TreeCut {
			return false
		}
	}
	if len(live) == 0 {
		return true
	}
	if n <= len(live) {
		return false
	}
	matchCmd := func(o convo.Running, l bgCmd) (matched bool, ambiguous bool) {
		if o.Out != "" && l.Out != "" && strings.TrimSpace(o.Out) == strings.TrimSpace(l.Out) {
			return true, false
		}
		oTask := agyTaskHandle(o.ID, o.Out)
		lTask := agyTaskHandle("", l.Out)
		if lTask != "" && oTask != "" {
			return oTask == lTask, false
		}
		if lTask != "" {
			// Host process holds an explicit task-N log handle, but o has none:
			// fall back to unambiguous full command matching only.
		}
		lText, lCut := agyHostCmdMatchText(l)
		if lCut || o.CmdCut {
			return false, true
		}
		return codexSameCmd(o.Cmd, lText) || codexSameCmd(o.What, lText), false
	}
	for _, l := range live {
		found := false
		sawAmbiguous := false
		exactTaskHit := false
		lTask := agyTaskHandle("", l.Out)
		for _, o := range all {
			if o.Kind != "cmd" {
				continue
			}
			m, amb := matchCmd(o, l)
			if m {
				found = true
				if lTask != "" && agyTaskHandle(o.ID, o.Out) == lTask {
					exactTaskHit = true
				}
			} else if amb {
				sawAmbiguous = true
			}
		}
		if !found || (sawAmbiguous && !exactTaskHit) {
			return false
		}
		rMatch, rAmb := matchCmd(r, l)
		if rMatch || (rAmb && !exactTaskHit) {
			return false
		}
	}
	return true
}
