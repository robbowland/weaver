package session

import (
	"cmp"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/robbowland/weaver/internal/adapter"
	"github.com/robbowland/weaver/internal/agent"
	"github.com/robbowland/weaver/internal/files"
	"github.com/robbowland/weaver/internal/jsonx"
	"github.com/robbowland/weaver/internal/mux"
	"github.com/robbowland/weaver/internal/oneline"
	"github.com/robbowland/weaver/internal/process"
	"github.com/robbowland/weaver/internal/store"
)

// Panes lists the session's panes, retried twice: an empty answer is no
// answer.
func (e *Env) Panes() ([]mux.Pane, bool) {
	for range 3 {
		if ps, err := e.Mux().Panes(); err == nil && len(ps) > 0 {
			return ps, true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return nil, false
}

// PaneIn is pane p among ps, panes as a multiplexer listed them (once for
// all an operation looks up: on Rex each list is a snapshot).
func PaneIn(ps []mux.Pane, p mux.PaneID) (mux.Pane, bool) {
	for _, q := range ps {
		if q.ID == p {
			return q, true
		}
	}
	return mux.Pane{}, false
}

// Row is an agent of the session as the board, the status line and the
// navigation show it: its text with control characters made spaces.
type Row struct {
	State                                                             agent.State
	Pane                                                              mux.PaneID
	Window                                                            mux.WindowID
	Session                                                           string // the Rex session its pane is in, as Rex lists it
	Root, Prompt, Waiting, Title, Pid, Pstart, Sfile, Last, File, Sid string
	WindowName, SessionName, Bgtasks, Tname                           string
	Agent                                                             agent.Kind
	Since                                                             int64 // epoch s
	Seen                                                              bool
	Bg, Nsub, Turn                                                    int    // background tasks, subagents
	Tdone, Ttotal                                                     int    // its tasks
	Tnum                                                              int    // its thread's number; 0 for none
	Thread                                                            int    // the thread it is of: its own, or a helper's (rollUp); 0 for none
	Via                                                               *Row   // on a thread's agent: its helper that has needed you longest, nil for none (rollUp)
	Review                                                            bool   // its thread is under REVIEWS (store.Thread.UnderReviews)
	Exited                                                            bool   // its agent has exited and left its pane (kept: R starts it again, x closes it)
	Doing                                                             string // the command it runs now
}

// AgentRows are the session's agents: from their
// state files, refined by Claude Code's own session files, and the threads
// whose agent has not reported yet. Agents gone (their pane closed, or their
// process dead without a SessionEnd) are retired on the way. Its second
// value is the time the rows were made (epoch s). None when Rex does not
// say which panes the session has.
func (e *Env) AgentRows() ([]Row, int64) {
	rows, _, now, _ := e.agentRows()
	return rows, now
}

// QuitRows includes threads whose agent ended before Rex reported the
// pane exited. Recovery needs those even while the board hides them.
// The last result says whether Rex and the records gave a complete list.
func (e *Env) QuitRows() ([]Row, int64, bool) {
	rows, ending, now, complete := e.agentRows()
	return append(rows, ending...), now, complete
}

func (e *Env) agentRows() (rows, ending []Row, now int64, complete bool) {
	now = time.Now().Unix()
	entries, err := os.ReadDir(e.StateDir)
	if err != nil {
		return nil, nil, now, errors.Is(err, os.ErrNotExist)
	}
	jsons := e.sessionFiles(entries, "json")
	threads := e.sessionFiles(entries, "thread")
	if len(jsons)+len(threads) == 0 {
		return nil, nil, now, true
	}
	panes, ok := e.Panes()
	if !ok {
		return nil, nil, now, false
	}
	byID := map[mux.PaneID]*mux.Pane{}
	trusted := e.MyPane == ""
	for i := range panes {
		id := panes[i].ID
		byID[id] = &panes[i]
		if id == e.MyPane {
			trusted = true
		}
	}
	profiles := map[string]map[string]claudeSession{}
	have := map[string]bool{}
	for _, f := range jsons {
		have[f] = true
	}
	type gone struct {
		f, pid, start string
		st            agent.State
	}
	var gones []gone
	var pids []int
	complete = true
	for _, f := range jsons {
		s, err := store.ReadState(f)
		if err != nil {
			if byID[PaneOfFile(f)] != nil {
				complete = false
			}
			continue
		}
		t, terr := store.ReadThread(strings.TrimSuffix(f, ".json") + ".thread")
		p := byID[paneOfNum(s.Pane)]
		if p == nil {
			g := gone{f, oneline.Line(string(s.Pid)), oneline.Line(s.ProcStart), s.State}
			gones = append(gones, g)
			if n, err := strconv.Atoi(g.pid); err == nil {
				pids = append(pids, n)
			}
			continue
		}
		if terr != nil && !errors.Is(terr, os.ErrNotExist) {
			complete = false
		}
		if s.State == agent.StateEnded && !p.Exited {
			if t.Num > 0 && endedOnPurpose(s.EndReason) {
				ending = append(ending, Row{Pane: p.ID, Tnum: t.Num, State: s.State, Sfile: f})
			}
			continue
		}
		e.dropGoneForks(f, &s)
		var live map[string]claudeSession
		if agent.Recorded(s.Agent, t.Agent) == agent.Claude {
			dir := e.ClaudeDir
			if t.Profile != nil {
				claude, _ := adapter.Lookup(agent.Claude)
				dir = claude.Dir(*t.Profile)
			}
			if profiles[dir] == nil {
				profiles[dir] = claudeLive(dir)
			}
			live = profiles[dir]
		}
		for i, k := range s.Forks {
			s.Forks[i] = refined(k, live, now)
		}
		if !p.Exited {
			s = refined(s, live, now)
		}
		// Its state, and what it was asked, does and said, are those of the
		// conversation you are in: the agent's, or one in the background.
		lead := s.Lead()
		r := Row{Pane: paneOfNum(s.Pane), Window: p.Window, Session: p.Session,
			State: agent.State(oneline.Line(string(cmp.Or(lead.State, agent.StateIdle))))}
		// Where it is: as its agent said, else its thread's worktree (an
		// agent restarted, or brought back, before it has said).
		r.Root = oneline.Line(cmp.Or(s.Root, s.Cwd, t.Worktree))
		r.Since = lead.TS
		if lead.Since != "" {
			r.Since = int64(jsonx.NumberOr(lead.Since, 0))
		}
		r.Seen = lead.Seen
		r.Prompt = oneline.Line(lead.Prompt)
		r.Waiting = oneline.Line(lead.Waiting)
		r.Bg = lead.Background
		// What its thread is shown as (store.Thread.Shown), its
		// conversation's title among its names.
		r.Title = oneline.Line(t.Shown(s.Title))
		r.Review = t.UnderReviews()
		r.Nsub = len(s.AllSubagents())
		r.Pid = oneline.Line(string(s.Pid))
		r.Pstart = oneline.Line(s.ProcStart)
		r.Sfile = f
		r.Turn = s.Turn
		r.Last = oneline.Line(lead.LastMessage)
		d, ts := 0, s.AllTasks()
		for _, x := range ts {
			if x.Done {
				d++
			}
		}
		r.Tdone, r.Ttotal = d, len(ts)
		r.File = oneline.Line(filepath.Base(lead.File))
		if lead.File == "" {
			r.File = ""
		}
		r.Sid = oneline.Line(s.SessionID)
		r.WindowName, r.SessionName = oneline.Line(p.WindowName), oneline.Line(p.SessionName)
		r.Agent = agent.Kind(oneline.Line(string(agent.Recorded(s.Agent, t.Agent))))
		r.Bgtasks = oneline.Line(lead.BackgroundTasks)
		r.Doing = oneline.Line(lead.Doing)
		if terr == nil {
			r.Tname, r.Tnum = oneline.Line(t.Name), t.Num
		}
		r.Exited = p.Exited
		if n, err := strconv.Atoi(r.Pid); err == nil && !r.Exited {
			pids = append(pids, n)
		}
		rows = append(rows, r)
	}
	// A thread whose agent has not reported yet (or never will: it exited
	// at once, its pane kept).
	for _, f := range threads {
		if have[strings.TrimSuffix(f, ".thread")+".json"] {
			continue
		}
		t, err := store.ReadThread(f)
		if err != nil || t.Pane == nil {
			if byID[PaneOfFile(f)] != nil {
				complete = false
			}
			continue
		}
		pane := paneOfNum(*t.Pane)
		p := byID[pane]
		if p == nil {
			continue
		}
		since := t.Created
		if since == 0 {
			since = now
		}
		rows = append(rows, Row{Pane: pane, Window: p.Window, Session: p.Session, State: agent.StateStarting,
			Root: oneline.Line(t.Worktree), Since: since, Prompt: oneline.Line(t.Task), Sfile: f,
			WindowName: oneline.Line(p.WindowName), SessionName: oneline.Line(p.SessionName), Agent: agent.Kind(oneline.Line(string(agent.Recorded(t.Agent)))),
			Tname: oneline.Line(t.Name), Tnum: t.Num, Title: oneline.Line(t.Shown("")), Review: t.UnderReviews(),
			Exited: p.Exited})
	}
	starts := process.Starts(pids)
	l := e.newLives()
	for _, g := range gones {
		if !trusted {
			continue
		}
		// A closed thread's agent can report its end and still run.
		closed := !files.Exists(strings.TrimSuffix(g.f, ".json") + ".thread")
		if process.StillRuns(g.pid, g.start, starts) && g.pid != "" && (g.st != agent.StateEnded || closed) {
			continue
		}
		l.retire(g.f, g.pid)
	}
	out := rows[:0]
	for _, r := range rows {
		if !r.Exited && r.Pid != "" && !process.StillRuns(r.Pid, r.Pstart, starts) {
			// Killed without a SessionEnd: it is not coming back (a thread
			// lost with its session is kept, to resume).
			l.retire(r.Sfile, r.Pid)
			continue
		}
		out = append(out, r)
	}
	rollUp(out)
	return out, ending, now, complete
}

// dropGoneForks takes out of state s, file f's, the conversations in the
// background whose process has gone without a SessionEnd: killed, at work,
// one would show as its thread's state for good.
func (e *Env) dropGoneForks(f string, s *agent.Record) {
	gone := func(k agent.Record) bool { return !process.StillRuns(string(k.Pid), k.ProcStart, nil) }
	if !slices.ContainsFunc(s.Forks, gone) {
		return
	}
	s.Forks = slices.DeleteFunc(s.Forks, gone)
	store.UpdateState(f, func(st *agent.Record) { st.Forks = slices.DeleteFunc(st.Forks, gone) })
}

// rollUp gives each helper its thread, and each thread's agent the helper
// of it that has needed you longest (Via), which Shown rolls into it. A
// helper is an agent with no thread whose pane is in a thread's session.
func rollUp(rows []Row) {
	agentOf := map[string]int{} // a thread's session: its agent's row
	for i, r := range rows {
		if r.Tnum > 0 && r.Session != "" {
			agentOf[r.Session], rows[i].Thread = i, r.Tnum
		}
	}
	for i, r := range rows {
		t, ok := agentOf[r.Session]
		if r.Tnum > 0 || !ok {
			continue
		}
		rows[i].Thread = rows[t].Tnum
		if v := rows[t].Via; r.State == agent.StateNeedsYou && !r.Exited && (v == nil || r.Since < v.Since) {
			h := rows[i]
			rows[t].Via = &h
		}
	}
}

// rolled: does r show its helper's wait (Via), not its own?
func (r Row) rolled() bool { return r.Via != nil && (r.State != agent.StateNeedsYou || r.Exited) }

// Waiter is the pane whose wait r shows (Shown): its helper's when that is
// why it needs you, else its own. A jump to r goes there.
func (r Row) Waiter() mux.PaneID {
	if r.rolled() {
		return r.Via.Pane
	}
	return r.Pane
}

// Helper: is r a thread's helper (rollUp)?
func (r Row) Helper() bool { return r.Tnum == 0 && r.Thread > 0 }

// Shown is r as its thread shows wherever threads are listed (the board,
// the views, the counts): a thread's agent with what its helpers need of
// you rolled in. One whose helper needs you (Via) needs you, saying which
// helper waits on what and since when, though its own agent works, is done
// or has exited.
func (r Row) Shown() Row {
	if !r.rolled() {
		return r
	}
	v := *r.Via
	r.State, r.Since, r.Exited = agent.StateNeedsYou, v.Since, false
	r.Waiting = cmp.Or(v.WindowName, v.Called()) + ": " + cmp.Or(v.Waiting, "input")
	return r
}

// claudeSession is Claude Code's own record of a session it runs
// (~/.claude/sessions/<pid>.json): its status, which the hooks cannot
// report.
type claudeSession struct {
	Pid             jsonx.Text `json:"pid"`
	SessionID       string     `json:"sessionId"`
	Status          string     `json:"status"`          // busy, waiting, idle
	StatusUpdatedAt float64    `json:"statusUpdatedAt"` // epoch ms
	WaitingFor      string     `json:"waitingFor"`
	ProcStart       string     `json:"procStart"`
}

// refined is s as Claude Code's own session file has it (live: claudeLive),
// which says more than the hooks can: a long tool you approved is work, a
// dialog no hook reported needs you, quiet after Esc is interrupted. s as
// it is when it has none.
func refined(s agent.Record, live map[string]claudeSession, now int64) agent.Record {
	c, ok := live[string(s.Pid)]
	if agent.Recorded(s.Agent) != agent.Claude || !ok || c.SessionID != s.SessionID {
		return s
	}
	changed := math.Floor(c.StatusUpdatedAt / 1000)
	switch {
	case s.State == agent.StateNeedsYou && c.Status == "busy" && changed > jsonx.NumberOr(s.Since, 0):
		s.State = agent.StateWorking
	case s.State != agent.StateNeedsYou && c.Status == "waiting" && changed >= float64(s.TS):
		s.State, s.Waiting = agent.StateNeedsYou, cmp.Or(c.WaitingFor, "input")
	case s.State == agent.StateWorking && c.Status == "idle" && s.Background == 0 && changed > float64(s.TS) && float64(now)-changed > 3:
		s.State = agent.StateInterrupted
	default:
		return s
	}
	s.Since = json.Number(strconv.FormatInt(int64(changed), 10))
	return s
}

// ClaudeRunning maps active conversation IDs in this profile to their pids.
func ClaudeRunning(dir string) map[string]string {
	m := map[string]string{}
	for pid, c := range claudeLive(dir) {
		if c.SessionID != "" && process.StillRuns(pid, c.ProcStart, nil) {
			m[c.SessionID] = pid
		}
	}
	return m
}

// claudeLive are the Claude Code sessions running on this machine, from
// their ~/.claude/sessions/<pid>.json files (each one line), by pid.
func claudeLive(dir string) map[string]claudeSession {
	m := map[string]claudeSession{}
	ents, err := os.ReadDir(dir + "/sessions")
	if err != nil {
		return m
	}
	for _, d := range ents {
		if !strings.HasSuffix(d.Name(), ".json") {
			continue
		}
		l, err := files.FirstLine(dir + "/sessions/" + d.Name())
		if err != nil {
			continue
		}
		var c claudeSession
		if jsonx.Decode([]byte(l), &c) != nil || c.Pid == "" {
			continue
		}
		m[string(c.Pid)] = c
	}
	return m
}

// LostRow is a thread lost with its session, or held: Held (epoch s) and
// Note when you put it on hold.
type LostRow struct {
	File, Sid, Name, Num, Dir, Lost, Skey, Task, Title string
	Held, Note, Target                                 string
	lost                                               float64
}

const threadPrefix = "thread-"

// IsLostID distinguishes a Weaver selector from a name even after the
// selected thread has been resumed or forgotten.
func IsLostID(target string) bool {
	id, ok := strings.CutPrefix(target, threadPrefix)
	return ok && store.IsThreadID(id)
}

// The record and its selector stay the same when a CLI first reports
// its conversation or changes to another one.
func lostID(th store.Thread, sid string) string {
	if th.ID != "" {
		return threadPrefix + th.ID
	}
	return cmp.Or(sid, threadPrefix+strconv.FormatInt(th.Created, 10)+"-"+strconv.Itoa(th.Num))
}

// LostRows are the lost threads, newest first.
func (e *Env) LostRows() []LostRow {
	ents, err := os.ReadDir(e.LostDir)
	if err != nil {
		return nil
	}
	var rs []LostRow
	for _, d := range ents {
		if !strings.HasSuffix(d.Name(), ".json") {
			continue
		}
		f := e.LostDir + "/" + d.Name()
		lo, err := store.ReadLost(f)
		if err != nil {
			continue
		}
		// Hold saves the note before closing. Offer it only once the original is gone.
		if lo.Held > 0 && lo.Thread.Pane != nil {
			base := e.StateDir + "/" + lo.Key() + "_" + string(paneOfNum(*lo.Thread.Pane))
			live, err := store.ReadThread(base + ".thread")
			if !errors.Is(err, os.ErrNotExist) && (err != nil || live.ID == lo.Thread.ID) {
				continue
			}
		}
		st := lo.State
		num := ""
		if lo.Thread.Num > 0 {
			num = strconv.Itoa(lo.Thread.Num)
		}
		r := LostRow{File: f, Target: lostID(lo.Thread, st.SessionID), Sid: oneline.Line(st.SessionID), Name: oneline.Line(lo.Thread.Name), Num: num,
			Dir: oneline.Line(lo.Dir()), Lost: strconv.Itoa(int(lo.Lost)), Skey: oneline.Line(lo.Key()),
			// Shown as it was shown, else as asked.
			Task: oneline.Line(lo.Task()), Title: oneline.Line(lo.Thread.Shown(st.Title)),
			Note: oneline.Line(lo.Note)}
		if lo.Held > 0 {
			r.Held = strconv.Itoa(int(lo.Held))
		}
		r.lost, _ = strconv.ParseFloat(r.Lost, 64)
		rs = append(rs, r)
	}
	// sort -t US -k6,6nr: newest first; equal times by the whole line.
	line := func(r LostRow) string {
		return strings.Join([]string{r.File, r.Sid, r.Name, r.Num, r.Dir, r.Lost, r.Skey, r.Task, r.Title}, "\x1f")
	}
	sort.SliceStable(rs, func(i, j int) bool {
		if rs[i].lost != rs[j].lost {
			return rs[i].lost > rs[j].lost
		}
		return line(rs[i]) < line(rs[j])
	})
	return rs
}

// Retire: the agent of state file f (pid) is gone: its thread lost with its
// session is kept, anything else forgotten. When whether its session went
// cannot be told (Rex not answering), nothing yet: a later look decides.
// A pass over many files keeps one lives for them all.
func (e *Env) Retire(f, pid string) { e.newLives().retire(f, pid) }

// LostCheck: is the dead agent of state file f a thread lost with its
// session? Not when that cannot be told (lives.lostCheck).
func (e *Env) LostCheck(f string) bool {
	lost, known := e.newLives().lostCheck(f)
	return lost && known
}

// Lose keeps the thread of the agent whose state file is f as lost, then
// removes its files; only if its pid is still pid when we hold its lock.
func (e *Env) Lose(f, pid string) bool {
	if !files.Exists(f) {
		return true
	}
	defer store.Lock(f)()
	if Peek(f).Pid != pid {
		return true
	}
	b := strings.TrimSuffix(f, ".json")
	release, err := ending(b, 0)
	if err != nil {
		return false
	}
	defer release()
	st, err := store.ReadState(f)
	if err != nil {
		return false
	}
	th, err := store.ReadThread(b + ".thread")
	if err != nil || !e.keepLost(KeyOfFile(f), st, th) {
		return false
	}
	removePaneFiles(b)
	return true
}

// LoseThread keeps the thread of record f, whose agent never reported (it
// has no state), as lost with its session, then removes its files.
func (e *Env) LoseThread(f string) {
	b := strings.TrimSuffix(f, ".thread")
	release, err := ending(b, 0)
	if err != nil {
		return
	}
	defer release()
	th, err := store.ReadThread(f)
	if err != nil || !e.keepLost(KeyOfFile(f), agent.Record{}, th) {
		return
	}
	removePaneFiles(b)
}

// keepLost saves the thread with its last known state. Without a
// conversation ID it starts afresh in its directory on resume.
func (e *Env) keepLost(skey string, st agent.Record, th store.Thread) bool {
	return e.writeLost(skey, st, th, 0, "")
}

func (e *Env) lostFile(skey string, th store.Thread, sid string) string {
	return e.LostDir + "/" + skey + "_" + lostID(th, sid) + ".json"
}

// writeLost writes the lost record of a thread (held when you put it on
// hold, with your note).
func (e *Env) writeLost(skey string, st agent.Record, th store.Thread, held int64, note string) bool {
	st.SessionID = cmp.Or(st.SessionID, th.SessionID)
	st.Agent = agent.Recorded(st.Agent, th.Agent)
	f := e.lostFile(skey, th, st.SessionID)
	// A thread you held stays held, with your note: kept as lost later
	// (its session going as it closed) it is never merely lost.
	old, err := store.ReadLost(f)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false
	}
	if old.Held > 0 && held == 0 {
		held, note = int64(old.Held), old.Note
	}
	rec := store.Lost{Lost: jsonx.Int(time.Now().Unix()), SKey: skey, State: st, Thread: th, Held: jsonx.Int(held), Note: note}
	return store.Write(f, rec) == nil
}

// Hold keeps the thread of the agent whose state file is f as held: a lost
// record you made, with note (what is next), which nothing brings back on
// its own. Its files stay, for closing it to forget. False when its agent
// is no thread, or the record could not be written.
func (e *Env) Hold(f, note string) bool {
	defer store.Lock(f)()
	b := strings.TrimSuffix(f, ".json")
	th, err := store.ReadThread(b + ".thread")
	if err != nil {
		return false
	}
	// One whose agent never reported has no state: its record says enough.
	st, _ := store.ReadState(f)
	return e.writeLost(KeyOfFile(f), st, th, time.Now().Unix(), note)
}

// Forget removes the files of the agent whose state file is f; only if
// its pid is still pid when we hold its lock.
func (e *Env) Forget(f, pid string) { e.forget(f, pid, nil) }

// Restarting has the state file f of an agent being started again in its
// pane name no agent, as of now, till the pane's new agent writes its
// own: a look at the rows would take the old agent's pid, dead in a pane
// that runs on, for one killed there, its thread closed (retire); and gc
// would take an agent that ended an hour ago, its pid gone, for one to
// forget. Undo names its agent again, for a start that did not happen:
// unless a new agent has written its own since.
func (e *Env) Restarting(f string) (undo func()) {
	var was agent.Record
	store.UpdateState(f, func(r *agent.Record) {
		was = *r
		r.Pid, r.ProcStart, r.TS = "", "", time.Now().Unix()
	})
	return func() {
		store.UpdateState(f, func(r *agent.Record) {
			if r.Pid == "" {
				r.Pid, r.ProcStart, r.TS = was.Pid, was.ProcStart, was.TS
			}
		})
	}
}

// ending takes the lock a process holds while it closes, loses or forgets
// the agent of pane files b. The kernel releases the lock of a process that
// is killed, which leaves the thread for the next one to end.
func ending(b string, wait time.Duration) (release func(), err error) {
	return store.TryLock(b+".ending", wait)
}

// CloseAgent ends the thread of the agent whose state file is f with end,
// waits for the agent with exits, then removes the thread's files. If end
// fails the thread stays open. Once end succeeds the thread is closed, even
// if this process is killed as it waits. A held thread keeps its record
// through the wait, since its agent can still report its conversation. An
// agent that runs on keeps its state file, which says where it works, until
// a later look finds it gone (agentRows, GC).
func (e *Env) CloseAgent(f string, end func() error, exits func() bool) error {
	b := strings.TrimSuffix(f, ".json")
	release, err := ending(b, time.Second)
	if errors.Is(err, store.ErrLocked) {
		return errors.New("thread is already closing")
	}
	if err != nil {
		return err
	}
	defer release()
	_, held, err := e.held(f)
	if err != nil {
		return err
	}
	if err := end(); err != nil {
		return err
	}
	if !held {
		os.Remove(b + ".thread")
	}
	exited := exits()
	defer store.Lock(f)()
	if err := e.finishHold(f); err != nil {
		return err
	}
	if !exited {
		os.Remove(b + ".thread")
		return nil
	}
	removePaneFiles(b)
	return nil
}

// held is the thread of the agent whose state file is f, and whether Hold
// saved a record of it.
func (e *Env) held(f string) (th store.Thread, held bool, err error) {
	th, err = store.ReadThread(strings.TrimSuffix(f, ".json") + ".thread")
	if err == nil {
		_, err = os.Stat(e.lostFile(KeyOfFile(f), th, th.SessionID))
	}
	if errors.Is(err, os.ErrNotExist) {
		return th, false, nil
	}
	return th, err == nil, err
}

// The first hook can arrive between Hold and the end of the agent.
// Save its conversation before removing the only files that know it.
func (e *Env) finishHold(f string) error {
	th, held, err := e.held(f)
	if err != nil || !held {
		return err
	}
	st, err := store.ReadState(f)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if !e.keepLost(KeyOfFile(f), st, th) {
		return errors.New("could not update the held thread")
	}
	return nil
}

// forget is Forget, first doing end (when not nil) under the lock, once
// the pid is known to be still pid.
func (e *Env) forget(f, pid string, end func() error) {
	if !files.Exists(f) {
		return
	}
	defer store.Lock(f)()
	b := strings.TrimSuffix(f, ".json")
	release, err := ending(b, 0)
	if err != nil {
		return
	}
	defer release()
	if Peek(f).Pid != pid {
		return
	}
	if end != nil && end() != nil {
		return
	}
	removePaneFiles(b)
}

// removePaneFiles removes the files weaver keeps for the agent in a pane,
// b their path without extension (<skey>_<pane>): its state, thread record,
// review panel binding, and the locks of the state, the record, the
// panel's opening and the agent's ending.
func removePaneFiles(b string) {
	for _, x := range []string{".json", ".panel", ".thread", ".json.lock", ".thread.lock", ".opening.lock", ".ending.lock"} {
		os.Remove(b + x)
	}
}

// KeyOfFile is the session key of per-pane file f (<skey>_<pane>.<ext>).
func KeyOfFile(f string) string {
	b := filepath.Base(f)
	if i := strings.LastIndexByte(b, '.'); i > 0 {
		b = b[:i]
	}
	if i := strings.LastIndexByte(b, '_'); i > 0 {
		return b[:i]
	}
	return ""
}
