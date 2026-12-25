package wvr

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/robbowland/weaver/internal/files"
	"github.com/robbowland/weaver/internal/mux"
	"github.com/robbowland/weaver/internal/oneline"
	"github.com/robbowland/weaver/internal/session"
	"github.com/robbowland/weaver/internal/store"
)

// The board's edits in place: r (rename), h (hold) and m (move) turn its
// input line into a prompt for the row's thread, `rename 03 › its name` (m's
// for the threads marked, when any are: `move 03 05 › `), the board's
// keys let go so they type; enter does it, esc leaves things as they were.
// The prompt names the thread, so moving the cursor meanwhile changes
// nothing.

// The edits.
const (
	editRename = "rename"
	editHold   = "hold"
	editMove   = "move"
)

var reEditPrompt = regexp.MustCompile(`^(rename|hold|move) (\d+(?: \d+)*) › $`)

// editing is the edit the board's prompt ($FZF_PROMPT) is open for, and
// which thread: its number (m's: their numbers); "" when browsing.
func editing() (kind, which string) {
	m := reEditPrompt.FindStringSubmatch(os.Getenv("FZF_PROMPT"))
	if m == nil {
		return "", ""
	}
	return m[1], m[2]
}

// editKeys are the keys an edit unbinds: those a search does, and the one that
// acts in a search too, which would leave the edit and lose what you typed.
const editKeys = lsKeys + ",ctrl-e"

// browseActs are fzf's actions from an edit (or a search) back to browsing
// the board, with the changes to it that waited meanwhile (Refresh). The
// search for the cleared query is fzf's, after: without waiting for it,
// hiding the input leaves the list filtered by what was typed.
func browseActs(q string) string {
	return "clear-query+enable-search+wait+hide-input+change-prompt(/ )+change-ghost(search threads)+rebind(" + editKeys + ")+" +
		cardUnscrolled + "+transform(COLOR=1 " + q + " _refresh)"
}

// EditMode is `wvr _mode KIND PANE...`: fzf's actions that open the edit
// KIND on the board for the threads of the agents in PANE (one, but for
// move's).
func (e *Env) EditMode(args []string) error {
	kind, p := arg(args, 0), mux.PaneID(arg(args, 1))
	q := session.Quote(e.Self)
	var th store.Thread
	open := "show-input+unbind(" + editKeys + ")+disable-search+change-prompt(" + kind
	for _, a := range args[min(1, len(args)):] {
		var err error
		if th, err = store.ReadThread(e.ThreadFile(mux.PaneID(a))); err != nil || th.Num == 0 {
			fmt.Println("change-footer(" + CGrey + "not a thread yet: a adopts it" + COff + ")")
			return nil
		}
		open += fmt.Sprintf(" %02d", th.Num)
	}
	open += " › )"
	switch kind {
	case editRename:
		name, _ := e.shownName(p)
		fmt.Println(open + "+change-ghost(empty: its agent's title)+transform(" + q + " _hf)+change-query:" + oneline.Line(name))
	case editHold:
		// Its footer says, while you type, if holding stops a turn.
		fmt.Println(open + "+clear-query+change-ghost(what's next, for when you come back)+transform(" + q + " _hf)")
	case editMove:
		// Several start with none: they may be in as many groups.
		if len(args) > 2 {
			th.Group = ""
		}
		fmt.Println(open + "+change-ghost(a group's name, or reviews; empty: its project)+transform(" + q + " _hf)+change-query:" + th.Group)
	default:
		return errors.New("usage: wvr _mode rename|hold|move PANE")
	}
	return nil
}

// EditDone is `wvr _modedone PROMPT TEXT`: the edit PROMPT is open for,
// done with TEXT; then fzf's actions back to browsing. What it cannot do it
// says in the footer.
func (e *Env) EditDone(args []string) error {
	q := session.Quote(e.Self)
	m := reEditPrompt.FindStringSubmatch(arg(args, 0))
	text := oneline.Line(strings.TrimSpace(arg(args, 1)))
	back := browseActs(q)
	if m == nil {
		fmt.Println(back)
		return nil
	}
	if m[1] == editMove {
		for n := range strings.FieldsSeq(m[2]) {
			if p, ok := e.paneOfThread(n); ok {
				if _, err := e.moveThread(p, text); err != nil {
					e.Mux().Say(4000, "weaver: "+n+": "+err.Error())
				}
			}
		}
		e.PushStatus()
		fmt.Println("clear-multi+" + back)
		return nil
	}
	p, ok := e.paneOfThread(m[2])
	if !ok {
		e.Mux().Say(4000, "weaver: that thread has gone")
		fmt.Println(back)
		return nil
	}
	switch m[1] {
	case editRename:
		// The name it shows already (its agent's title, say) stays its
		// agent's: only a new one is yours.
		if cur, _ := e.shownName(p); text != cur {
			bestEffort(e.retitle(p, text))
		}
	case editHold:
		// Its agent takes a moment to end: behind, as close does, and
		// its row moves to HELD when it has; till then, the footer says
		// it is on its way.
		if b := sockBase(); b != "" {
			bestEffort(files.Put(b+".holding", m[2]))
		}
		c := exec.Command(e.Self, "hold", string(p), text)
		if f, err := os.OpenFile(e.StateDir+"/close.log", os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644); err == nil {
			c.Stdout, c.Stderr = f, f
		}
		c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		bestEffort(c.Start())
	}
	fmt.Println(back)
	return nil
}

// Hold is `wvr hold [PANE] [NOTE...]`: the thread of the agent in PANE
// (else this pane's) on hold, with NOTE, what is next: kept as a held
// thread (docs/design.md, Lost threads), its session closed, its
// worktree and branch left as they are. enter on its row under HELD (or
// `wvr resume`) brings it back on its conversation; nothing else does.
func (e *Env) Hold(args []string) error {
	err := e.hold(args)
	if b := sockBase(); err != nil && b != "" { // the board's h (edit), whose footer says it is on its way
		bestEffort(os.Remove(b + ".holding"))
		e.Mux().Say(4000, "weaver: could not hold it, so it stays open: "+tildify(e.StateDir)+"/close.log says why")
	}
	return err
}

func (e *Env) hold(args []string) error {
	if err := e.toWeaverSession(); err != nil {
		return err
	}
	p, args, err := e.leadingPane(args)
	if err != nil {
		return err
	}
	if p == "" && e.MyPane != "" {
		p = e.agentOf(e.MyPane)
	}
	if p == "" {
		return errors.New("usage: wvr hold [pane-id] [note]")
	}
	if !files.Exists(e.ThreadFile(p)) {
		return e.notThread(p)
	}
	panes, ok := e.Panes()
	if !ok {
		return errors.New("could not list the panes: Rex did not answer")
	}
	c := e.closingOf(p, panes)
	c.Keep, c.Note = store.KeepHeld, oneline.Line(strings.TrimSpace(strings.Join(args, " ")))
	return e.closeEach([]closing{c}, panes)
}

// Fold is `wvr _fold ID [PANE [jump]]`: the rows the board's fold row ID
// (m<section>) stands for shown, or folded again (enter on it); with PANE,
// a thread folded away, shown, and the board's next load puts its cursor
// on PANE's row, and with jump (a 1-9 key's) jumps there (Chrome). What is
// unfolded is kept beside the board, one section a line (.unfolded).
func Fold(args []string) {
	b := sockBase()
	sec, ok := strings.CutPrefix(arg(args, 0), "m")
	if b == "" || !ok {
		return
	}
	open, pane := unfolded(b), arg(args, 1)
	if open[sec] && pane == "" {
		delete(open, sec)
	} else {
		open[sec] = true
	}
	keys := slices.Sorted(maps.Keys(open))
	bestEffort(files.Put(b+".unfolded", strings.Join(keys, "\n")))
	if pane != "" {
		if arg(args, 2) == "jump" {
			pane += " jump"
		}
		bestEffort(files.Put(b+".goto", pane))
	}
}

// paneOfThread is the agent's pane of the thread an edit's prompt names
// by its number in this session.
func (e *Env) paneOfThread(which string) (mux.PaneID, bool) {
	n, err := strconv.Atoi(which)
	if err != nil {
		return "", false
	}
	for p, th := range e.liveThreads() {
		if th.Num == n {
			return p, true
		}
	}
	return "", false
}

// liveThreads are this session's threads, by their agent's pane.
func (e *Env) liveThreads() map[mux.PaneID]store.Thread {
	ths := map[mux.PaneID]store.Thread{}
	for _, f := range e.SessionFiles("thread") {
		if th, err := store.ReadThread(f); err == nil {
			ths[session.PaneOfFile(f)] = th
		}
	}
	return ths
}
