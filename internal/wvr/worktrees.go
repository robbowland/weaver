package wvr

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/robbowland/weaver/internal/cli"
	"github.com/robbowland/weaver/internal/files"
	"github.com/robbowland/weaver/internal/git"
	"github.com/robbowland/weaver/internal/mux"
	"github.com/robbowland/weaver/internal/rex"
	"github.com/robbowland/weaver/internal/session"
	"github.com/robbowland/weaver/internal/store"
)

// The worktrees weaver made for threads, kept in $STATE_DIR/worktrees (a
// line each: the worktree, its repository, when) until they go, or until
// you keep one on purpose (close's "keep"). As the session starts and on
// `wvr gc`, one no thread (open or lost) and no pane is using goes once
// nothing in it would be lost (worktreeRemovable: clean, and its commits
// merged or pushed), its branch kept: so the worktrees of threads closed
// before their work had landed, forgotten, or lost for good do not pile up.

func (e *Env) worktreesFile() string { return e.StateDir + "/worktrees" }

// madeWorktree is a worktree weaver made, as its line says.
type madeWorktree struct {
	dir, repo string
	at        int64
}

// worktreesMade reads the list, as is.
func (e *Env) worktreesMade() []madeWorktree {
	b, _ := os.ReadFile(e.worktreesFile())
	var ws []madeWorktree
	for l := range strings.SplitSeq(string(b), "\n") {
		f := strings.Split(l, "\t")
		if len(f) != 3 || f[0] == "" {
			continue
		}
		at, _ := strconv.ParseInt(f[2], 10, 64)
		ws = append(ws, madeWorktree{f[0], f[1], at})
	}
	return ws
}

// editWorktrees changes the list (under its lock) as edit says.
func (e *Env) editWorktrees(edit func([]madeWorktree) []madeWorktree) {
	f := e.worktreesFile()
	bestEffort(os.MkdirAll(e.StateDir, 0o755))
	defer store.Lock(f)()
	var b strings.Builder
	for _, w := range edit(e.worktreesMade()) {
		fmt.Fprintf(&b, "%s\t%s\t%d\n", w.dir, w.repo, w.at)
	}
	bestEffort(files.WriteAtomic(f, []byte(b.String())))
}

// noteWorktree adds a worktree weaver made for a thread.
func (e *Env) noteWorktree(dir, repo string) {
	e.editWorktrees(func(ws []madeWorktree) []madeWorktree {
		return append(dropDir(ws, dir), madeWorktree{dir, repo, time.Now().Unix()})
	})
}

// forgetWorktree takes dir off the list: removed, or yours to keep.
func (e *Env) forgetWorktree(dir string) {
	e.editWorktrees(func(ws []madeWorktree) []madeWorktree { return dropDir(ws, dir) })
}

func hasDir(ws []madeWorktree, dir string) bool {
	for _, w := range ws {
		if w.dir == dir {
			return true
		}
	}
	return false
}

// keptSays is where a removed worktree's ignored files went, for what says
// it was removed; "" for none.
func keptSays(kept string) string {
	if kept == "" {
		return ""
	}
	return "; its ignored files kept in " + tildify(kept)
}

func dropDir(ws []madeWorktree, dir string) []madeWorktree {
	var out []madeWorktree
	for _, w := range ws {
		if w.dir != dir {
			out = append(out, w)
		}
	}
	return out
}

// worktreeRemovable: may worktree dir be removed? Only a linked worktree,
// not locked, with nothing uncommitted or untracked, whose HEAD is merged
// into the default branch or pushed to its upstream. Why not.
func (e *Env) worktreeRemovable(dir string, except ...mux.PaneID) string {
	if why := unmergedOrDirty(dir); why != "" {
		return why
	}
	users, err := e.worktreeUsers(dir, except...)
	if err != nil {
		return "cannot check worktree use: " + err.Error()
	}
	if len(users) > 0 {
		return strings.Join(users, ", ") + " in it"
	}
	return ""
}

func unmergedOrDirty(dir string) string {
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return "it is gone"
	}
	gd, ok1 := git.Line(dir, "rev-parse", "--path-format=absolute", "--git-dir")
	cd, ok2 := git.Line(dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if !ok1 || !ok2 {
		return "it is not a git worktree"
	}
	if gd == cd {
		return "it is the main checkout"
	}
	if files.Exists(gd + "/locked") {
		return "it is locked"
	}
	// Untracked files however status is set to show them (ignored ones
	// are kept aside as it goes: removeWorktree).
	out, err := exec.Command("git", "-C", dir, "status", "--porcelain", "--untracked-files=all").Output()
	if err != nil {
		return "git status failed"
	}
	if n := strings.Count(string(out), "\n"); n > 0 {
		return strconv.Itoa(n) + " uncommitted file" + plural(n)
	}
	for _, ref := range []string{"origin/HEAD", "upstream/HEAD", "main", "master"} {
		if !git.OK(dir, "rev-parse", "--verify", "--quiet", ref+"^{commit}") {
			continue
		}
		if git.OK(dir, "merge-base", "--is-ancestor", "HEAD", ref) {
			return ""
		}
	}
	if up, ok := git.Line(dir, "rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{u}"); ok {
		ahead, _ := git.Line(dir, "rev-list", "--count", "@{u}..HEAD")
		if ahead == "0" {
			return ""
		}
		n, _ := cli.Atoi(ahead)
		if ahead == "" {
			ahead, n = "its", 2
		}
		return ahead + " commit" + plural(n) + " not pushed to " + up
	}
	return "its commits are neither merged nor pushed"
}

// removeWorktree removes worktree dir of repo, its branch kept, by
// Worktrunk (its hooks run). Its ignored files,
// which would go with it, are kept first (keepIgnored): where, "" for none.
// What they print goes to out.
func (e *Env) removeWorktree(dir, repo string, out io.Writer) (string, error) {
	if why := e.worktreeRemovable(dir); why != "" {
		return "", fmt.Errorf("kept %s: %s", tildify(dir), why)
	}
	if repo == "" {
		repo = dir
	}
	kept, err := e.keepIgnored(dir)
	if err != nil {
		return "", fmt.Errorf("could not keep its ignored files: %w", err)
	}
	c := exec.Command("wt", "-C", repo, "remove", "--no-delete-branch", "--foreground", dir)
	c.Stdout, c.Stderr = out, out
	if err := c.Run(); err != nil {
		if kept != "" {
			os.RemoveAll(kept)
		}
		return "", err
	}
	return kept, nil
}

// keepIgnored copies worktree dir's ignored files (an .env, local
// settings: git does not have them, and a worktree removed takes them) to
// $STATE_DIR/trash/<name>-<when>-<suffix>/, kept a month; not whole ignored
// directories, which a build makes again (node_modules/, .venv/), nor
// Finder's .DS_Store. Where, "" when there were none.
func (e *Env) keepIgnored(dir string) (string, error) {
	out, err := exec.Command("git", "-C", dir, "status", "--porcelain", "-z", "--untracked-files=all", "--ignored=matching").Output()
	if err != nil {
		return "", err
	}
	var fs []string
	for l := range strings.SplitSeq(string(out), "\x00") {
		if p, ok := strings.CutPrefix(l, "!! "); ok && !strings.HasSuffix(p, "/") && filepath.Base(p) != ".DS_Store" {
			fs = append(fs, p)
		}
	}
	if len(fs) == 0 {
		return "", nil
	}
	trash := filepath.Join(e.StateDir, "trash")
	if err := os.MkdirAll(trash, 0o700); err != nil {
		return "", err
	}
	to, err := os.MkdirTemp(trash, filepath.Base(dir)+"-"+time.Now().Format("20060102-150405")+"-*")
	if err != nil {
		return "", err
	}
	for _, f := range fs {
		if err := copyFile(filepath.Join(dir, f), filepath.Join(to, f)); err != nil {
			os.RemoveAll(to)
			return "", err
		}
	}
	return to, nil
}

// copyFile copies regular file from to to (its directories made), with its
// mode; a link as a link.
func copyFile(from, to string) error {
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	st, err := os.Lstat(from)
	if err != nil {
		return err
	}
	if st.Mode()&os.ModeSymlink != 0 {
		l, err := os.Readlink(from)
		if err != nil {
			return err
		}
		return os.Symlink(l, to)
	}
	b, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	return os.WriteFile(to, b, st.Mode().Perm())
}

// A checkout stays in use while its thread closes or waits to be resumed.
type worktreeThread struct {
	thread store.Thread
	file   string
	lost   bool
}

func (e *Env) worktreeThreads() ([]worktreeThread, error) {
	var threads []worktreeThread
	open, err := os.ReadDir(e.StateDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, d := range open {
		if ext := filepath.Ext(d.Name()); ext != ".thread" && ext != ".closing" {
			continue
		}
		f := filepath.Join(e.StateDir, d.Name())
		th, err := store.ReadThread(f)
		if err != nil {
			return nil, err
		}
		threads = append(threads, worktreeThread{thread: th, file: f})
	}
	lost, err := os.ReadDir(e.LostDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, d := range lost {
		if filepath.Ext(d.Name()) != ".json" {
			continue
		}
		f := filepath.Join(e.LostDir, d.Name())
		l, err := store.ReadLost(f)
		if err != nil {
			return nil, err
		}
		threads = append(threads, worktreeThread{thread: l.Thread, lost: true})
	}
	return threads, nil
}

// Only the close card excludes panes. Removal checks again with no exclusions.
func (e *Env) worktreeUsers(dir string, except ...mux.PaneID) ([]string, error) {
	threads, err := e.worktreeThreads()
	if err != nil {
		return nil, err
	}
	var us []string
	for _, t := range threads {
		if t.thread.Worktree != dir {
			continue
		}
		if t.lost {
			us = append(us, fmt.Sprintf("lost thread %02d", t.thread.Num))
		} else if session.KeyOfFile(t.file) != e.SKey || !slices.Contains(except, session.PaneOfFile(t.file)) {
			us = append(us, fmt.Sprintf("thread %02d", t.thread.Num))
		}
	}
	ps, err := rex.WeaverPanes(e.RexDir())
	if err != nil {
		return nil, err
	}
	for _, p := range ps {
		if p.Exited || slices.Contains(except, p.ID) {
			continue
		}
		if p.Cwd == "" {
			return nil, fmt.Errorf("unknown directory for pane %s", p.ID)
		}
		if p.Cwd == dir || strings.HasPrefix(p.Cwd, dir+"/") {
			us = append(us, "pane "+string(p.ID))
		}
	}
	return us, nil
}

// SweepWorktrees removes the worktrees weaver made that nothing uses and
// nothing in would be lost (an hour after they were made, so as not to
// race a thread being opened), and says what it removed to out.
func (e *Env) SweepWorktrees(out io.Writer) []string {
	threads, err := e.worktreeThreads()
	if err != nil {
		return nil
	}
	ws := e.worktreesMade()
	// Threads' worktrees from before the list (or from a lost list) join it.
	var missing []madeWorktree
	for _, record := range threads {
		t := record.thread
		if t.Worktree != "" && t.WorktreeCreated && !t.Here && !hasDir(ws, t.Worktree) && !hasDir(missing, t.Worktree) {
			missing = append(missing, madeWorktree{t.Worktree, t.Repo, time.Now().Unix()})
		}
	}
	if len(missing) > 0 {
		e.editWorktrees(func(ws []madeWorktree) []madeWorktree {
			for _, m := range missing {
				if !hasDir(ws, m.dir) {
					ws = append(ws, m)
				}
			}
			return ws
		})
		ws = e.worktreesMade()
	}
	var removed, gone []string
	for _, w := range ws {
		if !files.Exists(w.dir) {
			gone = append(gone, w.dir)
			continue
		}
		if time.Now().Unix()-w.at < 3600 {
			continue
		}
		if kept, err := e.removeWorktree(w.dir, w.repo, io.Discard); err == nil {
			removed = append(removed, w.dir)
			fmt.Fprintln(out, "weaver: removed "+tildify(w.dir)+" (its branch stays)"+keptSays(kept))
		}
	}
	if len(removed)+len(gone) > 0 {
		e.editWorktrees(func(ws []madeWorktree) []madeWorktree {
			for _, d := range append(removed, gone...) {
				ws = dropDir(ws, d)
			}
			return ws
		})
	}
	return removed
}
