package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/ihainan/corral/internal/sftplite"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/term"
)

// Forking: a copy of an agent's conversation taken up in a workspace of its
// own (the original goes on as it was; the project's folder is the same
// one, not copied). Codex's by its own way (`fork <id>`). Claude Code's:
// its log copied as a session of its own and taken up (--resume <copy>):
// all of it, or of it up to the end of one turn (no agent has a way for
// that), up to the next message the person typed — what the log was then,
// a state it was in. (Not --fork-session for all of it: its copy is not
// written till the first message to it, and the page would show nothing
// of it till then.)

var (
	errForkNotFound = errors.New("no such session")
	errForkAt       = errors.New("not a message the person typed")
)

const (
	maxForkCopy = 512 << 20 // (a log's start copied, at most)
	maxForkLine = 1 << 20   // (the line cut before, read to check it)
)

// forkSource finds the log of an agent session on the host, by its id: its
// path and the folder it began in. Not followed: links (find does not).
func claudeForkHeadLimit() int     { return 512 << 10 }
func claudeForkTailLimit() int     { return 64 << 10 }
func claudeForkExtraCwdLimit() int { return 4 << 20 }

// readClaudeLogCwd extracts cwd from the same head+tail window used by the history list.
func readClaudeLogCwd(head, tail []byte) string {
	if _, cwd := readSessionHead(head); cwd != "" {
		return cwd
	}
	if len(tail) > 0 {
		if _, cwd := readSessionHead(tail); cwd != "" {
			return cwd
		}
	}
	return ""
}

// readClaudeLogCwdFrom extracts cwd from head+tail, and if still missing, scans
// forward from headEnd chunk-by-chunk up to +4 MiB for the first complete record
// containing cwd (matching parse_claude_summary).
func readClaudeLogCwdFrom(head, tail []byte, headEnd, fileSize int64, readRange func(off int64, n int) ([]byte, error)) string {
	if cwd := readClaudeLogCwd(head, tail); cwd != "" {
		return cwd
	}
	if readRange == nil || fileSize <= headEnd {
		return ""
	}
	extraLim := headEnd + int64(claudeForkExtraCwdLimit())
	if extraLim > fileSize {
		extraLim = fileSize
	}
	needSync := len(head) == 0 || head[len(head)-1] != '\n'
	var carry []byte
	for pos := headEnd; pos < extraLim; {
		want := 64 << 10
		if rem := extraLim - pos; int64(want) > rem {
			want = int(rem)
		}
		raw, err := readRange(pos, want)
		if err != nil || len(raw) == 0 {
			break
		}
		pos += int64(len(raw))
		if needSync {
			nl := bytes.IndexByte(raw, '\n')
			if nl < 0 {
				continue
			}
			raw = raw[nl+1:]
			needSync = false
		}
		buf := append(carry, raw...)
		if nl := bytes.LastIndexByte(buf, '\n'); nl >= 0 {
			if _, cwd := readSessionHead(buf[:nl+1]); cwd != "" {
				return cwd
			}
			carry = append(carry[:0], buf[nl+1:]...)
			if len(carry) > 512<<10 {
				carry = carry[:0]
				needSync = true
			}
		} else if len(buf) > 512<<10 {
			carry = carry[:0]
			needSync = true
		} else {
			carry = buf
		}
	}
	if len(carry) > 0 {
		if _, cwd := readSessionHead(carry); cwd != "" {
			return cwd
		}
	}
	return ""
}

// pickForkSourcePath selects the newest-mtime absolute log path returned by
// forkFindCommand ("<mtime>\t<path>" per line, with tie-break by line/home
// priority order). Bare "/path" lines remain accepted for compatibility.
func pickForkSourcePath(out []byte) string {
	if bytes.IndexByte(out, '\r') >= 0 {
		return ""
	}
	bestPath := ""
	bestMtime := int64(-2)
	for _, line := range strings.Split(strings.TrimRight(string(out), "\n"), "\n") {
		if line == "" {
			continue
		}
		mtime := int64(-1)
		p := line
		if tab := strings.IndexByte(line, '\t'); tab >= 0 {
			if m, err := strconv.ParseInt(line[:tab], 10, 64); err == nil {
				mtime = m
			}
			p = line[tab+1:]
		}
		if !strings.HasPrefix(p, "/") {
			continue
		}
		if bestPath == "" || mtime > bestMtime {
			bestPath = p
			bestMtime = mtime
		}
	}
	return bestPath
}

func (s *Server) findForkSourcePath(ctx context.Context, sess *term.Session, kind, id string) (string, error) {
	if !sessionUUID.MatchString(id) {
		return "", errForkNotFound
	}
	if kind != "claude" && kind != "codex" {
		return "", errForkNotFound
	}
	res, err := sshx.Exec(ctx, sess.Client(), forkFindCommand(kind, id), 8<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
	if err != nil {
		return "", err
	}
	src := pickForkSourcePath(res.Out)
	if src == "" {
		return "", errForkNotFound
	}
	return src, nil
}

func (s *Server) forkSource(ctx context.Context, sess *term.Session, kind, id string) (src, cwd string, err error) {
	src, err = s.findForkSourcePath(ctx, sess, kind, id)
	if err != nil {
		return "", "", err
	}
	err = s.withSFTP(ctx, sess, convoReadLimit, func(c *sftplite.Client) error {
		n := claudeForkHeadLimit()
		if kind == "codex" {
			n = maxForkLine
		}
		head, err := c.ReadRange(src, 0, n)
		if err != nil {
			return err
		}
		if kind == "claude" {
			var tail []byte
			var fileSize int64
			if _, hc := readSessionHead(head); hc == "" {
				if fi, serr := c.Stat(src); serr == nil {
					fileSize = fi.Size()
					if fileSize > int64(len(head)) {
						tOff := fileSize - int64(claudeForkTailLimit())
						if tOff < int64(len(head)) {
							tOff = int64(len(head))
						}
						if t, terr := c.ReadRange(src, tOff, claudeForkTailLimit()); terr == nil {
							if nl := bytes.IndexByte(t, '\n'); nl >= 0 && tOff > int64(len(head)) {
								t = t[nl+1:]
							}
							tail = t
						}
					}
				}
			}
			cwd = readClaudeLogCwdFrom(head, tail, int64(len(head)), fileSize, func(off int64, n int) ([]byte, error) {
				return c.ReadRange(src, off, n)
			})
			return nil
		}
		line, _, _ := bytes.Cut(head, []byte("\n"))
		var m struct {
			Type    string `json:"type"`
			Payload struct {
				ID  string `json:"id"`
				Cwd string `json:"cwd"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &m) == nil && m.Type == "session_meta" && m.Payload.ID == id {
			cwd = m.Payload.Cwd
		}
		return nil
	})
	if err != nil {
		return "", "", err
	}
	if !strings.HasPrefix(cwd, "/") {
		return "", "", errForkNotFound // (no folder told: not a log of that kind)
	}
	return src, cwd, nil
}

// forkCopy writes the start of Claude Code's log src, up to the line of the
// message at (one the person typed), as a session of its own next to it,
// its id made here: the new id. The line is found on the host (the first
// with that uuid: it is where it was made; a later one names it only as a
// parent, "parentUuid"), read here to check it is such a message.
func (s *Server) forkCopy(ctx context.Context, sess *term.Session, src, from, at string) (string, error) {
	if (at != "" && !sessionUUID.MatchString(at)) || !sessionUUID.MatchString(from) {
		return "", errForkAt
	}
	cutRes, err := sshx.Exec(ctx, sess.Client(), forkCutCommand(src, at), 256, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
	out := cutRes.Out
	if errors.Is(err, sshx.ErrBusy) {
		return "", err
	}
	if err != nil {
		return "", errForkAt
	}
	off, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	if err != nil || off <= 0 {
		return "", errForkAt
	}
	if off > maxForkCopy {
		return "", fmt.Errorf("the conversation up to there is too long to copy (%d MB at most)", maxForkCopy>>20)
	}
	if at != "" {
		err = s.forkCheckAt(ctx, sess, src, off, at)
		if err != nil {
			return "", err
		}
	}
	id := newSessionID()
	dst := src[:strings.LastIndexByte(src, '/')+1] + id + ".jsonl"
	// (Not known to have ended well — the connection lost on the way, say —
	// a copy made is left: removing what is at its path on a guess could
	// remove what is not the gateway's — review588-1. A session of a new
	// id, that much of a log: harmless, if one too many in Claude Code's
	// list of sessions.)
	copyRes, err := sshx.Exec(ctx, sess.Client(), forkCopyCommand(src, dst, off, from, id), 64, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
	out = copyRes.Out
	if errors.Is(err, sshx.ErrBusy) {
		return "", err
	}
	if err != nil || strings.TrimSpace(string(out)) != "ok" {
		return "", errors.New("the conversation could not be copied")
	}
	return id, nil
}

// forkCheckAt: the line at off of log src is the message at, one the
// person typed.
func (s *Server) forkCheckAt(ctx context.Context, sess *term.Session, src string, off int64, at string) error {
	return s.withSFTP(ctx, sess, convoReadLimit, func(c *sftplite.Client) error {
		b, err := c.ReadRange(src, off, maxForkLine)
		if err != nil {
			return err
		}
		line, _, ok := bytes.Cut(b, []byte("\n"))
		if !ok && len(b) >= maxForkLine {
			return errForkAt // (too long to check)
		}
		if !typedMessage(line, at) {
			return errForkAt
		}
		return nil
	})
}

// forkFindCommand: the log of Claude Code's or Codex's session id (a UUID)
// in the host account's own folders, links not followed: its path, for
// each found (at most two).
func forkFindCommand(kind, id string) string {
	if kind == "codex" {
		// (In the account's home, and those its running Codexes were given:
		// one set in a shell's profile, which this command does not read;
		// each by its real path, one home however written — review b2-5.)
		return `nl='
'
homes=''
for raw in "${CODEX_HOME:-}" "$HOME/.codex"; do
  [ -n "$raw" ] || continue
  h=$(cd "$raw" 2>/dev/null && pwd -P) || continue
  case "$nl$homes$nl" in *"$nl$h$nl"*) ;; *) homes="${homes:+$homes$nl}$h";; esac
done
for d in /proc/[0-9]*; do
  [ -O "$d" ] && [ "$(cat "$d/comm" 2>/dev/null)" = codex ] || continue
  h=$(tr '\0' '\n' <"$d/environ" 2>/dev/null | sed -n 's/^CODEX_HOME=//p' | head -n 1)
  [ -n "$h" ] || continue
  h=$(cd "$h" 2>/dev/null && pwd -P) || continue
  case "$nl$homes$nl" in *"$nl$h$nl"*) ;; *) homes="${homes:+$homes$nl}$h";; esac
done
printf '%s\n' "$homes" | grep -v '^$' | head -n 8 | while IFS= read -r h; do find "$h/sessions" -mindepth 4 -maxdepth 4 -type f -name ` + sshx.QuoteShell("rollout-*-"+id+".jsonl") + ` 2>/dev/null; done | head -n 8 | while IFS= read -r p; do [ -n "$p" ] || continue; m=$(stat -c '%Y' "$p" 2>/dev/null || stat -f '%m' "$p" 2>/dev/null || echo 0); printf '%s\t%s\n' "$m" "$p"; done`
	}
	return claudeConfigDirsSh + `claude_cfg_dirs
printf '%s\n' "$cldirs" | grep -v '^$' | head -n 8 | while IFS= read -r h; do find "$h/projects" -mindepth 2 -maxdepth 2 -type f -name ` + sshx.QuoteShell(id+".jsonl") + ` 2>/dev/null; done | head -n 8 | while IFS= read -r p; do [ -n "$p" ] || continue; m=$(stat -c '%Y' "$p" 2>/dev/null || stat -f '%m' "$p" 2>/dev/null || echo 0); printf '%s\t%s\n' "$m" "$p"; done`
}

// forkCutCommand: how many bytes of log src come before the first line
// with uuid at (a UUID); nothing (and failing) where none has it. No at:
// all its whole lines (one being written as it is read, not).
func forkCutCommand(src, at string) string {
	q := sshx.QuoteShell
	if at == "" {
		return `f=` + q(src) + `; n=$(wc -l < "$f") && head -n "$n" "$f" | wc -c`
	}
	return `f=` + q(src) + `; n=$(grep -n -m 1 -F ` + q(`"uuid":"`+at+`"`) + ` "$f" | cut -d: -f1); [ -n "$n" ] && head -n $((n-1)) "$f" | wc -c`
}

// forkCopyCommand writes the first off bytes of src to dst, the session id
// from (a UUID) made id (one) where the lines say it (the same length: the
// copy is off bytes, or it is not taken). Only the account reads it (as
// Claude Code's own); written to a file of its own made anew (mktemp: no
// link followed, none there before), put in place only where nothing is
// (ln: not over one), nothing left half written. "ok" once it is there.
func forkCopyCommand(src, dst string, off int64, from, id string) string {
	q := sshx.QuoteShell
	n := strconv.FormatInt(off, 10)
	return `umask 077; d=` + q(dst) + `; { [ -e "$d" ] || [ -L "$d" ]; } && exit 3; ` +
		`t=; trap 'rm -f "$t"' EXIT; trap 'exit 1' HUP INT TERM; t=$(mktemp "$d.XXXXXX") || exit 1; ` +
		`head -c ` + n + ` ` + q(src) + ` | sed ` + q(`s/"sessionId":"`+from+`"/"sessionId":"`+id+`"/g`) + ` > "$t" && ` +
		`[ "$(wc -c < "$t")" -eq ` + n + ` ] && ln "$t" "$d" && [ "$t" -ef "$d" ] && echo ok`
}

// dropForkCopy removes a copy forkCopy made, for an agent that did not
// start on it.
func (s *Server) dropForkCopy(sess *term.Session, src, id string) {
	if !sessionUUID.MatchString(id) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, _ = sshx.Exec(ctx, sess.Client(), forkDropCommand(src[:strings.LastIndexByte(src, '/')+1]+id+".jsonl"), 64, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
}

// forkDropCommand removes a copy forkCopyCommand made.
func forkDropCommand(copy string) string {
	return `rm -f ` + sshx.QuoteShell(copy)
}

// typedMessage: line is Claude Code's record of a message the person typed,
// of uuid at (not a tool's result, not one of its own notes), or of a slash
// command they ran (the conversation view shows it as theirs).
func typedMessage(line []byte, at string) bool {
	var r struct {
		Type        string `json:"type"`
		Subtype     string `json:"subtype"`
		UUID        string `json:"uuid"`
		IsMeta      bool   `json:"isMeta"`
		IsSidechain bool   `json:"isSidechain"`
		Message     struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &r) != nil || r.UUID != at || r.IsSidechain {
		return false
	}
	if r.Type == "system" && r.Subtype == "local_command" {
		return true
	}
	if r.Type != "user" || r.IsMeta || r.Message.Role != "user" {
		return false
	}
	var blocks []struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(r.Message.Content, &blocks) == nil {
		for _, b := range blocks {
			if b.Type == "tool_result" {
				return false
			}
		}
	}
	return true
}

func newSessionID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
