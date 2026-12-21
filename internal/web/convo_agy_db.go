package web

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/sftplite"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/term"
)

const (
	agyDBErrorsMax        = 512 << 10
	agyDBBusyEvery        = 15 * time.Second
	agyDBIdleEvery        = 15 * time.Second
	agyDBForceQueryEvery  = 45 * time.Second
	agyDBGrewStopMinEvery = 3 * time.Second
	agyDBStatTimeout      = 3 * time.Second
	agyDBQueryTimeout     = 5 * time.Second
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
