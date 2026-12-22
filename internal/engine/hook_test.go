package engine

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/robbowland/weaver/internal/adapter"
	"github.com/robbowland/weaver/internal/agent"
	"github.com/robbowland/weaver/internal/files"
	"github.com/robbowland/weaver/internal/hooks"
	"github.com/robbowland/weaver/internal/mux"
	"github.com/robbowland/weaver/internal/process"
	"github.com/robbowland/weaver/internal/rex/rextest"
	"github.com/robbowland/weaver/internal/session"
	"github.com/robbowland/weaver/internal/store"
)

// An agent's pid of 1 or less (launchd, the parent of an orphaned hook; 0,
// no process) is no agent: never recorded, where it would read as dead and
// have the board retire a running agent. A real one is.
func TestHookRecordsNoUnknownPid(t *testing.T) {
	rextest.NoRex(t)
	me := strconv.Itoa(os.Getpid())
	for _, c := range []struct{ pid, want string }{{"1", ""}, {"0", ""}, {me, me}} {
		dir := t.TempDir()
		e := &session.Env{StateDir: dir + "/state", ClaudeDir: dir + "/claude", SockDir: dir + "/sock",
			Session: "s", SKey: "rex-s", Self: "/usr/bin/true"}
		hook(e, agent.Claude, adapter.Hook{PID: c.pid, Input: hooks.Input{Event: "SessionStart", SessionID: "conv", Cwd: dir, Source: "startup"}}, "sync", "5")
		st, err := store.ReadState(e.StateFile("5"))
		if err != nil {
			t.Fatalf("pid %s: no state: %v", c.pid, err)
		}
		if string(st.Pid) != c.want {
			t.Errorf("pid %s: recorded %q, want %q", c.pid, st.Pid, c.want)
		}
	}
}

// What a sync hook hands its background run reaches it: every exported
// field, the stored state's lists left behind. What stays unexported is
// the foreground's alone: one more is a choice to make here.
func TestBackgroundRunGetsWhatItNeeds(t *testing.T) {
	h := &hk{Pane: "5", Session: "s", Mode: "sync"}
	h.Old.Files = []string{"/w/old.go"}
	if !h.parse(hooks.Input{Event: "PostToolUse", SessionID: "conv", Cwd: "/w", ToolName: "Edit", ToolInput: []byte(`{"file_path":"/w/a.go"}`)}, agent.Record{}) {
		t.Fatal("not parsed")
	}
	b, err := bgRun(h)
	if err != nil {
		t.Fatal(err)
	}
	got := &hk{}
	if err := json.Unmarshal(b, got); err != nil {
		t.Fatal(err)
	}
	if got.Old.Files != nil {
		t.Errorf("the stored state's lists went too: %q", got.Old.Files)
	}
	want := map[string]bool{"sf": true, "rc": true}
	rt := reflect.TypeFor[hk]()
	gv, hv := reflect.ValueOf(got).Elem(), reflect.ValueOf(h).Elem()
	for i := range rt.NumField() {
		f := rt.Field(i)
		switch {
		case !f.IsExported():
			if !want[f.Name] {
				t.Errorf("%s is unexported, so the background run never has it", f.Name)
			}
		case f.Tag.Get("json") == "-", f.Name == "Old":
		case !reflect.DeepEqual(gv.Field(i).Interface(), hv.Field(i).Interface()):
			t.Errorf("%s: %v reached the background run as %v", f.Name, hv.Field(i).Interface(), gv.Field(i).Interface())
		}
	}
}

// Events as Claude Code sends them, through the hook: what the state then
// says. me is the agent's pid (CLAUDE_PID).
func hookEnv(t *testing.T) *session.Env {
	t.Helper()
	rextest.NoRex(t)
	dir := t.TempDir()
	t.Setenv("HOME", dir+"/home") // not yours: tuicr's reviews are in it
	return &session.Env{StateDir: dir + "/state", ClaudeDir: dir + "/claude", SockDir: dir + "/sock",
		Session: "s", SKey: "rex-s", Self: "/usr/bin/true"}
}

var claudeCLI, _ = adapter.Lookup(agent.Claude)

func Hook(e *session.Env, in []byte, mode string, pane mux.PaneID, me string) (int, Notes) {
	ev, ok := claudeCLI.Decode(in)
	if !ok {
		return 0, Notes{}
	}
	ev.PID = me
	return hook(e, claudeCLI.Kind, ev, mode, pane)
}

func hookJSON(t *testing.T, e *session.Env, mode, js string) {
	t.Helper()
	Hook(e, []byte(js), mode, "5", strconv.Itoa(os.Getpid()))
}

func TestCodexThreadFollowsItsOwnConversation(t *testing.T) {
	e := hookEnv(t)
	e.MyPane = "5"
	wt := t.TempDir()
	th := store.Thread{Agent: agent.Codex, ID: "thread", Worktree: wt}
	if err := os.MkdirAll(th.Dir(e.StateDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(th.ContextFile(e.StateDir), []byte("Review PR 42"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	send := func(event string) agent.Record {
		t.Helper()
		out.Reset()
		raw := []byte(`{"cwd":"` + wt + `","session_id":"c1","hook_event_name":` + event + `}`)
		dispatch(e, agent.Codex, "sync", raw, &out)
		st, _ := store.ReadState(e.StateFile("5"))
		return st
	}
	if st := send(`"SessionStart","source":"startup"`); st.SessionID != "" || out.Len() != 0 {
		t.Fatal("unmanaged Codex claimed the thread")
	}
	if err := store.Write(e.ThreadFile("5"), th); err != nil {
		t.Fatal(err)
	}
	dispatch(e, agent.Claude, "sync", []byte(`{"session_id":"nested","hook_event_name":"SessionStart"}`), &out)
	if _, err := store.ReadState(e.StateFile("5")); err == nil {
		t.Fatal("nested CLI claimed a Codex pane before its first prompt")
	}
	st := send(`"SessionStart","source":"startup"`)
	saved, _ := store.ReadThread(e.ThreadFile("5"))
	if saved.SessionID != "c1" || st.Agent != agent.Codex || st.State != agent.StateIdle || !strings.Contains(out.String(), "Review PR 42") {
		t.Fatalf("start: %+v, saved %q, output %q", st, saved.SessionID, out.String())
	}
	tuicrComment(t, wt, "r1", "abc.go", "12", "Explain the change")
	st = send(`"UserPromptSubmit","turn_id":"turn1","prompt":"<channel> What does this XML mean?"`)
	if st.PromptID != "turn1" || st.Turn != 1 || !strings.Contains(out.String(), "Explain the change") {
		t.Fatalf("prompt: %+v, output %q", st, out.String())
	}
	const bash = `,"tool_name":"Bash","tool_use_id":"t","tool_input":{"command":"git status"}`
	if st = send(`"PreToolUse"` + bash); st.State != agent.StateWorking || st.Doing != "git status" {
		t.Fatalf("command: %+v", st)
	}
	// Codex 0.179.0 says why it asks beside the command, and gives no tool_use_id.
	const asks = `,"tool_name":"Bash","tool_input":{"command":"git status","description":"Needs the network","sandbox_permissions":"require_escalated"}`
	if st = send(`"PermissionRequest"` + asks); st.State != agent.StateNeedsYou || out.Len() != 0 {
		t.Fatalf("permission: %+v, output %q", st, out.String())
	}
	if st = send(`"PostToolUse","tool_name":"Bash","tool_use_id":"u","tool_input":{"command":"ls"}`); st.State != agent.StateNeedsYou {
		t.Fatalf("another command answered it: %+v", st)
	}
	if st = send(`"PostToolUse"` + bash); st.State != agent.StateWorking || st.Doing != "" {
		t.Fatalf("answer: %+v", st)
	}
	st = send(`"PostToolUse","tool_name":"apply_patch","tool_input":{"command":"*** Begin Patch\n*** Update File: abc.go\n*** End Patch"}`)
	if st.File != wt+"/abc.go" {
		t.Errorf("file: %q", st.File)
	}
	if st = send(`"Interrupt","turn_id":"turn1"`); st.State != agent.StateInterrupted {
		t.Fatalf("interrupt: %+v", st)
	}
	send(`"UserPromptSubmit","turn_id":"turn2","prompt":"finish"`)
	if out.Len() != 0 {
		t.Errorf("review repeated: %q", out.String())
	}
	dispatch(e, agent.Codex, "sync", []byte(`{"session_id":"old","hook_event_name":"SessionEnd"}`), &out)
	if st = send(`"Stop","turn_id":"turn2","last_assistant_message":"done"`); st.State != agent.StateDone || st.Turn != 2 || st.LastMessage != "done" || out.Len() != 0 {
		t.Fatalf("stop: %+v, output %q", st, out.String())
	}
}

// A batch that resolved without the call a dialog waits on (a batch
// before it, landing late) leaves the dialog waiting; its own answers it.
func TestHookBatchAnswersItsDialog(t *testing.T) {
	e := hookEnv(t)
	hookJSON(t, e, "sync", `{"hook_event_name":"SessionStart","session_id":"c","cwd":"/","source":"startup"}`)
	hookJSON(t, e, "sync", `{"hook_event_name":"UserPromptSubmit","session_id":"c","cwd":"/","prompt":"go"}`)
	hookJSON(t, e, "sync", `{"hook_event_name":"PermissionRequest","session_id":"c","cwd":"/","tool_name":"Bash","tool_input":{"command":"rm -rf build"}}`)
	hookJSON(t, e, "async", `{"hook_event_name":"PostToolBatch","session_id":"c","cwd":"/","tool_calls":[{"tool_name":"Read","tool_input":{"file_path":"/a"},"tool_use_id":"t1","tool_response":"x"}]}`)
	if st, _ := store.ReadState(e.StateFile("5")); st.State != "needs-you" {
		t.Errorf("after another batch: %s, want needs-you", st.State)
	}
	hookJSON(t, e, "async", `{"hook_event_name":"PostToolBatch","session_id":"c","cwd":"/","tool_calls":[{"tool_name":"Bash","tool_input":{"command": "rm -rf build"},"tool_use_id":"t2","tool_response":"ok"}]}`)
	if st, _ := store.ReadState(e.StateFile("5")); st.State != "working" {
		t.Errorf("after its own batch: %s, want working", st.State)
	}
}

// After /clear, a late async event of the conversation before (a
// background subagent of it) changes nothing of the new one's state.
func TestHookLateEventOfTheConversationBefore(t *testing.T) {
	e := hookEnv(t)
	hookJSON(t, e, "sync", `{"hook_event_name":"SessionStart","session_id":"old","cwd":"/","source":"startup"}`)
	hookJSON(t, e, "sync", `{"hook_event_name":"UserPromptSubmit","session_id":"old","cwd":"/","prompt":"go"}`)
	hookJSON(t, e, "sync", `{"hook_event_name":"SessionEnd","session_id":"old","cwd":"/","reason":"clear"}`)
	hookJSON(t, e, "sync", `{"hook_event_name":"SessionStart","session_id":"new","cwd":"/","source":"clear"}`)
	hookJSON(t, e, "async", `{"hook_event_name":"PostToolUse","session_id":"old","cwd":"/","tool_name":"Bash","tool_input":{"command":"ls"},"tool_use_id":"t1"}`)
	st, _ := store.ReadState(e.StateFile("5"))
	if st.SessionID != "new" || st.State != "idle" {
		t.Errorf("after a late event of the old conversation: %s on %q, want idle on new", st.State, st.SessionID)
	}
	// The new conversation's own events go on as ever.
	hookJSON(t, e, "sync", `{"hook_event_name":"UserPromptSubmit","session_id":"new","cwd":"/","prompt":"again"}`)
	if st, _ := store.ReadState(e.StateFile("5")); st.State != "working" || st.Turn != 1 {
		t.Errorf("its own prompt: %s turn %d, want working turn 1", st.State, st.Turn)
	}
}

// A hook of an agent whose pane has since started another (wvr restart:
// a block in its place, weaver's number moved to it) writes nothing over
// the new agent's state.
func TestHookOfAReplacedBlock(t *testing.T) {
	e := hookEnv(t)
	rd := e.RexDir()
	for _, d := range []string{rd + "/n", rd + "/u"} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Pane 5 names the new block.
	if err := os.WriteFile(rd+"/n/5", []byte("block:new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REX_BLOCK", "block:new")
	hookJSON(t, e, "sync", `{"hook_event_name":"SessionStart","session_id":"c","cwd":"/","source":"resume"}`)
	before, _ := os.ReadFile(e.StateFile("5"))
	// The old agent's late hook, from its old block.
	t.Setenv("REX_BLOCK", "block:old")
	hookJSON(t, e, "sync", `{"hook_event_name":"UserPromptSubmit","session_id":"old","cwd":"/","prompt":"late"}`)
	if after, _ := os.ReadFile(e.StateFile("5")); string(after) != string(before) {
		t.Errorf("a replaced block's hook wrote over the state:\n%s\nwas\n%s", after, before)
	}
}

// movedTranscript is a transcript of conversation sid, which Claude Code
// moved to the background to continue in session bg.
func movedTranscript(t *testing.T, sid, bg string) string {
	t.Helper()
	f := t.TempDir() + "/" + sid + ".jsonl"
	rec := fmt.Sprintf(`{"type":"continued-in","timestamp":"2026-12-04T23:10:44.749Z","sessionId":%q,"continuedInSessionId":%q}`, sid, bg)
	if err := os.WriteFile(f, []byte(`{"type":"user","sessionId":"`+sid+`"}`+"\n"+rec+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return f
}

// A conversation its agent moved to the background goes on in a session
// of its own, in another process whose hooks come from the agent's pane
// (SessionStart's source "fork"), which the agent's transcript names
// (continued-in): its thread's work. Its edits move the root, its
// subagents and tasks are its own (its Stop ends only its own), with the
// subagents that moved with its turn, and the pane's agent stays the
// pane's, its conversation, pid and turns its own, even once it has gone. A session the transcript does not
// name (a copy of the conversation; another pane's background session,
// which has this pane's environment when this pane started Claude Code's
// daemon) is not the thread's.
func TestHookConversationContinuedInTheBackground(t *testing.T) {
	e := hookEnv(t)
	wt, _ := filepath.EvalSymlinks(t.TempDir())
	if err := os.Mkdir(wt+"/.git", 0o755); err != nil {
		t.Fatal(err)
	}
	ag := exec.Command("sleep", "60")
	if err := ag.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ag.Process.Kill(); _ = ag.Wait() })
	agentPid, bgPid := strconv.Itoa(ag.Process.Pid), strconv.Itoa(os.Getpid())
	send := func(pid, mode, js string) { Hook(e, []byte(js), mode, "5", pid) }
	edit := func(f string) string {
		return fmt.Sprintf(`{"hook_event_name":"PostToolUse","session_id":"bg","cwd":"/","tool_name":"Edit","tool_input":{"file_path":%q},"tool_response":{}}`, f)
	}
	read := func() agent.Record {
		st, err := store.ReadState(e.StateFile("5"))
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	ids := func(st agent.Record) (agentsOwn, bgOwn string) {
		var a, b []string
		for _, s := range st.Subagents {
			a = append(a, s.ID)
		}
		for _, f := range st.Forks {
			for _, s := range f.Subagents {
				b = append(b, s.ID)
			}
		}
		return strings.Join(a, " "), strings.Join(b, " ")
	}

	send(agentPid, "sync", `{"hook_event_name":"SessionStart","session_id":"c","cwd":"/","source":"startup","transcript_path":"`+movedTranscript(t, "c", "bg")+`"}`)
	send(agentPid, "sync", `{"hook_event_name":"UserPromptSubmit","session_id":"c","cwd":"/","prompt":"go"}`)
	send(agentPid, "async", `{"hook_event_name":"SubagentStart","session_id":"c","cwd":"/","agent_id":"a1","agent_type":"Explore"}`)
	send(bgPid, "sync", `{"hook_event_name":"SessionStart","session_id":"copy","cwd":"/","source":"fork"}`)
	send(bgPid, "sync", `{"hook_event_name":"SessionStart","session_id":"bg","cwd":"/","source":"fork"}`)
	send(agentPid, "sync", `{"hook_event_name":"UserPromptSubmit","session_id":"c","cwd":"/","prompt":"and this"}`)
	send(agentPid, "async", `{"hook_event_name":"SubagentStart","session_id":"c","cwd":"/","agent_id":"a2","agent_type":"Explore"}`)
	send(bgPid, "async", `{"hook_event_name":"SubagentStart","session_id":"bg","cwd":"/","agent_id":"b1","agent_type":"Plan"}`)
	send(bgPid, "async", `{"hook_event_name":"TaskCreated","session_id":"bg","cwd":"/","task_id":"1","task_subject":"ship it"}`)
	send(bgPid, "async", edit(wt+"/a.go"))
	st := read()
	if st.SessionID != "c" || string(st.Pid) != agentPid || st.State != agent.StateWorking || st.Turn != 2 {
		t.Errorf("the agent's: %s turn %d on %q, pid %s; want working turn 2 on c, pid %s", st.State, st.Turn, st.SessionID, st.Pid, agentPid)
	}
	if len(st.Forks) != 1 || st.Forks[0].SessionID != "bg" || len(st.Forks[0].Tasks) != 1 {
		t.Fatalf("its forks: %+v, want bg alone, with its task", st.Forks)
	}
	if a, b := ids(st); st.Root != wt || !reflect.DeepEqual(st.Files, []string{wt + "/a.go"}) || a != "a2" || b != "a1 b1" {
		t.Errorf("root %q, files %q, subagents %q and %q; want %q, its edit, a2 and a1 b1", st.Root, st.Files, a, b, wt)
	}

	send(bgPid, "sync", `{"hook_event_name":"Stop","session_id":"bg","cwd":"/","last_assistant_message":"done"}`)
	if a, b := ids(read()); a != "a2" || b != "" {
		t.Errorf("after its Stop, subagents %q and %q; want a2 and none", a, b)
	}

	// The pane's agent gone: the background session's events still never
	// take its pane.
	_ = ag.Process.Kill()
	_ = ag.Wait()
	send(bgPid, "async", edit(wt+"/b.go"))
	send(bgPid, "sync", `{"hook_event_name":"SessionEnd","session_id":"bg","cwd":"/","reason":"other"}`)
	if st := read(); st.SessionID != "c" || string(st.Pid) != agentPid || st.State != agent.StateWorking || len(st.Forks) != 0 ||
		!reflect.DeepEqual(st.Files, []string{wt + "/a.go", wt + "/b.go"}) {
		t.Errorf("after the agent went and the session ended: %s on %q, pid %s, forks %+v, files %q", st.State, st.SessionID, st.Pid, st.Forks, st.Files)
	}
}

// A conversation moved to the background takes the turn it was on with it,
// as Claude Code goes on with it there, and the agent is idle: the fork's
// state is its own from then, through the same events as an agent's, its
// bell its own, whatever the agent does meanwhile. Its SessionEnd removes
// it.
func TestHookStateInTheBackground(t *testing.T) {
	e := hookEnv(t)
	ag, bg := strconv.Itoa(os.Getpid()), strconv.Itoa(os.Getppid())
	// send is one event of process pid's session, then the bell it rang,
	// the agent's record and its fork's.
	send := func(pid, mode, sid, ev string) (int, agent.Record, agent.Record) {
		t.Helper()
		rc, _ := Hook(e, []byte(`{"session_id":"`+sid+`","cwd":"/",`+ev+`}`), mode, "5", pid)
		st, err := store.ReadState(e.StateFile("5"))
		if err != nil {
			t.Fatal(err)
		}
		if len(st.Forks) == 0 {
			return rc, st, agent.Record{}
		}
		return rc, st, st.Forks[0]
	}
	send(ag, "sync", "c", `"hook_event_name":"SessionStart","source":"startup","transcript_path":"`+movedTranscript(t, "c", "bg")+`"`)
	send(ag, "sync", "c", `"hook_event_name":"UserPromptSubmit","prompt":"greet","prompt_id":"p1"`)
	store.UpdateState(e.StateFile("5"), func(st *agent.Record) { st.Since = "1700000000" })
	_, a, f := send(bg, "sync", "bg", `"hook_event_name":"SessionStart","source":"fork"`)
	if f.State != agent.StateWorking || f.Since != "1700000000" || f.Prompt != "greet" || string(f.Pid) != bg {
		t.Errorf("moved mid-turn: the fork %s since %s on %q, pid %s; want the agent's turn, pid %s", f.State, f.Since, f.Prompt, f.Pid, bg)
	}
	if a.State != agent.StateIdle || a.Turn != 1 || string(a.Pid) != ag {
		t.Errorf("moved mid-turn: the agent %s turn %d, pid %s; want idle turn 1, pid %s", a.State, a.Turn, a.Pid, ag)
	}
	for _, c := range []struct {
		pid, mode, sid, ev string
		bell               int
		agent, fork        agent.State
		waiting, said      string
	}{
		{bg, "sync", "bg", `"hook_event_name":"PermissionRequest","tool_name":"Bash","tool_input":{"command":"rm -rf build"}`,
			10, "idle", "needs-you", "Bash: rm -rf build", ""},
		{bg, "async", "bg", `"hook_event_name":"PostToolBatch","tool_calls":[{"tool_name":"Bash","tool_input":{"command":"rm -rf build"},"tool_use_id":"t1","tool_response":"ok"}]`,
			0, "idle", "working", "", ""},
		{bg, "sync", "bg", `"hook_event_name":"Stop","last_assistant_message":"greeted"`, 11, "idle", "done", "", "greeted"},
		{ag, "sync", "c", `"hook_event_name":"UserPromptSubmit","prompt":"and wave"`, 0, "working", "done", "", "greeted"},
		{bg, "sync", "bg", `"hook_event_name":"UserPromptSubmit","prompt":"bow"`, 0, "working", "working", "", "greeted"},
		{ag, "sync", "c", `"hook_event_name":"Stop","last_assistant_message":"waved"`, 11, "done", "working", "", "greeted"},
		{bg, "sync", "bg", `"hook_event_name":"SessionEnd","reason":"other"`, 0, "done", "", "", ""},
	} {
		bell, a, f := send(c.pid, c.mode, c.sid, c.ev)
		if bell != c.bell || a.State != c.agent || f.State != c.fork || f.Waiting != c.waiting || f.LastMessage != c.said {
			t.Errorf("after %s's %s:\nbell %d, agent %s, fork %s, waiting on %q, said %q\nwant %d, %s, %s, %q, %q",
				c.sid, c.ev, bell, a.State, f.State, f.Waiting, f.LastMessage, c.bell, c.agent, c.fork, c.waiting, c.said)
		}
	}
}

// moved is a thread's state as its conversation c, in the agent of process
// ag, has gone on in session bg, of process bg. send sends it one event.
func moved(t *testing.T) (e *session.Env, ag, bg string, send func(pid, sid, ev string)) {
	t.Helper()
	e = hookEnv(t)
	ag, bg = strconv.Itoa(os.Getpid()), strconv.Itoa(os.Getppid())
	send = func(pid, sid, ev string) {
		Hook(e, []byte(`{"session_id":"`+sid+`","cwd":"/",`+ev+`}`), "sync", "5", pid)
	}
	send(ag, "c", `"hook_event_name":"SessionStart","source":"startup","transcript_path":"`+movedTranscript(t, "c", "bg")+`"`)
	send(bg, "bg", `"hook_event_name":"SessionStart","source":"fork"`)
	return e, ag, bg, send
}

// Claude Code stops a background session left alone, and resumes it when
// you go back to it: its thread's again, the agent's own turn still the
// agent's. A session resumed by hand in a
// process of its own (no CLAUDE_JOB_DIR, which Claude Code sets in the ones
// it runs in the background) is not.
func TestHookBackgroundSessionResumed(t *testing.T) {
	for jobDir, want := range map[string]int{"/jobs/1": 1, "": 0} {
		e, ag, bg, send := moved(t)
		send(bg, "bg", `"hook_event_name":"SessionEnd","reason":"other"`)
		send(ag, "c", `"hook_event_name":"UserPromptSubmit","prompt":"greet"`)
		t.Setenv("CLAUDE_JOB_DIR", jobDir)
		send(bg, "bg", `"hook_event_name":"SessionStart","source":"resume"`)
		send(bg, "bg", `"hook_event_name":"UserPromptSubmit","prompt":"wave"`)
		st, _ := store.ReadState(e.StateFile("5"))
		if len(st.Forks) != want || want == 1 && st.Lead().Prompt != "wave" || st.State != agent.StateWorking {
			t.Errorf("resumed with CLAUDE_JOB_DIR %q: the agent %s, forks %+v; want it working, %d", jobDir, st.State, st.Forks, want)
		}
	}
}

// Claude Code's agent view, open in the agent's pane, says that a
// background session waits on you (agent_needs_input) as the agent's own
// notification: the agent with a conversation in the background takes none
// of it, as that session says so itself. Any other dialog is the agent's.
func TestHookAgentViewSpeaksOfItsSessions(t *testing.T) {
	e, ag, _, send := moved(t)
	state := func() agent.State { st, _ := store.ReadState(e.StateFile("5")); return st.State }
	send(ag, "c", `"hook_event_name":"Notification","notification_type":"agent_needs_input","message":"demo needs your input"`)
	if s := state(); s != agent.StateIdle {
		t.Errorf("after the agent view's notification, the agent %s, want idle", s)
	}
	send(ag, "c", `"hook_event_name":"Notification","notification_type":"permission_prompt","message":"Claude needs your permission"`)
	if s := state(); s != agent.StateNeedsYou {
		t.Errorf("after its own, the agent %s, want needs-you", s)
	}
}

// hasThePane is a Rex with one session, the thread's, that holds every block
// it is asked for.
func hasThePane(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	rexHas := `#!/bin/sh
case " $* " in
*" target.resolve "*) echo '{"results":[{"status":"resolved","target":{"session_id":"session:thread"}}]}' ;;
*" session.list "*) echo '{"sessions":[{"session_id":"session:thread"}]}' ;;
*) exit 1 ;;
esac
`
	if err := os.WriteFile(bin+"/rex", []byte(rexHas), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REX_BIN_DIR", bin)
	t.Setenv("WEAVER_REX_WIRE", "0")
}

// A thread's agent that first reports after home was made again (Codex: at
// its first prompt) is still its thread's. In a pane Rex brought back after
// its server restarted, the thread went with its agent, and is kept as lost
// before the one you started there reports over it.
func TestHookFirstEventInItsThread(t *testing.T) {
	for _, c := range []struct {
		what       string
		made       int64 // its thread's session
		kept, lost bool
	}{
		{"home made since", time.Now().Unix() - 1, true, false},
		{"Rex brought its session back", process.BootTime() - 60, false, true},
	} {
		for _, last := range []string{"never reported", "gone", "being started again"} {
			e := hookEnv(t)
			e.LostDir, e.RexID = e.StateDir+"/lost", "session:home"
			hasThePane(t)
			later := strconv.FormatInt(time.Now().Unix()+5, 10)
			for f, v := range map[string]string{
				"n/5":                     "block:5",
				"in/5":                    "session:thread",
				"sessions/session_home":   "s\n" + later + "\n0",
				"sessions/session_thread": "s\n" + strconv.FormatInt(c.made, 10) + "\n0\nsession:home",
			} {
				if err := files.WriteAtomic(e.RexDir()+"/"+f, []byte(v+"\n")); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.MkdirAll(e.LostDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := store.Write(e.ThreadFile("5"), store.Thread{ID: "t", Num: 1, SessionID: "before"}); err != nil {
				t.Fatal(err)
			}
			if last != "never reported" {
				st := agent.Record{Agent: agent.Claude, SessionID: "before"}
				if last == "gone" {
					gone := exec.Command("/usr/bin/true")
					if err := gone.Run(); err != nil {
						t.Fatal(err)
					}
					st.Pid = json.Number(strconv.Itoa(gone.Process.Pid))
				}
				if err := store.Write(e.StateFile("5"), st); err != nil {
					t.Fatal(err)
				}
			}
			hookJSON(t, e, "sync", `{"session_id":"c","hook_event_name":"SessionStart","source":"startup"}`)
			if kept, lost := files.Exists(e.ThreadFile("5")), len(e.LostRows()) == 1; kept != c.kept || lost != c.lost {
				t.Errorf("%s, its last agent %s: the thread kept %v, lost %v; want %v, %v", c.what, last, kept, lost, c.kept, c.lost)
			}
		}
	}
}

// A hook of another program in the pane (one its last agent left) waits for
// the state as the thread's new agent reports: the pane is that one's.
func TestHookAsTheAgentReports(t *testing.T) {
	e := hookEnv(t)
	if err := os.MkdirAll(e.StateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	release := store.Lock(e.StateFile("5"))
	done := make(chan bool)
	go func() {
		hookJSON(t, e, "sync", `{"session_id":"left","hook_event_name":"UserPromptSubmit","prompt":"mine"}`)
		close(done)
	}()
	time.Sleep(200 * time.Millisecond) // for it to be waiting: sooner, it finds the agent there
	err := store.Write(e.StateFile("5"), agent.Record{Agent: agent.Claude, SessionID: "c", Pid: json.Number(strconv.Itoa(os.Getppid()))})
	release()
	<-done
	if st, _ := store.ReadState(e.StateFile("5")); err != nil || st.SessionID != "c" || st.Prompt != "" {
		t.Errorf("the pane's agent: %q, prompt %q (%v); want c, none", st.SessionID, st.Prompt, err)
	}
}

// While a thread's agent is started again (wvr restart: its state names no
// agent till the new one's first event), its conversation in the
// background goes on as its fork, never as the pane's new agent.
func TestHookInTheBackgroundAsTheAgentRestarts(t *testing.T) {
	e, _, bg, send := moved(t)
	e.Restarting(e.StateFile("5"))
	send(bg, "bg", `"hook_event_name":"UserPromptSubmit","prompt":"wave"`)
	st, _ := store.ReadState(e.StateFile("5"))
	if st.SessionID != "c" || st.Pid != "" || len(st.Forks) != 1 || st.Forks[0].Prompt != "wave" {
		t.Errorf("the pane's agent: %q, pid %q, forks %+v; want c, none yet, bg with its prompt", st.SessionID, st.Pid, st.Forks)
	}
}

// The Worktrunk marker is the state the thread shows, on the worktree it
// works in: its conversation's in the background while that leads, the
// agent's again once it has ended.
func TestHookMarkerInTheBackground(t *testing.T) {
	e, _, bg, send := moved(t)
	wt, _ := filepath.EvalSymlinks(t.TempDir())
	if err := os.Mkdir(wt+"/.git", 0o755); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ ev, marker string }{
		{`"hook_event_name":"UserPromptSubmit","prompt":"wave"`, agent.CellWorking},
		{`"hook_event_name":"PostToolUse","tool_name":"Edit","tool_input":{"file_path":"` + wt + `/a.go"}`, agent.CellWorking},
		{`"hook_event_name":"Stop"`, agent.CellDone},
		{`"hook_event_name":"SessionEnd","reason":"other"`, agent.CellIdle},
	} {
		send(bg, "bg", c.ev)
		st, _ := store.ReadState(e.StateFile("5"))
		if st.Marker != c.marker || st.Root == wt && st.MarkedRoot != wt {
			t.Errorf("after %s: marker %s on %q, want %s on its root %q", c.ev, st.Marker, st.MarkedRoot, c.marker, st.Root)
		}
	}
}

// Where an agent works, its root (which its window's label, its review
// panel and its Worktrunk marker follow), as its cwd and edits move it. A
// cd that sticks moves it into another work tree, and back home (its
// start directory and its work tree, or its own checkout); a cd the
// harness undid (one outside the working directories: its CwdChanged's
// cwd is back where it was) moves nothing; an edit puts it in the edited
// file's work tree, which a cd back home leaves; the worktree tools always
// move it, and where it starts.
func TestHookRoot(t *testing.T) {
	td, _ := filepath.EvalSymlinks(t.TempDir())
	start, other, wt, notes := td+"/repo", td+"/demo", td+"/repo-wt", td+"/notes"
	for _, d := range []string{start + "/src", other, notes} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{
		{"init", "-q", start}, {"-C", start, "commit", "-q", "--allow-empty", "-m", "init"},
		{"init", "-q", other}, {"-C", start, "worktree", "add", "-q", wt},
	} {
		if out, err := exec.Command("git", append([]string{"-c", "user.email=t@e", "-c", "user.name=t"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	if err := os.MkdirAll(wt+"/src", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wt+"/a.txt", []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_PROJECT_DIR", "")
	// Events as Claude Code sends them: a Bash command's PostToolUse, then
	// the CwdChanged of a cd it ran (old_cwd to new_cwd, its cwd where the
	// agent is now).
	bash := func(cwd string) string {
		return fmt.Sprintf(`{"hook_event_name":"PostToolUse","session_id":"c","cwd":%q,"tool_name":"Bash","tool_input":{"command":"ls"},"tool_response":{}}`, cwd)
	}
	cd := func(cwd, from, to string) string {
		return fmt.Sprintf(`{"hook_event_name":"CwdChanged","session_id":"c","cwd":%q,"old_cwd":%q,"new_cwd":%q}`, cwd, from, to)
	}
	edit := func(cwd, f string) string {
		return fmt.Sprintf(`{"hook_event_name":"PostToolUse","session_id":"c","cwd":%q,"tool_name":"Edit","tool_input":{"file_path":%q},"tool_response":{}}`, cwd, f)
	}
	tool := func(name, cwd string) string {
		return fmt.Sprintf(`{"hook_event_name":"PostToolUse","session_id":"c","cwd":%q,"tool_name":%q,"tool_input":{},"tool_response":{}}`, cwd, name)
	}
	subagentTool := func(name, cwd string) string {
		return fmt.Sprintf(`{"hook_event_name":"PostToolUse","session_id":"c","agent_id":"sub-1","cwd":%q,"tool_name":%q,"tool_input":{},"tool_response":{}}`, cwd, name)
	}
	toolFailed := func(name, cwd string) string {
		return fmt.Sprintf(`{"hook_event_name":"PostToolUseFailure","session_id":"c","cwd":%q,"tool_name":%q,"tool_input":{},"error":"failed"}`, cwd, name)
	}
	for _, c := range []struct {
		name, from     string
		events         []string
		root, startCwd string
	}{
		{"a cd the harness undid", start, []string{bash(start), cd(start, start, other)}, start, start},
		{"into another repository", start, []string{bash(other), cd(other, start, other)}, other, start},
		{"into another repository and back to the start", start,
			[]string{bash(other), cd(other, start, other), bash(start), cd(start, other, start)}, start, start},
		{"an edit in another worktree", start, []string{edit(start, wt+"/a.txt"), bash(start)}, wt, start},
		{"an edit in another worktree, then into another repository", start,
			[]string{edit(start, wt+"/a.txt"), bash(other), cd(other, start, other)}, other, start},
		{"an edit in another worktree, a cd into it and back to the start", start,
			[]string{edit(start, wt+"/a.txt"), bash(wt), cd(wt, start, wt), bash(start), cd(start, wt, start)}, wt, start},
		{"into another repository, a directory outside any work tree, and back to the start", start,
			[]string{bash(other), bash(notes), bash(start)}, start, start},
		{"EnterWorktree", start, []string{tool("EnterWorktree", wt)}, wt, wt},
		{"EnterWorktree, an edit in another repository, then a subdirectory of the entered worktree", start,
			[]string{tool("EnterWorktree", wt), edit(wt, other+"/a.txt"), bash(wt + "/src"), cd(wt+"/src", wt, wt+"/src")}, other, wt},
		{"EnterWorktree, an edit in another repository, then the original checkout", start,
			[]string{tool("EnterWorktree", wt), edit(wt, other+"/a.txt"), bash(start + "/src"), cd(start+"/src", wt, start+"/src")}, other, wt},
		{"EnterWorktree, its CwdChanged landing first", start, []string{cd(wt, start, wt), tool("EnterWorktree", wt)}, wt, wt},
		{"EnterWorktree, an edit in it, then ExitWorktree, its CwdChanged landing first", start,
			[]string{tool("EnterWorktree", wt), edit(wt, wt+"/a.txt"), cd(start, wt, start), tool("ExitWorktree", start)}, start, start},
		{"a subagent's EnterWorktree, after an edit in another repository", start,
			[]string{bash(start + "/src"), edit(start+"/src", other+"/a.txt"), subagentTool("EnterWorktree", wt)}, other, start},
		{"a failed EnterWorktree, after an edit in another repository", start,
			[]string{edit(start, other+"/a.txt"), toolFailed("EnterWorktree", start)}, other, start},
		{"EnterWorktree, then ExitWorktree", start, []string{tool("EnterWorktree", wt), tool("ExitWorktree", start)}, start, start},
		{"a subdirectory of the start worktree", start, []string{bash(start + "/src"), cd(start+"/src", start, start+"/src")}, start, start},
		{"a subdirectory of the start worktree, after an edit in another", start,
			[]string{edit(start, wt+"/a.txt"), bash(start + "/src"), cd(start+"/src", start, start+"/src")}, wt, start},
		{"started outside any work tree, into another repository and back to the start", notes,
			[]string{bash(other), cd(other, notes, other), bash(notes), cd(notes, other, notes)}, notes, notes},
		{"outside any work tree", start, []string{bash(notes), cd(notes, start, notes)}, start, start},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := hookEnv(t)
			hookJSON(t, e, "sync", fmt.Sprintf(`{"hook_event_name":"SessionStart","session_id":"c","cwd":%q,"source":"startup"}`, c.from))
			hookJSON(t, e, "sync", fmt.Sprintf(`{"hook_event_name":"UserPromptSubmit","session_id":"c","cwd":%q,"prompt":"go"}`, c.from))
			for _, ev := range c.events {
				hookJSON(t, e, "async", ev)
			}
			st, _ := store.ReadState(e.StateFile("5"))
			if st.Root != c.root || st.StartCwd != c.startCwd {
				t.Errorf("root %q, start %q; want %q, %q", st.Root, st.StartCwd, c.root, c.startCwd)
			}
		})
	}
}

// A session in the background is its thread's whatever its environment
// says, which is that of the pane that started Claude Code's daemon:
// another thread's pane, one that has gone with or without its session, its
// own agent's before that was started again, or a pane of another weaver
// session. The environment's own pane is left alone, and a session no
// transcript names is no thread's in any of them.
func TestHookInTheBackgroundFromAnyPane(t *testing.T) {
	for _, c := range []struct{ name, session, block string }{
		{"another thread's pane", "session:demo", "block:7"},
		{"a pane gone", "", "block:gone"},
		{"a pane gone with its session", "session:gone", "block:gone"},
		{"its agent's pane, the agent started again since", "session:demo", "block:old"},
		{"a pane of another weaver session", "session:other", "block:9"},
	} {
		t.Run(c.name, func(t *testing.T) {
			rextest.NoRex(t)
			dir := t.TempDir()
			t.Setenv("HOME", dir)
			t.Setenv("XDG_STATE_HOME", dir)
			t.Setenv("CLAUDE_CONFIG_DIR", dir+"/claude")
			t.Setenv("CLAUDE_JOB_DIR", dir+"/claude/jobs/1")
			t.Setenv("CLAUDE_PID", strconv.Itoa(os.Getppid()))
			state := dir + "/weaver"
			write := func(f, s string) {
				t.Helper()
				if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(f, []byte(s), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			// The agent of pane 5 moved its conversation to the background;
			// 7 is another thread's, 9 another weaver session's.
			write(state+"/rex/sessions/session_demo", "demo\n1700000000.000\n0\n")
			write(state+"/rex/sessions/session_other", "other\n1700000000.000\n0\n")
			for pane, skey := range map[string]string{"5": "rex-demo", "7": "rex-demo", "9": "rex-other"} {
				write(state+"/rex/n/"+pane, "block:"+pane+"\n")
				write(state+"/rex/u/block_"+pane, pane+"\n")
				st := agent.Record{Agent: agent.Claude, State: agent.StateIdle, SessionID: "c" + pane, Pid: json.Number(strconv.Itoa(os.Getpid()))}
				if pane == "5" {
					st.Transcript = movedTranscript(t, "c5", "bg")
				}
				if err := store.Write(state+"/"+skey+"_"+pane+".json", st); err != nil {
					t.Fatal(err)
				}
			}
			write(state+"/rex/u/block_old", "-\n")
			t.Setenv("REX_SESSION", c.session)
			t.Setenv("REX_BLOCK", c.block)
			// hook runs one event as Claude Code runs `wvr hook`, then says what
			// every state file holds.
			hook := func(ev string) map[string]string {
				t.Helper()
				write(dir+"/in", ev)
				in, err := os.Open(dir + "/in")
				if err != nil {
					t.Fatal(err)
				}
				defer func(f *os.File) { os.Stdin = f; _ = in.Close() }(os.Stdin)
				os.Stdin = in
				e := session.Load()
				e.Self = "/usr/bin/true"
				HookMain(e, nil)
				got := map[string]string{}
				fs, _ := filepath.Glob(state + "/*.json")
				for _, f := range fs {
					b, _ := os.ReadFile(f)
					got[strings.TrimSuffix(filepath.Base(f), ".json")] = string(b)
				}
				return got
			}

			was := hook(`{"hook_event_name":"SessionStart","session_id":"copy","cwd":"/","source":"fork"}`)
			if st, _ := store.ReadState(state + "/rex-demo_5.json"); len(was) != 3 || len(st.Forks) != 0 {
				t.Fatalf("a session no transcript names: states %v", was)
			}
			hook(`{"hook_event_name":"SessionStart","session_id":"bg","cwd":"/","source":"fork"}`)
			got := hook(`{"hook_event_name":"UserPromptSubmit","session_id":"bg","cwd":"/","prompt":"wave"}`)
			st, _ := store.ReadState(state + "/rex-demo_5.json")
			if st.SessionID != "c5" || len(st.Forks) != 1 || st.Lead().State != agent.StateWorking || st.Lead().Prompt != "wave" {
				t.Errorf("its thread: agent %q, forks %+v; want c5, and bg working on wave", st.SessionID, st.Forks)
			}
			if len(got) != 3 || got["rex-demo_7"] != was["rex-demo_7"] || got["rex-other_9"] != was["rex-other_9"] {
				t.Errorf("the other panes' states are\n%v\nwere\n%v", got, was)
			}
		})
	}
}
