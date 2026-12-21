package web

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func buildLargeAgyTranscript(padTag string, targetBytes int, finalText string) []byte {
	var buf bytes.Buffer
	// First line inside the leading 16 KiB provides a stable header/title.
	buf.WriteString(`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-20T01:00:00Z","content":"<USER_REQUEST>\ninitial-title-` + padTag + `\n</USER_REQUEST>"}` + "\n")
	pad := strings.Repeat(padTag, 256)
	idx := 1
	for buf.Len() < targetBytes {
		fmt.Fprintf(&buf, `{"step_index":%d,"source":"MODEL","tag":"%s","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-20T01:00:05Z","model":"gemini-4-neon-high","content":"chunk-%d-%s"}`+"\n", idx, padTag, idx, pad)
		idx++
	}
	fmt.Fprintf(&buf, `{"step_index":%d,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-20T01:10:00Z","content":"<USER_REQUEST>\n%s\n</USER_REQUEST>"}`+"\n", idx, finalText)
	return buf.Bytes()
}

func encodeTestAgyErrorPayload(msg string) []byte {
	// Protobuf layout expected by convo.DecodeAgyErrorStep:
	// field 24 (len-delim) -> field 3 (len-delim) -> field 1 (string msg) + field 7 (varint 429)
	pbVarint := func(v uint64) []byte {
		var out []byte
		for v >= 0x80 {
			out = append(out, byte(v)|0x80)
			v >>= 7
		}
		return append(out, byte(v))
	}
	pbBytes := func(fieldNum uint64, b []byte) []byte {
		out := pbVarint((fieldNum << 3) | 2)
		out = append(out, pbVarint(uint64(len(b)))...)
		return append(out, b...)
	}
	pbInt := func(fieldNum uint64, v uint64) []byte {
		out := pbVarint((fieldNum << 3) | 0)
		return append(out, pbVarint(v)...)
	}
	inner := append(pbBytes(1, []byte(msg)), pbInt(7, 429)...)
	mid := pbBytes(3, inner)
	return pbBytes(24, mid)
}

func TestResetForLogRewriteLargeTailSeek(t *testing.T) {
	h := newHarness(t)
	adm := h.admin()
	root := t.TempDir()
	srv := h.sshServer(root)

	r := adm.do("POST", "/api/hosts", map[string]any{
		"name": "agy-large-rw", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
	})
	mustStatus(t, r, 201, "host")
	hostID := int64(r.json()["id"].(float64))
	r = adm.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, r, 201, "session")
	sessID := r.json()["id"].(string)
	uid := int64(adm.do("GET", "/api/me", nil).json()["id"].(float64))
	sess, err := h.srv.terms.Get(uid, sessID)
	if err != nil {
		t.Fatal(err)
	}

	sid := "22222222-3333-4444-8555-666666666666"
	logPath := filepath.Join(root, ".gemini", "antigravity-cli", "brain", sid, ".system_generated", "logs", "transcript_full.jsonl")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Initial open of a >4 MB log seeks to size-convoTail and finishes in 1 read.
	raw1 := buildLargeAgyTranscript("AAAA", convoTail+600*1024, "initial final prompt")
	if err := os.WriteFile(logPath, raw1, 0o600); err != nil {
		t.Fatal(err)
	}
	st := &convoState{}
	st.adopt(sid, logPath, "agy", "")
	more, err := h.srv.readConvoWithCtx(context.Background(), sess, st, true)
	if err != nil {
		t.Fatalf("initial large read: %v", err)
	}
	if more {
		t.Fatalf("initial large read: more=true, want false (single tail read)")
	}
	if !st.older || st.from < int64(len(raw1))-convoTail {
		t.Fatalf("initial large read did not seek tail: older=%v from=%d size=%d", st.older, st.from, len(raw1))
	}

	// 2. In-place larger rewrite (>4 MB) triggering anchor mismatch must seek to
	// size-convoTail and complete in ONE read (no 28+ MB full replay storm).
	gen1 := st.gen
	raw2 := buildLargeAgyTranscript("BBBB", convoTail+900*1024, "rewritten anchor mismatch final")
	if err := os.WriteFile(logPath, raw2, 0o600); err != nil {
		t.Fatal(err)
	}
	more, err = h.srv.readConvoWithCtx(context.Background(), sess, st, true)
	if err != nil {
		t.Fatalf("anchor-mismatch large rewrite read: %v", err)
	}
	if st.gen == gen1 {
		t.Fatalf("expected gen bump after large anchor-mismatch rewrite")
	}
	if more {
		t.Fatalf("anchor-mismatch large rewrite returned more=true, want false (must seek tail, not replay from 0)")
	}
	wantTailStart2 := int64(len(raw2)) - convoTail
	if !st.older || st.from < wantTailStart2 || st.offset != int64(len(raw2)) {
		t.Fatalf("anchor-mismatch rewrite did not seek tail: older=%v from=%d want>=%d offset=%d size=%d", st.older, st.from, wantTailStart2, st.offset, len(raw2))
	}
	ents2 := st.parser.Since(0)
	if len(ents2) == 0 || ents2[len(ents2)-1].Parts[0].Text != "rewritten anchor mismatch final" {
		t.Fatalf("missing latest turn after anchor-mismatch large rewrite: last=%+v", ents2[max(0, len(ents2)-1):])
	}

	// 3. Truncated rewrite (smaller than previous size, still >4 MB) must also
	// seek to size-convoTail and complete in ONE read.
	gen2 := st.gen
	raw3 := buildLargeAgyTranscript("CCCC", convoTail+300*1024, "truncated large rewrite final")
	if len(raw3) >= len(raw2) {
		t.Fatalf("test setup: want len(raw3) < len(raw2), got %d >= %d", len(raw3), len(raw2))
	}
	if err := os.WriteFile(logPath, raw3, 0o600); err != nil {
		t.Fatal(err)
	}
	more, err = h.srv.readConvoWithCtx(context.Background(), sess, st, true)
	if err != nil {
		t.Fatalf("truncated large rewrite read: %v", err)
	}
	if st.gen == gen2 {
		t.Fatalf("expected gen bump after truncated large rewrite")
	}
	if more {
		t.Fatalf("truncated large rewrite returned more=true, want false")
	}
	wantTailStart3 := int64(len(raw3)) - convoTail
	if !st.older || st.from < wantTailStart3 || st.offset != int64(len(raw3)) {
		t.Fatalf("truncated large rewrite did not seek tail: older=%v from=%d want>=%d offset=%d size=%d", st.older, st.from, wantTailStart3, st.offset, len(raw3))
	}
	ents3 := st.parser.Since(0)
	if len(ents3) == 0 || ents3[len(ents3)-1].Parts[0].Text != "truncated large rewrite final" {
		t.Fatalf("missing latest turn after truncated large rewrite")
	}

	// 4. readOlderCtx anchor mismatch on a >4 MB rewritten file must also seek tail.
	gen3 := st.gen
	raw4 := buildLargeAgyTranscript("DDDD", convoTail+500*1024, "readOlder large rewrite final")
	if err := os.WriteFile(logPath, raw4, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.srv.readOlderCtx(context.Background(), sess, st); err != nil {
		t.Fatalf("readOlderCtx large rewrite: %v", err)
	}
	if st.gen == gen3 {
		t.Fatalf("expected gen bump on readOlderCtx large rewrite")
	}
	if st.more {
		t.Fatalf("readOlderCtx large rewrite left st.more=true, want false")
	}
	wantTailStart4 := int64(len(raw4)) - convoTail
	if !st.older || st.from < wantTailStart4 || st.offset != int64(len(raw4)) {
		t.Fatalf("readOlderCtx large rewrite did not seek tail: older=%v from=%d want>=%d offset=%d size=%d", st.older, st.from, wantTailStart4, st.offset, len(raw4))
	}
	ents4 := st.parser.Since(0)
	if len(ents4) == 0 || ents4[len(ents4)-1].Parts[0].Text != "readOlder large rewrite final" {
		t.Fatalf("missing latest turn after readOlderCtx large rewrite")
	}
}

func TestAgyMergeDBErrorsThrottleAndStatCache(t *testing.T) {
	h := newHarness(t)
	adm := h.admin()
	root := t.TempDir()
	srv := h.sshServer(root)

	var pyCalls atomic.Int32
	var pyOut atomic.Value
	var pyFail atomic.Bool
	pyOut.Store("")

	srv.HandleExec(func(cmd string) func(ch ssh.Channel) {
		if !strings.Contains(cmd, "python3 -c") || !strings.Contains(cmd, "step_type = 17") {
			return nil
		}
		return func(ch ssh.Channel) {
			defer ch.Close()
			pyCalls.Add(1)
			status := uint32(0)
			if pyFail.Load() {
				status = 1
			} else {
				out := pyOut.Load().(string)
				if out != "" {
					_, _ = ch.Write([]byte(out))
				}
			}
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
		}
	})

	r := adm.do("POST", "/api/hosts", map[string]any{
		"name": "agy-db-cache", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
	})
	mustStatus(t, r, 201, "host")
	hostID := int64(r.json()["id"].(float64))
	r = adm.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, r, 201, "session")
	sessID := r.json()["id"].(string)
	uid := int64(adm.do("GET", "/api/me", nil).json()["id"].(float64))
	sess, err := h.srv.terms.Get(uid, sessID)
	if err != nil {
		t.Fatal(err)
	}

	sid := "77777777-8888-4999-8aaa-bbbbbbbbbbbb"
	logPath := filepath.Join(root, ".gemini", "antigravity-cli", "brain", sid, ".system_generated", "logs", "transcript_full.jsonl")
	dbPath := filepath.Join(root, ".gemini", "antigravity-cli", "conversations", sid+".db")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		t.Fatal(err)
	}
	line1 := `{"step_index":1,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-20T01:00:00Z","content":"<USER_REQUEST>\nhello\n</USER_REQUEST>"}` + "\n"
	if err := os.WriteFile(logPath, []byte(line1), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dbPath, []byte("sqlite-initial-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}

	st := &convoState{}
	st.adopt(sid, logPath, "agy", "")
	if _, err := h.srv.readConvoWithCtx(context.Background(), sess, st, true); err != nil {
		t.Fatalf("readConvoWithCtx: %v", err)
	}
	st.status = "busy"

	// 1. Initial check runs python3 once and caches (size, mtime).
	h.srv.agyMergeDBErrors(context.Background(), sess, st, true)
	if got := pyCalls.Load(); got != 1 {
		t.Fatalf("after initial check: pyCalls = %d, want 1", got)
	}
	if !st.agyDBChecked {
		t.Fatalf("expected agyDBChecked = true after successful initial check")
	}

	// 2. Repeated active streaming polls (grew == true) must NOT spawn python3.
	for i := 0; i < 5; i++ {
		h.srv.agyMergeDBErrors(context.Background(), sess, st, true)
	}
	if got := pyCalls.Load(); got != 1 {
		t.Fatalf("during active streaming (grew=true): pyCalls = %d, want 1", got)
	}

	// 3. Streaming pause (grew: true -> false) with unchanged .db skips python3 via Stat cache.
	h.srv.agyMergeDBErrors(context.Background(), sess, st, false)
	if got := pyCalls.Load(); got != 1 {
		t.Fatalf("on pause with unchanged .db: pyCalls = %d, want 1", got)
	}

	// 4. After the 15s throttle elapses (still < 45s force-requery ceiling),
	// an unchanged .db causes ZERO python3 calls and leaves agyDBQueriedAt untouched.
	prevQueriedAt := st.agyDBQueriedAt
	st.agyDBStatAt = time.Now().Add(-16 * time.Second)
	h.srv.agyMergeDBErrors(context.Background(), sess, st, false)
	if got := pyCalls.Load(); got != 1 {
		t.Fatalf("after 15s throttle with unchanged .db: pyCalls = %d, want 1", got)
	}
	if !st.agyDBQueriedAt.Equal(prevQueriedAt) {
		t.Fatalf("stat cache hit must not advance agyDBQueriedAt")
	}

	// 5. Simulate streaming then pausing (> 3s since last query) after .db changes
	// with a step 17 error: must immediately detect the new error on pause without waiting 15s.
	st.agyDBQueriedAt = time.Now().Add(-5 * time.Second)
	h.srv.agyMergeDBErrors(context.Background(), sess, st, true)
	if got := pyCalls.Load(); got != 1 {
		t.Fatalf("resumed streaming should still skip python3: pyCalls = %d", got)
	}
	errPayloadHex := hex.EncodeToString(encodeTestAgyErrorPayload("Rate limit exceeded"))
	pyOut.Store("2\t" + errPayloadHex + "\n")
	if err := os.WriteFile(dbPath, []byte("sqlite-updated-with-step-17-error"), 0o600); err != nil {
		t.Fatal(err)
	}
	futureTime := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(dbPath, futureTime, futureTime); err != nil {
		t.Fatal(err)
	}
	h.srv.agyMergeDBErrors(context.Background(), sess, st, false)
	if got := pyCalls.Load(); got != 2 {
		t.Fatalf("on pause after .db changed: pyCalls = %d, want 2", got)
	}
	var foundTrouble bool
	for _, e := range st.parser.Since(0) {
		for _, p := range e.Parts {
			if p.Trouble != nil && strings.Contains(p.Trouble.Text, "Rate limit exceeded") {
				foundTrouble = true
			}
		}
	}
	if !foundTrouble {
		t.Fatalf("expected step 17 error to be merged into st.parser on pause, entries=%+v", st.parser.Since(0))
	}

	// 6. P2-5: Rapid intermittent streaming pauses (grew -> !grew within 3s of
	// last successful query) must NOT repeatedly spawn python3 even if WAL changes.
	st.status = "busy"
	st.agyDBWasBusy = true
	for i := 0; i < 4; i++ {
		h.srv.agyMergeDBErrors(context.Background(), sess, st, true)
		if err := os.WriteFile(dbPath+"-wal", []byte(fmt.Sprintf("wal-burst-%d", i)), 0o600); err != nil {
			t.Fatal(err)
		}
		h.srv.agyMergeDBErrors(context.Background(), sess, st, false)
	}
	if got := pyCalls.Load(); got != 2 {
		t.Fatalf("P2-5: rapid grew->!grew within 3s spawned python3: pyCalls = %d, want 2", got)
	}

	// 7. P1-7: Force-requery ceiling (45s) bypasses identical (size, mtime) stat
	// cache so in-place SQLite page/WAL rewrites are never permanently missed.
	pyOut.Store("3\t" + hex.EncodeToString(encodeTestAgyErrorPayload("In-place WAL error")) + "\n")
	st.agyDBQueriedAt = time.Now().Add(-46 * time.Second)
	st.agyDBStatAt = time.Now()
	h.srv.agyMergeDBErrors(context.Background(), sess, st, false)
	if got := pyCalls.Load(); got != 3 {
		t.Fatalf("P1-7: 45s force-requery ceiling must bypass stat cache: pyCalls = %d, want 3", got)
	}

	// 8. P1-7: busy -> idle turn completion bypasses identical (size, mtime) stat
	// cache immediately to guarantee turn-end errors are never missed.
	st.status = "busy"
	st.agyDBWasBusy = true
	st.status = "idle"
	st.agyDBStatAt = time.Now()
	h.srv.agyMergeDBErrors(context.Background(), sess, st, false)
	if got := pyCalls.Load(); got != 4 {
		t.Fatalf("P1-7: busy->idle transition must bypass stat cache: pyCalls = %d, want 4", got)
	}

	// 9. Query failure must NOT lock in the new (size, mtime) or agyDBQueriedAt,
	// so retrying after throttle still calls python3 even though .db did not change again.
	pyFail.Store(true)
	if err := os.WriteFile(dbPath, []byte("sqlite-updated-again-for-retry-check-longer"), 0o600); err != nil {
		t.Fatal(err)
	}
	futureTime2 := time.Now().Add(4 * time.Second)
	if err := os.Chtimes(dbPath, futureTime2, futureTime2); err != nil {
		t.Fatal(err)
	}
	st.status = "busy"
	st.agyDBWasBusy = true
	st.status = "idle" // busy -> idle triggers immediate check
	h.srv.agyMergeDBErrors(context.Background(), sess, st, false)
	if got := pyCalls.Load(); got != 5 {
		t.Fatalf("expected failed query attempt #5 on busy->idle, got %d", got)
	}
	if st.agyDBChecked {
		t.Fatalf("failed query must invalidate agyDBChecked")
	}

	pyFail.Store(false)
	pyOut.Store("4\t" + hex.EncodeToString(encodeTestAgyErrorPayload("Quota exhausted")) + "\n")
	st.agyDBStatAt = time.Now().Add(-16 * time.Second)
	h.srv.agyMergeDBErrors(context.Background(), sess, st, false)
	if got := pyCalls.Load(); got != 6 {
		t.Fatalf("retry after failed query must not be blocked by cached stat: pyCalls = %d, want 6", got)
	}
}

// TestAgyMergeDBErrorsRealSQLiteExclusiveLock verifies P1-6 with a real SQLite
// database and the actual agyDBErrorsScript running under python3:
//  1. While another connection holds BEGIN EXCLUSIVE, python3 exits non-zero (2)
//     and agyMergeDBErrors does NOT cache (size, mtime) or agyDBQueriedAt.
//  2. Once the lock is released (with identical .db size and mtime), the very next
//     call immediately retrieves and merges the step_type = 17 error.
func TestAgyMergeDBErrorsRealSQLiteExclusiveLock(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}
	h := newHarness(t)
	adm := h.admin()
	root := t.TempDir()
	srv := h.sshServer(root)

	var lastExit atomic.Int32
	var execCount atomic.Int32
	lastExit.Store(-1)

	srv.HandleExec(func(cmd string) func(ch ssh.Channel) {
		if !strings.Contains(cmd, "python3 -c") || !strings.Contains(cmd, "step_type = 17") {
			return nil
		}
		return func(ch ssh.Channel) {
			defer ch.Close()
			execCount.Add(1)
			c := exec.Command("sh", "-c", cmd)
			out, err := c.Output()
			var status uint32
			if err != nil {
				var ee *exec.ExitError
				if errors.As(err, &ee) {
					status = uint32(ee.ExitCode())
				} else {
					status = 1
				}
			}
			lastExit.Store(int32(status))
			if len(out) > 0 {
				_, _ = ch.Write(out)
			}
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
		}
	})

	r := adm.do("POST", "/api/hosts", map[string]any{
		"name": "agy-db-lock", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
	})
	mustStatus(t, r, 201, "host")
	hostID := int64(r.json()["id"].(float64))
	r = adm.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, r, 201, "session")
	sessID := r.json()["id"].(string)
	uid := int64(adm.do("GET", "/api/me", nil).json()["id"].(float64))
	sess, err := h.srv.terms.Get(uid, sessID)
	if err != nil {
		t.Fatal(err)
	}

	sid := "88888888-9999-4aaa-8bbb-cccccccccccc"
	logPath := filepath.Join(root, ".gemini", "antigravity-cli", "brain", sid, ".system_generated", "logs", "transcript_full.jsonl")
	dbPath := filepath.Join(root, ".gemini", "antigravity-cli", "conversations", sid+".db")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		t.Fatal(err)
	}
	line1 := `{"step_index":1,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-20T01:00:00Z","content":"<USER_REQUEST>\nlock test\n</USER_REQUEST>"}` + "\n"
	if err := os.WriteFile(logPath, []byte(line1), 0o600); err != nil {
		t.Fatal(err)
	}

	// Create real SQLite database containing a step_type = 17 ERROR_MESSAGE row.
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE steps (idx INTEGER PRIMARY KEY, step_type INTEGER, step_payload BLOB)`); err != nil {
		t.Fatal(err)
	}
	payload := encodeTestAgyErrorPayload("Locked then unlocked quota error")
	if _, err := db.Exec(`INSERT INTO steps (idx, step_type, step_payload) VALUES (2, 17, ?)`, payload); err != nil {
		t.Fatal(err)
	}

	// Hold a real EXCLUSIVE lock on the SQLite database using a dedicated connection.
	lockConn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockConn.ExecContext(context.Background(), `BEGIN EXCLUSIVE`); err != nil {
		lockConn.Close()
		t.Fatal(err)
	}
	// Pin exact mtime before locked query to ensure size & mtime are identical before/after unlock.
	fiBefore, err := os.Stat(dbPath)
	if err != nil {
		lockConn.Close()
		t.Fatal(err)
	}

	st := &convoState{}
	st.adopt(sid, logPath, "agy", "")
	if _, err := h.srv.readConvoWithCtx(context.Background(), sess, st, true); err != nil {
		lockConn.Close()
		t.Fatalf("readConvoWithCtx: %v", err)
	}

	// 1. Query under EXCLUSIVE lock must exit non-zero (2) and NOT cache failure.
	h.srv.agyMergeDBErrors(context.Background(), sess, st, false)
	if got := execCount.Load(); got != 1 {
		lockConn.Close()
		t.Fatalf("expected 1 python3 exec under lock, got %d", got)
	}
	if code := lastExit.Load(); code == 0 {
		lockConn.Close()
		t.Fatalf("P1-6: python3 script must exit non-zero on SQLite lock, got exit code 0")
	}
	if st.agyDBChecked || !st.agyDBQueriedAt.IsZero() {
		lockConn.Close()
		t.Fatalf("P1-6: failed locked query must not populate cache: checked=%v queriedAt=%v", st.agyDBChecked, st.agyDBQueriedAt)
	}

	// 2. Release EXCLUSIVE lock; keep file size and mtime identical.
	if _, err := lockConn.ExecContext(context.Background(), `ROLLBACK`); err != nil {
		lockConn.Close()
		t.Fatal(err)
	}
	lockConn.Close()
	if err := os.Chtimes(dbPath, fiBefore.ModTime(), fiBefore.ModTime()); err != nil {
		t.Fatal(err)
	}
	fiAfter, err := os.Stat(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if fiAfter.Size() != fiBefore.Size() || !fiAfter.ModTime().Equal(fiBefore.ModTime()) {
		t.Fatalf("test invariant: expected unchanged size/mtime after unlock")
	}

	// 3. Next agyMergeDBErrors call must immediately retry, exit 0, and merge step_type = 17.
	h.srv.agyMergeDBErrors(context.Background(), sess, st, false)
	if got := execCount.Load(); got != 2 {
		t.Fatalf("P1-6: expected immediate retry after lock release: execCount = %d, want 2", got)
	}
	if code := lastExit.Load(); code != 0 {
		t.Fatalf("expected exit code 0 after lock release, got %d", code)
	}
	if !st.agyDBChecked || st.agyDBQueriedAt.IsZero() {
		t.Fatalf("expected cache populated after successful query: checked=%v queriedAt=%v", st.agyDBChecked, st.agyDBQueriedAt)
	}
	var found bool
	for _, e := range st.parser.Since(0) {
		for _, p := range e.Parts {
			if p.Trouble != nil && strings.Contains(p.Trouble.Text, "Locked then unlocked quota error") {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("P1-6: expected step_type=17 error to appear immediately after lock release, entries=%+v", st.parser.Since(0))
	}
}
