package main

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/robbowland/weaver/internal/rex"
	"github.com/robbowland/weaver/internal/rex/rextest"
)

// A thread on hold ends its agent and keeps its conversation and your
// note; it comes back when you ask for it, where it worked.
func TestHoldAndResume(t *testing.T) {
	t.Parallel()
	w := startWeaver(t)
	a := w.thread("--here", "fix the login")
	a.hold("next: the docs")
	if !a.ended() {
		t.Error("held, and its agent runs on")
	}
	w.wvr("resume", a.ID)
	b := w.started()
	if !b.Resumed || b.ID != a.ID || b.Dir != a.Dir {
		t.Errorf("resumed as %+v, was %+v", b, a)
	}
	if got := w.wvr("resume"); !strings.Contains(got, "no lost threads") {
		t.Errorf("still kept once resumed: %q", got)
	}
}

// However the session went, its threads come back as weaver starts, each
// under its number, but for one on hold.
func TestThreadsComeBack(t *testing.T) {
	rextest.Need(t, rex.Bin())
	t.Parallel()
	for how, again := range map[string]func(w *weaver){
		"Rex restarted": func(w *weaver) { w.stop(); w.start() },
		"quit":          func(w *weaver) { w.wvr("quit", "--yes"); w.open() },
	} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			w := startWeaver(t)
			// One alone first: the board and the start-up settle it at the same moment.
			a := w.thread("--here", "fix the login")
			again(w)
			if back := w.started(); back.ID != a.ID {
				t.Errorf("came back: %+v, was %+v", back, a)
			}
			held, b := w.thread("--here", "try an idea"), w.thread("--here", "write the docs")
			held.hold("later")
			again(w)
			back, want := []string{w.started().ID, w.started().ID}, []string{a.ID, b.ID}
			slices.Sort(back)
			slices.Sort(want)
			if !slices.Equal(back, want) {
				t.Errorf("came back: %v, want %v, not %s", back, want, held.ID)
			}
			w.shows("01 [x]  fix the login")
			w.shows("03 [x]  write the docs")
			if got := w.wvr("resume"); !strings.Contains(got, "held: later") || strings.Count(got, " ago ") != 1 {
				t.Errorf("left: %q", got)
			}
		})
	}
}

// With WEAVER_RESTORE=0 lost threads wait for you; `wvr resume --all` brings
// them back, but for one on hold.
func TestThreadsWaitForYou(t *testing.T) {
	t.Parallel()
	w := startWeaver(t)
	held, a, b := w.thread("--here", "try an idea"), w.thread("--here", "fix the login"), w.thread("--here", "write the docs")
	held.hold("later")
	w.stop()
	w.until("the agents to end with Rex", func() bool { return a.ended() && b.ended() })
	w.start("WEAVER_RESTORE=0")
	w.until("all three to be listed", func() bool { return strings.Count(w.wvr("resume"), " ago ") == 3 })
	w.wvr("resume", "--all")
	back := []string{w.started().ID, w.started().ID}
	want := []string{a.ID, b.ID}
	slices.Sort(back)
	slices.Sort(want)
	if !slices.Equal(back, want) {
		t.Errorf("came back: %v, want %v", back, want)
	}
	if got := w.wvr("resume"); !strings.Contains(got, "held: later") {
		t.Errorf("left: %q", got)
	}
}

// A thread in a worktree of its own starts from the remote's default
// branch as it is now, and the worktree goes with it when you say so.
func TestNewWorktree(t *testing.T) {
	t.Parallel()
	w := startWeaver(t)
	up := w.dir + "/up.git"
	w.git(w.dir, "init", "-q", "--bare", "-b", "main", up)
	w.git(w.repo, "remote", "add", "origin", up)
	w.git(w.repo, "push", "-q", "-u", "origin", "main")
	w.git(w.repo, "commit", "-q", "--allow-empty", "-m", "newer on the remote")
	w.git(w.repo, "push", "-q", "origin", "main")
	newer := w.git(w.repo, "rev-parse", "HEAD")
	w.git(w.repo, "reset", "-q", "--hard", "HEAD~1")
	w.git(w.repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	a := w.thread("--worktree", "-b", "topic", "fix the login")
	if a.Dir == w.repo {
		t.Fatal("no worktree of its own")
	}
	if got := w.git(a.Dir, "rev-parse", "HEAD"); got != newer {
		t.Errorf("starts from %s, not the remote's %s", got, newer)
	}
	a.wvr("close", "--yes", "--remove-worktree")
	w.until("its worktree to go", func() bool {
		_, err := os.Stat(a.Dir)
		return os.IsNotExist(err)
	})
}

// An agent weaver did not start becomes a thread: it ends, and its
// conversation goes on in a session of its own.
func TestAdopt(t *testing.T) {
	t.Parallel()
	w := startWeaver(t)
	w.rex("window", "new", "-s", w.home, "helper", "--focus=false", "-c", w.repo, "--shell=none", "--",
		w.dir+"/bin/claude", "--session-id", "aaaaaaaa-0000-4000-8000-000000000001", "check the tests")
	a := w.started()
	a.wvr("adopt")
	b := w.started()
	if !a.ended() || !b.Resumed || b.ID != a.ID || b.Session == a.Session {
		t.Errorf("adopted as %+v, was %+v", b, a)
	}
}

// A conversation open in another terminal is not opened here beside it,
// whether it is a thread on hold or none of weaver's; ended there, it is.
func TestNotBesideAnotherTerminal(t *testing.T) {
	t.Parallel()
	w := startWeaver(t)
	held := w.thread("--here", "fix the login")
	held.hold("later")
	for _, c := range []struct{ command, id, start string }{
		{"resume", held.ID, "--resume"},
		{"adopt", "bbbbbbbb-0000-4000-8000-000000000002", "--session-id"},
	} {
		there := exec.CommandContext(t.Context(), w.dir+"/bin/claude", c.start, c.id, "read the logs")
		there.Dir, there.Env = w.repo, w.env
		if err := there.Start(); err != nil {
			t.Fatal(err)
		}
		a := w.started()
		if got := w.refused(c.command, c.id); !strings.Contains(got, "outside this session") {
			t.Errorf("wvr %s says %q", c.command, got)
		}
		_ = there.Process.Signal(syscall.SIGTERM)
		_ = there.Wait()
		w.wvr(c.command, c.id)
		if b := w.started(); !b.Resumed || b.ID != a.ID {
			t.Errorf("wvr %s opened %+v", c.command, b)
		}
	}
}

// Restarted, a thread's agent is a new process on the same conversation;
// one in the middle of a turn is left alone.
func TestRestart(t *testing.T) {
	t.Parallel()
	w := startWeaver(t)
	a, busy := w.thread("--here", "fix the login"), w.thread("--here", "keep working")
	w.wvr("restart", "--all")
	b := w.started()
	w.until("the old agent to end", a.ended)
	if !b.Resumed || b.ID != a.ID || !busy.runs() {
		t.Errorf("restarted as %+v, was %+v; the busy one runs: %v", b, a, busy.runs())
	}
}

// A thread closed from its own agent (`! wvr close`) ends, session and all.
func TestCloseFromItsAgent(t *testing.T) {
	t.Parallel()
	w := startWeaver(t)
	a := w.thread("--here", "fix the login")
	a.wvr("close", "--yes")
	w.until("its agent to end", a.ended)
	w.until("its session to go", func() bool {
		return !strings.Contains(w.rex("api", "call", "session.list", "{}"), a.Session)
	})
	if got := w.wvr("resume"); !strings.Contains(got, "no lost threads") {
		t.Errorf("closed, and kept as lost: %q", got)
	}
}

// The board's keys, pressed on it: h and a note put the thread under the
// cursor on hold, and enter on its row under HELD brings it back.
func TestBoardKeys(t *testing.T) {
	t.Parallel()
	w := startWeaver(t)
	a := w.thread("--here", "fix the login")
	w.shows("01 [x]  fix the login")
	w.press("h")
	w.shows("hold 01")
	w.press("next: the docs", "enter")
	w.until("the held agent to end", a.ended)
	w.shows("next: the docs")
	w.press("enter")
	if b := w.started(); !b.Resumed || b.ID != a.ID {
		t.Errorf("enter on the held row opened %+v", b)
	}
}
