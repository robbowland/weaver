package engine

import (
	"cmp"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/robbowland/weaver/internal/adapter"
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

// The hook: one of the agent's events (its hook input on stdin) folded
// into the agent's state file. What it needs besides the state (Worktrunk,
// the counts) runs after it in a detached `wvr hook --bg`.

// hk is one hook run: an event folded into old, the stored state as the
// event's conversation has it (agent.Record.For), which makes next.
type hk struct {
	Agent      agent.Kind
	ProjectDir string
	Pane       mux.PaneID
	sf         string

	in        hooks.Input
	ev        agent.Event
	Sid, Aid  string
	Tool      string
	old, next agent.Record
	rc        int
}

// hook folds a decoded event into the state of the agent in pane.
func hook(e *session.Env, kind agent.Kind, event adapter.Hook, mode string, pane mux.PaneID) (int, Notes) {
	ev, me := event.Input, event.PID
	h := &hk{Agent: kind, ProjectDir: event.ProjectDir, Pane: pane}
	me = knownPid(me)
	if os.MkdirAll(e.StateDir, 0o755) != nil {
		return 0, Notes{}
	}
	h.sf = e.StateFile(pane)
	was, _ := store.ReadState(h.sf)
	// Another process than this pane's agent: its conversation going on in
	// the background (a fork) is its thread's, whatever became of the agent,
	// and while it is started again (its state naming none yet).
	if h.Agent == agent.Claude && me != "" && me != string(was.Pid) {
		if sf, ok := forkedFrom(e, h.sf, ev); ok {
			return h.fork(e, sf, ev, me, mode)
		}
	}
	if pane == "" || e.Session == "" {
		return 0, Notes{}
	}
	runs := func(r agent.Record) bool {
		pid := string(r.Pid)
		return pid != "" && (me == pid || process.StillRuns(pid, r.ProcStart, nil))
	}
	if !runs(was) { // the pane's agent has gone, or none has reported yet
		loseHusk(e, pane)
		was, _ = store.ReadState(h.sf)
	}
	if mode == "async" && !hooks.AsyncGate(ev, was.State) {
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
	// A session nested in the agent (claude -p, an SDK script) inherits its
	// pane: while the pane's own agent runs, its events are not ours.
	if me != "" && me != string(old.Pid) && old.State != agent.StateEnded && runs(old) {
		release()
		return 0, Notes{}
	}
	// A nested CLI can inherit the pane before its owner has reported a PID.
	th, threadErr := store.ReadThread(e.ThreadFile(pane))
	if threadErr == nil && agent.Recorded(th.Agent) != kind || threadErr != nil && event.RequiresThread {
		release()
		return 0, Notes{}
	}
	if !h.parse(ev, mode) || h.otherConversation(old, me, event.CurrentOnly) || h.fromAgentView(old) {
		release()
		return 0, Notes{}
	}
	h.old = old.For(h.Sid)
	h.run(me)
	n, _ := cli.Atoi(string(pane))
	h.next.Pane = jsonx.Int(n)
	mark(&h.next)
	bestEffort(store.Write(h.sf, h.next))
	release()
	// What a new session teaches its thread.
	if h.ev.Name == "SessionStart" || old.SessionID == "" {
		e.ThreadLearns(pane, h.Sid)
	}
	tellChange(e, h.ev.Name, h.old, h.next)
	var notes Notes
	if event.StartContext {
		notes.Text = th.Context(e.StateDir)
	} else if mode == "sync" && ev.UserPrompt {
		notes = reviewNotes(e, pane, h.next.Root)
	}
	return h.rc, notes
}

// loseHusk keeps the thread of pane as lost, before its new agent's state
// replaces the last one's, when Rex brought the pane back after its server
// restarted: the thread's agent went with that server, and this one was
// started in the shell Rex left there. In any other pane the thread is this
// agent's, and Retire, which asks Rex for the pane, leaves it.
func loseHusk(e *session.Env, pane mux.PaneID) {
	if f := e.ThreadFile(pane); files.Exists(f) {
		e.Retire(f)
	}
}

// blockReplaced: has pane started another agent since this hook's was told
// its number (wvr restart: its block replaced)? Its state is the new
// agent's now.
func blockReplaced(e *session.Env, pane mux.PaneID) bool {
	b := os.Getenv("REX_BLOCK")
	return b != "" && !rex.StillNames(e.RexDir(), pane, b)
}

// parse is the event as the state machine takes it: on one line, cut to
// what weaver keeps. False when there is none to fold in.
func (h *hk) parse(in hooks.Input, mode string) bool {
	h.in, h.Sid, h.Aid = in, oneline.Ctl(in.SessionID), oneline.Ctl(in.AgentID)
	h.Tool = oneline.Ctl(in.ToolName)
	h.ev = agent.Event{Name: oneline.Ctl(in.Event), Async: mode == "async", Source: oneline.Ctl(in.Source), Ntype: oneline.Ctl(in.Ntype),
		ToolUseID: oneline.Ctl(oneline.Squash(in.ToolUseID, 80)), Interrupt: in.Interrupt, Rejected: in.Rejected(),
		File: oneline.Ctl(in.EditFile()), PromptID: oneline.Ctl(in.PromptID), Title: oneline.Ctl(oneline.Squash(in.Title, 80)),
		Transcript: oneline.Ctl(in.Transcript), LastMessage: oneline.Ctl(oneline.Squash(in.LastMessage, 400)), Now: time.Now().Unix()}
	if in.UserPrompt {
		h.ev.Prompt = oneline.Ctl(oneline.Squash(in.Prompt, 120))
	}
	w := ""
	switch in.Event {
	case "PermissionRequest", "PreToolUse":
		w = in.Summary()
	case "Notification":
		w = in.Message
	case "StopFailure":
		w = "error: " + string(in.Error)
	case "PostToolBatch":
		h.ev.Batch = in.BatchKeys()
	case "Stop":
		bg := in.BackgroundWork()
		h.ev.Background = len(bg)
		for i, d := range bg {
			bg[i] = oneline.Squash(d, 80)
		}
		h.ev.BackgroundTasks = oneline.Ctl(oneline.Squash(strings.Join(bg, "; "), 240))
	case "SessionEnd":
		h.ev.EndReason = oneline.Ctl(oneline.Squash(in.Reason, 40))
	}
	h.ev.Waiting = oneline.Ctl(oneline.Squash(w, 100))
	if in.ToolName != "" {
		h.ev.Key = hooks.CallKey(in.ToolName, in.ToolInput)
	}
	if in.ToolName == "Bash" {
		h.ev.Cmd = oneline.Ctl(oneline.Squash(in.Tool().Command, 200))
	}
	return h.ev.Name != ""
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

// run makes the record after the event: what the state machine says, the
// lists, the agent's process and where it works.
func (h *hk) run(me string) {
	ch := agent.Transition(h.old, h.ev)
	n := &ch.Next
	n.Agent, n.TS, n.SessionID = h.Agent, h.ev.Now, cmp.Or(h.Sid, n.SessionID)
	n.Files = orEmpty(hooks.Files(h.old.Files, h.ev.File))
	n.Subagents = orEmpty(hooks.Subagents(h.old.Subagents, h.in, h.Aid, h.ev.Now))
	n.Tasks = orEmpty(hooks.Tasks(h.old.Tasks, h.in))
	// Each prompt of yours starts a turn.
	if h.ev.Name == "UserPromptSubmit" && h.ev.Prompt != "" {
		n.Turn++
	}
	// The agent's process: me, else the one known, and when it started.
	pid := cmp.Or(me, knownPid(string(h.old.Pid)))
	n.Pid = json.Number(pid)
	if p, ok := cli.Atoi(pid); ok && (pid != string(h.old.Pid) || n.ProcStart == "") {
		n.ProcStart = process.Starts([]int{p})[p]
	}
	h.where(n)
	h.next, h.rc = ch.Next, ch.Bell
}

// where is where the agent is, and works.
func (h *hk) where(n *agent.Record) {
	// A subagent reports its own cwd: only the main agent's is tracked.
	// Every event's cwd is where the agent is now: CwdChanged's new_cwd is
	// where a cd went, which Claude Code undoes for one outside its working
	// directories, with the event's cwd back where it was.
	cwd := oneline.Ctl(h.in.Cwd)
	if h.Aid != "" && h.old.Cwd != "" {
		cwd = h.old.Cwd
	}
	n.Cwd, n.StartCwd = cwd, cmp.Or(h.old.StartCwd, cwd)
	if n.ProjectRoot == "" {
		n.ProjectRoot = "-"
		if t, ok := git.WorkTree(cmp.Or(h.ProjectDir, n.StartCwd)); ok {
			n.ProjectRoot = t
		}
	}
	// Where the agent is really working: the repo of the file it (or one of
	// its subagents) just edited...
	if h.ev.File != "" {
		if t, ok := git.FileWorkTree(h.ev.File); ok {
			n.Root = t
			return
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
	// cd to read or write a file there) is a look in passing: wherever it
	// was before.
	moved := h.old.Root == ""
	switch {
	case h.ev.Name == "PostToolUse" && h.Aid == "" && (h.Tool == "EnterWorktree" || h.Tool == "ExitWorktree"):
		moved, n.StartCwd = true, cwd
	case cwd != h.old.Cwd:
		t, ok := git.WorkTree(cwd)
		edited, _ := git.FileWorkTree(h.old.File)
		started, _ := git.WorkTree(n.StartCwd)
		home := cwd == n.StartCwd || ok && (t == n.ProjectRoot || t == started)
		moved = moved || ok && !home || home && h.old.Root != edited
	}
	if moved {
		n.Root = cwd
		if t, ok := git.WorkTree(cwd); ok {
			n.Root = t
		}
	}
}

// otherConversation: is the event of a conversation other than the one
// the pane's agent (me, when known) is on, as its stored state says? An
// async hook may land late, after the agent has moved on (/clear, /resume, a
// background subagent of the conversation before still at work): its event is
// not this one's.
// An adapter can restrict even synchronous events to the current
// conversation when the CLI delivers them out of order.
func (h *hk) otherConversation(stored agent.Record, me string, currentOnly bool) bool {
	if h.Sid == "" || stored.SessionID == "" || stored.SessionID == h.Sid {
		return false
	}
	return currentOnly || h.ev.Async && (me == "" || me == string(stored.Pid))
}

// fromAgentView: is the event Claude Code's agent view, open in the
// agent's pane, saying that a session in the background waits on you? One
// of the agent's forks says so itself, and when it no longer does; taken
// for the agent's, the wait would outlast your answer.
func (h *hk) fromAgentView(stored agent.Record) bool {
	return h.ev.Ntype == "agent_needs_input" && len(stored.Forks) > 0
}

// mark gives thread st its Worktrunk branch marker, the cell of the state
// it shows (none once that is ended), which the background run sets:
// like the one Worktrunk's own Claude Code plugin sets for the session's
// start directory, but on the worktree the thread really works in.
func mark(st *agent.Record) {
	st.Marker, st.MarkedRoot = "", ""
	if s := st.Lead().State; s != agent.StateEnded {
		st.Marker = s.Cell()
	}
	if os.Getenv("WEAVER_WT_MARKERS") != "0" && st.Marker != "" && st.Root != st.ProjectRoot && files.Exists(st.Root+"/.git") {
		st.MarkedRoot = st.Root
	}
}

// tellChange starts the background run when event, having made next of old,
// changed something shown: the dashboards, the labels or a branch marker are
// to follow.
func tellChange(e *session.Env, event string, old, next agent.Record) {
	b := behind{Session: e.Session, SKey: e.SKey, RexID: e.RexID, RexHere: e.RexHere, Start: event == "SessionStart"}
	// A thread's label is its title (else its task or prompt) and branch.
	b.Labels = b.Start || event == "UserPromptSubmit" || next.Title != old.Title || next.Root != old.Root
	if next.MarkedRoot != old.MarkedRoot {
		b.Unmark = old.MarkedRoot
	}
	if next.MarkedRoot != old.MarkedRoot || next.Marker != old.Marker {
		b.Mark, b.Marker = next.MarkedRoot, next.Marker
	}
	if !b.Labels && b.Unmark == "" && b.Mark == "" && next.State == old.State && next.Waiting == old.Waiting && next.Doing == old.Doing {
		return
	}
	run, err := json.Marshal(b)
	if err != nil {
		return
	}
	c := exec.Command(e.Self, "hook", "--bg")
	c.Env = append(os.Environ(), "WEAVER_BG="+string(run))
	if os.Getenv("WEAVER_DEBUG") != "" {
		if f, err := os.OpenFile(e.StateDir+"/hook.log", os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644); err == nil {
			c.Stderr = f
		}
	}
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	// Not started, Rex catches up at the next event.
	bestEffort(c.Start())
}

// HookMain keeps the original Claude hook commands working.
func HookMain(e *session.Env, args []string) {
	kind, mode := agent.Claude, "sync"
	switch {
	case len(args) == 0:
	case len(args) == 1 && args[0] == "--bg":
		hookBg(e)
		return
	case len(args) == 1 && args[0] == "--async":
		mode = "async"
	case len(args) == 2 && args[0] == "--agent":
		kind = agent.Kind(args[1])
	default:
		return
	}
	// A background session can outlive the pane that started it.
	if (e.MyPane == "" || e.Session == "") && !inBackground() || term.IsTerminal(0) {
		return
	}
	in, _ := io.ReadAll(os.Stdin)
	dispatch(e, kind, mode, in, os.Stdout)
}

func dispatch(e *session.Env, kind agent.Kind, mode string, in []byte, out io.Writer) {
	a, ok := adapter.Lookup(kind)
	if !ok {
		return
	}
	ev, ok := a.Decode(in)
	if !ok {
		return
	}
	if ev.Async {
		mode = "async"
	}
	rc, notes := hook(e, kind, ev, mode, e.MyPane)
	if mode == "sync" {
		bestEffort(reply(out, a, ev.Event, rc, notes))
	}
}

// Record review comments as given only after writing the reply.
func reply(w io.Writer, a adapter.CLI, event string, rc int, notes Notes) error {
	bell := os.Getenv("WEAVER_BELL")
	if bell == "" {
		bell = "1"
	}
	ring := bell == "1" && (rc == 10 || rc == 11) || bell == "needs-you" && rc == 10
	out := a.Output(event, ring, notes.Text)
	if out == "" {
		return nil
	}
	if _, err := io.WriteString(w, out+"\n"); err != nil {
		return err
	}
	notes.Given()
	return nil
}

// orEmpty is s, or an empty list for none: [] in JSON, not null.
func orEmpty[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
