package wvr

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/robbowland/weaver/internal/adapter"
	"github.com/robbowland/weaver/internal/agent"
	"github.com/robbowland/weaver/internal/files"
	"github.com/robbowland/weaver/internal/items"
	"github.com/robbowland/weaver/internal/jsonx"
	"github.com/robbowland/weaver/internal/session"
	"github.com/robbowland/weaver/internal/store"
)

// What a thread on an item is told stays the thread's own at every start: resumed
// in another pane, renamed.
func TestThreadContextFollowsTheThread(t *testing.T) {
	state := t.TempDir()
	about := items.Context(items.PullRequest{Repo: "o/r", Num: 45, Head: "h", Base: "main", Text: items.Text{Title: "T"}}, agent.ModeReview, "origin/main")
	th := store.Thread{Item: &store.ThreadItem{Ref: "o/r#45"}, Name: "pr-45", Worktree: "/w/pr-45", Created: 1700000000, Mode: agent.ModeReview}
	if err := files.WriteAtomic(th.ContextFile(state), []byte(about)); err != nil {
		t.Fatal(err)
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
}

func TestStandaloneReviewOnStartAndResume(t *testing.T) {
	e := &Env{&session.Env{StateDir: t.TempDir()}}
	profile := t.TempDir()
	th := store.Thread{ID: store.NewThreadID(), Mode: agent.ModeReview, Agent: agent.Claude, Cmd: "claude", Profile: &profile}
	if err := files.WriteAtomic(th.PromptFile(e.StateDir), []byte("inspect changes")); err != nil {
		t.Fatal(err)
	}
	resumed := th
	resumed.Pane = new(jsonx.Int(5))
	for _, c := range []struct {
		th   store.Thread
		st   agent.Record
		want string
	}{
		{th, agent.Record{}, " inspect changes"},
		{resumed, agent.Record{SessionID: "conversation", Turn: 1}, "--resume conversation"},
	} {
		in, err := e.launch(c.th, c.st)
		if err != nil {
			t.Fatal(err)
		}
		start, err := agentLaunch(c.th, in)
		args := strings.Join(start.Args, " ")
		if err != nil || !strings.Contains(args, c.want) || !strings.Contains(args, "change no files and make no commits") || strings.Contains(args, "posting") {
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
	if err := e.AgentPane(); err == nil || !strings.Contains(err.Error(), "/absent") {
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
	for f, s := range map[string]string{th.PromptFile(e.StateDir): "Fix it", th.ContextFile(e.StateDir): "o/r#12"} {
		if err := files.WriteAtomic(f, []byte(s)); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Write(e.ThreadFile("5"), th); err != nil {
		t.Fatal(err)
	}
	launch := func(th store.Thread, st agent.Record) adapter.Launch {
		t.Helper()
		in, err := e.launch(th, st)
		if err != nil {
			t.Fatal(err)
		}
		return in
	}
	if got, want := launch(th, agent.Record{}), (adapter.Launch{Name: "12-fix-it", Task: "Fix it", Context: "o/r#12"}); got != want {
		t.Errorf("as it first starts: %+v, want %+v", got, want)
	}
	if err := e.AgentPane(); err == nil || !strings.Contains(err.Error(), "/absent") {
		t.Fatalf("did not reach its agent: %v", err)
	}
	th, err := store.ReadThread(e.ThreadFile("5"))
	if err != nil || th.SessionID == "" {
		t.Fatalf("its record: %+v (%v)", th, err)
	}
	st := agent.Record{Agent: agent.Claude, SessionID: th.SessionID}
	again := adapter.Launch{SessionID: th.SessionID, Name: "12-fix-it", Task: "Fix it", Context: "o/r#12"}
	resumed := adapter.Launch{Resume: th.SessionID, Context: "o/r#12"}
	if got := launch(th, st); got != again {
		t.Errorf("before its first turn: %+v, want %+v", got, again)
	}
	if err := files.WriteAtomic(profile+"/projects/-demo/another.jsonl", nil); err != nil {
		t.Fatal(err)
	}
	other := adapter.Launch{Resume: "another", Context: "o/r#12"}
	if got := launch(th, agent.Record{Agent: agent.Claude, SessionID: "another"}); got != other {
		t.Errorf("moved by /clear or /resume to another: %+v, want %+v", got, other)
	}
	had := st
	had.Turn = 1
	if got := launch(th, had); got != resumed {
		t.Errorf("after a turn: %+v, want %+v", got, resumed)
	}
	if err := files.WriteAtomic(profile+"/projects/-demo/"+th.SessionID+".jsonl", nil); err != nil {
		t.Fatal(err)
	}
	if got := launch(th, st); got != resumed {
		t.Errorf("saved by Claude Code: %+v, want %+v", got, resumed)
	}
}

// Codex does not say it has a conversation until its first hook. Once it has
// started, its prompt may have gone, and is not sent again.
func TestCodexGetsItsPromptOnce(t *testing.T) {
	e := &Env{&session.Env{StateDir: t.TempDir(), MyPane: "5", SKey: "rex-test"}}
	th := store.Thread{ID: store.NewThreadID(), Num: 1, Agent: agent.Codex, Cmd: e.StateDir + "/absent"}
	if err := errors.Join(files.WriteAtomic(th.PromptFile(e.StateDir), []byte("Fix it")), store.Write(e.ThreadFile("5"), th)); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Fix it", ""} {
		th, err := store.ReadThread(e.ThreadFile("5"))
		if err != nil {
			t.Fatal(err)
		}
		if in, err := e.launch(th, agent.Record{}); err != nil || in.Task != want {
			t.Errorf("starts on %q (%v), want %q", in.Task, err, want)
		}
		if err := e.AgentPane(); err == nil || !strings.Contains(err.Error(), "/absent") {
			t.Fatalf("did not reach its agent: %v", err)
		}
	}
}

// A record that cannot be read proves neither the agent nor its review mode: no
// CLI starts in its stead.
func TestAgentPaneNeedsItsThread(t *testing.T) {
	e := &Env{&session.Env{StateDir: t.TempDir(), MyPane: "5", SKey: "rex-test"}}
	t.Setenv("WEAVER_CLAUDE", e.StateDir+"/absent")
	if err := e.AgentPane(); err == nil || !strings.Contains(err.Error(), "no thread to start in pane 5") {
		t.Errorf("no record: %v", err)
	}
	if err := files.WriteAtomic(e.ThreadFile("5"), []byte("{")); err != nil {
		t.Fatal(err)
	}
	if err := e.AgentPane(); err == nil || !strings.Contains(err.Error(), "no thread to start in pane 5") {
		t.Errorf("an unreadable record: %v", err)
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
