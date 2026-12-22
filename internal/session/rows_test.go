package session

import (
	"os"
	"testing"

	"github.com/robbowland/weaver/internal/agent"
	"github.com/robbowland/weaver/internal/store"
)

// A helper (no thread, its pane in a thread's session) is its thread's,
// and the helper that has needed you longest rolls into its thread as
// every list shows it: a thread done or exited needs you, saying which
// helper waits on what. A helper merely done rolls nothing in.
func TestRollUp(t *testing.T) {
	rows := []Row{
		{Pane: "1", Session: "session:t", Tnum: 1, State: agent.StateDone, Title: "greet"},
		{Pane: "2", Session: "session:t", WindowName: "lint", State: agent.StateNeedsYou, Waiting: "Bash: lint", Since: 9},
		{Pane: "3", Session: "session:t", WindowName: "tests", State: agent.StateNeedsYou, Waiting: "Bash: go test", Since: 5},
		{Pane: "4", Session: "session:u", Tnum: 2, State: agent.StateIdle, Exited: true},
		{Pane: "5", Session: "session:u", State: agent.StateNeedsYou, Since: 3},
		{Pane: "6", Session: "session:v", Tnum: 3, State: agent.StateWorking},
		{Pane: "7", Session: "session:v", State: agent.StateDone},
		{Pane: "8", Session: "session:home", State: agent.StateNeedsYou},
	}
	rollUp(rows)
	for i, want := range []int{1, 1, 1, 2, 2, 3, 3, 0} {
		if rows[i].Thread != want || rows[i].Helper() != (rows[i].Tnum == 0 && want > 0) {
			t.Errorf("row %s: thread %d (helper %v), want %d", rows[i].Pane, rows[i].Thread, rows[i].Helper(), want)
		}
	}
	if s := rows[0].Shown(); s.State != agent.StateNeedsYou || s.Waiting != "tests: Bash: go test" || s.Since != 5 || rows[0].Via.Pane != "3" {
		t.Errorf("thread 1, two helpers waiting: %+v, want the longest-waiting's", s)
	}
	if s := rows[3].Shown(); s.State != agent.StateNeedsYou || s.Exited || s.Since != 3 {
		t.Errorf("thread 2, exited, its helper waiting: %+v", s)
	}
	if s := rows[5].Shown(); s.State != agent.StateWorking || rows[5].Via != nil {
		t.Errorf("thread 3, its helper done: %+v", s)
	}
	if rows[0].Waiter() != "3" || rows[3].Waiter() != "5" || rows[5].Waiter() != "6" {
		t.Errorf("waiters: %s %s %s, want the waiting helpers', else the thread's own", rows[0].Waiter(), rows[3].Waiter(), rows[5].Waiter())
	}
	if rows[0].State != agent.StateDone {
		t.Errorf("the thread's own row changed: %+v", rows[0])
	}
}

// Forgetting an agent removes its files, and with them the locks they were
// changed under: a lock file outlives its holder.
func TestForgetTakesTheLocks(t *testing.T) {
	dir := t.TempDir()
	b := dir + "/rex-w_3"
	if err := store.Write(b+".json", agent.Record{Pid: "42"}); err != nil {
		t.Fatal(err)
	}
	store.Lock(b + ".json")()
	store.Lock(b + ".thread")()
	(&Env{StateDir: dir}).Forget(b+".json", "42")
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Errorf("left %v", left)
	}
}

// A thread put on hold keeps its own directory (its item's context, the
// review comments it was given) as it closes: its held record names it,
// so its agent resumes with them. Once that record is gone too (resumed
// elsewhere, or forgotten), GC takes it.
func TestHoldKeepsTheThreadDir(t *testing.T) {
	dir := t.TempDir()
	e := &Env{StateDir: dir, LostDir: dir + "/lost"}
	b := dir + "/rex-w_3"
	th := store.Thread{Num: 1, Worktree: "/w/fix", Created: 1700000000}
	if err := store.Write(b+".json", agent.Record{Pid: "42", SessionID: "s1"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Write(b+".thread", th); err != nil {
		t.Fatal(err)
	}
	td := th.Dir(dir)
	if err := os.MkdirAll(td, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(td+"/review-comments", []byte("c1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// wvr hold: its held record, then the close (wvr close --hold).
	if !e.Hold(b+".json", "next: the docs") {
		t.Fatal("hold: no record written")
	}
	if err := e.CloseAgent(b+".json", func() error { return nil }, func() bool { return true }); err != nil {
		t.Fatal(err)
	}
	e.gcThreadDirs(0)
	if _, err := os.Stat(td + "/review-comments"); err != nil {
		t.Errorf("the held thread's directory went as it closed: %v", err)
	}
	if err := os.Remove(e.LostDir + "/rex-w_s1.json"); err != nil {
		t.Fatal(err)
	}
	e.gcThreadDirs(0)
	if _, err := os.Stat(td); !os.IsNotExist(err) {
		t.Errorf("forgotten, its directory stays: %v", err)
	}
}
