package wvr

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"github.com/robbowland/weaver/internal/cli"
	"github.com/robbowland/weaver/internal/git"
	"github.com/robbowland/weaver/internal/mux"
	"github.com/robbowland/weaver/internal/oneline"
	"github.com/robbowland/weaver/internal/store"
)

// Rename is `wvr rename [PANE] [NAME...]`: the thread of the agent in PANE
// (else the one this pane belongs to: the agent's, or its review panel's)
// called NAME on the board and on its window, in place of the
// title its agent gives it; asked for when not given. An empty name gives
// the agent's title back.
func (e *Env) Rename(args []string) error {
	p, _, args, err := e.threadArg("rename [pane-id] [name]", args)
	if err != nil {
		return err
	}
	name := strings.Join(args, " ")
	if len(args) == 0 {
		n, ok := e.ask(formLabel("RENAME"), "name", e.shownName(p), "its agent's title", nameAbout+"its agent's title", "RENAME", "CANCEL")
		if !ok {
			return cli.ErrCancelled
		}
		name = n
	}
	return e.retitle(p, oneline.Line(strings.TrimSpace(name)))
}

// AgentTitle is `wvr title [--new-topic] TITLE...`, which a thread's agent
// runs in its pane: its thread called TITLE on the board, its window and
// Rex's sidebar, unless you named it, which it keeps; with --new-topic,
// for the new topic its conversation moved to, in place of your name too
// (store.Thread.NewTopic). No pane argument: a title may start with a
// number.
func (e *Env) AgentTitle(args []string) error {
	const usage = "title [--new-topic] title (in a thread's agent)"
	newTopic := len(args) > 0 && args[0] == "--new-topic"
	if newTopic {
		args = args[1:]
	}
	title := oneline.Line(strings.TrimSpace(strings.Join(args, " ")))
	if title == "" {
		return errors.New("usage: wvr " + usage)
	}
	p, _, _, err := e.threadArg(usage, nil)
	if err != nil {
		return err
	}
	yours := ""
	err = store.UpdateThread(e.ThreadFile(p), func(th *store.Thread) {
		switch {
		case newTopic:
			th.NewTopic(title)
		case !th.AgentNames(title):
			yours = th.Title
		}
	})
	if err != nil {
		return err
	}
	if yours != "" {
		fmt.Printf("weaver: you named this thread %q: it keeps your name\n", yours)
		return nil
	}
	e.PushStatusAndLabels()
	fmt.Printf("weaver: this thread is now called %q\n", title)
	return nil
}

// RenameBranch is `wvr branch [PANE] NAME`: the branch of the thread of
// the agent in PANE (else the one this pane belongs to) renamed NAME
// (renameBranch), then the windows relabelled and the boards reloaded.
func (e *Env) RenameBranch(args []string) error {
	const usage = "branch [pane-id] name"
	p, th, words, err := e.threadArg(usage, args)
	if err != nil {
		return err
	}
	if len(words) != 1 {
		return errors.New("usage: wvr " + usage)
	}
	name := words[0]
	old, err := e.renameBranch(p, th, name)
	if err != nil {
		return err
	}
	e.PushStatusAndLabels()
	fmt.Printf("weaver: %s is now %s\n", old, name)
	return nil
}

// renameBranch renames the branch that th, the thread whose agent is pane p, is
// on to name, in git and in its record, which the board and its close card go
// by: the name it had. Its worktree keeps its directory, which its agent works
// in. Refused once the remote has the branch: a pull request on it keeps the old
// name.
func (e *Env) renameBranch(p mux.PaneID, th store.Thread, name string) (string, error) {
	old := branchOf(th)
	if rm := git.PreferredRemote(th.Repo); rm != "" && git.HasRemoteBranch(th.Repo, rm, old) {
		return "", fmt.Errorf("%s is on %s already: a pull request on it would keep the old name", old, rm)
	}
	if out, err := exec.Command("git", "-C", th.Worktree, "branch", "-m", old, name).CombinedOutput(); err != nil {
		return "", errors.New(strings.TrimSpace(string(out)))
	}
	err := store.UpdateThread(e.ThreadFile(p), func(th *store.Thread) {
		if th.Name == th.Branch {
			th.Name = name
		}
		th.Branch = name
	})
	if err != nil {
		return "", fmt.Errorf("renamed in git, but %w", err)
	}
	return old, nil
}

var errNotThread = errors.New("its agent is no thread: adopt it first (wvr adopt)")

// notThread is the error for the agent in pane p having no thread. Run in
// a helper's own pane (session.Row.Helper), it says the thread is the
// agent's that started it, since adopting the helper would take it out of
// that thread; else, to adopt it (errNotThread).
func (e *Env) notThread(p mux.PaneID) error {
	if p != e.MyPane {
		return errNotThread
	}
	rows, _ := e.AgentRows()
	for _, r := range rows {
		if r.Pane == p && r.Helper() {
			return fmt.Errorf("this agent is a helper: thread %02d belongs to the agent that started it", r.Thread)
		}
	}
	return errNotThread
}

// shownName is what the board calls the thread of the agent in pane p now
// (store.Thread.Shown).
func (e *Env) shownName(p mux.PaneID) string {
	th, _ := store.ReadThread(e.ThreadFile(p))
	st, _ := store.ReadState(e.StateFile(p))
	return oneline.Line(th.Shown(st.Title))
}

// retitle sets the title of the thread whose agent is pane p ("" for none:
// its agent's own), and relabels its window and the boards.
func (e *Env) retitle(p mux.PaneID, title string) error {
	if err := store.UpdateThread(e.ThreadFile(p), func(th *store.Thread) { th.Title = title }); err != nil {
		return err
	}
	e.PushStatusAndLabels()
	return nil
}

// nameAbout says what a name is, before what an empty one gives.
const nameAbout = "what the board and its window call it; empty, "
