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
	"github.com/robbowland/weaver/internal/jsonx"
	"github.com/robbowland/weaver/internal/mux"
	"github.com/robbowland/weaver/internal/rex"
	"github.com/robbowland/weaver/internal/rex/rextest"
	"github.com/robbowland/weaver/internal/store"
)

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
