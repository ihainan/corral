//go:build linux

package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/ihainan/corral/internal/corrald/proto"
)

const (
	// DefaultMaxInotifyWatches caps the number of individual log files watched
	// via Linux inotify before automatically degrading to 1-second stat polling.
	DefaultMaxInotifyWatches = 256

	// DefaultWatchPollInterval is the cadence for checking /proc PID additions,
	// exits, exec transitions, and stat polling in poll-fallback mode.
	DefaultWatchPollInterval = 1 * time.Second

	// maxExtraLogsPerSub caps explicit per-subscriber log paths.
	maxExtraLogsPerSub = 1024
)

// WatchMode describes the active file monitoring mode.
const (
	WatchModeIdle    = "idle"
	WatchModeInotify = "inotify"
	WatchModePoll    = "poll"
)

// WatchEmitter receives hint-only agent.changed events produced by Watcher.
type WatchEmitter func(eventName string, data any) (proto.Event, error)

// WatchWatcherOptions configures a Watcher instance.
type WatchWatcherOptions struct {
	Locator         *Locator
	Validator       *PathValidator
	Herdr           *HerdrExecutor
	Emit            WatchEmitter
	MaxWatches      int
	PollInterval    time.Duration
	HerdrKickSettle time.Duration
	HerdrRetryBase  time.Duration
}

type watchSub struct {
	logs map[string]struct{}
}

// procEntry records identity, executable metadata, agent classification, and
// active log signature of an owned process so Watcher detects (pid, starttime)
// reuse, in-place exec transitions (including agent-to-agent exec), and log
// set changes on an existing agent PID.
type procEntry struct {
	ppid        int
	start       string
	comm        string
	exe         string
	cmdlineHash [32]byte
	agentKind   string
	logSig      string
	logPath     string
	herdrSocket string
	herdrPane   string
}

func (e procEntry) isAgent() bool {
	return e.agentKind != ""
}

type fileTrackState struct {
	exists bool
	dev    uint64
	ino    uint64
	size   int64
	mtime  int64
}

func isSQLiteWatchPath(p string) bool {
	return strings.HasSuffix(p, ".db") || strings.HasSuffix(p, ".db-wal")
}

func fileTrackFromInfo(info os.FileInfo) fileTrackState {
	st := fileTrackState{
		exists: true,
		size:   info.Size(),
		mtime:  info.ModTime().UnixNano(),
	}
	if sys, ok := info.Sys().(*syscall.Stat_t); ok && sys != nil {
		st.dev = uint64(sys.Dev)
		st.ino = uint64(sys.Ino)
	}
	return st
}

// Watcher monitors agent log file growth (via Linux inotify, with automatic
// 1-second stat polling fallback when the watched file count exceeds
// MaxWatches or inotify returns an error) and agent process set changes.
type Watcher struct {
	loc          *Locator
	val          *PathValidator
	emit         WatchEmitter
	maxWatches   int
	pollInterval time.Duration
	rd           *capReader

	// lifecycleMu strictly serializes Subscribe/Unsubscribe/Stop transitions
	// so a new run() loop can never start before a stopping run() loop has
	// completely exited and closed its inotify FD. Lock order: lifecycleMu -> mu.
	lifecycleMu sync.Mutex

	mu             sync.Mutex
	subs           map[any]*watchSub
	mode           string // WatchModeIdle, WatchModeInotify, WatchModePoll
	fallbackReason string // "", "limit", or "inotify_error"
	watchedCount   int
	running        bool
	cancel         context.CancelFunc
	doneCh         chan struct{}
	syncCh         chan struct{}

	// Loop-managed inotify & file state (map access synchronized by mu).
	inotifyFD   int
	inotifyFile *os.File
	wdToPath    map[int32]string
	pathToWD    map[string]int32
	fileStates  map[string]fileTrackState
	paneLogs    map[string]string // herdrSocket + "\x00" + herdrPane -> agent log path

	// Local herdr status monitor (started/stopped by run).
	herdrMon *herdrStatusMonitor

	// Process tracking state (accessed only by the single active run goroutine).
	ownedProcs map[int]procEntry
}

// NewWatcher constructs a paused Watcher. It consumes zero goroutines and zero
// inotify descriptors until the first subscriber attaches via Subscribe.
func NewWatcher(opts WatchWatcherOptions) *Watcher {
	maxW := opts.MaxWatches
	if maxW <= 0 {
		maxW = DefaultMaxInotifyWatches
	}
	interval := opts.PollInterval
	if interval <= 0 {
		interval = DefaultWatchPollInterval
	}
	procRoot := "/proc"
	if opts.Locator != nil && opts.Locator.procRoot != "" {
		procRoot = opts.Locator.procRoot
	}
	rd := newCapReader(procRoot)
	var nowFn func() time.Time
	if opts.Locator != nil {
		nowFn = opts.Locator.nowFn
	}
	w := &Watcher{
		loc:          opts.Locator,
		val:          opts.Validator,
		emit:         opts.Emit,
		maxWatches:   maxW,
		pollInterval: interval,
		rd:           rd,
		subs:         make(map[any]*watchSub),
		mode:         WatchModeIdle,
		syncCh:       make(chan struct{}, 1),
		inotifyFD:    -1,
		wdToPath:     make(map[int32]string),
		pathToWD:     make(map[string]int32),
		fileStates:   make(map[string]fileTrackState),
		paneLogs:     make(map[string]string),
		ownedProcs:   make(map[int]procEntry),
	}
	if opts.Herdr != nil {
		w.herdrMon = newHerdrStatusMonitor(
			opts.Herdr,
			rd,
			opts.Emit,
			w.lookupHerdrPaneLog,
			nowFn,
			opts.HerdrKickSettle,
			opts.HerdrRetryBase,
		)
	}
	return w
}

func (w *Watcher) lookupHerdrPaneLog(socket, paneID string) string {
	if socket == "" || paneID == "" {
		return ""
	}
	w.mu.Lock()
	logPath := w.paneLogs[socket+"\x00"+paneID]
	w.mu.Unlock()
	return logPath
}

func (w *Watcher) syncHerdrMonitoring(ctx context.Context) {
	if w.herdrMon == nil {
		return
	}
	type paneAgent struct {
		pid int
		ent procEntry
	}
	sockSet := make(map[string]struct{})
	byPane := make(map[string][]paneAgent)
	for pid, ent := range w.ownedProcs {
		if ent.herdrSocket != "" {
			sockSet[ent.herdrSocket] = struct{}{}
			if ent.isAgent() && ent.herdrPane != "" {
				pk := ent.herdrSocket + "\x00" + ent.herdrPane
				byPane[pk] = append(byPane[pk], paneAgent{pid: pid, ent: ent})
			}
		}
	}
	nextPaneLogs := make(map[string]string, len(byPane))
	for pk, agents := range byPane {
		panePIDs := make(map[int]struct{}, len(agents))
		for _, a := range agents {
			panePIDs[a.pid] = struct{}{}
		}
		var topLevel []paneAgent
		for _, a := range agents {
			if !w.hasAncestorInSet(a.pid, a.ent.ppid, panePIDs) {
				topLevel = append(topLevel, a)
			}
		}
		candidates := topLevel
		if len(candidates) == 0 {
			candidates = agents
		}
		sort.Slice(candidates, func(i, j int) bool {
			ai, aj := candidates[i], candidates[j]
			hasI, hasJ := ai.ent.logPath != "", aj.ent.logPath != ""
			if hasI != hasJ {
				return hasI
			}
			si, erri := strconv.ParseUint(ai.ent.start, 10, 64)
			sj, errj := strconv.ParseUint(aj.ent.start, 10, 64)
			if erri == nil && errj == nil && si != sj {
				return si < sj
			}
			if ai.ent.start != aj.ent.start {
				return ai.ent.start < aj.ent.start
			}
			return ai.pid < aj.pid
		})
		if candidates[0].ent.logPath != "" {
			nextPaneLogs[pk] = candidates[0].ent.logPath
		}
	}
	procSocks := make([]string, 0, len(sockSet))
	for s := range sockSet {
		procSocks = append(procSocks, s)
	}
	sort.Strings(procSocks)
	if w.val != nil {
		w.val.UpdateHerdrSockets("watch", procSocks)
	}
	w.mu.Lock()
	w.paneLogs = nextPaneLogs
	w.mu.Unlock()

	allSocks := procSocks
	if w.val != nil {
		allSocks = mergeUniqueStrings(allSocks, w.val.KnownHerdrSockets())
	}
	w.herdrMon.sync(ctx, allSocks)
}

// hasAncestorInSet reports whether pid has any ancestor process (walking ppid
// through w.ownedProcs, catching both direct and shell-wrapped child agents)
// that is present in targets.
func (w *Watcher) hasAncestorInSet(pid, ppid int, targets map[int]struct{}) bool {
	cur := ppid
	seen := make(map[int]struct{}, 8)
	seen[pid] = struct{}{}
	for depth := 0; depth < 32 && cur > 1; depth++ {
		if _, loop := seen[cur]; loop {
			return false
		}
		seen[cur] = struct{}{}
		if _, hit := targets[cur]; hit {
			return true
		}
		parent, ok := w.ownedProcs[cur]
		if !ok || parent.ppid <= 1 || parent.ppid == cur {
			return false
		}
		cur = parent.ppid
	}
	return false
}

// WatchStatus summarizes the current watcher state for agent.watch responses
// and daemon.health reporting.
type WatchStatus struct {
	Watching       bool
	Mode           string
	FallbackReason string
	WatchedFiles   int
	MaxFiles       int
}

// Status returns the current watcher status.
func (w *Watcher) Status() WatchStatus {
	w.mu.Lock()
	defer w.mu.Unlock()
	return WatchStatus{
		Watching:       w.running,
		Mode:           w.mode,
		FallbackReason: w.fallbackReason,
		WatchedFiles:   w.watchedCount,
		MaxFiles:       w.maxWatches,
	}
}

// Health returns the capability health string for daemon.health's caps["watch"].
func (w *Watcher) Health() string {
	st := w.Status()
	if st.Mode == WatchModePoll {
		if st.FallbackReason == "limit" {
			return fmt.Sprintf("degraded:poll_fallback(limit=%d)", st.MaxFiles)
		}
		return "degraded:poll_fallback(inotify_error)"
	}
	return "ok"
}

// NotifyDiscovered triggers a watch-set refresh when a locate scan discovers
// new log files.
func (w *Watcher) NotifyDiscovered() {
	select {
	case w.syncCh <- struct{}{}:
	default:
	}
}

// Subscribe registers or updates sub as an active watcher and sets its
// validated extra log paths (cleaned up automatically when sub unsubscribes).
// Serialized by lifecycleMu so a new run loop never overlaps a stopping one.
func (w *Watcher) Subscribe(sub any, logs []string) WatchStatus {
	validSet := make(map[string]struct{}, len(logs))
	for _, p := range logs {
		if len(validSet) >= maxExtraLogsPerSub {
			break
		}
		if _, ok := w.val.ValidatePath(p); ok {
			validSet[p] = struct{}{}
		}
	}

	w.lifecycleMu.Lock()
	defer w.lifecycleMu.Unlock()

	w.mu.Lock()
	entry, exists := w.subs[sub]
	if !exists {
		entry = &watchSub{logs: validSet}
		w.subs[sub] = entry
	} else {
		// Replace this subscriber's explicit log list so repeated watch calls
		// do not accumulate stale paths indefinitely.
		entry.logs = validSet
	}

	needStart := !w.running
	var ready chan struct{}
	if needStart {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		ready = make(chan struct{})
		w.cancel = cancel
		w.doneCh = done
		w.running = true
		w.wdToPath = make(map[int32]string)
		w.pathToWD = make(map[string]int32)
		w.fileStates = make(map[string]fileTrackState)
		w.ownedProcs = make(map[int]procEntry)

		targets := w.collectTargetLogsLocked()
		w.watchedCount = len(targets)
		if len(targets) > w.maxWatches {
			w.mode = WatchModePoll
			w.fallbackReason = "limit"
		} else {
			w.mode = WatchModeInotify
			w.fallbackReason = ""
		}
		go w.run(ctx, done, ready)
	}
	w.mu.Unlock()

	if needStart {
		<-ready
	} else {
		w.NotifyDiscovered()
	}
	return w.Status()
}

// Unsubscribe detaches sub and removes its extraLogs. When the last subscriber
// leaves, Unsubscribe waits for the watcher loop to exit completely before
// releasing lifecycleMu so a concurrent Subscribe cannot launch a second loop.
func (w *Watcher) Unsubscribe(sub any) WatchStatus {
	w.lifecycleMu.Lock()
	defer w.lifecycleMu.Unlock()

	w.mu.Lock()
	delete(w.subs, sub)
	var cancel context.CancelFunc
	var done chan struct{}
	stopping := len(w.subs) == 0 && w.running
	if stopping {
		cancel = w.cancel
		done = w.doneCh
	}
	w.mu.Unlock()

	if stopping {
		cancel()
		<-done
		w.mu.Lock()
		w.running = false
		w.cancel = nil
		w.doneCh = nil
		w.mode = WatchModeIdle
		w.fallbackReason = ""
		w.watchedCount = 0
		w.mu.Unlock()
	} else {
		w.NotifyDiscovered()
	}
	return w.Status()
}

// Stop shuts down the watcher immediately regardless of active subscribers,
// waiting until the background loop and inotify reader have exited.
func (w *Watcher) Stop() {
	w.lifecycleMu.Lock()
	defer w.lifecycleMu.Unlock()

	w.mu.Lock()
	w.subs = make(map[any]*watchSub)
	cancel := w.cancel
	done := w.doneCh
	running := w.running
	w.mu.Unlock()

	if running && cancel != nil {
		cancel()
		<-done
	}

	w.mu.Lock()
	w.running = false
	w.cancel = nil
	w.doneCh = nil
	w.mode = WatchModeIdle
	w.fallbackReason = ""
	w.watchedCount = 0
	w.mu.Unlock()
}

func (w *Watcher) collectTargetLogsLocked() []string {
	seen := make(map[string]struct{}, 16)
	addPath := func(p string) {
		seen[p] = struct{}{}
		if strings.HasSuffix(p, ".db") {
			// Also watch SQLite's companion WAL file so in-place/WAL writes
			// (e.g. Devin sessions.db-wal) emit immediate convo change hints.
			seen[p+"-wal"] = struct{}{}
		}
	}
	for _, sub := range w.subs {
		for p := range sub.logs {
			addPath(p)
		}
	}
	for _, p := range w.val.KnownLogs() {
		addPath(p)
	}
	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func (w *Watcher) run(ctx context.Context, done, ready chan struct{}) {
	defer close(done)

	w.reconcileWatches()
	if ready != nil {
		close(ready)
	}
	w.seedProcesses()
	w.syncHerdrMonitoring(ctx)

	inotifyCh := make(chan []string, 16)
	var readerWG sync.WaitGroup
	var readerCancel context.CancelFunc

	startReader := func() {
		if w.inotifyFile == nil || readerCancel != nil {
			return
		}
		rctx, rcancel := context.WithCancel(ctx)
		readerCancel = rcancel
		f := w.inotifyFile
		readerWG.Add(1)
		go func() {
			defer readerWG.Done()
			w.readInotifyLoop(rctx, f, inotifyCh)
		}()
	}
	stopReader := func() {
		if readerCancel != nil {
			readerCancel()
			if w.inotifyFile != nil {
				_ = w.inotifyFile.SetReadDeadline(time.Now())
			}
			readerWG.Wait()
			readerCancel = nil
		}
	}
	defer func() {
		if w.herdrMon != nil {
			w.herdrMon.stopAll()
		}
		stopReader()
		w.closeInotify()
	}()

	startReader()

	ticker := time.NewTicker(w.pollInterval)
	defer ticker.Stop()

	syncWatches := func() []string {
		wasFile := w.inotifyFile
		rebound := w.reconcileWatches()
		if wasFile != nil && w.inotifyFile == nil {
			stopReader()
		} else if wasFile == nil && w.inotifyFile != nil {
			startReader()
		}
		return rebound
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-w.syncCh:
			if rebound := syncWatches(); len(rebound) > 0 {
				w.emitChanged(nil, nil, rebound)
			}
			w.syncHerdrMonitoring(ctx)
		case changed := <-inotifyCh:
			if len(changed) > 0 {
				w.emitChanged(nil, nil, changed)
			}
		case <-ticker.C:
			added, removed := w.pollProcesses()
			w.syncHerdrMonitoring(ctx)
			var changedLogs []string
			if w.Status().Mode == WatchModePoll {
				changedLogs = w.pollFileGrowth()
			}
			// Reconcile if processes changed OR if any target log was rotated/
			// unlinked and is currently missing an active inotify watch.
			if len(added) > 0 || len(removed) > 0 || w.needsWatchRebind() {
				rebound := syncWatches()
				changedLogs = mergeUniqueStrings(changedLogs, rebound)
			}
			if len(added) > 0 || len(removed) > 0 || len(changedLogs) > 0 {
				w.emitChanged(added, removed, changedLogs)
			}
		}
	}
}

func mergeUniqueStrings(a, b []string) []string {
	if len(b) == 0 {
		return a
	}
	if len(a) == 0 {
		return b
	}
	seen := make(map[string]struct{}, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, s := range a {
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	for _, s := range b {
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	return out
}

func (w *Watcher) needsWatchRebind() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.mode != WatchModeInotify {
		return false
	}
	targets := w.collectTargetLogsLocked()
	if len(targets) != len(w.pathToWD) {
		return true
	}
	for _, p := range targets {
		if _, ok := w.pathToWD[p]; !ok {
			return true
		}
	}
	return false
}

func (w *Watcher) emitChanged(added, removed []int, logs []string) {
	if w.emit == nil {
		return
	}
	sort.Ints(added)
	sort.Ints(removed)
	if len(logs) > 0 {
		seen := make(map[string]struct{}, len(logs))
		norm := make([]string, 0, len(logs))
		for _, p := range logs {
			if strings.HasSuffix(p, ".db-wal") {
				p = strings.TrimSuffix(p, "-wal")
			}
			if _, ok := seen[p]; !ok {
				seen[p] = struct{}{}
				norm = append(norm, p)
			}
		}
		sort.Strings(norm)
		logs = norm
	}
	_, _ = w.emit(proto.EventAgentChanged, proto.AgentChangedEventData{
		AddedPIDs:   added,
		RemovedPIDs: removed,
		ChangedLogs: logs,
	})
}

func (w *Watcher) openInotify() error {
	if w.inotifyFD >= 0 {
		return nil
	}
	fd, err := syscall.InotifyInit1(syscall.IN_CLOEXEC | syscall.IN_NONBLOCK)
	if err != nil {
		return err
	}
	w.inotifyFD = fd
	w.inotifyFile = os.NewFile(uintptr(fd), "corrald-inotify")
	return nil
}

func (w *Watcher) closeInotify() {
	if w.inotifyFile != nil {
		_ = w.inotifyFile.Close()
		w.inotifyFile = nil
		w.inotifyFD = -1
	} else if w.inotifyFD >= 0 {
		_ = syscall.Close(w.inotifyFD)
		w.inotifyFD = -1
	}
	w.mu.Lock()
	w.wdToPath = make(map[int32]string)
	w.pathToWD = make(map[string]int32)
	w.mu.Unlock()
}

// reconcileWatches synchronizes inotify/poll watches with the current target
// log set. Whenever a tracked target path rebinds to a new file (inode changed
// or previously absent/deleted), it returns that path so the caller immediately
// emits a change hint and adopts the new file's current size as baseline.
func (w *Watcher) reconcileWatches() []string {
	w.mu.Lock()
	targets := w.collectTargetLogsLocked()
	w.mu.Unlock()

	allTargetSet := make(map[string]struct{}, len(targets))
	validTargets := make([]string, 0, len(targets))
	curStates := make(map[string]fileTrackState, len(targets))
	for _, p := range targets {
		allTargetSet[p] = struct{}{}
		f, _, ok := w.val.OpenChecked(p)
		if !ok {
			continue
		}
		if info, err := f.Stat(); err == nil {
			curStates[p] = fileTrackFromInfo(info)
			validTargets = append(validTargets, p)
		}
		_ = f.Close()
	}

	targetSet := make(map[string]struct{}, len(validTargets))
	for _, p := range validTargets {
		targetSet[p] = struct{}{}
	}

	var reboundChanged []string
	var replacedPaths []string

	w.mu.Lock()
	for _, p := range targets {
		cur, existsNow := curStates[p]
		prev, tracked := w.fileStates[p]
		if !existsNow {
			// Record missing target so when the file is created/recreated
			// later, rebinding recognizes it as a new file and emits a hint.
			w.fileStates[p] = fileTrackState{exists: false}
			continue
		}
		if !tracked {
			// First observation of a pre-existing target path: establish baseline.
			w.fileStates[p] = cur
			continue
		}
		if !prev.exists || prev.dev != cur.dev || prev.ino != cur.ino {
			// Rebound to a new file (previously absent/rotated or different inode):
			// emit an immediate change hint and reset baseline to current size.
			reboundChanged = append(reboundChanged, p)
			if prev.exists && (prev.dev != cur.dev || prev.ino != cur.ino) {
				replacedPaths = append(replacedPaths, p)
			}
			w.fileStates[p] = cur
		}
	}
	for p := range w.fileStates {
		if _, ok := allTargetSet[p]; !ok {
			delete(w.fileStates, p)
		}
	}
	w.mu.Unlock()

	if len(validTargets) > w.maxWatches {
		w.closeInotify()
		w.mu.Lock()
		w.mode = WatchModePoll
		w.fallbackReason = "limit"
		w.watchedCount = len(validTargets)
		w.mu.Unlock()
		return reboundChanged
	}

	if err := w.openInotify(); err != nil {
		w.closeInotify()
		w.mu.Lock()
		w.mode = WatchModePoll
		w.fallbackReason = "inotify_error"
		w.watchedCount = len(validTargets)
		w.mu.Unlock()
		return reboundChanged
	}

	replacedSet := make(map[string]struct{}, len(replacedPaths))
	for _, p := range replacedPaths {
		replacedSet[p] = struct{}{}
	}

	w.mu.Lock()
	var toRemove []struct {
		path string
		wd   int32
	}
	for p, wd := range w.pathToWD {
		_, stillValid := targetSet[p]
		_, inodeChanged := replacedSet[p]
		if !stillValid || inodeChanged {
			toRemove = append(toRemove, struct {
				path string
				wd   int32
			}{p, wd})
			delete(w.pathToWD, p)
			delete(w.wdToPath, wd)
		}
	}
	var toAdd []string
	for _, p := range validTargets {
		if _, exists := w.pathToWD[p]; !exists {
			toAdd = append(toAdd, p)
		}
	}
	w.mu.Unlock()

	for _, rm := range toRemove {
		_, _ = syscall.InotifyRmWatch(w.inotifyFD, uint32(rm.wd))
	}

	const mask = syscall.IN_MODIFY | syscall.IN_DELETE_SELF | syscall.IN_MOVE_SELF
	for _, p := range toAdd {
		wd, err := syscall.InotifyAddWatch(w.inotifyFD, p, mask)
		if err != nil {
			if errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EMFILE) {
				w.closeInotify()
				w.mu.Lock()
				w.mode = WatchModePoll
				w.fallbackReason = "inotify_error"
				w.watchedCount = len(validTargets)
				w.mu.Unlock()
				return reboundChanged
			}
			continue
		}
		w.mu.Lock()
		w.pathToWD[p] = int32(wd)
		w.wdToPath[int32(wd)] = p
		w.mu.Unlock()
	}

	w.mu.Lock()
	w.mode = WatchModeInotify
	w.fallbackReason = ""
	w.watchedCount = len(w.pathToWD)
	w.mu.Unlock()
	return reboundChanged
}

func (w *Watcher) readInotifyLoop(ctx context.Context, f *os.File, out chan<- []string) {
	buf := make([]byte, 4096)
	rawFD := int(f.Fd())
	for {
		if ctx.Err() != nil {
			return
		}
		n, err := f.Read(buf)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, os.ErrClosed) {
				return
			}
			var ne interface{ Timeout() bool }
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			return
		}
		if n < syscall.SizeofInotifyEvent {
			continue
		}
		changedSet := make(map[string]struct{})
		off := 0
		for off+syscall.SizeofInotifyEvent <= n {
			ev := (*syscall.InotifyEvent)(unsafe.Pointer(&buf[off]))
			wd := ev.Wd
			mask := ev.Mask
			nameLen := int(binary.LittleEndian.Uint32(buf[off+12 : off+16]))
			off += syscall.SizeofInotifyEvent + nameLen

			w.mu.Lock()
			path := w.wdToPath[wd]
			w.mu.Unlock()
			if path == "" {
				continue
			}
			if mask&(syscall.IN_DELETE_SELF|syscall.IN_MOVE_SELF|syscall.IN_IGNORED) != 0 {
				// Evict stale watch mapping immediately, mark the path absent
				// so reconcileWatches emits a hint again once a new file is
				// bound at this path, emit an immediate hint right away, and
				// schedule a watch re-bind.
				w.mu.Lock()
				delete(w.wdToPath, wd)
				if w.pathToWD[path] == wd {
					delete(w.pathToWD, path)
				}
				w.fileStates[path] = fileTrackState{exists: false}
				w.mu.Unlock()
				if mask&syscall.IN_IGNORED == 0 {
					_, _ = syscall.InotifyRmWatch(rawFD, uint32(wd))
				}
				changedSet[path] = struct{}{}
				w.NotifyDiscovered()
				continue
			}
			if mask&syscall.IN_MODIFY != 0 {
				if w.checkFileGrew(path) {
					changedSet[path] = struct{}{}
				}
			}
		}
		if len(changedSet) > 0 {
			list := make([]string, 0, len(changedSet))
			for p := range changedSet {
				list = append(list, p)
			}
			select {
			case out <- list:
			case <-ctx.Done():
				return
			}
		}
	}
}

func (w *Watcher) checkFileGrew(path string) bool {
	capCat := inferLogCap(path)
	info, err := w.rd.stat(capCat, path)
	if err != nil {
		w.mu.Lock()
		if _, tracked := w.fileStates[path]; tracked {
			w.fileStates[path] = fileTrackState{exists: false}
		}
		w.mu.Unlock()
		return false
	}
	cur := fileTrackFromInfo(info)
	w.mu.Lock()
	prev, had := w.fileStates[path]
	w.fileStates[path] = cur
	w.mu.Unlock()
	if !had {
		return true
	}
	if !prev.exists || prev.dev != cur.dev || prev.ino != cur.ino {
		return true
	}
	if isSQLiteWatchPath(path) {
		return cur.size != prev.size || cur.mtime != prev.mtime
	}
	return cur.size > prev.size
}

func (w *Watcher) pollFileGrowth() []string {
	w.mu.Lock()
	paths := make([]string, 0, len(w.fileStates))
	for p := range w.fileStates {
		paths = append(paths, p)
	}
	w.mu.Unlock()

	var changed []string
	for _, p := range paths {
		if w.checkFileGrew(p) {
			changed = append(changed, p)
		}
	}
	return changed
}

func (w *Watcher) listPIDNames() ([]string, error) {
	if w.loc != nil && w.loc.listPIDs != nil {
		return w.loc.listPIDs()
	}
	return w.rd.readDirNames(proto.ReadProc, w.loc.procRoot)
}

// seedProcesses builds the initial owned-process table keyed by PID with
// (starttime, comm, exe, cmdlineHash, agentKind, logSig).
func (w *Watcher) seedProcesses() {
	names, err := w.listPIDNames()
	if err != nil {
		return
	}
	w.ownedProcs = make(map[int]procEntry, 64)
	for _, name := range names {
		if !isAllDigits(name) {
			continue
		}
		pid, err := strconv.Atoi(name)
		if err != nil || pid <= 0 {
			continue
		}
		if ent, ok := w.inspectOwnedPID(name); ok {
			w.ownedProcs[pid] = ent
		}
	}
}

// pollProcesses compares the current owned process set by (pid, starttime),
// re-classifies existing PIDs whose comm, exe, or cmdline changed (including
// agent-to-agent exec), and detects active log set changes on known agents.
func (w *Watcher) pollProcesses() (added, removed []int) {
	names, err := w.listPIDNames()
	if err != nil {
		return nil, nil
	}

	curPIDs := make(map[int]struct{}, len(names))
	nextOwned := make(map[int]procEntry, len(w.ownedProcs))

	for _, name := range names {
		if !isAllDigits(name) {
			continue
		}
		pid, err := strconv.Atoi(name)
		if err != nil || pid <= 0 {
			continue
		}
		curPIDs[pid] = struct{}{}

		prev, hadPrev := w.ownedProcs[pid]
		if !hadPrev {
			ent, ok := w.inspectOwnedPID(name)
			if !ok {
				continue
			}
			nextOwned[pid] = ent
			if ent.isAgent() {
				added = append(added, pid)
			}
			continue
		}

		// Existing owned PID: check starttime, comm, exe, and (for node/bun or
		// known agents) cmdline to catch PID reuse and in-place exec().
		pidDir := filepath.Join(w.loc.procRoot, name)
		st, ok := w.loc.readProcStat(name)
		if !ok {
			if prev.isAgent() {
				removed = append(removed, pid)
			}
			continue
		}
		comm, ok := w.loc.readCommRaw(name)
		if !ok {
			if prev.isAgent() {
				removed = append(removed, pid)
			}
			continue
		}
		exe, _ := w.rd.readLink(proto.ReadProc, filepath.Join(pidDir, "exe"))

		startChanged := st.start != prev.start
		execChanged := comm != prev.comm || exe != prev.exe
		needCmdCheck := isClaudeRuntimeComm(comm) || isClaudeRuntimeComm(prev.comm) || prev.isAgent()
		if needCmdCheck && !startChanged && !execChanged {
			if w.readCmdlineHash(pidDir) != prev.cmdlineHash {
				execChanged = true
			}
		}

		if !startChanged && !execChanged {
			if ppid, err := strconv.Atoi(st.ppid); err == nil {
				prev.ppid = ppid
			}
			if prev.isAgent() {
				logSig, logPath := w.agentLogInfo(name, pidDir, prev.agentKind)
				if logSig != prev.logSig {
					prev.logSig = logSig
					prev.logPath = logPath
					added = append(added, pid)
				} else if logPath != prev.logPath {
					prev.logPath = logPath
				}
			}
			nextOwned[pid] = prev
			continue
		}

		// Re-classify on PID reuse or exec transition.
		ent, ok := w.inspectOwnedPID(name)
		if !ok {
			if prev.isAgent() {
				removed = append(removed, pid)
			}
			continue
		}
		nextOwned[pid] = ent
		if startChanged {
			if prev.isAgent() {
				removed = append(removed, pid)
			}
			if ent.isAgent() {
				added = append(added, pid)
			}
		} else {
			if prev.isAgent() && !ent.isAgent() {
				removed = append(removed, pid)
			} else if !prev.isAgent() && ent.isAgent() {
				added = append(added, pid)
			} else if prev.isAgent() && ent.isAgent() && (prev.agentKind != ent.agentKind || prev.logSig != ent.logSig) {
				removed = append(removed, pid)
				added = append(added, pid)
			}
		}
	}

	for pid, prev := range w.ownedProcs {
		if _, alive := curPIDs[pid]; !alive && prev.isAgent() {
			removed = append(removed, pid)
		}
	}

	w.ownedProcs = nextOwned
	return added, removed
}

func (w *Watcher) readCmdlineHash(pidDir string) [32]byte {
	raw, err := w.rd.readFile(proto.ReadProc, filepath.Join(pidDir, "cmdline"))
	if err != nil || len(raw) == 0 {
		return [32]byte{}
	}
	return sha256.Sum256(raw)
}

func (w *Watcher) agentLogInfo(pid, pidDir, kind string) (sig, primaryLog string) {
	switch kind {
	case "claude":
		clcfg := w.loc.claudeConfigDir(pidDir)
		cf := clcfg + "/sessions/" + pid + ".json"
		if _, sid, _, status := w.loc.parseClaudeSession(pid, cf); status == 1 {
			lp := w.loc.resolveClaudeLog(pid, clcfg, sid)
			return sid + "\x00" + lp, lp
		}
		return "", ""
	case "codex":
		if w.loc.codexSub(pid) == "app-server" {
			cxhome := w.loc.codexHome(pidDir)
			var rollouts []string
			for _, link := range w.loc.listFDLinks(pidDir) {
				if link != "" && !strings.ContainsRune(link, '\n') && matchesCodexSessionRollout(link, cxhome) {
					rollouts = append(rollouts, link)
				}
			}
			sort.Strings(rollouts)
			primary := ""
			if len(rollouts) == 1 {
				primary = rollouts[0]
			}
			return strings.Join(rollouts, "\x00"), primary
		}
		fds := w.loc.codexFds(pidDir, w.loc.nowFn().Unix())
		if fds.cxlog == "" && fds.cxpend == "" {
			return "", ""
		}
		return fds.cxlog + "\x00" + fds.cxpend, fds.cxlog
	case "opencode":
		db := w.loc.ocDB(pidDir)
		return db, db
	case "agy":
		sid, logPath := w.loc.agyFds(pidDir)
		if sid == "" && logPath == "" {
			return "", ""
		}
		return sid + "\x00" + logPath, logPath
	case "devin":
		sid, db, dir := w.loc.dvFds(pidDir)
		if sid == "" && db == "" && dir == "" {
			return "", ""
		}
		return sid + "\x00" + db + "\x00" + dir, db
	case "pi":
		cwd := piTrimTrailingSlash(w.loc.linkOf(filepath.Join(pidDir, "cwd"), 1024))
		sessDir, flat := w.loc.piResolveDir(pidDir, cwd)
		if sessDir == "" {
			return "", ""
		}
		bestPath, bestSID, _ := w.loc.piNewestFile(sessDir, flat, cwd)
		return sessDir + "\x00" + bestSID + "\x00" + bestPath, bestPath
	default:
		return "", ""
	}
}

func (w *Watcher) inspectOwnedPID(pid string) (procEntry, bool) {
	pidDir := filepath.Join(w.loc.procRoot, pid)
	if !w.rd.ownedByUID(proto.ReadProc, pidDir, w.loc.uid) {
		return procEntry{}, false
	}
	st, ok := w.loc.readProcStat(pid)
	if !ok {
		return procEntry{}, false
	}
	comm, ok := w.loc.readCommRaw(pid)
	if !ok {
		return procEntry{}, false
	}
	exe, _ := w.rd.readLink(proto.ReadProc, filepath.Join(pidDir, "exe"))

	var cmdHash [32]byte
	var cmdHashed bool
	agentKind := ""
	switch {
	case comm == "codex" || comm == "opencode" || comm == "agy" || comm == "devin" || comm == "claude":
		agentKind = comm
	case comm == "pi":
		if isPiExePath(exe) {
			agentKind = "pi"
		}
	case comm == "node" || comm == "nodejs" || comm == "bun" || comm == "deno":
		if raw, err := w.rd.readFile(proto.ReadProc, filepath.Join(pidDir, "cmdline")); err == nil {
			cmdHash = sha256.Sum256(raw)
			cmdHashed = true
			if bytes.Contains(raw, []byte("claude")) {
				agentKind = "claude"
			}
		}
	case comm == "MainThread":
		if isClaudeJSRuntimeExe(exe) {
			if raw, err := w.rd.readFile(proto.ReadProc, filepath.Join(pidDir, "cmdline")); err == nil {
				cmdHash = sha256.Sum256(raw)
				cmdHashed = true
				if bytes.Contains(raw, []byte("claude")) {
					agentKind = "claude"
				}
			}
		}
	case isVersionComm(comm):
		if strings.Contains(exe, "/claude/") {
			agentKind = "claude"
		}
	default:
		clcfg := w.loc.claudeConfigDir(pidDir)
		cf := clcfg + "/sessions/" + pid + ".json"
		if _, _, _, status := w.loc.parseClaudeSession(pid, cf); status == 1 {
			agentKind = "claude"
		}
	}

	logSig := ""
	logPath := ""
	if agentKind != "" {
		if !cmdHashed {
			cmdHash = w.readCmdlineHash(pidDir)
		}
		logSig, logPath = w.agentLogInfo(pid, pidDir, agentKind)
	}

	var herdrSocket, herdrPane string
	if w.herdrMon != nil {
		if kvs, err := w.rd.readProcEnv(pidDir, proto.ReadEnvHerdrSocketPath, proto.ReadEnvHerdrPaneID); err == nil {
			for _, kv := range kvs {
				switch kv.key {
				case "HERDR_SOCKET_PATH":
					if isCleanAbsPath(kv.val) {
						herdrSocket = kv.val
					}
				case "HERDR_PANE_ID":
					herdrPane = kv.val
				}
			}
		}
	}

	ppid, _ := strconv.Atoi(st.ppid)
	return procEntry{
		ppid:        ppid,
		start:       st.start,
		comm:        comm,
		exe:         exe,
		cmdlineHash: cmdHash,
		agentKind:   agentKind,
		logSig:      logSig,
		logPath:     logPath,
		herdrSocket: herdrSocket,
		herdrPane:   herdrPane,
	}, true
}
