package engine

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"reflect"
	"slices"
	"time"

	"github.com/robbowland/weaver/internal/agent"
	"github.com/robbowland/weaver/internal/git"
	"github.com/robbowland/weaver/internal/hooks"
	"github.com/robbowland/weaver/internal/oneline"
	"github.com/robbowland/weaver/internal/session"
	"github.com/robbowland/weaver/internal/store"
)

// A conversation its agent moves to the background goes on in a session
// of its own (SessionStart's source "fork"), run by Claude Code's daemon
// outside the agent's pane, while the agent stays in it. The daemon's
// processes have its environment, from the pane that started it, whichever
// thread's that is: their REX_BLOCK names a pane, not their conversation.
// What names it is the agent's transcript, which says which session its
// conversation continued in (a continued-in record); that session is a
// fork of the agent (its record's forks), its thread's work.

// continuedTail is how much of the end of the agent's transcript is read
// for its continued-in record, written as its conversation moved, before
// the session it moved to started: only the transcript's closing records
// (its title, its costs) follow it then.
const continuedTail = 256 << 10

// isFork: is ev, from another process than the agent's whose stored state
// is r, a fork's: one r knows, or one starting that r's transcript says
// its conversation continued in?
func isFork(r agent.Record, ev hooks.Input) bool {
	if slices.ContainsFunc(r.Forks, func(f agent.Fork) bool { return f.SessionID == ev.SessionID }) {
		return true
	}
	return ev.Event == "SessionStart" && ev.Source == "fork" && continuedIn(r.Transcript, ev.SessionID)
}

// continuedIn: does transcript f say its conversation continued in
// session sid?
func continuedIn(f, sid string) bool {
	if f == "" || sid == "" {
		return false
	}
	fh, err := os.Open(f)
	if err != nil {
		return false
	}
	defer func() { _ = fh.Close() }()
	st, err := fh.Stat()
	if err != nil {
		return false
	}
	tail := make([]byte, min(st.Size(), continuedTail))
	if _, err := fh.ReadAt(tail, st.Size()-int64(len(tail))); err != nil && err != io.EOF {
		return false
	}
	for _, l := range bytes.Split(tail, []byte("\n")) {
		if !bytes.Contains(l, []byte(sid)) {
			continue
		}
		var rec struct {
			Type string `json:"type"`
			In   string `json:"continuedInSessionId"`
		}
		if json.Unmarshal(l, &rec) == nil && rec.Type == "continued-in" && rec.In == sid {
			return true
		}
	}
	return false
}

// fork folds event ev of a fork into the stored state, under its lock
// (forkEvent): the pane's agent stays the pane's, its state its own. A
// prompt of yours to the fork carries your review comments, as one to the
// agent would: the thread's, each given once, to whichever you prompt.
func (h *hk) fork(e *session.Env, ev hooks.Input) (int, Notes) {
	release := store.Lock(h.sf)
	if blockReplaced(e, h.Pane) {
		release()
		return 0, Notes{}
	}
	old, err := store.ReadState(h.sf)
	if err != nil {
		release()
		return 0, Notes{}
	}
	st := forkEvent(old, ev, time.Now().Unix())
	if !reflect.DeepEqual(st, old) {
		bestEffort(store.Write(h.sf, st)) // lost, as the agent's own would be
	}
	release()
	// A root moved labels the thread's window again; the agent's state,
	// and so the board's counts and markers, are as they were.
	if st.Root != old.Root {
		spawnBg(e, &hk{Pane: h.Pane, SKey: h.SKey, Session: h.Session, RexID: h.RexID, RexHere: h.RexHere,
			Event: ev.Event, Old: old, Same: true, State: old.State, Title: old.Title, Waiting: old.Waiting,
			Doing: old.Doing, Marker: old.Marker, MarkDir: old.MarkedRoot, Root: st.Root})
	}
	if h.Mode == "sync" && ev.Event == "UserPromptSubmit" && ev.Yours() {
		return 0, reviewNotes(e, h.Pane, st.Root)
	}
	return 0, Notes{}
}

// forkEvent is r after event in of its fork: the fork's subagents and
// tasks, kept as its own; the thread's files and root, which its edits
// move as the agent's do; its SessionEnd ends it. Nothing else of the
// agent's changes.
func forkEvent(r agent.Record, in hooks.Input, now int64) agent.Record {
	sid := oneline.Ctl(in.SessionID)
	r.Forks = slices.Clone(r.Forks)
	i := slices.IndexFunc(r.Forks, func(f agent.Fork) bool { return f.SessionID == sid })
	switch {
	case in.Event == "SessionEnd":
		if i >= 0 {
			r.Forks = slices.Delete(r.Forks, i, i+1)
		}
		return r
	case i < 0 && in.Event == "SessionStart":
		r.Forks = append(r.Forks, agent.Fork{SessionID: sid})
		i = len(r.Forks) - 1
	case i < 0:
		// A late async event of a fork that has ended.
		return r
	}
	f := &r.Forks[i]
	f.Subagents = orEmpty(hooks.Subagents(f.Subagents, in, oneline.Ctl(in.AgentID), now))
	f.Tasks = orEmpty(hooks.Tasks(f.Tasks, in))
	if file := oneline.Ctl(in.EditFile()); file != "" {
		r.Files = hooks.Files(r.Files, file)
		if t, ok := git.FileWorkTree(file); ok {
			r.Root = t
		}
	}
	return r
}
