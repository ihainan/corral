package web

import (
	"context"
	"encoding/json"
	"sync"
	"time"
)

// notifyPrefs holds all server-evaluated notification preferences for one user,
// read in a single UserSettings lookup and cached briefly in memory (invalidated
// immediately on PATCH /api/me/settings).
type notifyPrefs struct {
	NotifyNeeds         bool
	NotifyFailed        bool
	NotifyDone          bool
	NotifyDoneSound     bool
	NotifySubagents     string // "needs" | "all" | "off"
	NotifySubagentDelay int    // 0 | 30 | 60 | 120 (seconds)
	NotifyBells         bool
	NotifyTitleOnly     bool
	Lang                string // "zh-CN" | "en" | "" (unset -> fallback to site default)
}

func defaultNotifyPrefs() notifyPrefs {
	return notifyPrefs{
		NotifyNeeds:         true,
		NotifyFailed:        true,
		NotifyDone:          true,
		NotifyDoneSound:     false,
		NotifySubagents:     "needs",
		NotifySubagentDelay: 30,
		NotifyBells:         true,
		NotifyTitleOnly:     false,
	}
}

func parseNotifyPrefs(raw string) notifyPrefs {
	p := defaultNotifyPrefs()
	if raw == "" {
		return p
	}
	var j struct {
		NotifyNeeds         *bool   `json:"notifyNeeds"`
		NotifyFailed        *bool   `json:"notifyFailed"`
		NotifyDone          *bool   `json:"notifyDone"`
		NotifyDoneSound     *bool   `json:"notifyDoneSound"`
		NotifySubagents     *string `json:"notifySubagents"`
		NotifySubagentDelay *int    `json:"notifySubagentDelay"`
		NotifyBells         *bool   `json:"notifyBells"`
		NotifyTitleOnly     *bool   `json:"notifyTitleOnly"`
		Lang                *string `json:"lang"`
	}
	if json.Unmarshal([]byte(raw), &j) != nil {
		// Fail closed on malformed settings JSON so privacy mode is never downgraded.
		p.NotifyTitleOnly = true
		return p
	}
	if j.NotifyNeeds != nil {
		p.NotifyNeeds = *j.NotifyNeeds
	}
	if j.NotifyFailed != nil {
		p.NotifyFailed = *j.NotifyFailed
	}
	if j.NotifyDone != nil {
		p.NotifyDone = *j.NotifyDone
	}
	if j.NotifyDoneSound != nil {
		p.NotifyDoneSound = *j.NotifyDoneSound
	}
	if j.NotifySubagents != nil {
		switch *j.NotifySubagents {
		case "needs", "all", "off":
			p.NotifySubagents = *j.NotifySubagents
		}
	}
	if j.NotifySubagentDelay != nil {
		switch *j.NotifySubagentDelay {
		case 0, 30, 60, 120:
			p.NotifySubagentDelay = *j.NotifySubagentDelay
		}
	}
	if j.NotifyBells != nil {
		p.NotifyBells = *j.NotifyBells
	}
	if j.NotifyTitleOnly != nil {
		p.NotifyTitleOnly = *j.NotifyTitleOnly
	}
	if j.Lang != nil {
		switch *j.Lang {
		case "zh-CN", "en":
			p.Lang = *j.Lang
		}
	}
	return p
}

const notifyPrefsTTL = 30 * time.Second

type cachedNotifyPrefs struct {
	prefs notifyPrefs
	at    time.Time
}

type notifyPrefsCache struct {
	mu    sync.RWMutex
	items map[int64]cachedNotifyPrefs
	gen   map[int64]uint64
}

func (c *notifyPrefsCache) get(userID int64, now time.Time) (notifyPrefs, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if entry, ok := c.items[userID]; ok && now.Sub(entry.at) < notifyPrefsTTL {
		return entry.prefs, true
	}
	return notifyPrefs{}, false
}

// peek returns the cached preferences without touching the store (safe under
// leaf-lock constraints such as Notifier.SetBadges).
func (c *notifyPrefsCache) peek(userID int64) (notifyPrefs, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if entry, ok := c.items[userID]; ok {
		return entry.prefs, true
	}
	return notifyPrefs{}, false
}

func (c *notifyPrefsCache) currentGen(userID int64) uint64 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.gen[userID]
}

func (c *notifyPrefsCache) put(userID int64, gen uint64, p notifyPrefs, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gen[userID] != gen {
		// Invalidated while reading from the store; do not populate stale data.
		return
	}
	if c.items == nil {
		c.items = map[int64]cachedNotifyPrefs{}
	}
	if len(c.items) > 2048 {
		for k, v := range c.items {
			if now.Sub(v.at) >= notifyPrefsTTL {
				delete(c.items, k)
			}
		}
	}
	c.items[userID] = cachedNotifyPrefs{prefs: p, at: now}
}

func (c *notifyPrefsCache) invalidate(userID int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gen == nil {
		c.gen = map[int64]uint64{}
	}
	c.gen[userID]++
	delete(c.items, userID)
}

func (s *Server) notifyPrefs(userID int64) notifyPrefs {
	if s == nil || s.store == nil || userID <= 0 {
		return defaultNotifyPrefs()
	}
	now := time.Now()
	if p, ok := s.notifyPrefsCache.get(userID, now); ok {
		return p
	}
	gen := s.notifyPrefsCache.currentGen(userID)
	raw, err := s.store.UserSettings(context.Background(), userID)
	if err != nil {
		// Fail closed for privacy when preferences cannot be read.
		p := defaultNotifyPrefs()
		p.NotifyTitleOnly = true
		return p
	}
	p := parseNotifyPrefs(raw)
	s.notifyPrefsCache.put(userID, gen, p, now)
	return p
}

// notifyPrefsPeek returns cached notification preferences without doing DB I/O.
func (s *Server) notifyPrefsPeek(userID int64) notifyPrefs {
	if s == nil || userID <= 0 {
		return defaultNotifyPrefs()
	}
	if p, ok := s.notifyPrefsCache.peek(userID); ok {
		return p
	}
	return defaultNotifyPrefs()
}

func (s *Server) invalidateNotifyPrefs(userID int64) {
	if s == nil || userID <= 0 {
		return
	}
	s.notifyPrefsCache.invalidate(userID)
}

// allowsNeeds reports whether user notification preferences allow sending a
// "needs you" (blocked) alert for an agent (top-level or subagent).
func (p notifyPrefs) allowsNeeds(isSubagent bool) bool {
	return p.NotifyNeeds && !(isSubagent && p.NotifySubagents == "off")
}

// canSendNeedsAlert evaluates the shared "needs you" delivery conditions used
// by both the terminal herdr watcher path (onHerdrTransition / alertWaiting)
// and the corrald offline notification path:
//   - server is open,
//   - user is not actively watching the agent (watched == false),
//   - notifyNeeds is enabled, and
//   - for subagents, notifySubagents is not "off".
//
// Returns the evaluated notifyPrefs alongside the decision so callers that also
// need NotifySubagentDelay avoid a second lookup.
func (s *Server) canSendNeedsAlert(userID int64, isSubagent, watched bool) (notifyPrefs, bool) {
	if s == nil || s.closed.Load() || watched {
		return notifyPrefs{}, false
	}
	prefs := s.notifyPrefs(userID)
	if !prefs.allowsNeeds(isSubagent) {
		return prefs, false
	}
	return prefs, true
}
