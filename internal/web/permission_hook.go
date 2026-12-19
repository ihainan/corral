package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/devinhook"
	"github.com/ihainan/corral/internal/notify"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

const (
	permOutcomeTTL               = 25 * time.Second
	permResolvedKeepTTL          = 2 * time.Minute
	maxPermResolvedPerKey        = 128
	releasedSubagentTTL          = convo.DefaultReleasedSubagentTTL
	maxReleasedSubagentPerAgent  = convo.DefaultReleasedSubagentMaxPerAgent
	maxConsumedReleasedPerBucket = 256
	maxPermLaunches              = 4096
	maxPermAnswerText            = 4000
	maxPermDenyMessage           = 2000
	permLaunchTokenVersion1      = byte(1)
	permLaunchTokenVersion2      = byte(2)
	permLaunchKindHerdr          = byte(1)
	permLaunchKindTmux           = byte(2)
	permLaunchTokenPurpose       = "permission-launch-token-v1"
)

// convoPermissionRequest is the structured pending permission or form request
// exposed to the conversation view when corrald is holding or bridging one.
type convoPermissionRequest struct {
	ID                    string          `json:"id"`
	AgentKind             string          `json:"agent_kind,omitempty"`
	Kind                  string          `json:"kind,omitempty"`
	ToolUseID             string          `json:"tool_use_id,omitempty"`
	ToolName              string          `json:"tool_name"`
	ToolInput             json.RawMessage `json:"tool_input,omitempty"`
	PermissionMode        string          `json:"permission_mode,omitempty"`
	PermissionSuggestions json.RawMessage `json:"permission_suggestions,omitempty"`
	AvailableModes        []string        `json:"available_modes,omitempty"`
	PlanTruncated         bool            `json:"plan_truncated,omitempty"`
	AllowDisabled         bool            `json:"allow_disabled,omitempty"`
	AgentID               string          `json:"agent_id,omitempty"`
	AgentType             string          `json:"agent_type,omitempty"`
	CreatedAtMs           int64           `json:"created_at_ms"`
	ExpiresAtMs           int64           `json:"expires_at_ms"`
	WebSubmitDeadlineMs   int64           `json:"web_submit_deadline_ms,omitempty"`
	RemainingMs           *int64          `json:"remaining_ms,omitempty"`
}

// convoPermissionOutcome reports the recent resolution of a structured
// permission or form request for the conversation view (answered here, answered
// in terminal, or hook released/timed out and falling back to the screen path).
type convoPermissionOutcome struct {
	ID        string `json:"id"`
	AgentKind string `json:"agent_kind,omitempty"`
	Kind      string `json:"kind,omitempty"`
	ToolName  string `json:"tool_name"`
	AgentID   string `json:"agent_id,omitempty"`
	AgentType string `json:"agent_type,omitempty"`
	Reason    string `json:"reason"`
	Behavior  string `json:"behavior,omitempty"`
	AtMs      int64  `json:"at_ms"`
}

type permScopeKey struct {
	ownerID int64
	hostID  int64
}

// permLaunchTarget maps one gateway-minted Claude Code launch token to the
// exact Corral owner, host, and remote target (either a herdr server socket +
// workspace + pane, or a tmux socket + immutable tmux session ID [+ pane when
// known]). Tokens never bind to a Corral web session ID so restored tabs and
// additional tabs of the same owner attached to the same pane continue routing.
type permLaunchTarget struct {
	OwnerID         int64
	HostID          int64
	HerdrSocket     string   // herdr server socket path (hashed into token as HerdrSocketHash)
	HerdrSocketHash [16]byte // SHA-256("corral-herdr-socket-v1:" + HerdrSocket)[:16]
	HerdrWorkspace  string   // herdr workspace ID (optional; matched when snapshot reports one)
	Pane            string   // herdr pane ID (required match for herdr launches)
	TmuxSession     string   // newly created tmux session name (tmux launches; fallback only when TmuxSessionID is empty)
	TmuxSessionID   string   // immutable tmux $N session ID set at creation (never changed by later opens)
	TmuxSocket      string   // tmux socket (tmux launches)
	TmuxPane        string   // initial tmux %N pane ID (tmux launches)
	WebSessionID    string   // optional Corral web session ID (strictly bound for Codex app-server tokens)
	CreatedAt       time.Time
}

func herdrSocketHash(socket string) [16]byte {
	var out [16]byte
	if socket == "" {
		return out
	}
	sum := sha256.Sum256([]byte("corral-herdr-socket-v1:" + socket))
	copy(out[:], sum[:16])
	return out
}

func (t permLaunchTarget) herdrSocketHash() [16]byte {
	if t.HerdrSocketHash != ([16]byte{}) {
		return t.HerdrSocketHash
	}
	return herdrSocketHash(t.HerdrSocket)
}

func (t permLaunchTarget) isTmux() bool {
	return t.Pane == "" && t.HerdrSocket == "" && t.HerdrSocketHash == ([16]byte{}) && (t.TmuxSessionID != "" || t.TmuxSession != "")
}

type permBackendIdentity struct {
	HostConfig      string
	HostFingerprint string
	SSHUser         string
	BootID          string
	ProcPID         int64
	ProcStart       int64
}

func mergePermBackendIdentity(base, overlay permBackendIdentity) permBackendIdentity {
	if overlay.HostConfig != "" {
		base.HostConfig = overlay.HostConfig
	}
	if overlay.HostFingerprint != "" {
		base.HostFingerprint = overlay.HostFingerprint
	}
	if overlay.SSHUser != "" {
		base.SSHUser = overlay.SSHUser
	}
	if overlay.BootID != "" {
		base.BootID = overlay.BootID
	}
	if overlay.ProcPID > 0 && overlay.ProcStart > 0 {
		base.ProcPID = overlay.ProcPID
		base.ProcStart = overlay.ProcStart
	}
	return base
}

// permSessionCtx identifies the caller's web session and bound mux identity
// (herdr server socket/workspace/pane or tmux socket/session id/pane) when
// checking visibility or authorization for a PermissionRequest.
type permSessionCtx struct {
	OwnerID          int64
	HostID           int64
	WebSessionID     string
	Persistence      string
	HerdrSocket      string
	HerdrWorkspace   string
	TmuxSession      string
	TmuxSessionID    string
	TmuxSocket       string
	Pane             string
	ThreadID         string   // active Codex thread ID (strictly matched for Codex requests)
	OCSessionID      string   // active OpenCode session ID (strictly matched for OpenCode requests)
	OCService        bool     // true only for service-backed OpenCode 2.x panes (false for --standalone / 1.x)
	DevinSessionID   string   // active Devin native session_id (strictly matched for Devin requests)
	HostConfig       string   // concrete host endpoint/auth config for the active terminal session
	HostFingerprint  string   // verified SSH host key fingerprint for the active backend
	SSHUser          string   // SSH login username on the active backend
	BootID           string   // Linux boot_id of the active backend when known
	ProcPID          int64    // located foreground Claude PID in pane when known
	ProcStart        int64    // located foreground Claude proc start ticks in pane when known
	ClaudeSessionIDs []string // current + proven alias Claude session IDs of the located process
}

func permSessionCtxFromSession(sess *term.Session, pane string) permSessionCtx {
	if sess == nil {
		return permSessionCtx{}
	}
	ctx := permSessionCtx{
		OwnerID:       sess.OwnerID,
		HostID:        sess.HostID,
		WebSessionID:  sess.ID,
		Persistence:   sess.CurrentPersistence(),
		TmuxSession:   sess.CurrentTmuxSession(),
		TmuxSessionID: sess.CurrentTmuxSessionID(),
		TmuxSocket:    sess.CurrentTmuxSocket(),
		Pane:          pane,
		HostConfig:    peerHostConfig(sess),
	}
	if ctx.Persistence == store.PersistHerdr {
		ctx.HerdrSocket, _ = sess.CurrentHerdrIdentity()
	}
	return ctx
}

func (s *Server) permSessionCtx(sess *term.Session, pane string) permSessionCtx {
	return s.permSessionCtxWith(sess, pane, nil)
}

// permSessionCtxWith is permSessionCtx for callers that already hold held.mu
// (the conversation read path). When the pane's state is held itself, its
// binding is read without locking again; sync.Mutex is not reentrant.
func (s *Server) permSessionCtxWith(sess *term.Session, pane string, held *convoState) permSessionCtx {
	ctx := permSessionCtxFromSession(sess, pane)
	if s == nil || sess == nil {
		return ctx
	}
	if acct := s.herdrSocks.accountOf(sess.ID); acct.fingerprint != "" || acct.username != "" {
		ctx.HostFingerprint = acct.fingerprint
		ctx.SSHUser = acct.username
	}
	if bid := s.herdrSocks.bootIDOf(sess.ID); bid != "" {
		ctx.BootID = bid
	}
	if ctx.Persistence == store.PersistHerdr {
		if sock := s.herdrSocks.get(sess.ID); sock != "" {
			ctx.HerdrSocket = sock
		}
		if pane != "" {
			hp, hasPane := s.herdrSocks.paneOf(sess.ID, pane)
			if hasPane && hp.WorkspaceID != "" {
				ctx.HerdrWorkspace = hp.WorkspaceID
			}
			if loc, ok := s.herdrSocks.locatedProcOf(sess.ID, pane); ok && (loc.agent == "" || loc.agent == "claude") {
				if loc.bootID != "" {
					ctx.BootID = loc.bootID
				}
				if loc.pid > 0 && loc.start > 0 {
					ctx.ProcPID = loc.pid
					ctx.ProcStart = loc.start
				}
			}
			if hp.ID == "" {
				hp.ID = pane
			}
			info := s.paneTrackedSession(sess, sess.ID, hp)
			if info.HasLocated && (info.Agent == "" || info.Agent == "claude") {
				if info.PID > 0 && info.Start > 0 {
					ctx.ProcPID = info.PID
					ctx.ProcStart = info.Start
				}
				if info.BootID != "" {
					ctx.BootID = info.BootID
				}
				ctx.ClaudeSessionIDs = info.all()
			}
		}
		return ctx
	}
	if pane != "" {
		if st := s.convos.peek(convoStateKey(sess, pane)); st != nil {
			if st != held {
				st.mu.Lock()
			}
			if st.bind != nil && (st.bind.Agent == "" || st.bind.Agent == "claude") {
				if st.bind.PID > 0 && st.bind.Start > 0 {
					ctx.ProcPID = st.bind.PID
					ctx.ProcStart = st.bind.Start
				}
				if sid := normalizeSessionID(st.bind.Session); isValidLocatedSID(sid) {
					ctx.ClaudeSessionIDs = []string{sid}
				}
			}
			if st != held {
				st.mu.Unlock()
			}
		}
	}
	return ctx
}

func (s *Server) permBackendIdentityForSession(sess *term.Session, pane string) permBackendIdentity {
	if s == nil || sess == nil {
		return permBackendIdentity{}
	}
	pctx := s.permSessionCtx(sess, pane)
	return permBackendIdentity{
		HostConfig:      pctx.HostConfig,
		HostFingerprint: pctx.HostFingerprint,
		SSHUser:         pctx.SSHUser,
		BootID:          pctx.BootID,
		ProcPID:         pctx.ProcPID,
		ProcStart:       pctx.ProcStart,
	}
}

func (s *Server) permBackendIdentityFromRefs(refs []gw.HostUserRef, tgt permLaunchTarget) permBackendIdentity {
	var id permBackendIdentity
	for _, ref := range refs {
		if ref.UserID == tgt.OwnerID && ref.HostID == tgt.HostID {
			if ref.Fingerprint != "" {
				id.HostFingerprint = ref.Fingerprint
			}
			if ref.SSHUser != "" {
				id.SSHUser = ref.SSHUser
			}
			break
		}
	}
	if s == nil || s.terms == nil || tgt.OwnerID <= 0 || tgt.HostID <= 0 {
		return id
	}
	pane := tgt.Pane
	if tgt.isTmux() {
		pane = tgt.TmuxPane
	}
	for _, rs := range s.terms.Running(tgt.OwnerID, tgt.HostID) {
		pctx := s.permSessionCtx(rs, pane)
		if !matchesLaunchTarget(pctx, tgt) {
			continue
		}
		if id.HostFingerprint != "" && pctx.HostFingerprint != "" && pctx.HostFingerprint != id.HostFingerprint {
			continue
		}
		if id.SSHUser != "" && pctx.SSHUser != "" && pctx.SSHUser != id.SSHUser {
			continue
		}
		id = mergePermBackendIdentity(id, permBackendIdentity{
			HostConfig:      pctx.HostConfig,
			HostFingerprint: pctx.HostFingerprint,
			SSHUser:         pctx.SSHUser,
			BootID:          pctx.BootID,
			ProcPID:         pctx.ProcPID,
			ProcStart:       pctx.ProcStart,
		})
		break
	}
	return id
}

type permPendingEntry struct {
	req              proto.PermissionRequestInfo
	target           permLaunchTarget
	backend          permBackendIdentity
	addedSeq         uint64
	receivedAt       time.Time
	submitDeadlineAt time.Time
	submitExpired    bool
}

type permResolvedRec struct {
	req      proto.PermissionRequestInfo
	target   permLaunchTarget
	backend  permBackendIdentity
	reason   string
	behavior string
	at       time.Time
}

type releasedSubagentEntry struct {
	prompt      convo.ReleasedSubagentPrompt
	launchToken string
	target      permLaunchTarget
	backend     permBackendIdentity
	sessionID   string
	createdAtMs int64
	consumed    bool
	consumedAt  time.Time
}

type permOverflowReleaseState struct {
	req      proto.PermissionRequestInfo
	reason   string
	started  time.Time
	inFlight bool
	done     bool
	attempts int
}

const (
	maxOverflowReleasePerHost  = 128
	overflowReleaseStateTTL    = 10 * time.Minute
	maxOverflowReleaseAttempts = 3
)

type permHostBucket struct {
	pending           map[string]permPendingEntry
	resolved          map[string]permResolvedRec
	releasedSubagent  map[string]releasedSubagentEntry
	overflowReleasing map[string]permOverflowReleaseState
}

type permHookLookup struct {
	req              proto.PermissionRequestInfo
	pending          bool
	reason           string
	behavior         string
	receivedAt       time.Time
	submitDeadlineAt time.Time
	submitExpired    bool
}

type resolvedLaunchReq struct {
	req     proto.PermissionRequestInfo
	target  permLaunchTarget
	backend permBackendIdentity
}

// permTokenMAC signs and verifies self-verifying launch tokens using a
// dedicated subkey derived from a secret persisted across gateway restarts
// (implemented by *vault.Vault).
type permTokenMAC interface {
	SignMAC(purpose string, data []byte) ([]byte, error)
	VerifyMAC(purpose string, data, tag []byte) bool
}

func appendLenString(dst []byte, s string) []byte {
	dst = binary.AppendUvarint(dst, uint64(len(s)))
	return append(dst, s...)
}

func readLenString(b []byte) (string, []byte, bool) {
	n, sz := binary.Uvarint(b)
	if sz <= 0 || n > uint64(len(b)-sz) {
		return "", nil, false
	}
	rem := b[sz:]
	return string(rem[:n]), rem[n:], true
}

func readUvarintInt64(b []byte) (int64, []byte, bool) {
	v, sz := binary.Uvarint(b)
	if sz <= 0 || v == 0 || v > math.MaxInt64 {
		return 0, nil, false
	}
	return int64(v), b[sz:], true
}

func encodePermLaunchPayload(target permLaunchTarget) ([]byte, error) {
	if target.OwnerID <= 0 || target.HostID <= 0 {
		return nil, errors.New("permission launch token requires positive owner and host")
	}
	issuedAt := target.CreatedAt.Unix()
	if issuedAt <= 0 {
		return nil, errors.New("permission launch token requires positive issued-at timestamp")
	}
	ver := permLaunchTokenVersion1
	if target.WebSessionID != "" {
		ver = permLaunchTokenVersion2
	}
	buf := make([]byte, 0, 96)
	buf = append(buf, ver)
	if target.isTmux() {
		if target.TmuxSessionID == "" && target.TmuxSession == "" {
			return nil, errors.New("tmux launch token requires session id or name")
		}
		if target.TmuxSessionID != "" && !tmuxSessionIDRE.MatchString(target.TmuxSessionID) {
			return nil, errors.New("invalid tmux session id")
		}
		if target.TmuxPane != "" && !tmuxPaneID.MatchString(target.TmuxPane) {
			return nil, errors.New("invalid tmux pane id")
		}
		buf = append(buf, permLaunchKindTmux)
		buf = binary.AppendUvarint(buf, uint64(target.OwnerID))
		buf = binary.AppendUvarint(buf, uint64(target.HostID))
		buf = binary.AppendUvarint(buf, uint64(issuedAt))
		buf = appendLenString(buf, target.TmuxSocket)
		buf = appendLenString(buf, target.TmuxSessionID)
		// Only embed tmux session name as a fallback when no immutable $N id is known yet.
		tmuxName := target.TmuxSession
		if target.TmuxSessionID != "" {
			tmuxName = ""
		}
		buf = appendLenString(buf, tmuxName)
		buf = appendLenString(buf, target.TmuxPane)
		if ver == permLaunchTokenVersion2 {
			buf = appendLenString(buf, target.WebSessionID)
		}
		return buf, nil
	}
	sockHash := target.herdrSocketHash()
	if sockHash == ([16]byte{}) {
		return nil, errors.New("herdr launch token requires herdr socket")
	}
	if target.Pane == "" || !herdrPaneID.MatchString(target.Pane) {
		return nil, errors.New("herdr launch token requires valid pane id")
	}
	if target.HerdrWorkspace != "" && !herdrPaneID.MatchString(target.HerdrWorkspace) {
		return nil, errors.New("invalid herdr workspace id")
	}
	buf = append(buf, permLaunchKindHerdr)
	buf = binary.AppendUvarint(buf, uint64(target.OwnerID))
	buf = binary.AppendUvarint(buf, uint64(target.HostID))
	buf = binary.AppendUvarint(buf, uint64(issuedAt))
	buf = append(buf, sockHash[:]...)
	buf = appendLenString(buf, target.HerdrWorkspace)
	buf = appendLenString(buf, target.Pane)
	if ver == permLaunchTokenVersion2 {
		buf = appendLenString(buf, target.WebSessionID)
	}
	return buf, nil
}

func decodePermLaunchPayload(body []byte) (permLaunchTarget, bool) {
	if len(body) < 2 || (body[0] != permLaunchTokenVersion1 && body[0] != permLaunchTokenVersion2) {
		return permLaunchTarget{}, false
	}
	ver := body[0]
	kind := body[1]
	rem := body[2:]
	ownerID, rem, ok := readUvarintInt64(rem)
	if !ok {
		return permLaunchTarget{}, false
	}
	hostID, rem, ok := readUvarintInt64(rem)
	if !ok {
		return permLaunchTarget{}, false
	}
	issuedAt, rem, ok := readUvarintInt64(rem)
	if !ok {
		return permLaunchTarget{}, false
	}
	tgt := permLaunchTarget{
		OwnerID:   ownerID,
		HostID:    hostID,
		CreatedAt: time.Unix(issuedAt, 0),
	}
	switch kind {
	case permLaunchKindHerdr:
		if len(rem) < len(tgt.HerdrSocketHash) {
			return permLaunchTarget{}, false
		}
		copy(tgt.HerdrSocketHash[:], rem[:len(tgt.HerdrSocketHash)])
		rem = rem[len(tgt.HerdrSocketHash):]
		if tgt.HerdrSocketHash == ([16]byte{}) {
			return permLaunchTarget{}, false
		}
		ws, rem, ok := readLenString(rem)
		if !ok {
			return permLaunchTarget{}, false
		}
		if ws != "" && !herdrPaneID.MatchString(ws) {
			return permLaunchTarget{}, false
		}
		pane, rem, ok := readLenString(rem)
		if !ok || pane == "" || !herdrPaneID.MatchString(pane) {
			return permLaunchTarget{}, false
		}
		if ver == permLaunchTokenVersion2 {
			webSess, rem2, ok := readLenString(rem)
			if !ok || len(rem2) != 0 || webSess == "" {
				return permLaunchTarget{}, false
			}
			tgt.WebSessionID = webSess
		} else if len(rem) != 0 {
			return permLaunchTarget{}, false
		}
		tgt.HerdrWorkspace = ws
		tgt.Pane = pane
		return tgt, true
	case permLaunchKindTmux:
		sock, rem, ok := readLenString(rem)
		if !ok {
			return permLaunchTarget{}, false
		}
		sid, rem, ok := readLenString(rem)
		if !ok {
			return permLaunchTarget{}, false
		}
		sname, rem, ok := readLenString(rem)
		if !ok {
			return permLaunchTarget{}, false
		}
		pane, rem, ok := readLenString(rem)
		if !ok {
			return permLaunchTarget{}, false
		}
		if ver == permLaunchTokenVersion2 {
			webSess, rem2, ok := readLenString(rem)
			if !ok || len(rem2) != 0 || webSess == "" {
				return permLaunchTarget{}, false
			}
			tgt.WebSessionID = webSess
		} else if len(rem) != 0 {
			return permLaunchTarget{}, false
		}
		if sid == "" && sname == "" {
			return permLaunchTarget{}, false
		}
		if sid != "" && !tmuxSessionIDRE.MatchString(sid) {
			return permLaunchTarget{}, false
		}
		if pane != "" && !tmuxPaneID.MatchString(pane) {
			return permLaunchTarget{}, false
		}
		tgt.TmuxSocket = sock
		tgt.TmuxSessionID = sid
		if sid == "" {
			tgt.TmuxSession = sname
		}
		tgt.TmuxPane = pane
		return tgt, true
	default:
		return permLaunchTarget{}, false
	}
}

const (
	// Gateway-independent pending approval limits (matches host corrald cap of 32
	// plus a per-host total byte cap so a single remote host cannot grow gateway
	// memory unboundedly via maximal RPC frames).
	maxGatewayPendingPerHost      = 32
	maxGatewayPendingPerSession   = 32
	maxGatewayPendingBytesPerHost = 2 << 20 // 2 MiB total pending payload bytes per host

	// Retention and hard cap for deleted-host tombstones in permHookStore.
	deletedHostTTL        = time.Hour
	maxDeletedHostMarkers = 4096
)

// permHookStore holds pending / recently resolved Claude Code PermissionRequest
// hook records strictly scoped by each self-verifying launch token's
// (ownerID, hostID, sessionID/tmux identity, pane). launches is a bounded cache
// only (including in-process tmux $N/%N upgrades); routing verifies and decodes
// tokens statelessly via signer so tokens survive gateway restarts.
type permHookStore struct {
	mu                     sync.Mutex
	signer                 permTokenMAC
	seq                    uint64
	launches               map[string]permLaunchTarget // bounded cache only; not required for routing
	buckets                map[permScopeKey]*permHostBucket
	deletedHosts           map[permScopeKey]time.Time // hosts removed via forgetHost; bounded and expired after deletedHostTTL
	forgottenUserSeq       map[int64]uint64           // seq at last forgetUser(ownerID); older sync snapshots are ignored
	maxPendingPerHost      int                        // overrideable in tests; defaults to maxGatewayPendingPerHost
	maxPendingPerSession   int                        // overrideable in tests; defaults to maxGatewayPendingPerSession
	maxPendingBytesPerHost int                        // overrideable in tests; defaults to maxGatewayPendingBytesPerHost
	overflowRetryDelay     time.Duration              // overrideable in tests; defaults to 500ms
	overflowReleaseFn      func(ctx context.Context, ownerID, hostID int64, reqID string) error
	nowFn                  func() time.Time
}

func (p *permHookStore) hostPendingCap() int {
	if p != nil && p.maxPendingPerHost > 0 {
		return p.maxPendingPerHost
	}
	return maxGatewayPendingPerHost
}

func (p *permHookStore) sessionPendingCap() int {
	if p != nil && p.maxPendingPerSession > 0 {
		return p.maxPendingPerSession
	}
	return maxGatewayPendingPerSession
}

func (p *permHookStore) hostPendingByteCap() int {
	if p != nil && p.maxPendingBytesPerHost > 0 {
		return p.maxPendingBytesPerHost
	}
	return maxGatewayPendingBytesPerHost
}

func estimatePermReqBytes(req proto.PermissionRequestInfo) int {
	return len(req.ID) +
		len(req.AgentKind) +
		len(req.Kind) +
		len(req.LaunchToken) +
		len(req.SessionID) +
		len(req.TranscriptPath) +
		len(req.CWD) +
		len(req.PromptID) +
		len(req.PermissionMode) +
		len(req.ToolName) +
		len(req.ToolInput) +
		len(req.PermissionSuggestions) +
		len(req.AgentID) +
		len(req.AgentType)
}

func stripPermReqPayloads(req proto.PermissionRequestInfo) proto.PermissionRequestInfo {
	req.ToolInput = nil
	req.PermissionSuggestions = nil
	return req
}

func permSessionCapKey(req proto.PermissionRequestInfo) string {
	if proto.NormalizePermissionAgentKind(req.AgentKind) == proto.PermissionAgentOpenCode {
		return "oc:" + strings.TrimSpace(req.SessionID)
	}
	if tok := strings.TrimSpace(req.LaunchToken); tok != "" {
		return "tok:" + tok
	}
	if sid := strings.TrimSpace(req.SessionID); sid != "" {
		return "sid:" + sid
	}
	return "default"
}

// invalidatePriorReleasedSubagentLocked marks earlier active released subagent
// records for the same AgentID as consumed when a newer request from that
// subagent arrives (shared by both live events and permission.list snapshot sync).
// When both records carry CreatedAtMs, older stale snapshots never invalidate a
// newer released record.
func (p *permHookStore) invalidatePriorReleasedSubagentLocked(b *permHostBucket, req proto.PermissionRequestInfo, now time.Time) {
	if b == nil || req.AgentID == "" || len(b.releasedSubagent) == 0 {
		return
	}
	changed := false
	for id, rel := range b.releasedSubagent {
		if id == req.ID || rel.consumed || rel.prompt.AgentID != req.AgentID {
			continue
		}
		if req.CreatedAtMs > 0 && rel.createdAtMs > 0 && req.CreatedAtMs < rel.createdAtMs {
			continue
		}
		rel.consumed = true
		rel.consumedAt = now
		b.releasedSubagent[id] = rel
		changed = true
	}
	if changed {
		p.pruneReleasedSubagentLocked(b, now)
	}
}

func (p *permHookStore) pruneOverflowReleaseLocked(b *permHostBucket, now time.Time) {
	if b == nil || len(b.overflowReleasing) == 0 {
		return
	}
	for id, st := range b.overflowReleasing {
		if !st.inFlight && now.Sub(st.started) > overflowReleaseStateTTL {
			delete(b.overflowReleasing, id)
		}
	}
	if len(b.overflowReleasing) <= maxOverflowReleasePerHost {
		return
	}
	type item struct {
		id      string
		done    bool
		started time.Time
	}
	cands := make([]item, 0, len(b.overflowReleasing))
	for id, st := range b.overflowReleasing {
		if st.inFlight {
			continue
		}
		cands = append(cands, item{id: id, done: st.done, started: st.started})
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].done != cands[j].done {
			return cands[i].done // evict finished markers before pending retries
		}
		if !cands[i].started.Equal(cands[j].started) {
			return cands[i].started.Before(cands[j].started)
		}
		return cands[i].id < cands[j].id
	})
	excess := len(b.overflowReleasing) - maxOverflowReleasePerHost
	for i := 0; i < len(cands) && excess > 0; i++ {
		delete(b.overflowReleasing, cands[i].id)
		excess--
	}
}

// beginOverflowRelease registers or deduplicates a gateway-initiated release
// for an overflowed permission request. Returns shouldStart=true only when no
// release is currently in flight and the request has not already been released,
// and shouldAudit=true only on the first overflow observation for req.ID.
func (p *permHookStore) beginOverflowRelease(ownerID, hostID int64, req proto.PermissionRequestInfo, reason string) (shouldStart, shouldAudit bool) {
	if ownerID <= 0 || hostID <= 0 || req.ID == "" {
		return false, false
	}
	now := p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.isHostDeletedLocked(ownerID, hostID) {
		return false, false
	}
	b := p.bucketLocked(ownerID, hostID, true)
	if rec, ok := b.resolved[req.ID]; ok && rec.reason != proto.PermissionReasonDisconnected {
		delete(b.overflowReleasing, req.ID)
		return false, false
	}
	if _, pending := b.pending[req.ID]; pending {
		delete(b.overflowReleasing, req.ID)
		return false, false
	}
	if b.overflowReleasing == nil {
		b.overflowReleasing = make(map[string]permOverflowReleaseState)
	}
	p.pruneOverflowReleaseLocked(b, now)
	if st, exists := b.overflowReleasing[req.ID]; exists {
		if st.inFlight || st.done {
			return false, false
		}
		st.inFlight = true
		st.attempts++
		st.started = now
		b.overflowReleasing[req.ID] = st
		return true, false
	}
	b.overflowReleasing[req.ID] = permOverflowReleaseState{
		req:      stripPermReqPayloads(req),
		reason:   reason,
		started:  now,
		inFlight: true,
		attempts: 1,
	}
	p.pruneOverflowReleaseLocked(b, now)
	return true, true
}

func (p *permHookStore) finishOverflowRelease(ownerID, hostID int64, reqID string, succeeded bool) {
	if ownerID <= 0 || hostID <= 0 || reqID == "" {
		return
	}
	now := p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	b := p.bucketLocked(ownerID, hostID, false)
	if b == nil || len(b.overflowReleasing) == 0 {
		return
	}
	st, exists := b.overflowReleasing[reqID]
	if !exists {
		return
	}
	st.inFlight = false
	if succeeded {
		st.done = true
	}
	b.overflowReleasing[reqID] = st
	p.pruneOverflowReleaseLocked(b, now)
}

func (p *permHookStore) isOverflowResolved(ownerID, hostID int64, reqID string) bool {
	if ownerID <= 0 || hostID <= 0 || reqID == "" {
		return true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.isHostDeletedLocked(ownerID, hostID) {
		return true
	}
	b := p.bucketLocked(ownerID, hostID, false)
	if b == nil {
		return false
	}
	if rec, ok := b.resolved[reqID]; ok && rec.reason != proto.PermissionReasonDisconnected {
		return true
	}
	if _, ok := b.pending[reqID]; ok {
		return true
	}
	return false
}

func (p *permHookStore) checkPendingCapLocked(b *permHostBucket, req proto.PermissionRequestInfo, replacingID string) string {
	if b == nil {
		return ""
	}
	if replacingID == "" {
		if len(b.pending) >= p.hostPendingCap() {
			return "host_pending_cap"
		}
		sessCap := p.sessionPendingCap()
		key := permSessionCapKey(req)
		count := 0
		for _, ent := range b.pending {
			if permSessionCapKey(ent.req) == key {
				count++
				if count >= sessCap {
					return "session_pending_cap"
				}
			}
		}
	}
	byteCap := p.hostPendingByteCap()
	totalBytes := estimatePermReqBytes(req)
	for id, ent := range b.pending {
		if id == replacingID {
			continue
		}
		totalBytes += estimatePermReqBytes(ent.req)
		if totalBytes > byteCap {
			return "host_pending_bytes_cap"
		}
	}
	if totalBytes > byteCap {
		return "host_pending_bytes_cap"
	}
	return ""
}

func (p *permHookStore) pruneDeletedHostsLocked(now time.Time) {
	if len(p.deletedHosts) == 0 {
		return
	}
	for k, at := range p.deletedHosts {
		if now.Sub(at) > deletedHostTTL {
			delete(p.deletedHosts, k)
		}
	}
	if len(p.deletedHosts) <= maxDeletedHostMarkers {
		return
	}
	type pair struct {
		k  permScopeKey
		at time.Time
	}
	all := make([]pair, 0, len(p.deletedHosts))
	for k, at := range p.deletedHosts {
		all = append(all, pair{k: k, at: at})
	}
	sort.Slice(all, func(i, j int) bool {
		if !all[i].at.Equal(all[j].at) {
			return all[i].at.Before(all[j].at)
		}
		if all[i].k.ownerID != all[j].k.ownerID {
			return all[i].k.ownerID < all[j].k.ownerID
		}
		return all[i].k.hostID < all[j].k.hostID
	})
	for i := 0; i < len(all)-maxDeletedHostMarkers; i++ {
		delete(p.deletedHosts, all[i].k)
	}
}

func (p *permHookStore) isHostDeletedLocked(ownerID, hostID int64) bool {
	if p.deletedHosts == nil {
		return false
	}
	k := permScopeKey{ownerID: ownerID, hostID: hostID}
	at, deleted := p.deletedHosts[k]
	if !deleted {
		return false
	}
	if p.now().Sub(at) > deletedHostTTL {
		delete(p.deletedHosts, k)
		return false
	}
	return true
}

func (p *permHookStore) now() time.Time {
	if p.nowFn != nil {
		return p.nowFn()
	}
	return time.Now()
}

func (p *permHookStore) currentSeq() uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.seq
}

func (p *permHookStore) mintLaunchToken(target permLaunchTarget) (string, error) {
	p.mu.Lock()
	signer := p.signer
	p.mu.Unlock()
	if signer == nil {
		return "", errors.New("permission launch token signer unavailable")
	}
	if target.CreatedAt.IsZero() {
		target.CreatedAt = p.now()
	}
	if !target.isTmux() && target.HerdrSocketHash == ([16]byte{}) && target.HerdrSocket != "" {
		target.HerdrSocketHash = herdrSocketHash(target.HerdrSocket)
	}
	body, err := encodePermLaunchPayload(target)
	if err != nil {
		return "", err
	}
	tag, err := signer.SignMAC(permLaunchTokenPurpose, body)
	if err != nil {
		return "", err
	}
	raw := make([]byte, len(body)+len(tag))
	copy(raw, body)
	copy(raw[len(body):], tag)
	tok := base64.RawURLEncoding.EncodeToString(raw)
	if !proto.ValidPermissionLaunchToken(tok) {
		return "", errors.New("permission launch token exceeds maximum length")
	}
	p.cacheLaunch(tok, target)
	return tok, nil
}

// mintDevinPreLaunchToken creates a high-entropy launch token for a Devin herdr
// launch before the workspace/pane IDs are returned by herdr; the caller binds
// the exact (HerdrSocket, HerdrWorkspace, Pane) immediately via bindLaunchTarget.
func (p *permHookStore) mintDevinPreLaunchToken(ownerID, hostID int64, herdrSocket string) (string, error) {
	if ownerID <= 0 || hostID <= 0 {
		return "", errors.New("devin pre-launch token requires positive owner and host")
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	tok := hex.EncodeToString(raw[:])
	if !proto.ValidPermissionLaunchToken(tok) {
		return "", errors.New("invalid generated devin launch token")
	}
	p.cacheLaunch(tok, permLaunchTarget{
		OwnerID:         ownerID,
		HostID:          hostID,
		HerdrSocket:     herdrSocket,
		HerdrSocketHash: herdrSocketHash(herdrSocket),
		CreatedAt:       p.now(),
	})
	return tok, nil
}

// bindHerdrLaunch completes a pre-minted Devin launch token with its herdr
// workspace and pane IDs once herdr creates the pane.
func (p *permHookStore) bindHerdrLaunch(token, herdrSocket, ws, pane string) {
	token = strings.TrimSpace(token)
	if token == "" || pane == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.launches == nil {
		return
	}
	tgt, ok := p.launches[token]
	if !ok {
		return
	}
	if herdrSocket != "" {
		tgt.HerdrSocket = herdrSocket
		tgt.HerdrSocketHash = herdrSocketHash(herdrSocket)
	}
	tgt.HerdrWorkspace = ws
	tgt.Pane = pane
	p.launches[token] = tgt
}

// restoreDevinLaunch re-hydrates a persisted Devin launch target from SQLite
// after gateway restart or in-memory launch cache eviction (P2-04).
func (p *permHookStore) restoreDevinLaunch(b store.DevinLaunchBindingRecord) (permLaunchTarget, bool) {
	tok := strings.TrimSpace(b.LaunchToken)
	if p == nil || tok == "" || b.OwnerID <= 0 || b.HostID <= 0 {
		return permLaunchTarget{}, false
	}
	tgt := permLaunchTarget{
		OwnerID:         b.OwnerID,
		HostID:          b.HostID,
		HerdrSocket:     b.HerdrSocket,
		HerdrSocketHash: herdrSocketHash(b.HerdrSocket),
		HerdrWorkspace:  b.HerdrWorkspace,
		Pane:            b.Pane,
		TmuxSocket:      b.TmuxSocket,
		TmuxSessionID:   b.TmuxSessionID,
		TmuxPane:        b.TmuxPane,
		WebSessionID:    b.WebSessionID,
		CreatedAt:       time.UnixMilli(b.CreatedAt),
	}
	if tgt.CreatedAt.IsZero() {
		tgt.CreatedAt = p.now()
	}
	p.cacheLaunch(tok, tgt)
	return tgt, true
}

func (p *permHookStore) verifyLaunchToken(token string) (permLaunchTarget, bool) {
	token = strings.TrimSpace(token)
	if !proto.ValidPermissionLaunchToken(token) {
		return permLaunchTarget{}, false
	}
	p.mu.Lock()
	signer := p.signer
	p.mu.Unlock()
	if signer == nil {
		return permLaunchTarget{}, false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || len(raw) < 2+sha256.Size {
		return permLaunchTarget{}, false
	}
	body := raw[:len(raw)-sha256.Size]
	tag := raw[len(raw)-sha256.Size:]
	if body[0] != permLaunchTokenVersion1 && body[0] != permLaunchTokenVersion2 {
		return permLaunchTarget{}, false
	}
	if !signer.VerifyMAC(permLaunchTokenPurpose, body, tag) {
		return permLaunchTarget{}, false
	}
	return decodePermLaunchPayload(body)
}

func (p *permHookStore) cacheLaunch(token string, target permLaunchTarget) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.launches == nil {
		p.launches = make(map[string]permLaunchTarget)
	}
	p.launches[token] = target
	if len(p.launches) > maxPermLaunches {
		p.pruneLaunchesLocked()
	}
}

func (p *permHookStore) pruneLaunchesLocked() {
	for len(p.launches) > maxPermLaunches {
		var oldestTok string
		var oldestAt time.Time
		first := true
		for tok, tgt := range p.launches {
			if first || tgt.CreatedAt.Before(oldestAt) {
				oldestTok = tok
				oldestAt = tgt.CreatedAt
				first = false
			}
		}
		if first {
			break
		}
		delete(p.launches, oldestTok)
	}
}

// updateTmuxLaunch records the immutable tmux session ID and initial pane ID
// discovered right when the agent was created. Once TmuxSessionID is set it is
// never overwritten by later calls.
func (p *permHookStore) updateTmuxLaunch(token, tmuxSessionID, tmuxPane string) {
	token = strings.TrimSpace(token)
	if token == "" {
		return
	}
	if tmuxSessionID != "" && !tmuxSessionIDRE.MatchString(tmuxSessionID) {
		tmuxSessionID = ""
	}
	if tmuxPane != "" && !tmuxPaneID.MatchString(tmuxPane) {
		tmuxPane = ""
	}
	if tmuxSessionID == "" && tmuxPane == "" {
		return
	}
	p.mu.Lock()
	tgt, ok := p.launches[token]
	p.mu.Unlock()
	if !ok {
		tgt, ok = p.verifyLaunchToken(token)
		if !ok {
			return
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if cached, exists := p.launches[token]; exists {
		tgt = cached
	}
	changed := false
	if tgt.TmuxSessionID == "" && tmuxSessionID != "" {
		tgt.TmuxSessionID = tmuxSessionID
		changed = true
	}
	if tgt.TmuxPane == "" && tmuxPane != "" {
		tgt.TmuxPane = tmuxPane
		changed = true
	}
	if !changed {
		return
	}
	if p.launches == nil {
		p.launches = make(map[string]permLaunchTarget)
	}
	p.launches[token] = tgt
	if len(p.launches) > maxPermLaunches {
		p.pruneLaunchesLocked()
	}
	if b := p.bucketLocked(tgt.OwnerID, tgt.HostID, false); b != nil {
		for id, ent := range b.pending {
			if ent.req.LaunchToken == token {
				ent.target = tgt
				b.pending[id] = ent
			}
		}
		for id, rec := range b.resolved {
			if rec.req.LaunchToken == token {
				rec.target = tgt
				b.resolved[id] = rec
			}
		}
		for id, rel := range b.releasedSubagent {
			if rel.launchToken == token {
				rel.target = tgt
				b.releasedSubagent[id] = rel
			}
		}
	}
}

func (p *permHookStore) targetForEntryLocked(token string, fallback permLaunchTarget) permLaunchTarget {
	if tgt, ok := p.launches[token]; ok {
		return tgt
	}
	return fallback
}

// matchingTmuxPanes returns the deduplicated tmux panes (or "" when unknown)
// for any pending or recently resolved tmux PermissionRequests matching ctx.
// It never mutates any launch target.
func (p *permHookStore) matchingTmuxPanes(ctx permSessionCtx) []string {
	if ctx.OwnerID <= 0 || ctx.HostID <= 0 || ctx.WebSessionID == "" || ctx.Persistence != "tmux" {
		return nil
	}
	now := p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	b := p.bucketLocked(ctx.OwnerID, ctx.HostID, false)
	if b == nil {
		return nil
	}
	seen := make(map[string]struct{})
	var panes []string
	record := func(tgt permLaunchTarget) {
		if !tgt.isTmux() || !matchesLaunchTarget(ctx, tgt) {
			return
		}
		if _, dup := seen[tgt.TmuxPane]; !dup {
			seen[tgt.TmuxPane] = struct{}{}
			panes = append(panes, tgt.TmuxPane)
		}
	}
	for _, ent := range b.pending {
		if ent.req.ExpiresAtMs > 0 && now.UnixMilli() > ent.req.ExpiresAtMs+5000 {
			continue
		}
		record(p.targetForEntryLocked(ent.req.LaunchToken, ent.target))
	}
	for _, rec := range b.resolved {
		if now.Sub(rec.at) > permOutcomeTTL {
			continue
		}
		record(p.targetForEntryLocked(rec.req.LaunchToken, rec.target))
	}
	return panes
}

// matchingHerdrPanes returns the deduplicated herdr pane IDs for any pending
// or recently resolved herdr PermissionRequests matching ctx's owner, host,
// and herdr socket. It never mutates any launch target.
func (p *permHookStore) matchingHerdrPanes(ctx permSessionCtx) []string {
	if ctx.OwnerID <= 0 || ctx.HostID <= 0 || ctx.WebSessionID == "" || ctx.Persistence != store.PersistHerdr || ctx.HerdrSocket == "" {
		return nil
	}
	ctxHash := herdrSocketHash(ctx.HerdrSocket)
	now := p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	b := p.bucketLocked(ctx.OwnerID, ctx.HostID, false)
	if b == nil {
		return nil
	}
	seen := make(map[string]struct{})
	var panes []string
	record := func(tgt permLaunchTarget) {
		if tgt.isTmux() || tgt.Pane == "" || tgt.herdrSocketHash() != ctxHash {
			return
		}
		if _, dup := seen[tgt.Pane]; !dup {
			seen[tgt.Pane] = struct{}{}
			panes = append(panes, tgt.Pane)
		}
	}
	for _, ent := range b.pending {
		if ent.req.ExpiresAtMs > 0 && now.UnixMilli() > ent.req.ExpiresAtMs+5000 {
			continue
		}
		record(p.targetForEntryLocked(ent.req.LaunchToken, ent.target))
	}
	for _, rec := range b.resolved {
		if now.Sub(rec.at) > permOutcomeTTL {
			continue
		}
		record(p.targetForEntryLocked(rec.req.LaunchToken, rec.target))
	}
	return panes
}

func (p *permHookStore) removeLaunch(token string) {
	token = strings.TrimSpace(token)
	if token == "" {
		return
	}
	p.mu.Lock()
	delete(p.launches, token)
	p.mu.Unlock()
}

func (p *permHookStore) lookupLaunch(token string) (permLaunchTarget, bool) {
	token = strings.TrimSpace(token)
	if token == "" {
		return permLaunchTarget{}, false
	}
	p.mu.Lock()
	if tgt, ok := p.launches[token]; ok {
		p.mu.Unlock()
		return tgt, true
	}
	p.mu.Unlock()

	tgt, ok := p.verifyLaunchToken(token)
	if !ok {
		return permLaunchTarget{}, false
	}
	p.mu.Lock()
	if cached, exists := p.launches[token]; exists {
		p.mu.Unlock()
		return cached, true
	}
	if p.launches == nil {
		p.launches = make(map[string]permLaunchTarget)
	}
	p.launches[token] = tgt
	if len(p.launches) > maxPermLaunches {
		p.pruneLaunchesLocked()
	}
	p.mu.Unlock()
	return tgt, true
}

func (p *permHookStore) bucketLocked(ownerID, hostID int64, create bool) *permHostBucket {
	if p.buckets == nil {
		if !create {
			return nil
		}
		p.buckets = make(map[permScopeKey]*permHostBucket)
	}
	k := permScopeKey{ownerID: ownerID, hostID: hostID}
	b := p.buckets[k]
	if b == nil && create {
		b = &permHostBucket{
			pending:          make(map[string]permPendingEntry),
			resolved:         make(map[string]permResolvedRec),
			releasedSubagent: make(map[string]releasedSubagentEntry),
		}
		p.buckets[k] = b
	}
	return b
}

func (p *permHookStore) pruneResolvedLocked(b *permHostBucket, now time.Time) {
	if b == nil || len(b.resolved) == 0 {
		return
	}
	for id, rec := range b.resolved {
		if now.Sub(rec.at) > permResolvedKeepTTL {
			delete(b.resolved, id)
		}
	}
	for len(b.resolved) > maxPermResolvedPerKey {
		var oldestID string
		var oldestAt time.Time
		first := true
		for id, rec := range b.resolved {
			if first || rec.at.Before(oldestAt) {
				oldestID = id
				oldestAt = rec.at
				first = false
			}
		}
		if first {
			break
		}
		delete(b.resolved, oldestID)
	}
}

func permLaunchTargetKey(tgt permLaunchTarget) string {
	if tgt.isTmux() {
		sid := tgt.TmuxSessionID
		if sid == "" {
			sid = "name:" + tgt.TmuxSession
		}
		return "tmux:" + tgt.TmuxSocket + "\x00" + sid + "\x00" + tgt.TmuxPane
	}
	h := tgt.herdrSocketHash()
	return "herdr:" + hex.EncodeToString(h[:]) + "\x00" + tgt.HerdrWorkspace + "\x00" + tgt.Pane
}

func (p *permHookStore) pruneReleasedSubagentLocked(b *permHostBucket, now time.Time) {
	if b == nil || len(b.releasedSubagent) == 0 {
		return
	}
	for id, rel := range b.releasedSubagent {
		refTime := rel.prompt.ReleasedAt
		if rel.consumed && !rel.consumedAt.IsZero() {
			refTime = rel.consumedAt
		}
		if now.Sub(refTime) > releasedSubagentTTL {
			delete(b.releasedSubagent, id)
		}
	}

	// Enforce per-agent active cap (oldest ReleasedAt evicted first).
	perAgent := make(map[string][]string)
	var consumedIDs []string
	for id, rel := range b.releasedSubagent {
		if rel.consumed {
			consumedIDs = append(consumedIDs, id)
			continue
		}
		tgt := p.targetForEntryLocked(rel.launchToken, rel.target)
		k := permLaunchTargetKey(tgt)
		perAgent[k] = append(perAgent[k], id)
	}
	for _, ids := range perAgent {
		if len(ids) <= maxReleasedSubagentPerAgent {
			continue
		}
		sort.Slice(ids, func(i, j int) bool {
			ai := b.releasedSubagent[ids[i]].prompt.ReleasedAt
			aj := b.releasedSubagent[ids[j]].prompt.ReleasedAt
			if !ai.Equal(aj) {
				return ai.Before(aj)
			}
			return ids[i] < ids[j]
		})
		for i := 0; i < len(ids)-maxReleasedSubagentPerAgent; i++ {
			delete(b.releasedSubagent, ids[i])
		}
	}
	if len(consumedIDs) > maxConsumedReleasedPerBucket {
		sort.Slice(consumedIDs, func(i, j int) bool {
			ai := b.releasedSubagent[consumedIDs[i]].consumedAt
			aj := b.releasedSubagent[consumedIDs[j]].consumedAt
			if !ai.Equal(aj) {
				return ai.Before(aj)
			}
			return consumedIDs[i] < consumedIDs[j]
		})
		for i := 0; i < len(consumedIDs)-maxConsumedReleasedPerBucket; i++ {
			delete(b.releasedSubagent, consumedIDs[i])
		}
	}
}

func (p *permHookStore) updateReleasedSubagentLocked(b *permHostBucket, req proto.PermissionRequestInfo, target permLaunchTarget, backend permBackendIdentity, reason string, now time.Time) {
	if b == nil || req.ID == "" {
		return
	}
	if reason == proto.PermissionReasonToTerminal || reason == proto.PermissionReasonTimeout {
		if req.AgentID == "" {
			return
		}
		if b.releasedSubagent == nil {
			b.releasedSubagent = make(map[string]releasedSubagentEntry)
		}
		// Never overwrite or resurrect an existing (active or consumed) record
		// when both the release RPC and the async resolved event report the same ID.
		if _, exists := b.releasedSubagent[req.ID]; !exists {
			if prompt, ok := convo.ExtractReleasedSubagentPrompt(req.ID, req.ToolName, req.ToolInput, req.CWD, req.AgentID, req.AgentType, now); ok {
				sid := normalizeSessionID(req.SessionID)
				if !isValidLocatedSID(sid) {
					sid = ""
				}
				b.releasedSubagent[req.ID] = releasedSubagentEntry{
					prompt:      prompt,
					launchToken: req.LaunchToken,
					target:      target,
					backend:     backend,
					sessionID:   sid,
					createdAtMs: req.CreatedAtMs,
				}
			}
		}
		p.pruneReleasedSubagentLocked(b, now)
		return
	}
	// Any non-release terminal state (corral, terminal, closed, shutdown) ends
	// the request: drop any remembered release record for this ID.
	delete(b.releasedSubagent, req.ID)
	p.pruneReleasedSubagentLocked(b, now)
}

func matchesReleasedBackend(ctx permSessionCtx, rel releasedSubagentEntry) bool {
	if rel.backend.HostConfig != "" && ctx.HostConfig != rel.backend.HostConfig {
		return false
	}
	if rel.backend.HostFingerprint != "" && ctx.HostFingerprint != rel.backend.HostFingerprint {
		return false
	}
	if rel.backend.SSHUser != "" && ctx.SSHUser != rel.backend.SSHUser {
		return false
	}
	if rel.backend.BootID != "" && ctx.BootID != rel.backend.BootID {
		return false
	}
	if rel.backend.ProcPID > 0 && rel.backend.ProcStart > 0 && (ctx.ProcPID != rel.backend.ProcPID || ctx.ProcStart != rel.backend.ProcStart) {
		return false
	}
	if rel.sessionID != "" && len(ctx.ClaudeSessionIDs) > 0 {
		matchedSID := false
		for _, sid := range ctx.ClaudeSessionIDs {
			if strings.EqualFold(sid, rel.sessionID) {
				matchedSID = true
				break
			}
		}
		if !matchedSID {
			return false
		}
	}
	return true
}

// matchReleasedSubagent matches a parsed subagent screen prompt against active,
// unexpired, unconsumed released subagent requests for ctx's exact launch
// target and backend/process identity. Fail-closed: returns InstanceOK only
// when exactly one record matches.
func (p *permHookStore) matchReleasedSubagent(ctx permSessionCtx, sem *convo.PromptSemantic) convo.ClaudeInstanceMatch {
	if ctx.OwnerID <= 0 || ctx.HostID <= 0 || ctx.WebSessionID == "" || sem == nil || strings.TrimSpace(sem.AgentType) == "" {
		return convo.ClaudeInstanceMatch{Status: convo.InstanceNotFound}
	}
	now := p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	b := p.bucketLocked(ctx.OwnerID, ctx.HostID, false)
	if b == nil || len(b.releasedSubagent) == 0 {
		return convo.ClaudeInstanceMatch{Status: convo.InstanceNotFound}
	}
	p.pruneReleasedSubagentLocked(b, now)
	var cands []convo.ReleasedSubagentPrompt
	for _, rel := range b.releasedSubagent {
		if rel.consumed || now.Sub(rel.prompt.ReleasedAt) > releasedSubagentTTL {
			continue
		}
		tgt := p.targetForEntryLocked(rel.launchToken, rel.target)
		if !matchesLaunchTarget(ctx, tgt) || !matchesReleasedBackend(ctx, rel) {
			continue
		}
		cands = append(cands, rel.prompt)
	}
	return convo.MatchReleasedSubagentPrompts(cands, sem)
}

// consumeReleasedSubagent marks a released subagent request as answered so it
// can never authorize a second screen reply (one answer per release).
func (p *permHookStore) consumeReleasedSubagent(ownerID, hostID int64, reqID string) bool {
	if ownerID <= 0 || hostID <= 0 || reqID == "" {
		return false
	}
	now := p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.isHostDeletedLocked(ownerID, hostID) {
		return false
	}
	b := p.bucketLocked(ownerID, hostID, false)
	if b == nil || len(b.releasedSubagent) == 0 {
		return false
	}
	rel, ok := b.releasedSubagent[reqID]
	if !ok || rel.consumed {
		return false
	}
	rel.consumed = true
	rel.consumedAt = now
	b.releasedSubagent[reqID] = rel
	p.pruneReleasedSubagentLocked(b, now)
	return true
}

// invalidateReleasedSubagentForPane marks any unconsumed released subagent
// records belonging to ctx that were released at or before before as consumed,
// because the pane left waiting (meaning the terminal prompt was already answered).
func (p *permHookStore) invalidateReleasedSubagentForPane(ctx permSessionCtx, before time.Time) {
	if p == nil || ctx.OwnerID <= 0 || ctx.HostID <= 0 || ctx.WebSessionID == "" {
		return
	}
	now := p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	b := p.bucketLocked(ctx.OwnerID, ctx.HostID, false)
	if b == nil || len(b.releasedSubagent) == 0 {
		return
	}
	changed := false
	for id, rel := range b.releasedSubagent {
		if rel.consumed || rel.prompt.ReleasedAt.After(before) {
			continue
		}
		tgt := p.targetForEntryLocked(rel.launchToken, rel.target)
		if !matchesLaunchTarget(ctx, tgt) {
			continue
		}
		rel.consumed = true
		rel.consumedAt = now
		b.releasedSubagent[id] = rel
		changed = true
	}
	if changed {
		p.pruneReleasedSubagentLocked(b, now)
	}
}

func (p *permHookStore) upsertRequest(ownerID, hostID int64, req proto.PermissionRequestInfo, target permLaunchTarget) bool {
	ok, _, _ := p.upsertRequestTracked(ownerID, hostID, req, target)
	return ok
}

func (p *permHookStore) upsertRequestTracked(ownerID, hostID int64, req proto.PermissionRequestInfo, target permLaunchTarget) (ok bool, isNew bool, capReason string) {
	return p.upsertRequestTrackedWithBackend(ownerID, hostID, req, target, permBackendIdentity{})
}

func (p *permHookStore) upsertRequestTrackedWithBackend(ownerID, hostID int64, req proto.PermissionRequestInfo, target permLaunchTarget, backend permBackendIdentity) (ok bool, isNew bool, capReason string) {
	if ownerID <= 0 || hostID <= 0 || req.ID == "" || !proto.ValidPermissionToolName(req.ToolName) {
		return false, false, ""
	}
	if proto.NormalizePermissionAgentKind(req.AgentKind) == proto.PermissionAgentOpenCode {
		if strings.TrimSpace(req.SessionID) == "" {
			return false, false, ""
		}
		target = permLaunchTarget{OwnerID: ownerID, HostID: hostID}
	} else if target.OwnerID != ownerID || target.HostID != hostID {
		return false, false, ""
	}
	now := p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.isHostDeletedLocked(ownerID, hostID) {
		return false, false, ""
	}
	b := p.bucketLocked(ownerID, hostID, true)
	if rec, alreadyResolved := b.resolved[req.ID]; alreadyResolved {
		if rec.reason != proto.PermissionReasonDisconnected {
			return false, false, ""
		}
		// Transient SSH disconnect did not resolve the hook on the host.
		delete(b.resolved, req.ID)
	}
	if prev, existed := b.pending[req.ID]; existed {
		if reason := p.checkPendingCapLocked(b, req, req.ID); reason != "" {
			return false, false, reason
		}
		prev.req = req
		prev.target = target
		prev.backend = mergePermBackendIdentity(prev.backend, backend)
		if proto.NormalizePermissionAgentKind(req.AgentKind) == proto.PermissionAgentDevin {
			prev.submitDeadlineAt, prev.submitExpired = mergeDevinLocalDeadline(prev.submitDeadlineAt, prev.submitExpired, req, now)
		}
		b.pending[req.ID] = prev
		return true, false, ""
	}
	if reason := p.checkPendingCapLocked(b, req, ""); reason != "" {
		return false, false, reason
	}
	p.seq++
	var subDL time.Time
	var subExp bool
	if proto.NormalizePermissionAgentKind(req.AgentKind) == proto.PermissionAgentDevin {
		subDL, subExp = computeDevinLocalDeadline(req, now)
	}
	b.pending[req.ID] = permPendingEntry{
		req:              req,
		target:           target,
		backend:          backend,
		addedSeq:         p.seq,
		receivedAt:       now,
		submitDeadlineAt: subDL,
		submitExpired:    subExp,
	}
	delete(b.overflowReleasing, req.ID)
	p.invalidatePriorReleasedSubagentLocked(b, req, now)
	return true, true, ""
}

func (p *permHookStore) markResolved(ownerID, hostID int64, ev proto.PermissionResolvedEventData, target permLaunchTarget) string {
	return p.markResolvedWithBackend(ownerID, hostID, ev, target, permBackendIdentity{})
}

func (p *permHookStore) markResolvedWithBackend(ownerID, hostID int64, ev proto.PermissionResolvedEventData, target permLaunchTarget, backend permBackendIdentity) string {
	if ownerID <= 0 || hostID <= 0 || ev.ID == "" {
		return ""
	}
	now := p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.isHostDeletedLocked(ownerID, hostID) {
		return ""
	}
	b := p.bucketLocked(ownerID, hostID, true)
	ent, existed := b.pending[ev.ID]
	delete(b.pending, ev.ID)
	delete(b.overflowReleasing, ev.ID)
	var req proto.PermissionRequestInfo
	var mergedBackend permBackendIdentity
	if existed {
		req = ent.req
		mergedBackend = mergePermBackendIdentity(ent.backend, backend)
		if target.OwnerID == 0 {
			target = ent.target
		}
	} else if prev, ok := b.resolved[ev.ID]; ok {
		req = prev.req
		mergedBackend = mergePermBackendIdentity(prev.backend, backend)
		if target.OwnerID == 0 {
			target = prev.target
		}
	} else {
		mergedBackend = backend
		req = proto.PermissionRequestInfo{
			ID:             ev.ID,
			AgentKind:      ev.AgentKind,
			Kind:           ev.Kind,
			LaunchToken:    ev.LaunchToken,
			SessionID:      ev.SessionID,
			TranscriptPath: ev.TranscriptPath,
			ToolName:       ev.ToolName,
			AgentID:        ev.AgentID,
			AgentType:      ev.AgentType,
		}
	}
	reason := parsePermResolvedReason(ev.Reason)
	b.resolved[ev.ID] = permResolvedRec{
		req:      req,
		target:   target,
		backend:  mergedBackend,
		reason:   reason,
		behavior: ev.Behavior,
		at:       now,
	}
	p.updateReleasedSubagentLocked(b, req, target, mergedBackend, reason, now)
	p.pruneResolvedLocked(b, now)
	return req.SessionID
}

type permSyncOverflow struct {
	req    proto.PermissionRequestInfo
	reason string
}

// syncHost reconciles pending requests for (ownerID, hostID) against a
// permission.list snapshot whose collection began at syncBeforeSeq.
//   - Requests previously marked disconnected are restored to pending if
//     permission.list reports them still pending on the host.
//   - Requests added via live events after syncBeforeSeq (addedSeq > syncBeforeSeq)
//     are never closed by a stale snapshot taken before they arrived.
func (p *permHookStore) syncHost(ownerID, hostID int64, reqs []resolvedLaunchReq, syncBeforeSeq uint64) (changed []permLaunchTarget, changedOCSessions []string) {
	ch, oc, _ := p.syncHostWithOverflow(ownerID, hostID, reqs, syncBeforeSeq)
	return ch, oc
}

func (p *permHookStore) syncHostWithOverflow(ownerID, hostID int64, reqs []resolvedLaunchReq, syncBeforeSeq uint64) (changed []permLaunchTarget, changedOCSessions []string, overflow []permSyncOverflow) {
	if ownerID <= 0 || hostID <= 0 {
		return nil, nil, nil
	}
	now := p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.isHostDeletedLocked(ownerID, hostID) {
		return nil, nil, nil
	}
	if p.forgottenUserSeq != nil {
		if fseq := p.forgottenUserSeq[ownerID]; fseq > 0 && syncBeforeSeq < fseq {
			return nil, nil, nil
		}
	}
	b := p.bucketLocked(ownerID, hostID, len(reqs) > 0)
	if b == nil {
		return nil, nil, nil
	}
	live := make(map[string]resolvedLaunchReq, len(reqs))
	for _, item := range reqs {
		if item.req.ID == "" || !proto.ValidPermissionToolName(item.req.ToolName) {
			continue
		}
		live[item.req.ID] = item
	}
	ocSeen := make(map[string]struct{})
	addChanged := func(req proto.PermissionRequestInfo, tgt permLaunchTarget) {
		if proto.NormalizePermissionAgentKind(req.AgentKind) == proto.PermissionAgentOpenCode {
			if req.SessionID != "" {
				if _, dup := ocSeen[req.SessionID]; !dup {
					ocSeen[req.SessionID] = struct{}{}
					changedOCSessions = append(changedOCSessions, req.SessionID)
				}
			}
			return
		}
		changed = append(changed, tgt)
	}
	for id, oldEnt := range b.pending {
		if _, ok := live[id]; !ok {
			// Do not close a request that arrived after this snapshot began.
			if oldEnt.addedSeq > syncBeforeSeq {
				continue
			}
			delete(b.pending, id)
			delete(b.releasedSubagent, id)
			b.resolved[id] = permResolvedRec{
				req:    oldEnt.req,
				target: oldEnt.target,
				reason: proto.PermissionReasonClosed,
				at:     now,
			}
			addChanged(oldEnt.req, oldEnt.target)
		}
	}
	for _, item := range reqs {
		id := item.req.ID
		if id == "" || !proto.ValidPermissionToolName(item.req.ToolName) {
			continue
		}
		if rec, resolved := b.resolved[id]; resolved {
			if rec.reason != proto.PermissionReasonDisconnected {
				continue
			}
			// Request survived the SSH reconnect and is still pending on corrald.
			delete(b.resolved, id)
		}
		if prev, existed := b.pending[id]; existed {
			if capReason := p.checkPendingCapLocked(b, item.req, id); capReason != "" {
				overflow = append(overflow, permSyncOverflow{req: item.req, reason: capReason})
				continue
			}
			prev.req = item.req
			prev.target = item.target
			prev.backend = mergePermBackendIdentity(prev.backend, item.backend)
			if proto.NormalizePermissionAgentKind(item.req.AgentKind) == proto.PermissionAgentDevin {
				prev.submitDeadlineAt, prev.submitExpired = mergeDevinLocalDeadline(prev.submitDeadlineAt, prev.submitExpired, item.req, now)
			}
			b.pending[id] = prev
			continue
		}
		if capReason := p.checkPendingCapLocked(b, item.req, ""); capReason != "" {
			overflow = append(overflow, permSyncOverflow{req: item.req, reason: capReason})
			continue
		}
		p.seq++
		var subDL time.Time
		var subExp bool
		if proto.NormalizePermissionAgentKind(item.req.AgentKind) == proto.PermissionAgentDevin {
			subDL, subExp = computeDevinLocalDeadline(item.req, now)
		}
		b.pending[id] = permPendingEntry{
			req:              item.req,
			target:           item.target,
			backend:          item.backend,
			addedSeq:         p.seq,
			receivedAt:       now,
			submitDeadlineAt: subDL,
			submitExpired:    subExp,
		}
		delete(b.overflowReleasing, id)
		p.invalidatePriorReleasedSubagentLocked(b, item.req, now)
		addChanged(item.req, item.target)
	}
	// Drop finished overflow markers for requests no longer present on the host.
	for id, st := range b.overflowReleasing {
		if _, stillLive := live[id]; !stillLive && !st.inFlight {
			delete(b.overflowReleasing, id)
		}
	}
	p.pruneResolvedLocked(b, now)
	return changed, changedOCSessions, overflow
}

func (p *permHookStore) onHostDisconnected(ownerID, hostID int64) (affected []permLaunchTarget, affectedOCSessions []string) {
	if ownerID <= 0 || hostID <= 0 {
		return nil, nil
	}
	now := p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.isHostDeletedLocked(ownerID, hostID) {
		return nil, nil
	}
	b := p.bucketLocked(ownerID, hostID, false)
	if b == nil {
		return nil, nil
	}
	for id, st := range b.overflowReleasing {
		if st.inFlight {
			st.inFlight = false
			b.overflowReleasing[id] = st
		}
	}
	// Disconnect invalidates all released-subagent records for this host so a
	// later reconnect or host repoint can never reuse an old host's release.
	clear(b.releasedSubagent)
	if len(b.pending) == 0 {
		return nil, nil
	}
	ocSeen := make(map[string]struct{})
	for id, ent := range b.pending {
		delete(b.pending, id)
		b.resolved[id] = permResolvedRec{
			req:    ent.req,
			target: ent.target,
			reason: proto.PermissionReasonDisconnected,
			at:     now,
		}
		if proto.NormalizePermissionAgentKind(ent.req.AgentKind) == proto.PermissionAgentOpenCode {
			if ent.req.SessionID != "" {
				if _, dup := ocSeen[ent.req.SessionID]; !dup {
					ocSeen[ent.req.SessionID] = struct{}{}
					affectedOCSessions = append(affectedOCSessions, ent.req.SessionID)
				}
			}
		} else {
			affected = append(affected, ent.target)
		}
	}
	p.pruneResolvedLocked(b, now)
	return affected, affectedOCSessions
}

// invalidateHostBackend clears all released-subagent records and disconnects
// pending permission requests when a host record is repointed, its SSH user or
// connection config changes, or a new host key is accepted, WITHOUT marking
// the host as deleted.
func (p *permHookStore) invalidateHostBackend(ownerID, hostID int64) {
	if p == nil || ownerID <= 0 || hostID <= 0 {
		return
	}
	_, _ = p.onHostDisconnected(ownerID, hostID)
}

func (p *permHookStore) forgetHost(ownerID, hostID int64) {
	if p == nil || ownerID <= 0 || hostID <= 0 {
		return
	}
	now := p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seq++
	key := permScopeKey{ownerID: ownerID, hostID: hostID}
	if p.deletedHosts == nil {
		p.deletedHosts = make(map[permScopeKey]time.Time)
	}
	p.deletedHosts[key] = now
	p.pruneDeletedHostsLocked(now)
	delete(p.buckets, key)
	for tok, tgt := range p.launches {
		if tgt.OwnerID == ownerID && tgt.HostID == hostID {
			delete(p.launches, tok)
		}
	}
}

func (p *permHookStore) forgetUser(ownerID int64) {
	if ownerID <= 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seq++
	if p.forgottenUserSeq == nil {
		p.forgottenUserSeq = make(map[int64]uint64)
	}
	p.forgottenUserSeq[ownerID] = p.seq
	for k := range p.buckets {
		if k.ownerID == ownerID {
			delete(p.buckets, k)
		}
	}
	for tok, tgt := range p.launches {
		if tgt.OwnerID == ownerID {
			delete(p.launches, tok)
		}
	}
}

func (p *permHookStore) lookup(ownerID, hostID int64, reqID string) (permHookLookup, bool) {
	if ownerID <= 0 || hostID <= 0 || reqID == "" {
		return permHookLookup{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	b := p.bucketLocked(ownerID, hostID, false)
	if b == nil {
		return permHookLookup{}, false
	}
	if ent, ok := b.pending[reqID]; ok {
		return permHookLookup{
			req:              ent.req,
			pending:          true,
			receivedAt:       ent.receivedAt,
			submitDeadlineAt: ent.submitDeadlineAt,
			submitExpired:    ent.submitExpired,
		}, true
	}
	if rec, ok := b.resolved[reqID]; ok {
		return permHookLookup{
			req:      rec.req,
			pending:  false,
			reason:   rec.reason,
			behavior: rec.behavior,
		}, true
	}
	return permHookLookup{}, false
}

func matchesLaunchTarget(ctx permSessionCtx, tgt permLaunchTarget) bool {
	if ctx.OwnerID <= 0 || ctx.HostID <= 0 || ctx.WebSessionID == "" {
		return false
	}
	if tgt.OwnerID != ctx.OwnerID || tgt.HostID != ctx.HostID {
		return false
	}
	if tgt.isTmux() {
		if ctx.Persistence != "tmux" {
			return false
		}
		if ctx.TmuxSocket != tgt.TmuxSocket {
			return false
		}
		if tgt.TmuxSessionID != "" {
			if ctx.TmuxSessionID == "" || ctx.TmuxSessionID != tgt.TmuxSessionID {
				return false
			}
		} else {
			if tgt.TmuxSession == "" || ctx.TmuxSession != tgt.TmuxSession {
				return false
			}
		}
		if tgt.TmuxPane != "" && ctx.Pane != "" {
			return ctx.Pane == tgt.TmuxPane
		}
		return true
	}
	if ctx.Persistence != store.PersistHerdr || ctx.HerdrSocket == "" {
		return false
	}
	tgtHash := tgt.herdrSocketHash()
	if tgtHash == ([16]byte{}) || herdrSocketHash(ctx.HerdrSocket) != tgtHash {
		return false
	}
	if tgt.Pane == "" || ctx.Pane != tgt.Pane {
		return false
	}
	if tgt.HerdrWorkspace != "" && ctx.HerdrWorkspace != "" && ctx.HerdrWorkspace != tgt.HerdrWorkspace {
		return false
	}
	return true
}

func matchesCodexLaunchTarget(ctx permSessionCtx, tgt permLaunchTarget) bool {
	if ctx.OwnerID <= 0 || ctx.HostID <= 0 || ctx.WebSessionID == "" {
		return false
	}
	if tgt.OwnerID != ctx.OwnerID || tgt.HostID != ctx.HostID {
		return false
	}
	if tgt.WebSessionID == "" || ctx.WebSessionID != tgt.WebSessionID {
		return false
	}
	if tgt.isTmux() {
		if ctx.Persistence != "tmux" {
			return false
		}
		if ctx.TmuxSocket != tgt.TmuxSocket {
			return false
		}
		if tgt.TmuxSessionID != "" {
			if ctx.TmuxSessionID == "" || ctx.TmuxSessionID != tgt.TmuxSessionID {
				return false
			}
		} else {
			if tgt.TmuxSession == "" || ctx.TmuxSession != tgt.TmuxSession {
				return false
			}
		}
		// Never wildcard-match missing pane on either side for Codex.
		if tgt.TmuxPane == "" || ctx.Pane == "" || ctx.Pane != tgt.TmuxPane {
			return false
		}
		return true
	}
	if ctx.Persistence != store.PersistHerdr || ctx.HerdrSocket == "" {
		return false
	}
	tgtHash := tgt.herdrSocketHash()
	if tgtHash == ([16]byte{}) || herdrSocketHash(ctx.HerdrSocket) != tgtHash {
		return false
	}
	if tgt.Pane == "" || ctx.Pane == "" || ctx.Pane != tgt.Pane {
		return false
	}
	if tgt.HerdrWorkspace != "" && ctx.HerdrWorkspace != "" && ctx.HerdrWorkspace != tgt.HerdrWorkspace {
		return false
	}
	return true
}

func codexThreadMatches(ctxThreadID, reqSessionID string) bool {
	want := strings.ToLower(strings.TrimSpace(ctxThreadID))
	got := strings.ToLower(strings.TrimSpace(reqSessionID))
	return want != "" && got != "" && want == got
}

func matchesOpenCodeSessionCtx(ctx permSessionCtx, reqSessionID string) bool {
	if ctx.OwnerID <= 0 || ctx.HostID <= 0 || ctx.WebSessionID == "" {
		return false
	}
	if ctx.Persistence != "tmux" && ctx.Persistence != store.PersistHerdr {
		return false
	}
	if !ctx.OCService || ctx.Pane == "" || !validSessionPane(ctx.Persistence, ctx.Pane) {
		return false
	}
	want := strings.TrimSpace(ctx.OCSessionID)
	got := strings.TrimSpace(reqSessionID)
	return want != "" && got != "" && ocSessionID.MatchString(want) && want == got
}

// matchAllForConversation returns all pending PermissionRequests whose launch
// target matches ctx, ordered by arrival (oldest first), or the most recent
// resolution outcome within permOutcomeTTL when none is pending. When
// subagentID is non-empty, matches are restricted to that subagent's agent_id.
func (p *permHookStore) matchAllForConversation(ctx permSessionCtx, agent, subagentID string) ([]convoPermissionRequest, *convoPermissionOutcome) {
	if ctx.OwnerID <= 0 || ctx.HostID <= 0 || ctx.WebSessionID == "" {
		return nil, nil
	}
	if agent != "" && agent != proto.PermissionAgentClaude && agent != proto.PermissionAgentCodex && agent != proto.PermissionAgentOpenCode && agent != proto.PermissionAgentDevin {
		return nil, nil
	}
	now := p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	b := p.bucketLocked(ctx.OwnerID, ctx.HostID, false)
	if b == nil {
		return nil, nil
	}
	type matchedEntry struct {
		req              proto.PermissionRequestInfo
		addedSeq         uint64
		receivedAt       time.Time
		submitDeadlineAt time.Time
		submitExpired    bool
	}
	var matches []matchedEntry
	for _, ent := range b.pending {
		reqAgent := proto.NormalizePermissionAgentKind(ent.req.AgentKind)
		if agent != "" && reqAgent != agent {
			continue
		}
		if subagentID != "" && ent.req.AgentID != subagentID {
			continue
		}
		if reqAgent == proto.PermissionAgentCodex {
			if ent.req.ExpiresAtMs > 0 && now.UnixMilli() >= ent.req.ExpiresAtMs {
				continue
			}
			if !codexThreadMatches(ctx.ThreadID, ent.req.SessionID) {
				continue
			}
			tgt := p.targetForEntryLocked(ent.req.LaunchToken, ent.target)
			if !matchesCodexLaunchTarget(ctx, tgt) {
				continue
			}
			matches = append(matches, matchedEntry{
				req:        ent.req,
				addedSeq:   ent.addedSeq,
				receivedAt: ent.receivedAt,
			})
			continue
		}
		if reqAgent == proto.PermissionAgentOpenCode {
			if ent.req.ExpiresAtMs > 0 && now.UnixMilli() >= ent.req.ExpiresAtMs {
				continue
			}
			if !matchesOpenCodeSessionCtx(ctx, ent.req.SessionID) {
				continue
			}
			matches = append(matches, matchedEntry{
				req:        ent.req,
				addedSeq:   ent.addedSeq,
				receivedAt: ent.receivedAt,
			})
			continue
		}
		if reqAgent == proto.PermissionAgentDevin {
			if remMs, ok := devinRemainingFromLocalDeadline(ent.req, ent.receivedAt, ent.submitDeadlineAt, ent.submitExpired, now); ok && remMs <= 0 {
				continue
			}
			if strings.TrimSpace(ctx.DevinSessionID) == "" || strings.TrimSpace(ent.req.SessionID) == "" || strings.TrimSpace(ctx.DevinSessionID) != strings.TrimSpace(ent.req.SessionID) {
				continue
			}
			tgt := p.targetForEntryLocked(ent.req.LaunchToken, ent.target)
			if !matchesLaunchTarget(ctx, tgt) {
				continue
			}
			matches = append(matches, matchedEntry{
				req:              ent.req,
				addedSeq:         ent.addedSeq,
				receivedAt:       ent.receivedAt,
				submitDeadlineAt: ent.submitDeadlineAt,
				submitExpired:    ent.submitExpired,
			})
			continue
		}
		if ent.req.ExpiresAtMs > 0 && now.UnixMilli() > ent.req.ExpiresAtMs+5000 {
			continue
		}
		tgt := p.targetForEntryLocked(ent.req.LaunchToken, ent.target)
		if matchesLaunchTarget(ctx, tgt) {
			matches = append(matches, matchedEntry{
				req:        ent.req,
				addedSeq:   ent.addedSeq,
				receivedAt: ent.receivedAt,
			})
		}
	}
	if len(matches) > 0 {
		sort.Slice(matches, func(i, j int) bool {
			if matches[i].req.CreatedAtMs != matches[j].req.CreatedAtMs {
				return matches[i].req.CreatedAtMs < matches[j].req.CreatedAtMs
			}
			if matches[i].addedSeq != matches[j].addedSeq {
				return matches[i].addedSeq < matches[j].addedSeq
			}
			return matches[i].req.ID < matches[j].req.ID
		})
		out := make([]convoPermissionRequest, 0, len(matches))
		for _, m := range matches {
			item := convoPermissionRequest{
				ID:                    m.req.ID,
				AgentKind:             m.req.AgentKind,
				Kind:                  m.req.Kind,
				ToolUseID:             m.req.ToolUseID,
				ToolName:              m.req.ToolName,
				ToolInput:             m.req.ToolInput,
				PermissionMode:        m.req.PermissionMode,
				PermissionSuggestions: m.req.PermissionSuggestions,
				PlanTruncated:         m.req.PlanTruncated,
				AllowDisabled:         m.req.AllowDisabled,
				AgentID:               m.req.AgentID,
				AgentType:             m.req.AgentType,
				CreatedAtMs:           m.req.CreatedAtMs,
				ExpiresAtMs:           m.req.ExpiresAtMs,
				WebSubmitDeadlineMs:   m.req.WebSubmitDeadlineMs,
			}
			normAgent := proto.NormalizePermissionAgentKind(m.req.AgentKind)
			if normAgent == proto.PermissionAgentDevin {
				if remMs, ok := devinRemainingFromLocalDeadline(m.req, m.receivedAt, m.submitDeadlineAt, m.submitExpired, now); ok {
					item.RemainingMs = &remMs
				}
			} else if (m.req.AgentID != "" || normAgent == proto.PermissionAgentCodex || normAgent == proto.PermissionAgentOpenCode) && m.req.ExpiresAtMs > 0 {
				var remMs int64
				if m.req.CreatedAtMs > 0 && m.req.ExpiresAtMs > m.req.CreatedAtMs && !m.receivedAt.IsZero() {
					holdMs := m.req.ExpiresAtMs - m.req.CreatedAtMs
					elapsedMs := now.Sub(m.receivedAt).Milliseconds()
					if elapsedMs < 0 {
						elapsedMs = 0
					}
					remMs = holdMs - elapsedMs
				} else {
					remMs = m.req.ExpiresAtMs - now.UnixMilli()
				}
				if remMs < 0 {
					remMs = 0
				}
				item.RemainingMs = &remMs
			}
			out = append(out, item)
		}
		return out, nil
	}

	var latest *permResolvedRec
	for _, rec := range b.resolved {
		reqAgent := proto.NormalizePermissionAgentKind(rec.req.AgentKind)
		if agent != "" && reqAgent != agent {
			continue
		}
		if subagentID != "" && rec.req.AgentID != subagentID {
			continue
		}
		if now.Sub(rec.at) > permOutcomeTTL {
			continue
		}
		if reqAgent == proto.PermissionAgentOpenCode {
			if !matchesOpenCodeSessionCtx(ctx, rec.req.SessionID) {
				continue
			}
		} else {
			tgt := p.targetForEntryLocked(rec.req.LaunchToken, rec.target)
			if reqAgent == proto.PermissionAgentCodex {
				if !codexThreadMatches(ctx.ThreadID, rec.req.SessionID) || !matchesCodexLaunchTarget(ctx, tgt) {
					continue
				}
			} else if reqAgent == proto.PermissionAgentDevin {
				if strings.TrimSpace(ctx.DevinSessionID) == "" || strings.TrimSpace(ctx.DevinSessionID) != strings.TrimSpace(rec.req.SessionID) || !matchesLaunchTarget(ctx, tgt) {
					continue
				}
			} else if !matchesLaunchTarget(ctx, tgt) {
				continue
			}
		}
		if latest == nil || rec.at.After(latest.at) {
			cp := rec
			latest = &cp
		}
	}
	if latest != nil {
		return nil, &convoPermissionOutcome{
			ID:        latest.req.ID,
			AgentKind: latest.req.AgentKind,
			Kind:      latest.req.Kind,
			ToolName:  latest.req.ToolName,
			AgentID:   latest.req.AgentID,
			AgentType: latest.req.AgentType,
			Reason:    latest.reason,
			Behavior:  latest.behavior,
			AtMs:      latest.at.UnixMilli(),
		}
	}
	return nil, nil
}

// matchForConversation returns the oldest pending PermissionRequest whose
// launch target matches ctx (owner, host, and either herdr session+pane or
// tmux socket+session id[+pane]), or the most recent resolution outcome within
// permOutcomeTTL when none is pending.
func (p *permHookStore) matchForConversation(ctx permSessionCtx, agent string) (*convoPermissionRequest, *convoPermissionOutcome) {
	reqs, outcome := p.matchAllForConversation(ctx, agent, "")
	if len(reqs) > 0 {
		first := reqs[0]
		return &first, nil
	}
	return nil, outcome
}

// computeDevinLocalDeadline translates corrald's relative RemainingSubmitMs
// (plus explicit HasSubmitDeadline/WebSubmitExpired flags) into a local
// monotonic gateway deadline at arrival time `now`, immune to clock skew and
// distinguishing explicit 0ms remaining from an unset field (P2-08, Round 3 §16).
func computeDevinLocalDeadline(req proto.PermissionRequestInfo, now time.Time) (time.Time, bool) {
	if req.WebSubmitExpired || (req.HasSubmitDeadline && req.RemainingSubmitMs <= 0) {
		return now, true
	}
	if req.RemainingSubmitMs > 0 {
		return now.Add(time.Duration(req.RemainingSubmitMs) * time.Millisecond), false
	}
	if req.WebSubmitDeadlineMs > 0 && req.CreatedAtMs > 0 && req.WebSubmitDeadlineMs >= req.CreatedAtMs {
		budget := req.WebSubmitDeadlineMs - req.CreatedAtMs
		return now.Add(time.Duration(budget) * time.Millisecond), false
	}
	deadline := req.WebSubmitDeadlineMs
	if deadline <= 0 {
		deadline = req.ExpiresAtMs
	}
	if deadline > 0 {
		dl := time.UnixMilli(deadline)
		if !now.Before(dl) {
			return now, true
		}
		return dl, false
	}
	return time.Time{}, false
}

// mergeDevinLocalDeadline monotonically updates a pending Devin request's local
// deadline on reconnect/resync: takes min(prevDeadline, newDeadline) and never
// double-subtracts prior elapsed time against a refreshed RemainingSubmitMs (Round 3 §16).
func mergeDevinLocalDeadline(prevDL time.Time, prevExp bool, req proto.PermissionRequestInfo, now time.Time) (time.Time, bool) {
	if prevExp {
		return prevDL, true
	}
	candDL, candExp := computeDevinLocalDeadline(req, now)
	if candExp {
		return now, true
	}
	if prevDL.IsZero() {
		return candDL, false
	}
	if candDL.IsZero() {
		return prevDL, false
	}
	if candDL.Before(prevDL) {
		return candDL, false
	}
	return prevDL, false
}

func devinRemainingFromLocalDeadline(req proto.PermissionRequestInfo, receivedAt, localDeadline time.Time, expired bool, now time.Time) (int64, bool) {
	if expired || req.WebSubmitExpired || (req.HasSubmitDeadline && req.RemainingSubmitMs <= 0) {
		return 0, true
	}
	if !localDeadline.IsZero() {
		rem := localDeadline.Sub(now).Milliseconds()
		if rem < 0 {
			rem = 0
		}
		return rem, true
	}
	return devinRemainingSubmitMs(req, receivedAt, now)
}

// devinRemainingSubmitMs computes the remaining Devin web-submit budget using
// corrald's authoritative relative RemainingSubmitMs minus monotonic local
// elapsed time since receipt, making countdown & expiry immune to clock skew
// between the gateway and remote host (P2-08).
func devinRemainingSubmitMs(req proto.PermissionRequestInfo, receivedAt, now time.Time) (int64, bool) {
	if req.WebSubmitExpired || (req.HasSubmitDeadline && req.RemainingSubmitMs <= 0) {
		return 0, true
	}
	if req.RemainingSubmitMs > 0 && !receivedAt.IsZero() {
		elapsed := now.Sub(receivedAt).Milliseconds()
		if elapsed < 0 {
			elapsed = 0
		}
		rem := req.RemainingSubmitMs - elapsed
		if rem < 0 {
			rem = 0
		}
		return rem, true
	}
	if req.WebSubmitDeadlineMs > 0 && req.CreatedAtMs > 0 && req.WebSubmitDeadlineMs >= req.CreatedAtMs && !receivedAt.IsZero() {
		budget := req.WebSubmitDeadlineMs - req.CreatedAtMs
		elapsed := now.Sub(receivedAt).Milliseconds()
		if elapsed < 0 {
			elapsed = 0
		}
		rem := budget - elapsed
		if rem < 0 {
			rem = 0
		}
		return rem, true
	}
	deadline := req.WebSubmitDeadlineMs
	if deadline <= 0 {
		deadline = req.ExpiresAtMs
	}
	if deadline > 0 {
		rem := deadline - now.UnixMilli()
		if rem < 0 {
			rem = 0
		}
		return rem, true
	}
	return 0, false
}

func parsePermResolvedReason(reason string) string {
	r := strings.TrimSpace(reason)
	switch r {
	case proto.PermissionReasonCorral,
		proto.PermissionReasonTerminal,
		proto.PermissionReasonToTerminal,
		proto.PermissionReasonTimeout,
		proto.PermissionReasonClosed,
		proto.PermissionReasonShutdown,
		proto.PermissionReasonDisconnected,
		proto.PermissionReasonCircuitBreaker,
		proto.PermissionReasonBindingLost,
		proto.PermissionReasonNoWebClient,
		proto.PermissionReasonDuplicateCall:
		return r
	}
	lower := strings.ToLower(r)
	if strings.Contains(lower, "circuit_breaker") {
		return proto.PermissionReasonCircuitBreaker
	}
	if strings.Contains(lower, "binding_lost") {
		return proto.PermissionReasonBindingLost
	}
	if strings.Contains(lower, "no_web_client") {
		return proto.PermissionReasonNoWebClient
	}
	if strings.Contains(lower, "duplicate_call") {
		return proto.PermissionReasonDuplicateCall
	}
	if strings.Contains(lower, "to_terminal") {
		return proto.PermissionReasonToTerminal
	}
	if strings.Contains(lower, "terminal") {
		return proto.PermissionReasonTerminal
	}
	if strings.Contains(lower, "timeout") {
		return proto.PermissionReasonTimeout
	}
	if strings.Contains(lower, "corral") {
		return proto.PermissionReasonCorral
	}
	return proto.PermissionReasonClosed
}

func hasHostUserRef(refs []gw.HostUserRef, ownerID, hostID int64) bool {
	for _, ref := range refs {
		if ref.UserID == ownerID && ref.HostID == hostID {
			return true
		}
	}
	return false
}

func (s *Server) wakeMatchingPermissionSessions(tgt permLaunchTarget) {
	if s == nil || s.events == nil || s.terms == nil {
		return
	}
	if !tgt.isTmux() {
		if tgt.Pane == "" {
			return
		}
		for _, sess := range s.terms.Active(tgt.OwnerID, tgt.HostID) {
			if sess == nil {
				continue
			}
			pctx := s.permSessionCtx(sess, tgt.Pane)
			matched := false
			if tgt.WebSessionID != "" {
				matched = matchesCodexLaunchTarget(pctx, tgt)
			} else {
				matched = matchesLaunchTarget(pctx, tgt)
			}
			if matched {
				s.events.WakeConvoForPermission(tgt.OwnerID, tgt.HostID, sess.ID, tgt.Pane)
			}
		}
		return
	}
	for _, sess := range s.terms.Active(tgt.OwnerID, tgt.HostID) {
		if sess == nil {
			continue
		}
		if tgt.WebSessionID != "" {
			if matchesCodexLaunchTarget(s.permSessionCtx(sess, tgt.TmuxPane), tgt) {
				s.events.WakeConvoForTmuxPermission(tgt.OwnerID, tgt.HostID, sess.ID, tgt.TmuxPane)
			}
			continue
		}
		if matchesLaunchTarget(s.permSessionCtx(sess, ""), tgt) {
			s.events.WakeConvoForTmuxPermission(tgt.OwnerID, tgt.HostID, sess.ID, tgt.TmuxPane)
		}
	}
}

func (s *Server) wakeResolvedPermission(ownerID, hostID int64, req proto.PermissionRequestInfo, tgt permLaunchTarget) {
	if proto.NormalizePermissionAgentKind(req.AgentKind) == proto.PermissionAgentOpenCode {
		s.wakeMatchingOpenCodeSessions(ownerID, hostID, req.SessionID)
		return
	}
	s.wakeMatchingPermissionSessions(tgt)
}

func isOverflowReleaseDoneErr(err error) bool {
	if err == nil {
		return true
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "not_found") || strings.Contains(low, "not found") || strings.Contains(low, "already")
}

func (p *permHookStore) dismissPendingForHost(ownerID, hostID int64, id string) (bool, string) {
	if p == nil || ownerID <= 0 || hostID <= 0 || id == "" {
		return false, ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	b := p.bucketLocked(ownerID, hostID, false)
	if b == nil {
		return false, ""
	}
	ent, ok := b.pending[id]
	if !ok {
		return false, ""
	}
	delete(b.pending, id)
	return true, ent.req.SessionID
}

func (s *Server) handlePermissionOverflow(ownerID, hostID int64, req proto.PermissionRequestInfo, capReason string) {
	if s == nil || req.ID == "" {
		return
	}
	shouldStart, shouldAudit := s.permHooks.beginOverflowRelease(ownerID, hostID, req, capReason)
	if !shouldStart {
		return
	}
	agentKind := proto.NormalizePermissionAgentKind(req.AgentKind)
	if shouldAudit {
		if s.log != nil {
			s.log.Warn("gateway pending permission cap reached; releasing to terminal",
				"user_id", ownerID,
				"host_id", hostID,
				"request_id", req.ID,
				"agent", agentKind,
				"tool", req.ToolName,
				"reason", capReason,
			)
		}
		if s.store != nil {
			go func() {
				actx, cancel := context.WithTimeout(context.Background(), auditWriteTimeout)
				defer cancel()
				uid := ownerID
				target := fmt.Sprintf("host %d", hostID)
				if h, err := s.store.Host(actx, ownerID, hostID); err == nil && h != nil {
					target = hostTarget(h)
				}
				_ = s.store.Audit(actx, &uid, "", "session.permission_overflow", target, "", map[string]any{
					"request_id": req.ID,
					"agent":      agentKind,
					"tool":       req.ToolName,
					"reason":     capReason,
				})
			}()
		}
	}
	// Review #13: OpenCode requests are shared across all host records bound to
	// the same host daemon, and daemon permission.release broadcasts resolution
	// to every sibling record without answering OpenCode. On single-record
	// overflow, dismiss ONLY this record's local card and do NOT invoke
	// permission.release.
	if agentKind == proto.PermissionAgentOpenCode {
		removed, sid := s.permHooks.dismissPendingForHost(ownerID, hostID, req.ID)
		if removed {
			if sid == "" {
				sid = req.SessionID
			}
			s.wakeMatchingOpenCodeSessions(ownerID, hostID, sid)
		}
		s.permHooks.finishOverflowRelease(ownerID, hostID, req.ID, true)
		return
	}
	releaseFn := s.permHooks.overflowReleaseFn
	if releaseFn == nil {
		if s.corrald == nil {
			s.permHooks.finishOverflowRelease(ownerID, hostID, req.ID, false)
			return
		}
		releaseFn = func(ctx context.Context, uid, hid int64, id string) error {
			_, err := s.corrald.PermissionRelease(ctx, uid, hid, proto.PermissionReleaseParams{ID: id})
			return err
		}
	}
	retryDelay := s.permHooks.overflowRetryDelay
	if retryDelay <= 0 {
		retryDelay = 500 * time.Millisecond
	}
	go func() {
		succeeded := false
		for attempt := 0; attempt < maxOverflowReleaseAttempts; attempt++ {
			if s.closed.Load() || s.permHooks.isOverflowResolved(ownerID, hostID, req.ID) {
				succeeded = true
				break
			}
			rctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			err := releaseFn(rctx, ownerID, hostID, req.ID)
			cancel()
			if isOverflowReleaseDoneErr(err) {
				succeeded = true
				break
			}
			if attempt+1 < maxOverflowReleaseAttempts {
				time.Sleep(retryDelay * time.Duration(1<<attempt))
			}
		}
		s.permHooks.finishOverflowRelease(ownerID, hostID, req.ID, succeeded)
	}()
}

func (s *Server) onCorraldPermissionRequest(refs []gw.HostUserRef, req proto.PermissionRequestInfo) {
	if s == nil || len(refs) == 0 || req.ID == "" || !proto.ValidPermissionToolName(req.ToolName) {
		return
	}
	if proto.NormalizePermissionAgentKind(req.AgentKind) == proto.PermissionAgentOpenCode {
		if strings.TrimSpace(req.SessionID) == "" {
			return
		}
		for _, ref := range refs {
			if ref.UserID <= 0 || ref.HostID <= 0 || !s.openCodePermissionAllowed(ref.UserID, ref.HostID) {
				continue
			}
			stored, _, capReason := s.permHooks.upsertRequestTracked(ref.UserID, ref.HostID, req, permLaunchTarget{})
			if capReason != "" {
				s.handlePermissionOverflow(ref.UserID, ref.HostID, req, capReason)
				continue
			}
			if stored {
				s.wakeMatchingOpenCodeSessions(ref.UserID, ref.HostID, req.SessionID)
			}
		}
		return
	}
	reqAgent := proto.NormalizePermissionAgentKind(req.AgentKind)
	var (
		tgt permLaunchTarget
		ok  bool
	)
	if reqAgent == proto.PermissionAgentDevin {
		lctx, lcancel := context.WithTimeout(context.Background(), 2*time.Second)
		tgt, ok = s.lookupDevinLaunch(lctx, req.LaunchToken)
		lcancel()
	} else {
		tgt, ok = s.permHooks.lookupLaunch(req.LaunchToken)
	}
	if !ok || !hasHostUserRef(refs, tgt.OwnerID, tgt.HostID) {
		// Round 3 §5: Only release an orphaned Devin pending request if it
		// demonstrably belongs to THIS gateway instance AND matches one of
		// our own host refs' scopes — NEVER release another gateway's request!
		if reqAgent == proto.PermissionAgentDevin {
			if ref, owned := s.orphanDevinReleaseRef(refs, req); owned {
				reqID, reqScope, reqGW := req.ID, req.Scope, req.GatewayInstanceID
				go func() {
					rctx, rcancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer rcancel()
					_, _ = s.corrald.PermissionRelease(rctx, ref.UserID, ref.HostID, proto.PermissionReleaseParams{
						ID:                reqID,
						Scope:             reqScope,
						GatewayInstanceID: reqGW,
					})
				}()
			}
		}
		return
	}
	backend := s.permBackendIdentityFromRefs(refs, tgt)
	stored, isNew, capReason := s.permHooks.upsertRequestTrackedWithBackend(tgt.OwnerID, tgt.HostID, req, tgt, backend)
	if capReason != "" {
		s.handlePermissionOverflow(tgt.OwnerID, tgt.HostID, req, capReason)
		return
	}
	if !stored {
		return
	}
	s.wakeMatchingPermissionSessions(tgt)
	if isNew && req.AgentID != "" {
		go s.notifySubagentPermissionRequest(tgt, req)
	}
}

func (s *Server) onCorraldPermissionResolved(refs []gw.HostUserRef, ev proto.PermissionResolvedEventData) {
	if s == nil || len(refs) == 0 || ev.ID == "" {
		return
	}
	if proto.NormalizePermissionAgentKind(ev.AgentKind) == proto.PermissionAgentOpenCode {
		for _, ref := range refs {
			if ref.UserID <= 0 || ref.HostID <= 0 {
				continue
			}
			sid := s.permHooks.markResolved(ref.UserID, ref.HostID, ev, permLaunchTarget{})
			if sid == "" {
				sid = ev.SessionID
			}
			s.wakeMatchingOpenCodeSessions(ref.UserID, ref.HostID, sid)
		}
		return
	}
	var (
		tgt permLaunchTarget
		ok  bool
	)
	if proto.NormalizePermissionAgentKind(ev.AgentKind) == proto.PermissionAgentDevin {
		lctx, lcancel := context.WithTimeout(context.Background(), 2*time.Second)
		tgt, ok = s.lookupDevinLaunch(lctx, ev.LaunchToken)
		lcancel()
	} else {
		tgt, ok = s.permHooks.lookupLaunch(ev.LaunchToken)
	}
	if !ok || !hasHostUserRef(refs, tgt.OwnerID, tgt.HostID) {
		return
	}
	backend := s.permBackendIdentityFromRefs(refs, tgt)
	s.permHooks.markResolvedWithBackend(tgt.OwnerID, tgt.HostID, ev, tgt, backend)
	s.clearSubagentPermAlert(ev.ID)
	s.wakeMatchingPermissionSessions(tgt)
}

func (s *Server) onCorraldPermissionSync(refs []gw.HostUserRef, reqs []proto.PermissionRequestInfo, syncSeq uint64) {
	if s == nil || len(refs) == 0 {
		return
	}
	grouped := make(map[permScopeKey][]resolvedLaunchReq)
	var ocReqs []proto.PermissionRequestInfo
	for _, req := range reqs {
		if req.ID == "" || !proto.ValidPermissionToolName(req.ToolName) {
			continue
		}
		if proto.NormalizePermissionAgentKind(req.AgentKind) == proto.PermissionAgentOpenCode {
			if strings.TrimSpace(req.SessionID) != "" {
				ocReqs = append(ocReqs, req)
			}
			continue
		}
		reqAgent := proto.NormalizePermissionAgentKind(req.AgentKind)
		var (
			tgt permLaunchTarget
			ok  bool
		)
		if reqAgent == proto.PermissionAgentDevin {
			lctx, lcancel := context.WithTimeout(context.Background(), 2*time.Second)
			tgt, ok = s.lookupDevinLaunch(lctx, req.LaunchToken)
			lcancel()
		} else {
			tgt, ok = s.permHooks.lookupLaunch(req.LaunchToken)
		}
		if !ok || !hasHostUserRef(refs, tgt.OwnerID, tgt.HostID) {
			if reqAgent == proto.PermissionAgentDevin {
				if ref, owned := s.orphanDevinReleaseRef(refs, req); owned {
					reqID, reqScope, reqGW := req.ID, req.Scope, req.GatewayInstanceID
					go func() {
						rctx, rcancel := context.WithTimeout(context.Background(), 5*time.Second)
						defer rcancel()
						_, _ = s.corrald.PermissionRelease(rctx, ref.UserID, ref.HostID, proto.PermissionReleaseParams{
							ID:                reqID,
							Scope:             reqScope,
							GatewayInstanceID: reqGW,
						})
					}()
				}
			}
			continue
		}
		k := permScopeKey{ownerID: tgt.OwnerID, hostID: tgt.HostID}
		backend := s.permBackendIdentityFromRefs(refs, tgt)
		grouped[k] = append(grouped[k], resolvedLaunchReq{req: req, target: tgt, backend: backend})
	}
	for _, ref := range refs {
		if ref.UserID <= 0 || ref.HostID <= 0 {
			continue
		}
		k := permScopeKey{ownerID: ref.UserID, hostID: ref.HostID}
		items := append([]resolvedLaunchReq(nil), grouped[k]...)
		if s.openCodePermissionAllowed(ref.UserID, ref.HostID) {
			for _, ocReq := range ocReqs {
				items = append(items, resolvedLaunchReq{req: ocReq})
			}
		}
		changed, changedOCSessions, overflow := s.permHooks.syncHostWithOverflow(ref.UserID, ref.HostID, items, syncSeq)
		for _, ov := range overflow {
			s.handlePermissionOverflow(ref.UserID, ref.HostID, ov.req, ov.reason)
		}
		for _, tgt := range changed {
			s.wakeMatchingPermissionSessions(tgt)
		}
		for _, ocSID := range changedOCSessions {
			s.wakeMatchingOpenCodeSessions(ref.UserID, ref.HostID, ocSID)
		}
	}
	s.codexPerms.resyncRefs(s, refs)
	// P1-06 / P2-04: On corrald reconnect/sync, asynchronously push scoped
	// Devin policies (including live online client status) and re-register
	// durable launch bindings so surviving Devin sessions stay wired.
	if s.corrald != nil && len(refs) > 0 {
		refsCopy := append([]gw.HostUserRef(nil), refs...)
		go func() {
			rctx, rcancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer rcancel()
			s.resyncDevinOnCorraldConnect(rctx, refsCopy)
		}()
	}
}

func (s *Server) onCorraldPermissionHostDisconnected(refs []gw.HostUserRef) {
	if s == nil || len(refs) == 0 {
		return
	}
	for _, ref := range refs {
		if ref.UserID <= 0 || ref.HostID <= 0 {
			continue
		}
		s.codexPerms.onHostDisconnected(ref.UserID, ref.HostID)
		s.ocBridgeNudge.forgetHost(ref.UserID, ref.HostID)
		for _, al := range s.waitAlerts.endPermHost(ref.UserID, ref.HostID) {
			s.sendHandledReplacement(al, "")
		}
		affected, affectedOCSessions := s.permHooks.onHostDisconnected(ref.UserID, ref.HostID)
		for _, tgt := range affected {
			s.wakeMatchingPermissionSessions(tgt)
		}
		for _, ocSID := range affectedOCSessions {
			s.wakeMatchingOpenCodeSessions(ref.UserID, ref.HostID, ocSID)
		}
	}
}

func (s *Server) bindTmuxPermissionLaunches(sess *term.Session) {
	if s == nil || sess == nil || s.events == nil || sess.CurrentPersistence() != "tmux" {
		return
	}
	panes := s.permHooks.matchingTmuxPanes(s.permSessionCtx(sess, ""))
	for _, pane := range panes {
		s.events.WakeConvoForTmuxPermission(sess.OwnerID, sess.HostID, sess.ID, pane)
	}
}

func (s *Server) bindHerdrPermissionLaunches(sess *term.Session) {
	if s == nil || sess == nil || s.events == nil || sess.CurrentPersistence() != store.PersistHerdr {
		return
	}
	panes := s.permHooks.matchingHerdrPanes(s.permSessionCtx(sess, ""))
	for _, pane := range panes {
		s.events.WakeConvoForPermission(sess.OwnerID, sess.HostID, sess.ID, pane)
	}
}

func (p *permHookStore) hasPendingCodexForPane(ctx permSessionCtx) bool {
	if p == nil || ctx.OwnerID <= 0 || ctx.HostID <= 0 || ctx.WebSessionID == "" || ctx.Pane == "" {
		return false
	}
	nowMs := p.now().UnixMilli()
	p.mu.Lock()
	defer p.mu.Unlock()
	b := p.bucketLocked(ctx.OwnerID, ctx.HostID, false)
	if b == nil {
		return false
	}
	for _, ent := range b.pending {
		if proto.NormalizePermissionAgentKind(ent.req.AgentKind) != proto.PermissionAgentCodex {
			continue
		}
		if ent.req.ExpiresAtMs > 0 && nowMs >= ent.req.ExpiresAtMs {
			continue
		}
		tgt := p.targetForEntryLocked(ent.req.LaunchToken, ent.target)
		if matchesCodexLaunchTarget(ctx, tgt) {
			return true
		}
	}
	return false
}

func (p *permHookStore) hasPendingOpenCodeForSession(ownerID, hostID int64, ocSID string) bool {
	if p == nil || ownerID <= 0 || hostID <= 0 || !ocSessionID.MatchString(ocSID) {
		return false
	}
	nowMs := p.now().UnixMilli()
	p.mu.Lock()
	defer p.mu.Unlock()
	b := p.bucketLocked(ownerID, hostID, false)
	if b == nil {
		return false
	}
	for _, ent := range b.pending {
		if proto.NormalizePermissionAgentKind(ent.req.AgentKind) != proto.PermissionAgentOpenCode {
			continue
		}
		if ent.req.ExpiresAtMs > 0 && nowMs >= ent.req.ExpiresAtMs {
			continue
		}
		if ent.req.SessionID == ocSID {
			return true
		}
	}
	return false
}

func (s *Server) hasPendingOpenCodeForPane(sess *term.Session, pane string) bool {
	if s == nil || sess == nil || pane == "" {
		return false
	}
	st := s.convos.peek(convoStateKey(sess, pane))
	if st == nil {
		return false
	}
	st.mu.Lock()
	agent := st.agent
	if agent == "" && st.bind != nil {
		agent = st.bind.Agent
	}
	isService := st.ocService
	reason := st.reason
	sub := st.sub
	ocSID := strings.TrimSpace(st.sid)
	if ocSID == "" && st.bind != nil {
		ocSID = strings.TrimSpace(st.bind.Session)
	}
	st.mu.Unlock()
	if sub || reason != "" || agent != proto.PermissionAgentOpenCode || !isService {
		return false
	}
	return s.permHooks.hasPendingOpenCodeForSession(sess.OwnerID, sess.HostID, ocSID)
}

func isStrictPanePermissionAgent(agentKind string) bool {
	a := proto.NormalizePermissionAgentKind(agentKind)
	return a == proto.PermissionAgentCodex || a == proto.PermissionAgentOpenCode || a == proto.PermissionAgentDevin
}

func hasStrictPanePermissionRequests(reqs []convoPermissionRequest) bool {
	for _, req := range reqs {
		if isStrictPanePermissionAgent(req.AgentKind) {
			return true
		}
	}
	return false
}

func stripStrictPanePermissionRequests(ans *convoAnswer) {
	if ans == nil || len(ans.PermissionRequests) == 0 {
		return
	}
	kept := ans.PermissionRequests[:0]
	for _, req := range ans.PermissionRequests {
		if isStrictPanePermissionAgent(req.AgentKind) {
			continue
		}
		kept = append(kept, req)
	}
	if len(kept) == 0 {
		ans.PermissionRequests = nil
		ans.PermissionRequest = nil
		return
	}
	ans.PermissionRequests = kept
	first := kept[0]
	ans.PermissionRequest = &first
}

func (s *Server) attachConversationPermission(sess *term.Session, pane string, st *convoState, ans *convoAnswer) {
	if s == nil || sess == nil || st == nil || ans == nil {
		return
	}
	s.observeCodexConversation(sess, pane, st)
	agent := st.agent
	if st.bind != nil && agent == "" {
		agent = st.bind.Agent
	}
	if agent != "" && agent != proto.PermissionAgentClaude && agent != proto.PermissionAgentCodex && agent != proto.PermissionAgentOpenCode && agent != proto.PermissionAgentDevin {
		return
	}
	subagentID := ""
	if st.sub {
		if st.agent != "claude" || strings.TrimSpace(st.sid) == "" {
			return
		}
		subagentID = strings.TrimSpace(st.sid)
	}
	pctx := s.permSessionCtxWith(sess, pane, st)
	if agent == proto.PermissionAgentCodex && st.reason == "" {
		sid := strings.ToLower(strings.TrimSpace(st.sid))
		if sid == "" && st.bind != nil {
			sid = strings.ToLower(strings.TrimSpace(st.bind.Session))
		}
		pctx.ThreadID = sid
	}
	if agent == proto.PermissionAgentOpenCode && st.reason == "" && st.ocService {
		if s.openCodePermissionAllowed(sess.OwnerID, sess.HostID) {
			ocSID := strings.TrimSpace(st.sid)
			if ocSID == "" && st.bind != nil {
				ocSID = strings.TrimSpace(st.bind.Session)
			}
			pctx.OCService = true
			pctx.OCSessionID = ocSID
			if sess.CurrentPersistence() == "tmux" {
				s.nudgeOpenCodeBridge(sess.OwnerID, sess.HostID)
			}
		}
	}
	if agent == proto.PermissionAgentDevin && st.reason == "" {
		dvSID := strings.TrimSpace(st.sid)
		if dvSID == "" && st.bind != nil {
			dvSID = strings.TrimSpace(st.bind.Session)
		}
		if devinSessionID.MatchString(dvSID) {
			pctx.DevinSessionID = dvSID
		}
	}
	reqs, outcome := s.permHooks.matchAllForConversation(pctx, agent, subagentID)
	if len(reqs) > 0 {
		enrichPlanPermissionRequests(st, reqs)
		ans.PermissionRequests = reqs
		first := reqs[0]
		ans.PermissionRequest = &first
	} else {
		ans.PermissionOutcome = outcome
	}
}

// subagentPermHoldSeconds returns the user's configured subagent web-approval
// hold duration in seconds (default 30 s; 0 disables holding).
func (s *Server) subagentPermHoldSeconds(ctx context.Context, userID int64) int {
	if s == nil || s.store == nil || userID <= 0 {
		return proto.DefaultPermissionSubagentHoldSec
	}
	raw, err := s.store.UserSettings(ctx, userID)
	if err != nil || raw == "" {
		return proto.DefaultPermissionSubagentHoldSec
	}
	var j struct {
		SubagentPermHold *int `json:"subagentPermHold"`
	}
	if json.Unmarshal([]byte(raw), &j) != nil || j.SubagentPermHold == nil {
		return proto.DefaultPermissionSubagentHoldSec
	}
	switch *j.SubagentPermHold {
	case 0, 15, 30, 60, 120, 300, 600:
		return *j.SubagentPermHold
	default:
		return proto.DefaultPermissionSubagentHoldSec
	}
}

func subagentPermAlertTag(reqID string) string {
	return "perm:" + reqID
}

func (s *Server) clearSubagentPermAlert(reqID string) {
	if s == nil || reqID == "" {
		return
	}
	tag := subagentPermAlertTag(reqID)
	al := s.waitAlerts.end(tag)
	if al == nil {
		return
	}
	tEn, tZh, bEn, bZh := alertText(alertHandled, al.subagent, al.taskEn, al.taskZh, "", "", al.ctxEn, al.ctxZh)
	targetURL := agentAddressForAlert(al)
	note := notify.Note{
		Title:   tEn,
		TitleZh: tZh,
		Body:    bEn,
		BodyZh:  bZh,
		URL:     targetURL,
		Tag:     tag,
		Replace: true,
		Quiet:   true,
		Kind:    "handled",
	}
	who := alertWhoMeta{
		taskEn:   al.taskEn,
		taskZh:   al.taskZh,
		ctxEn:    al.ctxEn,
		ctxZh:    al.ctxZh,
		host:     al.host,
		agentEn:  al.agentEn,
		agentZh:  al.agentZh,
		parentEn: al.parentEn,
		parentZh: al.parentZh,
	}
	who.applyTo(&note)
	s.replaceAlert(al.user, al, note, false)
}

func formatPermNotifySummary(toolName string, toolInput json.RawMessage) (en, zh string) {
	if toolName == "AskUserQuestion" {
		var q struct {
			Questions []struct {
				Question string `json:"question"`
			} `json:"questions"`
		}
		if json.Unmarshal(toolInput, &q) == nil && len(q.Questions) > 0 {
			if text := normalizeSpace(q.Questions[0].Question); text != "" {
				return text, text
			}
		}
		return "Subagent has a question", "子智能体提问"
	}
	var fields map[string]any
	if len(toolInput) > 0 {
		_ = json.Unmarshal(toolInput, &fields)
	}
	pick := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := fields[k].(string); ok {
				if s := normalizeSpace(v); s != "" {
					return s
				}
			}
		}
		return ""
	}
	detail := ""
	switch toolName {
	case "Bash":
		detail = pick("command", "description")
	case "Edit", "Write", "MultiEdit", "Read":
		detail = pick("file_path", "path")
	case "NotebookEdit":
		detail = pick("notebook_path", "file_path")
	case "WebFetch":
		detail = pick("url", "prompt")
	case "WebSearch":
		detail = pick("query")
	case "Glob", "Grep":
		detail = pick("pattern", "path")
	}
	if detail != "" {
		s := toolName + ": " + detail
		return s, s
	}
	return toolName, toolName
}

// isFileWritePermTool reports whether toolName modifies file contents.
func isFileWritePermTool(toolName string) bool {
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "write", "edit", "multiedit", "notebookedit",
		"codex.file_change", "apply_patch", "patch",
		"str_replace", "str_replace_editor",
		"create_file", "write_file", "edit_file":
		return true
	default:
		return false
	}
}

// permNotifyRendered carries the dedicated content/diff actually rendered in a
// notification body (distinct from tool name / file path summary) along with
// explicit truncation and secret-masking flags.
type permNotifyRendered struct {
	ContentEn string
	ContentZh string
	Truncated bool
	Masked    bool
}

// permNotifyAllowsQuickApprove checks whether a notification safely renders
// enough information to attach a quick-approve ("Allow") button:
//   - If tool_input sets diff_omitted=true (e.g. oversized Codex file change),
//     quick-approve is always suppressed.
//   - For file-modifying tools (Write, Edit, MultiEdit, NotebookEdit, etc.),
//     quick-approve is allowed ONLY when the dedicated rendered content/diff
//     fields (both EN and ZH) match the complete unclipped, unmasked content
//     or diff verbatim. Filename-only summaries pass an empty permNotifyRendered
//     and therefore NEVER qualify, even if the content happens to be a substring
//     of the file path.
func permNotifyAllowsQuickApprove(toolName string, toolInput json.RawMessage, rendered permNotifyRendered) bool {
	var fields map[string]any
	if len(toolInput) > 0 {
		_ = json.Unmarshal(toolInput, &fields)
	}
	if fields != nil {
		if omitted, ok := fields["diff_omitted"].(bool); ok && omitted {
			return false
		}
	}
	if !isFileWritePermTool(toolName) {
		return true
	}
	if len(fields) == 0 || rendered.Truncated || rendered.Masked {
		return false
	}
	normCRLF := func(s string) string {
		return strings.ReplaceAll(s, "\r\n", "\n")
	}
	renEn := normCRLF(rendered.ContentEn)
	renZh := normCRLF(rendered.ContentZh)
	if renEn == "" || renZh == "" {
		return false
	}
	exactContent := func(raw string) bool {
		exp := normCRLF(raw)
		if strings.TrimSpace(exp) == "" {
			return false
		}
		if maskSecrets(exp) != exp {
			return false
		}
		return renEn == exp && renZh == exp
	}
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "write", "write_file", "create_file":
		content, ok := fields["content"].(string)
		return ok && exactContent(content)
	case "edit", "edit_file", "str_replace", "str_replace_editor":
		if diff, ok := fields["diff"].(string); ok && strings.TrimSpace(diff) != "" {
			return exactContent(diff)
		}
		newStr, hasNew := fields["new_string"].(string)
		if !hasNew {
			newStr, hasNew = fields["new_str"].(string)
		}
		if !hasNew || strings.TrimSpace(newStr) == "" {
			return false
		}
		oldStr, hasOld := fields["old_string"].(string)
		if !hasOld {
			oldStr, _ = fields["old_str"].(string)
		}
		expected := newStr
		if strings.TrimSpace(oldStr) != "" {
			expected = oldStr + "\n---\n" + newStr
		}
		return exactContent(expected)
	case "notebookedit":
		src, ok := fields["new_source"].(string)
		return ok && exactContent(src)
	case "multiedit":
		edits, ok := fields["edits"].([]any)
		if !ok || len(edits) == 0 {
			return false
		}
		parts := make([]string, 0, len(edits))
		for _, item := range edits {
			m, ok := item.(map[string]any)
			if !ok {
				return false
			}
			ns, ok := m["new_string"].(string)
			if !ok || strings.TrimSpace(ns) == "" {
				return false
			}
			os, _ := m["old_string"].(string)
			if strings.TrimSpace(os) != "" {
				parts = append(parts, os+"\n---\n"+ns)
			} else {
				parts = append(parts, ns)
			}
		}
		return exactContent(strings.Join(parts, "\n===\n"))
	case "codex.file_change":
		files, ok := fields["files"].([]any)
		if !ok || len(files) == 0 {
			return false
		}
		parts := make([]string, 0, len(files))
		for _, item := range files {
			m, ok := item.(map[string]any)
			if !ok {
				return false
			}
			diff, ok := m["diff"].(string)
			if !ok || strings.TrimSpace(diff) == "" {
				return false
			}
			parts = append(parts, diff)
		}
		return exactContent(strings.Join(parts, "\n===\n"))
	case "apply_patch", "patch":
		for _, k := range []string{"patch", "diff", "input"} {
			if s, ok := fields[k].(string); ok && strings.TrimSpace(s) != "" {
				return exactContent(s)
			}
		}
		return false
	default:
		return false
	}
}

// notifySubagentPermissionRequest dispatches a "waiting for you" Web Push /
// webhook notification when a subagent PermissionRequest is registered and held
// (while held, Claude Code shows nothing in the terminal so screen-based
// waiting detection does not fire). Respects user notification preferences,
// active-view suppression, privacy mode, and Notifier rate limits.
func (s *Server) notifySubagentPermissionRequest(tgt permLaunchTarget, req proto.PermissionRequestInfo) {
	if s == nil || s.closed.Load() || req.AgentID == "" {
		return
	}
	if s.notifier == nil && getSendAlertHook() == nil {
		return
	}

	var (
		parentSess *term.Session
		parentPane string
		watched    bool
	)
	if s.terms != nil {
		for _, sess := range s.terms.Active(tgt.OwnerID, tgt.HostID) {
			if sess == nil {
				continue
			}
			checkPane := tgt.Pane
			if tgt.isTmux() {
				checkPane = tgt.TmuxPane
			}
			if !matchesLaunchTarget(s.permSessionCtx(sess, checkPane), tgt) {
				continue
			}
			if parentSess == nil {
				parentSess = sess
				parentPane = checkPane
			}
			if checkPane != "" {
				if s.paneWatched(sess.ID, checkPane) {
					watched = true
				}
			} else if s.vis.watched(sess.ID) {
				watched = true
			}
		}
	}

	_, ok := s.canSendNeedsAlert(tgt.OwnerID, true, watched)
	if !ok {
		reason := "disabled_by_pref"
		if watched {
			reason = "viewing"
		}
		s.recordNotifySuppression(tgt.OwnerID, "needs", "claude", reason)
		return
	}

	if lookup, found := s.permHooks.lookup(tgt.OwnerID, tgt.HostID, req.ID); !found || !lookup.pending {
		return
	}

	hostName := ""
	if parentSess != nil {
		hostName = strings.TrimSpace(parentSess.HostName)
	}
	if hostName == "" && s.store != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		if h, err := s.store.Host(ctx, tgt.OwnerID, tgt.HostID); err == nil && h != nil {
			hostName = strings.TrimSpace(h.Name)
		}
		cancel()
	}

	parentEn, parentZh := "", ""
	if parentSess != nil {
		if !tgt.isTmux() && parentPane != "" {
			parentEn, parentZh = s.parentTaskName(parentSess.ID, parentPane)
		} else if name := strings.TrimSpace(parentSess.CurrentTmuxSession()); name != "" {
			parentEn, parentZh = name, name
		}
	}

	taskEn := strings.TrimSpace(req.AgentType)
	taskZh := taskEn
	if taskEn == "" {
		taskEn, taskZh = "Subagent", "子智能体"
	}
	progEn, progZh := agentProgram("claude")
	ctxEn, ctxZh := subagentContextLine(parentEn, parentZh, progEn, progZh, hostName)

	kind := alertApprove
	if req.ToolName == "AskUserQuestion" ||
		req.ToolName == proto.CodexToolQuestion ||
		req.ToolName == proto.CodexToolElicitation ||
		req.Kind == proto.PermissionKindForm {
		kind = alertQuestion
	}
	isPlanConfirm := req.ToolName == "ExitPlanMode"
	rawEn, rawZh := formatPermNotifySummary(req.ToolName, req.ToolInput)
	tEn, tZh, bEn, bZh := alertText(kind, true, taskEn, taskZh, rawEn, rawZh, ctxEn, ctxZh)
	titleDetailEn, titleDetailZh := "", ""
	if kind == alertApprove && !isPlanConfirm {
		if _, primary, _ := convo.ClaudeToolInputDisplay(req.ToolName, req.ToolInput); primary != "" {
			titleDetailEn, titleDetailZh = primary, primary
		}
	} else if kind == alertQuestion {
		titleDetailEn, titleDetailZh = rawEn, rawZh
	}
	tEn, tZh = formatWaitingAlertTitle(kind, true, taskEn, taskZh, titleDetailEn, titleDetailZh, tEn, tZh)

	tag := subagentPermAlertTag(req.ID)
	targetURL := "/agents"
	parentSessID := ""
	approvalCountKey := ""
	approvalCountN := 0
	if parentSess != nil {
		targetURL = agentAddressForSession(parentSess, parentPane)
		parentSessID = parentSess.ID
	}
	if kind == alertApprove && !isPlanConfirm {
		// Scope consecutive count strictly per individual subagent (never
		// mixing sibling subagents under the same parent pane).
		baseTag := tag
		if parentSess != nil {
			baseTag = s.paneAlertTag(parentSess, parentPane)
		}
		if subID := strings.TrimSpace(req.AgentID); subID != "" {
			approvalCountKey = baseTag + "\x00sub:" + subID
		} else {
			approvalCountKey = baseTag + "\x00req:" + req.ID
		}
		approvalCountN = s.waitAlerts.peekNextApprovalCount(approvalCountKey)
		tEn, tZh = appendApprovalCountSuffix(tEn, tZh, approvalCountN)
	}

	who := alertWhoMeta{
		taskEn:   taskEn,
		taskZh:   taskZh,
		ctxEn:    ctxEn,
		ctxZh:    ctxZh,
		host:     hostName,
		agentEn:  progEn,
		agentZh:  progZh,
		parentEn: parentEn,
		parentZh: parentZh,
	}
	note := notify.Note{
		Title:       tEn,
		TitleZh:     tZh,
		Body:        bEn,
		BodyZh:      bZh,
		Detail:      inPageDetailLine(rawEn),
		DetailZh:    inPageDetailLine(rawZh),
		SummaryKind: notify.SummaryNeeds,
		Subagent:    true,
		URL:         targetURL,
		Tag:         tag,
		Distinct:    true,
		Quiet:       false,
		Kind:        "needs",
	}
	who.applyTo(&note)

	sendFn := func(n notify.Note) bool {
		if parentSess != nil && !tgt.isTmux() {
			out := s.sendHerdrAgentNote(context.Background(), parentSess.ID, tgt.OwnerID, n, true)
			return out == notify.SendSent || out == notify.SendHeld
		}
		out := s.sendNoteOutcome(context.Background(), tgt.OwnerID, n)
		return out == notify.SendSent || out == notify.SendHeld
	}

	wait := s.waitAlerts.begin(tag)
	// Re-check pending right after begin in case resolved concurrently.
	if lookup, found := s.permHooks.lookup(tgt.OwnerID, tgt.HostID, req.ID); !found || !lookup.pending {
		s.waitAlerts.end(tag)
		return
	}
	sessID := ""
	var parentHostID int64
	parentMux, parentMuxSession := "", ""
	parentTmuxSock, parentTmuxPID, parentTmuxSID := "", "", ""
	if parentSess != nil {
		sessID = parentSess.ID
		parentHostID = parentSess.HostID
		parentMux, parentMuxSession = parentSess.MuxSnapshot()
		parentTmuxSock, parentTmuxPID, parentTmuxSID = tmuxAlertIdentity(parentSess)
	}
	al := &waitAlert{
		tag:             tag,
		wait:            wait,
		user:            tgt.OwnerID,
		session:         sessID,
		pane:            parentPane,
		hostID:          parentHostID,
		mux:             parentMux,
		muxSession:      parentMuxSession,
		tmuxSock:        parentTmuxSock,
		tmuxPID:         parentTmuxPID,
		tmuxSID:         parentTmuxSID,
		taskEn:          who.taskEn,
		taskZh:          who.taskZh,
		ctxEn:           who.ctxEn,
		ctxZh:           who.ctxZh,
		host:            who.host,
		agentEn:         who.agentEn,
		agentZh:         who.agentZh,
		parentEn:        who.parentEn,
		parentZh:        who.parentZh,
		subagent:        true,
		permReqID:       req.ID,
		permHostID:      tgt.HostID,
		permHostName:    hostName,
		permLaunchToken: req.LaunchToken,
		permToolName:    req.ToolName,
		permAgentType:   req.AgentType,
	}

	// Push notifications no longer attach Allow / Deny quick-reply buttons or
	// sign answer tokens: users tap the notification to review the full card.
	if s.waitAlerts.send(al, func() bool {
		return sendFn(note)
	}) && approvalCountKey != "" {
		s.waitAlerts.commitApprovalCount(approvalCountKey, parentSessID, approvalCountN)
	}
}

// permissionQuestionAnswer carries the user's answer for one question in an
// AskUserQuestion or Codex requestUserInput request.
type permissionQuestionAnswer struct {
	QuestionID string   `json:"question_id,omitempty"`
	Index      *int     `json:"index,omitempty"`
	Question   string   `json:"question"`
	Selected   []string `json:"selected,omitempty"`
	Text       string   `json:"text,omitempty"`
}

type permissionAnswerBody struct {
	RequestID  string                     `json:"request_id"`
	Pane       string                     `json:"pane,omitempty"`
	Behavior   string                     `json:"behavior"` // claude/codex: "allow"|"allow_session"|"deny"|"cancel"; opencode: "once"|"always"|"reject"|"answer"|"cancel"
	Message    string                     `json:"message,omitempty"`
	Answers    []permissionQuestionAnswer `json:"answers,omitempty"`
	FormValues map[string]any             `json:"form_values,omitempty"`
	Answer     json.RawMessage            `json:"answer,omitempty"` // opencode form answer object
	Mode       string                     `json:"mode,omitempty"`   // ExitPlanMode allow target mode
}

// formatPermissionDecision validates the user's submission and constructs the
// corrald PermissionDecideParams (including exact updatedInput with preserved
// tool_input.questions and ", "-joined multi-select labels for AskUserQuestion).
// Never sends updatedInput for any tool other than AskUserQuestion.
func formatDevinPermissionDecision(req proto.PermissionRequestInfo, behavior, message string) (proto.PermissionDecideParams, error) {
	behavior = strings.TrimSpace(behavior)
	if behavior != proto.PermissionBehaviorAllow && behavior != proto.PermissionBehaviorDeny {
		return proto.PermissionDecideParams{}, fmt.Errorf("behavior must be allow or deny")
	}
	if behavior == proto.PermissionBehaviorDeny {
		if !utf8.ValidString(message) {
			return proto.PermissionDecideParams{}, fmt.Errorf("invalid message encoding")
		}
		msg := strings.TrimSpace(message)
		if utf8.RuneCountInString(msg) > maxPermDenyMessage {
			return proto.PermissionDecideParams{}, fmt.Errorf("deny message too long")
		}
		return proto.PermissionDecideParams{
			ID:       req.ID,
			Behavior: proto.PermissionBehaviorDeny,
			Message:  msg,
		}, nil
	}
	return proto.PermissionDecideParams{
		ID:       req.ID,
		Behavior: proto.PermissionBehaviorAllow,
	}, nil
}

func formatPermissionDecision(req proto.PermissionRequestInfo, behavior, message string, answers []permissionQuestionAnswer) (proto.PermissionDecideParams, error) {
	behavior = strings.TrimSpace(behavior)
	if behavior != proto.PermissionBehaviorAllow && behavior != proto.PermissionBehaviorDeny {
		return proto.PermissionDecideParams{}, fmt.Errorf("behavior must be allow or deny")
	}

	if behavior == proto.PermissionBehaviorDeny {
		if !utf8.ValidString(message) {
			return proto.PermissionDecideParams{}, fmt.Errorf("invalid message encoding")
		}
		msg := strings.TrimSpace(message)
		if utf8.RuneCountInString(msg) > maxPermDenyMessage {
			return proto.PermissionDecideParams{}, fmt.Errorf("deny message too long")
		}
		return proto.PermissionDecideParams{
			ID:       req.ID,
			Behavior: proto.PermissionBehaviorDeny,
			Message:  msg,
		}, nil
	}

	if req.ToolName == "ExitPlanMode" {
		return proto.PermissionDecideParams{}, fmt.Errorf("ExitPlanMode allow requires mode (acceptEdits, default, auto, or bypassPermissions)")
	}
	if req.ToolName != "AskUserQuestion" {
		return proto.PermissionDecideParams{
			ID:       req.ID,
			Behavior: proto.PermissionBehaviorAllow,
		}, nil
	}

	var rawInput struct {
		Questions json.RawMessage `json:"questions"`
	}
	if err := json.Unmarshal(req.ToolInput, &rawInput); err != nil || len(bytes.TrimSpace(rawInput.Questions)) == 0 {
		return proto.PermissionDecideParams{}, fmt.Errorf("invalid AskUserQuestion tool_input")
	}
	var questions []struct {
		Question    string `json:"question"`
		MultiSelect bool   `json:"multiSelect"`
		Options     []struct {
			Label string `json:"label"`
		} `json:"options"`
	}
	if err := json.Unmarshal(rawInput.Questions, &questions); err != nil || len(questions) == 0 {
		return proto.PermissionDecideParams{}, fmt.Errorf("AskUserQuestion has no questions")
	}

	byIndex := make(map[int]permissionQuestionAnswer, len(answers))
	byQuestion := make(map[string]permissionQuestionAnswer, len(answers))
	for _, a := range answers {
		if a.Index != nil {
			byIndex[*a.Index] = a
		}
		if _, exists := byQuestion[a.Question]; !exists {
			byQuestion[a.Question] = a
		}
	}

	formatted := make(map[string]string, len(questions))
	for i, q := range questions {
		var (
			ans permissionQuestionAnswer
			ok  bool
		)
		if a, hit := byIndex[i]; hit && a.Question == q.Question {
			ans, ok = a, true
		} else if len(answers) == len(questions) && answers[i].Question == q.Question {
			ans, ok = answers[i], true
		} else if a, hit := byQuestion[q.Question]; hit {
			ans, ok = a, true
		}
		if !ok {
			return proto.PermissionDecideParams{}, fmt.Errorf("missing answer for question")
		}
		if !utf8.ValidString(ans.Text) {
			return proto.PermissionDecideParams{}, fmt.Errorf("invalid text encoding")
		}
		custom := strings.TrimSpace(ans.Text)
		if utf8.RuneCountInString(custom) > maxPermAnswerText {
			return proto.PermissionDecideParams{}, fmt.Errorf("answer text too long")
		}

		var val string
		if q.MultiSelect {
			var parts []string
			seen := make(map[string]bool)
			for _, sel := range ans.Selected {
				if !utf8.ValidString(sel) {
					return proto.PermissionDecideParams{}, fmt.Errorf("invalid option encoding")
				}
				s := strings.TrimSpace(sel)
				if s == "" || seen[s] {
					continue
				}
				seen[s] = true
				parts = append(parts, s)
			}
			if custom != "" && !seen[custom] {
				parts = append(parts, custom)
			}
			if len(parts) == 0 {
				return proto.PermissionDecideParams{}, fmt.Errorf("multi-select question requires at least one choice")
			}
			val = strings.Join(parts, ", ")
		} else {
			if custom != "" {
				val = custom
			} else if len(ans.Selected) == 1 {
				if !utf8.ValidString(ans.Selected[0]) {
					return proto.PermissionDecideParams{}, fmt.Errorf("invalid option encoding")
				}
				val = strings.TrimSpace(ans.Selected[0])
			}
			if val == "" {
				return proto.PermissionDecideParams{}, fmt.Errorf("single-select question requires one choice or custom text")
			}
		}
		if utf8.RuneCountInString(val) > maxPermAnswerText {
			return proto.PermissionDecideParams{}, fmt.Errorf("formatted answer too long")
		}
		formatted[q.Question] = val
	}

	// Preserve tool_input.questions verbatim without HTML escaping.
	var qCompact bytes.Buffer
	if err := json.Compact(&qCompact, rawInput.Questions); err != nil {
		return proto.PermissionDecideParams{}, fmt.Errorf("invalid questions JSON")
	}
	var ansBuf bytes.Buffer
	enc := json.NewEncoder(&ansBuf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(formatted); err != nil {
		return proto.PermissionDecideParams{}, err
	}
	var updated bytes.Buffer
	updated.WriteString(`{"questions":`)
	updated.Write(qCompact.Bytes())
	updated.WriteString(`,"answers":`)
	updated.Write(bytes.TrimRight(ansBuf.Bytes(), "\n"))
	updated.WriteByte('}')

	return proto.PermissionDecideParams{
		ID:           req.ID,
		Behavior:     proto.PermissionBehaviorAllow,
		UpdatedInput: json.RawMessage(updated.Bytes()),
	}, nil
}

// POST /api/sessions/{id}/conversation/permission
// Submits a structured decision for a pending Claude Code PermissionRequest
// hook. Fails closed: decides ONLY when the request's launch token maps to
// this exact owner, host, web session, and pane.
func (s *Server) apiConversationPermission(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.runningSession(w, r)
	if !ok {
		return
	}
	var b permissionAnswerBody
	if err := readJSONWithNumbers(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	reqID := s.normalizeInstanceID(b.RequestID)
	if reqID == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "request_id is required")
		return
	}
	pane := strings.TrimSpace(b.Pane)
	if pane != "" && !validSessionPane(sess.CurrentPersistence(), pane) {
		writeError(w, http.StatusBadRequest, "bad_request", "bad pane")
		return
	}
	// Validate behavior syntax BEFORE any lookup or audit log write.
	behavior := strings.TrimSpace(b.Behavior)
	if !isCodexDecisionBehavior(behavior) && !isOpenCodeDecisionBehavior(behavior) {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid behavior")
		return
	}

	lookup, found := s.permHooks.lookup(sess.OwnerID, sess.HostID, reqID)
	if !found {
		writeError(w, http.StatusNotFound, "not_found", "permission request not found")
		return
	}
	reqAgent := proto.NormalizePermissionAgentKind(lookup.req.AgentKind)
	if reqAgent == proto.PermissionAgentClaude && behavior != proto.PermissionBehaviorAllow && behavior != proto.PermissionBehaviorDeny {
		writeError(w, http.StatusBadRequest, "bad_request", "behavior must be allow or deny")
		return
	}
	if reqAgent == proto.PermissionAgentDevin && behavior != proto.PermissionBehaviorAllow && behavior != proto.PermissionBehaviorDeny {
		writeError(w, http.StatusBadRequest, "bad_request", "behavior must be allow or deny")
		return
	}
	if reqAgent == proto.PermissionAgentDevin && behavior == proto.PermissionBehaviorAllow && lookup.req.AllowDisabled {
		writeError(w, http.StatusConflict, "allow_disabled", "web allow is disabled while other PermissionRequest hooks are configured")
		return
	}
	if reqAgent == proto.PermissionAgentCodex && !isCodexDecisionBehavior(behavior) {
		writeError(w, http.StatusBadRequest, "bad_request", "behavior must be allow, allow_session, deny, or cancel")
		return
	}
	if reqAgent == proto.PermissionAgentOpenCode && !isOpenCodeDecisionBehavior(behavior) {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid behavior")
		return
	}

	// Fail closed: the request MUST match this caller's owner, host, web session,
	// and pane. For Claude/Codex this uses the launch token (with Codex requiring
	// exact WebSessionID, non-empty pane, and bound thread ID). For OpenCode this
	// requires a non-empty valid pane bound to the exact service-backed session.
	var target permLaunchTarget
	var sessionModes []string
	if reqAgent == proto.PermissionAgentOpenCode {
		if !s.authorizeOpenCodePermission(sess, pane, lookup.req) {
			writeError(w, http.StatusNotFound, "not_found", "permission request not found")
			return
		}
	} else {
		var tokOK bool
		if reqAgent == proto.PermissionAgentDevin {
			// Round 3 §13: Use SQLite-backed lookupDevinLaunch so cache eviction
			// or gateway restart never returns 404 on a surviving Devin session.
			target, tokOK = s.lookupDevinLaunch(r.Context(), lookup.req.LaunchToken)
		} else {
			target, tokOK = s.permHooks.lookupLaunch(lookup.req.LaunchToken)
		}
		pctx := s.permSessionCtx(sess, pane)
		if reqAgent == proto.PermissionAgentCodex {
			if !tokOK || !matchesCodexLaunchTarget(pctx, target) {
				writeError(w, http.StatusNotFound, "not_found", "permission request not found")
				return
			}
		} else if !tokOK || !matchesLaunchTarget(pctx, target) {
			writeError(w, http.StatusNotFound, "not_found", "permission request not found")
			return
		}
		if st := s.convos.peek(convoStateKey(sess, pane)); st != nil {
			st.mu.Lock()
			if reqAgent != proto.PermissionAgentCodex && lookup.req.ToolName == "ExitPlanMode" {
				sessionModes = sessionPlanModes(st)
			}
			convAgent := st.agent
			if convAgent == "" && st.bind != nil {
				convAgent = st.bind.Agent
			}
			convSID := strings.ToLower(strings.TrimSpace(st.sid))
			if convSID == "" && st.bind != nil {
				convSID = strings.ToLower(strings.TrimSpace(st.bind.Session))
			}
			convReason := st.reason
			st.mu.Unlock()
			if reqAgent == proto.PermissionAgentCodex {
				if convReason != "" || convAgent != proto.PermissionAgentCodex || !codexThreadMatches(convSID, lookup.req.SessionID) {
					writeError(w, http.StatusNotFound, "not_found", "permission request not found")
					return
				}
			} else if reqAgent == proto.PermissionAgentDevin {
				if convReason != "" || convAgent != proto.PermissionAgentDevin || strings.TrimSpace(convSID) == "" || strings.TrimSpace(convSID) != strings.ToLower(strings.TrimSpace(lookup.req.SessionID)) {
					writeError(w, http.StatusNotFound, "not_found", "permission request not found")
					return
				}
			} else if convAgent != "" && convAgent != reqAgent {
				writeError(w, http.StatusNotFound, "not_found", "permission request not found")
				return
			}
		} else if reqAgent == proto.PermissionAgentCodex || reqAgent == proto.PermissionAgentDevin {
			// P1-04: Fail closed when local conversation binding state is absent
			// for Devin (or Codex); never accept submissions without verified binding.
			writeError(w, http.StatusNotFound, "not_found", "permission request not found")
			return
		}
	}

	// Audit records the web session the decision came from and the tmux session
	// ID (for tmux launches), plus validated tool name, agent kind, subagent
	// metadata, ExitPlanMode choice, and decision — never tool_input,
	// launch_token, or answer/feedback content.
	choice := exitPlanAuditChoice(lookup.req.ToolName, behavior, b.Mode)
	auditDetail := func(decision, outcome, resolvedBy string) map[string]any {
		d := map[string]any{
			"session":  sess.ID,
			"tool":     lookup.req.ToolName,
			"decision": decision,
			"outcome":  outcome,
		}
		if reqAgent != proto.PermissionAgentClaude {
			d["agent"] = reqAgent
		}
		if lookup.req.Kind != "" {
			d["kind"] = lookup.req.Kind
		}
		if choice != "" {
			d["choice"] = choice
		}
		if resolvedBy != "" {
			d["resolved_by"] = resolvedBy
		}
		if lookup.req.AgentID != "" {
			d["subagent"] = true
			if lookup.req.AgentType != "" {
				d["agent_type"] = lookup.req.AgentType
			}
		}
		if tmuxID := target.TmuxSessionID; tmuxID != "" {
			d["tmux_session_id"] = tmuxID
		} else if sessTmuxID := sess.CurrentTmuxSessionID(); sessTmuxID != "" {
			d["tmux_session_id"] = sessTmuxID
		}
		return d
	}

	disconnectedMsg := func() string {
		if reqAgent == proto.PermissionAgentOpenCode {
			return "OpenCode disconnected. Please answer in the terminal."
		}
		if reqAgent == proto.PermissionAgentDevin {
			return "Devin approval timed out or disconnected. Handle in Devin."
		}
		return "Codex disconnected. Please answer in the terminal."
	}

	if !lookup.pending {
		s.audit(r, "session.permission_answer", sess.HostName, auditDetail(behavior, "already_resolved", lookup.reason))
		msg := "this permission request was already resolved"
		if lookup.reason == proto.PermissionReasonTerminal {
			msg = "already answered in the terminal"
		} else if lookup.reason == proto.PermissionReasonDisconnected {
			msg = disconnectedMsg()
		}
		writeErrorExtra(w, http.StatusConflict, "already_resolved", msg, map[string]any{
			"resolved_by": lookup.reason,
		})
		return
	}
	expired := false
	if reqAgent == proto.PermissionAgentDevin {
		if remMs, ok := devinRemainingFromLocalDeadline(lookup.req, lookup.receivedAt, lookup.submitDeadlineAt, lookup.submitExpired, s.permHooks.now()); ok && remMs <= 0 {
			expired = true
		}
	} else if isStrictPanePermissionAgent(reqAgent) && lookup.req.ExpiresAtMs > 0 && s.permHooks.now().UnixMilli() >= lookup.req.ExpiresAtMs {
		expired = true
	}
	if expired {
		s.permHooks.markResolved(sess.OwnerID, sess.HostID, proto.PermissionResolvedEventData{
			ID:             lookup.req.ID,
			AgentKind:      lookup.req.AgentKind,
			Kind:           lookup.req.Kind,
			LaunchToken:    lookup.req.LaunchToken,
			SessionID:      lookup.req.SessionID,
			TranscriptPath: lookup.req.TranscriptPath,
			ToolName:       lookup.req.ToolName,
			AgentID:        lookup.req.AgentID,
			AgentType:      lookup.req.AgentType,
			Reason:         proto.PermissionReasonTimeout,
		}, target)
		s.clearSubagentPermAlert(lookup.req.ID)
		s.wakeResolvedPermission(sess.OwnerID, sess.HostID, lookup.req, target)
		s.audit(r, "session.permission_answer", sess.HostName, auditDetail(behavior, "already_resolved", proto.PermissionReasonTimeout))
		writeErrorExtra(w, http.StatusConflict, "already_resolved", "this permission request has expired", map[string]any{
			"resolved_by": proto.PermissionReasonTimeout,
		})
		return
	}

	var (
		decideParams proto.PermissionDecideParams
		err          error
	)
	if strings.TrimSpace(b.Mode) != "" && lookup.req.ToolName != "ExitPlanMode" {
		err = fmt.Errorf("mode is only allowed for ExitPlanMode")
	} else if reqAgent != proto.PermissionAgentOpenCode && len(bytes.TrimSpace(b.Answer)) > 0 {
		err = fmt.Errorf("answer is only allowed for OpenCode forms")
	} else if reqAgent == proto.PermissionAgentOpenCode {
		decideParams, err = formatOpenCodePermissionDecision(lookup.req, b)
	} else if reqAgent == proto.PermissionAgentCodex {
		decideParams, err = formatCodexPermissionDecision(lookup.req, b)
	} else if reqAgent == proto.PermissionAgentDevin {
		decideParams, err = formatDevinPermissionDecision(lookup.req, behavior, b.Message)
	} else if lookup.req.ToolName == "ExitPlanMode" {
		decideParams, choice, err = formatExitPlanDecision(lookup.req, behavior, b.Message, b.Mode, sessionModes)
	} else {
		decideParams, err = formatPermissionDecision(lookup.req, behavior, b.Message, b.Answers)
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}

	if reqAgent == proto.PermissionAgentOpenCode {
		if err := s.verifyOpenCodeSessionLive(r.Context(), sess, pane, lookup.req.SessionID); err != nil {
			s.audit(r, "session.permission_answer", sess.HostName, auditDetail(decideParams.Behavior, "already_resolved", proto.PermissionReasonClosed))
			writeErrorExtra(w, http.StatusConflict, "already_resolved", "this permission request is no longer pending", map[string]any{
				"resolved_by": proto.PermissionReasonClosed,
			})
			return
		}
	} else if isStrictPanePermissionAgent(reqAgent) && sess.CurrentPersistence() == "tmux" {
		if err := s.verifyTmuxPaneAccessLive(r.Context(), sess, pane); err != nil {
			s.audit(r, "session.permission_answer", sess.HostName, auditDetail(decideParams.Behavior, "already_resolved", proto.PermissionReasonClosed))
			writeErrorExtra(w, http.StatusConflict, "already_resolved", "this permission request is no longer pending", map[string]any{
				"resolved_by": proto.PermissionReasonClosed,
			})
			return
		}
	}

	if s.corrald == nil {
		writeError(w, http.StatusConflict, "hook_unavailable", "helper daemon is unavailable")
		return
	}

	u := currentUser(r)
	var actorID int64
	actorUsername := ""
	if u != nil {
		actorID = u.ID
		actorUsername = u.Username
	}
	isQuestionLike := lookup.req.ToolName == "AskUserQuestion" ||
		lookup.req.ToolName == proto.CodexToolQuestion ||
		lookup.req.ToolName == proto.CodexToolElicitation ||
		lookup.req.Kind == proto.PermissionKindForm
	receiptCmd := ""
	if !isQuestionLike {
		if _, primary, _ := convo.ClaudeToolInputDisplay(lookup.req.ToolName, lookup.req.ToolInput); primary != "" {
			receiptCmd = primary
		}
	}
	rpcAgentSession := strings.TrimSpace(lookup.req.SessionID)
	var devinPane, devinDBPath string
	devinPrePersisted := false
	if reqAgent == proto.PermissionAgentDevin {
		devinPane = pane
		if devinPane == "" {
			if tp := strings.TrimSpace(target.TmuxPane); tp != "" {
				devinPane = tp
			} else if hp := strings.TrimSpace(target.Pane); hp != "" {
				devinPane = hp
			}
		}
		if st := s.convos.peek(convoStateKey(sess, devinPane)); st != nil {
			st.mu.Lock()
			if st.agent == "devin" {
				devinDBPath = st.log
			}
			st.mu.Unlock()
		}
		// P1-10 / Round 3 §8/§15: Pre-persist submission audit (including snapshotted dbPath)
		// BEFORE calling PermissionDecide using a detached context. Only the single caller
		// that wins INSERT (inserted == true) may call PermissionDecide, update the row,
		// or cancel markers; concurrent rivals immediately receive 409 already_decided!
		if s.store != nil && rpcAgentSession != "" && lookup.req.ToolUseID != "" {
			preCtx, preCancel := context.WithTimeout(context.Background(), 5*time.Second)
			existingSub, inserted, perr := s.store.RecordDevinSubmission(preCtx, store.DevinApprovalSubmission{
				SessionID:      sess.ID,
				OwnerID:        sess.OwnerID,
				HostID:         sess.HostID,
				Pane:           devinPane,
				AgentSession:   rpcAgentSession,
				PromptID:       lookup.req.PromptID,
				RequestID:      lookup.req.ID,
				ToolUseID:      lookup.req.ToolUseID,
				LaunchInstance: hashLaunchInstance(lookup.req.LaunchToken),
				ToolName:       lookup.req.ToolName,
				ToolInputHash:  devinhook.ToolInputSHA256(lookup.req.ToolInput),
				CommandSummary: clipWords(maskSecrets(normalizeSpace(receiptCmd)), 200),
				Behavior:       decideParams.Behavior,
				SubmitState:    store.DevinSubmitPending,
				DBPath:         devinDBPath,
				UserID:         actorID,
				Username:       actorUsername,
				SubmittedAt:    time.Now().UnixMilli(),
			})
			preCancel()
			if perr != nil {
				if s.log != nil {
					s.log.Warn("pre-persist devin approval submission failed", "request_id", lookup.req.ID, "err", perr)
				}
				writeError(w, http.StatusInternalServerError, "store_error", "failed to record approval submission")
				return
			}
			if !inserted {
				s.audit(r, "session.permission_answer", sess.HostName, auditDetail(decideParams.Behavior, "already_decided", proto.PermissionReasonCorral))
				writeErrorExtra(w, http.StatusConflict, "already_decided", "this permission request already has a decision in progress", map[string]any{
					"resolved_by": proto.PermissionReasonCorral,
					"behavior":    existingSub.Behavior,
				})
				return
			}
			devinPrePersisted = true
		}
	}

	// Round 3 §8: For Devin (where we uniquely claimed submission ownership),
	// use a detached 10s context so browser disconnect mid-RPC never aborts
	// Decide or deletes a potentially delivered audit record.
	var (
		ctx    context.Context
		cancel context.CancelFunc
	)
	if reqAgent == proto.PermissionAgentDevin {
		ctx, cancel = context.WithTimeout(context.Background(), 10*time.Second)
	} else {
		ctx, cancel = context.WithTimeout(r.Context(), 10*time.Second)
	}
	defer cancel()
	// Structured approval RPC via corrald: a successful return is authoritative
	// confirmation from the agent hook/app-server itself (competing resolutions
	// fail with ErrAlreadyResolved), which is stronger evidence than screen
	// polling and directly authorizes recording the approval receipt below.
	res, err := s.corrald.PermissionDecide(ctx, sess.OwnerID, sess.HostID, decideParams)
	if err != nil {
		if reqAgent == proto.PermissionAgentDevin {
			var devinRPCErr *proto.RPCError
			isDeterministicReject := errors.As(err, &devinRPCErr) && (devinRPCErr.Code == proto.ErrAlreadyResolved ||
				devinRPCErr.Code == proto.ErrNotFound ||
				devinRPCErr.Code == proto.ErrInvalidParams ||
				devinRPCErr.Code == proto.ErrNotSupported)
			if isDeterministicReject {
				s.devinRejectMarkers.cancel(lookup.req.ID)
				if devinPrePersisted && s.store != nil {
					cctx, ccancel := context.WithTimeout(context.Background(), 5*time.Second)
					_ = s.store.DeletePendingDevinSubmission(cctx, sess.HostID, lookup.req.ID)
					ccancel()
				}
			} else if devinPrePersisted && s.store != nil {
				// Round 3 §8: Indeterminate outcome (disconnect/timeout/ErrUnknownResult):
				// preserve the submission as 'unknown' so late Delivered / PostToolUse
				// events still reconcile cleanly without creating orphan records.
				uctx, ucancel := context.WithTimeout(context.Background(), 5*time.Second)
				_ = s.store.FinalizeDevinSubmission(uctx, sess.HostID, lookup.req.ID, store.DevinSubmitUnknown)
				ucancel()
			}
		}
		var rpcErr *proto.RPCError
		if errors.As(err, &rpcErr) && rpcErr.Code == proto.ErrInvalidParams {
			writeError(w, http.StatusBadRequest, "bad_request", rpcErr.Message)
			return
		}
		if errors.As(err, &rpcErr) && rpcErr.Code == proto.ErrAlreadyResolved {
			reason := parsePermResolvedReason(rpcErr.Message)
			s.permHooks.markResolvedWithBackend(sess.OwnerID, sess.HostID, proto.PermissionResolvedEventData{
				ID:             lookup.req.ID,
				AgentKind:      lookup.req.AgentKind,
				Kind:           lookup.req.Kind,
				LaunchToken:    lookup.req.LaunchToken,
				SessionID:      lookup.req.SessionID,
				TranscriptPath: lookup.req.TranscriptPath,
				ToolName:       lookup.req.ToolName,
				AgentID:        lookup.req.AgentID,
				AgentType:      lookup.req.AgentType,
				Reason:         reason,
			}, target, s.permBackendIdentityForSession(sess, pane))
			s.clearSubagentPermAlert(lookup.req.ID)
			s.wakeResolvedPermission(sess.OwnerID, sess.HostID, lookup.req, target)
			s.audit(r, "session.permission_answer", sess.HostName, auditDetail(decideParams.Behavior, "already_resolved", reason))
			msg := "this permission request was already resolved"
			if reason == proto.PermissionReasonTerminal {
				msg = "already answered in the terminal"
			} else if reason == proto.PermissionReasonDisconnected {
				msg = disconnectedMsg()
			}
			writeErrorExtra(w, http.StatusConflict, "already_resolved", msg, map[string]any{
				"resolved_by": reason,
			})
			return
		}
		if errors.As(err, &rpcErr) && rpcErr.Code == proto.ErrNotFound {
			s.permHooks.markResolved(sess.OwnerID, sess.HostID, proto.PermissionResolvedEventData{
				ID:             lookup.req.ID,
				AgentKind:      lookup.req.AgentKind,
				Kind:           lookup.req.Kind,
				LaunchToken:    lookup.req.LaunchToken,
				SessionID:      lookup.req.SessionID,
				TranscriptPath: lookup.req.TranscriptPath,
				ToolName:       lookup.req.ToolName,
				AgentID:        lookup.req.AgentID,
				AgentType:      lookup.req.AgentType,
				Reason:         proto.PermissionReasonClosed,
			}, target)
			s.clearSubagentPermAlert(lookup.req.ID)
			s.wakeResolvedPermission(sess.OwnerID, sess.HostID, lookup.req, target)
			s.audit(r, "session.permission_answer", sess.HostName, auditDetail(decideParams.Behavior, "already_resolved", proto.PermissionReasonClosed))
			writeErrorExtra(w, http.StatusConflict, "already_resolved", "this permission request is no longer pending", map[string]any{
				"resolved_by": proto.PermissionReasonClosed,
			})
			return
		}
		if errors.Is(err, gw.ErrNotConnected) {
			affected, affectedOC := s.permHooks.onHostDisconnected(sess.OwnerID, sess.HostID)
			s.clearSubagentPermAlert(lookup.req.ID)
			for _, tgt := range affected {
				s.wakeMatchingPermissionSessions(tgt)
			}
			for _, ocSID := range affectedOC {
				s.wakeMatchingOpenCodeSessions(sess.OwnerID, sess.HostID, ocSID)
			}
			s.wakeResolvedPermission(sess.OwnerID, sess.HostID, lookup.req, target)
			s.audit(r, "session.permission_answer", sess.HostName, auditDetail(decideParams.Behavior, "hook_unavailable", ""))
			writeError(w, http.StatusConflict, "hook_unavailable", "helper daemon disconnected; answer in the terminal card")
			return
		}
		s.audit(r, "session.permission_answer", sess.HostName, auditDetail(decideParams.Behavior, "failed", ""))
		writeError(w, http.StatusBadGateway, "host_error", "could not deliver decision to host")
		return
	}

	s.permHooks.markResolved(sess.OwnerID, sess.HostID, proto.PermissionResolvedEventData{
		ID:             lookup.req.ID,
		AgentKind:      lookup.req.AgentKind,
		Kind:           lookup.req.Kind,
		LaunchToken:    lookup.req.LaunchToken,
		SessionID:      lookup.req.SessionID,
		TranscriptPath: lookup.req.TranscriptPath,
		ToolName:       lookup.req.ToolName,
		AgentID:        lookup.req.AgentID,
		AgentType:      lookup.req.AgentType,
		Reason:         proto.PermissionReasonCorral,
		Behavior:       decideParams.Behavior,
	}, target)
	s.clearSubagentPermAlert(lookup.req.ID)
	s.wakeResolvedPermission(sess.OwnerID, sess.HostID, lookup.req, target)
	s.audit(r, "session.permission_answer", sess.HostName, auditDetail(decideParams.Behavior, "answered", ""))

	resolvedBy := proto.PermissionReasonCorral
	if res != nil && res.ResolvedBy != "" {
		resolvedBy = res.ResolvedBy
	}
	// Record receipt directly on PermissionDecide RPC success ONLY when
	// resolved_by == "corral", agent_session is non-empty, and an authoritative
	// pane is known (either from the request or the signed launch token):
	// corrald has already delivered this decision atomically and rejected any
	// concurrent rival with ErrAlreadyResolved.
	var savedReceipt store.ApprovalReceipt
	var recErr error
	// Devin structured approval (v4 二.4.1/二.4.2, v5 §2):
	// NEVER generate a confirmed receipt from PermissionDecide RPC success!
	// Finalize the pre-persisted submission audit using a detached context,
	// coordinate reject-marker verification race-free with delivery, and
	// broadcast the merged receipt (P1-10, P1-11).
	if reqAgent == proto.PermissionAgentDevin {
		saveCtx, saveCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer saveCancel()
		if devinPrePersisted && s.store != nil {
			if ferr := s.store.FinalizeDevinSubmission(saveCtx, sess.HostID, lookup.req.ID, store.DevinSubmitAccepted); ferr != nil && s.log != nil {
				s.log.Warn("finalize devin approval submission failed", "request_id", lookup.req.ID, "err", ferr)
			}
		}
		// Keep the >=128-bit reject marker ONLY in ephemeral memory for read-only
		// sessions.db verification after delivery confirmation — never logged or returned.
		if decideParams.Behavior == proto.PermissionBehaviorDeny && res != nil && len(res.RejectMarker) >= 32 {
			pm := &devinPendingRejectMarker{
				requestID:    lookup.req.ID,
				marker:       res.RejectMarker,
				hostID:       sess.HostID,
				ownerID:      sess.OwnerID,
				webSessionID: sess.ID,
				pane:         devinPane,
				agentSession: rpcAgentSession,
				toolUseID:    lookup.req.ToolUseID,
				dbPath:       devinDBPath,
				createdAt:    time.Now(),
			}
			// Race-free coordinator (P1-11): triggers verification exactly once
			// regardless of whether delivery arrived before or after RPC return.
			if ready := s.devinRejectMarkers.registerMarker(lookup.req.ID, pm); ready != nil {
				s.startDevinRejectionVerify(ready)
			}
		}
		s.broadcastDevinApprovalReceipt(saveCtx, sess.HostID, lookup.req.ID, rpcAgentSession, lookup.req.ToolUseID)
		resp := map[string]any{
			"ok":          true,
			"id":          lookup.req.ID,
			"resolved_by": resolvedBy,
			"behavior":    decideParams.Behavior,
		}
		if s.store != nil {
			if rec, err := s.store.GetDevinApprovalRecord(saveCtx, sess.HostID, lookup.req.ID, "", ""); err == nil && rec != nil {
				resp["receipt"] = rec.ToApprovalReceipt()
			}
		}
		writeJSON(w, http.StatusOK, resp)
		return
	}

	// Skip all receipt-only pane verification and persistence when the receipts
	// switch is OFF so the default-off RPC path adds zero remote checks.
	if s.approvalReceiptsOn() && rpcAgentSession != "" && (resolvedBy == "" || resolvedBy == "corral") {
		// Item 18 / B18: Authoritative pane binding for RPC receipts.
		//   - OpenCode: pane was already verified live by authorizeOpenCodePermission.
		//   - Codex: launch token binds TmuxPane/Pane (or verified live on tmux).
		//   - Claude: prefer the signed launch token's bound pane; if the launch
		//     token has no pane binding, live-verify on tmux that the target pane's
		//     foreground Claude process currently runs rpcAgentSession (never trust
		//     stale s.convos cache or bare client-supplied pane strings).
		rpcPane := ""
		switch reqAgent {
		case proto.PermissionAgentOpenCode:
			rpcPane = pane
		case proto.PermissionAgentCodex:
			if tp := strings.TrimSpace(target.TmuxPane); tp != "" {
				rpcPane = tp
			} else if hp := strings.TrimSpace(target.Pane); hp != "" {
				rpcPane = hp
			} else if pane != "" && sess.CurrentPersistence() == "tmux" {
				rpcPane = pane
			}
		default:
			// Even when the launch token bound a pane at startup (TmuxPane or
			// Herdr Pane), live-verify that the pane's current foreground
			// Claude process still matches rpcAgentSession before writing or
			// broadcasting a receipt. When mismatched or unverifiable, keep
			// the RPC decision success (200 OK) and skip the receipt.
			candPane := strings.TrimSpace(target.TmuxPane)
			if candPane == "" {
				candPane = strings.TrimSpace(target.Pane)
			}
			if candPane == "" && sess.CurrentPersistence() == "tmux" {
				candPane = pane
			}
			if candPane != "" {
				switch sess.CurrentPersistence() {
				case "tmux":
					if s.verifyTmuxPaneClaudeSessionLive(r.Context(), sess, candPane, rpcAgentSession) {
						rpcPane = candPane
					}
				case "herdr":
					if s.verifyHerdrPaneClaudeSessionLive(r.Context(), sess, candPane, rpcAgentSession) {
						rpcPane = candPane
					}
				}
			}
		}
		if rpcPane != "" {
			isDeny := decideParams.Behavior == proto.PermissionBehaviorDeny ||
				decideParams.Behavior == proto.PermissionBehaviorCancel ||
				decideParams.Behavior == proto.PermissionBehaviorReject
			rpcVerdict := store.ReceiptVerdictAllowed
			if isQuestionLike {
				if isDeny {
					rpcVerdict = store.ReceiptVerdictDenied
				} else {
					// Never store free-text user answers in receipts or audit logs.
					rpcVerdict = store.ReceiptVerdictAnswered
				}
			} else if isDeny {
				rpcVerdict = store.ReceiptVerdictDenied
			}
			rpcInstanceID := lookup.req.ID
			if s.screenMatchV2On() && lookup.req.ToolUseID != "" {
				rpcInstanceID = lookup.req.ToolUseID
			}
			savedReceipt, _, recErr = s.recordApprovalReceipt(r.Context(), actorID, actorUsername, r, sess, store.ApprovalReceipt{
				Pane:           rpcPane,
				AgentSession:   rpcAgentSession,
				InstanceID:     rpcInstanceID,
				ToolName:       lookup.req.ToolName,
				Command:        receiptCmd,
				ChoiceKey:      decideParams.Behavior,
				ChoiceLabel:    receiptLabelForVerdict(rpcVerdict),
				EvidenceSource: store.ReceiptEvidenceRPC,
				Verdict:        rpcVerdict,
				ActorSource:    store.ReceiptActorRPC,
			}, "")
		}
	}
	resp := map[string]any{
		"ok":          true,
		"id":          lookup.req.ID,
		"resolved_by": resolvedBy,
		"behavior":    decideParams.Behavior,
	}
	if choice != "" {
		resp["choice"] = choice
	}
	if recErr == nil && savedReceipt.ID > 0 && savedReceipt.EvidenceSource != store.ReceiptEvidenceLegacy {
		resp["receipt"] = savedReceipt
	}
	writeJSON(w, http.StatusOK, resp)
}

// verifyTmuxPaneClaudeSessionLive confirms over SSH that the given tmux pane
// belongs to sess's tmux session and that its live foreground process is
// Claude Code running wantSessionID. Used only when approvalReceiptsEnabled is
// on and a Claude launch token lacks a bound pane.
func (s *Server) verifyTmuxPaneClaudeSessionLive(ctx context.Context, sess *term.Session, pane, wantSessionID string) bool {
	if s == nil || sess == nil || sess.Client() == nil || pane == "" || wantSessionID == "" {
		return false
	}
	id := s.ensureTmuxTarget(ctx, sess)
	locCmd := convoLocateTmuxWithIdentity(sess.CurrentTmuxSession(), id.SessionID, id.ServerPID, id.SocketPath, pane)
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	res, err := sshx.Exec(cctx, sess.Client(), locCmd, 64<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
	if err != nil {
		return false
	}
	l := parseConvoLocate(string(res.Out))
	if l.paneOther || l.paneMissing || l.noProc {
		return false
	}
	paneTTY := l.paneTTY
	if paneTTY == "" && l.tmuxActive == pane {
		paneTTY = l.tmuxTTY
	}
	if paneTTY == "" || l.tmuxPID == "" {
		return false
	}
	best := pickConvoProc(l.procs, "tmux", pane, "", l.tmuxPID, paneTTY, "")
	if best == nil || !best.fg || best.agent != proto.PermissionAgentClaude {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(best.sid), wantSessionID)
}

// verifyHerdrPaneClaudeSessionLive confirms via a live foreground Claude probe
// that the given Herdr pane currently runs wantSessionID in the foreground.
// Used only when approvalReceiptsEnabled is on.
func (s *Server) verifyHerdrPaneClaudeSessionLive(ctx context.Context, sess *term.Session, pane, wantSessionID string) bool {
	if s == nil || sess == nil || pane == "" || wantSessionID == "" {
		return false
	}
	socket := s.herdrSocks.get(sess.ID)
	if socket == "" {
		socket, _ = sess.CurrentHerdrIdentity()
	}
	if socket == "" {
		return false
	}
	probe, ok := s.runHerdrClaudeProbe(ctx, sess, socket, pane, wantSessionID, 64)
	if !ok || probe.noProc || probe.fgClaude == nil || !probe.fgClaude.fg {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(probe.fgClaude.sid), wantSessionID)
}

type permissionReleaseBody struct {
	RequestID string `json:"request_id"`
	Pane      string `json:"pane,omitempty"`
}

// POST /api/sessions/{id}/conversation/permission/release
// Releases a held Claude Code PermissionRequest hook immediately so Claude Code
// shows its terminal dialog and the phase-1 screen card takes over.
func (s *Server) apiConversationPermissionRelease(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.runningSession(w, r)
	if !ok {
		return
	}
	var b permissionReleaseBody
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	reqID := s.normalizeInstanceID(b.RequestID)
	if reqID == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "request_id is required")
		return
	}
	pane := strings.TrimSpace(b.Pane)
	if pane != "" && !validSessionPane(sess.CurrentPersistence(), pane) {
		writeError(w, http.StatusBadRequest, "bad_request", "bad pane")
		return
	}

	lookup, found := s.permHooks.lookup(sess.OwnerID, sess.HostID, reqID)
	if !found {
		writeError(w, http.StatusNotFound, "not_found", "permission request not found")
		return
	}
	reqAgent := proto.NormalizePermissionAgentKind(lookup.req.AgentKind)
	var target permLaunchTarget
	if reqAgent == proto.PermissionAgentOpenCode {
		if !s.authorizeOpenCodePermission(sess, pane, lookup.req) {
			writeError(w, http.StatusNotFound, "not_found", "permission request not found")
			return
		}
	} else {
		var tokOK bool
		if reqAgent == proto.PermissionAgentDevin {
			// Round 3 §13: Use SQLite-backed lookupDevinLaunch on release too.
			target, tokOK = s.lookupDevinLaunch(r.Context(), lookup.req.LaunchToken)
		} else {
			target, tokOK = s.permHooks.lookupLaunch(lookup.req.LaunchToken)
		}
		pctx := s.permSessionCtx(sess, pane)
		if reqAgent == proto.PermissionAgentCodex {
			if !tokOK || !matchesCodexLaunchTarget(pctx, target) {
				writeError(w, http.StatusNotFound, "not_found", "permission request not found")
				return
			}
		} else if !tokOK || !matchesLaunchTarget(pctx, target) {
			writeError(w, http.StatusNotFound, "not_found", "permission request not found")
			return
		}
		if st := s.convos.peek(convoStateKey(sess, pane)); st != nil {
			st.mu.Lock()
			convAgent := st.agent
			if convAgent == "" && st.bind != nil {
				convAgent = st.bind.Agent
			}
			convSID := strings.ToLower(strings.TrimSpace(st.sid))
			if convSID == "" && st.bind != nil {
				convSID = strings.ToLower(strings.TrimSpace(st.bind.Session))
			}
			convReason := st.reason
			st.mu.Unlock()
			if reqAgent == proto.PermissionAgentCodex {
				if convReason != "" || convAgent != proto.PermissionAgentCodex || !codexThreadMatches(convSID, lookup.req.SessionID) {
					writeError(w, http.StatusNotFound, "not_found", "permission request not found")
					return
				}
			} else if reqAgent == proto.PermissionAgentDevin {
				if convReason != "" || convAgent != proto.PermissionAgentDevin || strings.TrimSpace(convSID) == "" || strings.TrimSpace(convSID) != strings.ToLower(strings.TrimSpace(lookup.req.SessionID)) {
					writeError(w, http.StatusNotFound, "not_found", "permission request not found")
					return
				}
			} else if convAgent != "" && convAgent != reqAgent {
				writeError(w, http.StatusNotFound, "not_found", "permission request not found")
				return
			}
		} else if reqAgent == proto.PermissionAgentCodex || reqAgent == proto.PermissionAgentDevin {
			// P1-04: Fail closed when local conversation binding state is absent
			// for Devin (or Codex); never accept submissions without verified binding.
			writeError(w, http.StatusNotFound, "not_found", "permission request not found")
			return
		}
	}

	auditDetail := func(outcome, resolvedBy string) map[string]any {
		d := map[string]any{
			"session": sess.ID,
			"tool":    lookup.req.ToolName,
			"outcome": outcome,
		}
		if reqAgent != proto.PermissionAgentClaude {
			d["agent"] = reqAgent
		}
		if lookup.req.Kind != "" {
			d["kind"] = lookup.req.Kind
		}
		if resolvedBy != "" {
			d["resolved_by"] = resolvedBy
		}
		if lookup.req.AgentID != "" {
			d["subagent"] = true
			if lookup.req.AgentType != "" {
				d["agent_type"] = lookup.req.AgentType
			}
		}
		if tmuxID := target.TmuxSessionID; tmuxID != "" {
			d["tmux_session_id"] = tmuxID
		} else if sessTmuxID := sess.CurrentTmuxSessionID(); sessTmuxID != "" {
			d["tmux_session_id"] = sessTmuxID
		}
		return d
	}

	if !lookup.pending {
		s.audit(r, "session.permission_to_terminal", sess.HostName, auditDetail("already_resolved", lookup.reason))
		writeErrorExtra(w, http.StatusConflict, "already_resolved", "this permission request was already resolved", map[string]any{
			"resolved_by": lookup.reason,
		})
		return
	}
	if reqAgent == proto.PermissionAgentOpenCode {
		if err := s.verifyOpenCodeSessionLive(r.Context(), sess, pane, lookup.req.SessionID); err != nil {
			s.audit(r, "session.permission_to_terminal", sess.HostName, auditDetail("already_resolved", proto.PermissionReasonClosed))
			writeErrorExtra(w, http.StatusConflict, "already_resolved", "this permission request is no longer pending", map[string]any{
				"resolved_by": proto.PermissionReasonClosed,
			})
			return
		}
	} else if isStrictPanePermissionAgent(reqAgent) && sess.CurrentPersistence() == "tmux" {
		if err := s.verifyTmuxPaneAccessLive(r.Context(), sess, pane); err != nil {
			s.audit(r, "session.permission_to_terminal", sess.HostName, auditDetail("already_resolved", proto.PermissionReasonClosed))
			writeErrorExtra(w, http.StatusConflict, "already_resolved", "this permission request is no longer pending", map[string]any{
				"resolved_by": proto.PermissionReasonClosed,
			})
			return
		}
	}
	if s.corrald == nil {
		writeError(w, http.StatusConflict, "hook_unavailable", "helper daemon is unavailable")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	relParams := proto.PermissionReleaseParams{ID: reqID}
	if reqAgent == proto.PermissionAgentDevin {
		relParams.Scope = proto.DevinScopeKey(sess.OwnerID, sess.HostID)
		relParams.GatewayInstanceID = s.devinGatewayInstanceID()
	}
	res, err := s.corrald.PermissionRelease(ctx, sess.OwnerID, sess.HostID, relParams)
	if err != nil {
		var rpcErr *proto.RPCError
		if errors.As(err, &rpcErr) && rpcErr.Code == proto.ErrAlreadyResolved {
			reason := parsePermResolvedReason(rpcErr.Message)
			s.permHooks.markResolvedWithBackend(sess.OwnerID, sess.HostID, proto.PermissionResolvedEventData{
				ID:             lookup.req.ID,
				AgentKind:      lookup.req.AgentKind,
				Kind:           lookup.req.Kind,
				LaunchToken:    lookup.req.LaunchToken,
				SessionID:      lookup.req.SessionID,
				TranscriptPath: lookup.req.TranscriptPath,
				ToolName:       lookup.req.ToolName,
				AgentID:        lookup.req.AgentID,
				AgentType:      lookup.req.AgentType,
				Reason:         reason,
			}, target, s.permBackendIdentityForSession(sess, pane))
			s.clearSubagentPermAlert(lookup.req.ID)
			s.wakeResolvedPermission(sess.OwnerID, sess.HostID, lookup.req, target)
			s.audit(r, "session.permission_to_terminal", sess.HostName, auditDetail("already_resolved", reason))
			writeErrorExtra(w, http.StatusConflict, "already_resolved", "this permission request was already resolved", map[string]any{
				"resolved_by": reason,
			})
			return
		}
		if errors.As(err, &rpcErr) && rpcErr.Code == proto.ErrNotFound {
			s.permHooks.markResolved(sess.OwnerID, sess.HostID, proto.PermissionResolvedEventData{
				ID:             lookup.req.ID,
				AgentKind:      lookup.req.AgentKind,
				Kind:           lookup.req.Kind,
				LaunchToken:    lookup.req.LaunchToken,
				SessionID:      lookup.req.SessionID,
				TranscriptPath: lookup.req.TranscriptPath,
				ToolName:       lookup.req.ToolName,
				AgentID:        lookup.req.AgentID,
				AgentType:      lookup.req.AgentType,
				Reason:         proto.PermissionReasonClosed,
			}, target)
			s.clearSubagentPermAlert(lookup.req.ID)
			s.wakeResolvedPermission(sess.OwnerID, sess.HostID, lookup.req, target)
			s.audit(r, "session.permission_to_terminal", sess.HostName, auditDetail("already_resolved", proto.PermissionReasonClosed))
			writeErrorExtra(w, http.StatusConflict, "already_resolved", "this permission request is no longer pending", map[string]any{
				"resolved_by": proto.PermissionReasonClosed,
			})
			return
		}
		if errors.Is(err, gw.ErrNotConnected) {
			affected, affectedOC := s.permHooks.onHostDisconnected(sess.OwnerID, sess.HostID)
			s.clearSubagentPermAlert(lookup.req.ID)
			for _, tgt := range affected {
				s.wakeMatchingPermissionSessions(tgt)
			}
			for _, ocSID := range affectedOC {
				s.wakeMatchingOpenCodeSessions(sess.OwnerID, sess.HostID, ocSID)
			}
			s.wakeResolvedPermission(sess.OwnerID, sess.HostID, lookup.req, target)
			s.audit(r, "session.permission_to_terminal", sess.HostName, auditDetail("hook_unavailable", ""))
			writeError(w, http.StatusConflict, "hook_unavailable", "helper daemon disconnected; answer in the terminal card")
			return
		}
		s.audit(r, "session.permission_to_terminal", sess.HostName, auditDetail("failed", ""))
		writeError(w, http.StatusBadGateway, "host_error", "could not release permission request on host")
		return
	}

	s.permHooks.markResolvedWithBackend(sess.OwnerID, sess.HostID, proto.PermissionResolvedEventData{
		ID:             lookup.req.ID,
		AgentKind:      lookup.req.AgentKind,
		Kind:           lookup.req.Kind,
		LaunchToken:    lookup.req.LaunchToken,
		SessionID:      lookup.req.SessionID,
		TranscriptPath: lookup.req.TranscriptPath,
		ToolName:       lookup.req.ToolName,
		AgentID:        lookup.req.AgentID,
		AgentType:      lookup.req.AgentType,
		Reason:         proto.PermissionReasonToTerminal,
	}, target, s.permBackendIdentityForSession(sess, pane))
	s.clearSubagentPermAlert(lookup.req.ID)
	s.wakeResolvedPermission(sess.OwnerID, sess.HostID, lookup.req, target)
	s.audit(r, "session.permission_to_terminal", sess.HostName, auditDetail("released", proto.PermissionReasonToTerminal))

	resolvedBy := proto.PermissionReasonToTerminal
	if res != nil && res.ResolvedBy != "" {
		resolvedBy = res.ResolvedBy
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"id":          lookup.req.ID,
		"resolved_by": resolvedBy,
	})
}
