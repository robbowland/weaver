package wvr

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/robbowland/weaver/internal/agent"
	"github.com/robbowland/weaver/internal/cli"
	"github.com/robbowland/weaver/internal/mux"
	"github.com/robbowland/weaver/internal/rex"
	"github.com/robbowland/weaver/internal/rex/rextest"
	"github.com/robbowland/weaver/internal/session"
	"github.com/robbowland/weaver/internal/store"
)

// Where alt+v says the agent is (its review panel opens there): its
// state's root, else its directory, else its thread's worktree; never a
// guess (weaver's own directory) when none of those is there. A main
// checkout counts only when it is the thread's own worktree: an agent that
// commits a note on main there leaves its panel on its thread's worktree.
func TestAgentWhere(t *testing.T) {
	td, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Env{&session.Env{StateDir: td + "/state", SKey: "rex-s"}}
	wt := td + "/wt"
	if err := os.MkdirAll(wt+"/src", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wt+"/src/a.go", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(e.StateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	checkout, linked := td+"/repo", td+"/repo-linked"
	gitRun(t, td, "init", "-q", "-b", "main", checkout)
	gitRun(t, checkout, "commit", "-q", "--allow-empty", "-m", "base")
	gitRun(t, checkout, "worktree", "add", "-q", "-b", "feat", linked)
	gitRun(t, linked, "-c", "protocol.file.allow=always", "submodule", "add", "-q", checkout, "mod")
	nested := checkout + "/.claude/worktrees/x"
	gitRun(t, checkout, "worktree", "add", "-q", "-b", "x", nested)
	if err := os.MkdirAll(checkout+"/sub", 0o755); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name   string
		state  *agent.Record
		thread *store.Thread
		root   string
		known  bool
	}{
		{"its state's root", &agent.Record{Root: wt, Cwd: "/"}, nil, wt, true},
		{"its directory, while it has no root", &agent.Record{Cwd: wt}, nil, wt, true},
		{"its thread's worktree, before its first hook", nil, &store.Thread{Worktree: wt}, wt, true},
		{"its thread's worktree, while its state has neither", &agent.Record{}, &store.Thread{Worktree: wt}, wt, true},
		{"a root that has gone", &agent.Record{Root: td + "/gone"}, nil, "", false},
		{"nothing known", nil, nil, "", false},
		{"a linked worktree it went to", &agent.Record{Root: linked, Cwd: wt}, &store.Thread{Worktree: wt}, linked, true},
		{"a linked worktree in a main checkout's folder", &agent.Record{Root: nested, Cwd: wt}, &store.Thread{Worktree: wt}, nested, true},
		{"a submodule it edited in", &agent.Record{Root: linked + "/mod", Cwd: linked}, &store.Thread{Worktree: linked}, linked + "/mod", true},
		{"a main checkout it edited in: its thread's worktree, not its directory under it", &agent.Record{Root: checkout, Cwd: wt + "/src"}, &store.Thread{Worktree: wt}, wt, true},
		{"its directory in a main checkout, while it has no root", &agent.Record{Cwd: checkout + "/sub"}, &store.Thread{Worktree: wt}, wt, true},
		{"a main checkout that is its thread's worktree", &agent.Record{Root: checkout, Cwd: checkout}, &store.Thread{Worktree: checkout}, checkout, true},
		{"a main checkout, with no thread", &agent.Record{Root: checkout, Cwd: checkout}, nil, "", false},
	} {
		os.Remove(e.StateFile("5"))
		os.Remove(e.ThreadFile("5"))
		if c.state != nil {
			if err := store.Write(e.StateFile("5"), c.state); err != nil {
				t.Fatal(err)
			}
		}
		if c.thread != nil {
			if err := store.Write(e.ThreadFile("5"), c.thread); err != nil {
				t.Fatal(err)
			}
		}
		root, known := e.agentWhere("5")
		if root != c.root || known != c.known {
			t.Errorf("%s: %q %v, want %q %v", c.name, root, known, c.root, c.known)
		}
	}
}

// Rex's init.lua loads weaver's keys however it requires them, but not
// from a comment.
func TestLoadsWeaver(t *testing.T) {
	for init, want := range map[string]bool{
		`require("weaver")`:                  true,
		`require "weaver"`:                   true,
		`pcall(require, "weaver")`:           true,
		`local ok = pcall(require,'weaver')`: true,
		`-- pcall(require, "weaver")`:        false,
		`require("weaver_extra")`:            false,
		`rex.bind("cmd+d", "pane.split")`:    false,
	} {
		if got := loadsWeaver("x = 1\n" + init + "\n"); got != want {
			t.Errorf("loadsWeaver(%q) = %v, want %v", init, got, want)
		}
	}
}

// weaver's keys on Rex carry the settings a key's wvr reads that are set
// where wvr writes them (Rex's server has an app's environment): as Lua
// fields, escaped; set but empty kept, unset left out.
func TestLuaSettings(t *testing.T) {
	for k := range rex.LaunchSettings {
		t.Setenv(k, "")
		if err := os.Unsetenv(k); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("XDG_STATE_HOME", `/a "b"\c`)
	t.Setenv("WEAVER_VIEWS", "")
	t.Setenv("HOME", "/home")
	t.Setenv("CODEX_HOME", "/codex profile")
	lua := func(s string) string { return "<" + s + ">" }
	want := `XDG_STATE_HOME = "</a "b"\c>", WEAVER_VIEWS = "<>", WEAVER_AGENT = "<>", CLAUDE_CONFIG_DIR = "</home/.claude>", CODEX_HOME = "</codex profile>"`
	if got := luaSettings(lua); got != want {
		t.Errorf("luaSettings = %s, want %s", got, want)
	}
}

// What the panel runs tuicr on, round after round: nothing on a branch
// with nothing of its own (tuicr refuses it), else the branch's commits
// since its fork point, by SHA, with what is not committed, which the fork
// of tuicr opens on the work tree while there are no commits: an edit, a
// commit, one reverted, the base moved on and merged back. With no base,
// what is not committed, else tuicr's own pick.
func TestReviewArgs(t *testing.T) {
	d := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", d, "-c", "user.email=t@e", "-c", "user.name=t"}, args...)...).Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(f, s string) {
		t.Helper()
		if err := os.WriteFile(d+"/"+f, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	look := " --theme micrographics --no-update-check"
	got := func() string { return strings.Join(reviewArgs(d, ""), " ") }
	git("init", "-q", "-b", "main")
	write("a.txt", "one\n")
	git("add", ".")
	git("commit", "-q", "-m", "base")
	fork := git("rev-parse", "HEAD")
	git("switch", "-q", "-c", "feat")
	if a := got(); a != "" {
		t.Errorf("a new branch: %q, want nothing", a)
	}
	write("new.txt", "new\n")
	if a := got(); a != "-r "+fork+"..HEAD -w"+look {
		t.Errorf("an untracked file: %q", a)
	}
	git("add", ".")
	git("commit", "-q", "-m", "mine")
	git("switch", "-q", "main")
	git("commit", "-q", "--allow-empty", "-m", "moved on")
	git("switch", "-q", "feat")
	if a := got(); a != "-r "+fork+"..HEAD -w"+look {
		t.Errorf("a commit of its own: %q", a)
	}
	git("revert", "--no-edit", "HEAD")
	if a := got(); a != "-r "+fork+"..HEAD -w"+look {
		t.Errorf("a commit and its revert: %q", a)
	}
	git("merge", "-q", "--no-edit", "main")
	if a, want := got(), "-r "+git("rev-parse", "main")+"..HEAD -w"+look; a != want {
		t.Errorf("the base merged in: %q, want %q", a, want)
	}
	// No base: the branch has no default to have left.
	git("branch", "-q", "-m", "main", "trunk")
	if a := got(); a != strings.TrimSpace(look) {
		t.Errorf("no base: %q, want tuicr's own pick", a)
	}
	write("a.txt", "two\n")
	if a := got(); a != "-w"+look {
		t.Errorf("no base, an edit: %q", a)
	}
}

// A thread is reviewed against its own base, as its record says now: one
// off a release branch from where it left that branch, not main.
func TestReviewAgainstThreadBase(t *testing.T) {
	d := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", d, "-c", "user.email=t@e", "-c", "user.name=t"}, args...)...).Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "main")
	git("commit", "-q", "--allow-empty", "-m", "base")
	git("switch", "-q", "-c", "release/2.0")
	if err := os.WriteFile(d+"/rel.txt", []byte("rel\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-q", "-m", "release's")
	fork := git("rev-parse", "HEAD")
	git("switch", "-q", "-c", "fix")
	if err := os.WriteFile(d+"/fix.txt", []byte("fix\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-q", "-m", "fix")
	e := &Env{&session.Env{StateDir: t.TempDir(), SKey: "rex-s"}}
	if err := store.Write(e.ThreadFile("5"), store.Thread{Num: 1, Worktree: d, Base: baseBranch(d, "release/2.0")}); err != nil {
		t.Fatal(err)
	}
	if a := strings.Join(reviewArgs(d, e.reviewBase("5", d)), " "); !strings.HasPrefix(a, "-r "+fork+"..HEAD ") {
		t.Errorf("a thread off release/2.0: %q, want from %s", a, fork)
	}
	// Its agent at work in another worktree: that one is reviewed against
	// the default branch, not the thread's base.
	if b := e.reviewBase("5", t.TempDir()); b != "" {
		t.Errorf("another worktree's base: %q, want the default branch", b)
	}
}

// A review whose range was rewritten is run again, but never under the
// nvim its e opened: that waits for nvim to end (its edits saved, or
// not, as you choose), then the review goes.
func TestUntilRewrittenWaitsForNvim(t *testing.T) {
	d := t.TempDir()
	// A program the kernel names nvim: a copy of this test binary, which
	// TestMain makes nvim.
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(d+"/nvim", b, 0o755); err != nil {
		t.Fatal(err)
	}
	// tuicr, with nvim open on top (its e): nvim ends a moment on.
	c := exec.Command("/bin/sh", "-c", `"$0"/nvim 2.5s; exec /bin/sleep 60`, d)
	start := time.Now()
	ended, _ := untilRewritten(c, func() bool { return true })
	if !ended {
		t.Fatal("not ended for a rewrite")
	}
	if waited := time.Since(start); waited < 2*time.Second {
		t.Errorf("ended %v in, under the nvim that runs 2.5 s", waited.Round(100*time.Millisecond))
	}
}

// The panel's look at a rewrite runs git only when HEAD or the refs it
// is worked out from have changed (and every tenth look all the same):
// it sees an amend at its next look, and runs nothing while nothing moves.
func TestRewriteCheckLooksWhenRefsMove(t *testing.T) {
	d, _ := filepath.EvalSymlinks(t.TempDir())
	run := func(args ...string) {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", d, "-c", "user.email=t@e", "-c", "user.name=t"}, args...)...)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	run("init", "-q", "-b", "main")
	run("commit", "-q", "--allow-empty", "-m", "init")
	run("update-ref", "refs/remotes/origin/main", "HEAD")
	run("switch", "-q", "-c", "feat")
	run("commit", "-q", "--allow-empty", "-m", "mine")
	base := func() string { return "origin/main" }
	moved := rewriteCheck(d, base, spanOf(d, "origin/main"))
	// git off PATH: a look that runs it would take the range for gone.
	path := os.Getenv("PATH")
	t.Setenv("PATH", t.TempDir())
	for i := 1; i < 10; i++ {
		if moved() {
			t.Fatalf("look %d, nothing moved: it ran git", i)
		}
	}
	t.Setenv("PATH", path)
	run("commit", "-q", "--amend", "--allow-empty", "-m", "mine, amended")
	if !moved() {
		t.Error("an amend: not seen at the next look")
	}
}

// A panel with nothing to review waits for what may give it some, and
// no longer: a commit (its refs), or its agent's state written (a hook:
// an edit, a command).
func TestWaitForChange(t *testing.T) {
	d, _ := filepath.EvalSymlinks(t.TempDir())
	run := func(args ...string) {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", d, "-c", "user.email=t@e", "-c", "user.name=t"}, args...)...)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	run("init", "-q", "-b", "main")
	run("commit", "-q", "--allow-empty", "-m", "init")
	state := filepath.Join(t.TempDir(), "state.json")
	base := func() string { return "" }
	for name, change := range map[string]func(){
		"a commit":         func() { run("commit", "-q", "--allow-empty", "-m", "c") },
		"its agent's hook": func() { _ = os.WriteFile(state, []byte("{}\n"), 0o644) },
	} {
		go func() {
			time.Sleep(300 * time.Millisecond)
			change()
		}()
		start := time.Now()
		waitForChange(d, base, state)
		if took := time.Since(start); took > 4*time.Second {
			t.Errorf("%s: waited %v, past the look after it", name, took.Round(100*time.Millisecond))
		}
	}
}

// alt+v on home's board or in a view (a list, no agent's) opens no review
// panel in the list's window, and says that the board's v opens the
// selected thread's.
func TestReviewOnAList(t *testing.T) {
	rextest.Server(t, rex.Bin())
	dir := t.TempDir()
	se := &session.Env{StateDir: dir + "/state", SockDir: dir + "/sock", Self: "/usr/bin/true"}
	if err := os.MkdirAll(se.StateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sleep := []string{"/bin/sleep", "600"}
	home, err := rex.Start(se.RexDir(), "demo", "/", sleep)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = home.Quit() })
	se.Session, se.SKey, se.RexID, se.RexHere = "demo", rex.Key("demo"), home.ID, home.ID
	e := &Env{se}
	// The labels of the session's messages (floating layers) shown now.
	said := func() string {
		out, err := exec.Command(rex.Bin(), "--autostart=false", "api", "call", "session.view", `{"session_id":"`+home.ID+`"}`).Output()
		if err != nil {
			t.Fatal(err)
		}
		var v struct {
			Windows []struct {
				Layers []struct {
					Kind   string `json:"kind"`
					Blocks []struct {
						Label string `json:"label"`
					} `json:"blocks"`
				} `json:"layers"`
			} `json:"windows"`
		}
		if err := json.Unmarshal(out, &v); err != nil {
			t.Fatal(err)
		}
		var ls []string
		for _, w := range v.Windows {
			for _, l := range w.Layers {
				for _, b := range l.Blocks {
					if l.Kind == "floating" {
						ls = append(ls, b.Label)
					}
				}
			}
		}
		return strings.Join(ls, "|")
	}
	const want = "weaver: alt+v opens a thread's review: on the board, use v"
	for _, where := range []string{"home", "a view"} {
		if where == "a view" {
			w, _, _, err := e.Mux().OpenWindow(mux.NewWindow{Spawn: mux.Spawn{Argv: sleep}, Label: "github", View: "github", At: 900})
			if err != nil {
				t.Fatal(err)
			}
			e.Mux().Show(w)
		}
		before, _ := e.Mux().Panes()
		err := e.Review(nil)
		after, _ := e.Mux().Panes()
		if len(after) != len(before) || !errors.Is(err, cli.ErrSaid) {
			t.Errorf("alt+v on %s: %d panes, then %d (%v); want no panel, and ErrSaid", where, len(before), len(after), err)
		}
		if got := said(); got != want {
			t.Errorf("alt+v on %s said %q, want %q", where, got, want)
		}
	}
}
