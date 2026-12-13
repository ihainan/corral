package web

import (
	"sync"
	"time"

	"github.com/ihainan/corral/internal/convo"
)

const (
	codexScreenTTL     = 10 * time.Minute
	maxCodexScreenKeys = 256
)

type codexScreenEntry struct {
	screen string
	at     time.Time
}

// codexScreenStore remembers recently served Codex prompt screens keyed by
// (sessionID, pane, digest) so replying after a pane resize (same prompt drawn
// at a different column width, same cursor row) succeeds instead of being
// rejected with screen_changed. Bounded by maxCodexScreenKeys and codexScreenTTL.
type codexScreenStore struct {
	mu sync.Mutex
	m  map[string]codexScreenEntry
}

func (s *codexScreenStore) remember(key, screen string) {
	s.rememberAt(key, screen, time.Now())
}

func (s *codexScreenStore) rememberAt(key, screen string, now time.Time) {
	if s == nil || key == "" || screen == "" {
		return
	}
	if _, ok := convo.ParseChoiceMenuFor("codex", screen); !ok {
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
		}
	}
	s.m[key] = codexScreenEntry{screen: screen, at: now}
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

func (s *codexScreenStore) getAt(key string, now time.Time) (string, bool) {
	if s == nil || key == "" {
		return "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.m[key]
	if !ok {
		return "", false
	}
	if now.Sub(e.at) > codexScreenTTL {
		delete(s.m, key)
		return "", false
	}
	return e.screen, true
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
// (whitespace-insensitive across terminal wraps, strict on option count,
// numbers, non-whitespace text, and cursor position) as the screen remembered
// under key.
func (s *codexScreenStore) matchesResize(key, liveScreen string) bool {
	return s.matchesResizeAt(key, liveScreen, time.Now())
}

func (s *codexScreenStore) matchesResizeAt(key, liveScreen string, now time.Time) bool {
	prev, ok := s.getAt(key, now)
	if !ok {
		return false
	}
	if !convo.MenuPromptSameFor("codex", prev, liveScreen) {
		return false
	}
	return codexCursorSame(prev, liveScreen)
}
