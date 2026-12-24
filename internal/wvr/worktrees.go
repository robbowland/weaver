package wvr

import (
	"fmt"
	"io"
	"io/fs"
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
	"github.com/robbowland/weaver/internal/oneline"
	"github.com/robbowland/weaver/internal/process"
	"github.com/robbowland/weaver/internal/rex"
	"github.com/robbowland/weaver/internal/session"
	"github.com/robbowland/weaver/internal/store"
)

// The worktrees weaver made for threads, listed in $STATE_DIR/worktrees (a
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

// keptSays is where what git does not have of a removed worktree went, for
// what says it was removed; "" for none.
func keptSays(kept string) string {
	if kept == "" {
		return ""
	}
	return "; what git does not have of it, build folders aside, kept in " + tildify(kept)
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
// not locked, with no other repository in it (one git ignores is kept as it
// goes: keepIgnored), no rebase, merge or the like under way and nothing
// uncommitted or untracked, whose HEAD is merged into the default branch or pushed to its
// upstream. Why not.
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
	if has, err := hasRepository(dir, gd); err != nil {
		return "cannot check for a repository in it: " + err.Error()
	} else if has {
		return "it has another repository in it"
	}
	for _, op := range unfinished {
		if files.Exists(gd + "/" + op.file) {
			return "its " + op.what + " is not finished"
		}
	}
	// Untracked files however status is set to show them (ignored ones
	// are kept aside as it goes: removeWorktree).
	status := exec.Command("git", "-C", dir, "status", "--porcelain", "--untracked-files=all")
	var warned strings.Builder
	status.Stderr = &warned
	out, err := status.Output()
	if said, _, _ := strings.Cut(warned.String(), "\n"); said != "" {
		return "git status: " + oneline.Line(said) // a folder it cannot read, say, which is no error to it
	}
	if err != nil {
		return "git status failed"
	}
	if n := strings.Count(string(out), "\n"); n > 0 {
		return strconv.Itoa(n) + " uncommitted file" + plural(n)
	}
	// By their full names, as a branch or tag of yours can be called
	// origin/main, and never the branch dir is on, merged into itself.
	refs := git.RefFacts(dir, "")
	on, _ := git.Line(dir, "symbolic-ref", "--quiet", "HEAD")
	for _, into := range []string{
		"refs/remotes/" + refs.RemoteDefault(git.PreferredRemote(dir)), "refs/remotes/" + refs.RemoteDefault("upstream"),
		"refs/heads/main", "refs/heads/master",
	} {
		if into != on && git.OK(dir, "merge-base", "--is-ancestor", "HEAD", into) {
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

// unfinished are what git keeps in a worktree's own directory while an
// operation is under way there. It goes with the worktree, and holds the
// edits a rebase or a merge set aside (autostash), of which git status says
// nothing.
var unfinished = []struct{ file, what string }{
	{"rebase-merge", "rebase"}, {"rebase-apply", "rebase"}, {"MERGE_HEAD", "merge"}, {"MERGE_AUTOSTASH", "merge"},
	{"CHERRY_PICK_HEAD", "cherry-pick"}, {"REVERT_HEAD", "revert"}, {"sequencer", "cherry-pick or revert"}, {"BISECT_LOG", "bisect"},
}

// hasRepository: does worktree dir, its git directory gd, hold another
// repository? The commits in one go with the worktree, and git status says
// nothing of one where dir has files of its own, or of a submodule at the
// commit dir points at. Git keeps a submodule's in gd/modules (also one
// emptied since: deinit).
func hasRepository(dir, gd string) (bool, error) {
	if files.Exists(gd + "/modules") {
		return true, nil
	}
	out, err := exec.Command("git", "-C", dir, "ls-files", "-z").Output()
	if err != nil {
		return false, err
	}
	looked := map[string]bool{".": true} // dir itself, whose .git is its own
	for path := range strings.SplitSeq(string(out), "\x00") {
		for p := filepath.Clean(path); !looked[p]; p = filepath.Dir(p) {
			looked[p] = true
			folder, err := os.Lstat(filepath.Join(dir, p)) // not a link to one elsewhere
			if err == nil && folder.IsDir() && files.Exists(filepath.Join(dir, p, ".git")) {
				return true, nil
			}
		}
	}
	return false, nil
}

// starting holds a lock that the threads being started share, each from
// before it has its worktree until its record names it: nothing removes a
// worktree meanwhile.
func (e *Env) starting() (release func(), err error) {
	bestEffort(os.MkdirAll(e.StateDir, 0o755))
	return store.Share(e.StateDir+"/starting", time.Minute)
}

// programsIn says which programs run in worktree dir, as macOS lists them:
// ones weaver knows nothing of too, such as a conversation in the
// background, another terminal's shell or a server. It gives them wait to
// end. "" for none.
func programsIn(dir string, wait time.Duration) string {
	for end := time.Now().Add(wait); ; time.Sleep(200 * time.Millisecond) {
		programs, err := process.In(worktreeContains(dir))
		switch {
		case err != nil:
			return "cannot check the programs in it: " + err.Error()
		case len(programs) == 0:
			return ""
		case !time.Now().Before(end):
			return strings.Join(programs, ", ") + " in it"
		}
	}
}

// removeWorktree removes worktree dir of repo, its branch kept, by
// Worktrunk (its hooks run; what they print goes to out), once the programs
// in it have ended, which it gives them wait to. What git does not have,
// which would go with it, is kept first (keepIgnored): where, "" for none.
func (e *Env) removeWorktree(dir, repo string, wait time.Duration, out io.Writer) (string, error) {
	stays := func(why string) error { return fmt.Errorf("kept %s: %s", tildify(dir), why) }
	if why := e.worktreeRemovable(dir); why != "" {
		return "", stays(why)
	}
	if why := programsIn(dir, wait); why != "" {
		return "", stays(why)
	}
	if repo == "" {
		repo = dir
	}
	kept, err := e.keepIgnored(dir)
	if err != nil {
		return "", fmt.Errorf("could not keep what git does not have of it: %w", err)
	}
	// Look again, with no thread starting: the copy can take a while.
	why := "a thread is starting"
	if release, err := store.TryLock(e.StateDir+"/starting", 2*time.Second); err == nil {
		defer release()
		why = e.worktreeRemovable(dir)
	}
	if why == "" && kept != "" {
		why = programsIn(dir, 0)
	}
	if why != "" {
		if kept != "" {
			os.RemoveAll(kept)
		}
		return "", stays(why)
	}
	c := exec.Command("wt", "-C", repo, "remove", "--no-delete-branch", "--foreground", dir)
	c.Stdout, c.Stderr = out, out
	if err := c.Run(); err != nil {
		// Worktrunk may already have removed the checkout.
		return kept, fmt.Errorf("wt remove %s: %w%s", tildify(dir), err, keptSays(kept))
	}
	return kept, nil
}

// keepIgnored copies what git does not have of worktree dir, and does not
// say (unseenByGit), to $STATE_DIR/trash/<name>-<when>-<suffix>/, kept a
// month: a worktree removed takes it. Where, "" when there was none.
func (e *Env) keepIgnored(dir string) (string, error) {
	paths, err := unseenByGit(dir)
	if err != nil || len(paths) == 0 {
		return "", err
	}
	trash := filepath.Join(e.StateDir, "trash")
	if err := os.MkdirAll(trash, 0o700); err != nil {
		return "", err
	}
	to, err := os.MkdirTemp(trash, filepath.Base(dir)+"-"+time.Now().Format("20060102-150405")+"-*")
	if err != nil {
		return "", err
	}
	for _, p := range paths {
		if err := copyInto(filepath.Join(to, filepath.Dir(p)), filepath.Join(dir, p)); err != nil {
			os.RemoveAll(to)
			return "", err
		}
	}
	return to, nil
}

// madeAgain are the folders a tool makes again from what git has: ignored,
// they go with their worktree, too big to keep. Any other is kept.
var madeAgain = []string{
	"node_modules", ".next", ".nuxt", ".turbo", ".cache", "dist", "build", "target", ".gradle",
	".venv", "venv", "__pycache__", ".tox", ".pytest_cache", ".mypy_cache", ".ruff_cache", ".build", "DerivedData",
}

// unseenByGit are the files and folders of worktree dir, relative to it,
// that git status passes over: ignored ones (an .env, notes, a clone), but
// for madeAgain's and Finder's .DS_Store; and tracked files that git was
// told not to look for changes in (update-index --skip-worktree,
// --assume-unchanged). One of madeAgain's is passed over only when git
// ignores it as a folder, but for the repositories in it, which can have
// commits of yours (a checkout of your pages in dist/, a package you edit in
// .venv/src). What git ignores in one file by file is kept, a tool's too (a
// .venv whose own .gitignore says *): git does not say whose it is.
func unseenByGit(dir string) ([]string, error) {
	ignored, err := exec.Command("git", "-C", dir, "status", "--porcelain", "-z", "--untracked-files=all", "--ignored=matching").Output()
	if err != nil {
		return nil, err
	}
	var paths []string
	for l := range strings.SplitSeq(string(ignored), "\x00") {
		p, ok := strings.CutPrefix(l, "!! ")
		switch {
		case !ok || filepath.Base(p) == ".DS_Store":
		case strings.HasSuffix(p, "/") && slices.Contains(madeAgain, filepath.Base(p)):
			paths = append(paths, repositoriesIn(dir, p)...)
		default:
			paths = append(paths, filepath.Clean(p))
		}
	}
	tracked, err := exec.Command("git", "-C", dir, "ls-files", "-v", "-z").Output()
	if err != nil {
		return nil, err
	}
	for l := range strings.SplitSeq(string(tracked), "\x00") {
		tag, p, _ := strings.Cut(l, " ")
		if tag == "" || tag != "S" && tag == strings.ToUpper(tag) {
			continue
		}
		if _, err := os.Lstat(filepath.Join(dir, p)); err == nil { // a sparse checkout has none
			paths = append(paths, p)
		}
	}
	return paths, nil
}

// repositoriesIn are the repositories in folder p of dir, p itself among
// them, relative to dir.
func repositoriesIn(dir, p string) []string {
	var found []string
	_ = filepath.WalkDir(filepath.Join(dir, p), func(f string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() || !files.Exists(f+"/.git") {
			return nil // a folder it cannot read: a tool's, as the rest
		}
		if rel, err := filepath.Rel(dir, f); err == nil {
			found = append(found, rel)
		}
		return fs.SkipDir
	})
	return found
}

// copyInto copies file or folder from into folder to (made if need be), a
// link as a link.
func copyInto(to, from string) error {
	if err := os.MkdirAll(to, 0o755); err != nil {
		return err
	}
	if out, err := exec.Command("/bin/cp", "-Rp", from, to).CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// worktreeContains says of a path whether it is in worktree dir. A thread
// can reach the checkout by a symlink or by its name in another case, or
// depend on a link inside it: so the folders the path is in are compared
// with dir, as files, for the path as recorded and as it resolves.
func worktreeContains(dir string) func(string) bool {
	root, err := os.Stat(dir)
	within := func(path string) bool {
		for p := path; p != "/" && p != "."; p = filepath.Dir(p) {
			if st, err := os.Stat(p); err == nil && os.SameFile(st, root) {
				return true
			}
		}
		return false
	}
	return func(path string) bool {
		if path == "" || err != nil {
			return false
		}
		if within(filepath.Clean(path)) {
			return true
		}
		resolved, err := filepath.EvalSymlinks(path)
		return err == nil && within(resolved)
	}
}

// Only the close card excludes panes. Removal checks again with no exclusions.
func (e *Env) worktreeUsers(dir string, except ...mux.PaneID) ([]string, error) {
	threads, err := e.ThreadRecords()
	if err != nil {
		return nil, err
	}
	inside := worktreeContains(dir)
	var us []string
	for _, t := range threads {
		if !inside(t.Thread.Worktree) && !inside(t.ResumeDir) {
			continue
		}
		switch {
		case t.Lost:
			us = append(us, fmt.Sprintf("lost thread %02d", t.Thread.Num))
		case t.PaneFile == "":
			us = append(us, fmt.Sprintf("opening thread %02d", t.Thread.Num))
		case session.KeyOfFile(t.PaneFile) != e.SKey || !slices.Contains(except, session.PaneOfFile(t.PaneFile)):
			us = append(us, fmt.Sprintf("thread %02d", t.Thread.Num))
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
		if inside(p.Cwd) {
			us = append(us, "pane "+string(p.ID))
		}
	}
	if len(us) > 0 {
		return us, nil
	}
	// An agent whose pane has gone, or that works here from a thread of
	// another worktree (Root, where the board shows it).
	running, err := e.RunningAgents(except...)
	if err != nil {
		return nil, err
	}
	for _, st := range running {
		if inside(st.StartCwd) || inside(st.Cwd) || inside(st.Root) {
			us = append(us, "running agent (pid "+string(st.Pid)+")")
		}
	}
	return us, nil
}

// SweepWorktrees reports removals and the backups kept after a failed
// command. Only unused, clean worktrees at least an hour old can go.
func (e *Env) SweepWorktrees(out io.Writer) (removed, recoveries []string) {
	var gone []string
	for _, w := range e.worktreesMade() {
		if !files.Exists(w.dir) {
			gone = append(gone, w.dir)
			continue
		}
		if time.Now().Unix()-w.at < 3600 {
			continue
		}
		kept, err := e.removeWorktree(w.dir, w.repo, 0, io.Discard)
		if err != nil {
			if kept != "" {
				recoveries = append(recoveries, kept)
				fmt.Fprintln(out, "weaver: "+err.Error()+"; weaver will not try again")
				gone = append(gone, w.dir) // yours now: each try would keep another copy
			}
			continue
		}
		removed = append(removed, w.dir)
		fmt.Fprintln(out, "weaver: removed "+tildify(w.dir)+" (its branch stays)"+keptSays(kept))
	}
	if len(removed)+len(gone) > 0 {
		e.editWorktrees(func(ws []madeWorktree) []madeWorktree {
			for _, d := range append(removed, gone...) {
				ws = dropDir(ws, d)
			}
			return ws
		})
	}
	return removed, recoveries
}
