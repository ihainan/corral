// Package convo reads a coding agent's own conversation log (Claude Code's
// session JSONL) into the turns a conversation view shows: what the person
// wrote, what the agent answered, and the tools it ran with what came back.
//
// The log comes from the host and is untrusted: every field is optional,
// lengths are bounded, unknown rows are skipped (and counted), and nothing
// here interprets text as markup; the browser renders it as text.
package convo

import (
	"path"
	"strings"
	"time"
	"unicode/utf8"
)

// Parser reads one agent's log: Claude Code's (Claude) or Codex's (Codex).
type Parser interface {
	Feed(lines []byte)     // whole lines, in order
	Since(rev int) []Entry // the entries changed after revision rev
	Prepend(older Parser)  // a part read before what was read, parsed on its own (of the same kind)
	Rev() int
	First() int // the Seq of the oldest entry kept
	Trimmed() bool
	Title() string
	Meta() Meta
	Tasks() []Task
	Queued() []Queued
	Running() []Running
	QueueSince(started int64)
}

// New is the parser for an agent's log: "codex", "opencode" (its session's
// rows, see OpenCode), "agy" (Antigravity CLI's full transcript), "devin"
// (Devin CLI's messages, as read from its database: see Devin), "pi" (pi
// coding agent's JSONL session tree: see Pi), else Claude Code's.
func New(agent string) Parser {
	switch agent {
	case "codex":
		return NewCodex()
	case "opencode":
		return NewOpenCode()
	case "agy":
		return NewAgy()
	case "devin":
		return NewDevin()
	case "pi":
		return NewPi()
	}
	return NewClaude()
}

// Roles of an entry.
const (
	RoleUser      = "user"      // what the person wrote (or queued)
	RoleAssistant = "assistant" // the agent's text, thinking and tool calls
	RoleSummary   = "summary"   // the summary written when the session was compacted
	RoleNote      = "note"      // sent on the person's behalf: a background task ending, a command's output
)

// Part kinds.
const (
	KindText     = "text"
	KindThinking = "thinking"
	KindTool     = "tool"
	KindImage    = "image"   // an image was attached (its bytes are not kept)
	KindNoted    = "noted"   // files the turn was given without anyone saying so
	KindTrouble  = "trouble" // something went wrong that the thread would otherwise not show
	KindEvent    = "event"   // something that happened to the session itself (see Event)
	KindShell    = "shell"   // what a command the person ran with "!" printed (see Shell)
)

// What an Event is of.
const (
	EventCompact     = "compact"      // the conversation was compacted
	EventIdleCompact = "idle_compact" // (said after it) it was so while the session sat idle
	EventPeer        = "peer"         // another session's agent wrote to this one (Claude Code's cross-session message), taken in
	EventScheduled   = "scheduled"    // a scheduled task (or /loop) set a turn going
	// The plan's usage limit (Claude Code's subscription): reached (until
	// ResetsAt, of Kind), to go on of itself once it resets, reset, the
	// going on called off.
	EventLimit          = "limit"
	EventLimitWait      = "limit_wait"
	EventLimitReset     = "limit_reset"
	EventLimitCancelled = "limit_cancelled"
	EventRecap          = "recap"  // Claude Code's line of what went on while the person was away
	EventGoal           = "goal"   // (/goal) a goal set, or judged met or not (Met, Text: why)
	EventNotice         = "notice" // a notice of Claude Code's of any other kind (Level: notice, warning)
	EventTask           = "task"   // work set going in the background came to an end, or waits (Task, Status, Code, Text: its name)
)

// What a Trouble is of.
const (
	TroubleRefused = "refused" // the model's safeguards stopped the message
	TroubleAPI     = "api"     // the interface answered with an error
	TroubleCut     = "cut"     // the answer ran into the model's limit
	TroubleHook    = "hook"    // a hook of the person's failed
	TroubleLimit   = "limit"   // the account's usage limit is reached (Until: when it can go on)
	TroubleBig     = "big"
)

// Entry is one row of the log that the view shows. Seq orders entries;
// Rev is the revision of the parser when the entry last changed (a tool's
// result arrives in a later row and fills in the call), so a reader that
// has seen up to revision r needs only the entries with Rev > r.
type Entry struct {
	Seq   int    `json:"seq"`
	Rev   int    `json:"rev"`
	ID    string `json:"id"`
	Role  string `json:"role"`
	Time  string `json:"ts,omitempty"`
	Parts []Part `json:"parts"`
	// Mid marks a message the person sent while the agent worked, which it
	// took in during its turn (the turn goes on).
	Mid bool `json:"mid,omitempty"`
	// Gone marks what was taken back: the conversation was rewound to
	// before it (Claude Code's Esc Esc or /rewind, a message taken back as
	// it went, Codex's backtrack, OpenCode's /undo), or the model's answer
	// was withdrawn. The agent no longer has it; the log still does. An
	// entry becomes gone later than it came (with a new Rev), never back,
	// but for OpenCode's /redo.
	Gone bool `json:"gone,omitempty"`
	// DurationMs records the turn duration in milliseconds when reported
	// explicitly by the agent log (e.g. Claude Code's turn_duration row).
	DurationMs int64 `json:"duration_ms,omitempty"`
	// RewindDisplay holds a clipped preview of how Claude Code renders this
	// user message in its Rewind picker (preserving [Image #N] tokens and
	// applying tag stripping), used internally for ambiguity and neighbor
	// checks without changing the wire JSON sent to the frontend.
	RewindDisplay string `json:"-"`
	// NoRewind marks a user entry that has no displayable text in Claude Code's
	// Rewind picker (for example, an array content with only image blocks and
	// no "[Image #N]" text block), so the UI hides the Rewind button to match
	// backend eligibility.
	NoRewind bool `json:"no_rewind,omitempty"`
}

// Queued is a message the person sent while the agent worked, which it has
// not taken in yet.
type Queued struct {
	Text string `json:"text"`
	Time string `json:"ts,omitempty"`
	// From: another session whose agent sent it, where it is not the
	// person's own message; Note: it is a notice, not anyone's message.
	From      string `json:"from,omitempty"`
	Note      bool   `json:"note,omitempty"`
	PeerPID   int64  `json:"peer_pid,omitempty"`
	PeerStart int64  `json:"peer_start,omitempty"`
	// ID: its own, where the agent gives it one that stays when it is
	// taken in (OpenCode 2's: the message it becomes has it).
	ID string `json:"id,omitempty"`
	// ImageCount records the number of attached images shown alongside a
	// queued message on screen (e.g. agy's "📎 N image(s)" chip).
	ImageCount int `json:"image_count,omitempty"`
}

// PeerRef is a verified process identity (PID + /proc/<pid>/stat field 22)
// of another session on the same host referenced by a conversation.
type PeerRef struct {
	PID   int64
	Start int64
}

// PeerInfo identifies a currently-online Corral agent session/pane matched from
// the latest locate scan for a peer process on the same host.
type PeerInfo struct {
	SessionID     string `json:"session_id"`
	Pane          string `json:"pane,omitempty"`
	HostID        int64  `json:"host_id,omitempty"`
	Title         string `json:"title"`
	HostName      string `json:"host_name,omitempty"`
	Persistence   string `json:"persistence,omitempty"`
	MuxSession    string `json:"mux_session,omitempty"`
	TmuxSocket    string `json:"tmux_socket,omitempty"`
	TmuxServerPID string `json:"tmux_server_pid,omitempty"`
	TmuxSessionID string `json:"tmux_session_id,omitempty"`
	DisplayName   string `json:"display_name,omitempty"`
	Workspace     string `json:"workspace,omitempty"`
}

// PeerRefs returns all unique verified (PID, Start) peer references present in
// p's kept entries and queued messages, or nil when the parser has none.
func PeerRefs(p Parser) []PeerRef {
	if pr, ok := p.(interface{ PeerRefs() []PeerRef }); ok {
		return pr.PeerRefs()
	}
	return nil
}

// Running is work the agent set going and left to itself: a command in the
// background, a subagent sent off on its own. It is there until the agent
// is told it has ended.
type Running struct {
	ID   string `json:"id"`
	What string `json:"what"`           // the command, or what the subagent was sent for
	Kind string `json:"kind"`           // "cmd" or "agent"
	Time string `json:"ts,omitempty"`   // when it was set going
	Note string `json:"note,omitempty"` // the latest it has said of itself, if any
	// Of a command: the whole of it, and the file its output goes to (as
	// Claude Code said when it set it going), to be looked at.
	Cmd       string `json:"cmd,omitempty"`
	CmdCut    bool   `json:"cmd_cut,omitempty"` // true when Cmd was truncated/incomplete (disables synthetic CLI upgrade)
	Cwd       string `json:"cwd,omitempty"`     // working directory recorded in the conversation log when started
	Out       string `json:"out,omitempty"`
	Output    string `json:"output,omitempty"`     // recent output captured from the conversation log (e.g. BashOutput/TaskOutput)
	OutputCut bool   `json:"output_cut,omitempty"` // true when Output was truncated to its tail
	// Of a background command recognized as a known agent CLI (agy, claude,
	// codex): the CLI kind and the parent background task ID it came from.
	Agent string `json:"agent,omitempty"`
	Task  string `json:"task,omitempty"`

	until time.Time // (a Monitor's: past this it has run out of time; zero: none)
}

// EndedCmd is metadata for a background command recorded in the conversation
// log that has finished (reported via <task-notification>, TaskStop, or
// task_status). Kept strictly from the already-read conversation log without
// output body text.
type EndedCmd struct {
	ID      string `json:"id"`
	What    string `json:"what"`
	Time    string `json:"ts,omitempty"`
	EndedAt string `json:"ended_at,omitempty"`
	Status  string `json:"status,omitempty"` // "done", "failed", "stopped"
	Code    *int   `json:"code,omitempty"`
	Cmd     string `json:"cmd,omitempty"`
	CmdCut  bool   `json:"cmd_cut,omitempty"`
	Cwd     string `json:"cwd,omitempty"`
	Out     string `json:"out,omitempty"`

	// hostReaped is true when EndedOnHost speculatively recorded Status:"done"
	// before an authoritative transcript completion event arrived.
	hostReaped bool
}

// EndedCmds returns recently finished background command metadata parsed from
// p's conversation log. Claude (*Claude) and Antigravity (*Agy) provide
// EndedCmds; other parsers (such as Codex) return nil.
func EndedCmds(p Parser) []EndedCmd {
	if ep, ok := p.(interface{ EndedCmds() []EndedCmd }); ok {
		return ep.EndedCmds()
	}
	return nil
}

// AssistantReply holds the text and timestamp of the latest assistant reply
// scanned from the tail of a parser without copying the full entry history.
type AssistantReply struct {
	Text string
	Time string
}

// LastAssistantReply scans backwards from the newest entry in p up to the most
// recent non-gone user entry and returns the latest non-empty assistant text
// reply, cloning only that single reply's text and timestamp.
func LastAssistantReply(p Parser) (AssistantReply, bool) {
	if p == nil {
		return AssistantReply{}, false
	}
	if lp, ok := p.(interface{ LastAssistantReply() (AssistantReply, bool) }); ok {
		return lp.LastAssistantReply()
	}
	entries := p.Since(0)
	ptrs := make([]*Entry, len(entries))
	for i := range entries {
		ptrs[i] = &entries[i]
	}
	return lastAssistantReply(ptrs)
}

func lastAssistantReply(entries []*Entry) (AssistantReply, bool) {
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		if e == nil || e.Gone {
			continue
		}
		if e.Role == RoleUser {
			return AssistantReply{}, false
		}
		if e.Role != RoleAssistant {
			continue
		}
		var parts []string
		for _, part := range e.Parts {
			if part.Kind == KindText && strings.TrimSpace(part.Text) != "" {
				parts = append(parts, strings.Clone(part.Text))
			}
		}
		if len(parts) > 0 {
			return AssistantReply{
				Text: strings.Join(parts, " "),
				Time: strings.Clone(e.Time),
			}, true
		}
	}
	return AssistantReply{}, false
}

type Part struct {
	Kind      string   `json:"kind"`
	Text      string   `json:"text,omitempty"`
	Truncated bool     `json:"truncated,omitempty"`
	Tool      *Tool    `json:"tool,omitempty"`
	Noted     *Noted   `json:"noted,omitempty"`
	Trouble   *Trouble `json:"trouble,omitempty"`
	Event     *Event   `json:"event,omitempty"`
	Shell     *Shell   `json:"shell,omitempty"`
	Path      string   `json:"path,omitempty"` // (an image the person sent) the file it came from, where told
	// (An image the person sent) where in the log it is, to be had again
	// (ImageOf): "<its row's uuid>.<which of the row's pictures, from 0>".
	// Claude Code's only; the image itself is left out of what is read.
	From string `json:"from,omitempty"`
}

// Shell is what a shell command the person ran with "!" printed: its
// output as a tool's result is kept (its start and end, see setResult),
// what it wrote to stderr apart, cut at maxShellErr.
type Shell struct {
	Out       string `json:"out,omitempty"`
	OutTail   string `json:"out_tail,omitempty"`
	Omitted   int    `json:"omitted,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	Err       string `json:"err,omitempty"`
	ErrCut    bool   `json:"err_cut,omitempty"`
	ExitCode  *int   `json:"exit_code,omitempty"`
}

// Event is something that happened to the session itself, not said by
// anyone: without it, the view shows the conversation shrink to a summary
// for no reason, or the agent start a turn nobody asked for.
type Event struct {
	Kind string `json:"kind"` // EventCompact, EventIdleCompact, EventScheduled
	// Compact: by whom ("auto", "manual"), the tokens of the conversation
	// before and after, how long it took.
	Trigger string `json:"trigger,omitempty"`
	Pre     int64  `json:"pre,omitempty"`
	Post    int64  `json:"post,omitempty"`
	Ms      int64  `json:"ms,omitempty"`
	// Scheduled: the task's prompt (Cut: only its start), and whether it is
	// a loop's (/loop) rather than a task set for a time.
	Text string `json:"text,omitempty"`
	Cut  bool   `json:"cut,omitempty"`
	Loop bool   `json:"loop,omitempty"`
	// Echo: (scheduled) told by the turn's own row, not its firing; right
	// after its firing, the same turn told again.
	Echo bool `json:"echo,omitempty"`
	// (goal) the goal's condition, set (Set) or judged (Met, and Why).
	Goal string `json:"goal,omitempty"`
	Set  bool   `json:"set,omitempty"`
	Met  bool   `json:"met,omitempty"`
	Why  string `json:"why,omitempty"`
	// (notice) how loud: "notice", "warning".
	Level string `json:"level,omitempty"`
	// (peer) which session wrote (its name), whether it said it may pass
	// on words others wrote (Claude Code's notice of that, taken off its
	// words: a mark), and its verified host process identity from origin.
	From      string `json:"from,omitempty"`
	Relayed   bool   `json:"relayed,omitempty"`
	PeerPID   int64  `json:"peer_pid,omitempty"`
	PeerStart int64  `json:"peer_start,omitempty"`
	// (limit) when it resets (Unix seconds), and of what: "five_hour", …
	ResetsAt  int64  `json:"resets_at,omitempty"`
	LimitKind string `json:"limit_kind,omitempty"`
	// (task) what it was ("cmd", "agent", "monitor"), how it ended
	// ("done", "failed", "stopped", "waiting") and its exit code, if said.
	Task   string `json:"task,omitempty"`
	TaskID string `json:"task_id,omitempty"`
	Status string `json:"status,omitempty"`
	Code   *int   `json:"code,omitempty"`
}

// Trouble is something that went wrong which the thread would otherwise
// not show at all: the agent is seen falling silent, or answering half a
// sentence, with nothing said of why.
type Trouble struct {
	// Kind: "refused" (the model's safeguards stopped the message),
	// "api" (the interface answered with an error), "cut" (the answer ran
	// into the model's limit), "hook" (a hook of the person's failed),
	// "limit" (the account's usage limit is reached).
	Kind string `json:"kind"`
	// Text: what was said of it, in the words it was said in.
	Text string `json:"text,omitempty"`
	// Name: whose it is — the model it went on with, the hook that failed.
	Name string `json:"name,omitempty"`
	// Status: the interface's status code, or the hook's exit code.
	Status int `json:"status,omitempty"`
	// Secs: how long a hook was given before it was cut off, in seconds.
	Secs int `json:"secs,omitempty"`
	// Cut: Text is only the start of what was said; the rest is in the
	// pane. (What an interface says of an error can run very long.)
	Cut bool `json:"cut,omitempty"`
	// Again: it was tried again, by the model in Name; without it, the
	// turn was left unanswered.
	Again bool `json:"again,omitempty"`
	// (api) Attempt of Max: it is tried again, that time of as many, in
	// RetryMs.
	Attempt int   `json:"attempt,omitempty"`
	Max     int   `json:"max,omitempty"`
	RetryMs int64 `json:"retry_ms,omitempty"`
	// (limit) Until: when it can be used again, as the agent said it (its
	// host's time: "6:48 PM"); empty when it did not say. ResetsAt: unix
	// seconds when known precisely, so the view formats it in local time.
	Until    string `json:"until,omitempty"`
	ResetsAt int64  `json:"resets_at,omitempty"`
	Bytes    int64  `json:"bytes,omitempty"`
}

// Noted is a file the turn was given without it being said in the
// conversation: one that changed while the agent worked (Claude Code tells
// it so), or the ones the person referred to in what they wrote. Without
// it, the agent is seen acting on a change nobody mentioned.
type Noted struct {
	// Kind: "changed" (a file changed, by whom cannot be told) or
	// "brought" (the person referred to it).
	Kind  string   `json:"kind"`
	Paths []string `json:"paths"`
	More  int      `json:"more,omitempty"` // (there were that many more)
}

// Tool is one tool call and, once it has come back, its result.
type Tool struct {
	ID string `json:"id,omitempty"`
	// CallGroup explicitly identifies per-file Tool entries split from the same
	// multi-file invocation (e.g. a single apply_patch / FileChange call). Only
	// tools sharing a non-empty CallGroup are deduplicated into one invocation
	// in turn summaries; distinct calls whose IDs happen to contain "#N" or
	// share an outer code-mode script ID keep CallGroup empty or distinct.
	CallGroup string `json:"call_group,omitempty"`
	Name      string `json:"name"`
	// Title says what the call is for: Bash's description, a subagent's
	// task; else empty.
	Title string `json:"title,omitempty"`
	// Report: (a subagent's last call) what it hands back, whole but for its limit.
	Report    string `json:"report,omitempty"`
	ReportCut bool   `json:"report_cut,omitempty"`
	// Detail is what it acts on: the command, the file, the pattern, the
	// address; for an edit, the text replaced (Old) and its replacement (New).
	Detail    string `json:"detail,omitempty"`
	detailCut bool
	Old       string `json:"old,omitempty"`
	New       string `json:"new,omitempty"`

	// Add and Del count the lines an edit added and removed: from what
	// Claude Code reported of the edit made, else from its input.
	Add int `json:"add,omitempty"`
	Del int `json:"del,omitempty"`
	// Patch is the edit as Claude Code reported making it: its hunks, with
	// line numbers and the lines around (then Old and New are dropped).
	// PatchCut: there was more of it than is kept.
	Patch    []Hunk `json:"patch,omitempty"`
	PatchCut bool   `json:"patch_cut,omitempty"`
	Same     bool   `json:"same,omitempty"` // (an edit that changed nothing)

	// Files are the files a command changed, as Claude Code reports them
	// (a shell command that edits, since 2.1.274): each with its own
	// patch, as an edit's. MoreFiles: it changed that many more than are
	// here.
	Files     []ToolFile `json:"files,omitempty"`
	MoreFiles int        `json:"more_files,omitempty"`

	Done        bool   `json:"done,omitempty"`
	Running     bool   `json:"running,omitempty"`
	StartedAt   string `json:"started_at,omitempty"`
	Error       bool   `json:"error,omitempty"`
	Rejected    bool   `json:"rejected,omitempty"`
	Result      string `json:"result,omitempty"`
	ResultLines int    `json:"result_lines,omitempty"` // of the whole result, before it was cut
	// Truncated: Result is the start of it; ResultTail, when there is one,
	// its end (what a command ends on: its failure, a test run's tally),
	// with Omitted lines left out between, where whole lines are (else 0).
	Truncated  bool   `json:"truncated,omitempty"`
	ResultTail string `json:"result_tail,omitempty"`
	Omitted    int    `json:"omitted,omitempty"`
	// Asks: an AskUserQuestion's questions, as it asked them; Answers,
	// once answered, what was answered to each (in the same order; "" for
	// one not answered).
	Asks    []Ask    `json:"asks,omitempty"`
	Answers []string `json:"answers,omitempty"`
	// AgentID: (Agent, Task) the subagent it sent off, whose own log can be
	// read (see NewClaudeSub).
	AgentID string `json:"agent_id,omitempty"`
	// Plan: (ExitPlanMode) the plan put to the person, as Claude Code
	// wrote it in the call (PlanCut: only its start), and its file.
	Plan     string `json:"plan,omitempty"`
	PlanCut  bool   `json:"plan_cut,omitempty"`
	PlanPath string `json:"plan_path,omitempty"`

	// ArtifactMetadata extracted from Antigravity write_file / write_to_file /
	// edit_file tool calls.
	ArtifactSummary  string `json:"artifact_summary,omitempty"`
	ArtifactFeedback bool   `json:"artifact_feedback,omitempty"`
	ArtifactUser     bool   `json:"artifact_user,omitempty"`

	// Swarm holds structured metadata parsed from Antigravity's `swarm` tool
	// call arguments and roster status results.
	Swarm *SwarmInfo `json:"swarm,omitempty"`

	// What came back that is not words: pictures read (a screenshot, a
	// PDF's pages), tools a search found.
	Images int `json:"images,omitempty"`
	Refs   int `json:"refs,omitempty"`

	// Stdin: (Codex's write_stdin) what was put to a command still running:
	// its session, and the keys pressed by name, else how many characters
	// were typed (never what they were).
	Stdin *Stdin `json:"stdin,omitempty"`

	// fromCall: (Codex) this line is of a call the agent made, which tells
	// of the commands it means to run; where it tells of each command on
	// its own as well, those are what is shown and this goes.
	fromCall bool
	// prov: a line of a code-mode script's, shown only while its call is
	// out (each command told of on its own once done: codex_bg.go).
	prov bool
	// at: (Codex) the entry the line is in, whose Rev changes with it.
	at *Entry
	// waits: (Codex) a question put to the person by its _async call,
	// whose result is its being taken: their next message answers it.
	waits bool
}

// Stdin is what was put to a command still running (see Tool.Stdin).
type Stdin struct {
	Session string   `json:"session"`
	Keys    []string `json:"keys,omitempty"`
	Chars   int      `json:"chars,omitempty"`
}

// SwarmInfo holds structured fields from Antigravity's `swarm` tool call and
// any parsed roster status returned in its result.
type SwarmInfo struct {
	Action    string        `json:"action"`
	Name      string        `json:"name,omitempty"`
	Title     string        `json:"title,omitempty"`
	Model     string        `json:"model,omitempty"`
	Workspace string        `json:"workspace,omitempty"`
	Fork      string        `json:"fork,omitempty"`
	Count     int           `json:"count,omitempty"`
	Tasks     []string      `json:"tasks,omitempty"`
	Brief     string        `json:"brief,omitempty"`
	All       bool          `json:"all,omitempty"`
	Members   []SwarmMember `json:"members,omitempty"`
}

// SwarmMember describes one member row from a swarm roster/status result.
type SwarmMember struct {
	Name  string `json:"name"`
	Model string `json:"model,omitempty"`
	State string `json:"state,omitempty"` // waiting, working, stopped, killed
}

// Ask is one question of an AskUserQuestion: its tab's header, the
// question, whether more than one choice may be ticked, its choices. Cut:
// more of it than is kept (the view then reads it off the screen).
type Ask struct {
	Header   string      `json:"header,omitempty"`
	Question string      `json:"question"`
	Multi    bool        `json:"multi,omitempty"`
	Options  []AskOption `json:"options"`
	Cut      bool        `json:"cut,omitempty"`
}

// AskOption is a choice of a question: its label, what it means, and what
// it shows beside (a preview: code, a sketch).
type AskOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	Preview     string `json:"preview,omitempty"`
	PreviewCut  bool   `json:"preview_cut,omitempty"`
}

// Hunk is a run of an edit's lines: each begins with " " (kept), "-"
// (removed) or "+" (added); OldStart and NewStart are the first line's
// numbers before and after.
// ToolFile is one file a call changed.
type ToolFile struct {
	Path     string `json:"path"`
	Add      int    `json:"add,omitempty"`
	Del      int    `json:"del,omitempty"`
	Patch    []Hunk `json:"patch,omitempty"`
	PatchCut bool   `json:"patch_cut,omitempty"`
}

type Hunk struct {
	OldStart int      `json:"old_start"`
	NewStart int      `json:"new_start"`
	Lines    []string `json:"lines"`
}

// Bounds on what one entry keeps.
const (
	maxText         = 64 << 10 // a text or thinking part
	maxDetail       = 4 << 10  // a tool's detail, old and new text
	maxResult       = 6 << 10  // a tool's result (its start and end)
	maxShellErr     = 2 << 10  // what a "!" command wrote to stderr
	maxHead         = 2 << 10  // of which its start
	maxParts        = 64       // parts of one entry
	maxID           = 128
	maxImagePath    = 4096 // (a picture's file, as Claude Code told it)
	maxImaged       = 16   // messages with pictures waiting to be told their files
	maxAttachedRows = 512
	maxTasks        = 50       // tasks of a task list
	maxTitle        = 300      // the session's title, a task's subject
	maxMeta         = 120      // a model's, a mode's, a branch's name
	maxPeers        = 64       // other sessions' addresses kept, for whose they are
	maxQueue        = 20       // messages waiting to be taken in
	maxPatch        = 12 << 10 // an edit's patch, all its lines
	maxFiles        = 20       // the files of one call whose patches are kept
	maxRunning      = 50       // work set going that is kept
	maxSeenItems    = 4096     // (Codex) the things told of as done that are remembered
	maxPatchLine    = 400      // one line of it
	maxTrouble      = 600      // of what was said of something that went wrong
	maxNoted        = 8        // files one note of them names (the rest are counted)
	maxWrote        = 4096     // the files written that are remembered (see Noted)
	maxSaid         = 16 << 10 // of the person's last message, what is read for the files it names
	maxAsks         = 4        // questions of one AskUserQuestion
	maxAskText      = 16 << 10 // a question, or a choice's words: long ones are common (300 bytes is 100 Chinese characters)
	maxOptions      = 8        // choices of one question
	maxPreview      = 2 << 10  // a choice's preview
	maxPlan         = 32 << 10 // a plan put to the person
	maxRecap        = 1200     // a recap of what went on, a goal and why
	maxNotice       = 300      // a notice of Claude Code's
)

// Meta is what a session runs with, as its log last said it: each field
// empty (zero) until a row says it.
type Meta struct {
	Model string `json:"model,omitempty"` // the model's id, as the API named it
	// ModelName is an optional human-readable display name for Model (e.g.
	// OpenCode's catalog name "Kimi K3" for "opencode-go/kimi-k3").
	ModelName string `json:"model_name,omitempty"`
	// ModelSource says where Model came from before the first message is logged:
	// "screen" (live terminal UI) or "cmdline" (process argv). Empty once
	// recorded in the log.
	ModelSource string `json:"model_source,omitempty"`
	Mode        string `json:"mode,omitempty"` // the permission mode: default, acceptEdits, plan, auto, ...
	// Collab: (Codex) its collaboration mode, "default" or "plan" (Shift+Tab
	// in its terminal, /plan): apart from Mode, its approval policy.
	Collab string `json:"collab,omitempty"`
	// ApprovalsReviewer: (Codex) who reviews escalated approval requests:
	// "user" or "auto_review" (when Codex's review model approves commands
	// automatically instead of prompting the user). Empty when absent.
	ApprovalsReviewer string `json:"approvals_reviewer,omitempty"`
	// Effort is how hard the model is asked to think (Claude Code's
	// /effort, its status line's "·H"): low, medium, high, xhigh, max.
	Effort string `json:"effort,omitempty"`
	Branch string `json:"branch,omitempty"` // the git branch it ran on
	// Version is the agent's version as the session log last said it (Claude
	// Code's top-level "version" field, e.g. "2.1.330"); empty when unknown.
	Version string `json:"version,omitempty"`
	// Context is how many tokens the latest request sent: what the
	// conversation fills of the model's window.
	Context int64 `json:"context,omitempty"`
	// Window is the model's context window, where it is known: as the log
	// says it (Codex's), or of the model and what its requests asked for
	// (Claude Code's, whose log does not say it).
	Window int64 `json:"window,omitempty"`
	// WindowBy says how Window is known: "log", "model" (its model's
	// window), "request" (its requests asked for the 1M window).
	WindowBy string `json:"window_by,omitempty"`
	// AutoCompact is the configured auto-compact token threshold, when explicitly
	// set by the agent's settings or environment (e.g. Claude Code's
	// modelSettings.<model>.autoCompactWindow or CLAUDE_AUTOCOMPACT_PCT_OVERRIDE).
	AutoCompact   int64  `json:"auto_compact,omitempty"`
	AutoCompactBy string `json:"auto_compact_by,omitempty"`
	// Cost is the latest of what the session used, as Claude Code's log
	// last said it in what was read (its cost-state rows: running totals,
	// not added up); nil, none read.
	Cost *Cost `json:"cost,omitempty"`
	// Answer is the latest answer read: its tokens and how long it took
	// (Claude Code's logs); nil, none read.
	Answer *Answer `json:"answer,omitempty"`
	// TurnOut: the tokens the model has written in the turn under way — since
	// the person's last message — as Claude Code's spinner counts them ("↓ 1.2k
	// tokens"): each answer of the turn once, the one being written as far as
	// its rows say. Claude Code's; 0 where not known.
	TurnOut int64 `json:"turn_out,omitempty"`
	// Quota is the subscription's use as the log last said it (Codex's,
	// signed in to an account: through a relay it says none); nil, none.
	Quota *Quota `json:"quota,omitempty"`
	// Forked: the session is a copy of another (Codex's "codex fork"),
	// whose log has only what came after it: what came before is in the
	// other's.
	Forked bool `json:"forked,omitempty"`
	// HistoryPartial: the active Codex rollout starts after a rewind; the
	// retained earlier context is not present in this file.
	HistoryPartial bool `json:"history_partial,omitempty"`
}

// Quota is a subscription's use of its 5-hour and weekly windows, of the
// same shape as what the quota endpoint says of a Claude Code session.
type Quota struct {
	// UpdatedAt is when the older of its windows was said (unix seconds).
	UpdatedAt int64        `json:"updated_at,omitempty"`
	Plan      string       `json:"plan,omitempty"`
	FiveHour  *QuotaWindow `json:"five_hour,omitempty"`
	Weekly    *QuotaWindow `json:"weekly,omitempty"`
}

// QuotaWindow is one window's use.
type QuotaWindow struct {
	Used     float64 `json:"used"`         // percent
	ResetsAt int64   `json:"resets_at"`    // unix seconds
	At       int64   `json:"at,omitempty"` // when it was said (unix seconds)
}

// withOlder is q with the windows it does not say as older says them (a
// new Quota: neither is changed); nil, neither says any.
func (q *Quota) withOlder(older *Quota) *Quota {
	if q == nil {
		return older
	}
	n := *q
	if older != nil && n.Plan == "" {
		n.Plan = older.Plan
	}
	if older != nil && n.FiveHour == nil {
		n.FiveHour = older.FiveHour
	}
	if older != nil && n.Weekly == nil {
		n.Weekly = older.Weekly
	}
	n.UpdatedAt = 0
	for _, w := range []*QuotaWindow{n.FiveHour, n.Weekly} {
		if w != nil && w.At > 0 && (n.UpdatedAt == 0 || w.At < n.UpdatedAt) {
			n.UpdatedAt = w.At
		}
	}
	return &n
}

// Cost is what the session used so far: Claude Code's USD estimate (cost-state),
// or Devin CLI's ACU and credits totals from sessions.metadata.
type Cost struct {
	USD     float64  `json:"usd"`
	ACU     *float64 `json:"acu,omitempty"`
	Credits *float64 `json:"credits,omitempty"`
	Unknown bool     `json:"unknown,omitempty"` // some model's price not known: USD short of it
	Added   int64    `json:"added,omitempty"`   // lines
	Removed int64    `json:"removed,omitempty"`
	APIMs   int64    `json:"api_ms,omitempty"` // time waiting on the API
	// At is about when it was written (unix ms): the session's start and
	// how long it has run, as the row says them (it has no time of its own).
	At     int64       `json:"at,omitempty"`
	Models []ModelCost `json:"models,omitempty"` // the costliest first, at most maxCostModels
}

// Answer is the session's latest answer as the log's own rows have it: how
// many tokens the model wrote and how long that took, from the request
// going out (its api-request row) to the answer being whole (the last row
// of it). Of one answer, not of a whole turn of work: between two answers
// the agent runs tools, which this does not count.
//
// Ms holds the wait for the first token as well, so a short answer reads
// slower than a long one; where it is not known it is nought, and nothing
// is said of a rate. A retried request is timed from its last attempt.
type Answer struct {
	Out int64 `json:"out"`          // tokens written, what it thought among them
	Ms  int64 `json:"ms,omitempty"` // 0: not known
}

// ModelCost is one model's part of a Cost.
type ModelCost struct {
	Model      string  `json:"model"`
	In         int64   `json:"in,omitempty"`
	Out        int64   `json:"out,omitempty"`
	CacheRead  int64   `json:"cache_read,omitempty"`
	CacheWrite int64   `json:"cache_write,omitempty"`
	USD        float64 `json:"usd,omitempty"`
}

const maxCostModels = 8

// maxBgOutput is the byte cap for recent background command output captured
// directly from conversation log entries (e.g. BashOutput / TaskOutput).
const maxBgOutput = 16 << 10

// tailCut keeps at most max bytes from the end of s, aligned to a UTF-8 rune
// boundary (and a line boundary when one appears in the first half).
func tailCut(s string, max int) (string, bool) {
	if len(s) <= max {
		return strings.Clone(s), false
	}
	from := len(s) - max
	if from > 0 && s[from-1] != '\n' {
		if j := strings.IndexByte(s[from:], '\n'); j >= 0 && j < max/2 && from+j+1 < len(s) {
			from += j + 1
		}
	}
	for from < len(s) && !utf8.RuneStart(s[from]) {
		from++
	}
	return strings.Clone(s[from:]), true
}

// Task is one item of the agent's task list (TodoWrite, or TaskCreate and
// TaskUpdate), as it stands.
type Task struct {
	Subject string `json:"subject"`
	Status  string `json:"status"` // pending, in_progress, completed
}

// setResult keeps what a tool gave back within maxResult: all of it, else
// its start (maxHead) and its end (the rest), each cut at a line where one
// ends in the latter half of its share, else within a line.
func (t *Tool) setResult(text string) {
	t.Result, t.ResultTail, t.Omitted, t.Truncated = "", "", 0, false
	if len(text) <= maxResult {
		t.Result = strings.Clone(text)
		return
	}
	head, headLine := maxHead, false
	if i := strings.LastIndexByte(text[:head], '\n'); i >= head/2 {
		head, headLine = i+1, true
	} else {
		for head > 0 && !utf8.RuneStart(text[head]) {
			head--
		}
	}
	from, tailLine := len(text)-(maxResult-maxHead), false
	if text[from-1] == '\n' {
		tailLine = true // (at a line's start already)
	} else if j := strings.IndexByte(text[from:], '\n'); j >= 0 && j < (maxResult-maxHead)/2 && from+j+1 < len(text) {
		from, tailLine = from+j+1, true
	} else {
		for from < len(text) && !utf8.RuneStart(text[from]) {
			from++
		}
	}
	t.Result, t.ResultTail, t.Truncated = strings.Clone(text[:head]), strings.Clone(text[from:]), true
	if headLine && tailLine {
		t.Omitted = strings.Count(text[head:from], "\n")
	}
}

func cleanSlashPath(p string) string {
	p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	if p == "" {
		return ""
	}
	c := path.Clean(p)
	if c == "." {
		return ""
	}
	return strings.TrimPrefix(c, "./")
}

// canonicalRelPath normalizes p to a clean slash-separated path relative to
// cwd when cwd is non-empty and p lies within cwd.
func canonicalRelPath(p, cwd string) string {
	cp := cleanSlashPath(p)
	if cp == "" {
		return ""
	}
	if cwd != "" {
		cc := cleanSlashPath(cwd)
		if cc != "" && cc != "/" {
			if cp == cc {
				return ""
			}
			if strings.HasPrefix(cp, cc+"/") {
				return strings.TrimPrefix(cp, cc+"/")
			}
		}
	}
	return cp
}

// inferCommonRoot derives the single workspace root directory that maps rels
// onto abss by exact relative-path equality, returning "" when ambiguous or
// unmatched. Used only when a partial log lacks an explicit cwd row.
func inferCommonRoot(rels, abss []string) string {
	cleanRels := make([]string, 0, len(rels))
	relSet := map[string]bool{}
	for _, r := range rels {
		cr := cleanSlashPath(r)
		if cr != "" && !strings.HasPrefix(cr, "/") && !relSet[cr] {
			relSet[cr] = true
			cleanRels = append(cleanRels, cr)
		}
	}
	cleanAbss := make([]string, 0, len(abss))
	absSet := map[string]bool{}
	for _, a := range abss {
		ca := cleanSlashPath(a)
		if strings.HasPrefix(ca, "/") && !absSet[ca] {
			absSet[ca] = true
			cleanAbss = append(cleanAbss, ca)
		}
	}
	if len(cleanRels) == 0 || len(cleanAbss) == 0 {
		return ""
	}
	candidates := map[string]bool{}
	for _, a := range cleanAbss {
		for _, r := range cleanRels {
			if strings.HasSuffix(a, "/"+r) {
				root := a[:len(a)-len(r)-1]
				if root == "" {
					root = "/"
				}
				candidates[root] = true
			}
		}
	}
	bestRoot := ""
	bestMatches := 0
	tie := false
	for root := range candidates {
		matches := 0
		for _, r := range cleanRels {
			joined := root + "/" + r
			if root == "/" {
				joined = "/" + r
			}
			if absSet[joined] {
				matches++
			}
		}
		if matches == 0 {
			continue
		}
		if matches > bestMatches || (matches == bestMatches && (bestRoot == "" || len(root) < len(bestRoot))) {
			bestRoot = root
			bestMatches = matches
			tie = false
		} else if matches == bestMatches && len(root) == len(bestRoot) && root != bestRoot {
			tie = true
		}
	}
	if tie || bestMatches == 0 {
		return ""
	}
	return bestRoot
}
