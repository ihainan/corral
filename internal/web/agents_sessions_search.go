package web

import (
	"bytes"
	"container/list"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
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
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Dir       string `json:"dir"`
	Repo      string `json:"repo,omitempty"`
	Worktree  string `json:"worktree,omitempty"`
	Modified  int64  `json:"modified"`
	Title     string `json:"title,omitempty"`
	First     string `json:"first,omitempty"`
	Last      string `json:"last,omitempty"`
	Snippet   string `json:"snippet,omitempty"`
	Auto      bool   `json:"auto,omitempty"`
	LongFirst bool   `json:"long_first,omitempty"`
}

// agentHistoryProject represents a repository/directory option for filtering
// historical conversations, with linked git worktrees grouped under their repo.
type agentHistoryProject struct {
	Path         string `json:"path"`
	Name         string `json:"name"`
	LastModified int64  `json:"last_modified"`
}

type agentHistoryCursor struct {
	MS     int64  `json:"ms"`
	Kind   string `json:"k"`
	ID     string `json:"id"`
	Oldest int64  `json:"old,omitempty"`
}

func encodeAgentHistoryCursor(c agentHistoryCursor) string {
	b, err := json.Marshal(c)
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeAgentHistoryCursor(s string) (agentHistoryCursor, bool) {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 1024 {
		return agentHistoryCursor{}, false
	}
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return agentHistoryCursor{}, false
	}
	var c agentHistoryCursor
	if err := json.Unmarshal(b, &c); err != nil {
		return agentHistoryCursor{}, false
	}
	if c.MS < 0 || c.Oldest < 0 {
		return agentHistoryCursor{}, false
	}
	if c.Kind != "" && !isSearchAgentKind(c.Kind) {
		return agentHistoryCursor{}, false
	}
	return c, true
}

// afterCursor returns true when (ms, kind, id) comes strictly AFTER cursor c in
// deterministic descending-time order: (-ms, kind, id).
func afterCursor(ms int64, kind, id string, c *agentHistoryCursor) bool {
	if c == nil {
		return true
	}
	if ms != c.MS {
		return ms < c.MS
	}
	if kind != c.Kind {
		return kind > c.Kind
	}
	return id > c.ID
}

// atOrBeforeKey returns true when (ms, kind, id) is at or before (wMS, wKind, wID)
// in descending-time order (-ms, kind, id).
func atOrBeforeKey(ms int64, kind, id string, wMS int64, wKind, wID string) bool {
	if ms != wMS {
		return ms > wMS
	}
	if kind != wKind {
		return kind < wKind
	}
	return id <= wID
}

// --- Gateway per-(user, host) LRU cache for parsed Claude file summaries ---

const (
	agentHistoryCacheMaxGlobal  = 8192
	agentHistoryCacheMaxPerHost = 4096
	agentHistoryCacheTTL        = 20 * time.Minute
	agentHistoryListOutMax      = 384 << 10
	agentHistoryDefaultLimit    = 40
	agentHistoryMaxLimit        = 100
)

type agentHistoryScopeKey struct {
	UserID int64
	HostID int64
}

type agentHistoryCacheKey struct {
	UserID int64
	HostID int64
	Path   string
}

type claudeCachedSummary struct {
	Path      string
	Size      int64
	MTimeNS   int64
	ID        string
	Dir       string
	Repo      string
	Worktree  string
	Modified  int64
	Title     string
	First     string
	Last      string
	Auto      bool
	LongFirst bool
	StoredAt  time.Time
}

type agentHistoryCache struct {
	mu      sync.Mutex
	lru     *list.List
	items   map[agentHistoryCacheKey]*list.Element
	byScope map[agentHistoryScopeKey]map[string]*list.Element
}

func (c *agentHistoryCache) initLocked() {
	if c.lru == nil {
		c.lru = list.New()
		c.items = make(map[agentHistoryCacheKey]*list.Element)
		c.byScope = make(map[agentHistoryScopeKey]map[string]*list.Element)
	}
}

func (c *agentHistoryCache) removeElemLocked(el *list.Element) {
	ent := el.Value.(*agentHistoryCacheEntry)
	c.lru.Remove(el)
	delete(c.items, ent.key)
	sk := agentHistoryScopeKey{UserID: ent.key.UserID, HostID: ent.key.HostID}
	if m := c.byScope[sk]; m != nil {
		delete(m, ent.key.Path)
		if len(m) == 0 {
			delete(c.byScope, sk)
		}
	}
}

type agentHistoryCacheEntry struct {
	key agentHistoryCacheKey
	val claudeCachedSummary
}

func (c *agentHistoryCache) snapshot(userID, hostID int64, now time.Time) []claudeCachedSummary {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.initLocked()
	sk := agentHistoryScopeKey{UserID: userID, HostID: hostID}
	m := c.byScope[sk]
	if len(m) == 0 {
		return nil
	}
	out := make([]claudeCachedSummary, 0, len(m))
	for _, el := range m {
		ent := el.Value.(*agentHistoryCacheEntry)
		if now.Sub(ent.val.StoredAt) > agentHistoryCacheTTL {
			c.removeElemLocked(el)
			continue
		}
		out = append(out, ent.val)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Modified != out[j].Modified {
			return out[i].Modified > out[j].Modified
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (c *agentHistoryCache) update(userID, hostID int64, gonePaths []string, added []claudeCachedSummary, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.initLocked()
	sk := agentHistoryScopeKey{UserID: userID, HostID: hostID}
	for _, p := range gonePaths {
		k := agentHistoryCacheKey{UserID: userID, HostID: hostID, Path: p}
		if el := c.items[k]; el != nil {
			c.removeElemLocked(el)
		}
	}
	for _, item := range added {
		if item.Path == "" {
			continue
		}
		item.StoredAt = now
		k := agentHistoryCacheKey{UserID: userID, HostID: hostID, Path: item.Path}
		if el := c.items[k]; el != nil {
			el.Value.(*agentHistoryCacheEntry).val = item
			c.lru.MoveToFront(el)
			continue
		}
		el := c.lru.PushFront(&agentHistoryCacheEntry{key: k, val: item})
		c.items[k] = el
		if c.byScope[sk] == nil {
			c.byScope[sk] = make(map[string]*list.Element)
		}
		c.byScope[sk][item.Path] = el
	}
	// Enforce per-scope cap.
	if m := c.byScope[sk]; len(m) > agentHistoryCacheMaxPerHost {
		for el := c.lru.Back(); el != nil && len(m) > agentHistoryCacheMaxPerHost; {
			prev := el.Prev()
			ent := el.Value.(*agentHistoryCacheEntry)
			if ent.key.UserID == userID && ent.key.HostID == hostID {
				c.removeElemLocked(el)
			}
			el = prev
		}
	}
	// Enforce global cap.
	for c.lru.Len() > agentHistoryCacheMaxGlobal {
		if back := c.lru.Back(); back != nil {
			c.removeElemLocked(back)
		}
	}
}

// isSearchAgentKind reports whether kind is one of the 5 resumable agent kinds
// (claude, codex, opencode, agy, devin — pi is excluded).
func isSearchAgentKind(kind string) bool {
	return agentKinds[kind]
}

// agentSessionsListParams is serialized as JSON and passed as a single quoted
// positional argument to the read-only Python list script.
type agentSessionsListParams struct {
	Query       string              `json:"q,omitempty"`
	Kinds       []string            `json:"kinds,omitempty"`
	Dirs        []string            `json:"dirs,omitempty"`
	Project     string              `json:"project,omitempty"`
	Since       int64               `json:"since,omitempty"`
	Until       int64               `json:"until,omitempty"`
	Auto        bool                `json:"auto,omitempty"`
	Limit       int                 `json:"limit,omitempty"`
	Cursor      *agentHistoryCursor `json:"cursor,omitempty"`
	UseCache    bool                `json:"cache,omitempty"`
	SoftSec     float64             `json:"soft_sec,omitempty"`
	MaxOutBytes int                 `json:"max_out,omitempty"`
}

func parseKindsParam(raw []string) ([]string, bool) {
	var out []string
	seen := make(map[string]struct{}, 5)
	for _, r := range raw {
		for _, part := range strings.Split(r, ",") {
			k := strings.TrimSpace(part)
			if k == "" || k == "all" {
				continue
			}
			if !isSearchAgentKind(k) {
				return nil, false
			}
			if _, dup := seen[k]; !dup {
				seen[k] = struct{}{}
				out = append(out, k)
			}
		}
	}
	return out, true
}

func parseTimeBoundParam(raw string) (int64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, true
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil || v < 0 {
		return 0, false
	}
	if v > 0 && v < 1e12 {
		v *= 1000
	}
	return v, true
}

// GET /api/sessions/{id}/agent-sessions?q=…&kind=…&project=…&dir=…&since=…&until=…&auto=0|1&cursor=…&limit=40
func (s *Server) apiAgentSessions(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.runningSession(w, r)
	if !ok {
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if len([]rune(q)) > 120 {
		q = string([]rune(q)[:120])
	}
	kinds, kindsOK := parseKindsParam(r.URL.Query()["kind"])
	if !kindsOK {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid agent kind")
		return
	}
	var cleanDirs []string
	seenDirs := make(map[string]struct{})
	for _, raw := range r.URL.Query()["dir"] {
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
	project := strings.TrimSpace(r.URL.Query().Get("project"))
	if project != "" {
		var projOK bool
		project, projOK = agentDir(project)
		if !projOK {
			writeErrorExtra(w, http.StatusBadRequest, "bad_folder", "a folder's full path (or one under ~/) is required", map[string]any{"reason": "format"})
			return
		}
	}
	sinceMS, ok1 := parseTimeBoundParam(r.URL.Query().Get("since"))
	untilMS, ok2 := parseTimeBoundParam(r.URL.Query().Get("until"))
	if !ok1 || !ok2 {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid time range")
		return
	}
	autoOnly := r.URL.Query().Get("auto") == "1" || r.URL.Query().Get("auto") == "true"
	limit := agentHistoryDefaultLimit
	if rawLim := strings.TrimSpace(r.URL.Query().Get("limit")); rawLim != "" {
		v, err := strconv.Atoi(rawLim)
		if err != nil || v < 1 {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid limit")
			return
		}
		if v > agentHistoryMaxLimit {
			v = agentHistoryMaxLimit
		}
		limit = v
	}
	var cursor *agentHistoryCursor
	if rawCur := strings.TrimSpace(r.URL.Query().Get("cursor")); rawCur != "" {
		c, valid := decodeAgentHistoryCursor(rawCur)
		if !valid {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid cursor")
			return
		}
		cursor = &c
	}

	userID := currentUser(r).ID
	hostID := sess.HostID
	now := time.Now()
	cachedClaude := s.agentHistCache.snapshot(userID, hostID, now)

	// Build compact stdin manifest of cached Claude entries: "idx\tsize\tmtime_ns\tpath\n"
	var stdinBuf bytes.Buffer
	for i, item := range cachedClaude {
		stdinBuf.WriteString(strconv.Itoa(i))
		stdinBuf.WriteByte('\t')
		stdinBuf.WriteString(strconv.FormatInt(item.Size, 10))
		stdinBuf.WriteByte('\t')
		stdinBuf.WriteString(strconv.FormatInt(item.MTimeNS, 10))
		stdinBuf.WriteByte('\t')
		stdinBuf.WriteString(item.Path)
		stdinBuf.WriteByte('\n')
	}

	params := agentSessionsListParams{
		Query:       q,
		Kinds:       kinds,
		Dirs:        cleanDirs,
		Project:     project,
		Since:       sinceMS,
		Until:       untilMS,
		Auto:        autoOnly,
		Limit:       limit,
		Cursor:      cursor,
		UseCache:    true,
		SoftSec:     4.6,
		MaxOutBytes: 340 << 10,
	}

	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	res, err := sshx.Exec(ctx, sess.Client(), agentSessionsListCommand(params), agentHistoryListOutMax, sshx.ExecOptions{
		Stdin:       bytes.NewReader(stdinBuf.Bytes()),
		Interactive: true,
		AwaitSlot:   2 * time.Second,
	})
	if errors.Is(err, sshx.ErrBusy) {
		writeSSHChannelsBusy(w)
		return
	}
	if err != nil {
		writeError(w, http.StatusBadGateway, "host_error", "the host's session list could not be read")
		return
	}

	resp, errCode, parseErr := s.mergeAgentSessionsListResponse(userID, hostID, cachedClaude, params, res.Out, now)
	if errCode == "no_python3" {
		writeError(w, http.StatusUnprocessableEntity, "no_python3", "python3 is not installed on this host")
		return
	}
	if parseErr != nil {
		writeError(w, http.StatusBadGateway, "parse_failed", "the host's session list could not be parsed")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

type agentSessionsListResponse struct {
	Sessions  []agentOldSession     `json:"sessions"`
	Next      string                `json:"next,omitempty"`
	More      bool                  `json:"more"`
	Checked   int                   `json:"checked"`
	Oldest    int64                 `json:"oldest,omitempty"`
	AutoCount int                   `json:"auto_count"`
	Projects  []agentHistoryProject `json:"projects,omitempty"`
	Warnings  []agentSessionWarning `json:"warnings,omitempty"`
}

type rawClaudeNew struct {
	Path      string `json:"p"`
	Size      int64  `json:"sz"`
	MTimeNS   int64  `json:"mt"`
	ID        string `json:"id"`
	Dir       string `json:"d"`
	Repo      string `json:"rp,omitempty"`
	Worktree  string `json:"wt,omitempty"`
	MS        int64  `json:"ms"`
	Title     string `json:"t,omitempty"`
	First     string `json:"f,omitempty"`
	Last      string `json:"l,omitempty"`
	Snippet   string `json:"sn,omitempty"`
	Auto      bool   `json:"a,omitempty"`
	LongFirst bool   `json:"lf,omitempty"`
}

type rawListEnvelope struct {
	Error          string                `json:"error"`
	Sessions       []rawAgentOldSession  `json:"sessions"`
	SQLiteSessions []rawAgentOldSession  `json:"sqlite_sessions"`
	ClaudeNew      []rawClaudeNew        `json:"claude_new"`
	ClaudeGone     []int                 `json:"claude_gone"`
	ClaudeStopMS   int64                 `json:"claude_stop_ms"`
	ClaudeStopID   string                `json:"claude_stop_id"`
	ClaudeMore     bool                  `json:"claude_more"`
	SQLiteMore     bool                  `json:"sqlite_more"`
	Oldest         int64                 `json:"oldest"`
	SQLiteAuto     int                   `json:"sqlite_auto_count"`
	AutoCount      int                   `json:"auto_count"`
	More           bool                  `json:"more"`
	Next           string                `json:"next"`
	Projects       []agentHistoryProject `json:"projects"`
	Warnings       []agentSessionWarning `json:"warnings"`
}

func (s *Server) mergeAgentSessionsListResponse(
	userID, hostID int64,
	cachedClaude []claudeCachedSummary,
	params agentSessionsListParams,
	out []byte,
	now time.Time,
) (agentSessionsListResponse, string, error) {
	trimmed := strings.TrimSpace(string(out))
	if trimmed == "" {
		return agentSessionsListResponse{}, "", errors.New("empty session search output")
	}
	var env rawListEnvelope
	if err := json.Unmarshal([]byte(trimmed), &env); err != nil {
		return agentSessionsListResponse{}, "", err
	}
	if env.Error == "no_python3" {
		return agentSessionsListResponse{}, "no_python3", nil
	}
	if env.Error != "" {
		return agentSessionsListResponse{}, env.Error, errors.New(env.Error)
	}

	warnings := filterAgentWarnings(env.Warnings)
	wantClaude := len(params.Kinds) == 0
	for _, k := range params.Kinds {
		if k == "claude" {
			wantClaude = true
			break
		}
	}

	// Update gateway cache for Claude files.
	goneSet := make(map[int]struct{}, len(env.ClaudeGone))
	gonePaths := make([]string, 0, len(env.ClaudeGone))
	for _, idx := range env.ClaudeGone {
		if idx >= 0 && idx < len(cachedClaude) {
			goneSet[idx] = struct{}{}
			gonePaths = append(gonePaths, cachedClaude[idx].Path)
		}
	}
	added := make([]claudeCachedSummary, 0, len(env.ClaudeNew))
	newByPath := make(map[string]claudeCachedSummary, len(env.ClaudeNew))
	newSnippets := make(map[string]string)
	for _, cn := range env.ClaudeNew {
		if !sessionUUID.MatchString(cn.ID) {
			continue
		}
		d, ok := agentDir(cn.Dir)
		if !ok {
			continue
		}
		repo := cn.Repo
		if repo != "" {
			if cleanRepo, rok := agentDir(repo); rok {
				repo = cleanRepo
			} else {
				repo = d
			}
		} else {
			repo = d
		}
		ent := claudeCachedSummary{
			Path:      cn.Path,
			Size:      cn.Size,
			MTimeNS:   cn.MTimeNS,
			ID:        cn.ID,
			Dir:       d,
			Repo:      repo,
			Worktree:  clipText(strings.TrimSpace(cn.Worktree), 120),
			Modified:  cn.MS,
			Title:     clipText(strings.TrimSpace(cn.Title), 120),
			First:     clipText(strings.TrimSpace(cn.First), 200),
			Last:      clipText(strings.TrimSpace(cn.Last), 200),
			Auto:      cn.Auto,
			LongFirst: cn.LongFirst,
			StoredAt:  now,
		}
		if sn := clipText(strings.TrimSpace(cn.Snippet), 200); sn != "" {
			newSnippets[cn.ID] = sn
		}
		added = append(added, ent)
		newByPath[ent.Path] = ent
	}
	if wantClaude {
		s.agentHistCache.update(userID, hostID, gonePaths, added, now)
	}

	// Build unified Claude set (alive cached + newly parsed).
	var allClaude []claudeCachedSummary
	if wantClaude {
		allClaude = make([]claudeCachedSummary, 0, len(cachedClaude)+len(added))
		for i, c := range cachedClaude {
			if _, gone := goneSet[i]; gone {
				continue
			}
			if _, replaced := newByPath[c.Path]; replaced {
				continue
			}
			allClaude = append(allClaude, c)
		}
		allClaude = append(allClaude, added...)
	}

	// Build projects map from SQLite projects + allClaude.
	projMap := make(map[string]int64, len(env.Projects)+16)
	for _, p := range env.Projects {
		if d, ok := agentDir(p.Path); ok {
			if p.LastModified > projMap[d] {
				projMap[d] = p.LastModified
			}
		}
	}
	for _, c := range allClaude {
		rp := c.Repo
		if rp == "" {
			rp = c.Dir
		}
		if c.Modified > projMap[rp] {
			projMap[rp] = c.Modified
		}
	}

	// Query token & dir/project/time matchers for Claude entries in Go.
	tokens := strings.Fields(strings.ToLower(params.Query))
	dirSet := make(map[string]struct{}, len(params.Dirs))
	for _, d := range params.Dirs {
		dirSet[strings.TrimRight(d, "/")] = struct{}{}
	}
	wantProject := strings.TrimRight(params.Project, "/")

	claudeMatchesBase := func(c claudeCachedSummary) bool {
		if len(dirSet) > 0 {
			if _, ok := dirSet[strings.TrimRight(c.Dir, "/")]; !ok {
				return false
			}
		}
		if wantProject != "" {
			rp := strings.TrimRight(c.Repo, "/")
			if rp == "" {
				rp = strings.TrimRight(c.Dir, "/")
			}
			if rp != wantProject && strings.TrimRight(c.Dir, "/") != wantProject {
				return false
			}
		}
		if params.Since > 0 && c.Modified < params.Since {
			return false
		}
		if params.Until > 0 && c.Modified > params.Until {
			return false
		}
		if len(tokens) > 0 {
			hay := strings.ToLower(strings.Join([]string{"claude", c.Dir, c.Repo, c.Worktree, c.Title, c.First, c.Last, newSnippets[c.ID], c.ID}, " "))
			for _, tok := range tokens {
				if !strings.Contains(hay, tok) {
					return false
				}
			}
		}
		return true
	}

	claudeAutoCount := 0
	var claudeOldest int64
	var merged []agentOldSession

	for _, c := range allClaude {
		if env.ClaudeMore && !atOrBeforeKey(c.Modified, "claude", c.ID, env.ClaudeStopMS, "claude", env.ClaudeStopID) {
			continue
		}
		if c.Auto && claudeMatchesBase(c) {
			claudeAutoCount++
		}
		if !afterCursor(c.Modified, "claude", c.ID, params.Cursor) {
			continue
		}
		if c.Modified > 0 && (claudeOldest == 0 || c.Modified < claudeOldest) {
			claudeOldest = c.Modified
		}
		if c.Auto != params.Auto {
			continue
		}
		if !claudeMatchesBase(c) {
			continue
		}
		merged = append(merged, agentOldSession{
			ID:        c.ID,
			Kind:      "claude",
			Dir:       c.Dir,
			Repo:      c.Repo,
			Worktree:  c.Worktree,
			Modified:  c.Modified,
			Title:     c.Title,
			First:     c.First,
			Last:      c.Last,
			Snippet:   newSnippets[c.ID],
			Auto:      c.Auto,
			LongFirst: c.LongFirst,
		})
	}

	// Merge SQLite rows; if Claude stopped early at a watermark, hold back any
	// SQLite rows strictly older than Claude's watermark so global order stays exact.
	sqliteRows := filterAgentOldSessions(env.SQLiteSessions)
	sqliteHeldBack := false
	for _, r := range sqliteRows {
		if !afterCursor(r.Modified, r.Kind, r.ID, params.Cursor) {
			continue
		}
		if env.ClaudeMore && !atOrBeforeKey(r.Modified, r.Kind, r.ID, env.ClaudeStopMS, "claude", env.ClaudeStopID) {
			sqliteHeldBack = true
			continue
		}
		merged = append(merged, r)
	}

	// Sort deterministically by (-Modified, Kind, ID) and dedupe by (Kind, ID).
	sort.Slice(merged, func(i, j int) bool {
		if merged[i].Modified != merged[j].Modified {
			return merged[i].Modified > merged[j].Modified
		}
		if merged[i].Kind != merged[j].Kind {
			return merged[i].Kind < merged[j].Kind
		}
		return merged[i].ID < merged[j].ID
	})
	deduped := merged[:0]
	for _, item := range merged {
		if len(deduped) > 0 {
			prev := deduped[len(deduped)-1]
			if prev.Kind == item.Kind && prev.ID == item.ID {
				continue
			}
		}
		deduped = append(deduped, item)
	}
	merged = deduped

	limit := params.Limit
	if limit <= 0 {
		limit = agentHistoryDefaultLimit
	}

	hasMore := env.ClaudeMore || env.SQLiteMore || sqliteHeldBack
	if len(merged) > limit {
		merged = merged[:limit]
		hasMore = true
	}

	oldest := env.Oldest
	if claudeOldest > 0 && (oldest == 0 || claudeOldest < oldest) {
		oldest = claudeOldest
	}
	if len(merged) > 0 {
		lastMS := merged[len(merged)-1].Modified
		if lastMS > 0 && (oldest == 0 || lastMS < oldest) {
			oldest = lastMS
		}
	}
	if params.Cursor != nil && params.Cursor.Oldest > 0 && (oldest == 0 || params.Cursor.Oldest < oldest) {
		oldest = params.Cursor.Oldest
	}
	if env.ClaudeMore && env.ClaudeStopMS > 0 && (oldest == 0 || env.ClaudeStopMS < oldest) {
		oldest = env.ClaudeStopMS
	}

	var nextCursor string
	if hasMore {
		if len(merged) == limit {
			last := merged[len(merged)-1]
			nextCursor = encodeAgentHistoryCursor(agentHistoryCursor{
				MS:     last.Modified,
				Kind:   last.Kind,
				ID:     last.ID,
				Oldest: oldest,
			})
		} else if env.ClaudeMore {
			nextCursor = encodeAgentHistoryCursor(agentHistoryCursor{
				MS:     env.ClaudeStopMS,
				Kind:   "claude",
				ID:     env.ClaudeStopID,
				Oldest: oldest,
			})
		} else if len(merged) > 0 {
			last := merged[len(merged)-1]
			nextCursor = encodeAgentHistoryCursor(agentHistoryCursor{
				MS:     last.Modified,
				Kind:   last.Kind,
				ID:     last.ID,
				Oldest: oldest,
			})
		} else {
			hasMore = false
		}
	}

	projects := make([]agentHistoryProject, 0, len(projMap))
	for p, ms := range projMap {
		projects = append(projects, agentHistoryProject{
			Path:         p,
			Name:         projectDisplayName(p),
			LastModified: ms,
		})
	}
	sort.Slice(projects, func(i, j int) bool {
		if projects[i].LastModified != projects[j].LastModified {
			return projects[i].LastModified > projects[j].LastModified
		}
		return projects[i].Path < projects[j].Path
	})

	if merged == nil {
		merged = []agentOldSession{}
	}
	return agentSessionsListResponse{
		Sessions:  merged,
		Next:      nextCursor,
		More:      hasMore,
		Oldest:    oldest,
		AutoCount: claudeAutoCount + env.SQLiteAuto,
		Projects:  projects,
		Warnings:  warnings,
	}, "", nil
}

func projectDisplayName(p string) string {
	clean := strings.TrimRight(p, "/")
	if clean == "" {
		return "/"
	}
	base := path.Base(clean)
	if base == "" || base == "." || base == "/" {
		return p
	}
	return base
}

const agentSessionsSearchSh = `command -v python3 >/dev/null 2>&1 || { printf "{\"error\":\"no_python3\"}\n"; exit 0; }
exec python3 -I -c "$1" "$2"`

func agentSessionsListCommand(params agentSessionsListParams) string {
	b, _ := json.Marshal(params)
	return "/bin/sh -c " + sshx.QuoteShell(agentSessionsSearchSh) + " corral " +
		sshx.QuoteShell(agentSessionsListScript) + " " +
		sshx.QuoteShell(string(b))
}

// agentSessionsSearchCommand preserves the 3-argument helper used by existing
// unit tests (running in self-contained cache=false mode).
func agentSessionsSearchCommand(q, kind, dir string) string {
	var kinds []string
	if k := strings.TrimSpace(kind); k != "" {
		kinds = append(kinds, k)
	}
	var dirs []string
	for _, d := range strings.Split(dir, "\n") {
		if d = strings.TrimSpace(d); d != "" {
			dirs = append(dirs, d)
		}
	}
	return agentSessionsListCommand(agentSessionsListParams{
		Query:       q,
		Kinds:       kinds,
		Dirs:        dirs,
		Limit:       80,
		UseCache:    false,
		SoftSec:     4.6,
		MaxOutBytes: 340 << 10,
	})
}

const agentSessionsListScript = pyHistoryCommon + `
t0 = time.monotonic()
try:
    cfg = json.loads(sys.argv[1] or '{}')
except Exception:
    cfg = {}

query = (cfg.get('q') or '').strip().lower()
tokens = [t for t in query.split() if t]
want_kinds = set(cfg.get('kinds') or [])
raw_dirs = cfg.get('dirs') or []
want_dirs = set()
for wd in raw_dirs:
    nd = norm_dir(wd)
    if nd:
        want_dirs.add(nd)
want_project = norm_dir(cfg.get('project') or '')
since_ms = int(cfg.get('since') or 0)
until_ms = int(cfg.get('until') or 0)
want_auto = bool(cfg.get('auto'))
limit = int(cfg.get('limit') or 40)
if limit < 1:
    limit = 40
if limit > 100:
    limit = 100
cursor = cfg.get('cursor') if isinstance(cfg.get('cursor'), dict) else None
use_cache = bool(cfg.get('cache'))
soft_sec = float(cfg.get('soft_sec') or 4.6)
max_out = int(cfg.get('max_out') or (340 << 10))

def want_kind(k):
    return (not want_kinds) or (k in want_kinds)

def after_cur(ms, k, sid):
    if not cursor:
        return True
    cms = int(cursor.get('ms') or 0)
    ck = cursor.get('k') or ''
    cid = cursor.get('id') or ''
    if ms != cms:
        return ms < cms
    if k != ck:
        return k > ck
    return sid > cid

def dir_proj_ok(d, repo):
    if want_dirs and d not in want_dirs:
        return False
    if want_project and repo != want_project and d != want_project:
        return False
    return True

def time_ok(ms):
    if since_ms > 0 and ms < since_ms:
        return False
    if until_ms > 0 and ms > until_ms:
        return False
    return True

def match_query(kind, d, repo, wt, title, first, last, sid):
    if not tokens:
        return True
    hay = ' '.join((kind, d or '', repo or '', wt or '', title or '', first or '', last or '', sid or '')).lower()
    return all(tok in hay for tok in tokens)

def hidden_hit_snippet(kind, d, repo, wt, title, first_vis, last_vis, sid, full_texts):
    if not tokens:
        return ''
    vis_hay = ' '.join((kind, d or '', repo or '', wt or '', title or '', first_vis or '', last_vis or '', sid or '')).lower()
    missing = [tok for tok in tokens if tok not in vis_hay]
    if not missing:
        return ''
    best_txt = ''
    best_cnt = 0
    for ft in full_texts:
        if not ft or not isinstance(ft, str):
            continue
        fl = ft.lower()
        cnt = sum(1 for tok in missing if tok in fl)
        if cnt > best_cnt:
            best_cnt = cnt
            best_txt = ft
    if not best_txt:
        return ''
    return make_snippet(best_txt, missing, 200)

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

# Claude file parsing uses shared parse_claude_summary() from pyHistoryCommon.

# Read known cached Claude entries from stdin when use_cache=True.
known = {}
known_count = 0
if use_cache:
    try:
        for raw_line in sys.stdin:
            raw_line = raw_line.rstrip('\n')
            if not raw_line:
                continue
            parts = raw_line.split('\t', 3)
            if len(parts) == 4:
                idx = int(parts[0])
                known[parts[3]] = (idx, int(parts[1]), int(parts[2]))
                known_count = max(known_count, idx + 1)
    except Exception:
        pass

projects_map = {}
def note_project(repo, ms):
    if repo and ms > projects_map.get(repo, -1):
        projects_map[repo] = ms

# 1. Claude Code
claude_new = []
claude_gone = []
claude_sessions = []
claude_more = False
claude_stop_ms = 0
claude_stop_id = ''
claude_oldest = 0
claude_auto_count = 0

if want_kind('claude'):
    best_cl = {}
    for prio, cfg_dir in enumerate(claude_config_dirs()):
        base = os.path.join(cfg_dir, 'projects')
        if not os.path.isdir(base):
            continue
        try:
            for proj in os.scandir(base):
                if not proj.is_dir():
                    continue
                try:
                    for ent in os.scandir(proj.path):
                        if not ent.is_file() or not ent.name.endswith('.jsonl'):
                            continue
                        sid = ent.name[:-6]
                        if not UUID_RE.match(sid):
                            continue
                        try:
                            st = ent.stat()
                            if st.st_size > 0:
                                mtime_sec = int(st.st_mtime)
                                mtime_ms = int(st.st_mtime * 1000)
                                mtime_ns = getattr(st, 'st_mtime_ns', int(st.st_mtime * 1e9))
                                prev = best_cl.get(sid)
                                if prev is None or mtime_sec > prev[0]:
                                    best_cl[sid] = (mtime_sec, prio, mtime_ms, ent.path, st.st_size, mtime_ns)
                        except OSError:
                            pass
                except OSError:
                    pass
        except OSError:
            pass
    files = [(v[2], sid, v[3], v[4], v[5]) for sid, v in best_cl.items()]
    files.sort(key=lambda x: (-x[0], x[1], x[2]))
    seen_known_idxs = set()
    out_bytes = 0
    parsed_new_count = 0
    matched_after_cur = 0
    first_screen_fast = (not query) and (cursor is None) and (not want_project) and (not want_dirs) and (since_ms == 0) and (until_ms == 0)

    claude_soft_out = max(32768, max_out - (73728 if (not want_kinds or len(want_kinds) > 1) else 16384))
    for mtime_ms, sid, fpath, sz, mtime_ns in files:
        kinfo = known.get(fpath)
        if use_cache and kinfo is not None and kinfo[1] == sz and kinfo[2] == mtime_ns:
            seen_known_idxs.add(kinfo[0])
            continue
        if claude_more:
            continue
        # When paginating forward, skip parsing uncached files strictly newer than cursor.
        if cursor is not None and not after_cur(mtime_ms, 'claude', sid):
            continue
        # Soft deadline / output budget / first-screen fast return (always parse at least 1 file).
        if parsed_new_count > 0:
            elapsed = time.monotonic() - t0
            if elapsed >= soft_sec or out_bytes >= claude_soft_out:
                claude_more = True
                break
            if first_screen_fast and matched_after_cur >= limit + 1 and elapsed >= 0.9:
                claude_more = True
                break
        parsed = parse_claude_summary(fpath, with_raw=bool(tokens))
        parsed_new_count += 1
        claude_stop_ms = mtime_ms
        claude_stop_id = sid
        if parsed is None:
            continue
        if tokens:
            cwd, title, first, last, is_auto, long_first, first_raw, last_raw = parsed
        else:
            cwd, title, first, last, is_auto, long_first = parsed
            first_raw, last_raw = '', ''
        if not cwd:
            continue
        repo, wt = resolve_repo(cwd)
        note_project(repo, mtime_ms)
        cl_matched = match_query('claude', cwd, repo, wt, title, first_raw or first, last_raw or last, sid)
        cl_snip = hidden_hit_snippet('claude', cwd, repo, wt, title, first, last, sid, (last_raw, first_raw)) if (tokens and cl_matched) else ''
        if use_cache:
            rec = {'p': fpath, 'sz': sz, 'mt': mtime_ns, 'id': sid, 'd': cwd, 'ms': mtime_ms}
            if repo and repo != cwd:
                rec['rp'] = repo
            if wt:
                rec['wt'] = wt
            if title:
                rec['t'] = title
            if first:
                rec['f'] = first
            if last:
                rec['l'] = last
            if cl_snip:
                rec['sn'] = cl_snip
            if is_auto:
                rec['a'] = True
            if long_first:
                rec['lf'] = True
            claude_new.append(rec)
            out_bytes += len(json.dumps(rec, ensure_ascii=False, separators=(',', ':')).encode('utf-8')) + 2
            if is_auto == want_auto and dir_proj_ok(cwd, repo) and time_ok(mtime_ms) and cl_matched:
                if after_cur(mtime_ms, 'claude', sid):
                    matched_after_cur += 1
        else:
            if is_auto and dir_proj_ok(cwd, repo) and time_ok(mtime_ms) and cl_matched:
                claude_auto_count += 1
            if not after_cur(mtime_ms, 'claude', sid):
                continue
            if claude_oldest == 0 or mtime_ms < claude_oldest:
                claude_oldest = mtime_ms
            if is_auto != want_auto:
                continue
            if not dir_proj_ok(cwd, repo) or not time_ok(mtime_ms):
                continue
            if not cl_matched:
                continue
            matched_after_cur += 1
            row_cl = {
                'id': sid, 'kind': 'claude', 'dir': cwd, 'repo': repo, 'worktree': wt,
                'ms': mtime_ms, 'title': title, 'first': first, 'last': last, 'auto': is_auto,
                'long_first': long_first,
            }
            if cl_snip:
                row_cl['snippet'] = cl_snip
            claude_sessions.append(row_cl)
    if use_cache:
        for i in range(known_count):
            if i not in seen_known_idxs:
                claude_gone.append(i)

# SQLite collectors (Codex, Antigravity, Devin, OpenCode)
sqlite_sessions = []
sqlite_oldest = 0
sqlite_auto_count = 0
sqlite_more = False

def note_oldest(ms):
    global sqlite_oldest
    if ms > 0 and (sqlite_oldest == 0 or ms < sqlite_oldest):
        sqlite_oldest = ms

# 2. Codex (~/.codex/state_<n>.sqlite)
if want_kind('codex'):
    cx_homes = codex_homes()
    best_cx_rollout = {}
    if len(cx_homes) > 1:
        for prio, home in enumerate(cx_homes):
            sroot = os.path.join(home, 'sessions')
            if not os.path.isdir(sroot):
                continue
            for root, _, fnames in os.walk(sroot):
                for fn in fnames:
                    if fn.startswith('rollout-') and fn.endswith('.jsonl'):
                        m = re.search(r'([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\.jsonl$', fn, re.I)
                        if not m:
                            continue
                        fp = os.path.join(root, fn)
                        try:
                            mt = int(os.stat(fp).st_mtime)
                        except OSError:
                            continue
                        k = m.group(1).lower()
                        prev = best_cx_rollout.get(k)
                        if prev is None or mt > prev[0]:
                            best_cx_rollout[k] = (mt, prio, fp)
    cx_best = {}
    for prio, home in enumerate(cx_homes):
        db_path = find_codex_db(home)
        if not check_sqlite_db('codex', db_path):
            continue
        con = None
        try:
            con = sqlite3.connect('file:' + urllib.parse.quote(db_path) + '?mode=ro', uri=True, timeout=2)
            cols = {r[1] for r in con.execute('PRAGMA table_info(threads)')}
            if 'id' not in cols or 'cwd' not in cols:
                add_warning('codex', 'db_error')
                continue
            sel_cols = ['id', 'cwd']
            col_exprs = (
                ('name', 'substr(name, 1, 256)'),
                ('title', 'substr(title, 1, 256)'),
                ('first_user_message', 'substr(first_user_message, 1, 300)'),
                ('preview', 'substr(preview, 1, 300)'),
                ('source', 'source'),
                ('thread_source', 'thread_source'),
                ('updated_at', 'updated_at'),
                ('updated_at_ms', 'updated_at_ms'),
                ('recency_at', 'recency_at'),
                ('rollout_path', 'rollout_path'),
            )
            for cname, expr in col_exprs:
                sel_cols.append(expr if cname in cols else 'NULL')
            sql_params = []
            tok_sql_count = 0
            if tokens and ('first_user_message' in cols or 'preview' in cols):
                full_parts = []
                if 'first_user_message' in cols:
                    full_parts.append("COALESCE(first_user_message, '')")
                if 'preview' in cols:
                    full_parts.append("COALESCE(preview, '')")
                full_expr = " || ' ' || ".join(full_parts) if len(full_parts) > 1 else full_parts[0]
                for tok in tokens:
                    sel_cols.append('(instr(lower(' + full_expr + '), ?) > 0)')
                    sql_params.append(tok)
                    tok_sql_count += 1
            where_arch = 'WHERE COALESCE(archived, 0) = 0' if 'archived' in cols else ''
            for r in con.execute('SELECT ' + ', '.join(sel_cols) + ' FROM threads ' + where_arch, sql_params):
                sid = r[0]
                if not sid or not UUID_RE.match(str(sid)):
                    continue
                sid_s = str(sid)
                d = norm_dir(r[1])
                if not d:
                    continue
                ms = to_ms(r[9]) or to_ms(r[10]) or to_ms(r[8])
                cmp_sec = int(ms // 1000)
                if len(cx_homes) > 1:
                    rp = r[11] if isinstance(r[11], str) else ''
                    if rp and os.path.isfile(rp):
                        try:
                            cmp_sec = int(os.stat(rp).st_mtime)
                        except OSError:
                            pass
                prev_cx = cx_best.get(sid_s)
                if prev_cx is not None and cmp_sec <= prev_cx[0]:
                    continue
                repo, wt = resolve_repo(d)
                note_project(repo, ms)
                src = (r[6] or '').strip() if isinstance(r[6], str) else ''
                tsrc = (r[7] or '').strip() if isinstance(r[7], str) else ''
                is_auto = (src in ('exec', 'subagent') or src.startswith('{') or tsrc in ('subagent', 'guardian_review'))
                name = clean(r[2], 120)
                title_col = clean(r[3], 120)
                first_col = clean(r[4], 200)
                prev_col = clean(r[5], 200)
                first = first_col or prev_col
                title = name or title_col or first
                last = prev_col if (prev_col and prev_col != first) else ''
                sql_hits = tuple(bool(r[12 + idx]) for idx in range(tok_sql_count))
                cx_snip = ''
                if tokens and any(sql_hits):
                    vis_hay = ' '.join(('codex', d or '', repo or '', wt or '', title or '', first or '', last or '', sid_s)).lower()
                    all_ok = True
                    missing_toks = []
                    for idx_t, tok in enumerate(tokens):
                        if tok in vis_hay:
                            continue
                        if idx_t < len(sql_hits) and sql_hits[idx_t]:
                            missing_toks.append(tok)
                        else:
                            all_ok = False
                            break
                    if all_ok and missing_toks:
                        full_cands = []
                        sel_full = []
                        sel_full_params = []
                        if 'preview' in cols:
                            sel_full.append("CASE WHEN length(CAST(preview AS BLOB)) <= 1048576 THEN preview ELSE substr(preview, max(1, instr(lower(preview), ?) - 120), 600) END")
                            sel_full_params.append(missing_toks[0])
                        if 'first_user_message' in cols:
                            sel_full.append("CASE WHEN length(CAST(first_user_message AS BLOB)) <= 1048576 THEN first_user_message ELSE substr(first_user_message, max(1, instr(lower(first_user_message), ?) - 120), 600) END")
                            sel_full_params.append(missing_toks[0])
                        if sel_full:
                            sel_full_params.append(sid)
                            frow = con.execute('SELECT ' + ', '.join(sel_full) + ' FROM threads WHERE id = ? LIMIT 1', sel_full_params).fetchone()
                            if frow:
                                full_cands = [v for v in frow if isinstance(v, str) and v]
                        cx_snip = hidden_hit_snippet('codex', d, repo, wt, title, first, last, sid_s, full_cands)
                cx_best[sid_s] = (cmp_sec, prio, (ms, sid_s, d, repo, wt, title, first, last, is_auto, sql_hits, cx_snip))
        except sqlite3.Error:
            add_warning('codex', 'db_error')
        finally:
            if con is not None:
                try:
                    con.close()
                except Exception:
                    pass
    if len(cx_homes) > 1 and best_cx_rollout:
        for sid_s, (cmp_sec, prio, item) in list(cx_best.items()):
            br = best_cx_rollout.get(sid_s.lower())
            if br is not None and br[0] > cmp_sec and br[0] * 1000 > item[0]:
                cx_best[sid_s] = (br[0], prio, (br[0] * 1000,) + item[1:])
    cx_items = [v[2] for v in cx_best.values()]
    cx_items.sort(key=lambda x: (-x[0], x[1]))
    def cx_match_query(d, repo, wt, title, first, last, sid, sql_hits):
        if not tokens:
            return True
        hay = ' '.join(('codex', d or '', repo or '', wt or '', title or '', first or '', last or '', sid or '')).lower()
        for idx, tok in enumerate(tokens):
            if tok in hay:
                continue
            if idx < len(sql_hits) and sql_hits[idx]:
                continue
            return False
        return True
    cx_added = 0
    for ms, sid, d, repo, wt, title, first, last, is_auto, sql_hits, cx_snip in cx_items:
        if is_auto and dir_proj_ok(d, repo) and time_ok(ms) and cx_match_query(d, repo, wt, title, first, last, sid, sql_hits):
            sqlite_auto_count += 1
        if not after_cur(ms, 'codex', sid):
            continue
        if cx_added < limit + 1:
            note_oldest(ms)
        if is_auto != want_auto or not dir_proj_ok(d, repo) or not time_ok(ms):
            continue
        if not cx_match_query(d, repo, wt, title, first, last, sid, sql_hits):
            continue
        if cx_added >= limit + 1:
            sqlite_more = True
            continue
        cx_added += 1
        row_cx = {
            'id': sid, 'kind': 'codex', 'dir': d, 'repo': repo, 'worktree': wt,
            'ms': ms, 'title': title, 'first': first, 'last': last, 'auto': is_auto,
        }
        if cx_snip:
            row_cx['snippet'] = cx_snip
        sqlite_sessions.append(row_cx)

# 3. Antigravity CLI (~/.gemini/antigravity-cli/conversation_summaries.db)
if want_kind('agy'):
    db_path = agy_db_path()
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
                     AND (COALESCE(app_data_dir, '') = '' OR app_data_dir = 'antigravity-cli')"""
            )
            agy_items = []
            for sid, title_raw, preview_raw, mod, uris_raw in rows:
                if not sid or not UUID_RE.match(str(sid)):
                    continue
                try:
                    uris = json.loads(uris_raw) if uris_raw else []
                except Exception:
                    uris = []
                dirs = [norm_dir(u) for u in uris if isinstance(u, str) and norm_dir(u)]
                if not dirs:
                    continue
                ms = parse_iso_ms(mod)
                chosen_d = dirs[0]
                chosen_repo, chosen_wt = resolve_repo(chosen_d)
                for u in dirs:
                    rp, wt = resolve_repo(u)
                    note_project(rp, ms)
                    if want_dirs and u in want_dirs:
                        chosen_d, chosen_repo, chosen_wt = u, rp, wt
                    elif want_project and (rp == want_project or u == want_project):
                        chosen_d, chosen_repo, chosen_wt = u, rp, wt
                t = clean(title_raw, 120)
                f = clean(preview_raw, 200)
                title = t or f
                t_raw = (title_raw if isinstance(title_raw, str) else '') if tokens else ''
                p_raw = (preview_raw if isinstance(preview_raw, str) else '') if tokens else ''
                agy_items.append((ms, str(sid), chosen_d, chosen_repo, chosen_wt, title, f, t_raw, p_raw))
            agy_items.sort(key=lambda x: (-x[0], x[1]))
            agy_added = 0
            for ms, sid, d, repo, wt, title, f, t_raw, p_raw in agy_items:
                if not after_cur(ms, 'agy', sid):
                    continue
                note_oldest(ms)
                if want_auto:
                    continue
                if not dir_proj_ok(d, repo) or not time_ok(ms):
                    continue
                if not match_query('agy', d, repo, wt, t_raw or title, p_raw or f, '', sid):
                    continue
                if agy_added >= limit + 1:
                    sqlite_more = True
                    break
                agy_added += 1
                agy_snip = hidden_hit_snippet('agy', d, repo, wt, title, f, '', sid, (p_raw, t_raw)) if tokens else ''
                row_agy = {
                    'id': sid, 'kind': 'agy', 'dir': d, 'repo': repo, 'worktree': wt,
                    'ms': ms, 'title': title, 'first': f, 'last': '', 'auto': False,
                }
                if agy_snip:
                    row_agy['snippet'] = agy_snip
                sqlite_sessions.append(row_agy)
        except sqlite3.Error:
            add_warning('agy', 'db_error')
        finally:
            if con is not None:
                try:
                    con.close()
                except Exception:
                    pass

# 4. Devin CLI (~/.local/share/devin/cli/sessions.db)
if want_kind('devin'):
    db_path = devin_db_path()
    if check_sqlite_db('devin', db_path):
        con = None
        try:
            con = sqlite3.connect('file:' + urllib.parse.quote(db_path) + '?mode=ro', uri=True, timeout=2)
            has_ph = con.execute("SELECT 1 FROM sqlite_master WHERE type='table' AND name='prompt_history'").fetchone() is not None
            if has_ph:
                q_sql = """SELECT id, working_directory, title, last_activity_at,
                                  (SELECT content FROM prompt_history p WHERE p.session_id = s.id AND COALESCE(p.is_shell, 0) = 0 ORDER BY p.id ASC LIMIT 1),
                                  (SELECT content FROM prompt_history p WHERE p.session_id = s.id AND COALESCE(p.is_shell, 0) = 0 ORDER BY p.id DESC LIMIT 1)
                           FROM sessions s
                           WHERE COALESCE(hidden, 0) = 0"""
            else:
                q_sql = "SELECT id, working_directory, title, last_activity_at, '', '' FROM sessions WHERE COALESCE(hidden, 0) = 0"
            dv_items = []
            for sid, cwd, title_raw, act, first_raw, last_raw in con.execute(q_sql):
                if not sid or not DEVIN_ID_RE.match(str(sid)):
                    continue
                d = norm_dir(cwd)
                if not d:
                    continue
                ms = to_ms(act)
                repo, wt = resolve_repo(d)
                note_project(repo, ms)
                t = clean(title_raw, 120)
                f = clean(first_raw, 200)
                l = clean(last_raw, 200)
                title = t or f
                if not (title or f):
                    continue
                t_raw = (title_raw if isinstance(title_raw, str) else '') if tokens else ''
                f_raw = (first_raw if isinstance(first_raw, str) else '') if tokens else ''
                l_raw = (last_raw if isinstance(last_raw, str) else '') if tokens else ''
                dv_items.append((ms, str(sid), d, repo, wt, title, f, l, t_raw, f_raw, l_raw))
            dv_items.sort(key=lambda x: (-x[0], x[1]))
            dv_added = 0
            for ms, sid, d, repo, wt, title, f, l, t_raw, f_raw, l_raw in dv_items:
                if not after_cur(ms, 'devin', sid):
                    continue
                note_oldest(ms)
                if want_auto:
                    continue
                if not dir_proj_ok(d, repo) or not time_ok(ms):
                    continue
                if not match_query('devin', d, repo, wt, t_raw or title, f_raw or f, l_raw or l, sid):
                    continue
                if dv_added >= limit + 1:
                    sqlite_more = True
                    break
                dv_added += 1
                dv_snip = hidden_hit_snippet('devin', d, repo, wt, title, f, l, sid, (l_raw, f_raw, t_raw)) if tokens else ''
                row_dv = {
                    'id': sid, 'kind': 'devin', 'dir': d, 'repo': repo, 'worktree': wt,
                    'ms': ms, 'title': title, 'first': f, 'last': l, 'auto': False,
                }
                if dv_snip:
                    row_dv['snippet'] = dv_snip
                sqlite_sessions.append(row_dv)
        except sqlite3.Error:
            add_warning('devin', 'db_error')
        finally:
            if con is not None:
                try:
                    con.close()
                except Exception:
                    pass

# 5. OpenCode (~/.local/share/opencode/opencode.db)
if want_kind('opencode'):
    db_path = opencode_db_path()
    if check_sqlite_db('opencode', db_path):
        con = None
        try:
            con = sqlite3.connect('file:' + urllib.parse.quote(db_path) + '?mode=ro', uri=True, timeout=2)
            tbls = {r[0] for r in con.execute("SELECT name FROM sqlite_master WHERE type IN ('table', 'view')")}
            existing_tbls = [t for t in ('session_v2', 'session') if t in tbls]
            if not existing_tbls:
                add_warning('opencode', 'db_error')
            else:
                seen_oc = set()
                oc_items = []
                for tbl in existing_tbls:
                    try:
                        tcols = {r[1] for r in con.execute('PRAGMA table_info(' + tbl + ')')}
                        where_oc = 'WHERE parent_id IS NULL'
                        if 'time_archived' in tcols:
                            where_oc += ' AND time_archived IS NULL'
                        for sid, cwd, title_raw, upd in con.execute(
                            'SELECT id, directory, title, time_updated FROM ' + tbl + ' ' + where_oc
                        ):
                            if not sid or sid in seen_oc or not OC_ID_RE.match(str(sid)):
                                continue
                            seen_oc.add(sid)
                            d = norm_dir(cwd)
                            if not d:
                                continue
                            ms = to_ms(upd)
                            repo, wt = resolve_repo(d)
                            note_project(repo, ms)
                            t = clean(title_raw, 120)
                            oc_items.append((ms, str(sid), d, repo, wt, t, tbl == 'session_v2'))
                    except sqlite3.Error:
                        add_warning('opencode', 'db_error')
                oc_items.sort(key=lambda x: (-x[0], x[1]))
                has_sm = 'session_message' in tbls
                has_msg = 'message' in tbls and 'part' in tbls
                def oc_first_last(sid, is_v2, want_raw=False):
                    first_t, last_t, first_raw, last_raw = '', '', '', ''
                    try:
                        if is_v2 and has_sm:
                            r1 = con.execute("SELECT CASE WHEN length(CAST(data AS BLOB)) <= 1048576 THEN data ELSE NULL END FROM session_message WHERE session_id = ? AND type = 'user' ORDER BY seq ASC, time_created ASC LIMIT 1", (sid,)).fetchone()
                            r2 = con.execute("SELECT CASE WHEN length(CAST(data AS BLOB)) <= 1048576 THEN data ELSE NULL END FROM session_message WHERE session_id = ? AND type = 'user' ORDER BY seq DESC, time_created DESC LIMIT 1", (sid,)).fetchone()
                            for idx_r, row_r in enumerate((r1, r2)):
                                if row_r and isinstance(row_r[0], str):
                                    obj = json.loads(row_r[0])
                                    if isinstance(obj, dict) and isinstance(obj.get('text'), str):
                                        raw_tx = obj['text']
                                        tx = clean(raw_tx, 200)
                                        if idx_r == 0:
                                            first_t = tx
                                            if want_raw:
                                                first_raw = raw_tx
                                        else:
                                            last_t = tx
                                            if want_raw:
                                                last_raw = raw_tx
                        elif (not is_v2) and has_msg:
                            def v1_user_text(order_dir):
                                for mid, mdata in con.execute('SELECT id, CASE WHEN length(CAST(data AS BLOB)) <= 1048576 THEN data ELSE NULL END FROM message WHERE session_id = ? ORDER BY time_created ' + order_dir + ' LIMIT 12', (sid,)):
                                    try:
                                        mo = json.loads(mdata) if isinstance(mdata, str) else None
                                    except Exception:
                                        continue
                                    if isinstance(mo, dict) and mo.get('role') == 'user':
                                        for (pdata,) in con.execute('SELECT CASE WHEN length(CAST(data AS BLOB)) <= 1048576 THEN data ELSE NULL END FROM part WHERE session_id = ? AND message_id = ? ORDER BY time_created ASC LIMIT 8', (sid, mid)):
                                            try:
                                                po = json.loads(pdata)
                                            except Exception:
                                                continue
                                            if isinstance(po, dict) and po.get('type') == 'text' and isinstance(po.get('text'), str):
                                                raw_tx = po['text']
                                                tx = clean(raw_tx, 200)
                                                if tx:
                                                    return tx, (raw_tx if want_raw else '')
                                return '', ''
                            first_t, first_raw = v1_user_text('ASC')
                            last_t, last_raw = v1_user_text('DESC')
                    except Exception:
                        pass
                    return first_t, last_t, first_raw, last_raw
                oc_added = 0
                for ms, sid, d, repo, wt, t, is_v2 in oc_items:
                    if not after_cur(ms, 'opencode', sid):
                        continue
                    note_oldest(ms)
                    if want_auto:
                        continue
                    if not dir_proj_ok(d, repo) or not time_ok(ms):
                        continue
                    # Quick pre-check when query is present: enrich first/last if title/dir/id didn't already match
                    f, l, f_raw, l_raw = '', '', '', ''
                    if tokens and not match_query('opencode', d, repo, wt, t, '', '', sid):
                        f, l, f_raw, l_raw = oc_first_last(sid, is_v2, True)
                        if not match_query('opencode', d, repo, wt, t or f_raw or f, f_raw or f, l_raw or l, sid):
                            continue
                    if oc_added >= limit + 1:
                        sqlite_more = True
                        break
                    if not f and not l:
                        f, l, f_raw, l_raw = oc_first_last(sid, is_v2, bool(tokens))
                    oc_added += 1
                    oc_snip = hidden_hit_snippet('opencode', d, repo, wt, t or f, f, l, sid, (l_raw, f_raw)) if tokens else ''
                    row_oc = {
                        'id': sid, 'kind': 'opencode', 'dir': d, 'repo': repo, 'worktree': wt,
                        'ms': ms, 'title': t or f, 'first': f, 'last': l, 'auto': False,
                    }
                    if oc_snip:
                        row_oc['snippet'] = oc_snip
                    sqlite_sessions.append(row_oc)
        except sqlite3.Error:
            add_warning('opencode', 'db_error')
        finally:
            if con is not None:
                try:
                    con.close()
                except Exception:
                    pass

projects_out = [
    {'path': p, 'name': os.path.basename(p.rstrip('/')) or p, 'last_modified': ms}
    for p, ms in sorted(projects_map.items(), key=lambda kv: (-kv[1], kv[0]))[:200]
]

def encode_envelope(obj):
    return (json.dumps(obj, ensure_ascii=False, separators=(',', ':')) + '\n').encode('utf-8')

if use_cache:
    out_obj = {
        'claude_new': claude_new,
        'claude_gone': claude_gone,
        'claude_more': claude_more,
        'claude_stop_ms': claude_stop_ms,
        'claude_stop_id': claude_stop_id,
        'sqlite_sessions': sqlite_sessions,
        'sqlite_more': sqlite_more,
        'oldest': sqlite_oldest,
        'sqlite_auto_count': sqlite_auto_count,
        'projects': projects_out,
        'warnings': warnings,
    }
    raw_out = encode_envelope(out_obj)
    if len(raw_out) > max_out:
        if len(projects_out) > 40:
            projects_out = projects_out[:40]
            out_obj['projects'] = projects_out
            raw_out = encode_envelope(out_obj)
        while len(raw_out) > max_out and len(claude_new) > 1:
            drop = max(1, len(claude_new) // 5)
            if len(claude_new) - drop < 1:
                drop = len(claude_new) - 1
            del claude_new[-drop:]
            last_c = claude_new[-1]
            out_obj['claude_more'] = True
            out_obj['claude_stop_ms'] = last_c['ms']
            out_obj['claude_stop_id'] = last_c['id']
            raw_out = encode_envelope(out_obj)
        if len(raw_out) > max_out and len(sqlite_sessions) > 1:
            sqlite_sessions.sort(key=lambda r: (-r.get('ms', 0), r.get('kind', ''), r.get('id', '')))
            while len(raw_out) > max_out and len(sqlite_sessions) > 1:
                drop = max(1, len(sqlite_sessions) // 5)
                if len(sqlite_sessions) - drop < 1:
                    drop = len(sqlite_sessions) - 1
                del sqlite_sessions[-drop:]
                out_obj['sqlite_more'] = True
                raw_out = encode_envelope(out_obj)
        if len(raw_out) > max_out and projects_out:
            out_obj['projects'] = []
            raw_out = encode_envelope(out_obj)
else:
    merged = list(claude_sessions)
    held_back = False
    for r in sqlite_sessions:
        if claude_more:
            rms, rk, rid = r.get('ms', 0), r.get('kind', ''), r.get('id', '')
            if (rms < claude_stop_ms) or (rms == claude_stop_ms and (rk > 'claude' or (rk == 'claude' and rid > claude_stop_id))):
                held_back = True
                continue
        merged.append(r)
    merged.sort(key=lambda r: (-r.get('ms', 0), r.get('kind', ''), r.get('id', '')))
    has_more = claude_more or sqlite_more or held_back
    if len(merged) > limit:
        merged = merged[:limit]
        has_more = True
    def build_noncache(cur_merged, cur_more, cur_projs):
        oldest = sqlite_oldest
        if claude_oldest > 0 and (oldest == 0 or claude_oldest < oldest):
            oldest = claude_oldest
        if cur_merged:
            lms = cur_merged[-1].get('ms', 0)
            if lms > 0 and (oldest == 0 or lms < oldest):
                oldest = lms
        if cursor and int(cursor.get('old') or 0) > 0 and (oldest == 0 or int(cursor.get('old') or 0) < oldest):
            oldest = int(cursor.get('old') or 0)
        next_cur = ''
        if cur_more:
            if len(cur_merged) > 0:
                last_r = cur_merged[-1]
                cobj = {'ms': last_r['ms'], 'k': last_r['kind'], 'id': last_r['id'], 'old': oldest}
            elif claude_more:
                cobj = {'ms': claude_stop_ms, 'k': 'claude', 'id': claude_stop_id, 'old': oldest}
            else:
                cobj = None
                cur_more = False
            if cobj is not None:
                next_cur = base64.urlsafe_b64encode(json.dumps(cobj, separators=(',', ':')).encode('utf-8')).decode('ascii').rstrip('=')
        return {
            'sessions': cur_merged,
            'next': next_cur,
            'more': cur_more,
            'oldest': oldest,
            'auto_count': claude_auto_count + sqlite_auto_count,
            'projects': cur_projs,
            'warnings': warnings,
        }
    out_obj = build_noncache(merged, has_more, projects_out)
    raw_out = encode_envelope(out_obj)
    if len(raw_out) > max_out:
        if len(projects_out) > 40:
            projects_out = projects_out[:40]
            out_obj = build_noncache(merged, has_more, projects_out)
            raw_out = encode_envelope(out_obj)
        while len(raw_out) > max_out and len(merged) > 1:
            drop = max(1, len(merged) // 5)
            if len(merged) - drop < 1:
                drop = len(merged) - 1
            merged = merged[:-drop]
            has_more = True
            out_obj = build_noncache(merged, has_more, projects_out)
            raw_out = encode_envelope(out_obj)
        if len(raw_out) > max_out and projects_out:
            out_obj = build_noncache(merged, has_more, [])
            raw_out = encode_envelope(out_obj)

sys.stdout.buffer.write(raw_out)
sys.stdout.buffer.flush()
`

type rawAgentOldSession struct {
	ID, Kind, Dir, Repo, Worktree, Title, First, Last, Snippet string
	MS                                                         int64
	Auto                                                       bool
}

func filterAgentWarnings(raw []agentSessionWarning) []agentSessionWarning {
	var warnings []agentSessionWarning
	for _, w := range raw {
		if !isSearchAgentKind(w.Kind) {
			continue
		}
		if w.Code != "db_error" && w.Code != "sqlite3_missing" {
			continue
		}
		warnings = append(warnings, w)
	}
	return warnings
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
		repo := ""
		if r.Repo != "" {
			if cleanRepo, rok := agentDir(r.Repo); rok {
				repo = cleanRepo
			}
		}
		res = append(res, agentOldSession{
			ID:       r.ID,
			Kind:     r.Kind,
			Dir:      d,
			Repo:     repo,
			Worktree: clipText(strings.TrimSpace(r.Worktree), 120),
			Modified: r.MS,
			Title:    clipText(strings.TrimSpace(r.Title), 120),
			First:    clipText(strings.TrimSpace(r.First), 200),
			Last:     clipText(strings.TrimSpace(r.Last), 200),
			Snippet:  clipText(strings.TrimSpace(r.Snippet), 200),
			Auto:     r.Auto,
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
		return filterAgentOldSessions(env.Sessions), "", filterAgentWarnings(env.Warnings), nil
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
