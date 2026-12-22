package session

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/robbowland/weaver/internal/agent"
	"github.com/robbowland/weaver/internal/files"
	"github.com/robbowland/weaver/internal/jsonx"
	"github.com/robbowland/weaver/internal/mux"
	"github.com/robbowland/weaver/internal/process"
	"github.com/robbowland/weaver/internal/rex"
	"github.com/robbowland/weaver/internal/rex/rextest"
	"github.com/robbowland/weaver/internal/store"
)

// What gc and the lost check decide of a Rex session's threads: while the
// session runs they are neither lost nor retired (an agent that died in a
// pane still there is the board's to show), and its panes are looked at
// once a run however many agents ask; once it has gone they are kept as
// lost; while Rex does not answer, nothing is lost or retired.
func TestRexLostAndGC(t *testing.T) {
	stop := rextest.Server(t, rex.Bin())
	dir := t.TempDir()
	e := &Env{StateDir: dir + "/state", LostDir: dir + "/lost"}
	for _, d := range []string{e.StateDir, e.LostDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sleep := []string{"/bin/sleep", "600"}
	s, err := rex.Start(e.RexDir(), "demo", "/", sleep)
	if err != nil {
		t.Fatal(err)
	}
	var shown []mux.PaneID
	for i := range 2 {
		if _, p, _, err := s.OpenWindow(mux.NewWindow{Spawn: mux.Spawn{Argv: sleep}, Label: "t", At: 1 + i, Background: true}); err != nil {
			t.Fatal(err)
		} else {
			shown = append(shown, p)
		}
	}
	ps, err := s.Panes()
	if err != nil || len(ps) != 3 {
		t.Fatalf("panes: %+v %v", ps, err)
	}
	shown = append(shown, ps[0].ID)
	life := s.Life()
	if life.Server == 0 || life.Session != s.ID {
		t.Fatalf("life: %+v", life)
	}
	skey := rex.Key("demo")
	e.Session, e.SKey, e.RexID = "demo", skey, s.ID
	now := time.Now().Unix()
	dead := strconv.Itoa(deadPid(t))

	// A thread in pane p as of ts: its record, and (pid: its agent's, ""
	// for none reported; "-" for no state at all) its agent's state, in
	// life where.
	where := life
	thread := func(p mux.PaneID, pid string, ts int64) {
		t.Helper()
		n, _ := strconv.Atoi(string(p))
		sid := "conv-" + string(p)
		f := e.PaneFile(p, "thread")
		if err := store.Write(f, store.Thread{Num: n, Name: "t" + string(p), SessionID: sid}); err != nil {
			t.Fatal(err)
		}
		at := time.Unix(ts, 0)
		if err := os.Chtimes(f, at, at); err != nil {
			t.Fatal(err)
		}
		if pid == "-" {
			return
		}
		st := agent.Record{Pane: jsonx.Int(n), Agent: "claude", State: agent.StateIdle, TS: ts, SessionID: sid, Where: where}
		if pid != "" {
			st.Pid = json.Number(pid)
		}
		if err := store.Write(e.StateFile(p), st); err != nil {
			t.Fatal(err)
		}
	}
	kept := func(p mux.PaneID) bool { return files.Exists(e.PaneFile(p, "thread")) }
	lost := func(p mux.PaneID) bool {
		return files.Exists(filepath.Join(e.LostDir, skey+"_conv-"+string(p)+".json"))
	}
	check := func(when string, p mux.PaneID, wantKept, wantLost bool) {
		t.Helper()
		if k, l := kept(p), lost(p); k != wantKept || l != wantLost {
			t.Errorf("%s: pane %s kept %v, lost %v; want kept %v, lost %v", when, p, k, l, wantKept, wantLost)
		}
	}
	// rex as weaver runs it, each call logged.
	bin, err := exec.LookPath(rex.Bin())
	if err != nil {
		t.Fatal(err)
	}
	log := dir + "/rex.log"
	if err := os.MkdirAll(dir+"/bin", 0o755); err != nil {
		t.Fatal(err)
	}
	wrap := "#!/bin/sh\necho \"$*\" >> '" + log + "'\nexec '" + bin + "' \"$@\"\n"
	if err := os.WriteFile(dir+"/bin/rex", []byte(wrap), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REX_BIN_DIR", dir+"/bin")
	// Counted as the rex command's calls (over the control connection
	// there is no process to count; the looks are the same).
	t.Setenv("WEAVER_REX_WIRE", "0")

	// Running: agents that died in its panes are left; one whose pane has
	// gone is forgotten, not lost; a thread that has not reported, or
	// reported no pid, stays.
	for _, p := range shown {
		thread(p, dead, now)
	}
	thread("9001", dead, now)
	thread("9002", "-", now)
	thread("9003", "", now)
	if lost, known := e.newLives().lost(now, life); lost || !known {
		t.Errorf("running: lost %v, known %v", lost, known)
	}
	os.Remove(log)
	e.gcAgents()
	for _, p := range shown {
		check("running", p, true, false)
	}
	check("running, its pane gone", "9001", false, false)
	check("running", "9002", true, false)
	check("running", "9003", true, false)
	b, _ := os.ReadFile(log)
	if n := strings.Count(string(b), "--autostart=false do "); n != 1 {
		t.Errorf("running: the session looked at %d times, want once\n%s", n, b)
	}
	if n := strings.Count(string(b), " session.list "); n != 1 {
		t.Errorf("running: Rex asked for its sessions %d times in one run, want once\n%s", n, b)
	}

	// Gone: each thread is kept as lost.
	if err := s.Quit(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []mux.PaneID{"9001", "9003"} {
		thread(p, "", now-7200)
	}
	if lost, known := e.newLives().lost(now, life); !lost || !known {
		t.Errorf("gone: lost %v, known %v", lost, known)
	}
	os.Remove(log)
	e.gcAgents()
	if b, _ := os.ReadFile(log); strings.Count(string(b), " session.list ") != 1 {
		t.Errorf("gone: Rex asked for its sessions %d times in one run, want once\n%s", strings.Count(string(b), " session.list "), b)
	}
	for _, p := range append(shown, "9001", "9002", "9003") {
		check("gone", p, false, true)
	}

	// Rex not answering. A life whose server has stopped is gone, asked or
	// not; one whose server runs on cannot be told, and nothing of it is
	// lost or retired, but what is from before the machine started, which
	// no session outlives.
	stop()
	if err := os.RemoveAll(e.LostDir); err != nil {
		t.Fatal(err)
	}
	if lost, known := e.newLives().lost(now, life); !lost || !known {
		t.Errorf("its server stopped: lost %v, known %v", lost, known)
	}
	where = agent.Where{Server: os.Getpid(), Session: s.ID}
	if lost, known := e.newLives().lost(now, where); lost || known {
		t.Errorf("no answer: lost %v, known %v", lost, known)
	}
	for _, p := range shown {
		thread(p, dead, now)
	}
	thread("9002", "-", now)
	thread("9003", "", now-7200)
	before := process.BootTime() - 7200
	thread("9101", dead, before)
	thread("9102", "", before)
	thread("9103", "-", before)
	e.gcAgents()
	e.Retire(e.StateFile(shown[0]), dead)
	for _, p := range append(shown, "9002", "9003") {
		check("no answer", p, true, false)
	}
	for _, p := range []mux.PaneID{"9101", "9102", "9103"} {
		check("no answer, from before the machine started", p, false, true)
	}
}

// A thread's window is labelled from its row, once: a label already
// right is left (no call), one that is not is put right, from the one look
// at the panes the rows took.
func TestThreadTabLabels(t *testing.T) {
	rextest.Server(t, rex.Bin())
	dir := t.TempDir()
	e := &Env{StateDir: dir + "/state", LostDir: dir + "/lost", SockDir: dir + "/sock"}
	if err := os.MkdirAll(e.StateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sleep := []string{"/bin/sleep", "600"}
	s, err := rex.Start(e.RexDir(), "demo", "/", sleep)
	if err != nil {
		t.Fatal(err)
	}
	e.Session, e.SKey, e.RexID = "demo", rex.Key("demo"), s.ID
	f := e.Mux()
	_, p, _, err := f.OpenSession("demo/t", mux.NewWindow{Spawn: mux.Spawn{Argv: sleep, Dir: "/"}, Label: "main", Background: true})
	if err != nil {
		t.Fatal(err)
	}
	n, _ := strconv.Atoi(string(p))
	pane := jsonx.Int(n)
	if err := store.Write(e.PaneFile(p, "thread"), store.Thread{Num: 3, Task: "say hello", Worktree: dir + "/repo", Pane: &pane, Created: time.Now().Unix()}); err != nil {
		t.Fatal(err)
	}
	labels := func() (string, string) {
		ps, _ := f.Panes()
		q, _ := PaneIn(ps, p)
		return q.WindowName, q.SessionName
	}
	label := func() string { l, _ := labels(); return l }
	want, wantSession := ThreadLabel(3, "say hello", dir+"/repo"), SessionLabel(3, "say hello")
	e.PushStatusAndLabels()
	if l, s := labels(); l != want || s != wantSession {
		t.Fatalf("labels %q and %q, want %q and %q", l, s, want, wantSession)
	}
	// Right already: left as it is, so a label set behind weaver's back
	// to the same text is not set again (nothing to tell apart but that
	// it costs no call, which the rows' one look allows).
	rows, _ := e.AgentRows()
	if len(rows) != 1 || rows[0].WindowName != want {
		t.Fatalf("rows: %+v", rows)
	}
	calls := countRex(t)
	e.PushStatusAndLabels()
	if n := calls(); n != 1 {
		t.Errorf("a push with every label right took %d calls to rex, want 1 (the one look)", n)
	}
	f.Label(rows[0].Window, "renamed by hand")
	e.PushStatusAndLabels()
	if l := label(); l != want {
		t.Errorf("label %q once renamed, want %q again", l, want)
	}
	// Its session named by another agent in it (a helper, as Rex's
	// SessionStart hook asks every agent to): the thread's name again.
	if out, err := exec.Command(rex.Bin(), "--autostart=false", "session", "rename", rows[0].Session, "demo-helper").CombinedOutput(); err != nil {
		t.Fatalf("rex session rename: %v %s", err, out)
	}
	e.PushStatusAndLabels()
	if _, s := labels(); s != wantSession {
		t.Errorf("session label %q once renamed, want %q again", s, wantSession)
	}
}

// countRex has rex run through a stand-in that counts its runs: what the
// returned func says, from then on.
func countRex(t *testing.T) func() int {
	t.Helper()
	d := t.TempDir()
	log := filepath.Join(d, "calls")
	sh := "#!/bin/sh\necho >>'" + log + "'\nexec '" + rex.Bin() + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(d, "rex"), []byte(sh), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REX_BIN_DIR", d)
	// Counted as the rex command's calls (over the control connection
	// there is no process to count; the looks are the same).
	t.Setenv("WEAVER_REX_WIRE", "0")
	return func() int {
		b, _ := os.ReadFile(log)
		n := strings.Count(string(b), "\n")
		_ = os.Remove(log)
		return n
	}
}

// A thread's agent killed in a pane that runs on is the thread closed, its
// session ended (retire), but only while its state still names that
// agent: one started in its pane since (wvr restart's, whose state names
// no pid till its pane takes the resume, or its first hook gives its own)
// keeps the thread, its session and its files.
func TestRetireRechecksItsAgent(t *testing.T) {
	rextest.Server(t, rex.Bin())
	dir := t.TempDir()
	e := &Env{StateDir: dir + "/state", LostDir: dir + "/lost"}
	if err := os.MkdirAll(e.StateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sleep := []string{"/bin/sleep", "600"}
	s, err := rex.Start(e.RexDir(), "demo", "/", sleep)
	if err != nil {
		t.Fatal(err)
	}
	e.Session, e.SKey, e.RexID = "demo", rex.Key("demo"), s.ID
	f := e.Mux()
	// Weaver can prepare the resume a second before Rex opens the pane.
	prepared := time.Now().Add(-time.Second).Unix()
	_, p, _, err := f.OpenSession("demo/t", mux.NewWindow{Spawn: mux.Spawn{Argv: sleep, Dir: "/"}, Label: "main", Background: true})
	if err != nil {
		t.Fatal(err)
	}
	ps, err := f.Panes()
	if err != nil {
		t.Fatal(err)
	}
	q, _ := PaneIn(ps, p)
	life := agent.Where{Server: s.Life().Server, Session: q.Session}
	n, _ := strconv.Atoi(string(p))
	pane := jsonx.Int(n)
	sf := e.StateFile(p)
	if err := store.Write(e.PaneFile(p, "thread"), store.Thread{Num: 1, Name: "t", Pane: &pane, SessionID: "conv"}); err != nil {
		t.Fatal(err)
	}
	dead := strconv.Itoa(deadPid(t))
	state := func(pid string, ts int64) {
		t.Helper()
		rec := agent.Record{Pane: pane, Agent: agent.Claude, State: agent.StateIdle, TS: ts,
			SessionID: "conv", Pid: json.Number(pid), Where: life}
		if err := store.Write(sf, rec); err != nil {
			t.Fatal(err)
		}
	}
	running := func() bool {
		ps, err := f.Panes()
		_, ok := PaneIn(ps, p)
		return err == nil && ok
	}
	// Judged on the dead agent's pid, retired after a new agent took the
	// pane (its state names no pid): kept.
	state("", prepared)
	e.Retire(sf, dead)
	if !running() || !files.Exists(sf) || !files.Exists(e.PaneFile(p, "thread")) {
		t.Fatalf("a thread retired for an agent its pane no longer runs: session %v, state %v, record %v",
			running(), files.Exists(sf), files.Exists(e.PaneFile(p, "thread")))
	}
	e.GC()
	if !running() || !files.Exists(sf) || !files.Exists(e.ThreadFile(p)) {
		t.Fatalf("GC retired a live resume: session %v, state %v, record %v",
			running(), files.Exists(sf), files.Exists(e.ThreadFile(p)))
	}
	// Its state still naming the dead agent: the thread closed.
	state(dead, time.Now().Unix())
	e.Retire(sf, dead)
	if running() || files.Exists(sf) || files.Exists(e.PaneFile(p, "thread")) {
		t.Errorf("a thread whose agent was killed in its pane: session %v, state %v, record %v",
			running(), files.Exists(sf), files.Exists(e.PaneFile(p, "thread")))
	}
}

// Home closed on its own, its threads' sessions running on: their threads
// stay what they are, neither forgotten (an agent that exited in a pane
// kept, its session running) nor lost (one whose agent never reported),
// for a home made again to take them over.
func TestGCWithHomeClosedAlone(t *testing.T) {
	rextest.Server(t, rex.Bin())
	dir := t.TempDir()
	e := &Env{StateDir: dir + "/state", LostDir: dir + "/lost", SockDir: dir + "/sock"}
	for _, d := range []string{e.StateDir, e.LostDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sleep := []string{"/bin/sleep", "600"}
	home, err := rex.Start(e.RexDir(), "demo", "/", sleep)
	if err != nil {
		t.Fatal(err)
	}
	e.Session, e.SKey, e.RexID = "demo", rex.Key("demo"), home.ID
	f := e.Mux()
	var ps []mux.PaneID
	for range 2 {
		_, p, _, err := f.OpenSession("demo/t", mux.NewWindow{Spawn: mux.Spawn{Argv: sleep, Dir: "/"}, Label: "main", Background: true})
		if err != nil {
			t.Fatal(err)
		}
		ps = append(ps, p)
	}
	panes, err := f.Panes()
	if err != nil {
		t.Fatal(err)
	}
	q, _ := PaneIn(panes, ps[0])
	life := agent.Where{Server: home.Life().Server, Session: q.Session}
	for i, p := range ps {
		n, _ := strconv.Atoi(string(p))
		pane := jsonx.Int(n)
		if err := store.Write(e.PaneFile(p, "thread"), store.Thread{Num: i + 1, Name: "t", Pane: &pane, SessionID: "conv-" + string(p)}); err != nil {
			t.Fatal(err)
		}
	}
	// The first's agent has exited (dead), its pane kept; the second's
	// never reported.
	n, _ := strconv.Atoi(string(ps[0]))
	exited := agent.Record{Pane: jsonx.Int(n), Agent: agent.Claude, State: agent.StateIdle,
		TS: time.Now().Unix(), SessionID: "conv-" + string(ps[0]), Pid: json.Number(strconv.Itoa(deadPid(t))), Where: life}
	if err := store.Write(e.StateFile(ps[0]), exited); err != nil {
		t.Fatal(err)
	}
	if err := home.Quit(); err != nil {
		t.Fatal(err)
	}
	e.GC()
	for _, p := range ps {
		if !files.Exists(e.PaneFile(p, "thread")) {
			t.Errorf("thread of pane %s: forgotten or lost, its session running", p)
		}
	}
	if ls, _ := os.ReadDir(e.LostDir); len(ls) != 0 {
		t.Errorf("%d threads lost, their sessions running", len(ls))
	}
	// A home made again takes them over (rex.Start): made after their
	// files, but their sessions were not.
	time.Sleep(1100 * time.Millisecond)
	again, err := rex.Start(e.RexDir(), "demo", "/", sleep)
	if err != nil {
		t.Fatal(err)
	}
	e.RexID = again.ID
	e.GC()
	for _, p := range ps {
		if !files.Exists(e.PaneFile(p, "thread")) {
			t.Errorf("thread of pane %s, taken over by a home made again: forgotten or lost", p)
		}
	}
	if ls, _ := os.ReadDir(e.LostDir); len(ls) != 0 {
		t.Errorf("%d threads lost once taken over, their sessions running", len(ls))
	}
}

// A thread whose agent you exited, its session gone on the same server:
// closed by hand (its window), forgotten; quit (KeepExited first, its pane
// shown exited), kept as lost, as quit's card says; the quit failing, as
// it was.
func TestExitedThreadOnQuit(t *testing.T) {
	for _, outcome := range []string{"close", "quit", "partial quit"} {
		quit := outcome != "close"
		rextest.Server(t, rex.Bin())
		dir := t.TempDir()
		e := &Env{StateDir: dir + "/state", LostDir: dir + "/lost"}
		for _, d := range []string{e.StateDir, e.LostDir} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		home, err := rex.Start(e.RexDir(), "demo", "/", []string{"/bin/sleep", "600"})
		if err != nil {
			t.Fatal(err)
		}
		e.Session, e.SKey, e.RexID = "demo", rex.Key("demo"), home.ID
		// Its agent exited, its pane kept.
		_, p, _, err := e.Mux().OpenSession("demo/t", mux.NewWindow{Spawn: mux.Spawn{Argv: []string{"/usr/bin/true"}, Dir: "/", Keep: true}, Label: "main", Background: true})
		if err != nil {
			t.Fatal(err)
		}
		var q mux.Pane
		for i := 0; ; i++ {
			ps, _ := e.Mux().Panes()
			if q, _ = PaneIn(ps, p); q.Exited {
				break
			}
			if i == 50 {
				t.Fatal("the pane did not show its agent exited")
			}
			time.Sleep(50 * time.Millisecond)
		}
		n, _ := strconv.Atoi(string(p))
		pane := jsonx.Int(n)
		if err := store.Write(e.PaneFile(p, "thread"), store.Thread{Num: 1, Name: "t", Pane: &pane, SessionID: "conv"}); err != nil {
			t.Fatal(err)
		}
		dead := strconv.Itoa(deadPid(t))
		sf := e.StateFile(p)
		ended := agent.Record{Pane: pane, Agent: agent.Claude, State: agent.StateEnded, TS: time.Now().Unix(),
			SessionID: "conv", Pid: json.Number(dead), EndReason: "prompt_input_exit", Where: agent.Where{Server: home.Life().Server, Session: q.Session}}
		if err := store.Write(sf, ended); err != nil {
			t.Fatal(err)
		}
		var undoPartial func()
		if quit {
			rows, _ := e.AgentRows()
			undo, err := e.KeepExited(rows)
			if err != nil {
				t.Fatal(err)
			}
			if st, _ := store.ReadState(sf); st.EndReason != "" {
				t.Fatalf("kept for the quit: end_reason %q", st.EndReason)
			}
			// A quit that fails puts it back; then as quitting does.
			undo()
			if st, _ := store.ReadState(sf); st.EndReason != "prompt_input_exit" {
				t.Errorf("the quit failed: end_reason %q, want it back", st.EndReason)
			}
			undoPartial, err = e.KeepExited(rows)
			if err != nil {
				t.Fatal(err)
			}
		}
		if err := e.Mux().CloseSession(p); err != nil {
			t.Fatal(err)
		}
		if outcome == "partial quit" {
			// A later session failed to close. This one is already gone.
			undoPartial()
		}
		e.Retire(sf, dead)
		ls, _ := os.ReadDir(e.LostDir)
		if want := map[bool]int{false: 0, true: 1}[quit]; len(ls) != want {
			t.Errorf("%s: %d lost records, want %d", outcome, len(ls), want)
		}
	}
}

// A thread whose agent never reported (a record, no state) goes with its
// session as any thread: quit, then weaver started again, its first gc
// keeps it as lost, to be brought back; its session is no more, so a home
// made since is the life that counts.
func TestQuitKeepsAThreadThatNeverReported(t *testing.T) {
	rextest.Server(t, rex.Bin())
	dir := t.TempDir()
	e := &Env{StateDir: dir + "/state", LostDir: dir + "/lost"}
	for _, d := range []string{e.StateDir, e.LostDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sleep := []string{"/bin/sleep", "600"}
	home, err := rex.Start(e.RexDir(), "demo", "/", sleep)
	if err != nil {
		t.Fatal(err)
	}
	e.Session, e.SKey, e.RexID = "demo", rex.Key("demo"), home.ID
	_, p, _, err := e.Mux().OpenSession("demo/t", mux.NewWindow{Spawn: mux.Spawn{Argv: sleep, Dir: "/"}, Label: "main", Background: true})
	if err != nil {
		t.Fatal(err)
	}
	n, _ := strconv.Atoi(string(p))
	pane := jsonx.Int(n)
	tf := e.PaneFile(p, "thread")
	if err := store.Write(tf, store.Thread{Num: 1, Name: "t", Pane: &pane, Created: time.Now().Unix()}); err != nil {
		t.Fatal(err)
	}
	// Its record is older than the home made next, by more than the second
	// the two times are compared to.
	before := time.Now().Add(-2 * time.Second)
	if err := os.Chtimes(tf, before, before); err != nil {
		t.Fatal(err)
	}
	if err := e.Mux().Quit(); err != nil {
		t.Fatal(err)
	}
	again, err := rex.Start(e.RexDir(), "demo", "/", sleep)
	if err != nil {
		t.Fatal(err)
	}
	e.RexID = again.ID
	e.GC()
	if ls, _ := os.ReadDir(e.LostDir); len(ls) != 1 || files.Exists(tf) {
		t.Errorf("quit and started again: %d lost records, record still there %v; want it kept as lost", len(ls), files.Exists(tf))
	}
}

// A thread filed under REVIEWS (in_reviews), not read-only, is a row under
// REVIEWS (Row.Review), whether its agent has reported (a state) or not
// yet (its record alone).
func TestRowsFiledUnderReviews(t *testing.T) {
	rextest.Server(t, rex.Bin())
	e := &Env{StateDir: t.TempDir() + "/state"}
	if err := os.MkdirAll(e.StateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sleep := []string{"/bin/sleep", "600"}
	home, err := rex.Start(e.RexDir(), "demo", "/", sleep)
	if err != nil {
		t.Fatal(err)
	}
	e.Session, e.SKey, e.RexID = "demo", rex.Key("demo"), home.ID
	now := time.Now().Unix()
	for num, reported := range map[int]bool{1: true, 2: false} {
		_, p, _, err := e.Mux().OpenSession("demo/t"+strconv.Itoa(num), mux.NewWindow{Spawn: mux.Spawn{Argv: sleep, Dir: "/"}, Label: "main", Background: true})
		if err != nil {
			t.Fatal(err)
		}
		n, _ := strconv.Atoi(string(p))
		pane := jsonx.Int(n)
		if err := store.Write(e.PaneFile(p, "thread"), store.Thread{Num: num, Name: "t", Pane: &pane, Created: now, InReviews: true}); err != nil {
			t.Fatal(err)
		}
		if reported {
			if err := store.Write(e.StateFile(p), agent.Record{Pane: pane, Agent: agent.Claude, State: agent.StateIdle, TS: now}); err != nil {
				t.Fatal(err)
			}
		}
	}

	rows, _ := e.AgentRows()

	review := map[int]bool{}
	for _, r := range rows {
		review[r.Tnum] = r.Review
	}
	if len(rows) != 2 || !review[1] || !review[2] {
		t.Errorf("%d rows, under REVIEWS by thread %v; want 2, both (1 reported, 2 not yet)", len(rows), review)
	}
}

// A thread whose conversation goes on in the background shows that
// session's state, refined by its own session file, and what it was asked,
// runs and said; looking at the thread sees it. A session whose process
// has gone without a word is out of the thread's record, and its agent's
// state is back.
func TestRowOfAThreadInTheBackground(t *testing.T) {
	rextest.Server(t, rex.Bin())
	dir := t.TempDir()
	e := &Env{StateDir: dir + "/state", ClaudeDir: dir + "/claude"}
	for _, d := range []string{e.StateDir, e.ClaudeDir + "/sessions"} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sleep := []string{"/bin/sleep", "600"}
	home, err := rex.Start(e.RexDir(), "demo", "/", sleep)
	if err != nil {
		t.Fatal(err)
	}
	e.Session, e.SKey, e.RexID = "demo", rex.Key("demo"), home.ID
	_, p, _, err := e.Mux().OpenSession("demo/t", mux.NewWindow{Spawn: mux.Spawn{Argv: sleep, Dir: "/"}, Label: "main", Background: true})
	if err != nil {
		t.Fatal(err)
	}
	n, _ := strconv.Atoi(string(p))
	// row is the thread's with fork f, its agent idle since 1700000000.
	row := func(f agent.Record) Row {
		t.Helper()
		f.SessionID = "bg"
		st := agent.Record{Pane: jsonx.Int(n), Agent: agent.Claude, State: agent.StateIdle, Since: "1700000000", Seen: true, SessionID: "c",
			Pid: json.Number(strconv.Itoa(os.Getpid())), Prompt: "greet", LastMessage: "hello", Forks: []agent.Record{f}}
		if err := store.Write(e.StateFile(p), st); err != nil {
			t.Fatal(err)
		}
		rows, _ := e.AgentRows()
		if len(rows) != 1 || rows[0].Sid != "c" || rows[0].Pid != string(st.Pid) {
			t.Fatalf("rows: %+v, want the agent's one", rows)
		}
		return rows[0]
	}
	alive := json.Number(strconv.Itoa(os.Getppid()))

	if r := row(agent.Record{State: agent.StateWorking, Since: "1700000100", Pid: alive, Prompt: "wave", Doing: "npm test"}); r.State != agent.StateWorking ||
		r.Since != 1700000100 || r.Prompt != "wave" || r.Doing != "npm test" {
		t.Errorf("at work in the background: %s since %d on %q, running %q", r.State, r.Since, r.Prompt, r.Doing)
	}
	if r := row(agent.Record{State: agent.StateDone, Since: "1700000100", Pid: alive, LastMessage: "waved"}); r.State != agent.StateDone || r.Seen || r.Last != "waved" {
		t.Errorf("done in the background: %s, seen %v, said %q", r.State, r.Seen, r.Last)
	}
	e.MarkSeen(p)
	if rows, _ := e.AgentRows(); !rows[0].Seen {
		t.Errorf("looked at, still unseen: %+v", rows[0])
	}
	if err := os.WriteFile(e.ClaudeDir+"/sessions/bg.json", []byte(`{"pid":`+string(alive)+`,"sessionId":"bg","status":"waiting","statusUpdatedAt":1700000200000,"waitingFor":"a plan"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := row(agent.Record{State: agent.StateWorking, Since: "1700000100", Pid: alive}); r.State != agent.StateNeedsYou || r.Since != 1700000200 || r.Waiting != "a plan" {
		t.Errorf("a dialog only its session file knows: %s since %d on %q", r.State, r.Since, r.Waiting)
	}
	if r := row(agent.Record{State: agent.StateWorking, Since: "1700000100", Pid: json.Number(strconv.Itoa(deadPid(t)))}); r.State != agent.StateIdle || r.Last != "hello" {
		t.Errorf("its process gone: %s, said %q; want the agent's", r.State, r.Last)
	}
	if st, _ := store.ReadState(e.StateFile(p)); len(st.Forks) != 0 || st.SessionID != "c" {
		t.Errorf("its process gone, still of the thread: %+v", st)
	}
}
