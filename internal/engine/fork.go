package engine

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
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
// processes have its environment, from the pane that started it: their
// REX_BLOCK and REX_SESSION may name another thread's, or ones gone since.
// What names their conversation is the agent's transcript, which says which session its
// conversation continued in (a continued-in record); that session is a
// fork of the agent (its record's forks), its thread's work.

// forkedFrom is the state file of the agent whose fork event ev is of
// (isFork): sf, that of the pane the environment names, or, for a session in
// the background, any agent's of any weaver session. False when it is no
// agent's.
func forkedFrom(e *session.Env, sf string, ev hooks.Input) (string, bool) {
	fs := []string{sf}
	if inBackground() {
		fs = append(fs, e.StateFiles()...)
	}
	for _, f := range fs {
		if r, err := store.ReadState(f); err == nil && isFork(r, ev) {
			return f, true
		}
	}
	return "", false
}

// continuedTail is how much of the end of the agent's transcript is read
// for its continued-in record, written as its conversation moved, before
// the session it moved to started: only the transcript's closing records
// (its title, its costs) follow it then. A session resumed after its agent
// has written more than this since is no longer known.
const continuedTail = 256 << 10

// isFork: is ev, from another process than the agent's whose stored state
// is r, a fork's: one r knows, or one starting that r's transcript says
// its conversation continued in? It starts as the conversation moves, and
// again whenever Claude Code, which stops one left alone, resumes it.
func isFork(r agent.Record, ev hooks.Input) bool {
	if slices.ContainsFunc(r.Forks, func(f agent.Record) bool { return f.SessionID == ev.SessionID }) {
		return true
	}
	starts := ev.Event == "SessionStart" && (ev.Source == "fork" || ev.Source == "resume" && inBackground())
	return starts && continuedIn(r.Transcript, ev.SessionID)
}

// inBackground: does Claude Code run this hook's session in the background?
// It sets CLAUDE_JOB_DIR in each one it does.
func inBackground() bool { return os.Getenv("CLAUDE_JOB_DIR") != "" }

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

// fork folds event ev of a fork, run by process me, into sf, its agent's
// state, under its lock. The fork's record takes the steps an agent's does (run),
// so it has a state, and rings a bell, of its own; its edits move the
// thread's files and root, as the agent's do; its SessionEnd ends it. The
// rest of the pane's agent stays as it was. A prompt of yours to the fork
// carries your review comments, as one to the agent would: the thread's,
// each given once, to whichever you prompt.
func (h *hk) fork(e *session.Env, sf string, ev hooks.Input, me string) (int, Notes) {
	e.ActOn(session.KeyOfFile(sf))
	h.sf, h.Pane = sf, session.PaneOfFile(sf)
	h.SKey, h.Session, h.RexID, h.RexHere = e.SKey, e.Session, e.RexID, e.RexHere
	release := store.Lock(h.sf)
	old, err := store.ReadState(h.sf)
	if err != nil {
		release()
		return 0, Notes{}
	}
	st, i := withFork(old, ev)
	if i < 0 || h.Mode == "async" && !hooks.AsyncGate(ev, st.Forks[i].State) || !h.parse(ev, st.Forks[i]) {
		release()
		return 0, Notes{}
	}
	h.run(e, me)
	if h.State == agent.StateEnded {
		st.Forks = slices.Delete(st.Forks, i, i+1)
	} else {
		st.Forks[i] = h.next()
		st.Forks[i].Files = []string{} // its thread's
	}
	if h.EvFile != "" {
		st.Files = hooks.Files(st.Files, h.EvFile)
		if t, ok := git.FileWorkTree(h.EvFile); ok {
			st.Root = t
		}
	}
	h.mark(&st)
	bestEffort(store.Write(h.sf, st)) // lost, as the agent's own would be
	release()
	// The label and the marker are the thread's: they follow its root.
	h.Root, h.Old.Root, h.Old.Marker, h.Old.MarkedRoot = st.Root, old.Root, old.Marker, old.MarkedRoot
	tellChange(e, h)
	if h.Mode == "sync" && ev.Event == "UserPromptSubmit" && ev.Yours() {
		return h.rc, reviewNotes(e, h.Pane, st.Root)
	}
	return h.rc, Notes{}
}

// withFork is the agent's record r with the fork that event ev is of among
// its forks, and where: one starting joins them, with the turn the agent's
// conversation moved with, or afresh when it is resumed. -1 for none: a
// late event of one that has ended.
func withFork(r agent.Record, ev hooks.Input) (agent.Record, int) {
	sid := oneline.Ctl(ev.SessionID)
	r.Forks = slices.Clone(r.Forks)
	if i := slices.IndexFunc(r.Forks, func(f agent.Record) bool { return f.SessionID == sid }); i >= 0 {
		return r, i
	}
	if ev.Event != "SessionStart" {
		return r, -1
	}
	f := agent.Record{SessionID: sid}
	if ev.Source == "fork" {
		r, f = r.Continued(sid, time.Now().Unix())
	}
	r.Forks = append(r.Forks, f)
	return r, len(r.Forks) - 1
}
