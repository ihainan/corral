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
	instanceID string
	launchSeq  int
	exitTok    string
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
	exitConfidence   int
	exitSource       string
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
	instanceID      string
	launchSeq       int
	exitTok         string
	seq             int64
	paneID          string
	agent           string
	windowID        string
	windowIdx       int
	windowName      string
	paneIdx         int
	title           string
	cwd             string
	sid             string
	serverPID       string
	pid             int64
	start           int64
	round           int64
	seenRound       int64
	seen            bool
	seenAt          int64
	exitCode        *int
	exitSignal      string
	exitAbnormal    bool
	confidence      int
	source          string
	failed          string
	status          string
	since           int64
	expiresAt       int64
	returnedToShell bool
}

type tmuxSessionTracker struct {
	primed              bool
	exitedAgentsEnabled bool
	persistedLoaded     bool
	ownerID             int64
	hostID              int64
	srv                 *Server
	allocInst           func(serverPID, paneID string) (string, int)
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
	launchSeq           map[string]int64
	panes               map[string]*tmuxPaneState
	exited              map[string]*tmuxExitedAgent // keyed by instanceID
	lastSummary         *tmuxSummary
	lastJSON            []byte
	scanSeq             uint64
	fgInputSeq          uint64
}

func newTmuxSessionTracker() *tmuxSessionTracker {
	return &tmuxSessionTracker{
		launchSeq: map[string]int64{},
		panes:     map[string]*tmuxPaneState{},
		exited:    map[string]*tmuxExitedAgent{},
	}
}

func (tr *tmuxSessionTracker) allocInstanceID(serverPID, paneID string) (string, int) {
	if tr.allocInst != nil {
		return tr.allocInst(serverPID, paneID)
	}
	if tr.launchSeq == nil {
		tr.launchSeq = map[string]int64{}
	}
	stable := serverPID + ":" + paneID
	tr.launchSeq[stable]++
	seq := int(tr.launchSeq[stable])
	return exitedAgentInstanceID(tr.srv, tr.ownerID, tr.hostID, store.PersistTmux, serverPID, stable, seq), seq
}

func (tr *tmuxSessionTracker) pruneAndCapExitedLocked(nowMs int64) {
	if len(tr.exited) == 0 {
		return
	}
	for id, ex := range tr.exited {
		if ex.expiresAt > 0 && nowMs >= ex.expiresAt {
			delete(tr.exited, id)
		}
	}
	if len(tr.exited) <= exitedAgentMaxPerHost {
		return
	}
	type cand struct {
		id    string
		seen  bool
		since int64
	}
	cands := make([]cand, 0, len(tr.exited))
	for id, ex := range tr.exited {
		cands = append(cands, cand{id: id, seen: ex.seen, since: ex.since})
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].seen != cands[j].seen {
			return cands[i].seen
		}
		if cands[i].since != cands[j].since {
			return cands[i].since < cands[j].since
		}
		return cands[i].id < cands[j].id
	})
	for i := 0; i < len(cands)-exitedAgentMaxPerHost; i++ {
		delete(tr.exited, cands[i].id)
	}
}

func (tr *tmuxSessionTracker) findExitedByPaneOrInstLocked(paneID, instanceID string) *tmuxExitedAgent {
	if instanceID != "" {
		return tr.exited[instanceID]
	}
	var best *tmuxExitedAgent
	for _, ex := range tr.exited {
		if ex.paneID != paneID {
			continue
		}
		if best == nil || ex.since > best.since || (ex.since == best.since && ex.instanceID > best.instanceID) {
			best = ex
		}
	}
	return best
}

func (tr *tmuxSessionTracker) mergeExitedLocked(ex *tmuxExitedAgent, nowMs int64) *tmuxExitedAgent {
	if tr.exited == nil {
		tr.exited = map[string]*tmuxExitedAgent{}
	}
	existing := tr.exited[ex.instanceID]
	if existing == nil {
		tr.exited[ex.instanceID] = ex
		tr.pruneAndCapExitedLocked(nowMs)
		return ex
	}
	// Higher confidence wins; never let inferred overwrite explicit exit code/signal.
	if ex.confidence > existing.confidence {
		wasAbnormal := existing.exitAbnormal
		existing.exitCode = cloneIntPtr(ex.exitCode)
		existing.exitSignal = ex.exitSignal
		existing.exitAbnormal = ex.exitAbnormal
		existing.failed = ex.failed
		existing.confidence = ex.confidence
		existing.source = ex.source
		existing.seq++
		if ex.seq > existing.seq {
			existing.seq = ex.seq
		}
		if existing.exitAbnormal {
			if existing.failed == "" {
				existing.failed = "exit_unknown"
			}
			if !wasAbnormal {
				if ex.round > existing.round {
					existing.round = ex.round
				} else {
					existing.round++
				}
				existing.seen = false
				existing.seenRound = 0
				existing.status = herdr.StatusDone
				existing.expiresAt = nowMs + exitedAgentUnseenAbnormalTTL.Milliseconds()
			}
		} else {
			existing.failed = ""
			existing.seen = true
			existing.seenRound = existing.round
			existing.status = herdr.StatusIdle
			existing.expiresAt = nowMs + exitedAgentSeenTTL.Milliseconds()
		}
	}
	tr.pruneAndCapExitedLocked(nowMs)
	return existing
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
	exitedPersists  []*tmuxExitedAgent
	consumedTokens  []string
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
	return tr.applyScanFull(sessionName, boundID, boundServerPID, boundSocketPath, panes, matched, cands, hostNow, now, allocRound, priorSeen, lookupWorktree, nil)
}

func (tr *tmuxSessionTracker) applyScanFull(
	sessionName, boundID, boundServerPID, boundSocketPath string,
	panes []tmuxPaneRecord,
	matched map[string]*convoProc,
	cands []convoCand,
	hostNow int64,
	now time.Time,
	allocRound func(serverPID, paneID string) int64,
	priorSeen map[string]store.AgentSeen,
	lookupWorktree func(cwd string) *agentWorktree,
	exitFiles map[string]tmuxExitFileRecord,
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
	aliveInSess := map[string]bool{}
	for _, p := range sessPanes {
		if !p.PaneDead {
			aliveInSess[p.PaneID] = true
		}
	}
	// Track panes still alive on the same tmux server (in ANY session) so moving
	// a pane between sessions ($0 -> $1) never generates a fake exit record.
	allAliveOnServer := map[string]bool{}
	for _, p := range panes {
		if !p.PaneDead && sameServer(p) {
			allAliveOnServer[p.PaneID] = true
		}
	}
	wsOrder := []string{}
	wsMap := map[string]*herdrWorkspace{}
	waiting := 0
	focusedAgent := ""

	// Track which exit files have been consumed by a pane in this scan.
	usedExitFiles := map[string]bool{}
	matchExitFile := func(serverPID, paneID, wantTok string) (tmuxExitFileRecord, bool) {
		if len(exitFiles) == 0 {
			return tmuxExitFileRecord{}, false
		}
		if wantTok != "" {
			if ef, ok := exitFiles["tok:"+wantTok]; ok {
				usedExitFiles["tok:"+wantTok] = true
				return ef, true
			}
			for k, ef := range exitFiles {
				if ef.Token == wantTok {
					usedExitFiles[k] = true
					return ef, true
				}
			}
			// Instance owns a specific token: never steal another instance's token file.
			return tmuxExitFileRecord{}, false
		}
		pk := tmuxPaneMatchKey(serverPID, paneID)
		if ef, ok := exitFiles[pk]; ok {
			usedExitFiles[pk] = true
			return ef, true
		}
		return tmuxExitFileRecord{}, false
	}

	for _, pane := range sessPanes {
		proc := matched[tmuxPaneMatchKey(pane.ServerPID, pane.PaneID)]
		if proc == nil {
			// Dead pane (remain-on-exit=on): transition tracked agent into tr.exited
			// and persist to SQLite immediately so it survives restarts and obeys
			// retention caps/TTLs.
			if tr.exitedAgentsEnabled && pane.PaneDead {
				if prev := tr.panes[pane.PaneID]; prev != nil && prev.agent != "" {
					delete(tr.panes, pane.PaneID)
					presentAgents[pane.PaneID] = true
					if prev.instanceID == "" {
						prev.instanceID, prev.launchSeq = tr.allocInstanceID(prev.serverPID, pane.PaneID)
					}
					winLabel := pane.WindowName
					if winLabel == "" {
						winLabel = prev.lastWindow
					}
					if winLabel == "" {
						winLabel = fmt.Sprintf("window %d", pane.WindowIndex)
					}
					prev.lastWindow = winLabel
					if pane.WindowID != "" {
						prev.lastWindowID = pane.WindowID
					}
					prev.lastWinIdx = pane.WindowIndex
					prev.lastPaneIdx = pane.PaneIndex
					if prev.lastCwd == "" {
						prev.lastCwd = pane.CurrentPath
					}
					if prev.lastTitle == "" {
						prev.lastTitle = pane.PaneTitle
					}
					exitCode := cloneIntPtr(pane.DeadStatus)
					exitSig := strings.TrimSpace(pane.DeadSignal)
					exitSource := "tmux:dead_pane"
					if ef, ok := matchExitFile(pane.ServerPID, pane.PaneID, prev.exitTok); ok {
						if ef.Signal != "" {
							exitSig = ef.Signal
						}
						if ef.ExitCode != nil {
							exitCode = cloneIntPtr(ef.ExitCode)
						}
						exitSource = "tmux:hook"
						if ef.Token != "" {
							res.consumedTokens = append(res.consumedTokens, ef.Token)
						}
					}
					wasActive := prev.status == herdr.StatusWorking || prev.status == herdr.StatusBlocked
					abnormal, failKind, conf := classifyAgentExitDetailed(exitCode, exitSig, "", wasActive)
					prevStatus := prev.status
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
					prev.exited = true
					prev.exitCode = cloneIntPtr(exitCode)
					prev.exitSignal = exitSig
					prev.exitAbnormal = abnormal
					prev.exitConfidence = conf
					prev.exitSource = exitSource
					prev.failed = failKind
					prev.since = now.UnixMilli()
					exRec := tr.buildExitedRecordLocked(pane.PaneID, prev, now.UnixMilli(), allocRound, nil, false)
					merged := tr.mergeExitedLocked(exRec, now.UnixMilli())
					res.exitedPersists = append(res.exitedPersists, merged)
				}
			}
			continue
		}
		presentAgents[pane.PaneID] = true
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
			// Allocate a brand-new instanceID so the new agent NEVER inherits
			// the previous instance's exit or seen state.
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
				if tr.primed && tr.exitedAgentsEnabled && prev.agent != "" {
					if prev.instanceID == "" {
						prev.instanceID, prev.launchSeq = tr.allocInstanceID(prev.serverPID, pane.PaneID)
					}
					var efPtr *tmuxExitFileRecord
					if ef, ok := matchExitFile(prev.serverPID, pane.PaneID, prev.exitTok); ok {
						efCopy := ef
						efPtr = &efCopy
						if ef.Token != "" {
							res.consumedTokens = append(res.consumedTokens, ef.Token)
						}
					}
					exRec := tr.buildExitedRecordLocked(pane.PaneID, prev, now.UnixMilli(), allocRound, efPtr, true)
					merged := tr.mergeExitedLocked(exRec, now.UnixMilli())
					res.exitedPersists = append(res.exitedPersists, merged)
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
			newInstID, newLaunchSeq := tr.allocInstanceID(pane.ServerPID, pane.PaneID)
			st = &tmuxPaneState{
				instanceID:    newInstID,
				launchSeq:     newLaunchSeq,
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
			InstanceID:  st.instanceID,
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
	// Retain a server-side exited record keyed by instanceID (capped and persisted),
	// while ignoring panes that merely moved to another tmux session on the same server.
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
			// Pane moved to another tmux session on the same server (still alive there):
			// NOT an exit — drop from this session's tracker cleanly.
			if allAliveOnServer[paneID] && !aliveInSess[paneID] {
				continue
			}
			if tr.exitedAgentsEnabled && prev.agent != "" {
				if prev.instanceID == "" {
					prev.instanceID, prev.launchSeq = tr.allocInstanceID(prev.serverPID, paneID)
				}
				var efPtr *tmuxExitFileRecord
				if ef, ok := matchExitFile(prev.serverPID, paneID, prev.exitTok); ok {
					efCopy := ef
					efPtr = &efCopy
					if ef.Token != "" {
						res.consumedTokens = append(res.consumedTokens, ef.Token)
					}
				}
				ex := tr.buildExitedRecordLocked(paneID, prev, nowMs, allocRound, efPtr, aliveInSess[paneID])
				merged := tr.mergeExitedLocked(ex, nowMs)
				res.exitedPersists = append(res.exitedPersists, merged)
			}
		}
	}

	// Late explicit exit files arriving AFTER an inferred exit already removed the
	// pane from tr.panes must upgrade the matching record in tr.exited (#11).
	if tr.exitedAgentsEnabled && len(exitFiles) > 0 {
		for k, ef := range exitFiles {
			if usedExitFiles[k] {
				continue
			}
			var target *tmuxExitedAgent
			if ef.Token != "" {
				for _, ex := range tr.exited {
					if ex.exitTok == ef.Token {
						target = ex
						break
					}
				}
			}
			if target == nil && ef.Token == "" {
				for _, ex := range tr.exited {
					if ex.paneID != ef.PaneID || ex.returnedToShell || ex.confidence >= exitConfExplicit {
						continue
					}
					if ef.ServerPID != "" && ex.serverPID != "" && ef.ServerPID != ex.serverPID {
						continue
					}
					if target == nil || ex.since > target.since {
						target = ex
					}
				}
			}
			if target == nil {
				// Also allow matching by (serverPID, paneID) when an inferred record has
				// no exitTok recorded (e.g. unit tests or restarted tracker) and lower confidence.
				for _, ex := range tr.exited {
					if ex.paneID != ef.PaneID || ex.returnedToShell || ex.confidence >= exitConfExplicit || ex.exitTok != "" {
						continue
					}
					if ef.ServerPID != "" && ex.serverPID != "" && ef.ServerPID != ex.serverPID {
						continue
					}
					if target == nil || ex.since > target.since {
						target = ex
					}
				}
			}
			if target == nil {
				continue
			}
			abn, fk, econf := classifyAgentExitDetailed(ef.ExitCode, ef.Signal, "", false)
			if econf > target.confidence {
				upgrade := *target
				upgrade.exitCode = cloneIntPtr(ef.ExitCode)
				upgrade.exitSignal = ef.Signal
				upgrade.exitAbnormal = abn
				upgrade.failed = fk
				upgrade.confidence = econf
				upgrade.source = "tmux:hook"
				upgrade.round = tr.nextRound(allocRound, target.serverPID, target.paneID)
				merged := tr.mergeExitedLocked(&upgrade, nowMs)
				res.exitedPersists = append(res.exitedPersists, merged)
				if ef.Token != "" {
					res.consumedTokens = append(res.consumedTokens, ef.Token)
				}
			}
		}
	}

	// Prune expired / over-cap exited records and emit retained ones into workspaces.
	if tr.exitedAgentsEnabled {
		tr.pruneAndCapExitedLocked(nowMs)
		exitedIDs := make([]string, 0, len(tr.exited))
		for instID := range tr.exited {
			exitedIDs = append(exitedIDs, instID)
		}
		sort.Slice(exitedIDs, func(i, j int) bool {
			a, b := tr.exited[exitedIDs[i]], tr.exited[exitedIDs[j]]
			if a.since != b.since {
				return a.since > b.since
			}
			return a.instanceID < b.instanceID
		})
		for _, instID := range exitedIDs {
			ex := tr.exited[instID]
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
				InstanceID:   ex.instanceID,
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
				ExitCode:     cloneIntPtr(ex.exitCode),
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

func (tr *tmuxSessionTracker) buildExitedRecordLocked(
	paneID string,
	prev *tmuxPaneState,
	nowMs int64,
	allocRound func(serverPID, paneID string) int64,
	ef *tmuxExitFileRecord,
	returnedToShell bool,
) *tmuxExitedAgent {
	winID := prev.lastWindowID
	if winID == "" {
		winID = fmt.Sprintf("@exited-%s", paneID)
	}
	winName := prev.lastWindow
	if winName == "" {
		winName = fmt.Sprintf("window %d", prev.lastWinIdx)
	}
	exitCode := cloneIntPtr(prev.exitCode)
	exitSig := prev.exitSignal
	exitAbnormal := prev.exitAbnormal
	failKind := prev.failed
	conf := prev.exitConfidence
	source := prev.exitSource

	// Prefer explicit exit file from pane-died hook if available.
	if ef != nil {
		abn, fk, econf := classifyAgentExitDetailed(ef.ExitCode, ef.Signal, "", false)
		if econf >= conf {
			exitCode = cloneIntPtr(ef.ExitCode)
			exitSig = ef.Signal
			exitAbnormal = abn
			failKind = fk
			conf = econf
			source = "tmux:hook"
		}
	} else if !prev.exited {
		wasActive := prev.status == herdr.StatusWorking || prev.status == herdr.StatusBlocked
		exitAbnormal, failKind, conf = classifyAgentExitDetailed(nil, "", "", wasActive)
		source = "tmux:inferred"
	}

	since := nowMs
	if prev.exited && prev.since > 0 {
		since = prev.since
	}
	ex := &tmuxExitedAgent{
		instanceID:      prev.instanceID,
		launchSeq:       prev.launchSeq,
		exitTok:         prev.exitTok,
		seq:             1,
		paneID:          paneID,
		agent:           prev.agent,
		windowID:        winID,
		windowIdx:       prev.lastWinIdx,
		windowName:      winName,
		paneIdx:         prev.lastPaneIdx,
		title:           prev.lastTitle,
		cwd:             prev.lastCwd,
		sid:             prev.sid,
		serverPID:       prev.serverPID,
		pid:             prev.pid,
		start:           prev.start,
		round:           prev.round,
		seenRound:       prev.seenRound,
		exitCode:        exitCode,
		exitSignal:      exitSig,
		exitAbnormal:    exitAbnormal,
		confidence:      conf,
		source:          source,
		failed:          failKind,
		since:           since,
		returnedToShell: returnedToShell,
	}
	if ex.exitAbnormal {
		if ex.failed == "" {
			ex.failed = "exit_unknown"
		}
		if !prev.exited || ex.round <= 0 {
			ex.round = tr.nextRound(allocRound, prev.serverPID, paneID)
			ex.seenRound = 0
		}
		if ex.seenRound >= ex.round && ex.round > 0 {
			ex.seen = true
			ex.seenAt = nowMs
			ex.status = herdr.StatusIdle
			ex.expiresAt = nowMs + exitedAgentSeenTTL.Milliseconds()
		} else {
			ex.seen = false
			ex.status = herdr.StatusDone
			ex.expiresAt = nowMs + exitedAgentUnseenAbnormalTTL.Milliseconds()
		}
	} else {
		if ex.round <= 0 {
			ex.round = tr.nextRound(allocRound, prev.serverPID, paneID)
		}
		ex.seen = true
		ex.seenRound = ex.round
		ex.seenAt = nowMs
		ex.status = herdr.StatusIdle
		ex.failed = ""
		ex.expiresAt = nowMs + exitedAgentSeenTTL.Milliseconds()
	}
	return ex
}

func (tr *tmuxSessionTracker) markSeen(paneID string) ([]byte, bool) {
	return tr.markSeenInst(paneID, "")
}

func (tr *tmuxSessionTracker) markSeenInst(paneID, instanceID string) ([]byte, bool) {
	if instanceID != "" && tr.exitedAgentsEnabled {
		if ex := tr.exited[instanceID]; ex != nil {
			if ex.seen || ex.status != herdr.StatusDone {
				return nil, false
			}
			nowMs := exitedNow().UnixMilli()
			ex.seen = true
			ex.seenRound = ex.round
			ex.seenAt = nowMs
			ex.status = herdr.StatusIdle
			ex.expiresAt = nowMs + exitedAgentSeenTTL.Milliseconds()
			return tr.rebuildSummaryLocked()
		}
	}
	if st := tr.panes[paneID]; st != nil && (instanceID == "" || st.instanceID == instanceID) {
		if st.status != herdr.StatusDone || st.seenRound >= st.round {
			return nil, false
		}
		st.seenRound = st.round
		st.status = herdr.StatusIdle
		return tr.rebuildSummaryLocked()
	}
	if tr.exitedAgentsEnabled {
		if ex := tr.findExitedByPaneOrInstLocked(paneID, instanceID); ex != nil {
			if ex.seen || ex.status != herdr.StatusDone {
				return nil, false
			}
			nowMs := exitedNow().UnixMilli()
			ex.seen = true
			ex.seenRound = ex.round
			ex.seenAt = nowMs
			ex.status = herdr.StatusIdle
			ex.expiresAt = nowMs + exitedAgentSeenTTL.Milliseconds()
			return tr.rebuildSummaryLocked()
		}
	}
	return nil, false
}

func (tr *tmuxSessionTracker) markUnreadInst(paneID, instanceID string, nextRound int64) ([]byte, bool) {
	if instanceID != "" && tr.exitedAgentsEnabled {
		if ex := tr.exited[instanceID]; ex != nil {
			if nextRound > ex.round {
				ex.round = nextRound
			} else {
				ex.round++
			}
			if ex.round <= 0 {
				ex.round = 1
			}
			ex.seen = false
			ex.seenRound = 0
			ex.status = herdr.StatusDone
			ex.expiresAt = exitedNow().UnixMilli() + exitedAgentUnseenAbnormalTTL.Milliseconds()
			return tr.rebuildSummaryLocked()
		}
	}
	if st := tr.panes[paneID]; st != nil && (instanceID == "" || st.instanceID == instanceID) {
		if st.status != herdr.StatusIdle && st.status != herdr.StatusDone {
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
	if tr.exitedAgentsEnabled {
		if ex := tr.findExitedByPaneOrInstLocked(paneID, instanceID); ex != nil {
			if nextRound > ex.round {
				ex.round = nextRound
			} else {
				ex.round++
			}
			if ex.round <= 0 {
				ex.round = 1
			}
			ex.seen = false
			ex.seenRound = 0
			ex.status = herdr.StatusDone
			ex.expiresAt = exitedNow().UnixMilli() + exitedAgentUnseenAbnormalTTL.Milliseconds()
			return tr.rebuildSummaryLocked()
		}
	}
	return nil, false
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
			if a.Exited && tr.exitedAgentsEnabled {
				if ex := tr.findExitedByPaneOrInstLocked(a.PaneID, a.InstanceID); ex != nil {
					na.Status = ex.status
					na.Round = ex.round
					na.Since = ex.since
					na.Failed = ex.failed
				} else if ps := tr.panes[a.PaneID]; ps != nil && ps.exited {
					na.Status = ps.status
					na.Round = ps.round
					na.Since = ps.since
					na.Failed = ps.failed
				}
			} else if ps := tr.panes[a.PaneID]; ps != nil {
				na.Status = ps.status
				na.Round = ps.round
				na.Since = ps.since
				na.WaitKind = ps.waitKind
				na.Interrupted = ps.interrupted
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
	// Host-wide launchSeq per "<serverPID>:<paneID>" so pane moves across
	// sessions and restarts allocate strictly monotonic launch sequences.
	launchSeq       map[string]int
	launchSeqLoaded map[string]bool
}

func (w *tmuxHostWatcher) allocInstanceLocked(serverPID, paneID string) (string, int) {
	if w.launchSeq == nil {
		w.launchSeq = map[string]int{}
	}
	stable := serverPID + ":" + paneID
	w.launchSeq[stable]++
	seq := w.launchSeq[stable]
	var srv *Server
	if w.mgr != nil {
		srv = w.mgr.s
	}
	return exitedAgentInstanceID(srv, w.key.ownerID, w.key.hostID, store.PersistTmux, serverPID, stable, seq), seq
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

type tmuxPendingLaunch struct {
	ownerID    int64
	hostID     int64
	serverKey  string
	muxSession string
	sessionID  string
	paneID     string
	agent      string
	title      string
	cwd        string
	exitTok    string
	instanceID string
	launchSeq  int
	launchedAt int64
	attached   bool
}

type tmuxPaneLookSnap struct {
	valid      bool
	instanceID string
	round      int64
	exited     bool
}

type tmuxWatchManager struct {
	s *Server

	mu              sync.Mutex
	closed          bool
	hosts           map[tmuxHostKey]*tmuxHostWatcher
	sessToHost      map[string]*tmuxHostWatcher
	notified        map[tmuxNotifyDedupKey]time.Time
	pendingLaunches map[string]*tmuxPendingLaunch // exitTok -> pending launch metadata (#9)
	tokensToDelete  map[tmuxHostKey][]string      // tokens already persisted in SQLite, safe to remove (#10)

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
	beforeSeenPersist  func()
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
	tr.ownerID = sess.OwnerID
	tr.hostID = sess.HostID
	tr.srv = m.s
	tr.allocInst = w.allocInstanceLocked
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

// registerPendingLaunch records a freshly launched tmux agent's pane-died hook
// exit token immediately at launch time so an exit before the first watcher scan
// (or before the browser attaches) is still captured and attributed cleanly (#9).
func (m *tmuxWatchManager) registerPendingLaunch(pl tmuxPendingLaunch) {
	if m == nil || pl.exitTok == "" || pl.paneID == "" {
		return
	}
	if pl.launchedAt <= 0 {
		pl.launchedAt = exitedNow().UnixMilli()
	}
	stable := pl.serverKey + ":" + pl.paneID
	m.mu.Lock()
	if m.pendingLaunches == nil {
		m.pendingLaunches = map[string]*tmuxPendingLaunch{}
	}
	// Prune stale pending launches older than 24h.
	cutoff := pl.launchedAt - exitedAgentSeenTTL.Milliseconds()
	for tok, old := range m.pendingLaunches {
		if old.launchedAt < cutoff {
			delete(m.pendingLaunches, tok)
		}
	}
	if pl.launchSeq <= 0 {
		// Pick next sequence above any existing watcher sequence for this host.
		var w *tmuxHostWatcher
		for k, cand := range m.hosts {
			if k.ownerID == pl.ownerID && k.hostID == pl.hostID {
				w = cand
				break
			}
		}
		if w != nil {
			w.mu.Lock()
			pl.instanceID, pl.launchSeq = w.allocInstanceLocked(pl.serverKey, pl.paneID)
			w.mu.Unlock()
		} else {
			maxSeq := 0
			for _, old := range m.pendingLaunches {
				if old.ownerID == pl.ownerID && old.hostID == pl.hostID && old.serverKey == pl.serverKey && old.paneID == pl.paneID && old.launchSeq > maxSeq {
					maxSeq = old.launchSeq
				}
			}
			pl.launchSeq = maxSeq + 1
			pl.instanceID = exitedAgentInstanceID(m.s, pl.ownerID, pl.hostID, store.PersistTmux, pl.serverKey, stable, pl.launchSeq)
		}
	}
	cp := pl
	m.pendingLaunches[pl.exitTok] = &cp
	m.mu.Unlock()
}

func (m *tmuxWatchManager) queueDeleteTokens(key tmuxHostKey, toks []string) {
	if m == nil || len(toks) == 0 {
		return
	}
	clean := sanitizeExitTokens(toks)
	if len(clean) == 0 {
		return
	}
	m.mu.Lock()
	if m.tokensToDelete == nil {
		m.tokensToDelete = map[tmuxHostKey][]string{}
	}
	m.tokensToDelete[key] = sanitizeExitTokens(append(m.tokensToDelete[key], clean...))
	m.mu.Unlock()
}

func (m *tmuxWatchManager) takeDeleteTokens(key tmuxHostKey) []string {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	toks := m.tokensToDelete[key]
	if len(toks) > 0 {
		delete(m.tokensToDelete, key)
	}
	return toks
}

// snapshotPaneForLook captures the tmux pane's live/exited identity BEFORE a
// conversation GET runs so postUnlock cannot mark a crash that happened during
// the read as seen (#7).
func (m *tmuxWatchManager) snapshotPaneForLook(sess *term.Session, paneID string) tmuxPaneLookSnap {
	if m == nil || sess == nil || paneID == "" {
		return tmuxPaneLookSnap{}
	}
	m.mu.Lock()
	w := m.sessToHost[sess.ID]
	m.mu.Unlock()
	if w == nil {
		return tmuxPaneLookSnap{}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	ws := w.sessions[sess.ID]
	if ws == nil || ws.tracker == nil {
		return tmuxPaneLookSnap{}
	}
	if st := ws.tracker.panes[paneID]; st != nil {
		return tmuxPaneLookSnap{
			valid:      true,
			instanceID: st.instanceID,
			round:      st.round,
			exited:     false,
		}
	}
	if ws.tracker.exitedAgentsEnabled {
		if ex := ws.tracker.findExitedByPaneOrInstLocked(paneID, ""); ex != nil {
			return tmuxPaneLookSnap{
				valid:      true,
				instanceID: ex.instanceID,
				round:      ex.round,
				exited:     true,
			}
		}
	}
	return tmuxPaneLookSnap{}
}

// markSeenForConvoLook confirms ONLY the instance/round that was already present
// when the conversation GET started; a newly occurred crash during the request
// is never marked seen (#7).
func (m *tmuxWatchManager) markSeenForConvoLook(sess *term.Session, paneID string, snap tmuxPaneLookSnap) {
	if m == nil || sess == nil || paneID == "" {
		return
	}
	if !snap.valid {
		// Pane was not tracked when the request started: only allow marking a
		// still-live non-exited pane, never a newly created exited record.
		_, _ = m.markSeenLiveOnly(sess, paneID)
		return
	}
	if !snap.exited {
		// Pane was live when the read started: only mark if that same live
		// instance is still live (never mark an exited record created mid-read).
		_, _ = m.markSeenLiveOnly(sess, paneID)
		return
	}
	// Pane was already exited when the read started: strictly match instanceID + round.
	if snap.instanceID != "" && snap.round > 0 {
		_, _ = m.markSeenRoundInst(context.Background(), sess, paneID, snap.round, "", snap.instanceID)
	}
}

func (m *tmuxWatchManager) markSeenLiveOnly(sess *term.Session, paneID string) (bool, error) {
	if m == nil || sess == nil || paneID == "" {
		return false, nil
	}
	m.mu.Lock()
	w := m.sessToHost[sess.ID]
	m.mu.Unlock()
	if w == nil {
		return false, nil
	}
	w.mu.Lock()
	ws := w.sessions[sess.ID]
	hasLive := ws != nil && ws.tracker != nil && ws.tracker.panes[paneID] != nil
	var instID string
	if hasLive {
		instID = ws.tracker.panes[paneID].instanceID
	}
	w.mu.Unlock()
	if !hasLive {
		return false, nil
	}
	return m.markSeenInternal(context.Background(), sess, paneID, 0, "", instID, false)
}

// markSeen marks a "done" tmux pane as seen (→ idle) when the user views its
// conversation on the Agents page, persists the mark in agent_seen, propagates
// across peer sessions, and publishes monotonically so an older scan cannot
// overwrite idle with done.
func (m *tmuxWatchManager) markSeen(sess *term.Session, paneID string) {
	_, _ = m.markSeenLiveOnly(sess, paneID)
}

// markSeenRound marks a specific "done" round of a tmux pane as seen (called by
// POST /api/sessions/{id}/herdr/panes/{pane}/seen). Returns (true, nil) when the
// matching done round was recorded and cleared, (false, nil) when the round is
// no longer current/done, or (false, err) when persistence failed.
func (m *tmuxWatchManager) markSeenRound(ctx context.Context, sess *term.Session, paneID string, round int64, session string) (bool, error) {
	return m.markSeenRoundInst(ctx, sess, paneID, round, session, "")
}

func (m *tmuxWatchManager) markSeenRoundInst(ctx context.Context, sess *term.Session, paneID string, round int64, session, instanceID string) (bool, error) {
	if round <= 0 {
		return false, nil
	}
	return m.markSeenInternal(ctx, sess, paneID, round, session, instanceID, true)
}

func (m *tmuxWatchManager) markSeenInternal(ctx context.Context, sess *term.Session, paneID string, round int64, session, instanceID string, requireRound bool) (bool, error) {
	if m == nil || sess == nil || paneID == "" {
		return false, nil
	}
	m.mu.Lock()
	w := m.sessToHost[sess.ID]
	beforePersist := m.beforeSeenPersist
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
	var st *tmuxPaneState
	var ex *tmuxExitedAgent
	if instanceID != "" && ws.tracker.exitedAgentsEnabled {
		if cand := ws.tracker.exited[instanceID]; cand != nil {
			ex = cand
		}
	}
	if ex == nil {
		if cand := ws.tracker.panes[paneID]; cand != nil && (instanceID == "" || cand.instanceID == instanceID) {
			st = cand
		}
	}
	if st == nil && ex == nil && ws.tracker.exitedAgentsEnabled {
		ex = ws.tracker.findExitedByPaneOrInstLocked(paneID, instanceID)
	}
	if st == nil && ex == nil {
		w.mu.Unlock()
		return false, nil
	}
	if st == nil && ex != nil {
		if ex.seen || ex.status != herdr.StatusDone {
			w.mu.Unlock()
			return false, nil
		}
		if requireRound && (ex.round != round || (session != "" && ex.sid != "" && ex.sid != session)) {
			w.mu.Unlock()
			return false, nil
		}
		targetInstID := ex.instanceID
		targetRound := ex.round
		targetSID := ex.sid
		ownerID, hostID := sess.OwnerID, sess.HostID
		type pubJob struct {
			ws  *tmuxWatchedSession
			seq uint64
			b   []byte
		}
		var jobs []pubJob
		if b, changed := ws.tracker.markSeenInst(paneID, targetInstID); changed && len(b) > 0 {
			ws.metaSeq++
			jobs = append(jobs, pubJob{ws: ws, seq: ws.metaSeq, b: b})
		}
		for id, peer := range w.sessions {
			if id == sess.ID || peer.tracker == nil || !sameTmuxTarget(ws, peer) {
				continue
			}
			if pb, pchanged := peer.tracker.markSeenInst(paneID, targetInstID); pchanged && len(pb) > 0 {
				peer.metaSeq++
				jobs = append(jobs, pubJob{ws: peer, seq: peer.metaSeq, b: pb})
			}
		}
		w.mu.Unlock()
		if m.s != nil && ownerID > 0 && targetInstID != "" {
			_, _, _ = m.s.exitedAgents.markSeen(ctx, ownerID, hostID, targetInstID, targetRound, targetSID)
		}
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
	if requireRound && (st.round != round || (session != "" && st.sid != "" && st.sid != session)) {
		w.mu.Unlock()
		return false, nil
	}
	targetRound := st.round
	targetSID := st.sid
	targetInstID := st.instanceID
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

	if beforePersist != nil {
		beforePersist()
	}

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
	markedExitedInst := ""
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
	matchedLive := st != nil && (targetInstID == "" || st.instanceID == targetInstID) && st.status == herdr.StatusDone && st.round == targetRound && st.sid == targetSID
	if matchedLive {
		if b, changed := ws.tracker.markSeenInst(paneID, targetInstID); changed && len(b) > 0 {
			ws.metaSeq++
			jobs = append(jobs, pubJob{ws: ws, seq: ws.metaSeq, b: b})
		}
		for id, peer := range w.sessions {
			if id == sess.ID || peer.tracker == nil || !sameTmuxTarget(ws, peer) {
				continue
			}
			if pb, pchanged := peer.tracker.markSeenInst(paneID, targetInstID); pchanged && len(pb) > 0 {
				peer.metaSeq++
				jobs = append(jobs, pubJob{ws: peer, seq: peer.metaSeq, b: pb})
			}
		}
		w.mu.Unlock()
	} else if ws.tracker.exitedAgentsEnabled {
		// Known Issue #8: while SQLite was writing, the pane may have been removed
		// and migrated from ws.tracker.panes -> ws.tracker.exited under targetInstID.
		// Check ws.tracker.exited for that exact instance + round and mark it seen!
		exMoved := ws.tracker.findExitedByPaneOrInstLocked(paneID, targetInstID)
		if exMoved == nil || exMoved.seen || exMoved.status != herdr.StatusDone || exMoved.round != targetRound || exMoved.sid != targetSID {
			w.mu.Unlock()
			return false, nil
		}
		markedExitedInst = exMoved.instanceID
		if b, changed := ws.tracker.markSeenInst(paneID, markedExitedInst); changed && len(b) > 0 {
			ws.metaSeq++
			jobs = append(jobs, pubJob{ws: ws, seq: ws.metaSeq, b: b})
		}
		for id, peer := range w.sessions {
			if id == sess.ID || peer.tracker == nil || !sameTmuxTarget(ws, peer) {
				continue
			}
			if pb, pchanged := peer.tracker.markSeenInst(paneID, markedExitedInst); pchanged && len(pb) > 0 {
				peer.metaSeq++
				jobs = append(jobs, pubJob{ws: peer, seq: peer.metaSeq, b: pb})
			}
		}
		w.mu.Unlock()
	} else {
		w.mu.Unlock()
		return false, nil
	}
	if markedExitedInst != "" && m.s != nil && ownerID > 0 {
		_, _, _ = m.s.exitedAgents.markSeen(ctx, ownerID, hostID, markedExitedInst, targetRound, targetSID)
	}
	var events *eventHub
	if m.s != nil {
		events = m.s.events
	}
	for _, j := range jobs {
		j.ws.publishMeta(j.seq, j.b, events)
	}
	return true, nil
}

// markUnreadInst explicitly marks a completed/idle tmux pane (or retained exited
// instance) as unread for this user, persists the unread flag in SQLite, advances
// round monotonically so delayed /seen requests cannot undo it, and broadcasts
// the updated summary to all connected devices.
func (m *tmuxWatchManager) markUnreadInst(ctx context.Context, sess *term.Session, paneID, session, instanceID string, expectedRound int64) (bool, error) {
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
	var st *tmuxPaneState
	var ex *tmuxExitedAgent
	if instanceID != "" && ws.tracker.exitedAgentsEnabled {
		if cand := ws.tracker.exited[instanceID]; cand != nil {
			ex = cand
		}
	}
	if ex == nil {
		if cand := ws.tracker.panes[paneID]; cand != nil && (instanceID == "" || cand.instanceID == instanceID) {
			st = cand
		}
	}
	if st == nil && ex == nil && ws.tracker.exitedAgentsEnabled {
		ex = ws.tracker.findExitedByPaneOrInstLocked(paneID, instanceID)
	}
	if st == nil && ex != nil {
		if expectedRound > 0 && ex.round != expectedRound {
			w.mu.Unlock()
			return false, nil
		}
		if session != "" && ex.sid != "" && ex.sid != session {
			w.mu.Unlock()
			return false, nil
		}
		targetInstID := ex.instanceID
		targetSID := ex.sid
		prevRound := ex.round
		ownerID, hostID := sess.OwnerID, sess.HostID
		w.mu.Unlock()

		var nextRound int64
		if m.s != nil && ownerID > 0 && targetInstID != "" {
			ok, rec, uerr := m.s.exitedAgents.markUnread(ctx, ownerID, hostID, targetInstID, prevRound, targetSID)
			if uerr != nil {
				return false, uerr
			}
			if !ok || rec == nil {
				return false, nil
			}
			nextRound = rec.Round
		}

		type pubJob struct {
			ws  *tmuxWatchedSession
			seq uint64
			b   []byte
		}
		var jobs []pubJob
		w.mu.Lock()
		if curWS := w.sessions[sess.ID]; curWS != nil && curWS.tracker != nil {
			if curEx := curWS.tracker.exited[targetInstID]; curEx != nil && curEx.round == prevRound {
				if b, changed := curWS.tracker.markUnreadInst(paneID, targetInstID, nextRound); changed && len(b) > 0 {
					curWS.metaSeq++
					jobs = append(jobs, pubJob{ws: curWS, seq: curWS.metaSeq, b: b})
				}
				for id, peer := range w.sessions {
					if id == sess.ID || peer.tracker == nil || !sameTmuxTarget(curWS, peer) {
						continue
					}
					if pb, pchanged := peer.tracker.markUnreadInst(paneID, targetInstID, nextRound); pchanged && len(pb) > 0 {
						peer.metaSeq++
						jobs = append(jobs, pubJob{ws: peer, seq: peer.metaSeq, b: pb})
					}
				}
			} else {
				w.mu.Unlock()
				return false, nil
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
	if st == nil || (st.status != herdr.StatusIdle && st.status != herdr.StatusDone) {
		w.mu.Unlock()
		return false, nil
	}
	if session != "" && st.sid != "" && st.sid != session {
		w.mu.Unlock()
		return false, nil
	}
	targetSID := st.sid
	targetInstID := st.instanceID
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
	if st == nil || (st.status != herdr.StatusIdle && st.status != herdr.StatusDone) || st.sid != targetSID || (targetInstID != "" && st.instanceID != targetInstID) {
		// If the pane moved to exited during SQLite write, apply unread to that instance.
		if ws.tracker.exitedAgentsEnabled && targetInstID != "" {
			if exMoved := ws.tracker.exited[targetInstID]; exMoved != nil && exMoved.sid == targetSID {
				if b, changed := ws.tracker.markUnreadInst(paneID, targetInstID, 0); changed && len(b) > 0 {
					ws.metaSeq++
					jobs = append(jobs, pubJob{ws: ws, seq: ws.metaSeq, b: b})
				}
				for id, peer := range w.sessions {
					if id == sess.ID || peer.tracker == nil || !sameTmuxTarget(ws, peer) {
						continue
					}
					if pb, pchanged := peer.tracker.markUnreadInst(paneID, targetInstID, 0); pchanged && len(pb) > 0 {
						peer.metaSeq++
						jobs = append(jobs, pubJob{ws: peer, seq: peer.metaSeq, b: pb})
					}
				}
				w.mu.Unlock()
				if m.s != nil && ownerID > 0 {
					_, _, _ = m.s.exitedAgents.markUnread(ctx, ownerID, hostID, targetInstID, 0, targetSID)
				}
				var events *eventHub
				if m.s != nil {
					events = m.s.events
				}
				for _, j := range jobs {
					j.ws.publishMeta(j.seq, j.b, events)
				}
				return true, nil
			}
		}
		w.mu.Unlock()
		return false, nil
	}
	if b, changed := ws.tracker.markUnreadInst(paneID, targetInstID, 0); changed && len(b) > 0 {
		ws.metaSeq++
		jobs = append(jobs, pubJob{ws: ws, seq: ws.metaSeq, b: b})
	}
	for id, peer := range w.sessions {
		if id == sess.ID || peer.tracker == nil || !sameTmuxTarget(ws, peer) {
			continue
		}
		if pb, pchanged := peer.tracker.markUnreadInst(paneID, targetInstID, 0); pchanged && len(pb) > 0 {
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
	var readTokens, deleteTokens []string
	if exitsOn {
		w.mu.Lock()
		for _, ws := range w.sessions {
			if ws.tracker == nil {
				continue
			}
			for _, st := range ws.tracker.panes {
				if st != nil && st.exitTok != "" {
					readTokens = append(readTokens, st.exitTok)
				}
			}
			for _, ex := range ws.tracker.exited {
				if ex != nil && ex.exitTok != "" && ex.confidence < exitConfExplicit {
					readTokens = append(readTokens, ex.exitTok)
				}
			}
		}
		w.mu.Unlock()
		if w.mgr != nil {
			w.mgr.mu.Lock()
			for tok, pl := range w.mgr.pendingLaunches {
				if pl.ownerID == w.key.ownerID && pl.hostID == w.key.hostID {
					readTokens = append(readTokens, tok)
				}
			}
			w.mgr.mu.Unlock()
			deleteTokens = w.mgr.takeDeleteTokens(w.key)
		}
		readTokens = sanitizeExitTokens(readTokens)
	}
	cmd := convoLocateTmuxAllWithSocketAndExitsTokens(sock, exitsOn, readTokens, deleteTokens)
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
		if len(deleteTokens) > 0 && w.mgr != nil {
			w.mgr.queueDeleteTokens(w.key, deleteTokens)
		}
		return
	}
	now := w.mgr.now()
	if err != nil {
		if len(deleteTokens) > 0 && w.mgr != nil {
			w.mgr.queueDeleteTokens(w.key, deleteTokens)
		}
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

	// Share the valid full-host scan with conversation locate callers on this host
	// (always under the tokenless cache key so regular conversation locates hit
	// cache without ever touching exit files).
	if w.mgr != nil && w.mgr.s != nil && sampleSess != nil {
		cacheCmd := convoLocateTmuxAllWithSocketAndExits(sock, exitsOn)
		w.mgr.s.convoScans.seed(sampleSess, cacheCmd, out, now, began)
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
	var exitFiles map[string]tmuxExitFileRecord
	if exitsOn && len(located.tmuxExits) > 0 {
		exitFiles = make(map[string]tmuxExitFileRecord, len(located.tmuxExits)*2)
		for _, ef := range located.tmuxExits {
			if ef.Token != "" {
				exitFiles["tok:"+ef.Token] = ef
			}
			exitFiles[tmuxPaneMatchKey(ef.ServerPID, ef.PaneID)] = ef
		}
	}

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

	// Collect pending launches for this host BEFORE acquiring w.mu to preserve
	// strict lock order: tmuxWatchManager.mu -> tmuxHostWatcher.mu (never reverse!).
	var hostPending []*tmuxPendingLaunch
	if exitsOn && w.mgr != nil {
		w.mgr.mu.Lock()
		for _, pl := range w.mgr.pendingLaunches {
			if pl.ownerID == w.key.ownerID && pl.hostID == w.key.hostID {
				cp := *pl
				hostPending = append(hostPending, &cp)
			}
		}
		w.mgr.mu.Unlock()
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
	var exitedPersistJobs []store.ExitedAgent
	var consumedTokens []string

	// Transfer moved live panes between watched sessions on the same tmux server
	// BEFORE running applyScanFull so moved panes preserve their exact instanceID,
	// launchSeq, round, and exitTok instead of allocating a fresh #1 (#5).
	if exitsOn && len(w.sessions) > 1 && len(panes) > 0 {
		paneSessBySrv := map[string]string{}
		for _, p := range panes {
			if !p.PaneDead && p.SessionID != "" {
				paneSessBySrv[tmuxPaneMatchKey(p.ServerPID, p.PaneID)] = p.SessionID
			}
		}
		sessByTmuxID := map[string]*tmuxWatchedSession{}
		for _, sid := range sessIDs {
			ws := w.sessions[sid]
			if ws == nil || ws.tracker == nil {
				continue
			}
			tid := ws.tracker.sessionID
			if tid == "" && ws.sess != nil {
				tid = ws.sess.CurrentTmuxSessionID()
			}
			if tid != "" {
				sessByTmuxID[tid] = ws
			}
		}
		for _, sid := range sessIDs {
			srcWS := w.sessions[sid]
			if srcWS == nil || srcWS.tracker == nil {
				continue
			}
			srcTID := srcWS.tracker.sessionID
			if srcTID == "" && srcWS.sess != nil {
				srcTID = srcWS.sess.CurrentTmuxSessionID()
			}
			for paneID, st := range srcWS.tracker.panes {
				if st == nil {
					continue
				}
				srv := st.serverPID
				if srv == "" {
					srv = srcWS.tracker.serverPID
				}
				dstTID := paneSessBySrv[tmuxPaneMatchKey(srv, paneID)]
				if dstTID == "" || dstTID == srcTID {
					continue
				}
				dstWS := sessByTmuxID[dstTID]
				if dstWS == nil || dstWS == srcWS || dstWS.tracker == nil {
					continue
				}
				if _, exists := dstWS.tracker.panes[paneID]; !exists {
					dstWS.tracker.panes[paneID] = st
				}
				delete(srcWS.tracker.panes, paneID)
			}
		}
	}

	// Load host-level max launchSeq from SQLite once per server so restarts never
	// reset launchSeq to 0 (#4).
	if exitsOn && w.mgr != nil && w.mgr.s != nil && w.key.ownerID > 0 && w.key.hostID > 0 {
		if w.launchSeq == nil {
			w.launchSeq = map[string]int{}
		}
		if w.launchSeqLoaded == nil {
			w.launchSeqLoaded = map[string]bool{}
		}
		if !w.launchSeqLoaded["*"] {
			w.mu.Unlock()
			maxSeqs, ok := w.mgr.s.exitedAgents.maxLaunchSeqsForHost(ctx, w.key.ownerID, w.key.hostID, store.PersistTmux, "")
			w.mu.Lock()
			if ok {
				w.launchSeqLoaded["*"] = true
				for stable, ls := range maxSeqs {
					key := strings.TrimPrefix(stable, "tmux:")
					if ls > w.launchSeq[key] {
						w.launchSeq[key] = ls
					}
				}
			}
		}
	}

	// Track tokens newly attached to live panes in this scan (updated under
	// w.mgr.mu AFTER releasing w.mu to preserve lock order).
	var attachedTokens []string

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
		if exitsOn && ws.tracker != nil && !ws.tracker.persistedLoaded && w.mgr != nil && w.mgr.s != nil && ws.sess.OwnerID > 0 && ws.sess.HostID > 0 {
			sessIDWant := ws.sess.CurrentTmuxSessionID()
			if sessIDWant == "" {
				sessIDWant = ws.tracker.sessionID
			}
			w.mu.Unlock()
			persistedExits, loaded := w.mgr.s.exitedAgents.listForScope(ctx, ws.sess.OwnerID, ws.sess.HostID, store.PersistTmux, seenServerKey, sessIDWant)
			w.mu.Lock()
			if loaded && ws.tracker != nil && !ws.tracker.persistedLoaded {
				ws.tracker.persistedLoaded = true
				for _, rec := range persistedExits {
					if rec.StablePaneID != "" {
						ls := rec.LaunchSeq
						if ls <= 0 {
							ls = 1
						}
						key := strings.TrimPrefix(rec.StablePaneID, "tmux:")
						if ls > w.launchSeq[key] {
							w.launchSeq[key] = ls
						}
					}
					if _, exists := ws.tracker.exited[rec.InstanceID]; exists {
						continue
					}
					pIdx := 0
					if rec.PaneIndex != nil {
						pIdx = *rec.PaneIndex
					}
					ws.tracker.exited[rec.InstanceID] = &tmuxExitedAgent{
						instanceID:   rec.InstanceID,
						launchSeq:    rec.LaunchSeq,
						seq:          rec.Seq,
						paneID:       rec.PaneID,
						agent:        rec.Agent,
						windowID:     rec.WorkspaceID,
						windowIdx:    rec.WorkspaceNum,
						windowName:   rec.WorkspaceLabel,
						paneIdx:      pIdx,
						title:        rec.Title,
						cwd:          rec.Cwd,
						sid:          rec.AgentSession,
						serverPID:    seenSrv,
						round:        rec.Round,
						seen:         rec.Seen,
						seenAt:       rec.SeenAt,
						exitCode:     cloneIntPtr(rec.ExitCode),
						exitSignal:   rec.ExitSignal,
						exitAbnormal: rec.ExitAbnormal,
						confidence:   rec.Confidence,
						source:       rec.Source,
						failed:       rec.FailKind,
						status:       exitedRecordStatus(rec),
						since:        rec.ExitedAt,
						expiresAt:    rec.ExpiresAt,
					}
				}
			}
		}
		res := ws.tracker.applyScanFull(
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
			exitFiles,
		)
		// Bind pending launch tokens to live panes seen in this session.
		if exitsOn && len(hostPending) > 0 && ws.tracker != nil {
			for _, pl := range hostPending {
				if st := ws.tracker.panes[pl.paneID]; st != nil && st.exitTok == "" {
					if pl.serverKey == "" || st.serverPID == "" || pl.serverKey == st.serverPID {
						st.exitTok = pl.exitTok
						if pl.instanceID != "" && !pl.attached {
							st.instanceID = pl.instanceID
							st.launchSeq = pl.launchSeq
						}
						pl.attached = true
						attachedTokens = append(attachedTokens, pl.exitTok)
					}
				}
			}
		}
		if len(res.consumedTokens) > 0 {
			consumedTokens = append(consumedTokens, res.consumedTokens...)
		}
		if exitsOn && len(res.exitedPersists) > 0 && w.mgr != nil && w.mgr.s != nil && ws.sess.OwnerID > 0 && ws.sess.HostID > 0 {
			for _, ex := range res.exitedPersists {
				pIdx := ex.paneIdx
				rec := store.ExitedAgent{
					OwnerID:        ws.sess.OwnerID,
					HostID:         ws.sess.HostID,
					InstanceID:     ex.instanceID,
					Backend:        store.PersistTmux,
					ServerKey:      seenServerKey,
					MuxSession:     res.summary.Session,
					SessionID:      res.summary.SessionID,
					PaneID:         ex.paneID,
					StablePaneID:   fmt.Sprintf("tmux:%s:%s", ex.serverPID, ex.paneID),
					LaunchSeq:      ex.launchSeq,
					WorkspaceID:    ex.windowID,
					WorkspaceLabel: ex.windowName,
					WorkspaceNum:   ex.windowIdx,
					PaneIndex:      &pIdx,
					Agent:          ex.agent,
					Title:          ex.title,
					Cwd:            ex.cwd,
					AgentSession:   ex.sid,
					TerminalID:     tmuxTerminalID(ex.serverPID, ex.paneID, &convoProc{agent: ex.agent, pid: ex.pid, start: ex.start}),
					ExitCode:       cloneIntPtr(ex.exitCode),
					ExitSignal:     ex.exitSignal,
					ExitAbnormal:   ex.exitAbnormal,
					FailKind:       ex.failed,
					Confidence:     ex.confidence,
					Source:         ex.source,
					Seq:            ex.seq,
					Round:          ex.round,
					Seen:           ex.seen,
					SeenAt:         ex.seenAt,
					ExitedAt:       ex.since,
					ExpiresAt:      ex.expiresAt,
				}
				exitedPersistJobs = append(exitedPersistJobs, rec)
			}
		}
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

	if len(attachedTokens) > 0 && w.mgr != nil {
		w.mgr.mu.Lock()
		for _, tok := range attachedTokens {
			if livePL := w.mgr.pendingLaunches[tok]; livePL != nil {
				livePL.attached = true
			}
		}
		w.mgr.mu.Unlock()
	}

	// Handle any pending launch whose agent exited BEFORE the first watcher scan (#9):
	// if its token file is present and its pane is no longer alive, record its exit directly.
	if exitsOn && len(hostPending) > 0 && len(exitFiles) > 0 && w.mgr != nil && w.mgr.s != nil {
		livePaneSet := map[string]bool{}
		for _, p := range panes {
			if !p.PaneDead {
				livePaneSet[p.PaneID] = true
			}
		}
		for _, pl := range hostPending {
			ef, ok := exitFiles["tok:"+pl.exitTok]
			if !ok {
				continue
			}
			if livePaneSet[pl.paneID] {
				continue
			}
			abn, fk, conf := classifyAgentExitDetailed(ef.ExitCode, ef.Signal, "", false)
			srv := pl.serverKey
			if srv == "" {
				srv = ef.ServerPID
			}
			rec := store.ExitedAgent{
				OwnerID:        pl.ownerID,
				HostID:         pl.hostID,
				InstanceID:     pl.instanceID,
				Backend:        store.PersistTmux,
				ServerKey:      tmuxSeenServerKey(w.key.hostConfig, sock, srv),
				MuxSession:     pl.muxSession,
				SessionID:      pl.sessionID,
				PaneID:         pl.paneID,
				StablePaneID:   fmt.Sprintf("tmux:%s:%s", srv, pl.paneID),
				LaunchSeq:      pl.launchSeq,
				WorkspaceID:    "@exited-" + pl.paneID,
				WorkspaceLabel: pl.muxSession,
				Agent:          pl.agent,
				Title:          pl.title,
				Cwd:            pl.cwd,
				ExitCode:       cloneIntPtr(ef.ExitCode),
				ExitSignal:     ef.Signal,
				ExitAbnormal:   abn,
				FailKind:       fk,
				Confidence:     conf,
				Source:         "tmux:hook",
				Seq:            1,
				Round:          1,
				Seen:           !abn,
				ExitedAt:       now.UnixMilli(),
			}
			exitedPersistJobs = append(exitedPersistJobs, rec)
			consumedTokens = append(consumedTokens, pl.exitTok)
			w.mgr.mu.Lock()
			delete(w.mgr.pendingLaunches, pl.exitTok)
			w.mgr.mu.Unlock()
		}
	}

	if len(exitedPersistJobs) > 0 && w.mgr != nil && w.mgr.s != nil {
		for _, rec := range exitedPersistJobs {
			w.mgr.s.exitedAgents.recordExit(context.Background(), rec)
		}
	}
	if len(consumedTokens) > 0 && w.mgr != nil {
		// Delete token files ONLY AFTER exit records have been persisted (#10).
		w.mgr.queueDeleteTokens(w.key, consumedTokens)
	}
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

// syncExitedRecord updates any running tmux watcher's copy of an exited record
// after /api/exited-agents/{seen,unread} mutates it and republishes summaries.
func (m *tmuxWatchManager) syncExitedRecord(ownerID, hostID int64, rec store.ExitedAgent) {
	if m == nil || rec.InstanceID == "" {
		return
	}
	m.mu.Lock()
	var watchers []*tmuxHostWatcher
	for k, w := range m.hosts {
		if k.ownerID == ownerID && (hostID <= 0 || k.hostID == hostID) {
			watchers = append(watchers, w)
		}
	}
	m.mu.Unlock()
	type pubJob struct {
		ws  *tmuxWatchedSession
		seq uint64
		b   []byte
	}
	var jobs []pubJob
	for _, w := range watchers {
		w.mu.Lock()
		for _, ws := range w.sessions {
			if ws.tracker == nil || !ws.tracker.exitedAgentsEnabled {
				continue
			}
			if ex := ws.tracker.exited[rec.InstanceID]; ex != nil {
				ex.seen = rec.Seen
				ex.seenAt = rec.SeenAt
				ex.round = rec.Round
				if rec.Seen {
					ex.seenRound = rec.Round
				} else {
					ex.seenRound = 0
				}
				ex.status = exitedRecordStatus(rec)
				ex.expiresAt = rec.ExpiresAt
				if b, changed := ws.tracker.rebuildSummaryLocked(); changed && len(b) > 0 {
					ws.metaSeq++
					jobs = append(jobs, pubJob{ws: ws, seq: ws.metaSeq, b: b})
				}
			}
		}
		w.mu.Unlock()
	}
	var events *eventHub
	if m.s != nil {
		events = m.s.events
	}
	for _, j := range jobs {
		j.ws.publishMeta(j.seq, j.b, events)
	}
}

// evictExitedInstances removes records evicted by the central per-(owner, host)
// 50-record cap from all running tmux watchers and republishes (#21).
func (m *tmuxWatchManager) evictExitedInstances(ownerID, hostID int64, evicted []string) {
	if m == nil || len(evicted) == 0 {
		return
	}
	m.mu.Lock()
	var watchers []*tmuxHostWatcher
	for k, w := range m.hosts {
		if k.ownerID == ownerID && (hostID <= 0 || k.hostID == hostID) {
			watchers = append(watchers, w)
		}
	}
	m.mu.Unlock()
	type pubJob struct {
		ws  *tmuxWatchedSession
		seq uint64
		b   []byte
	}
	var jobs []pubJob
	for _, w := range watchers {
		w.mu.Lock()
		for _, ws := range w.sessions {
			if ws.tracker == nil || !ws.tracker.exitedAgentsEnabled {
				continue
			}
			removed := false
			for _, id := range evicted {
				if _, ok := ws.tracker.exited[id]; ok {
					delete(ws.tracker.exited, id)
					removed = true
				}
			}
			if removed {
				if b, changed := ws.tracker.rebuildSummaryLocked(); changed && len(b) > 0 {
					ws.metaSeq++
					jobs = append(jobs, pubJob{ws: ws, seq: ws.metaSeq, b: b})
				}
			}
		}
		w.mu.Unlock()
	}
	var events *eventHub
	if m.s != nil {
		events = m.s.events
	}
	for _, j := range jobs {
		j.ws.publishMeta(j.seq, j.b, events)
	}
}

// onSessionBeforeClose runs BEFORE close(s.finished) and before closing the SSH
// transport when a session ends in StateExited (#8). It:
//  1. Checks live tmux panes in the session so a client detach (`Ctrl+B D`) is
//     NEVER mistaken for an agent exit (#12).
//  2. Reads ONLY the session's own exit token files (including pending launches
//     that exited before the first scan, #9) without sweeping other sessions (#10).
//  3. Deletes token files ONLY AFTER SQLite persistence succeeds (#10).
func (s *Server) onSessionBeforeClose(sess *term.Session, state string, client *ssh.Client) {
	if s == nil || sess == nil || state != term.StateExited || client == nil || !s.exitedAgentsEnabled() {
		return
	}
	if sess.CurrentPersistence() != store.PersistTmux {
		return
	}
	s.tmuxWatch.mu.Lock()
	w := s.tmuxWatch.sessToHost[sess.ID]
	s.tmuxWatch.mu.Unlock()

	type paneSnap struct {
		paneID string
		st     tmuxPaneState
	}
	var snaps []paneSnap
	var serverPID, socketPath, sessionName, sessionID, hostCfg string
	var hostKey tmuxHostKey
	seenPane := map[string]bool{}
	if w != nil {
		w.mu.Lock()
		hostKey = w.key
		hostCfg = w.key.hostConfig
		ws := w.sessions[sess.ID]
		if ws != nil && ws.tracker != nil {
			for pid, st := range ws.tracker.panes {
				if st != nil && st.agent != "" {
					cp := *st
					if cp.instanceID == "" {
						cp.instanceID, cp.launchSeq = ws.tracker.allocInstanceID(cp.serverPID, pid)
					}
					snaps = append(snaps, paneSnap{paneID: pid, st: cp})
					seenPane[pid] = true
				}
			}
			serverPID = ws.tracker.serverPID
			socketPath = ws.tracker.socketPath
			sessionName = ws.tracker.sessionName
			sessionID = ws.tracker.sessionID
		}
		w.mu.Unlock()
	}
	if sessionName == "" {
		sessionName = sess.CurrentTmuxSession()
	}
	if sessionID == "" {
		sessionID = sess.CurrentTmuxSessionID()
	}
	if serverPID == "" || socketPath == "" {
		srv, sock := sess.CurrentTmuxServerIdentity()
		if serverPID == "" {
			serverPID = srv
		}
		if socketPath == "" {
			socketPath = sock
		}
	}
	if socketPath == "" {
		socketPath = sess.CurrentTmuxSocket()
	}

	// Also include any pending launches for this session that exited before the
	// first watcher scan observed them (#9).
	s.tmuxWatch.mu.Lock()
	for _, pl := range s.tmuxWatch.pendingLaunches {
		if pl.ownerID != sess.OwnerID || pl.hostID != sess.HostID {
			continue
		}
		if (sessionID != "" && pl.sessionID != "" && pl.sessionID != sessionID) ||
			(sessionID == "" && sessionName != "" && pl.muxSession != "" && pl.muxSession != sessionName) {
			continue
		}
		if seenPane[pl.paneID] {
			// Attach token to matching snapshot if missing.
			for i := range snaps {
				if snaps[i].paneID == pl.paneID && snaps[i].st.exitTok == "" {
					snaps[i].st.exitTok = pl.exitTok
				}
			}
			continue
		}
		snaps = append(snaps, paneSnap{
			paneID: pl.paneID,
			st: tmuxPaneState{
				instanceID: pl.instanceID,
				launchSeq:  pl.launchSeq,
				exitTok:    pl.exitTok,
				serverPID:  pl.serverKey,
				agent:      pl.agent,
				lastTitle:  pl.title,
				lastCwd:    pl.cwd,
				lastWindow: pl.muxSession,
				round:      1,
			},
		})
		seenPane[pl.paneID] = true
	}
	s.tmuxWatch.mu.Unlock()

	if len(snaps) == 0 {
		return
	}

	var readTokens []string
	for _, ps := range snaps {
		if ps.st.exitTok != "" {
			readTokens = append(readTokens, ps.st.exitTok)
		}
	}
	readTokens = sanitizeExitTokens(readTokens)

	// Single SSH check: list live panes in sessionID (to distinguish client detach
	// from real pane exit, #12) AND read ONLY this session's exit token files (#10).
	livePanes := map[string]tmuxLivePaneCheck{}
	exitFiles := map[string]tmuxExitFileRecord{}
	checkCmd := tmuxCheckLiveAndReadExitTokensCommand(socketPath, sessionID, readTokens, nil)
	cctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	res, err := sshx.Exec(cctx, client, checkCmd, 64<<10, sshx.ExecOptions{Interactive: false, AwaitSlot: 0})
	cancel()
	if err == nil && len(res.Out) > 0 {
		for _, field := range strings.Split(string(res.Out), "\x00") {
			if raw, ok := strings.CutPrefix(field, "tmuxlive="); ok {
				livePanes = parseTmuxLiveCheck(raw)
			} else if raw, ok := strings.CutPrefix(field, "tmuxexits="); ok {
				for _, ef := range parseTmuxExitFiles(raw) {
					if ef.Token != "" {
						exitFiles["tok:"+ef.Token] = ef
					}
					exitFiles[tmuxPaneMatchKey(ef.ServerPID, ef.PaneID)] = ef
				}
			}
		}
	}

	nowMs := exitedNow().UnixMilli()
	serverKey := tmuxSeenServerKey(hostCfg, socketPath, serverPID)
	recordedAny := false
	var persistedTokens []string
	for _, ps := range snaps {
		// If the pane is STILL ALIVE in tmux (not dead), the user simply detached
		// the tmux client (`Ctrl+B D`) — NOT an agent exit (#12)!
		if lp, alive := livePanes[ps.paneID]; alive && !lp.Dead {
			continue
		}
		st := ps.st
		srv := st.serverPID
		if srv == "" {
			srv = serverPID
		}
		var ef tmuxExitFileRecord
		hasEF := false
		if st.exitTok != "" {
			if v, ok := exitFiles["tok:"+st.exitTok]; ok {
				ef, hasEF = v, true
			}
		} else if v, ok := exitFiles[tmuxPaneMatchKey(srv, ps.paneID)]; ok {
			ef, hasEF = v, true
		}
		var exitCode *int
		var exitSig string
		var abnormal bool
		var failKind string
		var conf int
		source := "tmux:session_exit"
		if hasEF {
			exitCode = cloneIntPtr(ef.ExitCode)
			exitSig = ef.Signal
			abnormal, failKind, conf = classifyAgentExitDetailed(exitCode, exitSig, "", false)
			source = "tmux:hook"
		} else if lp, ok := livePanes[ps.paneID]; ok && lp.Dead {
			exitCode = cloneIntPtr(lp.DeadStatus)
			exitSig = lp.DeadSignal
			wasActive := st.status == herdr.StatusWorking || st.status == herdr.StatusBlocked
			abnormal, failKind, conf = classifyAgentExitDetailed(exitCode, exitSig, "", wasActive)
			source = "tmux:dead_pane"
		} else if st.exited {
			exitCode = cloneIntPtr(st.exitCode)
			exitSig = st.exitSignal
			abnormal = st.exitAbnormal
			failKind = st.failed
			conf = st.exitConfidence
			if conf <= 0 {
				conf = exitConfInferred
			}
			source = st.exitSource
		} else {
			wasActive := st.status == herdr.StatusWorking || st.status == herdr.StatusBlocked
			abnormal, failKind, conf = classifyAgentExitDetailed(nil, "", "", wasActive)
		}
		round := st.round + 1
		if round <= 0 {
			round = 1
		}
		winID := st.lastWindowID
		if winID == "" {
			winID = fmt.Sprintf("@exited-%s", ps.paneID)
		}
		winName := st.lastWindow
		if winName == "" {
			winName = fmt.Sprintf("window %d", st.lastWinIdx)
		}
		pIdx := st.lastPaneIdx
		rec := store.ExitedAgent{
			OwnerID:        sess.OwnerID,
			HostID:         sess.HostID,
			InstanceID:     st.instanceID,
			Backend:        store.PersistTmux,
			ServerKey:      serverKey,
			MuxSession:     sessionName,
			SessionID:      sessionID,
			PaneID:         ps.paneID,
			StablePaneID:   fmt.Sprintf("tmux:%s:%s", srv, ps.paneID),
			LaunchSeq:      st.launchSeq,
			WorkspaceID:    winID,
			WorkspaceLabel: winName,
			WorkspaceNum:   st.lastWinIdx,
			PaneIndex:      &pIdx,
			Agent:          st.agent,
			Title:          st.lastTitle,
			Cwd:            st.lastCwd,
			AgentSession:   st.sid,
			TerminalID:     tmuxTerminalID(srv, ps.paneID, &convoProc{agent: st.agent, pid: st.pid, start: st.start}),
			ExitCode:       exitCode,
			ExitSignal:     exitSig,
			ExitAbnormal:   abnormal,
			FailKind:       failKind,
			Confidence:     conf,
			Source:         source,
			Seq:            1,
			Round:          round,
			Seen:           !abnormal,
			ExitedAt:       nowMs,
		}
		if _, persisted := s.exitedAgents.recordExit(context.Background(), rec); persisted {
			recordedAny = true
			if hasEF && ef.Token != "" {
				persistedTokens = append(persistedTokens, ef.Token)
			}
			if st.exitTok != "" {
				s.tmuxWatch.mu.Lock()
				delete(s.tmuxWatch.pendingLaunches, st.exitTok)
				s.tmuxWatch.mu.Unlock()
			}
		}
	}
	if len(persistedTokens) > 0 {
		// Delete token files ONLY AFTER SQLite persistence succeeded (#10).
		if delCmd := tmuxDeleteExitTokensCommand(persistedTokens); delCmd != "" {
			dctx, dcancel := context.WithTimeout(context.Background(), 2*time.Second)
			_, derr := sshx.Exec(dctx, client, delCmd, 4<<10, sshx.ExecOptions{Interactive: false, AwaitSlot: 0})
			dcancel()
			if derr != nil && hostKey.ownerID > 0 {
				s.tmuxWatch.queueDeleteTokens(hostKey, persistedTokens)
			}
		}
	}
	if recordedAny && s.events != nil {
		s.events.NotifyAgentsChanged(sess.OwnerID, sess.HostID)
	}
}
