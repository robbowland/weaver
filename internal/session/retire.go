package session

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/robbowland/weaver/internal/agent"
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
	fate := e.fate(f)
	if fate == rex.FateUnknown || fate == rex.FateShown {
		return
	}
	b := strings.TrimSuffix(f, filepath.Ext(f))
	defer store.Lock(b + ".json")()
	release, err := ending(b, 0)
	if err != nil {
		return // closing already
	}
	defer release()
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
	// A state cut short (the machine stopped as it was written) never reads
	// again, and its thread's record says enough.
	st, err := store.ReadState(b + ".json")
	if failed := new(fs.PathError); errors.As(err, &failed) && !errors.Is(err, os.ErrNotExist) {
		return false
	}
	skey := KeyOfFile(b + ".thread")
	switch {
	case fate == rex.FateClosed:
		return rex.Keyed(e.RexDir(), skey).CloseSession(PaneOfFile(b+".thread")) == nil
	case fate == rex.FateEnded && endedOnPurpose(st.EndReason):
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

// KeepExited has threads whose agent you had ended kept as lost, as Rex
// ends their sessions in a quit, like the rest. If any state cannot be
// saved, leave the fleet running.
// On a partial quit, undo restores only threads Rex still has.
func (e *Env) KeepExited(rows []Row) (undo func(), err error) {
	was := map[string]string{}
	undo = func() {
		for f, reason := range was {
			if e.fate(f) != rex.FateShown {
				continue
			}
			store.UpdateState(f, func(st *agent.Record) {
				if st.EndReason == "" {
					st.EndReason = reason
				}
			})
		}
	}
	for _, r := range rows {
		if r.Tnum == 0 || !strings.HasSuffix(r.Sfile, ".json") {
			continue
		}
		var reason string
		saved := store.UpdateState(r.Sfile, func(st *agent.Record) {
			if endedOnPurpose(st.EndReason) {
				reason, st.EndReason = st.EndReason, ""
			}
		})
		if !saved {
			undo()
			return nil, fmt.Errorf("could not save thread %d for recovery", r.Tnum)
		}
		if reason != "" {
			was[r.Sfile] = reason
		}
	}
	return undo, nil
}
