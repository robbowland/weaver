package store

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/robbowland/weaver/internal/agent"
)

// A member of an unexpected type reads as its zero value; the rest reads.
func TestReadStateTolerant(t *testing.T) {
	f := filepath.Join(t.TempDir(), "s.json")
	for _, c := range []struct {
		json   string
		ok     bool
		prompt string
	}{
		{`{"state":"done","turn":"3","prompt":"hi","tasks":{"x":1}}`, true, "hi"},
		{`{"state":"done","prompt":"hi"}` + "\n" + `junk`, true, "hi"},
		{`["state","done"]`, false, ""},
		{`"done"`, false, ""},
	} {
		if err := os.WriteFile(f, []byte(c.json), 0o644); err != nil {
			t.Fatal(err)
		}
		s, err := ReadState(f)
		if (err == nil) != c.ok || s.Prompt != c.prompt {
			t.Errorf("%s: err %v prompt %q, want ok %v prompt %q", c.json, err, s.Prompt, c.ok, c.prompt)
		}
		if c.ok && (s.State != agent.StateDone || s.Turn != 0 || len(s.Tasks) != 0) {
			t.Errorf("%s: %+v", c.json, s)
		}
	}
}

// A thread is about its task; one from an item, told nothing, about the
// item.
func TestThreadAbout(t *testing.T) {
	for _, c := range []struct {
		th   Thread
		want string
	}{
		{Thread{Task: "fix it"}, "fix it"},
		{Thread{Task: "fix it", Item: &ThreadItem{Ref: "o/r#45", Title: "Add a flag"}}, "fix it"},
		{Thread{Item: &ThreadItem{Ref: "o/r#45", Title: "Add a flag"}}, "#45 Add a flag"},
		{Thread{Task: " ", Item: &ThreadItem{Ref: "ENG-42", Title: "Fix it"}}, "ENG-42 Fix it"},
		{Thread{}, ""},
	} {
		if got := c.th.About(); got != c.want {
			t.Errorf("%+v: %q, want %q", c.th, got, c.want)
		}
	}
}

// A thread is called by the name you gave it, else its agent's, else its
// conversation's title; not by the name weaver started that conversation
// with (claude -n), which is only its branch, whatever the branch became.
func TestThreadCalled(t *testing.T) {
	base := Thread{Name: "fix-it", Branch: "fix-it", ConvName: "fix-it"}
	renamed := Thread{Name: "fix/flaky-test", Branch: "fix/flaky-test", ConvName: "fix-it"}
	old := Thread{Name: "fix-it", Branch: "fix-it"} // from before ConvName
	for _, c := range []struct {
		th         Thread
		conv, want string
	}{
		{base, "fix-it", ""},
		{renamed, "fix-it", ""},
		{old, "fix-it", ""},
		{base, "Fix the flaky test", "Fix the flaky test"},
		{Thread{Name: "fix-it", AgentTitle: "Flaky test fix"}, "fix-it", "Flaky test fix"},
		{Thread{Name: "fix-it", AgentTitle: "Flaky test fix"}, "Claude's own", "Flaky test fix"},
		{Thread{Name: "fix-it", Title: "Mine", AgentTitle: "Flaky test fix"}, "Claude's own", "Mine"},
		{Thread{}, "a hand-started agent's title", "a hand-started agent's title"},
	} {
		if got := c.th.Called(c.conv); got != c.want {
			t.Errorf("%+v.Called(%q) = %q, want %q", c.th, c.conv, got, c.want)
		}
	}
}

// The agent's name for its thread never replaces yours, unless it is for
// a new topic; a name you give after that holds until the next one. Its
// latest name is kept under yours, which clearing yours gives back.
func TestThreadAgentNames(t *testing.T) {
	th := Thread{}
	if !th.AgentNames("Flaky test fix") || th.Called("") != "Flaky test fix" {
		t.Errorf("unnamed: %+v, want the agent's name", th)
	}
	th.Title = "Mine"
	if th.AgentNames("Something else") || th.Called("") != "Mine" {
		t.Errorf("named by you: %+v, want yours kept", th)
	}
	th.NewTopic("Release notes")
	if th.Called("") != "Release notes" {
		t.Errorf("a new topic: %+v, want the agent's name for it", th)
	}
	th.Title = "Mine again"
	if th.AgentNames("Something else") || th.Called("") != "Mine again" {
		t.Errorf("named by you after a new topic: %+v, want yours kept", th)
	}
	th.Title = ""
	if th.Called("") != "Something else" {
		t.Errorf("yours cleared: %+v, want the agent's latest name", th)
	}
}

// A thread is shown as it is called, else by the first line of what it is
// about: its task, else its item.
func TestThreadShown(t *testing.T) {
	for _, c := range []struct {
		th         Thread
		conv, want string
	}{
		{Thread{Task: "Say hello\nthen goodbye", Title: "Mine"}, "", "Mine"},
		{Thread{Task: "Say hello\nthen goodbye"}, "Greeting", "Greeting"},
		{Thread{Task: "Say hello\nthen goodbye"}, "", "Say hello"},
		{Thread{Item: &ThreadItem{Ref: "o/r#45", Title: "Add a flag"}}, "", "#45 Add a flag"},
		{Thread{}, "", ""},
	} {
		if got := c.th.Shown(c.conv); got != c.want {
			t.Errorf("%+v.Shown(%q) = %q, want %q", c.th, c.conv, got, c.want)
		}
	}
}

// A thread resumes in a directory that is there, though its agent had gone to
// one removed since.
func TestLostDir(t *testing.T) {
	d := t.TempDir()
	for _, c := range []struct{ started, worktree, repo, want string }{
		{d, "/gone/a", "/gone/r", d},
		{"/gone/entered", d, "/gone/r", d},
		{"/gone/entered", "/gone/a", d, d},
		{"/gone/entered", "/gone/a", "/gone/r", "/gone/entered"},
	} {
		l := Lost{State: agent.Record{StartCwd: c.started}, Thread: Thread{Worktree: c.worktree, Repo: c.repo}}
		if got := l.Dir(); got != c.want {
			t.Errorf("started in %s, worktree %s, repository %s: resumes in %s, want %s", c.started, c.worktree, c.repo, got, c.want)
		}
	}
}

// A thread's own directory stays its own through what changes its record
// (a rename, a pane, a new worktree), and is another thread's for another
// ID: two made in the same second in the same checkout too.
func TestThreadDir(t *testing.T) {
	th := Thread{ID: NewThreadID(), Created: 100, Worktree: "/w/a", Name: "a"}
	moved := th
	moved.Name, moved.Title, moved.Num, moved.Worktree = "b", "B", 7, "/w/b"
	if th.Dir("/s") != moved.Dir("/s") {
		t.Errorf("renamed: %s, was %s", moved.Dir("/s"), th.Dir("/s"))
	}
	twin := Thread{ID: NewThreadID(), Created: 100, Worktree: "/w/a", Name: "a"}
	if twin.Dir("/s") == th.Dir("/s") {
		t.Errorf("two threads made at once in one checkout share %s", th.Dir("/s"))
	}
	if d := th.Dir("/s"); filepath.Dir(d) != "/s/threads" {
		t.Errorf("not under /s/threads: %s", d)
	}
}

// A thread made before threads had IDs keeps the directory it was made
// with: its context and the comments it was given stay its own.
func TestThreadDirBeforeIDs(t *testing.T) {
	th := Thread{Created: 100, Worktree: "/w/a"}
	if got, want := th.Dir("/s"), "/s/threads/100-b3761c37"; got != want {
		t.Errorf("Dir = %s, want %s", got, want)
	}
}

// A lock's holder can remove its file with the rest of a pane's, as another
// waits for it: whoever has it after, no one else has it too.
func TestLockWhoseFileGoes(t *testing.T) {
	f := t.TempDir() + "/rex-w_3.ending"
	release, err := TryLock(f, 0)
	if err != nil {
		t.Fatal(err)
	}
	waited := make(chan error, 1)
	go func() {
		_, err := TryLock(f, 2*time.Second)
		waited <- err
	}()
	time.Sleep(100 * time.Millisecond)
	if err := os.Remove(f + ".lock"); err != nil {
		t.Fatal(err)
	}
	release()
	if err := <-waited; err != nil {
		t.Fatal(err)
	}
	if _, err := TryLock(f, 0); err != ErrLocked {
		t.Errorf("a second holder: %v, want %v", err, ErrLocked)
	}
}
