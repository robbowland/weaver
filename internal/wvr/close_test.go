package wvr

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/robbowland/weaver/internal/agent"
	"github.com/robbowland/weaver/internal/cli"
	"github.com/robbowland/weaver/internal/files"
	"github.com/robbowland/weaver/internal/jsonx"
	"github.com/robbowland/weaver/internal/mux"
	"github.com/robbowland/weaver/internal/rex"
	"github.com/robbowland/weaver/internal/rex/rextest"
	"github.com/robbowland/weaver/internal/session"
	"github.com/robbowland/weaver/internal/store"
)

// threadToClose sets up a thread to close: home, the thread's session, its
// record, and its agent's state naming pid (an agent of the test's own,
// running out of the session, which the test ends as the session's end
// would end the real one).
func threadToClose(t *testing.T) (e *Env, p mux.PaneID, sid string, agentProc *exec.Cmd) {
	t.Helper()
	rextest.Server(t, rex.Bin())
	dir := t.TempDir()
	se := &session.Env{StateDir: dir + "/state", LostDir: dir + "/lost", SockDir: dir + "/sock", Self: "/usr/bin/true"}
	for _, d := range []string{se.StateDir, se.LostDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sleep := []string{"/bin/sleep", "600"}
	home, err := rex.Start(se.RexDir(), "demo", "/", sleep)
	if err != nil {
		t.Fatal(err)
	}
	se.Session, se.SKey, se.RexID, se.RexHere = "demo", rex.Key("demo"), home.ID, home.ID
	e = &Env{se}
	_, p, _, err = e.Mux().OpenSession("demo/t", mux.NewWindow{Spawn: mux.Spawn{Argv: sleep, Dir: "/"}, Label: "main", Background: true})
	if err != nil {
		t.Fatal(err)
	}
	ps, _ := e.Mux().Panes()
	q, _ := session.PaneIn(ps, p)
	sid = q.Session
	n, _ := strconv.Atoi(string(p))
	pane := jsonx.Int(n)
	if err := store.Write(e.ThreadFile(p), store.Thread{Num: 1, Name: "t", Pane: &pane, SessionID: "conv", Created: 77}); err != nil {
		t.Fatal(err)
	}
	agentProc = exec.Command("/bin/sleep", "600")
	if err := agentProc.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = agentProc.Process.Kill(); _ = agentProc.Wait() })
	working := agent.Record{Pane: pane, Agent: agent.Claude, State: agent.StateWorking, TS: time.Now().Unix(),
		SessionID: "conv", StartCwd: "/", Pid: json.Number(strconv.Itoa(agentProc.Process.Pid))}
	if err := store.Write(e.StateFile(p), working); err != nil {
		t.Fatal(err)
	}
	return e, p, sid, agentProc
}

// endsAgent is what the session's end does to its agent: its SessionEnd
// ("other", a hangup) recorded, and it gone.
func endsAgent(t *testing.T, e *Env, p mux.PaneID, c *exec.Cmd) {
	t.Helper()
	store.UpdateState(e.StateFile(p), func(r *agent.Record) { r.State, r.EndReason = agent.StateEnded, "other" })
	_ = c.Process.Kill()
	_ = c.Wait()
}

func lostRecords(t *testing.T, e *Env) []store.Lost {
	t.Helper()
	fs, _ := os.ReadDir(e.LostDir)
	var out []store.Lost
	for _, f := range fs {
		l, err := store.ReadLost(e.LostDir + "/" + f.Name())
		if err == nil {
			out = append(out, l)
		}
	}
	return out
}

func TestQuitRefusesAnUnreadableLiveThread(t *testing.T) {
	e, p, _, _ := threadToClose(t)
	if err := os.WriteFile(e.StateFile(p), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rows, _, err := e.AgentRows(); err != nil || len(rows) != 1 || rows[0].Tnum != 1 {
		t.Errorf("its state cut short: %+v, %v; want its thread still", rows, err)
	}
	if err := os.WriteFile(e.ThreadFile(p), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.Quit([]string{"--yes"}); err == nil || !e.Mux().Running() {
		t.Errorf("quit with an unreadable thread record: %v", err)
	}
}

func TestQuitWaitsForRecoveryRecords(t *testing.T) {
	e, p, _, _ := threadToClose(t)
	sf := e.StateFile(p)
	if !store.UpdateState(sf, func(st *agent.Record) {
		st.State, st.EndReason = agent.StateEnded, "prompt_input_exit"
	}) {
		t.Fatal("could not prepare exited thread")
	}
	// Another thread's record becomes unreadable after the card was shown.
	_, q, _, err := e.Mux().OpenSession("demo/u", mux.NewWindow{Spawn: mux.Spawn{Argv: []string{"/bin/sleep", "600"}, Dir: "/"}, Label: "main", Background: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.ThreadFile(q), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.quitNow(); err == nil {
		t.Error("quit went ahead without preserving all exited threads")
	}
	ps, err := e.Mux().Panes()
	if _, live := session.PaneIn(ps, p); err != nil || !live {
		t.Errorf("quit closed a session before preparation succeeded: %v", err)
	}
	if th, err := store.ReadThread(e.ThreadFile(p)); err != nil || th.Keep != "" {
		t.Errorf("the quit failed, and it is still marked %q, %v", th.Keep, err)
	}
}

func TestFailedCloseKeepsTheLiveThread(t *testing.T) {
	for _, held := range []bool{false, true} {
		e, p, sid, _ := threadToClose(t)
		c := closing{Agent: p, Session: sid}
		if held {
			c.Keep, c.Note = store.KeepHeld, "next"
		}
		t.Run("offline", func(t *testing.T) {
			rex.Close()
			rextest.NoRex(t)
			if err := e.end(c); err == nil {
				t.Error("close succeeded without reaching Rex")
			}
		})
		ps, err := e.Mux().Panes()
		if _, live := session.PaneIn(ps, p); err != nil || !live {
			t.Fatalf("expected a live pane after reconnect: %v", err)
		}
		if th, err := store.ReadThread(e.ThreadFile(p)); err != nil || th.SessionID != "conv" || !files.Exists(e.StateFile(p)) {
			t.Errorf("lost the live thread: %v", err)
		}
		if len(e.LostRows()) != 0 || len(lostRecords(t, e)) != 0 {
			t.Error("a second copy while the pane is live")
		}
		if err := e.end(c); err != nil {
			t.Fatal(err)
		}
		if rows := e.LostRows(); held && (len(rows) != 1 || rows[0].Note != "next") {
			t.Errorf("held thread after retry: %+v", rows)
		}
	}
}

func holdBeforeFirstHook(t *testing.T) (*Env, mux.PaneID, string) {
	t.Helper()
	e, p, sid, _ := threadToClose(t)
	sf := e.StateFile(p)
	if err := os.Remove(sf); err != nil {
		t.Fatal(err)
	}
	err := store.UpdateThread(e.ThreadFile(p), func(th *store.Thread) {
		th.Agent, th.ID, th.SessionID = agent.Codex, store.NewThreadID(), ""
	})
	if err != nil {
		t.Fatal(err)
	}
	return e, p, sid
}

func TestHoldKeepsConversationReportedDuringClose(t *testing.T) {
	e, p, _ := holdBeforeFirstHook(t)
	sf := e.StateFile(p)
	err := e.CloseAgent(sf, store.KeepHeld, "next", func() error { return nil }, func() bool {
		e.ThreadLearns(p, "first")
		if err := store.Write(sf, agent.Record{Agent: agent.Codex, SessionID: "first"}); err != nil {
			t.Error(err)
		}
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	if rows := e.LostRows(); len(rows) != 1 || rows[0].Sid != "first" || rows[0].Note != "next" {
		t.Errorf("hold lost the reported conversation: %+v", rows)
	}
}

// A hold cut off before it ended the thread's session is no hold: closed later,
// the thread is closed. One cut off after is held.
func TestHoldCutOff(t *testing.T) {
	for _, ended := range []bool{false, true} {
		e, p, sid, c := threadToClose(t)
		func() {
			defer func() { _ = recover() }()
			_ = e.CloseAgent(e.StateFile(p), store.KeepHeld, "next", func() error {
				if ended {
					return e.Mux().CloseSession(p)
				}
				panic("killed")
			}, func() bool { panic("killed") })
		}()
		if rows := e.LostRows(); len(rows) != 0 {
			t.Errorf("listed as held before it has closed: %+v", rows)
		}
		endsAgent(t, e, p, c)
		if !ended {
			if err := e.end(closing{Agent: p, Session: sid}); err != nil {
				t.Fatal(err)
			}
		}
		_, _, _ = e.AgentRows()
		rows := e.LostRows()
		if held := len(rows) == 1 && rows[0].Note == "next" && rows[0].Held != ""; held != ended || files.Exists(e.ThreadFile(p)) {
			t.Errorf("its session ended %v: %+v, thread open %v", ended, rows, files.Exists(e.ThreadFile(p)))
		}
	}
}

// A hold that fails leaves the thread open and not held: closed later, it is
// closed.
func TestFailedHoldIsNoHold(t *testing.T) {
	e, p, _, _ := threadToClose(t)
	base := t.TempDir() + "/board"
	t.Setenv("FZF_SOCK", base+".sock")
	if err := files.Put(base+".holding", "01"); err != nil {
		t.Fatal(err)
	}
	t.Run("offline", func(t *testing.T) {
		rex.Close()
		rextest.NoRex(t)
		if err := e.Hold([]string{string(p), "next"}); err == nil {
			t.Error("held without reaching Rex")
		}
	})
	if ls := lostRecords(t, e); len(ls) != 0 || !files.Exists(e.ThreadFile(p)) {
		t.Errorf("%d held records, thread open %v; want none, open", len(ls), files.Exists(e.ThreadFile(p)))
	}
	if files.Exists(base + ".holding") {
		t.Error("the footer still says it is on its way")
	}
}

func TestHoldRetryAfterFirstHook(t *testing.T) {
	e, p, sid := holdBeforeFirstHook(t)
	sf := e.StateFile(p)
	err := e.CloseAgent(sf, store.KeepHeld, "before", func() error {
		if e.threadNum(0, "") == 1 {
			t.Error("another thread can take the closing thread's number")
		}
		if len(e.LostRows()) > 0 {
			t.Error("hold visible before close")
		}
		return io.ErrUnexpectedEOF
	}, func() bool { return true })
	if err == nil {
		t.Fatal("close should have failed")
	}
	if err := store.Write(sf, agent.Record{Agent: agent.Codex, SessionID: "first"}); err != nil {
		t.Fatal(err)
	}
	if err := e.end(closing{Agent: p, Session: sid, Keep: store.KeepHeld, Note: "after"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Write(e.ThreadFile(p), store.Thread{ID: store.NewThreadID(), Num: 2}); err != nil {
		t.Fatal(err)
	}
	if rows := e.LostRows(); len(rows) != 1 || rows[0].Sid != "first" || rows[0].Note != "after" {
		t.Errorf("retry should expose one updated hold: %+v", rows)
	}
}

// A thread closed before its agent reported (its card read no pid), whose
// agent then started: closed, never kept as lost to come back.
func TestCloseBeforeTheFirstHook(t *testing.T) {
	e, p, _, c := threadToClose(t)
	store.UpdateState(e.StateFile(p), func(r *agent.Record) { r.State, r.Pid = agent.StateIdle, "" })
	if err := e.Close([]string{"--yes", string(p)}); err != nil {
		t.Fatal(err)
	}
	endsAgent(t, e, p, c)
	_, _, _ = e.AgentRows()
	if ls := lostRecords(t, e); len(ls) != 0 || files.Exists(e.ThreadFile(p)) {
		t.Errorf("closed: %d lost records, record kept %v; want none", len(ls), files.Exists(e.ThreadFile(p)))
	}
}

// A board refreshing as the closing ends the thread's session (its
// agent's SessionEnd pushes it) does not keep the thread as lost; one you
// held stays held, with your note.
func TestCloseRacesARefresh(t *testing.T) {
	for _, held := range []bool{false, true} {
		e, p, sid, c := threadToClose(t)
		closes := closing{Agent: p, Session: sid, Pid: strconv.Itoa(c.Process.Pid)}
		if held {
			closes.Keep, closes.Note = store.KeepHeld, "next: the docs"
		}
		done := make(chan error, 1)
		go func() { done <- e.end(closes) }()
		// The session ended, the tail waiting for its agent: the hangup's
		// SessionEnd, and a board's refresh.
		for i := 0; ; i++ {
			if ps, err := e.Mux().Panes(); err == nil {
				if _, ok := session.PaneIn(ps, p); !ok {
					break
				}
			}
			if i == 50 {
				t.Fatal("the thread's session did not end")
			}
			time.Sleep(50 * time.Millisecond)
		}
		store.UpdateState(e.StateFile(p), func(r *agent.Record) { r.State, r.EndReason = agent.StateEnded, "other" })
		_, _, _ = e.AgentRows()
		endsAgent(t, e, p, c)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		ls := lostRecords(t, e)
		switch {
		case held && (len(ls) != 1 || ls[0].Held == 0 || ls[0].Note != "next: the docs"):
			t.Errorf("held, then closed: %+v, want it held with its note", ls)
		case !held && len(ls) != 0:
			t.Errorf("closed: %d lost records, want none", len(ls))
		}
		if files.Exists(e.ThreadFile(p)) || files.Exists(e.StateFile(p)) {
			t.Errorf("closed (held %v): its files stay", held)
		}
	}
}

// closeCase sets up a thread to close (closing's) whose worktree weaver
// made, clean and merged into main (so nothing in it would be lost), on
// the sweep's list; its agent idle and with no pid, so the closing does not
// wait for it. Its worktree.
func closeCase(t *testing.T) (e *Env, p mux.PaneID, wt string) {
	t.Helper()
	ownWorktrunk(t)
	e, p, _, _ = threadToClose(t)
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	repo, wt := dir+"/repo", dir+"/repo.feat"
	for _, args := range [][]string{
		{"init", "-q", "-b", "main", repo},
		{"-C", repo, "-c", "user.email=t@e", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "init"},
		{"-C", repo, "worktree", "add", "-q", "-b", "feat", wt},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	th, _ := store.ReadThread(e.ThreadFile(p))
	th.Worktree, th.Repo, th.Branch = wt, repo, "feat"
	if err := store.Write(e.ThreadFile(p), th); err != nil {
		t.Fatal(err)
	}
	store.UpdateState(e.StateFile(p), func(r *agent.Record) { r.State, r.Pid = agent.StateIdle, "" })
	e.noteWorktree(wt, repo)
	return e, p, wt
}

// agentStays is for a test whose agent does not exit: weaver soon stops
// waiting for it.
func agentStays(t *testing.T) {
	wait := agentExitWait
	agentExitWait = 200 * time.Millisecond
	t.Cleanup(func() { agentExitWait = wait })
}

// A held thread cannot be resumed beside the agent that is still leaving it.
func TestResumeWaitsForTheAgentToExit(t *testing.T) {
	agentStays(t)
	e, p, _, c := threadToClose(t)
	if err := store.UpdateThread(e.ThreadFile(p), func(th *store.Thread) { th.Worktree = t.TempDir() }); err != nil {
		t.Fatal(err)
	}
	if err := e.Hold([]string{string(p), "next"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Resume([]string{"conv"}); err == nil || !strings.Contains(err.Error(), "still running") {
		t.Errorf("resumed beside its agent: %v", err)
	}
	endsAgent(t, e, p, c)
	if err := e.Resume([]string{"conv"}); err != nil {
		t.Errorf("once it has exited: %v", err)
	}
}

// A close killed as it waits for the agent has closed the thread.
func TestCloseKilledAsItWaits(t *testing.T) {
	e, p, _, c := threadToClose(t)
	func() {
		defer func() { _ = recover() }()
		_ = e.CloseAgent(e.StateFile(p), "", "", func() error { return e.Mux().CloseSession(p) }, func() bool { panic("killed") })
	}()
	endsAgent(t, e, p, c)
	_, _, _ = e.AgentRows()
	e.GC()
	if ls := lostRecords(t, e); len(ls) != 0 || files.Exists(e.StateFile(p)) {
		t.Errorf("closed: lost %+v, state kept %v", ls, files.Exists(e.StateFile(p)))
	}
}

// An agent that outlives its session by more than closing waits keeps its
// worktree, from the sweep too. Its thread is closed all the same, and does
// not come back once the agent has gone.
func TestCloseBeforeTheAgentExits(t *testing.T) {
	agentStays(t)
	e, p, wt := closeCase(t)
	agentProc := exec.Command("/bin/sleep", "600")
	if err := agentProc.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = agentProc.Process.Kill(); _ = agentProc.Wait() })
	store.UpdateState(e.StateFile(p), func(r *agent.Record) {
		r.Pid, r.StartCwd = json.Number(strconv.Itoa(agentProc.Process.Pid)), wt
		r.State, r.EndReason = agent.StateEnded, "other"
	})
	if err := e.Close([]string{"--yes", "--remove-worktree", string(p)}); err != nil {
		t.Errorf("close: %v", err)
	}
	e.editWorktrees(func(ws []madeWorktree) []madeWorktree {
		ws[0].at -= 7200
		return ws
	})
	_, _, _ = e.AgentRows()
	e.GC()
	e.SweepWorktrees(io.Discard)
	if !files.Exists(wt) {
		t.Error("the worktree went from under a running agent")
	}
	_ = agentProc.Process.Kill()
	_ = agentProc.Wait()
	_, _, _ = e.AgentRows()
	e.GC()
	if ls := lostRecords(t, e); len(ls) != 0 || files.Exists(e.ThreadFile(p)) || files.Exists(e.StateFile(p)) {
		t.Errorf("closed: lost %+v, record kept %v", ls, files.Exists(e.ThreadFile(p)))
	}
	if e.SweepWorktrees(io.Discard); files.Exists(wt) {
		t.Error("the worktree stays once the agent has gone")
	}
}

// A close killed after it ended the session leaves the thread to close
// again. While it runs, a second close is refused.
func TestCloseAfterAKilledClose(t *testing.T) {
	e, p, _, c := threadToClose(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	spec, err := json.Marshal(closeProgram{Env: *e.Env, Args: []string{"--yes", string(p)}, Out: t.TempDir() + "/returned"})
	if err != nil {
		t.Fatal(err)
	}
	first := exec.Command(self, "-test.run=^TestCloseProgram$")
	first.Env = append(os.Environ(), "WVR_TEST_CLOSE="+string(spec))
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = first.Process.Kill(); _ = first.Wait() })
	for i := 0; ; i++ {
		if ps, err := e.Mux().Panes(); err == nil {
			if _, ok := session.PaneIn(ps, p); !ok {
				break
			}
		}
		if i == 100 {
			t.Fatal("the first close did not end the session")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := e.Close([]string{"--yes", string(p)}); err == nil {
		t.Error("two closes of one thread at once")
	}
	_ = first.Process.Kill()
	_ = first.Wait()
	_ = c.Process.Kill()
	_ = c.Wait()
	if err := e.Close([]string{"--yes", string(p)}); err != nil {
		t.Errorf("close again: %v", err)
	}
	if ls := lostRecords(t, e); len(ls) != 0 || files.Exists(e.ThreadFile(p)) || files.Exists(e.StateFile(p)) {
		t.Errorf("closed again: lost %+v, record kept %v", ls, files.Exists(e.ThreadFile(p)))
	}
}

// closeInTerminal runs `wvr close ARGS` on e in a terminal of its own
// (script's), as the board's x runs it in a popup, presses key once its
// card's buttons show (none: it asks nothing), and returns what Close
// returned ("<nil>" for nothing).
func closeInTerminal(t *testing.T, e *Env, key string, args ...string) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir() + "/returned"
	spec, _ := json.Marshal(closeProgram{Env: *e.Env, Args: args, Out: out})
	c := exec.Command("/usr/bin/script", "-q", "/dev/null", self, "-test.run=^TestCloseProgram$")
	c.Env = append(os.Environ(), "WVR_TEST_CLOSE="+string(spec))
	in, err := c.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var screen bytes.Buffer
	c.Stdout = writerFunc(func(b []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return screen.Write(b)
	})
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = in.Close(); _ = c.Process.Kill(); _ = c.Wait() }()
	shown := func() string {
		mu.Lock()
		defer mu.Unlock()
		return reSGR.ReplaceAllString(screen.String(), "")
	}
	waitFor := func(what string, done func() bool) {
		t.Helper()
		for i := 0; !done(); i++ {
			if i == 300 { // 30 s: a loaded machine is slow, a close that hangs still fails
				t.Fatalf("%s; the terminal shows:\n%s", what, shown())
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	if key != "" {
		// The buttons ask where the cursor is, as a terminal answers.
		waitFor("no card's buttons", func() bool { return strings.Contains(shown(), "\033[6n") })
		if _, err := io.WriteString(in, "\033[9;1R"); err != nil {
			t.Fatal(err)
		}
		waitFor("no card's buttons", func() bool { return strings.Contains(shown(), " n cancel ") })
		if _, err := io.WriteString(in, key); err != nil {
			t.Fatal(err)
		}
	}
	waitFor("close did not return after "+strconv.Quote(key), func() bool { return files.Exists(out) })
	b, _ := os.ReadFile(out)
	return string(b)
}

type closeProgram struct {
	Env  session.Env
	Args []string
	Out  string
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(b []byte) (int, error) { return f(b) }

// TestCloseProgram is the `wvr close` closeInTerminal runs.
func TestCloseProgram(t *testing.T) {
	spec := os.Getenv("WVR_TEST_CLOSE")
	if spec == "" {
		t.Skip("closeInTerminal runs it")
	}
	var c closeProgram
	if err := json.Unmarshal([]byte(spec), &c); err != nil {
		t.Fatal(err)
	}
	err := (&Env{&c.Env}).Close(c.Args)
	if err := os.WriteFile(c.Out, []byte(fmt.Sprint(err)), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Closing a thread whose worktree may go is one card: y closes it and
// removes the worktree, k closes it and keeps the worktree for good (off
// the sweep's list), and n, esc or enter close nothing and leave the
// worktree to the sweep. --yes asks nothing and leaves the worktree to the
// sweep, unless --remove-worktree.
func TestCloseCard(t *testing.T) {
	rextest.Need(t, rex.Bin())
	cancelled := cli.ErrCancelled.Error()
	for _, c := range []struct {
		name, key string
		args      []string
		returned  string
		closed    bool
		removed   bool
		listed    bool
	}{
		{"enter cancels", "\r", nil, cancelled, false, false, true},
		{"esc cancels", "\x1b", nil, cancelled, false, false, true},
		{"n cancels", "n", nil, cancelled, false, false, true},
		{"k keeps the worktree", "k", nil, "<nil>", true, false, false},
		{"y removes it", "y", nil, "<nil>", true, true, false},
		{"--yes leaves it to the sweep", "", []string{"--yes"}, "<nil>", true, false, true},
		{"--yes --remove-worktree removes it", "", []string{"--yes", "--remove-worktree"}, "<nil>", true, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, p, wt := closeCase(t)
			got := closeInTerminal(t, e, c.key, append(c.args, string(p))...)
			closed, removed, listed := !files.Exists(e.ThreadFile(p)), !files.Exists(wt), hasDir(e.worktreesMade(), wt)
			if got != c.returned || closed != c.closed || removed != c.removed || listed != c.listed {
				t.Errorf("returned %q, closed %v, worktree removed %v, on the sweep's list %v; want %q, %v, %v, %v",
					got, closed, removed, listed, c.returned, c.closed, c.removed, c.listed)
			}
		})
	}
}

// anotherThread adds thread num beside closeCase's thread in pane first: a
// session of its own, its agent idle with no pid, and a worktree weaver
// made in the same repository, clean and merged. Its pane and worktree.
func anotherThread(t *testing.T, e *Env, first mux.PaneID, num int) (mux.PaneID, string) {
	t.Helper()
	name := fmt.Sprintf("t%d", num)
	_, p, _, err := e.Mux().OpenSession("demo/"+name, mux.NewWindow{Spawn: mux.Spawn{Argv: []string{"/bin/sleep", "600"}, Dir: "/"}, Label: "main", Background: true})
	if err != nil {
		t.Fatal(err)
	}
	th, _ := store.ReadThread(e.ThreadFile(first))
	wt := th.Repo + "." + name
	if out, err := exec.Command("git", "-C", th.Repo, "worktree", "add", "-q", "-b", name, wt).CombinedOutput(); err != nil {
		t.Fatalf("git worktree add: %v\n%s", err, out)
	}
	n, _ := strconv.Atoi(string(p))
	pane := jsonx.Int(n)
	thread := store.Thread{Num: num, Name: name, Pane: &pane, Created: 78,
		Worktree: wt, Repo: th.Repo, Branch: name}
	if err := store.Write(e.ThreadFile(p), thread); err != nil {
		t.Fatal(err)
	}
	idle := agent.Record{Pane: pane, Agent: agent.Claude, State: agent.StateIdle, TS: time.Now().Unix()}
	if err := store.Write(e.StateFile(p), idle); err != nil {
		t.Fatal(err)
	}
	e.noteWorktree(wt, th.Repo)
	return p, wt
}

// A second thread on a worktree weaver made for a first has it on its card
// once the first has closed; kept there, it is no longer weaver's to remove,
// though the thread's record is still there.
func TestSecondThreadsCardHasTheWorktree(t *testing.T) {
	e, p, wt := closeCase(t)
	q, _ := anotherThread(t, e, p, 2)
	if err := store.UpdateThread(e.ThreadFile(q), func(th *store.Thread) { th.Worktree = wt }); err != nil {
		t.Fatal(err)
	}
	plan := func() closePlan {
		t.Helper()
		panes, _ := e.Panes()
		c, err := e.planClose(q, panes)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	if c := plan(); c.removable || !strings.Contains(c.keep, "thread 01 in it") {
		t.Errorf("while the first is open: %+v", c)
	}
	if err := os.Remove(e.ThreadFile(p)); err != nil {
		t.Fatal(err)
	}
	if c := plan(); !c.removable {
		t.Errorf("once the first has closed: stays, %q", c.keep)
	}
	e.forgetWorktree(wt)
	e.SweepWorktrees(io.Discard)
	if c := plan(); c.removable || hasDir(e.worktreesMade(), wt) {
		t.Error("kept on its card, then listed again")
	}
}

// One card closes several threads: y closes every one and removes their
// worktrees, k closes them and keeps every worktree for good (off the
// sweep's list), n closes none and leaves the worktrees to the sweep.
func TestCloseSeveral(t *testing.T) {
	rextest.Need(t, rex.Bin())
	for _, c := range []struct {
		key, returned           string
		closed, removed, listed bool
	}{
		{"y", "<nil>", true, true, false},
		{"k", "<nil>", true, false, false},
		{"n", cli.ErrCancelled.Error(), false, false, true},
	} {
		t.Run(c.key, func(t *testing.T) {
			e, p, wt := closeCase(t)
			q, wt2 := anotherThread(t, e, p, 2)
			if got := closeInTerminal(t, e, c.key, string(p), string(q)); got != c.returned {
				t.Errorf("returned %q, want %q", got, c.returned)
			}
			for _, x := range []mux.PaneID{p, q} {
				if closed := !files.Exists(e.ThreadFile(x)); closed != c.closed {
					t.Errorf("thread in pane %s closed %v, want %v", x, closed, c.closed)
				}
			}
			for _, w := range []string{wt, wt2} {
				if removed, listed := !files.Exists(w), hasDir(e.worktreesMade(), w); removed != c.removed || listed != c.listed {
					t.Errorf("worktree %s removed %v, on the sweep's list %v; want %v, %v", w, removed, listed, c.removed, c.listed)
				}
			}
		})
	}
}

// The branch it says stays is the one the worktree is on, which its agent
// may have switched since the thread was made.
func TestCloseCardNamesTheBranchItIsOn(t *testing.T) {
	wt := t.TempDir()
	if err := errors.Join(os.Mkdir(wt+"/.git", 0o755), os.WriteFile(wt+"/.git/HEAD", []byte("ref: refs/heads/fix-two\n"), 0o644)); err != nil {
		t.Fatal(err)
	}
	c := closePlan{removable: true, thread: store.Thread{Num: 1, Name: "fix one", Branch: "fix-one", Worktree: wt}}
	if card := reSGR.ReplaceAllString(closeCard("", []closePlan{c}, true), ""); !strings.Contains(card, "branch fix-two stays") {
		t.Errorf("the worktree is on fix-two; its card:\n%s", card)
	}
}

// The card for several lists each thread by its number, name and state,
// counts the worktrees that go, and says why each one that stays stays.
func TestCloseCardSeveral(t *testing.T) {
	cs := []closePlan{
		{thread: store.Thread{Num: 2, Name: "fix login"}, called: "Fix login", state: "idle", closing: closing{Panel: "8", Session: "s2"}, removable: true},
		{thread: store.Thread{Num: 5, Name: "add retry"}, called: "Add retry", state: "working", closing: closing{Panel: "11", Session: "s5"}, keep: "~/w/retry · 2 uncommitted files"},
	}
	got := reSGR.ReplaceAllString(closeCard("", cs, true), "")
	for _, want := range []string{"close  2 threads", "02 Fix login · idle", "05 Add retry · working",
		"goes  their agents, reviews and sessions", "and 1 worktree", "stays  ~/w/retry · 2 uncommitted files"} {
		if !strings.Contains(got, want) {
			t.Errorf("the card has no %q:\n%s", want, got)
		}
	}
}

// A closing that fails among several is said as it fails, and the rest
// still close: here the first thread's worktree took a file after the card
// read it clean, so it stays, and the second's goes.
func TestCloseEachSaysAFailure(t *testing.T) {
	e, p, wt := closeCase(t)
	q, wt2 := anotherThread(t, e, p, 2)
	panes, _ := e.Panes()
	var cs []closing
	for _, x := range []mux.PaneID{p, q} {
		c, err := e.planClose(x, panes)
		if err != nil || !c.removable {
			t.Fatalf("plan for pane %s: %+v, %v; want its worktree removable", x, c, err)
		}
		c.Worktree, c.Repo = c.thread.Worktree, c.thread.Repo
		cs = append(cs, c.closing)
	}
	if err := os.WriteFile(wt+"/new.txt", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.closeEach(cs, panes); err == nil || !strings.HasPrefix(err.Error(), "kept ") {
		t.Errorf("returned %v; want the worktree kept", err)
	}
	if !files.Exists(wt) || files.Exists(wt2) || files.Exists(e.ThreadFile(q)) {
		t.Errorf("first worktree kept %v, second removed %v, second thread closed %v; want all true",
			files.Exists(wt), !files.Exists(wt2), !files.Exists(e.ThreadFile(q)))
	}
}
