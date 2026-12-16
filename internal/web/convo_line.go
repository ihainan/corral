package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/sftplite"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/term"
)

// A model of Claude Code's own taken with one line, "/model haiku" and
// Enter, in place of its picker walked with the arrows: no picker to read
// off a screen, and what it took is said by its log, not by the screen.
//
// Measured (Claude Code 2.1.312 and 2.1.321, 2026-11-10): the line switches
// the session at once, opens no picker, writes the settings' "model" (the
// default of new sessions: the word typed, in small letters) within 0.13 s
// and to its log, within 0.35 s, the command and then its answer, the
// answer's parent the command's record:
//
//	<command-name>/model</command-name> … <command-args>haiku</command-args>
//	<local-command-stdout>Set model to `Haiku 5.5` and saved as your default for new sessions</local-command-stdout>
//
// With turns behind it, it may ask "Switch model?" first (as the picker's
// "s" does). A name it does not know is taken all the same and becomes the
// session's model, so only its own four words are ever typed, and only for
// a model its own picker listed for this very process.
//
// The default it saves is put back: convo_line_settle.go.

// lineModels: the words "/model" takes on one line, each tried (out-e14),
// by the picker's name for them.
var lineModels = map[string]string{"Opus": "opus", "Sonnet": "sonnet", "Haiku": "haiku", "Fable": "fable"}

var lineVersioned = regexp.MustCompile(`^[A-Z][a-z]+ \d+(\.\d+)*$`)

// lineWord: the word "/model" takes for a row of the picker, by the row's
// name. The picker names its rows in two ways, both measured:
//
//	"Opus"      with "Opus 5.5 · Best for…" beside it (an API key's; 2.1.312, 2026-11-10)
//	"Opus 5.5"  with "For complex work…" beside it     (a subscription's; 2.1.322, 2026-11-11)
func lineWord(label string) (string, bool) {
	if w, ok := lineModels[label]; ok {
		return w, true
	}
	if lineVersioned.MatchString(label) {
		family, _, _ := strings.Cut(label, " ")
		w, ok := lineModels[family]
		return w, ok
	}
	return "", false
}

// lineNames: of the rows listed, those that may be typed on a line, each
// with the name the log is to say. Two rows of one family — "Opus 5.5" and
// an older Opus, or one whose version is not said: the family's one word
// could mean only one of them, and which is not known here. Neither is.
func lineNames(opts []modelOpt) map[string]string {
	names, rowsOf := map[string]string{}, map[string]int{}
	for _, o := range opts {
		// (Any row of the family, whether or not it could itself be typed:
		// "Opus 5.5 (1M context)" beside "Opus 5.5" makes two.)
		family, _, _ := strings.Cut(o.Label, " ")
		if word, ok := lineModels[family]; ok {
			rowsOf[word]++
		}
	}
	for _, o := range opts {
		if word, name, ok := lineNamed(o); ok && rowsOf[word] == 1 {
			names[o.Label] = name
		}
	}
	return names
}

// lineSame: the name the log said is the one expected — as it says it,
// or with the mark it puts after the account's default ("Opus 5.5
// (default)"). The version is always compared.
func lineSame(said, want string) bool {
	return strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(said), "(default)")) == want
}

// lineNamed: the word for a row, and the name with its version the log is
// to say once it is taken ("Haiku 5.5"); ok false where the row does not
// say a version.
func lineNamed(o modelOpt) (word, name string, ok bool) {
	word, ok = lineWord(o.Label)
	if !ok {
		return "", "", false
	}
	if lineVersioned.MatchString(o.Label) {
		return word, o.Label, true
	}
	name, _, _ = strings.Cut(o.Desc, " · ")
	if name = strings.TrimSpace(name); strings.HasPrefix(name, o.Label+" ") && lineVersioned.MatchString(name) {
		return word, name, true
	}
	return "", "", false
}

// lineOffered: what a process's picker listed, when: its rows as they
// were given to the page, and the name each of lineModels stood for there
// ("Haiku" → "Haiku 5.5").
type lineOffered struct {
	at    time.Time
	names map[string]string
	opts  []modelOpt
}

var lineLists sync.Map // (by lineListKey)

// lineListFor: what a picker listed is gone by for this long — its list
// is the process's own, as it started (kept by the process, lineListKey),
// and that of others of the account reaching the same maker's models the
// same way (lineKinKey): opening the picker to read it again takes
// seconds, and shows in the terminal. A switch that did not go as the
// list said forgets it (forgetOffered): the picker is read again then.
const lineListFor = 12 * time.Hour

// lineListKey names a process of Claude Code of an account on a host
// (settingsAccount) — not by a session of ours: it is the same process
// through another, or once this one is opened again.
func lineListKey(account string, pid, start int64) string {
	return account + "\x00" + strconv.FormatInt(pid, 10) + "\x00" + strconv.FormatInt(start, 10)
}

// lineKinKey names the processes of an account whose requests go to the
// same host, signed in the same way (convoBind's Via and Auth).
func lineKinKey(account, via, auth string) string {
	return account + "\x00kin\x00" + via + "\x00" + auth
}

// offered: the rows kept under key, where they are not too old.
func offered(key string, now time.Time) ([]modelOpt, bool) {
	v, found := lineLists.Load(key)
	if !found {
		return nil, false
	}
	l := v.(lineOffered)
	if now.Sub(l.at) > lineListFor {
		lineLists.Delete(key)
		return nil, false
	}
	return slices.Clone(l.opts), len(l.opts) > 0
}

// lineListMu: what is kept of the lists is changed one at a time — a
// list forgotten is not put back by a change begun before it was.
var lineListMu sync.Mutex

// forgetOffered: what was kept under these is not gone by any more.
func forgetOffered(keys ...string) {
	lineListMu.Lock()
	defer lineListMu.Unlock()
	for _, k := range keys {
		lineLists.Delete(k)
	}
}

// confirmOffered: the process's own picker was just seen to offer to, and
// took it. Kept as the process's own: what its kin was listed (the page
// shows that), with to as the one it is on — and, where to is one of
// lineModels by its name there, to be typed on one line from now on. A
// list of its kin's says nothing of what this process may be given: a
// name it does not know, typed on one line, is taken all the same, as a
// model of the person's own making.
func confirmOffered(key, kin string, to modelOpt, now time.Time) {
	lineListMu.Lock()
	defer lineListMu.Unlock()
	var l lineOffered
	if v, found := lineLists.Load(key); found {
		l = v.(lineOffered)
		l.names, l.opts = maps.Clone(l.names), slices.Clone(l.opts)
	} else if v, found := lineLists.Load(kin); found {
		l = lineOffered{at: v.(lineOffered).at, opts: slices.Clone(v.(lineOffered).opts)}
	} else {
		l = lineOffered{at: now, opts: []modelOpt{to}}
	}
	if l.names == nil {
		l.names = map[string]string{}
	}
	// (The row taken is one of its rows now, as the picker just showed it —
	// in place of one of the same name kept from before, whose words may be
	// of an earlier version.)
	if i := slices.IndexFunc(l.opts, func(o modelOpt) bool { return o.Label == to.Label }); i >= 0 {
		l.opts[i] = to
	} else {
		l.opts = append(l.opts, to)
	}
	// (What may be typed on a line, looked at again with it among them:
	// the rows this process's own picker was seen to offer — those it had,
	// and this one — and of them only one that is alone of its family, by
	// the name it has now. One it had may be one of two since.)
	allowed := lineNames(l.opts)
	seen := l.names
	l.names = map[string]string{}
	for label := range seen {
		if name, ok := allowed[label]; ok {
			l.names[label] = name
		}
	}
	if name, ok := allowed[to.Label]; ok {
		l.names[to.Label] = name
	}
	for i := range l.opts {
		l.opts[i].Current = l.opts[i].Label == to.Label
	}
	lineLists.Store(key, l)
}

// offeredNow marks label as the one a process is on, in what is kept of
// its own list (a switch from here; one made in the terminal is not seen
// until its picker is read again).
func offeredNow(key, label string) {
	lineListMu.Lock()
	defer lineListMu.Unlock()
	v, found := lineLists.Load(key)
	if !found {
		return
	}
	l := v.(lineOffered)
	opts := slices.Clone(l.opts)
	hit := false
	for i := range opts {
		opts[i].Current = opts[i].Label == label
		hit = hit || opts[i].Current
	}
	if hit {
		l.opts = opts
		lineLists.Store(key, l)
	}
}

// kinOffered: the list kept for processes like this one — here, or in the
// store from before this gateway was started.
func (s *Server) kinOffered(ctx context.Context, kin string, now time.Time) ([]modelOpt, bool) {
	lineListMu.Lock()
	defer lineListMu.Unlock()
	if opts, ok := offered(kin, now); ok {
		return opts, true
	}
	at, rows, found, err := s.store.ModelList(ctx, kin)
	if err != nil || !found || now.Sub(time.Unix(at, 0)) > lineListFor {
		return nil, false
	}
	var stored []modelOpt
	if json.Unmarshal(rows, &stored) != nil || len(stored) == 0 {
		return nil, false
	}
	noteOffered(kin, stored, time.Unix(at, 0))
	return offered(kin, now)
}

// forgetLists: a switch did not go as the lists kept said — the process's
// and its kin's are let go, the store's too: the picker is read again.
func (s *Server) forgetLists(ctx context.Context, key, kin string) {
	lineListMu.Lock()
	defer lineListMu.Unlock()
	lineLists.Delete(key)
	lineLists.Delete(kin)
	if err := s.store.DeleteModelList(ctx, kin); err != nil {
		slog.Warn("model list: not let go in the store", "err", err)
	}
}

// noteOffered keeps what the picker just listed for that process: of its
// rows, those named as lineModels names them, whose description begins
// with that name and a version ("Haiku 5.5 · Fastest…").
func noteOffered(key string, opts []modelOpt, now time.Time) {
	names := lineNames(opts)
	lineLists.Store(key, lineOffered{at: now, names: names, opts: slices.Clone(opts)})
}

// lineModelArg: the word to type for label, and the name the log is to say
// then, where the picker listed it for that process not long ago; ok false
// otherwise (the picker's own flow is the way then).
func lineModelArg(key, label string, now time.Time) (arg, name string, ok bool) {
	v, found := lineLists.Load(key)
	if !found {
		return "", "", false
	}
	l := v.(lineOffered)
	if now.Sub(l.at) > lineListFor {
		lineLists.Delete(key)
		return "", "", false
	}
	if name, ok = l.names[label]; !ok {
		return "", "", false
	}
	arg, _ = lineWord(label)
	return arg, name, true
}

var (
	lineCmd  = regexp.MustCompile(`^<command-name>/model</command-name>`)
	lineArgs = regexp.MustCompile(`<command-args>([^<]*)</command-args>`)
	lineSaid = regexp.MustCompile("^<local-command-stdout>Set model to `([^`\n]{1,80})`")
	lineKeep = regexp.MustCompile("^<local-command-stdout>Kept model as ")
)

// lineLogSkip: a record longer than this is passed over, not waited for
// whole (the command's and its answer's are a few hundred bytes).
const lineLogSkip = 64 << 10

// lineEnd: how a line is known to have ended, if it is.
type lineEnd int

const (
	lineOpen  lineEnd = iota // not known to be over: its question may be open, or it is still in the box
	lineRan                  // its log: "Set model to …"
	lineKept                 // its log: "Kept model as …" (its question left with Escape or No)
	lineGone                 // its process is gone
	lineNever                // it never ran: no record of it, the box empty, nothing asked
)

// lineLog reads the log as it grows for the end of "/model arg" typed
// into session sid: the command's own record, then the answer whose parent
// that record is. The same words quoted in a message, an answer to another
// command, or one of another session writing to the same file are not it.
//
// Measured (2.1.312, 2026-11-10): taken, both records are of type "user",
// their words in message.content; its question left with Escape, both are
// "system" records (subtype local_command), their words in content, the
// answer "Kept model as `<the model before>`". While its question stands
// open, the log has neither.
type lineLog struct {
	sid, arg string
	skip     bool            // within a record passed over, its end not yet read
	cmds     map[string]bool // uuids of the command's records
	end      lineEnd         // (kept once found)
	name     string          // the model named, where it ran
	at       time.Time       // when it ran, by the host's clock (zero: not said)
}

// feed takes what was read from where the last feed's use ended, and gives
// how much of it is done with (read on from there).
func (l *lineLog) feed(data []byte) (used int) {
	if l.skip {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			return len(data)
		}
		l.skip, used = false, i+1
	}
	end := bytes.LastIndexByte(data, '\n')
	if end < used {
		if len(data)-used >= lineLogSkip {
			l.skip = true
			return len(data)
		}
		return used
	}
	for _, row := range bytes.Split(data[used:end], []byte("\n")) {
		if !bytes.Contains(row, []byte("command-name")) && !bytes.Contains(row, []byte("local-command-stdout")) {
			continue
		}
		var rec struct {
			Type      string `json:"type"`
			Subtype   string `json:"subtype"`
			SessionID string `json:"sessionId"`
			UUID      string `json:"uuid"`
			Parent    string `json:"parentUuid"`
			Content   string `json:"content"`
			Timestamp string `json:"timestamp"`
			Message   struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(row, &rec) != nil || rec.SessionID != l.sid {
			continue
		}
		text := rec.Content
		switch {
		case rec.Type == "user":
			if json.Unmarshal(rec.Message.Content, &text) != nil {
				continue
			}
		case rec.Type != "system" || rec.Subtype != "local_command":
			continue
		}
		if lineCmd.MatchString(text) {
			if m := lineArgs.FindStringSubmatch(text); m != nil && strings.EqualFold(strings.TrimSpace(m[1]), l.arg) && rec.UUID != "" {
				if l.cmds == nil {
					l.cmds = map[string]bool{}
				}
				l.cmds[rec.UUID] = true
			}
			continue
		}
		if !l.cmds[rec.Parent] {
			continue
		}
		if m := lineSaid.FindStringSubmatch(text); m != nil {
			l.end, l.name = lineRan, m[1]
			l.at, _ = time.Parse(time.RFC3339Nano, rec.Timestamp)
		} else if lineKeep.MatchString(text) {
			l.end, l.name = lineKept, ""
		}
	}
	return end + 1
}

// read feeds what the log has from *off on (from: the log from there, some
// of it), until its end is found or there is no more. whole: read to where
// the log ends now — false where a read failed, a record at its end is
// half written, or there was too much of it: then "nothing of the line in
// its log" is not known.
func (l *lineLog) read(from func(off int64) ([]byte, error), off *int64) (whole bool) {
	for spins := 0; l.end == lineOpen && spins < 64; spins++ {
		data, err := from(*off)
		if err != nil {
			return false
		}
		if len(data) == 0 {
			return true
		}
		used := l.feed(data)
		*off += int64(used)
		if used == 0 {
			return false
		}
	}
	return l.end != lineOpen
}

// lineIO is the host as modelLineFlow needs it.
type lineIO struct {
	look    func() (string, error)                  // the screen as it is
	typed   func(text string) error                 // a line typed and Enter, not while it waits for an answer
	dialog  func() (text, digest string, err error) // the screen, and what names it for pressOn
	pressOn func(digest, key string) error          // a key of modelKeys, only on that screen still
	logFrom func(off int64) ([]byte, error)         // the log from there on (some of it)
	now     func() time.Time
	sleep   func(time.Duration) error // (an error: given up)
}

// lineAsks: its question is on the screen, for target ("" any) — in a pane
// as narrow as they come too: the picker's flow is not gone through where
// the pane is that narrow, this one is.
func lineAsks(screen, target string) bool { return askWithin(screen, target, lineAskSpan) }

const lineAskSpan = 16

var errElsewhere = errors.New("it took another model than the one asked for")

const (
	lineLogEvery = 100 * time.Millisecond
	lineLogFirst = 1 * time.Second // its record is there within 0.35 s where it asks nothing
	lineLogAfter = 2 * time.Second // after its question was answered
)

// lineSent: what became of the line.
type lineSent int

const (
	lineNotSent lineSent = iota // nothing reached Claude Code
	lineMaybe                   // it may have (typed, or the host's answer lost): its end is looked for
)

// lineNotTyped: the error of typing a line says nothing was typed (the
// gate's refusals before its paste, see convoGated). Any other — typed and
// its Enter held back (5, 16), cut off while typing (6), the host's answer
// lost or late — may have reached Claude Code.
func lineNotTyped(err error) bool {
	if errors.Is(err, sshx.ErrBusy) {
		return true
	}
	var e *sshx.ExitError
	if !errors.As(err, &e) {
		return false
	}
	switch e.Status {
	case 3, 4, 7, 8, 9, 10, 11, 12, exitOwnerSubagent, exitOwnerOther, exitOwnerNone, exitOwnerUnread, 17, exitCheckFailed:
		return true
	}
	return false
}

// modelLineFlow types "/model arg" into a Claude Code at rest with its
// input empty (as modelFlow asks), and waits for its log (read with log,
// from *off: its length before this was called) to say it took the model
// named want. nil: it did. errElsewhere with the name: it took another.
// errNotTaken: its question was left with Escape (it was for another model,
// or still there when the wait was over), or its log says it kept the
// model it had. errUnsure: the line may have been typed and how it ended
// is not known yet. Before the line is typed, the errors of idleInput and
// errScreen. sent says whether the line may have reached it, whatever the
// error: its end is then the caller's to look for (lineConclude).
func modelLineFlow(io lineIO, log *lineLog, off *int64, want string, greyed ...func() string) (name string, sent lineSent, err error) {
	// (The last look before the line is typed: what is typed into the
	// terminal after it and before the paste goes out with the line — no
	// more than one command's while on the host, as for any message.)
	screen, err := io.look()
	if err != nil {
		return "", lineNotSent, err
	}
	// (Its picker or its question left open by someone: not closed from
	// here — the picker's own flow does that, and is not this one.)
	if pickerShows(screen) || lineAsks(screen, "") {
		return "", lineNotSent, errScreen
	}
	if err := idleInput(screen, greyed...); err != nil {
		return "", lineNotSent, err
	}
	if err := io.typed("/model " + log.arg); err != nil {
		if lineNotTyped(err) {
			return "", lineNotSent, err
		}
		return "", lineMaybe, err
	}
	wait := func(d time.Duration) bool {
		until := io.now().Add(d)
		for {
			log.read(io.logFrom, off)
			if log.end != lineOpen {
				return true
			}
			if !io.now().Before(until) || io.sleep(lineLogEvery) != nil {
				return false
			}
		}
	}
	// leave: its question for the model asked for — this line's, none
	// other — where it is (still) on the screen, left with Escape, on the
	// screen it was read off only. Whether it was left, or an ErrUnknownResult
	// that must propagate without further retries/keypresses.
	leave := func() (bool, error) {
		text, digest, err := io.dialog()
		if err != nil || !lineAsks(text, want) {
			return false, nil
		}
		if perr := io.pressOn(digest, "esc"); perr != nil {
			if errors.Is(perr, gw.ErrUnknownResult) {
				return false, perr
			}
			return false, nil
		}
		return true, nil
	}
	if !wait(lineLogFirst) {
		// (Nothing said: its question, "Switch model?", may be what it waits
		// on. Enter only on that question, for the model asked for, and only
		// on the screen it was read off.)
		text, digest, err := io.dialog()
		if err != nil {
			return "", lineMaybe, errUnsure
		}
		if lineAsks(text, "") {
			if !lineAsks(text, want) {
				// (For another model: not known to be this line's — someone
				// may have left ours and opened their own. Neither answered
				// nor left; what the log says by now, taken.)
				if !wait(0) {
					return "", lineMaybe, errUnsure
				}
			} else if err := io.pressOn(digest, "yes"); err != nil {
				if errors.Is(err, gw.ErrUnknownResult) {
					return "", lineMaybe, err
				}
				// (Not pressed: the screen is another by now. Its question, if it
				// still stands, left; what its log says by now, taken.)
				left, lerr := leave()
				if lerr != nil {
					return "", lineMaybe, lerr
				}
				if left {
					return "", lineMaybe, errNotTaken
				}
				if !wait(0) {
					return "", lineMaybe, errUnsure
				}
			}
		}
		if log.end == lineOpen && !wait(lineLogAfter) {
			left, lerr := leave()
			if lerr != nil {
				return "", lineMaybe, lerr
			}
			if left {
				return "", lineMaybe, errNotTaken
			}
			return "", lineMaybe, errUnsure
		}
	}
	switch {
	case log.end == lineKept:
		return "", lineMaybe, errNotTaken
	case !lineSame(log.name, want):
		return log.name, lineMaybe, errElsewhere
	}
	return log.name, lineMaybe, nil
}

const (
	lineLogMost = 256 << 10       // of the log read at once: its record is short, and soon
	lineLogRead = 2 * time.Second // one read of it, at most
)

// logSize: the log's size now.
func (s *Server) logSize(ctx context.Context, sess *term.Session, log string) (size int64, err error) {
	err = s.withSFTP(ctx, sess, 5*time.Second, func(c *sftplite.Client) error {
		fi, err := c.Stat(log)
		if err != nil {
			return err
		}
		size = fi.Size()
		return nil
	})
	return size, err
}

// logFrom: the log from off on (lineLogMost of it at most).
func (s *Server) logFrom(ctx context.Context, sess *term.Session, log string, off int64) (data []byte, err error) {
	err = s.withSFTP(ctx, sess, lineLogRead, func(c *sftplite.Client) error {
		fi, err := c.Stat(log)
		if err != nil {
			return err
		}
		n := min(fi.Size()-off, lineLogMost)
		if n <= 0 {
			return nil
		}
		data, err = c.ReadRange(log, off, int(n))
		return err
	})
	return data, err
}
