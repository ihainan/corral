package web

// tmux per-pane agent watcher: shares one read-only host scan across all open
// tmux sessions of a (user, host, host_config) tuple, associates tmux panes
// with /proc agent processes, infers agent status, publishes tmuxSummary via
// sess.PublishMeta, and feeds status transitions into the existing
// onHerdrTransition notification pipeline.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
	"golang.org/x/crypto/ssh"
)

const (
	tmuxIntervalActive     = 5 * time.Second
	tmuxIntervalIdle       = 15 * time.Second
	tmuxIntervalOffline    = 30 * time.Second
	tmuxFailBackoffMax     = 60 * time.Second
	tmuxNudgeDebounce      = 300 * time.Millisecond
	tmuxInputNudgeThrottle = 500 * time.Millisecond
	tmuxScanTimeout        = 12 * time.Second
	tmuxActiveWriteWindow  = 8 * time.Second
	tmuxConvoStatusFresh   = 10 * time.Second
	tmuxLostFailCount      = 3
	tmuxLostFailDuration   = 20 * time.Second
	tmuxRecentSnapTTL      = 2 * time.Second
	tmuxListPanesMaxBytes  = 256 << 10
	tmuxWatchMaxOutput     = convoLocateMax + tmuxListPanesMaxBytes
	tmuxListPanesCols19    = 19 // legacy format without window_zoomed_flag
	tmuxListPanesCols20    = 20 // previous format with window_zoomed_flag at col 9
	tmuxListPanesCols22    = 22 // current format adding automatic-rename (col 10) and host_short (col 20)
	tmuxInterruptArmWindow = 20 * time.Second
)

var (
	tmuxWindowIDRE = regexp.MustCompile(`^@[0-9]+$`)
	tmuxTTYRE      = regexp.MustCompile(`^/dev/(?:pts/[0-9]+|tty[A-Za-z0-9]+)$`)
)

// tmuxSummary is published on term.Session.PublishMeta for tmux sessions.
// Its workspaces/agents layout mirrors herdrSummary so the frontend list,
// sorting, badges, grouping and search work uniformly across both multiplexers.
type tmuxSummary struct {
	T             string           `json:"t"`
	Session       string           `json:"session"`
	SessionID     string           `json:"session_id,omitempty"`
	ServerPID     string           `json:"server_pid,omitempty"`
	SocketPath    string           `json:"socket_path,omitempty"`
	HostShort     string           `json:"host_short,omitempty"`
	Workspaces    []herdrWorkspace `json:"workspaces"`
	Waiting       int              `json:"waiting"`
	FocusedWindow string           `json:"focused_window,omitempty"`
	FocusedPane   string           `json:"focused_pane,omitempty"`
	FocusedAgent  string           `json:"focused_agent,omitempty"`
	FocusedCmd    string           `json:"focused_cmd,omitempty"`
	ScanSeq       uint64           `json:"scan_seq,omitempty"`
	FGInputSeq    uint64           `json:"fg_input_seq,omitempty"`
	Lost          bool             `json:"lost,omitempty"`
	LostAt        int64            `json:"lost_at,omitempty"`
}

// tmuxPaneRecord is one row from the fixed read-only `tmux list-panes -a -F ...` query.
type tmuxPaneRecord struct {
	SocketPath          string
	ServerPID           string
	SessionID           string
	SessionName         string
	Attached            int
	WindowID            string
	WindowIndex         int
	WindowName          string
	WindowActive        bool
	WindowZoomed        bool
	WindowAutoRename    bool
	WindowAutoRenameSet bool
	PaneID              string
	PaneIndex           int
	PanePID             int64
	PaneTTY             string
	CurrentCmd          string
	CurrentPath         string
	PaneActive          bool
	PaneDead            bool
	DeadStatus          *int
	DeadSignal          string
	Ephemeral           bool
	HostShort           string
	PaneTitle           string
}

func sanitizeTmuxText(s string, maxRunes int) string {
	cleaned := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	return truncate(cleaned, maxRunes)
}

const (
	maxTmuxSocketPathBytes         = 100
	maxReportedTmuxSocketPathBytes = 1024
)

func isValidTmuxSocketPath(s string) bool {
	if s == "" || len(s) > maxTmuxSocketPathBytes || !strings.HasPrefix(s, "/") || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == '\\' || r == ',' {
			return false
		}
	}
	return true
}

// isValidReportedTmuxSocketPath validates a runtime #{socket_path} reported by
// tmux itself. Unlike user-configured -S paths (capped at 100 bytes for
// sockaddr_un.sun_path), tmux's own reported path (e.g. a -L socket under a
// long TMUX_TMPDIR) is not dropped or truncated at 100 bytes.
func isValidReportedTmuxSocketPath(s string) bool {
	if s == "" || len(s) > maxReportedTmuxSocketPathBytes || !strings.HasPrefix(s, "/") || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == '\\' || r == ',' {
			return false
		}
	}
	return true
}

func isOctalDigit(b byte) bool {
	return b >= '0' && b <= '7'
}

func isZeroOrOne(s string) bool {
	return s == "0" || s == "1"
}

func isValidTmuxHostShort(s string) bool {
	if len(s) > 255 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] <= 0x20 || s[i] == 0x7f {
			return false
		}
	}
	return true
}

func isTmuxDefaultHostTitle(paneTitle, hostShort string) bool {
	hs := strings.TrimSpace(hostShort)
	if hs == "" {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(paneTitle), hs)
}

// unescapeTmuxField decodes tmux's printable-output escaping (`\\` -> `\`,
// `\ooo` three octal digits <= 0377 -> byte) for a single field without
// splitting on delimiters.
func unescapeTmuxField(s string) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	buf := make([]byte, 0, len(s))
	for i := 0; i < len(s); {
		if s[i] == '\\' {
			if i+1 < len(s) && s[i+1] == '\\' {
				buf = append(buf, '\\')
				i += 2
				continue
			}
			if i+3 < len(s) && isOctalDigit(s[i+1]) && isOctalDigit(s[i+2]) && isOctalDigit(s[i+3]) {
				v := int(s[i+1]-'0')*64 + int(s[i+2]-'0')*8 + int(s[i+3]-'0')
				if v <= 255 {
					buf = append(buf, byte(v))
					i += 4
					continue
				}
			}
		}
		buf = append(buf, s[i])
		i++
	}
	return string(buf)
}

// splitUnescapeTmuxLine decodes one `tmux list-panes -a -F ...` line character
// by character according to tmux's escaping rules (`\\` -> `\`, `\ooo` -> byte).
// Unescaped 0x1F bytes (including tmux 3.5a's `\037` escape sequence and raw
// 0x1F from older tmux versions) act as field boundaries up to the last column
// (pane_title). Supports the 22-column format (window_zoomed_flag at col 9,
// automatic-rename at col 10, host_short at col 20), the 20-column format
// (window_zoomed_flag at col 9, pane_id at col 10), and the 19-column format
// (pane_id directly at col 9).
func splitUnescapeTmuxLine(line string) ([]string, bool) {
	fields := make([]string, 0, tmuxListPanesCols22)
	buf := make([]byte, 0, 64)
	maxCols := tmuxListPanesCols22

	flushField := func() bool {
		f := string(buf)
		buf = buf[:0]
		fields = append(fields, f)
		switch len(fields) {
		case 10:
			// Disambiguate 19-col (col 9 is %N pane_id) vs 20/22-col (col 9 is 0/1 window_zoomed_flag).
			if tmuxPane.MatchString(f) {
				maxCols = tmuxListPanesCols19
			} else if isZeroOrOne(f) {
				maxCols = tmuxListPanesCols22
			} else {
				return false
			}
		case 11:
			if maxCols == tmuxListPanesCols22 {
				// Disambiguate 20-col (col 10 is %N pane_id) vs 22-col (col 10 is 0/1 automatic-rename).
				if tmuxPane.MatchString(f) {
					maxCols = tmuxListPanesCols20
				} else if !isZeroOrOne(f) {
					return false
				}
			}
		case 12:
			if maxCols == tmuxListPanesCols22 && !tmuxPane.MatchString(f) {
				return false
			}
		}
		return true
	}

	for i := 0; i < len(line); {
		inLast := len(fields) == maxCols-1
		ch := line[i]
		if !inLast && ch == 0x1f {
			if !flushField() {
				return nil, false
			}
			i++
			continue
		}
		if ch == '\\' {
			if i+1 < len(line) && line[i+1] == '\\' {
				buf = append(buf, '\\')
				i += 2
				continue
			}
			if i+3 < len(line) && isOctalDigit(line[i+1]) && isOctalDigit(line[i+2]) && isOctalDigit(line[i+3]) {
				v := int(line[i+1]-'0')*64 + int(line[i+2]-'0')*8 + int(line[i+3]-'0')
				if v <= 255 {
					if !inLast && v == 0x1f {
						if !flushField() {
							return nil, false
						}
						i += 4
						continue
					}
					buf = append(buf, byte(v))
					i += 4
					continue
				}
			}
		}
		buf = append(buf, ch)
		i++
	}
	fields = append(fields, string(buf))
	if len(fields) != maxCols {
		return nil, false
	}
	return fields, true
}

// parseTmuxDeadField validates the #{pane_dead} column, accepting:
//   - "0" -> alive pane
//   - "1" -> dead pane (legacy format without status/signal)
//   - "1:<status>:<signal>" -> dead pane with optional #{pane_dead_status} and #{pane_dead_signal}
func parseTmuxDeadField(s string) (dead bool, status *int, signal string, ok bool) {
	if s == "0" {
		return false, nil, "", true
	}
	if s == "1" {
		return true, nil, "", true
	}
	if !strings.HasPrefix(s, "1:") {
		return false, nil, "", false
	}
	rest := s[2:]
	parts := strings.Split(rest, ":")
	if len(parts) != 2 {
		return false, nil, "", false
	}
	stStr, sigStr := parts[0], parts[1]
	if stStr != "" {
		if !isDigits(stStr) && !(strings.HasPrefix(stStr, "-") && len(stStr) > 1 && isDigits(stStr[1:])) {
			return false, nil, "", false
		}
		v, err := strconv.Atoi(stStr)
		if err != nil {
			return false, nil, "", false
		}
		status = &v
	}
	if sigStr != "" {
		if len(sigStr) > 32 {
			return false, nil, "", false
		}
		for i := 0; i < len(sigStr); i++ {
			c := sigStr[i]
			if !((c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_') {
				return false, nil, "", false
			}
		}
		signal = sigStr
	}
	return true, status, signal, true
}

// parseTmuxListPanes parses live panes from `tmux list-panes -a -F ...` (skipping
// dead panes so live terminal/conversation locators never bind a dead TTY).
func parseTmuxListPanes(raw string) []tmuxPaneRecord {
	return parseTmuxListPanesOpts(raw, false)
}

// parseTmuxListPanesWithDead parses both live and remain-on-exit dead panes from
// `tmux list-panes -a -F ...`, preserving dead exit status and signal metadata
// for the tmux agent watcher.
func parseTmuxListPanesWithDead(raw string) []tmuxPaneRecord {
	return parseTmuxListPanesOpts(raw, true)
}

func parseTmuxListPanesOpts(raw string, includeDead bool) []tmuxPaneRecord {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []tmuxPaneRecord
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			continue
		}
		f, ok := splitUnescapeTmuxLine(line)
		if !ok {
			continue
		}
		sock := f[0]
		serverPID := f[1]
		sessionID := f[2]
		attachedStr := f[4]
		windowID := f[5]
		winIdxStr := f[6]
		winActiveStr := f[8]

		base := 9
		winZoomed := false
		winAutoRename := false
		winAutoRenameSet := false
		hasHostShort := false
		switch len(f) {
		case tmuxListPanesCols20:
			if !isZeroOrOne(f[9]) {
				continue
			}
			winZoomed = f[9] == "1"
			base = 10
		case tmuxListPanesCols22:
			if !isZeroOrOne(f[9]) || !isZeroOrOne(f[10]) {
				continue
			}
			winZoomed = f[9] == "1"
			winAutoRename = f[10] == "1"
			winAutoRenameSet = true
			hasHostShort = true
			base = 11
		}

		paneID := f[base+0]
		paneIdxStr := f[base+1]
		panePIDStr := f[base+2]
		tty := f[base+3]
		curCmd := f[base+4]
		curPath := f[base+5]
		paneActiveStr := f[base+6]
		paneDeadStr := f[base+7]
		ephemeralStr := f[base+8]
		hostShort := ""
		paneTitle := f[base+9]
		if hasHostShort {
			hostShort = f[base+9]
			paneTitle = f[base+10]
			if !isValidTmuxHostShort(hostShort) {
				continue
			}
		}

		// Strict validation of every structural field; any failure drops the whole line.
		if !isValidReportedTmuxSocketPath(sock) {
			continue
		}
		if !isDigits(serverPID) || !tmuxSessionIDRE.MatchString(sessionID) || !isDigits(attachedStr) {
			continue
		}
		srvPIDNum, err := strconv.ParseInt(serverPID, 10, 64)
		if err != nil || srvPIDNum <= 0 {
			continue
		}
		if !tmuxWindowIDRE.MatchString(windowID) || !isDigits(winIdxStr) || !isZeroOrOne(winActiveStr) {
			continue
		}
		if !tmuxPane.MatchString(paneID) || !isDigits(paneIdxStr) || !isDigits(panePIDStr) {
			continue
		}
		panePID, err := strconv.ParseInt(panePIDStr, 10, 64)
		if err != nil || panePID <= 0 {
			continue
		}
		var paneDead bool
		var deadStatus *int
		var deadSignal string
		if includeDead {
			var deadOK bool
			paneDead, deadStatus, deadSignal, deadOK = parseTmuxDeadField(paneDeadStr)
			if !isZeroOrOne(paneActiveStr) || !deadOK || !isZeroOrOne(ephemeralStr) {
				continue
			}
			if ephemeralStr == "1" {
				continue
			}
		} else {
			if !isZeroOrOne(paneActiveStr) || !isZeroOrOne(paneDeadStr) || !isZeroOrOne(ephemeralStr) {
				continue
			}
			if paneDeadStr == "1" || ephemeralStr == "1" {
				continue
			}
		}
		if !tmuxTTYRE.MatchString(tty) {
			continue
		}
		if strings.ContainsAny(curPath, "\r\n\x00") {
			continue
		}
		attached, err := strconv.Atoi(attachedStr)
		if err != nil {
			continue
		}
		winIdx, err := strconv.Atoi(winIdxStr)
		if err != nil {
			continue
		}
		paneIdx, err := strconv.Atoi(paneIdxStr)
		if err != nil {
			continue
		}

		// Keep full exact session name as identity (never truncate to display length).
		sessionName := f[3]
		if !validTmuxSessionName(sessionName) {
			sessionName = ""
		}

		out = append(out, tmuxPaneRecord{
			SocketPath:          sock,
			ServerPID:           serverPID,
			SessionID:           sessionID,
			SessionName:         sessionName,
			Attached:            attached,
			WindowID:            windowID,
			WindowIndex:         winIdx,
			WindowName:          sanitizeTmuxText(f[7], 128),
			WindowActive:        winActiveStr == "1",
			WindowZoomed:        winZoomed,
			WindowAutoRename:    winAutoRename,
			WindowAutoRenameSet: winAutoRenameSet,
			PaneID:              paneID,
			PaneIndex:           paneIdx,
			PanePID:             panePID,
			PaneTTY:             tty,
			CurrentCmd:          sanitizeTmuxText(curCmd, 64),
			CurrentPath:         sanitizeTmuxText(curPath, 1024),
			PaneActive:          paneActiveStr == "1",
			PaneDead:            paneDead,
			DeadStatus:          deadStatus,
			DeadSignal:          deadSignal,
			Ephemeral:           false,
			HostShort:           sanitizeTmuxText(hostShort, 128),
			PaneTitle:           sanitizeTmuxText(paneTitle, 120),
		})
	}
	return out
}

func tmuxPaneMatchKey(serverPID, paneID string) string {
	return serverPID + "\x00" + paneID
}

// matchTmuxPaneProcs associates each tmux pane with its primary foreground
// agent process from /proc. It enforces server_pid + TMUX_PANE + TTY on the
// primary path so nested tmux servers sharing "%0" never collide, and falls
// back to ancestor PID + TTY only when TMUX/TMUX_PANE were stripped and no
// nested tmux sits between the pane shell and the process.
func matchTmuxPaneProcs(panes []tmuxPaneRecord, procs []convoProc) map[string]*convoProc {
	if len(panes) == 0 || len(procs) == 0 {
		return nil
	}
	ttyServers := make(map[string]map[string]struct{}, len(panes))
	for _, p := range panes {
		if p.PaneTTY == "" {
			continue
		}
		m := ttyServers[p.PaneTTY]
		if m == nil {
			m = map[string]struct{}{}
			ttyServers[p.PaneTTY] = m
		}
		m[p.ServerPID] = struct{}{}
	}

	out := make(map[string]*convoProc)
	for _, pane := range panes {
		var cands []*convoProc
		for i := range procs {
			p := &procs[i]
			if p.tmuxPane != "" || p.tmuxServerPID != "" {
				if p.tmuxPane == pane.PaneID && p.tmuxServerPID == pane.ServerPID && (pane.PaneTTY == "" || p.tty == pane.PaneTTY) {
					cands = append(cands, p)
				}
				continue
			}
			// Ancestor fallback when env vars were cleared (e.g. env -i).
			if pane.PaneTTY == "" || p.tty != pane.PaneTTY || pane.PanePID <= 0 {
				continue
			}
			// If another tmux server owns this TTY, do not guess.
			if servers := ttyServers[pane.PaneTTY]; len(servers) > 1 {
				continue
			}
			if tmuxAncestorMatch(p.anc, pane.PanePID) {
				cands = append(cands, p)
			}
		}
		if len(cands) == 0 {
			continue
		}
		if best := pickBestTmuxPaneProc(cands); best != nil {
			out[tmuxPaneMatchKey(pane.ServerPID, pane.PaneID)] = best
		}
	}
	return out
}

// tmuxAncestorMatch returns true if panePID appears in anc without any nested
// tmux server/client process sitting strictly between the agent and panePID.
func tmuxAncestorMatch(anc []convoAnc, panePID int64) bool {
	for _, a := range anc {
		if a.pid == panePID {
			return true
		}
		if a.comm == "tmux" || strings.HasPrefix(a.comm, "tmux:") {
			return false
		}
	}
	return false
}

func pickBestTmuxPaneProc(cands []*convoProc) *convoProc {
	if len(cands) == 0 {
		return nil
	}
	if len(cands) == 1 {
		return cands[0]
	}
	under := func(p *convoProc) bool {
		for _, q := range cands {
			if q == p {
				continue
			}
			for _, a := range p.anc {
				if a.pid == q.pid {
					return true
				}
			}
		}
		return false
	}
	rank := func(p *convoProc) [2]bool {
		return [2]bool{!under(p), p.fg}
	}
	ahead := func(a, b [2]bool) bool {
		for i := range a {
			if a[i] != b[i] {
				return a[i]
			}
		}
		return false
	}
	var best *convoProc
	var bestRank [2]bool
	for _, p := range cands {
		r := rank(p)
		if best == nil || ahead(r, bestRank) || (r == bestRank && p.start > best.start) {
			best, bestRank = p, r
		}
	}
	return best
}

func tmuxOccupantID(p *convoProc) string {
	return fmt.Sprintf("%s:%d:%d", p.agent, p.pid, p.start)
}

func tmuxTerminalID(serverPID, paneID string, p *convoProc) string {
	return fmt.Sprintf("%s:%s:%d:%d", serverPID, paneID, p.pid, p.start)
}

func tmuxWaitingAnswerable(wf string) bool {
	switch strings.ToLower(strings.TrimSpace(wf)) {
	case "permission prompt", "input needed", "sandbox request", "worker request":
		return true
	default:
		return false
	}
}

func tmuxWaitKindFor(agent, wf string) string {
	switch strings.ToLower(strings.TrimSpace(wf)) {
	case "input needed":
		return string(waitKindQuestion)
	case "permission prompt", "sandbox request", "worker request":
		return string(waitKindApprove)
	}
	if isCodexAgent(agent) {
		return string(waitKindApprove)
	}
	return ""
}

func tmuxPollInterval(hasActive, frontendOnline bool) time.Duration {
	if !frontendOnline {
		return tmuxIntervalOffline
	}
	if hasActive {
		return tmuxIntervalActive
	}
	return tmuxIntervalIdle
}

// resolveCodexTurnState resolves a Codex process's latest explicit turn event
// (working / complete / aborted_interrupted / aborted) and its turn mark from
// the process's direct rollout log or, for app-server-backed Codex, from a
// uniquely matching candidate log.
func resolveCodexTurnState(p *convoProc, cands []convoCand) (state, mark string) {
	if p == nil || p.agent != "codex" {
		return "", ""
	}
	if p.codexTurnState != "" {
		return p.codexTurnState, p.codexTurnMark
	}
	if p.log != "" {
		return "", ""
	}
	// app-server Codex: match by session ID first, else unique candidate in cwd.
	var matched *convoCand
	count := 0
	for i := range cands {
		c := &cands[i]
		if p.sid != "" && p.sid != convoNoSession && convoSessionOf(c.log) == p.sid {
			return c.turnState, c.turnMark
		}
		if p.cwd != "" && c.cwd == p.cwd {
			matched = c
			count++
		}
	}
	if count == 1 && matched != nil {
		return matched.turnState, matched.turnMark
	}
	return "", ""
}

type tmuxRawInference struct {
	status             string
	waitKind           string
	explicitComplete   bool
	aborted            bool
	abortedInterrupted bool
	codexTurnMark      string
}

func inferTmuxRawStatus(pane tmuxPaneRecord, p *convoProc, cands []convoCand, hostNow int64, prev *tmuxPaneState, now time.Time) tmuxRawInference {
	// Prefer fresh live conversation status when it matches the exact same process.
	if prev != nil && prev.convoPID == p.pid && prev.convoStart == p.start && prev.convoStatus != "" && now.Sub(prev.convoAt) < tmuxConvoStatusFresh {
		switch prev.convoStatus {
		case "waiting":
			if tmuxWaitingAnswerable(prev.convoWaitingFor) {
				return tmuxRawInference{status: herdr.StatusBlocked, waitKind: tmuxWaitKindFor(p.agent, prev.convoWaitingFor)}
			}
			return tmuxRawInference{status: herdr.StatusIdle}
		case "busy", "shell":
			return tmuxRawInference{status: herdr.StatusWorking}
		case "idle":
			return tmuxRawInference{status: herdr.StatusIdle, explicitComplete: true}
		}
	}

	switch p.agent {
	case "claude":
		switch p.procStatus {
		case "waiting":
			if tmuxWaitingAnswerable(p.waitingFor) {
				return tmuxRawInference{status: herdr.StatusBlocked, waitKind: tmuxWaitKindFor(p.agent, p.waitingFor)}
			}
			return tmuxRawInference{status: herdr.StatusIdle, explicitComplete: true}
		case "busy", "shell":
			return tmuxRawInference{status: herdr.StatusWorking}
		case "idle":
			return tmuxRawInference{status: herdr.StatusIdle, explicitComplete: true}
		}
		if p.wrote > 0 && hostNow > 0 && hostNow-p.wrote <= tmuxActiveWriteWindow.Milliseconds() {
			return tmuxRawInference{status: herdr.StatusWorking}
		}
		return tmuxRawInference{status: herdr.StatusIdle}
	case "codex":
		turnState, turnMark := resolveCodexTurnState(p, cands)
		if codexTitleWaits(pane.PaneTitle) {
			return tmuxRawInference{status: herdr.StatusBlocked, waitKind: string(waitKindApprove), codexTurnMark: turnMark}
		}
		switch turnState {
		case "working":
			return tmuxRawInference{status: herdr.StatusWorking, codexTurnMark: turnMark}
		case "complete":
			return tmuxRawInference{status: herdr.StatusIdle, explicitComplete: true, codexTurnMark: turnMark}
		case "aborted_interrupted":
			return tmuxRawInference{status: herdr.StatusIdle, aborted: true, abortedInterrupted: true, codexTurnMark: turnMark}
		case "aborted":
			return tmuxRawInference{status: herdr.StatusIdle, aborted: true, codexTurnMark: turnMark}
		default:
			// No explicit turn-end event in the log tail: if this occupant was
			// already working or blocked, keep it working rather than falsely
			// reporting completion on an 8-second write silence.
			if prev != nil && prev.occupantID == tmuxOccupantID(p) && (prev.status == herdr.StatusWorking || prev.status == herdr.StatusBlocked) {
				return tmuxRawInference{status: herdr.StatusWorking}
			}
			wrote := procWrote(*p, cands)
			if wrote > 0 && hostNow > 0 && hostNow-wrote <= tmuxActiveWriteWindow.Milliseconds() {
				return tmuxRawInference{status: herdr.StatusWorking}
			}
			return tmuxRawInference{status: herdr.StatusIdle}
		}
	default:
		if p.wrote > 0 && hostNow > 0 && hostNow-p.wrote <= tmuxActiveWriteWindow.Milliseconds() {
			return tmuxRawInference{status: herdr.StatusWorking}
		}
		return tmuxRawInference{status: herdr.StatusIdle}
	}
}

// tmuxPaneState tracks one agent pane's occupant, status, round, and live
// conversation overrides inside a watched tmux session.
type tmuxPaneState struct {
	occupantID string
	serverPID  string
	agent      string
	pid        int64
	start      int64
	sid        string
	status     string
	waitKind   string
	round      int64
	seenRound  int64
	since      int64
	turnStart  int64

	suppressedRound  int64
	interrupted      bool
	exited           bool
	exitCode         *int
	exitSignal       string
	exitAbnormal     bool
	failed           string
	suppressArmFrom  int64
	suppressArmUntil time.Time
	codexTurnMark    string
	lastWrote        int64

	lastTitle    string
	lastCwd      string
	lastWindow   string
	lastWindowID string
	lastWinIdx   int
	lastPaneIdx  int

	convoStatus     string
	convoWaitingFor string
	convoAt         time.Time
	convoPID        int64
	convoStart      int64
}

type tmuxExitedAgent struct {
	paneID       string
	agent        string
	windowID     string
	windowIdx    int
	windowName   string
	paneIdx      int
	title        string
	cwd          string
	sid          string
	serverPID    string
	pid          int64
	start        int64
	round        int64
	seenRound    int64
	exitCode     *int
	exitSignal   string
	exitAbnormal bool
	failed       string
	status       string
	since        int64
	expiresAt    int64 // unix ms; 0 while abnormal & unseen
}

type tmuxSessionTracker struct {
	primed              bool
	exitedAgentsEnabled bool
	roundSeq            int64
	serverPID           string
	socketPath          string
	sessionID           string
	sessionName         string
	serverLost          bool
	focusedWindow       string
	focusedPane         string
	focusedCmd          string
	inView              map[string]bool
	panes               map[string]*tmuxPaneState
	exited              map[string]*tmuxExitedAgent
	lastSummary         *tmuxSummary
	lastJSON            []byte
	scanSeq             uint64
	fgInputSeq          uint64
}

func newTmuxSessionTracker() *tmuxSessionTracker {
	return &tmuxSessionTracker{
		panes:  map[string]*tmuxPaneState{},
		exited: map[string]*tmuxExitedAgent{},
	}
}

type tmuxTransitionEvent struct {
	tr        herdr.Transition
	serverPID string
	round     int64
}

type tmuxTransitionResult struct {
	summary         tmuxSummary
	summaryBytes    []byte
	changed         bool
	transitions     []tmuxTransitionEvent
	relocPanes      []string
	gonePanes       []string
	boundID         string
	boundServerPID  string
	boundSocketPath string
	resolvedName    string
	serverLost      bool
}

func makeTmuxHerdrPane(paneID, agent, status, title, cwd, sid, termID string) herdr.Pane {
	hp := herdr.Pane{
		ID:          paneID,
		Agent:       agent,
		AgentStatus: status,
		Title:       title,
		Cwd:         cwd,
		TerminalID:  termID,
	}
	if sid != "" && sid != convoNoSession {
		hp.AgentSession = &herdr.AgentSessionInfo{Value: sid}
	}
	return hp
}

func (tr *tmuxSessionTracker) nextRound(allocRound func(serverPID, paneID string) int64, serverPID, paneID string) int64 {
	if allocRound != nil && serverPID != "" && paneID != "" {
		return allocRound(serverPID, paneID)
	}
	tr.roundSeq++
	return tr.roundSeq
}

func tmuxSeenServerKey(hostCfg, socketPath, serverPID string) string {
	return fmt.Sprintf("tmux\x00%s\x00%s\x00%s", hostCfg, socketPath, serverPID)
}

func tmuxSeenMark(occupantID string, wroteHostMs int64, codexTurnMark string) string {
	return fmt.Sprintf("%s#%d#%s", occupantID, wroteHostMs, codexTurnMark)
}

func parseTmuxSeenMark(mark string) (occupantID string, wroteHostMs int64, codexTurnMark string, ok bool) {
	first := strings.IndexByte(mark, '#')
	if first <= 0 {
		return "", 0, "", false
	}
	rest := mark[first+1:]
	second := strings.IndexByte(rest, '#')
	if second < 0 {
		return "", 0, "", false
	}
	w, err := strconv.ParseInt(rest[:second], 10, 64)
	if err != nil || w < 0 {
		return "", 0, "", false
	}
	return mark[:first], w, rest[second+1:], true
}

// tmuxPriorSeenMatches reports whether a persisted agent_seen row covers the
// current tmux pane turn (same process occupant, same agent session, and no
// newer log write or Codex turn mark since the user viewed it).
func tmuxPriorSeenMatches(seen store.AgentSeen, occupantID, sid string, wroteHostMs int64, codexTurnMark string) bool {
	if seen.At <= 0 || seen.Mark == "" {
		return false
	}
	occ, seenWrote, seenMark, ok := parseTmuxSeenMark(seen.Mark)
	if !ok || occ != occupantID || seen.Session != sid {
		return false
	}
	if codexTurnMark != "" && seenMark != "" && codexTurnMark != seenMark {
		return false
	}
	if seenWrote > 0 {
		return wroteHostMs <= seenWrote
	}
	if wroteHostMs > 0 && wroteHostMs > seen.At {
		return false
	}
	return true
}

// applyScan updates the session tracker from one combined list-panes + /proc
// snapshot and returns the new tmuxSummary, whether its JSON changed, any
// status transitions that should trigger notifications, and panes whose
// conversation cache should relocate.
func (tr *tmuxSessionTracker) applyScan(
	sessionName, boundID, boundServerPID, boundSocketPath string,
	panes []tmuxPaneRecord,
	matched map[string]*convoProc,
	cands []convoCand,
	hostNow int64,
	now time.Time,
	allocRound func(serverPID, paneID string) int64,
) tmuxTransitionResult {
	return tr.applyScanWithSeen(sessionName, boundID, boundServerPID, boundSocketPath, panes, matched, cands, hostNow, now, allocRound, nil)
}

func (tr *tmuxSessionTracker) applyScanWithSeen(
	sessionName, boundID, boundServerPID, boundSocketPath string,
	panes []tmuxPaneRecord,
	matched map[string]*convoProc,
	cands []convoCand,
	hostNow int64,
	now time.Time,
	allocRound func(serverPID, paneID string) int64,
	priorSeen map[string]store.AgentSeen,
) tmuxTransitionResult {
	return tr.applyScanWithSeenAndWorktree(sessionName, boundID, boundServerPID, boundSocketPath, panes, matched, cands, hostNow, now, allocRound, priorSeen, nil)
}

func (tr *tmuxSessionTracker) applyScanWithSeenAndWorktree(
	sessionName, boundID, boundServerPID, boundSocketPath string,
	panes []tmuxPaneRecord,
	matched map[string]*convoProc,
	cands []convoCand,
	hostNow int64,
	now time.Time,
	allocRound func(serverPID, paneID string) int64,
	priorSeen map[string]store.AgentSeen,
	lookupWorktree func(cwd string) *agentWorktree,
) tmuxTransitionResult {
	var res tmuxTransitionResult

	wantServerPID := boundServerPID
	if wantServerPID == "" && !tr.serverLost {
		wantServerPID = tr.serverPID
	}
	wantSocket := boundSocketPath
	if wantSocket == "" && !tr.serverLost {
		wantSocket = tr.socketPath
	}
	targetID := boundID
	if targetID == "" && !tr.serverLost {
		targetID = tr.sessionID
	}

	// If a server identity was bound and the scan contains panes from a different
	// tmux server (e.g. tmux server restarted and reused $N), treat the old
	// binding as lost and require re-binding; never attach to the new server's $N.
	if wantServerPID != "" && len(panes) > 0 {
		foundSameServer := false
		for _, p := range panes {
			if p.ServerPID == wantServerPID && (wantSocket == "" || p.SocketPath == wantSocket) {
				foundSameServer = true
				break
			}
		}
		if !foundSameServer {
			var goneIDs []string
			for paneID := range tr.panes {
				goneIDs = append(goneIDs, paneID)
			}
			sort.Strings(goneIDs)
			for _, paneID := range goneIDs {
				prev := tr.panes[paneID]
				delete(tr.panes, paneID)
				res.gonePanes = append(res.gonePanes, paneID)
				if tr.primed {
					res.transitions = append(res.transitions, tmuxTransitionEvent{
						tr: herdr.Transition{
							Pane:      makeTmuxHerdrPane(paneID, prev.agent, herdr.StatusGone, prev.lastTitle, prev.lastCwd, prev.sid, tmuxTerminalID(prev.serverPID, paneID, &convoProc{agent: prev.agent, pid: prev.pid, start: prev.start})),
							Workspace: prev.lastWindow,
							From:      prev.status,
							To:        herdr.StatusGone,
						},
						serverPID: prev.serverPID,
						round:     prev.round,
					})
				}
			}
			tr.exited = map[string]*tmuxExitedAgent{}
			tr.serverLost = true
			tr.sessionID = ""
			tr.serverPID = ""
			tr.socketPath = ""
			tr.focusedWindow = ""
			tr.focusedPane = ""
			tr.focusedCmd = ""
			tr.inView = nil
			tr.primed = false

			sum := tmuxSummary{
				T:          "tmux",
				Session:    sanitizeTmuxText(sessionName, 128),
				Workspaces: []herdrWorkspace{},
				Lost:       true,
				LostAt:     now.UnixMilli(),
			}
			b, _ := json.Marshal(sum)
			changed := !bytes.Equal(b, tr.lastJSON)
			tr.lastSummary = &sum
			tr.lastJSON = b
			res.summary = sum
			res.summaryBytes = b
			res.changed = changed
			res.serverLost = true
			return res
		}
	}

	// If a previous server was lost, wait until an explicit rebind supplies a new
	// boundID (and server identity) rather than silently matching by name.
	if tr.serverLost {
		if boundID == "" {
			return res
		}
		tr.serverLost = false
	}

	// Filter panes to the bound tmux server (when known).
	sameServer := func(p tmuxPaneRecord) bool {
		if wantServerPID != "" && p.ServerPID != wantServerPID {
			return false
		}
		if wantSocket != "" && p.SocketPath != wantSocket {
			return false
		}
		return true
	}

	// Resolve session_id (and server identity) on initial attach if not yet bound.
	if targetID == "" && sessionName != "" {
		var matchSessID, matchSrvPID, matchSock string
		ambiguous := false
		for _, p := range panes {
			if !sameServer(p) || p.SessionName != sessionName {
				continue
			}
			if matchSessID == "" {
				matchSessID, matchSrvPID, matchSock = p.SessionID, p.ServerPID, p.SocketPath
			} else if matchSessID != p.SessionID || matchSrvPID != p.ServerPID {
				ambiguous = true
				break
			}
		}
		if matchSessID != "" && !ambiguous {
			targetID = matchSessID
			if wantServerPID == "" {
				wantServerPID = matchSrvPID
			}
			if wantSocket == "" {
				wantSocket = matchSock
			}
			res.boundID = matchSessID
			res.boundServerPID = matchSrvPID
			res.boundSocketPath = matchSock
		}
	}

	var sessPanes []tmuxPaneRecord
	for _, p := range panes {
		if !sameServer(p) {
			continue
		}
		if targetID != "" {
			if p.SessionID == targetID {
				sessPanes = append(sessPanes, p)
			}
		} else if sessionName != "" && p.SessionName == sessionName {
			sessPanes = append(sessPanes, p)
		}
	}

	resolvedName := sessionName
	serverPID := wantServerPID
	socketPath := wantSocket
	hostShort := ""
	focusedWindow := ""
	focusedPane := ""
	focusedCmd := ""
	inView := map[string]bool{}
	for _, p := range sessPanes {
		if p.SessionName != "" {
			resolvedName = p.SessionName
		}
		if p.ServerPID != "" {
			serverPID = p.ServerPID
		}
		if p.SocketPath != "" {
			socketPath = p.SocketPath
		}
		if p.HostShort != "" && hostShort == "" {
			hostShort = p.HostShort
		}
		if p.WindowActive {
			focusedWindow = p.WindowID
			// Respect tmux zoom: when a window is zoomed, only the active pane
			// is visible on screen; hidden panes must still notify.
			if !p.WindowZoomed || p.PaneActive {
				inView[p.PaneID] = true
			}
			if p.PaneActive {
				focusedPane = p.PaneID
				if !p.PaneDead {
					focusedCmd = p.CurrentCmd
				}
			}
		}
	}
	if targetID != "" {
		tr.sessionID = targetID
	}
	if resolvedName != "" {
		tr.sessionName = resolvedName
		if len(sessPanes) > 0 {
			res.resolvedName = resolvedName
		}
	}
	if serverPID != "" {
		tr.serverPID = serverPID
		if boundServerPID == "" && targetID != "" && res.boundServerPID == "" {
			res.boundID = targetID
			res.boundServerPID = serverPID
			res.boundSocketPath = socketPath
		}
	}
	if socketPath != "" {
		tr.socketPath = socketPath
	}
	tr.focusedWindow = focusedWindow
	tr.focusedPane = focusedPane
	tr.focusedCmd = focusedCmd
	if len(inView) > 0 {
		tr.inView = inView
	} else {
		tr.inView = nil
	}

	// Sort panes deterministically by window index, pane index, pane id.
	sort.Slice(sessPanes, func(i, j int) bool {
		if sessPanes[i].WindowIndex != sessPanes[j].WindowIndex {
			return sessPanes[i].WindowIndex < sessPanes[j].WindowIndex
		}
		if sessPanes[i].PaneIndex != sessPanes[j].PaneIndex {
			return sessPanes[i].PaneIndex < sessPanes[j].PaneIndex
		}
		return sessPanes[i].PaneID < sessPanes[j].PaneID
	})

	presentAgents := map[string]bool{}
	wsOrder := []string{}
	wsMap := map[string]*herdrWorkspace{}
	waiting := 0
	focusedAgent := ""

	for _, pane := range sessPanes {
		proc := matched[tmuxPaneMatchKey(pane.ServerPID, pane.PaneID)]
		if proc == nil {
			// Dead pane (remain-on-exit): if we previously tracked an agent in
			// this pane, retain it as an exited agent classified as normal vs
			// abnormal from tmux's pane_dead_status / pane_dead_signal.
			if tr.exitedAgentsEnabled && pane.PaneDead {
				if prev := tr.panes[pane.PaneID]; prev != nil && prev.agent != "" {
					presentAgents[pane.PaneID] = true
					if tr.exited != nil {
						delete(tr.exited, pane.PaneID)
					}
					winLabel := pane.WindowName
					if winLabel == "" {
						winLabel = prev.lastWindow
					}
					if winLabel == "" {
						winLabel = fmt.Sprintf("window %d", pane.WindowIndex)
					}
					if !prev.exited {
						abnormal, failKind := classifyAgentExit(pane.DeadStatus, pane.DeadSignal, "")
						prevStatus := prev.status
						prev.exited = true
						prev.exitCode = pane.DeadStatus
						prev.exitSignal = pane.DeadSignal
						prev.exitAbnormal = abnormal
						prev.waitKind = ""
						prev.interrupted = false
						prev.since = now.UnixMilli()
						if tr.primed && prevStatus == herdr.StatusBlocked {
							res.transitions = append(res.transitions, tmuxTransitionEvent{
								tr: herdr.Transition{
									Pane:      makeTmuxHerdrPane(pane.PaneID, prev.agent, herdr.StatusGone, prev.lastTitle, prev.lastCwd, prev.sid, tmuxTerminalID(prev.serverPID, pane.PaneID, &convoProc{agent: prev.agent, pid: prev.pid, start: prev.start})),
									Workspace: winLabel,
									From:      herdr.StatusBlocked,
									To:        herdr.StatusGone,
								},
								serverPID: prev.serverPID,
								round:     prev.round,
							})
						}
						if abnormal {
							prev.failed = failKind
							prev.round = tr.nextRound(allocRound, pane.ServerPID, pane.PaneID)
							prev.seenRound = 0
							prev.status = herdr.StatusDone
						} else {
							prev.failed = ""
							prev.status = herdr.StatusIdle
						}
					} else if prev.exitAbnormal && prev.round > 0 && prev.seenRound == prev.round {
						prev.status = herdr.StatusIdle
					}
					ws := wsMap[pane.WindowID]
					if ws == nil {
						var autoRename *bool
						if pane.WindowName == "" {
							ar := true
							autoRename = &ar
						} else if pane.WindowAutoRenameSet {
							ar := pane.WindowAutoRename
							autoRename = &ar
						}
						ws = &herdrWorkspace{
							ID:         pane.WindowID,
							Label:      winLabel,
							Number:     pane.WindowIndex,
							Status:     herdr.StatusUnknown,
							Focused:    pane.WindowActive,
							AutoRename: autoRename,
						}
						wsMap[pane.WindowID] = ws
						wsOrder = append(wsOrder, pane.WindowID)
					}
					ws.Status = higherAgentStatus(ws.Status, prev.status)
					pIdx := pane.PaneIndex
					cwd := prev.lastCwd
					if cwd == "" {
						cwd = pane.CurrentPath
					}
					title := prev.lastTitle
					if title == "" {
						title = pane.PaneTitle
					}
					thread, bare := codexTitleParts(prev.agent, title, cwd)
					var wt *agentWorktree
					if lookupWorktree != nil {
						wt = lookupWorktree(cwd)
					}
					ws.Agents = append(ws.Agents, herdrAgent{
						PaneID:       pane.PaneID,
						PaneIndex:    &pIdx,
						Agent:        prev.agent,
						Status:       prev.status,
						Title:        title,
						ThreadTitle:  truncate(thread, 120),
						BareTitle:    bare,
						Cwd:          cwd,
						Session:      prev.sid,
						Since:        prev.since,
						Round:        prev.round,
						TerminalID:   tmuxTerminalID(prev.serverPID, pane.PaneID, &convoProc{agent: prev.agent, pid: prev.pid, start: prev.start}),
						Failed:       prev.failed,
						Exited:       true,
						ExitCode:     prev.exitCode,
						ExitSignal:   prev.exitSignal,
						ExitAbnormal: prev.exitAbnormal,
						Worktree:     wt,
					})
				}
			}
			continue
		}
		presentAgents[pane.PaneID] = true
		if tr.exited != nil {
			delete(tr.exited, pane.PaneID)
		}
		occID := tmuxOccupantID(proc)
		prev := tr.panes[pane.PaneID]
		cwd := proc.cwd
		if cwd == "" {
			cwd = pane.CurrentPath
		}
		sid := proc.sid
		if sid == convoNoSession {
			sid = ""
		}
		winLabel := pane.WindowName
		if winLabel == "" {
			winLabel = fmt.Sprintf("window %d", pane.WindowIndex)
		}
		termID := tmuxTerminalID(pane.ServerPID, pane.PaneID, proc)

		inf := inferTmuxRawStatus(pane, proc, cands, hostNow, prev, now)
		rawStatus, waitKind := inf.status, inf.waitKind
		wrote := procWrote(*proc, cands)
		priorMatched := false
		priorUnread := false
		if priorSeen != nil {
			if ps, ok := priorSeen[pane.PaneID]; ok {
				if tmuxPriorSeenMatches(ps, occID, sid, wrote, inf.codexTurnMark) {
					priorMatched = !ps.Unread
					priorUnread = ps.Unread
				} else {
					delete(priorSeen, pane.PaneID)
				}
			}
		}

		var st *tmuxPaneState
		var nextStatus string

		if prev == nil || prev.occupantID != occID {
			// New agent pane or restarted/switched agent in the same pane.
			if prev != nil {
				res.relocPanes = append(res.relocPanes, pane.PaneID)
				if tr.primed && prev.status == herdr.StatusBlocked {
					res.transitions = append(res.transitions, tmuxTransitionEvent{
						tr: herdr.Transition{
							Pane:      makeTmuxHerdrPane(pane.PaneID, prev.agent, herdr.StatusGone, prev.lastTitle, prev.lastCwd, prev.sid, tmuxTerminalID(prev.serverPID, pane.PaneID, &convoProc{agent: prev.agent, pid: prev.pid, start: prev.start})),
							Workspace: prev.lastWindow,
							From:      herdr.StatusBlocked,
							To:        herdr.StatusGone,
						},
						serverPID: prev.serverPID,
						round:     prev.round,
					})
				}
			}
			nextStatus = rawStatus
			if priorUnread && nextStatus == herdr.StatusIdle {
				nextStatus = herdr.StatusDone
			}
			rn := tr.nextRound(allocRound, pane.ServerPID, pane.PaneID)
			since := int64(0)
			if tr.primed {
				since = now.UnixMilli()
			} else if wrote > 0 {
				since = wrote
			}
			st = &tmuxPaneState{
				occupantID:    occID,
				serverPID:     pane.ServerPID,
				agent:         proc.agent,
				pid:           proc.pid,
				start:         proc.start,
				sid:           sid,
				status:        nextStatus,
				waitKind:      waitKind,
				round:         rn,
				since:         since,
				interrupted:   inf.abortedInterrupted,
				codexTurnMark: inf.codexTurnMark,
				lastWrote:     wrote,
				lastTitle:     pane.PaneTitle,
				lastCwd:       cwd,
				lastWindow:    winLabel,
				lastWindowID:  pane.WindowID,
				lastWinIdx:    pane.WindowIndex,
				lastPaneIdx:   pane.PaneIndex,
			}
			if nextStatus == herdr.StatusWorking {
				st.turnStart = now.UnixMilli()
			}
			tr.panes[pane.PaneID] = st
			if tr.primed && nextStatus == herdr.StatusBlocked {
				res.transitions = append(res.transitions, tmuxTransitionEvent{
					tr: herdr.Transition{
						Pane:      makeTmuxHerdrPane(pane.PaneID, proc.agent, nextStatus, pane.PaneTitle, cwd, sid, termID),
						Workspace: winLabel,
						From:      "",
						To:        herdr.StatusBlocked,
					},
					serverPID: pane.ServerPID,
					round:     st.round,
				})
			}
		} else {
			// Same occupant in the same pane.
			st = prev
			sameSession := st.sid == sid
			if !sameSession {
				// /clear, /new, /resume inside the same agent process.
				st.sid = sid
				st.round = tr.nextRound(allocRound, pane.ServerPID, pane.PaneID)
				st.seenRound = 0
				st.suppressedRound = 0
				st.interrupted = false
				st.suppressArmFrom = 0
				st.suppressArmUntil = time.Time{}
				st.codexTurnMark = inf.codexTurnMark
				res.relocPanes = append(res.relocPanes, pane.PaneID)
			}
			prevStatus := st.status
			prevRound := st.round
			fastCompleted := false
			switch rawStatus {
			case herdr.StatusBlocked:
				nextStatus = herdr.StatusBlocked
			case herdr.StatusWorking:
				nextStatus = herdr.StatusWorking
			default: // idle
				switch {
				case inf.aborted:
					// Explicit turn_aborted (interrupted/cancelled): never Done.
					nextStatus = herdr.StatusIdle
					if inf.abortedInterrupted {
						st.interrupted = true
					}
				case sameSession && (prevStatus == herdr.StatusWorking || prevStatus == herdr.StatusBlocked):
					nextStatus = herdr.StatusDone
				case sameSession && prevStatus == herdr.StatusIdle && inf.explicitComplete && inf.codexTurnMark != "" && st.codexTurnMark != "" && inf.codexTurnMark != st.codexTurnMark:
					// A Codex turn started and completed between two poll ticks.
					nextStatus = herdr.StatusDone
					fastCompleted = true
				case sameSession && prevStatus == herdr.StatusDone && st.seenRound < st.round && st.suppressedRound < st.round:
					nextStatus = herdr.StatusDone
				default:
					nextStatus = herdr.StatusIdle
				}
			}

			// Honor an armed explicit user Stop/Esc interrupt for this round so
			// leaving working/blocked never produces a "done" badge or alert.
			if nextStatus == herdr.StatusWorking || nextStatus == herdr.StatusBlocked {
				if nextStatus != prevStatus {
					st.interrupted = false
					st.suppressArmFrom = 0
					st.suppressArmUntil = time.Time{}
				}
			} else if st.suppressArmFrom > 0 {
				armedForPrev := st.suppressArmFrom == prevRound && now.Before(st.suppressArmUntil)
				st.suppressArmFrom = 0
				st.suppressArmUntil = time.Time{}
				if armedForPrev {
					if nextStatus == herdr.StatusDone {
						nextStatus = herdr.StatusIdle
					}
					st.interrupted = true
				}
			}

			if priorMatched && nextStatus == herdr.StatusDone {
				// Persisted agent_seen covers this turn across gateway restart.
				nextStatus = herdr.StatusIdle
			} else if priorUnread && nextStatus == herdr.StatusIdle {
				// Persisted explicit "mark as unread" survives reconnect/restart.
				nextStatus = herdr.StatusDone
			}

			if inf.codexTurnMark != "" {
				st.codexTurnMark = inf.codexTurnMark
			}
			if wrote > 0 {
				st.lastWrote = wrote
			}

			if nextStatus != prevStatus {
				st.round = tr.nextRound(allocRound, pane.ServerPID, pane.PaneID)
				st.status = nextStatus
				if priorMatched && nextStatus == herdr.StatusIdle {
					st.seenRound = st.round
				}
				if st.interrupted && nextStatus == herdr.StatusIdle {
					st.suppressedRound = st.round
				}
				if tr.primed {
					st.since = now.UnixMilli()
				}
				if nextStatus == herdr.StatusWorking {
					st.turnStart = now.UnixMilli()
				}
				if tr.primed {
					transFrom := prevStatus
					if fastCompleted && nextStatus == herdr.StatusDone {
						// Emit as working->done so onHerdrTransition runs completion alert flow.
						transFrom = herdr.StatusWorking
					}
					if nextStatus == herdr.StatusBlocked || prevStatus == herdr.StatusBlocked || (transFrom == herdr.StatusWorking && nextStatus == herdr.StatusDone) {
						res.transitions = append(res.transitions, tmuxTransitionEvent{
							tr: herdr.Transition{
								Pane:      makeTmuxHerdrPane(pane.PaneID, proc.agent, nextStatus, pane.PaneTitle, cwd, sid, termID),
								Workspace: winLabel,
								From:      transFrom,
								To:        nextStatus,
							},
							serverPID: pane.ServerPID,
							round:     st.round,
						})
					}
				}
			} else if st.since == 0 && wrote > 0 {
				st.since = wrote
			}
			st.waitKind = waitKind
			st.lastTitle = pane.PaneTitle
			st.lastCwd = cwd
			st.lastWindow = winLabel
			st.lastWindowID = pane.WindowID
			st.lastWinIdx = pane.WindowIndex
			st.lastPaneIdx = pane.PaneIndex
		}

		if st.status == herdr.StatusBlocked {
			waiting++
		}
		if pane.PaneID == focusedPane {
			focusedAgent = proc.agent
		}

		ws := wsMap[pane.WindowID]
		if ws == nil {
			var autoRename *bool
			if pane.WindowName == "" {
				ar := true
				autoRename = &ar
			} else if pane.WindowAutoRenameSet {
				ar := pane.WindowAutoRename
				autoRename = &ar
			}
			ws = &herdrWorkspace{
				ID:         pane.WindowID,
				Label:      winLabel,
				Number:     pane.WindowIndex,
				Status:     herdr.StatusUnknown,
				Focused:    pane.WindowActive,
				AutoRename: autoRename,
			}
			wsMap[pane.WindowID] = ws
			wsOrder = append(wsOrder, pane.WindowID)
		}
		ws.Status = higherAgentStatus(ws.Status, st.status)
		thread, bare := codexTitleParts(proc.agent, pane.PaneTitle, cwd)
		if isCodexAgent(proc.agent) && thread == "" && codexTitleWaits(pane.PaneTitle) {
			bare = true
		}
		if !bare && agyTitleBare(proc.agent, pane.PaneTitle, cwd) {
			bare = true
		}
		if isTmuxDefaultHostTitle(pane.PaneTitle, pane.HostShort) {
			thread, bare = "", true
		}
		pIdx := pane.PaneIndex
		var wt *agentWorktree
		if lookupWorktree != nil {
			wt = lookupWorktree(cwd)
		}
		ws.Agents = append(ws.Agents, herdrAgent{
			PaneID:      pane.PaneID,
			PaneIndex:   &pIdx,
			CurrentCmd:  pane.CurrentCmd,
			Agent:       proc.agent,
			Status:      st.status,
			Title:       pane.PaneTitle,
			ThreadTitle: truncate(thread, 120),
			BareTitle:   bare,
			Cwd:         cwd,
			Session:     sid,
			Since:       st.since,
			Round:       st.round,
			TerminalID:  termID,
			WaitKind:    st.waitKind,
			Interrupted: st.interrupted,
			Worktree:    wt,
		})
	}

	// Detect panes that disappeared or returned to a plain shell.
	// Retain a server-side exited record in memory without keeping dead tmux
	// panes around (default tmux sessions have remain-on-exit=off).
	if tr.exited == nil {
		tr.exited = map[string]*tmuxExitedAgent{}
	}
	nowMs := now.UnixMilli()
	var goneIDs []string
	for paneID := range tr.panes {
		if !presentAgents[paneID] {
			goneIDs = append(goneIDs, paneID)
		}
	}
	sort.Strings(goneIDs)
	for _, paneID := range goneIDs {
		prev := tr.panes[paneID]
		delete(tr.panes, paneID)
		res.gonePanes = append(res.gonePanes, paneID)
		if tr.primed {
			res.transitions = append(res.transitions, tmuxTransitionEvent{
				tr: herdr.Transition{
					Pane:      makeTmuxHerdrPane(paneID, prev.agent, herdr.StatusGone, prev.lastTitle, prev.lastCwd, prev.sid, tmuxTerminalID(prev.serverPID, paneID, &convoProc{agent: prev.agent, pid: prev.pid, start: prev.start})),
					Workspace: prev.lastWindow,
					From:      prev.status,
					To:        herdr.StatusGone,
				},
				serverPID: prev.serverPID,
				round:     prev.round,
			})
			if tr.exitedAgentsEnabled && prev.agent != "" {
				winID := prev.lastWindowID
				if winID == "" {
					winID = fmt.Sprintf("@exited-%s", paneID)
				}
				winName := prev.lastWindow
				if winName == "" {
					winName = fmt.Sprintf("window %d", prev.lastWinIdx)
				}
				ex := &tmuxExitedAgent{
					paneID:       paneID,
					agent:        prev.agent,
					windowID:     winID,
					windowIdx:    prev.lastWinIdx,
					windowName:   winName,
					paneIdx:      prev.lastPaneIdx,
					title:        prev.lastTitle,
					cwd:          prev.lastCwd,
					sid:          prev.sid,
					serverPID:    prev.serverPID,
					pid:          prev.pid,
					start:        prev.start,
					round:        prev.round,
					seenRound:    prev.seenRound,
					exitCode:     prev.exitCode,
					exitSignal:   prev.exitSignal,
					exitAbnormal: prev.exitAbnormal,
					failed:       prev.failed,
					since:        nowMs,
				}
				if prev.exited && prev.since > 0 {
					ex.since = prev.since
				}
				if ex.exitAbnormal {
					if ex.round <= 0 {
						ex.round = tr.nextRound(allocRound, prev.serverPID, paneID)
					}
					if ex.seenRound >= ex.round {
						ex.status = herdr.StatusIdle
						ex.expiresAt = nowMs + exitedAgentRetention.Milliseconds()
					} else {
						ex.status = herdr.StatusDone
						ex.expiresAt = 0
					}
				} else {
					ex.status = herdr.StatusIdle
					ex.failed = ""
					ex.expiresAt = nowMs + exitedAgentRetention.Milliseconds()
				}
				tr.exited[paneID] = ex
			}
		}
	}

	// Prune expired exited records and emit retained ones into workspaces.
	if tr.exitedAgentsEnabled {
		var exitedIDs []string
		for paneID, ex := range tr.exited {
			if ex.expiresAt > 0 && nowMs >= ex.expiresAt {
				delete(tr.exited, paneID)
				continue
			}
			if presentAgents[paneID] {
				delete(tr.exited, paneID)
				continue
			}
			exitedIDs = append(exitedIDs, paneID)
		}
		sort.Strings(exitedIDs)
		for _, paneID := range exitedIDs {
			ex := tr.exited[paneID]
			ws := wsMap[ex.windowID]
			if ws == nil {
				ws = &herdrWorkspace{
					ID:     ex.windowID,
					Label:  ex.windowName,
					Number: ex.windowIdx,
					Status: herdr.StatusUnknown,
				}
				wsMap[ex.windowID] = ws
				wsOrder = append(wsOrder, ex.windowID)
			}
			ws.Status = higherAgentStatus(ws.Status, ex.status)
			pIdx := ex.paneIdx
			thread, bare := codexTitleParts(ex.agent, ex.title, ex.cwd)
			var wt *agentWorktree
			if lookupWorktree != nil && ex.cwd != "" {
				wt = lookupWorktree(ex.cwd)
			}
			ws.Agents = append(ws.Agents, herdrAgent{
				PaneID:       ex.paneID,
				PaneIndex:    &pIdx,
				Agent:        ex.agent,
				Status:       ex.status,
				Title:        ex.title,
				ThreadTitle:  truncate(thread, 120),
				BareTitle:    bare,
				Cwd:          ex.cwd,
				Session:      ex.sid,
				Since:        ex.since,
				Round:        ex.round,
				TerminalID:   tmuxTerminalID(ex.serverPID, ex.paneID, &convoProc{agent: ex.agent, pid: ex.pid, start: ex.start}),
				Failed:       ex.failed,
				Exited:       true,
				ExitCode:     ex.exitCode,
				ExitSignal:   ex.exitSignal,
				ExitAbnormal: ex.exitAbnormal,
				Worktree:     wt,
			})
		}
	}

	tr.primed = true

	workspaces := make([]herdrWorkspace, 0, len(wsOrder))
	for _, wid := range wsOrder {
		workspaces = append(workspaces, *wsMap[wid])
	}
	sum := tmuxSummary{
		T:             "tmux",
		Session:       sanitizeTmuxText(resolvedName, 128),
		SessionID:     tr.sessionID,
		ServerPID:     tr.serverPID,
		SocketPath:    tr.socketPath,
		HostShort:     hostShort,
		Workspaces:    workspaces,
		Waiting:       waiting,
		FocusedWindow: focusedWindow,
		FocusedPane:   focusedPane,
		FocusedAgent:  focusedAgent,
		FocusedCmd:    focusedCmd,
	}
	b, _ := json.Marshal(sum)
	changed := !bytes.Equal(b, tr.lastJSON)
	tr.lastSummary = &sum
	tr.lastJSON = b
	res.summary = sum
	res.summaryBytes = b
	res.changed = changed
	return res
}

func (tr *tmuxSessionTracker) markSeen(paneID string) ([]byte, bool) {
	if st := tr.panes[paneID]; st != nil {
		if st.status != herdr.StatusDone || st.seenRound >= st.round {
			return nil, false
		}
		st.seenRound = st.round
		st.status = herdr.StatusIdle
		return tr.rebuildSummaryLocked()
	}
	if tr.exitedAgentsEnabled {
		if ex := tr.exited[paneID]; ex != nil {
			if ex.status != herdr.StatusDone || ex.seenRound >= ex.round {
				return nil, false
			}
			ex.seenRound = ex.round
			ex.status = herdr.StatusIdle
			ex.expiresAt = exitedNow().UnixMilli() + exitedAgentRetention.Milliseconds()
			return tr.rebuildSummaryLocked()
		}
	}
	return nil, false
}

func (tr *tmuxSessionTracker) markUnread(paneID string) ([]byte, bool) {
	st := tr.panes[paneID]
	if st == nil || (st.status != herdr.StatusIdle && st.status != herdr.StatusDone) {
		return nil, false
	}
	if st.round <= 0 {
		st.round = 1
	}
	st.seenRound = 0
	st.suppressedRound = 0
	st.status = herdr.StatusDone
	return tr.rebuildSummaryLocked()
}

// noteConvoStatus records the live conversation's status for paneID's agent;
// the next scan takes it up. It reports whether the agent began or stopped
// waiting for the person, so the caller can scan now rather than leave the
// row blocked (or not yet blocked) for up to a scan interval.
func (tr *tmuxSessionTracker) noteConvoStatus(paneID string, pid, start int64, status, waitingFor string, now time.Time) bool {
	st := tr.panes[paneID]
	if st == nil || st.pid != pid || st.start != start {
		return false
	}
	prev := st.convoStatus
	if st.convoPID != pid || st.convoStart != start {
		prev = ""
	}
	st.convoStatus = status
	st.convoWaitingFor = waitingFor
	st.convoAt = now
	st.convoPID = pid
	st.convoStart = start
	return prev != status && (prev == "waiting" || status == "waiting")
}

func (tr *tmuxSessionTracker) suppressDoneLocked(paneID string, round int64) ([]byte, bool, bool) {
	st := tr.panes[paneID]
	if st == nil || round <= 0 || st.status != herdr.StatusDone || st.round != round {
		return nil, false, false
	}
	st.suppressedRound = round
	st.status = herdr.StatusIdle
	b, changed := tr.rebuildSummaryLocked()
	return b, changed, true
}

func (tr *tmuxSessionTracker) markInterruptedLocked(paneID string, round int64, armNext bool, now time.Time) ([]byte, bool, bool) {
	st := tr.panes[paneID]
	if st == nil || round <= 0 || st.round != round {
		return nil, false, false
	}
	if st.status == herdr.StatusWorking || st.status == herdr.StatusBlocked {
		if !armNext {
			return nil, false, false
		}
		st.suppressArmFrom = round
		st.suppressArmUntil = now.Add(tmuxInterruptArmWindow)
		return nil, false, true
	}
	if st.status == herdr.StatusDone {
		st.suppressedRound = round
		st.status = herdr.StatusIdle
	}
	st.interrupted = true
	st.suppressArmFrom = 0
	st.suppressArmUntil = time.Time{}
	b, changed := tr.rebuildSummaryLocked()
	return b, changed, true
}

func (tr *tmuxSessionTracker) clearSuppressLocked(paneID string) ([]byte, bool) {
	st := tr.panes[paneID]
	if st == nil {
		return nil, false
	}
	st.suppressArmFrom = 0
	st.suppressArmUntil = time.Time{}
	if !st.interrupted {
		return nil, false
	}
	st.interrupted = false
	return tr.rebuildSummaryLocked()
}

func (tr *tmuxSessionTracker) rebuildSummaryLocked() ([]byte, bool) {
	return tr.rebuildSummaryWithWorktreeLocked(nil)
}

func (tr *tmuxSessionTracker) refreshWorktreesLocked(lookup func(cwd string) *agentWorktree) ([]byte, bool) {
	if lookup == nil {
		return nil, false
	}
	return tr.rebuildSummaryWithWorktreeLocked(lookup)
}

func (tr *tmuxSessionTracker) rebuildSummaryWithWorktreeLocked(lookup func(cwd string) *agentWorktree) ([]byte, bool) {
	if tr.lastSummary == nil {
		return nil, false
	}
	sum := *tr.lastSummary
	sum.Workspaces = make([]herdrWorkspace, len(tr.lastSummary.Workspaces))
	waiting := 0
	for i, w := range tr.lastSummary.Workspaces {
		nw := w
		nw.Status = herdr.StatusUnknown
		nw.Agents = make([]herdrAgent, len(w.Agents))
		for j, a := range w.Agents {
			na := a
			if ps := tr.panes[a.PaneID]; ps != nil {
				na.Status = ps.status
				na.Round = ps.round
				na.Since = ps.since
				na.WaitKind = ps.waitKind
				na.Interrupted = ps.interrupted
			} else if tr.exitedAgentsEnabled {
				if ex := tr.exited[a.PaneID]; ex != nil {
					na.Status = ex.status
					na.Round = ex.round
					na.Since = ex.since
				}
			}
			if lookup != nil {
				na.Worktree = lookup(na.Cwd)
			}
			if na.Status == herdr.StatusBlocked {
				waiting++
			}
			nw.Status = higherAgentStatus(nw.Status, na.Status)
			nw.Agents[j] = na
		}
		sum.Workspaces[i] = nw
	}
	sum.Waiting = waiting
	b, _ := json.Marshal(sum)
	if bytes.Equal(b, tr.lastJSON) {
		return nil, false
	}
	tr.lastSummary = &sum
	tr.lastJSON = b
	pubSum := sum
	pubSum.ScanSeq = tr.scanSeq
	pubSum.FGInputSeq = tr.fgInputSeq
	pubBytes, _ := json.Marshal(pubSum)
	return pubBytes, true
}

func (tr *tmuxSessionTracker) hasActivePane() bool {
	for _, p := range tr.panes {
		if p.status == herdr.StatusWorking || p.status == herdr.StatusBlocked {
			return true
		}
	}
	return false
}

func (tr *tmuxSessionTracker) markLost(lostAt int64) ([]byte, bool) {
	if tr.lastSummary == nil {
		return nil, false
	}
	if tr.lastSummary.Lost && tr.lastSummary.LostAt == lostAt {
		return nil, false
	}
	sum := *tr.lastSummary
	sum.Lost = true
	sum.LostAt = lostAt
	b, _ := json.Marshal(sum)
	if bytes.Equal(b, tr.lastJSON) {
		return nil, false
	}
	tr.lastSummary = &sum
	tr.lastJSON = b
	pubSum := sum
	pubSum.ScanSeq = tr.scanSeq
	pubSum.FGInputSeq = tr.fgInputSeq
	pubBytes, _ := json.Marshal(pubSum)
	return pubBytes, true
}

func statusRank(st string) int {
	switch st {
	case herdr.StatusBlocked:
		return 5
	case herdr.StatusWorking:
		return 4
	case herdr.StatusDone:
		return 3
	case herdr.StatusIdle:
		return 2
	default:
		return 1
	}
}

func higherAgentStatus(a, b string) string {
	if statusRank(b) > statusRank(a) {
		return b
	}
	return a
}

// Host-level shared tmux watcher manager -----------------------------------

type tmuxHostKey struct {
	ownerID    int64
	hostID     int64
	hostConfig string
}

type tmuxWatchedSession struct {
	sess              *term.Session
	host              *store.Host
	tracker           *tmuxSessionTracker
	removed           chan struct{} // closed when this registration is removed/replaced
	removeOnce        sync.Once
	metaSeq           uint64      // guarded by tmuxHostWatcher.mu
	lastInputNudge    time.Time   // guarded by tmuxHostWatcher.mu
	inputNudgePending bool        // guarded by tmuxHostWatcher.mu
	inputNudgeTimer   *time.Timer // guarded by tmuxHostWatcher.mu
	pubMu             sync.Mutex  // serializes PublishMeta so older seq never overwrites newer
	publishedSeq      uint64      // guarded by pubMu
}

func (ws *tmuxWatchedSession) stopInputNudgeLocked() {
	if ws == nil {
		return
	}
	if ws.inputNudgeTimer != nil {
		ws.inputNudgeTimer.Stop()
		ws.inputNudgeTimer = nil
	}
	ws.inputNudgePending = false
}

func (ws *tmuxWatchedSession) markRemoved() {
	if ws != nil && ws.removed != nil {
		ws.removeOnce.Do(func() { close(ws.removed) })
	}
}

func (ws *tmuxWatchedSession) publishMeta(seq uint64, b []byte, events *eventHub) {
	if ws == nil || ws.sess == nil || len(b) == 0 {
		return
	}
	ws.pubMu.Lock()
	if seq <= ws.publishedSeq {
		ws.pubMu.Unlock()
		return
	}
	if ws.sess.CurrentPersistence() != store.PersistTmux {
		ws.pubMu.Unlock()
		return
	}
	ws.publishedSeq = seq
	ws.sess.PublishMeta(b)
	ws.pubMu.Unlock()
	if events != nil {
		events.NotifyAgentsChanged(ws.sess.OwnerID, ws.sess.HostID)
	}
}

type tmuxHostWatcher struct {
	mgr *tmuxWatchManager
	key tmuxHostKey

	mu            sync.Mutex
	sessions      map[string]*tmuxWatchedSession // sess.ID → state
	cancel        context.CancelFunc
	nudgeCh       chan struct{}
	failCount     int
	firstFailAt   time.Time
	lastSnapAt    time.Time
	lastSnapBegan time.Time
	lastPanes     []tmuxPaneRecord
	lastLocated   convoLocated
	// Shared physical-pane round counter so multiple Corral sessions attached
	// to the same tmux session assign identical round numbers to a transition.
	physRoundSeq   int64
	priorSeen      map[string]map[string]store.AgentSeen
	seenVer        map[string]map[string]int64
	inFlightUnread map[string]map[string]int64
	loadedSeenKeys map[string]bool
}

func (w *tmuxHostWatcher) nextSeenVersionLocked(serverKey, paneID string) int64 {
	if w.seenVer == nil {
		w.seenVer = map[string]map[string]int64{}
	}
	if w.seenVer[serverKey] == nil {
		w.seenVer[serverKey] = map[string]int64{}
	}
	prev := w.seenVer[serverKey][paneID]
	if w.priorSeen != nil {
		if ps, ok := w.priorSeen[serverKey][paneID]; ok && ps.Version > prev {
			prev = ps.Version
		}
	}
	now := time.Now()
	if w.mgr != nil {
		now = w.mgr.now()
	}
	v := store.NextSeenVersion(prev, now)
	w.seenVer[serverKey][paneID] = v
	return v
}

type tmuxNotifyDedupKey struct {
	ownerID   int64
	hostID    int64
	serverPID string
	paneID    string
	round     int64
	kind      string
}

type tmuxTurnBaseline struct {
	sid      string
	turnUUID string
	round    int64
}

type tmuxWatchManager struct {
	s *Server

	mu         sync.Mutex
	closed     bool
	hosts      map[tmuxHostKey]*tmuxHostWatcher
	sessToHost map[string]*tmuxHostWatcher
	notified   map[tmuxNotifyDedupKey]time.Time

	// compactMu is a leaf mutex (never acquires mu or hostWatcher.mu) guarding
	// per-session consumed compaction/failure marker sets and per-(session, pane)
	// last-seen turn_duration baselines.
	compactMu        sync.Mutex
	takenCompact     seenMarkerSet
	takenCompactFail seenMarkerSet
	turnBaselines    map[string]tmuxTurnBaseline

	// Test hooks (nil/zero in production).
	scanFn             func(ctx context.Context, client *ssh.Client) ([]byte, error)
	nowFn              func() time.Time
	inputNudgeThrottle time.Duration
	nudgeDebounce      time.Duration
}

func (m *tmuxWatchManager) now() time.Time {
	if m != nil && m.nowFn != nil {
		return m.nowFn()
	}
	return time.Now()
}

func (m *tmuxWatchManager) inputThrottle() time.Duration {
	if m != nil && m.inputNudgeThrottle > 0 {
		return m.inputNudgeThrottle
	}
	return tmuxInputNudgeThrottle
}

func (m *tmuxWatchManager) debounce() time.Duration {
	if m != nil && m.nudgeDebounce > 0 {
		return m.nudgeDebounce
	}
	return tmuxNudgeDebounce
}

// claimNotify deduplicates notifications per physical tmux (server, pane, round, kind)
// so two Corral sessions attached to the same tmux session (or Devin screen probe +
// watcher racing on the same wait) only push once.
func (m *tmuxWatchManager) claimNotify(ownerID, hostID int64, serverPID, paneID string, round int64, kind string) bool {
	if m == nil || serverPID == "" || paneID == "" || round <= 0 || kind == "" {
		return true
	}
	now := m.now()
	k := tmuxNotifyDedupKey{
		ownerID:   ownerID,
		hostID:    hostID,
		serverPID: serverPID,
		paneID:    paneID,
		round:     round,
		kind:      kind,
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.notified == nil {
		m.notified = map[tmuxNotifyDedupKey]time.Time{}
	}
	// Prune old dedup entries to keep memory bounded.
	if len(m.notified) > 512 {
		cutoff := now.Add(-15 * time.Minute)
		for ek, at := range m.notified {
			if at.Before(cutoff) {
				delete(m.notified, ek)
			}
		}
	}
	if _, exists := m.notified[k]; exists {
		return false
	}
	m.notified[k] = now
	return true
}

// evalClaudeCompactForRound atomically verifies (under hostWatcher.mu + leaf
// compactMu) that (sessID, paneID) is still in StatusDone at round, updates
// the per-(session, pane) turn_duration baseline for this session and any peer
// sessions attached to the same tmux target, and decides whether round should
// be reported as a compaction failure or suppressed as compaction-only.
//
// Compaction-only suppression requires an existing baseline for the same
// Claude session whose turnUUID equals r.uuid AND whose recorded round is
// strictly less than round. Without a baseline (first probe / restart /
// reconnect), suppression is refused and r.uuid is recorded as the baseline
// for subsequent rounds.
func (m *tmuxWatchManager) evalClaudeCompactForRound(
	sessID, paneID string, round int64, ownerID, hostID int64, sid string, r bgRecord, checkFail bool,
) (compactOnly bool, failKind string) {
	if m == nil || sessID == "" || paneID == "" || round <= 0 || sid == "" || r.uuid == "" {
		return false, ""
	}
	m.mu.Lock()
	w := m.sessToHost[sessID]
	m.mu.Unlock()
	if w == nil {
		return false, ""
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	ws := w.sessions[sessID]
	if ws == nil || ws.tracker == nil {
		return false, ""
	}
	st := ws.tracker.panes[paneID]
	if st == nil || st.round != round || st.status != herdr.StatusDone {
		return false, ""
	}

	sid = strings.ToLower(sid)
	scope := fmt.Sprintf("%d\x00%d\x00%s", ownerID, hostID, sid)
	paneKey := sessID + "\x00" + paneID

	m.compactMu.Lock()
	defer m.compactMu.Unlock()
	if m.turnBaselines == nil {
		m.turnBaselines = map[string]tmuxTurnBaseline{}
	}
	base, hasBase := m.turnBaselines[paneKey]
	sameBase := hasBase && base.sid == sid && base.turnUUID == r.uuid && base.round < round

	recordBaseline := func() {
		if !hasBase || base.sid != sid || base.turnUUID != r.uuid {
			nb := tmuxTurnBaseline{sid: sid, turnUUID: r.uuid, round: round}
			m.turnBaselines[paneKey] = nb
			for peerID, peer := range w.sessions {
				if peerID == sessID || peer.tracker == nil || !sameTmuxTarget(ws, peer) {
					continue
				}
				pk := peerID + "\x00" + paneID
				if pb, ok := m.turnBaselines[pk]; !ok || pb.sid != sid || pb.turnUUID != r.uuid {
					m.turnBaselines[pk] = nb
				}
			}
			if len(m.turnBaselines) > maxBgTaken {
				for k := range m.turnBaselines {
					if k != paneKey && len(m.turnBaselines) > maxBgTaken {
						delete(m.turnBaselines, k)
					}
				}
			}
		}
	}

	if checkFail {
		if r.compactFailed != "" && r.compactFailAfter {
			fk := bgCompactFailKey(r.compactFailed, r.compactFailUUID, r.uuid)
			if fk != "" && !m.takenCompactFail.hasAny(scope, []string{fk}) {
				m.takenCompactFail.addAll(scope, []string{fk})
				if m.takenCompactFail.len() > maxBgTaken {
					m.takenCompactFail.prune(map[string]bool{scope: true}, maxBgTaken)
				}
				recordBaseline()
				return false, r.compactFailed
			}
			recordBaseline()
			return false, ""
		}
		if r.failed == "compact_failed" && !r.afterTurn {
			fk := bgCompactFailKey(r.failed, r.failedUUID, r.uuid)
			if fk != "" && !m.takenCompactFail.hasAny(scope, []string{fk}) {
				m.takenCompactFail.addAll(scope, []string{fk})
				if m.takenCompactFail.len() > maxBgTaken {
					m.takenCompactFail.prune(map[string]bool{scope: true}, maxBgTaken)
				}
				recordBaseline()
				return false, r.failed
			}
			recordBaseline()
			return false, ""
		}
	}

	if r.compactOnly && r.compactAfterTurn && sameBase {
		// bgCompactKeys(r) returns only the latest compaction segment's marker
		// UUIDs, so an earlier already-consumed compaction under the same
		// baseline does not block suppressing a subsequent compaction.
		keys := bgCompactKeys(r)
		if len(keys) > 0 && !m.takenCompact.hasAny(scope, keys) {
			m.takenCompact.addAll(scope, keys)
			if m.takenCompact.len() > maxBgTaken {
				m.takenCompact.prune(map[string]bool{scope: true}, maxBgTaken)
			}
			recordBaseline()
			return true, ""
		}
	}

	recordBaseline()
	return false, ""
}

func (m *tmuxWatchManager) add(sess *term.Session, h *store.Host) {
	if m == nil || sess == nil {
		return
	}
	key := tmuxHostKey{ownerID: sess.OwnerID, hostID: sess.HostID, hostConfig: sess.HostConfig}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	// Re-verify under m.mu that sess is still a live tmux session so a concurrent
	// fallback to plain shell (stopTmuxWatch) can never be missed.
	if sess.CurrentPersistence() != store.PersistTmux || !sessRunning(sess) {
		m.mu.Unlock()
		return
	}
	if m.hosts == nil {
		m.hosts = map[tmuxHostKey]*tmuxHostWatcher{}
		m.sessToHost = map[string]*tmuxHostWatcher{}
	}
	// If already tracked (e.g. duplicate call), ignore.
	if _, exists := m.sessToHost[sess.ID]; exists {
		m.mu.Unlock()
		return
	}
	w := m.hosts[key]
	startLoop := false
	var loopCtx context.Context
	if w == nil {
		var cancel context.CancelFunc
		loopCtx, cancel = context.WithCancel(context.Background())
		w = &tmuxHostWatcher{
			mgr:      m,
			key:      key,
			sessions: map[string]*tmuxWatchedSession{},
			cancel:   cancel,
			nudgeCh:  make(chan struct{}, 1),
		}
		m.hosts[key] = w
		startLoop = true
	}
	w.mu.Lock()
	if prev := w.sessions[sess.ID]; prev != nil {
		prev.stopInputNudgeLocked()
		prev.markRemoved()
	}
	tr := newTmuxSessionTracker()
	tr.exitedAgentsEnabled = m.s.exitedAgentsEnabled()
	ws := &tmuxWatchedSession{
		sess:    sess,
		host:    h,
		tracker: tr,
		removed: make(chan struct{}),
	}
	w.sessions[sess.ID] = ws
	w.mu.Unlock()
	m.sessToHost[sess.ID] = w
	m.mu.Unlock()

	if startLoop {
		go w.run(loopCtx)
	} else {
		w.nudge()
	}

	if fin := sess.Finished(); fin != nil {
		go func() {
			select {
			case <-fin:
				m.remove(sess)
			case <-ws.removed:
			}
		}()
	}
}

func (m *tmuxWatchManager) remove(sess *term.Session) {
	if m == nil || sess == nil {
		return
	}
	m.mu.Lock()
	w := m.sessToHost[sess.ID]
	if w == nil {
		m.mu.Unlock()
		return
	}
	delete(m.sessToHost, sess.ID)
	m.compactMu.Lock()
	if len(m.turnBaselines) > 0 {
		prefix := sess.ID + "\x00"
		for k := range m.turnBaselines {
			if strings.HasPrefix(k, prefix) {
				delete(m.turnBaselines, k)
			}
		}
	}
	m.compactMu.Unlock()
	w.mu.Lock()
	removed := w.sessions[sess.ID]
	delete(w.sessions, sess.ID)
	removed.stopInputNudgeLocked()
	removed.markRemoved()
	stillWatched := false
	if removed != nil && removed.tracker != nil && removed.tracker.sessionID != "" {
		for _, other := range w.sessions {
			if sameTmuxTarget(removed, other) {
				stillWatched = true
				break
			}
		}
	}
	empty := len(w.sessions) == 0
	var cancel context.CancelFunc
	if empty {
		cancel = w.cancel
		delete(m.hosts, w.key)
	}
	w.mu.Unlock()
	m.mu.Unlock()

	if cancel != nil {
		if m.s != nil {
			m.s.agentWorktrees.forgetSession(w.key.ownerID, w.key.hostID, w.worktreeWatcherID())
		}
		cancel()
	}
	if m.s != nil && !stillWatched {
		m.s.endSessionAlerts(sess)
	}
}

func (m *tmuxWatchManager) shutdown() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.closed = true
	cancels := make([]context.CancelFunc, 0, len(m.hosts))
	var forgetHosts []*tmuxHostWatcher
	for key, w := range m.hosts {
		w.mu.Lock()
		for id, ws := range w.sessions {
			ws.stopInputNudgeLocked()
			ws.markRemoved()
			delete(w.sessions, id)
		}
		if w.cancel != nil {
			cancels = append(cancels, w.cancel)
		}
		w.mu.Unlock()
		forgetHosts = append(forgetHosts, w)
		delete(m.hosts, key)
	}
	clear(m.sessToHost)
	m.mu.Unlock()
	if m.s != nil {
		for _, w := range forgetHosts {
			m.s.agentWorktrees.forgetSession(w.key.ownerID, w.key.hostID, w.worktreeWatcherID())
		}
	}
	for _, cancel := range cancels {
		cancel()
	}
}

func sameTmuxTarget(a, b *tmuxWatchedSession) bool {
	if a == nil || b == nil {
		return false
	}
	aid, asrv := sessionTmuxKey(a)
	bid, bsrv := sessionTmuxKey(b)
	if aid == "" || bid == "" || aid != bid {
		return false
	}
	if asrv != "" && bsrv != "" && asrv != bsrv {
		return false
	}
	return true
}

func sessionTmuxKey(ws *tmuxWatchedSession) (sessionID, serverPID string) {
	if ws == nil {
		return "", ""
	}
	if ws.sess != nil {
		sessionID = ws.sess.CurrentTmuxSessionID()
		serverPID, _ = ws.sess.CurrentTmuxServerIdentity()
	}
	if ws.tracker != nil {
		if sessionID == "" {
			sessionID = ws.tracker.sessionID
		}
		if serverPID == "" {
			serverPID = ws.tracker.serverPID
		}
	}
	return sessionID, serverPID
}

func (m *tmuxWatchManager) nudge(sessID string) {
	if m == nil || sessID == "" {
		return
	}
	m.mu.Lock()
	w := m.sessToHost[sessID]
	m.mu.Unlock()
	if w != nil {
		w.nudge()
	}
}

// nudgeForInput triggers a per-session throttled tmux scan nudge after the
// browser sends foreground-changing input (Enter, Ctrl+C/D/Z). Leading nudges
// fire immediately; additional inputs within the throttle window coalesce into
// a single trailing nudge so the final foreground state is always scanned
// without flooding SSH with commands.
func (m *tmuxWatchManager) nudgeForInput(sessID string) {
	if m == nil || sessID == "" {
		return
	}
	m.mu.Lock()
	w := m.sessToHost[sessID]
	m.mu.Unlock()
	if w != nil {
		w.nudgeForInput(sessID)
	}
}

func (w *tmuxHostWatcher) nudgeForInput(sessID string) {
	now := w.mgr.now()
	throttle := w.mgr.inputThrottle()
	fireNow := false

	w.mu.Lock()
	ws := w.sessions[sessID]
	if ws != nil && ws.sess != nil && sessRunning(ws.sess) {
		if ws.lastInputNudge.IsZero() || now.Sub(ws.lastInputNudge) >= throttle {
			ws.lastInputNudge = now
			ws.stopInputNudgeLocked()
			fireNow = true
		} else if !ws.inputNudgePending {
			ws.inputNudgePending = true
			wait := throttle - now.Sub(ws.lastInputNudge)
			ws.inputNudgeTimer = time.AfterFunc(wait, func() {
				fireTrailing := false
				w.mu.Lock()
				if cur := w.sessions[sessID]; cur == ws && ws.inputNudgePending {
					ws.inputNudgePending = false
					ws.inputNudgeTimer = nil
					if ws.sess != nil && sessRunning(ws.sess) {
						ws.lastInputNudge = w.mgr.now()
						fireTrailing = true
					}
				}
				w.mu.Unlock()
				if fireTrailing {
					w.nudge()
				}
			})
		}
	}
	w.mu.Unlock()

	if fireNow {
		w.nudge()
	}
}

func (w *tmuxHostWatcher) worktreeWatcherID() string {
	return fmt.Sprintf("tmux:%d:%d:%s", w.key.ownerID, w.key.hostID, w.key.hostConfig)
}

func (w *tmuxHostWatcher) refreshWorktrees() {
	if w == nil || w.mgr == nil || w.mgr.s == nil {
		return
	}
	lookup := func(cwd string) *agentWorktree {
		return w.mgr.s.agentWorktrees.lookup(w.key.ownerID, w.key.hostID, cwd)
	}
	type pubJob struct {
		ws  *tmuxWatchedSession
		seq uint64
		b   []byte
	}
	var jobs []pubJob
	w.mu.Lock()
	for _, ws := range w.sessions {
		if ws.sess == nil || !sessRunning(ws.sess) || ws.sess.CurrentPersistence() != store.PersistTmux || ws.tracker == nil {
			continue
		}
		if b, changed := ws.tracker.refreshWorktreesLocked(lookup); changed && len(b) > 0 {
			ws.metaSeq++
			jobs = append(jobs, pubJob{ws: ws, seq: ws.metaSeq, b: b})
		}
	}
	w.mu.Unlock()
	events := w.mgr.s.events
	for _, j := range jobs {
		j.ws.publishMeta(j.seq, j.b, events)
	}
}

func (w *tmuxHostWatcher) nudge() {
	select {
	case w.nudgeCh <- struct{}{}:
	default:
	}
}

// peerSessionIDs returns all live Corral session IDs on the same host watcher
// attached to the same physical tmux session (always including sessID when tracked).
func (m *tmuxWatchManager) peerSessionIDs(sessID string) []string {
	if m == nil || sessID == "" {
		return nil
	}
	m.mu.Lock()
	w := m.sessToHost[sessID]
	m.mu.Unlock()
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	ws := w.sessions[sessID]
	if ws == nil {
		return nil
	}
	peers := []string{sessID}
	for id, other := range w.sessions {
		if id == sessID {
			continue
		}
		if sameTmuxTarget(ws, other) {
			peers = append(peers, id)
		}
	}
	return peers
}

// serverIdentityOf returns the tracked tmux server PID (and owner/host IDs) for
// sessID, if known.
func (m *tmuxWatchManager) serverIdentityOf(sessID string) (ownerID, hostID int64, serverPID string, ok bool) {
	if m == nil || sessID == "" {
		return 0, 0, "", false
	}
	m.mu.Lock()
	w := m.sessToHost[sessID]
	m.mu.Unlock()
	if w == nil {
		return 0, 0, "", false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	ws := w.sessions[sessID]
	if ws == nil {
		return 0, 0, "", false
	}
	_, srv := sessionTmuxKey(ws)
	if srv == "" {
		return w.key.ownerID, w.key.hostID, "", false
	}
	return w.key.ownerID, w.key.hostID, srv, true
}

// paneInfo returns the tracked status and window label for (sessID, paneID).
func (m *tmuxWatchManager) paneInfo(sessID, paneID string) (status, windowLabel string, ok bool) {
	if m == nil || sessID == "" || paneID == "" {
		return "", "", false
	}
	m.mu.Lock()
	w := m.sessToHost[sessID]
	m.mu.Unlock()
	if w == nil {
		return "", "", false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	ws := w.sessions[sessID]
	if ws == nil || ws.tracker == nil {
		return "", "", false
	}
	ps := ws.tracker.panes[paneID]
	if ps == nil {
		return "", "", false
	}
	return ps.status, ps.lastWindow, true
}

// shows reports whether pane is visibly shown in the focused window of the
// watched tmux session (respecting zoom; returns true when unknown, matching
// herdrSockets.shows).
func (m *tmuxWatchManager) shows(sessID, paneID string) bool {
	if m == nil || sessID == "" {
		return true
	}
	m.mu.Lock()
	w := m.sessToHost[sessID]
	m.mu.Unlock()
	if w == nil {
		return true
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	ws := w.sessions[sessID]
	if ws == nil || ws.tracker == nil || len(ws.tracker.inView) == 0 {
		return true
	}
	return ws.tracker.inView[paneID]
}

// waitingCount returns the deduplicated number of blocked tmux panes for userID.
func (m *tmuxWatchManager) waitingCount(userID int64) int {
	if m == nil || userID <= 0 {
		return 0
	}
	m.mu.Lock()
	var watchers []*tmuxHostWatcher
	for k, w := range m.hosts {
		if k.ownerID == userID {
			watchers = append(watchers, w)
		}
	}
	m.mu.Unlock()

	seen := map[string]struct{}{}
	for _, w := range watchers {
		w.mu.Lock()
		for _, ws := range w.sessions {
			if ws.tracker == nil || ws.tracker.lastSummary == nil || ws.tracker.lastSummary.Lost {
				continue
			}
			for paneID, ps := range ws.tracker.panes {
				if ps.status == herdr.StatusBlocked {
					k := fmt.Sprintf("%d\x00%s\x00%s", w.key.hostID, ps.serverPID, paneID)
					seen[k] = struct{}{}
				}
			}
		}
		w.mu.Unlock()
	}
	return len(seen)
}

// currentRound returns the current round, status, and turn start time for a
// watched tmux pane (used by onHerdrTransition's still/moved closures and
// notify_gate.go).
func (m *tmuxWatchManager) currentRound(sessID, paneID string) (round int64, status string, turnStart time.Time, ok bool) {
	if m == nil || sessID == "" || paneID == "" {
		return 0, "", time.Time{}, false
	}
	m.mu.Lock()
	w := m.sessToHost[sessID]
	m.mu.Unlock()
	if w == nil {
		return 0, "", time.Time{}, false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	ws := w.sessions[sessID]
	if ws == nil || ws.tracker == nil {
		return 0, "", time.Time{}, false
	}
	ps := ws.tracker.panes[paneID]
	if ps == nil {
		return 0, "", time.Time{}, false
	}
	var ts time.Time
	if ps.turnStart > 0 {
		ts = time.UnixMilli(ps.turnStart)
	}
	return ps.round, ps.status, ts, true
}

// isSuppressed reports whether pane's round has been suppressed (interrupted or
// startup-suppressed) on this tmux watcher.
func (m *tmuxWatchManager) isSuppressed(sessID, paneID string, round int64) bool {
	if m == nil || sessID == "" || paneID == "" || round <= 0 {
		return false
	}
	m.mu.Lock()
	w := m.sessToHost[sessID]
	m.mu.Unlock()
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	ws := w.sessions[sessID]
	if ws == nil || ws.tracker == nil {
		return false
	}
	ps := ws.tracker.panes[paneID]
	return ps != nil && ps.suppressedRound == round
}

// paneSummaryInfo returns the last published tmuxSummary herdrAgent entry and
// hostShort for (sessID, paneID) so server-side notifications compute the exact
// same row title as the frontend agent list (thread_title / bare_title / cwd).
func (m *tmuxWatchManager) paneSummaryInfo(sessID, paneID string) (herdrAgent, string, bool) {
	if m == nil || sessID == "" || paneID == "" {
		return herdrAgent{}, "", false
	}
	m.mu.Lock()
	w := m.sessToHost[sessID]
	m.mu.Unlock()
	if w == nil {
		return herdrAgent{}, "", false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	ws := w.sessions[sessID]
	if ws == nil || ws.tracker == nil || ws.tracker.lastSummary == nil {
		return herdrAgent{}, "", false
	}
	sum := ws.tracker.lastSummary
	for _, grp := range sum.Workspaces {
		for _, a := range grp.Agents {
			if a.PaneID == paneID {
				return a, sum.HostShort, true
			}
		}
	}
	return herdrAgent{}, sum.HostShort, false
}

// markInterruptedRound is called exclusively from Server.mayMarkRoundInterrupted
// in notify_gate.go. It mirrors seenRounds.markInterruptedRound for tmux panes
// and propagates across peer sessions attached to the same tmux session.
func (m *tmuxWatchManager) markInterruptedRound(sessID, paneID string, round int64, armNext bool) bool {
	if m == nil || sessID == "" || paneID == "" || round <= 0 {
		return false
	}
	m.mu.Lock()
	w := m.sessToHost[sessID]
	m.mu.Unlock()
	if w == nil {
		return false
	}
	now := m.now()
	type pubJob struct {
		ws  *tmuxWatchedSession
		seq uint64
		b   []byte
	}
	var jobs []pubJob
	w.mu.Lock()
	ws := w.sessions[sessID]
	if ws == nil || ws.tracker == nil {
		w.mu.Unlock()
		return false
	}
	b, changed, ok := ws.tracker.markInterruptedLocked(paneID, round, armNext, now)
	if !ok {
		w.mu.Unlock()
		return false
	}
	if changed && len(b) > 0 {
		ws.metaSeq++
		jobs = append(jobs, pubJob{ws: ws, seq: ws.metaSeq, b: b})
	}
	for id, peer := range w.sessions {
		if id == sessID || peer.tracker == nil || !sameTmuxTarget(ws, peer) {
			continue
		}
		if pb, pchanged, _ := peer.tracker.markInterruptedLocked(paneID, round, armNext, now); pchanged && len(pb) > 0 {
			peer.metaSeq++
			jobs = append(jobs, pubJob{ws: peer, seq: peer.metaSeq, b: pb})
		}
	}
	w.mu.Unlock()
	var events *eventHub
	if m.s != nil {
		events = m.s.events
	}
	for _, j := range jobs {
		j.ws.publishMeta(j.seq, j.b, events)
	}
	return true
}

// suppressDoneRound is called exclusively from Server.maySuppressDone in
// notify_gate.go. It mirrors seenRounds.suppressDoneRound for tmux panes.
func (m *tmuxWatchManager) suppressDoneRound(sessID, paneID string, round int64) bool {
	if m == nil || sessID == "" || paneID == "" || round <= 0 {
		return false
	}
	m.mu.Lock()
	w := m.sessToHost[sessID]
	m.mu.Unlock()
	if w == nil {
		return false
	}
	type pubJob struct {
		ws  *tmuxWatchedSession
		seq uint64
		b   []byte
	}
	var jobs []pubJob
	w.mu.Lock()
	ws := w.sessions[sessID]
	if ws == nil || ws.tracker == nil {
		w.mu.Unlock()
		return false
	}
	b, changed, ok := ws.tracker.suppressDoneLocked(paneID, round)
	if !ok {
		w.mu.Unlock()
		return false
	}
	if changed && len(b) > 0 {
		ws.metaSeq++
		jobs = append(jobs, pubJob{ws: ws, seq: ws.metaSeq, b: b})
	}
	for id, peer := range w.sessions {
		if id == sessID || peer.tracker == nil || !sameTmuxTarget(ws, peer) {
			continue
		}
		if pb, pchanged, _ := peer.tracker.suppressDoneLocked(paneID, round); pchanged && len(pb) > 0 {
			peer.metaSeq++
			jobs = append(jobs, pubJob{ws: peer, seq: peer.metaSeq, b: pb})
		}
	}
	w.mu.Unlock()
	var events *eventHub
	if m.s != nil {
		events = m.s.events
	}
	for _, j := range jobs {
		j.ws.publishMeta(j.seq, j.b, events)
	}
	return true
}

// clearSuppress clears any armed interrupt suppression and interrupted badge on
// (sessID, paneID) and all peer sessions attached to the same tmux session.
func (m *tmuxWatchManager) clearSuppress(sessID, paneID string) {
	if m == nil || sessID == "" || paneID == "" {
		return
	}
	m.mu.Lock()
	w := m.sessToHost[sessID]
	m.mu.Unlock()
	if w == nil {
		return
	}
	type pubJob struct {
		ws  *tmuxWatchedSession
		seq uint64
		b   []byte
	}
	var jobs []pubJob
	w.mu.Lock()
	ws := w.sessions[sessID]
	if ws != nil && ws.tracker != nil {
		if b, changed := ws.tracker.clearSuppressLocked(paneID); changed && len(b) > 0 {
			ws.metaSeq++
			jobs = append(jobs, pubJob{ws: ws, seq: ws.metaSeq, b: b})
		}
		for id, peer := range w.sessions {
			if id == sessID || peer.tracker == nil || !sameTmuxTarget(ws, peer) {
				continue
			}
			if pb, pchanged := peer.tracker.clearSuppressLocked(paneID); pchanged && len(pb) > 0 {
				peer.metaSeq++
				jobs = append(jobs, pubJob{ws: peer, seq: peer.metaSeq, b: pb})
			}
		}
	}
	w.mu.Unlock()
	var events *eventHub
	if m.s != nil {
		events = m.s.events
	}
	for _, j := range jobs {
		j.ws.publishMeta(j.seq, j.b, events)
	}
}

// markSeen marks a "done" tmux pane as seen (→ idle) when the user views its
// conversation on the Agents page, persists the mark in agent_seen, propagates
// across peer sessions, and publishes monotonically so an older scan cannot
// overwrite idle with done.
func (m *tmuxWatchManager) markSeen(sess *term.Session, paneID string) {
	_, _ = m.markSeenInternal(context.Background(), sess, paneID, 0, "", false)
}

// markSeenRound marks a specific "done" round of a tmux pane as seen (called by
// POST /api/sessions/{id}/herdr/panes/{pane}/seen). Returns (true, nil) when the
// matching done round was recorded and cleared, (false, nil) when the round is
// no longer current/done, or (false, err) when persistence failed.
func (m *tmuxWatchManager) markSeenRound(ctx context.Context, sess *term.Session, paneID string, round int64, session string) (bool, error) {
	if round <= 0 {
		return false, nil
	}
	return m.markSeenInternal(ctx, sess, paneID, round, session, true)
}

func (m *tmuxWatchManager) markSeenInternal(ctx context.Context, sess *term.Session, paneID string, round int64, session string, requireRound bool) (bool, error) {
	if m == nil || sess == nil || paneID == "" {
		return false, nil
	}
	m.mu.Lock()
	w := m.sessToHost[sess.ID]
	m.mu.Unlock()
	if w == nil {
		return false, nil
	}
	now := m.now()

	w.mu.Lock()
	ws := w.sessions[sess.ID]
	if ws == nil || ws.tracker == nil {
		w.mu.Unlock()
		return false, nil
	}
	st := ws.tracker.panes[paneID]
	var ex *tmuxExitedAgent
	if ws.tracker.exitedAgentsEnabled {
		ex = ws.tracker.exited[paneID]
	}
	if st == nil && ex == nil {
		w.mu.Unlock()
		return false, nil
	}
	if st == nil && ex != nil {
		if ex.status != herdr.StatusDone || ex.seenRound >= ex.round {
			w.mu.Unlock()
			return false, nil
		}
		if requireRound && (ex.round != round || ex.sid != session) {
			w.mu.Unlock()
			return false, nil
		}
		type pubJob struct {
			ws  *tmuxWatchedSession
			seq uint64
			b   []byte
		}
		var jobs []pubJob
		if b, changed := ws.tracker.markSeen(paneID); changed && len(b) > 0 {
			ws.metaSeq++
			jobs = append(jobs, pubJob{ws: ws, seq: ws.metaSeq, b: b})
		}
		for id, peer := range w.sessions {
			if id == sess.ID || peer.tracker == nil || !sameTmuxTarget(ws, peer) {
				continue
			}
			if pb, pchanged := peer.tracker.markSeen(paneID); pchanged && len(pb) > 0 {
				peer.metaSeq++
				jobs = append(jobs, pubJob{ws: peer, seq: peer.metaSeq, b: pb})
			}
		}
		w.mu.Unlock()
		var events *eventHub
		if m.s != nil {
			events = m.s.events
		}
		for _, j := range jobs {
			j.ws.publishMeta(j.seq, j.b, events)
		}
		return true, nil
	}
	serverPID := st.serverPID
	if serverPID == "" {
		serverPID = ws.tracker.serverPID
	}
	socketPath := ws.tracker.socketPath
	if socketPath == "" {
		_, socketPath = sess.CurrentTmuxServerIdentity()
	}
	serverKey := tmuxSeenServerKey(w.key.hostConfig, socketPath, serverPID)
	hasInFlightUnread := w.inFlightUnread != nil && w.inFlightUnread[serverKey][paneID] > 0
	if !hasInFlightUnread && (st.status != herdr.StatusDone || st.seenRound >= st.round) {
		w.mu.Unlock()
		return false, nil
	}
	if requireRound && (st.round != round || st.sid != session) {
		w.mu.Unlock()
		return false, nil
	}
	targetRound := st.round
	targetSID := st.sid
	ver := w.nextSeenVersionLocked(serverKey, paneID)
	seenRec := store.AgentSeen{
		Session: st.sid,
		At:      now.UnixMilli(),
		Mark:    tmuxSeenMark(st.occupantID, st.lastWrote, st.codexTurnMark),
		Unread:  false,
		Version: ver,
	}
	ownerID, hostID := sess.OwnerID, sess.HostID
	w.mu.Unlock()

	if m.s != nil && m.s.store != nil && ownerID > 0 && hostID > 0 && serverPID != "" {
		kctx, kcancel := context.WithTimeout(ctx, 3*time.Second)
		err := m.s.store.SetAgentSeen(kctx, ownerID, hostID, serverKey, paneID, seenRec)
		kcancel()
		if err != nil {
			if m.s.log != nil {
				m.s.log.Warn("tmux agent seen not kept", "err", err)
			}
			return false, err
		}
	}

	type pubJob struct {
		ws  *tmuxWatchedSession
		seq uint64
		b   []byte
	}
	var jobs []pubJob
	w.mu.Lock()
	if w.seenVer != nil && w.seenVer[serverKey][paneID] != ver {
		w.mu.Unlock()
		return false, nil
	}
	if serverPID != "" {
		if w.priorSeen == nil {
			w.priorSeen = map[string]map[string]store.AgentSeen{}
		}
		if w.priorSeen[serverKey] == nil {
			w.priorSeen[serverKey] = map[string]store.AgentSeen{}
		}
		if cur, exists := w.priorSeen[serverKey][paneID]; !exists || seenRec.Version >= cur.Version {
			w.priorSeen[serverKey][paneID] = seenRec
		}
	}
	ws = w.sessions[sess.ID]
	if ws == nil || ws.tracker == nil {
		w.mu.Unlock()
		return false, nil
	}
	st = ws.tracker.panes[paneID]
	if st == nil || st.status != herdr.StatusDone || st.round != targetRound || st.sid != targetSID {
		w.mu.Unlock()
		return false, nil
	}
	if b, changed := ws.tracker.markSeen(paneID); changed && len(b) > 0 {
		ws.metaSeq++
		jobs = append(jobs, pubJob{ws: ws, seq: ws.metaSeq, b: b})
	}
	for id, peer := range w.sessions {
		if id == sess.ID || peer.tracker == nil || !sameTmuxTarget(ws, peer) {
			continue
		}
		if pb, pchanged := peer.tracker.markSeen(paneID); pchanged && len(pb) > 0 {
			peer.metaSeq++
			jobs = append(jobs, pubJob{ws: peer, seq: peer.metaSeq, b: pb})
		}
	}
	w.mu.Unlock()
	var events *eventHub
	if m.s != nil {
		events = m.s.events
	}
	for _, j := range jobs {
		j.ws.publishMeta(j.seq, j.b, events)
	}
	return true, nil
}

// markUnread explicitly marks a completed/idle tmux pane as unread for this
// user, persists the unread flag in SQLite, and broadcasts the updated summary
// to all connected devices.
func (m *tmuxWatchManager) markUnread(ctx context.Context, sess *term.Session, paneID, session string) (bool, error) {
	if m == nil || sess == nil || paneID == "" {
		return false, nil
	}
	m.mu.Lock()
	w := m.sessToHost[sess.ID]
	m.mu.Unlock()
	if w == nil {
		return false, nil
	}
	now := m.now()

	w.mu.Lock()
	ws := w.sessions[sess.ID]
	if ws == nil || ws.tracker == nil {
		w.mu.Unlock()
		return false, nil
	}
	st := ws.tracker.panes[paneID]
	if st == nil || (st.status != herdr.StatusIdle && st.status != herdr.StatusDone) {
		w.mu.Unlock()
		return false, nil
	}
	if session != "" && st.sid != "" && st.sid != session {
		w.mu.Unlock()
		return false, nil
	}
	targetSID := st.sid
	serverPID := st.serverPID
	if serverPID == "" {
		serverPID = ws.tracker.serverPID
	}
	socketPath := ws.tracker.socketPath
	if socketPath == "" {
		_, socketPath = sess.CurrentTmuxServerIdentity()
	}
	serverKey := tmuxSeenServerKey(w.key.hostConfig, socketPath, serverPID)
	atMs := now.UnixMilli()
	if cur, exists := w.priorSeen[serverKey][paneID]; exists && cur.At >= atMs {
		atMs = cur.At + 1
	}
	ver := w.nextSeenVersionLocked(serverKey, paneID)
	if w.inFlightUnread == nil {
		w.inFlightUnread = map[string]map[string]int64{}
	}
	if w.inFlightUnread[serverKey] == nil {
		w.inFlightUnread[serverKey] = map[string]int64{}
	}
	w.inFlightUnread[serverKey][paneID] = ver
	unreadRec := store.AgentSeen{
		Session: st.sid,
		At:      atMs,
		Mark:    tmuxSeenMark(st.occupantID, st.lastWrote, st.codexTurnMark),
		Unread:  true,
		Version: ver,
	}
	ownerID, hostID := sess.OwnerID, sess.HostID
	w.mu.Unlock()

	if m.s != nil && m.s.store != nil && ownerID > 0 && hostID > 0 && serverPID != "" {
		kctx, kcancel := context.WithTimeout(ctx, 3*time.Second)
		err := m.s.store.SetAgentUnread(kctx, ownerID, hostID, serverKey, paneID, unreadRec)
		kcancel()
		if err != nil {
			w.mu.Lock()
			if w.inFlightUnread != nil && w.inFlightUnread[serverKey][paneID] == ver {
				delete(w.inFlightUnread[serverKey], paneID)
			}
			w.mu.Unlock()
			if m.s.log != nil {
				m.s.log.Warn("tmux agent unread not kept", "err", err)
			}
			return false, err
		}
	}

	type pubJob struct {
		ws  *tmuxWatchedSession
		seq uint64
		b   []byte
	}
	var jobs []pubJob
	w.mu.Lock()
	if w.inFlightUnread != nil && w.inFlightUnread[serverKey][paneID] == ver {
		delete(w.inFlightUnread[serverKey], paneID)
	}
	if w.seenVer != nil && w.seenVer[serverKey][paneID] != ver {
		w.mu.Unlock()
		return false, nil
	}
	if serverPID != "" {
		if w.priorSeen == nil {
			w.priorSeen = map[string]map[string]store.AgentSeen{}
		}
		if w.priorSeen[serverKey] == nil {
			w.priorSeen[serverKey] = map[string]store.AgentSeen{}
		}
		if cur, exists := w.priorSeen[serverKey][paneID]; !exists || unreadRec.Version >= cur.Version {
			w.priorSeen[serverKey][paneID] = unreadRec
		}
	}
	ws = w.sessions[sess.ID]
	if ws == nil || ws.tracker == nil {
		w.mu.Unlock()
		return false, nil
	}
	st = ws.tracker.panes[paneID]
	if st == nil || (st.status != herdr.StatusIdle && st.status != herdr.StatusDone) || st.sid != targetSID {
		w.mu.Unlock()
		return false, nil
	}
	if b, changed := ws.tracker.markUnread(paneID); changed && len(b) > 0 {
		ws.metaSeq++
		jobs = append(jobs, pubJob{ws: ws, seq: ws.metaSeq, b: b})
	}
	for id, peer := range w.sessions {
		if id == sess.ID || peer.tracker == nil || !sameTmuxTarget(ws, peer) {
			continue
		}
		if pb, pchanged := peer.tracker.markUnread(paneID); pchanged && len(pb) > 0 {
			peer.metaSeq++
			jobs = append(jobs, pubJob{ws: peer, seq: peer.metaSeq, b: pb})
		}
	}
	w.mu.Unlock()
	var events *eventHub
	if m.s != nil {
		events = m.s.events
	}
	for _, j := range jobs {
		j.ws.publishMeta(j.seq, j.b, events)
	}
	return true, nil
}

// noteConvoStatus feeds live conversation status (waiting/busy/idle) back into
// the tmux watcher so sidebar and open conversation stay aligned.
func (m *tmuxWatchManager) noteConvoStatus(sess *term.Session, paneID string, pid, start int64, status, waitingFor string) {
	if m == nil || sess == nil || paneID == "" || pid <= 0 || start <= 0 || status == "" {
		return
	}
	m.mu.Lock()
	w := m.sessToHost[sess.ID]
	m.mu.Unlock()
	if w == nil {
		return
	}
	now := m.now()
	w.mu.Lock()
	ws := w.sessions[sess.ID]
	flipped := false
	if ws != nil && ws.tracker != nil {
		flipped = ws.tracker.noteConvoStatus(paneID, pid, start, status, waitingFor, now)
		for id, peer := range w.sessions {
			if id == sess.ID || peer.tracker == nil || !sameTmuxTarget(ws, peer) {
				continue
			}
			if peer.tracker.noteConvoStatus(paneID, pid, start, status, waitingFor, now) {
				flipped = true
			}
		}
	}
	w.mu.Unlock()
	// (A question answered, or one just put: the sidebar and the composer's
	// "answer it first" follow now, not at the next scan up to 5s on.)
	if flipped {
		w.nudge()
	}
}

type tmuxPaneCacheState int

const (
	tmuxCacheMiss tmuxPaneCacheState = iota
	tmuxCacheHit
	tmuxCacheForbidden
)

// recentPane returns a cached pane record and immutable located snapshot if the
// host watcher scanned within maxAge and confirms paneID belongs to sess's
// bound tmux server identity and session_id. If paneID exists in another tmux
// session on the same server in the fresh snapshot, it returns tmuxCacheForbidden.
func (m *tmuxWatchManager) recentPane(sess *term.Session, paneID string, maxAge time.Duration) (tmuxPaneRecord, convoLocated, time.Time, tmuxPaneCacheState) {
	if m == nil || sess == nil || paneID == "" {
		return tmuxPaneRecord{}, convoLocated{}, time.Time{}, tmuxCacheMiss
	}
	m.mu.Lock()
	w := m.sessToHost[sess.ID]
	m.mu.Unlock()
	if w == nil {
		return tmuxPaneRecord{}, convoLocated{}, time.Time{}, tmuxCacheMiss
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.lastSnapAt.IsZero() {
		return tmuxPaneRecord{}, convoLocated{}, time.Time{}, tmuxCacheMiss
	}
	snapAt := w.lastSnapBegan
	if snapAt.IsZero() {
		snapAt = w.lastSnapAt
	}
	if m.now().Sub(snapAt) > maxAge {
		return tmuxPaneRecord{}, convoLocated{}, time.Time{}, tmuxCacheMiss
	}
	ws := w.sessions[sess.ID]
	if ws == nil || ws.tracker == nil || ws.tracker.serverLost {
		return tmuxPaneRecord{}, convoLocated{}, time.Time{}, tmuxCacheMiss
	}
	boundID, boundSrv := sessionTmuxKey(ws)
	_, boundSock := sess.CurrentTmuxServerIdentity()
	if boundSock == "" {
		boundSock = ws.tracker.socketPath
	}
	if boundID == "" {
		return tmuxPaneRecord{}, convoLocated{}, time.Time{}, tmuxCacheMiss
	}
	for _, p := range w.lastPanes {
		if boundSrv != "" && p.ServerPID != boundSrv {
			continue
		}
		if boundSock != "" && p.SocketPath != boundSock {
			continue
		}
		if p.PaneID == paneID {
			if p.SessionID != boundID {
				return tmuxPaneRecord{}, convoLocated{}, time.Time{}, tmuxCacheForbidden
			}
			return p, w.lastLocated, w.lastSnapAt, tmuxCacheHit
		}
	}
	return tmuxPaneRecord{}, convoLocated{}, time.Time{}, tmuxCacheMiss
}

func (w *tmuxHostWatcher) hasBoundSession() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, ws := range w.sessions {
		if ws.sess != nil && ws.sess.CurrentTmuxSessionID() != "" {
			return true
		}
	}
	return false
}

func (w *tmuxHostWatcher) run(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	// Run an immediate initial scan when attach already resolved session_id;
	// if attach-time tmux probing could not resolve session_id (e.g. tmux not
	// on aux PATH), wait one interval before polling.
	if w.hasBoundSession() {
		w.scanOnce(ctx)
	}
	for {
		interval := w.nextInterval()
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
			w.scanOnce(ctx)
		case <-w.nudgeCh:
			timer.Stop()
			// Coalesce bursts of actions (e.g. send + reply) within debounce window.
			deb := time.NewTimer(w.mgr.debounce())
			select {
			case <-ctx.Done():
				deb.Stop()
				return
			case <-deb.C:
			}
			// Drain any extra nudge queued during debounce.
			select {
			case <-w.nudgeCh:
			default:
			}
			w.scanOnce(ctx)
		}
	}
}

func (w *tmuxHostWatcher) nextInterval() time.Duration {
	w.mu.Lock()
	hasActive := false
	failCount := w.failCount
	sessIDs := make([]string, 0, len(w.sessions))
	for id, ws := range w.sessions {
		sessIDs = append(sessIDs, id)
		if ws.tracker != nil && ws.tracker.hasActivePane() {
			hasActive = true
		}
	}
	w.mu.Unlock()

	online := false
	if w.mgr != nil && w.mgr.s != nil {
		if w.mgr.s.events != nil && w.mgr.s.events.HasFocusedFrontend(w.key.ownerID) {
			online = true
		} else {
			for _, id := range sessIDs {
				if w.mgr.s.vis.watched(id) {
					online = true
					break
				}
			}
		}
	}
	base := tmuxPollInterval(hasActive, online)
	if failCount > 0 {
		shift := failCount
		if shift > 3 {
			shift = 3
		}
		backed := base << shift
		if backed > tmuxFailBackoffMax {
			backed = tmuxFailBackoffMax
		}
		return backed
	}
	return base
}

func (w *tmuxHostWatcher) pickClientAndSocket() (*ssh.Client, *term.Session, string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	ids := make([]string, 0, len(w.sessions))
	for id := range w.sessions {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var pickedClient *ssh.Client
	var pickedSess *term.Session
	var runtimeSock string
	for _, id := range ids {
		ws := w.sessions[id]
		if ws.sess == nil || !sessRunning(ws.sess) {
			continue
		}
		if pickedSess == nil {
			pickedSess = ws.sess
		}
		if pickedClient == nil && ws.sess.Client() != nil {
			pickedClient = ws.sess.Client()
			pickedSess = ws.sess
		}
		if runtimeSock == "" {
			_, s := ws.sess.CurrentTmuxServerIdentity()
			if s != "" && isValidTmuxSocket(s) {
				runtimeSock = s
			}
		}
	}
	// Always use the watched sessions' own recorded socket ("" = default);
	// never fall back to ws.host.TmuxSocket, which may have been edited later.
	sock := runtimeSock
	if sock == "" && pickedSess != nil {
		sock = pickedSess.CurrentTmuxSocket()
	}
	return pickedClient, pickedSess, sock
}

func (w *tmuxHostWatcher) scanOnce(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	client, sampleSess, sock := w.pickClientAndSocket()
	if client == nil && (w.mgr == nil || w.mgr.scanFn == nil) {
		return
	}
	began := w.mgr.now()
	w.mu.Lock()
	beganInputSeqs := make(map[string]uint64, len(w.sessions))
	for id, ws := range w.sessions {
		if ws.sess != nil {
			beganInputSeqs[id] = ws.sess.ForegroundInputSeq()
		}
	}
	w.mu.Unlock()
	exitsOn := w.mgr != nil && w.mgr.s.exitedAgentsEnabled()
	cmd := convoLocateTmuxAllWithSocketAndExits(sock, exitsOn)
	rctx, cancel := context.WithTimeout(ctx, tmuxScanTimeout)
	var out []byte
	var err error
	if w.mgr != nil && w.mgr.scanFn != nil {
		out, err = w.mgr.scanFn(rctx, client)
	} else {
		var res sshx.ExecResult
		res, err = sshx.Exec(rctx, client, cmd, tmuxWatchMaxOutput, sshx.ExecOptions{Interactive: false, AwaitSlot: 0})
		out = res.Out
	}
	cancel()
	if ctx.Err() != nil {
		return
	}
	now := w.mgr.now()
	if err != nil {
		if errors.Is(err, sshx.ErrBusy) {
			// Low-priority non-interactive backoff: yield to interactive requests.
			return
		}
		w.handleFailure(now)
		return
	}
	if len(out) >= tmuxWatchMaxOutput {
		w.handleFailure(now)
		return
	}

	located := parseConvoLocate(string(out))
	if located.tmuxPanesErr != "" || !located.hasTmuxPanes || len(located.tmuxPanesRaw) >= tmuxListPanesMaxBytes {
		w.handleFailure(now)
		return
	}
	var panes []tmuxPaneRecord
	if exitsOn {
		panes = parseTmuxListPanesWithDead(located.tmuxPanesRaw)
	} else {
		panes = parseTmuxListPanes(located.tmuxPanesRaw)
	}
	w.mu.Lock()
	prevNonEmpty := len(w.lastPanes) > 0
	w.mu.Unlock()
	if len(panes) == 0 && (prevNonEmpty || strings.TrimSpace(located.tmuxPanesRaw) != "") {
		// Truncated/corrupted/empty list-panes after a non-empty snapshot must
		// NOT be treated as a valid empty snapshot (no false gone/retractions).
		w.handleFailure(now)
		return
	}

	// Share the valid full-host scan with conversation locate callers on this host.
	if w.mgr != nil && w.mgr.s != nil && sampleSess != nil {
		w.mgr.s.convoScans.seed(sampleSess, cmd, out, now, began)
		if cfgSock := sampleSess.CurrentTmuxSocket(); cfgSock != sock {
			w.mgr.s.convoScans.seed(sampleSess, convoLocateTmuxAllWithSocketAndExits(cfgSock, exitsOn), out, now, began)
		}
		for _, proc := range located.procs {
			if proc.agent == "opencode" && proc.ocService {
				w.mgr.s.nudgeOpenCodeBridge(sampleSess.OwnerID, sampleSess.HostID)
				break
			}
		}
	}

	matched := matchTmuxPaneProcs(panes, located.procs)
	hostNow := located.now()

	// Lazily load persisted agent_seen rows for any tmux server seen in this scan
	// before applying transitions, so turns already viewed before a gateway restart
	// never revert to "done".
	if w.mgr != nil && w.mgr.s != nil && w.mgr.s.store != nil && w.key.ownerID > 0 && w.key.hostID > 0 {
		var toLoad []string
		seenKeys := map[string]bool{}
		w.mu.Lock()
		for _, p := range panes {
			if p.ServerPID == "" {
				continue
			}
			sk := tmuxSeenServerKey(w.key.hostConfig, p.SocketPath, p.ServerPID)
			if !seenKeys[sk] && !w.loadedSeenKeys[sk] {
				seenKeys[sk] = true
				toLoad = append(toLoad, sk)
			}
		}
		w.mu.Unlock()
		for _, sk := range toLoad {
			kctx, kcancel := context.WithTimeout(ctx, 3*time.Second)
			loaded, lerr := w.mgr.s.store.AgentsSeen(kctx, w.key.ownerID, w.key.hostID, sk, now.Add(-seenKeptFor).UnixMilli())
			kcancel()
			if lerr != nil {
				if w.mgr.s.log != nil {
					w.mgr.s.log.Warn("tmux agents seen not read", "err", lerr)
				}
				continue
			}
			w.mu.Lock()
			if w.loadedSeenKeys == nil {
				w.loadedSeenKeys = map[string]bool{}
			}
			if w.priorSeen == nil {
				w.priorSeen = map[string]map[string]store.AgentSeen{}
			}
			dst := w.priorSeen[sk]
			if dst == nil {
				dst = map[string]store.AgentSeen{}
				w.priorSeen[sk] = dst
			}
			for paneID, rec := range loaded {
				if cur, exists := dst[paneID]; !exists || rec.At > cur.At {
					dst[paneID] = rec
				}
			}
			w.loadedSeenKeys[sk] = true
			w.mu.Unlock()
		}
	}

	type publishItem struct {
		ws              *tmuxWatchedSession
		seq             uint64
		bytes           []byte
		publish         bool
		changed         bool
		cwds            []string
		transitions     []tmuxTransitionEvent
		relocPanes      []string
		gonePanes       []string
		boundID         string
		boundServerPID  string
		boundSocketPath string
		resolvedName    string
		serverLost      bool
	}

	var lookupWorktree func(cwd string) *agentWorktree
	if w.mgr != nil && w.mgr.s != nil {
		lookupWorktree = func(cwd string) *agentWorktree {
			return w.mgr.s.agentWorktrees.lookup(w.key.ownerID, w.key.hostID, cwd)
		}
	}

	w.mu.Lock()
	w.failCount = 0
	w.firstFailAt = time.Time{}
	w.lastSnapAt = now
	w.lastSnapBegan = began
	w.lastPanes = panes
	w.lastLocated = located
	// Per-scan physical-pane round allocator so peer sessions attached to the
	// same tmux session receive identical round numbers for the same transition.
	scanRounds := map[string]int64{}
	allocRound := func(serverPID, paneID string) int64 {
		pk := tmuxPaneMatchKey(serverPID, paneID)
		if rn, ok := scanRounds[pk]; ok {
			return rn
		}
		w.physRoundSeq++
		scanRounds[pk] = w.physRoundSeq
		return w.physRoundSeq
	}

	sessIDs := make([]string, 0, len(w.sessions))
	for id := range w.sessions {
		sessIDs = append(sessIDs, id)
	}
	sort.Strings(sessIDs)

	type unreadClearJob struct {
		ownerID, hostID int64
		serverKey, pane string
		rec             store.AgentSeen
	}
	var unreadClears []unreadClearJob
	items := make([]publishItem, 0, len(sessIDs))
	for _, id := range sessIDs {
		ws := w.sessions[id]
		if ws.sess == nil || !sessRunning(ws.sess) || ws.sess.CurrentPersistence() != store.PersistTmux {
			continue
		}
		boundSrv, boundSock := ws.sess.CurrentTmuxServerIdentity()
		seenSrv, seenSock := boundSrv, boundSock
		if seenSrv == "" && ws.tracker != nil {
			seenSrv = ws.tracker.serverPID
		}
		if seenSock == "" && ws.tracker != nil {
			seenSock = ws.tracker.socketPath
		}
		if seenSrv == "" {
			wantID := ws.sess.CurrentTmuxSessionID()
			wantName := ws.sess.CurrentTmuxSession()
			for _, p := range panes {
				if (wantID != "" && p.SessionID == wantID) || (wantID == "" && wantName != "" && p.SessionName == wantName) {
					seenSrv = p.ServerPID
					if seenSock == "" {
						seenSock = p.SocketPath
					}
					break
				}
			}
		}
		var priorForServer map[string]store.AgentSeen
		seenServerKey := ""
		if seenSrv != "" && w.priorSeen != nil {
			seenServerKey = tmuxSeenServerKey(w.key.hostConfig, seenSock, seenSrv)
			priorForServer = w.priorSeen[seenServerKey]
		}
		res := ws.tracker.applyScanWithSeenAndWorktree(
			ws.sess.CurrentTmuxSession(),
			ws.sess.CurrentTmuxSessionID(),
			boundSrv,
			boundSock,
			panes,
			matched,
			located.cands,
			hostNow,
			now,
			allocRound,
			priorForServer,
			lookupWorktree,
		)
		if seenServerKey != "" && priorForServer != nil {
			for _, tr := range res.transitions {
				if tr.tr.To == herdr.StatusWorking || tr.tr.To == herdr.StatusBlocked {
					if ps, ok := priorForServer[tr.tr.Pane.ID]; ok && ps.Unread {
						ver := w.nextSeenVersionLocked(seenServerKey, tr.tr.Pane.ID)
						clearRec := store.AgentSeen{
							Session: ps.Session,
							At:      now.UnixMilli(),
							Mark:    ps.Mark,
							Unread:  false,
							Version: ver,
						}
						priorForServer[tr.tr.Pane.ID] = clearRec
						unreadClears = append(unreadClears, unreadClearJob{
							ownerID:   ws.sess.OwnerID,
							hostID:    ws.sess.HostID,
							serverKey: seenServerKey,
							pane:      tr.tr.Pane.ID,
							rec:       clearRec,
						})
					}
				}
			}
		}
		var cwds []string
		for _, grp := range res.summary.Workspaces {
			for _, a := range grp.Agents {
				if a.Cwd != "" {
					cwds = append(cwds, a.Cwd)
				}
			}
		}
		beganInputSeq := beganInputSeqs[id]
		needsInputAck := beganInputSeq > ws.tracker.fgInputSeq
		var seq uint64
		var pubBytes []byte
		if (res.changed || needsInputAck) && len(res.summaryBytes) > 0 {
			ws.tracker.scanSeq++
			if beganInputSeq > ws.tracker.fgInputSeq {
				ws.tracker.fgInputSeq = beganInputSeq
			}
			pubSum := res.summary
			pubSum.ScanSeq = ws.tracker.scanSeq
			pubSum.FGInputSeq = ws.tracker.fgInputSeq
			pubBytes, _ = json.Marshal(pubSum)
			ws.metaSeq++
			seq = ws.metaSeq
		}
		items = append(items, publishItem{
			ws:              ws,
			seq:             seq,
			bytes:           pubBytes,
			publish:         len(pubBytes) > 0,
			changed:         res.changed,
			cwds:            cwds,
			transitions:     res.transitions,
			relocPanes:      res.relocPanes,
			gonePanes:       res.gonePanes,
			boundID:         res.boundID,
			boundServerPID:  res.boundServerPID,
			boundSocketPath: res.boundSocketPath,
			resolvedName:    res.resolvedName,
			serverLost:      res.serverLost,
		})
	}
	w.mu.Unlock()
	if len(unreadClears) > 0 && w.mgr != nil && w.mgr.s != nil && w.mgr.s.store != nil {
		for _, job := range unreadClears {
			if job.ownerID > 0 && job.hostID > 0 {
				cctx, ccancel := context.WithTimeout(context.Background(), 3*time.Second)
				_ = w.mgr.s.store.SetAgentSeen(cctx, job.ownerID, job.hostID, job.serverKey, job.pane, job.rec)
				ccancel()
			}
		}
	}

	var events *eventHub
	if w.mgr != nil && w.mgr.s != nil {
		events = w.mgr.s.events
	}
	// Deduplicate transitions per physical (serverPID, paneID, from, to, round)
	// within this scan across peer sessions attached to the same tmux session.
	seenTrans := map[string]struct{}{}
	for _, it := range items {
		sess := it.ws.sess
		nameUpdated := false
		if it.serverLost {
			sess.ClearTmuxIdentity()
		} else {
			if it.boundID != "" && tmuxSessionIDRE.MatchString(it.boundID) {
				sess.SetTmuxIdentity(it.boundID, it.boundServerPID, it.boundSocketPath)
			}
			// Reflect external `tmux rename-session` in gateway display state
			// (read-only: never mutates user tmux). Only persist valid names so
			// restore.go keeps accepting the tab on restart.
			if it.resolvedName != "" && validTmuxSessionName(it.resolvedName) && it.resolvedName != sess.CurrentTmuxSession() {
				sess.SetTmuxSession(it.resolvedName)
				nameUpdated = true
				if w.mgr != nil && w.mgr.s != nil && w.mgr.s.store != nil {
					rctx, rcancel := context.WithTimeout(context.Background(), 3*time.Second)
					_ = w.mgr.s.store.RenameTab(rctx, sess.OwnerID, sess.ID, it.resolvedName)
					rcancel()
				}
			}
		}
		if it.publish && len(it.bytes) > 0 {
			var pubEvents *eventHub
			if it.changed || nameUpdated {
				pubEvents = events
			}
			it.ws.publishMeta(it.seq, it.bytes, pubEvents)
		} else if nameUpdated && events != nil {
			events.NotifyAgentsChanged(sess.OwnerID, sess.HostID)
		}
		if w.mgr != nil && w.mgr.s != nil {
			for _, p := range it.relocPanes {
				w.mgr.s.convoRelocNow(sess, p)
			}
			for _, p := range it.gonePanes {
				w.mgr.s.revokeTmuxPaneState(sess, p)
			}
			for _, tev := range it.transitions {
				tk := fmt.Sprintf("%s\x00%s\x00%d\x00%s\x00%s", tev.serverPID, tev.tr.Pane.ID, tev.round, tev.tr.From, tev.tr.To)
				if _, dup := seenTrans[tk]; dup {
					continue
				}
				seenTrans[tk] = struct{}{}
				w.mgr.s.onHerdrTransition(sess, it.ws.host, tev.tr)
			}
			if it.serverLost && sess.Client() != nil && sessRunning(sess) {
				go w.mgr.s.rebindTmuxAfterServerChange(sess)
			}
		}
	}
	if w.mgr != nil && w.mgr.s != nil {
		var allCwds []string
		for _, it := range items {
			allCwds = append(allCwds, it.cwds...)
		}
		if len(allCwds) > 0 {
			w.mgr.s.agentWorktrees.observeDirs(w.key.ownerID, w.key.hostID, client, allCwds, w.worktreeWatcherID(), w.refreshWorktrees)
		}
	}
}

func (s *Server) rebindTmuxAfterServerChange(sess *term.Session) {
	if s == nil || sess == nil || !sessRunning(sess) || sess.Client() == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s.bindTmuxSessionIDOnAttach(ctx, sess)
	if sess.CurrentTmuxSessionID() != "" {
		s.nudgeTmuxWatch(sess)
	}
}

func (w *tmuxHostWatcher) handleFailure(now time.Time) {
	type lostItem struct {
		ws    *tmuxWatchedSession
		seq   uint64
		bytes []byte
	}
	w.mu.Lock()
	w.failCount++
	if w.firstFailAt.IsZero() {
		w.firstFailAt = now
	}
	markLost := w.failCount >= tmuxLostFailCount || now.Sub(w.firstFailAt) >= tmuxLostFailDuration
	var items []lostItem
	if markLost {
		lostAt := w.firstFailAt.UnixMilli()
		for _, ws := range w.sessions {
			if ws.sess == nil || !sessRunning(ws.sess) {
				continue
			}
			if b, changed := ws.tracker.markLost(lostAt); changed {
				ws.metaSeq++
				items = append(items, lostItem{ws: ws, seq: ws.metaSeq, bytes: b})
			}
		}
	}
	w.mu.Unlock()

	var events *eventHub
	if w.mgr != nil && w.mgr.s != nil {
		events = w.mgr.s.events
	}
	for _, it := range items {
		it.ws.publishMeta(it.seq, it.bytes, events)
	}
}

// Server helpers -----------------------------------------------------------

func (s *Server) startTmuxWatch(sess *term.Session, h *store.Host) {
	if s == nil || sess == nil || sess.CurrentPersistence() != store.PersistTmux {
		return
	}
	s.tmuxWatch.add(sess, h)
}

func (s *Server) stopTmuxWatch(sess *term.Session) {
	if s == nil || sess == nil {
		return
	}
	s.tmuxWatch.remove(sess)
}

func (s *Server) nudgeTmuxWatch(sess *term.Session) {
	if s == nil || sess == nil || sess.CurrentPersistence() != store.PersistTmux {
		return
	}
	s.tmuxWatch.nudge(sess.ID)
}

func (s *Server) nudgeTmuxWatchForInput(sess *term.Session) {
	if s == nil || sess == nil || sess.CurrentPersistence() != store.PersistTmux {
		return
	}
	s.tmuxWatch.nudgeForInput(sess.ID)
}
