package wvr

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/robbowland/weaver/internal/agent"
	"github.com/robbowland/weaver/internal/cli"
	"github.com/robbowland/weaver/internal/files"
	"github.com/robbowland/weaver/internal/git"
	"github.com/robbowland/weaver/internal/items"
	"github.com/robbowland/weaver/internal/jsonx"
	"github.com/robbowland/weaver/internal/mux"
	"github.com/robbowland/weaver/internal/oneline"
	"github.com/robbowland/weaver/internal/process"
	"github.com/robbowland/weaver/internal/rex"
	"github.com/robbowland/weaver/internal/session"
	"github.com/robbowland/weaver/internal/store"
	"golang.org/x/term"
)

// Threads: a task, its worktree and a window with its review and the agent
// (`wvr new`); brought back when lost (`wvr resume`); closed (`wvr
// close`); and the session quit (`wvr quit`).

func (e *Env) threadsNew() string { return e.StateDir + "/new" }

// opening is the meeting place of a thread being opened, token
// tok's: new/<skey>_<tok>/, where its agent's pane finds what to start
// (task, or resume) and its record (docs/design.md, Threads).
func (e *Env) opening(tok string) string { return e.threadsNew() + "/" + e.SKey + "_" + tok }

// openingRecords are the thread records waiting in this session's meeting
// places: <skey>_<digits> only, so session "a" never counts "a_b"'s.
func (e *Env) openingRecords() []string {
	ms, _ := filepath.Glob(e.threadsNew() + "/" + e.SKey + "_*/thread.json")
	var out []string
	for _, m := range ms {
		if tok := strings.TrimPrefix(filepath.Base(filepath.Dir(m)), e.SKey+"_"); cli.Digits(tok) {
			out = append(out, m)
		}
	}
	return out
}

func token() string {
	var b [2]byte
	rand.Read(b[:])
	return strconv.FormatInt(time.Now().Unix(), 10) + strconv.Itoa(os.Getpid()) + strconv.Itoa(int(b[0])<<8|int(b[1]))
}

func uuid() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// numLock serialises numbering threads (store.Lock: one whose holder has
// gone is taken over).
func (e *Env) numLock() func() {
	bestEffort(os.MkdirAll(e.StateDir, 0o755))
	return store.Lock(e.StateDir + "/" + e.SKey + ".num")
}

// threadNum is the lowest number none of this session's threads has (those
// being opened included), and the numbers taken. A thread being opened
// holds its number for 30 s at most: one older was left by a pane closed
// before its agent took its record, and holds no number.
func (e *Env) threadNum() (int, map[int]bool) {
	used := map[int]bool{}
	fs := e.SessionFiles("thread")
	for _, f := range e.openingRecords() {
		if s, err := os.Stat(f); err == nil && time.Since(s.ModTime()) < 30*time.Second {
			fs = append(fs, f)
		}
	}
	for _, f := range fs {
		if t, err := store.ReadThread(f); err == nil && t.Num > 0 {
			used[t.Num] = true
		}
	}
	n := 1
	for used[n] {
		n++
	}
	return n, used
}

// threadTab opens a thread's session, labelled name (session.SessionLabel,
// which follows the thread's name as it changes): its first window,
// labelled label, in dir, its agent first (`wvr _agent
// tok`), then its review panel on the agent's left, bound to it
// before this returns; the agent at its width, with the focus (not gone
// to when nofocus). Its window id. The window is made whole behind you,
// then shown: the Rex app evens out a split made in the window it shows
// (its balancing on creation), not one it is shown made.
func (e *Env) threadTab(tok, dir, name, label string, nofocus bool) (mux.WindowID, bool) {
	tab, agentPane, total, err := e.Mux().OpenSession(name, mux.NewWindow{
		Spawn: e.agentSpawn(tok, dir), Label: label, Background: true,
	})
	if err != nil {
		return "", false
	}
	of := total
	if total <= 0 {
		total = 200
	}
	if !e.splitPanel(agentPane, dir, total, of) {
		e.Mux().CloseSession(agentPane)
		return "", false
	}
	if !nofocus {
		e.Mux().Focus(agentPane)
		// Rex sizes a window no app has shown yet at 80 columns: its
		// widths once it is.
		e.settleWidths(agentPane)
	}
	return tab, true
}

// splitPanel opens the agent's review panel (`wvr _panel AGENT`) on the
// left of agentPane, in dir, the agent keeping its width of the total
// columns; bound to the agent before this returns. of is agentPane's
// columns as its window was opened (0: not known).
func (e *Env) splitPanel(agentPane mux.PaneID, dir string, total, of int) bool {
	rp, err := e.Mux().SplitLeft(agentPane, mux.NewSplit{
		Spawn: mux.Spawn{Argv: []string{e.Self, "_panel", string(agentPane)}, Dir: dir},
		Cols:  max(total-agentCols(total)-1, 1), Of: of, Title: panelTitle(dir), Background: true,
	})
	if err != nil {
		return false
	}
	// Its pid it records itself as it starts (`wvr _panel`).
	e.bindPanel(agentPane, rp, 0)
	return true
}

// rememberRepo keeps the repositories used for threads, most recent first,
// at most 20.
func (e *Env) rememberRepo(r string) {
	if r == "" {
		return
	}
	bestEffort(os.MkdirAll(e.StateDir, 0o755))
	f := e.StateDir + "/repos"
	ls := []string{r}
	if b, err := os.ReadFile(f); err == nil {
		for l := range strings.SplitSeq(strings.TrimRight(string(b), "\n"), "\n") {
			if l != r && l != "" {
				ls = append(ls, l)
			}
		}
	}
	if len(ls) > 20 {
		ls = ls[:20]
	}
	bestEffort(files.WriteAtomic(f, []byte(strings.Join(ls, "\n")+"\n")))
}

// fetchResult is how a wait for a fetch ended.
type fetchResult int

const (
	fetchDone     fetchResult = iota // fetched
	fetchTimedOut                    // still fetching when the wait ended: stopped
	fetchFailed                      // failed (offline, no access, no remote)
)

// fetchWait waits for repo's fetch (started if need be), at most wait.
func (e *Env) fetchWait(repo string, wait time.Duration) fetchResult {
	e.fetchStart(repo, "")
	f := e.fetchFile(repo)
	said := false
	start := time.Now()
	for time.Since(start) < wait {
		if files.Exists(f + ".rc") {
			break
		}
		if _, ok := fetchRuns(f); !ok {
			break
		}
		if !said && time.Since(start) >= 300*time.Millisecond {
			fmt.Fprintf(os.Stderr, "%sweaver: fetching %s…%s\n", CDim, git.PreferredRemote(repo), COff)
			said = true
		}
		time.Sleep(100 * time.Millisecond)
	}
	switch rc, _ := files.FirstLine(f + ".rc"); rc {
	case "0":
		return fetchDone
	case "":
		// Its group, while it is still the fetch (fetchRuns: never a pid
		// another process has taken since, nor 1 or less, which names
		// none: kill(-1) is every process).
		if n, ok := fetchRuns(f); ok {
			bestEffort(syscall.Kill(-n, syscall.SIGTERM))
		}
		os.Remove(f + ".pid")
		return fetchTimedOut
	}
	return fetchFailed
}

// threadBase is the base for a new branch of repo (empty: Worktrunk's
// default), and why it is not the fetched remote default
// when it is not; fm's base, when set, as it is.
func (e *Env) threadBase(repo string, fm form) (base, why string) {
	if fm.Base != "" {
		return fm.Base, ""
	}
	wait := cli.EnvSeconds("WEAVER_FETCH_TIMEOUT", 10*time.Second)
	ld := git.LocalDefault(repo)
	from := "the local default branch"
	if ld != "" {
		from = "the local " + ld
	}
	rm := git.PreferredRemote(repo)
	if rm == "" {
		return ld, "no remote: starts from " + from
	}
	switch e.fetchWait(repo, wait) {
	case fetchDone:
		if d := git.RemoteDefault(repo, rm); d != "" {
			return d, ""
		}
		return ld, rm + " has no default branch: starts from " + from
	case fetchTimedOut:
		return ld, rm + " took over " + wait.String() + " to fetch: starts from " + from
	case fetchFailed:
	}
	return ld, "could not fetch " + rm + " (offline?): starts from " + from
}

// prBaseRef is the remote-tracking branch of repo that pull request base
// (its base branch's name) merges into: the preferred remote's, else the
// local branch.
func prBaseRef(repo, base string) string {
	if rm := git.PreferredRemote(repo); rm != "" {
		return rm + "/" + base
	}
	return base
}

// baseBranch is base (a ref a thread's branch starts from) as the branch
// its thread is reviewed against, a branch's name and never a SHA, so its
// fork point is worked out afresh as the branches move: a remote-tracking
// branch as it is, a local one as the preferred remote's when that has it,
// @ as the branch checked out in repo; "" when it names no branch (a SHA,
// a tag, a detached HEAD): the default branch.
func baseBranch(repo, base string) string {
	if base == "@" || base == "HEAD" {
		b, ok := git.Line(repo, "symbolic-ref", "--quiet", "--short", "HEAD")
		if !ok || b == "" {
			return ""
		}
		base = b
	}
	switch {
	case base == "":
	case git.OK(repo, "show-ref", "--verify", "--quiet", "refs/remotes/"+base):
		return base
	case git.OK(repo, "show-ref", "--verify", "--quiet", "refs/heads/"+base):
		if rm := git.PreferredRemote(repo); rm != "" && git.HasRemoteBranch(repo, rm, base) {
			return rm + "/" + base
		}
		return base
	}
	return ""
}

// prHead puts pull request pr's head where its thread works, branch of
// repo: fetched, with what it merges into, from the remote it is on
// (pull/N/head, a fork's too, kept at refs/weaver/pr/N); branch made there
// (tracking the pull request's own branch when it is in this repository),
// or moved up to it when it is behind. A branch with commits the head has
// not, or checked out elsewhere, stays as it is, and the note says so (as
// it does a fetch that failed). ok false: no head to work on.
func (e *Env) prHead(repo string, pr items.PullRequest, branch string) (note string, ok bool) {
	n, rm := strconv.Itoa(pr.Num), git.PreferredRemote(repo)
	ref := "refs/weaver/pr/" + n
	var head string
	if rm != "" {
		fmt.Fprintf(os.Stderr, "%sweaver: fetching %s's head%s\n", CGrey, pr.Label(), COff)
		specs := []string{"+pull/" + n + "/head:" + ref}
		if pr.Base != "" {
			specs = append(specs, "+refs/heads/"+pr.Base+":refs/remotes/"+rm+"/"+pr.Base)
		}
		if !pr.Fork && pr.Head != "" {
			specs = append(specs, "+refs/heads/"+pr.Head+":refs/remotes/"+rm+"/"+pr.Head)
		}
		if e.fetchRefs(repo, rm, specs...) {
			head, _ = git.Line(repo, "rev-parse", "--verify", "-q", ref)
		}
	}
	behind := func(why string) (string, bool) {
		if !git.HasBranch(repo, branch) {
			return "", false
		}
		return why + ": " + branch + " as it is here, which may be behind it", true
	}
	switch {
	case head == "" && rm == "":
		return behind("no remote to fetch " + pr.Label() + " from")
	case head == "":
		return behind("could not fetch " + pr.Label() + "'s head")
	case !git.HasBranch(repo, branch):
		if !git.OK(repo, "branch", "--quiet", branch, head) {
			return "", false
		}
		if !pr.Fork && git.HasRemoteBranch(repo, rm, pr.Head) {
			bestEffort(exec.Command("git", "-C", repo, "branch", "--quiet", "--set-upstream-to", rm+"/"+pr.Head, branch).Run())
		}
		return "", true
	}
	local, _ := git.Line(repo, "rev-parse", "--verify", "-q", "refs/heads/"+branch)
	switch {
	case local == head:
		return "", true
	case !git.OK(repo, "merge-base", "--is-ancestor", local, head):
		return branch + " has commits " + pr.Label() + "'s head has not: kept as it is", true
	}
	if dir := checkedOut(repo, branch); dir != "" {
		return branch + " is behind " + pr.Label() + "'s head, and checked out in " + tildify(dir) + ": pull it there", true
	}
	if !git.OK(repo, "branch", "--quiet", "--force", branch, head) {
		return "could not move " + branch + " up to " + pr.Label() + "'s head: it stays behind", true
	}
	return "", true
}

// fetchRefs fetches refspecs from repo's remote rm, as the form's fetch does
// (its own session, so ssh can never ask on this terminal), within
// WEAVER_FETCH_TIMEOUT.
func (e *Env) fetchRefs(repo, rm string, specs ...string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), cli.EnvSeconds("WEAVER_FETCH_TIMEOUT", 10*time.Second))
	defer cancel()
	c := exec.CommandContext(ctx, "git", append([]string{"-C", repo, "fetch", "--quiet", "--no-write-fetch-head", rm}, specs...)...)
	c.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return c.Run() == nil
}

// checkedOut is the checkout of repo that has branch checked out; "" for
// none.
func checkedOut(repo, branch string) string {
	out, _ := exec.Command("git", "-C", repo, "worktree", "list", "--porcelain").Output()
	dir := ""
	for l := range strings.SplitSeq(string(out), "\n") {
		if d, ok := strings.CutPrefix(l, "worktree "); ok {
			dir = d
		}
		if l == "branch refs/heads/"+branch {
			return dir
		}
	}
	return ""
}

// threadWorktree is the worktree for branch of repo, made unless it exists
// (from base if given; a branch only on the remote is checked out to track
// it), working from checkout from (where @ is), by Worktrunk: its
// directory, whether this made it, and the base it was made from.
func threadWorktree(repo, branch, base, from, note string) (string, bool, string, bool) {
	create := !git.HasBranch(repo, branch)
	if create {
		if rm := git.PreferredRemote(repo); rm != "" && git.HasRemoteBranch(repo, rm, branch) {
			create = false
		}
	}
	if !create {
		base = ""
	}
	if create && note != "" {
		fmt.Fprintf(os.Stderr, "%sweaver: %s%s\n", CDim, note, COff)
	}
	fb := ""
	if base != "" {
		fb = " from " + base
	}
	fmt.Fprintf(os.Stderr, "%sweaver: worktree for %s%s%s\n", CGrey, branch, fb, COff)
	args := []string{"-C", from, "switch"}
	if create {
		args = append(args, "--create")
	}
	if base != "" {
		args = append(args, "--base", base)
	}
	args = append(args, "--no-cd", "--format", "json", branch)
	c := exec.Command("wt", args...)
	c.Stderr = os.Stderr
	out, err := c.Output()
	if errors.Is(err, exec.ErrNotFound) {
		fmt.Fprintln(os.Stderr, "weaver: Worktrunk is not installed: wvr doctor --fix installs it")
	}
	if err != nil {
		return "", false, base, false
	}
	var r struct {
		Path   string `json:"path"`
		Action string `json:"action"`
	}
	_ = json.Unmarshal(out, &r) // not JSON: no path, which is said next
	if st, err := os.Stat(r.Path); r.Path == "" || err != nil || !st.IsDir() {
		fmt.Fprintln(os.Stderr, "weaver: Worktrunk did not say where the worktree is")
		return "", false, base, false
	}
	return r.Path, r.Action == "created", base, true
}

// threadItem is work item it as its thread's record keeps it (nil for
// none).
func threadItem(it items.Item) *store.ThreadItem {
	if it == nil {
		return nil
	}
	return &store.ThreadItem{Kind: it.Kind(), Ref: it.Ref(), URL: it.Content().URL, Title: it.Content().Title}
}

// threadCreate starts the thread for task and the form's fields: its
// worktree (unless here), then its window. Prints where it went; its
// window's label.
func (e *Env) threadCreate(task string, fm form, nofocus bool) (string, error) {
	var it items.Item
	if fm.Item != nil {
		it = fm.Item.Item
	}
	pr, isPR := it.(items.PullRequest)
	ti := threadItem(it)
	// What names its branch: its task, else (an item's, told nothing) the
	// item. Its window and session: what it is shown as, its name else
	// the first line of that.
	about := store.Thread{Task: task, Item: ti}.About()
	title := formName(fm)
	label := store.Thread{Task: task, Item: ti, Title: title}.Shown("")
	var dir, name, branch, base string
	created, slugged := false, false
	if fm.Where == WhereHere {
		dir = fm.Here
		name = items.Slugify(about)
		if name == "" {
			name = "thread-" + time.Now().Format("150405")
		}
		branch, _ = git.Line(dir, "symbolic-ref", "--short", "-q", "HEAD")
		// A pull request's thread works on its branch: in a checkout on
		// another, it would review (and set the review base of) the wrong one.
		if isPR && branch != pr.BranchName() {
			return "", fmt.Errorf("%s is on %s, not %s's branch %s: start it in a worktree of its own",
				tildify(dir), cmp.Or(branch, "a detached HEAD"), pr.Label(), pr.BranchName())
		}
	} else {
		branch = fm.Branch
		if branch == "" {
			branch = items.Slugify(about)
		}
		from := checkoutAt(fm.Repo, fm.Here)
		note := ""
		switch {
		case isPR:
			// A pull request's thread: on its head as it is now, or said
			// (here, and to its agent) why not.
			var ok bool
			if pr.Behind, ok = e.prHead(fm.Repo, pr, branch); !ok {
				return "", fmt.Errorf("could not fetch %s's head, and %s is not here: nothing to work on", pr.Label(), branch)
			}
			if pr.Behind != "" {
				fmt.Fprintf(os.Stderr, "%sweaver: %s%s\n", CDim, pr.Behind, COff)
			}
			it = pr
		case !git.HasBranch(fm.Repo, branch):
			// A branch that is not here yet: fetch first (it may be on the
			// remote), and find where it would start.
			base, note = e.threadBase(fm.Repo, fm)
		}
		var ok bool
		if dir, created, base, ok = threadWorktree(fm.Repo, branch, base, from, note); !ok {
			return "", cli.ErrSaid
		}
		// Named from the task by weaver, and made just now (threadWorktree
		// keeps a base only for a branch it makes).
		slugged = fm.Branch == "" && base != ""
		if created {
			e.noteWorktree(dir, fm.Repo)
		}
		name = branch
	}
	// A pull request's thread reviews against what it merges into; any
	// other against the branch it started from (its record's base).
	prBase := ""
	if isPR && pr.Base != "" {
		prBase = prBaseRef(fm.Repo, pr.Base)
	}
	// The agent's first prompt: the task, with the item it is on; with no
	// task, nothing (it waits for you), the item (and a review's read-only
	// rule) going with its start instead, which starts no turn
	// (items.Context, AgentPane).
	prompt, about := task, ""
	if it != nil && strings.TrimSpace(task) != "" {
		prompt = items.Prompt(it, task, fm.Mode, prBase)
	} else if it != nil {
		about = items.Context(it, fm.Mode, prBase)
	}
	if strings.TrimSpace(task) != "" {
		// Its own paragraph after the task: a name to give it, and a
		// branch to rename, when weaver took either from the task.
		var notes []string
		if title == "" {
			notes = append(notes, titleNote())
		}
		if slugged {
			notes = append(notes, branchNote(branch))
		}
		if len(notes) > 0 {
			prompt += "\n\n" + strings.Join(notes, " ")
		}
	}
	tok := token()
	d := e.opening(tok)
	if os.MkdirAll(d, 0o755) != nil {
		return "", errors.New("cannot create " + d)
	}
	if os.WriteFile(d+"/task", []byte(prompt), 0o644) != nil ||
		about != "" && os.WriteFile(d+"/context", []byte(about), 0o644) != nil {
		os.RemoveAll(d)
		return "", errors.New("cannot write the task for its agent in " + d)
	}
	// Its stable number: the lowest free one (two at once must not share).
	unlock := e.numLock()
	n, _ := e.threadNum()
	// The command its agent runs, from here (the pane will not have this
	// environment); its mode holds it each time it starts (agent.Command).
	rec := store.Thread{ID: store.NewThreadID(), Num: n, Cmd: agentCmd(), Name: name, Task: task, Repo: fm.Repo, Branch: branch, Worktree: dir,
		Here: fm.Where == WhereHere, WorktreeCreated: created, Created: time.Now().Unix(), Base: cmp.Or(prBase, baseBranch(fm.Repo, base)), Title: title,
		Item: ti, Mode: fm.Mode}
	if store.Write(d+"/thread.json", rec) != nil {
		unlock()
		return "", errors.New("cannot write the thread record")
	}
	unlock()
	// Its window has its label from the start, not once its agent first
	// reports.
	wl := session.ThreadLabel(n, label, dir)
	tab, ok := e.threadTab(tok, dir, session.SessionLabel(n, label), wl, nofocus)
	if !ok {
		os.RemoveAll(d)
		if created {
			return "", fmt.Errorf("could not open the session for %s in Rex (its new worktree stays: %s)", name, dir)
		}
		return "", fmt.Errorf("could not open the session for %s in Rex", name)
	}
	e.rememberRepo(fm.Repo)
	e.rememberTeamRepo(ti, fm.Repo)
	// The boards and the GITHUB view show it now, not at its agent's first
	// hook.
	e.PushStatus()
	fmt.Printf("weaver: thread %s in %s (window %s)\n", name, tildify(dir), tab)
	return wl, nil
}

// checkoutAt is the checkout of repo that @ means: here, the one you are
// in, when it belongs to repo, else the main one (repo).
func checkoutAt(repo, here string) string {
	if here == "" || here == repo {
		return repo
	}
	if st, err := os.Stat(here); err != nil || !st.IsDir() {
		return repo
	}
	if r, c, ok := git.RepoOf(here); ok && r == repo {
		return c
	}
	return repo
}

// titleNote is what a thread's first prompt says when you gave it no
// name, weaver having only the task's first words to call it by: its
// agent names it for the work (wvr title) in its first turn.
func titleNote() string {
	return "weaver calls this thread by the first words of its task. Early in this first turn, once you know what the work is, " +
		"name it in 3 to 6 words, in sentence case: `wvr title <name>` (the board, its window and Rex's sidebar show it)."
}

// branchNote is what a thread's first prompt says when weaver named its
// new branch from the task's first words: its agent renames the branch
// (wvr branch) before anything is committed.
func branchNote(branch string) string {
	return "weaver named this thread's branch " + branch + " from the first words of the task. Before your first commit, " +
		"rename it to a short name for the work that follows this repository's branch conventions: `wvr branch <name>`."
}

// agentSpawn is a thread's agent pane (`wvr _agent tok`, in dir),
// kept when its agent exits, as its thread lasts until you close it: what
// the agent said last (a broken install, a bad flag, a goodbye) stays to be
// read, and the board shows it exited, R to start it again, x to close the
// thread, rather than its pane going and leaving its review panel alone.
func (e *Env) agentSpawn(tok, dir string) mux.Spawn {
	return mux.Spawn{Argv: []string{e.Self, "_agent", tok}, Dir: dir, Keep: true}
}

// AgentPane is `wvr _agent TOKEN`, the agent's pane of a new
// thread. First run: record the thread for this pane, and start the agent
// with the task. A lost thread
// brought back: its records for this pane, then its conversation, resumed.
// Run again: resume the agent's conversation, never send the task twice.
// Each start of a thread's agent is told what its thread keeps for it
// (threadContext).
func (e *Env) AgentPane(tok string) error {
	pane := e.MyPane
	d := e.opening(tok)
	cmd, mode, about := agentCmd(), agent.ModeWork, ""
	cmdOf := func(t store.Thread) {
		if t.Cmd != "" {
			cmd = t.Cmd
		}
		mode = t.Mode
		about = threadContext(e.StateDir, t)
	}
	paneNum, _ := cli.Atoi(string(pane))
	pn := jsonx.Int(paneNum)
	run := func(args ...string) error {
		w := agentArgv(cmd, mode, about, args)
		if len(w) == 0 {
			return errors.New("no command for " + agent.Claude)
		}
		p, err := exec.LookPath(w[0])
		if err != nil {
			return &cli.ExitError{Code: 127, Err: errors.New(w[0] + " is not installed")}
		}
		rex.Close()
		return fmt.Errorf("%s: %w", w[0], syscall.Exec(p, w, os.Environ()))
	}
	if tok != "" && pane != "" && files.Exists(d+"/task") {
		task, _ := os.ReadFile(d + "/task")
		th, therr := store.ReadThread(d + "/thread.json")
		cmdOf(th)
		if a := takeContext(d, e.StateDir, th, therr == nil); a != "" {
			about = a
		}
		// Claude Code starts on a session id weaver chose, named for the
		// thread: the thread knows its conversation before its first hook,
		// so it can be resumed (never --continue).
		var ident []string
		sid := uuid()
		if sid != "" {
			ident = append(ident, "--session-id", sid)
		}
		if th.Name != "" {
			ident = append(ident, "-n", th.Name)
		}
		if therr == nil {
			th.Pane = &pn
			th.ConvName = th.Name
			if sid != "" {
				th.SessionID = sid
			}
			// Unwritten, the agent runs all the same: its state file tells.
			bestEffort(store.Write(e.ThreadFile(pane), th))
		}
		if os.Remove(d+"/task") != nil {
			return errors.New("cannot take the task from " + d)
		}
		os.RemoveAll(d)
		t := string(task)
		if strings.TrimSpace(t) == "" {
			return run(ident...)
		}
		// A task starting with "-" is not an option.
		if strings.HasPrefix(t, "-") {
			t = " " + t
		}
		return run(append(ident, t)...)
	}
	if tok != "" && pane != "" && files.Exists(d+"/resume") {
		sid, _ := files.FirstLine(d + "/resume")
		th, therr := store.ReadThread(d + "/thread.json")
		cmdOf(th)
		// Files under this pane id from another life of the session (an
		// earlier server's, its pane numbers taken again) go first: kept as
		// lost when they are, else forgotten. This life's are the thread's
		// own, restarted in its pane: they stay (its review panel stays bound).
		sf := e.StateFile(pane)
		if old, err := store.ReadState(sf); err == nil && !sameLife(old.Where, e.Where) {
			e.Retire(sf, string(old.Pid))
		}
		if therr == nil {
			th.Pane = &pn
			bestEffort(store.Write(e.ThreadFile(pane), th))
		}
		if st, err := store.ReadState(d + "/state.json"); err == nil {
			// Its life is the session its pane runs in, from now: its
			// thread's, never the one that asked for it.
			st.Pane, st.Where = pn, e.Where
			// Without it the agent's first hook starts its state afresh.
			bestEffort(store.Write(sf, st))
		}
		os.RemoveAll(d)
		return run(resumeArgs(sid)...)
	}
	// Its pane again (enter on an exited agent): the conversation it was
	// in, else the one weaver started it on.
	sid := ""
	if pane != "" {
		st, _ := store.ReadState(e.StateFile(pane))
		th, _ := store.ReadThread(e.ThreadFile(pane))
		sid = cmp.Or(st.SessionID, th.SessionID)
		cmdOf(th)
	}
	return run(resumeArgs(sid)...)
}

// sameLife: is a state of life w (older ones have no session id) of life
// here?
func sameLife(w, here agent.Where) bool {
	return w == here || w.Session == "" && w.Server == here.Server
}

// resumeArgs are the arguments that resume conversation sid; none, a
// fresh start, when it is not known (never another conversation's guess:
// --continue, resume --last).
func resumeArgs(sid string) []string {
	if sid == "" {
		return nil
	}
	return []string{"--resume", sid}
}

// agentArgv is a thread's agent's command line: cmd held to mode
// (agent.Command), told about (threadContext) as Claude Code's
// --append-system-prompt when there is something to tell, then args. Nil
// for no command.
func agentArgv(cmd string, mode agent.Mode, about string, args []string) []string {
	w := agent.Command(cmd, mode)
	if len(w) == 0 {
		return nil
	}
	if about != "" {
		w = append(w, "--append-system-prompt", about)
	}
	return append(w, args...)
}

// contextFile is where thread th keeps what its agent is told as it
// starts, under weaver's state directory stateDir.
func contextFile(stateDir string, th store.Thread) string { return th.Dir(stateDir) + "/context" }

// threadContext is what thread th's agent is told each time it starts:
// for a thread started on a work item with no task, the item and what to
// do with it, a review's read-only rule with it (items.Context); "" for
// nothing. Every start passes it, a resume too: Claude Code keeps the
// system prompt a conversation began with until it is compacted, then
// renders it again from the options of the agent running then.
func threadContext(stateDir string, th store.Thread) string {
	b, err := os.ReadFile(contextFile(stateDir, th))
	if err != nil {
		return ""
	}
	return string(b)
}

// takeContext is what a new thread's meeting place d holds for its agent
// to be told (threadCreate's items.Context), moved to the thread's own
// directory when its record was read (keep), where each later start finds
// it; "" for nothing.
func takeContext(d, stateDir string, th store.Thread, keep bool) string {
	b, err := os.ReadFile(d + "/context")
	if err != nil || len(b) == 0 {
		return ""
	}
	if keep {
		f := contextFile(stateDir, th)
		// Unkept, this start is told all the same; a later one is not.
		if os.MkdirAll(filepath.Dir(f), 0o755) == nil {
			bestEffort(os.WriteFile(f, b, 0o644))
		}
	}
	return string(b)
}

// threadRestore brings lost thread lf back (threadReopen), its record
// claimed first, so of two restores at once one takes it; put back when it
// cannot be.
func (e *Env) threadRestore(lf string, nofocus bool) (string, error) {
	tok := token()
	d := e.opening(tok)
	if err := os.MkdirAll(d, 0o755); err != nil {
		return "", fmt.Errorf("cannot create %s", d)
	}
	if os.Rename(lf, d+"/lost.json") != nil {
		os.RemoveAll(d)
		return "", fmt.Errorf("%s: already resumed", filepath.Base(lf))
	}
	lo, err := store.ReadLost(d + "/lost.json")
	if err != nil {
		err = fmt.Errorf("%s: unreadable: %v", filepath.Base(lf), err)
	} else {
		var msg string
		if msg, err = e.threadReopen(tok, lo, nofocus); err == nil {
			os.Remove(d + "/lost.json")
			return msg, nil
		}
	}
	// Put back, else kept where it is (said), never removed with d.
	if os.Rename(d+"/lost.json", lf) != nil {
		return "", fmt.Errorf("%w; its record is in %s", err, d)
	}
	os.RemoveAll(d)
	return "", err
}

// threadReopen opens thread lo in a window like `wvr new` makes (its
// records in the meeting place new/<skey>_<tok>, made by the caller), in
// the directory its agent started in, whose agent resumes its conversation.
// It keeps its number when free; its state carries on.
func (e *Env) threadReopen(tok string, lo store.Lost, nofocus bool) (string, error) {
	d := e.opening(tok)
	st, th := lo.State, lo.Thread
	sid := oneline.Line(st.SessionID)
	dir := oneline.Line(lo.Dir())
	nm := oneline.Line(th.Name)
	repo := oneline.Line(th.Repo)
	// Its worktree gone: its repository's main checkout, from where Claude
	// Code finds a session in any worktree of it.
	if s, err := os.Stat(dir); err != nil || !s.IsDir() {
		if s, err := os.Stat(repo); repo != "" && err == nil && s.IsDir() {
			dir = repo
		}
	}
	if nm == "" {
		nm = "thread"
	}
	if s, err := os.Stat(dir); err != nil || !s.IsDir() {
		t := tildify(dir)
		if t != "" {
			t += " "
		}
		return "", fmt.Errorf("%s: its directory %sis gone", nm, t)
	}
	// One running elsewhere is refused, not resumed beside it: two
	// processes would interleave one conversation.
	if pid := e.ClaudeRunning()[sid]; sid != "" && pid != "" {
		return "", fmt.Errorf("%s runs in Claude Code (pid %s) outside this session: /exit it there, then resume it", nm, pid)
	}
	unlock := e.numLock()
	n, used := e.threadNum()
	if th.Num > 0 && !used[th.Num] {
		n = th.Num
	}
	t2 := th
	t2.Cmd, t2.Num, t2.Pane = agentCmd(), n, nil
	if err := e.writeResume(d, t2, st, sid); err != nil {
		unlock()
		return "", fmt.Errorf("%s: %v", nm, err)
	}
	unlock()
	t := cmp.Or(oneline.Line(th.Shown(st.Title)), nm)
	tab, ok := e.threadTab(tok, dir, session.SessionLabel(n, t), session.ThreadLabel(n, t, dir), nofocus)
	if !ok {
		return "", fmt.Errorf("%s: Rex could not open its session", nm)
	}
	return fmt.Sprintf("weaver: resumed %s in %s (window %s)", nm, tildify(dir), tab), nil
}

// writeResume leaves thread th's records in meeting place d for its agent's
// pane (AgentPane) to take as it resumes conversation sid: the record, its
// state as a resumed agent starts it (agent.Record.Resumed), its life the
// pane's to give, and the session id.
func (e *Env) writeResume(d string, th store.Thread, st agent.Record, sid string) error {
	if store.Write(d+"/thread.json", th) != nil ||
		store.Write(d+"/state.json", st.Resumed(time.Now().Unix(), agent.Where{})) != nil ||
		os.WriteFile(d+"/resume", []byte(sid+"\n"), 0o644) != nil {
		return errors.New("cannot write its records")
	}
	return nil
}

// ResumeSession brings every thread this session lost back, in their
// numbers' order, leaving you where you are.
func (e *Env) ResumeSession() {
	type l struct {
		n int
		f string
	}
	var ls []l
	for _, r := range e.LostRows() {
		// A thread you put on hold waits for you.
		if r.Held == "" && r.Skey == e.SKey {
			n := 999
			if v, ok := cli.Atoi(r.Num); ok {
				n = v
			}
			ls = append(ls, l{n, r.File})
		}
	}
	sort.SliceStable(ls, func(i, j int) bool { return ls[i].n < ls[j].n })
	for _, x := range ls {
		if _, err := e.threadRestore(x.f, true); err != nil {
			fmt.Fprintln(os.Stderr, "weaver: "+err.Error())
		}
	}
}

// Resume is `wvr resume [--all | --forget [--yes]] [WHICH]`.
func (e *Env) Resume(args []string) error {
	all, drop, yes, which := false, false, false, ""
	usage := "usage: wvr resume [--all | --forget [--yes]] [session-id | name | number]"
	for _, a := range args {
		switch a {
		case "--all":
			all = true
		case "--forget":
			drop = true
		case "--yes", "-y":
			yes = true
		default:
			if strings.HasPrefix(a, "-") {
				return errors.New(usage)
			}
			which = a
		}
	}
	rows := e.LostRows()
	if !all && which == "" {
		if len(rows) == 0 {
			fmt.Println("weaver: no lost threads")
			return nil
		}
		now := time.Now().Unix()
		for _, r := range rows {
			wh := git.WhereOf(r.Dir).Name()
			lost, _ := strconv.ParseInt(r.Lost, 10, 64)
			held := ""
			if r.Held != "" {
				held = "  held: " + cmp.Or(r.Note, "-")
			}
			fmt.Printf("%3s  %-32s %-28s %4s ago  %s%s\n", r.Num, r.Name, wh, age(now-lost), oneline.Cut(r.Sid, 8), held)
		}
		fmt.Println("wvr resume NAME (a number, or a session id) brings one back; --all, every one")
		return nil
	}
	var match []string
	if all {
		// What the session lost, not what you put on hold.
		for _, r := range rows {
			if r.Held == "" {
				match = append(match, r.File)
			}
		}
	} else {
		for _, r := range rows {
			if which != r.Sid && which != r.Name && which != r.Num {
				if len(which) < sidPrefix || !strings.HasPrefix(r.Sid, which) {
					continue
				}
			}
			match = append(match, r.File)
		}
	}
	if len(match) == 0 {
		n := ""
		if which != "" {
			n = "named " + which + " "
		}
		return fmt.Errorf("no lost thread %s(wvr resume lists them)", n)
	}
	if !all && len(match) != 1 {
		return fmt.Errorf("%s names %d lost threads: give its session id (wvr resume lists them)", which, len(match))
	}
	if drop {
		if all {
			return errors.New("--forget takes one lost thread")
		}
		f := match[0]
		nm := "the thread"
		if lo, err := store.ReadLost(f); err == nil && lo.Thread.Name != "" {
			nm = oneline.Line(lo.Thread.Name)
		}
		if !yes {
			t, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
			if err != nil {
				return errors.New("--forget needs a terminal to ask, or --yes")
			}
			pad := cardPlace(t, 6)
			fmt.Fprint(t, cardRow(pad, "forget", CBold+nm+COff))
			fmt.Fprint(t, cardRow(pad, "", CGrey+"weaver stops offering it; its conversation stays"+COff))
			fmt.Fprint(t, cardRow(pad, "", CGrey+"its worktree goes once nothing in it is unsaved"+COff))
			fmt.Fprint(t, "\n")
			c := choose(t, pad, []choice{{"y", "forget"}, {"n", "keep"}}, 1)
			_ = t.Close()
			if c != 0 {
				return cli.ErrCancelled
			}
		}
		// Its own directory (store.Thread.Dir) is GC's to remove, once no
		// record of it is left.
		os.Remove(f)
		// The boards drop its row (forgotten from a popup over one).
		if e.Session != "" {
			e.PushStatus()
		}
		return nil
	}
	// From a terminal outside it, into the weaver session.
	if err := e.toWeaverSession(); err != nil {
		return err
	}
	failed := 0
	for _, f := range match {
		msg, err := e.threadRestore(f, false)
		if err != nil {
			fmt.Fprintln(os.Stderr, "weaver: "+err.Error())
			failed++
			continue
		}
		fmt.Println(msg)
	}
	e.PushStatusAndLabels()
	if failed > 0 {
		return cli.ErrSaid
	}
	return nil
}

// cardPlace clears the terminal and gives the pad that sets a card about
// rows rows and 64 columns in its middle (a third of the way down), when
// fzf's place is to be taken (the dashboard ran this); else "  ".
func cardPlace(t *os.File, rows int) string {
	if os.Getenv("FZF_COLUMNS") == "" {
		return "  "
	}
	return placeCard(t, rows)
}

// placeCard clears terminal t and places a card of rows lines a third of
// the way down, centred: the left margin to print it at.
func placeCard(t *os.File, rows int) string {
	cols, lines, err := term.GetSize(int(t.Fd()))
	if err != nil {
		return "  "
	}
	top := max((lines-rows)/3, 0)
	// Cursor moves, not newlines: nothing scrolls into the pane's history.
	fmt.Fprintf(t, "\033[H\033[2J\033[%d;1H", top+1)
	if cols > 72 {
		return strings.Repeat(" ", (cols-64)/2)
	}
	return "  "
}

// cardText is how wide a card's text may be: the 64 columns placeCard
// centres, less the label's.
const cardText = 56

// cardRow is a card's row: label (grey, right-aligned like the form's), text.
func cardRow(pad, label, text string) string {
	return fmt.Sprintf("%s%s%6s%s  %s\n", pad, CGrey, label, COff, text)
}

// cardKeys are the keys under a card: pairs of key and what it does.
func cardKeys(pad string, kv ...string) string {
	var ps []string
	for i := 0; i+1 < len(kv); i += 2 {
		ps = append(ps, CGrey+kv[i]+COff+" "+CDim+kv[i+1]+COff)
	}
	return pad + "        " + strings.Join(ps, "   ") + "\n"
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// editing: does nvim run in agent's review panel (tuicr's e opened a file
// there), whose unsaved edits closing it would lose? Its process, under
// the panel's: no nvim weaver could ask has a socket.
func (e *Env) editing(agent mux.PaneID) bool {
	l, _ := os.ReadFile(e.PaneFile(agent, "panel"))
	f := strings.Fields(string(l))
	if len(f) < 2 {
		return false
	}
	pid, _ := strconv.Atoi(f[1])
	return process.Runs(pid, "nvim")
}

// worktreeRemovable: may worktree dir be removed? Only a linked worktree,
// not locked, with nothing uncommitted or untracked, whose HEAD is merged
// into the default branch or pushed to its upstream. Why not.
func worktreeRemovable(dir string) string {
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
	out, _ := exec.Command("git", "-C", dir, "status", "--porcelain", "--untracked-files=all").Output()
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

// threadPanel is the review panel of a thread's agent before it is
// recorded as bound: the pane in the agent's window started as `wvr _panel
// AGENT`; and TOK, from the
// agent's own start command (`wvr _agent TOK`), whose record of the
// thread being opened goes with it. "" when there is none.
func threadPanel(panes []mux.Pane, agent mux.Pane) (mux.PaneID, string) {
	f := strings.Fields(agent.Cmd)
	tok := ""
	for i := 0; i+1 < len(f); i++ {
		if f[i] == "_agent" {
			tok = f[i+1]
			break
		}
	}
	if !cli.Digits(tok) {
		return "", ""
	}
	for _, p := range panes {
		if p.Window == agent.Window && p.ID != agent.ID &&
			strings.HasSuffix(p.Cmd, " _panel "+string(agent.ID)) {
			return p.ID, tok
		}
	}
	return "", ""
}

// Close is `wvr close [--yes] [--remove-worktree] [PANE...]`: close agents
// (the focused one) with their review panels, and a thread's session with
// every pane in it (its helpers'), after one card for them all. A worktree
// weaver made, clean and merged or pushed, goes with its thread unless you
// keep it there (k); --yes leaves it to the sweep, unless
// --remove-worktree.
func (e *Env) Close(args []string) error {
	yes, rmwt, hold := false, false, false
	var targets []mux.PaneID
	for _, a := range args {
		switch {
		case a == "--yes" || a == "-y":
			yes = true
		case a == "--hold":
			// wvr hold's: unasked and unsaid, its worktree left as it is.
			yes, hold = true, true
		case a == "--remove-worktree":
			rmwt = true
		case strings.HasPrefix(a, "-"):
			return errors.New("usage: wvr close [--yes] [--remove-worktree] [pane-id...]")
		default:
			p, ok := e.parsePane(a)
			if !ok {
				return errNoPane(a)
			}
			targets = append(targets, p)
		}
	}
	panes, ok := e.Panes()
	if !ok {
		return errors.New("could not list the panes: Rex did not answer")
	}
	if len(targets) == 0 {
		targets = []mux.PaneID{e.closeTargetHere(panes)}
	}
	var cs []closePlan
	for _, t := range targets {
		c, err := e.planClose(t, panes)
		if err != nil {
			return err
		}
		// A pane given twice, or an agent and its review panel: one agent.
		if !slices.ContainsFunc(cs, func(d closePlan) bool { return d.agent == c.agent }) {
			cs = append(cs, c)
		}
	}
	var out io.Writer = os.Stdout
	if hold {
		out = io.Discard
	}
	var tty *os.File
	if !yes {
		t, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
		if err != nil {
			return errors.New("close needs a terminal to ask, or --yes")
		}
		tty, out = t, t
		defer func() { _ = t.Close() }()
	}
	// Worktrees that may go go with the rest when the card asks (k keeps
	// them), or with --remove-worktree; --yes alone leaves them to the
	// sweep.
	worktrees := 0
	for _, c := range cs {
		if c.removable {
			worktrees++
		}
	}
	offer := worktrees > 0 && !yes && !rmwt
	takes := worktrees > 0 && !hold && (rmwt || offer)
	pad := "  "
	if tty != nil {
		pad = cardPlace(tty, 8)
	}
	fmt.Fprint(out, closeCard(pad, cs, takes))
	if !yes {
		fmt.Fprint(out, "\n")
		ch := []choice{{"y", "close"}, {"n", "keep"}}
		if offer {
			ch = []choice{{"y", "close"}, {"k", "close, keep the worktree" + plural(worktrees)}, {"n", "cancel"}}
		}
		// Enter takes the last: the one that closes nothing.
		switch k := choose(tty, pad, ch, len(ch)-1); {
		case k < 0 || ch[k].key == "n":
			return cli.ErrCancelled
		case ch[k].key == "k":
			// Kept on purpose: yours now, never swept.
			takes = false
			for _, c := range cs {
				if c.removable {
					e.forgetWorktree(c.thread.Worktree)
				}
			}
		}
	}
	return e.closeEach(cs, takes, panes)
}

// closeEach closes cs in turn, with the worktrees that may go when takes,
// and says each closing that fails.
func (e *Env) closeEach(cs []closePlan, takes bool, panes []mux.Pane) error {
	failed := false
	var last []string
	for _, c := range cs {
		tail := c.tail(takes && c.removable)
		// Closing a thread's session, or the last panes of a window,
		// closes any popup in it: the one that runs in it finishes from
		// outside it, last.
		if e.closesWhereThisRuns(c, panes) {
			last = tail
			continue
		}
		if err := e.CloseTail(tail); err != nil {
			failed = true
			if !errors.Is(err, cli.ErrSaid) {
				fmt.Fprintln(os.Stderr, "weaver: "+err.Error())
			}
		}
	}
	if last != nil {
		e.outside(append([]string{"_close"}, last...)...)
	}
	if failed {
		return cli.ErrSaid
	}
	return nil
}

// closeTargetHere is the agent `wvr close` with no pane closes: the
// focused pane's; else this pane's; else the one agent in this pane's
// window (run from a shell beside a thread); else "".
func (e *Env) closeTargetHere(panes []mux.Pane) mux.PaneID {
	if p := e.focusedPane(); e.agentOf(p) != "" {
		return p
	}
	if e.agentOf(e.MyPane) != "" {
		return e.MyPane
	}
	me, ok := session.PaneIn(panes, e.MyPane)
	if !ok {
		return ""
	}
	found, n := mux.PaneID(""), 0
	for _, p := range panes {
		if p.Window == me.Window && (files.Exists(e.StateFile(p.ID)) || files.Exists(e.ThreadFile(p.ID))) {
			found, n = p.ID, n+1
		}
	}
	if n == 1 {
		return found
	}
	return ""
}

// closePlan is what closing an agent takes, as its card says it.
type closePlan struct {
	agent, panel mux.PaneID
	// pending: the thread was still being opened (its panel had not been
	// bound), the token of its record of that, which goes too.
	pending    string
	thread     store.Thread
	pid, start string
	window     mux.WindowID
	// session: the thread's own session, which goes whole, with the rest
	// of the panes in it (its helpers'); "" for another agent, whose
	// window other panes (others) keep open.
	session string
	rest    int
	others  bool
	// name, called and state: its name, its row's title and its state,
	// as its row says them.
	name, called, state string
	editing             bool
	// removable: weaver made its worktree and nothing in it would be lost;
	// else keep says why a worktree weaver made stays.
	removable bool
	keep      string
}

// planClose reads what closing the agent of pane target takes.
func (e *Env) planClose(target mux.PaneID, panes []mux.Pane) (closePlan, error) {
	agentPane := e.agentOf(target)
	if agentPane == "" {
		return closePlan{}, errors.New("no agent in pane " + cmp.Or(string(target), "?"))
	}
	ap, _ := session.PaneIn(panes, agentPane)
	c := closePlan{agent: agentPane, window: ap.Window}
	c.panel = e.PanelPane(agentPane)
	if c.panel == "" {
		c.panel, c.pending = threadPanel(panes, ap)
	}
	c.thread, _ = store.ReadThread(e.ThreadFile(agentPane))
	var st agent.State
	var title string
	if s, err := store.ReadState(e.StateFile(agentPane)); err == nil {
		st, c.pid, c.start = s.State, oneline.Line(string(s.Pid)), oneline.Line(s.ProcStart)
		title = oneline.Line(s.Title)
	}
	// A thread's session goes whole, the other panes in it (its helpers')
	// with it; another agent's window keeps its other panes, which keep it
	// open.
	if c.thread.Name != "" && ap.Session != "" && ap.Session != e.RexID {
		c.session = ap.Session
	}
	for _, p := range panes {
		if p.ID == agentPane || p.ID == c.panel {
			continue
		}
		if p.Window == c.window {
			c.others = true
		}
		if c.session != "" && p.Session == c.session {
			c.rest++
		}
	}
	c.name = cmp.Or(oneline.Line(c.thread.Name), title, "the agent in pane "+string(agentPane))
	c.state = stateWord(session.Row{State: cmp.Or(st, agent.StateStarting)}, time.Now().Unix())
	if r, now, ok := e.RowOf(agentPane); ok {
		c.called, c.state = r.Called(), stateWord(r, now)
	}
	c.editing = c.panel != "" && e.editing(agentPane)
	// Its worktree may go only if weaver made it and nothing would be lost.
	th := c.thread
	if th.WorktreeCreated && !th.Here && th.Worktree != "" {
		tilde := formPath(th.Worktree)
		switch why, users := worktreeRemovable(th.Worktree), e.worktreeUsers(th.Worktree, agentPane, c.panel, e.MyPane); {
		case why != "":
			c.keep = tilde + " " + CDim + "·" + COff + CGrey + " " + why
		case len(users) > 0:
			c.keep = tilde + " " + CDim + "·" + COff + CGrey + " " + strings.Join(users, ", ") + " in it"
		default:
			c.removable = true
		}
	}
	return c, nil
}

// closeCard is the card for closing cs: what closes, what goes with it
// (the worktrees that may go, when takes), and what stays.
func closeCard(pad string, cs []closePlan, takes bool) string {
	if len(cs) == 1 {
		return closeOneCard(pad, cs[0], takes)
	}
	noun, reviews, sessions, rest, worktrees := "threads", false, false, 0, 0
	card := ""
	for _, c := range cs {
		// One row each, within the card's width, its state whole.
		name := ansi.Truncate(c.boardName(), max(cardText-3-ansi.StringWidth(c.state), 12), "…")
		card += cardRow(pad, "", name+" "+CDim+"·"+COff+" "+c.state)
		if c.thread.Name == "" {
			noun = "agents"
		}
		reviews = reviews || c.panel != ""
		sessions = sessions || c.session != ""
		rest += c.rest
		if c.removable {
			worktrees++
		}
	}
	card = cardRow(pad, "close", CBold+fmt.Sprintf("%d %s", len(cs), noun)+COff) + card
	goes := "their agents"
	switch {
	case reviews && sessions:
		goes += ", reviews and sessions"
	case reviews:
		goes += " and reviews"
	case sessions:
		goes += " and sessions"
	}
	if rest > 0 {
		goes += fmt.Sprintf(", with the %d other pane%s in them", rest, plural(rest))
	}
	card += cardRow(pad, "goes", goes)
	if takes {
		card += cardRow(pad, "", fmt.Sprintf("and %d worktree%s ", worktrees, plural(worktrees))+CGrey+"· branches stay"+COff)
	}
	for _, c := range cs {
		if c.editing {
			card += cardRow(pad, "", CRed+"nvim is open in the review of "+c.shortName()+": unsaved edits go"+COff)
		}
	}
	label := "stays"
	for _, c := range cs {
		if c.keep != "" {
			card += cardRow(pad, label, CGrey+c.keep+COff)
			label = ""
		}
	}
	return card
}

// closeOneCard is closeCard for one agent, c.
func closeOneCard(pad string, c closePlan, takes bool) string {
	goes := "the agent"
	if c.panel != "" {
		goes = "the agent and its review"
	}
	if c.session != "" {
		goes = "the agent"
		if c.panel != "" {
			goes += ", its review"
		}
		goes += " and its session"
		if c.rest > 0 {
			goes += fmt.Sprintf(", with the %d other pane%s in it", c.rest, plural(c.rest))
		}
	}
	sub := ""
	if t := oneline.Line(c.called); t != "" && c.name != t {
		sub = " " + CDim + "·" + COff + " " + CGrey + c.name + COff
	}
	card := cardRow(pad, "close", c.boardName()) + cardRow(pad, "", c.state+sub) + cardRow(pad, "goes", goes)
	if takes {
		card += cardRow(pad, "", "and its worktree "+formPath(c.thread.Worktree)+" "+CGrey+"· branch "+cmp.Or(c.thread.Branch, "?")+" stays"+COff)
	}
	if c.editing {
		card += cardRow(pad, "", CRed+"nvim is open in its review: unsaved edits go"+COff)
	}
	if c.keep != "" {
		card += cardRow(pad, "stays", CGrey+c.keep+COff)
	}
	return card
}

// boardName is c as its row names it: its number and title.
func (c closePlan) boardName() string {
	t := oneline.Line(c.called)
	if t == "" {
		return CBold + c.name + COff
	}
	name := CBold + oneline.Cut(t, cardText) + COff
	if c.thread.Num > 0 {
		name = CDim + fmt.Sprintf("%02d", c.thread.Num) + COff + " " + name
	}
	return name
}

// shortName is c in a sentence: its thread's number, else its name.
func (c closePlan) shortName() string {
	if c.thread.Num > 0 {
		return fmt.Sprintf("%02d", c.thread.Num)
	}
	return c.name
}

// tail is the closing of c as `wvr _close` takes it (CloseTail), its
// worktree removed when remove.
func (c closePlan) tail(remove bool) []string {
	rm := "0"
	if remove {
		rm = "1"
	}
	th := c.thread
	return []string{string(c.agent), string(c.panel), c.pid, c.start, rm, th.Worktree, th.Repo, c.pending, c.session}
}

// closesWhereThisRuns: does closing c close the pane or popup this runs
// in (c's session, or the last panes of its window)?
func (e *Env) closesWhereThisRuns(c closePlan, panes []mux.Pane) bool {
	if c.session != "" {
		return e.RexHere == c.session
	}
	me, ok := session.PaneIn(panes, e.MyPane)
	return !c.others && ok && me.Window == c.window
}

// outside runs `wvr args...` in a process of its own, out of this pane's
// process group and deaf to the hangup its closing sends, in no pane
// (REX_BLOCK unset), what it says going to close.log: for work that closes
// the pane, popup or session this runs in.
func (e *Env) outside(args ...string) {
	bestEffort(os.MkdirAll(e.StateDir, 0o755))
	signal.Ignore(syscall.SIGHUP, syscall.SIGTERM)
	c := exec.Command(e.Self, args...)
	c.Env = append(os.Environ(), "REX_BLOCK=")
	if f, err := os.OpenFile(e.StateDir+"/close.log", os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644); err == nil {
		c.Stdout, c.Stderr = f, f
	}
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	bestEffort(c.Start())
}

// CloseTail is the closing itself (`wvr _close AGENT PANEL PID START
// REMOVE DIR REPO [TOK [SESSION]]`): end a thread's session (SESSION, as
// Close decided: never worked out again here, where a snapshot can fail),
// or close another agent's pane and its review panel's, wait for the agent
// to exit, forget it, and remove its worktree if asked, checking again
// first. TOK: the thread was still being opened (its panel had not been
// bound), and its record of that goes too.
func (e *Env) CloseTail(a []string) error {
	for len(a) < 9 {
		a = append(a, "")
	}
	agent, _ := mux.ParsePane(a[0])
	nv, _ := mux.ParsePane(a[1])
	pid, start, remove, dir, repo, tok, ends := a[2], a[3], a[4], a[5], a[6], a[7], a[8]
	sf := e.StateFile(agent)
	// No longer a thread to keep: from here a look at the rows (a board's
	// refresh, which the agent's SessionEnd pushes as its session ends)
	// finds no thread to keep as lost, nor a held one to keep again as
	// merely lost.
	e.Closing(sf)
	// Closing what you are looking at: home, where the rest are, not
	// whichever window or session Rex would show next.
	if ends != "" {
		if ends == e.RexHere {
			e.showHome()
		}
		e.Mux().CloseSession(agent)
	} else {
		ps, _ := e.Mux().Panes()
		if ap, ok := session.PaneIn(ps, agent); ok {
			if _, cur, home := e.where(); cur.ID == ap.Window && home != ap.Window {
				e.selectHome(home)
			}
		}
		e.Mux().Close(agent)
		if nv != "" {
			e.Mux().Close(nv)
		}
	}
	if cli.Digits(tok) {
		os.RemoveAll(e.opening(tok))
	}
	for i := 0; i < 50 && pid != "" && process.StillRuns(pid, start, nil); i++ {
		time.Sleep(100 * time.Millisecond)
	}
	if pid != "" && process.StillRuns(pid, start, nil) {
		fmt.Fprintf(os.Stderr, "weaver: the agent (pid %s) is still running; its worktree stays\n", pid)
		remove = "0"
	}
	// Its files go, whichever agent its state names now: one that started
	// after the card read its pid (a thread closed before its agent
	// reported) ended with it.
	e.ForgetClosed(sf)
	var rc error
	if remove == "1" {
		t := tildify(dir)
		if why := worktreeRemovable(dir); why != "" {
			rc = fmt.Errorf("kept %s: %s", t, why)
		} else if users := e.worktreeUsers(dir); len(users) > 0 {
			rc = fmt.Errorf("kept %s: %s in it", t, strings.Join(users, ", "))
		} else {
			if kept, err := e.removeWorktree(dir, repo, os.Stdout); err != nil {
				fmt.Println("weaver: " + err.Error())
				rc = cli.ErrSaid
			} else {
				e.forgetWorktree(dir)
				fmt.Println("weaver: removed " + t + keptSays(kept))
			}
		}
	}
	e.PushStatus()
	return rc
}

// toWeaverSession makes the session acted on, outside one, weaver's
// ($WEAVER_SESSION, else weaver); inside one it is the one you are in. An
// error when it is not running. Outside, what this wvr starts acts on
// weaver's too (wvr _behind, _width, which take theirs from their
// environment, session.Load): $REX_SESSION names it, and no pane of the
// session you are in is theirs ($REX_BLOCK).
func (e *Env) toWeaverSession() error {
	if e.Session == "" {
		name := cmp.Or(os.Getenv("WEAVER_SESSION"), "weaver")
		s, running, err := rex.Named(e.RexDir(), name)
		if err != nil {
			return fmt.Errorf("weaver cannot tell whether its Rex session %s runs (Rex does not answer): %w", name, err)
		}
		if !running {
			return errors.New("no Rex session " + name + " of weaver's is running (start it with `wvr`)")
		}
		if err := errors.Join(os.Setenv("REX_SESSION", s.ID), os.Unsetenv("REX_BLOCK")); err != nil {
			return err
		}
		e.Session, e.SKey, e.RexID = name, rex.Key(name), s.ID
		return nil
	}
	if !e.Mux().Running() {
		return errors.New("no session " + e.Session + " is running (start it with `wvr`)")
	}
	return nil
}

// Quit is `wvr quit [--yes]`: quit the session (outside one, the weaver
// session) with every agent and review in it, after asking. Its threads are
// kept: they come back as the weaver session starts again.
func (e *Env) Quit(args []string) error {
	yes := false
	for _, a := range args {
		switch a {
		case "--yes", "-y":
			yes = true
		default:
			return errors.New("usage: wvr quit [--yes]")
		}
	}
	if err := e.toWeaverSession(); err != nil {
		return err
	}
	name := e.Session
	// The session's threads as they are now: for the card, and for the
	// ones whose agent you exited to come back with the rest.
	rows, now, known := e.AgentRowsKnown()
	if !yes {
		if err := e.askQuit(name, rows, now, known); err != nil {
			return err
		}
	}
	return e.quitNow(rows)
}

// askQuit asks on the terminal whether to quit session name, showing what
// comes back (its threads) and what stops: cli.ErrCancelled unless you
// answer y.
func (e *Env) askQuit(name string, rows []session.Row, now int64, known bool) error {
	t, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return errors.New("quit needs a terminal to ask, or --yes")
	}
	threads := 0
	for _, r := range rows {
		if r.Tnum > 0 {
			threads++
		}
	}
	work, bg, editing := e.quitLoses(rows, now)
	back := "back when you start weaver"
	pad := cardPlace(t, 8)
	fmt.Fprint(t, cardRow(pad, "quit", CBold+name+COff+" "+CDim+"·"+COff+" "+CGrey+"every agent and review in it"+COff))
	if !known {
		fmt.Fprint(t, cardRow(pad, "", CRed+"Rex does not say what runs in it: what stops is not known"+COff))
	}
	if threads > 0 {
		fmt.Fprint(t, cardRow(pad, "kept", strconv.Itoa(threads)+" thread"+plural(threads)+" "+CDim+"·"+COff+" "+CGrey+back+COff))
	}
	if work > 0 {
		s := "s"
		if work != 1 {
			s = ""
		}
		fmt.Fprint(t, cardRow(pad, "", CGrey+strconv.Itoa(work)+" working: the turn"+plural(work)+" stop"+s+COff))
	}
	if bg > 0 {
		fmt.Fprint(t, cardRow(pad, "", CGrey+strconv.Itoa(bg)+" with work in the background: it stops"+COff))
	}
	if editing > 0 {
		fmt.Fprint(t, cardRow(pad, "", CRed+"nvim is open in "+strconv.Itoa(editing)+" review"+plural(editing)+": unsaved edits go"+COff))
	}
	fmt.Fprint(t, "\n")
	c := choose(t, pad, []choice{{"y", "quit"}, {"n", "keep"}}, 1)
	_ = t.Close()
	if c != 0 {
		return cli.ErrCancelled
	}
	return nil
}

// quitLoses is what quitting would stop for good, the threads coming back:
// turns under way (an agent or a helper working, or waiting on you), the
// agents whose background tasks or subagents run on after their turn, and
// the reviews with nvim open in them, whose unsaved edits go.
func (e *Env) quitLoses(rows []session.Row, now int64) (work, bg, editing int) {
	for _, r := range rows {
		switch {
		case r.MidTurn(now):
			work++
		case r.BackgroundWork():
			bg++
		}
		if e.editing(r.Pane) {
			editing++
		}
	}
	return work, bg, editing
}

// quitNow quits the session, rows its agents as they were when you chose
// to.
func (e *Env) quitNow(rows []session.Row) error {
	// Quitting is not closing: a thread whose agent you exited comes back
	// with the rest, as the card says (unless the quit fails).
	undo := e.KeepExited(rows)
	if err := e.Mux().Quit(); err != nil {
		undo()
		return errors.New("could not quit " + e.Session + " in Rex")
	}
	return nil
}
