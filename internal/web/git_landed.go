package web

// Local-only (zero-network) batched Git landed-status probe for HostObserver.
//
// Classifies each distinct agent working directory on a host into one of:
//   - "dirty": uncommitted changes in the working tree or index
//   - "ahead": clean tree, local HEAD is ahead of a resolved local remote
//     tracking ref (upstream / origin/HEAD / origin/main / origin/master)
//   - "landed": clean tree, remote tracking ref exists locally, and HEAD is an
//     ancestor of that ref (ahead == 0)
//   - "unknown": not a git repository, no local remote tracking ref, or probe
//     error (conservative: never claims "landed" without a local remote ref)
//
// Throttled to at most once per 20 seconds per (ownerID, hostID, cwd), with an
// immediate bypass when an agent completes a turn.

import (
	"bytes"
	"context"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/sshx"
)

const (
	GitLandedDirty   = "dirty"
	GitLandedAhead   = "ahead"
	GitLandedLanded  = "landed"
	GitLandedUnknown = "unknown"

	gitLandedMinInterval = 20 * time.Second
	gitLandedBatchMax    = 32
	gitLandedOutMax      = 64 << 10
	gitLandedExecTimeout = 10 * time.Second
)

// GitLandedInfo summarizes local-only Git landed state for an agent directory.
type GitLandedInfo struct {
	State      string `json:"state"`
	Branch     string `json:"branch,omitempty"`
	BaseBranch string `json:"base_branch,omitempty"`
	Ahead      int    `json:"ahead,omitempty"`
	DirtyCount int    `json:"dirty_count,omitempty"`
	CheckedAt  int64  `json:"checked_at"`
}

func cloneGitLanded(in *GitLandedInfo) *GitLandedInfo {
	if in == nil {
		return nil
	}
	cp := *in
	return &cp
}

// classifyGitLanded converts raw local git probe facts into a conservative
// GitLandedInfo. When baseRef is empty (no local remote tracking ref exists),
// a clean repository is classified as "unknown" rather than "landed".
func classifyGitLanded(inRepo bool, branch string, dirtyCount int, baseRef, baseBranch string, ahead int, isAncestor bool, checkedAt int64) *GitLandedInfo {
	info := &GitLandedInfo{
		State:     GitLandedUnknown,
		CheckedAt: checkedAt,
	}
	if !inRepo {
		return info
	}
	info.Branch = strings.TrimSpace(branch)
	if baseBranch == "" && baseRef != "" {
		baseBranch = shortRemoteBaseBranch(baseRef)
	}
	info.BaseBranch = strings.TrimSpace(baseBranch)
	if dirtyCount > 0 {
		info.State = GitLandedDirty
		info.DirtyCount = dirtyCount
		if ahead > 0 {
			info.Ahead = ahead
		}
		return info
	}
	if baseRef == "" {
		info.State = GitLandedUnknown
		return info
	}
	if ahead > 0 {
		info.State = GitLandedAhead
		info.Ahead = ahead
		return info
	}
	if isAncestor && ahead == 0 {
		info.State = GitLandedLanded
		info.Ahead = 0
		return info
	}
	return info
}

func shortRemoteBaseBranch(ref string) string {
	ref = strings.TrimSpace(ref)
	switch {
	case strings.HasPrefix(ref, "refs/remotes/origin/"):
		return strings.TrimPrefix(ref, "refs/remotes/origin/")
	case strings.HasPrefix(ref, "refs/remotes/"):
		return strings.TrimPrefix(ref, "refs/remotes/")
	default:
		return ref
	}
}

const gitLandedBatchScript = `PATH="$HOME/.local/bin:$HOME/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"
export GIT_OPTIONAL_LOCKS=0 GIT_TERMINAL_PROMPT=0 GIT_NO_LAZY_FETCH=1 LC_ALL=C
printf 'GLBATCH1\0'
command -v git >/dev/null 2>&1 || { printf 'G\0nogit\0DONE\0'; exit 0; }
T=; K=
if command -v timeout >/dev/null 2>&1; then T=timeout; elif command -v gtimeout >/dev/null 2>&1; then T=gtimeout; fi
[ -n "$T" ] && $T -k 1 2 true 2>/dev/null && K='-k 2'
r() { s=$1; shift; if [ -n "$T" ]; then $T $K "$s" "$@"; else "$@"; fi; }
q() { r 3 git -c core.quotepath=false "$@"; }
i=0
for raw in "$@"; do
  (
    d=$raw
    case "$d" in '~') d=$HOME ;; '~/'*) d=$HOME/${d#'~/'} ;; esac
    if [ ! -d "$d" ] || ! cd -- "$d" 2>/dev/null; then
      printf 'D\0%d\0%d\0\0%d\0\0%d\0%d\0E\0' "$i" 0 0 -1 0
      exit 0
    fi
    inside=$(q rev-parse --is-inside-work-tree 2>/dev/null)
    if [ "$inside" != "true" ]; then
      printf 'D\0%d\0%d\0\0%d\0\0%d\0%d\0E\0' "$i" 0 0 -1 0
      exit 0
    fi
    br=$(q symbolic-ref -q --short HEAD 2>/dev/null) || br=""
    st=$(q status --porcelain 2>/dev/null)
    if [ -n "$st" ]; then
      dirty=$(printf '%s\n' "$st" | wc -l | tr -d ' \t')
    else
      dirty=0
    fi
    base=""
    oh=$(q symbolic-ref -q refs/remotes/origin/HEAD 2>/dev/null) || oh=""
    case "$oh" in
      refs/remotes/*)
        if q rev-parse --verify --quiet "$oh^{commit}" >/dev/null 2>&1; then
          base="$oh"
        fi
        ;;
    esac
    if [ -z "$base" ]; then
      for cand in refs/remotes/origin/main refs/remotes/origin/master; do
        if q rev-parse --verify --quiet "$cand^{commit}" >/dev/null 2>&1; then
          base="$cand"
          break
        fi
      done
    fi
    # Only honor @{upstream} if it equals the resolved remote default branch;
    # a feature branch tracking origin/feat-x must still be compared against
    # the default branch so unmerged branches are never misclassified as landed.
    if [ -n "$base" ]; then
      up=$(q rev-parse --verify --symbolic-full-name '@{upstream}' 2>/dev/null) || up=""
      if [ "$up" = "$base" ]; then
        base="$up"
      fi
    fi
    ahead=-1
    anc=0
    if [ -n "$base" ]; then
      cnt=$(q rev-list --count "$base..HEAD" 2>/dev/null) || cnt=""
      case "$cnt" in
        ''|*[!0-9]*) ahead=-1 ;;
        *) ahead=$cnt ;;
      esac
      if q merge-base --is-ancestor HEAD "$base" >/dev/null 2>&1; then
        anc=1
      fi
    fi
    printf 'D\0%d\0%d\0%s\0%s\0%s\0%s\0%s\0E\0' "$i" 1 "$br" "$dirty" "$base" "$ahead" "$anc"
  )
  i=$((i + 1))
done
printf 'DONE\0'
exit 0`

func gitLandedBatchCommand(dirs []string) string {
	if len(dirs) > gitLandedBatchMax {
		dirs = dirs[:gitLandedBatchMax]
	}
	var b strings.Builder
	b.WriteString("sh -c ")
	b.WriteString(sshx.QuoteShell(gitLandedBatchScript))
	b.WriteString(" corral")
	for _, d := range dirs {
		b.WriteByte(' ')
		b.WriteString(sshx.QuoteShell(d))
	}
	return b.String()
}

func parseGitLandedBatch(out []byte, n int, checkedAt int64) (map[int]*GitLandedInfo, bool) {
	const header = "GLBATCH1\x00"
	idx := bytes.Index(out, []byte(header))
	if idx < 0 {
		return nil, false
	}
	rest := out[idx+len(header):]
	parts := bytes.Split(rest, []byte{0})
	if len(parts) < 2 {
		return nil, false
	}
	tokens := parts[:len(parts)-1]
	res := make(map[int]*GitLandedInfo, n)
	for pos := 0; pos < len(tokens); {
		tag := string(tokens[pos])
		switch tag {
		case "DONE":
			return res, true
		case "G":
			if pos+1 >= len(tokens) {
				return res, len(res) > 0
			}
			pos += 2
		case "D":
			if pos+8 >= len(tokens) || string(tokens[pos+8]) != "E" {
				return res, len(res) > 0
			}
			i, err := strconv.Atoi(string(tokens[pos+1]))
			inRepo := string(tokens[pos+2]) == "1"
			branch := string(tokens[pos+3])
			dirtyCount, _ := strconv.Atoi(strings.TrimSpace(string(tokens[pos+4])))
			baseRef := strings.TrimSpace(string(tokens[pos+5]))
			ahead, errA := strconv.Atoi(strings.TrimSpace(string(tokens[pos+6])))
			if errA != nil {
				ahead = -1
			}
			isAnc := string(tokens[pos+7]) == "1"
			pos += 9
			if err != nil || i < 0 || i >= n {
				continue
			}
			res[i] = classifyGitLanded(inRepo, branch, dirtyCount, baseRef, shortRemoteBaseBranch(baseRef), ahead, isAnc, checkedAt)
		default:
			return res, len(res) > 0
		}
	}
	return res, len(res) > 0
}

type gitLandedCacheKey struct {
	ownerID int64
	hostID  int64
	cwd     string
}

type gitLandedCacheEntry struct {
	info      *GitLandedInfo
	checkedAt time.Time
}

type gitLandedCache struct {
	mu      sync.Mutex
	entries map[gitLandedCacheKey]gitLandedCacheEntry
}

func (c *gitLandedCache) getFresh(ownerID, hostID int64, cwd string, now time.Time) (*GitLandedInfo, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		return nil, false
	}
	e, ok := c.entries[gitLandedCacheKey{ownerID: ownerID, hostID: hostID, cwd: cwd}]
	if !ok {
		return nil, false
	}
	if now.Sub(e.checkedAt) >= gitLandedMinInterval {
		return cloneGitLanded(e.info), false
	}
	return cloneGitLanded(e.info), true
}

func (c *gitLandedCache) put(ownerID, hostID int64, cwd string, info *GitLandedInfo, now time.Time) {
	if info == nil || cwd == "" {
		return
	}
	c.mu.Lock()
	if c.entries == nil {
		c.entries = map[gitLandedCacheKey]gitLandedCacheEntry{}
	}
	c.entries[gitLandedCacheKey{ownerID: ownerID, hostID: hostID, cwd: cwd}] = gitLandedCacheEntry{
		info:      cloneGitLanded(info),
		checkedAt: now,
	}
	c.mu.Unlock()
}

func (c *gitLandedCache) forgetHost(ownerID, hostID int64) {
	c.mu.Lock()
	for k := range c.entries {
		if k.ownerID == ownerID && k.hostID == hostID {
			delete(c.entries, k)
		}
	}
	c.mu.Unlock()
}

func (c *gitLandedCache) forgetUser(ownerID int64) {
	c.mu.Lock()
	for k := range c.entries {
		if k.ownerID == ownerID {
			delete(c.entries, k)
		}
	}
	c.mu.Unlock()
}

// probeGitLandedBatch executes the single read-only local-only git landed probe
// for dirs over client. Registered in security_test.go.
func probeGitLandedBatch(ctx context.Context, client *ssh.Client, dirs []string, now time.Time) (map[string]*GitLandedInfo, error) {
	if client == nil || len(dirs) == 0 {
		return nil, nil
	}
	if len(dirs) > gitLandedBatchMax {
		dirs = dirs[:gitLandedBatchMax]
	}
	ectx, cancel := context.WithTimeout(ctx, gitLandedExecTimeout)
	defer cancel()
	res, err := sshx.Exec(ectx, client, gitLandedBatchCommand(dirs), gitLandedOutMax, sshx.ExecOptions{Interactive: false, AwaitSlot: 0})
	if err != nil {
		return nil, err
	}
	parsed, ok := parseGitLandedBatch(res.Out, len(dirs), now.Unix())
	if !ok {
		return nil, nil
	}
	out := make(map[string]*GitLandedInfo, len(parsed))
	for idx, info := range parsed {
		if idx >= 0 && idx < len(dirs) {
			out[dirs[idx]] = info
		}
	}
	return out, nil
}
