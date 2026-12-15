package web

// The git state of an agent's folder, for the chat page's session card: its
// branch, how far from its upstream, how much is not committed, its last
// commit, and how far it is from the remote's default branch (origin/HEAD,
// else origin/main or origin/master: commits, and the working tree's net
// change since they parted). Read only, and asked
// for only while the card is open: one short command on the host, cached a
// little while, never two at once for the same folder. The pull request of
// the branch is asked of gh apart (a network call from the host), cached
// longer.
//
// Nothing of the request goes into the command but the folder, which is the
// pane's own (from herdr or tmux, not from the page), passed as an argument.
// No remote's URL is read or answered (one may hold a token). git is kept
// from taking its optional index lock (an agent's own git beside it would
// fail on it: git older than 2.15 cannot be, and is not asked), from
// fetching what a partial clone lacks, from prompting, and from running the
// fsmonitor, an external diff or textconv. What it may still run is what
// the person configured for their own git (a clean filter, as Git LFS's,
// when a file's contents are compared): no more than their own "git status"
// in that terminal runs — a repository's own files can name a filter, not
// give it a program. Where the host has no timeout(1) (gtimeout on a Mac),
// the commands that may take long (status, the diff) are not run at all: a
// given-up command keeps its channel, and the connection's quota of side
// operations shared with the conversation's reads, until it ends itself.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/term"
)

const (
	gitInfoTTL  = 5 * time.Second // (kept by the pane: a folder changed meanwhile shows within this)
	gitPRTTL    = 2 * time.Minute
	gitOutMax   = 64 << 10
	gitPaneMax  = 64
	gitWaitTime = 15 * time.Second
	gitWork     = 30 * time.Second // (a call's own, past the asker's wait: the host's commands are bounded shorter)
)

// gitInfoCommand prints the folder's git state as lines a parser reads (see
// parseGitInfo). Fixed script; the folder is its only argument.
func gitInfoCommand(dir string) string {
	script := `PATH="$HOME/.local/bin:$HOME/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"; ` +
		`export GIT_OPTIONAL_LOCKS=0 GIT_TERMINAL_PROMPT=0 GIT_NO_LAZY_FETCH=1 LC_ALL=C; ` +
		`cd -- "$1" 2>/dev/null || { echo 'E nodir'; exit 0; }; ` +
		`command -v git >/dev/null 2>&1 || { echo 'E nogit'; exit 0; }; ` +
		// (Every command bounded, killed where it does not end on being told to: -k where timeout(1) has it.
		// A command out of time exits 124 (coreutils) or 143 (BusyBox), 137 killed; git's own failure is 128.)
		`T=; K=; if command -v timeout >/dev/null 2>&1; then T=timeout; elif command -v gtimeout >/dev/null 2>&1; then T=gtimeout; fi; ` +
		`[ -n "$T" ] && $T -k 1 2 true 2>/dev/null && K='-k 2'; ` +
		`r() { s=$1; shift; if [ -n "$T" ]; then $T $K "$s" "$@"; else "$@"; fi; }; ` +
		// (2.15: GIT_OPTIONAL_LOCKS. Before 2.36 core.fsmonitor is a hook's path: off is "", not "false".)
		`v=$(r 3 git version 2>/dev/null) || { case $? in 124|137|143) echo 'E timeout' ;; *) echo 'E nogit' ;; esac; exit 0; }; ` +
		`set -- $(printf '%s\n' "$v" | sed -n 's/^git version \([0-9]*\)\.\([0-9]*\).*/\1 \2/p'); ` +
		`[ -n "$2" ] && { [ "$1" -gt 2 ] || [ "$2" -ge 15 ]; } || { echo 'E oldgit'; exit 0; }; ` +
		`if [ "$1" -gt 2 ] || [ "$2" -ge 36 ]; then FS=false; else FS=; fi; ` +
		`q() { r 3 git -c core.fsmonitor=$FS -c core.quotepath=true -c i18n.logOutputEncoding=UTF-8 "$@"; }; ` +
		`top=$(q rev-parse --show-toplevel 2>/dev/null) || { case $? in 124|137|143) echo 'E timeout' ;; *) echo 'E norepo' ;; esac; exit 0; }; ` +
		`printf 'TOP %s\n' "$top"; ` +
		`gd=$(q rev-parse --git-dir 2>/dev/null); gc=$(q rev-parse --git-common-dir 2>/dev/null); ` +
		`if [ -n "$gd" ] && [ -n "$gc" ]; then ` +
		`gd=$(cd -- "$gd" 2>/dev/null && pwd -P); gc=$(cd -- "$gc" 2>/dev/null && pwd -P); ` +
		`if [ -n "$gd" ] && [ -n "$gc" ] && [ "$gd" != "$gc" ]; then ` +
		`printf 'WT %s\n' "$gc"; ` +
		`wtout=$(q worktree list --porcelain 2>/dev/null) && printf 'WTN %s\n' "$(printf '%s\n' "$wtout" | awk '/^worktree /{c++} END{print c+0}')"; ` +
		`fi; fi; ` +
		`if [ -n "$T" ] && st=$(r 6 git -c core.fsmonitor=$FS status --porcelain=v2 --branch --untracked-files=normal 2>/dev/null); then ` +
		`printf '%s\n' "$st" | awk '/^# branch\./{print; next} /^[12u] /{c++} /^\? /{u++} END{printf "N %d %d\n", c, u}'; ` +
		// (The status not read: its branch at least — detached said only where git says so, exit 1.)
		`else echo 'E status'; if b=$(q symbolic-ref -q --short HEAD 2>/dev/null); then printf '# branch.head %s\n' "$b"; elif [ $? -eq 1 ]; then echo '# branch.head (detached)'; fi; fi; ` +
		`q log -1 --no-show-signature --encoding=UTF-8 --format='LAST %h %ct %s' 2>/dev/null; ` +
		`base=$(q symbolic-ref -q --short refs/remotes/origin/HEAD 2>/dev/null); ` +
		`[ -n "$base" ] || for b in origin/main origin/master; do q rev-parse -q --verify "refs/remotes/$b" >/dev/null 2>&1 && { base=$b; break; }; done; ` +
		// (A partial clone may lack what the diff reads, and fetch it: no diff there.)
		`partial=$(q config --get extensions.partialclone 2>/dev/null; q config --bool --get-regexp '^remote\..*\.promisor$' 2>/dev/null | grep ' true$'); ` +
		`if [ -n "$base" ]; then printf 'BASE %s\n' "$base"; ` +
		`if [ -n "$T" ] && [ -z "$partial" ] && mb=$(q merge-base HEAD "$base" 2>/dev/null); then ` +
		`printf 'BASEAHEAD %s\n' "$(q rev-list --count "$mb..HEAD" 2>/dev/null)"; ` +
		`d=$(r 4 git -c core.fsmonitor=$FS diff --no-ext-diff --no-textconv --shortstat "$mb" 2>/dev/null) && printf 'DIFF %s\n' "$d"; fi; fi; ` +
		`exit 0`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(dir)
}

// gitPRCommand prints, as JSON, the pull request of the branch given, as gh
// knows it — where the folder is still that repository on that branch (the
// card asks of what it read a moment before: of another, MOVED, asked again,
// nothing kept). NOGH where there is no gh; NOPR where gh says there is
// none; PRERR where it could not say (not signed in, no network, too slow,
// no timeout(1) to bound it with). Fixed script; the folder, the
// repository's top and the branch are its arguments.
func gitPRCommand(dir, root, branch string) string {
	script := `PATH="$HOME/.local/bin:$HOME/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"; ` +
		`export GH_PROMPT_DISABLED=1 GH_NO_UPDATE_NOTIFIER=1 GIT_TERMINAL_PROMPT=0 GIT_NO_LAZY_FETCH=1 GIT_OPTIONAL_LOCKS=0 NO_COLOR=1; ` +
		`cd -- "$1" 2>/dev/null || { echo PRERR; exit 0; }; ` +
		`command -v gh >/dev/null 2>&1 || { echo NOGH; exit 0; }; ` +
		`T=; if command -v timeout >/dev/null 2>&1; then T=timeout; elif command -v gtimeout >/dev/null 2>&1; then T=gtimeout; else echo PRERR; exit 0; fi; ` +
		`K=; $T -k 1 2 true 2>/dev/null && K='-k 2'; ` +
		`[ "$($T $K 3 git rev-parse --show-toplevel 2>/dev/null)" = "$2" ] && [ "$($T $K 3 git symbolic-ref -q --short HEAD 2>/dev/null)" = "$3" ] || { echo MOVED; exit 0; }; ` +
		`if out=$($T $K 8 gh pr view "$3" --json number,state,title,url,isDraft 2>&1); then printf '%s\n' "$out"; ` +
		`elif printf '%s' "$out" | grep -qi 'no pull requests found'; then echo NOPR; else echo PRERR; fi; exit 0`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(dir) + " " + sshx.QuoteShell(root) + " " + sshx.QuoteShell(branch)
}

// gitCommand is the card's one or the other: its git state, or the pull
// request of a repository's branch.
func gitCommand(pr bool, dir, root, branch string) string {
	if pr {
		return gitPRCommand(dir, root, branch)
	}
	return gitInfoCommand(dir)
}

type gitLast struct {
	Hash    string `json:"hash"`
	Time    int64  `json:"time"`
	Subject string `json:"subject"`
}

type gitDiff struct {
	Files int `json:"files"`
	Add   int `json:"add"`
	Del   int `json:"del"`
}

type gitInfo struct {
	Repo   bool   `json:"repo"`
	Reason string `json:"reason,omitempty"` // (not a repo:) nodir, nogit, norepo, oldgit (timeout: not answered, not kept)
	Dir    string `json:"dir,omitempty"`    // the folder asked of (the pane's own)
	Root   string `json:"root,omitempty"`
	// The branch; "" with Detached at a commit.
	Branch   string `json:"branch,omitempty"`
	Detached bool   `json:"detached,omitempty"`
	// Its upstream, and the commits each has the other has not ("" none).
	Upstream string `json:"upstream,omitempty"`
	Ahead    int    `json:"ahead,omitempty"`
	Behind   int    `json:"behind,omitempty"`
	// Files changed but not committed, and files git does not track (not
	// ignored); Status false where the status could not be read in time.
	Status    bool     `json:"status"`
	Changed   int      `json:"changed"`
	Untracked int      `json:"untracked"`
	Last      *gitLast `json:"last,omitempty"`
	// The remote's default branch, the commits since the branch left it, and
	// the working tree's net change since then (tracked files only).
	Base      string   `json:"base,omitempty"`
	BaseAhead int      `json:"base_ahead,omitempty"`
	Diff      *gitDiff `json:"diff,omitempty"`
	// Linked git worktree metadata (omitted for the main checkout).
	Worktree      bool   `json:"worktree,omitempty"`
	WorktreeMain  string `json:"worktree_main,omitempty"`
	WorktreeCount int    `json:"worktree_count,omitempty"`
}

// parseGitInfo reads gitInfoCommand's lines.
func parseGitInfo(out string) gitInfo {
	var g gitInfo
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		key, rest, _ := strings.Cut(line, " ")
		switch key {
		case "E":
			if rest == "status" {
				continue // (the rest may still be read)
			}
			return gitInfo{Reason: rest}
		case "TOP":
			g.Repo, g.Root = true, rest
		case "#":
			k, v, _ := strings.Cut(rest, " ")
			switch k {
			case "branch.head":
				if v == "(detached)" {
					g.Detached = true
				} else {
					g.Branch = v
				}
			case "branch.upstream":
				g.Upstream = v
			case "branch.ab":
				a, b, _ := strings.Cut(v, " ")
				g.Ahead, _ = strconv.Atoi(strings.TrimPrefix(a, "+"))
				g.Behind, _ = strconv.Atoi(strings.TrimPrefix(b, "-"))
			}
		case "N":
			c, u, _ := strings.Cut(rest, " ")
			g.Status = true
			g.Changed, _ = strconv.Atoi(c)
			g.Untracked, _ = strconv.Atoi(u)
		case "LAST":
			f := strings.SplitN(rest, " ", 3)
			if len(f) == 3 {
				t, _ := strconv.ParseInt(f[1], 10, 64)
				g.Last = &gitLast{Hash: f[0], Time: t, Subject: f[2]}
			}
		case "BASE":
			g.Base = rest
		case "BASEAHEAD":
			g.BaseAhead, _ = strconv.Atoi(rest)
		case "DIFF":
			g.Diff = parseShortstat(rest)
		case "WT":
			g.Worktree = true
			if strings.HasSuffix(rest, "/.git") {
				if m := strings.TrimSuffix(rest, "/.git"); m != "" {
					g.WorktreeMain = m
				}
			}
		case "WTN":
			if n, err := strconv.Atoi(rest); err == nil && n > 0 {
				g.WorktreeCount = n
			}
		}
	}
	if !g.Repo {
		g = gitInfo{Reason: "norepo"}
	}
	return g
}

// parseShortstat reads git's "3 files changed, 10 insertions(+), 2
// deletions(-)" (each part may be missing; nothing at all is no change).
func parseShortstat(s string) *gitDiff {
	d := &gitDiff{}
	for _, part := range strings.Split(s, ",") {
		f := strings.Fields(part)
		if len(f) < 2 {
			continue
		}
		n, err := strconv.Atoi(f[0])
		if err != nil {
			continue
		}
		switch {
		case strings.HasPrefix(f[1], "file"):
			d.Files = n
		case strings.HasPrefix(f[1], "insertion"):
			d.Add = n
		case strings.HasPrefix(f[1], "deletion"):
			d.Del = n
		}
	}
	return d
}

// errGitUnsaid: gh could not say (not signed in, no network, too slow).
var errGitUnsaid = errors.New("gh could not say")

// errGitNoDir: where the pane is was not told (an answer, not kept).
var errGitNoDir = errors.New("the pane's folder is not known")

type gitPR struct {
	Number int    `json:"number"`
	State  string `json:"state"`
	Title  string `json:"title"`
	URL    string `json:"url"`
	Draft  bool   `json:"draft"`
}

// parseGitPR reads gitPRCommand's answer: gh false where there is no gh; pr
// nil where there is none; ok false where gh could not say (nothing then to
// keep: asked again next time).
func parseGitPR(out string) (gh bool, pr *gitPR, ok bool) {
	out = strings.TrimSpace(out)
	switch out {
	case "NOGH":
		return false, nil, true
	case "NOPR":
		return true, nil, true
	case "PRERR", "MOVED", "":
		return true, nil, false
	}
	var v struct {
		Number  int    `json:"number"`
		State   string `json:"state"`
		Title   string `json:"title"`
		URL     string `json:"url"`
		IsDraft bool   `json:"isDraft"`
	}
	if json.Unmarshal([]byte(out), &v) != nil || v.Number <= 0 || !strings.HasPrefix(v.URL, "https://") || strings.ContainsAny(v.URL, " \"<>\r\n") {
		return true, nil, false
	}
	return true, &gitPR{Number: v.Number, State: v.State, Title: v.Title, URL: v.URL, Draft: v.IsDraft}, true
}

// gitCalls caches each folder's answer a while, and has a second asker of
// one under way wait for it rather than ask the host again. An answer is
// kept as the JSON it is sent as — its bytes and nothing else, so what it
// holds is what it counts (the parsed answer's strings kept the host's
// whole output alive behind them: three reviews running, 11-15) — only
// its while (ttl) and no longer; at most gitCacheMax of them, gitCacheBytes
// in all, the oldest going first: keys the page varies (a file's path)
// cannot grow it past that.
type gitCalls struct {
	mu    sync.Mutex
	m     map[string]*gitCall
	bytes int
}

type gitCall struct {
	done chan struct{}
	at   time.Time
	ttl  time.Duration
	b    []byte
	err  error
}

const (
	gitCacheMax   = 64
	gitCacheBytes = 32 << 20
)

// f runs on a context of its own (gitWork long), not the first asker's: one
// asker giving up does not fail the others, nor end what still runs.
func (c *gitCalls) do(ctx context.Context, key string, ttl time.Duration, f func(context.Context) ([]byte, error)) ([]byte, error) {
	c.mu.Lock()
	if c.m == nil {
		c.m = map[string]*gitCall{}
	}
	if e, ok := c.m[key]; ok {
		select {
		case <-e.done:
			if e.err == nil && time.Since(e.at) < ttl {
				c.mu.Unlock()
				return e.b, nil
			}
		default:
			c.mu.Unlock()
			select {
			case <-e.done:
				return e.b, e.err
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
	c.sweep(gitCacheMax - 1)
	e := &gitCall{done: make(chan struct{}), ttl: ttl}
	c.m[key] = e
	c.mu.Unlock()
	go func() {
		wctx, cancel := context.WithTimeout(context.Background(), gitWork)
		defer cancel()
		began := time.Now()
		b, err := f(wctx)
		c.mu.Lock()
		e.b, e.err, e.at = b, err, began
		if c.m[key] == e {
			if err != nil {
				delete(c.m, key)
			} else {
				c.bytes += len(e.b)
				c.sweep(gitCacheMax)
			}
		}
		close(e.done)
		c.mu.Unlock()
	}()
	select {
	case <-e.done:
		return e.b, e.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// sweep (c.mu held): answers past their while go; then, while there are more
// than max or more than gitCacheBytes, the oldest answered. (One still being
// asked is not dropped: the host's own quota of side operations bounds those.)
func (c *gitCalls) sweep(max int) {
	var done []string
	for k, x := range c.m {
		if x.at.IsZero() { // (still being asked: at is set, under c.mu, as it is answered)
			continue
		}
		if time.Since(x.at) >= x.ttl {
			c.drop(k)
			continue
		}
		done = append(done, k)
	}
	if len(c.m) <= max && c.bytes <= gitCacheBytes {
		return
	}
	sort.Slice(done, func(i, j int) bool {
		ti, tj := c.m[done[i]].at, c.m[done[j]].at
		if !ti.Equal(tj) {
			return ti.Before(tj)
		}
		return done[i] < done[j]
	})
	for _, k := range done {
		if len(c.m) <= max && c.bytes <= gitCacheBytes {
			break
		}
		c.drop(k)
	}
}

func (c *gitCalls) drop(k string) {
	c.bytes -= len(c.m[k].b)
	delete(c.m, k)
}

// gitPane: the pane the page names as the host is asked of it (paneCwd) — a
// herdr pane's id, of its form; a tmux pane's of its ("%3"); anything else
// of a tmux session's as none, its active pane (so not a key of the cache
// it could vary: review, 11-15).
func gitPane(sess *term.Session, pane string) (string, bool) {
	if pane == "" {
		return "", true
	}
	if len(pane) > gitPaneMax {
		return "", false
	}
	if sess.CurrentPersistence() != "herdr" {
		// (A tmux pane of its form is asked of — paneCwd; anything else, as none: its active one.)
		if tmuxPaneID.MatchString(pane) {
			return pane, true
		}
		return "", true
	}
	if !herdrPaneID.MatchString(pane) {
		return "", false
	}
	return pane, true
}

// GET /api/sessions/{id}/git[?pane=]: the folder's git state (gitInfo).
// GET /api/sessions/{id}/git/pr[?pane=]: {gh, pr} of its branch.
func (s *Server) apiGitInfo(w http.ResponseWriter, r *http.Request) { s.gitAnswer(w, r, false) }
func (s *Server) apiGitPR(w http.ResponseWriter, r *http.Request)   { s.gitAnswer(w, r, true) }

func (s *Server) gitAnswer(w http.ResponseWriter, r *http.Request, pr bool) {
	sess, ok := s.runningSession(w, r)
	if !ok {
		return
	}
	pane, ok := gitPane(sess, r.URL.Query().Get("pane"))
	if !ok {
		writeError(w, http.StatusBadRequest, "bad_request", "no such pane")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), gitWaitTime)
	defer cancel()
	w.Header().Set("Cache-Control", "no-store")
	kind, ttl := "info", gitInfoTTL
	if pr {
		kind, ttl = "pr", gitPRTTL
	}
	// (Kept by the pane, so that a kept answer asks nothing of the host — not
	// even where the pane is: that is a side operation too.)
	key := kind + "\x00" + sess.ID + "\x00" + pane
	root, branch := "", ""
	if pr {
		// (A pull request is of a repository's branch: kept by them, as the page read them a moment
		// before — not one of the folder before shown with the git state of the folder after.)
		root, branch = r.URL.Query().Get("root"), r.URL.Query().Get("branch")
		// (A branch's name as git allows it, roughly: no space, no control; not an option — gh takes no "--".)
		if _, ok := cleanRemotePath(root); !ok || branch == "" || len(branch) > 256 || strings.HasPrefix(branch, "-") ||
			strings.ContainsFunc(branch, func(c rune) bool { return c <= ' ' || c == 0x7f || c == '~' || c == '^' || c == ':' || c == '\\' }) {
			writeError(w, http.StatusBadRequest, "bad_request", "no such branch")
			return
		}
		key += "\x00" + root + "\x00" + branch
	}
	v, err := s.gitCalls.do(ctx, key, ttl, func(ctx context.Context) ([]byte, error) {
		cwd, err := s.paneCwdInteractive(ctx, sess, pane, pr)
		if err != nil {
			return nil, err
		}
		if cwd == "" {
			return nil, errGitNoDir // (herdr or tmux could not say, or said nothing: asked again next time)
		}
		var await time.Duration
		if pr {
			await = 2 * time.Second
		}
		res, err := sshx.Exec(ctx, sess.Client(), gitCommand(pr, cwd, root, branch), gitOutMax, sshx.ExecOptions{Interactive: pr, AwaitSlot: await})
		out := res.Out
		if err != nil {
			return nil, err // (cut short, too long, failed: nothing kept)
		}
		if pr {
			gh, p, ok := parseGitPR(string(out))
			if !ok {
				return nil, errGitUnsaid
			}
			return json.Marshal(map[string]any{"gh": gh, "pr": p})
		}
		g := parseGitInfo(string(out))
		if g.Reason == "timeout" {
			return nil, errGitUnsaid
		}
		g.Dir = cwd
		return json.Marshal(g)
	})
	switch {
	case errors.Is(err, errGitNoDir):
		if pr {
			writeJSON(w, http.StatusOK, map[string]any{"gh": false, "pr": nil})
		} else {
			writeJSON(w, http.StatusOK, gitInfo{Reason: "nodir"})
		}
	case errors.Is(err, sshx.ErrBusy):
		writeSSHChannelsBusy(w)
	case err != nil:
		writeError(w, http.StatusBadGateway, "host_error", "the host did not say")
	default:
		writeJSONBytes(w, r, http.StatusOK, v)
	}
}
