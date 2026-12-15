package web

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/term"
)

// Claude Code in-place conversation rewind: HTTP endpoint, immutable herdr
// snapshot reading, cross-connection physical-pane locking, pending rewind
// overlay store (in-memory; lost on gateway restart), and herdr/tmux pane
// drivers that verify full identity before every keypress.

const (
	rewindStoreMax             = 256
	rewindStoreTTL             = 7 * 24 * time.Hour
	rewindClockSlack           = 10 * time.Minute
	rewindMaxSteps             = 200
	rewindConfirmOpt           = "Restore conversation"
	rewindConfirmCodeOpt       = "Restore code and conversation"
	rewindMaxFiles             = 200
	rewindMaxFileBytes         = 512
	rewindMaxFilesTotalBytes   = 4096
	claudeRewindTargetMaxRunes = 2000
)

var (
	claudeRewindStep        = 200 * time.Millisecond
	claudeRewindWait        = 4 * time.Second
	claudeRewindPostWait    = 5 * time.Second
	claudeRewindClearWait   = 2500 * time.Millisecond
	claudeRewindCleanupWait = 8 * time.Second
)

type rewindError struct {
	status int
	code   string
	msg    string
}

func (e *rewindError) Error() string { return e.code + ": " + e.msg }
func rwErr(status int, code, msg string) *rewindError {
	return &rewindError{status: status, code: code, msg: msg}
}

func isIdentityErr(err error) bool {
	var re *rewindError
	if !errors.As(err, &re) {
		return false
	}
	return re.code == "terminal_changed" || re.code == "process_changed" || re.code == "session_changed" || re.code == "not_in_front" || re.code == "pane_moved" || re.code == "pane_not_in_session"
}

func asRewindErr(err error) *rewindError {
	if err == nil {
		return nil
	}
	var re *rewindError
	if errors.As(err, &re) {
		return re
	}
	if errors.Is(err, sshx.ErrBusy) {
		return rwErr(http.StatusTooManyRequests, "ssh_channels_busy", "too many active SSH channels on this connection; close a panel or try again shortly")
	}
	return rwErr(http.StatusBadGateway, "host_error", err.Error())
}

// ---------------------------------------------------------------------------
// herdr snapshot reading (immutable copy merging Panes + Agents)
// ---------------------------------------------------------------------------

// herdrPaneSnapshot merges Panes (AgentSession, Tokens, Label) and Agents
// (AgentStatus, TerminalID, StateSeq) for pane into a fresh copy without
// mutating snap or sharing maps/pointers.
func herdrPaneSnapshot(snap *herdr.Snapshot, pane string) (herdr.Pane, bool) {
	if snap == nil || pane == "" {
		return herdr.Pane{}, false
	}
	var out herdr.Pane
	var found bool
	var tokens map[string]string
	merge := func(src herdr.Pane, prefer bool) {
		if !found {
			out.ID, found = src.ID, true
		}
		pick := func(dst *string, v string) {
			if v != "" && (prefer || *dst == "") {
				*dst = v
			}
		}
		pick(&out.TabID, src.TabID)
		pick(&out.WorkspaceID, src.WorkspaceID)
		pick(&out.AgentStatus, src.AgentStatus)
		pick(&out.Agent, src.Agent)
		pick(&out.Name, src.Name)
		pick(&out.Cwd, src.Cwd)
		pick(&out.ForegroundCwd, src.ForegroundCwd)
		pick(&out.Label, src.Label)
		pick(&out.Title, src.Title)
		pick(&out.TerminalID, src.TerminalID)
		out.Focused = out.Focused || src.Focused
		out.StateSeq = max(out.StateSeq, src.StateSeq)
		if src.AgentSession != nil && (prefer || out.AgentSession == nil) {
			cp := *src.AgentSession
			out.AgentSession = &cp
		}
		if len(src.Tokens) > 0 {
			if tokens == nil {
				tokens = make(map[string]string, len(src.Tokens))
			}
			for k, v := range src.Tokens {
				if _, exists := tokens[k]; prefer || !exists {
					tokens[k] = v
				}
			}
		}
	}
	for i := range snap.Panes {
		if snap.Panes[i].ID == pane {
			merge(snap.Panes[i], false)
			break
		}
	}
	for i := range snap.Agents {
		if snap.Agents[i].ID == pane {
			merge(snap.Agents[i], true)
			break
		}
	}
	if !found {
		return herdr.Pane{}, false
	}
	out.Tokens = tokens
	return out, true
}

func (h *herdrSockets) paneDetail(id, pane string) (herdr.Pane, bool) {
	snap, ok := h.snapshotOf(id)
	if !ok {
		return herdr.Pane{}, false
	}
	return herdrPaneSnapshot(snap, pane)
}

// herdrValidatedUUID returns a Claude Code UUID reported by herdr, ignoring
// non-UUID hook values (e.g. Devin CLI's "cuddly-dime") and missing values.
func herdrValidatedUUID(p herdr.Pane) string {
	if v := agentSession(p); v != "" && convoUUID.MatchString(v) {
		return v
	}
	return ""
}

// ---------------------------------------------------------------------------
// Pending rewind record store (in-memory; lost on gateway restart)
// ---------------------------------------------------------------------------

type rewindKey struct {
	paneKey string
	sid     string
	pid     int64
	start   int64
}

type rewindMark struct {
	gen        uint64
	targetID   string
	knownUsers map[string]bool
	at         time.Time // gateway clock for TTL/LRU eviction
	since      time.Time // remote host clock for RewindSettled (or gateway - rewindClockSlack)
}

type rewindStore struct {
	mu      sync.Mutex
	m       map[rewindKey]*rewindMark
	nextGen uint64
	now     func() time.Time
}

func (r *rewindStore) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

func (r *rewindStore) set(key rewindKey, targetID string, knownUsers map[string]bool, remoteAt time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.m == nil {
		r.m = make(map[rewindKey]*rewindMark)
	}
	now := r.clock()
	if _, exists := r.m[key]; !exists && len(r.m) >= rewindStoreMax {
		cutoff := now.Add(-rewindStoreTTL)
		evicted := false
		for k, v := range r.m {
			if v.at.Before(cutoff) {
				delete(r.m, k)
				evicted = true
			}
		}
		if !evicted && len(r.m) >= rewindStoreMax {
			var oldKey rewindKey
			var oldAt time.Time
			for k, v := range r.m {
				if oldAt.IsZero() || v.at.Before(oldAt) {
					oldKey, oldAt = k, v.at
				}
			}
			delete(r.m, oldKey)
		}
	}
	since := remoteAt
	if since.IsZero() {
		since = now.Add(-rewindClockSlack)
	}
	r.nextGen++
	r.m[key] = &rewindMark{
		gen:        r.nextGen,
		targetID:   targetID,
		knownUsers: maps.Clone(knownUsers),
		at:         now,
		since:      since,
	}
}

func (r *rewindStore) get(key rewindKey) *rewindMark {
	r.mu.Lock()
	defer r.mu.Unlock()
	m := r.m[key]
	if m == nil {
		return nil
	}
	return &rewindMark{
		gen:        m.gen,
		targetID:   m.targetID,
		knownUsers: maps.Clone(m.knownUsers),
		at:         m.at,
		since:      m.since,
	}
}

func (r *rewindStore) deleteIf(key rewindKey, gen uint64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if cur := r.m[key]; cur != nil && cur.gen == gen {
		delete(r.m, key)
		return true
	}
	return false
}

func (s *Server) syncClaudeRewind(sess *term.Session, st *convoState) string {
	if st.agent != "claude" || st.sub || st.bind == nil {
		if st.rewindTarget != "" {
			st.rewindTarget = ""
			st.gen = convoGens.Add(1)
		}
		return ""
	}
	cl, ok := st.parser.(*convo.Claude)
	if !ok {
		return ""
	}
	key := rewindKey{paneKey: s.convoReplyKey(sess, st.bind.Pane), sid: st.bind.Session, pid: st.bind.PID, start: st.bind.Start}
	mark := s.rewinds.get(key)
	for mark != nil && cl.RewindSettled(mark.targetID, mark.since, mark.knownUsers) {
		if s.rewinds.deleteIf(key, mark.gen) {
			mark = nil
			break
		}
		// Another connection replaced the mark with a newer one; re-evaluate it.
		next := s.rewinds.get(key)
		if next == nil || next.gen == mark.gen {
			mark = nil
			break
		}
		mark = next
	}
	want := ""
	if mark != nil {
		want = mark.targetID
	}
	if want != st.rewindTarget {
		st.rewindTarget = want
		st.gen = convoGens.Add(1)
	}
	return want
}

func overlayRewindEntries(st *convoState, targetID string, entries []convo.Entry) []convo.Entry {
	if targetID == "" || len(entries) == 0 {
		return entries
	}
	cl, ok := st.parser.(*convo.Claude)
	if !ok {
		return entries
	}
	targetSeq, found := cl.SeqOf(targetID)
	if !found && !st.older {
		return entries
	}
	out := append([]convo.Entry(nil), entries...)
	for i := range out {
		if !found || out[i].Seq >= targetSeq {
			out[i].Gone = true
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Remote shell scripts & real pane implementations (herdr + tmux)
// ---------------------------------------------------------------------------

// claudeRewindCheckVarsShWithTmux sets PATH and identity variables for remote scripts.
func claudeRewindCheckVarsShWithTmux(mode, pane, socket, tmuxPanePID string, pid, start int64, sid string, tmuxID tmuxTargetID) string {
	q := sshx.QuoteShell
	var b strings.Builder
	b.WriteString(`PATH="$HOME/.local/bin:$HOME/bin:$HOME/.cargo/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"` + "\n")
	b.WriteString(claudeConfigDirSh)
	b.WriteString("pid=" + strconv.FormatInt(pid, 10) + " start=" + strconv.FormatInt(start, 10) + " sid=" + q(sid) + " pane=" + q(pane) + "\n")
	if mode == "tmux" {
		tmuxID = sanitizeTmuxTarget(tmuxID)
		b.WriteString("unset TMUX TMUX_PANE\n")
		b.WriteString("tpp=" + q(tmuxPanePID) + " sidwant=" + q(tmuxID.SessionID) + " pidwant=" + q(tmuxID.ServerPID) + " tsock=" + q(tmuxID.SocketPath) + "\n")
		b.WriteString("tcmd() {\n")
		b.WriteString(`  case "$tsock" in '') tmux "$@" ;; /*) tmux -S "$tsock" "$@" ;; *) tmux -L "$tsock" "$@" ;; esac` + "\n")
		b.WriteString("}\n")
	} else {
		b.WriteString("sock=" + q(socket) + "\n")
	}
	return b.String()
}

// claudeRewindCheckBodySh emits the identity checks (exits 31/32/33/34/38 on mismatch).
func claudeRewindCheckBodySh(mode string) string {
	var b strings.Builder
	if mode == "tmux" {
		b.WriteString(`[ -n "$sidwant" ] || exit 38` + "\n")
		b.WriteString(`tmeta=$(tcmd -u display-message -p -t "$pane" '#{pid} #{session_id} #{pane_id} #{pane_pid} #{pane_dead} #{pane_tty}' 2>/dev/null 9>&-) || exit 38` + "\n")
		b.WriteString("IFS=' ' read -r tsrv tsid tpid_id tpp_live tdead tty <<EOF\n$tmeta\nEOF\n")
		b.WriteString(`[ -n "$tsrv" ] && [ "$tsid" = "$sidwant" ] && [ "$tpid_id" = "$pane" ] || exit 38` + "\n")
		b.WriteString(`[ -z "$pidwant" ] || [ "$tsrv" = "$pidwant" ] || exit 38` + "\n")
		b.WriteString(`[ "$tpp_live" = "$tpp" ] && [ "$tdead" = "0" ] || exit 34` + "\n")
		b.WriteString(`[ -n "$tty" ] && [ "$(readlink "/proc/$pid/fd/0" 2>/dev/null)" = "$tty" ] || exit 31` + "\n")
		b.WriteString(`if env_t=$(tr '\0\n' '\n\001' <"/proc/$pid/environ" 2>/dev/null | grep -m 1 '^TMUX='); then` + "\n")
		b.WriteString(`  env_t=${env_t#TMUX=}; env_t=${env_t#*,}; env_t=${env_t%%,*}` + "\n")
		b.WriteString(`  [ -z "$env_t" ] || [ "$env_t" = "$tsrv" ] || exit 38` + "\n")
		b.WriteString("fi\n")
	} else {
		b.WriteString(`tr '\0\n' '\n\001' <"/proc/$pid/environ" 2>/dev/null | grep -qxF "HERDR_PANE_ID=$pane" || exit 31` + "\n")
		b.WriteString(`tr '\0\n' '\n\001' <"/proc/$pid/environ" 2>/dev/null | grep -qxF "HERDR_SOCKET_PATH=$sock" || exit 31` + "\n")
	}
	b.WriteString(`stat=$(tr '\n' ' ' <"/proc/$pid/stat" 2>/dev/null) || exit 31` + "\n")
	b.WriteString(`rest=${stat##*) }` + "\n")
	b.WriteString(`[ "$(printf '%s' "$rest" | cut -d' ' -f20)" = "$start" ] || exit 31` + "\n")
	b.WriteString(`pgrp=$(printf '%s' "$rest" | cut -d' ' -f3); tpgid=$(printf '%s' "$rest" | cut -d' ' -f6)` + "\n")
	b.WriteString(`[ -n "$pgrp" ] && [ "$pgrp" = "$tpgid" ] || exit 32` + "\n")
	b.WriteString(`claude_cfg_dir "/proc/$pid"` + "\n")
	b.WriteString(`c=$(head -c 65536 "$clcfg/sessions/$pid.json" 2>/dev/null | tr -d '\n')` + "\n")
	b.WriteString(`ps=$(printf '%s' "$c" | grep -o '"procStart" *: *"*[0-9]*"*' | head -n 1 | tr -dc '0-9')` + "\n")
	b.WriteString(`[ "$ps" = "$start" ] || exit 31` + "\n")
	b.WriteString(`csid=$(printf '%s' "$c" | grep -o '"sessionId" *: *"[0-9a-fA-F-]*"' | head -n 1 | sed 's/.*"\([0-9a-fA-F-]*\)"$/\1/')` + "\n")
	b.WriteString(`[ "$csid" = "$sid" ] || exit 33` + "\n")
	return b.String()
}

// claudeRewindCheckSh verifies full identity on host right before key delivery.
// Exit codes: 31=process_changed, 32=not_in_front, 33=session_changed, 34=terminal_changed, 38=pane_moved.
func claudeRewindCheckSh(mode, pane, socket, tmuxPanePID string, pid, start int64, sid string) string {
	return claudeRewindCheckShWithTmux(mode, pane, socket, tmuxPanePID, pid, start, sid, tmuxTargetID{})
}

func claudeRewindCheckShWithTmux(mode, pane, socket, tmuxPanePID string, pid, start int64, sid string, tmuxID tmuxTargetID) string {
	return claudeRewindCheckVarsShWithTmux(mode, pane, socket, tmuxPanePID, pid, start, sid, tmuxID) + claudeRewindCheckBodySh(mode)
}

var claudeRewindAllowedKeys = map[string]string{
	"esc": "Escape", "up": "Up", "down": "Down", "enter": "Enter", "ctrl+c": "C-c",
}

func claudeRewindPressSh(mode, pane, socket, tmuxPanePID string, pid, start int64, sid string, keys []string) (string, error) {
	return claudeRewindPressShWithTmux(mode, pane, socket, tmuxPanePID, pid, start, sid, keys, tmuxTargetID{})
}

func claudeRewindPressShWithTmux(mode, pane, socket, tmuxPanePID string, pid, start int64, sid string, keys []string, tmuxID tmuxTargetID) (string, error) {
	if len(keys) == 0 {
		return "", errors.New("no keys")
	}
	q := sshx.QuoteShell
	var b strings.Builder
	b.WriteString(claudeRewindCheckVarsShWithTmux(mode, pane, socket, tmuxPanePID, pid, start, sid, tmuxID))
	b.WriteString("check_id() {\n")
	b.WriteString(claudeRewindCheckBodySh(mode))
	b.WriteString("}\n")
	for i, k := range keys {
		tk, ok := claudeRewindAllowedKeys[k]
		if !ok {
			return "", errors.New("invalid rewind key: " + k)
		}
		if i > 0 && k == "esc" && keys[i-1] == "esc" {
			b.WriteString("sleep 0.05\n")
		}
		b.WriteString("check_id\n")
		if mode == "tmux" {
			b.WriteString(`tcmd send-keys -t "$pane" ` + q(tk) + ` 9>&- || exit 6` + "\n")
		} else {
			b.WriteString(`HERDR_SOCKET_PATH="$sock" herdr pane send-keys "$pane" ` + q(k) + ` >/dev/null 2>&1 9>&- || exit 6` + "\n")
		}
	}
	b.WriteString("echo ok\n")
	return b.String(), nil
}

// claudeRewindAwkCommon provides shared UTF-8-aware (under LC_ALL=C) whitespace
// normalization, overline/rule detection, and panel header/footer helpers used
// by both claudeRewindPickerAwk and claudeRewindCommitAwk.
// Go has already verified display/ellipsis/tag rules against the session log and
// passes the exact verified screen line in ENVIRON["TARGET_FIRST"]; awk only
// verifies that the live screen right before Enter still shows the same page,
// the same verified line, and the expected option.
const claudeRewindAwkCommon = `
BEGIN {
  want = ENVIRON["TARGET_FIRST"]
  want_trunc = (ENVIRON["TARGET_TRUNC"] == "1")
  arrow = "❯"
  pipe = "│"
  opt_want = "Restore conversation"
  last_bar = 0
}
function normspace(s) {
  gsub(/\342\200\213/, "", s)
  gsub(/\357\273\277/, "", s)
  gsub(/\342\201\240/, "", s)
  gsub(/[\r\n\t\v\f ]+/, " ", s)
  gsub(/\302[\205\240]/, " ", s)
  gsub(/\341\232\200/, " ", s)
  gsub(/\342\200[\200-\212\250\251\257]/, " ", s)
  gsub(/\342\201\237/, " ", s)
  gsub(/\343\200\200/, " ", s)
  return s
}
function trim(s) {
  sub(/\r$/, "", s)
  sub(/^[ \t]+/, "", s)
  sub(/[ \t]+$/, "", s)
  return s
}
function rtrim(s) {
  sub(/[ \t\r]+$/, "", s)
  return s
}
function lead_spaces(s) {
  match(s, /^ */)
  return RLENGTH
}
function onespace(s) {
  s = normspace(s)
  sub(/^ +/, "", s)
  sub(/ +$/, "", s)
  gsub(/ +/, " ", s)
  return s
}
function is_bar(s,    tmp, n) {
  tmp = trim(s)
  n = gsub(/▔/, "", tmp)
  return (n >= 8 && tmp == "")
}
function is_rule_plain(s,    tmp, n) {
  tmp = rtrim(s)
  n = gsub(/─/, "", tmp)
  n += gsub(/━/, "", tmp)
  return (n >= 8 && tmp == "")
}
function is_box_top(s,    tmp) {
  if (is_rule_plain(s)) return 1
  tmp = rtrim(s)
  if (length(tmp) >= 4 && (substr(tmp, length(tmp) - 3) == " ─" || substr(tmp, length(tmp) - 3) == " ━")) {
    gsub(/─/, "", tmp)
    gsub(/━/, "", tmp)
    gsub(/ /, "", tmp)
    return (tmp != "")
  }
  return 0
}
function is_box_foot(top, line) {
  top = rtrim(top)
  line = rtrim(line)
  if (line == top) return 1
  if (is_rule_plain(top)) return 0
  return is_rule_plain(line)
}
function has_normal_box(start, stop,    i, j, t, lim) {
  for (i = stop - 1; i >= start + 1; i--) {
    t = trim(lines[i])
    if (substr(t, 1, length(arrow)) != arrow || !is_box_top(lines[i - 1])) continue
    lim = i + 10
    if (lim > stop) lim = stop
    for (j = i + 1; j <= lim; j++) {
      if (is_box_foot(lines[i - 1], lines[j])) return 1
    }
  }
  return 0
}
function is_picker_footer(s,    l) {
  l = tolower(onespace(s))
  return (l == "enter to continue · esc to cancel" ||
          l == "↑/↓ to navigate · enter to continue · esc to cancel")
}
function is_confirm_footer(s,    l) {
  l = tolower(onespace(s))
  return (l == "enter to confirm · esc to go back" ||
          l == "enter to continue · esc to cancel")
}
function is_picker_hint(s,    l) {
  l = tolower(onespace(s))
  if (index(l, "you sent this message") > 0) return 0
  return (index(l, "restore the code and/or conversation") > 0 ||
          index(l, "restore the conversation to the point before") > 0)
}
function is_confirm_header(s,    l) {
  l = tolower(onespace(s))
  return (index(l, "restore to the point before you sent this message:") > 0 ||
          index(l, "restore the conversation to the point before you sent this message:") > 0)
}
function is_checking_code(s,    l) {
  l = tolower(onespace(s))
  return (l == "checking for code changes…" ||
          l == "checking for code changes..." ||
          l == "checking for code changes")
}
function is_confirm_opt_label(s,    l) {
  l = tolower(onespace(s))
  return (l == "restore code and conversation" ||
          l == "restore conversation" ||
          l == "restore code" ||
          l == "summarize from here" ||
          l == "summarize up to here" ||
          l == "never mind")
}
{
  sub(/\r$/, "")
  lines[NR] = $0
  if (is_bar($0)) last_bar = NR
}
`

// claudeRewindPickerAwk verifies the captured screen strictly below the last
// ▔ rule: panel is the Rewind picker (not a confirm screen and not followed by
// a normal prompt box), and the sole cursor ❯ row (at the same indent as the
// Rewind title, and not the bottom "(current)" sentinel) still equals the exact
// verified screen line in ENVIRON["TARGET_FIRST"]. Exits 36 on any mismatch.
const claudeRewindPickerAwk = claudeRewindAwkCommon + `
END {
  want_os = onespace(want)
  if (want_os == "" || last_bar == 0) exit 36
  if (has_normal_box(last_bar + 1, NR)) exit 36
  title_idx = 0
  title_indent = 0
  footer_idx = 0
  opt_lines = 0
  known_opts = 0
  for (i = last_bar + 1; i <= NR; i++) {
    t = trim(lines[i])
    if (title_idx == 0 && t == "Rewind") {
      title_idx = i
      title_indent = lead_spaces(lines[i])
    }
    if (title_idx > 0 && i > title_idx && is_picker_footer(t)) {
      footer_idx = i
    }
    opt_cand = t
    if (substr(opt_cand, 1, length(arrow)) == arrow) {
      opt_cand = trim(substr(t, length(arrow) + 1))
    }
    if (opt_cand ~ /^[0-9]+\.[ \t]+/) {
      opt_lines++
      sub(/^[0-9]+\.[ \t]+/, "", opt_cand)
      if (is_confirm_opt_label(opt_cand)) known_opts++
    }
  }
  if (title_idx == 0) exit 36
  end_idx = (footer_idx > title_idx) ? footer_idx - 1 : NR
  has_hint = 0
  for (i = title_idx + 1; i <= end_idx; i++) {
    t = trim(lines[i])
    if (t == "") continue
    if (is_picker_hint(t)) {
      has_hint = 1
    } else if (i + 1 <= end_idx && trim(lines[i + 1]) != "" && is_picker_hint(t " " trim(lines[i + 1]))) {
      has_hint = 1
    }
    break
  }
  if (!has_hint && footer_idx <= title_idx) exit 36
  if (opt_lines >= 2 && known_opts >= 1 && !has_hint) exit 36
  sel_count = 0
  sel_idx = 0
  sel_text = ""
  for (i = title_idx + 1; i <= end_idx; i++) {
    t = trim(lines[i])
    if (t == "") continue
    if (lead_spaces(lines[i]) == title_indent && substr(t, 1, length(arrow)) == arrow) {
      sel_count++
      sel_idx = i
      sel_text = trim(substr(t, length(arrow) + 1))
    }
  }
  if (sel_count != 1 || sel_idx <= title_idx) exit 36
  sel_os = onespace(sel_text)
  if (sel_os == "") exit 36
  if (sel_os == "(current)") {
    has_after = 0
    for (j = sel_idx + 1; j <= end_idx; j++) {
      if (trim(lines[j]) != "") {
        has_after = 1
        break
      }
    }
    if (!has_after) exit 36
  }
  p_ok = 0
  if (sel_os == want_os) {
    p_ok = 1
  } else if (want_trunc && length(sel_os) >= length(want_os) && substr(sel_os, 1, length(want_os)) == want_os) {
    p_ok = 1
  }
  if (!p_ok) exit 36
}
`

// claudeRewindCommitAwk verifies the captured screen strictly below the last
// ▔ rule: confirm header present (including conversation-only and 2-line wraps),
// first quoted │ line still matches the exact verified screen line in
// ENVIRON["TARGET_FIRST"] (never regex; runs under LC_ALL=C so UTF-8 byte
// escapes work across gawk/mawk/BSD awk), and the sole ❯ line is strictly
// "❯ <digits>. <OPT_WANT>" where OPT_WANT must be either "Restore conversation"
// or "Restore code and conversation". When OPT_WANT is "Restore code and
// conversation", it also verifies that the description line matches Claude
// Code's exact file-count format against ENVIRON["EXPECT_FILES"] (exiting 37
// on mismatch). Exits 35 on option/quote/header mismatch without sending Enter.
const claudeRewindCommitAwk = claudeRewindAwkCommon + `
function is_ago_only(s) {
  return (s ~ /^\((just now|[0-9]+[smhd][ \t]+ago|[^()]*[ \t]+ago)\)$/)
}
function strip_ago_tail(s,    r) {
  r = s
  sub(/[ \t]+\((just now|[0-9]+[smhd][ \t]+ago)\)$/, "", r)
  return r
}
function match_code_line(line, exp_list, exp_cnt,    tail, suffix, i) {
  if (exp_cnt < 1) return 0
  if (line !~ /^The code will be restored( [+-][0-9]+(,[0-9]+)*)* in /) return 0
  tail = line
  sub(/^The code will be restored( [+-][0-9]+(,[0-9]+)*)* /, "", tail)
  if (exp_cnt == 1) {
    return (tail == "in " exp_list[1] ".")
  }
  if (exp_cnt == 2) {
    return (tail == "in " exp_list[1] " and " exp_list[2] "." ||
            tail == "in " exp_list[2] " and " exp_list[1] ".")
  }
  suffix = " and " (exp_cnt - 1) " other files."
  for (i = 1; i <= exp_cnt; i++) {
    if (tail == "in " exp_list[i] suffix) return 1
  }
  return 0
}
END {
  opt_want = ENVIRON["OPT_WANT"]
  if (opt_want != "Restore conversation" && opt_want != "Restore code and conversation") exit 35
  want_code = (opt_want == "Restore code and conversation")
  want_os = onespace(want)
  if (want_os == "" || last_bar == 0) exit 35
  if (has_normal_box(last_bar + 1, NR)) exit 35
  hdr = 0
  for (i = last_bar + 1; i <= NR; i++) {
    t = trim(lines[i])
    if (t == "") continue
    if (substr(t, 1, length(pipe)) == pipe) break
    if (is_confirm_header(t)) {
      hdr = i
      break
    }
    if (i + 1 <= NR) {
      nt = trim(lines[i + 1])
      if (nt != "" && substr(nt, 1, length(pipe)) != pipe && is_confirm_header(t " " nt)) {
        hdr = i + 1
        break
      }
    }
  }
  if (hdr == 0) exit 35
  footer_idx = 0
  for (i = hdr + 1; i <= NR; i++) {
    if (is_confirm_footer(lines[i])) footer_idx = i
  }
  end_idx = (footer_idx > hdr) ? footer_idx - 1 : NR
  in_opts = 0
  sel_count = 0
  sel_ok = 0
  qn = 0
  code_blocks = 0
  code_line = ""
  in_code = 0
  for (i = last_bar + 1; i <= NR; i++) {
    t = trim(lines[i])
    if (substr(t, 1, length(arrow)) == arrow) {
      sel_count++
      if (i > hdr && i <= end_idx) {
        in_opts = 1
        if (in_code == 1) in_code = 2
        rest = substr(t, length(arrow) + 1)
        sub(/^[ \t]+/, "", rest)
        if (rest ~ /^[0-9]+\.[ \t]+/) {
          sub(/^[0-9]+\.[ \t]+/, "", rest)
          if (rest == opt_want) sel_ok = 1
        }
      }
      continue
    }
    if (i <= hdr || i > end_idx) continue
    if (t == "") {
      if (in_code == 1) in_code = 2
      continue
    }
    if (t ~ /^[0-9]+\.[ \t]+/) {
      in_opts = 1
      if (in_code == 1) in_code = 2
      continue
    }
    if (!in_opts && substr(t, 1, length(pipe)) == pipe) {
      if (in_code == 1) in_code = 2
      body = onespace(substr(t, length(pipe) + 1))
      if (body != "") {
        qn++
        q[qn] = body
      }
      continue
    }
    if (!in_opts) {
      if (is_checking_code(t)) exit 35
      os = onespace(lines[i])
      if (os == "The code will be restored" || substr(os, 1, 26) == "The code will be restored ") {
        code_blocks++
        code_line = os
        in_code = 1
      } else if (in_code == 1) {
        if (substr(os, 1, 17) == "The conversation " || substr(os, 1, 9) == "The code " || substr(os, 1, 3) == "⚠") {
          in_code = 2
        } else {
          code_line = code_line " " os
        }
      }
    }
  }
  if (sel_count != 1 || !sel_ok || qn == 0) exit 35
  if (qn > 1 && is_ago_only(q[qn])) {
    qn--
  } else if (qn > 0) {
    tr = strip_ago_tail(q[qn])
    if (tr != "") q[qn] = tr
  }
  if (qn == 0) exit 35
  q1_os = onespace(q[1])
  q_ok = 0
  if (q1_os == want_os) {
    q_ok = 1
  } else if (want_trunc && length(q1_os) >= length(want_os) && substr(q1_os, 1, length(want_os)) == want_os) {
    q_ok = 1
  }
  if (!q_ok) exit 35
  if (want_code) {
    if (code_blocks != 1) exit 37
    n_exp = split(ENVIRON["EXPECT_FILES"], exp_arr, "\n")
    exp_cnt = 0
    for (i = 1; i <= n_exp; i++) {
      f = trim(exp_arr[i])
      if (f != "") {
        exp_cnt++
        exp_list[exp_cnt] = f
      }
    }
    if (!match_code_line(code_line, exp_list, exp_cnt)) exit 37
  }
}
`

// claudeRewindTargetPrefix normalizes the verified screen line (stripping
// zero-width chars and collapsing Unicode whitespace to single ASCII spaces)
// and caps it to claudeRewindTargetMaxRunes so double-quoted remote commands
// stay well below ARG_MAX / MAX_ARG_STRLEN.
func claudeRewindTargetPrefix(screenLine string) (string, bool) {
	want := rewindNormSpace(firstNonEmptyLine(screenLine))
	r := []rune(want)
	if len(r) <= claudeRewindTargetMaxRunes {
		return want, false
	}
	return strings.TrimSpace(string(r[:claudeRewindTargetMaxRunes])), true
}

func parseClaudeRewindCommitOut(out []byte) (bool, time.Time) {
	fields := strings.Fields(string(out))
	if len(fields) == 0 || fields[0] != "ok" {
		return false, time.Time{}
	}
	if len(fields) >= 2 {
		if sec, err := strconv.ParseInt(fields[1], 10, 64); err == nil && sec > 0 {
			return true, time.Unix(sec, 0).UTC()
		}
	}
	return true, time.Time{}
}

// claudeRewindGuardedEnterShWithTmux builds the atomic remote script that verifies
// identity, captures the live screen, validates it with awkProg (preserving
// awk's non-zero exit code without sending Enter), re-verifies identity, and sends Enter.
func claudeRewindGuardedEnterShWithTmux(mode, pane, socket, tmuxPanePID string, pid, start int64, sid, targetText, awkProg string, mismatchExit int, withTimestamp bool, extraEnv [][2]string, tmuxID tmuxTargetID) (string, error) {
	wantFirst, wantTrunc := claudeRewindTargetPrefix(targetText)
	if wantFirst == "" {
		return "", errors.New("empty target first line")
	}
	truncFlag := "0"
	if wantTrunc {
		truncFlag = "1"
	}
	exitCode := strconv.Itoa(mismatchExit)
	q := sshx.QuoteShell
	var b strings.Builder
	b.WriteString(claudeRewindCheckVarsShWithTmux(mode, pane, socket, tmuxPanePID, pid, start, sid, tmuxID))
	b.WriteString("check_id() {\n")
	b.WriteString(claudeRewindCheckBodySh(mode))
	b.WriteString("}\n")
	b.WriteString("check_id\n")
	if mode == "tmux" {
		b.WriteString(`scr=$(tcmd -u capture-pane -p -t "$pane" 2>/dev/null 9>&-) || exit ` + exitCode + "\n")
	} else {
		b.WriteString(`scr=$(HERDR_SOCKET_PATH="$sock" herdr pane read "$pane" --source visible 2>/dev/null 9>&-) || exit ` + exitCode + "\n")
	}
	var envBuf strings.Builder
	envBuf.WriteString("LC_ALL=C TARGET_FIRST=" + q(wantFirst) + " TARGET_TRUNC=" + truncFlag)
	for _, kv := range extraEnv {
		envBuf.WriteString(" " + kv[0] + "=" + q(kv[1]))
	}
	b.WriteString("printf '%s\\n' \"$scr\" | " + envBuf.String() + " awk " + q(awkProg) + "\n")
	b.WriteString("rc=$?\n[ \"$rc\" -eq 0 ] || exit \"$rc\"\n")
	b.WriteString("check_id\n")
	if withTimestamp {
		b.WriteString("ts=$(date -u +%s 2>/dev/null || true)\n")
	}
	if mode == "tmux" {
		b.WriteString(`tcmd send-keys -t "$pane" 'Enter' 9>&- || exit 6` + "\n")
	} else {
		b.WriteString(`HERDR_SOCKET_PATH="$sock" herdr pane send-keys "$pane" 'enter' >/dev/null 2>&1 9>&- || exit 6` + "\n")
	}
	if withTimestamp {
		b.WriteString("printf 'ok %s\\n' \"$ts\"\n")
	} else {
		b.WriteString("echo ok\n")
	}
	return b.String(), nil
}

// claudeRewindPickerEnterSh atomically verifies identity, captures the live
// screen, confirms the Rewind picker is open with target's first line selected
// (not a confirm screen), and only then sends Enter. Exits 36 on mismatch
// without sending Enter.
func claudeRewindPickerEnterSh(mode, pane, socket, tmuxPanePID string, pid, start int64, sid, targetText string) (string, error) {
	return claudeRewindPickerEnterShWithTmux(mode, pane, socket, tmuxPanePID, pid, start, sid, targetText, tmuxTargetID{})
}

func claudeRewindPickerEnterShWithTmux(mode, pane, socket, tmuxPanePID string, pid, start int64, sid, targetText string, tmuxID tmuxTargetID) (string, error) {
	return claudeRewindGuardedEnterShWithTmux(mode, pane, socket, tmuxPanePID, pid, start, sid, targetText, claudeRewindPickerAwk, 36, false, nil, tmuxID)
}

// claudeRewindCommitOptSh builds the atomic remote commit script for either
// conversation-only rewind (restoreCode=false) or code+conversation rewind
// (restoreCode=true, verifying the exact expected filename set on the confirm
// screen and exiting 37 on code mismatch without sending Enter).
func claudeRewindCommitOptSh(mode, pane, socket, tmuxPanePID string, pid, start int64, sid, targetText string, restoreCode bool, expectedFiles []string) (string, error) {
	return claudeRewindCommitOptShWithTmux(mode, pane, socket, tmuxPanePID, pid, start, sid, targetText, restoreCode, expectedFiles, tmuxTargetID{})
}

func claudeRewindCommitOptShWithTmux(mode, pane, socket, tmuxPanePID string, pid, start int64, sid, targetText string, restoreCode bool, expectedFiles []string, tmuxID tmuxTargetID) (string, error) {
	optWant := rewindConfirmOpt
	var expectEnv string
	if restoreCode {
		optWant = rewindConfirmCodeOpt
		norm, _, err := normalizeRewindFiles(expectedFiles)
		if err != nil {
			return "", err
		}
		expectEnv = strings.Join(norm, "\n")
	}
	extraEnv := [][2]string{
		{"OPT_WANT", optWant},
		{"EXPECT_FILES", expectEnv},
	}
	return claudeRewindGuardedEnterShWithTmux(mode, pane, socket, tmuxPanePID, pid, start, sid, targetText, claudeRewindCommitAwk, 35, true, extraEnv, tmuxID)
}

func rewindFileBase(p string) string {
	s := strings.TrimSpace(p)
	s = strings.TrimRight(s, "/\\")
	if s == "" {
		return ""
	}
	if i := strings.LastIndexAny(s, "/\\"); i >= 0 {
		s = s[i+1:]
	}
	return strings.TrimSpace(s)
}

// normalizeRewindFiles validates the client-supplied file paths for code
// restore, deduplicating by distinct path while preserving basename
// multiplicity when two distinct paths share a filename (e.g. src/b.txt and
// test/b.txt count as 2 files). Returns (sorted basenames per distinct path
// for screen matching, cleaned distinct paths for audit logging).
func normalizeRewindFiles(files []string) (bases []string, cleaned []string, err error) {
	if len(files) == 0 {
		return nil, nil, errors.New("files list is required when restore_code is true")
	}
	if len(files) > rewindMaxFiles {
		return nil, nil, errors.New("too many files")
	}
	seenPath := make(map[string]bool, len(files))
	totalBytes := 0
	for _, raw := range files {
		if strings.ContainsAny(raw, "\r\n\x00") {
			return nil, nil, errors.New("invalid file name")
		}
		trimmed := strings.TrimRight(strings.TrimSpace(raw), "/\\")
		if trimmed == "" || len(trimmed) > rewindMaxFileBytes {
			return nil, nil, errors.New("invalid file name")
		}
		base := rewindFileBase(trimmed)
		if base == "" {
			return nil, nil, errors.New("invalid file name")
		}
		if seenPath[trimmed] {
			continue
		}
		seenPath[trimmed] = true
		cleaned = append(cleaned, trimmed)
		totalBytes += len(base) + 1
		if totalBytes > rewindMaxFilesTotalBytes {
			return nil, nil, errors.New("files list too large")
		}
		bases = append(bases, base)
	}
	if len(bases) == 0 {
		return nil, nil, errors.New("files list is required when restore_code is true")
	}
	slices.Sort(bases)
	return bases, cleaned, nil
}

func claudeRewindTmuxPaneShWithIdentity(pane string, id tmuxTargetID) string {
	id = sanitizeTmuxTarget(id)
	q := sshx.QuoteShell
	var b strings.Builder
	b.WriteString(`PATH="$HOME/.local/bin:$HOME/bin:$HOME/.cargo/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"` + "\n")
	b.WriteString("unset TMUX TMUX_PANE\n")
	b.WriteString("pane=" + q(pane) + " sidwant=" + q(id.SessionID) + " pidwant=" + q(id.ServerPID) + " tsock=" + q(id.SocketPath) + "\n")
	b.WriteString("tcmd() {\n")
	b.WriteString(`  case "$tsock" in '') tmux "$@" ;; /*) tmux -S "$tsock" "$@" ;; *) tmux -L "$tsock" "$@" ;; esac` + "\n")
	b.WriteString("}\n")
	b.WriteString(`[ -n "$sidwant" ] || exit 38` + "\n")
	b.WriteString(`tmeta=$(tcmd -u display-message -p -t "$pane" '#{pid} #{session_id} #{pane_id} #{pane_pid} #{pane_dead} #{pane_tty}' 2>/dev/null 9>&-) || exit 38` + "\n")
	b.WriteString("IFS=' ' read -r tsrv tsid tpid_id tpp_live tdead tty <<EOF\n$tmeta\nEOF\n")
	b.WriteString(`[ -n "$tsrv" ] && [ "$tsid" = "$sidwant" ] && [ "$tpid_id" = "$pane" ] || exit 38` + "\n")
	b.WriteString(`[ -z "$pidwant" ] || [ "$tsrv" = "$pidwant" ] || exit 38` + "\n")
	b.WriteString(`[ "$tdead" = "0" ] || exit 34` + "\n")
	b.WriteString(`printf '%s %s %s %s\n' "$tsrv" "$tpp_live" "$tdead" "$tty"` + "\n")
	return b.String()
}

func claudeRewindRowCommand(log, uuid string) string {
	q := sshx.QuoteShell
	return "grep -m " + strconv.Itoa(imageRowsTried) + " -i -F -e " + q(`"uuid":"`+uuid+`"`) + " -e " + q(`"uuid": "`+uuid+`"`) + " -- " + q(log)
}

func claudeRewindMessageFromRows(out []byte, uuid string) (convo.ClaudeRewindMessage, *rewindError) {
	for _, line := range bytes.Split(out, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		if msg, ok := convo.ClaudeRewindMessageOf(line, uuid); ok && len(msg.DisplayTexts) > 0 {
			if len(msg.RefillText) > maxSendText {
				return convo.ClaudeRewindMessage{}, rwErr(http.StatusConflict, "message_too_long", "message exceeds the 100 KiB composer limit and cannot be restored completely")
			}
			return msg, nil
		}
	}
	return convo.ClaudeRewindMessage{}, rwErr(http.StatusConflict, "message_text_unavailable", "could not read the full original text of this message from the session log")
}

func claudeRewindTextFromRows(out []byte, uuid string) (string, *rewindError) {
	msg, err := claudeRewindMessageFromRows(out, uuid)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(msg.RefillText) == "" {
		return "", rwErr(http.StatusConflict, "message_text_unavailable", "could not read the full original text of this message from the session log")
	}
	return msg.RefillText, nil
}

func (s *Server) claudeRewindMessage(ctx context.Context, sess *term.Session, inflight *inFlightCounter, logPath, uuid string) (convo.ClaudeRewindMessage, *rewindError) {
	if logPath == "" {
		return convo.ClaudeRewindMessage{}, rwErr(http.StatusConflict, "message_text_unavailable", "could not read the full original text of this message from the session log")
	}
	out, err := claudeRewindExec(ctx, sess, inflight, claudeRewindRowCommand(logPath, uuid), imageLineMax, 2*time.Second)
	if err != nil {
		if errors.Is(err, sshx.ErrOutputTooLarge) {
			return convo.ClaudeRewindMessage{}, rwErr(http.StatusConflict, "message_too_long", "message exceeds the 100 KiB composer limit and cannot be restored completely")
		}
		var ee *sshx.ExitError
		if errors.As(err, &ee) && ee.Status == 1 {
			return convo.ClaudeRewindMessage{}, rwErr(http.StatusConflict, "message_text_unavailable", "could not read the full original text of this message from the session log")
		}
		return convo.ClaudeRewindMessage{}, asRewindErr(err)
	}
	return claudeRewindMessageFromRows(out, uuid)
}

func isValidRewindImagePath(p string) bool {
	return strings.HasPrefix(p, "/") && len(p) <= 4096 && !strings.ContainsAny(p, "\r\n\x00")
}

func claudeRewindCheckImagesSh(paths []string) string {
	var b strings.Builder
	b.WriteString("for p in")
	for _, p := range paths {
		b.WriteByte(' ')
		b.WriteString(sshx.QuoteShell(p))
	}
	b.WriteString("; do if [ -f \"$p\" ] && [ -r \"$p\" ]; then printf '1\\n'; else printf '0\\n'; fi; done\n")
	return b.String()
}

func parseRewindCheckImagesOut(out []byte, paths []string) []string {
	lines := strings.Split(strings.TrimRight(string(out), "\r\n"), "\n")
	if len(lines) != len(paths) {
		return nil
	}
	var existing []string
	for i, line := range lines {
		if strings.TrimSpace(line) == "1" {
			existing = append(existing, paths[i])
		}
	}
	return existing
}

func resolveRewindImages(ctx context.Context, sess *term.Session, inflight *inFlightCounter, rawPaths []string, totalCount int) (existing []string, missing int) {
	if totalCount <= 0 {
		return nil, 0
	}
	var valid []string
	for _, p := range rawPaths {
		if isValidRewindImagePath(p) {
			valid = append(valid, p)
		}
	}
	if len(valid) == 0 {
		return nil, totalCount
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	out, err := claudeRewindExec(cctx, sess, inflight, "sh -c "+sshx.QuoteShell(claudeRewindCheckImagesSh(valid)), 4096, 1*time.Second)
	if err != nil {
		return nil, totalCount
	}
	existing = parseRewindCheckImagesOut(out, valid)
	missing = totalCount - len(existing)
	if missing < 0 {
		missing = 0
	}
	return existing, missing
}

func mapRewindExitErr(err error) error {
	var exitErr *sshx.ExitError
	if errors.As(err, &exitErr) {
		switch exitErr.Status {
		case 31:
			return rwErr(http.StatusConflict, "process_changed", "the Claude Code process in this pane changed")
		case 32:
			return rwErr(http.StatusConflict, "not_in_front", "Claude Code is not in front in its pane")
		case 33:
			return rwErr(http.StatusConflict, "session_changed", "the Claude Code session in this pane changed")
		case 34:
			return rwErr(http.StatusConflict, "terminal_changed", "the terminal in this pane changed")
		case 35:
			return rwErr(http.StatusConflict, "confirm_mismatch", "confirmation screen did not match expected option and target")
		case 36:
			return rwErr(http.StatusConflict, "target_mismatch", "selected message in rewind list does not match target")
		case 37:
			return rwErr(http.StatusConflict, "code_mismatch", "files to restore do not match the expected list")
		case 38:
			return rwErr(http.StatusConflict, "pane_moved", "that pane no longer belongs to this tmux session")
		}
	}
	return err
}

// inFlightCounter tracks in-flight remote commands with cancellable Wait(ctx).
// Unlike sync.WaitGroup, a Wait that times out can safely be followed by new
// Add/Done calls on the same counter without panicking.
type inFlightCounter struct {
	mu   sync.Mutex
	n    int
	zero chan struct{}
}

func (c *inFlightCounter) Add() {
	c.mu.Lock()
	if c.n == 0 {
		c.zero = make(chan struct{})
	}
	c.n++
	c.mu.Unlock()
}

func (c *inFlightCounter) Done() {
	c.mu.Lock()
	c.n--
	if c.n < 0 {
		c.mu.Unlock()
		panic("inFlightCounter: negative counter")
	}
	if c.n == 0 && c.zero != nil {
		close(c.zero)
		c.zero = nil
	}
	c.mu.Unlock()
}

func (c *inFlightCounter) Wait(ctx context.Context) error {
	if c == nil {
		return nil
	}
	for {
		c.mu.Lock()
		if c.n == 0 {
			c.mu.Unlock()
			return nil
		}
		ch := c.zero
		c.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func claudeRewindExecResult(ctx context.Context, sess *term.Session, inflight *inFlightCounter, cmd string, limit int, await time.Duration) (sshx.ExecResult, error) {
	inflight.Add()
	res, err := sshx.Exec(ctx, sess.Client(), cmd, limit, sshx.ExecOptions{Interactive: true, AwaitSlot: await, Release: inflight.Done})
	return res, err
}

func claudeRewindExec(ctx context.Context, sess *term.Session, inflight *inFlightCounter, cmd string, limit int, await time.Duration) ([]byte, error) {
	res, err := claudeRewindExecResult(ctx, sess, inflight, cmd, limit, await)
	return res.Out, err
}

// evalCommitExec interprets the outcome of running claudeRewindCommitSh.
// Known pre-Enter exits (identity mismatch 31-34, confirm mismatch 35, or shell
// unable to launch 126-127) and pre-dispatch exec failures report started=false
// so the caller treats them as Phase-1 failures rather than rewind_uncertain.
func evalCommitExec(res sshx.ExecResult, err error) (claudeRewindCommit, error) {
	if err != nil {
		var exitErr *sshx.ExitError
		if res.Ended && errors.As(err, &exitErr) {
			switch exitErr.Status {
			case 31, 32, 33, 34, 35, 37, 38, 126, 127:
				return claudeRewindCommit{started: false}, mapRewindExitErr(err)
			}
		}
		return claudeRewindCommit{started: res.Started}, mapRewindExitErr(err)
	}
	ok, remoteAt := parseClaudeRewindCommitOut(res.Out)
	if !ok {
		return claudeRewindCommit{started: true}, errors.New("key delivery unconfirmed")
	}
	return claudeRewindCommit{started: true, remoteAt: remoteAt}, nil
}

type herdrClaudeRewindPane struct {
	srv                      *Server
	sess                     *term.Session
	inflight                 *inFlightCounter
	socket, pane, terminalID string
	pid, start               int64
	sid                      string
	// initialHerdrSID is the herdr-reported session ID already observed at the
	// start of rewind when /proc + sessions/<pid>.json proved (pid, start, sid)
	// is the live foreground Claude process (allows lagging herdr agent_session
	// across /branch or /clear while still rejecting a genuine mid-rewind change).
	initialHerdrSID string
}

func (p *herdrClaudeRewindPane) checkHerdrSnapshot(ctx context.Context) error {
	c, err := herdr.DialWait(ctx, p.sess.Client(), p.socket, 5*time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	snap, err := c.Snapshot(ctx)
	if err != nil {
		return err
	}
	info, ok := herdrPaneSnapshot(snap, p.pane)
	if !ok || (p.terminalID != "" && info.TerminalID != p.terminalID) {
		return rwErr(http.StatusConflict, "terminal_changed", "the terminal in this pane changed")
	}
	if p.srv != nil && p.sess != nil {
		loc := p.srv.paneClaudeSession(p.sess, info)
		if loc.TermMismatch {
			return rwErr(http.StatusConflict, "terminal_changed", "the terminal in this pane changed")
		}
		if loc.HasLocated && loc.PID > 0 && loc.Start > 0 && (loc.PID != p.pid || loc.Start != p.start) {
			return rwErr(http.StatusConflict, "process_changed", "the Claude Code process in this pane changed")
		}
		if hsid := herdrValidatedUUID(info); hsid != "" && !strings.EqualFold(hsid, p.sid) {
			sameProcAlias := loc.HasLocated && loc.PID == p.pid && loc.Start == p.start && loc.has(hsid)
			sameInitialLag := p.initialHerdrSID != "" && strings.EqualFold(hsid, p.initialHerdrSID)
			if !sameProcAlias && !sameInitialLag {
				return rwErr(http.StatusConflict, "session_changed", "herdr reports a different session in this pane")
			}
		}
		return nil
	}
	if hsid := herdrValidatedUUID(info); hsid != "" && !strings.EqualFold(hsid, p.sid) {
		if p.initialHerdrSID == "" || !strings.EqualFold(hsid, p.initialHerdrSID) {
			return rwErr(http.StatusConflict, "session_changed", "herdr reports a different session in this pane")
		}
	}
	return nil
}

func (p *herdrClaudeRewindPane) verify(ctx context.Context) error {
	if err := p.checkHerdrSnapshot(ctx); err != nil {
		return err
	}
	_, err := claudeRewindExec(ctx, p.sess, p.inflight, "sh -c "+sshx.QuoteShell(claudeRewindCheckSh("herdr", p.pane, p.socket, "", p.pid, p.start, p.sid)), 128, 2*time.Second)
	return mapRewindExitErr(err)
}

func (p *herdrClaudeRewindPane) press(ctx context.Context, keys ...string) error {
	if err := p.checkHerdrSnapshot(ctx); err != nil {
		return err
	}
	sh, err := claudeRewindPressSh("herdr", p.pane, p.socket, "", p.pid, p.start, p.sid, keys)
	if err != nil {
		return err
	}
	// Screen-timing sensitive keystroke: intentionally AwaitSlot: 0 so a busy
	// connection refuses immediately instead of sending rewind keys to a stale screen.
	out, err := claudeRewindExec(ctx, p.sess, p.inflight, "sh -c "+sshx.QuoteShell(sh), 128, 0)
	if err != nil {
		return mapRewindExitErr(err)
	}
	if strings.TrimSpace(string(out)) != "ok" {
		return errors.New("key delivery unconfirmed")
	}
	return nil
}

func (p *herdrClaudeRewindPane) pickerEnter(ctx context.Context, targetText string) error {
	if err := p.checkHerdrSnapshot(ctx); err != nil {
		return err
	}
	sh, err := claudeRewindPickerEnterSh("herdr", p.pane, p.socket, "", p.pid, p.start, p.sid, targetText)
	if err != nil {
		return err
	}
	// Screen-timing sensitive keystroke: intentionally AwaitSlot: 0 (refuse rather than wait behind stale picker state).
	out, err := claudeRewindExec(ctx, p.sess, p.inflight, "sh -c "+sshx.QuoteShell(sh), 128, 0)
	if err != nil {
		return mapRewindExitErr(err)
	}
	if strings.TrimSpace(string(out)) != "ok" {
		return errors.New("key delivery unconfirmed")
	}
	return nil
}

func (p *herdrClaudeRewindPane) commitEnter(ctx context.Context, targetText string, restoreCode bool, expectedFiles []string) (claudeRewindCommit, error) {
	if err := p.checkHerdrSnapshot(ctx); err != nil {
		return claudeRewindCommit{started: false}, err
	}
	sh, err := claudeRewindCommitOptSh("herdr", p.pane, p.socket, "", p.pid, p.start, p.sid, targetText, restoreCode, expectedFiles)
	if err != nil {
		return claudeRewindCommit{started: false}, err
	}
	// Screen-timing sensitive commit Enter: intentionally AwaitSlot: 0 so we refuse immediately instead of waiting while the confirmation screen could shift.
	res, err := claudeRewindExecResult(ctx, p.sess, p.inflight, "sh -c "+sshx.QuoteShell(sh), 128, 0)
	return evalCommitExec(res, err)
}

func (p *herdrClaudeRewindPane) waitInFlight(ctx context.Context) error {
	return p.inflight.Wait(ctx)
}

func (p *herdrClaudeRewindPane) screen(ctx context.Context) (string, error) {
	c, err := herdr.DialWait(ctx, p.sess.Client(), p.socket, 5*time.Second)
	if err != nil {
		return "", err
	}
	defer c.Close()
	return c.ReadPaneSource(ctx, p.pane, "visible", 0)
}

func (p *herdrClaudeRewindPane) colorScreen(ctx context.Context) (string, error) {
	c, err := herdr.DialWait(ctx, p.sess.Client(), p.socket, 5*time.Second)
	if err != nil {
		return "", err
	}
	defer c.Close()
	return c.ReadPaneANSI(ctx, p.pane, "visible", 0)
}

type tmuxClaudeRewindPane struct {
	sess          *term.Session
	inflight      *inFlightCounter
	pane, panePID string
	tmuxID        tmuxTargetID
	pid, start    int64
	sid           string
}

func (p *tmuxClaudeRewindPane) verify(ctx context.Context) error {
	_, err := claudeRewindExec(ctx, p.sess, p.inflight, "sh -c "+sshx.QuoteShell(claudeRewindCheckShWithTmux("tmux", p.pane, "", p.panePID, p.pid, p.start, p.sid, p.tmuxID)), 128, 2*time.Second)
	return mapRewindExitErr(err)
}

func (p *tmuxClaudeRewindPane) press(ctx context.Context, keys ...string) error {
	sh, err := claudeRewindPressShWithTmux("tmux", p.pane, "", p.panePID, p.pid, p.start, p.sid, keys, p.tmuxID)
	if err != nil {
		return err
	}
	// Screen-timing sensitive keystroke: intentionally AwaitSlot: 0 so a busy
	// connection refuses immediately instead of sending rewind keys to a stale screen.
	out, err := claudeRewindExec(ctx, p.sess, p.inflight, "sh -c "+sshx.QuoteShell(sh), 128, 0)
	if err != nil {
		return mapRewindExitErr(err)
	}
	if strings.TrimSpace(string(out)) != "ok" {
		return errors.New("key delivery unconfirmed")
	}
	return nil
}

func (p *tmuxClaudeRewindPane) pickerEnter(ctx context.Context, targetText string) error {
	sh, err := claudeRewindPickerEnterShWithTmux("tmux", p.pane, "", p.panePID, p.pid, p.start, p.sid, targetText, p.tmuxID)
	if err != nil {
		return err
	}
	// Screen-timing sensitive keystroke: intentionally AwaitSlot: 0 (refuse rather than wait behind stale picker state).
	out, err := claudeRewindExec(ctx, p.sess, p.inflight, "sh -c "+sshx.QuoteShell(sh), 128, 0)
	if err != nil {
		return mapRewindExitErr(err)
	}
	if strings.TrimSpace(string(out)) != "ok" {
		return errors.New("key delivery unconfirmed")
	}
	return nil
}

func (p *tmuxClaudeRewindPane) commitEnter(ctx context.Context, targetText string, restoreCode bool, expectedFiles []string) (claudeRewindCommit, error) {
	sh, err := claudeRewindCommitOptShWithTmux("tmux", p.pane, "", p.panePID, p.pid, p.start, p.sid, targetText, restoreCode, expectedFiles, p.tmuxID)
	if err != nil {
		return claudeRewindCommit{started: false}, err
	}
	// Screen-timing sensitive commit Enter: intentionally AwaitSlot: 0 so we refuse immediately instead of waiting while the confirmation screen could shift.
	res, err := claudeRewindExecResult(ctx, p.sess, p.inflight, "sh -c "+sshx.QuoteShell(sh), 128, 0)
	return evalCommitExec(res, err)
}

func (p *tmuxClaudeRewindPane) waitInFlight(ctx context.Context) error {
	return p.inflight.Wait(ctx)
}

func (p *tmuxClaudeRewindPane) captureScript(color bool) string {
	var b strings.Builder
	b.WriteString(claudeRewindCheckVarsShWithTmux("tmux", p.pane, "", p.panePID, p.pid, p.start, p.sid, p.tmuxID))
	b.WriteString("check_id() {\n")
	b.WriteString(claudeRewindCheckBodySh("tmux"))
	b.WriteString("}\n")
	b.WriteString("check_id\n")
	b.WriteString("f=\n")
	b.WriteString(`trap 'rm -f "$f"' EXIT INT TERM HUP` + "\n")
	b.WriteString(`f=$(mktemp "${TMPDIR:-/tmp}/.corral-rw.XXXXXX" 2>/dev/null) || exit 1` + "\n")
	if color {
		b.WriteString(`tcmd -u capture-pane -p -e -t "$pane" >"$f" 2>/dev/null 9>&- || exit 1` + "\n")
	} else {
		b.WriteString(`tcmd -u capture-pane -p -t "$pane" >"$f" 2>/dev/null 9>&- || exit 1` + "\n")
	}
	b.WriteString("check_id\n")
	b.WriteString(`cat "$f"` + "\n")
	return b.String()
}

func (p *tmuxClaudeRewindPane) screen(ctx context.Context) (string, error) {
	out, err := claudeRewindExec(ctx, p.sess, p.inflight, "sh -c "+sshx.QuoteShell(p.captureScript(false)), 256<<10, 2*time.Second)
	return string(out), mapRewindExitErr(err)
}

func (p *tmuxClaudeRewindPane) colorScreen(ctx context.Context) (string, error) {
	out, err := claudeRewindExec(ctx, p.sess, p.inflight, "sh -c "+sshx.QuoteShell(p.captureScript(true)), 512<<10, 2*time.Second)
	return string(out), mapRewindExitErr(err)
}

// releaseClaudeRewind waits for all in-flight remote commands to complete,
// runs a final bounded panel cleanup if a Phase-1 failure/cancellation did not
// finish cleaning up in time, waits for any cleanup command to complete, and
// only then releases the pane lock.
func releaseClaudeRewind(running *inFlightCounter, pane claudeRewindPane, needsCleanup bool, unlock func()) {
	if running != nil {
		_ = running.Wait(context.Background())
	}
	if needsCleanup && pane != nil {
		cctx, cancel := context.WithTimeout(context.Background(), claudeRewindCleanupWait)
		closeRewindPanel(cctx, pane, true)
		cancel()
		if running != nil {
			_ = running.Wait(context.Background())
		}
	}
	if unlock != nil {
		unlock()
	}
}

func (s *Server) apiConversationRewind(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.runningSession(w, r)
	if !ok {
		return
	}
	var b struct {
		Pane        string   `json:"pane"`
		PID         int64    `json:"pid"`
		Start       int64    `json:"start"`
		Session     string   `json:"session"`
		TerminalID  string   `json:"terminal_id"`
		MessageID   string   `json:"message_id"`
		RestoreCode bool     `json:"restore_code"`
		Files       []string `json:"files"`
	}
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid request body")
		return
	}
	if sess.CurrentPersistence() != "herdr" && sess.CurrentPersistence() != "tmux" {
		writeError(w, http.StatusConflict, "unsupported", "only in tmux and herdr sessions")
		return
	}
	if b.PID <= 0 || b.Start <= 0 || !convoUUID.MatchString(b.Session) || !convoUUID.MatchString(b.MessageID) ||
		(sess.CurrentPersistence() == "herdr" && !herdrPane.MatchString(b.Pane)) ||
		(sess.CurrentPersistence() == "tmux" && !tmuxPane.MatchString(b.Pane)) {
		writeError(w, http.StatusBadRequest, "bad_request", "valid pane, process, session and message_id are required")
		return
	}
	var auditFiles []string
	if b.RestoreCode && len(b.Files) > 0 {
		var ferr error
		_, auditFiles, ferr = normalizeRewindFiles(b.Files)
		if ferr != nil {
			writeError(w, http.StatusBadRequest, "bad_request", ferr.Error())
			return
		}
	}
	outcome, reason := "refused", ""
	defer func() {
		if reason == "pane_moved" || reason == "pane_not_in_session" {
			s.revokeTmuxPaneState(sess, b.Pane)
			s.nudgeTmuxWatch(sess)
		} else if reason == "terminal_changed" || reason == "process_changed" || reason == "session_changed" {
			s.convoRelocNow(sess, b.Pane)
		}
		actx, acancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
		defer acancel()
		detail := map[string]any{"session": sess.ID, "pane": b.Pane, "pid": b.PID, "start": b.Start, "claude_session": b.Session, "message_id": b.MessageID, "restore_code": b.RestoreCode, "outcome": outcome}
		if b.RestoreCode && len(auditFiles) > 0 {
			detail["files"] = auditFiles
		}
		if reason != "" {
			detail["reason"] = reason
		}
		s.audit(r.WithContext(actx), "convo.rewind", sess.HostName, detail)
	}()

	expiry, err := s.auth.LoginExpiry(r.Context(), loginHash(r))
	if err != nil {
		reason = "signed_out"
		writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
		return
	}
	if b.RestoreCode && len(b.Files) == 0 {
		reason = "no_code_changes"
		writeError(w, http.StatusConflict, "no_code_changes", "no restorable code changes after this message")
		return
	}
	ctx, cancel := context.WithDeadline(r.Context(), expiry)
	defer cancel()
	ctx, cancelStep := context.WithTimeout(ctx, 45*time.Second)
	defer cancelStep()
	untrack := s.trackPending(currentUser(r).ID, &liveSocket{loginHash: loginHash(r), hostID: sess.HostID, cancel: cancel})
	defer untrack()

	paneKey := s.convoReplyKey(sess, b.Pane)
	lock, err := s.replies.lock(ctx, paneKey)
	if err != nil {
		reason = "busy"
		writeError(w, http.StatusTooManyRequests, "busy", "another operation on this pane is still under way")
		return
	}
	turn, ok := convoSending.take(ctx, convoTurnKey(sess.ID, b.Pane))
	if !ok {
		s.replies.unlock(lock)
		reason = "busy"
		writeError(w, http.StatusTooManyRequests, "busy", "another operation on this pane is still under way")
		return
	}
	var running inFlightCounter
	var pane claudeRewindPane
	cleanupNeeded := false
	defer func() {
		go releaseClaudeRewind(&running, pane, cleanupNeeded, func() {
			turn()
			s.replies.unlock(lock)
		})
	}()
	fail := func(re *rewindError) {
		reason = re.code
		writeError(w, re.status, re.code, re.msg)
	}

	// Verify physical pane (herdr live snapshot or tmux server+session+pane identity).
	socket := s.herdrSocks.get(sess.ID)
	var liveTermID, liveHerdrSID, liveHerdrStatus, tmuxPanePID string
	var liveInfo herdr.Pane
	var tmuxID tmuxTargetID
	var livePI *herdr.PaneProcessInfoResult
	if sess.CurrentPersistence() == "herdr" {
		if socket == "" {
			fail(rwErr(http.StatusConflict, "terminal_changed", "herdr socket is not available"))
			return
		}
		hc, derr := herdr.DialWait(ctx, sess.Client(), socket, 5*time.Second)
		if derr != nil {
			fail(asRewindErr(derr))
			return
		}
		snap, serr := hc.Snapshot(ctx)
		if serr == nil {
			pctx, pcancel := context.WithTimeout(ctx, 2*time.Second)
			livePI, _ = hc.PaneProcessInfo(pctx, b.Pane)
			pcancel()
		}
		hc.Close()
		if serr != nil {
			fail(asRewindErr(serr))
			return
		}
		info, found := herdrPaneSnapshot(snap, b.Pane)
		if !found || (b.TerminalID != "" && info.TerminalID != b.TerminalID) {
			fail(rwErr(http.StatusConflict, "terminal_changed", "the terminal in this pane changed"))
			return
		}
		liveInfo = info
		liveTermID, liveHerdrSID, liveHerdrStatus = info.TerminalID, herdrValidatedUUID(info), info.AgentStatus
	} else {
		tmuxID = s.ensureTmuxTarget(ctx, sess)
		if tmuxID.SessionID == "" {
			fail(rwErr(http.StatusForbidden, "pane_not_in_session", "that pane does not belong to this tmux session"))
			return
		}
		out, terr := claudeRewindExec(ctx, sess, &running, "sh -c "+sshx.QuoteShell(claudeRewindTmuxPaneShWithIdentity(b.Pane, tmuxID)), 512, 2*time.Second)
		if terr != nil {
			fail(asRewindErr(mapRewindExitErr(terr)))
			return
		}
		f := strings.Fields(string(out))
		if len(f) < 3 || !isDigits(f[0]) || !isDigits(f[1]) || f[2] != "0" {
			fail(rwErr(http.StatusConflict, "terminal_changed", "tmux pane no longer exists or is dead"))
			return
		}
		if tmuxID.ServerPID == "" {
			tmuxID.ServerPID = f[0]
		}
		tmuxPanePID = f[1]
	}

	// Locate real Claude Code process via /proc scan and verify identity & idle state.
	tmuxTarget := ""
	if sess.CurrentPersistence() == "tmux" {
		tmuxTarget = b.Pane
	}
	var front *convoProc
	var frontScanAt time.Time
	var frontBootID string
	if sess.CurrentPersistence() == "herdr" {
		if plan := planHerdrFastLocate(livePI, b.Pane, herdr.Pane{}, false); plan.mode == herdrFastPIDs {
			tFast := time.Now()
			var locOut []byte
			var lerr error
			if cout, ok := s.tryCorraldLocate(ctx, sess, proto.AgentLocateParams{Mode: "herdr", ShellPID: plan.shellPID, PIDs: plan.pids}); ok {
				locOut = cout
			} else {
				locOut, lerr = claudeRewindExec(ctx, sess, &running, convoLocatePidsCommand(plan.shellPID, plan.pids), convoLocateMax, 2*time.Second)
			}
			if lerr == nil {
				located := parseConvoLocate(string(locOut))
				if !located.noProc {
					s.recordLocatedProcs(sess, located, false, b.Pane, tFast)
				}
				if p, ok := fastLocateAccept(located, b.Pane, socket, s.herdrWantSID(sess, b.Pane)); ok && !located.noProc && p != nil && p.pid == b.PID && p.start == b.Start && p.sid == b.Session {
					front = p
					frontScanAt = tFast
					frontBootID = located.bootID
				}
			}
		}
	}
	if front == nil {
		tLoc := time.Now()
		var locOut []byte
		var lerr error
		tmuxName := sess.CurrentTmuxSession()
		locParams := proto.AgentLocateParams{
			Mode:          sess.CurrentPersistence(),
			TmuxName:      tmuxName,
			TmuxPane:      tmuxTarget,
			TmuxSessionID: tmuxID.SessionID,
			TmuxServerPID: tmuxID.ServerPID,
		}
		if cout, ok := s.tryCorraldLocate(ctx, sess, locParams); ok {
			locOut = cout
		} else {
			var cmd string
			if sess.CurrentPersistence() == "tmux" {
				cmd = convoLocateTmuxWithIdentity(tmuxName, tmuxID.SessionID, tmuxID.ServerPID, tmuxID.SocketPath, tmuxTarget)
			} else {
				cmd = convoLocateCommand(sess.CurrentPersistence(), tmuxName, tmuxTarget)
			}
			locOut, lerr = claudeRewindExec(ctx, sess, &running, cmd, convoLocateMax, 2*time.Second)
		}
		if lerr != nil {
			s.perfLocate("locate.full", tLoc, lerr, 0, sess.HostID)
			fail(asRewindErr(lerr))
			return
		}
		located := parseConvoLocate(string(locOut))
		if located.paneOther {
			fail(rwErr(http.StatusForbidden, "pane_not_in_session", "that pane does not belong to this tmux session"))
			return
		}
		if located.paneMissing {
			fail(rwErr(http.StatusConflict, "pane_moved", "that pane no longer belongs to this tmux session"))
			return
		}
		if !located.noProc {
			s.recordLocatedProcs(sess, located, true, "", tLoc)
		}
		s.perfLocate("locate.full", tLoc, nil, len(located.procs), sess.HostID)
		front = pickConvoProc(located.procs, sess.CurrentPersistence(), b.Pane, socket, located.tmuxPID, located.paneTTY, s.herdrWantSID(sess, b.Pane))
		frontScanAt = tLoc
		frontBootID = located.bootID
	}
	herdrSessionMismatch := false
	if liveHerdrSID != "" && !strings.EqualFold(liveHerdrSID, b.Session) {
		// Same live OS process (front.pid == b.PID && front.start == b.Start)
		// with front.sid == b.Session from sessions/<pid>.json matched by
		// procStart: herdr's agent_session lags behind /branch and /clear, so
		// treat same-process aliases (and lagging herdr on the verified live
		// process) as the same occupant; only reject if the process changed or
		// sessions/<pid>.json itself disagrees.
		if front == nil || front.pid != b.PID || front.start != b.Start || front.sid != b.Session {
			herdrSessionMismatch = true
		} else if sess.CurrentPersistence() == "herdr" {
			loc := s.paneClaudeSession(sess, liveInfo)
			if loc.TermMismatch || (loc.HasLocated && loc.PID > 0 && loc.Start > 0 && (loc.PID != b.PID || loc.Start != b.Start)) {
				herdrSessionMismatch = true
			}
		}
	}
	switch {
	case front == nil || front.pid != b.PID || front.start != b.Start:
		fail(rwErr(http.StatusConflict, "process_changed", "the Claude Code process in this pane changed"))
		return
	case front.agent != "claude":
		fail(rwErr(http.StatusConflict, "unsupported", "rewind is only supported for Claude Code"))
		return
	case front.sid != b.Session || herdrSessionMismatch:
		fail(rwErr(http.StatusConflict, "session_changed", "the Claude Code session in this pane changed"))
		return
	case !front.fg:
		fail(rwErr(http.StatusConflict, "not_in_front", "Claude Code is not in front in its pane"))
		return
	case liveHerdrStatus == herdr.StatusWorking || liveHerdrStatus == herdr.StatusBlocked:
		fail(rwErr(http.StatusConflict, "agent_busy", "the agent is busy"))
		return
	}
	// Update locate cache ONLY after PID/SID/foreground/agent checks pass,
	// stamped with the scan's start time so an older scan never overwrites a
	// newer locate.
	if sess.CurrentPersistence() == "herdr" && b.Pane != "" && front.agent == "claude" && isValidLocatedSID(front.sid) && !frontScanAt.IsZero() {
		s.locatedProcEverywhereWithBoot(sess, b.Pane, front.pid, front.start, front.agent, front.sid, front.log, liveTermID, frontBootID, frontScanAt)
	}
	if status := s.convoFreshStatusInteractive(ctx, sess, &convoBind{PID: front.pid, Start: front.start, Session: front.sid}, true); status != "" && status != "idle" {
		fail(rwErr(http.StatusConflict, "agent_busy", "the agent is busy or waiting for input"))
		return
	}

	// Refresh log state and build rewind plan.
	stateKey := convoStateKey(sess, b.Pane)
	st := s.convos.get(stateKey)
	defer st.done()
	st.mu.Lock()
	if st.sid != front.sid || st.log != front.log || st.agent != "claude" {
		st.bind = &convoBind{PID: front.pid, Start: front.start, Session: front.sid, SessionName: front.sessionName, Agent: "claude", Pane: b.Pane, TerminalID: liveTermID}
		st.adopt(front.sid, front.log, "claude", "")
	}
	_, rerr := s.readConvoWith(sess, st, true)
	if rerr != nil {
		st.mu.Unlock()
		fail(asRewindErr(rerr))
		return
	}
	cl, ok := st.parser.(*convo.Claude)
	if !ok {
		st.mu.Unlock()
		fail(rwErr(http.StatusConflict, "unsupported", "rewind is only supported for Claude Code"))
		return
	}
	allEntries := overlayRewindEntries(st, s.syncClaudeRewind(sess, st), cl.Since(0))
	knownUsers := cl.UserIDs()
	logPath := st.log
	st.mu.Unlock()

	if !hasActiveRewindTarget(allEntries, b.MessageID) {
		fail(rwErr(http.StatusConflict, "message_not_found", "that message is no longer in the active conversation"))
		return
	}
	fullMsg, terr := s.claudeRewindMessage(ctx, sess, &running, logPath, b.MessageID)
	if terr != nil {
		fail(terr)
		return
	}

	plan, perr := buildClaudeRewindPlanWithMsg(allEntries, b.MessageID, &fullMsg)
	if perr != nil {
		fail(perr)
		return
	}
	imgPaths, imgTotal := entryImagePaths(allEntries, b.MessageID)
	if fullMsg.ImageCount > imgTotal {
		imgTotal = fullMsg.ImageCount
	}
	if b.RestoreCode {
		verifiedPaths, verr := verifyRewindCodePaths(allEntries, b.MessageID, auditFiles)
		if verr != nil {
			fail(verr)
			return
		}
		plan.RestoreCode = true
		plan.ExpectedFiles = verifiedPaths
	}

	if sess.CurrentPersistence() == "herdr" {
		pane = &herdrClaudeRewindPane{srv: s, sess: sess, inflight: &running, socket: socket, pane: b.Pane, terminalID: liveTermID, pid: front.pid, start: front.start, sid: front.sid, initialHerdrSID: liveHerdrSID}
	} else {
		pane = &tmuxClaudeRewindPane{sess: sess, inflight: &running, pane: b.Pane, panePID: tmuxPanePID, tmuxID: tmuxID, pid: front.pid, start: front.start, sid: front.sid}
	}
	res, rwerr := claudeRewind(ctx, pane, plan)
	if rwerr != nil {
		cleanupNeeded = res.needsCleanup
		if rwerr.code == "rewind_uncertain" {
			outcome = "unknown"
		}
		fail(rwerr)
		return
	}
	if imgTotal > 0 {
		res.Images, res.MissingImages = resolveRewindImages(ctx, sess, &running, imgPaths, imgTotal)
	}
	s.rewinds.set(rewindKey{paneKey: paneKey, sid: front.sid, pid: front.pid, start: front.start}, b.MessageID, knownUsers, res.remoteAt)
	outcome = "rewound"
	if res.Warning != "" {
		reason = res.Warning
	}
	writeJSON(w, http.StatusOK, res)
}
