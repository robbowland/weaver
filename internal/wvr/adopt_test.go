package wvr

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/robbowland/weaver/internal/agent"
	"github.com/robbowland/weaver/internal/files"
	"github.com/robbowland/weaver/internal/mux"
	"github.com/robbowland/weaver/internal/session"
	"github.com/robbowland/weaver/internal/store"
)

// A pane is a number of any length: one of four digits or more (Rex's
// numbers only grow) when weaver follows
// an agent there; else, as the start of a session id could be, no pane.
func TestPaneArg(t *testing.T) {
	dir := t.TempDir()
	e := &Env{&session.Env{StateDir: dir, SKey: "rex-w"}}
	// The last's thread is still on its way to it.
	for f, text := range map[string]string{"rex-w_1234.json": "{}", "rex-w_20250.thread": "{}", "rex/cmd/31337": "/bin/weaver _agent 456", "new/rex-w_456/task": ""} {
		if err := files.WriteAtomic(filepath.Join(dir, f), []byte(text+"\n")); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		arg  string
		want mux.PaneID
		ok   bool
	}{
		{"1234", "1234", true},
		{"20250", "20250", true},
		{"31337", "31337", true},
		{"12", "12", true},
		{"999", "999", true},
		{"4567", "", false},     // no agent there: a session id's start
		{"1234abcd", "", false}, // a session id's start
		{"", "", false},
	} {
		p, ok := e.paneArg(c.arg)
		if ok != c.ok || ok && p != c.want {
			t.Errorf("paneArg(%q) = %q, %v; want %q, %v", c.arg, p, ok, c.want, c.ok)
		}
	}
}

// `wvr rename [PANE] [NAME]` and `wvr hold [PANE] [NOTE]` take a pane
// first, when one is given: a number, or Rex's id for its block
// ($REX_BLOCK, the one an agent has). A block id weaver gave no number is
// refused, never made the first word of a name.
func TestLeadingPane(t *testing.T) {
	dir := t.TempDir()
	e := &Env{&session.Env{StateDir: dir, SKey: "rex-w"}}
	if err := os.MkdirAll(e.RexDir()+"/u", 0o755); err != nil {
		t.Fatal(err)
	}
	for f, s := range map[string]string{dir + "/rex-w_1234.json": "{}\n", e.RexDir() + "/u/block_01aa": "1234\n"} {
		if err := os.WriteFile(f, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name, pane, words, err string
		args                   []string
	}{
		{name: "a name only", args: []string{"Greeter", "demo"}, words: "Greeter demo"},
		{name: "a pane and a name", args: []string{"1234", "Greeter demo"}, pane: "1234", words: "Greeter demo"},
		{name: "a block id and a name", args: []string{"block:01aa", "Greeter demo"}, pane: "1234", words: "Greeter demo"},
		{name: "a block id weaver never numbered", args: []string{"block:02bb", "Greeter demo"}, err: "no pane block:02bb"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, words, err := e.leadingPane(c.args)
			if got := fmt.Sprint(err); (c.err != "" && got != c.err) || (c.err == "" && err != nil) {
				t.Fatalf("error %v, want %q", err, c.err)
			}
			if string(p) != c.pane || strings.Join(words, " ") != c.words {
				t.Errorf("pane %q, words %q; want %q, %q", p, strings.Join(words, " "), c.pane, c.words)
			}
		})
	}
}

// Every pane argument a command takes as a pane alone (close's, review's,
// new's --from) is read as one: a number, or Rex's id for a block weaver
// numbered; anything else is no pane, which the command refuses rather
// than act on another (close's focused agent, new's default repository).
func TestPaneArgsOfCommands(t *testing.T) {
	dir := t.TempDir()
	e := &Env{&session.Env{StateDir: dir, SKey: "rex-w"}}
	if err := os.MkdirAll(e.RexDir()+"/u", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.RexDir()+"/u/block_01aa", []byte("1234\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		arg, pane string
		ok        bool
	}{{"12", "12", true}, {"1234", "1234", true}, {"block:01aa", "1234", true}, {"block:02bb", "", false}, {"demo", "", false}} {
		if p, ok := e.parsePane(c.arg); ok != c.ok || ok && string(p) != c.pane {
			t.Errorf("parsePane(%q) = %q, %v; want %q, %v", c.arg, p, ok, c.pane, c.ok)
		}
	}
	for _, run := range []struct {
		name string
		cmd  func([]string) error
		args []string
	}{
		{"close", e.Close, []string{"block:02bb"}},
		{"review", e.Review, []string{"block:02bb"}},
		{"new --from", e.New, []string{"--from", "block:02bb", "say hello"}},
	} {
		if err := run.cmd(run.args); err == nil || !strings.Contains(err.Error(), "no pane block:02bb") {
			t.Errorf("%s %q: %v, want it refused: no pane block:02bb", run.name, run.args, err)
		}
	}
}

func TestHeldThreadSelectors(t *testing.T) {
	e, _, _, _ := threadToClose(t)
	e.ClaudeDir = t.TempDir()
	e.Self = filepath.Join(t.TempDir(), "wvr")
	if err := os.WriteFile(e.Self, []byte("#!/bin/sh\nexec /bin/sleep 20\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Dir(e.Self)
	if err := os.Symlink(e.Self, filepath.Join(bin, "codex")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	for _, sid := range []string{"01a267dc-6fde-7920-b774-d7d68f3252f8", "01a267dc-6ff4-7693-8a73-b90937d13d26"} {
		th := store.Thread{ID: store.NewThreadID(), Num: 2, Name: "same", Agent: agent.Codex, Worktree: t.TempDir(), SessionID: sid}
		lo := store.Lost{Thread: th, State: agent.Record{Agent: agent.Codex, SessionID: sid}, SKey: e.SKey, Held: 1}
		if err := store.Write(e.LostDir+"/"+e.SKey+"_"+sid+".json", lo); err != nil {
			t.Fatal(err)
		}
	}
	for _, action := range []func([]string) error{e.Resume, e.Adopt} {
		if err := action([]string{"01a267dc"}); err == nil || !strings.Contains(err.Error(), "names 2") || len(e.LostRows()) != 2 {
			t.Fatalf("ambiguous prefix: %v, %d records left", err, len(e.LostRows()))
		}
	}
	checkListedTargets(t, e)
	rows := e.LostRows()
	if err := e.Adopt([]string{rows[1].Target}); err != nil {
		t.Fatal(err)
	}
	// Rex opened the pane, but its sleeping command never takes the hold.
	pending := e.openingRecords()
	if len(pending) != 1 {
		t.Fatalf("expected one pending resume, got %v", pending)
	}
	if th, err := store.ReadThread(pending[0]); err != nil || th.SessionID != rows[1].Sid {
		t.Fatalf("adopted the wrong thread: %+v, %v", th, err)
	}
	if err := e.Adopt([]string{rows[1].Target}); err == nil {
		t.Error("resumed one thread twice at once")
	}
	old := time.Now().Add(-48 * time.Hour)
	for _, f := range []string{pending[0], filepath.Dir(pending[0])} {
		if err := os.Chtimes(f, old, old); err != nil {
			t.Fatal(err)
		}
	}
	e.GC()
	if left := e.LostRows(); len(left) != 2 || left[1].Held == "" {
		t.Fatalf("an interrupted resume lost the hold: %+v", left)
	}
	before, _ := e.Panes()
	if err := e.Adopt([]string{rows[1].Target}); err != nil {
		t.Fatalf("a resume that died cannot be repeated: %v", err)
	}
	// A pane that never took the thread closes without it.
	panes, _ := e.Panes()
	for _, p := range panes {
		if _, had := session.PaneIn(before, p.ID); !had && panelOf(panes, p.ID).ID != "" {
			if err := e.Close([]string{"--yes", string(p.ID)}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if left := e.LostRows(); len(left) != 2 || left[1].Held == "" {
		t.Errorf("closing the pane lost the hold: %+v", left)
	}
}

func TestForgetByIDDespiteAnotherThreadsName(t *testing.T) {
	dir := t.TempDir()
	e := &Env{&session.Env{StateDir: dir, LostDir: dir}}
	id := store.NewThreadID()
	target := "thread-" + id
	for _, th := range []store.Thread{{ID: id}, {ID: store.NewThreadID(), Name: target}} {
		if err := store.Write(dir+"/rex-a_thread-"+th.ID+".json", store.Lost{Thread: th, Held: 1}); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.Resume([]string{"--forget", "--yes", target}); err != nil {
		t.Fatal(err)
	}
	if err := e.Resume([]string{"--forget", "--yes", target}); err == nil {
		t.Error("a stale ID matched another thread's name")
	}
	if rows := e.LostRows(); len(rows) != 1 || rows[0].Name != target {
		t.Errorf("wrong thread forgotten: %+v", rows)
	}
}

func checkListedTargets(t *testing.T, e *Env) {
	t.Helper()
	list := stdout(t, func() {
		if err := e.Resume(nil); err != nil {
			t.Error(err)
		}
	})
	for _, row := range e.LostRows() {
		if strings.Count(list, row.Target) != 1 {
			t.Errorf("no unique selector for %s in %s", row.Target, list)
		}
	}
}

// adoptable is an agent weaver did not start, between turns in conversation
// sid, with its review panel beside it (alt+v) and proc its process.
func adoptable(t *testing.T) (e *Env, p, panel mux.PaneID, sid string, proc *exec.Cmd) {
	t.Helper()
	e, p, _, proc = threadToClose(t)
	e.ClaudeDir, e.Self, sid = t.TempDir(), t.TempDir()+"/wvr", "aaaaaaaa-0000-4000-8000-000000000001"
	if err := errors.Join(os.Remove(e.ThreadFile(p)), os.WriteFile(e.Self, []byte("#!/bin/sh\nexec /bin/sleep 20\n"), 0o755)); err != nil {
		t.Fatal(err)
	}
	put(t, e.ClaudeDir+"/projects/-demo/"+sid+".jsonl",
		`{"type":"user","cwd":"`+t.TempDir()+`","sessionId":"`+sid+`","message":{"role":"user","content":"say hello"}}`)
	store.UpdateState(e.StateFile(p), func(r *agent.Record) {
		r.State, r.SessionID, r.TS = agent.StateDone, sid, time.Now().Add(-time.Minute).Unix()
	})
	panel, err := e.Mux().SplitLeft(p, mux.NewSplit{Spawn: mux.Spawn{Argv: []string{e.Self, "_panel", string(p)}, Dir: "/"}, Cols: 40, Of: 100, Title: "review", Background: true})
	if err != nil {
		t.Fatal(err)
	}
	return e, p, panel, sid, proc
}

// An agent adopted takes the review opened beside it, as closing it does:
// nothing of its window is left behind.
func TestAdoptTakesItsReview(t *testing.T) {
	e, p, panel, _, _ := adoptable(t)
	store.UpdateState(e.StateFile(p), func(r *agent.Record) { r.Pid = "" }) // it exits with its pane
	if msg, err := e.adoptPane(p); err != nil {
		t.Fatalf("adopt: %v, %q", err, msg)
	}
	ps, err := e.Mux().Panes()
	if err != nil {
		t.Fatal(err)
	}
	for what, x := range map[string]mux.PaneID{"its agent's pane": p, "its review panel": panel} {
		if _, left := session.PaneIn(ps, x); left {
			t.Error(what + " stays")
		}
	}
	if files.Exists(e.StateFile(p)) {
		t.Error("its state stays")
	}
}

// An agent adopted that is slow to exit, its pane closed, is a lost thread:
// on the board, and resumed once it has gone, never beside it.
func TestAdoptKeepsAnAgentSlowToEnd(t *testing.T) {
	e, p, _, sid, proc := adoptable(t)
	for _, adopt := range []func() (string, error){
		func() (string, error) { return e.adoptPane(p) },
		func() (string, error) { return e.adoptConversation(sid) },
	} {
		if msg, err := adopt(); err == nil || !strings.Contains(err.Error(), "still running: resume it once that has exited") {
			t.Fatalf("its agent runs on: %q, %v", msg, err)
		}
		if rows := e.LostRows(); len(rows) != 1 || rows[0].Sid != sid {
			t.Fatalf("its pane is closed, and it is not listed as lost: %+v", rows)
		}
	}
	_ = proc.Process.Kill()
	_ = proc.Wait()
	if _, err := e.adoptConversation(sid); err != nil {
		t.Errorf("once it has gone: %v", err)
	}
}

// An agent is adopted only between turns, with nothing running in the
// background and with a directory to resume in: its pane closes, and what
// runs in it would end with it. One you stopped with Esc is between turns,
// though its state file, which no hook wrote since, says it works.
func TestAdoptRefusesBeforeItEndsTheAgent(t *testing.T) {
	e, p, _, _ := threadToClose(t)
	e.ClaudeDir = t.TempDir()
	if err := os.Remove(e.ThreadFile(p)); err != nil { // one weaver did not start
		t.Fatal(err)
	}
	const sid = "aaaaaaaa-0000-4000-8000-000000000001"
	was, _ := store.ReadState(e.StateFile(p))
	put(t, e.ClaudeDir+"/projects/-gone-demo/"+sid+".jsonl",
		`{"type":"user","cwd":"/gone/demo","sessionId":"`+sid+`","message":{"role":"user","content":"say hello"}}`)
	for _, c := range []struct {
		name string
		st   agent.Record
		esc  bool
		want string
	}{
		{"working", agent.Record{State: agent.StateWorking}, false, "its turn is under way"},
		{"needing you", agent.Record{State: agent.StateNeedsYou}, false, "its turn is under way"},
		{"a background task", agent.Record{State: agent.StateDone, Background: 1}, false, "its background work is under way"},
		{"stopped with esc, its directory gone", agent.Record{State: agent.StateWorking}, true, "its directory /gone/demo is gone"},
	} {
		c.st.Agent, c.st.Pane, c.st.Pid, c.st.SessionID, c.st.TS = agent.Claude, was.Pane, was.Pid, sid, time.Now().Add(-time.Minute).Unix()
		if err := store.Write(e.StateFile(p), c.st); err != nil {
			t.Fatal(err)
		}
		if c.esc {
			put(t, e.ClaudeDir+"/sessions/"+string(was.Pid)+".json", fmt.Sprintf(`{"pid":%s,"sessionId":%q,"status":"idle","statusUpdatedAt":%d}`,
				was.Pid, sid, time.Now().Add(-30*time.Second).UnixMilli()))
		}
		if _, err := e.adoptPane(p); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
	ps, err := e.Mux().Panes()
	if _, live := session.PaneIn(ps, p); err != nil || !live || !files.Exists(e.StateFile(p)) {
		t.Errorf("a refused agent's pane was closed: %v", err)
	}
}
