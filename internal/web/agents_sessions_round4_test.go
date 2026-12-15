package web

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// runPyWithSQLiteMeter executes one of the read-only Python history scripts while
// wrapping sqlite3.connect to count the ACTUAL bytes of every str/bytes column
// returned by SQLite (not the script's self-reported bytes_read).
func runPyWithSQLiteMeter(t *testing.T, home string, script string, params any, extraEnv ...string) ([]byte, int64) {
	t.Helper()
	b, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	meterFile := filepath.Join(t.TempDir(), "sqlite_actual_bytes.txt")
	preamble := `import os as _m_os, sqlite3 as _m_sqlite3
_m_total = [0]
_m_path = _m_os.environ['CORRAL_TEST_SQLITE_BYTES_FILE']
def _m_account_row(row):
    if row is None:
        return row
    for v in row:
        if isinstance(v, str):
            _m_total[0] += len(v.encode('utf-8', 'ignore'))
        elif isinstance(v, (bytes, bytearray, memoryview)):
            _m_total[0] += len(v)
    return row
class _MeterCursor(_m_sqlite3.Cursor):
    def fetchone(self):
        return _m_account_row(super().fetchone())
    def fetchmany(self, size=None):
        rows = super().fetchmany() if size is None else super().fetchmany(size)
        for r in rows:
            _m_account_row(r)
        return rows
    def fetchall(self):
        rows = super().fetchall()
        for r in rows:
            _m_account_row(r)
        return rows
    def __iter__(self):
        return self
    def __next__(self):
        return _m_account_row(super().__next__())
class _MeterConn(_m_sqlite3.Connection):
    def cursor(self, factory=_MeterCursor):
        return super().cursor(factory)
    def execute(self, *args, **kw):
        c = self.cursor()
        return c.execute(*args, **kw)
_orig_connect = _m_sqlite3.connect
def _meter_connect(*args, **kw):
    kw['factory'] = _MeterConn
    return _orig_connect(*args, **kw)
_m_sqlite3.connect = _meter_connect
def _m_flush():
    try:
        with open(_m_path, 'w') as _mf:
            _mf.write(str(_m_total[0]))
    except Exception:
        pass
import atexit as _m_atexit
_m_atexit.register(_m_flush)
_orig_exit = _m_os._exit
def _meter_exit(code):
    _m_flush()
    _orig_exit(code)
_m_os._exit = _meter_exit
`
	cmd := exec.Command("python3", "-I", "-c", preamble+"\n"+script, string(b))
	env := []string{
		"HOME=" + home,
		"XDG_DATA_HOME=" + filepath.Join(home, ".local", "share"),
		"PATH=" + os.Getenv("PATH"),
		"CORRAL_TEST_SQLITE_BYTES_FILE=" + meterFile,
	}
	env = append(env, extraEnv...)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("metered python script failed: %v\n%s", err, out)
	}
	rawMeter, err := os.ReadFile(meterFile)
	if err != nil {
		t.Fatalf("read sqlite meter file: %v", err)
	}
	actualBytes, err := strconv.ParseInt(strings.TrimSpace(string(rawMeter)), 10, 64)
	if err != nil {
		t.Fatalf("parse sqlite meter %q: %v", string(rawMeter), err)
	}
	return out, actualBytes
}

// Round 4 #1: Duplicate Codex session ID across custom CODEX_HOME and default ~/.codex.
// Site-wide rule: newest mtime wins (tie-break: directory priority).
// Applies consistently to list, body search, preview, AND forkFindCommand+pickForkSourcePath.
func TestRound4CodexDuplicateIDNewestMtimeRule(t *testing.T) {
	home := t.TempDir()
	proj := filepath.Join(home, "proj-codex-dup")
	_ = os.MkdirAll(proj, 0o755)
	customHome := filepath.Join(home, "custom-codex")
	defaultHome := filepath.Join(home, ".codex")
	sid := "81000000-8888-4888-8888-000000000001"

	oldDay := filepath.Join(customHome, "sessions", "2026", "12", "15")
	newDay := filepath.Join(defaultHome, "sessions", "2026", "12", "15")
	_ = os.MkdirAll(oldDay, 0o755)
	_ = os.MkdirAll(newDay, 0o755)

	oldLog := filepath.Join(oldDay, "rollout-2026-12-15T10-00-00-"+sid+".jsonl")
	newLog := filepath.Join(newDay, "rollout-2026-12-15T10-00-00-"+sid+".jsonl")

	oldBody := fmt.Sprintf(`{"type":"session_meta","payload":{"id":%s,"cwd":%s}}`+"\n"+
		`{"type":"event_msg","payload":{"type":"user_message","message":"STALE_CUSTOM_COPY_ONLY"}}`+"\n",
		jsonQuote(sid), jsonQuote(proj))
	newBody := fmt.Sprintf(`{"type":"session_meta","payload":{"id":%s,"cwd":%s}}`+"\n"+
		`{"type":"event_msg","payload":{"type":"user_message","message":"FRESH_DEFAULT_COPY_NEEDLE"}}`+"\n",
		jsonQuote(sid), jsonQuote(proj))
	_ = os.WriteFile(oldLog, []byte(oldBody), 0o600)
	_ = os.WriteFile(newLog, []byte(newBody), 0o600)

	tOld := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	tNew := time.Now().Add(-5 * time.Minute).Truncate(time.Second)
	_ = os.Chtimes(oldLog, tOld, tOld)
	_ = os.Chtimes(newLog, tNew, tNew)

	// Custom DB does NOT contain sid (Review3 #1 trigger); default DB DOES contain sid.
	dbCustom, err := sql.Open("sqlite", filepath.Join(customHome, "state_5.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = dbCustom.Exec(`CREATE TABLE threads (id TEXT PRIMARY KEY, cwd TEXT, name TEXT, title TEXT, first_user_message TEXT, preview TEXT, source TEXT, thread_source TEXT, archived INTEGER, updated_at INTEGER, updated_at_ms INTEGER, rollout_path TEXT);`)
	dbCustom.Close()

	dbDefault, err := sql.Open("sqlite", filepath.Join(defaultHome, "state_5.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = dbDefault.Exec(`CREATE TABLE threads (id TEXT PRIMARY KEY, cwd TEXT, name TEXT, title TEXT, first_user_message TEXT, preview TEXT, source TEXT, thread_source TEXT, archived INTEGER, updated_at INTEGER, updated_at_ms INTEGER, rollout_path TEXT);`)
	_, _ = dbDefault.Exec(`INSERT INTO threads VALUES (?, ?, '', 'Fresh Default Title', 'FRESH_DEFAULT_COPY_NEEDLE', '', 'cli', 'user', 0, ?, ?, ?)`,
		sid, proj, tNew.Unix(), tNew.UnixMilli(), newLog)
	dbDefault.Close()

	// 1. forkFindCommand + pickForkSourcePath must pick newer defaultHome log (NOT older customHome log).
	cFork := exec.Command("sh", "-c", forkFindCommand("codex", sid))
	cFork.Env = []string{"HOME=" + home, "CODEX_HOME=" + customHome, "PATH=" + os.Getenv("PATH")}
	outFork, err := cFork.Output()
	if err != nil {
		t.Fatalf("forkFindCommand codex failed: %v", err)
	}
	picked := pickForkSourcePath(outFork)
	realNew, _ := filepath.EvalSymlinks(newLog)
	if picked != realNew {
		t.Fatalf("#1 failed: forkFindCommand picked %q, want newer default log %q (raw=%q)", picked, realNew, string(outFork))
	}

	// 2. Preview must read the newer defaultHome log, not the stale customHome log.
	prevCmd := exec.Command("sh", "-c", agentSessionsPreviewCommand(agentSessionsPreviewParams{
		Kind: "codex", ID: sid, Dir: proj,
	}))
	prevCmd.Env = []string{"HOME=" + home, "CODEX_HOME=" + customHome, "PATH=" + os.Getenv("PATH")}
	prevOut, err := prevCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("preview failed: %v\n%s", err, prevOut)
	}
	var prev agentPreviewResponse
	if err := json.Unmarshal(bytes.TrimSpace(prevOut), &prev); err != nil {
		t.Fatalf("preview json: %v\n%s", err, prevOut)
	}
	if !prev.Found || !strings.Contains(fmt.Sprintf("%+v", prev.Tail), "FRESH_DEFAULT_COPY_NEEDLE") {
		t.Fatalf("#1 failed: preview did not read newer default log: %+v", prev)
	}

	// 3. Body search must find FRESH_DEFAULT_COPY_NEEDLE.
	bodyCmd := exec.Command("sh", "-c", agentSessionsBodyCommand(agentSessionsBodyParams{
		Query: "FRESH_DEFAULT_COPY_NEEDLE", Kinds: []string{"codex"}, MaxHits: 40, MaxBytes: 4 << 20, SoftSec: 10,
	}))
	bodyCmd.Env = []string{"HOME=" + home, "CODEX_HOME=" + customHome, "PATH=" + os.Getenv("PATH")}
	bodyOut, err := bodyCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("body search failed: %v\n%s", err, bodyOut)
	}
	bodyResp, _, err := parseAgentBodySearchResult(bodyOut)
	if err != nil || len(bodyResp.Hits) != 1 || bodyResp.Hits[0].ID != sid {
		t.Fatalf("#1 failed: body search did not hit newer copy: hits=%+v err=%v", bodyResp.Hits, err)
	}

	// 4. Codex list with duplicate ID in BOTH DBs (custom older, default newer) must pick default's newer row.
	dbCustom2, err := sql.Open("sqlite", filepath.Join(customHome, "state_5.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = dbCustom2.Exec(`INSERT INTO threads VALUES (?, ?, '', 'Stale Custom Title', 'STALE_CUSTOM_COPY_ONLY', '', 'cli', 'user', 0, ?, ?, ?)`,
		sid, proj, tOld.Unix(), tOld.UnixMilli(), oldLog)
	dbCustom2.Close()
	cList := exec.Command("sh", "-c", agentSessionsListCommand(agentSessionsListParams{
		Kinds: []string{"codex"}, Limit: 40, SoftSec: 10,
	}))
	cList.Env = []string{"HOME=" + home, "CODEX_HOME=" + customHome, "PATH=" + os.Getenv("PATH")}
	outList, err := cList.CombinedOutput()
	if err != nil {
		t.Fatalf("codex list failed: %v\n%s", err, outList)
	}
	var cxList struct {
		Sessions []rawAgentOldSession `json:"sessions"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(outList), &cxList); err != nil {
		t.Fatalf("codex list json: %v\n%s", err, outList)
	}
	if len(cxList.Sessions) != 1 || cxList.Sessions[0].Title != "Fresh Default Title" {
		t.Fatalf("#1 failed: codex list with duplicate ID did not pick newer copy: %+v", cxList.Sessions)
	}

	// 5. Tie-break: when both files have identical mtime, higher-priority customHome wins.
	_ = os.Chtimes(oldLog, tNew, tNew)
	cTie := exec.Command("sh", "-c", forkFindCommand("codex", sid))
	cTie.Env = []string{"HOME=" + home, "CODEX_HOME=" + customHome, "PATH=" + os.Getenv("PATH")}
	outTie, err := cTie.Output()
	if err != nil {
		t.Fatalf("forkFindCommand tie failed: %v", err)
	}
	realOld, _ := filepath.EvalSymlinks(oldLog)
	if got := pickForkSourcePath(outTie); got != realOld {
		t.Fatalf("#1 tie-break failed: got %q, want higher-priority %q (raw=%q)", got, realOld, string(outTie))
	}
}

// Round 4 #2: Duplicate Claude session ID across custom CLAUDE_CONFIG_DIR (older) and
// default ~/.claude (newer). List, body, preview, AND forkFindCommand must ALL select
// the newer ~/.claude copy. Also verify plain Claude resume passes CLAUDE_CONFIG_DIR
// when found and does not fail when not found.
func TestRound4ClaudeDuplicateIDNewestMtimeAndPlainResume(t *testing.T) {
	home := t.TempDir()
	proj := filepath.Join(home, "proj-claude-dup")
	_ = os.MkdirAll(proj, 0o755)
	customCfg := filepath.Join(home, "custom-claude")
	defaultCfg := filepath.Join(home, ".claude")
	sid := "82000000-8888-4888-8888-000000000002"

	oldDir := filepath.Join(customCfg, "projects", "-proj")
	newDir := filepath.Join(defaultCfg, "projects", "-proj")
	_ = os.MkdirAll(oldDir, 0o755)
	_ = os.MkdirAll(newDir, 0o755)
	oldLog := filepath.Join(oldDir, sid+".jsonl")
	newLog := filepath.Join(newDir, sid+".jsonl")

	_ = os.WriteFile(oldLog, []byte(fmt.Sprintf(
		`{"type":"user","cwd":%s,"entrypoint":"cli","message":{"role":"user","content":"OLD_CLAUDE_MESSAGE"}}`+"\n",
		jsonQuote(proj),
	)), 0o600)
	_ = os.WriteFile(newLog, []byte(fmt.Sprintf(
		`{"type":"user","cwd":%s,"entrypoint":"cli","message":{"role":"user","content":"OLD_CLAUDE_MESSAGE"}}`+"\n"+
			`{"type":"user","cwd":%s,"entrypoint":"cli","message":{"role":"user","content":"NEW_CLAUDE_ADDED_NEEDLE"}}`+"\n",
		jsonQuote(proj), jsonQuote(proj),
	)), 0o600)

	tOld := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	tNew := time.Now().Add(-2 * time.Minute).Truncate(time.Second)
	_ = os.Chtimes(oldLog, tOld, tOld)
	_ = os.Chtimes(newLog, tNew, tNew)

	env := []string{"HOME=" + home, "CLAUDE_CONFIG_DIR=" + customCfg, "PATH=" + os.Getenv("PATH")}

	// 1. Body search must find NEW_CLAUDE_ADDED_NEEDLE from newer ~/.claude copy.
	cBody := exec.Command("sh", "-c", agentSessionsBodyCommand(agentSessionsBodyParams{
		Query: "NEW_CLAUDE_ADDED_NEEDLE", Kinds: []string{"claude"}, MaxHits: 40, MaxBytes: 4 << 20, SoftSec: 10,
	}))
	cBody.Env = env
	outBody, err := cBody.CombinedOutput()
	if err != nil {
		t.Fatalf("claude body failed: %v\n%s", err, outBody)
	}
	bResp, _, err := parseAgentBodySearchResult(outBody)
	if err != nil || len(bResp.Hits) != 1 || bResp.Hits[0].ID != sid {
		t.Fatalf("#2 failed: claude body search missed newer copy: hits=%+v err=%v", bResp.Hits, err)
	}

	// 2. Preview must show NEW_CLAUDE_ADDED_NEEDLE from newer ~/.claude copy.
	cPrev := exec.Command("sh", "-c", agentSessionsPreviewCommand(agentSessionsPreviewParams{
		Kind: "claude", ID: sid, Dir: proj,
	}))
	cPrev.Env = env
	outPrev, err := cPrev.CombinedOutput()
	if err != nil {
		t.Fatalf("claude preview failed: %v\n%s", err, outPrev)
	}
	var prev agentPreviewResponse
	if err := json.Unmarshal(bytes.TrimSpace(outPrev), &prev); err != nil {
		t.Fatalf("preview json: %v\n%s", err, outPrev)
	}
	if !prev.Found || !strings.Contains(fmt.Sprintf("%+v", prev.Tail), "NEW_CLAUDE_ADDED_NEEDLE") {
		t.Fatalf("#2 failed: claude preview read older copy instead of newer: %+v", prev)
	}

	// 3. forkFindCommand + pickForkSourcePath must pick newer ~/.claude copy.
	fakeProc := t.TempDir()
	cFork := exec.Command("sh", "-c", isolateClaudeCfgProc(t, forkFindCommand("claude", sid), fakeProc))
	cFork.Env = env
	outFork, err := cFork.Output()
	if err != nil {
		t.Fatalf("forkFindCommand claude failed: %v", err)
	}
	realNew, _ := filepath.EvalSymlinks(newLog)
	picked := pickForkSourcePath(outFork)
	if picked != realNew {
		t.Fatalf("#2 failed: forkFindCommand claude picked %q, want newer %q (raw=%q)", picked, realNew, string(outFork))
	}

	// 4. Plain Claude resume config dir resolution: derived CLAUDE_CONFIG_DIR points to ~/.claude
	// and is applied consistently to both herdr spawnEnv and tmux command.
	realDefCfg, _ := filepath.EvalSymlinks(defaultCfg)
	gotCfg := claudeForkConfigDir(picked, realDefCfg)
	if gotCfg != realDefCfg {
		t.Fatalf("#2 failed: claudeForkConfigDir=%q, want %q", gotCfg, realDefCfg)
	}
	herdrEnv := applyResumeConfigEnv(nil, gotCfg, "")
	if herdrEnv["CLAUDE_CONFIG_DIR"] != realDefCfg {
		t.Fatalf("#2 failed: herdr spawnEnv missing CLAUDE_CONFIG_DIR=%q: %+v", realDefCfg, herdrEnv)
	}
	tmuxCmd := agentTmuxCmdWithSocket("claude", proj, "claude", gotCfg, agentStart{resume: sid}, "")
	if !strings.Contains(tmuxCmd, "CLAUDE_CONFIG_DIR=") || !strings.Contains(tmuxCmd, realDefCfg) {
		t.Fatalf("#2 failed: tmux command missing CLAUDE_CONFIG_DIR=%q: %s", realDefCfg, tmuxCmd)
	}
}

// Round 4 #4: Claude file with >512 KiB head line (file-history-snapshot), line 2 with cwd +
// user message, and >64 KiB tail line so neither 512 KiB head nor 64 KiB tail has cwd.
// List, body search, AND readClaudeLogCwdFrom (+4 MiB forward scan) must all recover cwd.
func TestRound4ClaudeOversizedHeadAndTailFallbackCwd(t *testing.T) {
	home := t.TempDir()
	proj := filepath.Join(home, "proj-giant-head")
	_ = os.MkdirAll(proj, 0o755)
	pdir := filepath.Join(home, ".claude", "projects", "-proj-giant-head")
	_ = os.MkdirAll(pdir, 0o755)
	sid := "84000000-8888-4888-8888-000000000004"
	fpath := filepath.Join(pdir, sid+".jsonl")

	var buf bytes.Buffer
	// Line 1: ~600 KiB file-history-snapshot (exceeds 512 KiB head window)
	buf.WriteString(`{"type":"file-history-snapshot","blob":"`)
	buf.Write(bytes.Repeat([]byte("H"), 600<<10))
	buf.WriteString(`"}` + "\n")
	// Line 2: real user message with cwd + needle
	buf.WriteString(fmt.Sprintf(`{"type":"user","cwd":%s,"entrypoint":"cli","message":{"role":"user","content":"GIANT_HEAD_REAL_USER_NEEDLE"}}`+"\n", jsonQuote(proj)))
	// Line 3: ~80 KiB assistant reply (exceeds 64 KiB tail window, no cwd)
	buf.WriteString(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"`)
	buf.Write(bytes.Repeat([]byte("A"), 80<<10))
	buf.WriteString(`"}]}}` + "\n")
	if err := os.WriteFile(fpath, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. History list must include this session.
	rawList := runPyList(t, home, agentSessionsListParams{Kinds: []string{"claude"}, Limit: 40, SoftSec: 10}, nil)
	var listResp struct {
		Sessions []rawAgentOldSession `json:"sessions"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(rawList), &listResp); err != nil {
		t.Fatalf("list json: %v\n%s", err, rawList)
	}
	if len(listResp.Sessions) != 1 || listResp.Sessions[0].ID != sid || listResp.Sessions[0].Dir != proj {
		t.Fatalf("#4 failed: list missed oversized-head+tail Claude session: %+v", listResp.Sessions)
	}

	// 2. Body search must find GIANT_HEAD_REAL_USER_NEEDLE.
	bodyResp := runPyBody(t, home, agentSessionsBodyParams{
		Query: "GIANT_HEAD_REAL_USER_NEEDLE", Kinds: []string{"claude"}, MaxHits: 40, MaxBytes: 8 << 20, SoftSec: 10,
	})
	if len(bodyResp.Hits) != 1 || bodyResp.Hits[0].ID != sid {
		t.Fatalf("#4 failed: body search missed oversized-head+tail Claude session: %+v", bodyResp.Hits)
	}

	// 3. Go fork/resume cwd scanner (readClaudeLogCwdFrom) must also recover cwd within +4 MiB.
	raw := buf.Bytes()
	headLen := claudeForkHeadLimit()
	head := raw[:headLen]
	tail := raw[len(raw)-claudeForkTailLimit():]
	if nl := bytes.IndexByte(tail, '\n'); nl >= 0 {
		tail = tail[nl+1:]
	}
	gotCwd := readClaudeLogCwdFrom(head, tail, int64(len(head)), int64(len(raw)), func(off int64, n int) ([]byte, error) {
		if off >= int64(len(raw)) {
			return nil, nil
		}
		end := off + int64(n)
		if end > int64(len(raw)) {
			end = int64(len(raw))
		}
		return raw[off:end], nil
	})
	if gotCwd != proj {
		t.Fatalf("#4 failed: readClaudeLogCwdFrom=%q, want %q", gotCwd, proj)
	}
}

// Round 4 #5: Soft timeout while reading a normal-length first line (300 KiB < MAX_LINE)
// must NOT mark skip=True or drop the message; it finishes reading the bounded line and hits.
func TestRound4BodySearchSoftTimeoutDoesNotSkipNormalFirstLine(t *testing.T) {
	home := t.TempDir()
	proj := filepath.Join(home, "proj-timeout-line")
	_ = os.MkdirAll(proj, 0o755)
	cxHome := filepath.Join(home, ".codex")
	dayDir := filepath.Join(cxHome, "sessions", "2026", "12", "15")
	_ = os.MkdirAll(dayDir, 0o755)
	sid := "85000000-8888-4888-8888-000000000005"
	rpath := filepath.Join(dayDir, "rollout-2026-12-15T10-00-00-"+sid+".jsonl")

	// Line 1: 300 KiB user message (> 256 KiB CHUNK, < 4 MiB MAX_LINE) with needle near the end.
	var buf bytes.Buffer
	buf.WriteString(`{"type":"event_msg","payload":{"type":"user_message","message":"`)
	buf.Write(bytes.Repeat([]byte("M"), 300<<10))
	buf.WriteString(` TIMEOUT_SAFE_NEEDLE"}}` + "\n")
	if err := os.WriteFile(rpath, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(cxHome, "state_5.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = db.Exec(`CREATE TABLE threads (id TEXT PRIMARY KEY, cwd TEXT, name TEXT, title TEXT, first_user_message TEXT, preview TEXT, source TEXT, thread_source TEXT, archived INTEGER, updated_at INTEGER, updated_at_ms INTEGER, rollout_path TEXT);`)
	now := time.Now().Unix()
	_, _ = db.Exec(`INSERT INTO threads VALUES (?, ?, '', 'Timeout Line', 'hi', '', 'cli', 'user', 0, ?, ?, ?)`, sid, proj, now, now*1000, rpath)
	db.Close()

	// SoftSec=0.000001 forces (time.monotonic() - t0) >= soft_sec immediately after chunk 1.
	resp := runPyBody(t, home, agentSessionsBodyParams{
		Query:    "TIMEOUT_SAFE_NEEDLE",
		Kinds:    []string{"codex"},
		MaxHits:  40,
		MaxBytes: 32 << 20,
		SoftSec:  0.000001,
	})
	if resp.SkippedLong {
		t.Fatalf("#5 failed: normal 300 KiB first line was wrongly marked skipped_long on soft timeout")
	}
	if len(resp.Hits) != 1 || resp.Hits[0].ID != sid {
		t.Fatalf("#5 failed: expected hit on normal 300 KiB first line despite soft timeout, got hits=%+v more=%v next=%q", resp.Hits, resp.More, resp.Next)
	}
}

// The same on a slow host for OpenCode: with the time already used up, the first message of a batch is still read
// (bounded by bytes), not passed over as too long.
func TestRound4OpenCodeSlowHostStillReadsFirstMessage(t *testing.T) {
	home := t.TempDir()
	proj := filepath.Join(home, "proj-oc-slow")
	_ = os.MkdirAll(proj, 0o755)
	ocDir := filepath.Join(home, ".local", "share", "opencode")
	_ = os.MkdirAll(ocDir, 0o755)
	db, err := sql.Open("sqlite", filepath.Join(ocDir, "opencode.db"))
	if err != nil {
		t.Fatal(err)
	}
	sid := "ses_ocslow000000000001"
	nowMS := time.Now().UnixMilli()
	_, err = db.Exec(`
		CREATE TABLE session_v2 (id TEXT PRIMARY KEY, parent_id TEXT, directory TEXT, title TEXT, time_updated INTEGER, time_archived INTEGER, revert TEXT);
		CREATE TABLE session_message (id TEXT PRIMARY KEY, session_id TEXT, seq INTEGER, type TEXT, data TEXT, time_created INTEGER);
		CREATE TABLE session_part (id TEXT PRIMARY KEY, session_id TEXT, message_id TEXT, ordinal INTEGER, data TEXT);
	`)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO session_v2 VALUES (?, NULL, ?, 'Slow', ?, NULL, NULL)`, []any{sid, proj, nowMS}},
		{`INSERT INTO session_message VALUES ('m1', ?, 1, 'assistant', '{}', ?)`, []any{sid, nowMS}},
		{`INSERT INTO session_part VALUES ('p1', ?, 'm1', 0, '{"type":"text","text":"SLOW_HOST_NEEDLE"}')`, []any{sid}},
	} {
		if _, err := db.Exec(q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	resp := runPyBody(t, home, agentSessionsBodyParams{
		Query: "SLOW_HOST_NEEDLE", Kinds: []string{"opencode"}, MaxHits: 40, MaxBytes: 32 << 20, SoftSec: 0.000001,
	})
	if len(resp.Hits) != 1 || resp.SkippedLong {
		t.Fatalf("hits=%+v skipped=%v", resp.Hits, resp.SkippedLong)
	}
}

// Round 4 #6: OpenCode message with many large session_part rows (and >1 MiB single value).
// Asserts ACTUAL SQLite fetched bytes (metered via sqlite3.Cursor wrapper), NOT self-reported bytes_read.
func TestRound4OpenCodeActualSQLiteReadCaps(t *testing.T) {
	home := t.TempDir()
	proj := filepath.Join(home, "proj-oc-parts")
	_ = os.MkdirAll(proj, 0o755)
	ocDir := filepath.Join(home, ".local", "share", "opencode")
	_ = os.MkdirAll(ocDir, 0o755)
	db, err := sql.Open("sqlite", filepath.Join(ocDir, "opencode.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
		CREATE TABLE session_v2 (id TEXT PRIMARY KEY, parent_id TEXT, directory TEXT, title TEXT, time_updated INTEGER, time_archived INTEGER, revert TEXT);
		CREATE TABLE session_message (id TEXT PRIMARY KEY, session_id TEXT, seq INTEGER, type TEXT, data TEXT, time_created INTEGER);
		CREATE TABLE session_part (id TEXT PRIMARY KEY, session_id TEXT, message_id TEXT, ordinal INTEGER, data TEXT);
	`)
	if err != nil {
		t.Fatal(err)
	}
	sid := "ses_ocparts00000000001"
	nowMS := time.Now().UnixMilli()
	_, _ = db.Exec(`INSERT INTO session_v2 VALUES (?, NULL, ?, 'Many Parts', ?, NULL, NULL)`, sid, proj, nowMS)
	_, _ = db.Exec(`INSERT INTO session_message VALUES ('m1', ?, 1, 'user', '{"text":"hello"}', ?)`, sid, nowMS-2000)
	_, _ = db.Exec(`INSERT INTO session_message VALUES ('m2', ?, 2, 'assistant', '{}', ?)`, sid, nowMS-1000)

	// Insert 152 x 256 KiB tool parts (~39 MiB total) + 1 x 1.5 MiB oversized part.
	part256k := `{"type":"tool","output":"` + strings.Repeat("T", 256<<10) + `"}`
	part1500k := `{"type":"tool","output":"` + strings.Repeat("X", 1500<<10) + `"}`
	tx, _ := db.Begin()
	stmt, _ := tx.Prepare(`INSERT INTO session_part VALUES (?, ?, 'm2', ?, ?)`)
	_, _ = stmt.Exec("p_huge", sid, 0, part1500k)
	for i := 1; i <= 152; i++ {
		_, _ = stmt.Exec(fmt.Sprintf("p_%03d", i), sid, i, part256k)
	}
	stmt.Close()
	_ = tx.Commit()
	db.Close()

	// 1. Body search with 2 MiB budget must NOT fetch 39 MiB or the 1.5 MiB oversized row.
	const bodyBudget = 2 << 20
	rawBody, actualBodyBytes := runPyWithSQLiteMeter(t, home, agentSessionsBodyScript, agentSessionsBodyParams{
		Query:    "NONEXISTENT_NEEDLE_XYZ",
		Kinds:    []string{"opencode"},
		MaxHits:  40,
		MaxBytes: bodyBudget,
		SoftSec:  10,
	})
	if actualBodyBytes > bodyBudget+(512<<10) {
		t.Fatalf("#6 failed (body): actual SQLite fetched %d bytes, want <= %d", actualBodyBytes, bodyBudget+(512<<10))
	}
	bResp, _, err := parseAgentBodySearchResult(rawBody)
	if err != nil {
		t.Fatalf("parse body: %v\n%s", err, rawBody)
	}
	if !bResp.SkippedLong {
		t.Fatalf("#6 failed (body): expected skipped_long=true when oversized/capped parts skipped")
	}

	// 2. Preview must stay under ~2 MiB actual SQLite fetched bytes (not 39.8 MiB!).
	rawPrev, actualPrevBytes := runPyWithSQLiteMeter(t, home, agentSessionsPreviewScript, agentSessionsPreviewParams{
		Kind: "opencode", ID: sid, Dir: proj,
	})
	if actualPrevBytes > (2<<20)+(512<<10) {
		t.Fatalf("#6 failed (preview): actual SQLite fetched %d bytes, want <= %d", actualPrevBytes, (2<<20)+(512<<10))
	}
	var prev agentPreviewResponse
	if err := json.Unmarshal(bytes.TrimSpace(rawPrev), &prev); err != nil {
		t.Fatalf("preview json: %v\n%s", err, rawPrev)
	}
	if !prev.Found {
		t.Fatalf("#6 failed (preview): expected found=true: %+v", prev)
	}
}

// Round 4 #7: Devin session with user hit at node 1 + 49 x 900 KiB tool nodes (+ 1.5 MiB node).
// Asserts ACTUAL SQLite fetched bytes in BOTH body search AND hit preview (not self-reported!).
func TestRound4DevinActualSQLiteReadCaps(t *testing.T) {
	home := t.TempDir()
	proj := filepath.Join(home, "proj-devin-cap")
	_ = os.MkdirAll(proj, 0o755)
	dvDir := filepath.Join(home, ".local", "share", "devin", "cli")
	_ = os.MkdirAll(dvDir, 0o755)
	db, err := sql.Open("sqlite", filepath.Join(dvDir, "sessions.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
		CREATE TABLE sessions (id TEXT PRIMARY KEY, working_directory TEXT, title TEXT, last_activity_at INTEGER, hidden INTEGER, main_chain_id INTEGER);
		CREATE TABLE message_nodes (session_id TEXT, node_id INTEGER, parent_node_id INTEGER, chat_message TEXT, metadata TEXT);
	`)
	if err != nil {
		t.Fatal(err)
	}
	sid := "devin-cap-test"
	nowMS := time.Now().UnixMilli()
	_, _ = db.Exec(`INSERT INTO sessions VALUES (?, ?, 'Devin Cap', ?, 0, 50)`, sid, proj, nowMS)

	tx, _ := db.Begin()
	stmt, _ := tx.Prepare(`INSERT INTO message_nodes VALUES (?, ?, ?, ?, '{}')`)
	// Node 1: small user message containing needle
	_, _ = stmt.Exec(sid, 1, nil, `{"role":"user","content":"DEVIN_FIRST_NODE_HIT","metadata":{"is_user_input":true}}`)
	// Nodes 2..49: 900 KiB tool results each (~43 MiB total)
	tool900k := `{"role":"tool","content":"` + strings.Repeat("D", 900<<10) + `"}`
	for n := 2; n <= 49; n++ {
		_, _ = stmt.Exec(sid, n, n-1, tool900k)
	}
	// Node 50: 1.5 MiB oversized tool node (must be filtered in SQL, 0 bytes fetched)
	tool1500k := `{"role":"tool","content":"` + strings.Repeat("Z", 1500<<10) + `"}`
	_, _ = stmt.Exec(sid, 50, 49, tool1500k)
	stmt.Close()
	_ = tx.Commit()
	db.Close()

	// 1. Body search hits node 1 immediately: must NOT prefetch 50 rows (~45 MiB)!
	rawBody, actualBodyBytes := runPyWithSQLiteMeter(t, home, agentSessionsBodyScript, agentSessionsBodyParams{
		Query:    "DEVIN_FIRST_NODE_HIT",
		Kinds:    []string{"devin"},
		MaxHits:  40,
		MaxBytes: 32 << 20,
		SoftSec:  10,
	})
	if actualBodyBytes > 256<<10 {
		t.Fatalf("#7 failed (body): actual SQLite fetched %d bytes for node-1 hit (prefetched!), want <= 256 KiB", actualBodyBytes)
	}
	bResp, _, err := parseAgentBodySearchResult(rawBody)
	if err != nil || len(bResp.Hits) != 1 || bResp.Hits[0].HitLoc != "node:1" {
		t.Fatalf("#7 failed (body): expected hit at node:1, got %+v err=%v", bResp.Hits, err)
	}

	// 2. Preview with hit_loc=node:1 must stay within ~2 MiB total actual SQLite fetched bytes!
	rawPrev, actualPrevBytes := runPyWithSQLiteMeter(t, home, agentSessionsPreviewScript, agentSessionsPreviewParams{
		Kind: "devin", ID: sid, Dir: proj, HitLoc: "node:1",
	})
	if actualPrevBytes > (2<<20)+(1<<20) {
		t.Fatalf("#7 failed (preview): actual SQLite fetched %d bytes (unbounded neighbor scan!), want <= 3 MiB", actualPrevBytes)
	}
	var prev agentPreviewResponse
	if err := json.Unmarshal(bytes.TrimSpace(rawPrev), &prev); err != nil {
		t.Fatalf("preview json: %v\n%s", err, rawPrev)
	}
	if !prev.Found || len(prev.HitContext) == 0 {
		t.Fatalf("#7 failed (preview): expected found=true with hit_context, got %+v", prev)
	}
}

// Round 4 #8: Codex DB with 600 threads x 32 KiB first_user_message (~19.2 MiB).
// Asserts ACTUAL SQLite fetched bytes in BOTH list AND body search are tiny (< 2 MiB),
// while list search still matches a keyword near the end of first_user_message via SQL.
func TestRound4CodexCandidateQueryActualBytesAndSQLMatch(t *testing.T) {
	home := t.TempDir()
	proj := filepath.Join(home, "proj-cx-big")
	_ = os.MkdirAll(proj, 0o755)
	cxHome := filepath.Join(home, ".codex")
	dayDir := filepath.Join(cxHome, "sessions", "2026", "12", "15")
	_ = os.MkdirAll(dayDir, 0o755)
	db, err := sql.Open("sqlite", filepath.Join(cxHome, "state_5.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE threads (id TEXT PRIMARY KEY, cwd TEXT, name TEXT, title TEXT, first_user_message TEXT, preview TEXT, source TEXT, thread_source TEXT, archived INTEGER, updated_at INTEGER, updated_at_ms INTEGER, rollout_path TEXT);`)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now().Unix() - 100
	bigMsg := strings.Repeat("P", 32<<10)
	needleSid := "88000000-8888-4888-8888-000000000420"

	tx, _ := db.Begin()
	stmt, _ := tx.Prepare(`INSERT INTO threads VALUES (?, ?, '', '', ?, '', 'cli', 'user', 0, ?, ?, ?)`)
	for i := 1; i <= 600; i++ {
		sid := fmt.Sprintf("88000000-8888-4888-8888-%012d", i)
		rpath := filepath.Join(dayDir, "rollout-2026-12-15T10-00-00-"+sid+".jsonl")
		if i == 1 {
			_ = os.WriteFile(rpath, []byte(`{"type":"event_msg","payload":{"type":"user_message","message":"BODY_SCAN_SAMPLE"}}`+"\n"), 0o600)
		}
		msg := bigMsg
		if sid == needleSid {
			msg = bigMsg + " TAIL_SQL_MATCH_NEEDLE"
		}
		ts := base - int64(i)
		_, _ = stmt.Exec(sid, proj, msg, ts, ts*1000, rpath)
	}
	stmt.Close()
	_ = tx.Commit()
	db.Close()

	// 1. Codex list (no query): 600 x 32 KiB = 19.2 MiB in DB; actual SQLite fetched must be < 1 MiB.
	rawList, actualListBytes := runPyWithSQLiteMeter(t, home, agentSessionsListScript, agentSessionsListParams{
		Kinds:   []string{"codex"},
		Limit:   40,
		SoftSec: 10,
	})
	if actualListBytes > 1<<20 {
		t.Fatalf("#8 failed (list): actual SQLite fetched %d bytes for 600x32KiB rows, want <= 1 MiB", actualListBytes)
	}
	var lEnv struct {
		Sessions []rawAgentOldSession `json:"sessions"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(rawList), &lEnv); err != nil || len(lEnv.Sessions) != 40 {
		t.Fatalf("#8 failed (list): got %d sessions err=%v", len(lEnv.Sessions), err)
	}

	// 2. Codex list WITH query matching end of 32 KiB first_user_message: SQL must match while fetching <= 1 MiB.
	rawQ, actualQBytes := runPyWithSQLiteMeter(t, home, agentSessionsListScript, agentSessionsListParams{
		Query:   "TAIL_SQL_MATCH_NEEDLE",
		Kinds:   []string{"codex"},
		Limit:   40,
		SoftSec: 10,
	})
	if actualQBytes > 1<<20 {
		t.Fatalf("#8 failed (list+q): actual SQLite fetched %d bytes, want <= 1 MiB", actualQBytes)
	}
	var qEnv struct {
		Sessions []rawAgentOldSession `json:"sessions"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(rawQ), &qEnv); err != nil || len(qEnv.Sessions) != 1 || qEnv.Sessions[0].ID != needleSid {
		t.Fatalf("#8 failed (list+q): expected 1 match for %s via SQL full-text check, got %+v err=%v", needleSid, qEnv.Sessions, err)
	}

	// 3. Codex body search: actual SQLite fetched must be < 512 KiB (not 19.2 MiB!).
	rawBody, actualBodyBytes := runPyWithSQLiteMeter(t, home, agentSessionsBodyScript, agentSessionsBodyParams{
		Query:    "BODY_SCAN_SAMPLE",
		Kinds:    []string{"codex"},
		MaxHits:  40,
		MaxBytes: 32 << 20,
		SoftSec:  10,
	})
	if actualBodyBytes > 512<<10 {
		t.Fatalf("#8 failed (body): actual SQLite fetched %d bytes for 600x32KiB rows, want <= 512 KiB", actualBodyBytes)
	}
	bResp, _, err := parseAgentBodySearchResult(rawBody)
	if err != nil || len(bResp.Hits) != 1 {
		t.Fatalf("#8 failed (body): expected 1 hit, got %+v err=%v", bResp.Hits, err)
	}
}
