package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/term"
)

// A Codex conversation copied up to the end of one of its turns (the
// person's "fork from here"): Codex has no way to fork at a point, so its
// copy ("codex fork <id>", all of it) is rewound there in its own terminal,
// as the person would — Esc Esc (its transcript browsed, 0.167: "Browsing
// transcript · ←→/hl prompts · ↵ rewind · esc back", the last of the
// person's messages chosen), ← to the one before as many times as there are
// messages after the one to go back to, Enter ("Conversation reverted to
// this point", that message put back in its input). Which message is chosen
// is shown only by its colour: what came of it is told by its input after,
// holding that message's words, or it is said not to be known.

// rewindPane: the copy's pane, its keys pressed (herdr's names: esc, left,
// enter) and its screen read.
type rewindPane interface {
	press(ctx context.Context, key string) error
	typeText(ctx context.Context, text string) error // (as typed: no Enter)
	screen(ctx context.Context) (string, error)
	title(ctx context.Context) (string, error) // (the terminal's title, as the agent set it)
}

// tmuxRewindPane: a tmux session of its own, the copy in its one pane —
// that pane by its id, and the process tmux started in it (its pid), as
// first found: each key pressed only while the pane is still that one,
// that process alive in it (review fork2-1).
type tmuxRewindPane struct {
	sess     *term.Session
	tmuxSock string
	pane     string // (%N)
	panePID  string
	// (Its Codex: the pane's process itself — its login shell exec's it — or,
	// where that is npm's node, which keeps itself and starts Codex under it
	// on a Node without execve, its one child named codex: by pid and start,
	// each key only while it is that one — review fork7-2.)
	cxPID, cxStart string
}

// tmuxCopyCodexSh: the script printing "<pid> <start> <fork argument>" of
// the Codex of the pane whose process is pp (see tmuxRewindPane).
// When exitedAgentsOn is false (N1: Flag-OFF parity), keeps the baseline 1-level
// child scan. When exitedAgentsOn is true, walks up to 4 levels of descendants
// so v9 wrapper-shell trees (sh -> codex or sh -> node -> codex) are handled
// identically while refusing ambiguity if multiple codex processes exist.
func tmuxCopyCodexSh(pp string, exitedAgentsOn bool) string {
	if !exitedAgentsOn {
		return `pp=` + sshx.QuoteShell(pp) + `
start_of() { s=$(tr '\n' ' ' <"/proc/$1/stat" 2>/dev/null) || return 1; r=${s##*) }; printf '%s' "$r" | cut -d' ' -f20; }
pid=
if [ "$(head -c 16 "/proc/$pp/comm" 2>/dev/null)" = codex ]; then pid=$pp
else
  for c in $(cat /proc/$pp/task/*/children 2>/dev/null); do
    if [ "$(head -c 16 "/proc/$c/comm" 2>/dev/null)" = codex ]; then
      [ -z "$pid" ] || exit 3 # (two: not guessed between)
      pid=$c
    fi
  done
fi
[ -n "$pid" ] || exit 3
st=$(start_of "$pid") || exit 3
printf '%s %s ' "$pid" "$st"
tr '\0' '\001' <"/proc/$pid/cmdline" 2>/dev/null | awk -v want=fork '` + codexArgsAwk + `'`
	}
	return `pp=` + sshx.QuoteShell(pp) + `
start_of() { s=$(tr '\n' ' ' <"/proc/$1/stat" 2>/dev/null) || return 1; r=${s##*) }; printf '%s' "$r" | cut -d' ' -f20; }
pid=
if [ "$(head -c 16 "/proc/$pp/comm" 2>/dev/null)" = codex ]; then pid=$pp
else
  frontier=$pp
  depth=0
  while [ -n "$frontier" ] && [ "$depth" -lt 4 ]; do
    next=
    for p in $frontier; do
      for c in $(cat /proc/$p/task/*/children 2>/dev/null); do
        if [ "$(head -c 16 "/proc/$c/comm" 2>/dev/null)" = codex ]; then
          [ -z "$pid" ] || exit 3 # (two: not guessed between)
          pid=$c
        else
          next="$next $c"
        fi
      done
    done
    frontier=$next
    depth=$((depth + 1))
  done
fi
[ -n "$pid" ] || exit 3
st=$(start_of "$pid") || exit 3
printf '%s %s ' "$pid" "$st"
tr '\0' '\001' <"/proc/$pid/cmdline" 2>/dev/null | awk -v want=fork '` + codexArgsAwk + `'`
}

// tmuxCopyCodex: the pane's Codex (see tmuxRewindPane), started as the copy
// of src ("codex fork <src>"): set in p; false where not found so.
func tmuxCopyCodex(ctx context.Context, p *tmuxRewindPane, src string, exitedAgentsOn bool) bool {
	cmd := tmuxCopyCodexSh(p.panePID, exitedAgentsOn)
	var out []byte
	var err error
	for i := 0; i < 10 && ctx.Err() == nil; i++ {
		out, err = rewindExec(ctx, p.sess, "sh -c "+sshx.QuoteShell(cmd), 256)
		if err == nil {
			break
		}
		sleepCtx(ctx, 500*time.Millisecond) // (node not yet started it)
	}
	f := strings.Fields(string(out))
	if err != nil || len(f) != 3 || !isDigits(f[0]) || !isDigits(f[1]) || src == "" || !strings.EqualFold(f[2], src) {
		return false
	}
	p.cxPID, p.cxStart = f[0], f[1]
	return true
}

// tmuxMadePane: the pane a new tmux session was made with, as
// agentTmuxCmd's output says it ("pane %N PID", as tmux said it on making
// it — not whichever pane is active there later: review fork3-4).
func tmuxMadePane(sess *term.Session, out string) (tmuxRewindPane, bool) {
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) == 3 && f[0] == "pane" && tmuxPane.MatchString(f[1]) && isDigits(f[2]) {
			return tmuxRewindPane{sess: sess, tmuxSock: tmuxSocketOf(sess), pane: f[1], panePID: f[2]}, true
		}
	}
	return tmuxRewindPane{}, false
}

// tmuxRewindCheck: the pane is still the one found, its process alive in it.
// (Run by sh, whatever the account's shell: zsh does not split words — review fork4b-4.)
func (p tmuxRewindPane) check() string {
	sock := sanitizeTmuxSocketArg(p.tmuxSock)
	c := `tsock=` + sshx.QuoteShell(sock) + `; ` + tmuxCmdHelperSh + `; [ "$(tcmd display-message -p -t ` + sshx.QuoteShell(p.pane) + ` '#{pane_pid} #{pane_dead}' 2>/dev/null)" = ` + sshx.QuoteShell(p.panePID+" 0") + ` ] || exit 3; `
	if p.cxPID != "" {
		// (And its Codex still that one: its start — review fork7-2.)
		// (And in front on its terminal: a key the pane takes goes to what is
		// in front there — review fork8-5.)
		c += `s=$(tr '\n' ' ' <` + sshx.QuoteShell("/proc/"+p.cxPID+"/stat") + ` 2>/dev/null) || exit 3; r=${s##*) }; [ "$(printf '%s' "$r" | cut -d' ' -f20)" = ` + sshx.QuoteShell(p.cxStart) + ` ] || exit 3; ` +
			`g=$(printf '%s' "$r" | cut -d' ' -f3); f=$(printf '%s' "$r" | cut -d' ' -f6); [ -n "$g" ] && [ "$g" = "$f" ] || exit 3; `
	}
	return c
}

func (p tmuxRewindPane) press(ctx context.Context, key string) error {
	k := replyPress("tmux", []string{key})[0]
	if key == "ctrl+c" {
		k = "C-c"
	}
	_, err := rewindSend(ctx, p.sess, p.check()+"tcmd send-keys -t "+sshx.QuoteShell(p.pane)+" "+sshx.QuoteShell(k), 1<<10)
	return notSent(err)
}

func (p tmuxRewindPane) typeText(ctx context.Context, text string) error {
	_, err := rewindSend(ctx, p.sess, p.check()+"tcmd send-keys -l -t "+sshx.QuoteShell(p.pane)+" -- "+sshx.QuoteShell(text), 1<<10)
	return notSent(err)
}

func (p tmuxRewindPane) title(ctx context.Context) (string, error) {
	out, err := rewindExec(ctx, p.sess, p.check()+"tcmd display-message -p -t "+sshx.QuoteShell(p.pane)+" '#{pane_title}'", 4<<10)
	return strings.TrimRight(string(out), "\n"), err
}

func (p tmuxRewindPane) screen(ctx context.Context) (string, error) {
	out, err := rewindExec(ctx, p.sess, p.check()+"tcmd capture-pane -p -t "+sshx.QuoteShell(p.pane), 256<<10)
	return string(out), err
}

// herdrRewindPane: a herdr pane, by herdr's own requests — each on a
// connection of its own (one kept across them was found closed under it,
// 11-16: "EOF"), waiting a moment for the side operations' slot.
type herdrRewindPane struct {
	sess   *term.Session
	socket string
	pane   string
	// (The Codex found in it once started, by its pid and start: each key
	// pressed only while that very process is in front there — another in
	// the pane since is not keyed to: review fork5-1.)
	pid, start int64
}

var herdrRewindPaneStep = 500 * time.Millisecond

// herdrRewindPaneOf: the pane's one Codex, as a look begun now finds it —
// and that one started as the copy of src ("codex fork <src>", its command
// line says), not another put there since (review fork6-1).
func (s *Server) herdrRewindPaneOf(ctx context.Context, sess *term.Session, socket, pane, src string) (herdrRewindPane, bool) {
	var c codexPane
	ok := false
	for i := 0; i < 20 && ctx.Err() == nil; i++ {
		if panes, err := s.codexPanes.runInteractive(ctx, sess, socket, pane, true); err == nil {
			if c, ok = panes[pane]; ok && !c.Several && c.PID > 0 && c.Start > 0 {
				break
			}
			ok = false
		}
		sleepCtx(ctx, herdrRewindPaneStep)
	}
	if !ok || !codexForkOf(ctx, sess, c.PID, c.Start, src) {
		return herdrRewindPane{}, false
	}
	return herdrRewindPane{sess: sess, socket: socket, pane: pane, pid: c.PID, start: c.Start}, true
}

// codexForkOf: process pid (of that start) was started "codex fork <src>".
func codexForkOf(ctx context.Context, sess *term.Session, pid, start int64, src string) bool {
	cmd := `pid=` + strconv.FormatInt(pid, 10) + ` start=` + strconv.FormatInt(start, 10) + `
stat=$(tr '\n' ' ' <"/proc/$pid/stat" 2>/dev/null) || exit 3
rest=${stat##*) }
[ "$(printf '%s' "$rest" | cut -d' ' -f20)" = "$start" ] || exit 3
[ "$(head -c 16 "/proc/$pid/comm" 2>/dev/null)" = codex ] || exit 3
tr '\0' '\001' <"/proc/$pid/cmdline" 2>/dev/null | awk -v want=fork '` + codexArgsAwk + `'`
	res, err := sshx.Exec(ctx, sess.Client(), "sh -c "+sshx.QuoteShell(cmd), 128, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
	return err == nil && src != "" && strings.EqualFold(strings.TrimSpace(string(res.Out)), src)
}

// sendSh: a command that presses (send-keys) or types (send-text) arg in
// the pane — by herdr's own command, in the same command as the check that
// that very process is alive (its start), in front on its terminal, in that
// pane: nothing between the check and the key (review fork6-2).
func (p herdrRewindPane) sendSh(how, arg string) string {
	q := sshx.QuoteShell
	return `PATH="$HOME/.local/bin:$HOME/bin:$HOME/.cargo/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"
pid=` + strconv.FormatInt(p.pid, 10) + ` start=` + strconv.FormatInt(p.start, 10) + ` pane=` + q(p.pane) + `
stat=$(tr '\n' ' ' <"/proc/$pid/stat" 2>/dev/null) || exit 3
rest=${stat##*) }
[ "$(printf '%s' "$rest" | cut -d' ' -f20)" = "$start" ] || exit 3
pgrp=$(printf '%s' "$rest" | cut -d' ' -f3); tpgid=$(printf '%s' "$rest" | cut -d' ' -f6)
[ -n "$pgrp" ] && [ "$pgrp" = "$tpgid" ] || exit 3
tr '\0\n' '\n\001' <"/proc/$pid/environ" 2>/dev/null | grep -qxF "HERDR_PANE_ID=$pane" || exit 3
HERDR_SOCKET_PATH=` + q(p.socket) + ` herdr pane ` + how + ` "$pane" ` + q(arg) + ` >/dev/null 2>&1 || exit 6
echo ok`
}

// rewindExec: a look on the host (a screen, a title), waiting for a side
// operation's slot rather than refused at once where the connection is busy
// (the page reading the while).
func rewindExec(ctx context.Context, sess *term.Session, cmd string, limit int) ([]byte, error) {
	res, err := sshx.Exec(ctx, sess.Client(), cmd, limit, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
	return res.Out, err
}

// rewindSend: a key or text sent — intentionally AwaitSlot: 0 (immediate
// refusal on busy) because of screen-timing requirements: a key delayed behind
// a slot wait would be sent against a stale screen; on ErrBusy (nothing ran),
// pressOn re-reads the screen first (review fork8-2).
func rewindSend(ctx context.Context, sess *term.Session, cmd string, limit int) ([]byte, error) {
	res, err := sshx.Exec(ctx, sess.Client(), cmd, limit, sshx.ExecOptions{Interactive: true})
	return res.Out, err
}

// pressOn: key pressed (text typed, where typed) on a screen seen to be as
// on says, read just before; not sent for sure (errNotSent): read again,
// and pressed once it is again, while within lasts.
func pressOn(ctx context.Context, p rewindPane, within time.Duration, on func(string) bool, key string, typed bool) error {
	until := time.Now().Add(within)
	for {
		left := time.Until(until)
		if left <= 0 || !rewindWait(ctx, p, left, on) {
			return errors.New("not as it was to be")
		}
		var err error
		if typed {
			err = p.typeText(ctx, key)
		} else {
			err = p.press(ctx, key)
		}
		if !errors.Is(err, errNotSent) {
			return err
		}
		sleepCtx(ctx, codexRewindStep)
	}
}

// errNotSent: a key not sent for sure — the check refused it (3), or the
// connection was busy (nothing ran) — as against one whose fate is not
// known (herdr's command failing, the host not answering): only the first
// may be pressed again (review fork7-4, fork8-1).
var errNotSent = errors.New("not sent: not the Codex it was, or herdr refused it")

func (p herdrRewindPane) send(ctx context.Context, how, arg string) error {
	out, err := rewindSend(ctx, p.sess, "sh -c "+sshx.QuoteShell(p.sendSh(how, arg)), 64)
	var exitErr *sshx.ExitError
	switch {
	case err == nil && strings.TrimSpace(string(out)) == "ok":
		return nil
	case errors.As(err, &exitErr) && (exitErr.Status == 3 || exitErr.Status == exitCheckFailed), errors.Is(err, sshx.ErrBusy):
		return errNotSent // (refused before anything was sent: the check, or the connection busy — not herdr's own failing, which may have sent it: review fork8-1)
	case err != nil:
		return err
	}
	return errors.New("not known whether it was sent")
}

func (p herdrRewindPane) with(ctx context.Context, f func(c *herdr.Client) error) error {
	c, err := herdr.DialWait(ctx, p.sess.Client(), p.socket, 5*time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	return f(c)
}

func (p herdrRewindPane) press(ctx context.Context, key string) error {
	return p.send(ctx, "send-keys", key)
}

func (p herdrRewindPane) typeText(ctx context.Context, text string) error {
	return p.send(ctx, "send-text", text)
}

func (p herdrRewindPane) title(ctx context.Context) (t string, err error) {
	err = p.with(ctx, func(c *herdr.Client) error {
		snap, err := c.Snapshot(ctx)
		if err != nil {
			return err
		}
		for _, pn := range snap.Panes {
			if pn.ID == p.pane {
				t = pn.Title
				return nil
			}
		}
		return errors.New("no such pane")
	})
	return t, err
}

func (p herdrRewindPane) screen(ctx context.Context) (s string, err error) {
	err = p.with(ctx, func(c *herdr.Client) error {
		s, err = c.ReadPaneSource(ctx, p.pane, "visible", 0)
		return err
	})
	return s, err
}

// codexRewindMax: the most of the person's messages gone back over.
const codexRewindMax = 200

// codexRewindStep: how long between a key and the next look.
var codexRewindStep = 300 * time.Millisecond

// codexRewind rewinds the copy in pane to before the person's message that
// is back-th from the last (1: the last), its words at (their start): true
// once its input is seen holding them. Nothing pressed where its input is not
// seen ready; nothing more where its transcript is not seen browsed. (Not
// done: which step, logged.)
func codexRewind(ctx context.Context, p rewindPane, back int, at string, wantImages int, hasWantImages, clear bool) (rewound, cleared bool) {
	rewound, cleared, why := codexRewindDo(ctx, p, back, at, wantImages, hasWantImages, clear)
	if why != "" {
		slog.Warn("codex fork: not rewound", "step", why, "rewound", rewound, "cleared", cleared)
	}
	return rewound, cleared
}

func codexRewindDo(ctx context.Context, p rewindPane, back int, at string, wantImages int, hasWantImages, clear bool) (rewound, cleared bool, why string) {
	if back < 1 || back > codexRewindMax || strings.TrimSpace(at) == "" {
		return false, false, "asked"
	}
	// (Each key only on the screen it is for, read just before; refused
	// before it was sent, read again and pressed once it is again: pressOn —
	// another connection to the terminal may do something meanwhile, review
	// fork4b-1, fork8-2.)
	// Its input in front and empty, it at rest, as it is once started: not a
	// dialog, nor at work, nor still drawing (review fork2-7).
	var idle string
	atRest := func(s string) bool {
		if codexIdleInput(s) == nil && !strings.Contains(s, "Browsing transcript") {
			idle = s
			return true
		}
		return false
	}
	if err := pressOn(ctx, p, 15*time.Second, atRest, "esc", false); err != nil {
		return false, false, "esc: " + err.Error()
	}
	status := codexRestStatus(idle)
	asksAgain := func(s string) bool { return strings.Contains(s, "esc again to edit previous message") }
	if err := pressOn(ctx, p, 3*time.Second, asksAgain, "esc", false); err != nil {
		return false, false, "esc again: " + err.Error()
	}
	browsing := func(s string) bool { return strings.Contains(s, "Browsing transcript") }
	for i := 1; i < back; i++ {
		if err := pressOn(ctx, p, 4*time.Second, browsing, "left", false); err != nil {
			return false, false, "left: " + err.Error()
		}
		sleepCtx(ctx, codexRewindStep/2)
	}
	sleepCtx(ctx, codexRewindStep)
	if err := pressOn(ctx, p, 4*time.Second, browsing, "enter", false); err != nil {
		return false, false, "enter: " + err.Error()
	}
	// First confirm the rewind landed in Codex's input box (first paragraph matches,
	// even if folded/scrolled or carrying images).
	if !rewindWait(ctx, p, 5*time.Second, func(s string) bool { return codexInputLanded(s, at, status) }) {
		return false, false, "not seen in its input"
	}
	if !clear {
		return true, false, ""
	}
	// Only send Ctrl+C when the full paragraph-preserved input box (minus any
	// confirmed footer) equals the exact target message with exact image count.
	// If it cannot be verified whole (scrolled/folded/edited/extra images), the
	// rewind still succeeded and leaves the message safely in Codex's input box.
	exact := func(s string) bool { return codexInputExactForClear(s, at, wantImages, hasWantImages, status) }
	if err := pressOn(ctx, p, 2*time.Second, exact, "ctrl+c", false); err != nil {
		return true, false, "ctrl+c skipped: " + err.Error()
	}
	if !rewindWait(ctx, p, 3*time.Second, func(s string) bool { return codexIdleInput(s) == nil }) {
		return true, false, "not emptied"
	}
	return true, true, ""
}

// rewindWait reads the screen now and then till ok says it shows what is
// waited for, or the time is up.
func rewindWait(ctx context.Context, p rewindPane, within time.Duration, ok func(string) bool) bool {
	until := time.Now().Add(within)
	for {
		if s, err := p.screen(ctx); err == nil && ok(s) {
			return true
		}
		if time.Now().After(until) || ctx.Err() != nil {
			return false
		}
		sleepCtx(ctx, codexRewindStep)
	}
}

func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// A copy started from the page is named — "/rename <name>", typed in its own
// terminal as the person would — a name of its own: then its pane's title
// shows that name while it is at that conversation (and not once it has
// gone to another, its original say), which tells it, as a named Codex is
// told in herdr and tmux alike (codexPressSure). Till named it shows its
// original's name, copied with it, and no word on which it is at.

// codexForkName: the name given a copy, from the fork's label.
func codexForkName(label string) string {
	b := make([]byte, 2)
	_, _ = rand.Read(b)
	label = strings.Join(strings.Fields(label), " ")
	if label == "" {
		label = "fork"
	}
	return label + " " + hex.EncodeToString(b)
}

// codexNameCopy names the copy in p (its folder cwd) name: true once its pane's
// title is seen showing it. Typed only with Codex at rest, its input empty.
func codexNameCopy(ctx context.Context, p rewindPane, name, cwd string) bool {
	why := codexNameDo(ctx, p, name, cwd)
	if why != "" {
		slog.Warn("codex fork: not named", "step", why)
	}
	return why == ""
}

func codexNameDo(ctx context.Context, p rewindPane, name, cwd string) string {
	var idle string
	if !rewindWait(ctx, p, 15*time.Second, func(s string) bool {
		if codexIdleInput(s) != nil || strings.Contains(s, "Browsing transcript") {
			return false
		}
		idle = s
		return true
	}) {
		return "not ready"
	}
	// (Its status line as it is at rest: under what is typed, only that —
	// a line of a draft's is not — review fork6-3.)
	status := codexRestStatus(idle)
	atRest := func(s string) bool { return codexIdleInput(s) == nil && !strings.Contains(s, "Browsing transcript") }
	if err := pressOn(ctx, p, 3*time.Second, atRest, "/rename "+name, true); err != nil {
		return "typed: " + err.Error()
	}
	// (What was typed seen whole in its input, nothing else there, before Enter.)
	// (Nothing else in its input — no words under it taken for its footer —
	// and it at rest: review fork4b-5.)
	held := func(s string) bool { return codexHoldsOnly(s, "/rename "+name, status) }
	// (Refused before it was sent — the connection busy, the check —: pressed
	// again only where the words are seen still there, alone, Codex at rest.)
	if err := pressOn(ctx, p, 4*time.Second, held, "enter", false); err != nil {
		return "enter: " + err.Error()
	}
	until := time.Now().Add(5 * time.Second)
	for {
		if t, err := p.title(ctx); err == nil {
			if thread, bare := codexTitleParts("codex", t, cwd); !bare && thread == name {
				return ""
			}
		}
		if time.Now().After(until) || ctx.Err() != nil {
			return "title not seen"
		}
		sleepCtx(ctx, codexRewindStep)
	}
}

// codexForkAfter: a Codex copy just started from the page (in p, if found):
// rewound where asked (out "rewound"), then named (out "named") — so that
// its chat can tell it; the folder dir, a name from label.
func (s *Server) codexForkAfter(ctx context.Context, out map[string]any, p rewindPane, found bool, how agentStart, label, dir string) {
	if !found {
		if how.back > 0 {
			out["rewound"] = false
		}
		out["named"] = false
		return
	}
	// (Named first: /rename is no message of the person's — its transcript
	// steps over it — and a rewind may leave words in its input after, a
	// picture's say, that nothing is to be typed over: review fork4b-7.)
	out["named"] = codexNameCopy(ctx, p, codexForkName(label), dir)
	if how.back > 0 {
		rw, cl := codexRewind(ctx, p, how.back, how.atText, how.atImages, how.hasAtImages, how.clear)
		out["rewound"] = rw
		out["rewound_cleared"] = cl
	}
}

// codexImageTokenRe matches Codex's squeezed image placeholders ("[Image#1]",
// "[Image#2]", ...) that Codex keeps in its input box after rewinding a
// message with images, whereas convo/codex.go strips them via text_elements.
var codexImageTokenRe = regexp.MustCompile(`\[Image#\d+\]`)

// normParagraphs splits s into non-empty paragraphs separated by blank lines,
// collapsing soft wraps and whitespace within each paragraph.
func normParagraphs(s string) []string {
	var paras []string
	var cur strings.Builder
	for _, line := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			if cur.Len() > 0 {
				paras = append(paras, cur.String())
				cur.Reset()
			}
			continue
		}
		cur.WriteString(squeeze(line))
	}
	if cur.Len() > 0 {
		paras = append(paras, cur.String())
	}
	return paras
}

func firstRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

func stripCodexImages(paras []string) []string {
	return normParagraphs(codexImageTokenRe.ReplaceAllString(strings.Join(paras, "\n\n"), ""))
}

// codexInputContent returns the full text in Codex's input area, including
// trailing blank-line paragraphs unless confirmed as a footer or idle status line.
func codexInputContent(s, status string) (string, bool) {
	if strings.Contains(s, "Browsing transcript") || strings.Contains(s, "esc to interrupt") {
		return "", false
	}
	area, foot, known, ok := codexInputArea(s)
	if !ok || codexEmptyInput(area) {
		return "", false
	}
	if foot == "" || known || (status != "" && codexDigitless(strings.TrimSpace(foot)) == codexDigitless(status)) {
		return area, true
	}
	return area + "\n\n" + foot, true
}

// codexInputLanded reports whether Codex's input box shows the first paragraph
// of the rewound message (tolerating [Image #N] tokens and folded/long text).
func codexInputLanded(s, at, status string) bool {
	content, ok := codexInputContent(s, status)
	wantParas := normParagraphs(at)
	if !ok || len(wantParas) == 0 {
		return false
	}
	gotParas := normParagraphs(content)
	if len(gotParas) > 0 && strings.HasPrefix(gotParas[0], firstRunes(wantParas[0], 40)) {
		return true
	}
	gotNoImg := stripCodexImages(gotParas)
	wantNoImg := firstRunes(codexImageTokenRe.ReplaceAllString(wantParas[0], ""), 40)
	return wantNoImg != "" && len(gotNoImg) > 0 && strings.HasPrefix(gotNoImg[0], wantNoImg)
}

// codexInputExactForClear is the single rule authorizing Ctrl+C: every paragraph
// of Codex's input box (minus confirmed footer) must equal at verbatim, and extra
// [Image #N] tokens beyond literal tokens in at must equal at_images (or 0 if omitted).
func codexInputExactForClear(s, at string, wantImages int, hasWantImages bool, status string) bool {
	content, ok := codexInputContent(s, status)
	wantParas := normParagraphs(at)
	gotParas := normParagraphs(content)
	if !ok || len(wantParas) == 0 || len(gotParas) == 0 {
		return false
	}
	wantExtra := 0
	if hasWantImages {
		wantExtra = wantImages
	}
	gotImgs := len(codexImageTokenRe.FindAllStringIndex(strings.Join(gotParas, "\n"), -1))
	wantImgs := len(codexImageTokenRe.FindAllStringIndex(strings.Join(wantParas, "\n"), -1))
	if gotImgs-wantImgs != wantExtra {
		return false
	}
	if wantExtra == 0 {
		return slices.Equal(gotParas, wantParas)
	}
	return slices.Equal(stripCodexImages(gotParas), stripCodexImages(wantParas))
}

// codexHoldsOnly: Codex at rest, its input holding typed and nothing else —
// under it nothing, or its status line as it was at rest (status: of a
// status line of the person's, whatever it shows — review fork5-2; not a
// line of a draft's taken for one — fork6-3), or a footer known.
func codexHoldsOnly(s, typed, status string) bool {
	if strings.Contains(s, "esc to interrupt") || strings.Contains(s, "Browsing transcript") {
		return false
	}
	area, foot, _, ok := codexInputArea(s)
	if !ok || squeeze(area) != squeeze(typed) {
		return false
	}
	// (Under it nothing, or its status line as it was at rest — not any line
	// that looks like a footer, which words of a draft may: review fork7-1 —
	// its figures as they are now: a context's percentage, a limit's, may
	// have moved since — fork7-3.)
	return foot == "" || (status != "" && codexDigitless(strings.TrimSpace(foot)) == codexDigitless(status))
}

// codexDigitless: s with the figures a status line moves as one mark — a
// figure standing alone (after a space, a bracket, a slash or "·", at the
// start), with its unit if any ("50%", "12K", "1.2M", "123", "3m", "12:30"),
// those in a row ("1m 0s", "141K / 200K") as one — so it is the same line
// whatever they say now; not digits within a word ("gpt-6.1", "proj2",
// "ctx-32k": review fork8-4, fork9-1, fork9-2).
var (
	codexFigure  = regexp.MustCompile(`(^|[\s(\[/·])[0-9]+(?:[.,:][0-9]+)*(?:%|[KkMmGg]|[smhd]|ms)?(?:$|[\s)\]/·,])`)
	codexFigures = regexp.MustCompile(`#(?:[\s/]*#)+`)
)

func codexDigitless(s string) string {
	// (Twice: figures side by side share the space between them.)
	for range 2 {
		s = codexFigure.ReplaceAllStringFunc(s, func(m string) string {
			r := []rune(m)
			head, tail := "", ""
			if len(r) > 0 && !unicode.IsDigit(r[0]) {
				head = string(r[0])
			}
			if n := len(r); n > 0 && strings.ContainsRune(" \t)]/·,", r[n-1]) {
				tail = string(r[n-1])
			}
			return head + "#" + tail
		})
	}
	return codexFigures.ReplaceAllString(s, "#")
}

// codexRestStatus: of a screen of Codex at rest, its input empty, the first
// line of its footer — its status line, where it has one (its hints, "? for
// shortcuts", are gone once words are typed) — "" where none.
func codexRestStatus(s string) string {
	_, foot, _, ok := codexInputArea(s)
	if !ok || foot == "" {
		return ""
	}
	first := strings.TrimSpace(strings.SplitN(foot, "\n", 2)[0])
	if codexEmptyHints.MatchString(first) {
		// (Its hints, and right of them, past a gap, what it says of itself —
		// "100% context left" — which stays once words are typed: that.)
		if i := strings.Index(first, "   "); i >= 0 {
			return strings.TrimSpace(first[i:])
		}
		return ""
	}
	return first
}

// notSent: err as errNotSent where nothing was sent for sure — the check
// refused it (3), or the connection was busy.
func notSent(err error) error {
	var exitErr *sshx.ExitError
	if errors.As(err, &exitErr) && (exitErr.Status == 3 || exitErr.Status == exitCheckFailed) || errors.Is(err, sshx.ErrBusy) {
		return errNotSent
	}
	return err
}
