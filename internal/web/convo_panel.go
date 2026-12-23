package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/term"
)

// A panel of Claude Code's own (/rewind, /resume, /mcp, /config…) is drawn on
// its screen and tells the log nothing till it is shut, so the conversation
// shows it as the screen does and passes on the keys pressed: only while one
// is still open: its session file says so, a moment late, and its input box is
// not back on the screen, which is at once (the gate "panel"; an Escape past
// its panel would stop what it does then). A key that settles something (Enter,
// Space, a digit: /config's flips a setting at once) goes only onto the screen
// the person was shown, "panel:<digest>".
//
// The same window shows the terminal as it is where the page cannot make out
// what is up there or was refused a message: "look" and "look:<digest>", which
// ask nothing of its state, a key there being as one in the terminal, and no
// more than that; one that settles something goes only on the screen shown,
// what moves by itself aside (lookDigest). No key goes unless pressed; this does
// not resize the pane or bring it in front, as the terminal page does.

// panelKeyOK: what may be pressed in a panel: moving, confirming, cancelling,
// and the letters its search takes (not words pasted: a list takes them key by key).
var panelLetter = regexp.MustCompile(`^[A-Za-z0-9._/]$`)

func panelKeyOK(k string) bool {
	return replyKeys[k] || k == "shift+tab" || k == "backspace" || panelLetter.MatchString(k)
}

// panelSettles: a key whose effect depends on what is chosen on the screen.
func panelSettles(k string) bool {
	// (Shift+Tab: under a plan, it approves.)
	return k == "enter" || k == "space" || k == "shift+tab" || (len(k) == 1 && k[0] >= '0' && k[0] <= '9')
}

// panelOK: the one key pressed, and the digest it goes with where it settles something.
func panelOK(keys []string, digest string) bool {
	if len(keys) != 1 || !panelKeyOK(keys[0]) {
		return false
	}
	return !panelSettles(keys[0]) || hexDigest.MatchString(digest)
}

func (s *Server) convoPanelScreen(w http.ResponseWriter, ctx context.Context, sess *term.Session, agent, pane, socket string, outcome, reason *string, release func()) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tRead := time.Now()
	cmd := convoColorScreenForSession(sess, pane, socket)
	if agent == "agy" {
		cmd = agyColorScreenForSession(sess, pane, socket)
	}
	res, err := sshx.Exec(ctx, sess.Client(), cmd, 512<<10, sshx.ExecOptions{Release: release})
	if err != nil {
		// (Given up on by the page, a key having come: nothing to say of it, and
		// nothing to note — it is no failure to read.)
		if ctx.Err() != nil {
			*outcome, *reason = "unknown", "cancelled"
			return
		}
		if isPaneMovedExit(err) {
			*outcome, *reason = "refused", "pane_moved"
			writeError(w, http.StatusConflict, "pane_moved", "that pane no longer belongs to this tmux session")
			return
		}
		if errors.Is(err, sshx.ErrBusy) {
			*outcome, *reason = "refused", "ssh_channels_busy"
			writeSSHChannelsBusy(w)
			return
		}
		logNoScreenWarn(sess, pane, agent, "ssh_exec", tRead, err)
		*outcome, *reason = "unknown", "no_screen"
		writeError(w, http.StatusBadGateway, "no_screen", "the pane's screen could not be read")
		return
	}
	*outcome = "looked"
	// (What is shown and what names it, of the one read: read twice they could
	// be of two screens, the choice shown not the one Enter would take. The
	// gate reads it the same way, colours and all.)
	screenRaw := res.Out
	paneCols := 0
	if agent == "agy" {
		screenRaw, paneCols = s.unwrapAndNoteAgyScreen(sess, pane, res.Out)
	} else {
		paneCols = s.agyPaneCols(sess, pane)
	}
	text, _, _ := screenOf(screenRaw)
	digest := panelDigest(screenRaw)
	look := lookDigest(screenRaw)
	if agent == "claude" {
		s.lookCountdowns.rememberNormalized(look, lookNormalized(screenRaw))
	}
	blocker := inspectScreenBlockerWithCols(agent, string(screenRaw), false, paneCols)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"text": text, "digest": digest, "look": look, "blocker": blocker})
}

// herdrReadPanelANSI reads the pane with ANSI colours directly over herdr's
// Unix socket (~1ms on host, zero shell spawn). Each herdr RPC uses its own
// short-lived connection because herdr closes a Unix socket connection after
// answering one request. For agy, prefers "recent" (last 90 lines) so
// scrolled-up panes still show the live prompt at the bottom.
func herdrReadPanelANSI(ctx context.Context, sess *term.Session, socket, pane string, agy bool) (raw []byte, dialed bool, err error) {
	read := func(source string, lines int) (string, bool, error) {
		c, derr := herdr.DialWait(ctx, sess.Client(), socket, 2*time.Second)
		if derr != nil {
			return "", false, derr
		}
		defer c.Close()
		text, rerr := c.ReadPaneANSI(ctx, pane, source, lines)
		return text, true, rerr
	}
	if agy {
		text, ok, rerr := read("recent", 90)
		if rerr == nil {
			return []byte(text), true, nil
		}
		if !ok {
			return nil, false, rerr
		}
	}
	text, ok, rerr := read("visible", 0)
	if rerr != nil {
		return nil, ok, rerr
	}
	return []byte(text), true, nil
}

// convoHerdrPanelScreen serves panel_screen directly over herdr's Unix socket,
// avoiding the full-host /proc scan and SSH shell spawn on every poll.
// Returns false when the socket cannot be reached so the caller can fall back.
func (s *Server) convoHerdrPanelScreen(w http.ResponseWriter, ctx context.Context, sess *term.Session, pane, socket, agent string, waiting bool, outcome, reason *string, release func()) bool {
	tRead := time.Now()
	raw, dialed, err := herdrReadPanelANSI(ctx, sess, socket, pane, agent == "agy")
	if !dialed {
		return false
	}
	defer release()
	if err != nil {
		if ctx.Err() != nil {
			*outcome, *reason = "unknown", "cancelled"
			return true
		}
		logNoScreenWarn(sess, pane, agent, "herdr", tRead, err)
		*outcome, *reason = "unknown", "no_screen"
		writeError(w, http.StatusBadGateway, "no_screen", "the pane's screen could not be read")
		return true
	}
	*outcome = "looked"
	text, _, _ := screenOf(raw)
	look := lookDigest(raw)
	if agent == "claude" {
		s.lookCountdowns.rememberNormalized(look, lookNormalized(raw))
	}
	paneCols := s.agyPaneCols(sess, pane)
	if agent == "agy" {
		if liveCols, _ := herdrReadLivePaneCols(ctx, sess, socket, pane); liveCols >= 12 {
			paneCols = liveCols
			s.agyPaneColsCache.Store(sess.ID+"\x00"+pane, liveCols)
		}
	}
	blocker := inspectScreenBlockerWithCols(agent, string(raw), waiting, paneCols)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"text": text, "digest": panelDigest(raw), "look": look, "blocker": blocker})
	return true
}

func isAgyProcessEntry(pe herdr.ProcessEntry) bool {
	name := strings.ToLower(strings.TrimSpace(pe.Name))
	if name == "agy" || name == "antigravity" || name == "antigravity-cli" {
		return true
	}
	if len(pe.Argv) > 0 {
		a0 := strings.ToLower(pe.Argv[0])
		if strings.HasSuffix(a0, "/agy") || a0 == "agy" || strings.Contains(a0, "antigravity") {
			return true
		}
	}
	cmd := strings.ToLower(pe.Cmdline)
	return strings.Contains(cmd, "antigravity") || strings.HasPrefix(cmd, "agy ") || cmd == "agy"
}

// verifyAgyHerdrPanelForeground verifies before sending a key over the herdr
// panel fast path that the live foreground process in pane is still the
// expected agy (pid, start).
// Returns (ok, mismatch, fallback):
//   - ok=true: verified live foreground agy matches expected identity
//   - mismatch=true: proven foreground agent/PID/start mismatch (reject 409 agent_changed)
//   - fallback=true: cannot verify exact (pid, start) via herdr alone; caller
//     should fall back to full convoPress + runGated host /proc verification.
func (s *Server) verifyAgyHerdrPanelForeground(ctx context.Context, sess *term.Session, socket, pane string, wantPID, wantStart int64) (ok, mismatch, fallback bool) {
	loc, hasLoc := s.locatedProcAcross(sess, sess.ID, pane)
	if !hasLoc {
		if st := s.peekConvoStateForPane(sess, pane); st != nil {
			st.mu.Lock()
			if st.bind != nil {
				loc = locatedAt{agent: st.bind.Agent, pid: st.bind.PID, start: st.bind.Start}
				hasLoc = true
			}
			st.mu.Unlock()
		}
	}
	if hasLoc {
		if loc.agent != "" && loc.agent != "agy" {
			return false, true, false
		}
		if wantPID > 0 && loc.pid > 0 && loc.pid != wantPID {
			return false, true, false
		}
		if wantStart > 0 && loc.start > 0 && loc.start != wantStart {
			return false, true, false
		}
	}
	if wantPID <= 0 && hasLoc && loc.pid > 0 {
		wantPID = loc.pid
	}
	if wantStart <= 0 && hasLoc && loc.start > 0 {
		wantStart = loc.start
	}
	pi := s.herdrPaneProcessInfo(ctx, sess, socket, pane)
	if pi == nil {
		return false, false, true
	}
	if len(pi.ForegroundProcesses) == 0 {
		return false, false, true
	}
	matchedAgy := false
	matchedPID := false
	for _, pe := range pi.ForegroundProcesses {
		if isAgyProcessEntry(pe) {
			matchedAgy = true
			if wantPID <= 0 || int64(pe.PID) == wantPID {
				matchedPID = true
			}
		}
	}
	if !matchedAgy || (wantPID > 0 && !matchedPID) {
		return false, true, false
	}
	if wantStart > 0 && !(hasLoc && loc.pid == wantPID && loc.start == wantStart) {
		return false, false, true
	}
	return true, false, false
}

// convoHerdrPanelKey serves live PanelWindow keypresses directly over herdr's
// Unix socket: optional lookDigest check, send key, brief repaint pause, and
// immediate ANSI screen read (each RPC on its own short-lived connection
// because herdr closes a connection after one request).
// Returns false if the socket cannot be reached or foreground verification must
// fall back to full convoPress + host /proc checks.
func (s *Server) convoHerdrPanelKey(w http.ResponseWriter, ctx context.Context, sess *term.Session, pane, socket string, claude, agy, codex bool, key, digest string, wantPID, wantStart int64, outcome, reason *string, release func()) bool {
	// P0-2: Never blindly trust a cached agy=false flag if the pane recently
	// switched from Claude/shell to agy. Inspect live herdr foreground process
	// info BEFORE deciding whether agy protections apply; when pane.process_info
	// returns nil or an empty list, probe host /proc via runHerdrClaudeProbe.
	livePI := s.herdrPaneProcessInfo(ctx, sess, socket, pane)
	hasLiveFG := livePI != nil && len(livePI.ForegroundProcesses) > 0
	liveAgy := false
	if hasLiveFG {
		for _, pe := range livePI.ForegroundProcesses {
			if isAgyProcessEntry(pe) {
				liveAgy = true
				break
			}
		}
	} else if !agy {
		probe, probed := s.runHerdrClaudeProbe(ctx, sess, socket, pane, "", 16)
		if !probed || probe.noProc {
			// Cannot verify foreground process over fast path; fall back to full
			// convoPress + host /proc verification (without calling release).
			return false
		}
		if canonicalAgentKind(probe.otherFGAgent) == "agy" {
			liveAgy = true
		}
	}
	effectiveAgy := agy || liveAgy
	agyEscGuard := effectiveAgy && key == "esc"
	if agyEscGuard && !hexDigest.MatchString(digest) && !hex16Digest.MatchString(digest) {
		// Never send a digest-less blind Esc to an agy panel: force the client
		// to refresh the panel view and pass the verified frame digest.
		release()
		*outcome, *reason = "refused", "screen_changed"
		writeError(w, http.StatusConflict, "screen_changed", "the screen changed; look again before answering")
		return true
	}
	needDigest := panelSettles(key) || (codex && panelLetter.MatchString(key))
	// Always read the live ANSI screen (~1ms over local Unix socket) so stale
	// agy=false cache can NEVER send an Esc or shortcut key into an active agy
	// approval card or subagentApprovalCard.
	tRead := time.Now()
	raw, dialed, err := herdrReadPanelANSI(ctx, sess, socket, pane, effectiveAgy)
	if !dialed {
		return false
	}
	if err != nil {
		logNoScreenWarn(sess, pane, herdrAgentKind("", effectiveAgy), "herdr", tRead, err)
		release()
		*reason = "no_screen"
		writeError(w, http.StatusBadGateway, "no_screen", "the pane's screen could not be read")
		return true
	}
	paneCols := s.agyPaneCols(sess, pane)
	if effectiveAgy {
		if liveCols, _ := herdrReadLivePaneCols(ctx, sess, socket, pane); liveCols >= 12 {
			paneCols = liveCols
			s.agyPaneColsCache.Store(sess.ID+"\x00"+pane, liveCols)
		}
	}
	// Highest-priority P0 guard:
	// - Unconditionally reject agy subagentApprovalCard even when !effectiveAgy;
	// - When effectiveAgy (confirmed by cache, pane.process_info, or /proc probe),
	//   also reject any unbound agy tool approval / trust dialog before checking
	//   lookDigest or agyEscPanelSafe.
	_, plainLines := splitAgyScreenLines(string(raw))
	if agyHasSubagentApprovalCard(plainLines) || (effectiveAgy && agyHasSubagentApprovalOrUnboundApproval(raw, paneCols)) {
		release()
		*outcome, *reason = "refused", "agent_waiting"
		writeError(w, http.StatusConflict, "agent_waiting", "an approval prompt is open; use the approval card or open the terminal")
		return true
	}
	if agyEscGuard {
		digOK := (len(digest) == 16 && agyScreenDigest16(raw) == digest) || (len(digest) == 64 && lookDigest(raw) == digest)
		if !digOK || !agyEscPanelSafe(raw, paneCols) {
			release()
			*outcome, *reason = "refused", "screen_changed"
			writeError(w, http.StatusConflict, "screen_changed", "the screen changed; look again before answering")
			return true
		}
	} else if needDigest && lookDigest(raw) != digest {
		if !claude || !s.lookCountdowns.matchesNormalized(digest, lookNormalized(raw), time.Now()) {
			release()
			*outcome, *reason = "refused", "screen_changed"
			writeError(w, http.StatusConflict, "screen_changed", "the screen changed; look again before answering")
			return true
		}
	}
	if effectiveAgy {
		fgOK, fgMismatch, fgFallback := s.verifyAgyHerdrPanelForeground(ctx, sess, socket, pane, wantPID, wantStart)
		if fgMismatch || (!agy && liveAgy && (wantPID <= 0 || wantStart <= 0)) {
			release()
			*outcome, *reason = "refused", "agent_changed"
			writeError(w, http.StatusConflict, "agent_changed", "that pane no longer runs this agent")
			return true
		}
		if !fgOK || fgFallback {
			return false
		}
	}
	c, err := herdr.DialWait(ctx, sess.Client(), socket, 2*time.Second)
	if err != nil {
		if needDigest || effectiveAgy {
			release()
			*outcome, *reason = "refused", "send_failed"
			writeError(w, http.StatusBadGateway, "send_failed", "could not send key to pane")
			return true
		}
		return false
	}
	defer release()
	var serr error
	if key == "shift+tab" {
		serr = c.SendInput(ctx, pane, "\x1b[Z", nil)
	} else {
		serr = c.SendKeys(ctx, pane, []string{key})
	}
	c.Close()
	if serr != nil {
		*outcome, *reason = "refused", "send_failed"
		writeError(w, http.StatusBadGateway, "send_failed", "could not send key to pane")
		return true
	}
	*outcome = "typed"
	s.notePaneInput(sess.ID, pane)
	// Brief pause so the TUI processes the key before reading the updated screen.
	select {
	case <-ctx.Done():
	case <-time.After(60 * time.Millisecond):
	}
	out := map[string]any{"ok": true}
	if raw, _, err := herdrReadPanelANSI(ctx, sess, socket, pane, effectiveAgy); err == nil {
		text, _, _ := screenOf(raw)
		look := lookDigest(raw)
		if claude {
			s.lookCountdowns.rememberNormalized(look, lookNormalized(raw))
		}
		out["text"], out["digest"], out["look"] = text, panelDigest(raw), look
	}
	writeJSON(w, http.StatusOK, out)
	return true
}

// panelDigest names a screen as read with its colours, without them: a cursor
// blinking in a panel's search box changes only its colours, and would never
// let a key that goes with the screen through. Read off that one read, so that
// it is of what is shown. The gate computes the same on the host: panelDigestPipe
// (cross-checked in a test).
func panelDigest(raw []byte) string {
	sum := sha256.Sum256(steadyScreen(panelSGR.ReplaceAll(bytes.ReplaceAll(raw, []byte{0}, nil), nil)))
	return hex.EncodeToString(sum[:])
}

var panelSGR = regexp.MustCompile(`\x1b\[[0-9;:]*m`)

// panelDigestPipe: panelDigest as a shell pipeline, of what comes in.
const panelDigestPipe = `tr -d '\000' | LC_ALL=C sed "s/$(printf '\033')\[[0-9;:]*m//g" | LC_ALL=C awk '` + steadyAwk + `' | sha256sum`

// A tool's row under way blinks: its "●" (macOS's "⏺") goes to a blank and back
// a few times a second, on a screen where nothing else moves. Counted, the
// digest went between two values, and half of all answers to the prompt under
// it were refused as "the screen changed" (11-06). Likewise, when background
// tasks are running, Claude Code ticks a spinner above and background-agent
// timers / status chrome below; for an active AskUserQuestion or Review dialog
// at the bottom of the screen, only the dialog itself (tab bar, question or
// review summary, options, ticks, and ❯ cursor) is hashed. Both sides — Go's
// steadyScreen and the host's steadyPipe — compute the exact same bytes.
var (
	blinkingMark = regexp.MustCompile(`(?m)^([ \t]*)(?:●|⏺)`)
)

func askDialogBounds(lines []string) (top, end int, ok bool) {
	return convo.AskDialogBounds(lines)
}

func isOverlineChrome(plain []string, i int) bool {
	return convo.IsOverlineChrome(plain, i)
}

// steadyScreen: a screen as it is named: no NUL, each line ended; for an active
// AskUserQuestion or Review dialog, only the dialog itself (tab bar, question,
// options, ticks, and cursor); otherwise the whole screen with live spinner
// lines, bottom agent-list row ages, and blinking leading marks normalized.
func steadyScreen(raw []byte) []byte {
	b := bytes.ReplaceAll(raw, []byte{0}, nil)
	if len(b) == 0 {
		return b
	}
	trimmed := bytes.TrimSuffix(b, []byte("\n"))
	rawLines := bytes.Split(trimmed, []byte("\n"))
	plain := make([]string, len(rawLines))
	for i, rl := range rawLines {
		plain[i] = strings.TrimSuffix(string(rl), "\r")
	}
	if top, end, ok := askDialogBounds(plain); ok {
		var out bytes.Buffer
		for i := top; i <= end; i++ {
			out.Write(rawLines[i])
			out.WriteByte('\n')
		}
		return out.Bytes()
	}
	normLines := make([][]byte, len(rawLines))
	for i, rl := range rawLines {
		if isOverlineChrome(plain, i) {
			normLines[i] = []byte("▔")
		} else {
			normLines[i] = rl
		}
	}
	out := agentRowsAged(append(bytes.Join(normLines, []byte("\n")), '\n'))
	out = spinnerLine.ReplaceAll(out, nil)
	out = blinkingMark.ReplaceAll(out, []byte("${1} "))
	return out
}

// (One mark a line, as above: "t" goes on to the next line once one is taken out.)
const blinkSed = `LC_ALL=C sed -e 's/^\([ 	]*\)●/\1 /' -e 't' -e 's/^\([ 	]*\)⏺/\1 /'`

// steadyAwk is steadyScreen as a POSIX awk program (bytes: LC_ALL=C; works on
// awk, mawk, gawk; no single quotes). Kept in exact parity with
// convo.AskDialogBounds and convo.IsDecorativeLine via shared screen fixtures.
const steadyAwk = `function isblank(s) { return s ~ /^[ \t]*$/ }
function isrule(s,  r) {
  r = "(\342\224\200|\342\224\201|\342\225\214|\342\224\204|\342\224\210|\342\226\224)"
  if (s ~ ("^[ \t]*" r r r r r r r r "+[ \t]*$")) return 1
  if (index(s, "\342\235\257") > 0 || index(s, "\342\234\202") > 0) return 0
  if (s ~ ("^[ \t]*" r r ".*" r "[ \t]*$")) return 1
  return s ~ ("^[ \t]*" r ".*" r r "[ \t]*$")
}
function isboxline(s,  t, r) {
  if (index(s, "\342\235\257") > 0 || index(s, "\342\234\202") > 0) return 0
  t = s
  gsub(/[ \t]|(\342\224\200|\342\224\201|\342\224\202|\342\224\203|\342\224\204|\342\224\210|\342\224\214|\342\224\220|\342\224\224|\342\224\230|\342\224\234|\342\224\243|\342\224\244|\342\224\253|\342\225\214|\342\225\255|\342\225\256|\342\225\257|\342\225\260|\342\226\224)/, "", t)
  if (t == "" && !isblank(s)) return 1
  r = "(\342\224\200|\342\224\201|\342\225\214|\342\224\204|\342\224\210|\342\226\224)"
  return s ~ ("^[ \t]*(\342\225\255|\342\224\214|\342\225\260|\342\224\224|\342\224\234|\342\224\243)" r "+.*" r "+(\342\225\256|\342\224\220|\342\225\257|\342\224\230|\342\224\244|\342\224\253)[ \t]*$")
}
function isboxtop(s,  sr) {
  if (index(s, "\342\235\257") > 0 || index(s, "\342\234\202") > 0) return 0
  sr = "(\342\224\200|\342\224\201)"
  if (s ~ ("^[ \t]*(\342\225\255|\342\224\214)" sr sr sr sr "+(\342\225\256|\342\224\220)[ \t]*$")) return 1
  return s ~ ("^[ \t]*(\342\225\255|\342\224\214)" sr "+.*" sr "+(\342\225\256|\342\224\220)[ \t]*$")
}
function isscroll(s,  t) {
  t = s
  gsub(/\302\240/, " ", t)
  sub(/^[ \t]*\342\224\202[ \t]?/, "", t)
  t = tolower(trimws(t))
  return t ~ /^(\342\206\221|\342\206\223)[ \t]+[0-9]+[ \t]+more[ \t]+lines?$/
}
function isoverline(s) {
  if (index(s, "\342\235\257") > 0 || isindented(s) || isopt(s)) return 0
  if (s ~ /^ ?\342\226\224\342\226\224\342\226\224\342\226\224\342\226\224\342\226\224\342\226\224(\342\226\224)+[ \t]*$/) return 1
  if (s ~ /^ ?\342\226\224\342\226\224.*(\342\226\224)+[ \t]*$/) return 1
  return s ~ /^ ?[^ \t].*[ \t](\342\226\224)+[ \t]*$/
}
function issolidrule(s) {
  return s ~ /^[ \t]*(\342\224\200|\342\224\201)(\342\224\200|\342\224\201)(\342\224\200|\342\224\201)(\342\224\200|\342\224\201)(\342\224\200|\342\224\201)(\342\224\200|\342\224\201)(\342\224\200|\342\224\201)(\342\224\200|\342\224\201)+[ \t]*$/
}
function isdialogtitle(s) {
  return s ~ /^[ \t]*[A-Z][A-Za-z0-9 ,-][A-Za-z0-9 ,-]+\?[ \t]*$/
}
function isoverlinechrome(i, nr,  j, blanks, nxt) {
  if (!isoverline(L[i])) return 0
  blanks = 0
  for (j = i + 1; j <= nr; j++) {
    if (isblank(L[j])) { blanks++; if (blanks > 2) return 0; continue }
    nxt = L[j]
    if (issolidrule(nxt) || nxt ~ /^[ \t]*\342\235\257([ \t]|$)/ || ismultitab(nxt) || islonetab(nxt) || isnewmultitab(nxt) || isnewlonetab(nxt) || wrappedtabend(j, nr) > 0 || isrevhead(nxt) || isdialogtitle(nxt)) return 1
    return 0
  }
  return 0
}
function ismultitab(s) { return s ~ /^[ \t]*(\342\206\220[ \t]+)?(\342\230\220|\342\230\222|\342\230\221)[ \t]+[^ \t].*[ \t]+(\342\234\224|\342\234\223)[ \t]+Submit([ \t]+\342\206\222)?[ \t]*$/ }
function islonetab(s) { return s ~ /^[ \t]*(\342\230\220|\342\230\222)[ \t]+[^ \t]/ }
function isnewmultitab(s) { return s ~ /^[ \t]*Ask[ \t][ \t]+[^ \t].*[ \t][ \t]+Submit[ \t]*$/ }
function isnewlonetab(s) { return s ~ /^[ \t]*Ask[ \t]+\302\267[ \t]+[^ \t]/ }
function isnewmultitabstart(s) { return s ~ /^[ \t]*Ask[ \t][ \t]+[^ \t]/ && !isnewlonetab(s) && s !~ /^[ \t]*Ask[ \t]+\302\267/ && !isnewmultitab(s) }
function isnewtabsubmitend(s) { return s ~ /^[ \t]*([^ \t].*[ \t][ \t]+)?Submit[ \t]*$/ }
function islegacymultitabstart(s) { return s ~ /^[ \t]*(\342\206\220[ \t]+)?(\342\230\220|\342\230\222|\342\230\221|\342\234\224|\342\234\223)[ \t]+[^ \t]/ && !ismultitab(s) }
function islegacytabcont(s) { return s ~ /^[ \t]*(\342\230\220|\342\230\222|\342\230\221|\342\234\224|\342\234\223)[ \t]+[^ \t]/ }
function islegacytabsubmitend(s) { return s ~ /^[ \t]*((\342\230\220|\342\230\222|\342\230\221|\342\234\224|\342\234\223)[ \t]+[^ \t].*[ \t]+)?(\342\234\224|\342\234\223)[ \t]+Submit([ \t]+\342\206\222)?[ \t]*$/ }
function isgutter(s) { return s ~ /^[ \t]*\342\224\202/ }
function iswrappedtabcontok(s) {
  if (isblank(s) || index(s, "\342\235\257") > 0 || isgutter(s) || isrule(s) || isboxline(s) || isscroll(s) || isopt(s) || ischat(s) || isrevhead(s) || ishint(s)) return 0
  return 1
}
function wrappednewtabend(st, lim,  k, mx) {
  if (st < 1 || st > lim || !isnewmultitabstart(L[st])) return 0
  mx = st + 4; if (mx > lim) mx = lim
  for (k = st + 1; k <= mx; k++) {
    if (!iswrappedtabcontok(L[k])) return 0
    if (isnewtabsubmitend(L[k])) return k
  }
  return 0
}
function wrappedlegacytabend(st, lim,  k, mx) {
  if (st < 1 || st > lim || !islegacymultitabstart(L[st])) return 0
  mx = st + 4; if (mx > lim) mx = lim
  for (k = st + 1; k <= mx; k++) {
    if (!iswrappedtabcontok(L[k])) return 0
    if (islegacytabsubmitend(L[k])) return k
    if (!islegacytabcont(L[k])) return 0
  }
  return 0
}
function wrappedtabend(st, lim,  e) {
  e = wrappednewtabend(st, lim)
  if (e > 0) return e
  return wrappedlegacytabend(st, lim)
}
function wrappednewtabstartat(ei, lo,  st, mn) {
  mn = ei - 4; if (mn < lo) mn = lo
  for (st = mn; st < ei; st++) {
    if (wrappednewtabend(st, ei) == ei) return st
  }
  return 0
}
function wrappedlegacytabstartat(ei, lo,  st, mn) {
  mn = ei - 4; if (mn < lo) mn = lo
  for (st = mn; st < ei; st++) {
    if (wrappedlegacytabend(st, ei) == ei) return st
  }
  return 0
}
function isopt(s) { return s ~ /^[ \t]*((\342\206\221|\342\206\223)[ \t]*)?(\342\235\257)?([ \t]*(\342\206\221|\342\206\223))?[ \t]*[0-9][0-9]?\.[ \t]+/ }
function optnum(s,  t) { t = s; sub(/^[ \t]*((\342\206\221|\342\206\223)[ \t]*)?(\342\235\257)?([ \t]*(\342\206\221|\342\206\223))?[ \t]*/, "", t); sub(/\..*$/, "", t); return t + 0 }
function optrest(s,  t) { t = s; sub(/^[ \t]*((\342\206\221|\342\206\223)[ \t]*)?(\342\235\257)?([ \t]*(\342\206\221|\342\206\223))?[ \t]*[0-9][0-9]?\.[ \t]+/, "", t); sub(/[ \t]+$/, "", t); return t }
function optcur(s) { return s ~ /^[ \t]*((\342\206\221|\342\206\223)[ \t]*)?\342\235\257([ \t]*(\342\206\221|\342\206\223))?[ \t]*[0-9][0-9]?\.[ \t]+/ }
function optdcol(s,  p) {
  p = s
  sub(/[0-9][0-9]?\.[ \t].*$/, "", p)
  gsub(/\342\235\257|\342\206\221|\342\206\223/, " ", p)
  gsub(/\t/, "    ", p)
  return length(p)
}
function optldcol(s,  p) {
  p = s
  sub(/[0-9][0-9]?\.[ \t].*$/, "", p)
  sub(/(\342\206\221|\342\206\223) ?/, "", p)
  gsub(/\342\235\257/, " ", p)
  gsub(/\t/, "    ", p)
  return length(p)
}
function issubmit(s) { return s ~ /^[ \t]*(\342\235\257[ \t]+)?(Submit|Next)[ \t]*$/ }
function ischat(s) { return s ~ /^[ \t]*(\342\235\257[ \t]+)?([0-9][0-9]?\.[ \t]+)?Chat about this[ \t]*$/ }
function isrevhead(s) { return s ~ /^[ \t]*Review your answers[ \t]*$/ }
function isagentrow(s) { return s ~ /^([ \t]*\342\235\257[ \t]+|(  |\t)[ \t]*)(\342\227\217|\342\227\257)[ \t]/ }
function isagentmain(s) { return s ~ /^([ \t]*\342\235\257[ \t]+|(  |\t)[ \t]*)(\342\227\217|\342\227\257)[ \t]+main[ \t]*$/ }
function isagentmark(s) { return s ~ /^[ \t]*(\342\235\257[ \t]+(\342\227\217|\342\227\257)|\342\227\257)[ \t]/ }
function isspinner(s) { return s ~ /^(\*|\302\267|\342\234\242|\342\234\263|\342\234\266|\342\234\273|\342\234\275) ([A-Za-z0-9 -]*\342\200\246.*|Waiting for [0-9]+ background (task|agent|shell)s?.*)$/ }
function ishintseg(p,  lp) {
  lp = tolower(p)
  return lp ~ /^(enter to (select|confirm|submit)|((\342\206\221|\342\206\223|\342\206\220|\342\206\222|\/)+|tab\/arrow keys|arrow keys)[ \t]+to (navigate|switch)|tab to (switch questions|amend)|space to toggle|n to add notes|esc to cancel|shift\+tab to approve with this feedback|ctrl\+g to edit in vim)$/
}
function ishint(s,  t, lt, parts, np, i, p, c) {
  t = trimws(s)
  if (t == "" || index(t, "\342\235\257") > 0) return 0
  if (t ~ /^(\302\267|\342\200\242)/ || t ~ /(\302\267|\342\200\242)$/) return 0
  lt = tolower(t)
  if (lt ~ /^ctrl\+g to edit in vim( (\302\267|\342\200\242) (~|\.|\/|\\|[a-z]:\\)[^ \t].*)?$/) return 1
  gsub(/\342\200\242/, "\302\267", t)
  np = split(t, parts, "\302\267")
  c = 0
  for (i = 1; i <= np; i++) {
    p = trimws(parts[i])
    if (p == "") continue
    if (!ishintseg(p)) return 0
    c++
  }
  return c > 0
}
function ishintpart(s) {
  return !isblank(s) && index(s, "\342\235\257") == 0 && !isopt(s) && !isrule(s) && !isboxline(s) && !isscroll(s) && !isbgfoot(s) && !isspinner(s) && !ischat(s) && !issubmit(s)
}
function joinwrappedhint(k,  lo, mn, s, i, sp, tight, seams, combos, m, p, cand) {
  if (k < 1 || !ishintpart(L[k])) return 0
  lo = k; mn = k - 5; if (mn < 1) mn = 1
  while (lo > mn && ishintpart(L[lo - 1])) lo--
  for (s = lo; s <= k; s++) {
    if (s == k) {
      cand = trimws(L[k])
      if (ishint(cand)) { wh_text = cand; return s }
      continue
    }
    sp = trimws(L[s]); tight = sp
    for (i = s + 1; i <= k; i++) {
      sp = sp " " trimws(L[i])
      tight = tight trimws(L[i])
    }
    if (ishint(sp)) { wh_text = sp; return s }
    if (ishint(tight)) { wh_text = tight; return s }
    seams = k - s
    if (seams <= 5) {
      combos = 1; for (i = 0; i < seams; i++) combos *= 2
      for (m = 1; m < combos - 1; m++) {
        cand = trimws(L[s]); p = 1
        for (i = 0; i < seams; i++) {
          if (int(m / p) % 2 == 1) cand = cand " " trimws(L[s + 1 + i])
          else cand = cand trimws(L[s + 1 + i])
          p *= 2
        }
        if (ishint(cand)) { wh_text = cand; return s }
      }
    }
  }
  return 0
}
function isnavhint(s) { return tolower(s) ~ /(enter to (select|confirm|submit)|to navigate|to switch|space to toggle|tab to switch questions)/ }
function isbgfoot(s) {
  if (index(s, "\342\235\257") > 0 || isopt(s)) return 0
  if (s ~ /^[ \t]*(\342\217\265|\342\217\270|\? for shortcuts|Tip:[ \t])/) return 1
  if (s ~ /([0-9]+ background (task|agent|shell)s?|[0-9]+ local agents?|\342\206\223 to manage|ctrl\+o to expand|ctrl\+t to hide)/) return 1
  if (s ~ /(\342\224\202.*(Ctx |\$[0-9])|(Ctx |\$[0-9]).*\342\224\202)/) return 1
  return 0
}
function isindented(s) { return substr(s, 1, 2) == "  " || substr(s, 1, 1) == "\t" }
function trimws(s) { sub(/^[ \t]+/, "", s); sub(/[ \t]+$/, "", s); return s }
{ raw[NR] = $0; p = $0; sub(/\r$/, "", p); L[NR] = p }
END {
  if (NR == 0) exit
  n = NR
  while (n > 0 && isblank(L[n])) n--
  top = 0; end = 0
  if (n >= 2) {
    k = n; sawAsk = 0; sawChat = 0; chatcur = 0; chatidx = 0
    while (k >= 1) {
      l = L[k]
      if (isblank(l)) { k--; continue }
      if (isagentrow(l)) {
        j = k; m = 0; hasMark = 0
        while (j >= 1 && isagentrow(L[j])) {
          if (isagentmark(L[j])) hasMark = 1
          if (isagentmain(L[j])) { m = 1; j--; break }
          j--
        }
        if (m && !hasMark) {
          seenb = 0
          for (b = k + 1; b <= n && seenb < 2; b++) {
            if (isblank(L[b])) continue
            seenb++
            if (L[b] ~ /([Ee]nter[ \t]+to[ \t]+switch|(\342\206\221[ \t]*\/?[ \t]*\342\206\223|\342\206\221|\342\206\223)[ \t]+to[ \t]+select)/) { hasMark = 1; break }
          }
        }
        if (m && hasMark) { k = j; continue }
        break
      }
      ws = joinwrappedhint(k)
      if (ws > 0) { if (isnavhint(wh_text)) sawAsk = 1; k = ws - 1; continue }
      if (isrule(l) || isboxline(l) || isscroll(l)) { k--; continue }
      if (ischat(l)) { sawChat = 1; if (index(l, "\342\235\257") > 0) { chatcur++; chatidx = k }; k--; continue }
      if (isspinner(l) || isbgfoot(l)) { k--; continue }
      break
    }
    if (k >= 2) {
      end = k
      subcur = 0; ss = end
      if (issubmit(L[end])) { if (index(L[end], "\342\235\257") > 0) subcur = 1; ss = end - 1 }
      oc = 0; lnum = 0; ccnt = 0; fopt = 0; maxopt = 0; bcol = -1; o1 = ""; o2 = ""; bad = 0
      lim = ss - 80; if (lim < 1) lim = 1
      minphys = -1; minlog = -1; seenopt = 0
      for (i = ss; i >= lim; i--) {
        l = L[i]
        if (isblank(l)) { if (seenopt) break; continue }
        if (isrule(l) || isboxtop(l) || ismultitab(l) || islonetab(l) || isnewmultitab(l) || isnewlonetab(l) || isrevhead(l)) break
        if (isopt(l)) {
          seenopt = 1
          dc = optdcol(l); lc = optldcol(l)
          if (minphys < 0 || dc < minphys) minphys = dc
          if (minlog < 0 || lc < minlog) minlog = lc
        }
      }
      if (minphys >= 0) bcol = (minphys - 1 > minlog) ? (minphys - 1) : minlog
      else bcol = -1
      for (i = ss; i >= lim; i--) {
        l = L[i]
        if (isrule(l) || isboxtop(l) || ismultitab(l) || islonetab(l) || isnewmultitab(l) || isnewlonetab(l) || isrevhead(l)) break
        if (isopt(l)) {
          dcol = optdcol(l)
          if (!optcur(l) && bcol >= 0 && dcol >= bcol + 2) continue
          num = optnum(l)
          if (oc == 0) { lnum = num; maxopt = i; if (bcol < 0) bcol = dcol }
          else if (num != lnum - 1) { bad = 1; break }
          else lnum = num
          oc++
          if (optcur(l)) ccnt++
          if (num == 1) o1 = optrest(l)
          else if (num == 2) o2 = optrest(l)
          fopt = i
          if (num == 1) break
        } else if (index(l, "\342\235\257") > 0) { bad = 1; break }
      }
      if (!bad && maxopt > 0) {
        for (m = maxopt + 1; m <= end; m++) {
          if (issubmit(L[m]) || isblank(L[m])) continue
          if (!isindented(L[m])) { bad = 1; break }
        }
      }
      if (!bad && oc >= 2 && lnum == 1 && ccnt + subcur + chatcur == 1 && fopt > 1) {
        if (oc == 2 && o1 == "Submit answers" && o2 == "Cancel") {
          rlim = fopt - 60; if (rlim < 1) rlim = 1
          ridx = 0; rcur = 0
          for (j = fopt - 1; j >= rlim; j--) {
            if (index(L[j], "\342\235\257") > 0) { rcur = 1; break }
            if (isrule(L[j]) || isboxtop(L[j]) || ismultitab(L[j])) break
            if (isrevhead(L[j])) ridx = j
          }
          if (rcur) ridx = 0
          if (ridx > 0) {
            top = ridx
            for (u = ridx - 1; u >= 1; u--) {
              if (isblank(L[u]) || isscroll(L[u]) || (isboxline(L[u]) && !isrule(L[u]) && !isboxtop(L[u]))) continue
              if (ismultitab(L[u])) top = u
              else { wst = wrappedlegacytabstartat(u, 1); if (wst > 0) top = wst }
              break
            }
          } else if (!rcur) {
            ntidx = 0; hascol = 0
            for (j = fopt - 1; j >= rlim; j--) {
              if (index(L[j], "\342\235\257") > 0) { rcur = 1; break }
              if (isrule(L[j]) || isboxtop(L[j])) break
              if (isnewmultitab(L[j])) { ntidx = j; break }
              wst = wrappednewtabstartat(j, rlim)
              if (wst > 0) { ntidx = wst; break }
              if (!isblank(L[j]) && !isscroll(L[j]) && !isboxline(L[j]) && index(L[j], ": ") > 0) hascol = 1
            }
            if (!rcur && ntidx > 0 && hascol) top = ntidx
          }
        }
        if (!top && (sawAsk || sawChat)) {
          tlim = fopt - 60; if (tlim < 1) tlim = 1
          fnb = 0; nbc = 0; hitrule = 0; acur = 0
          for (j = fopt - 1; j >= tlim; j--) {
            l = L[j]
            if (isrule(l) || isboxtop(l) || isoverlinechrome(j, NR)) { hitrule = 1; break }
            if (l ~ /^[ \t]*(\342\224\202[ \t]*)?\342\235\257[ \t]/) { acur = 1; break }
            if (!isblank(l) && !isscroll(l) && !isboxline(l)) { fnb = j; nbc++ }
          }
          if (!acur && (hitrule || tlim == 1) && fnb > 0 && nbc >= 2) {
            if (ismultitab(L[fnb]) || islonetab(L[fnb]) || isnewmultitab(L[fnb]) || isnewlonetab(L[fnb])) { top = fnb; if (chatcur == 1 && chatidx > end) end = chatidx }
            else {
              we = wrappedtabend(fnb, fopt - 1)
              if (we > 0) {
                for (j = we + 1; j < fopt; j++) {
                  if (!isblank(L[j]) && !isscroll(L[j]) && !isboxline(L[j])) { top = fnb; if (chatcur == 1 && chatidx > end) end = chatidx; break }
                }
              }
            }
          }
        }
      }
    }
  }
  if (top > 0) {
    for (i = top; i <= end; i++) print raw[i]
    exit
  }
  # Fallback: full screen with bottom agent-list row ages, spinner lines, and blinking marks normalized.
  an = NR
  while (an > 0 && isblank(raw[an])) an--
  ai = an; am = 0
  while (ai > 0 && isagentrow(raw[ai])) { if (isagentmain(raw[ai])) am = 1; ai-- }
  if (am) for (k = ai + 1; k <= an; k++) while (sub(/[ \t]+[0-9]+[hms][ \t]*$/, "", raw[k])) ;
  for (i = 1; i <= NR; i++) {
    s = raw[i]
    if (isoverlinechrome(i, NR)) s = "\342\226\224"
    else if (isspinner(s)) s = ""
    else if (match(s, /^[ \t]*(\342\227\217|\342\217\272)/)) s = substr(s, 1, RLENGTH - 3) " " substr(s, RLENGTH + 1)
    print s
  }
}`

const steadyPipe = `tr -d '\000' | LC_ALL=C awk '` + steadyAwk + `'`

// The terminal shown as it is names its screen without what is seen to move by
// itself: an agent at work draws a spinner and counts seconds, and a key that had
// to go on that very screen could never go. Only that goes, each seen on real
// screens: the spinner's own line, the mark that blinks, and the seconds at the
// end of the rows of the list of agents: the last thing on the screen, with its
// "main" row (words of a prompt that look like a row are neither). Everything
// else counts, digits and blanks too: "kill -TERM 1234" is not "kill -TERM 5678".
// Anything else moving: the screen is said to have changed, nothing is pressed.
var spinnerMarks = []string{`*`, `·`, `✢`, `✳`, `✶`, `✻`, `✽`}

var (
	spinnerLine = regexp.MustCompile(`(?m)^(?:\*|·|✢|✳|✶|✻|✽) (?:[A-Za-z0-9 -]*….*|Waiting for [0-9]+ background (?:task|agent|shell)s?.*)$`)
	agentRow    = regexp.MustCompile(`^[ \t]*(?:❯[ \t]+)?(?:●|◯)[ \t]`)
	agentMain   = regexp.MustCompile(`^[ \t]*(?:❯[ \t]+)?(?:●|◯)[ \t]+main[ \t]*$`)
	rowAge      = regexp.MustCompile(`[ \t]+[0-9]+[hms][ \t]*$`)
	blankLine   = regexp.MustCompile(`^[ \t]*$`)
)

// agentRowsAged: b, its lines ended, without the time at the end of the rows of
// a list of agents at its end.
func agentRowsAged(b []byte) []byte {
	if len(b) == 0 {
		return b
	}
	lines := bytes.Split(bytes.TrimSuffix(b, []byte("\n")), []byte("\n"))
	n := len(lines)
	for n > 0 && blankLine.Match(lines[n-1]) {
		n--
	}
	i, hasMain := n, false
	for i > 0 && agentRow.Match(lines[i-1]) {
		i--
		hasMain = hasMain || agentMain.Match(lines[i])
	}
	if hasMain {
		for k := i; k < n; k++ {
			for rowAge.Match(lines[k]) {
				lines[k] = rowAge.ReplaceAll(lines[k], nil)
			}
		}
	}
	return append(bytes.Join(lines, []byte("\n")), '\n')
}

const agentRowsAwk = `{ l[NR] = $0 } END { n = NR; while (n > 0 && l[n] ~ /^[ 	]*$/) n--; i = n; m = 0; while (i > 0 && l[i] ~ /^[ 	]*(❯[ 	]+)?(●|◯)[ 	]/) { if (l[i] ~ /^[ 	]*(❯[ 	]+)?(●|◯)[ 	]+main[ 	]*$/) m = 1; i-- } if (m) for (k = i + 1; k <= n; k++) while (sub(/[ 	]+[0-9]+[hms][ 	]*$/, "", l[k])) ; for (k = 1; k <= NR; k++) print l[k] }`

// OpenCode 2's, at work: the spinner before a command it runs ("┃  ⠼ touch x",
// one of the Braille patterns, turning while it asks leave to run it too) and
// the bar at its foot ("⬝⬝■■■■■■ esc interrupt"), each the same for the name.
// Seen on real screens (OpenCode 2.2.6, 11-08); nothing else of its.
var (
	ocSpinner = regexp.MustCompile(`(?m)^([ \t]*┃[ \t]+)[\x{2800}-\x{28FF}]`)
	ocBar     = regexp.MustCompile(`(?m)^([ \t]*)[⬝■]+ `)
)

// ocMotionAwk: ocSpinner and ocBar on the host (bytes: LC_ALL=C).
const ocMotionAwk = `{ if (match($0, /^[ 	]*\342\224\203[ 	]+\342[\240-\243][\200-\277]/)) $0 = substr($0, 1, RLENGTH - 3) " " substr($0, RLENGTH + 1)
  else if (match($0, /^[ 	]*(\342\254\235|\342\226\240)+ /)) { e = RLENGTH; match($0, /^[ 	]*/); $0 = substr($0, 1, RLENGTH) "\342\226\240 " substr($0, e + 1) }
  print }`

func lookNormalized(raw []byte) []byte {
	b := panelSGR.ReplaceAll(bytes.ReplaceAll(raw, []byte{0}, nil), nil)
	b = ocBar.ReplaceAll(ocSpinner.ReplaceAll(b, []byte("${1} ")), []byte("${1}■ "))
	b = blinkingMark.ReplaceAll(spinnerLine.ReplaceAll(agentRowsAged(b), nil), []byte("${1} "))
	return b
}

func lookDigest(raw []byte) string {
	sum := sha256.Sum256(lookNormalized(raw))
	return hex.EncodeToString(sum[:])
}

// rawLookDigest hashes the exact ANSI screen bytes verbatim (preserving all
// SGR color sequences and spacing; normalizing only NUL, CR, and trailing
// newlines) so any highlight move or modal change invalidates the gate.
func rawLookDigest(raw []byte) string {
	b := bytes.ReplaceAll(bytes.ReplaceAll(raw, []byte{0}, nil), []byte{'\r'}, nil)
	b = bytes.TrimRight(b, "\n")
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

const rawLookDigestPipe = `tr -d '\000\r' | LC_ALL=C awk '{a[NR]=$0} END {n=NR; while(n>0 && a[n]=="") n--; for(i=1;i<=n;i++) printf "%s%s", (i>1 ? "\n" : ""), a[i]}' | sha256sum`

// lookNormPipe: lookNormalized as a shell pipeline, of what comes in.
var lookNormPipe = func() string {
	sed := ""
	for _, m := range spinnerMarks {
		if m == "*" {
			m = `\*`
		}
		sed += ` -e 's/^` + m + ` [A-Za-z0-9 -]*….*$//'`
		sed += ` -e 's/^` + m + ` Waiting for [0-9][0-9]* background task.*$//'`
		sed += ` -e 's/^` + m + ` Waiting for [0-9][0-9]* background agent.*$//'`
		sed += ` -e 's/^` + m + ` Waiting for [0-9][0-9]* background shell.*$//'`
	}
	return `tr -d '\000' | LC_ALL=C sed "s/$(printf '\033')\[[0-9;:]*m//g" | LC_ALL=C awk '` + ocMotionAwk + `' | LC_ALL=C awk '` + agentRowsAwk + `' | LC_ALL=C sed` + sed + ` | ` + blinkSed
}()

// lookDigestPipe: lookDigest as a shell pipeline, of what comes in.
var lookDigestPipe = lookNormPipe + ` | sha256sum`

// POST /api/sessions/{id}/conversation/panel-screen → {"text", "digest"}: the
// screen, with its colours, to show a panel of its own by.
func (s *Server) apiConversationPanelScreen(w http.ResponseWriter, r *http.Request) {
	s.convoPress(w, r, "panel_screen")
}

// POST /api/sessions/{id}/conversation/panel (as a press, with one key, and
// the digest of the screen shown where the key settles something); 409
// no_dialog where none is open any more, screen_changed where it is not the
// one shown: nothing pressed.
func (s *Server) apiConversationPanel(w http.ResponseWriter, r *http.Request) {
	s.convoPress(w, r, "panel")
}
