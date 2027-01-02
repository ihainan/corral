// Package web is Corral's HTTP layer: JSON API, terminal WebSocket and the
// embedded single-page app.
package web

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ihainan/corral/internal/auth"
	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/netguard"
	"github.com/ihainan/corral/internal/notify"
	"github.com/ihainan/corral/internal/perf"
	"github.com/ihainan/corral/internal/speech"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
	"github.com/ihainan/corral/internal/vault"
)

// Access levels. Every route declares one; Routes() exposes the table so tests
// can assert nothing was registered without a decision.
type Access int

const (
	Public Access = iota
	SignedIn
	AdminOnly
	// External: called by another server, not a browser (the single sign-on
	// provider's back-channel logout): no site check, no login read.
	External
	// TokenRead and TokenWrite: /api/v1 routes authenticated strictly by
	// Authorization: Bearer personal access tokens (no cookie, no Origin check).
	TokenRead
	TokenWrite
	// TokenAdminRead and TokenAdminWrite: /api/v1/admin machine routes
	// authenticated strictly by Bearer PAT belonging to an admin user (P1-16).
	TokenAdminRead
	TokenAdminWrite
)

type Route struct {
	Method, Pattern string
	Access          Access
}

type Server struct {
	hostGate      keyedGate  // per host: opens, edits and forwarding dials take turns
	herdrRenameMu keyedMutex // per (owner, host): serializes herdr display name checks and writes
	cfg           *config.Config
	store         *store.Store
	auth          *auth.Service
	oidc          *auth.OIDC // single sign-on (nil: not set up)
	vault         *vault.Vault
	guard         *netguard.Guard
	terms         *term.Manager
	log           *slog.Logger
	mux           *http.ServeMux
	routes        []Route
	static        fs.FS

	herdrSocks               herdrSockets
	herdrCmds                cmdHostHub           // shared per-host herdr background-command scanner (herdr_bgcmd.go)
	tmuxWatch                tmuxWatchManager     // shared per-host tmux per-pane watcher (tmux_watch.go)
	observer                 *hostObserverManager // per-host multi-instance herdr+tmux auto-discovery (host_observer.go)
	herdrSeenSync            sync.Map             // herdr server key → *sync.Mutex (serializes Chat→CLI seen focus sync)
	paneAttaches             paneAttachSlots      // active single-pane PTY attaches per SSH client/terminal (api_pane_ws.go)
	gitCalls                 gitCalls             // the session card's git state, per folder (git_info.go)
	agentWorktrees           agentWorktreeCache   // background read-only git worktree recognition per (owner, host, dir) (agent_worktree.go)
	codexPanes               codexPaneLooks       // what each herdr server's Codex panes run, looked at shortly (codex_panes.go)
	codexThreadLooks         sync.Map             // session id → a look begun for cmdSession (herdr_bgcmd.go)
	convoClaimed             convoClaims          // (which Codex each conversation was found to be of)
	ocContested              ocContests           // (folders where two OpenCodes ran at once)
	herdrTimes               herdrServers         // when each herdr server's agents last changed (shared by its watchers)
	replies                  paneReplies          // answers to agents in herdr panes
	countdowns               screenCountdowns     // remembered countdown prompt digests for host-side replycd gate
	lookCountdowns           screenCountdowns     // remembered live panel-screen countdown digests for lookcd / herdr panel gate
	semScreens               semScreenStore       // remembered semantic prompt + tool_use instance per screen digest
	codexScreens             codexScreenStore     // remembered Codex prompt screens per digest for resize-tolerant reply verification
	permHooks                permHookStore        // pending & recently resolved structured permission requests
	codexPerms               codexPermWatcher     // active Corral-known Codex threads synced to corrald
	ocBridgeNudge            openCodeBridgeNudger
	verifyOCSessionLiveFn    func(ctx context.Context, sess *term.Session, pane, wantSID string) error // test-only override
	replyRefusals            replyRefusalStore                                                         // bounded async worker for DB-backed answer-card refusal evidence (admin only)
	screenFallbacks          screenFallbackTracker                                                     // rate-limited, shape-deduped screen fallback telemetry logger
	badOrigins               badOriginLog                                                              // rate-limited WARN log for mismatched Origin headers
	rewinds                  rewindStore                                                               // pending Claude Code in-place rewinds (lost on gateway restart)
	cxPressed                sync.Map                                                                  // convoReplyKey → time.Time: when keys or text last went to a Codex's pane (its title read before, stale)
	agyPressedMap            sync.Map                                                                  // convoReplyKey → time.Time: when keys or text last went to an agy pane (its screen wait check before, stale)
	dvPressedMap             sync.Map                                                                  // convoReplyKey → time.Time: when keys or text last went to a Devin pane (its screen wait check before, stale)
	ocPressedMap             sync.Map                                                                  // convoReplyKey → time.Time: when keys or text last went to an OpenCode pane (its screen wait check before, stale)
	agyPanes                 sync.Map                                                                  // sessID+"\x00"+pane → bool: herdr panes Corral bound to agy (fallback when herdr omits hp.Agent)
	agyPaneColsCache         sync.Map                                                                  // sessID+"\x00"+pane → int: last observed pane width (>=12) from tmux/herdr screen captures
	tmuxCmds                 sync.Map                                                                  // tmux session id → *cmdProber: commands its Claude Code left running (see convo_tmux_cmds.go)
	picks                    pendingConns                                                              // connections kept while the user picks what to open
	hostKeyTokens            pendingHostKeys                                                           // short-lived verified host keys from test/install-key to pin on host save
	devinHooks               devinHooks
	devinRejectMarkers       devinRejectMarkerStore
	devinGatewayIDOnce       sync.Once
	devinGatewayID           string
	devinPolicyMu            sync.Mutex
	devinPolicyScopeLocks    map[[2]int64]*sync.Mutex
	devinToolStatePool       devinToolStatePool
	devinAcceptOverride      *bool
	recentTestCaps           recentTestCapsCache // short-lived verified capability results from POST /api/hosts/test (B19)
	opening                  openSlots           // opens connecting or asking a host, per user
	files                    *sftpPool           // shared SFTP channels of the file panel
	hostSFTPs                hostSFTPLimiter     // per-host concurrency cap for host-scoped SFTP ops
	rec                      *recState           // recordings being made, and their pruning
	notifier                 *notify.Notifier    // nil disables push
	doneSettleDelay          time.Duration       // quiet settle delay before sending turn-done notifications (0 uses default 5s)
	fwd                      *forwarder
	code                     codeServers
	vis                      visibility
	looks                    paneLooks        // (agents shown on an agents page now: see paneWatched)
	waitAlerts               waitAlerts       // "needs you" alerts shown, to replace when no longer true
	notifyWg                 sync.WaitGroup   // tracks async notification goroutines spawned by onHerdrTransition
	approvalReceiptsEnabled  bool             // defaults to true: gates approval receipt recording, broadcast, and listing
	screenMatchV2Enabled     bool             // defaults to true: gates v2 call-ID binding and strict screen readiness checks; false fails closed to terminal-only mode
	receiptVerifyWg          sync.WaitGroup   // tracks server-side post-reply log-result verification goroutines
	closed                   atomic.Bool      // set by Close() so late goroutines never fire notifications after shutdown
	closeOnce                sync.Once        // serializes concurrent Close() callers so all wait for shutdown to complete
	notifyPrefsCache         notifyPrefsCache // per-user cached notification preferences (invalidated on settings write)
	herdrAlertMu             sync.Mutex
	herdrAlertAt             map[string]time.Time       // session ID → last agent notification time (for 3s bell dedup)
	doneNotifyRounds         map[string]doneNotifyRound // sessionID + "\x00" + paneID → last round whose done/failed alert was sent
	translateFlight          translateFlightState
	translateClient          *http.Client // test hook; nil uses translateDefaultClient
	translateClientOnce      sync.Once
	restartSup               restartSuppressor  // short-lived intentional in-place restart exit suppression (agents_restart.go)
	restartOps               *restartTestOps    // optional test-only override hooks for apiRestartAgent
	convertAgyLocks          strKeyedMutex      // per-(owner, host, sid) serialization for ACP<->Terminal conversion
	convertOps               *convertAgyTestOps // optional test-only override hooks for apiConvertAgentMode
	translateDefaultClient   *http.Client
	adminAuxClient           *http.Client // test hook; nil uses adminAuxDefaultClient
	adminAuxClientOnce       sync.Once
	adminAuxDefaultClient    *http.Client
	speechFlight             speechFlightState
	speechUserClient         *http.Client // test hook; nil uses speechUserDefaultClient
	speechUserClientOnce     sync.Once
	speechUserDefaultClient  *http.Client
	speechAdminClient        *http.Client // test hook; nil uses speechAdminDefaultClient
	speechAdminClientOnce    sync.Once
	speechAdminDefaultClient *http.Client
	stopConfirmWait          time.Duration                                                                                    // wait window to confirm detached remote stop exit; <=0 defaults to 2s
	speechNowFn              func() time.Time                                                                                 // optional test clock for daily speech quota date
	beforeSpeechKeepKeySave  func()                                                                                           // optional test hook called right before SaveSpeechConfigKeepKey
	beforeTranslateKeepKey   func()                                                                                           // optional test hook called right before SaveTranslateConfigKeepKey
	complete                 completions                                                                                      // the composer's completion listings, per session and folder
	convos                   convoStates                                                                                      // the conversation view's logs being read, per session
	subConvos                convoStates                                                                                      // and the logs of subagents opened from them
	subScans                 subScanSeen                                                                                      // what their logs said last (convo_subscan.go)
	quotaRuns                quotaRuns                                                                                        // when Claude Code was last asked for its quota (convo_quota.go)
	claudePlan               claudePlanCache                                                                                  // cached Claude Code subscription tier from `claude auth status`
	agyQuota                 agyQuotaCache                                                                                    // on-demand Antigravity quota cache & 15-min throttle (no background polling)
	agyAuthProbe             agyAuthProbeTracker                                                                              // debounced lightweight host token/proc auth probes for multi-account agy
	agyPendingLaunch         agyPendingLaunchStore                                                                            // short-lived (90s) launch/restart account bindings for agy sessions
	agySwitches              agySwitchManager                                                                                 // constrained in-browser agy login --no-browser switch flows
	agySwitchOps             *agySwitchTestOps                                                                                // optional test-only seams for agy account switch
	codexQuotaSeen           codexQuotaRecorded                                                                               // deduplicates passive Codex rollout quota writes to SQLite
	devinQuota               devinQuotaTracker                                                                                // throttles & singleflights Devin local cache reads per (owner, host)
	opencodeRefresh          openCodeRefreshTracker                                                                           // singleflights OpenCode quota fetches per (owner, host)
	claudeAuthSweep          subAuthSweepTracker                                                                              // 60s-throttled singleflight Claude logout checks on Subscriptions view
	codexAuthSweep           subAuthSweepTracker                                                                              // 60s-throttled singleflight Codex logout checks on Subscriptions view
	subRefreshErrors         subRefreshErrorStore                                                                             // records latest background refresh error code per subscription item
	opencodeHostSeen         hostThrottle                                                                                     // deduplicates passive OpenCode host registration in SQLite
	subscriptionRefreshFn    func(ctx context.Context, ownerID int64, provider, accountKey string) (quotaInfo, string, error) // test hook; nil uses real SSH refresh
	turns                    turnIndexes                                                                                      // the person's turns in those logs, for the page's panel of them (convo_turns.go)
	newAgents                newAgents                                                                                        // agents being started from the conversation page
	agentLaunchMeta          agentLaunchMetaCache                                                                             // short-lived inferred models & preflight cache per (owner, host, session, dir)
	exitedAgents             exitedAgentManager                                                                               // bounded, persisted exited-agent records keyed by instance ID
	claudeLists              sessionLists                                                                                     // Claude Code's sessions of a folder, as last listed
	agentHistCache           agentHistoryCache                                                                                // per-(user, host) LRU cache of parsed Claude history summaries
	agentBodySearch          agentBodySearchHub                                                                               // per-host single active full-text history search slot + cancellation
	histLocks                histLocks                                                                                        // one reading of a session's input history at a time
	convoScans               convoScans                                                                                       // scans of a host's processes, shared by its panes for a moment
	forceRescans             locateThrottle                                                                                   // per-host 10s rate limit for forced full rescans on active Claude miss
	locateMissLogs           locateMissLogger                                                                                 // per-pane rate limit for herdr Claude locate-miss WARN logs
	locateNowFn              func() time.Time                                                                                 // optional test clock shared by locate TTL, locating timeout, and throttles
	afterRevokeInvite        func()                                                                                           // optional test hook called right after RevokeInvite commits, before audit
	auditExportBusy          atomic.Bool                                                                                      // at most one audit CSV export in flight at a time
	peers                    peerLocateCache                                                                                  // latest locate scan's live (pid, procStart) -> Corral agent map per session
	askHook                  askHooks                                                                                         // Claude Code's question hook in hosts' settings: changes under way, what was read (askhook.go)

	sockMu   sync.Mutex
	socks    map[int64]map[*liveSocket]struct{} // open WebSockets per user, closed on sign-out
	pending  map[int64]map[*liveSocket]struct{} // connections being set up, cancelled on sign-out
	stopping bool                               // the gateway stops: opens of terminals are cancelled at once

	stopMu  sync.Mutex
	stopCtx context.Context // the stop's deadline, once it began (see BeginShutdown)

	restores   restorer         // sessions open before the restart, being opened again (restore.go)
	reconnects reconnectManager // per-host continuous reconnect loops for dropped mux sessions (reconnect.go)

	ssoFailureMu        sync.Mutex
	ssoLastFailure      *ssoFailureView // latest single sign-on failure for admin troubleshooting (in memory only)
	loginRevokeMu       sync.RWMutex    // orders last-login revocation against Reattach installation
	perf                *perf.Tracker
	perfDaily           *corraldPerfDaily
	corrald             atomic.Pointer[gw.Manager]
	corraldHints        corraldHintTracker
	corraldNotify       corraldNotifier
	onCorraldNotifySend func(userID int64, note notify.Note) // test hook, nil in production
	herdrDist           *herdr.Dist
	herdrInstall        herdrInstallManager
	events              *eventHub
	startedAt           time.Time
	sysSettings         *systemSettings
	diskUsage           *diskUsageCache

	loginExpiryMu sync.Mutex
	loginExpiryCh chan struct{} // closed and replaced whenever login timeouts change

	tokenTouch           *tokenTouchTracker
	tokenRate            *tokenRateLimiter
	tokenRateAudit       *tokenWindowThrottle
	tokenInactiveAudit   *tokenWindowThrottle
	tokenUnauthLog       *ipWindowThrottle
	tokenNowFn           func() time.Time // optional test clock for token expiry, touch throttle, and rate limit
	afterCreateTokenBody func()           // optional test hook called after decoding POST /api/me/tokens body, before re-checks and DB write
	beforeInsertToken    func()           // optional test hook called after final CheckLogin and before DB insert transaction
	v1TargetFallbackKey  [32]byte         // fallback MAC key only when Vault is nil (tests)
}

type liveSocket struct {
	loginHash string
	hostID    int64 // for pending connects: deleting the host cancels them
	cancel    context.CancelFunc
	opens     bool // an open of a terminal: the gateway stopping cancels it
}

// exitedAgentsEnabled reports whether CORRAL_EXITED_AGENTS tracking is enabled
// (defaults to true via config.Load; explicit false disables it).
func (s *Server) exitedAgentsEnabled() bool {
	return s != nil && s.cfg != nil && s.cfg.ExitedAgents
}

type Deps struct {
	Config   *config.Config
	Store    *store.Store
	Auth     *auth.Service
	Vault    *vault.Vault
	Guard    *netguard.Guard
	Terms    *term.Manager
	Log      *slog.Logger
	Static   fs.FS // built frontend; nil serves a placeholder
	Notifier *notify.Notifier
	// OIDCClient: what the single sign-on provider is asked by (nil: one of its own).
	OIDCClient *http.Client
}

func New(d Deps) *Server {
	s := &Server{cfg: d.Config, store: d.Store, auth: d.Auth, vault: d.Vault, guard: d.Guard, terms: d.Terms,
		log: d.Log, mux: http.NewServeMux(), static: d.Static, socks: map[int64]map[*liveSocket]struct{}{},
		pending: map[int64]map[*liveSocket]struct{}{}, herdrSocks: herdrSockets{path: map[string]string{}},
		notifier: d.Notifier, vis: visibility{seen: map[string]map[*liveSocket]bool{}}, fwd: newForwarder(), files: newSFTPPool(), code: codeServers{jobs: map[[2]int64]*codeJob{}}, perf: perf.New(perf.Options{}), startedAt: time.Now(),
		loginExpiryCh:           make(chan struct{}),
		tokenTouch:              newTokenTouchTracker(),
		tokenRate:               newTokenRateLimiter(personalTokenRateLimit, personalTokenRateWindow),
		tokenRateAudit:          newTokenWindowThrottle(personalTokenRateAuditWindow, personalTokenTableMaxEntries),
		tokenInactiveAudit:      newTokenWindowThrottle(personalTokenInactiveAuditWindow, personalTokenTableMaxEntries),
		tokenUnauthLog:          newIPWindowThrottle(personalTokenUnauthLogWindow, personalTokenTableMaxEntries),
		approvalReceiptsEnabled: d.Config == nil || d.Config.ApprovalReceipts,
		screenMatchV2Enabled:    d.Config == nil || d.Config.ScreenMatchV2,
	}
	_, _ = rand.Read(s.v1TargetFallbackKey[:])
	s.tmuxWatch.s = s
	s.exitedAgents.s = s
	s.exitedAgents.onEvict = s.evictExitedRecordsFromWatchers
	if s.exitedAgentsEnabled() {
		s.exitedAgents.startPruner()
	}
	s.permHooks.signer = d.Vault
	s.sysSettings = newSystemSettings(s.cfg, s.store, s.vault)
	s.sysSettings.onApply = s.applySystemSettingsSnapshot
	initSnap := s.sysSettings.snapshot()
	s.applySystemSettingsSnapshot(context.Background(), initSnap, initSnap, s.sysSettings.hasExplicitSSHMaxSessions())
	if s.cfg != nil && s.cfg.DataDir != "" {
		s.diskUsage = newDiskUsageCache(s.cfg.DataDir, s.recordingsDir(), diskUsageDefaultTTL)
	}
	s.restores.ctx, s.restores.stop = context.WithCancel(context.Background())
	s.startReplyRefusalWorker()
	s.startScreenFallbackWorker()
	s.initReconnects()
	s.events = newEventHub(s)
	s.observer = newHostObserverManager(s)
	s.observer.Begin()
	s.herdrCmds.setViewer(s.events.HasActiveHostViewer)
	s.events.SetOnHostViewerActive(s.herdrCmds.onViewerActive)
	s.auth.SetLocalLogin(s.cfg.LocalLogin)
	if s.cfg.OIDC != nil {
		s.oidc = auth.NewOIDC(s.cfg.OIDC, s.auth, d.OIDCClient)
		if s.cfg.OIDC.NeedsApproval() && s.log != nil {
			s.log.Warn("OIDC is enabled without CORRAL_OIDC_ALLOWED_GROUPS or CORRAL_OIDC_ALLOWED_EMAIL_DOMAINS (and CORRAL_OIDC_OPEN_SIGNUP is off): new SSO accounts will be created disabled until an administrator enables them; set an allowlist or CORRAL_OIDC_OPEN_SIGNUP=true")
		}
	}
	if s.cfg.LocalLogin == config.LocalLoginOff && s.log != nil {
		s.log.Warn("CORRAL_LOCAL_LOGIN=off: no one can sign in with a password, administrators neither — single sign-on is the only way in")
	}
	if s.log != nil {
		if s.cfg.PublicURL != nil && s.cfg.PublicURL.Scheme == "https" && len(s.cfg.TrustedProxies) == 0 {
			s.log.Warn("CORRAL_PUBLIC_URL uses https:// without CORRAL_TRUSTED_PROXIES; Corral does not terminate TLS itself, so when running behind a reverse proxy set CORRAL_TRUSTED_PROXIES to the proxy's exact IP or a small dedicated proxy subnet so client IPs are recorded accurately in audit logs and login rate limits are not shared across all users")
		}
		for _, p := range config.BroadTrustedProxies(s.cfg.TrustedProxies) {
			s.log.Warn("CORRAL_TRUSTED_PROXIES includes a broad subnet; clients inside that range can spoof X-Forwarded-For to bypass IP rate limits and forge audit log addresses — restrict it to the reverse proxy's exact IP or a small dedicated proxy subnet", "prefix", p.String())
		}
	}
	if s.notifier != nil {
		s.notifier.SetBadges(s.agentsWaiting) // (the app icon's number: agents waiting)
		s.notifier.SetSummaryFilter(s.allowSummaryItem)
		s.notifier.SetTitleOnlyCheck(func(uid int64) bool { return s.notifyPrefs(uid).NotifyTitleOnly })
		s.notifier.SetUserLangCheck(func(uid int64) string { return s.notifyPrefs(uid).Lang })
		s.notifier.SetSkipFocusedSubscription(s.events.IsSubscriptionFocused, s.events.BroadcastAlertDismiss)
		s.notifier.SetInPageAlert(s.events.BroadcastInPageAlert)
	}
	s.fwd.wg.Add(1)
	go s.fwd.reap()
	s.terms.OnAlert = s.onTerminalAlert
	s.terms.OnLost = s.onSessionLost
	s.terms.OnBeforeClose = s.onSessionBeforeClose
	s.waitAlerts.isSessionEnded = func(user int64, sessionID string) bool {
		if sessionID == "" {
			return false
		}
		sess, err := s.resolveWorkSession(user, sessionID)
		return err != nil || !sessRunning(sess)
	}
	s.terms.SetReconnectWindow(s.cfg.EffectiveReconnectWindow())
	s.terms.OnReconnectExpired = func(sess *term.Session, disconnectedAt time.Time, attempts int) {
		s.auditReconnectFailed(&reconnectEntry{
			sess:           sess,
			disconnectedAt: disconnectedAt,
			attempts:       attempts,
		}, nil, nil, "reconnect window exceeded", ReconnectReasonWindowExceeded)
	}
	prevEnd := s.terms.OnEnd
	s.terms.OnEnd = func(sess *term.Session, state string, d time.Duration) {
		s.removeReconnectingSession(sess)
		sshx.SetBusyObserver(sess.Client(), nil)
		s.onSessionEndedForCorrald(sess)
		s.codexPerms.forgetSession(s, sess.ID)
		s.newAgents.forgetSession(sess.ID)
		s.convoScans.clearInvalidPane(sess, 0, "")
		s.agentLaunchMeta.invalidateSession(sess.ID)
		s.broadcastSessionState(sess)
		s.events.ForgetSession(sess.ID)
		s.tabEnded(sess)
		if s.observer != nil {
			s.observer.NotifyAttached(sess.OwnerID, sess.HostID)
		}
		if prevEnd != nil {
			prevEnd(sess, state, d)
		}
	}
	s.auth.UseVault(d.Vault) // authenticator secrets are sealed like host credentials
	prev := s.auth.OnUserGone
	s.auth.OnUserGone = func(userID int64) {
		if prev != nil {
			prev(userID)
		}
		// Cancel what is still connecting and the open sockets first: those must
		// stop immediately; closing terminals can take a moment per host.
		s.closeSockets(userID, "")
		s.cancelRestores(userID, 0)
		s.cancelReconnects(userID, 0)
		s.closeUserForwards(userID)
		s.forgetUserCode(userID)
		s.forgetUserHerdrInstall(userID)
		s.agySwitches.cancelUser(userID)
		s.corraldHints.forgetUser(userID)
		s.permHooks.forgetUser(userID)
		s.ocBridgeNudge.forgetUser(userID)
		s.codexPerms.forgetUser(s, userID)
		s.agentWorktrees.forgetUser(userID)
		s.exitedAgents.forgetOwner(userID)
		s.invalidateNotifyPrefs(userID)
		if s.notifier != nil {
			s.notifier.Revoke(userID)
		}
		s.dropCorraldUser(userID)
		s.reconcileCorraldWatchForUser(userID)
		if s.observer != nil {
			s.observer.ForgetUser(userID)
		}
		s.terms.CloseUser(userID, "access revoked")
	}
	prevDisabled := s.auth.OnUserDisabled
	s.auth.OnUserDisabled = func(userID int64) {
		if prevDisabled != nil {
			prevDisabled(userID)
		}
		s.dropCorraldUser(userID)
		if mgr := s.CorraldManager(); mgr != nil {
			go func(m *gw.Manager, uid int64) {
				cctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				uname := ""
				if u, err := s.store.UserByID(cctx, uid); err == nil {
					uname = u.Username
				}
				m.CleanupUserHosts(cctx, uid, uname)
			}(mgr, userID)
		}
	}
	s.perfDaily = newCorraldPerfDaily(s.store, s.log, 0, nil)
	s.initCorrald()
	s.initHerdrDist()
	if s.cfg.DataDir != "" {
		if err := s.startRecordings(); err != nil {
			s.log.Error("cannot prepare session recordings; sessions are not recorded", "err", err)
		}
	}
	s.registerRoutes()
	return s
}

func (s *Server) Routes() []Route { return append([]Route(nil), s.routes...) }

// Handler serves the main site, and forwarded ports on their own subdomains.
func (s *Server) Handler() http.Handler {
	main := s.withHeaders(s.mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var cleanup func()
		r, cleanup = armBodyReadDeadline(w, r)
		defer cleanup()
		if port, id, ok := s.forwardLabel(r.Host); ok {
			s.serveForward(w, r, port, id)
			return
		}
		main.ServeHTTP(w, r)
	})
}

func (s *Server) registerRoutes() {
	// Public
	s.handle("GET /api/bootstrap", Public, s.apiBootstrap)
	s.handle("POST /api/setup", Public, s.apiSetup)
	s.handle("POST /api/setup/oidc", Public, s.apiSetupOIDC)
	s.handle("POST /api/login", Public, s.apiLogin)
	s.handle("POST /api/login/code", Public, s.apiLoginMFA)
	s.handle("GET /api/auth/oidc/start", Public, s.apiOIDCStart)
	s.handle("GET /api/auth/oidc/callback", Public, s.apiOIDCCallback)
	s.handle("POST /api/auth/oidc/backchannel", External, s.apiOIDCBackchannel)
	s.handle("GET /api/invites/{token}", Public, s.apiInviteInfo)
	s.handle("POST /api/invites/{token}/redeem", Public, s.apiInviteRedeem)

	// Signed in
	s.handle("POST /api/logout", SignedIn, s.apiLogout)
	s.handle("GET /api/me", SignedIn, s.apiMe)
	s.handle("PUT /api/me", SignedIn, s.apiUpdateMe)
	s.handle("PUT /api/me/avatar", SignedIn, s.apiPutAvatar)
	s.handle("DELETE /api/me/avatar", SignedIn, s.apiDeleteAvatar)
	s.handle("GET /api/users/{id}/avatar", SignedIn, s.apiGetAvatar)
	s.handle("POST /api/me/password", SignedIn, s.apiChangePassword)
	s.handle("POST /api/me/oidc/link", SignedIn, s.apiOIDCLink)
	s.handle("DELETE /api/me/oidc", SignedIn, s.apiOIDCUnlink)
	s.handle("GET /api/me/settings", SignedIn, s.apiGetSettings)
	s.handle("PATCH /api/me/settings", SignedIn, s.apiPatchSettings)
	s.handle("GET /api/me/translate", SignedIn, s.apiGetTranslateConfig)
	s.handle("PUT /api/me/translate", SignedIn, s.apiPutTranslateConfig)
	s.handle("POST /api/me/translate/test", SignedIn, s.apiTestTranslateConfig)
	s.handle("POST /api/me/translate/models", SignedIn, s.apiListUserTranslateModels)
	s.handle("POST /api/translate/thoughts", SignedIn, s.apiTranslateThoughts)
	s.handle("GET /api/speech/config", SignedIn, s.apiGetSpeechConfig)
	s.handle("POST /api/speech/transcribe", SignedIn, s.apiSpeechTranscribe)
	s.handle("GET /api/speech/prefs", SignedIn, s.apiGetSpeechPrefs)
	s.handle("PUT /api/speech/prefs", SignedIn, s.apiPutSpeechPrefs)
	s.handle("GET /api/speech/user-connection", SignedIn, s.apiGetSpeechUserConn)
	s.handle("PUT /api/speech/user-connection", SignedIn, s.apiPutSpeechUserConn)
	s.handle("DELETE /api/speech/user-connection", SignedIn, s.apiDeleteSpeechUserConn)
	s.handle("POST /api/speech/user-connection/test", SignedIn, s.apiTestSpeechUserConn)
	s.handle("POST /api/speech/user-connection/models", SignedIn, s.apiListSpeechUserModels)
	s.handle("GET /api/me/totp", SignedIn, s.apiTOTPStatus)
	s.handle("POST /api/me/totp/begin", SignedIn, s.apiTOTPBegin)
	s.handle("POST /api/me/totp/enable", SignedIn, s.apiTOTPEnable)
	s.handle("POST /api/me/totp/disable", SignedIn, s.apiTOTPDisable)
	s.handle("POST /api/me/totp/recovery", SignedIn, s.apiTOTPRecovery)
	s.handle("GET /api/me/tokens", SignedIn, s.apiListMyTokens)
	s.handle("POST /api/me/tokens", SignedIn, s.apiCreateMyToken)
	s.handle("DELETE /api/me/tokens/{id}", SignedIn, s.apiRevokeMyToken)

	s.handle("GET /api/hosts", SignedIn, s.apiListHosts)
	s.handle("POST /api/hosts", SignedIn, s.apiCreateHost)
	s.handle("POST /api/hosts/test", SignedIn, s.apiTestHost)
	s.handle("POST /api/hosts/install-key", SignedIn, s.apiInstallHostKey)
	s.handle("GET /api/hosts/{id}", SignedIn, s.apiGetHost)
	s.handle("PUT /api/hosts/{id}", SignedIn, s.apiUpdateHost)
	s.handle("DELETE /api/hosts/{id}", SignedIn, s.apiDeleteHost)
	s.handle("GET /api/hosts/{id}/hostkey", SignedIn, s.apiGetHostKey)
	s.handle("POST /api/hosts/{id}/probe", SignedIn, s.apiProbeHost)
	s.handle("GET /api/hosts/{id}/discovered-sessions", SignedIn, s.apiHostDiscoveredSessions)
	s.handle("PUT /api/hosts/{id}/install-hints", SignedIn, s.apiSetHostInstallHints)
	s.handle("GET /api/hosts/{id}/install-herdr", SignedIn, s.apiGetHerdrInstall)
	s.handle("POST /api/hosts/{id}/install-herdr", SignedIn, s.apiInstallHerdr)
	s.handle("GET /api/hosts/{id}/agy-switch/preview", SignedIn, s.apiAgySwitchPreview)
	s.handle("POST /api/hosts/{id}/agy-switch/start", SignedIn, s.apiAgySwitchStart)
	s.handle("GET /api/hosts/{id}/agy-switch/status", SignedIn, s.apiAgySwitchStatus)
	s.handle("POST /api/hosts/{id}/agy-switch/submit", SignedIn, s.apiAgySwitchSubmit)
	s.handle("POST /api/hosts/{id}/agy-switch/cancel", SignedIn, s.apiAgySwitchCancel)
	s.handle("POST /api/hosts/{id}/agy-switch/batch-restart", SignedIn, s.apiAgySwitchBatchRestart)

	s.handle("GET /api/credentials", SignedIn, s.apiListCredentials)
	s.handle("POST /api/credentials", SignedIn, s.apiCreateCredential)
	s.handle("PUT /api/credentials/{id}", SignedIn, s.apiRenameCredential)
	s.handle("DELETE /api/credentials/{id}", SignedIn, s.apiDeleteCredential)

	s.handle("GET /api/sessions", SignedIn, s.apiListSessions)
	s.handle("GET /api/discovered-shells", SignedIn, s.apiListDiscoveredShells)
	s.handle("GET /api/inbox/state", SignedIn, s.apiGetInboxState)
	s.handle("POST /api/inbox/snooze", SignedIn, s.apiInboxSnooze)
	s.handle("POST /api/inbox/mark-outcomes-read", SignedIn, s.apiInboxMarkOutcomesRead)
	s.handle("POST /api/inbox/deliveries/update", SignedIn, s.apiInboxDeliveriesUpdate)
	if s.exitedAgentsEnabled() {
		s.handle("GET /api/exited-agents", SignedIn, s.apiListExitedAgents)
		s.handle("POST /api/exited-agents/seen", SignedIn, s.apiExitedAgentSeen)
		s.handle("POST /api/exited-agents/unread", SignedIn, s.apiExitedAgentUnread)
		s.handle("POST /api/exited-agents/dismiss", SignedIn, s.apiExitedAgentDismiss)
	}
	s.handle("POST /api/sessions", SignedIn, s.apiOpenSession)
	s.handle("POST /api/sessions/{id}/attach", SignedIn, s.apiAttachSession)
	s.handle("PUT /api/sessions/{id}/name", SignedIn, s.apiRenameSession)
	s.handle("POST /api/sessions/{id}/reconnect", SignedIn, s.apiReconnectSession)
	s.handle("POST /api/sessions/{id}/end", SignedIn, s.apiEndSession)
	s.handle("DELETE /api/sessions/{id}", SignedIn, s.apiCloseSession)
	s.handle("GET /api/sessions/{id}/ws", SignedIn, s.apiSessionSocket)
	s.handle("GET /api/sessions/{id}/pane-ws", SignedIn, s.apiPaneSocket)
	s.handle("GET /api/events/ws", SignedIn, s.apiEventsSocket)
	s.handle("PUT /api/sessions/{id}/preview", SignedIn, s.apiPutPreview)
	s.handle("GET /api/sessions/{id}/preview", SignedIn, s.apiGetPreview)
	s.handle("GET /api/sessions/{id}/scrollback", SignedIn, s.apiSessionScrollback)
	s.handle("GET /api/sessions/{id}/tmux-prefix", SignedIn, s.apiSessionTmuxPrefix)
	s.handle("POST /api/sessions/{id}/tmux/focus-pane", SignedIn, s.apiSessionTmuxFocusPane)
	s.handle("POST /api/sessions/{id}/upload", SignedIn, s.apiUpload)
	s.handle("POST /api/sessions/{id}/herdr", SignedIn, s.apiHerdrAction)
	s.handle("POST /api/sessions/{id}/herdr/lineage", SignedIn, s.apiHerdrLineage)
	s.handle("GET /api/sessions/{id}/herdr/panes/{pane}/screen", SignedIn, s.apiHerdrScreen)
	s.handle("POST /api/sessions/{id}/herdr/panes/{pane}/reply", SignedIn, s.apiHerdrReply)
	s.handle("POST /api/sessions/{id}/herdr/panes/{pane}/seen", SignedIn, s.apiHerdrSeen)
	s.handle("POST /api/sessions/{id}/herdr/panes/{pane}/unread", SignedIn, s.apiHerdrUnread)
	s.handle("GET /api/sessions/{id}/approval-receipts", SignedIn, s.apiListApprovalReceipts)
	s.handle("POST /api/alerts/answer", SignedIn, s.apiAlertAnswer)
	s.handle("POST /api/telemetry/screen-fallback", SignedIn, s.apiScreenFallback)
	s.handle("GET /api/sessions/{id}/complete", SignedIn, s.apiComplete)
	s.handle("GET /api/sessions/{id}/conversation", SignedIn, s.apiConversation)
	s.handle("POST /api/sessions/{id}/conversation/interrupt", SignedIn, s.apiConversationInterrupt)
	s.handle("POST /api/sessions/{id}/conversation/unlook", SignedIn, s.apiConversationUnlook)
	s.handle("POST /api/sessions/{id}/conversation/send-now", SignedIn, s.apiConversationSendNow)
	s.handle("POST /api/sessions/{id}/conversation/close-dialog", SignedIn, s.apiConversationCloseDialog)
	s.handle("POST /api/sessions/{id}/conversation/panel-screen", SignedIn, s.apiConversationPanelScreen)
	s.handle("POST /api/sessions/{id}/conversation/panel", SignedIn, s.apiConversationPanel)
	s.handle("POST /api/sessions/{id}/conversation/mode", SignedIn, s.apiConversationMode)
	s.handle("POST /api/sessions/{id}/conversation/models", SignedIn, s.apiConversationModels)
	s.handle("POST /api/sessions/{id}/conversation/model", SignedIn, s.apiConversationModel)
	s.handle("POST /api/sessions/{id}/conversation/side", SignedIn, s.apiConversationSide)
	s.handle("POST /api/sessions/{id}/conversation/effort", SignedIn, s.apiConversationEffort)
	s.handle("POST /api/sessions/{id}/conversation/sent-missing", SignedIn, s.apiConversationSentMissing)
	s.handle("POST /api/sessions/{id}/conversation/sent-enter", SignedIn, s.apiConversationSentEnter)
	s.handle("POST /api/sessions/{id}/conversation/card", SignedIn, s.apiConversationCard)
	s.handle("POST /api/sessions/{id}/conversation/box-draft", SignedIn, s.apiConversationBoxDraft)
	s.handle("POST /api/sessions/{id}/conversation/agy-dismiss-survey", SignedIn, s.apiConversationAgyDismissSurvey)
	s.handle("POST /api/sessions/{id}/conversation/agy-trust", SignedIn, s.apiConversationAgyTrust)
	s.handle("POST /api/sessions/{id}/conversation/skip-update", SignedIn, s.apiConversationSkipUpdate)
	s.handle("POST /api/sessions/{id}/conversation/suggestion", SignedIn, s.apiConversationSuggestion)
	s.handle("POST /api/sessions/{id}/conversation/screen", SignedIn, s.apiConversationScreen)
	s.handle("POST /api/sessions/{id}/conversation/reply", SignedIn, s.apiConversationReply)
	s.handle("POST /api/sessions/{id}/conversation/permission", SignedIn, s.apiConversationPermission)
	s.handle("POST /api/sessions/{id}/conversation/permission/release", SignedIn, s.apiConversationPermissionRelease)
	s.handle("POST /api/sessions/{id}/conversation/acp-retry-auth", SignedIn, s.apiConversationACPRetryAuth)
	s.handle("POST /api/sessions/{id}/conversation/send", SignedIn, s.apiConversationSend)
	s.handle("POST /api/sessions/{id}/conversation/rewind", SignedIn, s.apiConversationRewind)
	s.handle("POST /api/sessions/{id}/conversation/command", SignedIn, s.apiConversationCommand)
	s.handle("GET /api/sessions/{id}/conversation/subagent", SignedIn, s.apiConversationSubagent)
	s.handle("GET /api/sessions/{id}/conversation/subagents", SignedIn, s.apiConversationSubagents)
	s.handle("GET /api/sessions/{id}/conversation/turns", SignedIn, s.apiConversationTurns)
	s.handle("GET /api/sessions/{id}/conversation/quota", SignedIn, s.apiConversationQuota)
	s.handle("POST /api/sessions/{id}/conversation/agy-account-ack", SignedIn, s.apiConversationAgyAccountAck)
	s.handle("GET /api/sessions/{id}/conversation/image", SignedIn, s.apiConversationImage)
	s.handle("POST /api/hosts/{id}/agents", SignedIn, s.apiHostNewAgent)
	s.handle("POST /api/sessions/{id}/agents", SignedIn, s.apiNewAgent)
	s.handle("POST /api/sessions/{id}/agents/check", SignedIn, s.apiCheckNewAgent)
	s.handle("POST /api/sessions/{id}/agents/preflight", SignedIn, s.apiPreflightNewAgent)
	s.handle("POST /api/sessions/{id}/agents/restart", SignedIn, s.apiRestartAgent)
	s.handle("POST /api/sessions/{id}/agents/convert-mode", SignedIn, s.apiConvertAgentMode)
	s.handle("POST /api/launch-intents", SignedIn, s.apiCreateLaunchIntent)
	s.handle("GET /api/launch-intents/{id}", SignedIn, s.apiGetLaunchIntent)
	s.handle("GET /api/sessions/{id}/agent-launch-info", SignedIn, s.apiAgentLaunchInfo)
	s.handle("GET /api/sessions/{id}/agent-models", SignedIn, s.apiAgentModels)
	s.handle("GET /api/sessions/{id}/agent-sessions", SignedIn, s.apiAgentSessions)
	s.handle("GET /api/sessions/{id}/agent-sessions/search", SignedIn, s.apiAgentSessionsBodySearch)
	s.handle("POST /api/sessions/{id}/agent-sessions/search/cancel", SignedIn, s.apiAgentSessionsBodyCancel)
	s.handle("GET /api/sessions/{id}/agent-sessions/preview", SignedIn, s.apiAgentSessionsPreview)
	s.handle("GET /api/sessions/{id}/claude-sessions", SignedIn, s.apiClaudeSessions)
	s.handle("GET /api/sessions/{id}/codex-sessions", SignedIn, s.apiCodexSessions)
	s.handle("GET /api/sessions/{id}/agy-sessions", SignedIn, s.apiAgySessions)
	s.handle("GET /api/sessions/{id}/input-history", SignedIn, s.apiInputHistory)
	s.handle("GET /api/sessions/{id}/shares", SignedIn, s.apiListShares)
	s.handle("POST /api/sessions/{id}/shares", SignedIn, s.apiAddShare)
	s.handle("DELETE /api/sessions/{id}/shares/{uid}", SignedIn, s.apiRemoveShare)
	s.handle("GET /api/shared", SignedIn, s.apiListShared)
	s.handle("GET /api/shared/{id}", SignedIn, s.apiGetShared)
	s.handle("GET /api/shared/{id}/ws", SignedIn, s.apiWatchSocket)
	s.handle("GET /api/sessions/{id}/files", SignedIn, s.apiFilesList)
	s.handle("GET /api/sessions/{id}/files/cwd", SignedIn, s.apiFilesCwd)
	s.handle("GET /api/sessions/{id}/git", SignedIn, s.apiGitInfo)
	s.handle("GET /api/sessions/{id}/git/pr", SignedIn, s.apiGitPR)
	s.handle("GET /api/sessions/{id}/git/changes", SignedIn, s.apiGitChanges)
	s.handle("GET /api/sessions/{id}/git/worktrees", SignedIn, s.apiGitWorktrees)
	s.handle("GET /api/sessions/{id}/pane-inspect", SignedIn, s.apiPaneInspect)
	s.handle("GET /api/sessions/{id}/pane-env", SignedIn, s.apiPaneEnv)
	s.handle("POST /api/sessions/{id}/pane-env/reveal", SignedIn, s.apiPaneEnvReveal)
	s.handle("GET /api/subscriptions", SignedIn, s.apiListSubscriptions)
	s.handle("POST /api/subscriptions/refresh", SignedIn, s.apiRefreshSubscription)
	s.handle("POST /api/subscriptions/hidden", SignedIn, s.apiSetSubscriptionHidden)
	s.handle("GET /api/sessions/{id}/files/download", SignedIn, s.apiFilesDownload)
	s.handle("GET /api/sessions/{id}/files/view", SignedIn, s.apiFilesView)
	s.handle("GET /api/sessions/{id}/files/text", SignedIn, s.apiFilesText)
	s.handleWrapped("GET /api/sessions/{id}/files/html", SignedIn, s.htmlPreviewErrors, s.apiFilesHTML)
	s.handle("GET /api/sessions/{id}/files/svg", SignedIn, s.apiFilesSVG)
	s.handle("POST /api/sessions/{id}/files/upload", SignedIn, s.apiFilesUpload)
	s.handle("POST /api/sessions/{id}/files/mkdir", SignedIn, s.apiFilesMkdir)
	s.handle("POST /api/sessions/{id}/files/rename", SignedIn, s.apiFilesRename)
	s.handle("POST /api/sessions/{id}/files/delete", SignedIn, s.apiFilesDelete)

	s.handle("GET /api/recordings", SignedIn, s.apiListRecordings)
	s.handle("GET /api/recordings/{id}", SignedIn, s.apiGetRecording)
	s.handle("GET /api/recordings/{id}/cast", SignedIn, s.apiRecordingCast)
	s.handle("DELETE /api/recordings/{id}", AdminOnly, s.apiDeleteRecording)

	s.handle("GET /api/forwards", SignedIn, s.apiListForwards)
	s.handle("POST /api/forwards", SignedIn, s.apiCreateForward)
	s.handle("PUT /api/forwards/{id}", SignedIn, s.apiUpdateForward)
	s.handle("DELETE /api/forwards/{id}", SignedIn, s.apiDeleteForward)
	s.handle("GET /api/hosts/{id}/ports", SignedIn, s.apiHostPorts)
	s.handle("GET /api/hosts/{id}/files", SignedIn, s.apiHostFilesList)
	s.handle("GET /api/hosts/{id}/files/view", SignedIn, s.apiHostFilesView)
	s.handle("POST /api/hosts/{id}/files/mkdir", SignedIn, s.apiHostFilesMkdir)
	s.handle("POST /api/hosts/{id}/upload", SignedIn, s.apiHostUpload)
	s.handle("GET /api/hosts/{id}/git/worktrees", SignedIn, s.apiHostGitWorktrees)
	s.handle("GET /api/hosts/{id}/ask-hook", SignedIn, s.apiAskHook)
	s.handle("POST /api/hosts/{id}/ask-hook", SignedIn, s.apiSetAskHook)
	s.handle("GET /api/hosts/{id}/devin-hook", SignedIn, s.apiGetDevinHook)
	s.handle("POST /api/hosts/{id}/devin-hook", SignedIn, s.apiSetDevinHook)
	s.handle("GET /fwd/{id}", Public, s.handleForwardOpen)

	s.handle("GET /api/hosts/{id}/code", SignedIn, s.apiCodeStatus)
	s.handle("POST /api/hosts/{id}/code", SignedIn, s.apiCodeStart)
	s.handle("POST /api/hosts/{id}/code/stop", SignedIn, s.apiCodeStop)

	s.handle("GET /api/changelog", SignedIn, s.apiChangelog)

	s.handle("GET /api/corrald/readme", SignedIn, s.apiCorraldReadme)
	s.handle("GET /api/corrald/changelog", SignedIn, s.apiCorraldChangelog)
	s.handle("POST /api/corrald/changelog/seen", SignedIn, s.apiCorraldChangelogSeen)
	s.handle("GET /api/corrald/notices", SignedIn, s.apiCorraldNotices)
	s.handle("POST /api/corrald/notices/seen", SignedIn, s.apiCorraldNoticesSeen)
	s.handle("GET /api/corrald/hints", SignedIn, s.apiGetCorraldHints)
	s.handle("GET /api/hosts/{id}/corrald", SignedIn, s.apiGetHostCorrald)
	s.handle("POST /api/hosts/{id}/corrald/hint/shown", SignedIn, s.apiMarkCorraldHintShown)
	s.handle("POST /api/hosts/{id}/corrald/hint/dismiss", SignedIn, s.apiDismissCorraldHint)
	s.handle("POST /api/hosts/{id}/corrald/install", SignedIn, s.apiInstallHostCorrald)
	s.handle("POST /api/hosts/{id}/corrald/cancel", SignedIn, s.apiCancelHostCorrald)
	s.handle("POST /api/hosts/{id}/corrald/pause", SignedIn, s.apiPauseHostCorrald)
	s.handle("POST /api/hosts/{id}/corrald/resume", SignedIn, s.apiResumeHostCorrald)
	s.handle("POST /api/hosts/{id}/corrald/remove", SignedIn, s.apiRemoveHostCorrald)
	s.handle("POST /api/hosts/{id}/corrald/update", SignedIn, s.apiUpdateHostCorrald)
	s.handle("POST /api/hosts/{id}/corrald/retry", SignedIn, s.apiRetryHostCorrald)

	s.handle("GET /api/push", SignedIn, s.apiPushInfo)
	s.handle("POST /api/push/subscriptions", SignedIn, s.apiPushSubscribe)
	s.handle("DELETE /api/push/subscriptions", SignedIn, s.apiPushUnsubscribe)
	s.handle("POST /api/push/test", SignedIn, s.apiPushTest)
	s.handle("GET /api/push/webhook", SignedIn, s.apiGetPushWebhook)
	s.handle("PUT /api/push/webhook", SignedIn, s.apiPutPushWebhook)
	s.handle("DELETE /api/push/webhook", SignedIn, s.apiDeletePushWebhook)
	s.handle("GET /api/push/deliveries", SignedIn, s.apiGetPushDeliveries)

	// Admin
	s.handle("GET /api/admin/users", AdminOnly, s.apiAdminListUsers)
	s.handle("GET /api/admin/users/{id}", AdminOnly, s.apiAdminGetUser)
	s.handle("PUT /api/admin/users/{id}", AdminOnly, s.apiAdminUpdateUser)
	s.handle("DELETE /api/admin/users/{id}", AdminOnly, s.apiAdminDeleteUser)
	s.handle("POST /api/admin/users/{id}/password", AdminOnly, s.apiAdminResetPassword)
	s.handle("POST /api/admin/users/{id}/totp/reset", AdminOnly, s.apiAdminResetTOTP)
	s.handle("POST /api/admin/users/{id}/logout", AdminOnly, s.apiAdminLogoutUser)
	s.handle("DELETE /api/admin/users/{id}/oidc", AdminOnly, s.apiAdminOIDCUnlink)
	s.handle("POST /api/admin/users", AdminOnly, s.apiAdminCreateUser)
	s.handle("GET /api/admin/sessions", AdminOnly, s.apiAdminListSessions)
	s.handle("POST /api/admin/sessions/{id}/end", AdminOnly, s.apiAdminEndSession)
	s.handle("GET /api/admin/invites", AdminOnly, s.apiAdminListInvites)
	s.handle("POST /api/admin/invites", AdminOnly, s.apiAdminCreateInvite)
	s.handle("POST /api/admin/invites/{id}/revoke", AdminOnly, s.apiAdminRevokeInvite)
	s.handle("GET /api/admin/audit", AdminOnly, s.apiAdminAudit)
	s.handle("GET /api/admin/audit/export", AdminOnly, s.apiAdminAuditExport)
	s.handle("GET /api/admin/perf", AdminOnly, s.apiAdminPerf)
	s.handle("GET /api/admin/reply-refusals", AdminOnly, s.apiAdminReplyRefusals)
	s.handle("DELETE /api/admin/reply-refusals", AdminOnly, s.apiAdminClearReplyRefusals)
	s.handle("GET /api/admin/reply-refusals/{id}/export", AdminOnly, s.apiAdminExportReplyRefusal)
	s.handle("GET /api/admin/screen-fallbacks", AdminOnly, s.apiAdminScreenFallbacks)
	s.handle("DELETE /api/admin/screen-fallbacks", AdminOnly, s.apiAdminClearScreenFallbacks)
	s.handle("GET /api/admin/screen-fallbacks/{hash}", AdminOnly, s.apiAdminScreenFallbackDetail)
	s.handle("GET /api/admin/screen-fallbacks/{hash}/export", AdminOnly, s.apiAdminExportScreenFallback)
	s.handle("GET /api/admin/corrald", AdminOnly, s.apiAdminGetCorrald)
	s.handle("PUT /api/admin/corrald", AdminOnly, s.apiAdminPutCorrald)
	s.handle("GET /api/admin/devin-capabilities", AdminOnly, s.apiAdminGetDevinCapabilities)
	s.handle("POST /api/admin/devin-capabilities/degrade", AdminOnly, s.apiAdminDegradeDevinCapabilities)
	s.handle("GET /api/admin/security-policy", AdminOnly, s.apiAdminGetSecurityPolicy)
	s.handle("PUT /api/admin/security-policy", AdminOnly, s.apiAdminPutSecurityPolicy)
	s.handle("GET /api/admin/settings", AdminOnly, s.apiAdminGetSettings)
	s.handle("PUT /api/admin/settings", AdminOnly, s.apiAdminPutSettings)
	s.handle("DELETE /api/admin/settings/{key}", AdminOnly, s.apiAdminResetSetting)
	s.handle("POST /api/admin/settings/aux-llm/test", AdminOnly, s.apiAdminTestAuxLLM)
	s.handle("POST /api/admin/settings/aux-llm/models", AdminOnly, s.apiAdminListAuxLLMModels)
	s.handle("POST /api/admin/settings/speech/test", AdminOnly, s.apiAdminTestSpeech)
	s.handle("POST /api/admin/settings/speech/models", AdminOnly, s.apiAdminListSpeechModels)
	s.handle("GET /api/admin/tokens", AdminOnly, s.apiAdminListTokens)
	s.handle("POST /api/admin/tokens/{id}/revoke", AdminOnly, s.apiAdminRevokeToken)

	// Script / CLI API v1 (Bearer personal access token only)
	s.handle("GET /api/v1/me", TokenRead, s.apiV1Me)
	s.handle("GET /api/v1/hosts", TokenRead, s.apiV1ListHosts)
	s.handle("GET /api/v1/sessions", TokenRead, s.apiV1ListSessions)
	s.handle("GET /api/v1/sessions/{id}/conversation", TokenRead, s.apiV1Conversation)
	s.handle("POST /api/v1/sessions/{id}/send", TokenWrite, s.apiV1Send)
	// Machine-auth admin routes for cliprobe daily probes (Bearer PAT + admin role, degrade-only, P1-16).
	s.handle("GET /api/v1/admin/devin-capabilities", TokenAdminRead, s.apiAdminGetDevinCapabilities)
	s.handle("POST /api/v1/admin/devin-capabilities/degrade", TokenAdminWrite, s.apiAdminDegradeDevinCapabilities)

	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok\n")) })
	s.mux.Handle("/api/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	}))
	s.mux.Handle("/", s.staticHandler())
}

type ctxKey int

const (
	userKey ctxKey = iota
	loginKey
	tokenKey
	bodyDeadlineKey
)

func currentUser(r *http.Request) *store.User {
	u, _ := r.Context().Value(userKey).(*store.User)
	return u
}
func loginHash(r *http.Request) string { h, _ := r.Context().Value(loginKey).(string); return h }
func currentToken(r *http.Request) *store.PersonalAccessToken {
	t, _ := r.Context().Value(tokenKey).(*store.PersonalAccessToken)
	return t
}

func (s *Server) handle(pattern string, access Access, h http.HandlerFunc) {
	method, path, _ := strings.Cut(pattern, " ")
	s.routes = append(s.routes, Route{Method: method, Pattern: path, Access: access})
	s.mux.Handle(pattern, s.guardRequest(access, h))
}

func (s *Server) handleWrapped(pattern string, access Access, wrap func(http.Handler) http.Handler, h http.HandlerFunc) {
	method, path, _ := strings.Cut(pattern, " ")
	s.routes = append(s.routes, Route{Method: method, Pattern: path, Access: access})
	s.mux.Handle(pattern, wrap(s.guardRequest(access, h)))
}

// guardRequest applies the cross-site check and the declared access level.
func (s *Server) guardRequest(access Access, h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if access == External {
			r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
			h(w, r)
			return
		}
		if access == TokenRead || access == TokenWrite || access == TokenAdminRead || access == TokenAdminWrite {
			r.Body = http.MaxBytesReader(w, r.Body, s.bodyLimit(r))
			u, tok, ok := s.authenticateBearer(w, r, access)
			if !ok {
				return
			}
			if (access == TokenAdminRead || access == TokenAdminWrite) && u.Role != "admin" {
				s.auditV1Denied(r, u, tok, http.StatusForbidden, "admin_required")
				writeError(w, http.StatusForbidden, "forbidden", "admin privileges required")
				return
			}
			ctx := context.WithValue(r.Context(), userKey, u)
			ctx = context.WithValue(ctx, tokenKey, tok)
			r = r.WithContext(ctx)
			if Version != "" {
				w.Header().Set("X-Corral-Version", Version)
			}
			h(w, r)
			return
		}
		if !s.sameOrigin(r) {
			s.warnBadOrigin(r.Header.Get("Origin"))
			writeError(w, http.StatusForbidden, "bad_origin", "request did not come from this site")
			return
		}
		if access != Public || r.Method != http.MethodGet {
			r.Body = http.MaxBytesReader(w, r.Body, s.bodyLimit(r))
		}
		tok := s.sessionCookie(r)
		u, hash, err := s.auth.Authenticate(r.Context(), tok)
		if err == nil {
			ctx := context.WithValue(r.Context(), userKey, u)
			ctx = context.WithValue(ctx, loginKey, hash)
			r = r.WithContext(ctx)
			if r.Header.Get("Upgrade") == "" {
				s.syncSessionCookieExpiry(w, r, tok, hash)
			}
		}
		// Enforce account-setup gates in order: a forced password change runs
		// before required two-step sign-in so an account needing both never
		// deadlocks. SSO logins are exempt from require_totp.
		if err == nil && access != Public {
			switch s.sessionGate(r.Context(), u, hash) {
			case "password_change_required":
				if !mustChangeAllowed[r.Pattern] {
					writeError(w, http.StatusForbidden, "password_change_required", "choose your own password first")
					return
				}
			case "mfa_required":
				if !mfaSetupAllowed[r.Pattern] {
					writeError(w, http.StatusForbidden, "mfa_required", "two-step sign-in is required by your administrator")
					return
				}
			}
		}
		switch access {
		case SignedIn:
			if err != nil {
				writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
				return
			}
		case AdminOnly:
			if err != nil {
				writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
				return
			}
			if !u.IsAdmin() {
				writeError(w, http.StatusForbidden, "forbidden", "administrators only")
				return
			}
		}
		if (access == SignedIn || access == AdminOnly) && Version != "" {
			w.Header().Set("X-Corral-Version", Version)
		}
		h(w, r)
	})
}

// The routes an account that must change its password may use.
var mustChangeAllowed = map[string]bool{
	"GET /api/me":           true,
	"POST /api/me/password": true,
	"POST /api/logout":      true,
}

// The routes a password-signed-in account without TOTP may use while the
// require_totp security policy is active.
var mfaSetupAllowed = map[string]bool{
	"GET /api/me":              true,
	"POST /api/logout":         true,
	"GET /api/me/totp":         true,
	"POST /api/me/totp/begin":  true,
	"POST /api/me/totp/enable": true,
}

// sessionGate returns the active setup gate ("password_change_required" or
// "mfa_required") that blocks a signed-in session from accessing normal APIs,
// terminals, and forwarded ports. Password change always takes precedence over
// two-step setup so an account requiring both can complete them in order.
func (s *Server) sessionGate(ctx context.Context, u *store.User, sessionHash string) string {
	if u == nil {
		return ""
	}
	if u.MustChangePassword {
		return "password_change_required"
	}
	if s.mfaRequiredFor(ctx, u, sessionHash) {
		return "mfa_required"
	}
	return ""
}

// mfaRequiredFor reports whether the given signed-in user and login session
// must set up two-step sign-in before accessing regular endpoints.
// SSO sessions (recorded in oidc_logins) are exempt.
func (s *Server) mfaRequiredFor(ctx context.Context, u *store.User, sessionHash string) bool {
	if u == nil || u.TOTP {
		return false
	}
	pol, err := s.store.SecurityPolicy(ctx)
	if err != nil || !pol.RequireTOTP {
		return false
	}
	if sessionHash != "" {
		if _, _, _, isSSO, err := s.store.OIDCLoginOf(ctx, sessionHash); err == nil && isSSO {
			return false
		}
	}
	return true
}

// defaultRequestBodyReadTimeout is the maximum time an HTTP request may take to
// transmit its request body before a handler explicitly takes ownership of the
// connection deadline. The gateway's http.Server intentionally omits a global
// ReadTimeout so WebSockets, accepted file uploads, speech transcription, and
// proxied forwarded-port requests can manage their own connection lifetimes;
// arming the deadline at the outermost Handler ensures no early rejection path
// (missing Origin, 404/405, unauthenticated upload/speech/forward, or GET/HEAD
// with a body) can leave a connection held open by a stalled body.
const defaultRequestBodyReadTimeout = 30 * time.Second

// requestBodyReadTimeout is the active body read deadline duration; tests may
// temporarily shorten it.
var requestBodyReadTimeout = defaultRequestBodyReadTimeout

// shouldLimitBodyReadTime reports whether Server.Handler should arm
// requestBodyReadTimeout on r.
//
// Only WebSocket/protocol upgrades (non-empty Upgrade header) and bodyless
// requests (nil/http.NoBody, or ContentLength == 0 with no Transfer-Encoding)
// are exempt. GET/HEAD requests carrying a body are NOT exempt, and long-body
// routes (/upload, /api/speech/transcribe, forwarded ports) keep the outer
// deadline until their auth/validation checks pass and they take ownership.
func shouldLimitBodyReadTime(r *http.Request) bool {
	if r.Header.Get("Upgrade") != "" {
		return false
	}
	if r.Body == nil || r.Body == http.NoBody {
		return false
	}
	if r.ContentLength == 0 && len(r.TransferEncoding) == 0 {
		return false
	}
	return true
}

// armBodyReadDeadline sets a connection read deadline at the outermost handler
// layer for any request carrying a body and attaches a deadlineBodyReader to
// r.Body and r.Context() so downstream handlers can cleanly hand off deadline
// ownership once they accept a long-running transfer or proxy request.
// Callers must defer the returned cleanup function.
func armBodyReadDeadline(w http.ResponseWriter, r *http.Request) (*http.Request, func()) {
	if deadlineFromContext(r) != nil || !shouldLimitBodyReadTime(r) {
		return r, func() {}
	}
	timeout := requestBodyReadTimeout
	if timeout <= 0 {
		return r, func() {}
	}
	rc := http.NewResponseController(w)
	if err := rc.SetReadDeadline(time.Now().Add(timeout)); err != nil {
		// ResponseWriter does not support deadlines (e.g. httptest.ResponseRecorder).
		return r, func() {}
	}
	br := &deadlineBodyReader{
		ReadCloser:    r.Body,
		w:             w,
		rc:            rc,
		contentLength: r.ContentLength,
	}
	r = r.WithContext(context.WithValue(r.Context(), bodyDeadlineKey, br))
	r.Body = br
	return r, br.cleanup
}

func deadlineFromContext(r *http.Request) *deadlineBodyReader {
	br, _ := r.Context().Value(bodyDeadlineKey).(*deadlineBodyReader)
	return br
}

// takeBodyReadDeadline transfers ownership of the connection read deadline from
// the outer deadlineBodyReader to the calling handler. Call right before
// setting a handler-managed read deadline (e.g. beginTransfer or
// apiSpeechTranscribe) so the outer reader will neither clobber that deadline
// during Read/Close nor drain/expire the body on handler return.
func takeBodyReadDeadline(r *http.Request) {
	if br := deadlineFromContext(r); br != nil {
		br.takeOwnership(false)
	}
}

// releaseBodyReadDeadline transfers ownership of the connection read deadline
// from the outer deadlineBodyReader and clears any still-armed outer deadline.
// Used right before proxying an accepted forwarded-port request so proxied apps
// can legitimately receive long-running request bodies.
func releaseBodyReadDeadline(r *http.Request) {
	if br := deadlineFromContext(r); br != nil {
		br.takeOwnership(true)
	}
}

const (
	deadlineActive int32 = iota
	deadlineCleared
	deadlineHandedOff
)

// deadlineBodyReader clears the connection read deadline as soon as the request
// body finishes (EOF, full Content-Length read, read/size error, or Close) so
// Go's background disconnect reader does not cancel long-running handlers after
// the body has been read. If a downstream handler calls takeOwnership, this
// reader stops managing the connection deadline altogether.
type deadlineBodyReader struct {
	io.ReadCloser
	w             http.ResponseWriter
	rc            *http.ResponseController
	contentLength int64
	readBytes     int64
	state         atomic.Int32
	readErr       atomic.Bool
}

func (b *deadlineBodyReader) clearDeadline() {
	if b.state.CompareAndSwap(deadlineActive, deadlineCleared) {
		_ = b.rc.SetReadDeadline(time.Time{})
	}
}

func (b *deadlineBodyReader) takeOwnership(clear bool) {
	prev := b.state.Swap(deadlineHandedOff)
	if clear && prev == deadlineActive {
		_ = b.rc.SetReadDeadline(time.Time{})
	}
}

func (b *deadlineBodyReader) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if b.state.Load() == deadlineHandedOff {
		return n, err
	}
	b.readBytes += int64(n)
	if err != nil {
		if !errors.Is(err, io.EOF) {
			b.readErr.Store(true)
			// Ask net/http to close the connection after writing the error
			// response rather than reusing it after an incomplete/timed-out body.
			b.w.Header().Set("Connection", "close")
		}
		b.clearDeadline()
	} else if b.contentLength > 0 && b.readBytes >= b.contentLength {
		// All declared body bytes have been read; clear immediately even if the
		// caller does not perform a trailing read to observe io.EOF.
		b.clearDeadline()
	}
	return n, err
}

func (b *deadlineBodyReader) Close() error {
	// Close under the active deadline (if not already cleared or handed off) so
	// any unread body drain inside net/http remains bounded, then clear for
	// keep-alive. If handed off, clearDeadline is a no-op so the handler's own
	// deadline is never disturbed.
	err := b.ReadCloser.Close()
	b.clearDeadline()
	return err
}

func (b *deadlineBodyReader) cleanup() {
	if b.state.Load() == deadlineHandedOff {
		return
	}
	if b.readErr.Load() {
		// A non-EOF body read error (such as i/o timeout) already cleared the
		// deadline so the handler could finish writing its 4xx response cleanly.
		// For Content-Length bodies, net/http's finishRequest still calls
		// reqBody.Close() and attempts to drain remaining bytes even when
		// Connection: close is set; close the underlying body with an expired
		// deadline now so finishRequest does not block on a stalled client,
		// then clear the deadline again.
		_ = b.rc.SetReadDeadline(time.Unix(1, 0))
		_ = b.ReadCloser.Close()
		_ = b.rc.SetReadDeadline(time.Time{})
		return
	}
	if b.state.Load() == deadlineCleared {
		return
	}
	// The handler returned without reading the body to EOF or hitting an error
	// (e.g. early 401/403/404/405/429 rejection or GET/HEAD with an unread
	// body). Drain a small unread body while the read deadline is still armed
	// so net/http's post-handler close cannot block indefinitely on a stalled
	// client.
	_, err := io.CopyN(io.Discard, b.ReadCloser, 64<<10)
	if errors.Is(err, io.EOF) {
		_ = b.ReadCloser.Close()
		b.clearDeadline()
		return
	}
	// Body timed out, errored, or exceeded the small drain cap: leave the read
	// deadline expired and let net/http's finishRequest observe the failed
	// reqBody.Close() so it closes the stalled/desynced connection instead of
	// reusing it.
	_ = b.rc.SetReadDeadline(time.Unix(1, 0))
}

func (s *Server) bodyLimit(r *http.Request) int64 {
	if strings.HasPrefix(r.URL.Path, "/api/v1/") {
		return apiV1MaxBodyBytes
	}
	if strings.HasSuffix(r.URL.Path, "/upload") {
		return s.sysSettings.UploadMaxBytes() + 1<<20
	}
	if r.URL.Path == "/api/speech/transcribe" {
		return speech.MaxRequestBodyBytes + 64<<10
	}
	return 1 << 20
}

// sameOrigin rejects state-changing requests (and WebSocket upgrades) that a
// browser sent on behalf of another site. Reads are allowed without an Origin.
func (s *Server) sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	isUpgrade := strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
	if (r.Method == http.MethodGet || r.Method == http.MethodHead) && !isUpgrade {
		return origin == "" || s.cfg.SameSite(origin)
	}
	return s.cfg.SameSite(origin)
}

const (
	badOriginLogWindow = 10 * time.Minute
	badOriginLogCap    = 64
	badOriginMaxBytes  = 200
)

type badOriginLog struct {
	mu    sync.Mutex
	seen  map[string]time.Time
	nowFn func() time.Time
}

func (b *badOriginLog) allow(origin string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	if b.nowFn != nil {
		now = b.nowFn()
	}
	if b.seen == nil {
		b.seen = make(map[string]time.Time)
	}
	if last, ok := b.seen[origin]; ok {
		if now.Sub(last) < badOriginLogWindow {
			return false
		}
		b.seen[origin] = now
		return true
	}
	if len(b.seen) >= badOriginLogCap {
		clear(b.seen)
	}
	b.seen[origin] = now
	return true
}

func (s *Server) warnBadOrigin(origin string) {
	if origin == "" || s.log == nil {
		return
	}
	if len(origin) > badOriginMaxBytes {
		origin = origin[:badOriginMaxBytes]
	}
	if !s.badOrigins.allow(origin) {
		return
	}
	s.log.Warn(
		"request origin does not match CORRAL_PUBLIC_URL; set CORRAL_PUBLIC_URL (or CORRAL_EXTRA_URLS) to the address users open",
		"origin", origin,
		"public_url", s.cfg.Origin(),
	)
}

// originOf: the main site's origin this request came by (CORRAL_EXTRA_URLS:
// one of its ways in), else CORRAL_PUBLIC_URL's — for a link made for it.
func (s *Server) originOf(r *http.Request) string {
	if o := r.Header.Get("Origin"); o != "" && s.cfg.SameSite(o) {
		return o
	}
	return s.cfg.Origin()
}

func (s *Server) cookieName() string {
	if s.cfg.SecureCookies() {
		// __Host- forbids a Domain attribute, so forwarded-port subdomains can
		// neither read nor overwrite the main site's login.
		return "__Host-corral_session"
	}
	return "corral_session"
}

func (s *Server) sessionCookie(r *http.Request) string {
	c, err := r.Cookie(s.cookieName())
	if err != nil {
		return ""
	}
	return c.Value
}

const cookieExpirySyncThreshold = 5 // seconds of drift tolerated before re-issuing Set-Cookie

func (s *Server) setSessionCookie(w http.ResponseWriter, token string) {
	maxAgeSec := int(s.sysSettings.LoginMaxAge().Seconds())
	if maxAgeSec < 1 {
		maxAgeSec = 1
	}
	s.setSessionCookieWithMaxAge(w, token, maxAgeSec)
	if token != "" && s.store != nil {
		_ = s.store.SetLoginCookieMaxAge(context.Background(), auth.HashToken(token), int64(maxAgeSec))
	}
}

func (s *Server) setSessionCookieWithMaxAge(w http.ResponseWriter, token string, maxAgeSeconds int) {
	if maxAgeSeconds < 1 {
		maxAgeSeconds = 1
	}
	http.SetCookie(w, &http.Cookie{
		Name: s.cookieName(), Value: token, Path: "/", HttpOnly: true, Secure: s.cfg.SecureCookies(),
		SameSite: http.SameSiteLaxMode, MaxAge: maxAgeSeconds,
	})
}

func (s *Server) notifyLoginTimeoutsChanged() {
	s.loginExpiryMu.Lock()
	close(s.loginExpiryCh)
	s.loginExpiryCh = make(chan struct{})
	s.loginExpiryMu.Unlock()
}

func (s *Server) loginTimeoutSignal() <-chan struct{} {
	s.loginExpiryMu.Lock()
	ch := s.loginExpiryCh
	s.loginExpiryMu.Unlock()
	return ch
}

// syncSessionCookieExpiry compares the login's current expected absolute expiry
// (created_at + current login_max_age) against the persisted cookie_expires_at
// last issued for this login. When they differ by more than a small threshold
// (e.g. after changing login_max_age, including across gateway restarts), it
// re-issues Set-Cookie with the remaining lifetime and persists the new expiry.
// Server-side authentication still enforces shortened lifetimes immediately.
func (s *Server) syncSessionCookieExpiry(w http.ResponseWriter, r *http.Request, token, hash string) {
	if token == "" || hash == "" || s.store == nil || s.auth == nil {
		return
	}
	ls, err := s.store.LoginSessionByHash(r.Context(), hash)
	if err != nil {
		return
	}
	_, maxAge := s.auth.Timeouts()
	wantExpiresAt := ls.CreatedAt + int64(maxAge.Seconds())
	rem := wantExpiresAt - s.auth.Now().Unix()
	if rem < 1 {
		return
	}
	diff := wantExpiresAt - ls.CookieExpiresAt
	// (Only ever lengthened: a shorter limit is enforced here on every request,
	// so the browser never needs a shorter cookie — and a slow response that
	// carried one could otherwise outlive an extension made meanwhile.)
	if diff <= cookieExpirySyncThreshold {
		return
	}
	s.setSessionCookieWithMaxAge(w, token, int(rem))
	_ = s.store.SetLoginCookieExpiresAt(r.Context(), hash, wantExpiresAt)
}

// withDynamicLoginExpiry returns a child context that cancels when the login
// reaches its current expiry (recalculated dynamically if login_max_age changes
// while the connection is open).
func (s *Server) withDynamicLoginExpiry(parent context.Context, hash string) (context.Context, context.CancelFunc, func() bool) {
	ctx, cancel := context.WithCancel(parent)
	var expired atomic.Bool
	recheck := loginRecheck
	go func() {
		for {
			sig := s.loginTimeoutSignal()
			expiry, err := s.auth.LoginExpiry(ctx, hash)
			if err != nil {
				if ctx.Err() == nil {
					expired.Store(true)
					cancel()
				}
				return
			}
			rem := expiry.Sub(s.auth.Now())
			if rem <= 0 {
				expired.Store(true)
				cancel()
				return
			}
			wait := min(rem, recheck)
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-sig:
				timer.Stop()
			case <-timer.C:
			}
		}
	}()
	return ctx, cancel, expired.Load
}

func (s *Server) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: s.cookieName(), Value: "", Path: "/", HttpOnly: true,
		Secure: s.cfg.SecureCookies(), SameSite: http.SameSiteLaxMode, MaxAge: -1})
}

// clientIP returns the caller's address. X-Forwarded-For is honoured only when
// the direct peer is a configured trusted proxy, and then we take the rightmost
// address that is not itself a trusted proxy (the one our proxy actually saw).
func (s *Server) clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer, err := netip.ParseAddr(host)
	if err != nil || !s.trusted(peer) {
		return host
	}
	parts := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
	for i := len(parts) - 1; i >= 0; i-- {
		a, err := netip.ParseAddr(strings.TrimSpace(parts[i]))
		if err != nil {
			break
		}
		if !s.trusted(a) {
			return a.String()
		}
	}
	return host
}

func (s *Server) trusted(a netip.Addr) bool {
	a = a.Unmap()
	for _, p := range s.cfg.TrustedProxies {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

func (s *Server) withHeaders(next http.Handler) http.Handler {
	csp := "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob: https:; " +
		"font-src 'self' data:; connect-src 'self' " + wsOrigins(s.cfg.Origins()) + "; worker-src 'self'; manifest-src 'self'; " +
		"frame-ancestors 'none'; base-uri 'none'; form-action 'self'; object-src 'none'"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		micPolicy := "microphone=()"
		if s.sysSettings != nil {
			sp := s.sysSettings.SpeechOrgSnapshot()
			if sp.Configured || sp.AllowUser {
				micPolicy = "microphone=(self)"
			}
		}
		h.Set("Permissions-Policy", "camera=(), "+micPolicy+", geolocation=()")
		if s.cfg.SecureCookies() {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		next.ServeHTTP(w, r)
	})
}

// wsOrigins: the WebSocket origins of every way to the site, space-separated.
func wsOrigins(origins []string) string {
	ws := make([]string, len(origins))
	for i, o := range origins {
		ws[i] = wsOrigin(o)
	}
	return strings.Join(ws, " ")
}

func wsOrigin(origin string) string {
	if strings.HasPrefix(origin, "https://") {
		return "wss://" + strings.TrimPrefix(origin, "https://")
	}
	return "ws://" + strings.TrimPrefix(origin, "http://")
}

// sockets ------------------------------------------------------------------

func (s *Server) trackSocket(userID int64, ls *liveSocket) (func(), bool) {
	s.sockMu.Lock()
	if len(s.socks[userID]) >= maxSocketsPerUser {
		s.sockMu.Unlock()
		return nil, false
	}
	if s.socks[userID] == nil {
		s.socks[userID] = map[*liveSocket]struct{}{}
	}
	s.socks[userID][ls] = struct{}{}
	s.sockMu.Unlock()
	return func() {
		s.sockMu.Lock()
		delete(s.socks[userID], ls)
		if len(s.socks[userID]) == 0 {
			delete(s.socks, userID)
		}
		s.sockMu.Unlock()
	}, true
}

// trackPending registers an in-progress connection so revoking access cancels it.
func (s *Server) trackPending(userID int64, ls *liveSocket) func() {
	s.sockMu.Lock()
	if s.pending[userID] == nil {
		s.pending[userID] = map[*liveSocket]struct{}{}
	}
	s.pending[userID][ls] = struct{}{}
	if s.stopping && ls.opens {
		ls.cancel()
	}
	s.sockMu.Unlock()
	return func() {
		s.sockMu.Lock()
		delete(s.pending[userID], ls)
		if len(s.pending[userID]) == 0 {
			delete(s.pending, userID)
		}
		s.sockMu.Unlock()
	}
}

// cancelPendingForHost stops connects to a host that is being deleted.
func (s *Server) cancelPendingForHost(userID, hostID int64) {
	s.sockMu.Lock()
	defer s.sockMu.Unlock()
	for ls := range s.pending[userID] {
		if ls.hostID == hostID {
			ls.cancel()
		}
	}
}

// closeOtherLogins closes sockets and pending connects of every login of the
// user except keep (after a password change).
func (s *Server) closeOtherLogins(userID int64, keep string) {
	s.sockMu.Lock()
	defer s.sockMu.Unlock()
	for _, set := range []map[*liveSocket]struct{}{s.socks[userID], s.pending[userID]} {
		for ls := range set {
			if ls.loginHash != keep {
				ls.cancel()
			}
		}
	}
	s.endForwardOtherLogins(userID, keep)
	s.picks.dropLogins(userID, func(l string) bool { return l != keep })
	if s.notifier != nil {
		s.notifier.RevokeOtherLogins(userID, keep)
	}
}

// closeSockets closes a user's open terminal, watch, pane, and events sockets
// and cancels in-flight connections/transfers; with loginHash set, only those
// of that browser login. Returns the number of tracked connections cancelled.
func (s *Server) closeSockets(userID int64, loginHash string) int {
	s.picks.dropLogins(userID, func(l string) bool { return loginHash == "" || l == loginHash })
	s.sockMu.Lock()
	defer s.sockMu.Unlock()
	closed := 0
	for _, set := range []map[*liveSocket]struct{}{s.socks[userID], s.pending[userID]} {
		for ls := range set {
			if loginHash == "" || ls.loginHash == loginHash {
				ls.cancel()
				closed++
			}
		}
	}
	if loginHash != "" { // all of the user's: closeUserForwards and notifier.Revoke
		s.endForwardLogin(userID, loginHash)
		if s.notifier != nil {
			s.notifier.RevokeLogin(userID, loginHash)
		}
	}
	return closed
}

// helpers ------------------------------------------------------------------

type apiError struct {
	Error   string `json:"error"`
	Message string `json:"message"`
	Extra   any    `json:"extra,omitempty"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeJSONCompressed is writeJSON, gzipped where the answer is long and
// the browser takes gzip (a conversation, the list of sessions asked for
// every few seconds: on a phone's network, what they weigh shows). Fast
// rather than small: it is done on every request.
func writeJSONCompressed(w http.ResponseWriter, r *http.Request, status int, v any) {
	var buf bytes.Buffer
	_ = json.NewEncoder(&buf).Encode(v)
	writeJSONBytes(w, r, status, buf.Bytes())
}

// writeJSONBytes is writeJSONCompressed of an answer encoded already (one
// kept as its bytes: the session card's git, git_info.go's gitCalls).
func writeJSONBytes(w http.ResponseWriter, r *http.Request, status int, b []byte) {
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Add("Vary", "Accept-Encoding")
	if len(b) < compressFrom || !acceptsEncoding(r.Header.Get("Accept-Encoding"), "gzip") {
		w.WriteHeader(status)
		_, _ = w.Write(b)
		return
	}
	h.Set("Content-Encoding", "gzip")
	w.WriteHeader(status)
	zw, _ := gzip.NewWriterLevel(w, gzip.BestSpeed)
	_, _ = zw.Write(b)
	_ = zw.Close()
}

// compressFrom: an answer shorter than this goes as it is (gzip's own
// bytes and the time are not worth it).
const compressFrom = 4096

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, apiError{Error: code, Message: msg})
}

func writeErrorExtra(w http.ResponseWriter, status int, code, msg string, extra any) {
	writeJSON(w, status, apiError{Error: code, Message: msg, Extra: extra})
}

func readJSON(r *http.Request, v any) error {
	ct := r.Header.Get("Content-Type")
	if !strings.HasPrefix(ct, "application/json") {
		return errors.New("expected application/json")
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("unexpected data after the JSON body")
	}
	return nil
}

func readJSONWithNumbers(r *http.Request, v any) error {
	ct := r.Header.Get("Content-Type")
	if !strings.HasPrefix(ct, "application/json") {
		return errors.New("expected application/json")
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	dec.UseNumber()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("unexpected data after the JSON body")
	}
	return nil
}

func pathID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id, err == nil && id > 0
}

const auditWriteTimeout = 5 * time.Second

// audit records an already-completed action using a context detached from
// request cancellation (with a short timeout) so a client disconnecting right
// after a state change commits cannot drop the audit record.
func (s *Server) audit(r *http.Request, action, target string, detail map[string]any) {
	var uid *int64
	name := ""
	if u := currentUser(r); u != nil {
		uid, name = &u.ID, u.Username
	}
	if tok := currentToken(r); tok != nil {
		cp := make(map[string]any, len(detail)+3)
		for k, v := range detail {
			cp[k] = v
		}
		cp["auth"] = "token"
		cp["token_id"] = tok.ID
		cp["token_name"] = tok.Name
		detail = cp
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), auditWriteTimeout)
	defer cancel()
	if err := s.store.Audit(ctx, uid, name, action, target, s.clientIP(r), detail); err != nil {
		s.log.Error("audit write failed", "action", action, "err", err)
	}
}

func (s *Server) auditAs(r *http.Request, u *store.User, action, target string, detail map[string]any) {
	var uid *int64
	name := ""
	if u != nil {
		uid, name = &u.ID, u.Username
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), auditWriteTimeout)
	defer cancel()
	if err := s.store.Audit(ctx, uid, name, action, target, s.clientIP(r), detail); err != nil {
		s.log.Error("audit write failed", "action", action, "err", err)
	}
}

func (s *Server) internalError(w http.ResponseWriter, r *http.Request, err error) {
	s.log.Error("request failed", "method", r.Method, "path", r.URL.Path, "err", err)
	writeError(w, http.StatusInternalServerError, "internal", "something went wrong on the server")
}
