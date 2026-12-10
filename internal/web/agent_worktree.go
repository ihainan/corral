package web

// Background read-only git worktree recognition for agent sidebar rows.
//
// Both herdr and tmux agent summaries report each pane's working directory
// (herdrAgent.Cwd). Path conventions alone only recognize Claude Code's
// "<repo>/.claude/worktrees/<name>" layout; worktrees created by herdr, Codex,
// or manual `git worktree add` can live anywhere on the host.
//
// agentWorktreeCache inspects newly observed directories on each (owner, host)
// asynchronously in batches of up to 32 directories per SSH exec using a fixed
// read-only shell script (directories passed strictly as positional arguments
// "$@"), caches confirmed worktree and non-worktree results for 30 minutes
// (LRU-bounded), backs off transient errors for 1 minute without populating the
// long cache, deduplicates concurrent lookups per (owner, host, dir), and
// triggers a summary refresh when newly resolved worktree info arrives. There
// is no background polling: expired entries are only re-checked when the
// directory appears again in an agent summary.

import (
	"bytes"
	"container/list"
	"context"
	"errors"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/sshx"
	"golang.org/x/crypto/ssh"
)

const (
	agentWorktreeTTL         = 30 * time.Minute
	agentWorktreeErrTTL      = 1 * time.Minute
	agentWorktreeCacheMax    = 4096
	agentWorktreeBatchMax    = 32
	agentWorktreePendingMax  = 256
	agentWorktreeOutMax      = 64 << 10
	agentWorktreeExecTimeout = 20 * time.Second
)

// agentWorktree holds gateway-resolved linked git worktree metadata for an
// agent's working directory. Omitted on herdrAgent when the directory is a
// main checkout, not a git repository, or not yet known.
type agentWorktree struct {
	Path   string `json:"path"`
	Main   string `json:"main,omitempty"`
	Branch string `json:"branch,omitempty"`
}

func sameAgentWorktree(a, b *agentWorktree) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.Path == b.Path && a.Main == b.Main && a.Branch == b.Branch
}

func cloneAgentWorktree(wt *agentWorktree) *agentWorktree {
	if wt == nil {
		return nil
	}
	cp := *wt
	return &cp
}

// normalizeAgentWorktreeDir cleans and validates a remote working directory
// for cache keying and script arguments without trimming leading or trailing
// spaces (a directory name may legitimately end with a space).
func normalizeAgentWorktreeDir(raw string) (string, bool) {
	if raw == "" || len(raw) > maxAgentDir || !utf8.ValidString(raw) || strings.ContainsFunc(raw, unicode.IsControl) {
		return "", false
	}
	var cleaned string
	switch {
	case raw == "~":
		cleaned = "~"
	case strings.HasPrefix(raw, "~/"):
		cleaned = "~" + path.Clean("/"+raw[2:])
	case strings.HasPrefix(raw, "/"):
		cleaned = path.Clean(raw)
	default:
		return "", false
	}
	return normalizeWorktreeCacheDir(cleaned), true
}

const agentWorktreeBatchScript = `PATH="$HOME/.local/bin:$HOME/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"
export GIT_OPTIONAL_LOCKS=0 GIT_TERMINAL_PROMPT=0 GIT_NO_LAZY_FETCH=1 LC_ALL=C
printf 'WTBATCH1\0'
t0=$(date +%s 2>/dev/null)
case "$t0" in ''|*[!0-9]*) t0= ;; esac
command -v git >/dev/null 2>&1 || { printf 'G\0nogit\0'; exit 0; }
T=; K=
if command -v timeout >/dev/null 2>&1; then T=timeout; elif command -v gtimeout >/dev/null 2>&1; then T=gtimeout; fi
[ -n "$T" ] && $T -k 1 2 true 2>/dev/null && K='-k 2'
r() { s=$1; shift; if [ -n "$T" ]; then $T $K "$s" "$@"; else "$@"; fi; }
v=$(r 3 git version 2>/dev/null) || { case $? in 124|137|143) printf 'G\0timeout\0' ;; *) printf 'G\0nogit\0' ;; esac; exit 0; }
ver=$(printf '%s\n' "$v" | sed -n '1s/^git version \([0-9][0-9]*\)\.\([0-9][0-9]*\).*/\1 \2/p')
maj=${ver%% *}; min=${ver#* }
[ -n "$ver" ] && [ "$maj" != "$ver" ] && { [ "$maj" -gt 2 ] || { [ "$maj" -eq 2 ] && [ "$min" -ge 15 ]; }; } || { printf 'G\0oldgit\0'; exit 0; }
if [ "$maj" -gt 2 ] || { [ "$maj" -eq 2 ] && [ "$min" -ge 36 ]; }; then FS=false; else FS=; fi
q() { r 3 git -c core.fsmonitor=$FS -c core.quotepath=false "$@"; }
i=0
for raw in "$@"; do
  if [ -n "$t0" ] && [ "$i" -gt 0 ]; then
    tn=$(date +%s 2>/dev/null)
    case "$tn" in
      ''|*[!0-9]*) ;;
      *) [ $((tn - t0)) -ge 12 ] && break ;;
    esac
  fi
  (
    d=$raw
    case "$d" in '~') d=$HOME ;; '~/'*) d=$HOME/${d#'~/'} ;; esac
    if [ ! -d "$d" ] || ! cd -- "$d" 2>/dev/null; then
      printf 'D\0%d\0nodir\0\0\0\0E\0' "$i"
      exit 0
    fi
    top=$(q rev-parse --show-toplevel 2>/dev/null)
    rc=$?
    if [ "$rc" -ne 0 ] || [ -z "$top" ]; then
      case $rc in
        124|137|143) printf 'D\0%d\0timeout\0\0\0\0E\0' "$i" ;;
        *) printf 'D\0%d\0norepo\0\0\0\0E\0' "$i" ;;
      esac
      exit 0
    fi
    top_p=$(cd -- "$top" 2>/dev/null && pwd -P) && [ -n "$top_p" ] && top=$top_p
    gd=$(q rev-parse --git-dir 2>/dev/null)
    rc=$?
    if [ "$rc" -ne 0 ]; then
      case $rc in
        124|137|143) printf 'D\0%d\0timeout\0\0\0\0E\0' "$i" ;;
        *) printf 'D\0%d\0norepo\0\0\0\0E\0' "$i" ;;
      esac
      exit 0
    fi
    gc=$(q rev-parse --git-common-dir 2>/dev/null)
    rc=$?
    if [ "$rc" -ne 0 ]; then
      case $rc in
        124|137|143) printf 'D\0%d\0timeout\0\0\0\0E\0' "$i" ;;
        *) printf 'D\0%d\0norepo\0\0\0\0E\0' "$i" ;;
      esac
      exit 0
    fi
    st=main
    main_gc=
    br=
    if [ -n "$gd" ] && [ -n "$gc" ]; then
      gd=$(cd -- "$gd" 2>/dev/null && pwd -P)
      gc=$(cd -- "$gc" 2>/dev/null && pwd -P)
      if [ -n "$gd" ] && [ -n "$gc" ] && [ "$gd" != "$gc" ]; then
        st=wt
        main_gc=$gc
        br=$(q symbolic-ref -q --short HEAD 2>/dev/null) || br=
      fi
    fi
    printf 'D\0%d\0%s\0%s\0%s\0%s\0E\0' "$i" "$st" "$top" "$main_gc" "$br"
  )
  i=$((i + 1))
done
printf 'DONE\0'
exit 0`

// agentWorktreeBatchCommand builds the fixed read-only batch probe command for
// dirs (passed strictly as positional arguments "$@", never interpolated into
// the script text). At most agentWorktreeBatchMax directories are passed.
func agentWorktreeBatchCommand(dirs []string) string {
	if len(dirs) > agentWorktreeBatchMax {
		dirs = dirs[:agentWorktreeBatchMax]
	}
	var b strings.Builder
	b.WriteString("sh -c ")
	b.WriteString(sshx.QuoteShell(agentWorktreeBatchScript))
	b.WriteString(" corral")
	for _, d := range dirs {
		b.WriteByte(' ')
		b.WriteString(sshx.QuoteShell(d))
	}
	return b.String()
}

type agentWorktreeProbeResult struct {
	Repo     bool
	Worktree bool
	Path     string
	Main     string
	Branch   string
	Reason   string // "", "nodir", "norepo", "nogit", "oldgit", "timeout"
}

// parseAgentWorktreeBatch parses the NUL-delimited output of
// agentWorktreeBatchCommand. Any complete record before an unexpected
// truncation is preserved; truncated or missing indices are omitted from
// results so callers apply short error backoff instead of long caching.
func parseAgentWorktreeBatch(out []byte, n int) (results map[int]agentWorktreeProbeResult, globalErr string, ok bool) {
	const header = "WTBATCH1\x00"
	idx := bytes.Index(out, []byte(header))
	if idx < 0 {
		return nil, "", false
	}
	rest := out[idx+len(header):]
	parts := bytes.Split(rest, []byte{0})
	if len(parts) < 2 {
		// No NUL-terminated token after header (empty or truncated mid-token).
		return nil, "", false
	}
	// Only NUL-terminated tokens are complete; the trailing slice after the
	// last NUL is either empty or an incomplete truncated token.
	tokens := parts[:len(parts)-1]
	results = make(map[int]agentWorktreeProbeResult)
	for pos := 0; pos < len(tokens); {
		tag := string(tokens[pos])
		switch tag {
		case "DONE":
			return results, "", true
		case "G":
			if pos+1 >= len(tokens) {
				return results, "", len(results) > 0
			}
			reason := strings.TrimSpace(string(tokens[pos+1]))
			if reason == "" {
				return nil, "", false
			}
			return nil, reason, true
		case "D":
			if pos+6 >= len(tokens) {
				return results, "", len(results) > 0
			}
			if string(tokens[pos+6]) != "E" {
				return results, "", len(results) > 0
			}
			i, err := strconv.Atoi(string(tokens[pos+1]))
			status := string(tokens[pos+2])
			top := string(tokens[pos+3])
			commonDir := string(tokens[pos+4])
			branch := string(tokens[pos+5])
			pos += 7
			if err != nil || i < 0 || i >= n {
				continue
			}
			switch status {
			case "nodir":
				results[i] = agentWorktreeProbeResult{Reason: "nodir"}
			case "norepo":
				results[i] = agentWorktreeProbeResult{Reason: "norepo"}
			case "timeout":
				results[i] = agentWorktreeProbeResult{Reason: "timeout"}
			case "main":
				if top == "" {
					results[i] = agentWorktreeProbeResult{Reason: "norepo"}
				} else {
					results[i] = agentWorktreeProbeResult{Repo: true, Path: top}
				}
			case "wt":
				if top == "" {
					results[i] = agentWorktreeProbeResult{Reason: "norepo"}
					continue
				}
				mainPath := ""
				if strings.HasSuffix(commonDir, "/.git") {
					if m := strings.TrimSuffix(commonDir, "/.git"); m != "" {
						mainPath = m
					}
				}
				results[i] = agentWorktreeProbeResult{
					Repo:     true,
					Worktree: true,
					Path:     top,
					Main:     mainPath,
					Branch:   branch,
				}
			}
		default:
			return results, "", len(results) > 0
		}
	}
	return results, "", len(results) > 0
}

type agentWorktreeHostKey struct {
	ownerID int64
	hostID  int64
}

type agentWorktreeCacheKey struct {
	ownerID int64
	hostID  int64
	dir     string
}

type agentWorktreeEntry struct {
	key       agentWorktreeCacheKey
	wt        *agentWorktree // nil means confirmed not a linked worktree
	expiresAt time.Time
}

type agentWorktreeHostQueue struct {
	running         bool
	client          *ssh.Client
	pending         []string
	pendSet         map[string]struct{}
	inflight        map[string]struct{}
	pokes           map[string]func()
	watchers        map[string]struct{}
	trackedWatchers bool
}

type agentWorktreeCache struct {
	mu         sync.Mutex
	closed     bool
	lru        *list.List
	entries    map[agentWorktreeCacheKey]*list.Element
	errBackoff map[agentWorktreeCacheKey]time.Time
	hosts      map[agentWorktreeHostKey]*agentWorktreeHostQueue
	cancels    map[*context.CancelFunc]struct{}

	// Optional overrides for unit tests (zero/nil uses production defaults).
	ttl        time.Duration
	errTTL     time.Duration
	maxEntries int
	batchMax   int
	pendingMax int
	nowFn      func() time.Time
	execFn     func(ctx context.Context, ownerID, hostID int64, client *ssh.Client, dirs []string) ([]byte, error)
}

func (c *agentWorktreeCache) now() time.Time {
	if c != nil && c.nowFn != nil {
		return c.nowFn()
	}
	return time.Now()
}

func (c *agentWorktreeCache) ttlDuration() time.Duration {
	if c != nil && c.ttl > 0 {
		return c.ttl
	}
	return agentWorktreeTTL
}

func (c *agentWorktreeCache) errTTLDuration() time.Duration {
	if c != nil && c.errTTL > 0 {
		return c.errTTL
	}
	return agentWorktreeErrTTL
}

func (c *agentWorktreeCache) maxEntriesCap() int {
	if c != nil && c.maxEntries > 0 {
		return c.maxEntries
	}
	return agentWorktreeCacheMax
}

func (c *agentWorktreeCache) batchMaxCap() int {
	if c != nil && c.batchMax > 0 {
		return c.batchMax
	}
	return agentWorktreeBatchMax
}

func (c *agentWorktreeCache) pendingMaxCap() int {
	if c != nil && c.pendingMax > 0 {
		return c.pendingMax
	}
	return agentWorktreePendingMax
}

func (c *agentWorktreeCache) initLocked() {
	if c.lru == nil {
		c.lru = list.New()
	}
	if c.entries == nil {
		c.entries = map[agentWorktreeCacheKey]*list.Element{}
	}
	if c.errBackoff == nil {
		c.errBackoff = map[agentWorktreeCacheKey]time.Time{}
	}
	if c.hosts == nil {
		c.hosts = map[agentWorktreeHostKey]*agentWorktreeHostQueue{}
	}
	if c.cancels == nil {
		c.cancels = map[*context.CancelFunc]struct{}{}
	}
}

// lookup returns cached linked-worktree metadata for (ownerID, hostID, rawDir),
// or nil if the directory is not a linked worktree, uncached, or expired.
func (c *agentWorktreeCache) lookup(ownerID, hostID int64, rawDir string) *agentWorktree {
	if c == nil || ownerID <= 0 || hostID <= 0 {
		return nil
	}
	dir, ok := normalizeAgentWorktreeDir(rawDir)
	if !ok {
		return nil
	}
	key := agentWorktreeCacheKey{ownerID: ownerID, hostID: hostID, dir: dir}
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		return nil
	}
	elem, exists := c.entries[key]
	if !exists {
		return nil
	}
	ent := elem.Value.(*agentWorktreeEntry)
	if !now.Before(ent.expiresAt) {
		c.lru.Remove(elem)
		delete(c.entries, key)
		return nil
	}
	c.lru.MoveToFront(elem)
	return cloneAgentWorktree(ent.wt)
}

// decorateWorkspaces attaches cached linked-worktree metadata to every agent in
// workspaces without blocking or performing host I/O.
func (c *agentWorktreeCache) decorateWorkspaces(ownerID, hostID int64, workspaces []herdrWorkspace) {
	if c == nil || ownerID <= 0 || hostID <= 0 || len(workspaces) == 0 {
		return
	}
	for i := range workspaces {
		for j := range workspaces[i].Agents {
			a := &workspaces[i].Agents[j]
			a.Worktree = c.lookup(ownerID, hostID, a.Cwd)
		}
	}
}

// observeWorkspaces schedules asynchronous worktree recognition for any new or
// expired directories present in workspaces.
func (c *agentWorktreeCache) observeWorkspaces(ownerID, hostID int64, client *ssh.Client, workspaces []herdrWorkspace, watcherID string, poke func()) {
	if c == nil || ownerID <= 0 || hostID <= 0 || len(workspaces) == 0 {
		return
	}
	var dirs []string
	for _, w := range workspaces {
		for _, a := range w.Agents {
			if a.Cwd != "" {
				dirs = append(dirs, a.Cwd)
			}
		}
	}
	if len(dirs) == 0 {
		return
	}
	c.observeDirs(ownerID, hostID, client, dirs, watcherID, poke)
}

// observeDirs enqueues uncached, non-backed-off, non-in-flight directories for
// asynchronous batched SSH inspection on (ownerID, hostID). Never blocks.
func (c *agentWorktreeCache) observeDirs(ownerID, hostID int64, client *ssh.Client, rawDirs []string, watcherID string, poke func()) {
	if c == nil || ownerID <= 0 || hostID <= 0 || len(rawDirs) == 0 {
		return
	}
	now := c.now()
	c.mu.Lock()
	if c.closed || (client == nil && c.execFn == nil) {
		c.mu.Unlock()
		return
	}
	c.initLocked()

	hk := agentWorktreeHostKey{ownerID: ownerID, hostID: hostID}
	hq := c.hosts[hk]

	seen := make(map[string]struct{}, len(rawDirs))
	var toQueue []string
	needWait := false
	for _, raw := range rawDirs {
		dir, ok := normalizeAgentWorktreeDir(raw)
		if !ok {
			continue
		}
		if _, dup := seen[dir]; dup {
			continue
		}
		seen[dir] = struct{}{}
		ck := agentWorktreeCacheKey{ownerID: ownerID, hostID: hostID, dir: dir}
		if elem, exists := c.entries[ck]; exists {
			ent := elem.Value.(*agentWorktreeEntry)
			if now.Before(ent.expiresAt) {
				c.lru.MoveToFront(elem)
				continue
			}
			c.lru.Remove(elem)
			delete(c.entries, ck)
		}
		if until, backed := c.errBackoff[ck]; backed {
			if now.Before(until) {
				continue
			}
			delete(c.errBackoff, ck)
		}
		if hq != nil {
			if _, in := hq.inflight[dir]; in {
				needWait = true
				continue
			}
			if _, pend := hq.pendSet[dir]; pend {
				needWait = true
				continue
			}
		}
		toQueue = append(toQueue, dir)
	}
	if len(toQueue) == 0 && !needWait {
		c.mu.Unlock()
		return
	}
	if hq == nil {
		hq = &agentWorktreeHostQueue{
			pendSet:  map[string]struct{}{},
			inflight: map[string]struct{}{},
			pokes:    map[string]func(){},
			watchers: map[string]struct{}{},
		}
		c.hosts[hk] = hq
	}
	if client != nil {
		hq.client = client
	}
	if watcherID != "" {
		hq.trackedWatchers = true
		hq.watchers[watcherID] = struct{}{}
		if poke != nil {
			hq.pokes[watcherID] = poke
		}
	}
	pendingCap := c.pendingMaxCap()
	for _, d := range toQueue {
		if len(hq.pending) >= pendingCap {
			break
		}
		hq.pending = append(hq.pending, d)
		hq.pendSet[d] = struct{}{}
	}
	startWorker := !hq.running && len(hq.pending) > 0
	if startWorker {
		hq.running = true
	}
	c.mu.Unlock()

	if startWorker {
		go c.runHost(hk, hq)
	}
}

func (c *agentWorktreeCache) putLocked(key agentWorktreeCacheKey, wt *agentWorktree, expiresAt time.Time) bool {
	delete(c.errBackoff, key)
	if elem, exists := c.entries[key]; exists {
		ent := elem.Value.(*agentWorktreeEntry)
		changed := !sameAgentWorktree(ent.wt, wt)
		ent.wt = wt
		ent.expiresAt = expiresAt
		c.lru.MoveToFront(elem)
		return changed
	}
	maxCap := c.maxEntriesCap()
	for c.lru.Len() >= maxCap {
		back := c.lru.Back()
		if back == nil {
			break
		}
		c.lru.Remove(back)
		delete(c.entries, back.Value.(*agentWorktreeEntry).key)
	}
	elem := c.lru.PushFront(&agentWorktreeEntry{
		key:       key,
		wt:        wt,
		expiresAt: expiresAt,
	})
	c.entries[key] = elem
	return wt != nil
}

func (c *agentWorktreeCache) markErrLocked(key agentWorktreeCacheKey, now time.Time) {
	c.errBackoff[key] = now.Add(c.errTTLDuration())
	maxCap := c.maxEntriesCap()
	if len(c.errBackoff) <= maxCap {
		return
	}
	for k, until := range c.errBackoff {
		if !now.Before(until) {
			delete(c.errBackoff, k)
		}
	}
	for len(c.errBackoff) > maxCap {
		var oldestKey agentWorktreeCacheKey
		var oldestAt time.Time
		first := true
		for k, until := range c.errBackoff {
			if first || until.Before(oldestAt) {
				oldestKey, oldestAt, first = k, until, false
			}
		}
		delete(c.errBackoff, oldestKey)
	}
}

func (c *agentWorktreeCache) runHost(hk agentWorktreeHostKey, hq *agentWorktreeHostQueue) {
	for {
		c.mu.Lock()
		if c.closed || len(hq.pending) == 0 || (hq.trackedWatchers && len(hq.watchers) == 0) {
			hq.pending = nil
			clear(hq.pendSet)
			clear(hq.pokes)
			clear(hq.watchers)
			hq.trackedWatchers = false
			hq.running = false
			if len(hq.inflight) == 0 && c.hosts[hk] == hq {
				delete(c.hosts, hk)
			}
			c.mu.Unlock()
			return
		}
		batchMax := c.batchMaxCap()
		n := len(hq.pending)
		if n > batchMax {
			n = batchMax
		}
		batch := make([]string, n)
		copy(batch, hq.pending[:n])
		hq.pending = hq.pending[n:]
		for _, d := range batch {
			delete(hq.pendSet, d)
			hq.inflight[d] = struct{}{}
		}
		client := hq.client
		execFn := c.execFn
		ctx, cancel := context.WithTimeout(context.Background(), agentWorktreeExecTimeout)
		c.cancels[&cancel] = struct{}{}
		c.mu.Unlock()

		var out []byte
		var err error
		if execFn != nil {
			out, err = execFn(ctx, hk.ownerID, hk.hostID, client, batch)
		} else {
			var res sshx.ExecResult
			res, err = sshx.Exec(ctx, client, agentWorktreeBatchCommand(batch), agentWorktreeOutMax, sshx.ExecOptions{Interactive: false, AwaitSlot: 0})
			out = res.Out
		}
		cancel()

		now := c.now()
		c.mu.Lock()
		delete(c.cancels, &cancel)
		for _, d := range batch {
			delete(hq.inflight, d)
		}

		transportFailed := false
		changed := false
		if err != nil && (!errors.Is(err, sshx.ErrOutputTooLarge) || len(out) == 0) {
			transportFailed = true
			for _, d := range batch {
				c.markErrLocked(agentWorktreeCacheKey{ownerID: hk.ownerID, hostID: hk.hostID, dir: d}, now)
			}
		} else {
			results, globalErr, ok := parseAgentWorktreeBatch(out, len(batch))
			if !ok {
				transportFailed = true
				for _, d := range batch {
					c.markErrLocked(agentWorktreeCacheKey{ownerID: hk.ownerID, hostID: hk.hostID, dir: d}, now)
				}
			} else if globalErr != "" {
				if globalErr == "nogit" || globalErr == "oldgit" {
					exp := now.Add(c.ttlDuration())
					for _, d := range batch {
						k := agentWorktreeCacheKey{ownerID: hk.ownerID, hostID: hk.hostID, dir: d}
						if c.putLocked(k, nil, exp) {
							changed = true
						}
					}
				} else {
					transportFailed = true
					for _, d := range batch {
						c.markErrLocked(agentWorktreeCacheKey{ownerID: hk.ownerID, hostID: hk.hostID, dir: d}, now)
					}
				}
			} else {
				exp := now.Add(c.ttlDuration())
				for i, d := range batch {
					k := agentWorktreeCacheKey{ownerID: hk.ownerID, hostID: hk.hostID, dir: d}
					r, has := results[i]
					if !has || r.Reason == "timeout" {
						c.markErrLocked(k, now)
						continue
					}
					var wt *agentWorktree
					if r.Worktree && r.Path != "" {
						wt = &agentWorktree{Path: r.Path, Main: r.Main, Branch: r.Branch}
					}
					if c.putLocked(k, wt, exp) {
						changed = true
					}
				}
			}
		}

		var pokes []func()
		if changed && !c.closed {
			for _, fn := range hq.pokes {
				pokes = append(pokes, fn)
			}
		}
		if transportFailed && hq.client == client {
			// Same connection failed with no replacement from another session:
			// drop remaining pending dirs to avoid hammering a bad/busy link
			// without tainting them with long-cache entries or backoff.
			hq.pending = nil
			clear(hq.pendSet)
		}
		if len(hq.pending) == 0 {
			clear(hq.pokes)
			clear(hq.watchers)
			hq.trackedWatchers = false
		}
		c.mu.Unlock()

		for _, fn := range pokes {
			fn()
		}
	}
}

func (c *agentWorktreeCache) forgetSession(ownerID, hostID int64, watcherID string) {
	if c == nil || watcherID == "" {
		return
	}
	c.mu.Lock()
	if hq := c.hosts[agentWorktreeHostKey{ownerID: ownerID, hostID: hostID}]; hq != nil {
		delete(hq.pokes, watcherID)
		delete(hq.watchers, watcherID)
	}
	c.mu.Unlock()
}

func (c *agentWorktreeCache) forgetUser(ownerID int64) {
	if c == nil || ownerID <= 0 {
		return
	}
	c.mu.Lock()
	for k, elem := range c.entries {
		if k.ownerID == ownerID {
			c.lru.Remove(elem)
			delete(c.entries, k)
		}
	}
	for k := range c.errBackoff {
		if k.ownerID == ownerID {
			delete(c.errBackoff, k)
		}
	}
	for hk, hq := range c.hosts {
		if hk.ownerID == ownerID {
			hq.pending = nil
			clear(hq.pendSet)
			clear(hq.pokes)
			clear(hq.watchers)
			hq.trackedWatchers = false
		}
	}
	c.mu.Unlock()
}

func (c *agentWorktreeCache) shutdown() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.closed = true
	cancels := make([]context.CancelFunc, 0, len(c.cancels))
	for fn := range c.cancels {
		cancels = append(cancels, *fn)
	}
	clear(c.cancels)
	for _, hq := range c.hosts {
		hq.pending = nil
		clear(hq.pendSet)
		clear(hq.pokes)
		clear(hq.watchers)
		hq.trackedWatchers = false
	}
	clear(c.hosts)
	c.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}
