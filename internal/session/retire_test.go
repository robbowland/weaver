package session

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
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

// deadPid is the pid of a process that has exited.
func deadPid(t *testing.T) int {
	t.Helper()
	c := exec.Command("/usr/bin/true")
	if err := c.Run(); err != nil {
		t.Fatal(err)
	}
	return c.Process.Pid
}

// demo is a weaver session on a Rex server of the test's own, which
// restart stops and starts again.
func demo(t *testing.T) (e *Env, restart func()) {
	t.Helper()
	at, err := os.MkdirTemp("/tmp", "wvr-rex")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(at) })
	stop := rextest.ServerAt(t, rex.Bin(), at)
	dir := t.TempDir()
	e = &Env{StateDir: dir + "/state", LostDir: dir + "/lost", SockDir: dir + "/sock", Session: "demo", SKey: rex.Key("demo")}
	for _, d := range []string{e.StateDir, e.LostDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	startHome(t, e)
	return e, func() {
		stop()
		stop = rextest.ServerAt(t, rex.Bin(), at)
	}
}

func startHome(t *testing.T, e *Env) {
	t.Helper()
	home, err := rex.Start(e.RexDir(), e.Session, "/", []string{"/bin/sleep", "600"})
	if err != nil {
		t.Fatal(err)
	}
	e.RexID, e.RexHere = home.ID, home.ID
}

// running is a thread whose agent, a program of the test's, runs in its
// pane, idle.
type running struct {
	e       *Env
	pane    mux.PaneID
	pid     int
	session rex.Session
}

func startThread(t *testing.T, e *Env) running {
	t.Helper()
	pidf := t.TempDir() + "/pid"
	agentProgram := mux.Spawn{Argv: []string{"/bin/sh", "-c", "echo $$ >" + pidf + "; exec sleep 600"}, Dir: "/", Keep: true}
	_, p, _, err := e.Mux().OpenSession("demo/t", mux.NewWindow{Spawn: agentProgram, Label: "main", Background: true})
	if err != nil {
		t.Fatal(err)
	}
	r := running{e: e, pane: p}
	await(t, "its agent's pid", func() bool {
		l, _ := files.FirstLine(pidf)
		r.pid, _ = strconv.Atoi(l)
		return r.pid > 0
	})
	ps, err := e.Mux().Panes()
	if err != nil {
		t.Fatal(err)
	}
	q, _ := PaneIn(ps, p)
	r.session = rex.Session{ID: q.Session, Name: e.Session, Dir: e.RexDir()}
	n, _ := strconv.Atoi(string(p))
	num := jsonx.Int(n)
	if err := store.Write(e.ThreadFile(p), store.Thread{ID: store.NewThreadID(), Num: n, Name: "t", Pane: &num, SessionID: "conv-" + string(p)}); err != nil {
		t.Fatal(err)
	}
	idle := agent.Record{Pane: num, Agent: agent.Claude, State: agent.StateIdle, TS: time.Now().Unix(),
		SessionID: "conv-" + string(p), Pid: json.Number(strconv.Itoa(r.pid))}
	if err := store.Write(e.StateFile(p), idle); err != nil {
		t.Fatal(err)
	}
	return r
}

func await(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for i := 0; !ok(); i++ {
		if i == 200 {
			t.Fatal("no sign of " + what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (r running) awaitEnd(t *testing.T) {
	t.Helper()
	await(t, "its agent's end", func() bool { return !process.Alive(r.pid) })
}

// ended is the agent's SessionEnd with reason, as its hook records it.
func (r running) ended(reason string) {
	store.UpdateState(r.e.StateFile(r.pane), func(st *agent.Record) { st.State, st.EndReason = agent.StateEnded, reason })
}

// is says what has become of the thread: kept, lost or forgotten.
func (r running) is() string {
	lost := false
	for _, l := range r.e.LostRows() {
		lost = lost || l.Sid == "conv-"+string(r.pane)
	}
	kept := files.Exists(r.e.ThreadFile(r.pane))
	switch {
	case kept && lost:
		return "both kept and lost"
	case kept:
		return "kept"
	case lost:
		return "lost"
	}
	return "forgotten"
}

// A thread lasts until you close it: what its agent's process, its last
// event and its age suggest never ends it, whichever looks first, the board
// or gc, nor a look whose list of panes missed its pane (as it was started
// again). Only its pane going does, by hand or with its session.
func TestThreadLastsUntilYouCloseIt(t *testing.T) {
	e, _ := demo(t)
	looks := map[string]func(running){
		"board":           func(running) { _, _, _ = e.AgentRows() },
		"gc":              func(running) { e.GC() },
		"pane not listed": func(r running) { e.Retire(e.ThreadFile(r.pane)) },
	}
	for _, c := range []struct {
		what   string
		happen func(t *testing.T, r *running)
		want   string
		runs   bool // its session
	}{
		{"nothing", func(*testing.T, *running) {}, "kept", true},
		{"its agent killed", func(t *testing.T, r *running) {
			_ = syscall.Kill(r.pid, syscall.SIGKILL)
			r.awaitEnd(t)
		}, "kept", true},
		{"its agent killed, Rex yet to say so", func(t *testing.T, r *running) {
			r.pid = deadPid(t)
			store.UpdateState(e.StateFile(r.pane), func(st *agent.Record) { st.Pid = json.Number(strconv.Itoa(r.pid)) })
		}, "kept", true},
		{"its agent being started again", func(_ *testing.T, r *running) {
			e.Restarting(e.StateFile(r.pane))
		}, "kept", true},
		{"its agent never reported", func(_ *testing.T, r *running) {
			os.Remove(e.StateFile(r.pane))
		}, "kept", true},
		{"you ended its agent", func(t *testing.T, r *running) {
			r.ended("prompt_input_exit")
			_ = syscall.Kill(r.pid, syscall.SIGTERM)
			r.awaitEnd(t)
		}, "kept", true},
		// Codex's /new, no prompt typed since.
		{"its conversation ended two hours ago, its agent running", func(_ *testing.T, r *running) {
			r.ended("other")
			store.UpdateState(e.StateFile(r.pane), func(st *agent.Record) { st.TS -= 7200 })
		}, "kept", true},
		{"its window moved to home's session, its agent restarting", func(t *testing.T, r *running) {
			e.Restarting(e.StateFile(r.pane))
			moveWindow(t, *r, e.RexID)
		}, "kept", true},
		{"you closed its window, a helper's there", func(t *testing.T, r *running) {
			helper := mux.NewWindow{Spawn: mux.Spawn{Argv: []string{"/bin/sleep", "600"}, Dir: "/"}, Label: "helper", At: 5, Background: true}
			if _, _, _, err := r.session.OpenWindow(helper); err != nil {
				t.Fatal(err)
			}
			if err := e.Mux().Close(r.pane); err != nil {
				t.Fatal(err)
			}
			r.awaitEnd(t)
		}, "forgotten", false},
		{"you closed its window as it was put on hold, a helper's there", func(t *testing.T, r *running) {
			helper := mux.NewWindow{Spawn: mux.Spawn{Argv: []string{"/bin/sleep", "600"}, Dir: "/"}, Label: "helper", At: 5, Background: true}
			if _, _, _, err := r.session.OpenWindow(helper); err != nil {
				t.Fatal(err)
			}
			if err := errors.Join(keepAs(e.ThreadFile(r.pane), store.KeepHeld, "next"), e.Mux().Close(r.pane)); err != nil {
				t.Fatal(err)
			}
			r.awaitEnd(t)
		}, "lost", false},
		{"its session gone", func(t *testing.T, r *running) {
			if err := e.Mux().CloseSession(r.pane); err != nil {
				t.Fatal(err)
			}
			r.awaitEnd(t)
		}, "lost", false},
		{"its session gone, its agent having never reported", func(t *testing.T, r *running) {
			os.Remove(e.StateFile(r.pane))
			if err := e.Mux().CloseSession(r.pane); err != nil {
				t.Fatal(err)
			}
		}, "lost", false},
		{"you ended its agent, then closed its session", func(t *testing.T, r *running) {
			r.ended("prompt_input_exit")
			if err := e.Mux().CloseSession(r.pane); err != nil {
				t.Fatal(err)
			}
			r.awaitEnd(t)
		}, "forgotten", false},
	} {
		for look, at := range looks {
			t.Run(c.what+"/"+look, func(t *testing.T) {
				r := startThread(t, e)
				c.happen(t, &r)
				at(r)
				if got := r.is(); got != c.want {
					t.Errorf("the thread is %s, want %s", got, c.want)
				}
				if got := r.session.Running(); got != c.runs {
					t.Errorf("its session runs: %v, want %v", got, c.runs)
				}
				if c.want != "kept" {
					return
				}
				row, _, ok := e.RowOf(r.pane)
				if dead := !process.Alive(r.pid); !ok || row.Exited != dead {
					t.Errorf("its row on the board: %v, exited %v; want one, exited %v", ok, row.Exited, dead)
				}
			})
		}
	}
}

// moveWindow moves r's window to session to, a helper's left in its own.
func moveWindow(t *testing.T, r running, to string) {
	t.Helper()
	helper := mux.NewWindow{Spawn: mux.Spawn{Argv: []string{"/bin/sleep", "600"}, Dir: "/"}, Label: "helper", At: 5, Background: true}
	if _, _, _, err := r.session.OpenWindow(helper); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(rex.Bin(), "window", "move", "main", "-s", r.session.ID, "--to", to).CombinedOutput(); err != nil {
		t.Fatalf("rex window move: %v\n%s", err, out)
	}
}

// Two Rex servers can share weaver's files: gc on one leaves the threads of
// the other, which it cannot ask about.
func TestThreadsOfAnotherServer(t *testing.T) {
	e, _ := demo(t)
	restarting, unreported := startThread(t, e), startThread(t, e)
	e.Restarting(e.StateFile(restarting.pane))
	os.Remove(e.StateFile(unreported.pane))
	rextest.Server(t, rex.Bin())
	e.GC()
	for what, r := range map[string]running{"its agent restarting": restarting, "its agent never reported": unreported} {
		if got := r.is(); got != "kept" {
			t.Errorf("%s: the thread is %s, want kept", what, got)
		}
	}
}

// Home closed on its own leaves its threads running. They stay, however
// often gc looks and though it forgets that home, for the next to take over.
func TestThreadsOutliveHome(t *testing.T) {
	e, _ := demo(t)
	atWork, killed, unreported := startThread(t, e), startThread(t, e), startThread(t, e)
	_ = syscall.Kill(killed.pid, syscall.SIGKILL)
	killed.awaitEnd(t)
	os.Remove(e.StateFile(unreported.pane))
	if err := (rex.Session{ID: e.RexID, Dir: e.RexDir()}).Quit(); err != nil {
		t.Fatal(err)
	}
	record := e.RexDir() + "/sessions/" + strings.ReplaceAll(e.RexID, ":", "_")
	// gc forgets a home once it was made over a minute ago.
	long := strconv.FormatInt(time.Now().Add(-2*time.Minute).Unix(), 10)
	if err := os.WriteFile(record, []byte("demo\n"+long+"\n0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.GC()
	if files.Exists(record) {
		t.Fatal("gc keeps the record of a home that went")
	}
	e.GC()
	startHome(t, e)
	e.GC()
	rows, _, _ := e.AgentRows()
	for what, r := range map[string]running{"at work": atWork, "its agent killed": killed, "its agent never reported": unreported} {
		if got := r.is(); got != "kept" {
			t.Errorf("%s: the thread is %s, want kept", what, got)
		}
		if !hasPane(rows, r.pane) {
			t.Errorf("%s: not on the next home's board", what)
		}
	}
}

func hasPane(rows []Row, p mux.PaneID) bool {
	for _, r := range rows {
		if r.Pane == p {
			return true
		}
	}
	return false
}

// While Rex does not answer, no thread is anything but what it was. Once a
// server runs again every thread of the last one is kept as lost, one whose
// agent you had ended too, though Rex brings their sessions back.
func TestThreadsWhenRexRestarts(t *testing.T) {
	e, restart := demo(t)
	atWork, ended, unreported := startThread(t, e), startThread(t, e), startThread(t, e)
	ended.ended("prompt_input_exit")
	os.Remove(e.StateFile(unreported.pane))
	threads := map[string]running{"at work": atWork, "its agent ended": ended, "its agent never reported": unreported}
	server := os.Getenv("REX_SERVER")
	t.Setenv("REX_SERVER", "unix:///tmp/wvr-none.sock")
	e.GC()
	for what, r := range threads {
		if got := r.is(); got != "kept" {
			t.Errorf("%s, Rex not answering: the thread is %s, want kept", what, got)
		}
	}
	t.Setenv("REX_SERVER", server)
	restart()
	for _, r := range threads {
		r.awaitEnd(t)
	}
	e.GC()
	for what, r := range threads {
		if got := r.is(); got != "lost" {
			t.Errorf("%s, Rex started again: the thread is %s, want lost", what, got)
		}
	}
}

// Quitting is no close of yours: a thread whose agent you had ended comes
// back too (KeepThreads). When the quit fails, closing that thread by hand
// is again what it was; not for one the quit had ended already.
func TestExitedThreadOnQuit(t *testing.T) {
	e, _ := demo(t)
	for _, c := range []struct {
		what   string
		undone string // when the quit failed: before or after it ended this session
		going  bool   // its agent has said it ends, its conversation in the background at work
		want   string
	}{
		{"quit", "", false, "lost"},
		{"quit as it ends", "", true, "lost"},
		{"quit failed, then closed by hand", "before", false, "forgotten"},
		{"quit failed after ending it", "after", false, "lost"},
	} {
		r := startThread(t, e)
		r.ended("prompt_input_exit")
		if c.going {
			store.UpdateState(e.StateFile(r.pane), func(st *agent.Record) {
				st.Forks = []agent.Record{{SessionID: "background", State: agent.StateWorking, Pid: json.Number(strconv.Itoa(os.Getpid()))}}
			})
		} else {
			_ = syscall.Kill(r.pid, syscall.SIGTERM)
			r.awaitEnd(t)
		}
		undo, err := e.KeepThreads()
		if err != nil {
			t.Fatal(err)
		}
		if c.undone == "before" {
			undo()
		}
		if err := e.Mux().CloseSession(r.pane); err != nil {
			t.Fatal(err)
		}
		if c.undone == "after" {
			undo()
		}
		e.GC()
		if got := r.is(); got != c.want {
			t.Errorf("%s: the thread is %s, want %s", c.what, got, c.want)
		}
	}
}

// An agent that is no thread goes with its process where it leaves your
// shell in its pane, else with its pane: one kept shows it exited.
func TestAgentOfNoThread(t *testing.T) {
	e, _ := demo(t)
	ownPane, inShell := startThread(t, e), startThread(t, e)
	inPane := exec.Command("/bin/sleep", "600")
	if err := inPane.Start(); err != nil {
		t.Fatal(err)
	}
	inShell.pid = inPane.Process.Pid
	store.UpdateState(e.StateFile(inShell.pane), func(st *agent.Record) { st.Pid = json.Number(strconv.Itoa(inShell.pid)) })
	for _, r := range []running{ownPane, inShell} {
		os.Remove(e.ThreadFile(r.pane))
	}
	look := func(when string, r running, row, exited bool) {
		t.Helper()
		got, _, ok := e.RowOf(r.pane)
		e.GC()
		if ok != row || got.Exited != exited || files.Exists(e.StateFile(r.pane)) != row {
			t.Errorf("%s: a row %v, exited %v, its state kept %v; want %v, %v, %v", when, ok, got.Exited, files.Exists(e.StateFile(r.pane)), row, exited, row)
		}
	}
	look("at work in its own pane", ownPane, true, false)
	look("at work in a shell", inShell, true, false)
	_ = syscall.Kill(ownPane.pid, syscall.SIGKILL)
	await(t, "its pane exited", func() bool {
		ps, _ := e.Mux().Panes()
		p, _ := PaneIn(ps, ownPane.pane)
		return p.Exited
	})
	look("killed in its own pane", ownPane, true, true)
	_ = inPane.Process.Kill()
	_ = inPane.Wait()
	look("killed in a shell", inShell, false, false)
	if err := e.Mux().CloseSession(ownPane.pane); err != nil {
		t.Fatal(err)
	}
	look("its pane closed", ownPane, false, false)
}

// A lost thread whose record cannot be written (its directory not
// writable) keeps its files, for a later look to keep it.
func TestRetireKeepsALostThreadItCannotRecord(t *testing.T) {
	e, _ := demo(t)
	r := startThread(t, e)
	if err := e.Mux().CloseSession(r.pane); err != nil {
		t.Fatal(err)
	}
	r.awaitEnd(t)
	if err := os.Chmod(e.LostDir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(e.LostDir, 0o755) }()
	e.GC()
	if !files.Exists(e.ThreadFile(r.pane)) || !files.Exists(e.StateFile(r.pane)) {
		t.Error("its files went, though it could not be kept as lost")
	}
	_ = os.Chmod(e.LostDir, 0o755)
	e.GC()
	if got := r.is(); got != "lost" {
		t.Errorf("once it can be recorded the thread is %s, want lost", got)
	}
}

// A thread you closed by its window goes once its session, a helper's window
// still in it, has ended: one Rex would not end is kept for a later look.
func TestRetireKeepsAThreadWhoseSessionRunsOn(t *testing.T) {
	e, _ := demo(t)
	r := startThread(t, e)
	helper := mux.NewWindow{Spawn: mux.Spawn{Argv: []string{"/bin/sleep", "600"}, Dir: "/"}, Label: "helper", At: 5, Background: true}
	if _, _, _, err := r.session.OpenWindow(helper); err != nil {
		t.Fatal(err)
	}
	if err := e.Mux().Close(r.pane); err != nil {
		t.Fatal(err)
	}
	r.awaitEnd(t)
	t.Run("not ended", func(t *testing.T) {
		d := t.TempDir()
		sh := "#!/bin/sh\ncase \" $* \" in *\" session.destroy \"*) echo no >&2; exit 1; esac\nexec '" + rex.Bin() + "' \"$@\"\n"
		if err := os.WriteFile(d+"/rex", []byte(sh), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("REX_BIN_DIR", d)
		t.Setenv("WEAVER_REX_WIRE", "0")
		e.GC()
		if got := r.is(); got != "kept" {
			t.Errorf("the thread is %s, want kept", got)
		}
	})
	e.GC()
	if got := r.is(); got != "forgotten" {
		t.Errorf("once Rex ends it the thread is %s, want forgotten", got)
	}
}

// Restarting's undo names the agent again, unless the pane's new agent has
// written its own.
func TestRestartingUndo(t *testing.T) {
	dir := t.TempDir()
	e := &Env{StateDir: dir, SKey: "rex-s"}
	sf := e.StateFile("3")
	write := func() {
		if err := store.Write(sf, agent.Record{Pid: "11", ProcStart: "then"}); err != nil {
			t.Fatal(err)
		}
	}
	write()
	undo := e.Restarting(sf)
	if st, _ := store.ReadState(sf); st.Pid != "" || st.ProcStart != "" {
		t.Fatalf("restarting: pid %q, start %q; want none", st.Pid, st.ProcStart)
	}
	undo()
	if st, _ := store.ReadState(sf); st.Pid != "11" || st.ProcStart != "then" {
		t.Errorf("undone: pid %q, start %q; want 11, then", st.Pid, st.ProcStart)
	}
	write()
	undo = e.Restarting(sf)
	store.UpdateState(sf, func(r *agent.Record) { r.Pid, r.ProcStart = "22", "now" })
	undo()
	if st, _ := store.ReadState(sf); st.Pid != "22" || st.ProcStart != "now" {
		t.Errorf("undone after the new agent wrote: pid %q, start %q; want 22, now", st.Pid, st.ProcStart)
	}
}

// Two weavers settle a thread that went, as when weaver starts: its board and
// its start-up, which then brings back what is lost. The second waits for the
// first, or it would find nothing lost yet.
func TestRetireWaitsForAnother(t *testing.T) {
	dir := t.TempDir()
	e := &Env{StateDir: dir, LostDir: dir + "/lost", SKey: "gone"}
	if err := os.MkdirAll(e.LostDir, 0o755); err != nil {
		t.Fatal(err)
	}
	f := e.ThreadFile("1")
	if err := store.Write(f, store.Thread{ID: store.NewThreadID(), Name: "t"}); err != nil {
		t.Fatal(err)
	}
	b := strings.TrimSuffix(f, ".thread")
	unlock := store.Lock(b + ".json")
	release, err := ending(b, 0)
	if err != nil {
		t.Fatal(err)
	}
	settled := make(chan struct{})
	go func() { e.Retire(f); close(settled) }()
	select {
	case <-settled:
		t.Error("it went on while another was settling the thread")
	case <-time.After(100 * time.Millisecond):
	}
	release()
	unlock()
	<-settled
}
