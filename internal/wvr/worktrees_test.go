package wvr

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/robbowland/weaver/internal/agent"
	"github.com/robbowland/weaver/internal/files"
	"github.com/robbowland/weaver/internal/mux"
	"github.com/robbowland/weaver/internal/rex"
	"github.com/robbowland/weaver/internal/rex/rextest"
	"github.com/robbowland/weaver/internal/session"
	"github.com/robbowland/weaver/internal/store"
)

// A worktree weaver made goes once nothing uses it and nothing in it would
// be lost; one with work in it (untracked files status is set to hide
// too), a lost thread's, or one just made stays, and one already gone
// leaves the list. The ignored files of one that goes are kept aside (not
// whole ignored directories, nor .DS_Store).
func TestSweepWorktrees(t *testing.T) {
	ownWorktrunk(t)
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	repo := dir + "/repo"
	git("init", "-q", "-b", "main", repo)
	git("-C", repo, "-c", "user.email=t@e", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "init")
	wt := func(b string) string { return dir + "/wt-" + b }
	for _, b := range []string{"done", "dirty", "lost", "young", "hidden"} {
		git("-C", repo, "worktree", "add", "-q", "-b", b, wt(b))
	}
	git("-C", repo, "config", "status.showUntrackedFiles", "no")
	write := func(f, s string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(wt("dirty")+"/notes.txt", "work\n")
	write(wt("hidden")+"/new/draft.txt", "work\n")
	write(repo+"/.git/info/exclude", ".env\nnode_modules/\n.DS_Store\n")
	write(wt("done")+"/.env", "TOKEN=x\n")
	write(wt("done")+"/node_modules/pkg.js", "x\n")
	write(wt("done")+"/.DS_Store", "x\n")
	e := &Env{&session.Env{StateDir: dir + "/state", LostDir: dir + "/state/lost"}}
	if err := os.MkdirAll(e.LostDir, 0o755); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(store.Lost{Thread: store.Thread{Worktree: wt("lost")}})
	if err := os.WriteFile(e.LostDir+"/x.json", b, 0o644); err != nil {
		t.Fatal(err)
	}
	old, now := time.Now().Add(-2*time.Hour).Unix(), time.Now().Unix()
	var list strings.Builder
	for _, w := range []struct {
		dir string
		at  int64
	}{{wt("done"), old}, {wt("dirty"), old}, {wt("lost"), old}, {wt("young"), now}, {wt("hidden"), old}, {dir + "/wt-gone", old}} {
		fmt.Fprintf(&list, "%s\t%s\t%d\n", w.dir, repo, w.at)
	}
	if err := os.WriteFile(e.worktreesFile(), []byte(list.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	removed, _ := e.SweepWorktrees(io.Discard)
	if len(removed) != 1 || removed[0] != wt("done") || files.Exists(wt("done")) {
		t.Fatalf("removed %q, want only %s (gone from disk)", removed, wt("done"))
	}
	for _, b := range []string{"dirty", "lost", "young", "hidden"} {
		if !files.Exists(wt(b)) {
			t.Errorf("%s was removed", b)
		}
	}
	kept, _ := filepath.Glob(e.StateDir + "/trash/wt-done-*")
	if len(kept) != 1 || !files.Exists(kept[0]+"/.env") || files.Exists(kept[0]+"/node_modules") || files.Exists(kept[0]+"/.DS_Store") {
		t.Errorf("its ignored files kept: %q", kept)
	}
	var left []string
	for _, w := range e.worktreesMade() {
		left = append(left, filepath.Base(w.dir))
	}
	if got := strings.Join(left, " "); got != "wt-dirty wt-lost wt-young wt-hidden" {
		t.Errorf("the list keeps %q, want wt-dirty wt-lost wt-young wt-hidden", got)
	}
	e.forgetWorktree(wt("young"))
	if n := len(e.worktreesMade()); n != 3 {
		t.Errorf("kept on purpose: %d left on the list, want 3", n)
	}
}

func TestSweepKeepsCheckoutsThroughResume(t *testing.T) {
	ownWorktrunk(t)
	repo, wt := ghRepo(t)
	rextest.NoRex(t)
	t.Setenv("XDG_STATE_HOME", t.TempDir()+"/")
	e := Load()
	dir := e.StateDir
	for _, d := range []string{e.LostDir, dir + "/new/rex-a_1", dir + "/new/rex-b_2"} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-2 * time.Hour).Unix()
	ws := []madeWorktree{{wt, repo, old}}
	for _, name := range []string{"pending", "resuming", "adopted", "entered", "original", "linked"} {
		path := wt + "-" + name
		gitRun(t, repo, "worktree", "add", "-q", "-b", name, path)
		if err := os.Mkdir(path+"/src", 0o755); err != nil {
			t.Fatal(err)
		}
		ws = append(ws, madeWorktree{path, repo, old})
	}
	e.editWorktrees(func([]madeWorktree) []madeWorktree { return ws })
	if err := os.Symlink(wt+"-linked/src", dir+"/link"); err != nil {
		t.Fatal(err)
	}
	for f, record := range map[string]any{
		dir + "/rex-c_4.thread":          store.Thread{Worktree: dir + "/link"},
		dir + "/new/rex-a_1/state.json":  agent.Record{StartCwd: wt + "-resuming/src"},
		dir + "/new/rex-a_1/thread.json": store.Thread{Worktree: wt + "-pending"},
		dir + "/rex-c_3.thread":          store.Thread{Worktree: wt + "-adopted/src"},
		e.LostDir + "/rex-a_thread-4.json": store.Lost{
			Thread: store.Thread{Worktree: wt + "-original"},
			State:  agent.Record{StartCwd: wt + "-entered/src"}, Held: 1,
		},
	} {
		if err := store.Write(f, record); err != nil {
			t.Fatal(err)
		}
	}
	removed, _ := e.SweepWorktrees(io.Discard)
	if len(removed) != 1 || removed[0] != wt || files.Exists(wt) {
		t.Errorf("removed %q, want only the unused sibling %s", removed, wt)
	}
	for _, w := range ws[1:] {
		if !files.Exists(w.dir) {
			t.Errorf("removed a thread's checkout %s", w.dir)
		}
	}
}

func TestRemovalWaitsForReadableThreadRecords(t *testing.T) {
	ownWorktrunk(t)
	repo, wt := ghRepo(t)
	dir := t.TempDir()
	e := &Env{&session.Env{StateDir: dir, LostDir: dir + "/lost"}}
	if err := os.MkdirAll(dir+"/new/rex-a_1", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir+"/new/rex-a_1/thread.json", []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := e.removeWorktree(wt, repo, 0, io.Discard); err == nil || !files.Exists(wt) {
		t.Errorf("did not retain checkout with unreadable records: %v", err)
	}
}

// While a thread's record cannot be read its checkout stays. One whose
// state alone cannot is lost, its checkout still its own.
func TestGCDefersRemovalOnUnreadableRecords(t *testing.T) {
	ownWorktrunk(t)
	rextest.Server(t, rex.Bin())
	for _, name := range []string{"rex-gone_1.thread", "rex-gone_1.json", "lost/rex-gone_thread-1.json"} {
		t.Run(name, func(t *testing.T) {
			repo, wt := ghRepo(t)
			dir := t.TempDir()
			e := &Env{&session.Env{StateDir: dir, LostDir: dir + "/lost", SockDir: dir + "/sock"}}
			f := dir + "/" + name
			if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
				t.Fatal(err)
			}
			old := time.Now().Add(-40 * 24 * time.Hour)
			e.editWorktrees(func([]madeWorktree) []madeWorktree {
				return []madeWorktree{{wt, repo, old.Unix()}}
			})
			if name == "rex-gone_1.json" {
				if err := store.Write(dir+"/rex-gone_1.thread", store.Thread{Worktree: wt}); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(f, []byte("{"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(f, old, old); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(filepath.Dir(f), old, old); err != nil {
				t.Fatal(err)
			}
			e.Sweep()
			if !files.Exists(wt) {
				t.Error("GC removed the checkout")
			}
			if name == "rex-gone_1.json" {
				if rows := e.LostRows(); len(rows) != 1 || rows[0].Dir != wt {
					t.Errorf("lost threads: %+v, want the one in %s", rows, wt)
				}
			} else if !files.Exists(f) {
				t.Error("GC removed the record")
			}
		})
	}
}

// sweepable is a repository, set up by setup, with a worktree made two hours
// ago whose one commit is merged; both as in runs git.
func sweepable(t *testing.T, setup func(in func(dir string, args ...string), repo string)) (e *Env, repo, wt string, in func(dir string, args ...string)) {
	t.Helper()
	ownWorktrunk(t)
	rextest.NoRex(t)
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	repo, wt = dir+"/repo", dir+"/wt-done"
	in = func(dir string, args ...string) {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", dir, "-c", "user.email=t@e", "-c", "user.name=t", "-c", "protocol.file.allow=always"}, args...)...)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	in(dir, "init", "-q", "-b", "main", repo)
	setup(in, repo)
	in(repo, "add", "-A")
	in(repo, "commit", "-q", "--allow-empty", "-m", "init")
	in(repo, "worktree", "add", "-q", "-b", "done", wt)
	e = &Env{&session.Env{StateDir: dir + "/state", LostDir: dir + "/state/lost"}}
	e.editWorktrees(func([]madeWorktree) []madeWorktree {
		return []madeWorktree{{wt, repo, time.Now().Add(-2 * time.Hour).Unix()}}
	})
	return e, repo, wt, in
}

func put(t *testing.T, f, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

// What git does not have of a worktree, and does not say, is kept aside as
// it goes: ignored files and folders whole (a clone in one, its commits
// too), and edits git was told not to look for. Only folders a tool makes
// again are not, but for a repository in one.
func TestSweepKeepsWhatGitDoesNotHave(t *testing.T) {
	e, _, wt, in := sweepable(t, func(_ func(string, ...string), repo string) {
		put(t, repo+"/.gitignore", ".env\n/notes/\n/data/\n/site/*/\nnode_modules/\n.venv/\n.DS_Store\n")
		for _, f := range []string{"skipped.yml", "assumed.yml", "gone.yml", "same.yml"} {
			put(t, repo+"/"+f, "a: 1\n")
		}
		put(t, repo+"/packages/a/index.js", "x\n")
		put(t, repo+"/build/make.sh", "x\n")
	})
	want := map[string]string{
		".venv/src/greet/.git/HEAD": "ref: refs/heads/edited\n",
		".env":                      "TOKEN=x\n",
		"build/.env":                "TOKEN=y\n",
		"dist/.env":                 "TOKEN=z\n", // git has nothing in it, and does not ignore it
		"target/.gitignore":         "*\n",       // ignores itself: yours or a tool's, git does not say
		"target/plan.md":            "mine\n",
		"site/dist/.git/HEAD":       "ref: refs/heads/pages\n",
		"notes/deep/plan.md":        "a day of notes\n",
		"data/clone/work.txt":       "never pushed\n",
		"data/clone/.git/HEAD":      "ref: refs/heads/mine\n",
		"skipped.yml":               "a: 2 # mine\n",
		"assumed.yml":               "a: 3 # mine\n",
	}
	put(t, wt+"/data/clone/README", "x\n")
	in(wt+"/data/clone", "init", "-q", "-b", "mine")
	put(t, wt+"/.venv/src/greet/greet.py", "x\n")
	in(wt+"/.venv/src/greet", "init", "-q", "-b", "edited")
	put(t, wt+"/site/dist/index.html", "x\n")
	in(wt+"/site/dist", "init", "-q", "-b", "pages")
	in(wt, "update-index", "--skip-worktree", "skipped.yml", "gone.yml")
	in(wt, "update-index", "--assume-unchanged", "assumed.yml")
	os.Remove(wt + "/gone.yml")
	for f, s := range want {
		put(t, wt+"/"+f, s)
	}
	if err := os.Symlink("plan.md", wt+"/notes/deep/link"); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"node_modules/pkg.js", "packages/a/node_modules/pkg.js", "packages/gone/node_modules/pkg.js", ".DS_Store", "site/build/x.js", ".venv/lib/x.py"} {
		put(t, wt+"/"+f, "made again\n")
	}
	var out strings.Builder
	if removed, _ := e.SweepWorktrees(&out); len(removed) != 1 || files.Exists(wt) {
		t.Fatalf("the worktree stays: %s", out.String())
	}
	trash, _ := filepath.Glob(e.StateDir + "/trash/*")
	if len(trash) != 1 {
		t.Fatalf("%d backups, want 1", len(trash))
	}
	for f, s := range want {
		if b, err := os.ReadFile(trash[0] + "/" + f); err != nil || string(b) != s {
			t.Errorf("%s: kept %q (%v), want %q", f, b, err, s)
		}
	}
	if l, err := os.Readlink(trash[0] + "/notes/deep/link"); err != nil || l != "plan.md" {
		t.Errorf("a link is kept as %q (%v)", l, err)
	}
	for _, f := range []string{"node_modules", "packages", "site/build", ".DS_Store", "same.yml", "build/make.sh", ".venv/lib"} {
		if files.Exists(trash[0] + "/" + f) {
			t.Errorf("%s is kept", f)
		}
	}
}

// Work that goes with a worktree, though git status has nothing to say of
// it, keeps the worktree: the commits of a repository in it (a submodule's,
// or one made in a folder of its own), and what a rebase set aside.
func TestSweepKeepsWorkStatusPassesOver(t *testing.T) {
	for _, c := range []struct {
		what string
		do   func(in func(string, ...string), wt string)
		want string // why it stays
	}{
		{"never fetched", func(func(string, ...string), string) {}, ""},
		{"with a commit of its own", func(in func(string, ...string), wt string) {
			in(wt, "submodule", "update", "--init", "-q")
			in(wt+"/sub", "commit", "-q", "--allow-empty", "-m", "never pushed")
			in(wt, "commit", "-q", "-am", "point at it")
		}, "it has another repository in it"},
		{"emptied since", func(in func(string, ...string), wt string) {
			in(wt, "submodule", "update", "--init", "-q")
			in(wt, "submodule", "deinit", "-q", "-f", "sub")
		}, "it has another repository in it"},
		{"cloned by hand", func(in func(string, ...string), wt string) {
			in(wt, "clone", "-q", "../sub", "sub")
		}, "it has another repository in it"},
		{"a repository made in a folder of its own", func(in func(string, ...string), wt string) {
			in(wt+"/own/folder", "init", "-q")
			in(wt+"/own/folder", "commit", "-q", "--allow-empty", "-m", "never pushed")
		}, "it has another repository in it"},
		{"a rebase that set edits aside", func(in func(string, ...string), wt string) {
			put(t, wt+"/own/folder/file", "edited\n")
			in(wt, "-c", "sequence.editor=echo break >", "rebase", "-q", "-i", "--autostash", "HEAD")
		}, "its rebase is not finished"},
		{"a merge that set edits aside", func(in func(string, ...string), wt string) {
			in(wt, "commit", "-q", "--allow-empty", "-m", "ours")
			in(wt, "branch", "theirs", "HEAD~")
			in(wt, "switch", "-q", "theirs")
			in(wt, "commit", "-q", "--allow-empty", "-m", "theirs")
			in(wt, "switch", "-q", "done")
			put(t, wt+"/own/folder/file", "edited\n")
			in(wt, "merge", "-q", "--autostash", "--no-commit", "theirs")
		}, "its merge is not finished"},
		{"a bisect", func(in func(string, ...string), wt string) { in(wt, "bisect", "start") }, "its bisect is not finished"},
		{"a folder git cannot read", func(_ func(string, ...string), wt string) {
			put(t, wt+"/data/rows", "x\n")
			if err := os.Chmod(wt+"/data", 0); err != nil {
				t.Fatal(err)
			}
		}, "git status: warning: could not open directory 'data/': Permission denied"},
	} {
		t.Run(c.what, func(t *testing.T) {
			e, repo, wt, in := sweepable(t, func(in func(string, ...string), repo string) {
				sub := filepath.Dir(repo) + "/sub"
				in(filepath.Dir(repo), "init", "-q", "-b", "main", sub)
				in(sub, "commit", "-q", "--allow-empty", "-m", "init")
				in(repo, "submodule", "add", "-q", sub, "sub")
				put(t, repo+"/own/folder/file", "x\n")
				if err := os.Symlink("..", repo+"/own/link"); err != nil { // to a repository, not one in it
					t.Fatal(err)
				}
			})
			t.Cleanup(func() { _ = os.Chmod(wt+"/data", 0o700) }) // so the folder git cannot read can go
			c.do(in, wt)
			in(repo, "merge", "-q", "done")
			if why := e.worktreeRemovable(wt); why != c.want {
				t.Errorf("why it stays: %q, want %q", why, c.want)
			}
			var out strings.Builder
			e.SweepWorktrees(&out)
			if files.Exists(wt) != (c.want != "") {
				t.Errorf("the worktree is there: %v; %s", files.Exists(wt), out.String())
			}
		})
	}
}

// A worktree's commits are merged when its remote's default branch has them,
// as the board says it (mergedInto): also where git has no HEAD for the
// remote (one added by hand), and where the remote is not called origin.
func TestMergedAsTheBoardSays(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	for _, c := range []struct {
		what   string
		remote []string // what git is told of the remote
		def    string   // its default branch
	}{
		{"its HEAD known", nil, "origin/main"},
		{"its HEAD unknown", []string{"remote", "set-head", "origin", "--delete"}, "origin/main"},
		{"not called origin", []string{"remote", "rename", "origin", "mine"}, "mine/main"},
	} {
		t.Run(c.what, func(t *testing.T) {
			repo, wt := ghRepo(t)
			if c.remote != nil {
				gitRun(t, repo, c.remote...)
			}
			gitRun(t, wt, "commit", "-q", "--allow-empty", "-m", "feat")
			if why := unmergedOrDirty(wt); why != "its commits are neither merged nor pushed" {
				t.Errorf("a commit not on %s: %q", c.def, why)
			}
			gitRun(t, wt, "update-ref", "refs/remotes/"+c.def, "HEAD")
			if into := newPRMemo().mergedInto(wt, "feat"); into != c.def {
				t.Errorf("the board: merged into %q, want %s", into, c.def)
			}
			if why := unmergedOrDirty(wt); why != "" {
				t.Errorf("its commit on %s: %q", c.def, why)
			}
		})
	}
}

// Your own branch called origin/main is not the remote's, and the branch a
// worktree is on is not merged into itself.
func TestMergedIntoAnotherBranchOnly(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	repo, wt := ghRepo(t)
	gitRun(t, wt, "commit", "-q", "--allow-empty", "-m", "feat")
	gitRun(t, repo, "branch", "origin/main", "feat")
	if why := unmergedOrDirty(wt); why == "" {
		t.Error("in a branch of yours called origin/main: may go")
	}
	if into := newPRMemo().mergedInto(wt, "feat"); into != "" {
		t.Errorf("in a branch of yours called origin/main: the board says merged into %s", into)
	}
	gitRun(t, wt, "switch", "-q", "-c", "master")
	if why := unmergedOrDirty(wt); why == "" {
		t.Error("on master, a commit of its own: may go")
	}
}

// A worktree may go once its commits are on its upstream, to the last one;
// never one you locked, nor the main checkout.
func TestPushedMayGo(t *testing.T) {
	repo, wt := ghRepo(t)
	stays := func(what, dir, want string) {
		t.Helper()
		if why := unmergedOrDirty(dir); why != want {
			t.Errorf("%s: stays as %q, want %q", what, why, want)
		}
	}
	gitRun(t, wt, "commit", "-q", "--allow-empty", "-m", "one")
	gitRun(t, wt, "update-ref", "refs/remotes/origin/feat", "HEAD")
	gitRun(t, wt, "branch", "-q", "--set-upstream-to=origin/feat")
	stays("pushed", wt, "")
	gitRun(t, wt, "commit", "-q", "--allow-empty", "-m", "two")
	stays("a commit since", wt, "1 commit not pushed to origin/feat")
	gitRun(t, repo, "worktree", "lock", wt)
	stays("locked", wt, "it is locked")
	stays("the main checkout", repo, "it is the main checkout")
}

func removableWithIgnoredFile(t *testing.T, e *Env) string {
	t.Helper()
	ownWorktrunk(t)
	repo, wt := ghRepo(t)
	for f, content := range map[string]string{repo + "/.git/info/exclude": "local.txt\n", wt + "/local.txt": "only copy"} {
		if err := os.WriteFile(f, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	e.editWorktrees(func([]madeWorktree) []madeWorktree {
		return []madeWorktree{{wt, repo, time.Now().Add(-2 * time.Hour).Unix()}}
	})
	return wt
}

func lateRemovalFailure(t *testing.T, e *Env) string {
	t.Helper()
	wt := removableWithIgnoredFile(t, e)
	worktrunk, err := exec.LookPath("wt")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.WriteFile(bin+"/wt", []byte("#!/bin/sh\n\"$REAL_WT\" \"$@\" && exit 17\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REAL_WT", worktrunk)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	return wt
}

func TestBootReportsBackup(t *testing.T) {
	rextest.Need(t, rex.Bin())
	for _, tc := range []struct {
		name    string
		prepare func(*testing.T, *Env) string
		status  string
	}{
		{"success", removableWithIgnoredFile, "removed 1 old worktree"},
		{"late failure", lateRemovalFailure, "wt remove failed (see hook.log)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, _, _, _ := threadToClose(t)
			t.Setenv("HOME", filepath.Dir(e.StateDir))
			wt := tc.prepare(t, e)
			e.Boot(strings.TrimPrefix(os.Getenv("REX_SERVER"), "unix://"))
			backups, err := os.ReadDir(e.StateDir + "/trash")
			if err != nil || len(backups) != 1 {
				t.Fatalf("expected one backup: %v, %v", backups, err)
			}
			report, err := os.ReadFile(e.StateDir + "/hook.log")
			if err != nil || !strings.Contains(string(report), "~/state/trash/"+backups[0].Name()) {
				t.Errorf("missing full recovery path in startup log: %q, %v", report, err)
			}
			msg := messages(t, e.RexID)
			if files.Exists(wt) || !strings.Contains(msg, tc.status) {
				t.Errorf("checkout remains %v, status %q", files.Exists(wt), msg)
			}
		})
	}
}

func TestBootNamesTheBackupDirectoryWhenLoggingFails(t *testing.T) {
	e, _, _, _ := threadToClose(t)
	t.Setenv("HOME", filepath.Dir(e.StateDir))
	wt := lateRemovalFailure(t, e)
	if err := os.Mkdir(e.StateDir+"/hook.log", 0o755); err != nil {
		t.Fatal(err)
	}
	e.Boot(strings.TrimPrefix(os.Getenv("REX_SERVER"), "unix://"))
	msg := messages(t, e.RexID)
	if files.Exists(wt) || strings.Contains(msg, "hook.log") || !strings.Contains(msg, "~/state/trash") {
		t.Errorf("checkout remains %v, status %q", files.Exists(wt), msg)
	}
}

func TestSweepKeepsBackupAfterLateFailure(t *testing.T) {
	dir := t.TempDir()
	e := &Env{&session.Env{StateDir: dir, LostDir: dir + "/lost"}}
	wt := lateRemovalFailure(t, e)
	var out strings.Builder
	if removed, _ := e.SweepWorktrees(&out); len(removed) != 0 || files.Exists(wt) {
		t.Fatalf("expected a failed command after deletion, reported %q, output %q", removed, out.String())
	}
	backups, err := os.ReadDir(dir + "/trash")
	if err != nil || len(backups) != 1 {
		t.Fatalf("lost the backup after deletion: %v, %v", backups, err)
	}
	kept := filepath.Join(dir, "trash", backups[0].Name())
	if b, err := os.ReadFile(kept + "/local.txt"); err != nil || string(b) != "only copy" {
		t.Errorf("backup contents %q, %v", b, err)
	}
	if !strings.Contains(out.String(), kept) || !strings.Contains(out.String(), "exit status 17") {
		t.Errorf("missing recovery path or command error in %q", out.String())
	}
}

// A worktree Worktrunk will not remove (a hook of yours that fails) is
// tried, and copied, once: it is off the list from then on.
func TestSweepTriesAFailedRemovalOnce(t *testing.T) {
	dir := t.TempDir()
	e := &Env{&session.Env{StateDir: dir, LostDir: dir + "/lost"}}
	wt := removableWithIgnoredFile(t, e)
	bin := t.TempDir()
	if err := os.WriteFile(bin+"/wt", []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	var out strings.Builder
	if _, recoveries := e.SweepWorktrees(&out); len(recoveries) != 1 || !files.Exists(wt) {
		t.Fatalf("recoveries %q, want one; %s", recoveries, out.String())
	}
	e.SweepWorktrees(&out)
	if backups, _ := os.ReadDir(dir + "/trash"); len(backups) != 1 {
		t.Errorf("%d backups after another sweep, want 1", len(backups))
	}
}

func TestIgnoredFilesSurviveAnotherBackup(t *testing.T) {
	dir := t.TempDir()
	e := &Env{&session.Env{StateDir: dir}}
	backups := map[string]string{}
	for _, value := range []string{"one", "two"} {
		wt := filepath.Join(t.TempDir(), "repo.feature")
		if out, err := exec.Command("git", "init", "-q", wt).CombinedOutput(); err != nil {
			t.Fatalf("git init: %v\n%s", err, out)
		}
		if err := os.WriteFile(wt+"/.git/info/exclude", []byte(".env\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(wt+"/.env", []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
		kept, err := e.keepIgnored(wt)
		if err != nil {
			t.Fatal(err)
		}
		backups[value] = kept
	}
	for value, kept := range backups {
		if b, err := os.ReadFile(kept + "/.env"); err != nil || string(b) != value {
			t.Errorf("backup of %q contains %q (%v)", value, b, err)
		}
	}
}

// A thread's worktree is Worktrunk's: made where Worktrunk puts one, from
// its base, and found again, not made, for a branch that has one.
func TestThreadWorktree(t *testing.T) {
	ownWorktrunk(t)
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	repo := dir + "/repo"
	for _, args := range [][]string{
		{"init", "-q", "-b", "main", repo},
		{"-C", repo, "-c", "user.email=t@e", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "init"},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	for _, want := range []bool{true, false} {
		got, made, _, ok := threadWorktree(repo, "feat-x", "main", repo, "")
		if !ok || got != dir+"/repo.feat-x" || made != want || !files.Exists(got+"/.git") {
			t.Errorf("worktree %q, made %v, ok %v: want %s/repo.feat-x, made %v", got, made, ok, dir, want)
		}
	}
}

// ownWorktrunk has Worktrunk read a configuration of the test's own, so
// none of yours (its paths, its hooks) runs.
func ownWorktrunk(t *testing.T) {
	d := t.TempDir()
	t.Setenv("WORKTRUNK_CONFIG_PATH", d+"/config.toml")
	t.Setenv("WORKTRUNK_APPROVALS_PATH", d+"/approvals.toml")
	t.Setenv("XDG_CONFIG_HOME", d)
}

func TestSweepChecksLivePanesOutsideWeaver(t *testing.T) {
	e, p, wt := closeCase(t)
	e.Forget(e.StateFile(p), "")
	e.editWorktrees(func(ws []madeWorktree) []madeWorktree {
		ws[0].at = time.Now().Add(-2 * time.Hour).Unix()
		return ws
	})
	_, active, _, err := e.Mux().OpenSession("demo/active", mux.NewWindow{
		Spawn: mux.Spawn{Argv: []string{"/bin/sleep", "60"}, Dir: wt}, Background: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	outside := &Env{&session.Env{StateDir: e.StateDir, LostDir: e.LostDir}}
	outside.SweepWorktrees(io.Discard)
	if !files.Exists(wt) {
		t.Fatal("sweep removed a live pane's checkout")
	}
	if err := e.Mux().CloseSession(active); err != nil {
		t.Fatal(err)
	}
	t.Run("offline", func(t *testing.T) {
		rex.Close()
		rextest.NoRex(t)
		outside.SweepWorktrees(io.Discard)
		if !files.Exists(wt) {
			t.Fatal("sweep removed a checkout without reaching Rex")
		}
	})
	outside.SweepWorktrees(io.Discard)
	if files.Exists(wt) {
		t.Fatal("sweep kept an unused checkout after Rex answered")
	}
}

// What uses a worktree, as close and the sweep both ask: a thread of any
// session working there, a lost one, but not the thread being closed.
func TestWorktreeUsers(t *testing.T) {
	dir := t.TempDir()
	e := &Env{&session.Env{StateDir: dir, LostDir: dir + "/lost", SKey: "rex-a"}}
	w := dir + "/wt"
	if err := os.Mkdir(w, 0o755); err != nil {
		t.Fatal(err)
	}
	put := func(f string, v any) {
		t.Helper()
		b, _ := json.Marshal(v)
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put(dir+"/rex-a_4.thread", store.Thread{Num: 1, Worktree: w})
	put(dir+"/rex-b_9.thread", store.Thread{Num: 3, Worktree: w})
	put(dir+"/rex-a_5.thread", store.Thread{Num: 2, Worktree: dir + "/other"})
	put(e.LostDir+"/rex-a_s.json", store.Lost{Thread: store.Thread{Num: 7, Worktree: w}})
	users, err := e.worktreeUsers(w, "4")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(users, ", "); got != "thread 03, lost thread 07" {
		t.Errorf("users: %q", got)
	}
	// Thread 2 works in another worktree than its own, which it names in
	// another case.
	here := agent.Record{Pid: json.Number(strconv.Itoa(os.Getpid())), State: agent.StateWorking, Root: dir + "/ELSEWHERE"}
	put(dir+"/rex-a_5.json", here)
	if err := os.Mkdir(dir+"/elsewhere", 0o755); err != nil {
		t.Fatal(err)
	}
	if users, err := e.worktreeUsers(dir + "/elsewhere"); err != nil || len(users) != 1 {
		t.Errorf("users where thread 2 works: %q (%v)", users, err)
	}
	if users, err := e.worktreeUsers(dir+"/elsewhere", "5"); err != nil || len(users) != 0 {
		t.Errorf("users but for thread 2: %q (%v)", users, err)
	}
}

// A program weaver knows nothing of keeps the worktree it runs in, and one
// that a thread being started may be about to have stays too.
func TestSweepKeepsWhatIsInUse(t *testing.T) {
	e, _, wt, _ := sweepable(t, func(func(string, ...string), string) {})
	server := exec.Command("/bin/sleep", "60")
	server.Dir = wt
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	if why := programsIn(wt, 0); why != fmt.Sprintf("sleep (pid %d) in it", server.Process.Pid) {
		t.Errorf("a server runs there: %q", why)
	}
	if removed, _ := e.SweepWorktrees(io.Discard); len(removed) != 0 {
		t.Fatal("removed with a server in it")
	}
	_ = server.Process.Kill()
	_ = server.Wait()
	release, err := e.starting()
	if err != nil {
		t.Fatal(err)
	}
	if removed, _ := e.SweepWorktrees(io.Discard); len(removed) != 0 {
		t.Fatal("removed while a thread was starting")
	}
	release()
	if removed, _ := e.SweepWorktrees(io.Discard); len(removed) != 1 {
		t.Error("stays once nothing uses it")
	}
}
