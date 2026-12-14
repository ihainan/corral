package web

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/term"
)

const (
	codexScreenTTL     = 10 * time.Minute
	maxCodexScreenKeys = 256
)

type codexScreenEntry struct {
	screen  string
	cols    int
	callID  string
	paneKey string
	at      time.Time
}

func sessionCols(sess *term.Session) int {
	if sess == nil {
		return 0
	}
	if info := sess.Info(); info.Cols > 0 {
		return info.Cols
	}
	return 0
}

func codexPaneKey(sessionID, pane string) string {
	return sessionID + "\x00" + pane
}

// codexScreenStore remembers recently served Codex prompt screens keyed by
// (sessionID, pane, digest) and bound to a verified pending rollout-log
// call_id. Replying after a pane resize (same prompt drawn at a different
// column width, same cursor row) succeeds ONLY when the remembered screen and
// the live rollout log share the exact same still-pending call_id. When no
// call_id is known (e.g. rollout log unreadable), nothing is remembered and
// callers fall back to strict exact-digest matching.
type codexScreenStore struct {
	mu sync.Mutex
	m  map[string]codexScreenEntry
}

func (s *codexScreenStore) remember(key, paneKey, screen string, cols int, callID string) {
	s.rememberAt(key, paneKey, screen, cols, callID, time.Now())
}

func (s *codexScreenStore) rememberAt(key, paneKey, screen string, cols int, callID string, now time.Time) {
	callID = strings.TrimSpace(callID)
	if s == nil || key == "" || screen == "" || callID == "" {
		return
	}
	if _, ok := convo.ParseChoiceMenuForWithCols("codex", screen, cols); !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = make(map[string]codexScreenEntry)
	}
	for k, e := range s.m {
		if now.Sub(e.at) > codexScreenTTL {
			delete(s.m, k)
			continue
		}
		// Drop any older remembered screens for the same pane that belonged to
		// a previous call_id so stale cards can never match once a new call is
		// active.
		if paneKey != "" && e.paneKey == paneKey && e.callID != callID {
			delete(s.m, k)
		}
	}
	s.m[key] = codexScreenEntry{screen: screen, cols: cols, callID: callID, paneKey: paneKey, at: now}
	for len(s.m) > maxCodexScreenKeys {
		var oldestKey string
		var oldestAt time.Time
		first := true
		for k, e := range s.m {
			if first || e.at.Before(oldestAt) {
				oldestKey = k
				oldestAt = e.at
				first = false
			}
		}
		if oldestKey != "" {
			delete(s.m, oldestKey)
		} else {
			break
		}
	}
}

func (s *codexScreenStore) invalidateCall(paneKey, callID string) {
	callID = strings.TrimSpace(callID)
	if s == nil || (paneKey == "" && callID == "") {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, e := range s.m {
		if (paneKey == "" || e.paneKey == paneKey) && (callID == "" || e.callID == callID) {
			delete(s.m, k)
		}
	}
}

func (s *codexScreenStore) invalidatePane(paneKey string) {
	if s == nil || paneKey == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, e := range s.m {
		if e.paneKey == paneKey {
			delete(s.m, k)
		}
	}
}

func (s *codexScreenStore) invalidateKey(key string) {
	if s == nil || key == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, key)
}

func (s *codexScreenStore) getAt(key string, now time.Time) (codexScreenEntry, bool) {
	if s == nil || key == "" {
		return codexScreenEntry{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.m[key]
	if !ok {
		return codexScreenEntry{}, false
	}
	if now.Sub(e.at) > codexScreenTTL {
		delete(s.m, key)
		return codexScreenEntry{}, false
	}
	return e, true
}

func codexCursorSame(prevScreen, liveScreen string) bool {
	m1, ok1 := convo.ParseChoiceMenuFor("codex", prevScreen)
	m2, ok2 := convo.ParseChoiceMenuFor("codex", liveScreen)
	if !ok1 || !ok2 || m1.Selected < 0 || m1.Selected >= len(m1.Options) ||
		m2.Selected < 0 || m2.Selected >= len(m2.Options) {
		return false
	}
	return m1.Selected == m2.Selected && m1.Options[m1.Selected].Number == m2.Options[m2.Selected].Number
}

// matchesResize reports whether liveScreen renders the exact same Codex prompt
// (wrap-point-only whitespace tolerance, strict on option count, numbers,
// in-line whitespace, and cursor position) as the screen remembered under key,
// AND both the remembered entry and the live rollout log are bound to the
// exact same still-pending call_id.
func (s *codexScreenStore) matchesResize(key, liveScreen string, liveCols int, wantCallID, liveCallID string) bool {
	return s.matchesResizeAt(key, liveScreen, liveCols, wantCallID, liveCallID, time.Now())
}

func (s *codexScreenStore) matchesResizeAt(key, liveScreen string, liveCols int, wantCallID, liveCallID string, now time.Time) bool {
	wantCallID = strings.TrimSpace(wantCallID)
	liveCallID = strings.TrimSpace(liveCallID)
	if wantCallID == "" || liveCallID == "" || wantCallID != liveCallID {
		return false
	}
	e, ok := s.getAt(key, now)
	if !ok {
		return false
	}
	if e.callID == "" || e.callID != wantCallID {
		s.invalidateKey(key)
		return false
	}
	if !convo.MenuPromptSameFor("codex", e.screen, e.cols, liveScreen, liveCols) {
		return false
	}
	return codexCursorSame(e.screen, liveScreen)
}

var codexQuestionHeaderRe = regexp.MustCompile(`(?m)^[ \t]*Questions?[ \t]+(\d+)/(\d+)\b`)

// codexDedupStateHash returns a stable per-prompt-step deduplication token for
// Codex replies so a second tab submitting for the same (pane, call_id) is
// refused even if the pane was resized between renders, while multi-step
// request_user_input navigation (arrow step -> text submit -> next question)
// remains allowed.
func codexDedupStateHash(screen string, keys []string, text string) string {
	isSubmit := text != "" || keysHasEnter(keys) || convo.KeysHaveDigit(keys) || (len(keys) == 1 && (keys[0] == "esc" || keys[0] == "Escape"))
	stepKind := "submit"
	if !isSubmit {
		curNum := 0
		if m, ok := convo.ParseChoiceMenuFor("codex", screen); ok && m.Selected >= 0 && m.Selected < len(m.Options) {
			curNum = m.Options[m.Selected].Number
		}
		stepKind = "nav:" + strconv.Itoa(curNum)
	}
	if m := codexQuestionHeaderRe.FindStringSubmatch(screen); m != nil {
		return "codex-q:" + m[1] + "/" + m[2] + ":" + stepKind
	}
	return "codex:" + stepKind
}

// codexInstanceLogHook allows unit tests to supply rollout log bytes for a
// Codex pane without spawning an SSH command.
var (
	codexInstanceLogMu   sync.RWMutex
	codexInstanceLogHook func(ctx context.Context, sess *term.Session, pane, logPath string) ([]byte, bool)
)

func (s *Server) readCodexInstanceLogTail(ctx context.Context, sess *term.Session, pane, logPath string) ([]byte, bool) {
	codexInstanceLogMu.RLock()
	hook := codexInstanceLogHook
	codexInstanceLogMu.RUnlock()
	if hook != nil {
		return hook(ctx, sess, pane, logPath)
	}
	return s.readClaudeInstanceLogTail(ctx, sess, logPath)
}

func (s *Server) resolveCodexPendingCall(ctx context.Context, sess *term.Session, pane, logPath string) convo.CodexInstanceMatch {
	raw, ok := s.readCodexInstanceLogTail(ctx, sess, pane, logPath)
	if !ok {
		return convo.CodexInstanceMatch{Status: convo.InstanceLogUnreadable}
	}
	return convo.FindPendingCodexCall(raw)
}

func (s *Server) verifyCodexLiveCall(ctx context.Context, sess *term.Session, pane, logPath, wantCallID string) convo.CodexInstanceMatch {
	raw, ok := s.readCodexInstanceLogTail(ctx, sess, pane, logPath)
	if !ok {
		return convo.CodexInstanceMatch{Status: convo.InstanceLogUnreadable}
	}
	if strings.TrimSpace(wantCallID) != "" {
		return convo.VerifyCodexCallPending(raw, wantCallID)
	}
	return convo.FindPendingCodexCall(raw)
}

func (s *Server) codexLogPathForHerdrPane(ctx context.Context, sess *term.Session, socket, pane string) string {
	codexInstanceLogMu.RLock()
	hasHook := codexInstanceLogHook != nil
	codexInstanceLogMu.RUnlock()
	if hasHook {
		return ""
	}
	if s == nil || sess == nil || socket == "" || pane == "" {
		return ""
	}
	if front := s.codexFront(ctx, sess, socket, pane); front != nil && front.log != "" {
		return front.log
	}
	return ""
}

var codexMenuCursorRe = regexp.MustCompile(`^([ \t]*)›([ \t]+[1-9][.)][ \t])`)

// codexCursorOnlyDiff reports whether screens a and b are byte-for-byte
// identical (modulo steadyScreen blink normalization) once the leading Codex
// menu cursor glyph ("›") on numbered option rows is replaced with a space.
// Used when the rollout log is temporarily unreadable at the final check after
// arrow keys moved the cursor: exact layout/bytes only, no resize tolerance.
func codexCursorOnlyDiff(a, b string) bool {
	norm := func(s string) string {
		clean := strings.TrimRight(strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", ""), " \t\n")
		lines := strings.Split(clean, "\n")
		for i, l := range lines {
			lines[i] = codexMenuCursorRe.ReplaceAllString(l, "${1} ${2}")
		}
		return string(steadyScreen([]byte(strings.Join(lines, "\n"))))
	}
	return norm(a) == norm(b)
}
