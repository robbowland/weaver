package session

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/robbowland/weaver/internal/agent"
	"github.com/robbowland/weaver/internal/files"
	"github.com/robbowland/weaver/internal/jsonx"
	"github.com/robbowland/weaver/internal/mux"
	"github.com/robbowland/weaver/internal/store"
)

// Open makes thread lo the one of pane p, which no agent is in: it writes the
// pane's files, then removes the thread's lost record (file from; "" for a new
// thread), which only one of two that resume it can. The caller then has Rex
// start the agent there, and tells opened whether it did.
//
// Until then no one settles those files (Retire). Should the caller be killed,
// the next to look finds a pane that never came, and keeps its thread as lost,
// or held as it was, like any whose pane has gone. opened does the same for a
// resumed thread that Rex did not open; a new one is no thread then, its caller
// having its task.
func (e *Env) Open(p mux.PaneID, lo store.Lost, from string) (opened func(made bool), err error) {
	f := e.ThreadFile(p)
	b := strings.TrimSuffix(f, ".thread")
	// Waits, for as weaver starts its board settles the pane this thread was in.
	release, err := ending(b, time.Second)
	if errors.Is(err, store.ErrLocked) {
		return nil, errors.New("it is being opened already")
	}
	if err != nil {
		return nil, err
	}
	if files.Exists(f) || files.Exists(e.StateFile(p)) { // two were given the pane Rex brought back
		release()
		return nil, fmt.Errorf("pane %s has an agent already", p)
	}
	th := lo.Thread
	if lo.Held > 0 {
		th.Keep, th.Note = store.KeepHeld, lo.Note
	}
	if err := errors.Join(e.writeState(p, lo.State), store.Write(f, th)); err != nil {
		removePaneFiles(b)
		release()
		return nil, fmt.Errorf("cannot write its records: %w", err)
	}
	if from != "" {
		if err := os.Remove(from); err != nil {
			removePaneFiles(b)
			release()
			return nil, fmt.Errorf("already resumed: %w", err)
		}
	}
	return func(made bool) {
		switch {
		case made && th.Keep != "":
			_ = keepAs(f, "", "") // closing it says anew what to keep it as
		case !made && from == "":
			removePaneFiles(b)
		}
		release()
		if !made && from != "" {
			e.Retire(f)
		}
	}, nil
}

// writeState has the agent that starts in pane p go on from state st
// (agent.Record.Resumed); nothing when there is no conversation to go on with.
func (e *Env) writeState(p mux.PaneID, st agent.Record) error {
	if st.SessionID == "" {
		return nil
	}
	n, err := strconv.Atoi(string(p))
	if err != nil {
		return err
	}
	st = st.Resumed(time.Now().Unix())
	st.Pane = jsonx.Int(n)
	return store.Write(e.StateFile(p), st)
}

// SettleThread settles thread th's pane here, when it has one that has gone,
// and says which pane it is open in, "" for none.
func (e *Env) SettleThread(th store.Thread) mux.PaneID {
	for _, f := range e.SessionFiles("thread") {
		if t, err := store.ReadThread(f); err != nil || t.Dir("") != th.Dir("") {
			continue
		}
		if e.Retire(f); files.Exists(f) {
			return PaneOfFile(f)
		}
	}
	return ""
}
