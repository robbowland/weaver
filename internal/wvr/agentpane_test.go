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

func TestResumeKeepsTheHandoffUntilStateIsSaved(t *testing.T) {
	rextest.Server(t, rex.Bin())
	e := &Env{&session.Env{StateDir: t.TempDir(), LostDir: t.TempDir(), SockDir: t.TempDir(), MyPane: "5", SKey: "rex-test"}}
	d := e.opening("9")
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	th := store.Thread{ID: store.NewThreadID(), Num: 1, Agent: agent.Claude, Cmd: e.StateDir + "/absent", SessionID: "conv"}
	if err := e.writeResume(d, th, agent.Record{SessionID: "conv"}, "conv"); err != nil {
		t.Fatal(err)
	}
	if err := store.Write(d+"/lost.json", store.Lost{SKey: e.SKey, Thread: th, Held: 1, Note: "next"}); err != nil {
		t.Fatal(err)
	}
	// A directory in the way prevents installing the state file.
	if err := os.Mkdir(e.StateFile(e.MyPane), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := e.AgentPane("9"); err == nil || !files.Exists(d+"/lost.json") {
		t.Errorf("failed state write consumed the hold: %v", err)
	}
	// Storage recovers after the session ends.
	if err := os.Remove(e.StateFile(e.MyPane)); err != nil {
		t.Fatal(err)
	}
	e.GC()
	if ls := lostRecords(t, e); len(ls) != 0 {
		t.Fatalf("GC recovered the failed resume a second time: %+v", ls)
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
