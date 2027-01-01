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
	tmuxPIDNudgeThrottle   = 5 * time.Second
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
	tmuxListPanesCols22    = 22 // previous format adding automatic-rename (col 10) and host_short (col 20)
	tmuxListPanesCols23    = 23 // current format adding tmux server #{start_time} (col 21) before pane_title (col 22)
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
	T              string                    `json:"t"`
	Session        string                    `json:"session"`
	SessionID      string                    `json:"session_id,omitempty"`
	ServerPID      string                    `json:"server_pid,omitempty"`
	SocketPath     string                    `json:"socket_path,omitempty"`
	HostShort      string                    `json:"host_short,omitempty"`
	Workspaces     []herdrWorkspace          `json:"workspaces"`
	Waiting        int                       `json:"waiting"`
	FocusedWindow  string                    `json:"focused_window,omitempty"`
	FocusedPane    string                    `json:"focused_pane,omitempty"`
	FocusedAgent   string                    `json:"focused_agent,omitempty"`
	FocusedCmd     string                    `json:"focused_cmd,omitempty"`
	ScanSeq        uint64                    `json:"scan_seq,omitempty"`
	FGInputSeq     uint64                    `json:"fg_input_seq,omitempty"`
	Lost           bool                      `json:"lost,omitempty"`
	LostAt         int64                     `json:"lost_at,omitempty"`
	GitLandedByCwd map[string]*GitLandedInfo `json:"git_landed_by_cwd,omitempty"`
	// Internal fields populated by HostObserver for Inbox v2 delivery normalization (never serialized).
	inboxRawStatus map[string]string
	inboxRawMarks  map[string]string
}

// tmuxPaneRecord is one row from the fixed read-only `tmux list-panes -a -F ...` query.
type tmuxPaneRecord struct {
	SocketPath          string
	ServerPID           string
	ServerStart         string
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
	CorralExitTok       string
	CorralOrigPID       int64
	CorralStarting      bool
	CorralStartUntil    int64
	Ephemeral           bool
	HostShort           string
	PaneTitle           string
	// Pre-collected live Antigravity CLI evidence (populated during tmux scan).
	AgyTurnState      string // "working" | "complete" | ""
	AgyTurnMark       string // monotonic step mark from transcript_full.jsonl
	AgyScreenWaitKind string // "approve" | "question" | ""
	AgyScreenIdle     bool   // true when live capture shows idle PromptModel box
	AgyScreenActive   bool   // true when live capture shows active working footer/spinner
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

// splitUnescapeTmuxLineCols decodes one `tmux list-panes -a -F ...` line character
// by character according to tmux's escaping rules (`\\` -> `\`, `\ooo` -> byte).
// Unescaped 0x1F bytes (including tmux 3.5a's `\037` escape sequence and raw
// 0x1F from older tmux versions) act as field boundaries up to the last column
// (pane_title). When formatV2 is false, supports the 22-column format
// (window_zoomed_flag at col 9, automatic-rename at col 10, host_short at col 20),
// the 20-column format, and the 19-column format. When formatV2 is true, parses
// the explicit 23-column format (adding #{start_time} at col 21).
func splitUnescapeTmuxLineCols(line string, formatV2 bool) ([]string, bool) {
	defaultMax := tmuxListPanesCols22
	if formatV2 {
		defaultMax = tmuxListPanesCols23
	}
	fields := make([]string, 0, defaultMax)
	buf := make([]byte, 0, 64)
	maxCols := defaultMax

	flushField := func() bool {
		f := string(buf)
		buf = buf[:0]
		fields = append(fields, f)
		switch len(fields) {
		case 10:
			// Disambiguate 19-col (col 9 is %N pane_id) vs 20/22/23-col (col 9 is 0/1 window_zoomed_flag).
			if !formatV2 && tmuxPane.MatchString(f) {
				maxCols = tmuxListPanesCols19
			} else if isZeroOrOne(f) {
				maxCols = defaultMax
			} else {
				return false
			}
		case 11:
			if maxCols == defaultMax {
				// Disambiguate 20-col (col 10 is %N pane_id) vs 22/23-col (col 10 is 0/1 automatic-rename).
				if !formatV2 && tmuxPane.MatchString(f) {
					maxCols = tmuxListPanesCols20
				} else if !isZeroOrOne(f) {
					return false
				}
			}
		case 12:
			if maxCols == defaultMax && !tmuxPane.MatchString(f) {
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

type tmuxDeadFieldMeta struct {
	corralExitTok    string
	corralOrigPID    int64
	corralStarting   bool
	corralStartUntil int64
}

// parseTmuxDeadFieldWithMeta validates the #{pane_dead} column, accepting:
//   - "0" -> alive pane
//   - "1" -> dead pane (legacy format without status/signal)
//   - "1:<status>:<signal>" -> dead pane with optional #{pane_dead_status} and #{pane_dead_signal}
//   - "1:<status>:<signal>:<tok>:<orig_pid>:<starting>:<start_until>" -> Corral-managed dead pane
func parseTmuxDeadFieldWithMeta(s string) (dead bool, status *int, signal string, meta tmuxDeadFieldMeta, ok bool) {
	if s == "0" {
		return false, nil, "", meta, true
	}
	if s == "1" {
		return true, nil, "", meta, true
	}
	if !strings.HasPrefix(s, "1:") {
		return false, nil, "", meta, false
	}
	rest := s[2:]
	parts := strings.Split(rest, ":")
	if len(parts) != 2 && len(parts) != 6 {
		return false, nil, "", meta, false
	}
	stStr, sigStr := parts[0], parts[1]
	if stStr != "" {
		if !isDigits(stStr) && !(strings.HasPrefix(stStr, "-") && len(stStr) > 1 && isDigits(stStr[1:])) {
			return false, nil, "", meta, false
		}
		v, err := strconv.Atoi(stStr)
		if err != nil {
			return false, nil, "", meta, false
		}
		status = &v
	}
	if sigStr != "" {
		if len(sigStr) > 32 {
			return false, nil, "", meta, false
		}
		for i := 0; i < len(sigStr); i++ {
			c := sigStr[i]
			if !((c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_') {
				return false, nil, "", meta, false
			}
		}
		signal = sigStr
	}
	if len(parts) == 6 {
		if exitedTokenRE.MatchString(parts[2]) {
			meta.corralExitTok = parts[2]
		}
		if parts[3] != "" && isDigits(parts[3]) {
			meta.corralOrigPID, _ = strconv.ParseInt(parts[3], 10, 64)
		}
		meta.corralStarting = parts[4] == "1"
		if parts[5] != "" && isDigits(parts[5]) {
			meta.corralStartUntil, _ = strconv.ParseInt(parts[5], 10, 64)
		}
	}
	return true, status, signal, meta, true
}

// parseTmuxListPanes parses live panes from `tmux list-panes -a -F ...` (skipping
// dead panes so live terminal/conversation locators never bind a dead TTY).
func parseTmuxListPanes(raw string) []tmuxPaneRecord {
	return parseTmuxListPanesOpts(raw, false, false)
}

// parseTmuxListPanesWithDead parses both live and remain-on-exit dead panes from
// `tmux list-panes -a -F ...`, preserving dead exit status and signal metadata
// for the tmux agent watcher.
func parseTmuxListPanesWithDead(raw string) []tmuxPaneRecord {
	return parseTmuxListPanesOpts(raw, true, false)
}

func parseTmuxListPanesOpts(raw string, includeDead bool, formatV2 bool) []tmuxPaneRecord {
	out, _ := parseTmuxListPanesOptsChecked(raw, includeDead, formatV2)
	return out
}

func parseTmuxListPanesOptsChecked(raw string, includeDead bool, formatV2 bool) ([]tmuxPaneRecord, bool) {
	if strings.TrimSpace(raw) == "" {
		return nil, false
	}
	var out []tmuxPaneRecord
	incomplete := false
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			continue
		}
		f, ok := splitUnescapeTmuxLineCols(line, formatV2)
		if !ok {
			incomplete = true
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
		hasStartTime := false
		switch len(f) {
		case tmuxListPanesCols20:
			if !isZeroOrOne(f[9]) {
				incomplete = true
				continue
			}
			winZoomed = f[9] == "1"
			base = 10
		case tmuxListPanesCols22:
			if !isZeroOrOne(f[9]) || !isZeroOrOne(f[10]) {
				incomplete = true
				continue
			}
			winZoomed = f[9] == "1"
			winAutoRename = f[10] == "1"
			winAutoRenameSet = true
			hasHostShort = true
			base = 11
		case tmuxListPanesCols23:
			if !isZeroOrOne(f[9]) || !isZeroOrOne(f[10]) {
				incomplete = true
				continue
			}
			winZoomed = f[9] == "1"
			winAutoRename = f[10] == "1"
			winAutoRenameSet = true
			hasHostShort = true
			hasStartTime = true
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
		serverStart := ""
		paneTitle := f[base+9]
		if hasHostShort {
			hostShort = f[base+9]
			if !isValidTmuxHostShort(hostShort) {
				incomplete = true
				continue
			}
			if hasStartTime {
				if f[base+10] != "" && !isDigits(f[base+10]) {
					incomplete = true
					continue
				}
				serverStart = f[base+10]
				paneTitle = f[base+11]
			} else {
				paneTitle = f[base+10]
			}
		}

		// Strict validation of every structural field; any failure marks the scan incomplete.
		if !isValidReportedTmuxSocketPath(sock) {
			incomplete = true
			continue
		}
		if !isDigits(serverPID) || !tmuxSessionIDRE.MatchString(sessionID) || !isDigits(attachedStr) {
			incomplete = true
			continue
		}
		srvPIDNum, err := strconv.ParseInt(serverPID, 10, 64)
		if err != nil || srvPIDNum <= 0 {
			incomplete = true
			continue
		}
		if !tmuxWindowIDRE.MatchString(windowID) || !isDigits(winIdxStr) || !isZeroOrOne(winActiveStr) {
			incomplete = true
			continue
		}
		if !tmuxPane.MatchString(paneID) || !isDigits(paneIdxStr) || !isDigits(panePIDStr) {
			incomplete = true
			continue
		}
		panePID, err := strconv.ParseInt(panePIDStr, 10, 64)
		if err != nil || panePID <= 0 {
			incomplete = true
			continue
		}
		var paneDead bool
		var deadStatus *int
		var deadSignal string
		var deadMeta tmuxDeadFieldMeta
		if includeDead {
			var deadOK bool
			paneDead, deadStatus, deadSignal, deadMeta, deadOK = parseTmuxDeadFieldWithMeta(paneDeadStr)
			if !isZeroOrOne(paneActiveStr) || !deadOK || !isZeroOrOne(ephemeralStr) {
				incomplete = true
				continue
			}
			if ephemeralStr == "1" {
				continue
			}
		} else {
			if !isZeroOrOne(paneActiveStr) || !isZeroOrOne(paneDeadStr) || !isZeroOrOne(ephemeralStr) {
				incomplete = true
				continue
			}
			if paneDeadStr == "1" || ephemeralStr == "1" {
				continue
			}
		}
		if !tmuxTTYRE.MatchString(tty) {
			incomplete = true
			continue
		}
		if strings.ContainsAny(curPath, "\r\n\x00") {
			incomplete = true
			continue
		}
		attached, err := strconv.Atoi(attachedStr)
		if err != nil {
			incomplete = true
			continue
		}
		winIdx, err := strconv.Atoi(winIdxStr)
		if err != nil {
			incomplete = true
			continue
		}
		paneIdx, err := strconv.Atoi(paneIdxStr)
		if err != nil {
			incomplete = true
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
			ServerStart:         serverStart,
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
			CorralExitTok:       deadMeta.corralExitTok,
			CorralOrigPID:       deadMeta.corralOrigPID,
			CorralStarting:      deadMeta.corralStarting,
			CorralStartUntil:    deadMeta.corralStartUntil,
			Ephemeral:           false,
			HostShort:           sanitizeTmuxText(hostShort, 128),
			PaneTitle:           sanitizeTmuxText(paneTitle, 120),
		})
	}
	return out, incomplete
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

// tmuxCanonicalProcIdentity builds a watcher-independent process occupant
// identity shared by BOTH tmux_watch.go and host_observer.go so live sessions
// and HostObserver produce byte-identical Inbox v2 event_key and turn_mark.
func tmuxCanonicalProcIdentity(p *convoProc, serverPID, paneID string) string {
	if p != nil && p.pid > 0 && p.start > 0 {
		return fmt.Sprintf("%d:%d", p.pid, p.start)
	}
	if p != nil && p.pid > 0 {
		return fmt.Sprintf("pid:%d", p.pid)
	}
	if p != nil && p.sid != "" && p.sid != convoNoSession {
		return "sid:" + p.sid
	}
	if serverPID != "" && paneID != "" {
		return serverPID + ":" + paneID
	}
	return "pane:" + paneID
}

func tmuxCanonicalProcIdentityFromState(ps *tmuxPaneState, paneID string) string {
	if ps == nil {
		return "pane:" + paneID
	}
	if ps.pid > 0 && ps.start > 0 {
		return fmt.Sprintf("%d:%d", ps.pid, ps.start)
	}
	if ps.pid > 0 {
		return fmt.Sprintf("pid:%d", ps.pid)
	}
	if ps.sid != "" && ps.sid != convoNoSession {
		return "sid:" + ps.sid
	}
	if ps.serverPID != "" && paneID != "" {
		return ps.serverPID + ":" + paneID
	}
	return "pane:" + paneID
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
	agyIdleConflict    bool
}

var agyTmuxWorkingTitleRe = regexp.MustCompile(`(?i)(?:^[⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏⢿⣻⣽⣾⣷⣯⣟⡿⏳]\s|\b(?:working|thinking|running)\b)`)

func agyTmuxTitleWorking(title string) bool {
	t := strings.TrimSpace(title)
	if t == "" {
		return false
	}
	return agyTmuxWorkingTitleRe.MatchString(t)
}

// parseTmuxAgyTranscriptTail infers Antigravity CLI's current turn state and a
// monotonic step mark from the tail of transcript_full.jsonl.
//   - "working": latest real turn is still executing (USER_INPUT, PLANNER_RESPONSE
//     with pending tool_calls, or GENERIC tool result awaiting next planner step).
//   - "complete": latest real turn ended explicitly (PLANNER_RESPONSE with no
//     tool_calls, ERROR_MESSAGE, or final swarm_wait DONE).
//   - "": no parseable real turn row in tail.
func parseTmuxAgyTranscriptTail(raw []byte) (turnState, turnMark string) {
	if len(raw) == 0 {
		return "", ""
	}
	var (
		maxStep    = -1
		lastType   string
		state      string
		pendingCnt int
		pendingRaw []string
	)
	for _, line := range bytes.Split(raw, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var r struct {
			StepIndex *int   `json:"step_index"`
			Type      string `json:"type"`
			Status    string `json:"status"`
			Content   string `json:"content"`
			ToolCalls []struct {
				Name string `json:"name"`
			} `json:"tool_calls"`
		}
		if json.Unmarshal(line, &r) != nil || r.Type == "" {
			continue
		}
		if r.StepIndex != nil && *r.StepIndex > maxStep {
			maxStep = *r.StepIndex
		}
		switch r.Type {
		case "USER_INPUT":
			if !strings.Contains(r.Content, "<USER_REQUEST>") && strings.Contains(r.Content, "<SYSTEM_MESSAGE>") {
				continue
			}
			pendingCnt = 0
			pendingRaw = nil
			state = "working"
			lastType = r.Type
		case "PLANNER_RESPONSE":
			pendingCnt = len(r.ToolCalls)
			pendingRaw = pendingRaw[:0]
			for _, tc := range r.ToolCalls {
				pendingRaw = append(pendingRaw, tc.Name)
			}
			if pendingCnt > 0 {
				state = "working"
			} else {
				state = "complete"
			}
			lastType = r.Type
		case "GENERIC":
			rawTool := ""
			if len(pendingRaw) > 0 {
				rawTool = pendingRaw[0]
				pendingRaw = pendingRaw[1:]
			}
			if pendingCnt > 0 {
				pendingCnt--
			}
			if rawTool == "swarm_wait" && strings.EqualFold(strings.TrimSpace(r.Status), "DONE") && pendingCnt == 0 {
				state = "complete"
			} else {
				state = "working"
			}
			lastType = r.Type
		case "ERROR_MESSAGE":
			pendingCnt = 0
			pendingRaw = nil
			state = "complete"
			lastType = r.Type
		}
	}
	if state == "" {
		return "", ""
	}
	if maxStep >= 0 {
		turnMark = fmt.Sprintf("agy:%d:%s:%s", maxStep, lastType, state)
	}
	return state, turnMark
}

var (
	agyTmuxActiveFooterRe = regexp.MustCompile(`(?i)^[ \t]*esc[ \t]+to[ \t]+cancel\b|^[ \t]*[⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏][ \t]+\S|^[ \t]*(?:working|thinking)\.{0,3}(?:[ \t]*\([0-9]+s\)|[ \t]+·|[ \t]*$)`)
	agyTmuxActiveAboveRe  = regexp.MustCompile(`(?i)^[ \t]*[⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏][ \t]+\S|^[ \t]*[○◐◌][ \t]+(?:running|working|thinking|generating)\b`)
	agyTmuxQueuedCueRe    = regexp.MustCompile(`(?i)\b(?:alt\+m[ \t]+to[ \t]+send[ \t]+immediately|press[ \t]+(?:up|↑)[ \t]+to[ \t]+edit[ \t]+queued[ \t]+messages)\b`)
	agyTmuxPausedCueRe    = regexp.MustCompile(`(?i)\bpaused\b`)
)

// classifyTmuxAgyScreen evaluates a live Antigravity CLI tmux pane capture for
// active waiting dialogs, active execution cues, or an idle PromptModel box.
func classifyTmuxAgyScreen(screen string) (waitKind string, isIdle bool, isActive bool) {
	if strings.TrimSpace(screen) == "" {
		return "", false, false
	}
	if waits, kind, _ := classifyAgyBgWait(screen); waits {
		return string(kind), false, false
	}
	plain := panelSGR.ReplaceAllString(strings.NewReplacer("\x00", "", "\r", "").Replace(screen), "")
	lines := strings.Split(strings.TrimRight(plain, "\n"), "\n")
	if top, bot, ok := agyBoxBounds(lines); ok {
		hasQueuedCue := false
		hasPausedCue := false
		for i := bot + 1; i < len(lines); i++ {
			trimmed := strings.TrimSpace(lines[i])
			if agyWorkingCancelRe.MatchString(lines[i]) || agyTmuxActiveFooterRe.MatchString(trimmed) {
				return "", false, true
			}
			if agyTmuxQueuedCueRe.MatchString(lines[i]) {
				hasQueuedCue = true
			}
			if agyTmuxPausedCueRe.MatchString(lines[i]) {
				hasPausedCue = true
			}
		}
		aboveStart := max(0, top-10)
		for i := top - 1; i >= aboveStart; i-- {
			if agyCol0AssistantRe.MatchString(lines[i]) {
				break
			}
			if agyTmuxActiveAboveRe.MatchString(lines[i]) {
				return "", false, true
			}
			if agyQueuedPausedRe.MatchString(lines[i]) {
				hasPausedCue = true
				continue
			}
			if agyTmuxQueuedCueRe.MatchString(lines[i]) {
				if agyTmuxPausedCueRe.MatchString(lines[i]) {
					hasPausedCue = true
				} else {
					hasQueuedCue = true
				}
			}
		}
		if hasQueuedCue && !hasPausedCue {
			return "", false, false
		}
		return "", true, false
	}
	tailStart := len(lines) - 10
	if tailStart < 0 {
		tailStart = 0
	}
	for i := tailStart; i < len(lines); i++ {
		if agyCol0AssistantRe.MatchString(lines[i]) {
			continue
		}
		if agyTmuxActiveFooterRe.MatchString(strings.TrimSpace(lines[i])) {
			return "", false, true
		}
	}
	return "", false, false
}

func inferTmuxRawStatus(pane tmuxPaneRecord, p *convoProc, cands []convoCand, hostNow int64, prev *tmuxPaneState, now time.Time) tmuxRawInference {
	// Live Antigravity CLI screen evidence: when the live tmux capture shows an
	// idle PromptModel input box with no active spinner, waiting dialog, or
	// working title, it overrides a stale JSONL "working" tail (e.g. a 429 or
	// API error whose step_type=17 ERROR_MESSAGE is written only to
	// conversations/<sid>.db and omitted from transcript_full.jsonl).
	agyScreenShowsIdle := p.agent == "agy" &&
		pane.AgyScreenIdle &&
		!pane.AgyScreenActive &&
		pane.AgyScreenWaitKind == "" &&
		!agyTmuxTitleWorking(pane.PaneTitle)

	// Live Antigravity CLI working/waiting evidence takes precedence over a
	// cached idle prev.convoStatus so newly opened dialogs or active tool calls
	// are never masked by a stale idle snapshot.
	hasLiveAgyActiveOrWait := p.agent == "agy" && (pane.AgyScreenWaitKind != "" ||
		(pane.AgyTurnState == "working" && !agyScreenShowsIdle) ||
		pane.AgyScreenActive ||
		agyTmuxTitleWorking(pane.PaneTitle))

	// Prefer fresh live conversation status when it matches the exact same process.
	if prev != nil && prev.convoPID == p.pid && prev.convoStart == p.start && prev.convoStatus != "" && now.Sub(prev.convoAt) < tmuxConvoStatusFresh {
		switch prev.convoStatus {
		case "waiting":
			if tmuxWaitingAnswerable(prev.convoWaitingFor) {
				return tmuxRawInference{status: herdr.StatusBlocked, waitKind: tmuxWaitKindFor(p.agent, prev.convoWaitingFor)}
			}
			return tmuxRawInference{status: herdr.StatusIdle}
		case "busy", "shell":
			if p.agent == "agy" && pane.AgyScreenWaitKind != "" {
				return tmuxRawInference{status: herdr.StatusBlocked, waitKind: pane.AgyScreenWaitKind, codexTurnMark: pane.AgyTurnMark}
			}
			if agyScreenShowsIdle {
				return tmuxRawInference{
					status:           herdr.StatusIdle,
					explicitComplete: true,
					codexTurnMark:    pane.AgyTurnMark,
					agyIdleConflict:  pane.AgyTurnState == "working",
				}
			}
			return tmuxRawInference{status: herdr.StatusWorking}
		case "idle":
			if !hasLiveAgyActiveOrWait {
				return tmuxRawInference{
					status:           herdr.StatusIdle,
					explicitComplete: true,
					codexTurnMark:    pane.AgyTurnMark,
					agyIdleConflict:  agyScreenShowsIdle && pane.AgyTurnState == "working",
				}
			}
		}
	}

	switch p.agent {
	case "agy":
		if pane.AgyScreenWaitKind != "" {
			return tmuxRawInference{status: herdr.StatusBlocked, waitKind: pane.AgyScreenWaitKind, codexTurnMark: pane.AgyTurnMark}
		}
		if pane.AgyScreenActive || agyTmuxTitleWorking(pane.PaneTitle) {
			return tmuxRawInference{status: herdr.StatusWorking, codexTurnMark: pane.AgyTurnMark}
		}
		if pane.AgyScreenIdle {
			return tmuxRawInference{
				status:           herdr.StatusIdle,
				explicitComplete: true,
				codexTurnMark:    pane.AgyTurnMark,
				agyIdleConflict:  pane.AgyTurnState == "working",
			}
		}
		if pane.AgyTurnState == "working" {
			return tmuxRawInference{status: herdr.StatusWorking, codexTurnMark: pane.AgyTurnMark}
		}
		if pane.AgyTurnState == "complete" {
			return tmuxRawInference{status: herdr.StatusIdle, explicitComplete: true, codexTurnMark: pane.AgyTurnMark}
		}
		switch p.procStatus {
		case "waiting":
			if tmuxWaitingAnswerable(p.waitingFor) {
				return tmuxRawInference{status: herdr.StatusBlocked, waitKind: tmuxWaitKindFor(p.agent, p.waitingFor), codexTurnMark: pane.AgyTurnMark}
			}
			return tmuxRawInference{status: herdr.StatusIdle, explicitComplete: true, codexTurnMark: pane.AgyTurnMark}
		case "busy", "shell":
			return tmuxRawInference{status: herdr.StatusWorking, codexTurnMark: pane.AgyTurnMark}
		case "idle":
			return tmuxRawInference{status: herdr.StatusIdle, explicitComplete: true, codexTurnMark: pane.AgyTurnMark}
		}
		wrote := procWrote(*p, cands)
		if wrote > 0 && hostNow > 0 && hostNow-wrote <= tmuxActiveWriteWindow.Milliseconds() {
			return tmuxRawInference{status: herdr.StatusWorking, codexTurnMark: pane.AgyTurnMark}
		}
		return tmuxRawInference{status: herdr.StatusIdle, codexTurnMark: pane.AgyTurnMark}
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
	instanceID  string
	exitTok     string
	occupantID  string
	serverPID   string
	serverStart string
	panePID     int64
	agent       string
	pid         int64
	start       int64
	sid         string
	status      string
	waitKind    string
	round       int64
	seenRound   int64
	since       int64
	turnStart   int64

	suppressedRound  int64
	interrupted      bool
	exited           bool
	exitCode         *int
	exitSignal       string
	exitAbnormal     bool
	exitConfidence   int
	exitSource       string
	failed           string
	agyFailedRound   int64
	agyFailedSeq     uint64
	agyLogPath       string
	agyErrProbeAt    time.Time
	agyErrProbeMark  string
	agyErrProbeTries int
	suppressArmFrom  int64
	suppressArmUntil time.Time
	codexTurnMark    string
	deliveryTurnMark string
	lastWrote        int64

	lastTitle        string
	lastCwd          string
	lastWindow       string
	lastWindowID     string
	lastWinIdx       int
	lastPaneIdx      int
	missingProcScans int

	convoStatus     string
	convoWaitingFor string
	convoAt         time.Time
	convoPID        int64
	convoStart      int64
}

type tmuxExitedAgent struct {
	instanceID      string
	exitTok         string
	consumedTok     string
	seq             int64
	paneID          string
	panePID         int64
	agent           string
	windowID        string
	windowIdx       int
	windowName      string
	paneIdx         int
	title           string
	cwd             string
	sid             string
	serverPID       string
	serverStart     string
	pid             int64
	start           int64
	round           int64
	seenRound       int64
	seen            bool
	seenAt          int64
	exitCode        *int
	exitSignal      string
	exitReason      string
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
	roundSeq            int64
	serverPID           string
	serverStart         string
	socketPath          string
	sessionID           string
	sessionName         string
	serverLost          bool
	focusedWindow       string
	focusedPane         string
	focusedCmd          string
	inView              map[string]bool
	panes               map[string]*tmuxPaneState
	exited              map[string]*tmuxExitedAgent // keyed by instanceID
	evicted             map[string]int64            // instanceID -> evictedAtMs tombstones (R3-7)
	lastSummary         *tmuxSummary
	lastJSON            []byte
	lastSemanticJSON    []byte
	scanSeq             uint64
	fgInputSeq          uint64
	scanProcIncomplete  bool
	boundWrapperAlive   map[string]bool
	boundChildAlive     map[string]bool
	decorateBg          func([]herdrWorkspace)
}

func newTmuxSessionTracker() *tmuxSessionTracker {
	return &tmuxSessionTracker{
		panes:   map[string]*tmuxPaneState{},
		exited:  map[string]*tmuxExitedAgent{},
		evicted: map[string]int64{},
	}
}

func isPlainShellCmd(cmd string) bool {
	c := strings.ToLower(strings.TrimSpace(cmd))
	c = strings.TrimPrefix(c, "-")
	switch c {
	case "sh", "bash", "zsh", "fish", "dash", "ash", "ksh", "csh", "tcsh", "nu", "elvish", "xonsh":
		return true
	}
	return false
}

func (tr *tmuxSessionTracker) markEvictedLocked(instID string, nowMs int64) {
	if instID == "" {
		return
	}
	if tr.evicted == nil {
		tr.evicted = map[string]int64{}
	}
	tr.evicted[instID] = nowMs
	if len(tr.evicted) > exitedEvictedTombstoneMaxPerHost {
		type kv struct {
			id string
			at int64
		}
		all := make([]kv, 0, len(tr.evicted))
		for id, at := range tr.evicted {
			all = append(all, kv{id: id, at: at})
		}
		sort.Slice(all, func(i, j int) bool {
			if all[i].at != all[j].at {
				return all[i].at < all[j].at
			}
			return all[i].id < all[j].id
		})
		for i := 0; i < len(all)-exitedEvictedTombstoneMaxPerHost; i++ {
			delete(tr.evicted, all[i].id)
		}
	}
}

func (tr *tmuxSessionTracker) computeInstanceID(serverPID, serverStart, paneID string, procPID, procStart, panePID int64) string {
	if !tr.exitedAgentsEnabled {
		return ""
	}
	srvKey := tmuxServerIdentityKey(serverPID, serverStart)
	procKey := tmuxProcIdentityKey(procPID, procStart, panePID, 0)
	return exitedAgentInstanceID(tr.srv, tr.ownerID, tr.hostID, store.PersistTmux, srvKey, paneID, procKey)
}

func (tr *tmuxSessionTracker) pruneAndCapExitedLocked(nowMs int64) {
	if len(tr.exited) == 0 {
		return
	}
	for id, ex := range tr.exited {
		if ex.expiresAt > 0 && nowMs >= ex.expiresAt {
			delete(tr.exited, id)
			tr.markEvictedLocked(id, nowMs)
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
		tr.markEvictedLocked(cands[i].id, nowMs)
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
		if tr.evicted[ex.instanceID] > 0 {
			return ex
		}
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

type tmuxAgyErrProbe struct {
	paneID    string
	pane      herdr.Pane
	serverPID string
	round     int64
	logPath   string
	sid       string
}

const (
	tmuxAgyErrProbeMinInterval = 10 * time.Second
	tmuxAgyErrProbeMaxTries    = 3
)

type tmuxTransitionResult struct {
	summary         tmuxSummary
	summaryBytes    []byte
	changed         bool
	notifyChanged   bool
	transitions     []tmuxTransitionEvent
	agyErrProbes    []tmuxAgyErrProbe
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
	scanProcIncomplete := tr.scanProcIncomplete
	tr.scanProcIncomplete = false
	boundWrapperAlive := tr.boundWrapperAlive
	tr.boundWrapperAlive = nil
	boundChildAlive := tr.boundChildAlive
	tr.boundChildAlive = nil
	matchBoundMap := func(m map[string]bool, srvPID, srvStart, paneID string) bool {
		if len(m) == 0 {
			return false
		}
		if srvStart != "" {
			if m[tmuxPaneMatchKey(tmuxServerIdentityKey(srvPID, srvStart), paneID)] {
				return true
			}
			// Never match another server lifecycle that collided on bare srvPID when
			// both sides carry server_start; fall back to bare srvPID only for legacy
			// records without server_start.
			return m[tmuxPaneMatchKey(srvPID, paneID)]
		}
		return m[tmuxPaneMatchKey(srvPID, paneID)]
	}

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
			b, changed, notifyChanged := tr.diffAndStoreSummaryLocked(sum)
			res.summary = sum
			res.summaryBytes = b
			res.changed = changed
			res.notifyChanged = notifyChanged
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
	matchExitFile := func(serverPID, paneID, wantTok string, wantPanePID int64) (tmuxExitFileRecord, bool) {
		if len(exitFiles) == 0 {
			return tmuxExitFileRecord{}, false
		}
		pidMatches := func(ef tmuxExitFileRecord) bool {
			return ef.PanePID == 0 || wantPanePID == 0 || ef.PanePID == wantPanePID
		}
		if wantTok != "" {
			if ef, ok := exitFiles["tok:"+wantTok]; ok && pidMatches(ef) {
				usedExitFiles["tok:"+wantTok] = true
				return ef, true
			}
			for k, ef := range exitFiles {
				if ef.Token == wantTok && pidMatches(ef) {
					usedExitFiles[k] = true
					return ef, true
				}
			}
			// Instance owns a specific token: never steal another instance's token file.
			return tmuxExitFileRecord{}, false
		}
		// Without an explicit token, only match tokenless exit records (unit tests / legacy).
		pk := tmuxPaneMatchKey(serverPID, paneID)
		if ef, ok := exitFiles[pk]; ok && ef.Token == "" && pidMatches(ef) {
			usedExitFiles[pk] = true
			return ef, true
		}
		return tmuxExitFileRecord{}, false
	}

	for _, pane := range sessPanes {
		if tr.serverStart == "" && pane.ServerStart != "" {
			tr.serverStart = pane.ServerStart
		}
		proc := matched[tmuxPaneMatchKey(pane.ServerPID, pane.PaneID)]
		if proc == nil {
			// Dead pane (remain-on-exit=on): transition tracked agent into tr.exited
			// and persist to SQLite immediately so it survives restarts and obeys
			// retention caps/TTLs.
			if tr.exitedAgentsEnabled && pane.PaneDead {
				if prev := tr.panes[pane.PaneID]; prev != nil && prev.agent != "" {
					// P1-7: If the bound agent child process is still alive after the
					// wrapper shell exited early, do NOT emit a premature exit record.
					if matchBoundMap(boundChildAlive, pane.ServerPID, pane.ServerStart, pane.PaneID) {
						presentAgents[pane.PaneID] = true
						continue
					}
					// Review #10: If pane_pid changed (pane was respawned to another
					// process) or stale CorralOrigPID disagrees with pane.PanePID,
					// NEVER attribute this dead pane's exit to prev.
					if (prev.panePID > 0 && pane.PanePID > 0 && prev.panePID != pane.PanePID) ||
						(pane.CorralOrigPID > 0 && pane.PanePID > 0 && pane.CorralOrigPID != pane.PanePID) {
						continue
					}
					presentAgents[pane.PaneID] = true
					if prev.serverStart == "" {
						prev.serverStart = pane.ServerStart
					}
					if prev.panePID == 0 {
						prev.panePID = pane.PanePID
					}
					if prev.instanceID == "" {
						prev.instanceID = tr.computeInstanceID(prev.serverPID, prev.serverStart, pane.PaneID, prev.pid, prev.start, prev.panePID)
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
					// P1-6 (v9 §1/§2): Under remain-on-exit, tmux #{pane_dead_status} is the
					// wrapper shell's exit status (not a verified agent body exit). Never adopt
					// pane_dead_status/pane_dead_signal directly as an explicit agent exit code;
					// explicit exit adoption comes strictly from evaluateWrapperExit (or legacy v2 hook).
					var exitCode *int
					exitSig := ""
					exitSource := "tmux:dead_pane"
					consumedTok := ""
					abnormal := false
					failKind := ""
					conf := exitConfInferred
					if ef, ok := matchExitFile(pane.ServerPID, pane.PaneID, prev.exitTok, prev.panePID); ok {
						if ef.Signal != "" {
							exitSig = ef.Signal
						}
						if ef.ExitCode != nil {
							exitCode = cloneIntPtr(ef.ExitCode)
						}
						exitSource = "tmux:hook"
						consumedTok = ef.Token
						if ef.Token != "" {
							res.consumedTokens = append(res.consumedTokens, ef.Token)
						}
						wasActive := prev.status == herdr.StatusWorking || prev.status == herdr.StatusBlocked
						abnormal, failKind, conf = classifyAgentExitDetailed(exitCode, exitSig, "", wasActive)
					}
					delete(tr.panes, pane.PaneID)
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
					prev.exitCode = cloneIntPtr(exitCode)
					prev.exitSignal = exitSig
					prev.exitAbnormal = abnormal
					prev.exitConfidence = conf
					prev.exitSource = exitSource
					prev.failed = failKind
					prev.since = now.UnixMilli()
					// Keep prev.exited=false until buildExitedRecordLocked finishes so
					// live -> dead-pane abnormal transitions allocate a fresh round > prev.round
					// and clear seenRound (R3-6).
					exRec := tr.buildExitedRecordLocked(pane.PaneID, prev, now.UnixMilli(), allocRound, nil, false)
					prev.exited = true
					exRec.consumedTok = consumedTok
					merged := tr.mergeExitedLocked(exRec, now.UnixMilli())
					merged.consumedTok = consumedTok
					res.exitedPersists = append(res.exitedPersists, merged)
				}
			} else if tr.exitedAgentsEnabled && !pane.PaneDead {
				// Transient /proc miss protection (R3-5): if the pane is STILL ALIVE
				// with the exact same pane_pid (either the agent itself IS the pane root
				// process, or pane_current_command has not returned to a plain shell for
				// up to 2 consecutive scans), keep the live occupant instead of emitting
				// a spurious exit_unknown record for a still-running agent.
				if prev := tr.panes[pane.PaneID]; prev != nil && prev.agent != "" && prev.panePID > 0 && pane.PanePID == prev.panePID {
					sameRootAgent := prev.pid > 0 && prev.pid == prev.panePID
					wrapperAlive := matchBoundMap(boundWrapperAlive, pane.ServerPID, pane.ServerStart, pane.PaneID)
					if scanProcIncomplete || wrapperAlive || sameRootAgent || (!isPlainShellCmd(pane.CurrentCmd) && prev.missingProcScans < 2) {
						if !scanProcIncomplete && !wrapperAlive {
							prev.missingProcScans++
						}
						presentAgents[pane.PaneID] = true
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
						if prev.status == herdr.StatusBlocked {
							waiting++
						}
						// P1-12: Do NOT carry forward stale focusedAgent when /proc did
						// not verify the foreground agent in this scan so multiline paste
						// fails closed to confirmation.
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
						thread, bare := codexTitleParts(prev.agent, prev.lastTitle, cwd)
						if isAgyAgent(prev.agent) {
							agThread, agBare := agyTitleParts(prev.agent, prev.lastTitle, cwd)
							if agThread != "" && thread == "" {
								thread = agThread
							}
							if agBare {
								bare = true
							}
						}
						var wt *agentWorktree
						if lookupWorktree != nil && cwd != "" {
							wt = lookupWorktree(cwd)
						}
						ws.Agents = append(ws.Agents, herdrAgent{
							PaneID:      pane.PaneID,
							PaneIndex:   &pIdx,
							InstanceID:  prev.instanceID,
							CurrentCmd:  pane.CurrentCmd,
							Agent:       prev.agent,
							Status:      prev.status,
							Title:       prev.lastTitle,
							ThreadTitle: truncate(thread, 120),
							BareTitle:   bare,
							Cwd:         cwd,
							Session:     prev.sid,
							Since:       prev.since,
							Round:       prev.round,
							TerminalID:  tmuxTerminalID(prev.serverPID, pane.PaneID, &convoProc{agent: prev.agent, pid: prev.pid, start: prev.start}),
							WaitKind:    prev.waitKind,
							Interrupted: prev.interrupted,
							Worktree:    wt,
						})
					}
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
			// Process-derived instance ID naturally distinguishes the new process
			// without launchSeq counters.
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
					// P1-7: If the previous wrapper's bound child agent is still alive
					// (e.g. wrapper exited or pane respawned while child survived), do
					// NOT emit a premature exit; the invalidated pending launch will
					// record the exit once the surviving child actually terminates.
					if !matchBoundMap(boundChildAlive, prev.serverPID, prev.serverStart, pane.PaneID) {
						if prev.instanceID == "" {
							prev.instanceID = tr.computeInstanceID(prev.serverPID, prev.serverStart, pane.PaneID, prev.pid, prev.start, prev.panePID)
						}
						var efPtr *tmuxExitFileRecord
						consumedTok := ""
						if ef, ok := matchExitFile(prev.serverPID, pane.PaneID, prev.exitTok, prev.panePID); ok {
							efCopy := ef
							efPtr = &efCopy
							consumedTok = ef.Token
							if ef.Token != "" {
								res.consumedTokens = append(res.consumedTokens, ef.Token)
							}
						}
						exRec := tr.buildExitedRecordLocked(pane.PaneID, prev, now.UnixMilli(), allocRound, efPtr, true)
						exRec.consumedTok = consumedTok
						merged := tr.mergeExitedLocked(exRec, now.UnixMilli())
						merged.consumedTok = consumedTok
						res.exitedPersists = append(res.exitedPersists, merged)
					}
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
			newInstID := tr.computeInstanceID(pane.ServerPID, pane.ServerStart, pane.PaneID, proc.pid, proc.start, pane.PanePID)
			verifiedAgyLog := ""
			if isAgyAgent(proc.agent) {
				if cl, ok := cleanRemotePath(proc.log); ok && convoLogOf("agy", cl, sid) {
					verifiedAgyLog = cl
				}
			}
			st = &tmuxPaneState{
				instanceID:    newInstID,
				occupantID:    occID,
				serverPID:     pane.ServerPID,
				serverStart:   pane.ServerStart,
				panePID:       pane.PanePID,
				agent:         proc.agent,
				pid:           proc.pid,
				start:         proc.start,
				sid:           sid,
				agyLogPath:    verifiedAgyLog,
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
			if isAgyAgent(proc.agent) && inf.agyIdleConflict && (nextStatus == herdr.StatusDone || nextStatus == herdr.StatusIdle) {
				st.agyErrProbeAt = now
				st.agyErrProbeMark = inf.codexTurnMark
				st.agyErrProbeTries = 1
				res.agyErrProbes = append(res.agyErrProbes, tmuxAgyErrProbe{
					paneID:    pane.PaneID,
					pane:      makeTmuxHerdrPane(pane.PaneID, proc.agent, nextStatus, pane.PaneTitle, cwd, sid, termID),
					serverPID: pane.ServerPID,
					round:     st.round,
					logPath:   st.agyLogPath,
					sid:       st.sid,
				})
			}
		} else {
			// Same occupant in the same pane.
			st = prev
			sameSession := st.sid == sid
			if !sameSession {
				// /clear, /new, /resume inside the same agent process.
				st.sid = sid
				st.agyLogPath = ""
				st.round = tr.nextRound(allocRound, pane.ServerPID, pane.PaneID)
				st.seenRound = 0
				st.suppressedRound = 0
				st.interrupted = false
				st.failed = ""
				st.agyFailedRound = 0
				st.agyFailedSeq++
				st.agyErrProbeAt = time.Time{}
				st.agyErrProbeMark = ""
				st.agyErrProbeTries = 0
				st.suppressArmFrom = 0
				st.suppressArmUntil = time.Time{}
				st.codexTurnMark = inf.codexTurnMark
				res.relocPanes = append(res.relocPanes, pane.PaneID)
			}
			if isAgyAgent(proc.agent) {
				if cl, ok := cleanRemotePath(proc.log); ok && convoLogOf("agy", cl, sid) {
					st.agyLogPath = cl
				}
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
					st.failed = ""
					st.agyFailedRound = 0
					st.agyFailedSeq++
					st.agyErrProbeAt = time.Time{}
					st.agyErrProbeMark = ""
					st.agyErrProbeTries = 0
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
					// Trigger structured Antigravity CLI turn-end error probe on
					// any working/blocked -> done/idle transition (including
					// working -> idle when priorMatched/conflict converged),
					// reusing the verified proc.log directly.
					if isAgyAgent(proc.agent) && !st.interrupted &&
						(nextStatus == herdr.StatusDone || nextStatus == herdr.StatusIdle) &&
						(transFrom == herdr.StatusWorking || prevStatus == herdr.StatusBlocked) {
						st.agyErrProbeAt = now
						st.agyErrProbeMark = inf.codexTurnMark
						st.agyErrProbeTries = 1
						res.agyErrProbes = append(res.agyErrProbes, tmuxAgyErrProbe{
							paneID:    pane.PaneID,
							pane:      makeTmuxHerdrPane(pane.PaneID, proc.agent, nextStatus, pane.PaneTitle, cwd, sid, termID),
							serverPID: pane.ServerPID,
							round:     st.round,
							logPath:   st.agyLogPath,
							sid:       st.sid,
						})
					}
				}
			} else if st.since == 0 && wrote > 0 {
				st.since = wrote
			}
			// Throttled conflict probe: if JSONL still says "working" while the
			// live tmux screen shows an idle PromptModel box (DB-only step 17
			// error) and no error badge has been applied yet, re-probe with
			// debounce and bounded retries.
			if isAgyAgent(proc.agent) && inf.agyIdleConflict && !st.interrupted &&
				(st.status == herdr.StatusDone || st.status == herdr.StatusIdle) &&
				st.failed == "" {
				markChanged := st.agyErrProbeMark != inf.codexTurnMark
				if markChanged {
					st.agyErrProbeTries = 0
				}
				if st.agyErrProbeTries < tmuxAgyErrProbeMaxTries &&
					(st.agyErrProbeAt.IsZero() || markChanged || now.Sub(st.agyErrProbeAt) >= tmuxAgyErrProbeMinInterval) {
					st.agyErrProbeAt = now
					st.agyErrProbeMark = inf.codexTurnMark
					st.agyErrProbeTries++
					res.agyErrProbes = append(res.agyErrProbes, tmuxAgyErrProbe{
						paneID:    pane.PaneID,
						pane:      makeTmuxHerdrPane(pane.PaneID, proc.agent, st.status, pane.PaneTitle, cwd, sid, termID),
						serverPID: pane.ServerPID,
						round:     st.round,
						logPath:   st.agyLogPath,
						sid:       st.sid,
					})
				}
			}
			st.waitKind = waitKind
			st.lastTitle = pane.PaneTitle
			st.lastCwd = cwd
			st.lastWindow = winLabel
			st.lastWindowID = pane.WindowID
			st.lastWinIdx = pane.WindowIndex
			st.lastPaneIdx = pane.PaneIndex
			st.missingProcScans = 0
		}

		if st.status == herdr.StatusBlocked {
			waiting++
		}
		if pane.PaneID == focusedPane && (!tr.exitedAgentsEnabled || (proc.fgKnown && proc.fg)) {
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
		if isAgyAgent(proc.agent) {
			agThread, agBare := agyTitleParts(proc.agent, pane.PaneTitle, cwd)
			if agThread != "" && thread == "" {
				thread = agThread
			}
			if agBare {
				bare = true
			}
		}
		if isTmuxDefaultHostTitle(pane.PaneTitle, pane.HostShort) {
			thread, bare = "", true
		}
		pIdx := pane.PaneIndex
		var wt *agentWorktree
		if lookupWorktree != nil {
			wt = lookupWorktree(cwd)
		}
		liveInstID := ""
		if tr.exitedAgentsEnabled {
			liveInstID = st.instanceID
		}
		liveFailed := ""
		if isAgyAgent(proc.agent) && st.failed != "" && (st.status == herdr.StatusDone || st.status == herdr.StatusIdle) && (st.agyFailedRound == 0 || st.agyFailedRound == st.round) {
			liveFailed = st.failed
		}
		turnTok := tmuxDeliveryTurnToken(tmuxCanonicalProcIdentity(proc, pane.ServerPID, pane.PaneID), st.codexTurnMark)
		pubTurnMark := firstNonEmptyStr(turnTok, st.deliveryTurnMark)
		ws.Agents = append(ws.Agents, herdrAgent{
			PaneID:      pane.PaneID,
			PaneIndex:   &pIdx,
			InstanceID:  liveInstID,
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
			Mark:        turnTok,
			TurnMark:    pubTurnMark,
			TerminalID:  termID,
			WaitKind:    st.waitKind,
			Interrupted: st.interrupted,
			Failed:      liveFailed,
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
		// P1-7: If the wrapper shell exited early while the bound agent child is
		// still alive, keep the tracked pane and do NOT emit a premature exit.
		if tr.exitedAgentsEnabled && matchBoundMap(boundChildAlive, prev.serverPID, prev.serverStart, paneID) {
			continue
		}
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
					prev.instanceID = tr.computeInstanceID(prev.serverPID, prev.serverStart, paneID, prev.pid, prev.start, prev.panePID)
				}
				var efPtr *tmuxExitFileRecord
				consumedTok := ""
				if ef, ok := matchExitFile(prev.serverPID, paneID, prev.exitTok, prev.panePID); ok {
					efCopy := ef
					efPtr = &efCopy
					consumedTok = ef.Token
					if ef.Token != "" {
						res.consumedTokens = append(res.consumedTokens, ef.Token)
					}
				}
				ex := tr.buildExitedRecordLocked(paneID, prev, nowMs, allocRound, efPtr, aliveInSess[paneID])
				ex.consumedTok = consumedTok
				merged := tr.mergeExitedLocked(ex, nowMs)
				merged.consumedTok = consumedTok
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
			pidOK := func(ex *tmuxExitedAgent) bool {
				return ef.PanePID == 0 || ex.panePID == 0 || ef.PanePID == ex.panePID
			}
			var target *tmuxExitedAgent
			if ef.Token != "" {
				for _, ex := range tr.exited {
					if ex.exitTok == ef.Token && pidOK(ex) {
						target = ex
						break
					}
				}
			}
			if target == nil && ef.Token == "" {
				for _, ex := range tr.exited {
					if ex.paneID != ef.PaneID || ex.returnedToShell || ex.confidence >= exitConfExplicit || !pidOK(ex) {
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
			wasActive := target.exitAbnormal && target.confidence < exitConfExplicit
			abn, fk, econf := classifyAgentExitDetailed(ef.ExitCode, ef.Signal, "", wasActive)
			if econf > target.confidence {
				upgrade := *target
				upgrade.exitCode = cloneIntPtr(ef.ExitCode)
				upgrade.exitSignal = ef.Signal
				upgrade.exitAbnormal = abn
				upgrade.failed = fk
				upgrade.confidence = econf
				upgrade.source = "tmux:hook"
				upgrade.round = tr.nextRound(allocRound, target.serverPID, target.paneID)
				upgrade.consumedTok = ef.Token
				merged := tr.mergeExitedLocked(&upgrade, nowMs)
				merged.consumedTok = ef.Token
				res.exitedPersists = append(res.exitedPersists, merged)
				if ef.Token != "" {
					res.consumedTokens = append(res.consumedTokens, ef.Token)
				}
			}
		}
	}

	// Prune expired / over-cap exited records and emit retained ones into workspaces.
	if tr.exitedAgentsEnabled {
		// Invariant (R3-5): a currently live instance must never coexist with an
		// inferred exited record carrying the exact same instanceID.
		liveInstIDs := map[string]bool{}
		for _, st := range tr.panes {
			if st != nil && st.instanceID != "" {
				liveInstIDs[st.instanceID] = true
			}
		}
		for id, ex := range tr.exited {
			if liveInstIDs[id] && ex != nil && ex.confidence < exitConfExplicit {
				delete(tr.exited, id)
			}
		}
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
			if isAgyAgent(ex.agent) {
				agThread, agBare := agyTitleParts(ex.agent, ex.title, ex.cwd)
				if agThread != "" && thread == "" {
					thread = agThread
				}
				if agBare {
					bare = true
				}
			}
			var wt *agentWorktree
			if lookupWorktree != nil && ex.cwd != "" {
				wt = lookupWorktree(ex.cwd)
			}
			ws.Agents = append(ws.Agents, herdrAgent{
				PaneID:            ex.paneID,
				PaneIndex:         &pIdx,
				InstanceID:        ex.instanceID,
				Agent:             ex.agent,
				Status:            ex.status,
				Title:             ex.title,
				ThreadTitle:       truncate(thread, 120),
				BareTitle:         bare,
				Cwd:               ex.cwd,
				Session:           ex.sid,
				Since:             ex.since,
				Round:             ex.round,
				TurnMark:          "exit:" + ex.instanceID,
				TerminalID:        tmuxTerminalID(ex.serverPID, ex.paneID, &convoProc{agent: ex.agent, pid: ex.pid, start: ex.start}),
				Failed:            ex.failed,
				Exited:            true,
				ExitCode:          cloneIntPtr(ex.exitCode),
				ExitSignal:        ex.exitSignal,
				ExitReason:        ex.exitReason,
				ExitUnknownReason: normalizeExitUnknownReason(store.ExitedAgent{ExitCode: ex.exitCode, ExitSignal: ex.exitSignal, ExitAbnormal: ex.exitAbnormal, Source: ex.source, ExitReason: ex.exitReason}),
				ExitAbnormal:      ex.exitAbnormal,
				Worktree:          wt,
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
	b, changed, notifyChanged := tr.diffAndStoreSummaryLocked(sum)
	res.summary = sum
	res.summaryBytes = b
	res.changed = changed
	res.notifyChanged = notifyChanged
	return res
}

func (tr *tmuxSessionTracker) diffAndStoreSummaryLocked(sum tmuxSummary) ([]byte, bool, bool) {
	if tr.decorateBg != nil {
		tr.decorateBg(sum.Workspaces)
	}
	b, _ := json.Marshal(sum)
	rawChanged := !bytes.Equal(b, tr.lastJSON)
	notifyChanged := rawChanged
	if sb, serr := json.Marshal(semanticTmuxSummary(sum)); serr == nil {
		notifyChanged = !bytes.Equal(sb, tr.lastSemanticJSON)
		if notifyChanged {
			tr.lastSemanticJSON = sb
		}
	}
	tr.lastSummary = &sum
	tr.lastJSON = b
	return b, rawChanged, notifyChanged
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
	wasActive := prev.status == herdr.StatusWorking || prev.status == herdr.StatusBlocked
	if ef != nil {
		abn, fk, econf := classifyAgentExitDetailed(ef.ExitCode, ef.Signal, "", wasActive)
		if econf >= conf {
			exitCode = cloneIntPtr(ef.ExitCode)
			exitSig = ef.Signal
			exitAbnormal = abn
			failKind = fk
			conf = econf
			source = "tmux:hook"
		}
	} else if !prev.exited && conf <= 0 {
		if returnedToShell && !wasActive {
			// Idle agent cleanly exited back to its live shell prompt.
			exitAbnormal, failKind, conf = false, "", exitConfInferred
		} else {
			exitAbnormal, failKind, conf = classifyAgentExitDetailed(nil, "", "", wasActive)
		}
		source = "tmux:inferred"
	}

	since := nowMs
	if prev.exited && prev.since > 0 {
		since = prev.since
	}
	ex := &tmuxExitedAgent{
		instanceID:      prev.instanceID,
		exitTok:         prev.exitTok,
		seq:             1,
		paneID:          paneID,
		panePID:         prev.panePID,
		agent:           prev.agent,
		windowID:        winID,
		windowIdx:       prev.lastWinIdx,
		windowName:      winName,
		paneIdx:         prev.lastPaneIdx,
		title:           prev.lastTitle,
		cwd:             prev.lastCwd,
		sid:             prev.sid,
		serverPID:       prev.serverPID,
		serverStart:     prev.serverStart,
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
			next := tr.nextRound(allocRound, prev.serverPID, paneID)
			if next <= ex.round {
				next = ex.round + 1
			}
			ex.round = next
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

func (tr *tmuxSessionTracker) applyAgyTurnErrorLocked(paneID, occID, sid string, round int64, seq uint64, failKind string) ([]byte, bool) {
	st := tr.panes[paneID]
	if st == nil || !isAgyAgent(st.agent) || st.exited {
		return nil, false
	}
	if occID != "" && st.occupantID != occID {
		return nil, false
	}
	if sid != "" && st.sid != "" && !strings.EqualFold(st.sid, sid) {
		return nil, false
	}
	if round > 0 && st.round != round {
		return nil, false
	}
	if seq > 0 && st.agyFailedSeq != seq {
		return nil, false
	}
	if st.status != herdr.StatusDone && st.status != herdr.StatusIdle {
		return nil, false
	}
	norm := normalizeAgyTurnFailKind(failKind)
	if st.failed == norm && (norm == "" || st.agyFailedRound == st.round) {
		return nil, false
	}
	st.failed = norm
	if norm != "" {
		st.agyFailedRound = st.round
	} else {
		st.agyFailedRound = 0
	}
	return tr.rebuildSummaryLocked()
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
		nw.Agents = make([]herdrAgent, 0, len(w.Agents))
		for _, a := range w.Agents {
			na := a
			na.Bg, na.BgN, na.BgSince = "", 0, 0
			na.BgCmds, na.BgCmdList, na.BgCmdTasks = 0, nil, nil
			na.BgAgentList = nil
			if a.Exited && tr.exitedAgentsEnabled {
				if ex := tr.findExitedByPaneOrInstLocked(a.PaneID, a.InstanceID); ex != nil {
					na.Status = ex.status
					na.Round = ex.round
					na.Since = ex.since
					na.Failed = ex.failed
					na.ExitCode = cloneIntPtr(ex.exitCode)
					na.ExitSignal = ex.exitSignal
					na.ExitReason = ex.exitReason
					na.ExitUnknownReason = normalizeExitUnknownReason(store.ExitedAgent{ExitCode: ex.exitCode, ExitSignal: ex.exitSignal, ExitAbnormal: ex.exitAbnormal, Source: ex.source, ExitReason: ex.exitReason})
					na.ExitAbnormal = ex.exitAbnormal
				} else if ps := tr.panes[a.PaneID]; ps != nil && ps.exited {
					na.Status = ps.status
					na.Round = ps.round
					na.Since = ps.since
					na.Failed = ps.failed
				} else {
					// Evicted or expired from tr.exited: omit from rebuilt summary (#21).
					continue
				}
			} else if ps := tr.panes[a.PaneID]; ps != nil {
				na.Status = ps.status
				na.Round = ps.round
				na.Since = ps.since
				na.WaitKind = ps.waitKind
				na.Interrupted = ps.interrupted
				if isAgyAgent(ps.agent) && ps.failed != "" && (ps.status == herdr.StatusDone || ps.status == herdr.StatusIdle) && (ps.agyFailedRound == 0 || ps.agyFailedRound == ps.round) {
					na.Failed = ps.failed
				} else if !a.Exited {
					na.Failed = ""
				}
			}
			if lookup != nil {
				na.Worktree = lookup(na.Cwd)
			}
			if na.Status == herdr.StatusBlocked {
				waiting++
			}
			nw.Status = higherAgentStatus(nw.Status, na.Status)
			nw.Agents = append(nw.Agents, na)
		}
		sum.Workspaces[i] = nw
	}
	sum.Waiting = waiting
	if tr.decorateBg != nil {
		tr.decorateBg(sum.Workspaces)
	}
	b, _ := json.Marshal(sum)
	if bytes.Equal(b, tr.lastJSON) {
		return nil, false
	}
	tr.lastSummary = &sum
	tr.lastJSON = b
	if sb, serr := json.Marshal(semanticTmuxSummary(sum)); serr == nil {
		tr.lastSemanticJSON = sb
	}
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
	if sb, serr := json.Marshal(semanticTmuxSummary(sum)); serr == nil {
		tr.lastSemanticJSON = sb
	}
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
	if seq <= ws.publishedSeq || ws.sess.CurrentPersistence() != store.PersistTmux {
		ws.pubMu.Unlock()
		return
	}
	ws.pubMu.Unlock()

	pubBytes := b
	var inboxSrv string
	if events != nil && events.s != nil {
		info := ws.sess.Info()
		inboxSrv = info.InboxServerKey
		rawMarks := events.s.tmuxWatch.snapshotTurnMarks(ws.sess.ID)
		resolved := events.s.recordInboxDeliveriesFromRawMeta(
			ws.sess.OwnerID, ws.sess.HostID, info.InboxServerKey, info.SourceLabel, "tmux",
			b, nil, rawMarks, true,
		)
		if len(resolved) > 0 {
			events.s.tmuxWatch.setDeliveryTurnMarks(ws.sess.ID, resolved)
		}
		pubBytes = injectTurnMarksIntoTmuxMeta(b, resolved)
	}

	ws.pubMu.Lock()
	if seq <= ws.publishedSeq || ws.sess.CurrentPersistence() != store.PersistTmux {
		ws.pubMu.Unlock()
		return
	}
	ws.publishedSeq = seq
	ws.sess.PublishMeta(pubBytes)
	ws.pubMu.Unlock()
	if events != nil {
		if events.s != nil {
			events.s.autoWakeSnoozedFromRawMeta(ws.sess.OwnerID, ws.sess.HostID, inboxSrv, pubBytes)
		}
		events.NotifyAgentsChanged(ws.sess.OwnerID, ws.sess.HostID)
	}
}

type tmuxHostWatcher struct {
	scanMu sync.Mutex // held for a whole scan: what a scan stores it also publishes before the next begins
	mgr    *tmuxWatchManager
	key    tmuxHostKey

	mu              sync.Mutex
	sessions        map[string]*tmuxWatchedSession // sess.ID → state
	cancel          context.CancelFunc
	nudgeCh         chan struct{}
	pidNudgeCh      chan struct{}
	stopped         bool
	failCount       int
	firstFailAt     time.Time
	backoffUntil    time.Time
	lastPIDNudge    time.Time
	pidNudgePending bool
	pidNudgeTimer   *time.Timer
	lastSnapAt      time.Time
	lastSnapBegan   time.Time
	snapGen         uint64 // monotonic generation incremented on confirmed pane move/disappearance
	lastPanes       []tmuxPaneRecord
	lastLocated     convoLocated
	// Shared physical-pane round counter so multiple Corral sessions attached
	// to the same tmux session assign identical round numbers to a transition.
	physRoundSeq   int64
	priorSeen      map[string]map[string]store.AgentSeen
	seenVer        map[string]map[string]int64
	inFlightUnread map[string]map[string]int64
	loadedSeenKeys map[string]bool
	// pendingLoaded records whether persisted exited_pending_launches for this
	// host have been loaded from SQLite after a gateway restart (N14).
	pendingLoaded bool
	// exitStateGen bumps on every watcher-side exited seen/unread/sync/evict
	// mutation so initial preload never overwrites concurrent state changes (#6).
	exitStateGen uint64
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
	ownerID             int64
	hostID              int64
	serverKey           string
	muxSession          string
	sessionID           string
	paneID              string
	panePID             int64
	paneStart           int64
	agent               string
	title               string
	cwd                 string
	exitTok             string
	instanceID          string
	launchedAt          int64
	lastSeenAt          int64
	persistedLastSeenAt int64
	inferredAt          int64
	attached            bool
	needsProbe          bool
	state               string
	cacheDir            string
	bootID              string
	shellPID            int64
	shellStart          int64
	childPID            int64
	childStart          int64
	verifiedKind        string
	invalidated         bool
	invalidatedDirty    bool
	invalidatedGen      uint64 // monotonic generation guarding invalidatedDirty clears (P1-新5)
}

type endedTombstone struct {
	ownerID   int64
	hostID    int64
	endedAtMs int64
}

type pendingPersistReq struct {
	rec         store.ExitedPendingLaunch
	invalidated bool
	invGen      uint64
}

func (pl *tmuxPendingLaunch) effectiveLastSeenAt() int64 {
	if pl == nil {
		return 0
	}
	if pl.lastSeenAt > 0 {
		return pl.lastSeenAt
	}
	return pl.launchedAt
}

type tmuxPaneLookSnap struct {
	valid      bool
	instanceID string
	round      int64
	exited     bool
}

type tmuxWatchManager struct {
	s *Server

	mu                 sync.Mutex
	closed             bool
	hosts              map[tmuxHostKey]*tmuxHostWatcher
	sessToHost         map[string]*tmuxHostWatcher
	notified           map[tmuxNotifyDedupKey]time.Time
	pendingLaunches    map[string]*tmuxPendingLaunch      // exitTok -> pending launch metadata (#9)
	endedToks          map[string]int64                   // exitTok -> endedAtMs tombstone preventing late resurrection (P1-10)
	endedDirtyToks     map[string]endedTombstone          // exitTok -> failed SQLite ended tombstone awaiting retry (P1-新6)
	tokensToDelete     map[tmuxHostKey][]string           // legacy wrapper for delete tokens
	tokenSpecsToDelete map[tmuxHostKey][]wrapperTokenSpec // tokens + saved cache_dir persisted in SQLite, safe to remove (P1-9)

	// compactMu is a leaf mutex (never acquires mu or hostWatcher.mu) guarding
	// per-session consumed compaction/failure marker sets and per-(session, pane)
	// last-seen turn_duration baselines.
	compactMu        sync.Mutex
	takenCompact     seenMarkerSet
	takenCompactFail seenMarkerSet
	turnBaselines    map[string]tmuxTurnBaseline

	// Test hooks (nil/zero in production).
	scanFn              func(ctx context.Context, client *ssh.Client) ([]byte, error)
	nowFn               func() time.Time
	beforeSeenPersist   func()
	beforeUnreadPersist func()
	beforeScanApply     func() // called in scanOnce after unlocking w.mu during DB preload (N1 test hook)
	inputNudgeThrottle  time.Duration
	pidNudgeThrottle    time.Duration
	nudgeDebounce       time.Duration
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

func (m *tmuxWatchManager) pidThrottle() time.Duration {
	if m != nil && m.pidNudgeThrottle > 0 {
		return m.pidNudgeThrottle
	}
	return tmuxPIDNudgeThrottle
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
			mgr:        m,
			key:        key,
			sessions:   map[string]*tmuxWatchedSession{},
			cancel:     cancel,
			nudgeCh:    make(chan struct{}, 1),
			pidNudgeCh: make(chan struct{}, 1),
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
	tr.decorateBg = func(workspaces []herdrWorkspace) {
		if m.s == nil {
			return
		}
		if raw, ok := m.s.tmuxCmds.Load(sess.ID); ok {
			raw.(*cmdProber).decorateWorkspaces(workspaces)
		}
	}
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
		w.stopped = true
		w.stopPIDNudgeLocked()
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
		w.stopped = true
		w.stopPIDNudgeLocked()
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

func (m *tmuxWatchManager) nudgeHost(ownerID, hostID int64) {
	if m == nil || ownerID <= 0 || hostID <= 0 {
		return
	}
	m.mu.Lock()
	var targets []*tmuxHostWatcher
	for k, w := range m.hosts {
		if k.ownerID == ownerID && k.hostID == hostID && w != nil {
			targets = append(targets, w)
		}
	}
	m.mu.Unlock()
	for _, w := range targets {
		w.nudgeForPID()
	}
}

func (w *tmuxHostWatcher) stopPIDNudgeLocked() {
	if w.pidNudgeTimer != nil {
		w.pidNudgeTimer.Stop()
		w.pidNudgeTimer = nil
	}
	w.pidNudgePending = false
}

// nudgeForPID throttles remote tmux scans triggered by raw corrald PID events:
// the first PID nudge fires immediately (unless a failure back-off is active),
// subsequent PID events within pidThrottle (5s) coalesce into a single trailing
// scan so the final process state is never lost, and a PID nudge never fires
// earlier than failure back-off allows.
func (w *tmuxHostWatcher) nudgeForPID() {
	now := w.mgr.now()
	throttle := w.mgr.pidThrottle()
	fireNow := false

	w.mu.Lock()
	if !w.stopped && len(w.sessions) > 0 {
		var earliest time.Time
		if !w.lastPIDNudge.IsZero() {
			earliest = w.lastPIDNudge.Add(throttle)
		}
		if !w.backoffUntil.IsZero() && w.backoffUntil.After(earliest) {
			earliest = w.backoffUntil
		}
		if earliest.IsZero() || !now.Before(earliest) {
			w.lastPIDNudge = now
			w.stopPIDNudgeLocked()
			fireNow = true
		} else if !w.pidNudgePending {
			w.pidNudgePending = true
			wait := earliest.Sub(now)
			w.pidNudgeTimer = time.AfterFunc(wait, func() {
				w.fireTrailingPIDNudge()
			})
		}
	}
	w.mu.Unlock()

	if fireNow {
		w.signalPIDNudge()
	}
}

func (w *tmuxHostWatcher) fireTrailingPIDNudge() {
	fire := false
	w.mu.Lock()
	if w.stopped || !w.pidNudgePending || len(w.sessions) == 0 {
		w.pidNudgePending = false
		w.pidNudgeTimer = nil
		w.mu.Unlock()
		return
	}
	now := w.mgr.now()
	if !w.backoffUntil.IsZero() && now.Before(w.backoffUntil) {
		wait := w.backoffUntil.Sub(now)
		w.pidNudgeTimer = time.AfterFunc(wait, func() {
			w.fireTrailingPIDNudge()
		})
		w.mu.Unlock()
		return
	}
	w.pidNudgePending = false
	w.pidNudgeTimer = nil
	w.lastPIDNudge = now
	fire = true
	w.mu.Unlock()

	if fire {
		w.signalPIDNudge()
	}
}

func (w *tmuxHostWatcher) signalPIDNudge() {
	if w.pidNudgeCh == nil {
		w.nudge()
		return
	}
	select {
	case w.pidNudgeCh <- struct{}{}:
	default:
	}
}

// tryConsumePIDNudge re-checks failure back-off when the watcher loop wakes
// from a PID-only signal (e.g. a PID event queued while a scan was failing).
// If back-off is active, it re-arms the trailing PID timer and returns false.
func (w *tmuxHostWatcher) tryConsumePIDNudge() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped || len(w.sessions) == 0 {
		return false
	}
	now := w.mgr.now()
	if !w.backoffUntil.IsZero() && now.Before(w.backoffUntil) {
		if !w.pidNudgePending {
			w.pidNudgePending = true
			wait := w.backoffUntil.Sub(now)
			w.pidNudgeTimer = time.AfterFunc(wait, func() {
				w.fireTrailingPIDNudge()
			})
		}
		return false
	}
	return true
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

// invalidate advances snapGen, clears the cached snapshot, and nudges the
// watcher. Any in-flight scan started at an earlier generation is discarded
// when it finishes so stale pre-move data is never published.
func (w *tmuxHostWatcher) invalidate() {
	if w == nil {
		return
	}
	w.mu.Lock()
	w.snapGen++
	w.lastSnapAt = time.Time{}
	w.lastSnapBegan = time.Time{}
	w.mu.Unlock()
	w.nudge()
}

func (m *tmuxWatchManager) invalidate(sessID string) {
	if m == nil || sessID == "" {
		return
	}
	m.mu.Lock()
	w := m.sessToHost[sessID]
	m.mu.Unlock()
	if w != nil {
		w.invalidate()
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

// tmuxDeliveryTurnToken builds a stable, restart-safe turn mark for a tmux
// pane when an explicit turn mark (such as Codex/Agy transcript turn mark) is
// available. Returns "" otherwise so inbox_delivery_watermarks handles
// transition-based sequence numbering ("seq:<N>") without relying on ephemeral
// display round numbers.
func tmuxDeliveryTurnToken(procIdentity, codexTurnMark string) string {
	tm := strings.TrimSpace(codexTurnMark)
	if tm == "" {
		return ""
	}
	occ := strings.TrimSpace(procIdentity)
	if occ != "" {
		return occ + "#" + tm
	}
	return tm
}

// currentTurnMark returns the stable Inbox v2 turn mark for a watched tmux pane,
// preferring an explicit procIdentity#codexTurnMark and falling back to the
// watermark-assigned "seq:<N>" cached by publishMeta.
func (m *tmuxWatchManager) currentTurnMark(sessID, paneID string) string {
	if m == nil || sessID == "" || paneID == "" {
		return ""
	}
	m.mu.Lock()
	w := m.sessToHost[sessID]
	m.mu.Unlock()
	if w == nil {
		return ""
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	ws := w.sessions[sessID]
	if ws == nil || ws.tracker == nil {
		return ""
	}
	ps := ws.tracker.panes[paneID]
	if ps == nil {
		return ""
	}
	if tok := tmuxDeliveryTurnToken(tmuxCanonicalProcIdentityFromState(ps, paneID), ps.codexTurnMark); tok != "" {
		return tok
	}
	return ps.deliveryTurnMark
}

// setDeliveryTurnMarks caches watermark-resolved turn_marks on watched panes.
func (m *tmuxWatchManager) setDeliveryTurnMarks(sessID string, marks map[string]string) {
	if m == nil || sessID == "" || len(marks) == 0 {
		return
	}
	m.mu.Lock()
	w := m.sessToHost[sessID]
	m.mu.Unlock()
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	ws := w.sessions[sessID]
	if ws == nil || ws.tracker == nil {
		return
	}
	for paneID, mark := range marks {
		if ps := ws.tracker.panes[paneID]; ps != nil && mark != "" {
			ps.deliveryTurnMark = mark
		}
	}
}

// snapshotTurnMarks returns a map of paneID -> explicit stable turn mark for
// all live panes in a watched tmux session (only explicit codexTurnMark tokens;
// panes without codexTurnMark stay empty so watermarks assign seq:<N> cleanly).
func (m *tmuxWatchManager) snapshotTurnMarks(sessID string) map[string]string {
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
	if ws == nil || ws.tracker == nil || len(ws.tracker.panes) == 0 {
		return nil
	}
	var out map[string]string
	for paneID, ps := range ws.tracker.panes {
		if ps == nil {
			continue
		}
		if tok := tmuxDeliveryTurnToken(tmuxCanonicalProcIdentityFromState(ps, paneID), ps.codexTurnMark); tok != "" {
			if out == nil {
				out = make(map[string]string)
			}
			out[paneID] = tok
		}
	}
	return out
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
func (m *tmuxWatchManager) refreshBg(sessID string) {
	if m == nil || sessID == "" {
		return
	}
	m.mu.Lock()
	w := m.sessToHost[sessID]
	m.mu.Unlock()
	if w == nil {
		return
	}
	var (
		ws  *tmuxWatchedSession
		seq uint64
		b   []byte
	)
	w.mu.Lock()
	if cur := w.sessions[sessID]; cur != nil && cur.sess != nil && sessRunning(cur.sess) && cur.sess.CurrentPersistence() == store.PersistTmux && cur.tracker != nil {
		if nb, changed := cur.tracker.rebuildSummaryLocked(); changed && len(nb) > 0 {
			cur.metaSeq++
			ws, seq, b = cur, cur.metaSeq, nb
		}
	}
	w.mu.Unlock()
	if ws != nil && len(b) > 0 {
		var events *eventHub
		if m.s != nil {
			events = m.s.events
		}
		ws.publishMeta(seq, b, events)
	}
}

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
// exit token in memory AND SQLite (exited_pending_launches) so a fast pre-scan
// exit or gateway restart never loses its remote exit file (#9, N14).
func pendingLaunchExpired(state string, launchedAt, effLast, inferredAt, nowMs int64) bool {
	if state == store.PendingStateRequested {
		reqCutoff := nowMs - int64(7*24*time.Hour/time.Millisecond)
		return launchedAt > 0 && launchedAt < reqCutoff
	}
	launchCutoff := nowMs - exitedPendingMaxAge.Milliseconds()
	inferCutoff := nowMs - exitedPendingInferTimeout.Milliseconds()
	return (effLast > 0 && effLast < launchCutoff) || (inferredAt > 0 && inferredAt < inferCutoff)
}

func (pl *tmuxPendingLaunch) toStoreRecord() store.ExitedPendingLaunch {
	state := pl.state
	if state == "" {
		if pl.shellPID > 0 || pl.panePID > 0 {
			state = store.PendingStateBound
		} else {
			state = store.PendingStateRequested
		}
	}
	shellPID := pl.shellPID
	if shellPID <= 0 {
		shellPID = pl.panePID
	}
	shellStart := pl.shellStart
	if shellStart <= 0 {
		shellStart = pl.paneStart
	}
	return store.ExitedPendingLaunch{
		ExitTok:      pl.exitTok,
		OwnerID:      pl.ownerID,
		HostID:       pl.hostID,
		ServerKey:    pl.serverKey,
		MuxSession:   pl.muxSession,
		SessionID:    pl.sessionID,
		PaneID:       pl.paneID,
		PanePID:      pl.panePID,
		PaneStart:    pl.paneStart,
		Agent:        pl.agent,
		Title:        pl.title,
		Cwd:          pl.cwd,
		InstanceID:   pl.instanceID,
		LaunchedAt:   pl.launchedAt,
		LastSeenAt:   pl.lastSeenAt,
		InferredAt:   pl.inferredAt,
		NeedsProbe:   pl.needsProbe,
		State:        state,
		CacheDir:     pl.cacheDir,
		BootID:       pl.bootID,
		ShellPID:     shellPID,
		ShellStart:   shellStart,
		ChildPID:     pl.childPID,
		ChildStart:   pl.childStart,
		VerifiedKind: pl.verifiedKind,
		Invalidated:  pl.invalidated,
	}
}

func (m *tmuxWatchManager) registerPendingLaunch(ctx context.Context, pl tmuxPendingLaunch) {
	if m == nil || pl.exitTok == "" || (pl.paneID == "" && pl.state != store.PendingStateRequested) {
		return
	}
	if pl.launchedAt <= 0 {
		pl.launchedAt = exitedNow().UnixMilli()
	}
	if pl.lastSeenAt < pl.launchedAt {
		pl.lastSeenAt = pl.launchedAt
	}
	if pl.shellPID <= 0 {
		pl.shellPID = pl.panePID
	}
	if pl.shellStart <= 0 {
		pl.shellStart = pl.paneStart
	}
	if pl.state == "" {
		if pl.shellPID > 0 || pl.panePID > 0 {
			pl.state = store.PendingStateBound
		} else {
			pl.state = store.PendingStateRequested
		}
	}
	pl.persistedLastSeenAt = pl.lastSeenAt
	if pl.instanceID == "" && pl.serverKey != "" && pl.paneID != "" {
		pl.instanceID = exitedAgentInstanceID(
			m.s, pl.ownerID, pl.hostID, store.PersistTmux,
			pl.serverKey, pl.paneID, tmuxProcIdentityKey(0, 0, pl.panePID, pl.paneStart),
		)
	}
	m.mu.Lock()
	if m.pendingLaunches == nil {
		m.pendingLaunches = map[string]*tmuxPendingLaunch{}
	}
	if m.endedToks != nil && m.endedToks[pl.exitTok] > 0 {
		// P1-10: Never allow a stale register/update to resurrect an ended token.
		m.mu.Unlock()
		return
	}
	// Prune stale in-memory pending launches (7d for requested; 24h inactivity or 10m post-inference for bound).
	nowMs := exitedNow().UnixMilli()
	for tok, old := range m.pendingLaunches {
		if old.needsProbe {
			continue
		}
		if pendingLaunchExpired(old.state, old.launchedAt, old.effectiveLastSeenAt(), old.inferredAt, nowMs) {
			delete(m.pendingLaunches, tok)
		}
	}
	if prev, ok := m.pendingLaunches[pl.exitTok]; ok && prev != nil {
		// P1-10: Keep state, identity fields, verifiedKind, and invalidated strictly monotonic.
		if prev.state == store.PendingStateEnded {
			m.mu.Unlock()
			return
		}
		// Reject conflicting shell identity BEFORE copying prev fields over pl so
		// an unrelated shell can never merge childPID/verifiedKind into prev.
		if prev.shellPID > 0 {
			shellConflict := (pl.shellPID > 0 && pl.shellPID != prev.shellPID) ||
				(prev.shellStart > 0 && pl.shellStart > 0 && pl.shellStart != prev.shellStart) ||
				(prev.bootID != "" && pl.bootID != "" && pl.bootID != prev.bootID)
			if shellConflict {
				m.mu.Unlock()
				return
			}
		}
		if prev.state == store.PendingStateBound && pl.state == store.PendingStateRequested {
			pl.state = store.PendingStateBound
		}
		if prev.serverKey != "" {
			pl.serverKey = prev.serverKey
		}
		if prev.muxSession != "" {
			pl.muxSession = prev.muxSession
		}
		if prev.sessionID != "" {
			pl.sessionID = prev.sessionID
		}
		if prev.paneID != "" {
			pl.paneID = prev.paneID
		}
		if prev.panePID > 0 {
			pl.panePID = prev.panePID
		}
		if prev.paneStart > 0 {
			pl.paneStart = prev.paneStart
		}
		if prev.instanceID != "" {
			pl.instanceID = prev.instanceID
		}
		if prev.cacheDir != "" {
			pl.cacheDir = prev.cacheDir
		}
		if prev.bootID != "" {
			pl.bootID = prev.bootID
		}
		if prev.shellPID > 0 {
			pl.shellPID = prev.shellPID
		}
		if prev.shellStart > 0 {
			pl.shellStart = prev.shellStart
		}
		shellMatchesPrev := prev.shellPID == 0 || (pl.shellPID == prev.shellPID && (prev.shellStart == 0 || pl.shellStart == prev.shellStart))
		if prev.childPID > 0 {
			pl.childPID = prev.childPID
			if prev.childStart > 0 {
				pl.childStart = prev.childStart
			}
		} else if !shellMatchesPrev {
			pl.childPID = 0
			pl.childStart = 0
			pl.verifiedKind = ""
		}
		// P1-新2: Preserve verified kinds monotonically, while allowing '' or
		// 'unknown' to upgrade to a verified kind for the same child identity.
		if prev.verifiedKind != "" && prev.verifiedKind != string(wrapperBodyUnknown) {
			pl.verifiedKind = prev.verifiedKind
		} else if prev.verifiedKind == string(wrapperBodyUnknown) && (pl.verifiedKind == "" || pl.verifiedKind == string(wrapperBodyUnknown)) {
			pl.verifiedKind = prev.verifiedKind
		}
		pl.invalidatedGen = prev.invalidatedGen
		if prev.invalidated {
			pl.invalidated = true
		} else if pl.invalidated {
			pl.invalidatedGen++
		}
		if prev.invalidatedDirty {
			pl.invalidatedDirty = true
		}
		if prev.inferredAt > 0 && (pl.inferredAt == 0 || prev.inferredAt < pl.inferredAt) {
			pl.inferredAt = prev.inferredAt
		}
		if prev.lastSeenAt > pl.lastSeenAt {
			pl.lastSeenAt = prev.lastSeenAt
		}
	}
	cp := pl
	m.pendingLaunches[pl.exitTok] = &cp
	st := (*store.Store)(nil)
	if m.s != nil {
		st = m.s.store
	}
	m.mu.Unlock()

	if st != nil && pl.ownerID > 0 && pl.hostID > 0 {
		baseCtx := context.Background()
		if ctx != nil {
			baseCtx = context.WithoutCancel(ctx)
		}
		pctx, cancel := context.WithTimeout(baseCtx, 3*time.Second)
		if uerr := st.UpsertExitedPendingLaunch(pctx, pl.toStoreRecord()); uerr != nil && m.s != nil && m.s.log != nil {
			m.s.log.Warn("exited pending launch persist failed", "owner", pl.ownerID, "host", pl.hostID, "tok", pl.exitTok, "err", uerr)
		}
		cancel()
	}
}

// snapshotPendingLaunch returns a copy of an active in-memory pending launch
// (used by apiNewAgent before Path Q fallback to honor Path R evidence, P1-新1).
func (m *tmuxWatchManager) snapshotPendingLaunch(exitTok string) (tmuxPendingLaunch, bool) {
	if m == nil || exitTok == "" {
		return tmuxPendingLaunch{}, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if pl := m.pendingLaunches[exitTok]; pl != nil {
		return *pl, true
	}
	return tmuxPendingLaunch{}, false
}

// flushEndedDirtyToks retries persisting any failed SQLite 'ended' tombstones
// for (ownerID, hostID) (P1-新6).
func (m *tmuxWatchManager) flushEndedDirtyToks(ctx context.Context, ownerID, hostID int64) {
	if m == nil || m.s == nil || m.s.store == nil {
		return
	}
	var toRetry []struct {
		tok string
		tb  endedTombstone
	}
	m.mu.Lock()
	for tok, tb := range m.endedDirtyToks {
		if ownerID > 0 && tb.ownerID > 0 && tb.ownerID != ownerID {
			continue
		}
		if hostID > 0 && tb.hostID > 0 && tb.hostID != hostID {
			continue
		}
		toRetry = append(toRetry, struct {
			tok string
			tb  endedTombstone
		}{tok: tok, tb: tb})
	}
	m.mu.Unlock()
	if len(toRetry) == 0 {
		return
	}
	baseCtx := context.Background()
	if ctx != nil {
		baseCtx = context.WithoutCancel(ctx)
	}
	for _, it := range toRetry {
		dctx, cancel := context.WithTimeout(baseCtx, 2*time.Second)
		err := m.s.store.MarkExitedPendingLaunchEndedScoped(dctx, it.tb.ownerID, it.tb.hostID, it.tok, it.tb.endedAtMs)
		cancel()
		if err == nil {
			m.mu.Lock()
			delete(m.endedDirtyToks, it.tok)
			m.mu.Unlock()
		}
	}
}

// loadPendingLaunchesFromStore restores persisted pending launches for
// (ownerID, hostID) after a gateway restart so remote exit files stay readable (N14).
func (m *tmuxWatchManager) loadPendingLaunchesFromStore(ctx context.Context, ownerID, hostID int64) bool {
	if m == nil || m.s == nil || m.s.store == nil || ownerID <= 0 || hostID <= 0 {
		return true
	}
	m.flushEndedDirtyToks(ctx, ownerID, hostID)
	baseCtx := context.Background()
	if ctx != nil {
		baseCtx = context.WithoutCancel(ctx)
	}
	qctx, cancel := context.WithTimeout(baseCtx, 3*time.Second)
	rows, err := m.s.store.ListExitedPendingLaunches(qctx, ownerID, hostID)
	cancel()
	if err != nil {
		return false
	}
	nowMs := exitedNow().UnixMilli()
	var expired []string
	m.mu.Lock()
	if m.pendingLaunches == nil {
		m.pendingLaunches = map[string]*tmuxPendingLaunch{}
	}
	for _, r := range rows {
		// P1-新6: Never let an in-flight SQLite load resurrect a token that was
		// ended in memory while the query was running.
		if m.endedToks != nil && m.endedToks[r.ExitTok] > 0 {
			continue
		}
		effLast := r.LastSeenAt
		if effLast <= 0 {
			effLast = r.LaunchedAt
		}
		if !r.NeedsProbe && pendingLaunchExpired(r.State, r.LaunchedAt, effLast, r.InferredAt, nowMs) {
			expired = append(expired, r.ExitTok)
			continue
		}
		if _, exists := m.pendingLaunches[r.ExitTok]; exists {
			continue
		}
		m.pendingLaunches[r.ExitTok] = &tmuxPendingLaunch{
			ownerID:             r.OwnerID,
			hostID:              r.HostID,
			serverKey:           r.ServerKey,
			muxSession:          r.MuxSession,
			sessionID:           r.SessionID,
			paneID:              r.PaneID,
			panePID:             r.PanePID,
			paneStart:           r.PaneStart,
			agent:               r.Agent,
			title:               r.Title,
			cwd:                 r.Cwd,
			exitTok:             r.ExitTok,
			instanceID:          r.InstanceID,
			launchedAt:          r.LaunchedAt,
			lastSeenAt:          effLast,
			persistedLastSeenAt: effLast,
			inferredAt:          r.InferredAt,
			needsProbe:          r.NeedsProbe,
			state:               r.State,
			cacheDir:            r.CacheDir,
			bootID:              r.BootID,
			shellPID:            r.ShellPID,
			shellStart:          r.ShellStart,
			childPID:            r.ChildPID,
			childStart:          r.ChildStart,
			verifiedKind:        r.VerifiedKind,
			invalidated:         r.Invalidated,
		}
	}
	m.mu.Unlock()
	for _, tok := range expired {
		dctx, dcancel := context.WithTimeout(baseCtx, 3*time.Second)
		_ = m.s.store.DeleteExitedPendingLaunch(dctx, tok)
		dcancel()
	}
	return true
}

// endPendingLaunch transitions exitTok to monotonic terminal state='ended'
// in memory and SQLite so late out-of-order UPSERTs can never resurrect it (P1-10).
func (m *tmuxWatchManager) endPendingLaunch(ctx context.Context, exitTok string) bool {
	return m.endPendingLaunchScoped(ctx, 0, 0, exitTok)
}

// endPendingLaunchScoped guarantees an UPSERT-backed SQLite tombstone when
// (ownerID, hostID) are available, and returns false if the SQLite tombstone
// write failed so callers keep remote evidence files and retry later (P1-新6).
func (m *tmuxWatchManager) endPendingLaunchScoped(ctx context.Context, ownerID, hostID int64, exitTok string) bool {
	if m == nil || exitTok == "" {
		return true
	}
	nowMs := exitedNow().UnixMilli()
	m.mu.Lock()
	if prev := m.pendingLaunches[exitTok]; prev != nil {
		if ownerID <= 0 {
			ownerID = prev.ownerID
		}
		if hostID <= 0 {
			hostID = prev.hostID
		}
	}
	delete(m.pendingLaunches, exitTok)
	if m.endedToks == nil {
		m.endedToks = map[string]int64{}
	}
	m.endedToks[exitTok] = nowMs
	// Bound in-memory ended tombstones to avoid unbounded growth.
	if len(m.endedToks) > 4096 {
		cutoff := nowMs - int64(24*time.Hour/time.Millisecond)
		for tok, ts := range m.endedToks {
			if ts < cutoff {
				delete(m.endedToks, tok)
			}
		}
	}
	st := (*store.Store)(nil)
	if m.s != nil {
		st = m.s.store
	}
	m.mu.Unlock()
	if st != nil {
		baseCtx := context.Background()
		if ctx != nil {
			baseCtx = context.WithoutCancel(ctx)
		}
		dctx, cancel := context.WithTimeout(baseCtx, 3*time.Second)
		err := st.MarkExitedPendingLaunchEndedScoped(dctx, ownerID, hostID, exitTok, nowMs)
		cancel()
		if err != nil {
			m.mu.Lock()
			if m.endedDirtyToks == nil {
				m.endedDirtyToks = map[string]endedTombstone{}
			}
			m.endedDirtyToks[exitTok] = endedTombstone{ownerID: ownerID, hostID: hostID, endedAtMs: nowMs}
			m.mu.Unlock()
			return false
		}
		m.mu.Lock()
		delete(m.endedDirtyToks, exitTok)
		m.mu.Unlock()
	}
	return true
}

func (m *tmuxWatchManager) markPendingLaunchInferred(ctx context.Context, exitTok, instID string, inferredAtMs int64) {
	if m == nil || exitTok == "" {
		return
	}
	m.mu.Lock()
	var cp *tmuxPendingLaunch
	if pl := m.pendingLaunches[exitTok]; pl != nil {
		if pl.inferredAt == 0 {
			pl.inferredAt = inferredAtMs
		}
		if instID != "" && pl.instanceID == "" {
			pl.instanceID = instID
		}
		v := *pl
		cp = &v
	}
	st := (*store.Store)(nil)
	if m.s != nil {
		st = m.s.store
	}
	m.mu.Unlock()
	if st != nil && cp != nil && cp.ownerID > 0 && cp.hostID > 0 {
		baseCtx := context.Background()
		if ctx != nil {
			baseCtx = context.WithoutCancel(ctx)
		}
		pctx, cancel := context.WithTimeout(baseCtx, 3*time.Second)
		if uerr := st.UpsertExitedPendingLaunch(pctx, cp.toStoreRecord()); uerr != nil && m.s != nil && m.s.log != nil {
			m.s.log.Warn("exited pending launch inferred-mark failed", "tok", cp.exitTok, "err", uerr)
		}
		cancel()
	}
}

func (m *tmuxWatchManager) liveInstanceID(sessionID, paneID string) string {
	if m == nil || sessionID == "" || paneID == "" {
		return ""
	}
	m.mu.Lock()
	w := m.sessToHost[sessionID]
	m.mu.Unlock()
	if w == nil {
		return ""
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	ws := w.sessions[sessionID]
	if ws == nil || ws.tracker == nil {
		return ""
	}
	if st := ws.tracker.panes[paneID]; st != nil {
		return st.instanceID
	}
	return ""
}

func (m *tmuxWatchManager) queueDeleteTokenSpecs(key tmuxHostKey, specs []wrapperTokenSpec) {
	if m == nil || len(specs) == 0 {
		return
	}
	clean := sanitizeWrapperTokenSpecs(specs)
	if len(clean) == 0 {
		return
	}
	m.mu.Lock()
	if m.tokenSpecsToDelete == nil {
		m.tokenSpecsToDelete = map[tmuxHostKey][]wrapperTokenSpec{}
	}
	m.tokenSpecsToDelete[key] = sanitizeWrapperTokenSpecs(append(m.tokenSpecsToDelete[key], clean...))
	m.mu.Unlock()
}

func (m *tmuxWatchManager) takeDeleteTokenSpecs(key tmuxHostKey) []wrapperTokenSpec {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []wrapperTokenSpec
	if specs := m.tokenSpecsToDelete[key]; len(specs) > 0 {
		out = append(out, specs...)
		delete(m.tokenSpecsToDelete, key)
	}
	if toks := m.tokensToDelete[key]; len(toks) > 0 {
		for _, tok := range toks {
			out = append(out, wrapperTokenSpec{Token: tok})
		}
		delete(m.tokensToDelete, key)
	}
	return sanitizeWrapperTokenSpecs(out)
}

func (m *tmuxWatchManager) takeDeleteTokens(key tmuxHostKey) []string {
	specs := m.takeDeleteTokenSpecs(key)
	if len(specs) == 0 {
		return nil
	}
	out := make([]string, 0, len(specs))
	for _, sp := range specs {
		out = append(out, sp.Token)
	}
	return out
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

// markSeenForConvoLook confirms ONLY the exact instance and round that were
// already present when the conversation GET started; a newly occurred crash or
// a newer live instance that replaced the pane mid-request is never marked seen (#7).
func (m *tmuxWatchManager) markSeenForConvoLook(sess *term.Session, paneID string, snap tmuxPaneLookSnap) {
	if m == nil || sess == nil || paneID == "" {
		return
	}
	if !snap.valid {
		// Pane was not tracked when the request started: do NOT guess.
		return
	}
	if !snap.exited {
		// Pane was live when the read started: only mark if that EXACT live
		// instance and round are still live (never mark a new instance or a
		// crash created mid-read).
		_, _ = m.markSeenLiveOnly(sess, paneID, snap.instanceID, snap.round)
		return
	}
	// Pane was already exited when the read started: strictly match instanceID + round.
	if snap.instanceID != "" && snap.round > 0 {
		_, _, _, _ = m.markSeenRoundInst(context.Background(), sess, paneID, snap.round, "", snap.instanceID)
	}
}

func (m *tmuxWatchManager) markSeenLiveOnly(sess *term.Session, paneID, expectedInstID string, expectedRound int64) (bool, error) {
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
	var st *tmuxPaneState
	if ws != nil && ws.tracker != nil {
		st = ws.tracker.panes[paneID]
	}
	if st == nil {
		w.mu.Unlock()
		return false, nil
	}
	if expectedInstID != "" && st.instanceID != expectedInstID {
		w.mu.Unlock()
		return false, nil
	}
	if expectedRound > 0 && st.round != expectedRound {
		w.mu.Unlock()
		return false, nil
	}
	instID := st.instanceID
	round := st.round
	w.mu.Unlock()
	marked, _, _, err := m.markSeenInternal(context.Background(), sess, paneID, round, "", instID, expectedRound > 0)
	return marked, err
}

// markSeen marks a "done" tmux pane as seen (→ idle) when the user views its
// conversation on the Agents page, persists the mark in agent_seen, propagates
// across peer sessions, and publishes monotonically so an older scan cannot
// overwrite idle with done.
func (m *tmuxWatchManager) markSeen(sess *term.Session, paneID string) {
	_, _ = m.markSeenLiveOnly(sess, paneID, "", 0)
}

// markSeenRound marks a specific "done" round of a tmux pane as seen (called by
// POST /api/sessions/{id}/herdr/panes/{pane}/seen). Returns (true, nil) when the
// matching done round was recorded and cleared, (false, nil) when the round is
// no longer current/done, or (false, err) when persistence failed.
func (m *tmuxWatchManager) markSeenRound(ctx context.Context, sess *term.Session, paneID string, round int64, session string) (bool, error) {
	marked, _, _, err := m.markSeenRoundInst(ctx, sess, paneID, round, session, "")
	return marked, err
}

func (m *tmuxWatchManager) markSeenRoundInst(ctx context.Context, sess *term.Session, paneID string, round int64, session, instanceID string) (bool, bool, string, error) {
	if round <= 0 {
		return false, false, "", nil
	}
	return m.markSeenInternal(ctx, sess, paneID, round, session, instanceID, true)
}

func (m *tmuxWatchManager) markSeenInternal(ctx context.Context, sess *term.Session, paneID string, round int64, session, instanceID string, requireRound bool) (bool, bool, string, error) {
	if m == nil || sess == nil || paneID == "" {
		return false, false, "", nil
	}
	m.mu.Lock()
	w := m.sessToHost[sess.ID]
	beforePersist := m.beforeSeenPersist
	m.mu.Unlock()
	if w == nil {
		return false, false, "", nil
	}
	now := m.now()

	w.mu.Lock()
	ws := w.sessions[sess.ID]
	if ws == nil || ws.tracker == nil {
		w.mu.Unlock()
		return false, false, "", nil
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
		return false, false, "", nil
	}
	if st == nil && ex != nil {
		if ex.seen || ex.status != herdr.StatusDone {
			w.mu.Unlock()
			return false, true, ex.instanceID, nil
		}
		if requireRound && (ex.round != round || (session != "" && ex.sid != "" && ex.sid != session)) {
			w.mu.Unlock()
			return false, true, ex.instanceID, nil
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
			w.exitStateGen++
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
		return true, true, targetInstID, nil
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
		return false, false, st.instanceID, nil
	}
	if requireRound {
		if ws.tracker.exitedAgentsEnabled {
			if st.round != round || (session != "" && st.sid != "" && st.sid != session) {
				w.mu.Unlock()
				return false, false, st.instanceID, nil
			}
		} else if st.round != round || st.sid != session {
			w.mu.Unlock()
			return false, false, st.instanceID, nil
		}
	}
	targetRound := st.round
	targetSID := st.sid
	targetInstID := ""
	if ws.tracker.exitedAgentsEnabled {
		targetInstID = st.instanceID
	}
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
			return false, false, targetInstID, err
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
		return false, false, targetInstID, nil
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
		return false, false, targetInstID, nil
	}
	st = ws.tracker.panes[paneID]
	matchedLive := st != nil && (targetInstID == "" || st.instanceID == targetInstID) && st.status == herdr.StatusDone && st.round == targetRound && st.sid == targetSID
	if matchedLive {
		if b, changed := ws.tracker.markSeenInst(paneID, targetInstID); changed && len(b) > 0 {
			w.exitStateGen++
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
			return false, false, targetInstID, nil
		}
		markedExitedInst = exMoved.instanceID
		if b, changed := ws.tracker.markSeenInst(paneID, markedExitedInst); changed && len(b) > 0 {
			w.exitStateGen++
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
		return false, false, targetInstID, nil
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
	if markedExitedInst != "" {
		return true, true, markedExitedInst, nil
	}
	return true, false, targetInstID, nil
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
					w.exitStateGen++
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
	targetInstID := ""
	if ws.tracker.exitedAgentsEnabled {
		targetInstID = st.instanceID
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

	if m.beforeUnreadPersist != nil {
		m.beforeUnreadPersist()
	}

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
	instMismatch := ws.tracker.exitedAgentsEnabled && targetInstID != "" && st != nil && st.instanceID != targetInstID
	if st == nil || (st.status != herdr.StatusIdle && st.status != herdr.StatusDone) || st.sid != targetSID || instMismatch {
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
	defer func() {
		w.mu.Lock()
		w.stopped = true
		w.stopPIDNudgeLocked()
		w.mu.Unlock()
		if r := recover(); r != nil {
			if w.mgr != nil && w.mgr.s != nil && w.mgr.s.log != nil {
				w.mgr.s.log.Error("tmux watcher panic; stopping watcher", "owner", w.key.ownerID, "host", w.key.hostID, "panic", r)
			}
			if w.cancel != nil {
				w.cancel()
			}
			if w.mgr != nil {
				func() {
					w.mgr.mu.Lock()
					defer w.mgr.mu.Unlock()
					if cur, ok := w.mgr.hosts[w.key]; ok && cur == w {
						delete(w.mgr.hosts, w.key)
						for sid, hw := range w.mgr.sessToHost {
							if hw == w {
								delete(w.mgr.sessToHost, sid)
							}
						}
					}
				}()
			}
		}
	}()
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
			select {
			case <-w.pidNudgeCh:
			default:
			}
			w.scanOnce(ctx)
		case <-w.pidNudgeCh:
			timer.Stop()
			if !w.tryConsumePIDNudge() {
				continue
			}
			deb := time.NewTimer(w.mgr.debounce())
			select {
			case <-ctx.Done():
				deb.Stop()
				return
			case <-deb.C:
			}
			select {
			case <-w.pidNudgeCh:
			default:
			}
			if !w.tryConsumePIDNudge() {
				continue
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
	w.scanMu.Lock()
	defer w.scanMu.Unlock()
	if ctx.Err() != nil {
		return
	}
	client, sampleSess, sock := w.pickClientAndSocket()
	if client == nil && (w.mgr == nil || w.mgr.scanFn == nil) {
		return
	}
	began := w.mgr.now()
	var convoGen uint64
	if w.mgr != nil && w.mgr.s != nil && sampleSess != nil {
		convoGen = w.mgr.s.convoScans.currentGen(sampleSess)
	}
	w.mu.Lock()
	beganGen := w.snapGen
	beganInputSeqs := make(map[string]uint64, len(w.sessions))
	for id, ws := range w.sessions {
		if ws.sess != nil {
			beganInputSeqs[id] = ws.sess.ForegroundInputSeq()
		}
	}
	w.mu.Unlock()
	exitsOn := w.mgr != nil && w.mgr.s.exitedAgentsEnabled()
	var readSpecs, deleteSpecs []wrapperTokenSpec
	var activeKeepTokens []string
	allowOrphanCleanup := false
	if exitsOn {
		w.mu.Lock()
		needPendingLoad := !w.pendingLoaded
		w.mu.Unlock()
		if w.mgr != nil {
			w.mgr.flushEndedDirtyToks(ctx, w.key.ownerID, w.key.hostID)
		}
		if needPendingLoad && w.mgr != nil {
			if w.mgr.loadPendingLaunchesFromStore(ctx, w.key.ownerID, w.key.hostID) {
				w.mu.Lock()
				w.pendingLoaded = true
				w.mu.Unlock()
				allowOrphanCleanup = true
			}
		} else {
			allowOrphanCleanup = true
		}
		w.mu.Lock()
		for _, ws := range w.sessions {
			if ws == nil || ws.tracker == nil {
				continue
			}
			for _, st := range ws.tracker.panes {
				if st != nil && st.exitTok != "" {
					readSpecs = append(readSpecs, wrapperTokenSpec{Token: st.exitTok})
					activeKeepTokens = append(activeKeepTokens, st.exitTok)
				}
			}
			for _, ex := range ws.tracker.exited {
				if ex != nil && ex.exitTok != "" && ex.confidence < exitConfExplicit {
					readSpecs = append(readSpecs, wrapperTokenSpec{Token: ex.exitTok})
					activeKeepTokens = append(activeKeepTokens, ex.exitTok)
				}
			}
		}
		w.mu.Unlock()
		if w.mgr != nil {
			nowMs := exitedNow().UnixMilli()
			var expiredSpecs []wrapperTokenSpec
			func() {
				w.mgr.mu.Lock()
				defer w.mgr.mu.Unlock()
				for tok, pl := range w.mgr.pendingLaunches {
					// P1-8: Filter to this (ownerID, hostID) BEFORE checking expiry so a
					// watcher on host A never expires or queues deletes for host B's tokens.
					if pl.ownerID != w.key.ownerID || pl.hostID != w.key.hostID {
						continue
					}
					if !pl.needsProbe && pendingLaunchExpired(pl.state, pl.launchedAt, pl.effectiveLastSeenAt(), pl.inferredAt, nowMs) {
						expiredSpecs = append(expiredSpecs, wrapperTokenSpec{Token: tok, CacheDir: pl.cacheDir})
						continue
					}
					readSpecs = append(readSpecs, wrapperTokenSpec{Token: tok, CacheDir: pl.cacheDir})
					activeKeepTokens = append(activeKeepTokens, tok)
				}
				for tok, tb := range w.mgr.endedDirtyToks {
					if tb.ownerID == w.key.ownerID && tb.hostID == w.key.hostID {
						activeKeepTokens = append(activeKeepTokens, tok)
					}
				}
			}()
			var confirmedExpired []wrapperTokenSpec
			for _, sp := range expiredSpecs {
				if w.mgr.endPendingLaunchScoped(ctx, w.key.ownerID, w.key.hostID, sp.Token) {
					confirmedExpired = append(confirmedExpired, sp)
				}
			}
			if len(confirmedExpired) > 0 {
				w.mgr.queueDeleteTokenSpecs(w.key, confirmedExpired)
			}
			deleteSpecs = w.mgr.takeDeleteTokenSpecs(w.key)
		}
		readSpecs = sanitizeWrapperTokenSpecs(readSpecs)
		activeKeepTokens = sanitizeExitTokens(activeKeepTokens)
	}
	cmd := convoLocateTmuxAllWithSocketAndExitsTokenSpecsCleanup(sock, exitsOn, readSpecs, deleteSpecs, activeKeepTokens, allowOrphanCleanup)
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
		if len(deleteSpecs) > 0 && w.mgr != nil {
			w.mgr.queueDeleteTokenSpecs(w.key, deleteSpecs)
		}
		return
	}
	now := w.mgr.now()
	if err != nil {
		if len(deleteSpecs) > 0 && w.mgr != nil {
			w.mgr.queueDeleteTokenSpecs(w.key, deleteSpecs)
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
		// #9: When the tmux server itself exited (e.g. last session closed), list-panes
		// fails with tmuxPanesErr=="failed", yet wrapper exit/launchfail files (v9),
		// surviving-child probes, or legacy exit files may still be present.
		if exitsOn && located.tmuxPanesErr == "failed" && w.mgr != nil && w.mgr.s != nil {
			exitFiles := make(map[string]tmuxExitFileRecord, len(located.tmuxExits)*2)
			for _, ef := range located.tmuxExits {
				if ef.Token != "" {
					exitFiles["tok:"+ef.Token] = ef
				}
				exitFiles[tmuxPaneMatchKey(ef.ServerPID, ef.PaneID)] = ef
			}
			// P1-8: Collect known server identities watched on THIS socket so a
			// failed scan on socket A never consumes or invalidates server B's tokens.
			var sockServerKeys []string
			func() {
				w.mu.Lock()
				defer w.mu.Unlock()
				for _, ws := range w.sessions {
					if ws == nil || ws.sess == nil {
						continue
					}
					srvPID, wsRuntimeSock := ws.sess.CurrentTmuxServerIdentity()
					wsCfgSock := tmuxSocketOf(ws.sess)
					sockMatches := false
					switch {
					case wsRuntimeSock != "" && sock != "":
						sockMatches = wsRuntimeSock == sock || wsCfgSock == sock
					case sock == "":
						sockMatches = wsCfgSock == ""
					default:
						sockMatches = wsCfgSock == sock || (wsRuntimeSock == "" && wsCfgSock == "" && sampleSess != nil && tmuxSocketOf(sampleSess) == "")
					}
					if !sockMatches {
						continue
					}
					srvStart := ""
					if ws.tracker != nil {
						if srvPID == "" {
							srvPID = ws.tracker.serverPID
						}
						srvStart = ws.tracker.serverStart
					}
					if sk := tmuxServerIdentityKey(srvPID, srvStart); sk != "" {
						sockServerKeys = append(sockServerKeys, sk)
					}
				}
			}()
			belongsToFailedSock := func(srvKey string) bool {
				if srvKey == "" {
					return true
				}
				if len(sockServerKeys) == 0 {
					return false
				}
				for _, sk := range sockServerKeys {
					if tmuxServerIdentitiesMatch(srvKey, sk) {
						return true
					}
				}
				return false
			}
			var hostPending []*tmuxPendingLaunch
			func() {
				w.mgr.mu.Lock()
				defer w.mgr.mu.Unlock()
				for _, pl := range w.mgr.pendingLaunches {
					if pl.ownerID == w.key.ownerID && pl.hostID == w.key.hostID {
						cp := *pl
						hostPending = append(hostPending, &cp)
					}
				}
			}()
			var confirmedDelSpecs []wrapperTokenSpec
			var synced []store.ExitedAgent
			var invUpdates []pendingPersistReq
			notified := false
			for _, pl := range hostPending {
				wb := located.tmuxWraps[pl.exitTok]
				// Bind requested -> bound via .created + .claimed if needed (v6 §1, P1-3).
				if pl.state == store.PendingStateRequested && wb != nil && wrapperBindingMatchesCreatedAndClaimed(pl.exitTok, wb.Created, wb.Claimed) {
					pl.state = store.PendingStateBound
					pl.paneID = wb.Created.PaneID
					pl.panePID = wb.Created.PanePID
					pl.paneStart = wb.Created.ShellStart
					pl.shellPID = wb.Created.PanePID
					pl.shellStart = wb.Created.ShellStart
					pl.bootID = wb.Created.BootID
					pl.cacheDir = wb.Created.CacheDir
					pl.serverKey = tmuxServerIdentityKey(wb.Created.ServerPID, wb.Created.ServerStart)
				}
				if pl.state != store.PendingStateBound {
					continue
				}
				if !belongsToFailedSock(pl.serverKey) {
					continue
				}
				// Single transient list-panes failure MUST NOT invalidate a launch whose
				// wrapper shell (or tmux server) is still alive in /proc or cprobe.
				if isWrapperShellAliveInScan(pl, wb, located.procs) {
					continue
				}
				// P1-7: Even when list-panes fails (tmux server gone) and there is NO
				// .exit file (e.g. wrapper SIGKILLed), if the bound child is still alive,
				// mark invalidated and do NOT emit exit.
				if isWrapperChildAliveInScan(pl, wb, located.procs) {
					func() {
						w.mgr.mu.Lock()
						defer w.mgr.mu.Unlock()
						if livePL := w.mgr.pendingLaunches[pl.exitTok]; livePL != nil {
							if livePL.childPID == 0 && wb != nil && wb.ChildPID > 0 && wb.ChildProbe != nil && wb.ChildProbe.ChildPID == wb.ChildPID {
								livePL.childPID = wb.ChildPID
								livePL.childStart = wb.ChildProbe.ChildStart
							}
							livePL.lastSeenAt = now.UnixMilli()
							if !livePL.invalidated || !livePL.invalidatedDirty {
								livePL.invalidated = true
								livePL.invalidatedDirty = true
								livePL.invalidatedGen++
							}
							invUpdates = append(invUpdates, pendingPersistReq{
								rec:         livePL.toStoreRecord(),
								invalidated: true,
								invGen:      livePL.invalidatedGen,
							})
						}
					}()
					continue
				}
				hasTermFile := wb != nil && (wb.LaunchFail != nil || wb.Exit != nil)
				invalidatedChildGone := !hasTermFile && pl.invalidated && pl.childPID > 0
				if hasTermFile || invalidatedChildGone {
					var dec wrapperDecision
					if hasTermFile {
						dec = evaluateWrapperExit(pl.shellPID, pl.shellStart, pl.bootID, pl.childPID, pl.childStart, wrapperBodyClass(pl.verifiedKind), pl.invalidated, wb.LaunchFail, wb.Exit)
					} else {
						// P1-7: Wrapper died earlier without .exit while child lived;
						// child has now finally exited -> unknown, non-abnormal exit.
						dec = wrapperDecision{
							Ready:        true,
							ExitAbnormal: false,
							FailKind:     "exit_unknown",
							ExitReason:   "wrapper_invalidated",
							Confidence:   exitConfInferred,
							Source:       "wrapper:unknown",
						}
					}
					if !dec.Ready {
						continue
					}
					srv := pl.serverKey
					srvPID, _, _ := strings.Cut(srv, ":")
					instID := pl.instanceID
					if instID == "" {
						instID = exitedAgentInstanceID(
							w.mgr.s, pl.ownerID, pl.hostID, store.PersistTmux,
							srv, pl.paneID, tmuxProcIdentityKey(pl.childPID, pl.childStart, pl.panePID, pl.paneStart),
						)
					}
					exitSig := ""
					if dec.ExitCode != nil {
						exitSig = wrapperSignalHintForExitCode(*dec.ExitCode)
					}
					rec := store.ExitedAgent{
						OwnerID:        pl.ownerID,
						HostID:         pl.hostID,
						InstanceID:     instID,
						Backend:        store.PersistTmux,
						ServerKey:      tmuxSeenServerKey(w.key.hostConfig, sock, srvPID),
						MuxSession:     pl.muxSession,
						SessionID:      pl.sessionID,
						PaneID:         pl.paneID,
						StablePaneID:   fmt.Sprintf("tmux:%s:%s", srv, pl.paneID),
						ProcPID:        pl.childPID,
						ProcStart:      pl.childStart,
						PanePID:        pl.panePID,
						PaneStart:      pl.paneStart,
						WorkspaceID:    "@exited-" + pl.paneID,
						WorkspaceLabel: pl.muxSession,
						Agent:          pl.agent,
						Title:          pl.title,
						Cwd:            pl.cwd,
						ExitCode:       cloneIntPtr(dec.ExitCode),
						ExitSignal:     exitSig,
						ExitReason:     dec.ExitReason,
						ExitAbnormal:   dec.ExitAbnormal,
						FailKind:       dec.FailKind,
						Confidence:     dec.Confidence,
						Source:         dec.Source,
						Seq:            1,
						Round:          1,
						Seen:           !dec.ExitAbnormal,
						ExitedAt:       now.UnixMilli(),
					}
					if mergedRec, changed, persisted := w.mgr.s.exitedAgents.recordExit(context.Background(), rec); persisted {
						if w.mgr.endPendingLaunchScoped(context.Background(), pl.ownerID, pl.hostID, pl.exitTok) {
							confirmedDelSpecs = append(confirmedDelSpecs, wrapperTokenSpec{Token: pl.exitTok, CacheDir: pl.cacheDir})
						}
						notified = true
						if changed {
							synced = append(synced, mergedRec)
						}
					}
					continue
				}
				ef, ok := exitFiles["tok:"+pl.exitTok]
				if !ok {
					continue
				}
				if ef.PanePID > 0 && pl.panePID > 0 && ef.PanePID != pl.panePID {
					continue
				}
				abn, fk, conf := classifyAgentExitDetailed(ef.ExitCode, ef.Signal, "", true)
				srv := pl.serverKey
				if srv == "" {
					srv = tmuxServerIdentityKey(ef.ServerPID, ef.ServerStart)
				}
				instID := pl.instanceID
				if recentID, found := w.mgr.s.exitedAgents.findMatchingRecentForPaneWithChild(pl.ownerID, pl.hostID, store.PersistTmux, srv, pl.paneID, pl.panePID, pl.paneStart, pl.childPID, pl.childStart, pl.launchedAt-5000); found {
					instID = recentID
				}
				if instID == "" {
					instID = exitedAgentInstanceID(
						w.mgr.s, pl.ownerID, pl.hostID, store.PersistTmux,
						srv, pl.paneID, tmuxProcIdentityKey(0, 0, pl.panePID, pl.paneStart),
					)
				}
				rec := store.ExitedAgent{
					OwnerID:        pl.ownerID,
					HostID:         pl.hostID,
					InstanceID:     instID,
					Backend:        store.PersistTmux,
					ServerKey:      tmuxSeenServerKey(w.key.hostConfig, sock, ef.ServerPID),
					MuxSession:     pl.muxSession,
					SessionID:      pl.sessionID,
					PaneID:         pl.paneID,
					StablePaneID:   fmt.Sprintf("tmux:%s:%s", srv, pl.paneID),
					PanePID:        pl.panePID,
					PaneStart:      pl.paneStart,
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
				if mergedRec, changed, persisted := w.mgr.s.exitedAgents.recordExit(context.Background(), rec); persisted {
					if w.mgr.endPendingLaunchScoped(context.Background(), pl.ownerID, pl.hostID, pl.exitTok) {
						confirmedDelSpecs = append(confirmedDelSpecs, wrapperTokenSpec{Token: pl.exitTok, CacheDir: pl.cacheDir})
					}
					notified = true
					if changed {
						synced = append(synced, mergedRec)
					}
				}
			}
			if len(invUpdates) > 0 && w.mgr.s.store != nil {
				for _, req := range invUpdates {
					uctx, ucancel := context.WithTimeout(context.Background(), 2*time.Second)
					uerr := w.mgr.s.store.UpsertExitedPendingLaunch(uctx, req.rec)
					ucancel()
					if uerr == nil && req.invalidated {
						func() {
							w.mgr.mu.Lock()
							defer w.mgr.mu.Unlock()
							if livePL := w.mgr.pendingLaunches[req.rec.ExitTok]; livePL != nil && livePL.invalidatedGen == req.invGen {
								livePL.invalidatedDirty = false
							}
						}()
					}
				}
			}
			if len(confirmedDelSpecs) > 0 {
				w.mgr.queueDeleteTokenSpecs(w.key, confirmedDelSpecs)
			}
			for _, u := range synced {
				w.mgr.syncExitedRecord(u.OwnerID, u.HostID, u)
			}
			if notified && w.mgr.s.events != nil {
				w.mgr.s.events.NotifyAgentsChanged(w.key.ownerID, w.key.hostID)
			}
		}
		w.handleFailure(now)
		return
	}
	var panes []tmuxPaneRecord
	var panesIncomplete bool
	if exitsOn {
		panes, panesIncomplete = parseTmuxListPanesOptsChecked(located.tmuxPanesRaw, true, located.tmuxPanesV2)
	} else {
		panes = parseTmuxListPanes(located.tmuxPanesRaw)
	}
	w.mu.Lock()
	prevNonEmpty := len(w.lastPanes) > 0
	staleEarly := w.snapGen != beganGen
	w.mu.Unlock()
	if staleEarly {
		// An invalidation arrived after this scan started: drop the pre-move
		// result without seeding convoScans or publishing a snapshot; the
		// invalidation's nudge triggers the next scan.
		return
	}
	if (exitsOn && panesIncomplete) || (len(panes) == 0 && (prevNonEmpty || strings.TrimSpace(located.tmuxPanesRaw) != "")) {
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
		w.mgr.s.convoScans.seed(sampleSess, cacheCmd, out, now, began, convoGen)
		if cfgSock := sampleSess.CurrentTmuxSocket(); cfgSock != sock {
			w.mgr.s.convoScans.seed(sampleSess, convoLocateTmuxAllWithSocketAndExits(cfgSock, exitsOn), out, now, began, convoGen)
		}
		for _, proc := range located.procs {
			if proc.agent == "opencode" && proc.ocService {
				w.mgr.s.nudgeOpenCodeBridge(sampleSess.OwnerID, sampleSess.HostID)
				break
			}
		}
	}

	matched := matchTmuxPaneProcs(panes, located.procs)
	if client != nil && (w.mgr == nil || w.mgr.scanFn == nil) {
		populateTmuxAgyEvidence(ctx, client, sock, panes, matched)
	}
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
		notifyChanged   bool
		cwds            []string
		transitions     []tmuxTransitionEvent
		agyErrProbes    []tmuxAgyErrProbe
		relocPanes      []string
		gonePanes       []string
		boundID         string
		boundServerPID  string
		boundSocketPath string
		resolvedName    string
		serverLost      bool
		workspaces      []herdrWorkspace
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
	var beforeScanApply func()
	if w.mgr != nil {
		func() {
			w.mgr.mu.Lock()
			defer w.mgr.mu.Unlock()
			beforeScanApply = w.mgr.beforeScanApply
			if exitsOn {
				for _, pl := range w.mgr.pendingLaunches {
					if pl.ownerID == w.key.ownerID && pl.hostID == w.key.hostID {
						cp := *pl
						hostPending = append(hostPending, &cp)
					}
				}
			}
		}()
	}

	// Precompute scanned server identities for strict multi-server isolation (P1-8):
	// if a pending launch carries <pid>:<start>, it MUST match <pid>:<start> exactly
	// and NEVER fall back to bare <pid> across a restarted server that reused the PID.
	scannedExactServers := map[string]bool{}
	scannedServerPIDs := map[string]bool{}
	for _, p := range panes {
		if p.ServerPID != "" {
			scannedServerPIDs[p.ServerPID] = true
			if sk := tmuxServerIdentityKey(p.ServerPID, p.ServerStart); sk != "" {
				scannedExactServers[sk] = true
			}
		}
	}
	serverWasScannedExact := func(serverKey string) bool {
		if serverKey == "" {
			return len(panes) > 0
		}
		if strings.Contains(serverKey, ":") {
			return scannedExactServers[serverKey]
		}
		return scannedServerPIDs[serverKey]
	}

	// Reconcile v9 wrapper-shell bundles BEFORE applyScanFull:
	//  1. Bind `requested` -> `bound` strictly via .created + .claimed + token match (P1-3).
	//  2. Perform Path-R live child verification from /proc/<cpid> cross-checked against
	//     .child metadata, wrapper shell starttime, and host boot_id (P1-3, P1-4).
	//  3. Invalidate wrapper exit files if the wrapper shell ended while the bound
	//     child agent process is still alive (P1-7), persisting to SQLite with retry.
	//  4. Build boundWrapperAliveByKey and boundChildAliveByKey keyed by (serverPID, paneID)
	//     so live wrappers and surviving bound children never infer premature exits (P1-7, P1-8).
	boundWrapperAliveByKey := map[string]bool{}
	boundChildAliveByKey := map[string]bool{}
	tokCacheDir := map[string]string{}
	var wrapperStateUpdates []pendingPersistReq
	if exitsOn && len(hostPending) > 0 && w.mgr != nil {
		for _, pl := range hostPending {
			if pl.cacheDir != "" {
				tokCacheDir[pl.exitTok] = pl.cacheDir
			}
		}
		isWrapperPaneAlive := func(pl *tmuxPendingLaunch) (string, bool) {
			if pl.paneID == "" || pl.shellPID <= 0 {
				return "", false
			}
			for _, p := range panes {
				if p.PaneDead || p.PaneID != pl.paneID {
					continue
				}
				srvKey := tmuxServerIdentityKey(p.ServerPID, p.ServerStart)
				if tmuxServerIdentitiesMatch(pl.serverKey, srvKey) && p.PanePID == pl.shellPID {
					return srvKey, true
				}
			}
			return "", false
		}
		func() {
			// P0-1: Always release w.mgr.mu via defer so no unexpected panic can deadlock.
			w.mgr.mu.Lock()
			defer w.mgr.mu.Unlock()
			for _, pl := range hostPending {
				wb := located.tmuxWraps[pl.exitTok]
				dirty := pl.invalidatedDirty
				if pl.state == store.PendingStateRequested && wb != nil && wrapperBindingMatchesCreatedAndClaimed(pl.exitTok, wb.Created, wb.Claimed) {
					pl.state = store.PendingStateBound
					pl.paneID = wb.Created.PaneID
					pl.panePID = wb.Created.PanePID
					pl.paneStart = wb.Created.ShellStart
					pl.shellPID = wb.Created.PanePID
					pl.shellStart = wb.Created.ShellStart
					pl.bootID = wb.Created.BootID
					pl.cacheDir = wb.Created.CacheDir
					pl.serverKey = tmuxServerIdentityKey(wb.Created.ServerPID, wb.Created.ServerStart)
					if pl.cacheDir != "" {
						tokCacheDir[pl.exitTok] = pl.cacheDir
					}
					if pl.instanceID == "" && pl.serverKey != "" && w.mgr.s != nil {
						pl.instanceID = exitedAgentInstanceID(
							w.mgr.s, pl.ownerID, pl.hostID, store.PersistTmux,
							pl.serverKey, pl.paneID, tmuxProcIdentityKey(0, 0, pl.panePID, pl.paneStart),
						)
					}
					dirty = true
				}
				if pl.state == store.PendingStateBound {
					boundSrvKey := pl.serverKey
					matchedSrvKey, wrapAlive := isWrapperPaneAlive(pl)
					if wrapAlive {
						if matchedSrvKey != "" {
							boundSrvKey = matchedSrvKey
						}
						boundWrapperAliveByKey[tmuxPaneMatchKey(boundSrvKey, pl.paneID)] = true
					}
					if !pl.invalidated && wb != nil && wb.ChildMeta != nil && wb.ChildPID > 0 && wb.ChildStart > 0 && wb.ChildProbe != nil {
						cp := wb.ChildProbe
						cm := wb.ChildMeta
						shellMetaOK := wrapperShellIdentityMatches(pl.shellPID, pl.shellStart, pl.bootID, cm.ShellPID, cm.ShellStart, cm.BootID)
						probeShellOK := pl.shellPID > 0 && cp.PPID == pl.shellPID &&
							pl.shellStart > 0 && cp.ShellStart > 0 && cp.ShellStart == pl.shellStart &&
							pl.bootID != "" && cp.HostBootID == pl.bootID
						// P1-3: Independent child starttime equality against .cpid (pivot-v9 §1).
						childIdentityOK := cp.ChildPID == wb.ChildPID &&
							cp.ChildStart > 0 && cp.ChildStart == wb.ChildStart &&
							cp.ChildStart >= pl.shellStart &&
							(cm.PreStart <= 0 || cp.ChildStart >= cm.PreStart) &&
							len(cp.Cmdline) > 0
						if shellMetaOK && probeShellOK && childIdentityOK {
							if pl.childPID == 0 || (pl.childPID == cp.ChildPID && (pl.childStart == 0 || pl.childStart == cp.ChildStart)) {
								cls := string(verifyWrapperChildBodyWithMeta(pl.agent, cp, cm))
								// P1-新2: Allow verifiedKind to upgrade from '' or 'unknown'
								// to a verified class for the SAME (childPID, childStart).
								canUpgradeKind := pl.verifiedKind == "" ||
									(pl.verifiedKind == string(wrapperBodyUnknown) && cls != "" && cls != string(wrapperBodyUnknown))
								if pl.childPID != cp.ChildPID || pl.childStart != cp.ChildStart || (canUpgradeKind && pl.verifiedKind != cls) {
									pl.childPID = cp.ChildPID
									pl.childStart = cp.ChildStart
									if canUpgradeKind {
										pl.verifiedKind = cls
									}
									dirty = true
								}
							}
						}
					}
					childAlive := isWrapperChildAliveInScan(pl, wb, located.procs)
					if childAlive {
						boundChildAliveByKey[tmuxPaneMatchKey(boundSrvKey, pl.paneID)] = true
						// If wrapper died before first Path-R scan but .cpid + live probe proved
						// child is alive, record childPID/childStart so subsequent scans keep tracking it.
						if pl.childPID == 0 && wb != nil && wb.ChildPID > 0 && wb.ChildProbe != nil && wb.ChildProbe.ChildPID == wb.ChildPID && (wb.ChildStart <= 0 || wb.ChildProbe.ChildStart == wb.ChildStart) {
							pl.childPID = wb.ChildPID
							pl.childStart = wb.ChildProbe.ChildStart
							dirty = true
						}
					}
					// P1-7 & P1-8: Only invalidate when THIS pending launch's server was
					// actually scanned in this pass and the wrapper pane is gone while child lives.
					if !pl.invalidated && !wrapAlive && childAlive && serverWasScannedExact(pl.serverKey) {
						pl.invalidated = true
						pl.invalidatedDirty = true
						dirty = true
					}
				}
				if dirty {
					if livePL := w.mgr.pendingLaunches[pl.exitTok]; livePL != nil {
						if livePL.state != store.PendingStateEnded {
							if livePL.state == store.PendingStateRequested && pl.state == store.PendingStateBound {
								livePL.state = store.PendingStateBound
							}
							if livePL.paneID == "" {
								livePL.paneID = pl.paneID
							}
							if livePL.panePID <= 0 {
								livePL.panePID = pl.panePID
							}
							if livePL.paneStart <= 0 {
								livePL.paneStart = pl.paneStart
							}
							if livePL.shellPID <= 0 {
								livePL.shellPID = pl.shellPID
							}
							if livePL.shellStart <= 0 {
								livePL.shellStart = pl.shellStart
							}
							if livePL.bootID == "" {
								livePL.bootID = pl.bootID
							}
							if livePL.cacheDir == "" {
								livePL.cacheDir = pl.cacheDir
							}
							if livePL.serverKey == "" {
								livePL.serverKey = pl.serverKey
							}
							if livePL.instanceID == "" {
								livePL.instanceID = pl.instanceID
							}
							if livePL.childPID <= 0 && pl.childPID > 0 && pl.childStart > 0 {
								livePL.childPID = pl.childPID
								livePL.childStart = pl.childStart
							}
							// P1-新2: Allow verifiedKind upgrade from '' or 'unknown' -> verified
							// for the SAME child identity; never downgrade or overwrite verified.
							if pl.verifiedKind != "" &&
								(livePL.childPID == 0 || (livePL.childPID == pl.childPID && (livePL.childStart == 0 || livePL.childStart == pl.childStart))) &&
								(livePL.verifiedKind == "" || (livePL.verifiedKind == string(wrapperBodyUnknown) && pl.verifiedKind != string(wrapperBodyUnknown))) {
								livePL.verifiedKind = pl.verifiedKind
							}
							if pl.invalidated {
								if !livePL.invalidated || pl.invalidatedDirty {
									livePL.invalidated = true
									livePL.invalidatedDirty = true
									livePL.invalidatedGen++
								}
							}
							wrapperStateUpdates = append(wrapperStateUpdates, pendingPersistReq{
								rec:         livePL.toStoreRecord(),
								invalidated: livePL.invalidated,
								invGen:      livePL.invalidatedGen,
							})
						}
					}
				}
			}
		}()
		if len(wrapperStateUpdates) > 0 && w.mgr.s != nil && w.mgr.s.store != nil {
			for _, req := range wrapperStateUpdates {
				uctx, ucancel := context.WithTimeout(context.Background(), 2*time.Second)
				uerr := w.mgr.s.store.UpsertExitedPendingLaunch(uctx, req.rec)
				ucancel()
				if uerr == nil {
					if req.invalidated {
						func() {
							w.mgr.mu.Lock()
							defer w.mgr.mu.Unlock()
							if livePL := w.mgr.pendingLaunches[req.rec.ExitTok]; livePL != nil && livePL.invalidatedGen == req.invGen {
								livePL.invalidatedDirty = false
							}
						}()
					}
				} else if w.mgr.s.log != nil {
					w.mgr.s.log.Warn("exited pending launch update failed", "tok", req.rec.ExitTok, "err", uerr)
				}
			}
		}
	}

	// Hoist all persisted-exit SQLite loads BEFORE entering the main apply loop
	// so w.mu is NEVER released while iterating w.sessions (eliminating N1).
	type preloadSpec struct {
		id            string
		ws            *tmuxWatchedSession
		ownerID       int64
		hostID        int64
		seenServerKey string
		seenSrv       string
		sessIDWant    string
	}
	type preloadRes struct {
		spec    preloadSpec
		records []store.ExitedAgent
	}
	var preloaded []preloadRes
	var beganExitGen uint64
	var beganCentralGen uint64
	fetchPreload := func(specs []preloadSpec) ([]preloadRes, uint64) {
		cGen := w.mgr.s.exitedAgents.currentStateGen()
		out := make([]preloadRes, 0, len(specs))
		for _, sp := range specs {
			recs, loaded := w.mgr.s.exitedAgents.listForScope(ctx, sp.ownerID, sp.hostID, store.PersistTmux, sp.seenServerKey, sp.sessIDWant)
			if loaded {
				out = append(out, preloadRes{spec: sp, records: recs})
			}
		}
		return out, cGen
	}
	var preloadSpecs []preloadSpec
	if exitsOn && w.mgr != nil && w.mgr.s != nil {
		w.mu.Lock()
		beganExitGen = w.exitStateGen
		for id, ws := range w.sessions {
			if ws == nil || ws.sess == nil || ws.tracker == nil || ws.tracker.persistedLoaded || ws.sess.OwnerID <= 0 || ws.sess.HostID <= 0 {
				continue
			}
			if !sessRunning(ws.sess) || ws.sess.CurrentPersistence() != store.PersistTmux {
				continue
			}
			seenSrv, seenSock := ws.sess.CurrentTmuxServerIdentity()
			if seenSrv == "" {
				seenSrv = ws.tracker.serverPID
			}
			if seenSock == "" {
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
			seenServerKey := ""
			if seenSrv != "" {
				seenServerKey = tmuxSeenServerKey(w.key.hostConfig, seenSock, seenSrv)
			}
			sessIDWant := ws.sess.CurrentTmuxSessionID()
			if sessIDWant == "" {
				sessIDWant = ws.tracker.sessionID
			}
			preloadSpecs = append(preloadSpecs, preloadSpec{
				id:            id,
				ws:            ws,
				ownerID:       ws.sess.OwnerID,
				hostID:        ws.sess.HostID,
				seenServerKey: seenServerKey,
				seenSrv:       seenSrv,
				sessIDWant:    sessIDWant,
			})
		}
		w.mu.Unlock()

		if len(preloadSpecs) > 0 {
			preloaded, beganCentralGen = fetchPreload(preloadSpecs)
		}
	}
	if beforeScanApply != nil {
		beforeScanApply()
	}

	w.mu.Lock()
	if w.snapGen != beganGen {
		w.mu.Unlock()
		return
	}
	// #6: If a concurrent /seen, /unread, recordExit, or eviction mutated exited
	// state while w.mu was unlocked for preload (or beforeScanApply), re-fetch so
	// initial preload NEVER overwrites newer seen/unread state.
	preloadFresh := true
	if len(preloadSpecs) > 0 && w.mgr != nil && w.mgr.s != nil {
		for attempt := 0; attempt < 4; attempt++ {
			if w.exitStateGen == beganExitGen && w.mgr.s.exitedAgents.currentStateGen() == beganCentralGen {
				break
			}
			beganExitGen = w.exitStateGen
			w.mu.Unlock()
			preloaded, beganCentralGen = fetchPreload(preloadSpecs)
			w.mu.Lock()
			if w.snapGen != beganGen {
				w.mu.Unlock()
				return
			}
		}
		if w.exitStateGen != beganExitGen || w.mgr.s.exitedAgents.currentStateGen() != beganCentralGen {
			// Still racing after bounded retries: skip marking persistedLoaded so the next scan retries cleanly.
			preloadFresh = false
		}
	}
	// Re-validate every preloaded session pointer under w.mu (N1): a session
	// removed or replaced while w.mu was unlocked is skipped safely.
	if preloadFresh {
		for _, pr := range preloaded {
			curWS := w.sessions[pr.spec.id]
			if curWS == nil || curWS != pr.spec.ws || curWS.tracker == nil || curWS.tracker.persistedLoaded {
				continue
			}
			curWS.tracker.persistedLoaded = true
			for _, rec := range pr.records {
				if _, exists := curWS.tracker.exited[rec.InstanceID]; exists {
					continue
				}
				pIdx := 0
				if rec.PaneIndex != nil {
					pIdx = *rec.PaneIndex
				}
				// #11 / Review #5: Restore exitTok from matching persisted pending launch
				// using the shared identity matcher (rejecting start-time/server conflicts).
				restoredTok := ""
				if rec.Confidence < exitConfExplicit && len(hostPending) > 0 {
					candID := tmuxRecordIdentity{
						ServerKey:    rec.ServerKey,
						StablePaneID: rec.StablePaneID,
						PaneID:       rec.PaneID,
						PanePID:      rec.PanePID,
						PaneStart:    rec.PaneStart,
						ProcPID:      rec.ProcPID,
						ProcStart:    rec.ProcStart,
					}
					for _, pl := range hostPending {
						if pl.instanceID != "" && pl.instanceID == rec.InstanceID {
							restoredTok = pl.exitTok
							break
						}
						if tmuxPendingMatchesIdentity(tmuxPendingIdentity{
							ServerKey: pl.serverKey,
							PaneID:    pl.paneID,
							PanePID:   pl.panePID,
							PaneStart: pl.paneStart,
						}, candID) {
							restoredTok = pl.exitTok
							break
						}
					}
				}
				seenRound := int64(0)
				if rec.Seen {
					seenRound = rec.Round
				}
				curWS.tracker.exited[rec.InstanceID] = &tmuxExitedAgent{
					instanceID:   rec.InstanceID,
					exitTok:      restoredTok,
					seq:          rec.Seq,
					paneID:       rec.PaneID,
					panePID:      rec.PanePID,
					agent:        rec.Agent,
					windowID:     rec.WorkspaceID,
					windowIdx:    rec.WorkspaceNum,
					windowName:   rec.WorkspaceLabel,
					paneIdx:      pIdx,
					title:        rec.Title,
					cwd:          rec.Cwd,
					sid:          rec.AgentSession,
					serverPID:    pr.spec.seenSrv,
					pid:          rec.ProcPID,
					start:        rec.ProcStart,
					round:        rec.Round,
					seenRound:    seenRound,
					seen:         rec.Seen,
					seenAt:       rec.SeenAt,
					exitCode:     cloneIntPtr(rec.ExitCode),
					exitSignal:   rec.ExitSignal,
					exitReason:   rec.ExitReason,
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

	w.failCount = 0
	w.firstFailAt = time.Time{}
	w.backoffUntil = time.Time{}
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
	type exitedPersistJob struct {
		rec store.ExitedAgent
		tok string
	}
	var unreadClears []unreadClearJob
	var exitedPersistJobs []exitedPersistJob

	// Transfer moved live panes between watched sessions on the same tmux server
	// BEFORE running applyScanFull so moved panes preserve their exact round
	// and exitTok (#5).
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

	// Track tokens newly attached to live panes in this scan (updated under
	// w.mgr.mu AFTER releasing w.mu to preserve lock order).
	type attachedTokUpdate struct {
		tok    string
		instID string
	}
	var attachedTokens []attachedTokUpdate

	items := make([]publishItem, 0, len(sessIDs))
	for _, id := range sessIDs {
		ws := w.sessions[id]
		if ws == nil || ws.sess == nil || ws.tracker == nil || !sessRunning(ws.sess) || ws.sess.CurrentPersistence() != store.PersistTmux {
			continue
		}
		boundSrv, boundSock := ws.sess.CurrentTmuxServerIdentity()
		seenSrv, seenSock := boundSrv, boundSock
		if seenSrv == "" {
			seenSrv = ws.tracker.serverPID
		}
		if seenSock == "" {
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
		ws.tracker.scanProcIncomplete = located.noProc || located.fastIncomplete
		ws.tracker.boundWrapperAlive = boundWrapperAliveByKey
		ws.tracker.boundChildAlive = boundChildAliveByKey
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
		// Bind BOUND pending launch tokens to live panes seen in this session using
		// the shared identity matcher without mutating st.instanceID (N10, P1-6, P1-新4).
		if exitsOn && len(hostPending) > 0 {
			for _, pl := range hostPending {
				if pl.state != store.PendingStateBound {
					continue
				}
				if st := ws.tracker.panes[pl.paneID]; st != nil && st.exitTok == "" {
					if tmuxPendingMatchesIdentity(tmuxPendingIdentity{
						ServerKey:       pl.serverKey,
						PaneID:          pl.paneID,
						PanePID:         pl.panePID,
						PaneStart:       pl.paneStart,
						ChildPID:        pl.childPID,
						ChildStart:      pl.childStart,
						AllowDescendant: pl.verifiedKind == string(wrapperBodyLauncher),
					}, tmuxRecordIdentity{
						ServerKey: tmuxServerIdentityKey(st.serverPID, st.serverStart),
						PaneID:    pl.paneID,
						PanePID:   st.panePID,
						ProcPID:   st.pid,
						ProcStart: st.start,
					}) {
						st.exitTok = pl.exitTok
						pl.attached = true
						pl.instanceID = st.instanceID
						attachedTokens = append(attachedTokens, attachedTokUpdate{tok: pl.exitTok, instID: st.instanceID})
					}
				}
			}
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
					StablePaneID:   fmt.Sprintf("tmux:%s:%s", tmuxServerIdentityKey(ex.serverPID, ex.serverStart), ex.paneID),
					ProcPID:        ex.pid,
					ProcStart:      ex.start,
					PanePID:        ex.panePID,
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
				exitedPersistJobs = append(exitedPersistJobs, exitedPersistJob{rec: rec, tok: ex.consumedTok})
				ex.consumedTok = ""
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
			notifyChanged:   res.notifyChanged,
			cwds:            cwds,
			transitions:     res.transitions,
			agyErrProbes:    res.agyErrProbes,
			relocPanes:      res.relocPanes,
			gonePanes:       res.gonePanes,
			boundID:         res.boundID,
			boundServerPID:  res.boundServerPID,
			boundSocketPath: res.boundSocketPath,
			resolvedName:    res.resolvedName,
			serverLost:      res.serverLost,
			workspaces:      res.summary.Workspaces,
		})
	}
	w.mu.Unlock()

	if len(attachedTokens) > 0 && w.mgr != nil {
		var toSync []store.ExitedPendingLaunch
		func() {
			w.mgr.mu.Lock()
			defer w.mgr.mu.Unlock()
			for _, upd := range attachedTokens {
				if livePL := w.mgr.pendingLaunches[upd.tok]; livePL != nil && livePL.state != store.PendingStateEnded {
					livePL.attached = true
					if upd.instID != "" && livePL.instanceID == "" {
						livePL.instanceID = upd.instID
						toSync = append(toSync, livePL.toStoreRecord())
					}
				}
			}
		}()
		if w.mgr.s != nil && w.mgr.s.store != nil {
			for _, sp := range toSync {
				sctx, scancel := context.WithTimeout(context.Background(), 2*time.Second)
				if uerr := w.mgr.s.store.UpsertExitedPendingLaunch(sctx, sp); uerr != nil && w.mgr.s.log != nil {
					w.mgr.s.log.Warn("exited pending launch sync failed", "tok", sp.ExitTok, "err", uerr)
				}
				scancel()
			}
		}
	}

	// Refresh last_seen_at for pending launches whose pane is still alive in this scan (N14),
	// so long-running agents (>24h) stay registered until 24h after their last observed activity.
	// Also resolve single-probe recovery grace PER tmux server identity (Review #18, P1-8):
	// scanning server A never consumes server B's recovery probe even when PIDs collide.
	if exitsOn && len(hostPending) > 0 && w.mgr != nil {
		nowMs := exitedNow().UnixMilli()
		touchThreshold := exitedPendingTouchInterval.Milliseconds()
		liveSet := make(map[string]bool, len(hostPending))
		var liveToks []string
		for _, pl := range hostPending {
			for _, p := range panes {
				if p.PaneDead || p.PaneID != pl.paneID {
					continue
				}
				srvKey := tmuxServerIdentityKey(p.ServerPID, p.ServerStart)
				srvMatch := tmuxServerIdentitiesMatch(pl.serverKey, srvKey)
				pidMatch := pl.panePID == 0 || p.PanePID == 0 || pl.panePID == p.PanePID
				if srvMatch && pidMatch {
					liveToks = append(liveToks, pl.exitTok)
					liveSet[pl.exitTok] = true
					break
				}
			}
		}
		var toTouchDB []string
		var toExpireAfterProbe []string
		var toClearProbeDB []string
		func() {
			w.mgr.mu.Lock()
			defer w.mgr.mu.Unlock()
			for _, tok := range liveToks {
				if livePL := w.mgr.pendingLaunches[tok]; livePL != nil {
					wasNeedsProbe := livePL.needsProbe
					livePL.needsProbe = false
					if nowMs > livePL.lastSeenAt {
						livePL.lastSeenAt = nowMs
					}
					if wasNeedsProbe || nowMs-livePL.persistedLastSeenAt >= touchThreshold {
						toTouchDB = append(toTouchDB, tok)
						livePL.persistedLastSeenAt = nowMs
					}
				}
			}
			for _, pl := range hostPending {
				if !pl.needsProbe || liveSet[pl.exitTok] {
					continue
				}
				// P1-8: Only consume a server's upgrade probe once that exact server identity was scanned.
				if !serverWasScannedExact(pl.serverKey) {
					continue
				}
				if _, hasEF := exitFiles["tok:"+pl.exitTok]; hasEF {
					continue
				}
				if wb := located.tmuxWraps[pl.exitTok]; wb != nil && (wb.LaunchFail != nil || wb.Exit != nil) {
					continue
				}
				if livePL := w.mgr.pendingLaunches[pl.exitTok]; livePL != nil && livePL.needsProbe {
					livePL.needsProbe = false
					if pendingLaunchExpired(livePL.state, livePL.launchedAt, livePL.effectiveLastSeenAt(), livePL.inferredAt, nowMs) {
						toExpireAfterProbe = append(toExpireAfterProbe, pl.exitTok)
					} else {
						toClearProbeDB = append(toClearProbeDB, pl.exitTok)
					}
				}
			}
		}()
		if len(toTouchDB) > 0 && w.mgr.s != nil && w.mgr.s.store != nil {
			tctx, tcancel := context.WithTimeout(context.Background(), 2*time.Second)
			if terr := w.mgr.s.store.TouchExitedPendingLaunches(tctx, toTouchDB, nowMs); terr != nil && w.mgr.s.log != nil {
				w.mgr.s.log.Warn("exited pending launch touch failed", "err", terr)
			}
			tcancel()
		}
		if len(toClearProbeDB) > 0 && w.mgr.s != nil && w.mgr.s.store != nil {
			tctx, tcancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = w.mgr.s.store.TouchExitedPendingLaunches(tctx, toClearProbeDB, 1)
			tcancel()
		}
		for _, tok := range toExpireAfterProbe {
			w.mgr.endPendingLaunch(context.Background(), tok)
		}
	}

	// Evaluate v9 wrapper-shell terminal results (.launchfail / .exit) AND
	// invalidated surviving children that have now finally exited without .exit
	// for bound launches belonging to the tmux server(s) scanned in this pass (P1-7, P1-8, P1-新4).
	if exitsOn && len(hostPending) > 0 && w.mgr != nil && w.mgr.s != nil {
		for _, pl := range hostPending {
			if pl.state != store.PendingStateBound {
				continue
			}
			// P1-8: Never consume another tmux server's pending launch using this socket's scan.
			if !serverWasScannedExact(pl.serverKey) {
				continue
			}
			wb := located.tmuxWraps[pl.exitTok]
			srv := pl.serverKey
			srvPID, _, _ := strings.Cut(srv, ":")
			if boundWrapperAliveByKey[tmuxPaneMatchKey(srv, pl.paneID)] || isWrapperChildAliveInScan(pl, wb, located.procs) {
				continue
			}
			hasTermFile := wb != nil && (wb.LaunchFail != nil || wb.Exit != nil)
			invalidatedChildGone := !hasTermFile && pl.invalidated && pl.childPID > 0
			if !hasTermFile && !invalidatedChildGone {
				continue
			}
			var dec wrapperDecision
			if hasTermFile {
				dec = evaluateWrapperExit(pl.shellPID, pl.shellStart, pl.bootID, pl.childPID, pl.childStart, wrapperBodyClass(pl.verifiedKind), pl.invalidated, wb.LaunchFail, wb.Exit)
			} else {
				dec = wrapperDecision{
					Ready:        true,
					ExitAbnormal: false,
					FailKind:     "exit_unknown",
					ExitReason:   "wrapper_invalidated",
					Confidence:   exitConfInferred,
					Source:       "wrapper:unknown",
				}
			}
			if !dec.Ready {
				continue
			}
			exitSig := ""
			if dec.ExitCode != nil {
				exitSig = wrapperSignalHintForExitCode(*dec.ExitCode)
			}
			// P1-新4: For forwarding launchers (e.g. npm Codex sh -> node -> codex)
			// where no exit code is adopted (dec.ExitCode == nil), allow matching the
			// tracker's descendant agent record on the same (server, pane, shellPID)
			// so only a single non-abnormal unknown exit record is persisted.
			allowDesc := pl.verifiedKind == string(wrapperBodyLauncher) && dec.ExitCode == nil
			plIdent := tmuxPendingIdentity{
				ServerKey:       srv,
				PaneID:          pl.paneID,
				PanePID:         pl.panePID,
				PaneStart:       pl.paneStart,
				ChildPID:        pl.childPID,
				ChildStart:      pl.childStart,
				AllowDescendant: allowDesc,
			}
			upgradedQueued := false
			for idx := range exitedPersistJobs {
				qr := &exitedPersistJobs[idx].rec
				if qr.OwnerID != pl.ownerID || qr.HostID != pl.hostID || qr.Backend != store.PersistTmux {
					continue
				}
				if exitedPersistJobs[idx].tok != "" && exitedPersistJobs[idx].tok != pl.exitTok {
					continue
				}
				if !tmuxPendingMatchesIdentity(plIdent, tmuxRecordIdentity{
					ServerKey:    qr.ServerKey,
					StablePaneID: qr.StablePaneID,
					PaneID:       qr.PaneID,
					PanePID:      qr.PanePID,
					PaneStart:    qr.PaneStart,
					ProcPID:      qr.ProcPID,
					ProcStart:    qr.ProcStart,
				}) {
					continue
				}
				wasAbnormal := qr.ExitAbnormal
				qr.ExitCode = cloneIntPtr(dec.ExitCode)
				qr.ExitSignal = exitSig
				qr.ExitReason = dec.ExitReason
				qr.ExitAbnormal = dec.ExitAbnormal
				qr.FailKind = dec.FailKind
				qr.Confidence = dec.Confidence
				qr.Source = dec.Source
				if dec.ExitAbnormal && !wasAbnormal {
					if qr.Round < 2 {
						qr.Round = 2
					} else {
						qr.Round++
					}
					qr.Seen = false
					qr.SeenAt = 0
				} else if !dec.ExitAbnormal {
					qr.Seen = true
				}
				exitedPersistJobs[idx].tok = pl.exitTok
				upgradedQueued = true
				break
			}
			if upgradedQueued {
				continue
			}
			instID := pl.instanceID
			if recentID, found := w.mgr.s.exitedAgents.findMatchingRecentForPaneWithIdentity(pl.ownerID, pl.hostID, store.PersistTmux, plIdent, pl.launchedAt-5000); found {
				instID = recentID
			}
			if instID == "" {
				instID = exitedAgentInstanceID(
					w.mgr.s, pl.ownerID, pl.hostID, store.PersistTmux,
					srv, pl.paneID, tmuxProcIdentityKey(pl.childPID, pl.childStart, pl.panePID, pl.paneStart),
				)
			}
			rec := store.ExitedAgent{
				OwnerID:        pl.ownerID,
				HostID:         pl.hostID,
				InstanceID:     instID,
				Backend:        store.PersistTmux,
				ServerKey:      tmuxSeenServerKey(w.key.hostConfig, sock, srvPID),
				MuxSession:     pl.muxSession,
				SessionID:      pl.sessionID,
				PaneID:         pl.paneID,
				StablePaneID:   fmt.Sprintf("tmux:%s:%s", srv, pl.paneID),
				ProcPID:        pl.childPID,
				ProcStart:      pl.childStart,
				PanePID:        pl.panePID,
				PaneStart:      pl.paneStart,
				WorkspaceID:    "@exited-" + pl.paneID,
				WorkspaceLabel: pl.muxSession,
				Agent:          pl.agent,
				Title:          pl.title,
				Cwd:            pl.cwd,
				ExitCode:       cloneIntPtr(dec.ExitCode),
				ExitSignal:     exitSig,
				ExitReason:     dec.ExitReason,
				ExitAbnormal:   dec.ExitAbnormal,
				FailKind:       dec.FailKind,
				Confidence:     dec.Confidence,
				Source:         dec.Source,
				Seq:            1,
				Round:          1,
				Seen:           !dec.ExitAbnormal,
				ExitedAt:       now.UnixMilli(),
			}
			exitedPersistJobs = append(exitedPersistJobs, exitedPersistJob{rec: rec, tok: pl.exitTok})
		}
	}

	// Legacy v2 pending exit-file handling (for rolling-upgrade tokens written before v9).
	if exitsOn && len(hostPending) > 0 && len(exitFiles) > 0 && w.mgr != nil && w.mgr.s != nil {
		isPendingPaneStillAlive := func(pl *tmuxPendingLaunch) bool {
			for _, p := range panes {
				if p.PaneDead || p.PaneID != pl.paneID {
					continue
				}
				srvKey := tmuxServerIdentityKey(p.ServerPID, p.ServerStart)
				srvMatch := pl.serverKey == "" || srvKey == "" || pl.serverKey == srvKey || pl.serverKey == p.ServerPID
				pidMatch := pl.panePID == 0 || p.PanePID == 0 || pl.panePID == p.PanePID
				if srvMatch && pidMatch {
					return true
				}
			}
			return false
		}
		for _, pl := range hostPending {
			ef, ok := exitFiles["tok:"+pl.exitTok]
			if !ok {
				continue
			}
			if isPendingPaneStillAlive(pl) {
				continue
			}
			if ef.PanePID > 0 && pl.panePID > 0 && ef.PanePID != pl.panePID {
				continue
			}
			// Pending launches that exited before ever being observed default to
			// exit_unknown (abnormal) when exit metadata is missing.
			abn, fk, conf := classifyAgentExitDetailed(ef.ExitCode, ef.Signal, "", true)
			srv := pl.serverKey
			if srv == "" {
				srv = tmuxServerIdentityKey(ef.ServerPID, ef.ServerStart)
			}
			// Deduplicate against a child-process exit (inferred OR explicit dead_pane)
			// queued in THIS scan BEFORE central persistence (Node parent/child fast exit
			// race, N10, Review #3, #4, #5) using the unified identity matcher!
			plIdent := tmuxPendingIdentity{
				ServerKey: srv,
				PaneID:    pl.paneID,
				PanePID:   pl.panePID,
				PaneStart: pl.paneStart,
			}
			upgradedQueued := false
			for idx := range exitedPersistJobs {
				qr := &exitedPersistJobs[idx].rec
				if qr.OwnerID != pl.ownerID || qr.HostID != pl.hostID || qr.Backend != store.PersistTmux {
					continue
				}
				// Never hijack a job that already consumed a different launch token.
				if exitedPersistJobs[idx].tok != "" && exitedPersistJobs[idx].tok != pl.exitTok {
					continue
				}
				// Allow deduplicating inferred exits AND tmux:dead_pane explicit exits from
				// the same launch (Review #4), while never colliding with another hook token.
				if qr.Confidence >= exitConfExplicit && qr.Source != "tmux:dead_pane" {
					continue
				}
				if !tmuxPendingMatchesIdentity(plIdent, tmuxRecordIdentity{
					ServerKey:    qr.ServerKey,
					StablePaneID: qr.StablePaneID,
					PaneID:       qr.PaneID,
					PanePID:      qr.PanePID,
					PaneStart:    qr.PaneStart,
					ProcPID:      qr.ProcPID,
					ProcStart:    qr.ProcStart,
				}) {
					continue
				}
				wasAbnormal := qr.ExitAbnormal
				if conf > qr.Confidence || (conf == qr.Confidence && qr.Source == "tmux:dead_pane") {
					qr.ExitCode = cloneIntPtr(ef.ExitCode)
					qr.ExitSignal = ef.Signal
					qr.ExitAbnormal = abn
					qr.FailKind = fk
					qr.Confidence = conf
					qr.Source = "tmux:hook"
					if qr.Seq > 0 {
						qr.Seq++
					}
				}
				if pl.paneStart > 0 && qr.PaneStart == 0 {
					qr.PaneStart = pl.paneStart
				}
				if !qr.ExitAbnormal {
					qr.Seen = true
					qr.SeenAt = now.UnixMilli()
					qr.ExpiresAt = now.UnixMilli() + exitedAgentSeenTTL.Milliseconds()
				} else if !wasAbnormal {
					// Review #3: Normal exit upgraded to abnormal exit MUST advance
					// round monotonically so watcher summaries flip back to unseen (done)!
					if qr.Round <= 0 {
						qr.Round = 2
					} else {
						qr.Round++
					}
					qr.Seen = false
					qr.SeenAt = 0
					qr.ExpiresAt = now.UnixMilli() + exitedAgentUnseenAbnormalTTL.Milliseconds()
				}
				exitedPersistJobs[idx].tok = pl.exitTok
				upgradedQueued = true
				break
			}
			if upgradedQueued {
				continue
			}
			instID := pl.instanceID
			// Deduplicate against a watcher that already observed and recorded
			// this pane's fast child-process exit in an earlier scan (N10),
			// strictly matching serverKey and paneStart (R3-5 / #4).
			if recentID, found := w.mgr.s.exitedAgents.findMatchingRecentForPane(pl.ownerID, pl.hostID, store.PersistTmux, srv, pl.paneID, pl.panePID, pl.paneStart, pl.launchedAt-5000); found {
				instID = recentID
			}
			if instID == "" {
				instID = exitedAgentInstanceID(
					w.mgr.s, pl.ownerID, pl.hostID, store.PersistTmux,
					srv, pl.paneID, tmuxProcIdentityKey(0, 0, pl.panePID, pl.paneStart),
				)
			}
			rec := store.ExitedAgent{
				OwnerID:        pl.ownerID,
				HostID:         pl.hostID,
				InstanceID:     instID,
				Backend:        store.PersistTmux,
				ServerKey:      tmuxSeenServerKey(w.key.hostConfig, sock, ef.ServerPID),
				MuxSession:     pl.muxSession,
				SessionID:      pl.sessionID,
				PaneID:         pl.paneID,
				StablePaneID:   fmt.Sprintf("tmux:%s:%s", srv, pl.paneID),
				PanePID:        pl.panePID,
				PaneStart:      pl.paneStart,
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
			exitedPersistJobs = append(exitedPersistJobs, exitedPersistJob{rec: rec, tok: pl.exitTok})
		}
	}

	// Persist exit records and ONLY consume pending launches + remote token files
	// when recordExit explicitly reports persisted == true (N9, #10, P1-9, P1-10).
	var confirmedDeleteSpecs []wrapperTokenSpec
	var upgradedRecs []store.ExitedAgent
	if len(exitedPersistJobs) > 0 && w.mgr != nil && w.mgr.s != nil {
		for _, job := range exitedPersistJobs {
			if mergedRec, changed, persisted := w.mgr.s.exitedAgents.recordExit(context.Background(), job.rec); persisted {
				if job.tok != "" {
					if w.mgr.endPendingLaunchScoped(context.Background(), job.rec.OwnerID, job.rec.HostID, job.tok) {
						confirmedDeleteSpecs = append(confirmedDeleteSpecs, wrapperTokenSpec{Token: job.tok, CacheDir: tokCacheDir[job.tok]})
					}
				}
				if changed {
					upgradedRecs = append(upgradedRecs, mergedRec)
				}
			}
		}
	}
	if len(confirmedDeleteSpecs) > 0 && w.mgr != nil {
		w.mgr.queueDeleteTokenSpecs(w.key, confirmedDeleteSpecs)
	}
	// Filter any published summaries against the central manager's retained set
	// so summaries never publish more than the per-(owner, host) cap (#21).
	if exitsOn && len(items) > 0 && w.mgr != nil && w.mgr.s != nil && w.key.ownerID > 0 && w.key.hostID > 0 {
		if kept := w.mgr.s.exitedAgents.keptIDsForHost(w.key.ownerID, w.key.hostID); kept != nil {
			w.mu.Lock()
			for idx := range items {
				ws := items[idx].ws
				if ws == nil || ws.tracker == nil {
					continue
				}
				pruned := false
				for id := range ws.tracker.exited {
					if !kept[id] {
						delete(ws.tracker.exited, id)
						pruned = true
					}
				}
				if pruned {
					if pb, changed := ws.tracker.rebuildSummaryLocked(); changed && len(pb) > 0 {
						ws.metaSeq++
						items[idx].seq = ws.metaSeq
						items[idx].bytes = pb
						items[idx].publish = true
						items[idx].changed = true
						items[idx].notifyChanged = true
					}
				}
			}
			w.mu.Unlock()
		}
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
				prevID := sess.CurrentTmuxSessionID()
				prevPID, prevSock := sess.CurrentTmuxServerIdentity()
				sess.SetTmuxIdentity(it.boundID, it.boundServerPID, it.boundSocketPath)
				curID := sess.CurrentTmuxSessionID()
				curPID, curSock := sess.CurrentTmuxServerIdentity()
				if w.mgr != nil && w.mgr.s != nil && w.mgr.s.store != nil && (curID != prevID || curPID != prevPID || curSock != prevSock) {
					rctx, rcancel := context.WithTimeout(context.Background(), 3*time.Second)
					_ = w.mgr.s.store.UpdateTabRemoteIdentity(rctx, sess.OwnerID, sess.ID, curID, formatTmuxRemoteServer(curSock, curPID))
					rcancel()
				}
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
			if it.notifyChanged || nameUpdated {
				pubEvents = events
			}
			it.ws.publishMeta(it.seq, it.bytes, pubEvents)
		} else if nameUpdated && events != nil {
			events.NotifyAgentsChanged(sess.OwnerID, sess.HostID)
		}
		if w.mgr != nil && w.mgr.s != nil {
			var pCmd *cmdProber
			if raw, ok := w.mgr.s.tmuxCmds.Load(sess.ID); ok {
				pCmd = raw.(*cmdProber)
			}
			liveTmuxPanes := map[string]bool{}
			for _, wsItem := range it.workspaces {
				for _, ag := range wsItem.Agents {
					if ag.Exited {
						continue
					}
					if ag.PaneID != "" {
						liveTmuxPanes[ag.PaneID] = true
					}
					if !convoUUID.MatchString(ag.Session) {
						continue
					}
					if pCmd == nil && isAgyAgent(ag.Agent) {
						pCmd = w.mgr.s.tmuxCmdsOf(sess)
					}
					if pCmd != nil {
						pCmd.consider(ag.PaneID, ag.Agent, ag.Status, strings.ToLower(ag.Session))
					}
				}
			}
			if pCmd != nil {
				if it.serverLost {
					pCmd.prunePanes(nil)
				} else {
					pCmd.prunePanes(liveTmuxPanes)
				}
			}
			srv, sock := sess.CurrentTmuxServerIdentity()
			for _, p := range panes {
				if sid := sess.CurrentTmuxSessionID(); sid != "" && p.PaneID != "" && p.SessionID == sid && (srv == "" || p.ServerPID == srv) && (sock == "" || p.SocketPath == sock) {
					w.mgr.s.convoScans.clearInvalidPane(sess, convoGen, p.PaneID)
				}
			}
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
			// Independent of push notification settings and whether a chat tab
			// is open: probe structured Antigravity CLI turn-end errors using
			// tmux's already-verified proc.log and sid, and update the tmux
			// pane failed badge strictly checked against (occID, sid, round, seq).
			seenAgyErrProbe := map[string]struct{}{}
			for _, pr := range it.agyErrProbes {
				if sess.Client() == nil && agyTurnOutcomeLogHook == nil {
					continue
				}
				pk := fmt.Sprintf("%s\x00%s\x00%d", pr.serverPID, pr.paneID, pr.round)
				if _, dup := seenAgyErrProbe[pk]; dup {
					continue
				}
				seenAgyErrProbe[pk] = struct{}{}
				wsRef := it.ws
				paneID := pr.paneID
				paneCopy := pr.pane
				roundN := pr.round
				hintLog := pr.logPath
				hintSID := pr.sid
				w.mu.Lock()
				var occID, sid string
				var errSeq uint64
				if wsRef != nil && wsRef.tracker != nil {
					if ps := wsRef.tracker.panes[paneID]; ps != nil && ps.round == roundN {
						ps.agyFailedSeq++
						errSeq = ps.agyFailedSeq
						occID = ps.occupantID
						sid = ps.sid
						if hintLog == "" {
							hintLog = ps.agyLogPath
						}
						if hintSID == "" {
							hintSID = ps.sid
						}
					}
				}
				w.mu.Unlock()
				if errSeq > 0 {
					go func() {
						outcome := w.mgr.s.agyTurnOutcomeForPaneWithLog(sess, paneCopy, hintLog, hintSID)
						if outcome.failKind == "" {
							return
						}
						var (
							pubBytes []byte
							pubSeq   uint64
							changed  bool
						)
						w.mu.Lock()
						if wsRef != nil && wsRef.tracker != nil {
							pubBytes, changed = wsRef.tracker.applyAgyTurnErrorLocked(paneID, occID, sid, roundN, errSeq, outcome.failKind)
							if changed {
								pubSeq = wsRef.tracker.scanSeq
							}
						}
						w.mu.Unlock()
						if changed && len(pubBytes) > 0 {
							wsRef.publishMeta(pubSeq, pubBytes, events)
						}
					}()
				}
			}
			if it.serverLost && sess.Client() != nil && sessRunning(sess) {
				go w.mgr.s.rebindTmuxAfterServerChange(sess)
			}
		}
	}
	// #11: Propagate any central recordExit upgrades (e.g. inferred exit_unknown ->
	// explicit exit_code from a late token file) back into watcher summaries.
	if len(upgradedRecs) > 0 && w.mgr != nil {
		for _, u := range upgradedRecs {
			w.mgr.syncExitedRecord(u.OwnerID, u.HostID, u)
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

const (
	tmuxAgyEvidenceTimeout  = 4 * time.Second
	tmuxAgyEvidenceMaxBytes = 512 << 10
	tmuxAgyEvidenceMaxPanes = 16
	tmuxAgyLogTailBytes     = 32768
)

type tmuxAgyEvidenceTarget struct {
	paneIdx int
	paneID  string
	sock    string
	logPath string
}

func buildTmuxAgyEvidenceTargets(defaultSock string, panes []tmuxPaneRecord, matched map[string]*convoProc) []tmuxAgyEvidenceTarget {
	if len(panes) == 0 || len(matched) == 0 {
		return nil
	}
	var targets []tmuxAgyEvidenceTarget
	for i := range panes {
		p := &panes[i]
		if p.PaneDead || !tmuxPane.MatchString(p.PaneID) {
			continue
		}
		k := tmuxPaneMatchKey(p.ServerPID, p.PaneID)
		proc := matched[k]
		if proc == nil || !isAgyAgent(proc.agent) {
			continue
		}
		sock := p.SocketPath
		if !isValidReportedTmuxSocketPath(sock) {
			sock = defaultSock
		}
		logPath := ""
		if cl, ok := cleanRemotePath(proc.log); ok && convoLogOf("agy", cl, proc.sid) {
			logPath = cl
		}
		targets = append(targets, tmuxAgyEvidenceTarget{
			paneIdx: i,
			paneID:  p.PaneID,
			sock:    sock,
			logPath: logPath,
		})
		if len(targets) >= tmuxAgyEvidenceMaxPanes {
			break
		}
	}
	return targets
}

// buildTmuxAgyEvidenceCmd builds a NUL-free, format-string-safe POSIX sh
// command using pure decimal pane indices (0, 1, 2, ...) as section markers so
// pane IDs containing '%' (e.g. "%5") or internal NUL-delimited keys are NEVER
// interpolated into printf format strings or shell arguments.
func buildTmuxAgyEvidenceCmd(targets []tmuxAgyEvidenceTarget) string {
	if len(targets) == 0 {
		return ""
	}
	var b strings.Builder
	for _, tg := range targets {
		tmuxBin := "tmux"
		if tg.sock != "" && isValidReportedTmuxSocketPath(tg.sock) {
			tmuxBin = "tmux -S " + sshx.QuoteShell(tg.sock)
		}
		fmt.Fprintf(&b, "printf '@@corral-agy-scr %%d\\n' %d; %s capture-pane -p -S -60 -t %s 2>/dev/null; printf '\\n@@corral-agy-end\\n'; ",
			tg.paneIdx, tmuxBin, sshx.QuoteShell(tg.paneID))
		if tg.logPath != "" {
			fmt.Fprintf(&b, "printf '@@corral-agy-log %%d\\n' %d; tail -c %d -- %s 2>/dev/null; printf '\\n@@corral-agy-end\\n'; ",
				tg.paneIdx, tmuxAgyLogTailBytes, sshx.QuoteShell(tg.logPath))
		}
	}
	return b.String()
}

// populateTmuxAgyEvidence pre-collects live screen and transcript tail evidence
// for matched Antigravity CLI panes in a single batched read-only SSH command.
func populateTmuxAgyEvidence(ctx context.Context, client *ssh.Client, defaultSock string, panes []tmuxPaneRecord, matched map[string]*convoProc) {
	if client == nil || len(panes) == 0 || len(matched) == 0 {
		return
	}
	targets := buildTmuxAgyEvidenceTargets(defaultSock, panes, matched)
	cmd := buildTmuxAgyEvidenceCmd(targets)
	if cmd == "" {
		return
	}
	rctx, cancel := context.WithTimeout(ctx, tmuxAgyEvidenceTimeout)
	defer cancel()
	res, err := sshx.Exec(rctx, client, cmd, tmuxAgyEvidenceMaxBytes, sshx.ExecOptions{Interactive: false, AwaitSlot: 0})
	if err != nil || len(res.Out) == 0 {
		return
	}
	applyTmuxAgyEvidenceOutput(panes, res.Out)
}

func applyTmuxAgyEvidenceOutput(panes []tmuxPaneRecord, out []byte) {
	if len(panes) == 0 || len(out) == 0 {
		return
	}
	lines := strings.Split(strings.ReplaceAll(string(out), "\r\n", "\n"), "\n")
	var (
		mode   string
		curIdx = -1
		buf    []string
	)
	flush := func() {
		if mode == "" || curIdx < 0 || curIdx >= len(panes) {
			buf = buf[:0]
			return
		}
		payload := strings.Join(buf, "\n")
		switch mode {
		case "scr":
			wk, isIdle, isActive := classifyTmuxAgyScreen(payload)
			panes[curIdx].AgyScreenWaitKind = wk
			panes[curIdx].AgyScreenIdle = isIdle
			panes[curIdx].AgyScreenActive = isActive
		case "log":
			ts, tm := parseTmuxAgyTranscriptTail([]byte(payload))
			panes[curIdx].AgyTurnState = ts
			panes[curIdx].AgyTurnMark = tm
		}
		buf = buf[:0]
	}
	parseIdx := func(raw string) int {
		n, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil || n < 0 || n >= len(panes) {
			return -1
		}
		return n
	}
	for _, l := range lines {
		switch {
		case strings.HasPrefix(l, "@@corral-agy-scr "):
			flush()
			mode = "scr"
			curIdx = parseIdx(strings.TrimPrefix(l, "@@corral-agy-scr "))
		case strings.HasPrefix(l, "@@corral-agy-log "):
			flush()
			mode = "log"
			curIdx = parseIdx(strings.TrimPrefix(l, "@@corral-agy-log "))
		case l == "@@corral-agy-end":
			flush()
			mode = ""
			curIdx = -1
		default:
			if mode != "" && curIdx >= 0 {
				buf = append(buf, l)
			}
		}
	}
	flush()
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

	backoff := w.nextInterval()
	w.mu.Lock()
	if w.failCount > 0 {
		w.backoffUntil = now.Add(backoff)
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
	s.convoScans.clearInvalidPane(sess, 0, "")
}

func (s *Server) nudgeTmuxWatch(sess *term.Session) {
	if s == nil || sess == nil || sess.CurrentPersistence() != store.PersistTmux {
		return
	}
	s.tmuxWatch.nudge(sess.ID)
}

func (s *Server) nudgeTmuxWatchForHost(ownerID, hostID int64) {
	if s == nil || ownerID <= 0 || hostID <= 0 {
		return
	}
	s.tmuxWatch.nudgeHost(ownerID, hostID)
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
		w.exitStateGen++
		for _, ws := range w.sessions {
			if ws.tracker == nil || !ws.tracker.exitedAgentsEnabled {
				continue
			}
			if ex := ws.tracker.exited[rec.InstanceID]; ex != nil {
				metaUpgraded := rec.Confidence > ex.confidence ||
					(rec.Confidence == ex.confidence && rec.Seq > ex.seq && (rec.ExitCode != nil || rec.ExitSignal != ""))
				reasonUpgraded := rec.Confidence == ex.confidence && rec.ExitReason != "" && ex.exitReason == ""
				// Enforce monotonic round ordering (#6): never regress a watcher
				// to an older round or revert seen within the same round.
				if !metaUpgraded && !reasonUpgraded {
					if rec.Round > 0 && rec.Round < ex.round {
						continue
					}
					if rec.Round > 0 && rec.Round == ex.round && !rec.Seen && ex.seen {
						continue
					}
				}
				wasAbnormal := ex.exitAbnormal
				if metaUpgraded {
					ex.exitCode = cloneIntPtr(rec.ExitCode)
					ex.exitSignal = rec.ExitSignal
					ex.exitReason = rec.ExitReason
					ex.exitAbnormal = rec.ExitAbnormal
					ex.failed = rec.FailKind
					ex.confidence = rec.Confidence
					ex.source = rec.Source
					if rec.Seq > ex.seq {
						ex.seq = rec.Seq
					}
				} else if reasonUpgraded {
					// N3: Sync specific diagnostic unknown reason (e.g. npm_launcher,
					// fast_exit, survivors) into watcher summary even on same confidence/seq.
					ex.exitReason = rec.ExitReason
					if rec.Source != "" && (ex.source == "" || ex.source == "tmux:inferred") {
						ex.source = rec.Source
					}
				}
				upgradedToAbnormal := metaUpgraded && rec.ExitAbnormal && !wasAbnormal
				canUpdateSeen := upgradedToAbnormal || rec.Round == 0 || rec.Round > ex.round ||
					(rec.Round == ex.round && (rec.Seen || !ex.seen))
				if canUpdateSeen {
					ex.seen = rec.Seen
					ex.seenAt = rec.SeenAt
					if rec.Round > ex.round {
						ex.round = rec.Round
					} else if upgradedToAbnormal {
						ex.round++
					}
					if rec.Seen {
						ex.seenRound = ex.round
					} else {
						ex.seenRound = 0
					}
					ex.status = exitedRecordStatus(rec)
					if rec.ExpiresAt > 0 {
						ex.expiresAt = rec.ExpiresAt
					}
				} else if metaUpgraded && !rec.ExitAbnormal {
					ex.seen = true
					ex.seenAt = rec.SeenAt
					ex.seenRound = ex.round
					ex.status = herdr.StatusIdle
					if rec.ExpiresAt > 0 {
						ex.expiresAt = rec.ExpiresAt
					}
				}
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
	nowMs := exitedNow().UnixMilli()
	var jobs []pubJob
	for _, w := range watchers {
		w.mu.Lock()
		w.exitStateGen++
		for _, ws := range w.sessions {
			if ws.tracker == nil || !ws.tracker.exitedAgentsEnabled {
				continue
			}
			removed := false
			for _, id := range evicted {
				ws.tracker.markEvictedLocked(id, nowMs)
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
	var serverPID, serverStart, socketPath, sessionName, sessionID, hostCfg string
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
						cp.instanceID = ws.tracker.computeInstanceID(cp.serverPID, cp.serverStart, pid, cp.pid, cp.start, cp.panePID)
					}
					snaps = append(snaps, paneSnap{paneID: pid, st: cp})
					seenPane[pid] = true
				}
			}
			serverPID = ws.tracker.serverPID
			serverStart = ws.tracker.serverStart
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
	closeSrvKey := tmuxServerIdentityKey(serverPID, serverStart)

	// Ensure persisted pending launches are loaded before checking them (N14, P1-9).
	loadOK := s.tmuxWatch.loadPendingLaunchesFromStore(context.Background(), sess.OwnerID, sess.HostID)

	// Also include ONLY BOUND pending launches matching this exact tmux server
	// identity and session (#9, P1-6, P1-8, P1-新3).
	pendingByTok := map[string]*tmuxPendingLaunch{}
	var keepTokens []string
	func() {
		s.tmuxWatch.mu.Lock()
		defer s.tmuxWatch.mu.Unlock()
		for tok, tb := range s.tmuxWatch.endedDirtyToks {
			if tb.ownerID == sess.OwnerID && tb.hostID == sess.HostID {
				keepTokens = append(keepTokens, tok)
			}
		}
		for _, pl := range s.tmuxWatch.pendingLaunches {
			if pl.ownerID != sess.OwnerID || pl.hostID != sess.HostID {
				continue
			}
			if pl.state != store.PendingStateEnded {
				keepTokens = append(keepTokens, pl.exitTok)
			}
			if pl.state != store.PendingStateBound || pl.paneID == "" {
				continue
			}
			// P1-新3 / P1-8: Strict multi-server isolation by full serverKey (pid:start).
			if closeSrvKey != "" && pl.serverKey != "" && !tmuxServerIdentitiesMatch(pl.serverKey, closeSrvKey) {
				continue
			}
			if closeSrvKey == "" && pl.serverKey != "" {
				// Cannot prove this bound launch belongs to the closing server: skip.
				continue
			}
			if sessionID != "" {
				if pl.sessionID != sessionID {
					continue
				}
			} else {
				if sessionName == "" || pl.muxSession != sessionName {
					continue
				}
			}
			cp := *pl
			pendingByTok[pl.exitTok] = &cp
			if seenPane[pl.paneID] {
				// Attach token to matching snapshot if missing.
				for i := range snaps {
					if snaps[i].paneID == pl.paneID && snaps[i].st.exitTok == "" {
						snaps[i].st.exitTok = pl.exitTok
					}
				}
				continue
			}
			instID := pl.instanceID
			if instID == "" {
				srv := pl.serverKey
				if srv == "" {
					srv = serverPID
				}
				instID = exitedAgentInstanceID(
					s, sess.OwnerID, sess.HostID, store.PersistTmux,
					srv, pl.paneID, tmuxProcIdentityKey(pl.childPID, pl.childStart, pl.panePID, pl.paneStart),
				)
			}
			snaps = append(snaps, paneSnap{
				paneID: pl.paneID,
				st: tmuxPaneState{
					instanceID: instID,
					exitTok:    pl.exitTok,
					serverPID:  pl.serverKey,
					panePID:    pl.panePID,
					pid:        pl.childPID,
					start:      pl.childStart,
					agent:      pl.agent,
					lastTitle:  pl.title,
					lastCwd:    pl.cwd,
					lastWindow: pl.muxSession,
					round:      1,
				},
			})
			seenPane[pl.paneID] = true
		}
		// P1-6 / P1-新3: Only hydrate pendingByTok for tracker snaps whose token is
		// BOUND and belongs to the same tmux server (never bypassing bound/server filters).
		for _, ps := range snaps {
			if ps.st.exitTok != "" && pendingByTok[ps.st.exitTok] == nil {
				if pl := s.tmuxWatch.pendingLaunches[ps.st.exitTok]; pl != nil &&
					pl.ownerID == sess.OwnerID && pl.hostID == sess.HostID &&
					pl.state == store.PendingStateBound &&
					(closeSrvKey == "" || pl.serverKey == "" || tmuxServerIdentitiesMatch(pl.serverKey, closeSrvKey)) {
					cp := *pl
					pendingByTok[ps.st.exitTok] = &cp
				}
			}
		}
	}()

	if len(snaps) == 0 {
		return
	}

	var readSpecs []wrapperTokenSpec
	for _, ps := range snaps {
		if ps.st.exitTok != "" {
			cdir := ""
			if pl := pendingByTok[ps.st.exitTok]; pl != nil {
				cdir = pl.cacheDir
			}
			readSpecs = append(readSpecs, wrapperTokenSpec{Token: ps.st.exitTok, CacheDir: cdir})
		}
	}
	readSpecs = sanitizeWrapperTokenSpecs(readSpecs)
	keepTokens = sanitizeExitTokens(keepTokens)

	// Single SSH check: list ALL live panes on the server (`list-panes -a` so
	// neither client detach nor cross-session pane move is mistaken for exit, #12)
	// AND read ONLY this session's exit token files (#10, P1-6, P1-9).
	livePanes := map[string]tmuxLivePaneCheck{}
	exitFiles := map[string]tmuxExitFileRecord{}
	wrapBundles := map[string]*wrapperTokenBundle{}
	liveCheckOK := false
	probedSrvKey := ""
	checkCmd := tmuxCheckLiveAndReadExitTokenSpecsCommandWithCleanup(socketPath, sessionID, readSpecs, nil, keepTokens, loadOK)
	cctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	res, err := sshx.Exec(cctx, client, checkCmd, 64<<10, sshx.ExecOptions{Interactive: false, AwaitSlot: 0})
	cancel()
	if err != nil {
		// SSH probe failed: NEVER assume tracked panes exited (#12).
		return
	}
	if len(res.Out) > 0 {
		for _, field := range strings.Split(string(res.Out), "\x00") {
			if field == "tmuxlive_ok=1" {
				liveCheckOK = true
			} else if raw, ok := strings.CutPrefix(field, "tmuxlive_srv="); ok {
				if p, st, ok2 := strings.Cut(strings.TrimSpace(raw), ":"); ok2 && isDigits(p) {
					probedSrvKey = tmuxServerIdentityKey(p, st)
				}
			} else if raw, ok := strings.CutPrefix(field, "tmuxlive="); ok {
				livePanes = parseTmuxLiveCheck(raw)
			} else if raw, ok := strings.CutPrefix(field, "tmuxexits="); ok {
				for _, ef := range parseTmuxExitFiles(raw) {
					if ef.Token != "" {
						exitFiles["tok:"+ef.Token] = ef
					}
					exitFiles[tmuxPaneMatchKey(ef.ServerPID, ef.PaneID)] = ef
				}
			} else if raw, ok := strings.CutPrefix(field, "tmuxwrap="); ok {
				for tok, wb := range parseWrapperBundles(raw) {
					wrapBundles[tok] = wb
				}
			}
		}
	}
	hasTerminalWrap := false
	for _, wb := range wrapBundles {
		if wb != nil && (wb.LaunchFail != nil || wb.Exit != nil) {
			hasTerminalWrap = true
			break
		}
	}
	if !liveCheckOK && len(exitFiles) == 0 && !hasTerminalWrap {
		// Could not confirm pane disappearance (e.g. unresolved sessionID or failed
		// tmux probe) and no explicit terminal files exist: treat as unknown (#12, P1-新3).
		return
	}

	nowMs := exitedNow().UnixMilli()
	serverKey := tmuxSeenServerKey(hostCfg, socketPath, serverPID)
	recordedAny := false
	var persistedSpecs []wrapperTokenSpec
	for _, ps := range snaps {
		// If the pane is STILL ALIVE anywhere on this tmux server (detached or
		// moved to another session), it is NOT an exit (#12)!
		if lp, alive := livePanes[ps.paneID]; alive && !lp.Dead {
			continue
		}
		st := ps.st
		srv := st.serverPID
		if srv == "" {
			srv = serverPID
		}
		pl := pendingByTok[st.exitTok]
		wb := wrapBundles[st.exitTok]

		// P1-新3 / P1-8: If the live probe reported the actual server identity and
		// it does not match pl.serverKey, skip to avoid touching another server's launch.
		if pl != nil && probedSrvKey != "" && pl.serverKey != "" && !tmuxServerIdentitiesMatch(pl.serverKey, probedSrvKey) {
			continue
		}

		// P1-7 / P1-新3: If the bound child agent is still alive, ONLY mark
		// invalidated when liveCheckOK actually proved the pane vanished on the
		// target server; if liveCheckOK is false, do NOT invalidate or emit exit!
		if pl != nil && isWrapperChildAliveInScan(pl, wb, nil) {
			if !liveCheckOK {
				continue
			}
			var invReq *pendingPersistReq
			func() {
				s.tmuxWatch.mu.Lock()
				defer s.tmuxWatch.mu.Unlock()
				if livePL := s.tmuxWatch.pendingLaunches[pl.exitTok]; livePL != nil {
					if livePL.childPID == 0 && wb != nil && wb.ChildPID > 0 && wb.ChildProbe != nil && wb.ChildProbe.ChildPID == wb.ChildPID {
						livePL.childPID = wb.ChildPID
						livePL.childStart = wb.ChildProbe.ChildStart
					}
					livePL.invalidated = true
					livePL.invalidatedDirty = true
					livePL.invalidatedGen++
					invReq = &pendingPersistReq{
						rec:         livePL.toStoreRecord(),
						invalidated: true,
						invGen:      livePL.invalidatedGen,
					}
				}
			}()
			if invReq != nil && s.store != nil {
				uctx, ucancel := context.WithTimeout(context.Background(), 2*time.Second)
				uerr := s.store.UpsertExitedPendingLaunch(uctx, invReq.rec)
				ucancel()
				if uerr == nil {
					func() {
						s.tmuxWatch.mu.Lock()
						defer s.tmuxWatch.mu.Unlock()
						if livePL := s.tmuxWatch.pendingLaunches[pl.exitTok]; livePL != nil && livePL.invalidatedGen == invReq.invGen {
							livePL.invalidatedDirty = false
						}
					}()
				}
			}
			continue
		}

		// P1-6: Evaluate v9 wrapper bundle strictly via evaluateWrapperExit!
		if pl != nil && wb != nil && (wb.LaunchFail != nil || wb.Exit != nil) {
			dec := evaluateWrapperExit(pl.shellPID, pl.shellStart, pl.bootID, pl.childPID, pl.childStart, wrapperBodyClass(pl.verifiedKind), pl.invalidated, wb.LaunchFail, wb.Exit)
			if !dec.Ready {
				continue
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
			exitSig := ""
			if dec.ExitCode != nil {
				exitSig = wrapperSignalHintForExitCode(*dec.ExitCode)
			}
			rec := store.ExitedAgent{
				OwnerID:        sess.OwnerID,
				HostID:         sess.HostID,
				InstanceID:     st.instanceID,
				Backend:        store.PersistTmux,
				ServerKey:      serverKey,
				MuxSession:     sessionName,
				SessionID:      sessionID,
				PaneID:         ps.paneID,
				StablePaneID:   fmt.Sprintf("tmux:%s:%s", tmuxServerIdentityKey(srv, st.serverStart), ps.paneID),
				ProcPID:        pl.childPID,
				ProcStart:      pl.childStart,
				PanePID:        pl.panePID,
				PaneStart:      pl.paneStart,
				WorkspaceID:    winID,
				WorkspaceLabel: winName,
				WorkspaceNum:   st.lastWinIdx,
				PaneIndex:      &pIdx,
				Agent:          st.agent,
				Title:          st.lastTitle,
				Cwd:            st.lastCwd,
				AgentSession:   st.sid,
				TerminalID:     tmuxTerminalID(srv, ps.paneID, &convoProc{agent: st.agent, pid: pl.childPID, start: pl.childStart}),
				ExitCode:       cloneIntPtr(dec.ExitCode),
				ExitSignal:     exitSig,
				ExitReason:     dec.ExitReason,
				ExitAbnormal:   dec.ExitAbnormal,
				FailKind:       dec.FailKind,
				Confidence:     dec.Confidence,
				Source:         dec.Source,
				Seq:            1,
				Round:          round,
				Seen:           !dec.ExitAbnormal,
				ExitedAt:       nowMs,
			}
			if _, _, persisted := s.exitedAgents.recordExit(context.Background(), rec); persisted {
				recordedAny = true
				if s.tmuxWatch.endPendingLaunchScoped(context.Background(), sess.OwnerID, sess.HostID, pl.exitTok) {
					persistedSpecs = append(persistedSpecs, wrapperTokenSpec{Token: pl.exitTok, CacheDir: pl.cacheDir})
				}
			}
			continue
		}

		var ef tmuxExitFileRecord
		hasEF := false
		if st.exitTok != "" {
			if v, ok := exitFiles["tok:"+st.exitTok]; ok && (v.PanePID == 0 || st.panePID == 0 || v.PanePID == st.panePID) {
				ef, hasEF = v, true
			}
		} else if v, ok := exitFiles[tmuxPaneMatchKey(srv, ps.paneID)]; ok && v.Token == "" && (v.PanePID == 0 || st.panePID == 0 || v.PanePID == st.panePID) {
			ef, hasEF = v, true
		}
		if !liveCheckOK && !hasEF {
			// Probe failed and this pane has no explicit exit file: never infer exit (#12).
			continue
		}
		var exitCode *int
		var exitSig string
		var exitReason string
		var abnormal bool
		var failKind string
		var conf int
		source := "tmux:session_exit"
		// Unobserved pending launches (st.status == "") and working/blocked agents
		// are classified as exit_unknown when exit metadata is missing; idle/done
		// panes closed without exit metadata default to normal exit.
		wasActive := st.status == "" || st.status == herdr.StatusWorking || st.status == herdr.StatusBlocked
		if hasEF {
			exitCode = cloneIntPtr(ef.ExitCode)
			exitSig = ef.Signal
			abnormal, failKind, conf = classifyAgentExitDetailed(exitCode, exitSig, "", wasActive)
			source = "tmux:hook"
		} else if lp, ok := livePanes[ps.paneID]; ok && lp.Dead {
			// P1-6 (v9 §1/§2): Never adopt remain-on-exit pane_dead_status/signal as an
			// explicit agent exit code; record as non-abnormal inferred unknown exit.
			abnormal = false
			failKind = ""
			conf = exitConfInferred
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
			StablePaneID:   fmt.Sprintf("tmux:%s:%s", tmuxServerIdentityKey(srv, st.serverStart), ps.paneID),
			ProcPID:        st.pid,
			ProcStart:      st.start,
			PanePID:        st.panePID,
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
			ExitReason:     exitReason,
			ExitAbnormal:   abnormal,
			FailKind:       failKind,
			Confidence:     conf,
			Source:         source,
			Seq:            1,
			Round:          round,
			Seen:           !abnormal,
			ExitedAt:       nowMs,
		}
		if _, _, persisted := s.exitedAgents.recordExit(context.Background(), rec); persisted {
			recordedAny = true
			if hasEF {
				cdir := ""
				if pl != nil {
					cdir = pl.cacheDir
				}
				endedOK := true
				if st.exitTok != "" {
					endedOK = s.tmuxWatch.endPendingLaunchScoped(context.Background(), sess.OwnerID, sess.HostID, st.exitTok)
				}
				if endedOK && ef.Token != "" {
					persistedSpecs = append(persistedSpecs, wrapperTokenSpec{Token: ef.Token, CacheDir: cdir})
				}
			} else if st.exitTok != "" {
				// Inferred without exit file: keep pending launch alive for up to
				// 10 minutes so a delayed remote exit file can upgrade this record (#11).
				s.tmuxWatch.markPendingLaunchInferred(context.Background(), st.exitTok, st.instanceID, nowMs)
			}
		}
	}
	if len(persistedSpecs) > 0 {
		// Delete token files ONLY AFTER SQLite persistence succeeded (#10, P1-9).
		if delCmd := tmuxDeleteExitTokenSpecsCommand(persistedSpecs, keepTokens); delCmd != "" {
			dctx, dcancel := context.WithTimeout(context.Background(), 2*time.Second)
			_, derr := sshx.Exec(dctx, client, delCmd, 4<<10, sshx.ExecOptions{Interactive: false, AwaitSlot: 0})
			dcancel()
			if derr != nil && hostKey.ownerID > 0 {
				s.tmuxWatch.queueDeleteTokenSpecs(hostKey, persistedSpecs)
			}
		}
	}
	if recordedAny && s.events != nil {
		s.events.NotifyAgentsChanged(sess.OwnerID, sess.HostID)
	}
}

// isWrapperChildAliveInScan checks whether the bound agent child process of pl
// is still alive according to either this scan's /proc/<cpid> probe or the full
// /proc process list (P1-7). Also handles the case where the wrapper exited
// before the first Path-R scan by checking wb.ChildPID + wb.ChildProbe.
func isWrapperChildAliveInScan(pl *tmuxPendingLaunch, wb *wrapperTokenBundle, procs []convoProc) bool {
	if pl == nil {
		return false
	}
	if pl.childPID > 0 {
		if wb != nil && wb.ChildProbe != nil && wb.ChildProbe.ChildPID == pl.childPID {
			if pl.childStart <= 0 || wb.ChildProbe.ChildStart == pl.childStart {
				return true
			}
		}
		for _, p := range procs {
			if p.pid == pl.childPID && (pl.childStart <= 0 || p.start == pl.childStart) {
				return true
			}
		}
		return false
	}
	if wb != nil && wb.ChildPID > 0 && wb.ChildProbe != nil && wb.ChildProbe.ChildPID == wb.ChildPID {
		if wb.ChildProbe.ChildStart > 0 && (wb.ChildStart <= 0 || wb.ChildProbe.ChildStart == wb.ChildStart) && (pl.shellStart <= 0 || wb.ChildProbe.ChildStart >= pl.shellStart) {
			if pl.bootID == "" || wb.ChildProbe.HostBootID == "" || wb.ChildProbe.HostBootID == pl.bootID {
				return true
			}
		}
	}
	return false
}

// isWrapperShellAliveInScan checks whether the wrapper shell (or owning tmux
// server) of pl is still alive according to this scan's /proc/<cpid> probe
// (parent shell PID + starttime) or located.procs (direct match or live ancestor
// of the bound child), preventing transient list-panes failures from falsely
// invalidating healthy launches.
func isWrapperShellAliveInScan(pl *tmuxPendingLaunch, wb *wrapperTokenBundle, procs []convoProc) bool {
	if pl == nil {
		return false
	}
	shellPID, shellStart := pl.shellPID, pl.shellStart
	if shellPID <= 0 {
		shellPID, shellStart = pl.panePID, pl.paneStart
	}
	if shellPID > 0 {
		if wb != nil && wb.ChildProbe != nil && wb.ChildProbe.PPID == shellPID {
			if (shellStart <= 0 || wb.ChildProbe.ShellStart == shellStart) &&
				(pl.bootID == "" || wb.ChildProbe.HostBootID == "" || wb.ChildProbe.HostBootID == pl.bootID) {
				return true
			}
		}
		for _, p := range procs {
			if p.pid == shellPID && (shellStart <= 0 || p.start == shellStart) {
				return true
			}
			isChild := (pl.childPID > 0 && p.pid == pl.childPID && (pl.childStart <= 0 || p.start == pl.childStart)) ||
				(wb != nil && wb.ChildPID > 0 && p.pid == wb.ChildPID && (wb.ChildStart <= 0 || p.start == wb.ChildStart))
			if isChild {
				for _, anc := range p.anc {
					if anc.pid == shellPID {
						return true
					}
				}
			}
		}
	}
	if srvPIDStr, srvStartStr, _ := strings.Cut(pl.serverKey, ":"); srvPIDStr != "" {
		if srvPID, err := strconv.ParseInt(srvPIDStr, 10, 64); err == nil && srvPID > 0 {
			srvStart, _ := strconv.ParseInt(srvStartStr, 10, 64)
			for _, p := range procs {
				if p.pid == srvPID && (srvStart <= 0 || p.start == srvStart) {
					return true
				}
			}
		}
	}
	return false
}
