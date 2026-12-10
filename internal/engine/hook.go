package engine

import (
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/robbowland/weaver/internal/agent"
	"github.com/robbowland/weaver/internal/cli"
	"github.com/robbowland/weaver/internal/files"
	"github.com/robbowland/weaver/internal/git"
	"github.com/robbowland/weaver/internal/hooks"
	"github.com/robbowland/weaver/internal/jsonx"
	"github.com/robbowland/weaver/internal/mux"
	"github.com/robbowland/weaver/internal/oneline"
	"github.com/robbowland/weaver/internal/process"
	"github.com/robbowland/weaver/internal/rex"
	"github.com/robbowland/weaver/internal/session"
	"github.com/robbowland/weaver/internal/store"
	"golang.org/x/term"
)

// The hook: one of Claude Code's events (its hook input on stdin) folded
// into the agent's state file. What it needs besides the state (Worktrunk,
// the counts) runs after it in a detached `wvr hook --bg`.

// hk is one hook run: the event's fields, the stored state's (o*), and what
// it makes of them. Exported fields go to the background run.
type hk struct {
	Pane mux.PaneID
	SKey string
	// The session it acts on (its name, its home's Rex id and the one it
	// ran in), which the background run takes rather than its
	// environment's.
	Session, RexID, RexHere string
	Mode                    string `json:"-"`
	sf                      string

	Event, Cwd, Sid, File, Prompt, Tool, Ntype      string
	Now, NowMs                                      int64
	WaitingNew, Key, LastNew, Aid, Atype, BgdescNew string
	BgNew                                           int
	Source, TitleNew, PromptID, Transcript          string
	Err, Cmd, EndNew                                string
	Interrupt, Rejected                             bool
	Batch                                           []string `json:"-"`

	// Old is the stored state, of whichever session; Same says it is this
	// session's (sess).
	Old  agent.Record
	Same bool
	// The lists after the event, written in the foreground only.
	Files     []string         `json:"-"`
	Subagents []agent.Subagent `json:"-"`
	Tasks     []agent.Task     `json:"-"`

	State                                                     agent.State
	Root, EvFile, Start, Proj, Since, Waiting, Pending, Last  string
	Marker, MarkDir, Bgdesc, Pid, ProcStart, Title, EndReason string
	Turn, Bg                                                  int
	Seen                                                      bool
	Moved                                                     bool
	// What it is running now (a Bash command, from the async PreToolUse
	// until its PostToolUse), that one's tool_use_id, and the ids of the
	// last tools that finished (an async PreToolUse may land after them).
	ToolUseID, Doing, DoingID, DoneIDs, ODoing, ODoingID, ODoneIDs string

	rc int
}

// Hook is `wvr hook [--async]`: returns the bell to ring (10 needs you,
// 11 done; 0 none), and what the event gives its agent to read (a prompt
// of yours: your review comments it has not been given, reviewNotes).
func Hook(e *session.Env, in []byte, mode string, pane mux.PaneID, me string) (int, Notes) {
	var ev hooks.Input
	if jsonx.Decode(jsonx.First(in), &ev) != nil {
		return 0, Notes{}
	}
	return hook(e, ev, mode, pane, me)
}

// hook folds event ev into the state of the agent in pane.
func hook(e *session.Env, ev hooks.Input, mode string, pane mux.PaneID, me string) (int, Notes) {
	h := &hk{Pane: pane, Mode: mode, SKey: e.SKey, Session: e.Session, RexID: e.RexID, RexHere: e.RexHere}
	me = knownPid(me)
	if os.MkdirAll(e.StateDir, 0o755) != nil {
		return 0, Notes{}
	}
	h.sf = e.StateFile(pane)
	pk := session.Peek(h.sf)
	// Another process than this pane's agent: its conversation going on in
	// the background (a fork) is its thread's, whatever became of the agent,
	// and while it is started again (its state naming none yet).
	if me != "" && me != pk.Pid {
		if sf, ok := forkedFrom(e, h.sf, ev); ok {
			return h.fork(e, sf, ev, me)
		}
	}
	if pane == "" || e.Session == "" {
		return 0, Notes{}
	}
	// A session nested in the agent (claude -p, an SDK script) inherits its
	// pane: while the pane's own agent runs, its events are not ours.
	if me != "" && pk.Pid != "" && me != pk.Pid {
		if process.StillRuns(pk.Pid, pk.Start, nil) {
			if pk.State != agent.StateEnded {
				return 0, Notes{}
			}
		} else {
			// The pane's last agent died with a session that is gone, and
			// this one gave its pane to a new agent: keep the old one's
			// thread as lost before this state replaces it.
			if e.LostCheck(h.sf) {
				e.Lose(h.sf, pk.Pid)
			}
			pk = session.Peek(h.sf)
		}
	}
	// The pane's first event: a thread record an earlier server left under
	// its number is not this agent's.
	if !files.Exists(h.sf) {
		e.LoseStaleThread(pane)
	}
	if mode == "async" && !hooks.AsyncGate(ev, pk.State) {
		return 0, Notes{}
	}
	release := store.Lock(h.sf)
	if blockReplaced(e, pane) {
		release()
		return 0, Notes{}
	}
	old, err := store.ReadState(h.sf)
	if err != nil {
		old = agent.Record{} // none, or not one: it starts afresh
	}
	if !h.parse(ev, old) || mode == "async" && h.otherConversation(me) || h.fromAgentView() {
		release()
		return 0, Notes{}
	}
	h.run(e, me)
	writeState(e, h)
	release()
	afterWrite(e, h)
	var notes Notes
	if mode == "sync" && h.Event == "UserPromptSubmit" && ev.Yours() {
		notes = reviewNotes(e, pane, h.Root)
	}
	return h.rc, notes
}

// blockReplaced: has pane started another agent since this hook's was told
// its number (wvr restart: its block replaced)? Its state is the new
// agent's now.
func blockReplaced(e *session.Env, pane mux.PaneID) bool {
	b := os.Getenv("REX_BLOCK")
	return b != "" && !rex.StillNames(e.RexDir(), pane, b)
}

// parse reads the event and takes old, the stored state (none: the zero
// record): false when there is no event to fold in.
func (h *hk) parse(in hooks.Input, old agent.Record) bool {
	h.Sid = oneline.Ctl(in.SessionID)
	h.Aid = oneline.Ctl(in.AgentID)
	now := time.Now()
	h.Now = now.Unix()
	h.NowMs = now.UnixMilli()
	h.Event = oneline.Ctl(in.Event)
	h.Cwd = oneline.Ctl(in.Cwd)
	h.File = oneline.Ctl(in.EditFile())
	if in.Event == "UserPromptSubmit" && in.Yours() {
		h.Prompt = oneline.Ctl(oneline.Squash(in.Prompt, 120))
	}
	h.Tool = oneline.Ctl(in.ToolName)
	h.Ntype = oneline.Ctl(in.Ntype)
	w := ""
	switch in.Event {
	case "PermissionRequest", "PreToolUse":
		w = in.Summary()
	case "Notification":
		w = in.Message
	case "StopFailure":
		w = "error: " + string(in.Error)
	}
	h.WaitingNew = oneline.Ctl(oneline.Squash(w, 100))
	if in.ToolName != "" {
		h.Key = hooks.CallKey(in.ToolName, in.ToolInput)
	}
	if in.Event == "PostToolBatch" {
		h.Batch = in.BatchKeys()
	}
	h.LastNew = oneline.Ctl(oneline.Squash(in.LastMessage, 400))
	h.Atype = oneline.Ctl(oneline.Squash(in.AgentType, 40))
	if in.Event == "Stop" {
		bg := in.BackgroundWork()
		h.BgNew = len(bg)
		var ds []string
		for _, d := range bg {
			ds = append(ds, oneline.Squash(d, 80))
		}
		h.BgdescNew = oneline.Ctl(oneline.Squash(strings.Join(ds, "; "), 240))
	}
	h.Source = oneline.Ctl(in.Source)
	h.Interrupt = in.Interrupt
	h.TitleNew = oneline.Ctl(oneline.Squash(in.Title, 80))
	h.PromptID = oneline.Ctl(in.PromptID)
	h.Transcript = oneline.Ctl(in.Transcript)
	h.Rejected = in.Rejected()
	h.Err = oneline.Ctl(oneline.Squash(string(in.Error), 100))
	h.ToolUseID = oneline.Ctl(oneline.Squash(in.ToolUseID, 80))
	if in.ToolName == "Bash" {
		h.Cmd = oneline.Ctl(oneline.Squash(in.Tool().Command, 200))
	}
	if in.Event == "SessionEnd" {
		h.EndNew = oneline.Ctl(oneline.Squash(in.Reason, 40))
	}
	h.Old, h.Same = old, old.SessionID == in.SessionID
	h.Files = hooks.Files(h.sess().Files, h.File)
	h.Subagents = hooks.Subagents(h.sess().Subagents, in, h.Aid, h.Now)
	h.Tasks = hooks.Tasks(h.sess().Tasks, in)
	return h.Event != ""
}

// knownPid is pid as an agent's process weaver can follow; "" for none,
// and for 1 or less, which is no agent (launchd, the parent of an orphaned
// hook; 0, no process): recorded, it would read as dead, or as alive.
func knownPid(pid string) string {
	if n, ok := cli.Atoi(pid); ok && n > 1 {
		return pid
	}
	return ""
}

var reProcStart = regexp.MustCompile(`"procStart":"([^"]*)"`)

// run is the state machine, from the parse on.
func (h *hk) run(e *session.Env, me string) {
	// A new agent session in this pane (not a resume or compaction) starts
	// afresh; otherwise the root is never reset to the start directory.
	if h.Sid != "" && h.Sid != h.Old.SessionID {
		h.Old.Cwd, h.Old.Root, h.Old.File, h.Old.Prompt, h.Old.State, h.Old.StartCwd, h.Old.Since = "", "", "", "", "", "", ""
		h.Old.Waiting, h.Old.Pending, h.Old.LastMessage, h.Old.Seen, h.Old.ProjectRoot, h.Old.Background, h.Old.BackgroundTasks = "", "", "", false, "", 0, ""
	}
	h.Pid = me
	if h.Pid == "" {
		h.Pid = knownPid(h.oPid())
	}
	h.ProcStart = h.Old.ProcStart
	if h.Pid != "" && (h.Pid != h.oPid() || h.ProcStart == "") {
		h.ProcStart = ""
		if l, err := files.FirstLine(e.ClaudeDir + "/sessions/" + h.Pid + ".json"); err == nil {
			if m := reProcStart.FindStringSubmatch(l); m != nil {
				h.ProcStart = m[1]
			}
		}
		// Not Claude Code (or before it writes its session file): the
		// kernel's, once.
		if h.ProcStart == "" && h.Pid != h.oPid() {
			if n, ok := cli.Atoi(h.Pid); ok {
				h.ProcStart = strings.TrimRight(process.Starts([]int{n})[n], " ")
			}
		}
	}
	// A subagent reports its own cwd: only the main agent's is tracked.
	// Every event's cwd is where the agent is now: CwdChanged's new_cwd is
	// where a cd went, which Claude Code undoes for one outside its working
	// directories, with the event's cwd back where it was.
	cwd := h.Cwd
	if h.Aid != "" && h.Old.Cwd != "" {
		cwd = h.Old.Cwd
	}
	h.Cwd = cwd
	h.Start = h.Old.StartCwd
	if h.Start == "" {
		h.Start = cwd
	}
	h.Proj = h.Old.ProjectRoot
	if h.Proj == "" {
		d := os.Getenv("CLAUDE_PROJECT_DIR")
		if d == "" {
			d = h.Start
		}
		if t, ok := git.WorkTree(d); ok {
			h.Proj = t
		} else {
			h.Proj = "-"
		}
	}
	// Where the agent is really working: the repo of the file it (or one of
	// its subagents) just edited...
	if h.File != "" {
		h.EvFile = h.File
		if t, ok := git.FileWorkTree(h.File); ok {
			h.Root = t
		}
	}
	// ...else the repo of where it is: a worktree tool of its own (not a
	// subagent's, whose cwd is not tracked) that worked moves it there, and
	// where it starts, whether or not the CwdChanged it caused came first
	// (both hooks are async); a new cwd moves it into
	// another work tree than its own checkout, and back home (its start
	// directory, the work tree its start directory is in, or its own
	// checkout), unless the root is where the agent last edited, which
	// stays while it looks about home. Any other cwd outside a work tree (a
	// cd to read or write a file there) is a look in passing...
	if h.Root == "" {
		switch {
		case h.Event == "PostToolUse" && h.Aid == "" && (h.Tool == "EnterWorktree" || h.Tool == "ExitWorktree"):
			h.Moved, h.Start = true, cwd
		case cwd != h.Old.Cwd:
			t, ok := git.WorkTree(cwd)
			edited, _ := git.FileWorkTree(h.Old.File)
			started, _ := git.WorkTree(h.Start)
			home := cwd == h.Start || ok && (t == h.Proj || t == started)
			h.Moved = ok && !home || home && h.Old.Root != edited
		}
		if h.Moved || h.Old.Root == "" {
			if t, ok := git.WorkTree(cwd); ok {
				h.Root = t
			} else {
				h.Root = cwd
			}
		} else {
			// ...else wherever it was before.
			h.Root = h.Old.Root
		}
	}
	// Turns: each prompt of yours starts one.
	h.Turn = h.sess().Turn
	if h.yourPrompt() {
		h.Turn++
	}

	ch := agent.Transition(h.Old, h.sess(), agent.Event{Name: h.Event, Async: h.Mode == "async", Source: h.Source, Ntype: h.Ntype,
		Key: h.Key, Waiting: h.WaitingNew, Cmd: h.Cmd, ToolUseID: h.ToolUseID, Interrupt: h.Interrupt, Rejected: h.Rejected, Batch: h.Batch,
		Background: h.BgNew, BackgroundTasks: h.BgdescNew, Prompt: h.Prompt, File: h.EvFile, PromptID: h.PromptID,
		Title: h.TitleNew, Transcript: h.Transcript, LastMessage: h.LastNew, EndReason: h.EndNew, Now: h.Now})
	n := ch.Next
	h.State, h.Waiting, h.Pending = n.State, n.Waiting, n.Pending
	h.Bg, h.Bgdesc = n.Background, n.BackgroundTasks
	h.Doing, h.DoingID, h.DoneIDs = n.Doing, n.DoingID, n.DoneIDs
	h.EndReason, h.rc = n.EndReason, ch.Bell
	h.Since, h.Seen = n.Since.String(), n.Seen
	h.Last, h.Prompt, h.File, h.Title, h.PromptID, h.Transcript = n.LastMessage, n.Prompt, n.File, n.Title, n.PromptID, n.Transcript
}

func (h *hk) oPid() string { return string(h.Old.Pid) }

// otherConversation: is the event of a conversation other than the one
// the pane's agent (me, when known) is on? An async hook may land late,
// after the agent has moved on (/clear, /resume, a background subagent of
// the conversation before still at work): its event is not this one's.
// A sync hook never lands late, and a new agent's first event is one
// (SessionStart), so only those move the state to another conversation.
func (h *hk) otherConversation(me string) bool {
	return h.Sid != "" && h.Old.SessionID != "" && h.Sid != h.Old.SessionID && (me == "" || me == h.oPid())
}

// fromAgentView: is the event Claude Code's agent view, open in the
// agent's pane, saying that a session in the background waits on you? One
// of the agent's forks says so itself, and when it no longer does; taken
// for the agent's, the wait would outlast your answer.
func (h *hk) fromAgentView() bool {
	return h.Ntype == "agent_needs_input" && len(h.Old.Forks) > 0
}

// yourPrompt: is the event a prompt of yours, which starts a turn?
func (h *hk) yourPrompt() bool { return h.Event == "UserPromptSubmit" && h.Prompt != "" }

// sess is the stored state when it is this session's, else none.
func (h *hk) sess() agent.Record {
	if h.Same {
		return h.Old
	}
	return agent.Record{}
}

// next is the session's record after the event (run), but for what is its
// pane's (writeState).
func (h *hk) next() agent.Record {
	since := h.Since
	if since == "" {
		since = "0"
	}
	st := agent.Record{Agent: agent.Claude, State: h.State, TS: h.Now, Since: json.Number(since),
		Seen: h.Seen, SessionID: h.Sid, ProcStart: h.ProcStart, Title: h.Title, Turn: h.Turn,
		PromptID: h.PromptID, Transcript: h.Transcript, Cwd: h.Cwd, Root: h.Root, StartCwd: h.Start, ProjectRoot: h.Proj,
		File: h.File, Prompt: h.Prompt, Waiting: h.Waiting, Pending: h.Pending, LastMessage: h.Last,
		Background: h.Bg, BackgroundTasks: h.Bgdesc, DoneIDs: h.DoneIDs, EndReason: h.EndReason,
	}
	st.Files, st.Subagents, st.Tasks = orEmpty(h.Files), orEmpty(h.Subagents), orEmpty(h.Tasks)
	if p := knownPid(h.Pid); p != "" {
		st.Pid = json.Number(p)
	}
	if h.Doing != "" {
		st.Doing, st.DoingID = h.Doing, h.DoingID
	}
	return st
}

// writeState writes the state file of the pane's agent (under its lock):
// its record after the event, in its pane, its forks as they were.
func writeState(e *session.Env, h *hk) {
	st := h.next()
	pane, _ := cli.Atoi(string(h.Pane))
	st.Pane, st.Forks = jsonx.Int(pane), h.Old.Forks
	// The life of the Rex session it runs in: a server or session made
	// again is another, however soon (session's lives.lost).
	st.Where = e.Where
	h.mark(&st)
	bestEffort(store.Write(h.sf, st))
}

// mark gives thread st its Worktrunk branch marker, the cell of the state
// it shows (none once that is ended), and has the background run set it:
// like the one Worktrunk's own Claude Code plugin sets for the session's
// start directory, but on the worktree the thread really works in.
func (h *hk) mark(st *agent.Record) {
	st.Marker, st.MarkedRoot = "", ""
	if s := st.Lead().State; s != agent.StateEnded {
		st.Marker = s.Cell()
	}
	if os.Getenv("WEAVER_WT_MARKERS") != "0" && st.Marker != "" && st.Root != st.ProjectRoot && files.Exists(st.Root+"/.git") {
		st.MarkedRoot = st.Root
	}
	h.Marker, h.MarkDir = st.Marker, st.MarkedRoot
}

// afterWrite: what a new session teaches its thread, and the background
// work when there is some.
func afterWrite(e *session.Env, h *hk) {
	if h.Event == "SessionStart" {
		e.ThreadLearns(h.Pane, h.Sid)
	}
	tellChange(e, h)
}

// tellChange starts the background run when the event changed something
// shown: the dashboards, the labels or a branch marker are to follow.
func tellChange(e *session.Env, h *hk) {
	if h.State != h.Old.State || h.Root != h.Old.Root ||
		h.Waiting != h.Old.Waiting ||
		h.Title != h.sess().Title || h.Marker != h.Old.Marker || h.MarkDir != h.Old.MarkedRoot || h.Doing != h.sess().Doing ||
		h.Event == "SessionStart" || h.Event == "UserPromptSubmit" {
		spawnBg(e, h)
	}
}

// spawnBg starts `wvr hook --bg`, detached, with this run in its
// environment.
func spawnBg(e *session.Env, h *hk) {
	b, err := bgRun(h)
	if err != nil {
		return
	}
	c := exec.Command(e.Self, "hook", "--bg")
	c.Env = append(os.Environ(), "WEAVER_BG="+string(b))
	if os.Getenv("WEAVER_DEBUG") != "" {
		if f, err := os.OpenFile(e.StateDir+"/hook.log", os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644); err == nil {
			c.Stderr = f
		}
	}
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	// Not started, Rex catches up at the next event.
	bestEffort(c.Start())
}

// bgRun is h as the background run takes it ($WEAVER_BG, hookBg). The
// stored state's lists stay behind: the background run has the new ones,
// and its environment has room for so much.
func bgRun(h *hk) ([]byte, error) {
	bg := *h
	bg.Old.Files, bg.Old.Tasks, bg.Old.Subagents, bg.Old.Forks = nil, nil, nil, nil
	return json.Marshal(&bg)
}

// HookMain is `wvr hook [--async|--bg]`.
func HookMain(e *session.Env, args []string) {
	mode := "sync"
	if len(args) > 0 {
		switch args[0] {
		case "--async":
			mode = "async"
		case "--bg":
			hookBg(e)
			return
		}
	}
	// A session in the background may have the environment of a pane gone.
	if (e.MyPane == "" || e.Session == "") && !inBackground() || term.IsTerminal(0) {
		return
	}
	in, _ := io.ReadAll(os.Stdin)
	rc, notes := Hook(e, in, mode, e.MyPane, os.Getenv("CLAUDE_PID"))
	if mode == "sync" {
		bestEffort(reply(os.Stdout, rc, notes)) // a bell missed; the notes come again
	}
}

// reply writes a sync hook's output to w, which Claude Code reads: the
// bell for rc, as WEAVER_BELL asks, and notes. Only once it is written are
// the comments notes carries recorded as given.
func reply(w io.Writer, rc int, notes Notes) error {
	bell := os.Getenv("WEAVER_BELL")
	if bell == "" {
		bell = "1"
	}
	ring := bell == "1" && (rc == 10 || rc == 11) || bell == "needs-you" && rc == 10
	out := hookOutput(ring, notes.Text)
	if out == "" {
		return nil
	}
	if _, err := io.WriteString(w, out+"\n"); err != nil {
		return err
	}
	notes.Given()
	return nil
}

// hookOutput is a sync hook's output for Claude Code, one JSON object: the
// bell (its terminalSequence, which Claude Code writes to the agent's
// terminal) when ring, and notes, what a prompt carries to the agent
// (UserPromptSubmit's additionalContext). "" for neither.
func hookOutput(ring bool, notes string) string {
	type specific struct {
		Event   string `json:"hookEventName"`
		Context string `json:"additionalContext"`
	}
	var out struct {
		Specific *specific `json:"hookSpecificOutput,omitempty"`
		Bell     string    `json:"terminalSequence,omitempty"`
	}
	if notes != "" {
		out.Specific = &specific{"UserPromptSubmit", notes}
	}
	if ring {
		out.Bell = "\a"
	}
	if out.Specific == nil && out.Bell == "" {
		return ""
	}
	b, err := json.Marshal(out)
	if err != nil {
		return ""
	}
	return string(b)
}

// orEmpty is s, or an empty list for none: [] in JSON, not null.
func orEmpty[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
