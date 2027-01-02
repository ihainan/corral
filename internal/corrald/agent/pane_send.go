//go:build linux

package agent

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/herdr/wire"
)

const (
	defaultPaneLockTimeout   = 10 * time.Second
	exitTmuxPaneMoved        = 22
	exitCheckFailed          = 24
	exitCheckFailedTyped     = 27
	exitApprovalTerminalOnly = 28

	// Timings preserved verbatim from convoGated (Claude Code, Codex, agy, and
	// OpenCode are sensitive to paste/key/screen pacing).
	gatedPastePause     = 300 * time.Millisecond
	gatedKeyPause       = 300 * time.Millisecond
	gatedPaletteStep    = 50 * time.Millisecond
	gatedPaletteIters   = 40
	gatedPaletteTimeout = 3 * time.Second
	gatedPaletteOdd     = 6 // unrecognized frames in a row (300 ms) before giving up: one may be a redraw in progress
	gatedScreenPause    = 700 * time.Millisecond
	gatedPollStep       = 100 * time.Millisecond
	gatedPastedIters    = 47
	gatedTakenWaitIter  = 30
	gatedTakenChkIter   = 10
)

var (
	claudeStatusRe     = regexp.MustCompile(`"status" *: *"([a-z]*)"`)
	claudeWaitingForRe = regexp.MustCompile(`"waitingFor" *: *"([a-z ]*)"`)
)

// PaneSender executes gated pane typing, key presses, and prompt/card answers
// directly on the host with identical semantics, pacing, exit codes (0-19),
// and stdout bytes to Corral's convoGated shell script.
type PaneSender struct {
	locator            *Locator
	val                *PathValidator
	tmux               *TmuxExecutor
	herdr              *HerdrExecutor
	uid                uint32
	systemRunDir       string
	stateRunDir        string
	lockDirsOverridden bool
	sleepFn            func(ctx context.Context, d time.Duration) error
	nowFn              func() time.Time
	lockTimeout        time.Duration

	bufSeq atomic.Uint64

	lockMu    sync.Mutex
	paneLocks map[string]*paneLockSlot
}

type paneLockSlot struct {
	ch chan struct{}
	n  int
}

// NewPaneSender constructs a PaneSender using loc, val, tmux, and herdr.
func NewPaneSender(loc *Locator, val *PathValidator, tmux *TmuxExecutor, herdr *HerdrExecutor) *PaneSender {
	uid := uint32(os.Geteuid())
	stateRunDir := ""
	if loc != nil {
		uid = loc.uid
		if loc.home != "" {
			stateRunDir = filepath.Join(loc.home, ".local", "state", "corral", "run")
		}
	}
	return &PaneSender{
		locator:      loc,
		val:          val,
		tmux:         tmux,
		herdr:        herdr,
		uid:          uid,
		systemRunDir: fmt.Sprintf("/run/user/%d", uid),
		stateRunDir:  stateRunDir,
		sleepFn:      contextSleep,
		nowFn:        time.Now,
		lockTimeout:  defaultPaneLockTimeout,
		paneLocks:    make(map[string]*paneLockSlot),
	}
}

// SetStateRunDir sets the corrald-managed fallback lock directory
// (~/.local/state/corral/run) derived from daemon Layout.
func (ps *PaneSender) SetStateRunDir(dir string) {
	ps.stateRunDir = dir
}

// SetLockTimeoutForTest overrides the per-pane lock timeout for fast unit tests.
func (ps *PaneSender) SetLockTimeoutForTest(d time.Duration) {
	ps.lockTimeout = d
}

// SetRuntimeDirForTest overrides the primary shared flock runtime directory
// (disabling fallback to stateRunDir) for isolated unit tests.
func (ps *PaneSender) SetRuntimeDirForTest(dir string) {
	ps.systemRunDir = dir
	ps.stateRunDir = ""
	ps.lockDirsOverridden = true
}

// SetLockDirsForTest overrides both candidate shared flock directories
// (systemRunDir and stateRunDir) for isolated priority and fallback tests.
func (ps *PaneSender) SetLockDirsForTest(systemRunDir, stateRunDir string) {
	ps.systemRunDir = systemRunDir
	ps.stateRunDir = stateRunDir
	ps.lockDirsOverridden = true
}

// SetLockUIDForTest overrides the expected UID checked on lock directories and
// files (for unit tests verifying wrong-owner rejection without root).
func (ps *PaneSender) SetLockUIDForTest(uid uint32) {
	ps.uid = uid
}

// SetSleepForTest overrides the internal sleep function for deterministic unit
// tests (including cross-package producer-to-gateway contract tests).
func (ps *PaneSender) SetSleepForTest(fn func(ctx context.Context, d time.Duration) error) {
	if fn != nil {
		ps.sleepFn = fn
	}
}

func contextSleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// ActionCapForGate returns the declared action capability constant for a gate:
// answer-card for prompt/card replies and pane-input for all other pane writes.
func ActionCapForGate(gate string) string {
	switch {
	case strings.HasPrefix(gate, "reply:"),
		strings.HasPrefix(gate, "replycd:"),
		strings.HasPrefix(gate, "sem:"),
		strings.HasPrefix(gate, "call:"),
		strings.HasPrefix(gate, "creply:"),
		strings.HasPrefix(gate, "preply:"),
		strings.HasPrefix(gate, "oreply:"),
		strings.HasPrefix(gate, "areplyv2:"),
		strings.HasPrefix(gate, "areply:"),
		strings.HasPrefix(gate, "dreply:"),
		strings.HasPrefix(gate, "card:"):
		return proto.ActionAnswerCard
	default:
		return proto.ActionPaneInput
	}
}

type parsedLenSpec struct {
	isKeys   bool
	wantLen  int
	parts    []int
	tabsend  bool
	altmsend bool
	noenter  bool
	haspic   bool
}

func parseLenSpec(raw string) (parsedLenSpec, bool) {
	var spec parsedLenSpec
	if raw == "keys" {
		spec.isKeys = true
		return spec, true
	}
	s := raw
	if strings.HasSuffix(s, "~") {
		spec.tabsend = true
		s = strings.TrimSuffix(s, "~")
		if s == "" || !allCharsIn(s, isDigitOrPlus) {
			return spec, false
		}
	}
	if strings.HasSuffix(s, "!") {
		spec.altmsend = true
		s = strings.TrimSuffix(s, "!")
		if !isAllDigits(s) {
			return spec, false
		}
	}
	if strings.ContainsRune(s, '+') {
		if !allCharsIn(s, isDigitOrPlus) || strings.HasPrefix(s, "+") || strings.HasSuffix(s, "+") || strings.Contains(s, "++") {
			return spec, false
		}
		segs := strings.Split(s, "+")
		parts := make([]int, 0, len(segs))
		total := 0
		for _, x := range segs {
			// Matches shell `case $x in 0*|????????*) exit 4;; esac`:
			// none empty, none starting with 0, none >= 8 digits (<= 9999999).
			if x == "" || x[0] == '0' || len(x) >= 8 {
				return spec, false
			}
			v, err := strconv.Atoi(x)
			if err != nil {
				return spec, false
			}
			parts = append(parts, v)
			total += v
		}
		spec.parts = parts
		spec.wantLen = total
		s = strconv.Itoa(total)
	}
	if strings.HasSuffix(s, "-") {
		spec.noenter = true
		s = strings.TrimSuffix(s, "-")
		if !isAllDigits(s) {
			return spec, false
		}
	}
	if strings.HasSuffix(s, "@") {
		spec.haspic = true
		s = strings.TrimSuffix(s, "@")
		if !isAllDigits(s) {
			return spec, false
		}
	}
	if !isAllDigits(s) {
		return spec, false
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return spec, false
	}
	spec.wantLen = v
	return spec, true
}

func isDigitOrPlus(b byte) bool {
	return (b >= '0' && b <= '9') || b == '+'
}

func allCharsIn(s string, fn func(byte) bool) bool {
	for i := 0; i < len(s); i++ {
		if !fn(s[i]) {
			return false
		}
	}
	return true
}

type parsedGate struct {
	gate             string
	cx               bool
	cxplan           bool
	oc               string
	ocreply          bool
	agyreply         bool
	agy              string
	agyQueue         string
	agyTrustAction   string
	agyBad           bool
	dv               string
	menuWant         string
	menuWantBad      bool
	callGate         bool
	callAgent        string
	callSID          string
	callID           string
	stepWant         string
	callBad          bool
	approvalDisabled bool
}

func parseGate(raw string) parsedGate {
	g := parsedGate{gate: raw}
	if g.gate == "cfree" || strings.HasPrefix(g.gate, "creply:") || strings.HasPrefix(g.gate, "cscreen:") {
		g.cx = true
		g.gate = g.gate[1:]
	}
	if strings.HasPrefix(g.gate, "preply:") {
		g.cx = true
		g.cxplan = true
		g.gate = g.gate[1:]
	}
	if strings.HasPrefix(g.gate, "ofree:") {
		g.oc = strings.TrimPrefix(g.gate, "ofree:")
		g.gate = "free"
	}
	if strings.HasPrefix(g.gate, "oreply:") {
		g.ocreply = true
		g.gate = g.gate[1:]
	}
	switch {
	case strings.HasPrefix(g.gate, "afree:"):
		g.agy = strings.TrimPrefix(g.gate, "afree:")
		g.gate = "free"
	case strings.HasPrefix(g.gate, "abox:"):
		g.agy = strings.TrimPrefix(g.gate, "abox:")
		g.gate = "abox"
	case g.gate == "amode":
		// Legacy bare amode ("present" digest-skip) is retired.
		g.agyBad = true
		return g
	case strings.HasPrefix(g.gate, "amode:"):
		dig := strings.TrimPrefix(g.gate, "amode:")
		if !isLowerHex64(dig) {
			g.agyBad = true
			return g
		}
		g.agy = dig
		g.gate = "amode"
	case strings.HasPrefix(g.gate, "asurvey:"):
		dig := strings.TrimPrefix(g.gate, "asurvey:")
		if !isLowerHex16(dig) {
			g.agyBad = true
			return g
		}
		g.agy = dig
		g.gate = "asurvey"
	case strings.HasPrefix(g.gate, "atrust:"):
		rest := strings.TrimPrefix(g.gate, "atrust:")
		idx := strings.IndexByte(rest, ':')
		if idx <= 0 || idx+1 >= len(rest) {
			g.agyBad = true
			return g
		}
		dig := rest[:idx]
		act := rest[idx+1:]
		if !isLowerHex16(dig) || (act != "trust" && act != "exit") {
			g.agyBad = true
			return g
		}
		g.agy = dig
		g.agyTrustAction = act
		g.gate = "atrust"
	case g.gate == "astop":
		g.agy = "stop"
		g.gate = "astop"
	case g.gate == "aescp":
		g.agy = "escp"
		g.gate = "aescp"
	case strings.HasPrefix(g.gate, "aescp:"):
		dig := strings.TrimPrefix(g.gate, "aescp:")
		if !isLowerHex16(dig) && !isLowerHex64(dig) {
			g.agyBad = true
			return g
		}
		g.agy = dig
		g.gate = "aescp"
	case strings.HasPrefix(g.gate, "asendnow:"):
		rest := strings.TrimPrefix(g.gate, "asendnow:")
		if idx := strings.IndexByte(rest, ':'); idx > 0 && idx+1 < len(rest) {
			g.agy = rest[:idx]
			g.agyQueue = rest[idx+1:]
		} else {
			g.agy = rest
		}
		g.gate = "asendnow"
	case strings.HasPrefix(g.gate, "dfree:"):
		g.dv = strings.TrimPrefix(g.gate, "dfree:")
		g.gate = "free"
	case strings.HasPrefix(g.gate, "areplyv2:"):
		g.agyreply = true
		g.gate = "reply:" + strings.TrimPrefix(g.gate, "areplyv2:")
	case strings.HasPrefix(g.gate, "areply:"),
		strings.HasPrefix(g.gate, "dreply:"),
		strings.HasPrefix(g.gate, "sem:"):
		// Legacy sem:, areply:, and dreply: approval gates are disabled; fail
		// closed to terminal-only mode with 0 keys sent.
		g.approvalDisabled = true
		return g
	}
	if strings.HasPrefix(g.gate, "reply:") {
		rest := strings.TrimPrefix(g.gate, "reply:")
		if idx := strings.IndexByte(rest, ':'); idx >= 0 {
			b, err := hex.DecodeString(rest[idx+1:])
			if err != nil || len(b) == 0 {
				g.menuWantBad = true
			} else {
				g.menuWant = string(b)
			}
			g.gate = "reply:" + rest[:idx]
		}
	} else if strings.HasPrefix(g.gate, "replycd:") {
		parts := strings.Split(strings.TrimPrefix(g.gate, "replycd:"), ":")
		if len(parts) == 4 {
			b, err := hex.DecodeString(parts[3])
			if err != nil || len(b) == 0 {
				g.menuWantBad = true
			} else {
				g.menuWant = string(b)
			}
			g.gate = "replycd:" + strings.Join(parts[:3], ":")
		}
	}
	if strings.HasPrefix(g.gate, "call:") {
		parseCallGate(g.gate, &g)
	}
	return g
}

func isLowerHex16(s string) bool {
	if len(s) != 16 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func isLowerHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func parseCDGate(rest string) (hash string, minS, maxS int, ok bool) {
	parts := strings.Split(rest, ":")
	if len(parts) != 3 {
		return "", 0, 0, false
	}
	hash = parts[0]
	if !isLowerHex64(hash) || !isAllDigits(parts[1]) || !isAllDigits(parts[2]) {
		return "", 0, 0, false
	}
	mn, err1 := strconv.Atoi(parts[1])
	mx, err2 := strconv.Atoi(parts[2])
	if err1 != nil || err2 != nil || mn < 0 || mx < mn {
		return "", 0, 0, false
	}
	return hash, mn, mx, true
}

func matchesLookCD(raw []byte, gate string) (matched, badGate bool) {
	hash, mn, mx, ok := parseCDGate(strings.TrimPrefix(gate, "lookcd:"))
	if !ok {
		return false, true
	}
	masked, secs, _, mok := convo.MaskSteadyCountdownMenu(lookNormalized(raw))
	if !mok || secs < mn || secs > mx {
		return false, false
	}
	return sha256Hex(masked) == hash, false
}

func matchesReplyCD(raw []byte, gate string) (matched, badGate bool) {
	hash, mn, mx, ok := parseCDGate(strings.TrimPrefix(gate, "replycd:"))
	if !ok {
		return false, true
	}
	masked, secs, _, mok := convo.MaskSteadyCountdownMenu(steadyScreen(raw))
	if !mok || secs < mn || secs > mx {
		return false, false
	}
	return sha256Hex(masked) == hash, false
}

// gatedRun holds per-invocation mutable state mirroring convoGated's shell
// variables so helper methods (front, waiting, owner, owned, gateEnter,
// boxBefore, pasted, taken, readFinalScreen) mirror the script cleanly.
type gatedRun struct {
	ps        *PaneSender
	tmux      *TmuxExecutor
	ctx       context.Context
	p         proto.PaneSendParams
	pg        parsedGate
	ls        parsedLenSpec
	rd        int
	actionCap string
	pidStr    string
	startStr  string
	cmd1      byte
	partBytes [][]byte

	clcfg string
	kind  string

	// Last owner() result.
	osStr string
	orOK  bool
	oVal  string

	// Last waiting() result.
	st          string
	wf          string
	agyCapOK    bool
	agyChev     byte
	agyLines    int
	agyCols     int
	agyRaw      string
	agyBox      string
	agyBoxSlice []string

	// Claude Code box tracking (boxbefore / pasted / taken).
	cc bool
	b0 string
	b1 string

	typing            bool
	wroteToTerminal   bool
	paneMoved         bool
	checkFailed       bool
	checkFailedLookup string
	paletteEscaped    bool
	paletteHadStatus  bool

	// Call-ID gate and refusal evidence state.
	initialReplyScreen string
	curSem             *convo.PromptSemantic
	callReady          convo.DialogReadiness
	callLogCursor      *proto.PaneSendLogCursor
	refusalStage       string
	refusalReason      string
	lastPromptRegion   string
	lastPromptSummary  string
	lastScreenText     string
	lastLogExpected    *proto.PaneSendLogExpected
}

type frontOutcome int

const (
	frontSame frontOutcome = iota
	frontChanged
	frontUnknown
)

type frontCheck struct {
	outcome   frontOutcome
	paneMoved bool
	lookup    string
}

func (r *gatedRun) recordFrontCheck(fc frontCheck) {
	switch fc.outcome {
	case frontSame:
		r.checkFailed = false
		r.checkFailedLookup = ""
	case frontChanged:
		r.checkFailed = false
		r.checkFailedLookup = ""
		if fc.paneMoved {
			r.paneMoved = true
		}
	case frontUnknown:
		r.checkFailed = true
		r.checkFailedLookup = fc.lookup
	}
}

// verifyTmuxOwnershipOnce checks once whether r.p.Pane currently exists on the
// bound tmux server (matching r.p.ServerPID when supplied) and belongs to
// immutable session r.p.SessionID. It distinguishes three outcomes:
//   - frontSame: ownership verified, returning liveServerPID.
//   - frontChanged (paneMoved=true): invalid bound identity, tmux answered with
//     another server/session/pane, or tmux explicitly reported the pane/server
//     no longer exists.
//   - frontUnknown (lookup="tmux_identity"): tmux could not answer (timeout,
//     transient error, or malformed output).
func (r *gatedRun) verifyTmuxOwnershipOnce() (string, frontCheck) {
	if r.p.Mode != "tmux" {
		return "", frontCheck{outcome: frontSame}
	}
	wantSID := r.p.SessionID
	if wantSID == "" && tmuxSessionIDRe.MatchString(r.p.Session) {
		wantSID = r.p.Session
	}
	if !tmuxSessionIDRe.MatchString(wantSID) {
		return "", frontCheck{outcome: frontChanged, paneMoved: true}
	}
	if r.p.ServerPID != "" && !tmuxDigitsRe.MatchString(r.p.ServerPID) {
		return "", frontCheck{outcome: frontChanged, paneMoved: true}
	}
	if !tmuxPaneIDRe.MatchString(r.p.Pane) {
		return "", frontCheck{outcome: frontChanged, paneMoved: true}
	}
	gotPID, gotSID, gotPane, err := r.tmux.QueryPaneIdentity(r.ctx, r.p.Pane)
	if err != nil {
		if isTmuxPaneGoneErr(err) {
			return "", frontCheck{outcome: frontChanged, paneMoved: true}
		}
		return "", frontCheck{outcome: frontUnknown, lookup: "tmux_identity"}
	}
	if gotSID != wantSID || gotPane != r.p.Pane || (r.p.ServerPID != "" && gotPID != r.p.ServerPID) {
		return "", frontCheck{outcome: frontChanged, paneMoved: true}
	}
	return gotPID, frontCheck{outcome: frontSame}
}

// verifyTmuxOwnership runs verifyTmuxOwnershipOnce once where it stands.
func (r *gatedRun) verifyTmuxOwnership() (string, frontCheck) {
	livePID, fc := r.verifyTmuxOwnershipOnce()
	r.recordFrontCheck(fc)
	return livePID, fc
}

// beginTerminalWrite is the single boundary crossed immediately before handing
// any byte or key to the terminal. Setting wroteToTerminal here decides between
// exit 24 (nothing written) and exit 27/23 (already wrote to the terminal).
func (r *gatedRun) beginTerminalWrite() {
	r.wroteToTerminal = true
	r.typing = true
}

func (r *gatedRun) tmuxSendKey(ctx context.Context, key string) error {
	r.beginTerminalWrite()
	return r.tmux.SendKey(ctx, r.actionCap, r.p.Pane, key)
}

func (r *gatedRun) tmuxSendKeysBatch(ctx context.Context, keys []string) error {
	r.beginTerminalWrite()
	return r.tmux.SendKeysBatch(ctx, r.actionCap, r.p.Pane, keys)
}

func agyKeysHasEnter(keys []string) bool {
	for _, k := range keys {
		if strings.EqualFold(k, "enter") {
			return true
		}
	}
	return false
}

func (r *gatedRun) tmuxPasteBuffer(ctx context.Context, bufName string) error {
	r.beginTerminalWrite()
	return r.tmux.PasteBuffer(ctx, r.actionCap, bufName, r.p.Pane)
}

func (r *gatedRun) herdrSendKeys(ctx context.Context, keys []string) error {
	r.beginTerminalWrite()
	return r.ps.herdr.SendKeys(ctx, r.actionCap, r.p.Socket, r.p.Pane, keys)
}

func (r *gatedRun) herdrSendText(ctx context.Context, text string) error {
	r.beginTerminalWrite()
	return r.ps.herdr.SendText(ctx, r.actionCap, r.p.Socket, r.p.Pane, text)
}

func tmuxServerPIDFromEnv(val string) string {
	// TMUX env format: "<socket_path>,<server_pid>,<session_idx>"
	parts := strings.Split(val, ",")
	if len(parts) < 2 {
		return ""
	}
	return strings.TrimSpace(parts[1])
}

// Send executes a single gated pane send/key/answer operation.
func (ps *PaneSender) Send(ctx context.Context, p proto.PaneSendParams) proto.PaneSendResult {
	pg := parseGate(p.Gate)
	if pg.approvalDisabled {
		return proto.PaneSendResult{Exit: exitApprovalTerminalOnly, Stage: "pre_submit", Reason: "approval_terminal_only", ParserVersion: convo.PromptSemanticVersion}
	}
	if pg.menuWantBad || pg.callBad || pg.agyBad {
		return proto.PaneSendResult{Exit: 4, Stage: "pre_submit", Reason: "bad_gate", ParserVersion: convo.PromptSemanticVersion}
	}
	rd := p.Read
	if rd < 0 {
		rd = 0
	} else if rd > 60 {
		rd = 60
	}
	ls, ok := parseLenSpec(p.LenSpec)
	if !ok {
		return proto.PaneSendResult{Exit: 4}
	}

	// Acquire per-pane host lock (shared flock in /run/user/<uid>, fallback
	// in-process; 10s timeout -> exit 7).
	release, locked := ps.acquirePaneLockWithSocket(ctx, p.Mode, p.Pane, p.TmuxSocket)
	if !locked {
		if ctx.Err() != nil {
			return proto.PaneSendResult{Exit: 4, Stage: "pre_submit", Reason: "canceled"}
		}
		return proto.PaneSendResult{Exit: 7, Stage: "pre_submit", Reason: "busy"}
	}
	defer release()

	tmuxExec := ps.tmux
	if p.Mode == "tmux" && p.TmuxSocket != "" {
		var err error
		tmuxExec, err = ps.tmux.WithSocket(p.TmuxSocket)
		if err != nil {
			return proto.PaneSendResult{Exit: 4}
		}
	}

	r := &gatedRun{
		ps:        ps,
		tmux:      tmuxExec,
		ctx:       ctx,
		p:         p,
		pg:        pg,
		ls:        ls,
		rd:        rd,
		actionCap: ActionCapForGate(p.Gate),
		pidStr:    strconv.FormatInt(p.PID, 10),
		startStr:  strconv.FormatInt(p.Start, 10),
	}

	if !ls.isKeys {
		if len(p.Text) != ls.wantLen {
			return proto.PaneSendResult{Exit: 4}
		}
		if len(p.Text) > 0 && p.Text[0] != '\n' {
			r.cmd1 = p.Text[0]
		}
		if len(ls.parts) > 0 {
			r.partBytes = make([][]byte, 0, len(ls.parts))
			at := 0
			for _, x := range ls.parts {
				if at+x > len(p.Text) {
					return proto.PaneSendResult{Exit: 4}
				}
				r.partBytes = append(r.partBytes, p.Text[at:at+x])
				at += x
			}
		}
	}

	// If herdr mode and socket hasn't been cached by an earlier agent.locate yet,
	// run one host locate scan so legitimately running herdr sockets are known
	// while still strictly rejecting any socket not observed in locate results.
	if p.Mode == "herdr" && p.Socket != "" && ps.val != nil && !ps.val.HasHerdrSocket(p.Socket) {
		_ = ps.locator.LocateWith(ctx, "", "", "", "", "")
	}

	if p.Mode == "tmux" {
		if _, fc := r.verifyTmuxOwnership(); fc.outcome != frontSame {
			return r.frontRefusalResult(fc, "pre_submit", 0, 0, nil)
		}
	}

	if fc := r.checkFront(); fc.outcome != frontSame {
		return r.frontRefusalResult(fc, "pre_submit", 0, 0, nil)
	}

	if pg.gate == "asurvey" {
		return r.runAgySurveyGate()
	}
	if pg.gate == "atrust" {
		return r.runAgyTrustGate()
	}

	if pg.gate != "" {
		if code := r.checkInitialGate(); code != 0 {
			if r.paneMoved {
				return r.refusalResult(exitTmuxPaneMoved, "pre_submit", 0, 0, "pane_moved", nil)
			}
			if r.checkFailed {
				return r.refusalResult(exitCheckFailed, "pre_submit", 0, 0, "check_failed", nil)
			}
			stage := r.refusalStage
			if stage == "" {
				stage = "pre_submit"
			}
			reason := r.refusalReason
			if reason == "" {
				reason = exitCodeToRefusalReason(code)
			}
			return r.refusalResult(code, stage, 0, 0, reason, nil)
		}
	}

	if p.Mode == "tmux" {
		return r.runTmux()
	}
	return r.runHerdr()
}

func (r *gatedRun) sleep(d time.Duration) bool {
	return r.ps.sleepFn(r.ctx, d) == nil
}

func (r *gatedRun) now() time.Time {
	if r.ps != nil && r.ps.nowFn != nil {
		return r.ps.nowFn()
	}
	return time.Now()
}

// paletteBoxMatches checks that the input box in r.osStr still holds the
// command we pasted (used only after Escape dismissed a slash-command palette):
// squeezed box text equals squeezed target text, or starts with it followed
// immediately by '[' or '<' (Claude Code's greyed argument hints such as
// "/compact [instructions]" or "/model <name>"), or for very long prompts that
// scroll in the box, squeezed box text is a substring of the target text with
// at least 200 characters.
func (r *gatedRun) paletteBoxMatches() bool {
	if r.ls.isKeys || len(r.p.Text) == 0 {
		return false
	}
	bx, ok := claudeBoxText(r.osStr)
	if !ok || bx == "" {
		return false
	}
	boxSq := claudeBoxSqueeze(bx)
	wantSq := claudeBoxSqueeze(string(r.p.Text))
	if boxSq == "" || wantSq == "" {
		return false
	}
	if boxSq == wantSq {
		return true
	}
	if strings.HasPrefix(boxSq, wantSq) {
		next := boxSq[len(wantSq)]
		if next == '[' || next == '<' {
			return true
		}
	}
	return utf8.RuneCountInString(boxSq) >= 200 && strings.Contains(wantSq, boxSq)
}

func (r *gatedRun) readPlainScreen(agyRecent bool) ([]byte, bool) {
	if r.p.Mode == "tmux" {
		if _, fc := r.verifyTmuxOwnership(); fc.outcome != frontSame {
			return nil, false
		}
		b, err := r.tmux.CapturePane(r.ctx, r.p.Pane, false)
		if err != nil {
			if isTmuxPaneGoneErr(err) {
				r.recordFrontCheck(frontCheck{outcome: frontChanged, paneMoved: true})
			} else {
				r.recordFrontCheck(frontCheck{outcome: frontUnknown, lookup: "tmux_capture"})
			}
			return nil, false
		}
		if _, fc := r.verifyTmuxOwnership(); fc.outcome != frontSame {
			return nil, false
		}
		return b, true
	}
	if agyRecent {
		if txt, err := r.ps.herdr.ReadPane(r.ctx, r.p.Socket, r.p.Pane, "recent", 90, false); err == nil {
			return []byte(txt), true
		}
	}
	txt, err := r.ps.herdr.ReadPane(r.ctx, r.p.Socket, r.p.Pane, "visible", 0, false)
	if err != nil {
		r.recordFrontCheck(frontCheck{outcome: frontUnknown, lookup: "herdr_read"})
		return nil, false
	}
	return []byte(txt), true
}

// readJoinedPlainScreen returns raw with only terminal soft-wrapped lines
// rejoined (preserving real newlines and internal spaces). Falls back to "" if
// the terminal cannot supply unwrapped lines or they no longer match raw.
func (r *gatedRun) readJoinedPlainScreen(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	var unwrapped string
	if r.p.Mode == "tmux" {
		if r.tmux == nil {
			return ""
		}
		if _, fc := r.verifyTmuxOwnership(); fc.outcome != frontSame {
			return ""
		}
		b, err := r.tmux.CapturePaneJoined(r.ctx, r.p.Pane)
		if err != nil {
			return ""
		}
		unwrapped = string(b)
	} else {
		if r.ps == nil || r.ps.herdr == nil {
			return ""
		}
		txt, err := r.ps.herdr.ReadPane(r.ctx, r.p.Socket, r.p.Pane, "recent-unwrapped", 0, false)
		if err != nil {
			return ""
		}
		unwrapped = txt
	}
	if j, ok := convo.UnwrapScreen(string(raw), unwrapped); ok {
		return j
	}
	return ""
}

func (r *gatedRun) readANSIScreen(agyRecent bool) ([]byte, bool) {
	if r.p.Mode == "tmux" {
		if _, fc := r.verifyTmuxOwnership(); fc.outcome != frontSame {
			return nil, false
		}
		b, err := r.tmux.CapturePane(r.ctx, r.p.Pane, true)
		if err != nil {
			if isTmuxPaneGoneErr(err) {
				r.recordFrontCheck(frontCheck{outcome: frontChanged, paneMoved: true})
			} else {
				r.recordFrontCheck(frontCheck{outcome: frontUnknown, lookup: "tmux_capture"})
			}
			return nil, false
		}
		if _, fc := r.verifyTmuxOwnership(); fc.outcome != frontSame {
			return nil, false
		}
		return b, true
	}
	if agyRecent {
		if txt, err := r.ps.herdr.ReadPane(r.ctx, r.p.Socket, r.p.Pane, "recent", 90, true); err == nil {
			return []byte(txt), true
		}
	}
	txt, err := r.ps.herdr.ReadPane(r.ctx, r.p.Socket, r.p.Pane, "visible", 0, true)
	if err != nil {
		r.recordFrontCheck(frontCheck{outcome: frontUnknown, lookup: "herdr_read"})
		return nil, false
	}
	return []byte(txt), true
}

func (r *gatedRun) readFinalScreen() (out []byte, exitCode int) {
	if r.rd <= 0 {
		return nil, 0
	}
	if !r.sleep(gatedScreenPause) {
		if r.typing {
			return nil, 6
		}
		return nil, 4
	}
	raw, ok := r.readPlainScreen(r.kind == "agy")
	if !ok {
		if r.paneMoved {
			return nil, exitTmuxPaneMoved
		}
		return nil, 8
	}
	return tailNonBlankLines(string(raw), r.rd), 0
}

func (r *gatedRun) owner(after bool) {
	r.osStr = ""
	r.orOK = false
	r.oVal = "none"
	raw, ok := r.readPlainScreen(false)
	if !ok {
		return
	}
	r.orOK = true
	r.osStr = strings.TrimRight(string(raw), "\n")
	want := ""
	if after && r.cmd1 == '!' && !r.ls.isKeys {
		want = string(r.p.Text)
	}
	r.oVal = claudeOwnerFor(r.osStr, after, want)
}

func (r *gatedRun) owned(after, typed bool) int {
	if r.kind != "claude" || r.pg.cx {
		return 0
	}
	switch {
	case r.pg.gate == "free" || r.pg.gate == "enter" || r.pg.gate == "idle" || r.pg.gate == "stop" || strings.HasPrefix(r.pg.gate, "box:") || strings.HasPrefix(r.pg.gate, "rawbox:"):
	default:
		return 0
	}
	if typed {
		if fc := r.checkFront(); fc.outcome != frontSame {
			if fc.paneMoved {
				return exitTmuxPaneMoved
			}
			if fc.outcome == frontUnknown {
				return exitCheckFailedTyped
			}
			return 16
		}
	}
	r.owner(after)
	if r.paneMoved {
		return exitTmuxPaneMoved
	}
	if r.checkFailed {
		if typed {
			return exitCheckFailedTyped
		}
		return exitCheckFailed
	}
	if r.oVal == "main" {
		return 0
	}
	if r.pg.gate == "stop" && r.oVal == "none" {
		if !r.orOK {
			return 19
		}
		if r.osStr == "" {
			return 15
		}
		if claudeHasOtherMainLine(r.osStr) {
			return 13
		}
		return 0
	}
	if typed {
		return 16
	}
	if !r.orOK {
		return 19
	}
	switch r.oVal {
	case "subagent":
		return 13
	case "list", "sessions":
		return 14
	default:
		return 15
	}
}

func parseClaudeSessionJSON(raw []byte) (sid string, complete bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || !json.Valid(trimmed) {
		return "", false
	}
	var doc struct {
		SessionID *string `json:"sessionId"`
	}
	if err := json.Unmarshal(trimmed, &doc); err != nil {
		// Complete valid JSON (e.g. non-object or non-string sessionId).
		return "", true
	}
	if doc.SessionID == nil {
		return "", true
	}
	return *doc.SessionID, true
}

func (r *gatedRun) frontRefusalResult(fc frontCheck, stage string, keyIndex, keysSent int, sem *convo.PromptSemantic) proto.PaneSendResult {
	if fc.paneMoved {
		if keysSent > 0 {
			return r.refusalResult(exitPartialSent, stage, keyIndex, keysSent, "pane_moved", sem)
		}
		return r.refusalResult(exitTmuxPaneMoved, stage, keyIndex, 0, "pane_moved", sem)
	}
	if fc.outcome == frontUnknown {
		if keysSent > 0 {
			return r.refusalResult(exitPartialSent, stage, keyIndex, keysSent, "check_failed", sem)
		}
		if r.wroteToTerminal {
			return r.refusalResult(exitCheckFailedTyped, stage, keyIndex, 0, "typed_check_failed", sem)
		}
		return r.refusalResult(exitCheckFailed, stage, keyIndex, 0, "check_failed", sem)
	}
	if keysSent > 0 {
		return r.refusalResult(exitPartialSent, stage, keyIndex, keysSent, "agent_changed", sem)
	}
	return r.refusalResult(3, stage, keyIndex, 0, "agent_changed", sem)
}

// checkFront runs checkFrontOnce once where it stands.
func (r *gatedRun) checkFront() frontCheck {
	fc := r.checkFrontOnce()
	r.recordFrontCheck(fc)
	return fc
}

func (r *gatedRun) checkFrontOnce() frontCheck {
	liveSrvPID := ""
	if r.p.Mode == "tmux" {
		var fc frontCheck
		liveSrvPID, fc = r.verifyTmuxOwnershipOnce()
		if fc.outcome != frontSame {
			return fc
		}
	}
	if r.p.PID <= 0 || r.p.Start <= 0 {
		return frontCheck{outcome: frontChanged}
	}
	loc := r.ps.locator
	st, err := loc.readProcStatErr(r.pidStr)
	if err != nil {
		if isProcGoneErr(err) {
			return frontCheck{outcome: frontChanged}
		}
		return frontCheck{outcome: frontUnknown, lookup: "proc_stat"}
	}
	if st.start != r.startStr || st.fg != "1" {
		return frontCheck{outcome: frontChanged}
	}
	pidDir := filepath.Join(loc.procRoot, r.pidStr)
	var kvs []envKV
	paneEnvKey := "HERDR_PANE_ID"
	if r.p.Mode == "tmux" {
		paneEnvKey = "TMUX_PANE"
		kvs, err = loc.rd.readProcEnv(pidDir, proto.ReadEnvTmuxPane, proto.ReadEnvTmux, proto.ReadEnvClaudeConfigDir)
	} else {
		kvs, err = loc.rd.readProcEnv(pidDir, proto.ReadEnvHerdrPaneID, proto.ReadEnvClaudeConfigDir)
	}
	if err != nil {
		if isProcGoneErr(err) {
			return frontCheck{outcome: frontChanged}
		}
		return frontCheck{outcome: frontUnknown, lookup: "proc_env"}
	}
	paneMatch := false
	tmuxEnvVal := ""
	for _, kv := range kvs {
		if kv.key == paneEnvKey && kv.val == r.p.Pane {
			paneMatch = true
		}
		if kv.key == "TMUX" {
			tmuxEnvVal = kv.val
		}
	}
	if !paneMatch {
		return frontCheck{outcome: frontChanged}
	}
	if r.p.Mode == "tmux" && tmuxEnvVal != "" {
		if envSrv := tmuxServerPIDFromEnv(tmuxEnvVal); envSrv != "" && envSrv != liveSrvPID {
			return frontCheck{outcome: frontChanged}
		}
	}
	clcfg, err := loc.claudeConfigDirFromEnv(pidDir, kvs)
	if err != nil {
		if isProcGoneErr(err) {
			return frontCheck{outcome: frontChanged}
		}
		return frontCheck{outcome: frontUnknown, lookup: "proc_cwd"}
	}

	comm, err := loc.readCommRawErr(r.pidStr)
	if err != nil {
		if isProcGoneErr(err) {
			return frontCheck{outcome: frontChanged}
		}
		return frontCheck{outcome: frontUnknown, lookup: "proc_comm"}
	}
	if len(comm) > 16 {
		comm = comm[:16]
	}
	kind := "claude"
	switch comm {
	case "codex":
		kind = "codex"
		args, err := loc.readCmdlineArgsErr(r.pidStr)
		if err != nil {
			if isProcGoneErr(err) {
				return frontCheck{outcome: frontChanged}
			}
			return frontCheck{outcome: frontUnknown, lookup: "proc_cmdline"}
		}
		cs, _ := parseCodexArgs(args)
		if codexNonInteractiveSubs[cs] {
			return frontCheck{outcome: frontChanged}
		}
		ownh, err := loc.codexHomeErr(pidDir)
		if err != nil {
			if isProcGoneErr(err) {
				return frontCheck{outcome: frontChanged}
			}
			return frontCheck{outcome: frontUnknown, lookup: "proc_env"}
		}
		links, err := loc.listFDLinksErr(pidDir)
		if err != nil {
			if isProcGoneErr(err) {
				return frontCheck{outcome: frontChanged}
			}
			return frontCheck{outcome: frontUnknown, lookup: "proc_fds"}
		}
		fds := loc.codexFdsFrom(ownh, links, loc.nowFn().Unix())
		if fds.cxnew {
			return frontCheck{outcome: frontChanged}
		}
		if fds.cxpend != "" {
			if cs != "" && cs != "resume" && cs != "fork" {
				return frontCheck{outcome: frontChanged}
			}
			if r.p.SID != fds.cxpend && !(r.p.SID == zeroSessionID && !fds.cxany) {
				return frontCheck{outcome: frontChanged}
			}
		} else if r.p.SID == zeroSessionID {
			if cs != "" || fds.cxany {
				return frontCheck{outcome: frontChanged}
			}
		} else if fds.cxlog == "" {
			if cs != "" && cs != "resume" && cs != "fork" {
				return frontCheck{outcome: frontChanged}
			}
			holds, err := r.codexAppServerHoldsSID(ownh, r.p.SID)
			if err != nil {
				return frontCheck{outcome: frontUnknown, lookup: "proc_list"}
			}
			if !holds {
				return frontCheck{outcome: frontChanged}
			}
		} else {
			if codexLogSID(fds.cxlog) != r.p.SID {
				return frontCheck{outcome: frontChanged}
			}
			if cs == "" {
				head, err := loc.rd.readFileLimit(proto.ReadAgentLogsCodex, fds.cxlog, 4096)
				if err != nil {
					if !errors.Is(err, os.ErrNotExist) {
						return frontCheck{outcome: frontUnknown, lookup: "codex_log"}
					}
				} else if codexExecOrigRe.Match(head) {
					return frontCheck{outcome: frontChanged}
				}
			}
		}
	case "opencode":
		kind = "opencode"
		args, err := loc.readCmdlineArgsErr(r.pidStr)
		if err != nil {
			if isProcGoneErr(err) {
				return frontCheck{outcome: frontChanged}
			}
			return frontCheck{outcome: frontUnknown, lookup: "proc_cmdline"}
		}
		if ocNonInteractiveSubs[ocSubFromArgs(args)] {
			return frontCheck{outcome: frontChanged}
		}
	case "agy":
		kind = "agy"
		args, err := loc.readCmdlineArgsErr(r.pidStr)
		if err != nil {
			if isProcGoneErr(err) {
				return frontCheck{outcome: frontChanged}
			}
			return frontCheck{outcome: frontUnknown, lookup: "proc_cmdline"}
		}
		if agyNonInterFromArgs(args) {
			return frontCheck{outcome: frontChanged}
		}
		links, err := loc.listFDLinksErr(pidDir)
		if err != nil {
			if isProcGoneErr(err) {
				return frontCheck{outcome: frontChanged}
			}
			return frontCheck{outcome: frontUnknown, lookup: "proc_fds"}
		}
		if r.p.SID == zeroSessionID {
			if agysid, _ := loc.agyFdsFromLinks(links); agysid != "" {
				return frontCheck{outcome: frontChanged}
			}
		} else if !agyHoldsSID(links, r.p.SID) {
			return frontCheck{outcome: frontChanged}
		}
	case "devin":
		kind = "devin"
		args, err := loc.readCmdlineArgsErr(r.pidStr)
		if err != nil {
			if isProcGoneErr(err) {
				return frontCheck{outcome: frontChanged}
			}
			return frontCheck{outcome: frontUnknown, lookup: "proc_cmdline"}
		}
		if !dvInterFromArgs(args) {
			return frontCheck{outcome: frontChanged}
		}
		if r.p.SID != zeroSessionID && !isDevinLockID(r.p.SID) {
			return frontCheck{outcome: frontChanged}
		}
		pids, err := loc.listProcPIDsErr()
		if err != nil {
			return frontCheck{outcome: frontUnknown, lookup: "proc_list"}
		}
		dvs, dvn := "", 0
		for _, kpid := range pids {
			if kpid == r.pidStr {
				continue
			}
			kdir := filepath.Join(loc.procRoot, kpid)
			if !loc.rd.ownedByUID(proto.ReadProc, kdir, loc.uid) {
				continue
			}
			kcomm, ok := loc.readCommRaw(kpid)
			if !ok || kcomm != "devin" {
				continue
			}
			if loc.ppidOf(kpid) != r.pidStr {
				continue
			}
			klinks, err := loc.listFDLinksErr(kdir)
			if err != nil {
				if isProcGoneErr(err) {
					continue
				}
				return frontCheck{outcome: frontUnknown, lookup: "proc_fds"}
			}
			dvsid, _, _ := dvFdsFromLinks(klinks)
			if dvsid == "" {
				continue
			}
			if dvsid != dvs {
				dvs = dvsid
				dvn++
			}
		}
		if r.p.SID == zeroSessionID {
			if dvn != 0 {
				return frontCheck{outcome: frontChanged}
			}
		} else if dvn != 1 || dvs != r.p.SID {
			return frontCheck{outcome: frontChanged}
		}
	default:
		sessPath := clcfg + "/sessions/" + r.pidStr + ".json"
		raw, err := loc.rd.readFileLimit(proto.ReadAgentLogsClaude, sessPath, 65536)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return frontCheck{outcome: frontChanged}
			}
			return frontCheck{outcome: frontUnknown, lookup: "claude_session"}
		}
		gotSID, complete := parseClaudeSessionJSON(raw)
		if !complete {
			return frontCheck{outcome: frontUnknown, lookup: "claude_session"}
		}
		if gotSID != r.p.SID {
			return frontCheck{outcome: frontChanged}
		}
	}

	if r.p.Mode == "tmux" {
		rawTTY, err := r.tmux.QueryPaneTTY(r.ctx, r.p.Pane)
		if err != nil {
			if isTmuxPaneGoneErr(err) {
				return frontCheck{outcome: frontChanged, paneMoved: true}
			}
			return frontCheck{outcome: frontUnknown, lookup: "tmux_tty"}
		}
		tty := strings.TrimRight(string(rawTTY), "\n")
		if tty == "" {
			return frontCheck{outcome: frontUnknown, lookup: "tmux_tty"}
		}
		fd0, err := loc.rd.readLink(proto.ReadProc, filepath.Join(pidDir, "fd", "0"))
		if err != nil {
			if isProcGoneErr(err) {
				return frontCheck{outcome: frontChanged}
			}
			return frontCheck{outcome: frontUnknown, lookup: "proc_fd0"}
		}
		if fd0 != tty {
			return frontCheck{outcome: frontChanged}
		}
	}
	r.clcfg = clcfg
	r.kind = kind
	return frontCheck{outcome: frontSame}
}

func (r *gatedRun) codexAppServerHoldsSID(ownh, sid string) (bool, error) {
	loc := r.ps.locator
	pids, err := loc.listProcPIDsErr()
	if err != nil {
		return false, err
	}
	for _, pid := range pids {
		pidDir := filepath.Join(loc.procRoot, pid)
		if !loc.rd.ownedByUID(proto.ReadProc, pidDir, loc.uid) {
			continue
		}
		comm, ok := loc.readCommRaw(pid)
		if !ok || comm != "codex" {
			continue
		}
		for _, link := range loc.listFDLinks(pidDir) {
			if matchesCodexSessionRollout(link, ownh) && codexLogSID(link) == sid {
				return true, nil
			}
		}
	}
	return false, nil
}

func (r *gatedRun) waiting() {
	if r.pg.ocreply || r.pg.agyreply {
		r.st, r.wf = "waiting", "permission prompt"
		return
	}
	if r.pg.oc != "" {
		r.st, r.wf = "title-unread", ""
		raw, ok := r.readPlainScreen(false)
		if !ok {
			return
		}
		ocs := strings.TrimRight(string(raw), "\n")
		if ocs == "" {
			return
		}
		r.st = "waiting"
		d, hasBox := ocBoxDigest(ocs)
		if !hasBox {
			return
		}
		if d == r.pg.oc {
			r.st = "idle"
		} else {
			r.st = "draft"
		}
		return
	}
	if r.pg.agy != "" {
		r.st, r.wf = "title-unread", ""
		r.agyCapOK = false
		r.agyChev, r.agyLines, r.agyCols, r.agyRaw, r.agyBox, r.agyBoxSlice = 0, 2, 0, "", "", nil
		raw, ok := r.readANSIScreen(true)
		if !ok {
			return
		}
		r.agyCapOK = true
		ags := strings.TrimRight(string(raw), "\n")
		if ags == "" {
			return
		}
		r.agyRaw = ags
		cols := r.agyPaneCols()
		r.agyCols = cols
		if r.pg.gate == "astop" {
			switch agyStopGateState(ags, cols) {
			case "running":
				r.st = "idle"
			case "waiting":
				r.st = "waiting"
			case "survey":
				r.st = "survey"
			default:
				r.st = "dialog"
			}
			return
		}
		if r.pg.gate == "aescp" {
			if agyHasSubagentApprovalOrUnboundApproval(raw, cols) {
				r.st = "waiting"
				return
			}
			if len(r.pg.agy) == 16 {
				if agyScreenDigest16(raw) != r.pg.agy {
					r.st = "draft"
					return
				}
			} else if r.pg.agy != "escp" && lookDigest(raw) != r.pg.agy {
				r.st = "draft"
				return
			}
			if agyEscPanelSafe(ags, cols) {
				r.st = "idle"
			} else {
				r.st = "draft"
			}
			return
		}
		if agyHasSubagentApprovalOrUnboundApproval(raw, cols) {
			r.st = "waiting"
			return
		}
		box, hasBox := agyBoxWithCols(ags, cols)
		r.st = "waiting"
		if !hasBox {
			return
		}
		r.agyChev = agyBoxChevron(box)
		r.agyLines = agyBoxDraftLineCount(box)
		r.agyBox = strings.Join(box, "\n")
		r.agyBoxSlice = box
		if r.pg.gate == "asendnow" {
			if r.agyChev != '>' || agyBoxHasText(box) {
				r.st = "draft"
				return
			}
			d := sha256Hex([]byte(r.agyBox + "\n"))
			if d != r.pg.agy {
				r.st = "draft"
				return
			}
			qDig, okQ := agyActiveQueuedDigestWithCols(ags, cols)
			if !okQ || (r.pg.agyQueue != "" && qDig != r.pg.agyQueue) {
				r.st = "draft"
				return
			}
			r.st = "idle"
			return
		}
		if r.pg.gate == "abox" && !agyBoxHasText(box) {
			r.st = "draft"
			return
		}
		d := sha256Hex([]byte(r.agyBox + "\n"))
		if d == r.pg.agy {
			r.st = "idle"
		} else if r.pg.gate == "free" && r.agyChev == '>' && !agyBoxHasText(box) && !agyBoxHasAttachments(box) {
			up, down := agyBoxFoldedCounts(box)
			if up == 0 && down == 0 {
				r.st = "screen_changed"
			} else {
				r.st = "draft"
			}
		} else {
			r.st = "draft"
		}
		return
	}
	if r.pg.dv != "" {
		r.st, r.wf = "title-unread", ""
		raw, ok := r.readPlainScreen(true)
		if !ok {
			return
		}
		dvs := strings.TrimRight(string(raw), "\n")
		if dvs == "" {
			return
		}
		d, hasBox := devinBoxDigest(dvs)
		r.st = "waiting"
		if !hasBox {
			return
		}
		if d == r.pg.dv {
			r.st = "idle"
		} else {
			r.st = "draft"
		}
		return
	}
	if r.pg.cxplan {
		r.st, r.wf = "waiting", "plan"
		return
	}
	if r.pg.cx {
		r.st, r.wf = "title-unread", ""
		var title string
		if r.p.Mode == "tmux" {
			if _, fc := r.verifyTmuxOwnership(); fc.outcome != frontSame {
				return
			}
			raw, err := r.tmux.QueryPaneTitle(r.ctx, r.p.Pane)
			if err != nil {
				if isTmuxPaneGoneErr(err) {
					r.recordFrontCheck(frontCheck{outcome: frontChanged, paneMoved: true})
				} else {
					r.recordFrontCheck(frontCheck{outcome: frontUnknown, lookup: "tmux_title"})
				}
				return
			}
			title = strings.TrimRight(string(raw), "\n")
		} else {
			t, has, err := r.ps.herdr.GetPaneTitle(r.ctx, r.p.Socket, r.p.Pane)
			if err != nil {
				r.recordFrontCheck(frontCheck{outcome: frontUnknown, lookup: "herdr_title"})
				return
			}
			if !has {
				return
			}
			title = t
		}
		if strings.HasPrefix(title, "[ ! ] Action Required") || strings.HasPrefix(title, "[ . ] Action Required") {
			r.st, r.wf = "waiting", "permission prompt"
		} else {
			r.st = "busy"
		}
		return
	}

	loc := r.ps.locator
	if r.clcfg == "" {
		r.clcfg = loc.claudeConfigDir(filepath.Join(loc.procRoot, r.pidStr))
	}
	raw, err := loc.rd.readFileLimit(proto.ReadAgentLogsClaude, r.clcfg+"/sessions/"+r.pidStr+".json", 65536)
	if err != nil {
		if !os.IsNotExist(err) {
			r.recordFrontCheck(frontCheck{outcome: frontUnknown, lookup: "claude_session_json"})
		}
		r.st, r.wf = "", ""
		return
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && !json.Valid(trimmed) {
		r.recordFrontCheck(frontCheck{outcome: frontUnknown, lookup: "claude_session_json"})
		r.st, r.wf = "", ""
		return
	}
	c := strings.ReplaceAll(string(raw), "\n", "")
	r.st, r.wf = "", ""
	if m := claudeStatusRe.FindStringSubmatch(c); m != nil {
		r.st = m[1]
	}
	if m := claudeWaitingForRe.FindStringSubmatch(c); m != nil {
		r.wf = m[1]
	}
}

func (r *gatedRun) checkInitialGate() int {
	if r.pg.callGate {
		return r.checkCallInitialGate()
	}
	r.waiting()
	if r.paneMoved {
		return exitTmuxPaneMoved
	}
	if r.checkFailed {
		return exitCheckFailed
	}
	g := r.pg.gate
	switch {
	case g == "free" || g == "enter":
		if r.st == "waiting" {
			return 9
		}
		if r.st == "title-unread" {
			return 11
		}
		if r.st == "screen_changed" {
			r.refusalStage = "pre_type"
			r.refusalReason = "screen_changed"
			return 10
		}
		if r.st == "draft" {
			return 17
		}
	case g == "abox" || g == "amode":
		if r.st == "waiting" {
			return 9
		}
		if r.st == "title-unread" {
			return 11
		}
		if r.st != "idle" {
			return 10
		}
	case g == "astop":
		if r.st == "waiting" {
			return 9
		}
		if r.st == "survey" {
			r.refusalReason = "proactive_feedback"
			return 10
		}
		if r.st == "title-unread" {
			return 11
		}
		if r.st != "idle" {
			r.refusalReason = "dialog_open"
			return 10
		}
	case g == "aescp":
		if r.st == "waiting" {
			r.refusalReason = "approval_protected"
			return 9
		}
		if r.st == "title-unread" {
			return 11
		}
		if r.st != "idle" {
			return 10
		}
	case g == "asendnow":
		if r.st == "waiting" {
			return 9
		}
		if r.st == "title-unread" {
			return 11
		}
		if r.st != "idle" {
			return 10
		}
	case g == "stop":
		// Checked by owned() below.
	case strings.HasPrefix(g, "box:"):
		if r.st == "waiting" {
			return 9
		}
		raw, ok := r.readPlainScreen(false)
		if !ok {
			return 10
		}
		bs := strings.TrimRight(string(raw), "\n")
		if claudeBoxDigest(bs) != strings.TrimPrefix(g, "box:") {
			return 10
		}
	case strings.HasPrefix(g, "rawbox:"):
		if r.st == "waiting" {
			return 9
		}
		raw, ok := r.readPlainScreen(false)
		if !ok {
			return 10
		}
		bs := strings.TrimRight(string(raw), "\n")
		if claudeBoxRawDigest(bs) != strings.TrimPrefix(g, "rawbox:") {
			return 10
		}
	case strings.HasPrefix(g, "screen:"):
		if r.st == "waiting" {
			return 9
		}
		if r.st == "title-unread" {
			return 11
		}
		raw, _ := r.readPlainScreen(false)
		if steadyDigest(raw) != strings.TrimPrefix(g, "screen:") {
			return 10
		}
	case g == "idle":
		if r.st != "idle" {
			return 12
		}
	case g == "dialog" || g == "panel" || strings.HasPrefix(g, "panel:"):
		if r.st != "waiting" {
			return 9
		}
		switch r.wf {
		case "permission prompt", "input needed", "sandbox request", "worker request":
			return 9
		}
		r.owner(false)
		if r.osStr == "" || r.oVal != "none" {
			return 9
		}
		if strings.HasPrefix(g, "panel:") {
			raw, _ := r.readANSIScreen(false)
			if panelDigest(raw) != strings.TrimPrefix(g, "panel:") {
				return 10
			}
		}
	case g == "look":
		if r.kind == "agy" {
			raw, ok := r.readANSIScreen(true)
			if !ok || len(raw) == 0 {
				return 11
			}
			if agyHasSubagentApprovalOrUnboundApproval(raw, r.agyPaneCols()) {
				r.refusalReason = "approval_protected"
				return 9
			}
		}
	case strings.HasPrefix(g, "look:"):
		raw, ok := r.readANSIScreen(r.kind == "agy")
		if !ok || len(raw) == 0 {
			return 10
		}
		if r.kind == "agy" && agyHasSubagentApprovalOrUnboundApproval(raw, r.agyPaneCols()) {
			r.refusalReason = "approval_protected"
			return 9
		}
		if lookDigest(raw) != strings.TrimPrefix(g, "look:") {
			return 10
		}
	case strings.HasPrefix(g, "lookcd:"):
		if _, _, _, ok := parseCDGate(strings.TrimPrefix(g, "lookcd:")); !ok {
			return 4
		}
		raw, ok := r.readANSIScreen(false)
		if !ok || len(raw) == 0 {
			return 10
		}
		if matched, _ := matchesLookCD(raw, g); !matched {
			return 10
		}
	case strings.HasPrefix(g, "rawlook:"):
		raw, ok := r.readANSIScreen(false)
		if !ok || len(raw) == 0 {
			return 10
		}
		if rawLookDigest(raw) != strings.TrimPrefix(g, "rawlook:") {
			return 10
		}
	case strings.HasPrefix(g, "reply:"):
		if r.st != "waiting" {
			return 9
		}
		switch r.wf {
		case "permission prompt", "input needed", "sandbox request", "worker request", "plan":
		default:
			return 9
		}
		raw, ok := r.readPlainScreen(r.pg.agyreply || r.kind == "agy")
		if !ok {
			return 10
		}
		if steadyDigest(raw) != strings.TrimPrefix(g, "reply:") {
			return 10
		}
		r.initialReplyScreen = string(raw)
	case strings.HasPrefix(g, "replycd:"):
		if r.st != "waiting" {
			return 9
		}
		switch r.wf {
		case "permission prompt", "input needed", "sandbox request", "worker request", "plan":
		default:
			return 9
		}
		if _, _, _, ok := parseCDGate(strings.TrimPrefix(g, "replycd:")); !ok {
			return 4
		}
		raw, ok := r.readPlainScreen(false)
		if !ok {
			return 10
		}
		if matched, _ := matchesReplyCD(raw, g); !matched {
			return 10
		}
		r.initialReplyScreen = string(raw)
	case strings.HasPrefix(g, "card:"):
		if r.st == "waiting" {
			return 9
		}
		raw, ok := r.readANSIScreen(false)
		if !ok {
			raw = []byte("\n\x01corral: unread\n")
		}
		if cardRegionDigest(raw) != strings.TrimPrefix(g, "card:") {
			return 10
		}
	default:
		return 4
	}

	if r.ls.isKeys && (g == "enter" || strings.HasPrefix(g, "box:") || strings.HasPrefix(g, "rawbox:")) {
		return r.owned(true, false)
	}
	return r.owned(false, false)
}

func (r *gatedRun) boxRead() (string, bool) {
	raw, ok := r.readPlainScreen(false)
	if !ok {
		return "", false
	}
	bs := strings.TrimRight(string(raw), "\n")
	txt, _ := claudeBoxTextFor(bs, r.cmd1 == '!')
	return txt, true
}

func (r *gatedRun) agyPaneCols() int {
	if r.p.Mode == "tmux" {
		if r.tmux == nil {
			return 0
		}
		if w, err := r.tmux.QueryPaneWidth(r.ctx, r.p.Pane); err == nil && w >= 12 {
			return w
		}
		return 0
	}
	if r.ps != nil && r.ps.herdr != nil && r.p.Socket != "" {
		if w := r.ps.herdr.GetPaneCols(r.ctx, r.p.Socket, r.p.Pane); w >= 12 {
			return w
		}
	}
	if r.p.PID > 0 && r.ps != nil && r.ps.locator != nil && r.ps.locator.rd != nil {
		if pid := int(r.p.PID); int64(pid) == r.p.PID {
			if w := ptyColsForPIDFn(r.ps.locator.rd, r.ps.locator.uid, pid); w >= 12 {
				return w
			}
		}
	}
	return 0
}

// agyRecoverMode auto-recovers an empty "!" Bash-mode or ":" search-mode
// back to empty ">" before bracketed pasting a message under afree:<digest>.
// ProactiveFeedbackModel ('?') is NEVER implicitly dismissed here; it requires
// explicit user confirmation through asurvey:<16-hex>.
// Returns 0 on success (or no-op), or a non-zero exit code on failure.
func (r *gatedRun) agyRecoverMode() int {
	if r.pg.agy == "" || r.pg.gate != "free" || r.ls.isKeys {
		return 0
	}
	if r.agyChev != '!' && r.agyChev != ':' {
		return 0
	}
	if fc := r.checkFront(); fc.outcome != frontSame {
		if fc.paneMoved {
			return exitTmuxPaneMoved
		}
		if fc.outcome == frontUnknown {
			return exitCheckFailed
		}
		return 3
	}
	if r.p.Mode == "tmux" {
		if _, fc := r.verifyTmuxOwnership(); fc.outcome != frontSame {
			if fc.paneMoved {
				return exitTmuxPaneMoved
			}
			return exitCheckFailed
		}
		key := "BSpace"
		if r.agyChev == ':' {
			key = "Escape"
		}
		if err := r.tmuxSendKey(r.ctx, key); err != nil {
			return 6
		}
	} else {
		if r.agyChev == '!' {
			if err := r.herdrSendKeys(r.ctx, []string{"backspace"}); err != nil {
				if !isHerdrUnsupportedKeyErr(err) {
					return 6
				}
				if err2 := r.herdrSendText(r.ctx, "\x7f"); err2 != nil {
					return 6
				}
			}
		} else {
			if err := r.herdrSendKeys(r.ctx, []string{"esc"}); err != nil {
				return 6
			}
		}
	}
	if !r.sleep(150 * time.Millisecond) {
		return exitCheckFailedTyped
	}
	if fc := r.checkFront(); fc.outcome != frontSame {
		if fc.paneMoved {
			return exitTmuxPaneMoved
		}
		return exitCheckFailedTyped
	}
	raw, ok := r.readANSIScreen(true)
	if !ok {
		if r.paneMoved {
			return exitTmuxPaneMoved
		}
		return exitCheckFailedTyped
	}
	box, hasBox := agyBoxWithCols(strings.TrimRight(string(raw), "\n"), r.agyPaneCols())
	if !hasBox || agyBoxChevron(box) != '>' || agyBoxHasText(box) {
		return exitCheckFailedTyped
	}
	r.agyChev = '>'
	return 0
}

func (r *gatedRun) agyVerifySurveyScreen(wantDigest string) (int, string) {
	if r.kind != "agy" {
		return 3, "agent_changed"
	}
	raw, ok := r.readANSIScreen(true)
	if !ok {
		if r.paneMoved {
			return exitTmuxPaneMoved, "pane_moved"
		}
		return 11, "cannot_verify"
	}
	ags := strings.TrimRight(string(raw), "\n")
	if ags == "" {
		return 11, "cannot_verify"
	}
	cols := r.agyPaneCols()
	clean := strings.TrimRight(strings.NewReplacer("\x00", "", "\r", "").Replace(ags), "\n")
	rawLines := strings.Split(clean, "\n")
	plainLines := make([]string, len(rawLines))
	for i, l := range rawLines {
		plainLines[i] = trimRightAgyASCIISpace(panelSGRRe.ReplaceAllString(l, ""))
	}
	if agyHasSubagentApprovalCard(plainLines) {
		return 9, "approval_protected"
	}
	if _, hasBox := agyPromptBoxWithCols(rawLines, plainLines, cols); hasBox {
		return 10, "screen_changed"
	}
	if _, isSurvey := agyDetectFeedbackSurvey(plainLines); !isSurvey {
		return 10, "screen_changed"
	}
	if agyScreenDigest16(raw) != wantDigest {
		return 10, "screen_changed"
	}
	return 0, ""
}

// runAgySurveyGate implements asurvey:<16-hex>: under the host pane lock,
// verifies foreground (pid, start) is still agy, enforces keys is a single
// explicit survey choice ("0", "1", "2", or "3"), performs a short-interval
// double-read digest & anti-quote & non-approval check, sends that choice key,
// and polls up to ~600ms until the survey disappears.
func (r *gatedRun) runAgySurveyGate() proto.PaneSendResult {
	if !r.ls.isKeys || len(r.p.Keys) != 1 {
		return r.refusalResult(4, "pre_submit", 0, 0, "bad_gate", nil)
	}
	choice := r.p.Keys[0]
	switch choice {
	case "0", "1", "2", "3":
	default:
		return r.refusalResult(4, "pre_submit", 0, 0, "bad_gate", nil)
	}
	if code, reason := r.agyVerifySurveyScreen(r.pg.agy); code != 0 {
		return r.refusalResult(code, "pre_submit", 0, 0, reason, nil)
	}
	if !r.sleep(80 * time.Millisecond) {
		return r.refusalResult(11, "pre_submit", 0, 0, "canceled", nil)
	}
	if fc := r.checkFront(); fc.outcome != frontSame {
		return r.frontRefusalResult(fc, "pre_submit", 0, 0, nil)
	}
	if r.p.Mode == "tmux" {
		if _, fc := r.verifyTmuxOwnership(); fc.outcome != frontSame {
			return r.frontRefusalResult(fc, "pre_submit", 0, 0, nil)
		}
	}
	if code, reason := r.agyVerifySurveyScreen(r.pg.agy); code != 0 {
		return r.refusalResult(code, "pre_submit", 0, 0, reason, nil)
	}
	var serr error
	if r.p.Mode == "tmux" {
		serr = r.tmuxSendKey(r.ctx, choice)
	} else {
		serr = r.herdrSendText(r.ctx, choice)
	}
	if serr != nil {
		return r.refusalResult(6, "before_key", 1, 0, "send_failed", nil)
	}
	for i := 0; i < 6; i++ {
		if !r.sleep(100 * time.Millisecond) {
			break
		}
		raw, ok := r.readANSIScreen(true)
		if !ok {
			if r.paneMoved {
				return r.refusalResult(exitTmuxPaneMoved, "after_key", 1, 1, "pane_moved", nil)
			}
			continue
		}
		clean := strings.TrimRight(strings.NewReplacer("\x00", "", "\r", "").Replace(string(raw)), "\n")
		plainLines := strings.Split(clean, "\n")
		for j, l := range plainLines {
			plainLines[j] = trimRightAgyASCIISpace(panelSGRRe.ReplaceAllString(l, ""))
		}
		if _, stillSurvey := agyDetectFeedbackSurvey(plainLines); !stillSurvey {
			return proto.PaneSendResult{Exit: 0, KeysSent: 1}
		}
	}
	return r.refusalResult(5, "after_key", 1, 1, "cannot_verify", nil)
}

func (r *gatedRun) agySendSpecialKey(tmuxKey, herdrKey string) error {
	if r.p.Mode == "tmux" {
		if _, fc := r.verifyTmuxOwnership(); fc.outcome != frontSame {
			if fc.paneMoved {
				r.paneMoved = true
			}
			return errors.New("tmux ownership changed")
		}
		return r.tmuxSendKey(r.ctx, tmuxKey)
	}
	return r.herdrSendKeys(r.ctx, []string{herdrKey})
}

// runAgyTrustGate implements atrust:<16-hex>:<trust|exit>: under the host pane
// lock, verifies foreground (pid, start) is agy, parses WorkspaceTrustModel,
// matches Digest, and strictly uses Esc (exit) or Up/Enter (trust) — never
// digits '1'/'2' — then polls up to ~800ms until the trust prompt exits.
func (r *gatedRun) runAgyTrustGate() proto.PaneSendResult {
	if !r.ls.isKeys || len(r.p.Keys) != 0 {
		return r.refusalResult(4, "pre_submit", 0, 0, "bad_gate", nil)
	}
	if r.kind != "agy" {
		return r.refusalResult(3, "pre_submit", 0, 0, "agent_changed", nil)
	}
	readTrust := func() (convo.AgyWorkspaceTrustInfo, bool, int, string) {
		raw, ok := r.readANSIScreen(true)
		if !ok {
			if r.paneMoved {
				return convo.AgyWorkspaceTrustInfo{}, false, exitTmuxPaneMoved, "pane_moved"
			}
			return convo.AgyWorkspaceTrustInfo{}, false, 11, "cannot_verify"
		}
		clean := strings.TrimRight(strings.NewReplacer("\x00", "", "\r", "").Replace(string(raw)), "\n")
		plainLines := strings.Split(clean, "\n")
		for j, l := range plainLines {
			plainLines[j] = trimRightAgyASCIISpace(panelSGRRe.ReplaceAllString(l, ""))
		}
		if agyHasSubagentApprovalCard(plainLines) {
			return convo.AgyWorkspaceTrustInfo{}, false, 9, "approval_protected"
		}
		info, pok := convo.ParseAgyWorkspaceTrust(string(raw))
		if !pok {
			return convo.AgyWorkspaceTrustInfo{}, false, 10, "screen_changed"
		}
		if info.Digest != r.pg.agy {
			return convo.AgyWorkspaceTrustInfo{}, false, 10, "screen_changed"
		}
		return info, true, 0, ""
	}

	info, ok, code, reason := readTrust()
	if !ok {
		return r.refusalResult(code, "pre_submit", 0, 0, reason, nil)
	}

	keysSent := 0
	if r.pg.agyTrustAction == "exit" {
		if err := r.agySendSpecialKey("Escape", "esc"); err != nil {
			if r.paneMoved {
				return r.refusalResult(exitTmuxPaneMoved, "before_key", 1, 0, "pane_moved", nil)
			}
			return r.refusalResult(6, "before_key", 1, 0, "send_failed", nil)
		}
		keysSent++
	} else {
		if info.SelectedIndex == 1 {
			if err := r.agySendSpecialKey("Up", "up"); err != nil {
				if r.paneMoved {
					return r.refusalResult(exitTmuxPaneMoved, "before_key", 1, 0, "pane_moved", nil)
				}
				return r.refusalResult(6, "before_key", 1, 0, "send_failed", nil)
			}
			keysSent++
			moved := false
			for i := 0; i < 4; i++ {
				if !r.sleep(100 * time.Millisecond) {
					break
				}
				if fc := r.checkFront(); fc.outcome != frontSame {
					return r.frontRefusalResult(fc, "before_key", 2, keysSent, nil)
				}
				info2, ok2, _, _ := readTrust()
				if ok2 && info2.WorkspacePath == info.WorkspacePath && info2.SelectedIndex == 0 {
					moved = true
					break
				}
			}
			if !moved {
				return r.refusalResult(exitPartialSent, "before_key", 2, keysSent, "screen_changed", nil)
			}
		}
		if fc := r.checkFront(); fc.outcome != frontSame {
			return r.frontRefusalResult(fc, "before_key", keysSent+1, keysSent, nil)
		}
		if err := r.agySendSpecialKey("Enter", "enter"); err != nil {
			if r.paneMoved {
				return r.refusalResult(exitTmuxPaneMoved, "before_key", keysSent+1, keysSent, "pane_moved", nil)
			}
			return r.refusalResult(6, "before_key", keysSent+1, keysSent, "send_failed", nil)
		}
		keysSent++
	}

	for i := 0; i < 8; i++ {
		if !r.sleep(100 * time.Millisecond) {
			break
		}
		if r.pg.agyTrustAction == "exit" {
			if fc := r.checkFront(); fc.outcome == frontChanged {
				return proto.PaneSendResult{Exit: 0, KeysSent: keysSent}
			}
		}
		raw, rok := r.readANSIScreen(true)
		if !rok {
			if r.paneMoved {
				return r.refusalResult(exitTmuxPaneMoved, "after_key", keysSent, keysSent, "pane_moved", nil)
			}
			// P2-1: Do NOT treat a transient read error on exit as confirmed
			// exit unless foreground (pid, start) is proven gone/changed above.
			continue
		}
		if _, stillTrust := convo.ParseAgyWorkspaceTrust(string(raw)); !stillTrust {
			return proto.PaneSendResult{Exit: 0, KeysSent: keysSent}
		}
	}
	return r.refusalResult(5, "after_key", keysSent, keysSent, "cannot_verify", nil)
}

// agyClearDraft executes the non-interrupting, non-exiting multi-line draft
// clear protocol for Antigravity CLI under abox:<digest>:
//   - Stage 1: Alt+> (InputEnd), batched N × (Ctrl+U + BSpace) (including folded
//     "↑/↓ N more lines" counts, capped at 256), plus BSpace if initially in "!"
//     mode (never blind Esc on ":"); re-read screen after 120ms.
//   - Stage 2 (P0-8): NEVER guess residual ownership via prefix/suffix matching
//     and NEVER send blind literal "ggdG" without an explicit Vim mode marker.
//     If still non-empty after Stage 1, ONLY send Esc + "ggdG" when the status
//     footer strictly below the box carries an explicit Vim mode marker (e.g.
//     "-- NORMAL --", "-- VISUAL --", "[NORMAL]"), curBox == initBox, and no
//     folded lines or attachments exist; otherwise stop sending keys immediately
//     and return Exit=11 (cannot_clear). If empty but chevron is "!" or ":",
//     send BSpace or Esc to return to ">".
//   - Post-condition: require agyBox present, chevron == '>' and !agyBoxHasText,
//     else exit 11 (cannot_clear).
func (r *gatedRun) agyClearDraft() proto.PaneSendResult {
	if r.pg.gate != "abox" {
		return proto.PaneSendResult{Exit: 4}
	}
	if fc := r.checkFront(); fc.outcome != frontSame {
		return r.frontRefusalResult(fc, "pre_submit", 0, 0, nil)
	}
	initBox := r.agyBox
	initBoxLines := r.agyBoxSlice
	initChev := r.agyChev
	if initChev == 0 {
		initChev = '>'
	}
	// Never run blind text-deletion / Vim ggdG against a box containing media
	// attachments ("📎"): Ctrl-U does not remove attachments and Stage 2 must
	// never misclassify an unchanged attachment box as Vim Normal mode.
	if agyBoxHasAttachments(initBoxLines) {
		return r.refusalResult(10, "pre_submit", 0, 0, "screen_changed", nil)
	}
	initUp, initDown := agyBoxFoldedCounts(initBoxLines)
	initFolded := initUp > 0 || initDown > 0
	sendKey := func(tmuxKey, herdrKey, herdrText string) error {
		if r.p.Mode == "tmux" {
			if _, fc := r.verifyTmuxOwnership(); fc.outcome != frontSame {
				return errors.New("tmux_ownership")
			}
			return r.tmuxSendKey(r.ctx, tmuxKey)
		}
		if herdrText != "" {
			return r.herdrSendText(r.ctx, herdrText)
		}
		return r.herdrSendKeys(r.ctx, []string{herdrKey})
	}
	sendClearPass := func(lines int, chev byte) error {
		if lines < 2 {
			lines = 2
		}
		if lines > agyClearDraftMaxLines {
			lines = agyClearDraftMaxLines
		}
		if err := sendKey("M->", "", "\x1b>"); err != nil {
			return err
		}
		for rem := lines; rem > 0; {
			batch := rem
			if batch > 16 {
				batch = 16
			}
			rem -= batch
			if r.p.Mode == "tmux" {
				if _, fc := r.verifyTmuxOwnership(); fc.outcome != frontSame {
					return errors.New("tmux_ownership")
				}
				keys := make([]string, 0, batch*2)
				for i := 0; i < batch; i++ {
					keys = append(keys, "C-u", "BSpace")
				}
				if err := r.tmuxSendKeysBatch(r.ctx, keys); err != nil {
					return err
				}
			} else {
				if err := r.herdrSendText(r.ctx, strings.Repeat("\x15\x7f", batch)); err != nil {
					return err
				}
			}
		}
		if chev == '!' {
			if err := sendKey("BSpace", "", "\x7f"); err != nil {
				return err
			}
		}
		return nil
	}
	if err := sendClearPass(r.agyLines, initChev); err != nil {
		if r.paneMoved {
			return r.refusalResult(exitTmuxPaneMoved, "before_key", 0, 0, "pane_moved", nil)
		}
		return proto.PaneSendResult{Exit: 6}
	}
	if !r.sleep(120 * time.Millisecond) {
		return proto.PaneSendResult{Exit: 6}
	}
	if fc := r.checkFront(); fc.outcome != frontSame {
		if fc.paneMoved {
			return r.refusalResult(exitTmuxPaneMoved, "after_type", 0, 0, "pane_moved", nil)
		}
		return r.refusalResult(exitCheckFailedTyped, "after_type", 0, 0, "typed_check_failed", nil)
	}
	readBox := func() (rawPlain string, box []string, hasBox bool, chev byte, hasText bool) {
		raw, ok := r.readANSIScreen(true)
		if !ok {
			return "", nil, false, 0, false
		}
		ags := strings.TrimRight(string(raw), "\n")
		plain := panelSGRRe.ReplaceAllString(ags, "")
		b, hb := agyBoxWithCols(ags, r.agyPaneCols())
		if !hb {
			return plain, nil, false, 0, false
		}
		return plain, b, true, agyBoxChevron(b), agyBoxHasText(b)
	}
	plain, curBox, hasBox, chev, hasText := readBox()
	if r.paneMoved {
		return r.refusalResult(exitTmuxPaneMoved, "after_type", 0, 0, "pane_moved", nil)
	}
	if hasBox && (hasText || chev != '>') {
		if fc := r.checkFront(); fc.outcome != frontSame {
			if fc.paneMoved {
				return r.refusalResult(exitTmuxPaneMoved, "after_type", 0, 0, "pane_moved", nil)
			}
			return r.refusalResult(exitCheckFailedTyped, "after_type", 0, 0, "typed_check_failed", nil)
		}
		curHasAttach := agyBoxHasAttachments(curBox)
		curUp, curDown := agyBoxFoldedCounts(curBox)
		curFolded := curUp > 0 || curDown > 0
		if curHasAttach {
			return r.refusalResult(10, "after_type", 0, 0, "screen_changed", nil)
		}
		hasVimMarker := agyScreenHasVimModeFooter(plain)
		sameBox := strings.Join(curBox, "\n") == initBox
		if hasText {
			// Strict P0-8 guard: ONLY issue Esc + ggdG when an explicit Vim mode
			// marker is visible in the status footer below the box, curBox matches
			// initBox verbatim, and no attachments or folded lines exist. Any other
			// residual or changed draft stops sending keys immediately (Exit=11).
			if !hasVimMarker || !sameBox || chev != initChev || initFolded || curFolded {
				return r.refusalResult(11, "after_type", 0, 0, "cannot_clear", nil)
			}
			if err := sendKey("Escape", "esc", ""); err != nil {
				if r.paneMoved {
					return r.refusalResult(exitTmuxPaneMoved, "after_type", 0, 0, "pane_moved", nil)
				}
				return proto.PaneSendResult{Exit: 6}
			}
			if r.p.Mode == "tmux" {
				if _, fc := r.verifyTmuxOwnership(); fc.outcome != frontSame {
					if r.paneMoved {
						return r.refusalResult(exitTmuxPaneMoved, "after_type", 0, 0, "pane_moved", nil)
					}
					return proto.PaneSendResult{Exit: 6}
				}
				if err := r.tmuxSendKeysBatch(r.ctx, []string{"g", "g", "d", "G"}); err != nil {
					if r.paneMoved {
						return r.refusalResult(exitTmuxPaneMoved, "after_type", 0, 0, "pane_moved", nil)
					}
					return proto.PaneSendResult{Exit: 6}
				}
			} else {
				if err := r.herdrSendText(r.ctx, "ggdG"); err != nil {
					return proto.PaneSendResult{Exit: 6}
				}
			}
		} else if chev == '!' && initChev == '!' {
			if err := sendKey("BSpace", "", "\x7f"); err != nil {
				return proto.PaneSendResult{Exit: 6}
			}
		} else if chev == ':' && initChev == ':' {
			if err := sendKey("Escape", "esc", ""); err != nil {
				return proto.PaneSendResult{Exit: 6}
			}
		} else {
			return r.refusalResult(11, "after_type", 0, 0, "cannot_clear", nil)
		}
		if !r.sleep(120 * time.Millisecond) {
			return proto.PaneSendResult{Exit: 6}
		}
		if fc := r.checkFront(); fc.outcome != frontSame {
			if fc.paneMoved {
				return r.refusalResult(exitTmuxPaneMoved, "after_type", 0, 0, "pane_moved", nil)
			}
			return r.refusalResult(exitCheckFailedTyped, "after_type", 0, 0, "typed_check_failed", nil)
		}
		_, _, hasBox, chev, hasText = readBox()
		if r.paneMoved {
			return r.refusalResult(exitTmuxPaneMoved, "after_type", 0, 0, "pane_moved", nil)
		}
	}
	if !hasBox || chev != '>' || hasText {
		return r.refusalResult(11, "after_type", 0, 0, "cannot_clear", nil)
	}
	out, rc := r.readFinalScreen()
	return proto.PaneSendResult{Exit: rc, Out: out}
}

func (r *gatedRun) boxBefore() {
	if r.kind != "claude" || r.pg.cx || r.pg.oc != "" || r.ls.noenter {
		return
	}
	switch r.pg.gate {
	case "", "free", "enter", "idle":
	default:
		return
	}
	r.owner(false)
	if r.oVal != "main" {
		return
	}
	r.b0, _ = claudeBoxText(r.osStr)
	r.cc = true
	if r.b0 != "" && !r.ls.haspic && r.cmd1 != '!' {
		bs0 := claudeBoxSqueeze(r.b0)
		bsw := claudeBoxSqueeze(string(r.p.Text))
		if bs0 != "" && bs0 == bsw {
			r.b1 = r.b0
		}
	}
}

func (r *gatedRun) pasted() {
	if !r.cc || r.b1 != "" {
		return
	}
	for n := 0; n < gatedPastedIters; n++ {
		bx, ok := r.boxRead()
		if !ok {
			return
		}
		if bx != r.b0 {
			r.b1 = bx
			return
		}
		if !r.sleep(gatedPollStep) {
			return
		}
	}
}

func (r *gatedRun) gateEnter(retrying bool) (int, bool) {
	if r.kind == "claude" && !r.pg.cx && (r.pg.gate == "free" || r.pg.gate == "idle") && r.cmd1 == '/' && !r.paletteEscaped {
		// Re-read up to gatedPaletteOdd frames (50 ms apart) when the screen
		// looks unrecognized (oVal=="none" and not yet a palette), so a redraw
		// right after paste does not skip Escape and fall into exit 16.
		hadStatus := false
		isPalette := false
		for pre := 0; pre < gatedPaletteOdd; pre++ {
			if pre > 0 && !r.sleep(gatedPaletteStep) {
				return 6, false
			}
			if fc := r.checkFront(); fc.outcome != frontSame {
				if fc.paneMoved {
					return exitTmuxPaneMoved, false
				}
				if fc.outcome == frontUnknown {
					return exitCheckFailedTyped, false
				}
				return 16, false
			}
			r.waiting()
			if r.paneMoved {
				return exitTmuxPaneMoved, false
			}
			if r.checkFailed {
				return exitCheckFailedTyped, false
			}
			if r.pg.gate == "idle" {
				if r.st != "idle" && !(r.st == "waiting" && r.wf == "dialog open") {
					return 5, false
				}
			} else if r.st == "title-unread" || r.st == "waiting" {
				if !(r.st == "waiting" && r.wf == "dialog open") {
					return 5, false
				}
			}
			if r.st != "" {
				hadStatus = true
			} else if hadStatus {
				continue
			}
			r.owner(true)
			if r.paneMoved {
				return exitTmuxPaneMoved, false
			}
			if r.checkFailed {
				return exitCheckFailedTyped, false
			}
			if r.oVal != "none" {
				break
			}
			if r.osStr != "" && claudePalette(r.osStr) {
				isPalette = true
				break
			}
		}
		if isPalette {
			if r.p.Mode == "tmux" {
				if _, fc := r.verifyTmuxOwnership(); fc.outcome != frontSame {
					if fc.paneMoved {
						return exitTmuxPaneMoved, false
					}
					return exitCheckFailedTyped, false
				}
				if err := r.tmuxSendKey(r.ctx, "Escape"); err != nil {
					return 6, false
				}
			} else {
				if err := r.herdrSendKeys(r.ctx, []string{"esc"}); err != nil {
					return 6, false
				}
			}
			r.paletteEscaped = true
			if hadStatus {
				r.paletteHadStatus = true
			}
			// Poll up to ~2s (40 × 50ms) and at most 3s wall-clock until the
			// palette closes, focus returns to "main", and the input box still
			// holds our command. Never resend Escape; abort at once if it has
			// come to wait for an answer or another owner has the focus.
			odd := 0
			started := r.now()
			for n := 0; n < gatedPaletteIters && r.now().Sub(started) <= gatedPaletteTimeout; n++ {
				if !r.sleep(gatedPaletteStep) {
					return 6, false
				}
				if fc := r.checkFrontOnce(); fc.outcome != frontSame {
					r.recordFrontCheck(fc)
					if fc.paneMoved {
						return exitTmuxPaneMoved, false
					}
					if fc.outcome == frontChanged {
						return 16, false
					}
					// (Its session file may be read half written; owned() below
					// looks once more before anything is pressed.)
					if odd++; odd >= gatedPaletteOdd {
						return exitCheckFailedTyped, false
					}
					continue
				}
				r.recordFrontCheck(frontCheck{outcome: frontSame})
				r.waiting()
				if r.paneMoved {
					return exitTmuxPaneMoved, false
				}
				if r.checkFailed {
					return exitCheckFailedTyped, false
				}
				if r.st != "" {
					r.paletteHadStatus = true
				} else if r.paletteHadStatus {
					if odd++; odd >= gatedPaletteOdd {
						return 16, false
					}
					continue
				}
				if r.pg.gate == "idle" {
					if r.st != "idle" && !(r.st == "waiting" && r.wf == "dialog open") {
						return 5, false
					}
				} else if r.st == "title-unread" || r.st == "waiting" {
					if !(r.st == "waiting" && r.wf == "dialog open") {
						return 5, false
					}
				}
				r.owner(true)
				if r.paneMoved {
					return exitTmuxPaneMoved, false
				}
				if r.checkFailed {
					return exitCheckFailedTyped, false
				}
				if r.oVal == "main" {
					if !r.paletteBoxMatches() {
						if odd++; odd >= gatedPaletteOdd {
							return 16, false
						}
						continue
					}
					odd = 0
					if r.pg.gate == "idle" {
						if r.st == "idle" {
							break
						}
					} else if r.st != "waiting" {
						break
					}
					continue
				}
				if r.oVal != "none" {
					return 16, false
				}
				if r.osStr != "" && claudePalette(r.osStr) {
					odd = 0
					continue
				}
				if odd++; odd >= gatedPaletteOdd {
					break
				}
			}
		}
	}
	if r.pg.gate == "" {
		return 0, false
	}
	if r.pg.callGate {
		if fc := r.checkFront(); fc.outcome != frontSame {
			if fc.paneMoved {
				r.refusalReason = "pane_moved"
			} else if fc.outcome == frontUnknown {
				r.refusalReason = "typed_check_failed"
			} else {
				r.refusalReason = "agent_changed"
			}
			return exitPartialSent, false
		}
		rd, cur, exitCode, reason := r.verifyCallState(false)
		if exitCode != 0 {
			r.refusalReason = reason
			return exitPartialSent, false
		}
		if rd.Semantic != nil {
			r.curSem = rd.Semantic
		}
		if convo.ClassifyDialogKind(r.pg.callAgent, rd) != convo.V2DialogQuestion || !r.verifyCallStep(rd) {
			r.refusalReason = "menu_changed"
			return exitPartialSent, false
		}
		if r.pg.callAgent == "claude" && (rd.Semantic == nil || !convo.IsSemanticCursorOnOwnRow(rd.Semantic)) {
			r.refusalReason = "menu_changed"
			return exitPartialSent, false
		}
		if r.pg.callAgent == "codex" && r.pg.menuWant != "" {
			if verr := convo.VerifyDialogEnterTarget("codex", rd, r.pg.menuWant); verr != nil {
				r.refusalReason = "menu_changed"
				return exitPartialSent, false
			}
		}
		if !r.checkAndAdvanceCallCursor(cur, 1, true) {
			r.refusalReason = "log_rotated"
			return exitPartialSent, false
		}
		return 0, false
	}
	isAgyPostPaste := r.pg.agy != "" && r.pg.agy != "present" && !r.ls.isKeys && len(r.p.Text) > 0
	if isAgyPostPaste {
		if fc := r.checkFront(); fc.outcome != frontSame {
			if fc.paneMoved {
				return exitTmuxPaneMoved, false
			}
			return exitCheckFailedTyped, false
		}
	}
	r.waiting()
	if r.paneMoved {
		return exitTmuxPaneMoved, false
	}
	if r.checkFailed {
		return exitCheckFailedTyped, false
	}
	switch {
	case r.pg.gate == "free" || r.pg.gate == "enter" || strings.HasPrefix(r.pg.gate, "screen:"):
		if r.st == "waiting" {
			if isAgyPostPaste {
				switch agyPostPasteWaitState(r.agyRaw, r.agyCols) {
				case "waiting":
					return 5, false
				case "dialog", "survey":
					return exitCheckFailedTyped, false
				}
			} else {
				return 5, false
			}
		}
		if r.st == "title-unread" {
			if !(isAgyPostPaste && r.agyCapOK && r.agyRaw == "") {
				return 5, false
			}
		}
	case r.pg.gate == "idle":
		if r.st != "idle" {
			return 5, false
		}
	case strings.HasPrefix(r.pg.gate, "reply:") || strings.HasPrefix(r.pg.gate, "replycd:"):
		if r.st != "waiting" {
			return 5, false
		}
	}
	// Antigravity CLI post-paste safety invariants: before pressing Enter or
	// Alt+M after pasting, verify only the hard safety invariants (foreground
	// process unchanged, live PromptModel box on col-0 ">", and non-empty
	// draft/fold/attachment content — retrying briefly while the ">" box is
	// still empty waiting for paste render or the screen is transiently blank /
	// mid-redraw, while failing closed immediately on approvals, pickers,
	// surveys, or non-">" mode flips). Never reverse-render wantText.
	if isAgyPostPaste {
		const (
			agyPostPasteMaxTries = 20 // 20 * 50ms = 1.0s post-paste render window
			agyPostPasteMaxOdd   = 6  // 6 * 50ms = 300ms transient blank/mid-redraw window
		)
		matched := len(r.agyBoxSlice) > 0 && r.agyChev == '>' && agyPostPasteHasDraft(r.agyBoxSlice)
		if !matched && len(r.agyBoxSlice) > 0 && r.agyChev != '>' {
			return exitCheckFailedTyped, false
		}
		odd := 0
		for tries := 0; !matched && tries < agyPostPasteMaxTries; tries++ {
			if (r.st == "title-unread" && r.agyCapOK && r.agyRaw == "") || r.st == "waiting" {
				if odd >= agyPostPasteMaxOdd {
					break
				}
				odd++
			} else if len(r.agyBoxSlice) > 0 && r.agyChev == '>' {
				odd = 0
			} else {
				break
			}
			if !r.sleep(gatedPaletteStep) {
				return exitCheckFailedTyped, false
			}
			if fc := r.checkFront(); fc.outcome != frontSame {
				if fc.paneMoved {
					return exitTmuxPaneMoved, false
				}
				return exitCheckFailedTyped, false
			}
			r.waiting()
			if r.paneMoved {
				return exitTmuxPaneMoved, false
			}
			if r.checkFailed {
				return exitCheckFailedTyped, false
			}
			if r.st == "waiting" {
				switch agyPostPasteWaitState(r.agyRaw, r.agyCols) {
				case "waiting":
					return 5, false
				case "dialog", "survey":
					return exitCheckFailedTyped, false
				}
			} else if r.st == "title-unread" && !(r.agyCapOK && r.agyRaw == "") {
				return 5, false
			}
			if len(r.agyBoxSlice) > 0 && r.agyChev != '>' {
				return exitCheckFailedTyped, false
			}
			matched = len(r.agyBoxSlice) > 0 && r.agyChev == '>' && agyPostPasteHasDraft(r.agyBoxSlice)
		}
		if r.st == "title-unread" {
			return 5, false
		}
		if !matched {
			return exitCheckFailedTyped, false
		}
	}
	if r.paletteEscaped && r.paletteHadStatus && r.st == "" {
		return 16, false
	}
	if code := r.owned(true, true); code != 0 {
		return code, false
	}
	if retrying && r.b1 != "" && !r.paletteEscaped {
		// Re-check fresh input box contents before resending Enter so a delayed
		// first Enter (possibly followed by new user input) never gets submitted
		// by a second Enter.
		bx, ok := claudeBoxTextFor(r.osStr, r.cmd1 == '!')
		if !ok {
			return 16, false
		}
		if bx != r.b1 {
			return 0, true
		}
	}
	if r.paletteEscaped && !r.paletteBoxMatches() {
		if retrying {
			if bx, ok := claudeBoxText(r.osStr); ok && bx != r.b1 {
				return 0, true
			}
		}
		return 16, false
	}
	return 0, false
}

func (r *gatedRun) taken() int {
	if r.cc && r.b1 == "" {
		for n := 0; n < gatedTakenWaitIter; n++ {
			if !r.sleep(gatedPollStep) {
				return 6
			}
			bx, ok := r.boxRead()
			if !ok {
				if r.paneMoved {
					return exitTmuxPaneMoved
				}
				return 0
			}
			if bx != r.b0 {
				r.b1 = bx
				break
			}
		}
	}
	if r.b1 == "" {
		return 0
	}
	for k := 1; k <= 2; k++ {
		for n := 0; n < gatedTakenChkIter; n++ {
			if !r.sleep(gatedPollStep) {
				return 6
			}
			bx, ok := r.boxRead()
			if !ok {
				if r.paneMoved {
					return exitTmuxPaneMoved
				}
				return 0
			}
			if bx != r.b1 {
				if r.ls.haspic && claudeImageTagRe.MatchString(bx) {
					r.b1 = bx
					continue
				}
				return 0
			}
		}
		if k == 2 {
			return 18
		}
		if code, alreadyTaken := r.gateEnter(true); code != 0 {
			return code
		} else if alreadyTaken {
			return 0
		}
		if r.p.Mode == "tmux" {
			if _, fc := r.verifyTmuxOwnership(); fc.outcome != frontSame {
				if fc.paneMoved {
					return exitTmuxPaneMoved
				}
				return exitCheckFailedTyped
			}
			if err := r.tmuxSendKey(r.ctx, "Enter"); err != nil {
				return 18
			}
		} else {
			if err := r.herdrSendKeys(r.ctx, []string{"enter"}); err != nil {
				return 18
			}
		}
	}
	return 0
}

func (r *gatedRun) takenResult(code int) proto.PaneSendResult {
	switch code {
	case exitCheckFailedTyped, exitTmuxPaneMoved, 5, 13, 14, 15, 16, 19:
		return r.refusalResult(exitCheckFailedTyped, "after_enter", 0, 0, "typed_check_failed", nil)
	default:
		return proto.PaneSendResult{Exit: code}
	}
}

// afterEnterRead words the last screen read once Enter has gone out: unread, or
// the pane moved away, the message may have been submitted all the same.
func afterEnterRead(rc int) (exit int, stage string) {
	if rc == 8 || rc == exitTmuxPaneMoved {
		return 8, "after_enter"
	}
	return rc, ""
}

func (r *gatedRun) nextBufName() string {
	return fmt.Sprintf("corral-send-%d-%d", os.Getpid(), r.ps.bufSeq.Add(1))
}

func (r *gatedRun) keyStepRefusal(code int, stage string, keyIndex, keysSent int) proto.PaneSendResult {
	reason := exitCodeToRefusalReason(code)
	if keysSent > 0 {
		return r.refusalResult(exitPartialSent, stage, keyIndex, keysSent, reason, nil)
	}
	return r.refusalResult(code, stage, keyIndex, 0, reason, nil)
}

func (r *gatedRun) isReplyGate() bool {
	return strings.HasPrefix(r.pg.gate, "reply:") || strings.HasPrefix(r.pg.gate, "replycd:")
}

func (r *gatedRun) replyAgentKind() string {
	if r.pg.cx {
		return "codex"
	}
	if r.pg.ocreply {
		return "opencode"
	}
	if r.pg.agyreply {
		return "agy"
	}
	return "claude"
}

func (r *gatedRun) validateReplyKeys() bool {
	hasDigit := false
	for _, k := range r.p.Keys {
		if len(k) == 1 && k[0] >= '0' && k[0] <= '9' {
			hasDigit = true
			break
		}
	}
	if hasDigit {
		if len(r.p.Keys) != 1 || len(r.p.Keys[0]) != 1 || r.p.Keys[0][0] < '1' || r.p.Keys[0][0] > '9' {
			return false
		}
	}
	hasClear := false
	for _, k := range r.p.Keys {
		if k == "C-e" || k == "ctrl+e" || k == "C-u" || k == "ctrl+u" {
			hasClear = true
			break
		}
	}
	if hasClear {
		switch len(r.p.Keys) {
		case 1:
			if r.p.Keys[0] != "C-u" && r.p.Keys[0] != "ctrl+u" {
				return false
			}
		case 2:
			if (r.p.Keys[0] != "C-e" && r.p.Keys[0] != "ctrl+e") || (r.p.Keys[1] != "C-u" && r.p.Keys[1] != "ctrl+u") {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func (r *gatedRun) replyCheckDigit(digit string) int {
	if fc := r.checkFront(); fc.outcome != frontSame {
		if fc.paneMoved {
			return exitTmuxPaneMoved
		}
		if fc.outcome == frontUnknown {
			return exitCheckFailed
		}
		return 3
	}
	raw, ok := r.readPlainScreen(r.pg.agyreply || r.kind == "agy")
	if !ok {
		if r.paneMoved {
			return exitTmuxPaneMoved
		}
		if r.checkFailed {
			return exitCheckFailed
		}
		return 21
	}
	if len(raw) == 0 {
		return 21
	}
	if strings.HasPrefix(r.pg.gate, "replycd:") {
		if matched, _ := matchesReplyCD(raw, r.pg.gate); !matched {
			return 10
		}
	} else {
		if steadyDigest(raw) != strings.TrimPrefix(r.pg.gate, "reply:") {
			return 20
		}
	}
	menu, mok := convo.ParseChoiceMenuFor(r.replyAgentKind(), string(raw))
	if !mok || menu.Kind == "agy_ask_writein" {
		return 21
	}
	wantNum, err := strconv.Atoi(digit)
	if err != nil {
		return 21
	}
	found := false
	for _, opt := range menu.Options {
		if opt.Number == wantNum {
			found = true
			break
		}
	}
	if !found {
		return 21
	}
	return 0
}

func (r *gatedRun) replyCheckSame() int {
	raw, ok := r.readPlainScreen(r.pg.agyreply || r.kind == "agy")
	if !ok || len(raw) == 0 {
		if r.paneMoved {
			return exitTmuxPaneMoved
		}
		if r.checkFailed {
			return exitCheckFailed
		}
		return 10
	}
	if strings.HasPrefix(r.pg.gate, "replycd:") {
		if matched, _ := matchesReplyCD(raw, r.pg.gate); !matched {
			return 10
		}
		return 0
	}
	if steadyDigest(raw) != strings.TrimPrefix(r.pg.gate, "reply:") {
		return 10
	}
	return 0
}

func (r *gatedRun) runReplyKeys(sendOne func(context.Context, string) error) proto.PaneSendResult {
	if fc := r.checkFront(); fc.outcome != frontSame {
		return r.frontRefusalResult(fc, "pre_submit", 0, 0, nil)
	}
	if !r.validateReplyKeys() {
		return r.refusalResult(21, "pre_submit", 0, 0, "menu_unreadable", nil)
	}
	enterIdx := -1
	for i, k := range r.p.Keys {
		if strings.EqualFold(k, "enter") {
			enterIdx = i
			break
		}
	}
	isDigit := convo.IsMenuDigitKeys(r.p.Keys)
	if r.pg.menuWant != "" && (enterIdx >= 0 || isDigit) {
		agentKind := r.replyAgentKind()
		keysSent := 0
		moved := false
		if enterIdx > 0 {
			for idx, k := range r.p.Keys[:enterIdx] {
				if k == "pause" {
					if !r.sleep(gatedKeyPause) {
						return r.keyStepRefusal(6, "before_key", idx+1, keysSent)
					}
					continue
				}
				if r.p.Mode == "tmux" {
					if _, fc := r.verifyTmuxOwnership(); fc.outcome != frontSame {
						return r.frontRefusalResult(fc, "before_key", idx+1, keysSent, nil)
					}
				}
				if err := sendOne(r.ctx, k); err != nil {
					return r.keyStepRefusal(6, "before_key", idx+1, keysSent)
				}
				keysSent++
				moved = true
			}
		}
		var verifyExit int
		readLiveScreen := func(_ context.Context) (string, error) {
			if fc := r.checkFront(); fc.outcome != frontSame {
				if fc.paneMoved {
					verifyExit = exitTmuxPaneMoved
				} else if fc.outcome == frontUnknown {
					verifyExit = exitCheckFailed
				} else {
					verifyExit = 3
				}
				return "", errors.New("front_changed")
			}
			var raw []byte
			var ok bool
			if agentKind == "opencode" {
				raw, ok = r.readANSIScreen(false)
			} else {
				raw, ok = r.readPlainScreen(agentKind == "agy")
			}
			if !ok {
				if r.paneMoved {
					verifyExit = exitTmuxPaneMoved
				} else if r.checkFailed {
					verifyExit = exitCheckFailed
				} else {
					verifyExit = 21
				}
				return "", convo.ErrMenuUnreadable
			}
			if !moved {
				if strings.HasPrefix(r.pg.gate, "replycd:") {
					if matched, _ := matchesReplyCD(raw, r.pg.gate); !matched {
						verifyExit = 10
						return "", errors.New("screen_changed")
					}
				} else if agentKind != "opencode" && steadyDigest(raw) != strings.TrimPrefix(r.pg.gate, "reply:") {
					verifyExit = 10
					return "", errors.New("screen_changed")
				}
			}
			return string(raw), nil
		}
		finalKeys := r.p.Keys
		if enterIdx >= 0 {
			finalKeys = r.p.Keys[enterIdx:]
		}
		sendFinalKeys := func(pctx context.Context) error {
			for _, k := range finalKeys {
				if k == "pause" {
					if !r.sleep(gatedKeyPause) {
						verifyExit = 6
						return errors.New("canceled")
					}
					continue
				}
				if r.p.Mode == "tmux" {
					if _, fc := r.verifyTmuxOwnership(); fc.outcome != frontSame {
						if fc.paneMoved {
							verifyExit = exitTmuxPaneMoved
						} else if fc.outcome == frontUnknown {
							verifyExit = exitCheckFailed
						} else {
							verifyExit = 3
						}
						return errors.New("front_changed")
					}
				}
				if err := sendOne(pctx, k); err != nil {
					verifyExit = 6
					return err
				}
				keysSent++
			}
			return nil
		}
		var menuErr error
		stage := "before_enter"
		if enterIdx >= 0 {
			menuErr = convo.PressMenuEnterFor(r.ctx, agentKind, r.initialReplyScreen, r.pg.menuWant, moved, readLiveScreen, sendFinalKeys)
		} else {
			stage = "before_key"
			menuErr = convo.PressMenuDigitFor(r.ctx, agentKind, r.initialReplyScreen, r.p.Keys, r.pg.menuWant, readLiveScreen, sendFinalKeys)
		}
		if menuErr != nil {
			code := verifyExit
			if code == 0 {
				if errors.Is(menuErr, convo.ErrMenuChanged) {
					code = 20
				} else {
					code = 21
				}
			}
			return r.keyStepRefusal(code, stage, keysSent+1, keysSent)
		}
		out, rc := r.readFinalScreen()
		finalStage := ""
		if enterIdx >= 0 {
			rc, finalStage = afterEnterRead(rc)
		}
		return proto.PaneSendResult{Exit: rc, Stage: finalStage, Out: out, KeysSent: keysSent}
	}

	keysSent := 0
	enterSent := false
	moved := false
	for idx, k := range r.p.Keys {
		if k == "pause" {
			if !r.sleep(gatedKeyPause) {
				return r.keyStepRefusal(6, "before_key", idx+1, keysSent)
			}
			continue
		}
		if len(k) == 1 && k[0] >= '1' && k[0] <= '9' {
			if code := r.replyCheckDigit(k); code != 0 {
				return r.keyStepRefusal(code, "before_key", idx+1, keysSent)
			}
		}
		if moved && (k == "C-u" || k == "ctrl+u") {
			if code := r.replyCheckSame(); code != 0 {
				return r.keyStepRefusal(code, "before_key", idx+1, keysSent)
			}
		}
		if r.p.Mode == "tmux" {
			if _, fc := r.verifyTmuxOwnership(); fc.outcome != frontSame {
				return r.frontRefusalResult(fc, "before_key", idx+1, keysSent, nil)
			}
		}
		if err := sendOne(r.ctx, k); err != nil {
			return r.keyStepRefusal(6, "before_key", idx+1, keysSent)
		}
		keysSent++
		moved = true
		if strings.EqualFold(k, "enter") {
			enterSent = true
		}
	}
	out, rc := r.readFinalScreen()
	stage := ""
	if enterSent {
		rc, stage = afterEnterRead(rc)
	}
	return proto.PaneSendResult{Exit: rc, Stage: stage, Out: out, KeysSent: keysSent}
}

func (r *gatedRun) runTmux() proto.PaneSendResult {
	if _, fc := r.verifyTmuxOwnership(); fc.outcome != frontSame {
		return r.frontRefusalResult(fc, "pre_submit", 0, 0, nil)
	}

	if r.ls.isKeys {
		if len(r.p.Keys) == 1 && r.p.Keys[0] == "agy_clear_draft" {
			return r.agyClearDraft()
		}
		if (r.pg.gate == "amode" || r.pg.gate == "abox") && agyKeysHasEnter(r.p.Keys) && r.agyChev != '>' {
			return proto.PaneSendResult{Exit: 11}
		}
		if r.pg.callGate {
			return r.runCallKeys(func(ctx context.Context, k string) error {
				return r.tmuxSendKey(ctx, k)
			})
		}
		if r.isReplyGate() {
			return r.runReplyKeys(func(ctx context.Context, k string) error {
				return r.tmuxSendKey(ctx, k)
			})
		}
		if fc := r.checkFront(); fc.outcome != frontSame {
			return r.frontRefusalResult(fc, "pre_submit", 0, 0, nil)
		}
		keysSent := 0
		enterSent := false
		for idx, k := range r.p.Keys {
			if k == "pause" {
				if !r.sleep(gatedKeyPause) {
					return r.keyStepRefusal(6, "before_key", idx+1, keysSent)
				}
				continue
			}
			if _, fc := r.verifyTmuxOwnership(); fc.outcome != frontSame {
				return r.frontRefusalResult(fc, "before_key", idx+1, keysSent, nil)
			}
			if err := r.tmuxSendKey(r.ctx, k); err != nil {
				return r.keyStepRefusal(6, "before_key", idx+1, keysSent)
			}
			keysSent++
			if strings.EqualFold(k, "enter") {
				enterSent = true
			}
		}
		out, rc := r.readFinalScreen()
		stage := ""
		if enterSent {
			rc, stage = afterEnterRead(rc)
		}
		return proto.PaneSendResult{Exit: rc, Stage: stage, Out: out, KeysSent: keysSent}
	}

	bufName := r.nextBufName()
	bufLoaded := false
	defer func() {
		if bufLoaded {
			delCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = r.tmux.DeleteBuffer(delCtx, r.actionCap, bufName)
			cancel()
		}
	}()

	if len(r.partBytes) > 0 {
		if fc := r.checkFront(); fc.outcome != frontSame {
			return r.frontRefusalResult(fc, "pre_submit", 0, 0, nil)
		}
		if r.pg.callGate {
			rd, cur, exitCode, reason := r.verifyCallState(false)
			if exitCode != 0 {
				return r.refusalResult(exitCode, "pre_submit", 0, 0, reason, r.curSem)
			}
			if rd.Semantic != nil {
				r.curSem = rd.Semantic
			}
			if !r.verifyCallStep(rd) {
				return r.refusalResult(20, "pre_submit", 0, 0, "menu_changed", r.curSem)
			}
			if !r.ls.noenter {
				if convo.ClassifyDialogKind(r.pg.callAgent, rd) != convo.V2DialogQuestion {
					return r.refusalResult(21, "pre_submit", 0, 0, "menu_unreadable", r.curSem)
				}
				if r.pg.callAgent == "claude" && (rd.Semantic == nil || !convo.IsSemanticCursorOnOwnRow(rd.Semantic)) {
					return r.refusalResult(20, "pre_submit", 0, 0, "menu_changed", r.curSem)
				}
				if r.pg.callAgent == "codex" && r.pg.menuWant != "" {
					if verr := convo.VerifyDialogEnterTarget("codex", rd, r.pg.menuWant); verr != nil {
						return r.refusalResult(20, "pre_submit", 0, 0, "menu_changed", r.curSem)
					}
				}
			}
			r.callLogCursor = cur
		}
		if code := r.agyRecoverMode(); code != 0 {
			if code == exitTmuxPaneMoved {
				return r.refusalResult(exitTmuxPaneMoved, "pre_submit", 0, 0, "pane_moved", nil)
			}
			if code == exitCheckFailedTyped {
				return r.refusalResult(exitCheckFailedTyped, "after_type", 0, 0, "typed_check_failed", nil)
			}
			return proto.PaneSendResult{Exit: code}
		}
		for i, part := range r.partBytes {
			stage := "pre_submit"
			if i > 0 {
				stage = "after_type"
			}
			if _, fc := r.verifyTmuxOwnership(); fc.outcome != frontSame {
				return r.frontRefusalResult(fc, stage, 0, 0, nil)
			}
			if err := r.tmux.LoadBuffer(r.ctx, r.actionCap, bufName, part); err != nil {
				if r.wroteToTerminal {
					return proto.PaneSendResult{Exit: 6}
				}
				return proto.PaneSendResult{Exit: 4}
			}
			bufLoaded = true
			if _, fc := r.verifyTmuxOwnership(); fc.outcome != frontSame {
				return r.frontRefusalResult(fc, stage, 0, 0, nil)
			}
			if err := r.tmuxPasteBuffer(r.ctx, bufName); err != nil {
				return proto.PaneSendResult{Exit: 6}
			}
			bufLoaded = false
			if !r.sleep(gatedPastePause) {
				return proto.PaneSendResult{Exit: 6}
			}
		}
	} else {
		if err := r.tmux.LoadBuffer(r.ctx, r.actionCap, bufName, r.p.Text); err != nil {
			return proto.PaneSendResult{Exit: 4}
		}
		bufLoaded = true
		if fc := r.checkFront(); fc.outcome != frontSame {
			return r.frontRefusalResult(fc, "pre_submit", 0, 0, nil)
		}
		if r.pg.callGate {
			rd, cur, exitCode, reason := r.verifyCallState(false)
			if exitCode != 0 {
				return r.refusalResult(exitCode, "pre_submit", 0, 0, reason, r.curSem)
			}
			if rd.Semantic != nil {
				r.curSem = rd.Semantic
			}
			if !r.verifyCallStep(rd) {
				return r.refusalResult(20, "pre_submit", 0, 0, "menu_changed", r.curSem)
			}
			if !r.ls.noenter {
				if convo.ClassifyDialogKind(r.pg.callAgent, rd) != convo.V2DialogQuestion {
					return r.refusalResult(21, "pre_submit", 0, 0, "menu_unreadable", r.curSem)
				}
				if r.pg.callAgent == "claude" && (rd.Semantic == nil || !convo.IsSemanticCursorOnOwnRow(rd.Semantic)) {
					return r.refusalResult(20, "pre_submit", 0, 0, "menu_changed", r.curSem)
				}
				if r.pg.callAgent == "codex" && r.pg.menuWant != "" {
					if verr := convo.VerifyDialogEnterTarget("codex", rd, r.pg.menuWant); verr != nil {
						return r.refusalResult(20, "pre_submit", 0, 0, "menu_changed", r.curSem)
					}
				}
			}
			r.callLogCursor = cur
		}
		if code := r.agyRecoverMode(); code != 0 {
			if code == exitTmuxPaneMoved {
				return r.refusalResult(exitTmuxPaneMoved, "pre_submit", 0, 0, "pane_moved", nil)
			}
			if code == exitCheckFailedTyped {
				return r.refusalResult(exitCheckFailedTyped, "after_type", 0, 0, "typed_check_failed", nil)
			}
			return proto.PaneSendResult{Exit: code}
		}
		r.boxBefore()
		if r.paneMoved {
			return r.refusalResult(exitTmuxPaneMoved, "pre_submit", 0, 0, "pane_moved", nil)
		}
		if r.checkFailed {
			return r.refusalResult(exitCheckFailed, "pre_submit", 0, 0, "check_failed", nil)
		}
		if _, fc := r.verifyTmuxOwnership(); fc.outcome != frontSame {
			return r.frontRefusalResult(fc, "pre_submit", 0, 0, nil)
		}
		if err := r.tmuxPasteBuffer(r.ctx, bufName); err != nil {
			return proto.PaneSendResult{Exit: 6}
		}
		bufLoaded = false
		if !r.sleep(gatedPastePause) {
			return proto.PaneSendResult{Exit: 6}
		}
	}

	if r.ls.noenter {
		out, rc := r.readFinalScreen()
		return proto.PaneSendResult{Exit: rc, Out: out, LogCursor: r.callLogCursor}
	}

	r.pasted()
	if r.paneMoved {
		if r.pg.callGate {
			return r.refusalResult(exitPartialSent, "after_type", 0, 1, "pane_moved", r.curSem)
		}
		return r.refusalResult(exitTmuxPaneMoved, "after_type", 0, 0, "pane_moved", nil)
	}
	if r.checkFailed {
		if r.pg.callGate {
			return r.refusalResult(exitPartialSent, "after_type", 0, 1, "typed_check_failed", r.curSem)
		}
		return r.refusalResult(exitCheckFailedTyped, "after_type", 0, 0, "typed_check_failed", nil)
	}
	if code, _ := r.gateEnter(false); code != 0 {
		if code == exitCheckFailedTyped {
			return r.refusalResult(code, "after_type", 0, 0, "typed_check_failed", nil)
		}
		if code == exitPartialSent {
			return r.refusalResult(exitPartialSent, "before_enter", 0, 1, r.refusalReason, r.curSem)
		}
		return proto.PaneSendResult{Exit: code}
	}

	if _, fc := r.verifyTmuxOwnership(); fc.outcome != frontSame {
		ks := 0
		if r.pg.callGate {
			ks = 1
		}
		return r.frontRefusalResult(fc, "before_enter", 0, ks, r.curSem)
	}
	submitKey := "Enter"
	if r.ls.tabsend {
		submitKey = "Tab"
	} else if r.ls.altmsend {
		submitKey = "M-m"
	}
	if err := r.tmuxSendKey(r.ctx, submitKey); err != nil {
		return proto.PaneSendResult{Exit: 5}
	}

	if code := r.taken(); code != 0 {
		return r.takenResult(code)
	}
	out, rc := r.readFinalScreen()
	rc, stage := afterEnterRead(rc)
	return proto.PaneSendResult{Exit: rc, Stage: stage, Out: out, LogCursor: r.callLogCursor}
}

func (r *gatedRun) runHerdr() proto.PaneSendResult {
	if r.ls.isKeys {
		if len(r.p.Keys) == 1 && r.p.Keys[0] == "agy_clear_draft" {
			return r.agyClearDraft()
		}
		if (r.pg.gate == "amode" || r.pg.gate == "abox") && agyKeysHasEnter(r.p.Keys) && r.agyChev != '>' {
			return proto.PaneSendResult{Exit: 11}
		}
		if r.pg.callGate {
			return r.runCallKeys(func(ctx context.Context, k string) error {
				if k == "shift+tab" {
					return r.herdrSendText(ctx, "\x1b[Z")
				}
				return r.herdrSendKeys(ctx, []string{k})
			})
		}
		if r.isReplyGate() {
			return r.runReplyKeys(func(ctx context.Context, k string) error {
				if k == "shift+tab" {
					return r.herdrSendText(ctx, "\x1b[Z")
				}
				return r.herdrSendKeys(ctx, []string{k})
			})
		}
		if fc := r.checkFront(); fc.outcome != frontSame {
			return r.frontRefusalResult(fc, "pre_submit", 0, 0, nil)
		}
		keysSent := 0
		enterSent := false
		for idx, k := range r.p.Keys {
			if k == "pause" {
				if !r.sleep(gatedKeyPause) {
					return r.keyStepRefusal(6, "before_key", idx+1, keysSent)
				}
				continue
			}
			if k == "shift+tab" {
				if err := r.herdrSendText(r.ctx, "\x1b[Z"); err != nil {
					return r.keyStepRefusal(6, "before_key", idx+1, keysSent)
				}
			} else if k == "alt+enter" {
				if err := r.herdrSendKeys(r.ctx, []string{"alt+enter"}); err != nil {
					// Fallback to ESC+CR ONLY when herdr explicitly rejected the key name
					// before execution (unsupported/invalid key); transport/timeout/unknown
					// errors are uncertain and MUST NOT resend.
					if !isHerdrUnsupportedKeyErr(err) {
						return r.keyStepRefusal(6, "before_key", idx+1, keysSent)
					}
					if fc := r.checkFront(); fc.outcome != frontSame {
						return r.frontRefusalResult(fc, "before_key", idx+1, keysSent, nil)
					}
					if err2 := r.herdrSendText(r.ctx, "\x1b\r"); err2 != nil {
						return r.keyStepRefusal(6, "before_key", idx+1, keysSent)
					}
				}
			} else if k == "alt+m" {
				if err := r.herdrSendKeys(r.ctx, []string{"alt+m"}); err != nil {
					// Fallback to ESC+m ONLY when herdr explicitly rejected the key name
					// before execution, checkFront() passes, AND live screen re-check
					// still satisfies the gate (non-paused queue still present, empty ">",
					// no approval/panel). Never resend on timeout or uncertain error.
					if !isHerdrUnsupportedKeyErr(err) {
						return r.keyStepRefusal(6, "before_key", idx+1, keysSent)
					}
					if fc := r.checkFront(); fc.outcome != frontSame {
						return r.frontRefusalResult(fc, "before_key", idx+1, keysSent, nil)
					}
					if r.pg.agy != "" {
						r.waiting()
						if r.paneMoved {
							return r.refusalResult(exitTmuxPaneMoved, "before_key", idx+1, keysSent, "pane_moved", nil)
						}
						if r.checkFailed {
							return r.refusalResult(exitCheckFailed, "before_key", idx+1, keysSent, "check_failed", nil)
						}
						if r.pg.gate == "asendnow" {
							if r.st == "waiting" {
								return r.keyStepRefusal(9, "before_key", idx+1, keysSent)
							}
							if r.st == "title-unread" {
								return r.keyStepRefusal(11, "before_key", idx+1, keysSent)
							}
							if r.st != "idle" {
								return r.keyStepRefusal(10, "before_key", idx+1, keysSent)
							}
						} else if r.st == "waiting" || r.st == "title-unread" {
							return r.keyStepRefusal(9, "before_key", idx+1, keysSent)
						}
					}
					if err2 := r.herdrSendText(r.ctx, "\x1bm"); err2 != nil {
						return r.keyStepRefusal(6, "before_key", idx+1, keysSent)
					}
				}
			} else {
				if err := r.herdrSendKeys(r.ctx, []string{k}); err != nil {
					return r.keyStepRefusal(6, "before_key", idx+1, keysSent)
				}
			}
			keysSent++
			if strings.EqualFold(k, "enter") {
				enterSent = true
			}
		}
		out, rc := r.readFinalScreen()
		stage := ""
		if enterSent {
			rc, stage = afterEnterRead(rc)
		}
		return proto.PaneSendResult{Exit: rc, Stage: stage, Out: out, KeysSent: keysSent}
	}

	if len(r.partBytes) > 0 {
		if fc := r.checkFront(); fc.outcome != frontSame {
			return r.frontRefusalResult(fc, "pre_submit", 0, 0, nil)
		}
		if r.pg.callGate {
			rd, cur, exitCode, reason := r.verifyCallState(false)
			if exitCode != 0 {
				return r.refusalResult(exitCode, "pre_submit", 0, 0, reason, r.curSem)
			}
			if rd.Semantic != nil {
				r.curSem = rd.Semantic
			}
			if !r.verifyCallStep(rd) {
				return r.refusalResult(20, "pre_submit", 0, 0, "menu_changed", r.curSem)
			}
			if !r.ls.noenter {
				if convo.ClassifyDialogKind(r.pg.callAgent, rd) != convo.V2DialogQuestion {
					return r.refusalResult(21, "pre_submit", 0, 0, "menu_unreadable", r.curSem)
				}
				if r.pg.callAgent == "claude" && (rd.Semantic == nil || !convo.IsSemanticCursorOnOwnRow(rd.Semantic)) {
					return r.refusalResult(20, "pre_submit", 0, 0, "menu_changed", r.curSem)
				}
				if r.pg.callAgent == "codex" && r.pg.menuWant != "" {
					if verr := convo.VerifyDialogEnterTarget("codex", rd, r.pg.menuWant); verr != nil {
						return r.refusalResult(20, "pre_submit", 0, 0, "menu_changed", r.curSem)
					}
				}
			}
			r.callLogCursor = cur
		}
		if code := r.agyRecoverMode(); code != 0 {
			if code == exitCheckFailedTyped {
				return r.refusalResult(exitCheckFailedTyped, "after_type", 0, 0, "typed_check_failed", nil)
			}
			return proto.PaneSendResult{Exit: code}
		}
		for _, part := range r.partBytes {
			payload := "\x1b[200~" + string(part) + "\x1b[201~"
			if err := r.herdrSendText(r.ctx, payload); err != nil {
				return proto.PaneSendResult{Exit: 6}
			}
			if !r.sleep(gatedPastePause) {
				return proto.PaneSendResult{Exit: 6}
			}
		}
	} else {
		if fc := r.checkFront(); fc.outcome != frontSame {
			return r.frontRefusalResult(fc, "pre_submit", 0, 0, nil)
		}
		if r.pg.callGate {
			rd, cur, exitCode, reason := r.verifyCallState(false)
			if exitCode != 0 {
				return r.refusalResult(exitCode, "pre_submit", 0, 0, reason, r.curSem)
			}
			if rd.Semantic != nil {
				r.curSem = rd.Semantic
			}
			if !r.verifyCallStep(rd) {
				return r.refusalResult(20, "pre_submit", 0, 0, "menu_changed", r.curSem)
			}
			if !r.ls.noenter {
				if convo.ClassifyDialogKind(r.pg.callAgent, rd) != convo.V2DialogQuestion {
					return r.refusalResult(21, "pre_submit", 0, 0, "menu_unreadable", r.curSem)
				}
				if r.pg.callAgent == "claude" && (rd.Semantic == nil || !convo.IsSemanticCursorOnOwnRow(rd.Semantic)) {
					return r.refusalResult(20, "pre_submit", 0, 0, "menu_changed", r.curSem)
				}
				if r.pg.callAgent == "codex" && r.pg.menuWant != "" {
					if verr := convo.VerifyDialogEnterTarget("codex", rd, r.pg.menuWant); verr != nil {
						return r.refusalResult(20, "pre_submit", 0, 0, "menu_changed", r.curSem)
					}
				}
			}
			r.callLogCursor = cur
		}
		if code := r.agyRecoverMode(); code != 0 {
			if code == exitCheckFailedTyped {
				return r.refusalResult(exitCheckFailedTyped, "after_type", 0, 0, "typed_check_failed", nil)
			}
			return proto.PaneSendResult{Exit: code}
		}
		r.boxBefore()
		if r.checkFailed {
			return r.refusalResult(exitCheckFailed, "pre_submit", 0, 0, "check_failed", nil)
		}
		payload := "\x1b[200~" + string(r.p.Text) + "\x1b[201~"
		if err := r.herdrSendText(r.ctx, payload); err != nil {
			return proto.PaneSendResult{Exit: 6}
		}
		if !r.sleep(gatedPastePause) {
			return proto.PaneSendResult{Exit: 6}
		}
	}

	if r.ls.noenter {
		out, rc := r.readFinalScreen()
		return proto.PaneSendResult{Exit: rc, Out: out, LogCursor: r.callLogCursor}
	}

	r.pasted()
	if r.checkFailed {
		if r.pg.callGate {
			return r.refusalResult(exitPartialSent, "after_type", 0, 1, "typed_check_failed", r.curSem)
		}
		return r.refusalResult(exitCheckFailedTyped, "after_type", 0, 0, "typed_check_failed", nil)
	}
	if code, _ := r.gateEnter(false); code != 0 {
		if code == exitCheckFailedTyped {
			return r.refusalResult(code, "after_type", 0, 0, "typed_check_failed", nil)
		}
		if code == exitPartialSent {
			return r.refusalResult(exitPartialSent, "before_enter", 0, 1, r.refusalReason, r.curSem)
		}
		return proto.PaneSendResult{Exit: code}
	}

	if r.ls.altmsend {
		if err := r.herdrSendKeys(r.ctx, []string{"alt+m"}); err != nil {
			// Fallback to ESC+m ONLY when herdr explicitly rejected the key name
			// before execution, checkFront() passes, AND gateEnter re-verification
			// still proves no approval/panel and intact pasted draft.
			if !isHerdrUnsupportedKeyErr(err) {
				return proto.PaneSendResult{Exit: 5}
			}
			if fc := r.checkFront(); fc.outcome != frontSame {
				return r.frontRefusalResult(fc, "before_enter", 0, 0, nil)
			}
			if code, _ := r.gateEnter(false); code != 0 {
				if code == exitCheckFailedTyped {
					return r.refusalResult(code, "after_type", 0, 0, "typed_check_failed", nil)
				}
				return proto.PaneSendResult{Exit: code}
			}
			if err2 := r.herdrSendText(r.ctx, "\x1bm"); err2 != nil {
				return proto.PaneSendResult{Exit: 5}
			}
		}
	} else {
		k := "enter"
		if r.ls.tabsend {
			k = "tab"
		}
		if err := r.herdrSendKeys(r.ctx, []string{k}); err != nil {
			return proto.PaneSendResult{Exit: 5}
		}
	}

	if code := r.taken(); code != 0 {
		return r.takenResult(code)
	}
	out, rc := r.readFinalScreen()
	rc, stage := afterEnterRead(rc)
	return proto.PaneSendResult{Exit: rc, Stage: stage, Out: out, LogCursor: r.callLogCursor}
}

// isHerdrUnsupportedKeyErr reports whether err is an explicit herdr API
// rejection proving the named key was unsupported and NOT delivered to the
// pane. Any transport, timeout, or unknown error returns false so callers never
// blindly resend a key whose delivery is uncertain.
func isHerdrUnsupportedKeyErr(err error) bool {
	var apiErr *wire.APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(apiErr.Code)) {
	case "invalid_key", "unsupported_key", "unknown_key":
		return true
	}
	return false
}
