package web

// Notifications: herdr status changes and terminal bells become Web Push
// messages, unless the user is looking at that session right now.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/notify"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

// visibility tracks, per terminal session, how many open sockets report that
// their page is visible.
type visibility struct {
	mu   sync.Mutex
	seen map[string]map[*liveSocket]bool
}

func (v *visibility) set(sessionID string, ls *liveSocket, visible bool) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.seen == nil {
		v.seen = map[string]map[*liveSocket]bool{}
	}
	wasWatched := false
	for _, on := range v.seen[sessionID] {
		if on {
			wasWatched = true
			break
		}
	}
	if v.seen[sessionID] == nil {
		v.seen[sessionID] = map[*liveSocket]bool{}
	}
	v.seen[sessionID][ls] = visible
	return visible && !wasWatched
}

func (v *visibility) drop(sessionID string, ls *liveSocket) {
	v.mu.Lock()
	defer v.mu.Unlock()
	delete(v.seen[sessionID], ls)
	if len(v.seen[sessionID]) == 0 {
		delete(v.seen, sessionID)
	}
}

func (v *visibility) watched(sessionID string) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, on := range v.seen[sessionID] {
		if on {
			return true
		}
	}
	return false
}

// paneLooks: the agents shown on agents pages now (their owner's), by
// session and pane, as the pages' readings of their conversation say: each
// reading marks it looked at for lookTTL. A page names each time it shows
// an agent (look id): its end said (unlook) ends that one only (another
// page, another device, may look at it still), and a reading of it that
// comes after its end (sent before) is not taken.
type paneLooks struct {
	mu    sync.Mutex
	at    map[string]map[string]time.Time // session + "\x00" + pane → look id → its last reading
	ended map[string]time.Time            // look id → when its end was said
}

// lookTTL: how long after a reading an agent counts as looked at (the page
// reads every second or two, every five after a failure). A page that stops
// showing it says so: the time is for one that could not.
const lookTTL = 8 * time.Second

// lookEndKept: how long an ended look id is known as such, well past any
// reading of it still on its way (pages give up on one after 25 s).
const lookEndKept = 5 * time.Minute

func (l *paneLooks) note(session, pane, id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, over := l.ended[id]; over {
		return
	}
	if l.at == nil {
		l.at = map[string]map[string]time.Time{}
	}
	now := time.Now()
	if len(l.at) > 256 {
		for k, m := range l.at {
			for id, t := range m {
				if now.Sub(t) > lookTTL {
					delete(m, id)
				}
			}
			if len(m) == 0 {
				delete(l.at, k)
			}
		}
	}
	k := session + "\x00" + pane
	m := l.at[k]
	if m == nil {
		m = map[string]time.Time{}
		l.at[k] = m
	}
	for id, t := range m { // (each pane's own: those of pages gone without saying)
		if now.Sub(t) > lookTTL {
			delete(m, id)
		}
	}
	m[id] = now
}

// end ends the look id of pane (not another of it).
func (l *paneLooks) end(session, pane, id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ended == nil {
		l.ended = map[string]time.Time{}
	}
	now := time.Now()
	if len(l.ended) > 256 {
		for k, t := range l.ended {
			if now.Sub(t) > lookEndKept {
				delete(l.ended, k)
			}
		}
	}
	l.ended[id] = now
	k := session + "\x00" + pane
	delete(l.at[k], id)
	if len(l.at[k]) == 0 {
		delete(l.at, k)
	}
}

func (l *paneLooks) forget(session, pane string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.at, session+"\x00"+pane)
}

func (l *paneLooks) recent(session, pane string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, t := range l.at[session+"\x00"+pane] {
		if time.Since(t) < lookTTL {
			return true
		}
	}
	return false
}

// paneWatched says whether someone looks at a herdr pane's agent now, so
// that it is not alerted about: shown on an agents page, or the session
// looked at in a terminal tab with herdr showing that pane (herdr's own
// focus, see herdrSockets.shows). (herdr keeps a focus for each client; the
// snapshot's is the last active one's. Whoever's it is, this only narrows
// what was the whole session before: at worst one alert too many while
// another pane is looked at, never one fewer than before.)
func (s *Server) paneWatched(session, pane string) bool {
	if s.looks.recent(session, pane) {
		return true
	}
	// For tmux sessions, merge viewing state across ALL Corral sessions attached
	// to the same physical tmux session so viewing in tab A suppresses tab B too.
	if peers := s.tmuxWatch.peerSessionIDs(session); len(peers) > 0 {
		for _, sid := range peers {
			if s.looks.recent(sid, pane) {
				return true
			}
			if s.vis.watched(sid) && s.tmuxWatch.shows(sid, pane) {
				return true
			}
		}
		return false
	}
	if !s.vis.watched(session) {
		return false
	}
	return s.herdrSocks.shows(session, pane) && s.tmuxWatch.shows(session, pane)
}

// agentsWaiting: how many of a person's agents wait for them now, as the
// gateway sees them (the app icon's number, see Notifier.SetBadges): the
// panes in "needs you" in the last snapshot of each herdr server their
// sessions watch, each server once however many sessions watch it. (A
// change is told with its snapshot already the last: the count is of all
// of that reading.) Only leaf locks: it is counted while alerts are sent
// under others.
func (s *Server) agentsWaiting(user int64) int {
	skipSub := s.notifyPrefsPeek(user).NotifySubagents == "off"
	n := 0
	for _, item := range s.herdrSocks.snapshotsOfWithLineage(user) {
		for _, p := range item.snap.Panes {
			if p.AgentStatus == herdr.StatusBlocked {
				if skipSub && item.lt != nil {
					if _, isSub := item.lt.parentOf(p.ID); isSub {
						continue
					}
				}
				n++
			}
		}
	}
	n += s.corraldAgentsWaiting(user)
	n += s.tmuxWatch.waitingCount(user)
	return n
}

// waitAlerts follows agents waiting for the user, by alert tag (a pane of a
// session): which wait is under way, the "needs you" alert sent for it, and
// the single-use tokens its buttons answer with.
type waitAlerts struct {
	mu                   sync.Mutex
	seq                  uint64
	waiting              map[string]uint64        // tag → the wait under way
	cancels              map[string]chan struct{} // tag → closed when that wait ends or is superseded
	doneCancels          map[string]chan struct{} // tag → closed when a pending done settle wait is cancelled by a new turn
	doneWaitUsers        map[string]int64         // tag → userID owning the pending done settle wait (cancelled on last-login logout)
	tagSessions          map[string]string        // tag → Corral session ID (so tmux tags also clean up on endSession)
	consecutiveApprovals map[string]int           // agent key → consecutive delivered approval count within an uninterrupted streak
	consecutiveDones     map[string]int           // tag → consecutive delivered completion count before user sees or interacts
	sentDone             map[string]*waitAlert    // tag → last delivered completion alert (retracted on cross-device mark-seen)
	lastInput            map[string]time.Time     // tag → timestamp of last real input sent to that pane
	sent                 map[string]*waitAlert    // tag → the alert shown for it
	tokens               map[string]*waitAlert    // a button's token → its alert
	nowFn                func() time.Time         // overrideable in tests; defaults to time.Now
	maxSent              int                      // fallback hard cap on sent (defaults to maxSentAlerts)
	isSessionEnded       func(user int64, sessionID string) bool
}

const maxSentAlerts = 4096

func (a *waitAlerts) now() time.Time {
	if a.nowFn != nil {
		return a.nowFn()
	}
	return time.Now()
}

func (a *waitAlerts) pruneExpiredLocked(now time.Time) {
	// Token expiry only invalidates button tokens so use() rejects them; it must
	// NOT remove sent records or cancel active waits so end() can still replace
	// the notification on devices even after an agent waited longer than tokenTTL.
	for k, al := range a.tokens {
		if now.Sub(al.at) > tokenTTL {
			delete(a.tokens, k)
			if al.token == k {
				al.token = ""
			}
		}
	}
	capLimit := a.maxSent
	if capLimit <= 0 {
		capLimit = maxSentAlerts
	}
	if len(a.sent) > capLimit {
		type candidate struct {
			tag string
			at  time.Time
		}
		var cands []candidate
		for tag, al := range a.sent {
			stillWaiting := a.waiting[tag] == al.wait
			ended := !stillWaiting || (al.session != "" && a.isSessionEnded != nil && a.isSessionEnded(al.user, al.session))
			if ended {
				cands = append(cands, candidate{tag: tag, at: al.at})
			}
		}
		if len(cands) > 0 {
			sort.Slice(cands, func(i, j int) bool {
				if !cands[i].at.Equal(cands[j].at) {
					return cands[i].at.Before(cands[j].at)
				}
				return cands[i].tag < cands[j].tag
			})
			excess := len(a.sent) - capLimit
			if excess > len(cands) {
				excess = len(cands)
			}
			for i := 0; i < excess; i++ {
				tag := cands[i].tag
				if al := a.sent[tag]; al != nil {
					if al.token != "" {
						delete(a.tokens, al.token)
						al.token = ""
					}
					if a.waiting[tag] == al.wait {
						delete(a.waiting, tag)
						if ch := a.cancels[tag]; ch != nil {
							close(ch)
							delete(a.cancels, tag)
						}
					}
					delete(a.sent, tag)
				}
			}
		}
	}
}

// current says whether a wait is still the one under way for its tag.
func (a *waitAlerts) current(tag string, wait uint64) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.waiting[tag] == wait
}

// doneCh returns a channel closed once wait for tag ends (or an already-closed
// channel if wait is no longer current).
func (a *waitAlerts) doneCh(tag string, wait uint64) <-chan struct{} {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.waiting[tag] != wait {
		ch := make(chan struct{})
		close(ch)
		return ch
	}
	if a.cancels == nil {
		a.cancels = map[string]chan struct{}{}
	}
	ch := a.cancels[tag]
	if ch == nil {
		ch = make(chan struct{})
		a.cancels[tag] = ch
	}
	return ch
}

// noteInput records the timestamp of real user/agent input on tag.
func (a *waitAlerts) noteInput(tag string, at time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.lastInput == nil {
		a.lastInput = map[string]time.Time{}
	}
	if len(a.lastInput) > 5000 {
		for k := range a.lastInput {
			if _, active := a.waiting[k]; !active && a.sent[k] == nil {
				delete(a.lastInput, k)
			}
		}
	}
	if at.After(a.lastInput[tag]) {
		a.lastInput[tag] = at
	}
}

// lastInputAt returns the timestamp of the last recorded input for tag.
func (a *waitAlerts) lastInputAt(tag string) time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastInput[tag]
}

// forgetPane removes per-pane input tracking when a pane disappears.
func (a *waitAlerts) forgetPane(tag string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.lastInput, tag)
	delete(a.tagSessions, tag)
	a.resetApprovalCountPrefixLocked(tag)
	delete(a.consecutiveDones, tag)
	delete(a.sentDone, tag)
	if ch := a.doneCancels[tag]; ch != nil {
		close(ch)
		delete(a.doneCancels, tag)
	}
}

// armDoneWait cancels any previous done-settle wait on tag and returns a fresh
// channel that is closed immediately if a new working/blocked turn starts or
// the user's last active login ends.
// sessionID is recorded so endSession cleans up tmux tags as well as herdr tags.
func (a *waitAlerts) armDoneWait(tag, sessionID string, userID int64) <-chan struct{} {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.doneCancels == nil {
		a.doneCancels = map[string]chan struct{}{}
	}
	if prev := a.doneCancels[tag]; prev != nil {
		close(prev)
	}
	ch := make(chan struct{})
	a.doneCancels[tag] = ch
	if userID > 0 {
		if a.doneWaitUsers == nil {
			a.doneWaitUsers = map[string]int64{}
		}
		a.doneWaitUsers[tag] = userID
	}
	if sessionID != "" {
		if a.tagSessions == nil {
			a.tagSessions = map[string]string{}
		}
		a.tagSessions[tag] = sessionID
	}
	return ch
}

// clearDoneWait removes ch from doneCancels when its goroutine exits, without
// disturbing a newer done-wait channel armed for the same tag.
func (a *waitAlerts) clearDoneWait(tag string, ch <-chan struct{}) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if cur, ok := a.doneCancels[tag]; ok && cur == ch {
		delete(a.doneCancels, tag)
		delete(a.doneWaitUsers, tag)
		if a.sent[tag] == nil && a.consecutiveApprovals[tag] == 0 && a.consecutiveDones[tag] == 0 && a.sentDone[tag] == nil {
			delete(a.tagSessions, tag)
		}
	}
}

// cancelDoneWait cancels any in-flight done-settle wait on tag (e.g. when the
// agent starts a new working turn within the 5-second quiet window).
func (a *waitAlerts) cancelDoneWait(tag string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if ch := a.doneCancels[tag]; ch != nil {
		close(ch)
		delete(a.doneCancels, tag)
		delete(a.doneWaitUsers, tag)
		if a.sent[tag] == nil && a.consecutiveApprovals[tag] == 0 && a.consecutiveDones[tag] == 0 && a.sentDone[tag] == nil {
			delete(a.tagSessions, tag)
		}
	}
}

// cancelUserDoneWaits cancels all pending done-settle waits belonging to userID
// (called when the user's last active login ends).
func (a *waitAlerts) cancelUserDoneWaits(userID int64) {
	if userID <= 0 {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for tag, uid := range a.doneWaitUsers {
		if uid != userID {
			continue
		}
		if ch := a.doneCancels[tag]; ch != nil {
			close(ch)
			delete(a.doneCancels, tag)
		}
		delete(a.doneWaitUsers, tag)
		if a.sent[tag] == nil && a.consecutiveApprovals[tag] == 0 && a.consecutiveDones[tag] == 0 && a.sentDone[tag] == nil {
			delete(a.tagSessions, tag)
		}
	}
}

// peekNextApprovalCount returns the count that would be shown if the next
// approval notification for key is delivered (without mutating state until
// commitApprovalCount is called upon actual delivery).
func (a *waitAlerts) peekNextApprovalCount(key string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.consecutiveApprovals[key] + 1
}

// commitApprovalCount records that an approval notification for key was
// actually delivered, advancing the consecutive approval counter.
func (a *waitAlerts) commitApprovalCount(key, sessionID string, n int) {
	if key == "" || n <= 0 {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.consecutiveApprovals == nil {
		a.consecutiveApprovals = map[string]int{}
	}
	if len(a.consecutiveApprovals) > 5000 {
		a.consecutiveApprovals = map[string]int{}
	}
	if n > a.consecutiveApprovals[key] {
		a.consecutiveApprovals[key] = n
	} else {
		a.consecutiveApprovals[key]++
	}
	if sessionID != "" {
		if a.tagSessions == nil {
			a.tagSessions = map[string]string{}
		}
		a.tagSessions[key] = sessionID
	}
}

// resetApprovalCount clears the consecutive approval counter for tag and any
// subagent-scoped counters under tag + "\x00".
func (a *waitAlerts) resetApprovalCount(tag string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.resetApprovalCountPrefixLocked(tag)
}

func (a *waitAlerts) resetApprovalCountPrefixLocked(tag string) {
	delete(a.consecutiveApprovals, tag)
	subPrefix := tag + "\x00"
	for k := range a.consecutiveApprovals {
		if strings.HasPrefix(k, subPrefix) {
			delete(a.consecutiveApprovals, k)
			delete(a.tagSessions, k)
		}
	}
}

// peekNextDoneCount returns the consecutive completion count that would be
// shown if the next completion notification for tag is delivered.
func (a *waitAlerts) peekNextDoneCount(tag string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.consecutiveDones[tag] + 1
}

// commitDoneSent records a delivered completion notification for tag, advancing
// the consecutive completion counter and remembering the alert metadata so a
// mark-seen from another device can replace it with a quiet "handled" notice.
func (a *waitAlerts) commitDoneSent(tag, sessionID string, n int, al *waitAlert) {
	if tag == "" || n <= 0 {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.consecutiveDones == nil {
		a.consecutiveDones = map[string]int{}
	}
	if len(a.consecutiveDones) > 5000 {
		a.consecutiveDones = map[string]int{}
	}
	if n > a.consecutiveDones[tag] {
		a.consecutiveDones[tag] = n
	} else {
		a.consecutiveDones[tag]++
	}
	if al != nil {
		if a.sentDone == nil {
			a.sentDone = map[string]*waitAlert{}
		}
		if len(a.sentDone) > 5000 {
			a.sentDone = map[string]*waitAlert{}
		}
		a.sentDone[tag] = al
	}
	if sessionID != "" {
		if a.tagSessions == nil {
			a.tagSessions = map[string]string{}
		}
		a.tagSessions[tag] = sessionID
	}
}

// resetDoneCount clears the consecutive completion counter (and any remembered
// done alert) for tag when the user views the pane or starts a new interaction.
func (a *waitAlerts) resetDoneCount(tag string) {
	if tag == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.consecutiveDones, tag)
	delete(a.sentDone, tag)
}

// takeSentDoneForInstance resets the consecutive completion counter for tag and
// pops the last delivered completion alert ONLY when it matches agentInstanceID:
//   - Viewing a historical exited record (isExited=true) NEVER cancels a newer
//     live instance's completion notification on the same pane (only matches when
//     both sides carry the same non-empty agentInstanceID).
//   - Viewing a live instance (isExited=false) skips popping if both sides carry
//     distinct non-empty agentInstanceID values.
func (a *waitAlerts) takeSentDoneForInstance(tag, agentInstanceID string, isExited bool) *waitAlert {
	if tag == "" {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	al := a.sentDone[tag]
	if isExited {
		if al == nil || agentInstanceID == "" || al.agentInstanceID != agentInstanceID {
			return nil
		}
	} else if al != nil && agentInstanceID != "" && al.agentInstanceID != "" && al.agentInstanceID != agentInstanceID {
		return nil
	}
	delete(a.consecutiveDones, tag)
	delete(a.sentDone, tag)
	return al
}

// endIfMatch ends and returns the active sent waitAlert on tag ONLY when it
// belongs to sessionID, BOTH sides carry a matching non-empty agentSession,
// and BOTH sides carry a matching non-empty verbatim instanceID. Missing
// agentSession or instanceID on either side is NEVER a wildcard.
func (a *waitAlerts) endIfMatch(tag, sessionID, agentSession, instanceID string) *waitAlert {
	if instanceID == "" {
		return nil
	}
	agentSession = strings.TrimSpace(agentSession)
	if agentSession == "" {
		return nil
	}
	a.mu.Lock()
	al := a.sent[tag]
	if al == nil {
		a.mu.Unlock()
		return nil
	}
	if sessionID != "" && al.session != "" && al.session != sessionID {
		a.mu.Unlock()
		return nil
	}
	if al.agentSession == "" || al.agentSession != agentSession {
		a.mu.Unlock()
		return nil
	}
	if al.instanceID == "" || al.instanceID != instanceID {
		a.mu.Unlock()
		return nil
	}
	delete(a.sent, tag)
	if al.token != "" {
		delete(a.tokens, al.token)
	}
	delete(a.waiting, tag)
	if ch := a.cancels[tag]; ch != nil {
		close(ch)
		delete(a.cancels, tag)
	}
	a.mu.Unlock()
	return al
}

// waitAlert is a "needs you" alert sent for one wait.
type waitAlert struct {
	tag             string
	wait            uint64
	user            int64
	session         string
	pane            string
	hostID          int64
	mux             string
	muxSession      string
	tmuxSock        string
	tmuxPID         string
	tmuxSID         string
	agent           string
	digest          string            // of the screen the alert was made from
	keys            map[string]bool   // the choices its buttons press
	choices         map[string]string // key -> option label shown on the notification button
	token           string
	at              time.Time
	taskEn          string
	taskZh          string
	ctxEn           string
	ctxZh           string
	host            string
	agentEn         string
	agentZh         string
	parentEn        string
	parentZh        string
	subagent        bool
	instanceID      string // resolved Claude pending tool_use instance ID
	agentSession    string // agent session ID at alert issuance (when available)
	agentInstanceID string // exited-agent process instance ID (inst_*) when available
	promptKind      string
	promptTool      string
	logPath         string
	terminalID      string // herdr terminal_id at alert issuance (when available)
	stateSeq        int64  // herdr state_change_seq at alert issuance (when available)
	round           int64  // pane round at alert issuance (when available)
	waitRound       int64  // wait-specific round at alert issuance (immune to late AgentSession metadata backfill)
	permReqID       string // non-empty for structured subagent permission quick-reply alerts
	permHostID      int64
	permHostName    string
	permLaunchToken string
	permToolName    string
	permAgentType   string
}

// tokenTTL is how long an alert's buttons answer.
const tokenTTL = 30 * time.Minute

// begin notes that an agent started to wait, and names this wait.
func (a *waitAlerts) begin(tag string) uint64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.waiting == nil {
		a.waiting, a.cancels, a.sent, a.tokens = map[string]uint64{}, map[string]chan struct{}{}, map[string]*waitAlert{}, map[string]*waitAlert{}
	}
	if a.cancels == nil {
		a.cancels = map[string]chan struct{}{}
	}
	if len(a.waiting) > 5000 { // (waits of sessions gone without ending)
		for _, ch := range a.cancels {
			close(ch)
		}
		a.waiting = map[string]uint64{}
		a.cancels = map[string]chan struct{}{}
	}
	a.pruneExpiredLocked(a.now())
	if prev := a.cancels[tag]; prev != nil {
		close(prev)
	}
	a.seq++
	a.waiting[tag] = a.seq
	a.cancels[tag] = make(chan struct{})
	return a.seq
}

// send sends an alert for a wait if that wait still lasts and the alert is
// not held back, and keeps it; both under the lock, so the wait's end sees
// either no alert or this one. (Devices show the alerts of a tag in the
// order they were sent, see Note.Seq.)
func (a *waitAlerts) send(al *waitAlert, sendNote func() bool) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.waiting[al.tag] != al.wait || !sendNote() {
		return false
	}
	return a.keep(al)
}

// keep records an alert sent (the lock held).
func (a *waitAlerts) keep(al *waitAlert) bool {
	now := a.now()
	al.at = now
	if old := a.sent[al.tag]; old != nil && old.token != "" {
		delete(a.tokens, old.token)
	}
	a.sent[al.tag] = al
	if al.token != "" {
		a.tokens[al.token] = al
	}
	a.pruneExpiredLocked(now)
	return true
}

// sendReplacement sends what replaces an alert, unless the agent waits
// again (that wait's alert replaces it).
func (a *waitAlerts) sendReplacement(tag string, sendNote func() bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, again := a.waiting[tag]; !again {
		sendNote()
	}
}

// end notes that the agent of a tag no longer waits, and returns the alert
// shown for its wait, if any (to be replaced). Its buttons stop answering.
func (a *waitAlerts) end(tag string) *waitAlert {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.waiting, tag)
	if ch := a.cancels[tag]; ch != nil {
		close(ch)
		delete(a.cancels, tag)
	}
	al := a.sent[tag]
	delete(a.sent, tag)
	if al != nil && al.token != "" {
		delete(a.tokens, al.token)
	}
	return al
}

// endSession ends every wait and removes all per-pane records for a session
// that finished (including panes that have not yet sent a notification).
func (a *waitAlerts) endSession(sessionID string) []*waitAlert {
	prefix := waitTagPrefix(sessionID)
	a.mu.Lock()
	var tags []string
	for tag, al := range a.sent {
		if al.session == sessionID {
			tags = append(tags, tag)
		}
	}
	matchesSess := func(tag string) bool {
		return strings.HasPrefix(tag, prefix) || a.tagSessions[tag] == sessionID
	}
	for tag := range a.waiting {
		if matchesSess(tag) {
			delete(a.waiting, tag)
			if ch := a.cancels[tag]; ch != nil {
				close(ch)
				delete(a.cancels, tag)
			}
		}
	}
	for tag := range a.cancels {
		if matchesSess(tag) {
			close(a.cancels[tag])
			delete(a.cancels, tag)
		}
	}
	for tag := range a.lastInput {
		if matchesSess(tag) {
			delete(a.lastInput, tag)
		}
	}
	for tag := range a.doneCancels {
		if matchesSess(tag) {
			close(a.doneCancels[tag])
			delete(a.doneCancels, tag)
			delete(a.doneWaitUsers, tag)
		}
	}
	for tag := range a.consecutiveApprovals {
		if matchesSess(tag) {
			delete(a.consecutiveApprovals, tag)
		}
	}
	for tag := range a.consecutiveDones {
		if matchesSess(tag) {
			delete(a.consecutiveDones, tag)
		}
	}
	for tag := range a.sentDone {
		if matchesSess(tag) {
			delete(a.sentDone, tag)
		}
	}
	for tag, sid := range a.tagSessions {
		if sid == sessionID || strings.HasPrefix(tag, prefix) {
			delete(a.tagSessions, tag)
		}
	}
	a.mu.Unlock()
	var out []*waitAlert
	for _, tag := range tags {
		if al := a.end(tag); al != nil {
			out = append(out, al)
		}
	}
	return out
}

// endPermHost clears all structured permission alerts belonging to (ownerID,
// hostID), including alerts that had no active web session (session == ""),
// when the host disconnects or is deleted.
func (a *waitAlerts) endPermHost(ownerID, hostID int64) []*waitAlert {
	if ownerID <= 0 || hostID <= 0 {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pruneExpiredLocked(a.now())
	var out []*waitAlert
	for tag, al := range a.sent {
		if al.permReqID == "" || al.user != ownerID || al.permHostID != hostID {
			continue
		}
		delete(a.sent, tag)
		if al.token != "" {
			delete(a.tokens, al.token)
		}
		delete(a.waiting, tag)
		if ch := a.cancels[tag]; ch != nil {
			close(ch)
			delete(a.cancels, tag)
		}
		out = append(out, al)
	}
	return out
}

// use takes a button's token, once: the alert it belongs to, if the token is
// the user's, its wait still lasts and the key is one of its choices.
func (a *waitAlerts) use(token string, user int64, key string) *waitAlert {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	a.pruneExpiredLocked(now)
	al := a.tokens[token]
	if al == nil || al.user != user || now.Sub(al.at) > tokenTTL || a.waiting[al.tag] != al.wait || !al.keys[key] {
		return nil
	}
	delete(a.tokens, token)
	return al
}

func waitTagPrefix(sessionID string) string { return "herdr-" + sessionID[:8] + "-" }

// Timing parameters for alert screen reads, confirmation waits, subagent
// delays, lineage confirmation, and terminal bell dedup (package vars so tests
// can shorten or inject them).
var (
	notifyTimingMu       sync.RWMutex
	waitScreenDelay      = 700 * time.Millisecond
	waitConfirmDelays    = []time.Duration{2300 * time.Millisecond, 3000 * time.Millisecond} // cumulative ~3s, ~6s
	waitScreenTimeout    = 5 * time.Second
	subagentNotifyDelay  = 30 * time.Second
	doneSettleDelay      = 5 * time.Second
	lineageConfirmWait   = 3 * time.Second
	herdrBellDedupWindow = 3 * time.Second

	// Test hooks (nil in production).
	waitScreenHook       func(sess *term.Session, pane string) (text, digest string, ok bool)
	alertInstanceLogHook func(sess *term.Session, logPath string) ([]byte, bool)
	sendAlertHook        func(userID int64, note notify.Note) bool
	turnOutcomeHook      func(sess *term.Session, tr herdr.Transition, round int64) (turnOutcome, bool)
	subagentDelayFn      func(seconds int) time.Duration
	notifyNowFn          func() time.Time
)

type notifyTimingCfg struct {
	screenDelay   time.Duration
	confirmDelays []time.Duration
	subDelay      time.Duration
	subDelayFn    func(seconds int) time.Duration
	doneSettle    time.Duration
	lineageWait   time.Duration
	bellDedup     time.Duration
}

func (s *Server) doneSettleWait() time.Duration {
	if s != nil && s.doneSettleDelay > 0 {
		return s.doneSettleDelay
	}
	return readNotifyTiming().doneSettle
}

func readNotifyTiming() notifyTimingCfg {
	notifyTimingMu.RLock()
	defer notifyTimingMu.RUnlock()
	return notifyTimingCfg{
		screenDelay:   waitScreenDelay,
		confirmDelays: append([]time.Duration(nil), waitConfirmDelays...),
		subDelay:      subagentNotifyDelay,
		subDelayFn:    subagentDelayFn,
		doneSettle:    doneSettleDelay,
		lineageWait:   lineageConfirmWait,
		bellDedup:     herdrBellDedupWindow,
	}
}

func (cfg notifyTimingCfg) subagentDelay(seconds int) time.Duration {
	if seconds <= 0 {
		return 0
	}
	if cfg.subDelayFn != nil {
		return cfg.subDelayFn(seconds)
	}
	return time.Duration(seconds) * cfg.subDelay / 30
}

func notifyNow() time.Time {
	notifyTimingMu.RLock()
	fn := notifyNowFn
	notifyTimingMu.RUnlock()
	if fn != nil {
		return fn()
	}
	return time.Now()
}

func (s *Server) noteHerdrAgentAlert(sessionID string) {
	if s == nil || sessionID == "" {
		return
	}
	now := notifyNow()
	s.herdrAlertMu.Lock()
	defer s.herdrAlertMu.Unlock()
	if s.herdrAlertAt == nil {
		s.herdrAlertAt = map[string]time.Time{}
	}
	if len(s.herdrAlertAt) > 2048 {
		for k, at := range s.herdrAlertAt {
			if now.Sub(at) > time.Minute {
				delete(s.herdrAlertAt, k)
			}
		}
	}
	s.herdrAlertAt[sessionID] = now
}

func (s *Server) recentHerdrAgentAlert(sessionID string) bool {
	if s == nil || sessionID == "" {
		return false
	}
	win := readNotifyTiming().bellDedup
	if win <= 0 {
		return false
	}
	now := notifyNow()
	s.herdrAlertMu.Lock()
	at, ok := s.herdrAlertAt[sessionID]
	s.herdrAlertMu.Unlock()
	return ok && now.Sub(at) < win
}

func (s *Server) forgetHerdrAgentAlert(sessionID string) {
	if s == nil || sessionID == "" {
		return
	}
	prefix := sessionID + "\x00"
	s.herdrAlertMu.Lock()
	delete(s.herdrAlertAt, sessionID)
	for k := range s.doneNotifyRounds {
		if strings.HasPrefix(k, prefix) {
			delete(s.doneNotifyRounds, k)
		}
	}
	s.herdrAlertMu.Unlock()
}

type doneNotifyRound struct {
	watcherID    uint64 // seenRounds instance ID for herdr (0 when unavailable / tmux)
	round        int64
	roundStartMs int64 // unix milliseconds; 0 when unknown
}

// claimDoneNotifyRound records that a done/failed push notification has been
// claimed for (sessionID, paneID, watcherID, round, roundStart), returning
// false only when the exact same round identity was already notified so
// bg.setBack replays never double-push the same round. Exact equality is used
// instead of >= so a watcher rebuild that resets round numbering back to 1
// never swallows subsequent notifications. When roundStart is zero, comparison
// falls back to (watcherID, round) equality. When round <= 0 (no round
// tracker), it always allows sending.
func (s *Server) claimDoneNotifyRound(sessionID, paneID string, watcherID uint64, round int64, roundStart time.Time) bool {
	if s == nil || sessionID == "" || paneID == "" || round <= 0 {
		return true
	}
	var startMs int64
	if !roundStart.IsZero() {
		startMs = roundStart.UnixMilli()
	}
	cur := doneNotifyRound{watcherID: watcherID, round: round, roundStartMs: startMs}
	k := sessionID + "\x00" + paneID
	s.herdrAlertMu.Lock()
	defer s.herdrAlertMu.Unlock()
	if s.doneNotifyRounds == nil {
		s.doneNotifyRounds = map[string]doneNotifyRound{}
	}
	if prev, ok := s.doneNotifyRounds[k]; ok && prev == cur {
		return false
	}
	s.doneNotifyRounds[k] = cur
	return true
}

// releaseDoneNotifyRound rolls back a prior claimDoneNotifyRound if and only if
// the stored entry still equals this exact round identity, so a dropped push
// (e.g. rate-limited) does not block a subsequent replay for the same round
// without ever clobbering a newer round's claim.
func (s *Server) releaseDoneNotifyRound(sessionID, paneID string, watcherID uint64, round int64, roundStart time.Time) {
	if s == nil || sessionID == "" || paneID == "" || round <= 0 {
		return
	}
	var startMs int64
	if !roundStart.IsZero() {
		startMs = roundStart.UnixMilli()
	}
	cur := doneNotifyRound{watcherID: watcherID, round: round, roundStartMs: startMs}
	k := sessionID + "\x00" + paneID
	s.herdrAlertMu.Lock()
	defer s.herdrAlertMu.Unlock()
	if prev, ok := s.doneNotifyRounds[k]; ok && prev == cur {
		delete(s.doneNotifyRounds, k)
	}
}

func getSendAlertHook() func(userID int64, note notify.Note) bool {
	notifyTimingMu.RLock()
	defer notifyTimingMu.RUnlock()
	return sendAlertHook
}

func getWaitScreenHook() func(sess *term.Session, pane string) (text, digest string, ok bool) {
	notifyTimingMu.RLock()
	defer notifyTimingMu.RUnlock()
	return waitScreenHook
}

func getTurnOutcomeHook() func(sess *term.Session, tr herdr.Transition, round int64) (turnOutcome, bool) {
	notifyTimingMu.RLock()
	defer notifyTimingMu.RUnlock()
	return turnOutcomeHook
}

// sessRunning reports whether sess is still active (not exited/closed/lost and
// its Finished channel is not closed). A zero-value State (unit test struct)
// counts as running unless Finished() is already closed.
func sessRunning(sess *term.Session) bool {
	if sess == nil {
		return false
	}
	if st := sess.State(); st != "" && st != term.StateRunning {
		return false
	}
	if ch := sess.Finished(); ch != nil {
		select {
		case <-ch:
			return false
		default:
		}
	}
	return true
}

// sessionCtx returns a context that cancels as soon as sess finishes (or when
// the returned cancel func is called).
func sessionCtx(sess *term.Session) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	if sess == nil {
		cancel()
		return ctx, cancel
	}
	if !sessRunning(sess) {
		cancel()
		return ctx, cancel
	}
	if ch := sess.Finished(); ch != nil {
		go func() {
			select {
			case <-ch:
				cancel()
			case <-ctx.Done():
			}
		}()
	}
	return ctx, cancel
}

func (s *Server) paneAlertTag(sess *term.Session, paneID string) string {
	if sess != nil && sess.CurrentPersistence() == store.PersistTmux && paneID != "" {
		srvPID, _ := sess.CurrentTmuxServerIdentity()
		ownerID, hostID := sess.OwnerID, sess.HostID
		if srvPID == "" {
			if o, h, sp, ok := s.tmuxWatch.serverIdentityOf(sess.ID); ok {
				ownerID, hostID, srvPID = o, h, sp
			}
		}
		if srvPID != "" {
			return fmt.Sprintf("tmux-%d-%d-%s-%s", ownerID, hostID, srvPID, strings.ReplaceAll(paneID, ":", "-"))
		}
	}
	return waitTagPrefix(sess.ID) + strings.ReplaceAll(paneID, ":", "-")
}

func (s *Server) paneAlertTagByID(sessionID, paneID string) string {
	if s != nil && paneID != "" {
		if ownerID, hostID, srvPID, ok := s.tmuxWatch.serverIdentityOf(sessionID); ok && srvPID != "" {
			return fmt.Sprintf("tmux-%d-%d-%s-%s", ownerID, hostID, srvPID, strings.ReplaceAll(paneID, ":", "-"))
		}
	}
	return waitTagPrefix(sessionID) + strings.ReplaceAll(paneID, ":", "-")
}

// notePaneInput records that real input was sent to pane (herdr pane_input
// event or Corral sending keys to the pane).
func (s *Server) notePaneInput(sessionID, paneID string) {
	if s == nil || len(sessionID) < 8 || paneID == "" {
		return
	}
	tag := s.paneAlertTagByID(sessionID, paneID)
	s.waitAlerts.noteInput(tag, time.Now())
	s.waitAlerts.resetDoneCount(tag)
}

// onPaneMarkedSeen resets consecutive completion counting for (sess, pane) and
// retracts any previously delivered completion notification on other devices
// using the existing quiet "handled" replacement mechanism.
func (s *Server) onPaneMarkedSeen(sess *term.Session, pane string) {
	s.onInstanceMarkedSeen(sess, pane, "", false)
}

// onInstanceMarkedSeen scopes completion-notification retraction to a specific
// agent instance so marking a historical exited record seen never retracts a
// newer live instance's completion alert on the same pane (N13).
func (s *Server) onInstanceMarkedSeen(sess *term.Session, pane, agentInstanceID string, isExited bool) {
	if s == nil || sess == nil || pane == "" {
		return
	}
	tag := s.paneAlertTag(sess, pane)
	al := s.waitAlerts.takeSentDoneForInstance(tag, agentInstanceID, isExited)
	if al == nil || (s.notifier == nil && getSendAlertHook() == nil) {
		return
	}
	s.sendHandledReplacement(al, agentAddressForSession(sess, pane))
}

func (s *Server) currentPaneInstanceID(sess *term.Session, pane string) string {
	if s == nil || sess == nil || pane == "" || !s.exitedAgentsEnabled() {
		return ""
	}
	switch sess.CurrentPersistence() {
	case store.PersistHerdr:
		return s.herdrSocks.liveInstanceID(sess.ID, pane)
	case store.PersistTmux:
		return s.tmuxWatch.liveInstanceID(sess.ID, pane)
	default:
		return ""
	}
}

// forgetPaneWait stops any pending wait timer and deletes per-pane input state
// when a pane disappears.
func (s *Server) forgetPaneWait(sessionID, paneID string) {
	if s == nil || len(sessionID) < 8 || paneID == "" {
		return
	}
	tag := s.paneAlertTagByID(sessionID, paneID)
	// (Only the timer and input state: a sent alert stays so the blocked→gone
	// transition that follows can replace it on the devices; endSession clears
	// whatever is left.)
	s.waitAlerts.forgetPane(tag)
}

// noteHerdrPaneEvent inspects a herdr event envelope: only real input events
// (pane_input / pane.input) update lastInput, pane move events migrate stable
// instance mappings, and pane close/exit events clean up per-pane records.
// Ordinary pane_updated metadata events are ignored.
func (s *Server) noteHerdrPaneEvent(sessionID, event string, data json.RawMessage) {
	isInput := false
	isClosed := false
	isExited := false
	isMoved := false
	switch event {
	case "pane_input", "pane.input":
		isInput = true
	case "pane_moved", "pane.moved":
		if !s.exitedAgentsEnabled() {
			return
		}
		isMoved = true
	case "pane_exited", "pane.exited":
		if !s.exitedAgentsEnabled() {
			return
		}
		isClosed = true
		isExited = true
	case "pane_closed", "pane.closed", "pane_removed", "pane.removed":
		isClosed = true
	default:
		return
	}
	if isMoved {
		if !s.exitedAgentsEnabled() {
			return
		}
		var mv struct {
			PreviousPaneID string `json:"previous_pane_id"`
			OldPaneID      string `json:"old_pane_id"`
			NewPaneID      string `json:"new_pane_id"`
			PaneID         string `json:"pane_id"`
			Pane           *struct {
				PaneID string `json:"pane_id"`
				ID     string `json:"id"`
			} `json:"pane"`
		}
		if json.Unmarshal(data, &mv) != nil {
			return
		}
		prevID := mv.PreviousPaneID
		if prevID == "" {
			prevID = mv.OldPaneID
		}
		newID := mv.NewPaneID
		if newID == "" {
			newID = mv.PaneID
		}
		if mv.Pane != nil && newID == "" {
			if mv.Pane.PaneID != "" {
				newID = mv.Pane.PaneID
			} else {
				newID = mv.Pane.ID
			}
		}
		termID := parseHerdrTerminalID(data)
		if prevID != "" && newID != "" {
			s.herdrSocks.recordPaneMove(sessionID, prevID, newID, sanitizeTermID(termID))
		}
		return
	}
	// Decode only pane identity first (identical to 9344b4eb / origin/main) so
	// unexpected extra fields (e.g. string "exit_code":"1" or numeric
	// "terminal_id":123) on pane_closed / pane_removed / pane_exited NEVER fail
	// unmarshaling or skip cleanup.
	var base struct {
		PaneID string `json:"pane_id"`
		Pane   *struct {
			PaneID string `json:"pane_id"`
			ID     string `json:"id"`
		} `json:"pane"`
	}
	if json.Unmarshal(data, &base) != nil {
		return
	}
	pid := base.PaneID
	if base.Pane != nil && pid == "" {
		if base.Pane.PaneID != "" {
			pid = base.Pane.PaneID
		} else {
			pid = base.Pane.ID
		}
	}
	if pid == "" {
		return
	}
	if isInput {
		s.notePaneInput(sessionID, pid)
	} else if isClosed {
		if s.exitedAgentsEnabled() {
			termID := sanitizeTermID(parseHerdrTerminalID(data))
			if isExited {
				exitCode, sigStr, reason := parseHerdrExitMetadata(data)
				s.herdrSocks.recordExitEvent(s, sessionID, pid, termID, exitCode, sigStr, reason)
			} else {
				s.herdrSocks.notePaneClosedEvent(sessionID, pid, termID)
			}
		}
		// Do not clear exited records on pane_closed / pane_removed: herdr emits
		// pane_removed right after pane_exited when removing the exited pane.
		s.forgetPaneWait(sessionID, pid)
		s.codexPerms.forgetSessionPane(s, sessionID, pid)
	}
}

// parseHerdrTerminalID tolerantly extracts a string terminal_id from a herdr
// event payload (top-level or nested under "pane"), ignoring non-string types
// (e.g. numbers) so malformed or unexpected terminal_id types never break
// event handling or notification cleanup.
func parseHerdrTerminalID(data json.RawMessage) string {
	var raw struct {
		TerminalID json.RawMessage `json:"terminal_id"`
		Pane       *struct {
			TerminalID json.RawMessage `json:"terminal_id"`
		} `json:"pane"`
	}
	if json.Unmarshal(data, &raw) != nil {
		return ""
	}
	decodeStr := func(b json.RawMessage) string {
		b = bytes.TrimSpace(b)
		if len(b) == 0 || bytes.Equal(b, []byte("null")) {
			return ""
		}
		var s string
		if json.Unmarshal(b, &s) == nil {
			return s
		}
		return ""
	}
	if s := decodeStr(raw.TerminalID); s != "" {
		return s
	}
	if raw.Pane != nil {
		return decodeStr(raw.Pane.TerminalID)
	}
	return ""
}

func parseTolerantExitCode(raw json.RawMessage) *int {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil
	}
	var n int
	if json.Unmarshal(raw, &n) == nil {
		return &n
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if v, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
			return &v
		}
	}
	return nil
}

func parseTolerantSignal(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	var n int
	if json.Unmarshal(raw, &n) == nil && n > 0 {
		return strconv.Itoa(n)
	}
	return ""
}

func parseTolerantString(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	return ""
}

func parseHerdrExitMetadata(data json.RawMessage) (*int, string, string) {
	var raw struct {
		ExitCode json.RawMessage `json:"exit_code"`
		Signal   json.RawMessage `json:"signal"`
		Reason   json.RawMessage `json:"reason"`
		Pane     *struct {
			ExitCode json.RawMessage `json:"exit_code"`
			Signal   json.RawMessage `json:"signal"`
			Reason   json.RawMessage `json:"reason"`
		} `json:"pane"`
	}
	if json.Unmarshal(data, &raw) != nil {
		return nil, "", ""
	}
	exitCode := parseTolerantExitCode(raw.ExitCode)
	sigStr := parseTolerantSignal(raw.Signal)
	reason := parseTolerantString(raw.Reason)
	if raw.Pane != nil {
		if exitCode == nil {
			exitCode = parseTolerantExitCode(raw.Pane.ExitCode)
		}
		if sigStr == "" {
			sigStr = parseTolerantSignal(raw.Pane.Signal)
		}
		if reason == "" {
			reason = parseTolerantString(raw.Pane.Reason)
		}
	}
	return exitCode, sigStr, reason
}

func (s *Server) recordNotifySuppression(userID int64, kind, agent, reason string) {
	if s == nil || s.closed.Load() || s.notifier == nil || userID <= 0 || reason == "" {
		return
	}
	s.notifier.RecordSuppression(context.Background(), userID, "all", "", kind, agent, reason)
}

func (s *Server) sendNoteOutcome(ctx context.Context, userID int64, note notify.Note) notify.SendOutcome {
	if s != nil && s.closed.Load() {
		return notify.SendDropped
	}
	if hook := getSendAlertHook(); hook != nil {
		if s.notifyPrefs(userID).NotifyTitleOnly {
			note = notify.ApplyTitleOnly(note)
		}
		if hook(userID, note) {
			return notify.SendSent
		}
		return notify.SendDropped
	}
	if s.notifier == nil {
		return notify.SendDropped
	}
	return s.notifier.SendWithOutcome(ctx, userID, note)
}

func (s *Server) sendNote(ctx context.Context, userID int64, note notify.Note) bool {
	return s.sendNoteOutcome(ctx, userID, note) == notify.SendSent
}

// sendHerdrAgentNote is the single exit for all herdr agent notifications
// (waiting, done/failed, and replacements). When recordDedup is true and the
// alert was sent or queued into the rate-limit summary, it updates the
// session's 3-second terminal-alert deduplication timestamp.
func (s *Server) sendHerdrAgentNote(ctx context.Context, sessID string, userID int64, note notify.Note, recordDedup bool) notify.SendOutcome {
	out := s.sendNoteOutcome(ctx, userID, note)
	if recordDedup && (out == notify.SendSent || out == notify.SendHeld) {
		s.noteHerdrAgentAlert(sessID)
	}
	return out
}

// allowSummaryItem re-checks the user's current notification preferences
// before an end-of-window rate-limit summary is sent.
func (s *Server) allowSummaryItem(userID int64, item notify.SummaryItem) bool {
	prefs := s.notifyPrefs(userID)
	switch item.Kind {
	case notify.SummaryNeeds:
		return prefs.allowsNeeds(item.Subagent)
	case notify.SummaryFailed:
		if item.Subagent && prefs.NotifySubagents != "all" {
			return false
		}
		return prefs.NotifyFailed
	default:
		return false
	}
}

func (s *Server) paneParent(sessionID, pane string) (string, bool) {
	if s == nil {
		return "", false
	}
	lt := s.herdrSocks.lineageOf(sessionID)
	if lt == nil {
		return "", false
	}
	return lt.parentOf(pane)
}

func (s *Server) paneParentWait(ctx context.Context, sessionID, pane string) (string, bool) {
	if s == nil {
		return "", false
	}
	lt := s.herdrSocks.lineageOf(sessionID)
	if lt == nil {
		return "", false
	}
	wctx, cancel := context.WithTimeout(ctx, readNotifyTiming().lineageWait)
	defer cancel()
	return lt.waitParent(wctx, pane)
}

// waitKindTracker keeps the classified waitKind of currently-blocked herdr
// panes so herdr summaries (and parent conversations' waiting-subagent banners)
// display the exact same wait type as push notifications, without waiting for
// subagent notification delays.
type waitKindTracker struct {
	mu              sync.Mutex
	kinds           map[string]string
	summaries       map[string]string
	overrideBlocked map[string]string
	poke            func()
}

func newWaitKindTracker() *waitKindTracker {
	return &waitKindTracker{
		kinds:           map[string]string{},
		summaries:       map[string]string{},
		overrideBlocked: map[string]string{},
	}
}

func (w *waitKindTracker) setPoke(fn func()) {
	if w == nil {
		return
	}
	w.mu.Lock()
	w.poke = fn
	w.mu.Unlock()
}

func normalizeWaitKindWire(kind waitKind) string {
	switch kind {
	case waitKindApprove, waitKindQuestion, waitKindPlan, waitKindConfirm, waitKindRelogin:
		return string(kind)
	default:
		return string(alertWaiting)
	}
}

func (w *waitKindTracker) set(pane string, kind waitKind) {
	w.setWithSummary(pane, kind, "")
}

func (w *waitKindTracker) setWithSummary(pane string, kind waitKind, summary string) {
	if w == nil || pane == "" {
		return
	}
	v := normalizeWaitKindWire(kind)
	sumText := sanitizeInboxSummary(summary)
	w.mu.Lock()
	if w.kinds == nil {
		w.kinds = map[string]string{}
	}
	if w.summaries == nil {
		w.summaries = map[string]string{}
	}
	changed := w.kinds[pane] != v
	if changed {
		w.kinds[pane] = v
	}
	if sumText != "" && w.summaries[pane] != sumText {
		w.summaries[pane] = sumText
		changed = true
	}
	poke := w.poke
	w.mu.Unlock()
	if changed && poke != nil {
		poke()
	}
}

func (w *waitKindTracker) clear(pane string) {
	if w == nil || pane == "" {
		return
	}
	w.mu.Lock()
	_, had := w.kinds[pane]
	if had {
		delete(w.kinds, pane)
	}
	if _, hadSum := w.summaries[pane]; hadSum {
		delete(w.summaries, pane)
		had = true
	}
	poke := w.poke
	w.mu.Unlock()
	if had && poke != nil {
		poke()
	}
}

func (w *waitKindTracker) setOverrideBlocked(pane string, kind waitKind) {
	if w == nil || pane == "" {
		return
	}
	v := normalizeWaitKindWire(kind)
	w.mu.Lock()
	if w.overrideBlocked == nil {
		w.overrideBlocked = map[string]string{}
	}
	changed := w.overrideBlocked[pane] != v
	if changed {
		w.overrideBlocked[pane] = v
	}
	poke := w.poke
	w.mu.Unlock()
	if changed && poke != nil {
		poke()
	}
}

func (w *waitKindTracker) clearOverrideBlocked(pane string) {
	if w == nil || pane == "" {
		return
	}
	w.mu.Lock()
	_, had := w.overrideBlocked[pane]
	if had {
		delete(w.overrideBlocked, pane)
	}
	poke := w.poke
	w.mu.Unlock()
	if had && poke != nil {
		poke()
	}
}

func (w *waitKindTracker) hasOverrideBlocked(pane string) bool {
	if w == nil || pane == "" {
		return false
	}
	w.mu.Lock()
	ok := w.overrideBlocked[pane] != ""
	w.mu.Unlock()
	return ok
}

func (w *waitKindTracker) isStartupConfirm(pane string) bool {
	if w == nil || pane == "" {
		return false
	}
	w.mu.Lock()
	k := w.kinds[pane]
	w.mu.Unlock()
	return k == string(waitKindConfirm) || k == string(waitKindRelogin)
}

func (w *waitKindTracker) decorate(sum *herdrSummary) {
	if w == nil || sum == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.kinds) == 0 && len(w.overrideBlocked) == 0 && len(w.summaries) == 0 {
		return
	}
	for wi := range sum.Workspaces {
		for ai := range sum.Workspaces[wi].Agents {
			a := &sum.Workspaces[wi].Agents[ai]
			if k := w.overrideBlocked[a.PaneID]; k != "" {
				if a.Status == herdr.StatusWorking || a.Status == herdr.StatusDone || a.Status == herdr.StatusIdle {
					a.Status = herdr.StatusBlocked
					a.WaitKind = k
					if s := w.summaries[a.PaneID]; s != "" && a.WaitSummary == "" {
						a.WaitSummary = s
					}
					continue
				}
				// Real forward transitions (StatusGone) and live screen probes
				// / devinPressed clear overrideBlocked explicitly.
			}
			if a.Status == herdr.StatusBlocked {
				if k := w.kinds[a.PaneID]; k != "" {
					a.WaitKind = k
				}
				if s := w.summaries[a.PaneID]; s != "" && a.WaitSummary == "" {
					a.WaitSummary = s
				}
			} else {
				delete(w.kinds, a.PaneID)
				delete(w.summaries, a.PaneID)
			}
		}
	}
}

func (s *Server) setPaneBlockedOverride(sessionID, paneID string, kind waitKind) {
	if s == nil || sessionID == "" || paneID == "" {
		return
	}
	if wt := s.herdrSocks.waitKindsOf(sessionID); wt != nil {
		wt.setOverrideBlocked(paneID, kind)
	}
}

func (s *Server) clearPaneBlockedOverride(sessionID, paneID string) {
	if s == nil || sessionID == "" || paneID == "" {
		return
	}
	if wt := s.herdrSocks.waitKindsOf(sessionID); wt != nil {
		wt.clearOverrideBlocked(paneID)
	}
}

func (s *Server) setPaneWaitKind(sessionID, paneID string, kind waitKind) {
	s.setPaneWaitKindSummary(sessionID, paneID, kind, "")
}

func (s *Server) setPaneWaitKindSummary(sessionID, paneID string, kind waitKind, summary string) {
	if s == nil || sessionID == "" || paneID == "" {
		return
	}
	if wt := s.herdrSocks.waitKindsOf(sessionID); wt != nil {
		wt.setWithSummary(paneID, kind, summary)
	}
}

// startupDoneProbeHook is an optional test seam returning the live pane screen
// and an optional hasUser override (+1 has user turn, -1 confirmed no user turn,
// 0 unknown) for startupSuppressEvidence.
var (
	startupDoneProbeMu sync.RWMutex
	startupDoneProbeFn func(sess *term.Session, pane herdr.Pane) (screen string, hasUser int, ok bool)
)

func setStartupDoneProbeHook(fn func(sess *term.Session, pane herdr.Pane) (screen string, hasUser int, ok bool)) {
	startupDoneProbeMu.Lock()
	startupDoneProbeFn = fn
	startupDoneProbeMu.Unlock()
}

func getStartupDoneProbeHook() func(sess *term.Session, pane herdr.Pane) (screen string, hasUser int, ok bool) {
	startupDoneProbeMu.RLock()
	fn := startupDoneProbeFn
	startupDoneProbeMu.RUnlock()
	return fn
}

func convoHasUserTurn(p convo.Parser) bool {
	if p == nil {
		return false
	}
	if d, ok := p.(*convo.Devin); ok {
		return d.HasUserTurn()
	}
	if p.Trimmed() && p.First() > 0 {
		return true
	}
	for _, e := range p.Since(0) {
		if e.Role == convo.RoleUser {
			return true
		}
	}
	return false
}

func (s *Server) readPaneScreenForStartupCheck(ctx context.Context, sess *term.Session, pane herdr.Pane) string {
	if s == nil || sess == nil || sess.Client() == nil || pane.ID == "" {
		return ""
	}
	socket := s.herdrSocks.get(sess.ID)
	if socket == "" {
		return ""
	}
	pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	c, err := herdr.DialWait(pctx, sess.Client(), socket, time.Second)
	if err != nil {
		return ""
	}
	defer c.Close()
	shown, _, _, err := paneScreenCutFor(pctx, c, pane.ID, isAgyAgent(pane.Agent))
	if err != nil {
		return ""
	}
	return shown
}

func (s *Server) clearPaneDoneSuppress(sessionID, paneID string) {
	if s == nil || sessionID == "" || paneID == "" {
		return
	}
	if rs := s.herdrSocks.roundsOf(sessionID); rs != nil {
		rs.clearSuppress(paneID)
	}
	s.tmuxWatch.clearSuppress(sessionID, paneID)
}

func (s *Server) isPaneDoneSuppressed(sessionID, paneID string, round int64) bool {
	if s == nil || sessionID == "" || paneID == "" {
		return false
	}
	if rs := s.herdrSocks.roundsOf(sessionID); rs != nil {
		return rs.isSuppressed(paneID, round)
	}
	return s.tmuxWatch.isSuppressed(sessionID, paneID, round)
}

func (s *Server) clearPaneWaitKind(sessionID, paneID string) {
	if s == nil || sessionID == "" || paneID == "" {
		return
	}
	if wt := s.herdrSocks.waitKindsOf(sessionID); wt != nil {
		wt.clear(paneID)
	}
}

// probeSubagentWaitKind reads a blocked confirmed subagent's screen/log once
// after waitScreenDelay to classify its wait_kind for the parent conversation
// banner, even when push alerts are disabled or suppressed by preferences.
func (s *Server) probeSubagentWaitKind(sess *term.Session, tr herdr.Transition, wait uint64, tag string) {
	timing := readNotifyTiming()
	doneCh := s.waitAlerts.doneCh(tag, wait)
	finishedCh := sess.Finished()
	if timing.screenDelay > 0 {
		tm := time.NewTimer(timing.screenDelay)
		defer tm.Stop()
		select {
		case <-tm.C:
		case <-doneCh:
			return
		case <-finishedCh:
			return
		}
	}
	if !s.waitAlerts.current(tag, wait) || !sessRunning(sess) {
		return
	}
	w, _ := s.readWaitAsk(sess, tr.Pane)
	if !s.waitAlerts.current(tag, wait) || !sessRunning(sess) {
		return
	}
	s.setPaneWaitKindSummary(sess.ID, tr.Pane.ID, w.kind, waitAskSummaryText(w, tr.Pane.Agent))
}

// onHerdrTransition alerts on "needs you", error stops, and finishing work,
// and replaces a "needs you" alert once the agent no longer waits.
func (s *Server) onHerdrTransition(sess *term.Session, h *store.Host, tr herdr.Transition) {
	tag := s.paneAlertTag(sess, tr.Pane.ID)
	if tr.To == herdr.StatusWorking || tr.To == herdr.StatusBlocked || tr.To == herdr.StatusGone {
		s.waitAlerts.cancelDoneWait(tag)
	}
	if tr.To == herdr.StatusDone || tr.To == herdr.StatusIdle || tr.To == herdr.StatusGone ||
		(tr.To == herdr.StatusWorking && tr.From != herdr.StatusBlocked) {
		s.waitAlerts.resetApprovalCount(tag)
	}
	if tr.To == herdr.StatusIdle {
		s.onPaneMarkedSeen(sess, tr.Pane.ID)
	}
	if tr.From == herdr.StatusBlocked && tr.To != herdr.StatusBlocked {
		s.clearPaneWaitKind(sess.ID, tr.Pane.ID)
	}
	if tr.To == herdr.StatusGone {
		s.clearPaneWaitKind(sess.ID, tr.Pane.ID)
		s.waitAlerts.forgetPane(tag)
		s.codexPerms.forgetPaneKey(s, sess.OwnerID, sess.HostID, convoStateKey(sess, tr.Pane.ID))
		if tr.From != herdr.StatusBlocked {
			if al := s.waitAlerts.end(tag); al != nil && (s.notifier != nil || getSendAlertHook() != nil) {
				tEn, tZh, bEn, bZh := alertText(alertHandled, al.subagent, al.taskEn, al.taskZh, "", "", al.ctxEn, al.ctxZh)
				note := notify.Note{
					Title: tEn, TitleZh: tZh, Body: bEn, BodyZh: bZh,
					URL: agentAddressForSession(sess, tr.Pane.ID), Tag: tag, Replace: true, Quiet: true, Kind: "handled",
				}
				s.replaceAlert(al.user, al, note, false)
			}
		}
	} else if tr.Pane.Agent != "" && !strings.EqualFold(tr.Pane.Agent, "codex") {
		s.codexPerms.forgetPaneKey(s, sess.OwnerID, sess.HostID, convoStateKey(sess, tr.Pane.ID))
	}
	if s.notifier == nil && getSendAlertHook() == nil {
		if tr.From == herdr.StatusBlocked && tr.To != herdr.StatusBlocked {
			s.waitAlerts.end(tag)
		}
		if tr.To == herdr.StatusGone {
			s.waitAlerts.end(tag)
		}
		if tr.To == herdr.StatusBlocked {
			wait := s.waitAlerts.begin(tag)
			if logAsk, ok := s.pendingLogAsk(sess.ID, tr.Pane); ok {
				s.setPaneWaitKindSummary(sess.ID, tr.Pane.ID, logAsk.kind, waitAskSummaryText(logAsk, tr.Pane.Agent))
			}
			if _, isSub := s.paneParent(sess.ID, tr.Pane.ID); isSub {
				s.notifyWg.Add(1)
				go func() {
					defer s.notifyWg.Done()
					s.probeSubagentWaitKind(sess, tr, wait, tag)
				}()
			}
		}
		if tr.To == herdr.StatusDone && (tr.From == herdr.StatusWorking || tr.From == herdr.StatusBlocked) && sess.CurrentPersistence() == store.PersistTmux {
			if rn, _, _, ok := s.tmuxWatch.currentRound(sess.ID, tr.Pane.ID); ok && rn > 0 {
				s.probeTmuxClaudeCompactAsync(sess, tr, rn)
			}
		}
		return
	}
	// The round this change began (see seenRounds): a "finished" that waits
	// to know what was left running goes only if it is the round still.
	var round int64
	var roundStart time.Time
	var watcherID uint64
	isTmux := sess.CurrentPersistence() == store.PersistTmux
	if isTmux {
		if rn, _, ts, ok := s.tmuxWatch.currentRound(sess.ID, tr.Pane.ID); ok {
			round = rn
			roundStart = ts
		}
	} else if rs := s.herdrSocks.roundsOf(sess.ID); rs != nil {
		watcherID = rs.id
		if x, ok := rs.current(tr.Pane.ID); ok {
			round = x.n
		}
		if ts := rs.turnStart(tr.Pane.ID); ts > 0 {
			roundStart = time.UnixMilli(ts)
		}
	}
	still := func() bool {
		if !sessRunning(sess) {
			return false
		}
		if isTmux {
			if round == 0 {
				return true
			}
			rn, st, _, ok := s.tmuxWatch.currentRound(sess.ID, tr.Pane.ID)
			return ok && rn == round && st == herdr.StatusDone
		}
		rs := s.herdrSocks.roundsOf(sess.ID)
		if round == 0 {
			return true // (no rounds kept: as before, at once)
		}
		if rs == nil {
			// rounds existed when this transition began; nil now means the
			// watcher/session shut down while we were waiting.
			return false
		}
		x, ok := rs.current(tr.Pane.ID)
		return ok && x.n == round && x.status == herdr.StatusDone
	}
	// moved: the pane is in another round now.
	moved := func() bool {
		if !sessRunning(sess) {
			return true
		}
		if isTmux {
			if round == 0 {
				return false
			}
			rn, _, _, ok := s.tmuxWatch.currentRound(sess.ID, tr.Pane.ID)
			return !ok || rn != round
		}
		rs := s.herdrSocks.roundsOf(sess.ID)
		if round == 0 {
			return false
		}
		if rs == nil {
			return true
		}
		x, ok := rs.current(tr.Pane.ID)
		return !ok || x.n != round
	}
	addr := agentAddressForSession(sess, tr.Pane.ID)
	// Waiting no more: the alert on the devices is replaced, also while the
	// session is looked at (that is often where it was answered).
	if tr.From == herdr.StatusBlocked && tr.To != herdr.StatusBlocked {
		if al := s.waitAlerts.end(tag); al != nil {
			parentPane := ""
			if al.subagent {
				parentPane, _ = s.paneParent(sess.ID, tr.Pane.ID)
			}
			who := s.alertWhoDetail(sess, h, tr, parentPane)
			if al.taskEn != "" && who.taskEn == "" {
				who.taskEn, who.taskZh = al.taskEn, al.taskZh
			}
			if al.ctxEn != "" && who.ctxEn == "" {
				who.ctxEn, who.ctxZh = al.ctxEn, al.ctxZh
			}
			if al.host != "" && who.host == "" {
				who.host = al.host
			}
			if al.agentEn != "" && who.agentEn == "" {
				who.agentEn, who.agentZh = al.agentEn, al.agentZh
			}
			if al.parentEn != "" && who.parentEn == "" {
				who.parentEn, who.parentZh = al.parentEn, al.parentZh
			}
			tEn, tZh, bEn, bZh := alertText(alertHandled, al.subagent, who.taskEn, who.taskZh, "", "", who.ctxEn, who.ctxZh)
			note := notify.Note{
				Title: tEn, TitleZh: tZh, Body: bEn, BodyZh: bZh,
				URL: addr, Tag: tag, Replace: true, Quiet: true, Kind: "handled",
			}
			who.applyTo(&note)
			prefs := s.notifyPrefs(sess.OwnerID)
			if tr.To != herdr.StatusDone || (al.subagent && prefs.NotifySubagents != "all") || s.isPaneDoneSuppressed(sess.ID, tr.Pane.ID, round) || s.paneWatched(sess.ID, tr.Pane.ID) {
				if tr.To == herdr.StatusDone && s.paneWatched(sess.ID, tr.Pane.ID) {
					s.waitAlerts.resetDoneCount(tag)
				}
				s.replaceAlert(sess.OwnerID, al, note, false)
				if isTmux && tr.To == herdr.StatusDone {
					s.probeTmuxClaudeCompactAsync(sess, tr, round)
				}
				return
			}
			// (Finished, unless subagents it sent off are still out; also obey the
			// 5-second quiet settle wait before upgrading handled -> done so a new
			// turn starting within 5s cancels the done alert and only retracts the
			// waiting alert.)
			doneAt := time.Now().UnixMilli()
			doneCancelCh := s.waitAlerts.armDoneWait(tag, sess.ID, sess.OwnerID)
			s.notifyWg.Add(1)
			go func() {
				defer s.notifyWg.Done()
				defer s.waitAlerts.clearDoneWait(tag, doneCancelCh)
				st := s.bgAwait(sess.ID, tr.Pane.ID, round)
				if moved() {
					// (Another round since, which tells of itself: this one's
					// replacement would cover what it says. The alert stays
					// till then.)
					return
				}
				sctx, scancel := sessionCtx(sess)
				pPane, isSub := s.paneParentWait(sctx, sess.ID, tr.Pane.ID)
				scancel()
				if !sessRunning(sess) || moved() {
					return
				}
				prefs := s.notifyPrefs(sess.OwnerID)
				if isSub && prefs.NotifySubagents != "all" {
					s.replaceAlert(sess.OwnerID, al, note, false)
					if isTmux && tr.To == herdr.StatusDone {
						s.probeTmuxClaudeCompactAsync(sess, tr, round)
					}
					return
				}
				// (Not known in time: finished, as before there was any reading.
				// Even when background tasks are still running, send the done
				// alert with a note about the running background work, unless
				// the pane is actively being watched.)
				upgraded := false
				doneCountN := 0
				if st != bgMoved && still() && !s.paneWatched(sess.ID, tr.Pane.ID) && !s.isPaneDoneSuppressed(sess.ID, tr.Pane.ID, round) && (prefs.NotifyDone || prefs.NotifyFailed) {
					outcome := s.turnOutcomeFor(sess, tr, round)
					if moved() || !still() {
						return
					}
					if outcome.interrupted {
						if s.mayMarkRoundInterrupted(sess.ID, tr.Pane.ID, round, outcome.interruptEv) {
							s.replaceAlert(sess.OwnerID, al, note, false)
							return
						}
					}
					if outcome.compactOnly {
						if s.maySuppressDone(sess.ID, tr.Pane.ID, round, outcome.compactEv) {
							s.replaceAlert(sess.OwnerID, al, note, false)
							return
						}
					}
					if ev := s.startupSuppressEvidence(context.Background(), sess, tr.Pane, round, outcome); s.maySuppressDone(sess.ID, tr.Pane.ID, round, ev) {
						s.replaceAlert(sess.OwnerID, al, note, false)
						return
					}
					var reasonEn, reasonZh, detailEn, detailZh string
					kind := alertDone
					allow := prefs.NotifyDone
					quiet := !prefs.NotifyDoneSound
					if outcome.failKind != "" {
						kind = alertFailed
						allow = prefs.NotifyFailed
						quiet = false
						reasonEn, reasonZh = failedReason(outcome.failKind)
						detailEn, detailZh = inPageDetailLine(reasonEn), inPageDetailLine(reasonZh)
					} else if allow {
						reason := doneReasonFromSaid(outcome.said, tr.Pane.Title, tr.Pane.Agent)
						reasonEn, reasonZh = reason, reason
						rawSaid := outcome.said
						if strings.TrimSpace(rawSaid) == "" {
							rawSaid = s.lastConvoAssistantReply(sess.ID, tr.Pane, roundStart)
						}
						if strings.TrimSpace(rawSaid) != "" {
							s.enrichInboxDeliverySummaryFromTurn(sess, tr.Pane.ID, statusMark(tr.Pane), agentSession(tr.Pane), rawSaid)
						}
						detail := doneDetailFromSaid(rawSaid, tr.Pane.Title, tr.Pane.Agent)
						detailEn, detailZh = detail, detail
					}
					// (Looked at again after that read on the host: another round
					// begun meanwhile tells of itself — review r2c-4.)
					if moved() {
						return
					}
					if kind == alertDone && allow {
						if settle := s.doneSettleWait(); settle > 0 {
							rem := settle - time.Since(time.UnixMilli(doneAt))
							if rem > 0 {
								tm := time.NewTimer(rem)
								select {
								case <-tm.C:
								case <-doneCancelCh:
									tm.Stop()
									// New turn started during quiet wait: retract waiting alert only.
									s.replaceAlert(sess.OwnerID, al, note, false)
									return
								case <-sess.Finished():
									tm.Stop()
									return
								}
							}
							if moved() || !still() {
								s.replaceAlert(sess.OwnerID, al, note, false)
								return
							}
						}
						if !s.userHasActiveLogin(sess.OwnerID) {
							return
						}
					}
					if allow && still() && !s.paneWatched(sess.ID, tr.Pane.ID) && s.claimDoneNotifyRound(sess.ID, tr.Pane.ID, watcherID, round, roundStart) {
						sub := al.subagent || isSub
						if sub && pPane != "" && !al.subagent {
							who = s.alertWhoDetail(sess, h, tr, pPane)
						}
						tEn, tZh, bEn, bZh = alertText(kind, sub, who.taskEn, who.taskZh, reasonEn, reasonZh, who.ctxEn, who.ctxZh)
						if kind == alertDone {
							doneCountN = s.waitAlerts.peekNextDoneCount(tag)
							tEn, tZh = appendApprovalCountSuffix(tEn, tZh, doneCountN)
							if bgNow, bgN := s.bgRunningSummary(sess, tr.Pane, round, st); bgNow {
								bEn, bZh = appendBgRunningLines(bEn, bZh, bgN)
								detailEn, detailZh = appendBgRunningLines(detailEn, detailZh, bgN)
							}
						}
						note.Title, note.TitleZh = tEn, tZh
						note.Body, note.BodyZh = bEn, bZh
						who.applyTo(&note)
						note.Detail, note.DetailZh = detailEn, detailZh
						note.Quiet = quiet
						note.Subagent = sub
						if kind == alertFailed {
							note.Kind = "failed"
							note.SummaryKind = notify.SummaryFailed
						} else {
							note.Kind = "done"
						}
						upgraded = true
					}
				} else if isTmux && st != bgMoved && still() && !s.isPaneDoneSuppressed(sess.ID, tr.Pane.ID, round) {
					s.probeTmuxClaudeCompactAsync(sess, tr, round)
				}
				sent := s.replaceAlert(sess.OwnerID, al, note, upgraded)
				if !sent && upgraded {
					s.releaseDoneNotifyRound(sess.ID, tr.Pane.ID, watcherID, round, roundStart)
				} else if sent && upgraded && doneCountN > 0 {
					muxKind, muxName := sess.MuxSnapshot()
					tmuxSock, tmuxPID, tmuxSID := tmuxAlertIdentity(sess)
					s.waitAlerts.commitDoneSent(tag, sess.ID, doneCountN, &waitAlert{
						tag:             tag,
						user:            sess.OwnerID,
						session:         sess.ID,
						pane:            tr.Pane.ID,
						hostID:          sess.HostID,
						mux:             muxKind,
						muxSession:      muxName,
						tmuxSock:        tmuxSock,
						tmuxPID:         tmuxPID,
						tmuxSID:         tmuxSID,
						subagent:        note.Subagent,
						agentInstanceID: s.currentPaneInstanceID(sess, tr.Pane.ID),
						taskEn:          who.taskEn,
						taskZh:          who.taskZh,
						ctxEn:           who.ctxEn,
						ctxZh:           who.ctxZh,
						host:            who.host,
						agentEn:         who.agentEn,
						agentZh:         who.agentZh,
						parentEn:        who.parentEn,
						parentZh:        who.parentZh,
					})
				}
			}()
			return
		}
	}
	if tr.To == herdr.StatusBlocked {
		wait := s.waitAlerts.begin(tag) // (also while looked at: a later alert must not be for this wait)
		if logAsk, ok := s.pendingLogAsk(sess.ID, tr.Pane); ok {
			s.setPaneWaitKindSummary(sess.ID, tr.Pane.ID, logAsk.kind, waitAskSummaryText(logAsk, tr.Pane.Agent))
		}
		_, isSub := s.paneParent(sess.ID, tr.Pane.ID)
		watched := s.paneWatched(sess.ID, tr.Pane.ID)
		if _, ok := s.canSendNeedsAlert(sess.OwnerID, isSub, watched); ok {
			if isTmux {
				srvPID, _ := sess.CurrentTmuxServerIdentity()
				if srvPID == "" {
					_, _, srvPID, _ = s.tmuxWatch.serverIdentityOf(sess.ID)
				}
				if !s.tmuxWatch.claimNotify(sess.OwnerID, sess.HostID, srvPID, tr.Pane.ID, round, "blocked") {
					return
				}
			}
			s.notifyWg.Add(1)
			go func() {
				defer s.notifyWg.Done()
				s.alertWaiting(sess, h, tr, wait, tag)
			}()
		} else {
			reason := "disabled_by_pref"
			if watched {
				reason = "viewing"
			}
			s.recordNotifySuppression(sess.OwnerID, "needs", tr.Pane.Agent, reason)
			if isSub {
				s.notifyWg.Add(1)
				go func() {
					defer s.notifyWg.Done()
					s.probeSubagentWaitKind(sess, tr, wait, tag)
				}()
			}
		}
		return
	}
	if s.paneWatched(sess.ID, tr.Pane.ID) {
		if tr.To == herdr.StatusDone && (tr.From == herdr.StatusWorking || tr.From == herdr.StatusBlocked) {
			s.recordNotifySuppression(sess.OwnerID, "done", tr.Pane.Agent, "viewing")
			s.waitAlerts.resetDoneCount(tag)
		}
		if isTmux && tr.To == herdr.StatusDone && (tr.From == herdr.StatusWorking || tr.From == herdr.StatusBlocked) {
			s.probeTmuxClaudeCompactAsync(sess, tr, round)
		}
		return
	}
	if tr.To == herdr.StatusDone && (tr.From == herdr.StatusWorking || tr.From == herdr.StatusBlocked) {
		if s.isPaneDoneSuppressed(sess.ID, tr.Pane.ID, round) {
			return
		}
		if p := s.notifyPrefs(sess.OwnerID); !p.NotifyDone && !p.NotifyFailed {
			s.recordNotifySuppression(sess.OwnerID, "done", tr.Pane.Agent, "disabled_by_pref")
			if isTmux {
				s.probeTmuxClaudeCompactAsync(sess, tr, round)
			}
			return
		}
		if isTmux {
			srvPID, _ := sess.CurrentTmuxServerIdentity()
			if srvPID == "" {
				_, _, srvPID, _ = s.tmuxWatch.serverIdentityOf(sess.ID)
			}
			if !s.tmuxWatch.claimNotify(sess.OwnerID, sess.HostID, srvPID, tr.Pane.ID, round, "done") {
				return
			}
		}
		doneAt := time.Now().UnixMilli()
		doneCancelCh := s.waitAlerts.armDoneWait(tag, sess.ID, sess.OwnerID)
		// Wait for bgProber to settle (to read said/failed/bg count); still
		// send the completion alert if background tasks are running, skipping
		// only when another round has superseded this one (bgMoved).
		s.notifyWg.Add(1)
		go func() {
			defer s.notifyWg.Done()
			defer s.waitAlerts.clearDoneWait(tag, doneCancelCh)
			// (Not known in time — a slow host — it goes, as before there was
			// any reading: one too many over one never sent.)
			st := s.bgAwait(sess.ID, tr.Pane.ID, round)
			if st == bgMoved {
				return
			}
			// Subagent completion (and subagent errors) do not send push alerts
			// unless notifySubagents == "all"; wait up to lineageConfirmWait
			// bound to session lifetime when lineage is not yet decided.
			sctx, scancel := sessionCtx(sess)
			parentPane, isSub := s.paneParentWait(sctx, sess.ID, tr.Pane.ID)
			scancel()
			if !sessRunning(sess) {
				return
			}
			prefs := s.notifyPrefs(sess.OwnerID)
			if isSub && prefs.NotifySubagents != "all" {
				if isTmux {
					s.probeTmuxClaudeCompactAsync(sess, tr, round)
				}
				return
			}
			if !still() {
				return
			}
			if s.paneWatched(sess.ID, tr.Pane.ID) {
				s.waitAlerts.resetDoneCount(tag)
				if isTmux {
					s.probeTmuxClaudeCompactAsync(sess, tr, round)
				}
				return
			}
			// Devin CLI 3000.16+: herdr may report "done" while Devin sits on a
			// command/edit approval menu (e.g. "Allow ← ◼◼◼◼ → Once Exec(...)").
			// Check the live screen before sending a false "Done" notification.
			if isDevinAgent(tr.Pane.Agent) {
				if app, waits := s.probeDevinApprovalScreen(context.Background(), sess, tr.Pane.ID); waits {
					s.setPaneBlockedOverride(sess.ID, tr.Pane.ID, waitKindApprove)
					btr := tr
					btr.To = herdr.StatusBlocked
					btr.Pane.AgentStatus = herdr.StatusBlocked
					if title := convo.DevinApprovalSummary(app); title != "" {
						btr.Pane.Title = title
					}
					s.onHerdrTransition(sess, h, btr)
					return
				}
			}
			// (Its log not written for a while before: herdr telling
			// "done" again, nothing done — doneQuiet. Not known: it goes.)
			if sess.Client() != nil {
				lctx, cancel := context.WithTimeout(context.Background(), seenRecheckWait)
				wrote, known := s.paneLogWrote(lctx, sess, tr.Pane)
				cancel()
				if known && doneQuiet(wrote, doneAt) {
					return
				}
			}
			if !isSub {
				parentPane = ""
			}
			who := s.alertWhoDetail(sess, h, tr, parentPane)
			outcome := s.turnOutcomeFor(sess, tr, round)
			if !still() {
				return
			}
			if outcome.interrupted {
				if s.mayMarkRoundInterrupted(sess.ID, tr.Pane.ID, round, outcome.interruptEv) {
					return
				}
			}
			if outcome.compactOnly {
				if s.maySuppressDone(sess.ID, tr.Pane.ID, round, outcome.compactEv) {
					return
				}
			}
			if s.isPaneDoneSuppressed(sess.ID, tr.Pane.ID, round) {
				return
			}
			if ev := s.startupSuppressEvidence(context.Background(), sess, tr.Pane, round, outcome); s.maySuppressDone(sess.ID, tr.Pane.ID, round, ev) {
				return
			}
			var note notify.Note
			doneCountN := 0
			if outcome.failKind != "" {
				if !prefs.NotifyFailed {
					s.recordNotifySuppression(sess.OwnerID, "failed", tr.Pane.Agent, "disabled_by_pref")
					return
				}
				reasonEn, reasonZh := failedReason(outcome.failKind)
				tEn, tZh, bEn, bZh := alertText(alertFailed, isSub, who.taskEn, who.taskZh, reasonEn, reasonZh, who.ctxEn, who.ctxZh)
				note = notify.Note{
					Title: tEn, TitleZh: tZh, Body: bEn, BodyZh: bZh,
					Detail: inPageDetailLine(reasonEn), DetailZh: inPageDetailLine(reasonZh),
					SummaryKind: notify.SummaryFailed, Subagent: isSub,
					URL: addr, Tag: tag, Quiet: false, Kind: "failed",
				}
				who.applyTo(&note)
			} else {
				if !prefs.NotifyDone {
					s.recordNotifySuppression(sess.OwnerID, "done", tr.Pane.Agent, "disabled_by_pref")
					return
				}
				// Confirm the session stays quiet for doneSettleDelay (5s) without
				// starting a new turn before pushing a completion alert (B2).
				if settle := s.doneSettleWait(); settle > 0 {
					rem := settle - time.Since(time.UnixMilli(doneAt))
					if rem > 0 {
						tm := time.NewTimer(rem)
						select {
						case <-tm.C:
						case <-doneCancelCh:
							tm.Stop()
							return
						case <-sess.Finished():
							tm.Stop()
							return
						}
					}
					if !still() || s.paneWatched(sess.ID, tr.Pane.ID) {
						if s.paneWatched(sess.ID, tr.Pane.ID) {
							s.waitAlerts.resetDoneCount(tag)
						}
						return
					}
				}
				if !s.userHasActiveLogin(sess.OwnerID) {
					return
				}
				reason := doneReasonFromSaid(outcome.said, tr.Pane.Title, tr.Pane.Agent)
				rawSaid := outcome.said
				if strings.TrimSpace(rawSaid) == "" {
					rawSaid = s.lastConvoAssistantReply(sess.ID, tr.Pane, roundStart)
				}
				if strings.TrimSpace(rawSaid) != "" {
					s.enrichInboxDeliverySummaryFromTurn(sess, tr.Pane.ID, statusMark(tr.Pane), agentSession(tr.Pane), rawSaid)
				}
				detail := doneDetailFromSaid(rawSaid, tr.Pane.Title, tr.Pane.Agent)
				tEn, tZh, bEn, bZh := alertText(alertDone, isSub, who.taskEn, who.taskZh, reason, reason, who.ctxEn, who.ctxZh)
				doneCountN = s.waitAlerts.peekNextDoneCount(tag)
				tEn, tZh = appendApprovalCountSuffix(tEn, tZh, doneCountN)
				detailEn, detailZh := detail, detail
				if bgNow, bgN := s.bgRunningSummary(sess, tr.Pane, round, st); bgNow {
					bEn, bZh = appendBgRunningLines(bEn, bZh, bgN)
					detailEn, detailZh = appendBgRunningLines(detailEn, detailZh, bgN)
				}
				note = notify.Note{
					Title: tEn, TitleZh: tZh, Body: bEn, BodyZh: bZh,
					Detail: detailEn, DetailZh: detailZh,
					URL: addr, Tag: tag, Quiet: !prefs.NotifyDoneSound, Kind: "done",
				}
				who.applyTo(&note)
			}
			// (The last look, after all that is read on the host: meanwhile at
			// work again, waiting, or looked at — none goes. review r2a-8, r2b-4.)
			if !still() || s.paneWatched(sess.ID, tr.Pane.ID) || !s.claimDoneNotifyRound(sess.ID, tr.Pane.ID, watcherID, round, roundStart) {
				if s.paneWatched(sess.ID, tr.Pane.ID) {
					s.waitAlerts.resetDoneCount(tag)
				}
				return
			}
			if out := s.sendHerdrAgentNote(context.Background(), sess.ID, sess.OwnerID, note, true); out == notify.SendDropped {
				s.releaseDoneNotifyRound(sess.ID, tr.Pane.ID, watcherID, round, roundStart)
			} else if doneCountN > 0 {
				muxKind, muxName := sess.MuxSnapshot()
				tmuxSock, tmuxPID, tmuxSID := tmuxAlertIdentity(sess)
				s.waitAlerts.commitDoneSent(tag, sess.ID, doneCountN, &waitAlert{
					tag:             tag,
					user:            sess.OwnerID,
					session:         sess.ID,
					pane:            tr.Pane.ID,
					hostID:          sess.HostID,
					mux:             muxKind,
					muxSession:      muxName,
					tmuxSock:        tmuxSock,
					tmuxPID:         tmuxPID,
					tmuxSID:         tmuxSID,
					subagent:        isSub,
					agentInstanceID: s.currentPaneInstanceID(sess, tr.Pane.ID),
					taskEn:          who.taskEn,
					taskZh:          who.taskZh,
					ctxEn:           who.ctxEn,
					ctxZh:           who.ctxZh,
					host:            who.host,
					agentEn:         who.agentEn,
					agentZh:         who.agentZh,
					parentEn:        who.parentEn,
					parentZh:        who.parentZh,
				})
			}
		}()
		return
	}
}

// probeTmuxClaudeCompactAsync runs a live Claude JSONL log-tail check in the
// background for tmux panes whose completion notification path returned early
// (notifier nil, notifications disabled by prefs, pane watched, or blocked->done
// without an active wait alert), so compact-only rounds still suppress
// StatusDone back to StatusIdle via maySuppressDone.
func (s *Server) probeTmuxClaudeCompactAsync(sess *term.Session, tr herdr.Transition, round int64) {
	if s == nil || sess == nil || sess.CurrentPersistence() != store.PersistTmux || sess.Client() == nil || !isClaudeAgent(tr.Pane.Agent) || round <= 0 {
		return
	}
	if tr.To != herdr.StatusDone || (tr.From != herdr.StatusWorking && tr.From != herdr.StatusBlocked) {
		return
	}
	if s.isPaneDoneSuppressed(sess.ID, tr.Pane.ID, round) {
		return
	}
	s.notifyWg.Add(1)
	go func() {
		defer s.notifyWg.Done()
		if !sessRunning(sess) {
			return
		}
		outcome := s.claudeTmuxTurnOutcomeForPane(sess, tr.Pane, round, false)
		if outcome.compactOnly {
			s.maySuppressDone(sess.ID, tr.Pane.ID, round, outcome.compactEv)
		}
	}()
}

func doneReasonFromSaid(rawSaid, title, agent string) string {
	said := plainWords(rawSaid)
	if said == "" && titleSays(title, agent) {
		said = clipWords(maskSecrets(title), alertReasonMax)
	}
	return said
}

// doneDetailFromSaid produces the ~160-rune plain-text summary of an agent's
// last assistant reply for rich in-page alert cards: masks secrets and strips
// Markdown on the complete text BEFORE clipping, and falls back to a meaningful
// terminal title.
func doneDetailFromSaid(rawSaid, title, agent string) string {
	said := maskSecrets(rawSaid)
	said = stripMarkdown(said)
	said = maskSecrets(normalizeSpace(said))
	if said != "" {
		return clipWords(said, inPageDetailMax)
	}
	if titleSays(title, agent) {
		return clipWords(maskSecrets(normalizeSpace(title)), inPageDetailMax)
	}
	return ""
}

func canonicalAgentKind(agent string) string {
	switch {
	case isClaudeAgent(agent):
		return "claude"
	case isCodexAgent(agent):
		return "codex"
	case isOpenCodeAgent(agent):
		return "opencode"
	case isAgyAgent(agent):
		return "agy"
	case isDevinAgent(agent):
		return "devin"
	case isPiAgent(agent):
		return "pi"
	default:
		return strings.ToLower(strings.TrimSpace(agent))
	}
}

func parseConvoEntryTime(ts string) (time.Time, bool) {
	ts = strings.TrimSpace(ts)
	if ts == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
	} {
		if t, err := time.Parse(layout, ts); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// lastConvoAssistantReply peeks the already-parsed in-memory conversation
// state for pane (never issuing SSH reads) and returns the text of the latest
// assistant reply since the last user message, or "" when unavailable.
//
// Fallback is strictly gated on:
//  1. matching canonical agent type (pane.Agent vs cached st.agent),
//  2. non-empty matching session ID (paneSID vs cached st.sid; never falls back
//     when either session ID is missing),
//  3. a valid entry timestamp at or after roundStart (adjusted by host clock
//     offset when known).
//
// Scans backwards from the parser's tail without copying the full history.
func (s *Server) lastConvoAssistantReply(sessionID string, pane herdr.Pane, roundStart time.Time) string {
	if s == nil || sessionID == "" || pane.ID == "" || roundStart.IsZero() {
		return ""
	}
	paneAgent := canonicalAgentKind(pane.Agent)
	paneSID := strings.TrimSpace(agentSession(pane))
	if paneAgent == "claude" || paneAgent == "agy" {
		if info := s.paneClaudeSessionByID(sessionID, pane); info.Current != "" {
			paneSID = info.Current
		}
	}
	if paneAgent == "" || paneSID == "" {
		return ""
	}
	st := s.convos.peek(sessionID + "\x00" + pane.ID)
	if st == nil {
		return ""
	}
	st.mu.Lock()
	var reply convo.AssistantReply
	var ok bool
	if st.parser != nil && st.reason == "" && !st.sub &&
		canonicalAgentKind(st.agent) == paneAgent &&
		st.sid != "" && strings.EqualFold(paneSID, strings.TrimSpace(st.sid)) {
		reply, ok = convo.LastAssistantReply(st.parser)
	}
	st.mu.Unlock()
	if !ok || strings.TrimSpace(reply.Text) == "" {
		return ""
	}
	entryAt, validTime := parseConvoEntryTime(reply.Time)
	if !validTime {
		return ""
	}
	if lt := s.herdrSocks.lineageOf(sessionID); lt != nil {
		if off, known := lt.clockOffset(); known {
			entryAt = entryAt.Add(-time.Duration(off) * time.Millisecond)
		}
	}
	if entryAt.Before(roundStart) {
		return ""
	}
	return reply.Text
}

var (
	mdFenceRe      = regexp.MustCompile("(?m)```[a-zA-Z0-9_.+-]*")
	mdImageRe      = regexp.MustCompile(`!\[([^\]]*)\]\([^)]*\)`)
	mdLinkRe       = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	mdHeadingRe    = regexp.MustCompile(`(?m)(?:^|\s)#{1,6}\s+`)
	mdBlockquoteRe = regexp.MustCompile(`(?m)^\s*>\s*`)
	mdHRRe         = regexp.MustCompile(`(?m)^\s*([-*_]){3,}\s*$`)
	mdListRe       = regexp.MustCompile(`(?m)(?:^|\s)(?:[-*+]|\d+\.)\s+`)
	mdStrongRe     = regexp.MustCompile(`\*\*|__|~~|` + "`+")
	mdItalicStarRe = regexp.MustCompile(`(^|[\s(\[{"'（【「])\*([^\s*][^*]*?[^\s*]|[^\s*])\*($|[\s.,;:!?)\]}"'）。，！？；：])`)
)

// stripMarkdown strips common Markdown formatting (fenced code markers,
// images, links, headings, blockquotes, list bullets, bold/italic/code marks)
// while keeping readable prose text. Works on both raw multiline Markdown and
// already whitespace-flattened strings.
func stripMarkdown(s string) string {
	s = mdFenceRe.ReplaceAllString(s, " ")
	s = mdImageRe.ReplaceAllString(s, "$1")
	s = mdLinkRe.ReplaceAllString(s, "$1")
	s = mdHRRe.ReplaceAllString(s, " ")
	s = mdBlockquoteRe.ReplaceAllString(s, "")
	s = mdHeadingRe.ReplaceAllString(s, " ")
	s = mdListRe.ReplaceAllString(s, " ")
	s = mdStrongRe.ReplaceAllString(s, "")
	s = mdItalicStarRe.ReplaceAllString(s, "$1$2$3")
	return s
}

const doneSaidMax = 120

var mdMarks = regexp.MustCompile("(\\*\\*|__|`+|^#{1,6}\\s+|(^|\\s)[-*+]\\s+|(^|\\s)\\d+\\.\\s+|\\[([^\\]]*)\\]\\([^)]*\\))")

// plainWords: an answer as a line of an alert — masks secrets and strips
// Markdown's marks (a link keeps its words) on the complete text before
// cutting at a sentence's end where one falls early enough.
func plainWords(s string) string {
	s = maskSecrets(s)
	s = mdMarks.ReplaceAllStringFunc(s, func(m string) string {
		if sub := mdMarks.FindStringSubmatch(m); sub != nil && sub[4] != "" {
			return sub[4]
		}
		if strings.TrimSpace(m) != m && (strings.HasPrefix(m, " ") || strings.HasPrefix(m, "\t")) {
			return " "
		}
		return ""
	})
	s = maskSecrets(strings.Join(strings.Fields(s), " "))
	r := []rune(s)
	if len(r) <= doneSaidMax {
		return s
	}
	// (Its first sentence, where it ends in the first two thirds; else cut, with an ellipsis.)
	for i, c := range r[:doneSaidMax] {
		if i >= doneSaidMax/3 && strings.ContainsRune("。！？.!?；;", c) {
			return string(r[:i+1])
		}
	}
	return string(r[:doneSaidMax-1]) + "…"
}

// An alert goes to a phone's lock screen: what may be a secret in the
// agent's words is left out by its shape (11-14, ai-81's catch: an answer
// with a login link's key). A bare address keeps its host and path, not
// its query, fragment or user; a run of 24 or more letters and digits
// mixed (a key, a token, a long hash) goes; "password=…", "token: …"
// keep their name only.
var (
	bareURL   = regexp.MustCompile(`(?i)\b(https?|wss?)://[^\s<>"'()\[\]]+`)
	tokenLike = regexp.MustCompile(`[A-Za-z0-9_\-]{20,}`)
	// (By a name only where it is set — "token=…", "token: …" — or a bearer's:
	// "2M token 左右" is a count of the model's, not a key.)
	namedSet = regexp.MustCompile(`(?i)\b(password|passwd|pwd|passphrase|token|secret|api[_-]?key|access[_-]?key|private[_-]?key|authorization)(\s*[:=]\s*)(?:(?:bearer|basic|token)\s+)?("[^"]*"|'[^']*'|\S+)|\b(bearer)(\s+)(\S+)`)
)

func maskSecrets(s string) string {
	s = redactPermLaunchTokens(s)
	s = bareURL.ReplaceAllStringFunc(s, func(u string) string {
		scheme, rest, _ := strings.Cut(u, "://")
		if at := strings.LastIndex(strings.SplitN(rest, "/", 2)[0], "@"); at >= 0 {
			rest = rest[at+1:]
		}
		if i := strings.IndexAny(rest, "?#"); i >= 0 {
			rest = rest[:i] + "…"
		}
		return scheme + "://" + rest
	})
	s = namedSet.ReplaceAllString(s, "$1$2$4$5…")
	// (A key has a long run of its own, letters and digits mixed: a part of
	// 20 or more between its "-" and "_". Not a version, a UUID, a short
	// hash, a long word or number: their parts are short, or of one kind.)
	return tokenLike.ReplaceAllStringFunc(s, func(t string) string {
		for _, part := range strings.FieldsFunc(t, func(r rune) bool { return r == '-' || r == '_' }) {
			if len(part) >= 20 && strings.ContainsAny(part, "0123456789") && strings.IndexFunc(part, func(r rune) bool { return (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') }) >= 0 {
				return "…"
			}
		}
		return t
	})
}

// titleSays: a terminal title worth an alert's line — not empty, not the
// program's own name, not a word or two of it ("AI", "claude").
func titleSays(title, program string) bool {
	t := strings.TrimSpace(title)
	if len([]rune(t)) < 6 {
		return false
	}
	if strings.EqualFold(t, program) || strings.EqualFold(t, "Claude Code") || strings.EqualFold(t, "Antigravity") || strings.EqualFold(t, "Antigravity CLI") {
		return false
	}
	// (A command line — "agy --model gemini-4-neon-high --mode auto", the
	// title a program left as it began — says nothing of what it did: 11-26.
	// Told by its first word, the program's: "修复 --help 输出格式" is words.)
	first := strings.ToLower(path.Base(strings.Fields(t)[0]))
	switch first {
	case strings.ToLower(program), "agy", "claude", "codex", "opencode", "gemini", "devin", "pi":
		return false
	}
	return true
}

// agentProgram: the program's name as people call it, and in Chinese.
func agentProgram(a string) (string, string) {
	switch strings.ToLower(a) {
	case "":
		return "terminal", "终端"
	case "claude":
		return "Claude Code", "Claude Code"
	case "codex":
		return "Codex", "Codex"
	case "opencode":
		return "OpenCode", "OpenCode"
	case "gemini":
		return "Gemini CLI", "Gemini CLI"
	case "agy", "antigravity":
		return "Antigravity CLI", "Antigravity CLI"
	case "devin", "devin-cli":
		return "Devin", "Devin"
	case "pi", "pi-coding-agent":
		return "pi", "pi"
	}
	return a, a
}

// bgAwait: what a Claude pane left running at the end of the turn of
// round, as soon as it is known (bgWait at most); bgNone for one not read
// for, bgMoved for another round's.
func (s *Server) bgAwait(session, pane string, round int64) string {
	p := s.herdrSocks.bgOf(session)
	if p == nil {
		return bgNone
	}
	ctx, cancel := context.WithTimeout(context.Background(), bgWait)
	defer cancel()
	return p.await(ctx, pane, round)
}

func (s *Server) bgRunningCount(session, pane string, round int64) int {
	p := s.herdrSocks.bgOf(session)
	if p == nil {
		return 0
	}
	return p.runningCount(pane, round)
}

// bgRunningSummary returns whether background tasks are still running for pane
// in round and their combined count (subagents from bgProber + background
// commands / CLI subagents from the active cmdProber).
func (s *Server) bgRunningSummary(sess *term.Session, pane herdr.Pane, round int64, bgState string) (running bool, count int) {
	if bgState == bgRunning {
		running = true
		count += s.bgRunningCount(sess.ID, pane.ID, round)
	}
	var cp *cmdProber
	if sess.CurrentPersistence() == store.PersistTmux {
		if v, ok := s.tmuxCmds.Load(sess.ID); ok {
			cp = v.(*cmdProber)
		}
	} else {
		cp = s.herdrSocks.cmdsOf(sess.ID)
	}
	if cp != nil {
		sid := s.bgSession(sess, pane.ID, agentSession(pane))
		cmds, cliSubs := cp.runningTaskCounts(pane.ID, sid)
		if cmds+cliSubs > 0 {
			running = true
			count += cmds + cliSubs
		}
	}
	return running, count
}

func bgStillRunningNote(n int) (en, zh string) {
	if n == 1 {
		return "1 background task still running", "还有 1 个后台任务在运行"
	}
	if n > 1 {
		return fmt.Sprintf("%d background tasks still running", n), fmt.Sprintf("还有 %d 个后台任务在运行", n)
	}
	return "Background tasks still running", "还有后台任务在运行"
}

func appendBgRunningLines(en, zh string, bgCount int) (string, string) {
	bgEn, bgZh := bgStillRunningNote(bgCount)
	if en != "" {
		en += "\n" + bgEn
	} else {
		en = bgEn
	}
	if zh != "" {
		zh += "\n" + bgZh
	} else {
		zh = bgZh
	}
	return en, zh
}

// replaceAlert replaces an alert, unless the agent waits again meanwhile.
// It returns true when the replacement was sent or held for summary, and false
// when skipped or dropped.
func (s *Server) replaceAlert(user int64, al *waitAlert, note notify.Note, recordDedup bool) bool {
	sent := false
	s.waitAlerts.sendReplacement(al.tag, func() bool {
		out := s.sendHerdrAgentNote(context.Background(), al.session, user, note, recordDedup)
		sent = out == notify.SendSent || out == notify.SendHeld
		return sent
	})
	return sent
}

// endSessionAlerts cleans up all wait state for a session that ended and
// replaces any already-sent "needs you" alerts.
func (s *Server) endSessionAlerts(sess *term.Session) {
	s.forgetHerdrAgentAlert(sess.ID)
	ended := s.waitAlerts.endSession(sess.ID)
	if s.notifier == nil && getSendAlertHook() == nil {
		return
	}
	for _, al := range ended {
		taskEn, taskZh := al.taskEn, al.taskZh
		if taskEn == "" {
			taskEn, taskZh = sess.HostName, sess.HostName
		}
		tEn, tZh, bEn, bZh := alertText(alertSessionEnded, false, taskEn, taskZh, "", "", al.ctxEn, al.ctxZh)
		note := notify.Note{Title: tEn, TitleZh: tZh, Body: bEn, BodyZh: bZh, URL: "/", Tag: al.tag, Quiet: true, Replace: true, Kind: "session_ended"}
		s.replaceAlert(sess.OwnerID, al, note, false)
	}
}

// tmuxAlertIdentity returns the tmux server/session identity fields used to
// disambiguate same-name tmux sessions on different sockets/servers in deep links.
func tmuxAlertIdentity(sess *term.Session) (sock, pid, sid string) {
	if sess == nil || sess.CurrentPersistence() != store.PersistTmux {
		return "", "", ""
	}
	pid, sockPath := sess.CurrentTmuxServerIdentity()
	sock = sockPath
	if sock == "" {
		sock = sess.CurrentTmuxSocket()
	}
	sid = sess.CurrentTmuxSessionID()
	return sock, pid, sid
}

// agentAddress: where an alert about an agent opens (the agents page,
// at it). Prefer agentAddressForSession when a live session is available so
// the link also carries stable session identity (host, mux, mux_session, and
// for tmux: tmux_sock, tmux_pid, tmux_sid).
func agentAddress(session, pane string) string {
	return agentAddressWithIdentity(session, pane, 0, "", "", "", "", "")
}

func agentAddressForSession(sess *term.Session, pane string) string {
	if sess == nil {
		return "/agents"
	}
	mux, muxSession := sess.MuxSnapshot()
	tmuxSock, tmuxPID, tmuxSID := tmuxAlertIdentity(sess)
	return agentAddressWithIdentity(sess.ID, pane, sess.HostID, mux, muxSession, tmuxSock, tmuxPID, tmuxSID)
}

func agentAddressForAlert(al *waitAlert) string {
	if al == nil || al.session == "" {
		return "/agents"
	}
	return agentAddressWithIdentity(al.session, al.pane, al.hostID, al.mux, al.muxSession, al.tmuxSock, al.tmuxPID, al.tmuxSID)
}

func agentAddressWithIdentity(session, pane string, hostID int64, mux, muxSession, tmuxSock, tmuxPID, tmuxSID string) string {
	out := "/agents?s=" + url.QueryEscape(session) + "&pane=" + url.QueryEscape(pane)
	if hostID > 0 && (mux == store.PersistHerdr || mux == store.PersistTmux) {
		var name string
		if mux == store.PersistHerdr {
			name = strings.TrimSpace(muxSession)
			if name == "" {
				name = "default"
			}
		} else {
			// Tmux session names may validly contain leading/trailing or only spaces: never trim.
			name = muxSession
		}
		if mux == store.PersistHerdr || name != "" {
			out += "&host=" + strconv.FormatInt(hostID, 10) + "&mux=" + url.QueryEscape(mux)
			if name != "" {
				out += "&mux_session=" + url.QueryEscape(name)
			}
			if mux == store.PersistTmux {
				if tmuxSock != "" {
					out += "&tmux_sock=" + url.QueryEscape(tmuxSock)
				}
				if tmuxPID != "" {
					out += "&tmux_pid=" + url.QueryEscape(tmuxPID)
				}
				if tmuxSID != "" {
					out += "&tmux_sid=" + url.QueryEscape(tmuxSID)
				}
			}
		}
	}
	return out
}

// alertWaiting sends an actionable wait notification after reading the pane's
// log/screen. When no concrete question is found, it waits and re-reads at 3s
// and 6s (confirm wait) before falling back to "Waiting for you". Subagents
// wait subagentNotifyDelay (30s) from the start of the wait (re-arming from
// the latest real input or screen digest change if either changed before the
// timer fires).
func (s *Server) alertWaiting(sess *term.Session, h *store.Host, tr herdr.Transition, wait uint64, tag string) {
	waitStart := time.Now()
	timing := readNotifyTiming()
	doneCh := s.waitAlerts.doneCh(tag, wait)
	finishedCh := sess.Finished()
	sleepWait := func(d time.Duration) bool {
		if d <= 0 {
			return s.waitAlerts.current(tag, wait) && sessRunning(sess)
		}
		tm := time.NewTimer(d)
		defer tm.Stop()
		select {
		case <-tm.C:
			return s.waitAlerts.current(tag, wait) && sessRunning(sess)
		case <-doneCh:
			return false
		case <-finishedCh:
			return false
		}
	}
	// waitSubagentDelay records initial (t0, d0) and arms a single timer for
	// t0 + delay. When it fires, it re-reads the screen (d1) and
	// lastInput: if status left waiting it aborts; if lastInput > t0 or d1 != d0
	// it re-arms from the latest change time with d0 = d1; otherwise it returns
	// true to send the alert.
	waitSubagentDelay := func(t0 time.Time, delay time.Duration) bool {
		if delay <= 0 {
			return s.waitAlerts.current(tag, wait) && !s.paneWatched(sess.ID, tr.Pane.ID) && sessRunning(sess)
		}
		text0, d0, hasD0 := s.readPaneScreenFor(sess, tr.Pane.ID, isAgyAgent(tr.Pane.Agent) || s.isAgyHerdrPane(sess.ID, tr.Pane.ID))
		if !s.waitAlerts.current(tag, wait) || !sessRunning(sess) {
			return false
		}
		if hasD0 {
			w0 := waitQuestionFor(tr.Pane.Agent, text0)
			if w0.kind == waitKindUnknown {
				if logAsk, hasLog := s.pendingLogAsk(sess.ID, tr.Pane); hasLog {
					w0 = logAsk
				}
			}
			s.setPaneWaitKindSummary(sess.ID, tr.Pane.ID, w0.kind, waitAskSummaryText(w0, tr.Pane.Agent))
		}
		if s.paneWatched(sess.ID, tr.Pane.ID) {
			return false
		}
		if li := s.waitAlerts.lastInputAt(tag); li.After(t0) {
			t0 = li
		}
		for {
			if rem := time.Until(t0.Add(delay)); rem > 0 {
				if !sleepWait(rem) {
					return false
				}
			}
			if !s.waitAlerts.current(tag, wait) || s.paneWatched(sess.ID, tr.Pane.ID) || !sessRunning(sess) {
				return false
			}
			now := time.Now()
			_, d1, hasD1 := s.readPaneScreenFor(sess, tr.Pane.ID, isAgyAgent(tr.Pane.Agent) || s.isAgyHerdrPane(sess.ID, tr.Pane.ID))
			if !s.waitAlerts.current(tag, wait) || s.paneWatched(sess.ID, tr.Pane.ID) || !sessRunning(sess) {
				return false
			}
			li := s.waitAlerts.lastInputAt(tag)
			inputChanged := li.After(t0)
			screenChanged := hasD0 && hasD1 && d0 != "" && d1 != "" && d1 != d0
			if inputChanged || screenChanged {
				newT0 := t0
				if inputChanged && li.After(newT0) {
					newT0 = li
				}
				if screenChanged && now.After(newT0) {
					newT0 = now
				}
				if !newT0.After(t0) {
					newT0 = now
				}
				t0 = newT0
				if hasD1 && d1 != "" {
					d0, hasD0 = d1, true
				}
				continue
			}
			return true
		}
	}

	if !sleepWait(timing.screenDelay) {
		return
	}
	if !s.waitAlerts.current(tag, wait) || !sessRunning(sess) {
		return
	}

	parentPane, isSub := s.paneParent(sess.ID, tr.Pane.ID)
	prefs, ok := s.canSendNeedsAlert(sess.OwnerID, isSub, s.paneWatched(sess.ID, tr.Pane.ID))
	if !ok {
		return
	}
	var (
		w         waitAsk
		digest    string
		rawScreen string
	)
	subDelay := timing.subagentDelay(prefs.NotifySubagentDelay)
	if isSub && subDelay > 0 {
		if !waitSubagentDelay(waitStart, subDelay) {
			return
		}
		parentPane, isSub = s.paneParent(sess.ID, tr.Pane.ID)
		w, digest, rawScreen = s.readWaitAskScreen(sess, tr.Pane)
		if s.waitAlerts.current(tag, wait) {
			s.setPaneWaitKindSummary(sess.ID, tr.Pane.ID, w.kind, waitAskSummaryText(w, tr.Pane.Agent))
		}
	} else {
		w, digest, rawScreen = s.readWaitAskScreen(sess, tr.Pane)
		if s.waitAlerts.current(tag, wait) {
			s.setPaneWaitKindSummary(sess.ID, tr.Pane.ID, w.kind, waitAskSummaryText(w, tr.Pane.Agent))
		}
		if w.kind == waitKindUnknown {
			for _, d := range timing.confirmDelays {
				if !sleepWait(d) {
					return
				}
				if !s.waitAlerts.current(tag, wait) || s.paneWatched(sess.ID, tr.Pane.ID) || !sessRunning(sess) {
					return
				}
				// Re-check lineage in case this pane was confirmed as a subagent meanwhile.
				if !isSub {
					if p, sub := s.paneParent(sess.ID, tr.Pane.ID); sub {
						parentPane, isSub = p, true
						var ok bool
						prefs, ok = s.canSendNeedsAlert(sess.OwnerID, true, false)
						if !ok {
							return
						}
						subDelay = timing.subagentDelay(prefs.NotifySubagentDelay)
						if subDelay > 0 {
							if !waitSubagentDelay(waitStart, subDelay) {
								return
							}
							parentPane, isSub = s.paneParent(sess.ID, tr.Pane.ID)
							w, digest, rawScreen = s.readWaitAskScreen(sess, tr.Pane)
							if s.waitAlerts.current(tag, wait) {
								s.setPaneWaitKind(sess.ID, tr.Pane.ID, w.kind)
							}
							break
						}
					}
				}
				w, digest, rawScreen = s.readWaitAskScreen(sess, tr.Pane)
				if s.waitAlerts.current(tag, wait) {
					s.setPaneWaitKind(sess.ID, tr.Pane.ID, w.kind)
				}
				if w.kind != waitKindUnknown {
					break
				}
			}
		}
	}

	// Looked at, settings changed, or session ended meanwhile: no alert.
	if !s.waitAlerts.current(tag, wait) || !sessRunning(sess) {
		return
	}
	if _, ok := s.canSendNeedsAlert(sess.OwnerID, isSub, s.paneWatched(sess.ID, tr.Pane.ID)); !ok {
		return
	}

	who := s.alertWhoDetail(sess, h, tr, parentPane)
	termID, stateSeq := tr.Pane.TerminalID, tr.Pane.StateSeq
	alAgentSession := strings.TrimSpace(agentSession(tr.Pane))
	if hp, ok := s.herdrSocks.paneOf(sess.ID, tr.Pane.ID); ok {
		if hp.TerminalID != "" {
			termID = hp.TerminalID
		}
		if hp.StateSeq > 0 {
			stateSeq = hp.StateSeq
		}
		if alAgentSession == "" {
			alAgentSession = strings.TrimSpace(agentSession(hp))
		}
	}
	muxKind, muxName := sess.MuxSnapshot()
	tmuxSock, tmuxPID, tmuxSID := tmuxAlertIdentity(sess)
	al := &waitAlert{
		tag:          tag,
		wait:         wait,
		user:         sess.OwnerID,
		session:      sess.ID,
		pane:         tr.Pane.ID,
		agentSession: alAgentSession,
		hostID:       sess.HostID,
		mux:          muxKind,
		muxSession:   muxName,
		tmuxSock:     tmuxSock,
		tmuxPID:      tmuxPID,
		tmuxSID:      tmuxSID,
		agent:        tr.Pane.Agent,
		taskEn:       who.taskEn,
		taskZh:       who.taskZh,
		ctxEn:        who.ctxEn,
		ctxZh:        who.ctxZh,
		host:         who.host,
		agentEn:      who.agentEn,
		agentZh:      who.agentZh,
		parentEn:     who.parentEn,
		parentZh:     who.parentZh,
		subagent:     isSub,
		terminalID:   termID,
		stateSeq:     stateSeq,
		round:        s.paneRound(sess.ID, tr.Pane.ID),
		waitRound:    s.paneWaitRound(sess.ID, tr.Pane.ID),
	}
	// Resolve Claude log instance up front so the notification title can use
	// the authoritative command from the session log ONLY after confirming it
	// matches the live screen prompt (preventing title/body mismatch), and so
	// endIfMatch can retract the alert by instanceID once resolved.
	// Push notifications never attach quick-approve buttons or sign answer
	// tokens: truncated commands in notification banners are unsafe to approve
	// blind, so tapping opens the full approval card.
	logTitleDetailEn, logTitleDetailZh := "", ""
	if digest != "" && tr.Pane.Agent == "claude" && rawScreen != "" {
		if match, logPath, sem := s.resolveHerdrAlertInstance(context.Background(), sess, tr.Pane, rawScreen); match.Status == convo.InstanceOK && match.ID != "" {
			if kind, primary, _ := convo.ClaudeToolInputDisplay(match.ToolName, match.ToolInput); kind == "run" && primary != "" {
				logTitleDetailEn, logTitleDetailZh = primary, primary
			}
			al.instanceID = match.ID
			if sem != nil {
				al.promptKind = string(sem.Kind)
				al.promptTool = sem.ToolName
			}
			al.logPath = logPath
			// Item 15: agentSession MUST come from the exact same authoritative
			// source as instanceID. When resolved from a Claude session log,
			// bind al.agentSession to that log's UUID (overriding stale herdr
			// cache); if consistency cannot be proven, clear al.agentSession so
			// receipt auto-retraction is disabled (fail closed).
			if logPath != "" {
				base := logPath[strings.LastIndexByte(logPath, '/')+1:]
				if sid := strings.TrimSuffix(base, ".jsonl"); convoUUID.MatchString(sid) {
					al.agentSession = sid
				} else {
					al.agentSession = ""
				}
			} else {
				al.agentSession = ""
			}
		}
	}
	// Only fall back to cached pendingLogAsk when no live screen command was read.
	if logTitleDetailEn == "" && rawScreen == "" {
		if logAsk, ok := s.pendingLogAsk(sess.ID, tr.Pane); ok {
			if w.kind == waitKindApprove && logAsk.command != "" {
				logTitleDetailEn, logTitleDetailZh = logAsk.command, logAsk.command
			} else if w.kind == waitKindQuestion && (logAsk.questionTitle != "" || logAsk.question != "" || logAsk.questionZh != "") {
				if logAsk.questionTitle != "" {
					logTitleDetailEn, logTitleDetailZh = logAsk.questionTitle, logAsk.questionTitle
				} else {
					logTitleDetailEn, logTitleDetailZh = logAsk.question, logAsk.questionZh
				}
			}
		}
	}
	rawEn, rawZh := w.reasonFor(tr.Pane.Agent)
	tEn, tZh, bEn, bZh := alertText(w.kind.alertKind(), isSub, who.taskEn, who.taskZh, rawEn, rawZh, who.ctxEn, who.ctxZh)
	titleDetailEn, titleDetailZh := logTitleDetailEn, logTitleDetailZh
	if titleDetailEn == "" && titleDetailZh == "" {
		switch w.kind {
		case waitKindApprove:
			titleDetailEn, titleDetailZh = w.command, w.command
		case waitKindQuestion:
			if w.questionTitle != "" {
				titleDetailEn, titleDetailZh = w.questionTitle, w.questionTitle
			} else {
				titleDetailEn, titleDetailZh = w.question, w.questionZh
			}
		}
	}
	tEn, tZh = formatWaitingAlertTitle(w.kind.alertKind(), isSub, who.taskEn, who.taskZh, titleDetailEn, titleDetailZh, tEn, tZh)
	approvalCountKey := ""
	approvalCountN := 0
	if w.kind == waitKindApprove {
		approvalCountKey = tag
		approvalCountN = s.waitAlerts.peekNextApprovalCount(approvalCountKey)
		tEn, tZh = appendApprovalCountSuffix(tEn, tZh, approvalCountN)
	}
	note := notify.Note{
		Title:       tEn,
		TitleZh:     tZh,
		Body:        bEn,
		BodyZh:      bZh,
		Detail:      inPageDetailLine(rawEn),
		DetailZh:    inPageDetailLine(rawZh),
		SummaryKind: notify.SummaryNeeds,
		Subagent:    isSub,
		URL:         agentAddressForSession(sess, tr.Pane.ID),
		Tag:         tag,
		Distinct:    true, // (another wait than the last alert of this pane)
		Quiet:       false,
		Kind:        "needs",
	}
	who.applyTo(&note)
	// Push notifications no longer carry quick-approve action buttons or answer
	// tokens; users tap the notification to review the full approval card.
	if s.waitAlerts.send(al, func() bool {
		out := s.sendHerdrAgentNote(context.Background(), sess.ID, sess.OwnerID, note, true)
		return out == notify.SendSent || out == notify.SendHeld
	}) && approvalCountKey != "" {
		s.waitAlerts.commitApprovalCount(approvalCountKey, sess.ID, approvalCountN)
	}
}

func (s *Server) userHasActiveLogin(userID int64) bool {
	if s == nil || s.auth == nil || userID <= 0 {
		return true
	}
	// In unit tests that inject sendAlertHook without creating login rows,
	// explicit logouts cancel pending done waits directly via cancelUserDoneWaits;
	// in production (real notifier / webhooks), always re-check HasLogin so
	// expired logins also suppress deferred done alerts.
	if getSendAlertHook() != nil {
		return true
	}
	lctx, lcancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer lcancel()
	ok, err := s.auth.HasLogin(lctx, userID)
	return err == nil && ok
}

// readWaitAsk reads what a waiting agent is asking.
// If the live screen shows a question/command and numbered menu, use ONLY the
// screen's question, menu, and digest (never merging cached log questions with
// screen menus). Otherwise, if the in-memory conversation log has a pending
// AskUserQuestion/ExitPlanMode, return it as body text only (no buttons, no
// digest).
func (s *Server) readWaitAsk(sess *term.Session, pane herdr.Pane) (waitAsk, string) {
	w, digest, _ := s.readWaitAskScreen(sess, pane)
	return w, digest
}

func (s *Server) readWaitAskScreen(sess *term.Session, pane herdr.Pane) (waitAsk, string, string) {
	if text, digest, ok := s.readPaneScreenFor(sess, pane.ID, isAgyAgent(pane.Agent) || s.isAgyHerdrPane(sess.ID, pane.ID)); ok {
		scrAsk := waitQuestionFor(pane.Agent, text)
		if scrAsk.kind != waitKindUnknown && len(scrAsk.menu) >= 2 && (scrAsk.question != "" || scrAsk.command != "") {
			return scrAsk, digest, text
		}
		if logAsk, hasLog := s.pendingLogAsk(sess.ID, pane); hasLog {
			logAsk.menu = nil
			logAsk.complete = false
			return logAsk, "", ""
		}
		return scrAsk, digest, text
	}
	if logAsk, hasLog := s.pendingLogAsk(sess.ID, pane); hasLog {
		logAsk.menu = nil
		logAsk.complete = false
		return logAsk, "", ""
	}
	return waitAsk{kind: waitKindUnknown}, "", ""
}

func (s *Server) readClaudeLogTailForAlert(ctx context.Context, sess *term.Session, logPath string) ([]byte, bool) {
	notifyTimingMu.RLock()
	hook := alertInstanceLogHook
	notifyTimingMu.RUnlock()
	if hook != nil {
		return hook(sess, logPath)
	}
	return s.readClaudeInstanceLogTail(ctx, sess, logPath)
}

func (s *Server) resolveHerdrAlertInstance(ctx context.Context, sess *term.Session, pane herdr.Pane, screenText string) (convo.ClaudeInstanceMatch, string, *convo.PromptSemantic) {
	if s == nil || sess == nil || pane.Agent != "claude" {
		return convo.ClaudeInstanceMatch{Status: convo.InstanceNotFound}, "", nil
	}
	logPath, conflict := s.resolveClaudeLogForPane(sess, sess.ID, pane)
	if conflict != "" || logPath == "" {
		return convo.ClaudeInstanceMatch{Status: convo.InstanceLogUnreadable}, "", nil
	}
	raw, ok := s.readClaudeLogTailForAlert(ctx, sess, logPath)
	if !ok {
		return convo.ClaudeInstanceMatch{Status: convo.InstanceLogUnreadable}, logPath, nil
	}
	fullFromStart := len(raw) < claudeInstanceTailBytes
	match, rd, turnComplete := convo.ResolveClaudeCallV2WithMeta(raw, screenText, "", fullFromStart)
	if !turnComplete && !fullFromStart {
		if expRaw, expOK := s.readClaudeLogTailBytesForAlert(ctx, sess, logPath, v2ExpandedLogTailBytes); expOK {
			expFull := len(expRaw) < v2ExpandedLogTailBytes
			match, rd, _ = convo.ResolveClaudeCallV2WithMeta(expRaw, screenText, "", expFull)
		}
	}
	return match, logPath, rd.Semantic
}

// tmuxReadPaneScreenCommand verifies pane belongs to sessionID (and bound
// serverPID/socketPath when known) and captures its visible screen (read-only),
// re-verifying ownership after capture so a mid-capture move leaks no screen bytes.
// Fixed script; validated arguments are passed as shell-quoted positional arguments.
func tmuxReadPaneScreenCommand(sessionID, serverPID, socketPath, pane string) string {
	id := sanitizeTmuxTarget(tmuxTargetID{SessionID: sessionID, ServerPID: serverPID, SocketPath: socketPath})
	script := `PATH="$HOME/.local/bin:$HOME/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"
sidwant=$1 pidwant=$2 tsock=$3 pane=$4
` + tmuxCheckPaneSh + `f=
trap 'rm -f "$f"' EXIT
trap 'exit 4' HUP INT TERM
f=$(mktemp) || exit 4
check_tmux_pane || exit 22
tcmd capture-pane -p -t "$pane" >"$f" 2>/dev/null 9>&- || exit 1
check_tmux_pane || exit 22
cat "$f"`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(id.SessionID) + " " + sshx.QuoteShell(id.ServerPID) + " " + sshx.QuoteShell(id.SocketPath) + " " + sshx.QuoteShell(pane)
}

// readPaneScreenFor reads a waiting pane's screen via herdr or read-only tmux
// capture-pane (or waitScreenHook in tests). For tmux, digest is returned
// empty so push action buttons (which target herdr) are never attached.
func (s *Server) readPaneScreenFor(sess *term.Session, pane string, agyPane bool) (text, digest string, ok bool) {
	if hook := getWaitScreenHook(); hook != nil {
		return hook(sess, pane)
	}
	if sess.Client() == nil {
		return "", "", false
	}
	if sess.CurrentPersistence() == store.PersistTmux {
		sid := sess.CurrentTmuxSessionID()
		srvPID, sock := sess.CurrentTmuxServerIdentity()
		if sock == "" {
			sock = sess.CurrentTmuxSocket()
		}
		if sid == "" || !tmuxPane.MatchString(pane) {
			return "", "", false
		}
		ctx, cancel := context.WithTimeout(context.Background(), waitScreenTimeout)
		defer cancel()
		res, err := sshx.Exec(ctx, sess.Client(), tmuxReadPaneScreenCommand(sid, srvPID, sock, pane), 256<<10, sshx.ExecOptions{Interactive: false, AwaitSlot: 0})
		if err != nil {
			return "", "", false
		}
		return string(res.Out), "", true
	}
	socket := s.herdrSocks.get(sess.ID)
	if socket == "" {
		return "", "", false
	}
	ctx, cancel := context.WithTimeout(context.Background(), waitScreenTimeout)
	defer cancel()
	c, err := herdr.Dial(ctx, sess.Client(), socket)
	if err != nil {
		return "", "", false
	}
	defer c.Close()
	full, text, digest, _, err := paneScreenFullFor(ctx, c, pane, agyPane)
	if err == nil && agyPane {
		s.noteAgyPane(sess.ID, pane, true)
	}
	if err == nil && !agyPane && !s.isDevinHerdrPane(sess.ID, pane) {
		s.countdowns.remember(digest, []byte(full))
	}
	return text, digest, err == nil
}

// POST /api/alerts/answer
// Push quick-reply buttons were removed because commands in notification banners
// can be truncated and approving blind is unsafe. Always return 410 alert_gone
// so legacy service workers or stale clients fall back to opening the approval card.
func (s *Server) apiAlertAnswer(w http.ResponseWriter, r *http.Request) {
	writeError(w, http.StatusGone, "alert_gone", "push quick-reply is disabled; open the card to answer")
}

// herdrSnapshotPane looks up paneID in a live herdr snapshot, preferring the
// Agents slice (where herdr populates terminal_id and state_change_seq) before
// falling back to Panes.
func herdrSnapshotPane(snap *herdr.Snapshot, paneID string) (herdr.Pane, bool) {
	if snap == nil || paneID == "" {
		return herdr.Pane{}, false
	}
	for _, list := range [][]herdr.Pane{snap.Agents, snap.Panes} {
		for _, p := range list {
			if p.ID == paneID {
				return p, true
			}
		}
	}
	return herdr.Pane{}, false
}

type waitChoice struct{ key, label string }

const (
	waitQuestionMax = 300 // characters of the question in an alert
	waitHintMax     = 40  // characters of a line of key hints
	waitAboveMax    = 12  // lines above a menu looked at for its box
)

// clip shortens s to n characters, the last one an ellipsis.
func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// onTerminalAlert handles bells and OSC 9/777 notifications from programs.
// Plain BEL (empty message) rings in-page only and never sends a push alert;
// OSC 9/777 notifications with a message push when notifyBells is enabled,
// unless suppressed in a herdr session within herdrBellDedupWindow (3s) of an
// agent notification for the same session.
func (s *Server) onTerminalAlert(sess *term.Session, a term.Alert) {
	if s.notifier == nil && getSendAlertHook() == nil {
		return
	}
	msg := strings.TrimSpace(a.Message)
	if msg == "" {
		// Plain BEL: in-page chime only (never pushed).
		return
	}
	info := sess.Info()
	sessName := terminalSessionName(info)
	if s.vis.watched(sess.ID) {
		s.recordNotifySuppression(sess.OwnerID, "needs", "", "viewing")
		return
	}
	if !s.notifyPrefs(sess.OwnerID).NotifyBells {
		s.recordNotifySuppression(sess.OwnerID, "needs", "", "disabled_by_pref")
		return
	}
	isMux := info.Persistence == "herdr" || s.herdrSocks.get(sess.ID) != "" || info.Persistence == "tmux"
	if isMux && s.recentHerdrAgentAlert(sess.ID) {
		s.recordNotifySuppression(sess.OwnerID, "needs", "", "cooldown")
		return
	}
	ctx := ""
	if h := strings.TrimSpace(info.HostName); h != "" && h != sessName {
		ctx = h
	}
	tEn, tZh, bEn, bZh := alertText(alertTerminal, false, sessName, sessName, msg, msg, ctx, ctx)
	tag := "term-" + sess.ID
	if len(sess.ID) > 8 {
		tag = "term-" + sess.ID[:8]
	}
	detail := inPageDetailLine(msg)
	s.sendNote(context.Background(), sess.OwnerID, notify.Note{
		Title:    tEn,
		TitleZh:  tZh,
		Body:     bEn,
		BodyZh:   bZh,
		Task:     clipWords(maskSecrets(normalizeSpace(sessName)), inPageTaskMax),
		TaskZh:   clipWords(maskSecrets(normalizeSpace(sessName)), inPageTaskMax),
		Host:     strings.TrimSpace(maskSecrets(normalizeSpace(info.HostName))),
		Agent:    "Terminal",
		AgentZh:  "终端",
		Detail:   detail,
		DetailZh: detail,
		URL:      "/t/" + sess.ID,
		Tag:      tag,
		Kind:     "needs",
	})
}

// Push API ----------------------------------------------------------------

// maxPushSubscriptionsPerUser caps stored devices; the oldest make way.
var maxPushSubscriptionsPerUser = 10

func (s *Server) apiPushInfo(w http.ResponseWriter, r *http.Request) {
	if s.notifier == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"enabled":                  false,
			"webhook_origins":          []string{},
			"webhook_channels_allowed": map[string]bool{},
		})
		return
	}
	uid := currentUser(r).ID
	subs, err := s.store.PushSubscriptions(r.Context(), uid)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	whConfigured, whChannel, whMaskedURL := s.webhookStatusSummary(r.Context(), uid)
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":                  s.notifier.PushEnabled(),
		"public_key":               s.notifier.PublicKey(),
		"devices":                  subs,
		"webhooks":                 s.notifier.WebhooksEnabled(),
		"webhook_origins":          s.notifier.WebhookAllowedOrigins(),
		"webhook_channels_allowed": s.notifier.WebhookAllowedChannels(),
		"webhook_configured":       whConfigured,
		"webhook_channel":          whChannel,
		"webhook_masked_url":       whMaskedURL,
	})
}

func (s *Server) apiPushSubscribe(w http.ResponseWriter, r *http.Request) {
	if s.notifier == nil {
		writeError(w, http.StatusNotFound, "not_found", "notifications are not available")
		return
	}
	if !s.notifier.PushEnabled() {
		writeError(w, http.StatusServiceUnavailable, "push_unavailable", "Web Push is disabled because the VAPID private key cannot be decrypted; restore the original CORRAL_MASTER_KEY or run `corral reset-vapid`")
		return
	}
	// A PushSubscription's toJSON(); its expirationTime (usually null) is
	// accepted and not used.
	var b struct {
		Endpoint       string   `json:"endpoint"`
		ExpirationTime *float64 `json:"expirationTime"`
		Keys           struct {
			P256dh string `json:"p256dh"`
			Auth   string `json:"auth"`
		} `json:"keys"`
	}
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if err := s.notifier.CheckEndpoint(b.Endpoint); err != nil || len(b.Endpoint) > 2048 ||
		b.Keys.P256dh == "" || b.Keys.Auth == "" || len(b.Keys.P256dh) > 200 || len(b.Keys.Auth) > 100 {
		writeError(w, http.StatusUnprocessableEntity, "push_endpoint", "this browser's push service is not supported")
		return
	}
	ua := r.UserAgent()
	if len(ua) > 200 {
		ua = ua[:200]
	}
	// Bound to this browser login: signing out (or any end of the login)
	// removes it, so a shared or handed-on device stops receiving.
	uid := currentUser(r).ID
	sub := &store.PushSubscription{
		UserID: uid, LoginHash: loginHash(r), Endpoint: b.Endpoint, UserAgent: ua,
	}
	if s.vault != nil {
		sealed, err := notify.SealPushSubscriptionKeys(s.vault, uid, b.Endpoint, b.Keys.P256dh, b.Keys.Auth)
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		sub.KeysCiphertext = sealed.Ciphertext
		sub.KeysWrappedKey = sealed.WrappedKey
		sub.KeysKeyID = sealed.KeyID
	} else {
		sub.P256dh = b.Keys.P256dh
		sub.Auth = b.Keys.Auth
	}
	version, err := s.store.SavePushSubscription(r.Context(), sub, maxPushSubscriptionsPerUser)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	// Notes already on their way to this device for its previous owner stop.
	s.notifier.Rebound(b.Endpoint, version)
	s.reconcileCorraldWatchForUser(currentUser(r).ID)
	s.audit(r, "push.subscribe", "", nil)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) apiPushUnsubscribe(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Endpoint string `json:"endpoint"`
		ID       int64  `json:"id"`
	}
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	u := currentUser(r)
	if b.ID > 0 {
		_ = s.store.DeletePushSubscriptionByID(r.Context(), u.ID, b.ID)
	} else {
		_ = s.store.DeletePushSubscription(r.Context(), u.ID, b.Endpoint)
	}
	s.reconcileCorraldWatchForUser(u.ID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) apiPushTest(w http.ResponseWriter, r *http.Request) {
	if s.notifier == nil {
		writeError(w, http.StatusNotFound, "not_found", "notifications are not available")
		return
	}
	var b struct {
		Target   string `json:"target"`
		Endpoint string `json:"endpoint"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if err := readJSON(r, &b); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
	}
	target := strings.TrimSpace(b.Target)
	switch target {
	case "", notify.TestTargetAll:
		target = notify.TestTargetAll
	case notify.TestTargetWebPush, notify.TestTargetWebhook:
	default:
		writeError(w, http.StatusBadRequest, "bad_request", "invalid test target")
		return
	}
	if !s.notifier.PushEnabled() {
		if target == notify.TestTargetWebPush ||
			(target == notify.TestTargetAll && (!s.notifier.WebhooksEnabled() || !s.notifier.UserHasWebhook(r.Context(), currentUser(r).ID))) {
			writeError(w, http.StatusServiceUnavailable, "push_unavailable", "Web Push is disabled because the VAPID private key cannot be decrypted; restore the original CORRAL_MASTER_KEY or run `corral reset-vapid`")
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	results := s.notifier.SendTest(ctx, currentUser(r).ID, target, strings.TrimSpace(b.Endpoint), notify.Note{
		Title: "Corral", Body: "This is a test notification.", TitleZh: "Corral", BodyZh: "这是一条测试通知。", URL: "/settings",
		Tag: fmt.Sprintf("test-%d", time.Now().Unix()), Kind: "test",
	})
	if results == nil {
		results = []notify.TestDeliveryResult{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"target":  target,
		"results": results,
	})
}
