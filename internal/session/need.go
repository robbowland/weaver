package session

import (
	"cmp"
	"slices"

	"github.com/robbowland/weaver/internal/agent"
	"github.com/robbowland/weaver/internal/mux"
)

// Need is what an agent asks of you, from its row, most pressing first:
// the board's NEEDS YOU holds NeedYou then NeedLook (the rest go under
// their project), its rows go in this order, and the status line counts
// all but NeedNothing. Every view of an agent takes it from here, so none
// says otherwise.
type Need int

const (
	// NeedYou: it waits on you (a dialog, a question, an error).
	NeedYou Need = iota
	// NeedLook: it is done, and you have not looked yet.
	NeedLook
	// NeedWait: it works, or starts (its agent has not reported yet).
	NeedWait
	// NeedNothing: idle, seen, interrupted, exited, or not reporting.
	NeedNothing
)

// startWait is how long a thread's agent has (s) to report before it
// counts as not reporting: its hooks not in place.
const startWait = 120

// Threads are rows as every list and count of threads has them: helpers left
// out, each thread with what its helpers need of you rolled in (Row.Shown).
func Threads(rows []Row) []Row {
	var ts []Row
	for _, r := range rows {
		if !r.Helper() {
			ts = append(ts, r.Shown())
		}
	}
	return ts
}

// Order puts rows in the order you look at them: by what each asks of you, the
// one that has asked longest first; of those that ask nothing, the last to
// change.
func Order(rows []Row, now int64) {
	slices.SortStableFunc(rows, func(a, b Row) int {
		since := cmp.Compare(cmp.Or(a.Since, now), cmp.Or(b.Since, now))
		if a.Need(now) == NeedNothing {
			since = -since
		}
		return cmp.Or(cmp.Compare(a.Need(now), b.Need(now)), since)
	})
}

// Queue is who of rows to go to (alt+1), first to last: those that wait on you,
// helpers too, then the agents done and not looked at yet (a helper done is its
// thread's to look at). Its first is the one the board's first row shows.
func Queue(rows []Row, now int64) []Row {
	var q []Row
	for _, r := range rows {
		if n := r.Need(now); n == NeedYou || n == NeedLook && !r.Helper() {
			q = append(q, r)
		}
	}
	Order(q, now)
	return q
}

// Counts are how many of rows ask what of you, by Need.
func Counts(rows []Row, now int64) (n [NeedNothing + 1]int) {
	for _, r := range rows {
		n[r.Need(now)]++
	}
	return n
}

// Need is what row r asks of you at now (epoch s).
func (r Row) Need(now int64) Need {
	if r.Exited {
		return NeedNothing
	}
	switch r.State {
	case agent.StateNeedsYou:
		return NeedYou
	case agent.StateDone:
		if r.Seen {
			return NeedNothing
		}
		return NeedLook
	case agent.StateWorking:
		return NeedWait
	case agent.StateStarting:
		if now-r.Since < startWait {
			return NeedWait
		}
	case agent.StateIdle, agent.StateInterrupted, agent.StateEnded:
	}
	return NeedNothing
}

// MidTurn: is row r's agent under way at now, so that quitting or
// restarting it would cut a turn short (or leave you a dialog)?
func (r Row) MidTurn(now int64) bool {
	n := r.Need(now)
	return n == NeedYou || n == NeedWait
}

// BackgroundWork: does row r's agent have background tasks or subagents
// at work, which run on after its turn (Esc stops a turn, not them), and
// which its end would end?
func (r Row) BackgroundWork() bool { return r.Bg > 0 || r.Nsub > 0 }

// NotReporting: has row r's thread waited on its agent's first report
// longer than an agent takes?
func (r Row) NotReporting(now int64) bool {
	return !r.Exited && r.State == agent.StateStarting && now-r.Since >= startWait
}

// RowOf is pane p's agent as the board shows it, with when that was;
// false when the session has none there.
func (e *Env) RowOf(p mux.PaneID) (Row, int64, bool) {
	rows, now, _ := e.AgentRows()
	for _, r := range rows {
		if r.Pane == p {
			return r, now, true
		}
	}
	return Row{}, now, false
}

// Called is what row r's agent is called everywhere it is shown: what its
// thread is shown as (Title: store.Thread.Shown), else its prompt.
func (r Row) Called() string {
	return cmp.Or(r.Title, r.Prompt, "new "+string(agent.Recorded(r.Agent))+" session")
}

// Called is what lost thread l is called, as it was when live: what it
// was shown as (Title: store.Thread.Shown), else what it was asked, else
// its branch.
func (l LostRow) Called() string { return cmp.Or(l.Title, l.Task, l.Name) }
