package session

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/robbowland/weaver/internal/files"
	"github.com/robbowland/weaver/internal/rex"
	"github.com/robbowland/weaver/internal/store"
)

// Retire settles the files of a pane whose agent has gone, or is not known
// to run, once the pane has gone too. f is its state file or, its agent
// never having reported, its thread record.
//
// A thread lasts until you close it, so what became of its pane decides
// (rex.FateOf), never a sign that its agent has gone. While Rex shows
// the pane, or cannot say, its files stay as they are. Closed by hand, its
// session running on (its helpers' windows), the thread is closed as x
// closes it: its session ends too. It is forgotten when you ended its agent,
// then its session. Else its session went from under it, or was quit: it is
// kept as lost, to resume. An agent that is no thread goes with its pane.
func (e *Env) Retire(f string) {
	thread := hasThread(f)
	b := strings.TrimSuffix(f, filepath.Ext(f))
	// Waits for another weaver settling it: as weaver starts, its board and what
	// brings lost threads back both do, and the second must find it lost.
	defer store.Lock(b + ".json")()
	release, err := ending(b, 0)
	if err != nil {
		return // opening, or closing already
	}
	defer release()
	// Asked with the lock held: whoever opens the pane has it until that is there.
	fate := e.fate(f)
	if fate == rex.FateUnknown || fate == rex.FateShown {
		return
	}
	if thread && !e.endThread(b, fate) {
		return
	}
	removePaneFiles(b)
}

// hasThread: is there a thread's record beside per-pane file f, or is it f?
func hasThread(f string) bool {
	return files.Exists(strings.TrimSuffix(f, filepath.Ext(f)) + ".thread")
}

// fate is what became of the pane that file f is of. Files of another key
// than Rex's (tmux's and zellij's, from before weaver ran on Rex alone) are
// of sessions that went.
func (e *Env) fate(f string) rex.Fate {
	if !strings.HasPrefix(KeyOfFile(f), rex.Key("")) {
		return rex.FateLost
	}
	return rex.FateOf(e.RexDir(), PaneOfFile(f))
}

// endThread ends the thread of pane files b, whose pane met fate: closed,
// forgotten or kept as lost, as Retire says. False when its files must
// stay for a later look: they cannot be read (it has been closed since, an
// agent that runs on keeping its state), its session would not end, or its
// lost record could not be written.
func (e *Env) endThread(b string, fate rex.Fate) bool {
	th, err := store.ReadThread(b + ".thread")
	if err != nil {
		return false
	}
	st, err := store.ReadState(b + ".json")
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false
	}
	skey := KeyOfFile(b + ".thread")
	switch {
	case fate == rex.FateClosed && rex.Keyed(e.RexDir(), skey).CloseSession(PaneOfFile(b+".thread")) != nil:
		return false
	case th.Keep != "": // weaver ended its pane to keep it
	case fate == rex.FateClosed, fate == rex.FateEnded && endedOnPurpose(st.EndReason):
		return true
	}
	return e.keepLost(skey, st, th)
}

// endedOnPurpose: did the agent end as you asked (/exit, a logout, /clear)?
func endedOnPurpose(reason string) bool {
	switch reason {
	case "prompt_input_exit", "logout", "clear":
		return true
	}
	return false
}

// KeepThreads has the session's threads kept as lost once Rex ends their panes
// in a quit, one whose agent you had ended with the rest; one being put on hold
// is held. If any cannot be, leave the fleet running. On a partial quit, undo is
// for the threads Rex still has.
func (e *Env) KeepThreads() (undo func(), err error) {
	var marked []string
	undo = func() {
		for _, f := range marked {
			if e.fate(f) == rex.FateShown {
				_ = keepAs(f, "", "")
			}
		}
	}
	for _, f := range e.SessionFiles("thread") {
		th, err := store.ReadThread(f)
		if err == nil && th.Keep == "" {
			marked = append(marked, f)
			err = keepAs(f, store.KeepLost, "")
		}
		if err != nil && e.fate(f) == rex.FateShown {
			undo()
			return nil, fmt.Errorf("could not save the thread in pane %s for recovery: %w", PaneOfFile(f), err)
		}
	}
	return undo, nil
}
