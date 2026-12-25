package wvr

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/robbowland/weaver/internal/adapter"
	"github.com/robbowland/weaver/internal/agent"
	"github.com/robbowland/weaver/internal/files"
	"github.com/robbowland/weaver/internal/items"
	"github.com/robbowland/weaver/internal/jsonx"
	"github.com/robbowland/weaver/internal/rex"
	"github.com/robbowland/weaver/internal/rex/rextest"
	"github.com/robbowland/weaver/internal/session"
	"github.com/robbowland/weaver/internal/store"
)

// What a new thread on an item with no task is told (its context in the
// meeting place) moves to the thread's own directory at its first start,
// and every later start finds it there: resumed in another pane, renamed.
func TestThreadContextFollowsTheThread(t *testing.T) {
	state, d := t.TempDir(), t.TempDir()
	about := items.Context(items.PullRequest{Repo: "o/r", Num: 45, Head: "h", Base: "main", Text: items.Text{Title: "T"}}, agent.ModeReview, "origin/main")
	if err := os.WriteFile(d+"/context", []byte(about), 0o644); err != nil {
		t.Fatal(err)
	}
	th := store.Thread{Item: &store.ThreadItem{Ref: "o/r#45"}, Name: "pr-45", Worktree: "/w/pr-45", Created: 1700000000, Mode: agent.ModeReview}
	if got, err := takeContext(d, state, th); err != nil || got != about {
		t.Fatalf("first start told %q", got)
	}
	later := th
	p := jsonx.Int(9)
	later.Pane, later.Title, later.Name = &p, "renamed", "other"
	if got := later.Context(state); got != about || !strings.Contains(got, "change no files and make no commits") {
		t.Errorf("a later start told %q", got)
	}
	if got := (store.Thread{Worktree: "/w/other", Created: 1700000000}).Context(state); got != "" {
		t.Errorf("another thread told %q", got)
	}
	if got, err := takeContext(t.TempDir(), state, th); err != nil || got != "" {
		t.Errorf("no context: %q (%v)", got, err)
	}
}

func TestStandaloneReviewOnStartAndResume(t *testing.T) {
	state := t.TempDir()
	th := store.Thread{ID: store.NewThreadID(), Mode: agent.ModeReview, Agent: agent.Claude, Cmd: "claude"}
	first, err := takeContext(t.TempDir(), state, th)
	if err != nil {
		t.Fatal(err)
	}
	for _, in := range []adapter.Launch{
		{Task: "inspect changes", Context: first},
		{Resume: "conversation", Context: th.Context(state)},
	} {
		start, err := agentLaunch(th, in)
		args := strings.Join(start.Args, " ")
		if err != nil || !strings.Contains(args, "change no files and make no commits") || strings.Contains(args, "posting") {
			t.Errorf("standalone review: %s (%v)", args, err)
		}
	}
}

// A thread's agent runs under the profile its record names, whatever its
// pane inherited. The default profile unsets the variable, since Claude Code
// reads other files when it is set at all.
func TestAgentRunsUnderItsThreadsProfile(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "/pane")
	for _, c := range []struct {
		name    string
		profile *string
		want    []string
	}{
		{"chosen", new("/chosen"), []string{"CLAUDE_CONFIG_DIR=/chosen"}},
		{"default", new(""), nil},
		{"older record", nil, []string{"CLAUDE_CONFIG_DIR=/pane"}},
	} {
		f := t.TempDir() + "/record"
		if err := store.Write(f, store.Thread{Cmd: "claude", Profile: c.profile}); err != nil {
			t.Fatal(err)
		}
		th, err := store.ReadThread(f)
		if err != nil {
			t.Fatal(err)
		}
		start, err := agentLaunch(th, adapter.Launch{Resume: "conv"})
		var got []string
		for _, kv := range start.Env {
			if strings.HasPrefix(kv, "CLAUDE_CONFIG_DIR=") {
				got = append(got, kv)
			}
		}
		if err != nil || !slices.Equal(got, c.want) || !slices.Contains(start.Env, "PATH="+os.Getenv("PATH")) {
			t.Errorf("%s: %q, want %q (%v)", c.name, got, c.want, err)
		}
	}
}

// heldResume is an Env with a held thread of conversation conv that the
// panes of openings toks are to resume, and the thread's record.
func heldResume(t *testing.T, toks ...string) (e *Env, lost string) {
	t.Helper()
	rextest.Server(t, rex.Bin())
	e = &Env{&session.Env{StateDir: t.TempDir(), LostDir: t.TempDir(), SockDir: t.TempDir(), MyPane: "5", SKey: "rex-test"}}
	th := store.Thread{ID: store.NewThreadID(), Num: 1, Agent: agent.Claude, Cmd: e.StateDir + "/absent", SessionID: "conv"}
	lost = e.LostDir + "/rex-before_thread-" + th.ID + ".json"
	if err := store.Write(lost, store.Lost{SKey: "rex-before", Thread: th, Held: 1, Note: "next"}); err != nil {
		t.Fatal(err)
	}
	for _, tok := range toks {
		d := e.opening(tok)
		if err := files.WriteAtomic(d+"/lost", []byte(lost+"\n")); err != nil {
			t.Fatal(err)
		}
		if err := e.writeResume(d, th, agent.Record{SessionID: "conv"}, "conv"); err != nil {
			t.Fatal(err)
		}
	}
	return e, lost
}

func TestResumeKeepsTheHandoffUntilStateIsSaved(t *testing.T) {
	e, lost := heldResume(t, "9")
	// A directory in the way prevents installing the state file.
	if err := os.Mkdir(e.StateFile(e.MyPane), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := e.AgentPane("9"); err == nil || !files.Exists(lost) {
		t.Errorf("failed state write consumed the hold: %v", err)
	}
	// Storage recovers after the session ends.
	if err := os.Remove(e.StateFile(e.MyPane)); err != nil {
		t.Fatal(err)
	}
	e.GC()
	if ls := lostRecords(t, e); len(ls) != 1 || ls[0].Note != "next" {
		t.Fatalf("GC recovered the failed resume a second time: %+v", ls)
	}
}

// Two resumes of one thread can both open a pane, when the first is slow to
// start. The first pane to save the thread has it. The other starts no agent.
func TestOnlyOnePaneResumesAThread(t *testing.T) {
	e, lost := heldResume(t, "8", "9")
	if err := e.AgentPane("8"); err == nil || !strings.Contains(err.Error(), "/absent") {
		t.Fatalf("the first pane did not reach its agent: %v", err)
	}
	if files.Exists(lost) || !files.Exists(e.ThreadFile("5")) || !files.Exists(e.StateFile("5")) {
		t.Error("the first pane did not take the thread")
	}
	e.MyPane = "6"
	if err := e.AgentPane("9"); err == nil || !strings.Contains(err.Error(), "already resumed") {
		t.Errorf("the second pane: %v", err)
	}
	if files.Exists(e.ThreadFile("6")) || files.Exists(e.StateFile("6")) || files.Exists(e.opening("9")) {
		t.Error("the second pane is a thread too")
	}
}

// Enter in the pane of an agent that has gone starts it again on its
// conversation. Its state is the new one's from before that starts: naming
// the old one it would read as killed, and as mid-turn.
func TestEnterResumesTheExitedAgent(t *testing.T) {
	e := &Env{&session.Env{StateDir: t.TempDir(), MyPane: "5", SKey: "rex-test"}}
	if err := store.Write(e.ThreadFile("5"), store.Thread{Num: 1, Cmd: e.StateDir + "/absent"}); err != nil {
		t.Fatal(err)
	}
	killed := agent.Record{Pane: 5, Agent: agent.Claude, State: agent.StateWorking, SessionID: "conv", Turn: 3, Pid: "4242", ProcStart: "then",
		Forks: []agent.Record{{SessionID: "background", State: agent.StateNeedsYou}}}
	if err := store.Write(e.StateFile("5"), killed); err != nil {
		t.Fatal(err)
	}
	if err := e.AgentPane(""); err == nil || !strings.Contains(err.Error(), "/absent") {
		t.Fatalf("did not reach its agent: %v", err)
	}
	st, err := store.ReadState(e.StateFile("5"))
	if err != nil || st.Pid != "" || st.State != agent.StateInterrupted || st.SessionID != "conv" || st.Turn != 3 || st.Pane != 5 || len(st.Forks) != 1 {
		t.Errorf("its state as it starts: %+v %v; want no pid, its turn interrupted, its conversation's and the one it has in the background, in pane 5", st, err)
	}
}

// Claude Code saves a conversation at its first prompt. An agent that goes
// before it starts again as it first did, never with --resume, which would
// fail; from then on, it is resumed and never sent its first prompt again.
func TestAgentWithNoTurnStartsAsItFirstDid(t *testing.T) {
	profile := t.TempDir()
	e := &Env{&session.Env{StateDir: t.TempDir(), MyPane: "5", SKey: "rex-test"}}
	th := store.Thread{ID: store.NewThreadID(), Num: 1, Agent: agent.Claude, Cmd: e.StateDir + "/absent", Profile: &profile, Name: "12-fix-it"}
	d := e.opening("new")
	for f, s := range map[string]string{"/task": "Fix it", "/context": "o/r#12"} {
		if err := files.WriteAtomic(d+f, []byte(s)); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Write(d+"/thread.json", th); err != nil {
		t.Fatal(err)
	}
	if err := e.AgentPane("new"); err == nil || !strings.Contains(err.Error(), "/absent") {
		t.Fatalf("did not reach its agent: %v", err)
	}
	th, err := store.ReadThread(e.ThreadFile("5"))
	if err != nil || th.SessionID == "" {
		t.Fatalf("its record: %+v (%v)", th, err)
	}
	st := agent.Record{Agent: agent.Claude, SessionID: th.SessionID}
	again := adapter.Launch{SessionID: th.SessionID, Name: "12-fix-it", Task: "Fix it", Context: "o/r#12"}
	resumed := adapter.Launch{Resume: th.SessionID, Context: "o/r#12"}
	if got := e.launchAgain(th, st, th.SessionID); got != again {
		t.Errorf("before its first turn: %+v, want %+v", got, again)
	}
	if err := files.WriteAtomic(profile+"/projects/-demo/another.jsonl", nil); err != nil {
		t.Fatal(err)
	}
	other := adapter.Launch{Resume: "another", Context: "o/r#12"}
	if got := e.launchAgain(th, st, "another"); got != other {
		t.Errorf("moved by /clear or /resume to another: %+v, want %+v", got, other)
	}
	had := st
	had.Turn = 1
	if got := e.launchAgain(th, had, th.SessionID); got != resumed {
		t.Errorf("after a turn: %+v, want %+v", got, resumed)
	}
	if err := files.WriteAtomic(profile+"/projects/-demo/"+th.SessionID+".jsonl", nil); err != nil {
		t.Fatal(err)
	}
	if got := e.launchAgain(th, st, th.SessionID); got != resumed {
		t.Errorf("saved by Claude Code: %+v, want %+v", got, resumed)
	}
}

// An unreadable handoff proves neither the agent nor its review mode.
// Never consume it or substitute another CLI.
func TestAgentPaneKeepsUnreadableHandoff(t *testing.T) {
	e := &Env{&session.Env{StateDir: t.TempDir(), MyPane: "5", SKey: "rex-test"}}
	t.Setenv("WEAVER_CLAUDE", e.StateDir+"/absent")
	for _, op := range []string{"task", "resume"} {
		f := e.opening(op) + "/" + op
		if err := files.WriteAtomic(f, []byte("private")); err != nil {
			t.Fatal(err)
		}
		if err := e.AgentPane(op); err == nil || !files.Exists(f) {
			t.Errorf("missing thread record consumed %s: %v", op, err)
		}
	}
}

// A lost thread goes back to the pane it was in, but not over an agent
// started there since: by hand, in the shell Rex left as it restarted.
func TestPaneBefore(t *testing.T) {
	e := &Env{&session.Env{StateDir: t.TempDir(), SKey: "rex-test"}}
	five := jsonx.Int(5)
	if p := e.paneBefore(store.Thread{}); p != "" {
		t.Errorf("a thread that was in no pane: %q", p)
	}
	if p := e.paneBefore(store.Thread{Pane: &five}); p != "5" {
		t.Errorf("a thread that was in pane 5: %q", p)
	}
	if err := store.Write(e.StateFile("5"), agent.Record{Pid: "1"}); err != nil {
		t.Fatal(err)
	}
	if p := e.paneBefore(store.Thread{Pane: &five}); p != "" {
		t.Errorf("another agent in it since: %q", p)
	}
}
