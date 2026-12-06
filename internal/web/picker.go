package web

// Choosing what to open on a host. A host has no fixed choice: opening it
// connects, looks for tmux and herdr there and lists their sessions, and the
// user picks one (or a new tmux session, or a plain shell). The connection
// is kept a short while for the pick, so the host is connected to (and its
// password asked for) once.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
)

// What can be opened.
const (
	openShell   = "shell"    // a plain login shell
	openTmux    = "tmux"     // an existing tmux session (Name)
	openTmuxNew = "tmux_new" // a new tmux session, named by the gateway
	openHerdr   = "herdr"    // a herdr session (Name; "" is herdr's default)
	// A new herdr session, named by the gateway. herdr has no way to start
	// only a new one: a session of that name made meanwhile is attached.
	openHerdrNew = "herdr_new"
)

type openChoice struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

func (c *openChoice) valid() bool {
	switch c.Kind {
	case openShell:
		return c.Name == ""
	case openTmuxNew, openHerdrNew:
		return c.Name == "" || tmuxNameRE.MatchString(c.Name)
	case openTmux:
		return tmuxNameRE.MatchString(c.Name)
	case openHerdr:
		return c.Name == "" || tmuxNameRE.MatchString(c.Name)
	}
	return false
}

// validSessionDisplayName reports whether s is an acceptable Corral display
// name for a session whose remote multiplexer cannot be renamed (e.g. herdr)
// or a plain shell: 1..64 visible runes, no control characters.
func validSessionDisplayName(s string) bool {
	if s == "" || !utf8.ValidString(s) {
		return false
	}
	n := 0
	for _, r := range s {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return false
		}
		n++
		if n > 64 {
			return false
		}
	}
	return n > 0
}

// herdrDisplayKey normalizes a herdr session name for session_names lookups:
// herdr's default session is stored under "default".
func herdrDisplayKey(name string) string {
	if name == "" {
		return "default"
	}
	return name
}

var tmuxSessionIDRE = regexp.MustCompile(`^\$[0-9]+$`)

// tmuxResolveSessionIDCommand resolves oldName (validated against tmuxNameRE)
// to its immutable tmux #{session_id} along with server #{pid} and #{socket_path}
// without mutating anything.
// Exit code 13 ("no_tmux") indicates tmux is not installed; exit code 11
// ("missing") indicates the session was not found.
func tmuxResolveSessionIDCommand(name string) string {
	script := `PATH="$HOME/.local/bin:$HOME/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"; ` +
		`unset TMUX TMUX_PANE; ` +
		`command -v tmux >/dev/null 2>&1 || { echo no_tmux; exit 13; }; ` +
		`cur_id=$(tmux -u display-message -p -t "=$1:" '#{session_id}' 2>/dev/null); ` +
		`case "$cur_id" in '$'[0-9]*) case "${cur_id#\$}" in ''|*[!0-9]*) cur_id="" ;; esac;; *) cur_id="" ;; esac; ` +
		`[ -n "$cur_id" ] || { echo missing; exit 11; }; ` +
		`srv=$(tmux -u display-message -p -t "$cur_id:" '#{pid} #{socket_path}' 2>/dev/null || true); ` +
		`if [ -n "$srv" ]; then printf '%s %s\n' "$cur_id" "$srv"; else printf '%s\n' "$cur_id"; fi`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(name)
}

// parseTmuxSessionIdentity parses the output of tmuxResolveSessionIDCommand:
// either "<session_id> <server_pid> <socket_path>" or legacy "<session_id>".
func parseTmuxSessionIdentity(raw string) (sessionID, serverPID, socketPath string) {
	line := strings.TrimSpace(raw)
	if idx := strings.IndexByte(line, '\n'); idx >= 0 {
		line = strings.TrimSpace(line[:idx])
	}
	if line == "" {
		return "", "", ""
	}
	parts := strings.SplitN(line, " ", 3)
	if !tmuxSessionIDRE.MatchString(parts[0]) {
		return "", "", ""
	}
	sessionID = parts[0]
	if len(parts) >= 2 && isDigits(parts[1]) {
		if n, err := strconv.ParseInt(parts[1], 10, 64); err == nil && n > 0 {
			serverPID = parts[1]
		}
	}
	if len(parts) == 3 {
		sock := unescapeTmuxField(parts[2])
		if isValidTmuxSocketPath(sock) {
			socketPath = sock
		}
	}
	return sessionID, serverPID, socketPath
}

// tmuxPrefixCommand reads the effective tmux prefix key for the named session
// (checking the session option first, then falling back to the global prefix).
// Output is a single line containing the raw tmux key name (e.g. "C-b", "C-a",
// "M-a"), or empty if unavailable. Exit code 13 indicates tmux is not found.
func tmuxPrefixCommand(name string) string {
	script := `PATH="$HOME/.local/bin:$HOME/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"; ` +
		`command -v tmux >/dev/null 2>&1 || exit 13; ` +
		`p=""; ` +
		`if [ -n "$1" ]; then p=$(tmux -u show-options -v -t "=$1:" prefix 2>/dev/null || true); fi; ` +
		`if [ -z "$p" ]; then p=$(tmux -u show-options -gv prefix 2>/dev/null || true); fi; ` +
		`printf '%s\n' "$p"`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(name)
}

const defaultTmuxPrefix = "C-b"

// isTmuxCtrlChar reports whether b is a single ASCII punctuation/digit symbol
// accepted with Ctrl (matching web/src/terminal/keys.ts ctrlChar, excluding
// backslash which conflicts with macro token escaping).
func isTmuxCtrlChar(b byte) bool {
	switch b {
	case '@', '[', ']', '^', '_', '-', '?', '2', '3', '4', '5', '6', '7', '8':
		return true
	}
	return false
}

// isTmuxMetaSafeChar reports whether b is a single printable ASCII character
// accepted with Meta/Alt (excluding quotes, backslash, comma, whitespace).
func isTmuxMetaSafeChar(b byte) bool {
	if b < 0x21 || b > 0x7e {
		return false
	}
	switch b {
	case '"', '\'', '\\', ',':
		return false
	}
	return true
}

// parseTmuxPrefix strictly validates a tmux prefix key name returned by
// `tmux show-options` (only accepting C-x, M-x, or C-M-x / M-C-x forms that
// map unambiguously to terminal key bytes) and returns its normalized form.
func parseTmuxPrefix(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 16 || strings.ContainsAny(s, " \t\r\n") {
		return "", false
	}
	var ctrl, meta bool
	rest := s
	for {
		if strings.HasPrefix(rest, "C-") && !ctrl {
			ctrl = true
			rest = rest[2:]
		} else if strings.HasPrefix(rest, "M-") && !meta {
			meta = true
			rest = rest[2:]
		} else {
			break
		}
	}
	if !ctrl && !meta {
		return "", false
	}
	prefix := ""
	if ctrl {
		prefix += "C-"
	}
	if meta {
		prefix += "M-"
	}
	if strings.EqualFold(rest, "Space") {
		return prefix + "Space", true
	}
	if len(rest) != 1 {
		return "", false
	}
	b := rest[0]
	if ctrl {
		if b >= 'A' && b <= 'Z' {
			b += 'a' - 'A'
		}
		if (b >= 'a' && b <= 'z') || isTmuxCtrlChar(b) {
			return prefix + string(b), true
		}
		return "", false
	}
	if isTmuxMetaSafeChar(b) {
		return prefix + string(b), true
	}
	return "", false
}

// tmuxRenameCommand renames an existing tmux session identified by boundID
// (must match tmuxSessionIDRE) from oldName to newName after verifying
// oldName still resolves to boundID and newName does not already exist.
// Never falls back to renaming by name when boundID is empty or missing.
// Exit codes: 10 ("duplicate"), 11 ("missing"), 12 ("mismatch").
func tmuxRenameCommand(oldName, newName, boundID string) string {
	if !tmuxSessionIDRE.MatchString(boundID) {
		boundID = ""
	}
	script := `PATH="$HOME/.local/bin:$HOME/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"; ` +
		`command -v tmux >/dev/null 2>&1 || { echo missing; exit 11; }; ` +
		`[ -n "$3" ] || { echo missing; exit 11; }; ` +
		`cur_id=$(tmux -u display-message -p -t "=$1:" '#{session_id}' 2>/dev/null); ` +
		`case "$cur_id" in '$'[0-9]*) case "${cur_id#\$}" in ''|*[!0-9]*) cur_id="" ;; esac;; *) cur_id="" ;; esac; ` +
		`if [ "$cur_id" != "$3" ]; then ` +
		`if [ -n "$cur_id" ] || tmux -u has-session -t "$3" >/dev/null 2>&1; then echo mismatch; exit 12; fi; ` +
		`echo missing; exit 11; ` +
		`fi; ` +
		`tmux -u has-session -t "=$2" >/dev/null 2>&1 && { echo duplicate; exit 10; }; ` +
		`out=$(tmux -u rename-session -t "$3:" -- "$2" 2>&1) && { printf '%s\n' "$3"; exit 0; }; ` +
		`case "$out" in *"duplicate session"*) echo duplicate; exit 10;; *"can't find session"*|*"no server running"*) echo missing; exit 11;; esac; ` +
		`printf "%s\n" "$out" >&2; exit 1`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(oldName) + " " + sshx.QuoteShell(newName) + " " + sshx.QuoteShell(boundID)
}

// What a host has to choose from.
type tmuxSession struct {
	Name       string `json:"name"`
	Windows    int    `json:"windows"`
	Attached   bool   `json:"attached"` // a client is attached (elsewhere, or a Corral terminal)
	ID         string `json:"-"`        // immutable tmux #{session_id} (e.g. "$0"), when available
	ServerPID  string `json:"-"`        // tmux server #{pid}, when available
	SocketPath string `json:"-"`        // tmux server #{socket_path}, when available
}

type herdrChoice struct {
	Name        string `json:"name"`
	DisplayName string `json:"display_name,omitempty"`
	Default     bool   `json:"default"`
	Running     bool   `json:"running"` // a stopped one starts again when opened
}

type hostChoices struct {
	Tmux      bool          `json:"tmux"` // installed
	TmuxList  []tmuxSession `json:"tmux_sessions"`
	Herdr     bool          `json:"herdr"`
	HerdrList []herdrChoice `json:"herdr_sessions"`
	// The host could not be asked (it took too long, or failed): a new tmux
	// session and a plain shell are offered.
	Unknown bool `json:"unknown,omitempty"`
	// Experience level summary computed from this probe, host auth, and corrald state.
	CorraldRunning  bool   `json:"corrald_running,omitempty"`
	ExperienceLevel string `json:"experience_level,omitempty"`
}

const probeTimeout = 6 * time.Second

// tmuxListCommand lists the tmux sessions of the user ("name|windows|
// attached|session_id|pid|socket_path"), after a line "tmux" if tmux is
// installed. No tmux server running is no sessions; any other failure fails the
// command. Fixed text.
const tmuxListCommand = `sh -c 'PATH="$HOME/.local/bin:$HOME/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"; ` +
	`command -v tmux >/dev/null 2>&1 || exit 0; echo tmux; ` +
	`out=$(tmux -u list-sessions -F "#{session_name}|#{session_windows}|#{session_attached}|#{session_id}|#{pid}|#{socket_path}" 2>&1) && { printf "%s\n" "$out"; exit 0; }; ` +
	`case "$out" in *"no server running"*|*"(No such file or directory)"*) exit 0;; esac; ` +
	`printf "%s\n" "$out" >&2; exit 1'`

type tmuxProbeState int

const (
	tmuxProbeUnknown tmuxProbeState = iota
	tmuxProbeMissing
	tmuxProbeInstalled
)

func probeTmux(ctx context.Context, c *ssh.Client) (state tmuxProbeState, list []tmuxSession, err error) {
	out, err := sshx.Output(ctx, c, tmuxListCommand, 256<<10)
	if err != nil {
		return tmuxProbeUnknown, nil, err
	}
	if strings.TrimSpace(string(out)) == "" {
		return tmuxProbeMissing, nil, nil
	}
	lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	if len(lines) == 0 || lines[0] != "tmux" {
		return tmuxProbeUnknown, nil, nil
	}
	for _, l := range lines[1:] {
		f := strings.SplitN(l, "|", 6)
		if len(f) < 3 || !tmuxNameRE.MatchString(f[0]) {
			continue // (a name Corral could not attach by: not offered)
		}
		n, _ := strconv.Atoi(f[1])
		a, _ := strconv.Atoi(f[2])
		ts := tmuxSession{Name: f[0], Windows: n, Attached: a > 0}
		if len(f) >= 4 && tmuxSessionIDRE.MatchString(f[3]) {
			ts.ID = f[3]
		}
		if len(f) >= 5 && isDigits(f[4]) {
			if pid, perr := strconv.ParseInt(f[4], 10, 64); perr == nil && pid > 0 {
				ts.ServerPID = f[4]
			}
		}
		if len(f) >= 6 {
			sock := unescapeTmuxField(f[5])
			if isValidTmuxSocketPath(sock) {
				ts.SocketPath = sock
			}
		}
		list = append(list, ts)
	}
	return tmuxProbeInstalled, list, nil
}

func tmuxSessions(ctx context.Context, c *ssh.Client) (installed bool, list []tmuxSession, err error) {
	state, list, err := probeTmux(ctx, c)
	return state == tmuxProbeInstalled, list, err
}

// maxListed bounds the sessions offered (not those known when naming one).
const maxListed = 100

// probeHost asks the host what it has.
func probeHost(ctx context.Context, c *ssh.Client) hostChoices {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	out := hostChoices{TmuxList: []tmuxSession{}, HerdrList: []herdrChoice{}}
	var err error
	if out.Tmux, out.TmuxList, err = tmuxSessions(ctx, c); err != nil {
		return hostChoices{TmuxList: []tmuxSession{}, HerdrList: []herdrChoice{}, Unknown: true}
	}
	if out.TmuxList == nil {
		out.TmuxList = []tmuxSession{}
	}
	if len(out.TmuxList) > maxListed {
		out.TmuxList = out.TmuxList[:maxListed]
	}
	list, err := herdr.Discover(ctx, c)
	switch {
	case err == nil:
		out.Herdr = true
		// Running ones first (herdr's own order within each).
		for _, running := range []bool{true, false} {
			for _, si := range list {
				if si.Running == running && tmuxNameRE.MatchString(si.Name) && len(out.HerdrList) < maxListed {
					out.HerdrList = append(out.HerdrList, herdrChoice{Name: si.Name, Default: si.Default, Running: si.Running})
				}
			}
		}
	case errors.Is(err, herdr.ErrNotInstalled):
	default:
		out.Unknown = true
	}
	return out
}

func (c hostChoices) any() bool { return c.Tmux || c.Herdr || c.Unknown }

// newTmuxName is a session name for a new tmux session: "corral-<user>",
// then with -2, -3… after it, the first not taken.
func newTmuxName(username string, taken []tmuxSession) string {
	used := map[string]bool{}
	for _, t := range taken {
		used[t.Name] = true
	}
	return newMuxName(username, used)
}

// newHerdrName is the same for herdr, after all its sessions, stopped ones
// included (a stopped one of the name would be started instead).
func newHerdrName(username string, taken []herdr.SessionInfo) string {
	used := map[string]bool{}
	for _, t := range taken {
		used[t.Name] = true
	}
	return newMuxName(username, used)
}

func newMuxName(username string, used map[string]bool) string {
	base := defaultTmuxSession(username)
	if !used[base] {
		return base
	}
	for i := 2; ; i++ {
		suffix := "-" + strconv.Itoa(i)
		name := base
		if len(name)+len(suffix) > 64 {
			name = name[:64-len(suffix)]
		}
		if !used[name+suffix] {
			return name + suffix
		}
	}
}

// Connections kept for a pick ---------------------------------------------

const (
	pendingTTL      = time.Minute
	maxPendingConns = 3 // per user; the oldest goes
)

type pendingConn struct {
	owner, host int64
	cfg         string // the host configuration it was made with
	login       string // the login it was made for
	client      *ssh.Client
	at          time.Time
	timer       *time.Timer
}

type pendingConns struct {
	mu     sync.Mutex
	m      map[string]*pendingConn
	closed bool // the server is shutting down: nothing is kept
}

// put keeps a connection for the owner's pick and returns its token.
func (p *pendingConns) put(owner, host int64, cfg, login string, c *ssh.Client) string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	token := hex.EncodeToString(b)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		go c.Close()
		return token // (never found)
	}
	if p.m == nil {
		p.m = map[string]*pendingConn{}
	}
	var mine []*pendingConn
	for _, pc := range p.m {
		if pc.owner == owner {
			mine = append(mine, pc)
		}
	}
	for len(mine) >= maxPendingConns {
		oldest := 0
		for i, pc := range mine {
			if pc.at.Before(mine[oldest].at) {
				oldest = i
			}
		}
		p.dropLocked(mine[oldest])
		mine = append(mine[:oldest], mine[oldest+1:]...)
	}
	pc := &pendingConn{owner: owner, host: host, cfg: cfg, login: login, client: c, at: time.Now()}
	pc.timer = time.AfterFunc(pendingTTL, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.m[token] == pc {
			p.dropLocked(pc)
		}
	})
	p.m[token] = pc
	return token
}

// dropLocked closes a kept connection; p.mu is held.
func (p *pendingConns) dropLocked(pc *pendingConn) {
	for t, x := range p.m {
		if x == pc {
			delete(p.m, t)
		}
	}
	pc.timer.Stop()
	go pc.client.Close()
}

// take returns the connection kept under token, if it is the owner's, for
// that host, made for the same login with the host's current configuration;
// nil otherwise. A connection that does not match is closed.
func (p *pendingConns) take(token string, owner, host int64, cfg, login string) *ssh.Client {
	if token == "" {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	pc := p.m[token]
	if pc == nil || pc.owner != owner {
		return nil
	}
	if pc.host != host || pc.cfg != cfg || pc.login != login {
		p.dropLocked(pc)
		return nil
	}
	delete(p.m, token)
	pc.timer.Stop()
	return pc.client
}

// dropHost closes the connections kept for a host (edited, deleted).
func (p *pendingConns) dropHost(owner, host int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, pc := range p.m {
		if pc.owner == owner && pc.host == host {
			p.dropLocked(pc)
		}
	}
}

// dropLogins closes the connections kept for a user's logins that match
// (signed out, disabled, password changed).
func (p *pendingConns) dropLogins(owner int64, match func(login string) bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, pc := range p.m {
		if pc.owner == owner && match(pc.login) {
			p.dropLocked(pc)
		}
	}
}

// shutdown closes every kept connection and keeps no more.
func (p *pendingConns) shutdown() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	for _, pc := range p.m {
		p.dropLocked(pc)
	}
}

// Opens being connected or asked at once, per user: each holds an SSH
// handshake and a probe (a terminal slot is only taken to start one).
const maxConnectingOpens = 4

type openSlots struct {
	mu sync.Mutex
	n  map[int64]int
}

func (o *openSlots) acquire(user int64) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.n == nil {
		o.n = map[int64]int{}
	}
	if o.n[user] >= maxConnectingOpens {
		return false
	}
	o.n[user]++
	return true
}

func (o *openSlots) release(user int64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.n[user]--; o.n[user] <= 0 {
		delete(o.n, user)
	}
}

// runningChoice is a Corral terminal of the host that is running now.
type runningChoice struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"` // what it runs in: shell, tmux or herdr
	Name        string `json:"name"`
	DisplayName string `json:"display_name,omitempty"`
	Title       string `json:"title"`
	CreatedAt   int64  `json:"created_at"`
}

// sameMux is true for two names of one tmux or herdr session: for herdr, ""
// is its default session, which is named "default".
func sameMux(kind, a, b string) bool {
	if kind == openHerdr {
		if a == "" {
			a = "default"
		}
		if b == "" {
			b = "default"
		}
	}
	return a == b
}

// sessionChoice is what a running session was opened as.
func sessionKind(persistence string) string {
	switch persistence {
	case store.PersistTmux:
		return openTmux
	case store.PersistHerdr:
		return openHerdr
	}
	return openShell
}
