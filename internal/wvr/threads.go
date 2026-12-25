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
	"github.com/robbowland/weaver/internal/adapter"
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
// places: <skey>_<digits> only, so session "a" never counts "a_b"'s. One 30 s
// old is left out: its pane closed before its agent took the record.
func (e *Env) openingRecords() []string {
	ms, _ := filepath.Glob(e.threadsNew() + "/" + e.SKey + "_*/thread.json")
	var out []string
	for _, m := range ms {
		if tok := strings.TrimPrefix(filepath.Base(filepath.Dir(m)), e.SKey+"_"); cli.Digits(tok) {
			if s, err := os.Stat(m); err == nil && time.Since(s.ModTime()) < 30*time.Second {
				out = append(out, m)
			}
		}
	}
	return out
}

func token() string {
	var b [2]byte
	rand.Read(b[:])
	return strconv.FormatInt(time.Now().Unix(), 10) + strconv.Itoa(os.Getpid()) + strconv.Itoa(int(b[0])<<8|int(b[1]))
}

// numLock serialises numbering threads (store.Lock: one whose holder has
// gone is taken over).
func (e *Env) numLock() func() {
	bestEffort(os.MkdirAll(e.StateDir, 0o755))
	return store.Lock(e.StateDir + "/" + e.SKey + ".num")
}

// threadNum is the lowest number none of this session's threads has (those
// being opened included), and the numbers taken.
func (e *Env) threadNum() (int, map[int]bool) {
	used := map[int]bool{}
	for _, f := range append(e.SessionFiles("thread"), e.openingRecords()...) {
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
// (its balancing on creation), not one it is shown made. A thread that was
// in pane was opens in that one's session, if Rex brought it back.
func (e *Env) threadTab(tok, dir, name, label string, nofocus bool, was mux.PaneID) (mux.WindowID, bool) {
	tab, agentPane, total, err := e.Mux().ReopenSession(was, name, mux.NewWindow{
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
		err := errors.New("its helpers may be in its session")
		if was == "" {
			err = e.Mux().CloseSession(agentPane)
		}
		if err == nil {
			return "", false
		}
		fmt.Fprintf(os.Stderr, "weaver: failed to add the review panel or close the agent, keeping pane %s: %v\n", agentPane, err)
	}
	if !nofocus {
		e.Mux().Focus(agentPane)
	}
	// Rex sizes a window no app has shown yet at 80 columns, and the app may
	// be showing one Rex brought back: its widths once it has.
	if !nofocus || was != "" {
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
	e.fetchStart(repo)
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
// @ as the branch it means from here (atBranch); "" when it names no branch
// (a SHA, a tag, a detached HEAD): the default branch.
func baseBranch(repo, here, base string) string {
	if base == "@" || base == "HEAD" {
		base = atBranch(repo, here)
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
	a, ok := adapter.Lookup(agent.Recorded(fm.Agent))
	if !ok {
		return "", fmt.Errorf("unknown agent %q", fm.Agent)
	}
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
	// Until its record names its worktree, nothing removes that one.
	started, err := e.starting()
	if err != nil {
		return "", fmt.Errorf("a worktree is being removed: %w", err)
	}
	defer started()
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
		branch = branchFor(fm, about)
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
	// environment). Each start applies its mode.
	rec := store.Thread{ID: cmp.Or(fm.ID, store.NewThreadID()), Num: n, Agent: a.Kind, Cmd: a.Command, Profile: new(a.Profile()), Name: name, Task: task, Repo: fm.Repo, Branch: branch, Worktree: dir,
		Here: fm.Where == WhereHere, Created: time.Now().Unix(), Base: cmp.Or(prBase, baseBranch(fm.Repo, fm.Here, base)), Title: title,
		Item: ti, Mode: fm.Mode}
	if store.Write(d+"/thread.json", rec) != nil {
		unlock()
		return "", errors.New("cannot write the thread record")
	}
	unlock()
	// Its window has its label from the start, not once its agent first
	// reports.
	wl := session.ThreadLabel(n, label, dir)
	tab, ok := e.threadTab(tok, dir, session.SessionLabel(n, label), wl, nofocus, "")
	if !ok {
		os.RemoveAll(d)
		if created {
			return "", fmt.Errorf("could not open the session for %s in Rex (its new worktree stays: %s)", name, dir)
		}
		return "", fmt.Errorf("could not open the session for %s in Rex", name)
	}
	e.rememberRepo(fm.Repo)
	e.rememberTeamRepo(ti, fm.Repo)
	// The boards show it now, not at its agent's first hook.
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

// atBranch is the branch @ means: the one checked out in checkoutAt(repo,
// here); "" on a detached HEAD.
func atBranch(repo, here string) string {
	b, _ := git.Line(checkoutAt(repo, here), "symbolic-ref", "--quiet", "--short", "HEAD")
	return b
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
// Thread.Context supplies the work item on every start.
func (e *Env) AgentPane(tok string) error {
	pane := e.MyPane
	d := e.opening(tok)
	fresh := tok != "" && pane != "" && files.Exists(d+"/task")
	resume := tok != "" && pane != "" && files.Exists(d+"/resume")
	if !fresh && !resume {
		// Enter on an exited pane resumes without repeating the original task.
		th, err := store.ReadThread(e.ThreadFile(pane))
		if err != nil {
			return err
		}
		var st agent.Record // none when its agent never reported
		store.UpdateState(e.StateFile(pane), func(r *agent.Record) {
			in := r.Pane
			*r = r.Resumed(time.Now().Unix())
			r.Pane = in
			st = *r
		})
		th.Agent = cmp.Or(th.Agent, st.Agent)
		return e.startAgain(th, st, cmp.Or(st.SessionID, th.SessionID))
	}

	// Only a readable record establishes which CLI may receive the task
	// and what mode it must run in. Keep the handoff intact on failure.
	th, err := store.ReadThread(d + "/thread.json")
	if err != nil {
		return err
	}
	paneNum, _ := cli.Atoi(string(pane))
	pn := jsonx.Int(paneNum)
	th.Pane = &pn
	if fresh {
		task, err := os.ReadFile(d + "/task")
		if err != nil {
			return err
		}
		about, err := takeContext(d, e.StateDir, th)
		if err != nil {
			return err
		}
		start, err := agentLaunch(th, adapter.Launch{Name: th.Name, Task: string(task), Context: about})
		if err != nil {
			return err
		}
		th.SessionID, th.ConvName = start.SessionID, start.Name
		if err := errors.Join(files.WriteAtomic(th.PromptFile(e.StateDir), task), store.Write(e.ThreadFile(pane), th)); err != nil {
			return err
		}
		if os.Remove(d+"/task") != nil {
			return errors.New("cannot take the task from " + d)
		}
		os.RemoveAll(d)
		return runAgent(start)
	}

	sid, err := files.FirstLine(d + "/resume")
	if err != nil {
		return err
	}
	st, err := store.ReadState(d + "/state.json")
	if err != nil {
		return err
	}
	lost, err := files.FirstLine(d + "/lost")
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	st.Pane = pn
	sf := e.StateFile(pane)
	if err := store.Write(e.ThreadFile(pane), th); err != nil {
		return err
	}
	if err := store.Write(sf, st); err != nil {
		// GC would save the pane's record as a second copy, without the
		// hold or note. A restart has no lost record and keeps its own.
		if lost != "" {
			return errors.Join(err, os.Remove(e.ThreadFile(pane)))
		}
		return err
	}
	if lost != "" {
		// Of two panes that resume one thread, only one removes its record.
		if err := os.Remove(lost); err != nil {
			return errors.Join(fmt.Errorf("already resumed: %w", err), os.Remove(e.ThreadFile(pane)), os.Remove(sf), os.RemoveAll(d))
		}
	}
	os.RemoveAll(d)
	e.PushStatus() // the boards still list it as lost
	return e.startAgain(th, st, sid)
}

// startAgain starts thread th's agent, whose state is st, again.
func (e *Env) startAgain(th store.Thread, st agent.Record, sid string) error {
	start, err := agentLaunch(th, e.launchAgain(th, st, sid))
	if err != nil {
		return err
	}
	return runAgent(start)
}

// launchAgain resumes conversation sid of thread th. One that has had no
// turn, and that its CLI has not saved, starts as it first did: with its
// first prompt, under the same ID.
func (e *Env) launchAgain(th store.Thread, st agent.Record, sid string) adapter.Launch {
	resume := adapter.Launch{Resume: sid, Context: th.Context(e.StateDir)}
	a, _ := adapter.Lookup(agent.Recorded(th.Agent))
	first, err := os.ReadFile(th.PromptFile(e.StateDir))
	if err != nil || st.Turn > 0 || a.Saved == nil || a.Saved(a.Dir(*cmp.Or(th.Profile, new(""))), sid) {
		return resume
	}
	return adapter.Launch{SessionID: sid, Name: cmp.Or(th.ConvName, th.Name), Task: string(first), Context: resume.Context}
}

func agentLaunch(th store.Thread, in adapter.Launch) (adapter.Invocation, error) {
	a, ok := adapter.Lookup(agent.Recorded(th.Agent))
	if !ok {
		return adapter.Invocation{}, fmt.Errorf("unknown agent %q", th.Agent)
	}
	in.Mode, in.Command = th.Mode, cmp.Or(th.Cmd, a.Command)
	start := a.Launch(in)
	// Rex's hook in the agent uses this variable to have Rex start the agent
	// again after a restart. Only weaver does that for a thread, and it leaves
	// alone a conversation it finds running already.
	start.Env = slices.DeleteFunc(a.Environ(os.Environ(), th.Profile), func(kv string) bool { return strings.HasPrefix(kv, "OSC7577_TOKEN=") })
	if len(start.Args) == 0 {
		return start, fmt.Errorf("no command for %s", a.Kind)
	}
	return start, nil
}

func runAgent(start adapter.Invocation) error {
	cmd := exec.Command(start.Args[0], start.Args[1:]...)
	if cmd.Err != nil {
		return &cli.ExitError{Code: 127, Err: errors.New(start.Args[0] + " is not installed")}
	}
	rex.Close()
	return fmt.Errorf("%s: %w", cmd.Args[0], syscall.Exec(cmd.Path, cmd.Args, start.Env))
}

// takeContext keeps the work item for later starts and for agents that
// read it from the thread in their first hook.
func takeContext(d, stateDir string, th store.Thread) (string, error) {
	b, err := os.ReadFile(d + "/context")
	if errors.Is(err, os.ErrNotExist) {
		if th.Item != nil {
			return "", nil // the work item and its rules are already in the task
		}
		return th.Context(stateDir), nil
	}
	if err != nil {
		return "", err
	}
	return string(b), files.WriteAtomic(th.ContextFile(stateDir), b)
}

// threadRestore brings lost thread lf back (threadReopen). Its pane removes
// lf once it has saved the thread as its own (AgentPane), so a resume that
// dies before then loses nothing.
func (e *Env) threadRestore(lf string, nofocus bool) (string, error) {
	lo, err := store.ReadLost(lf)
	if errors.Is(err, os.ErrNotExist) || e.beingResumed(lf) {
		return "", fmt.Errorf("%s: already resumed", filepath.Base(lf))
	}
	if err != nil {
		return "", fmt.Errorf("%s: unreadable: %w", filepath.Base(lf), err)
	}
	tok := token()
	d := e.opening(tok)
	if err := files.WriteAtomic(d+"/lost", []byte(lf+"\n")); err != nil {
		return "", err
	}
	msg, err := e.threadReopen(tok, lo, nofocus)
	if err != nil {
		os.RemoveAll(d)
	}
	return msg, err
}

// beingResumed is whether a thread being opened is lost thread lf.
func (e *Env) beingResumed(lf string) bool {
	return slices.ContainsFunc(e.openingRecords(), func(f string) bool {
		lost, _ := files.FirstLine(filepath.Dir(f) + "/lost")
		return lost == lf
	})
}

// threadReopen opens thread lo in a window like `wvr new` makes (its
// records in the meeting place new/<skey>_<tok>, made by the caller), in
// its directory (store.Lost.Dir), whose agent resumes its conversation.
// It keeps its number when free; its state carries on.
func (e *Env) threadReopen(tok string, lo store.Lost, nofocus bool) (string, error) {
	started, err := e.starting()
	if err != nil {
		return "", fmt.Errorf("a worktree is being removed: %w", err)
	}
	defer started()
	d := e.opening(tok)
	st, th := lo.State, lo.Thread
	sid := oneline.Line(st.SessionID)
	dir := oneline.Line(lo.Dir())
	nm := oneline.Line(th.Name)
	if nm == "" {
		nm = "thread"
	}
	if !files.IsDir(dir) {
		t := tildify(dir)
		if t != "" {
			t += " "
		}
		return "", fmt.Errorf("%s: its directory %sis gone", nm, t)
	}
	// Another thread may have taken its worktree while it was held or lost.
	if th.Worktree != "" && !th.Here {
		if p, other := e.runningThread(func(t store.Thread) bool { return t.Worktree == th.Worktree }); p != "" {
			return "", fmt.Errorf("%s: thread %02d works in its worktree now: close or hold that one first", nm, other.Num)
		}
	}
	// One running elsewhere is refused, not resumed beside it: two
	// processes would interleave one conversation.
	if !waitForAgentExit(string(st.Pid), st.ProcStart) {
		return "", fmt.Errorf("%s: its agent (pid %s) is still running: resume it once that has exited", nm, st.Pid)
	}
	th.Agent = agent.Recorded(th.Agent, st.Agent)
	a, ok := adapter.Lookup(th.Agent)
	if !ok {
		return "", fmt.Errorf("unknown agent %q", th.Agent)
	}
	th.Profile = cmp.Or(th.Profile, new(a.Profile()))
	if th.Agent == agent.Claude && sid != "" {
		if pid := session.ClaudeRunning(a.Dir(*th.Profile))[sid]; pid != "" {
			return "", fmt.Errorf("%s runs in Claude Code (pid %s) outside this session: /exit it there, then resume it", nm, pid)
		}
	}
	unlock := e.numLock()
	n, used := e.threadNum()
	if th.Num > 0 && !used[th.Num] {
		n = th.Num
	}
	t2 := th
	t2.Cmd, t2.Num, t2.Pane = a.Command, n, nil
	if err := e.writeResume(d, t2, st, sid); err != nil {
		unlock()
		return "", fmt.Errorf("%s: %v", nm, err)
	}
	unlock()
	t := cmp.Or(oneline.Line(th.Shown(st.Title)), nm)
	tab, ok := e.threadTab(tok, dir, session.SessionLabel(n, t), session.ThreadLabel(n, t, dir), nofocus, e.paneBefore(th))
	if !ok {
		return "", fmt.Errorf("%s: Rex could not open its session", nm)
	}
	return fmt.Sprintf("weaver: resumed %s in %s (window %s)", nm, tildify(dir), tab), nil
}

// paneBefore is the pane lost thread th was in; "" when it was in none, or
// another agent has started there since.
func (e *Env) paneBefore(th store.Thread) mux.PaneID {
	if th.Pane == nil {
		return ""
	}
	p := mux.PaneID(strconv.Itoa(int(*th.Pane)))
	if files.Exists(e.StateFile(p)) {
		return ""
	}
	return p
}

// writeResume leaves thread th's records in meeting place d for its agent's
// pane (AgentPane) to take as it resumes conversation sid: the record, its
// state as a resumed agent starts it (agent.Record.Resumed), its life the
// pane's to give, and the session id.
func (e *Env) writeResume(d string, th store.Thread, st agent.Record, sid string) error {
	th.Agent = agent.Recorded(th.Agent, st.Agent)
	st.Agent = th.Agent
	if store.Write(d+"/thread.json", th) != nil ||
		store.Write(d+"/state.json", st.Resumed(time.Now().Unix())) != nil ||
		os.WriteFile(d+"/resume", []byte(sid+"\n"), 0o644) != nil {
		return errors.New("cannot write its records")
	}
	return nil
}

// ResumeSession brings every thread this session lost back, in their
// numbers' order, leaving you where you are; it returns how many it could
// not.
func (e *Env) ResumeSession() (failed int) {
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
			failed++
		}
	}
	return failed
}

// Resume is `wvr resume [--all | --forget [--yes]] [WHICH]`.
func (e *Env) Resume(args []string) error {
	all, drop, yes, which := false, false, false, ""
	usage := "usage: wvr resume [--all | --forget [--yes]] [id | session-id | name | number]"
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
			fmt.Printf("%3s  %-32s %-28s %4s ago  %s%s\n", r.Num, r.Name, wh, age(now-lost), r.Target, held)
		}
		fmt.Println("wvr resume ID (or name, number or session ID) brings one back. --all skips held threads.")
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
		r, err := selectLost(rows, which, true)
		if err != nil {
			return err
		}
		if r.File != "" {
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
			fmt.Fprint(t, cardRow(cardPad, "forget", CBold+nm+COff))
			fmt.Fprint(t, cardRow(cardPad, "", CGrey+"weaver stops offering it; its conversation stays"+COff))
			fmt.Fprint(t, cardRow(cardPad, "", CGrey+"its worktree goes once nothing in it is unsaved"+COff))
			fmt.Fprint(t, "\n")
			c := choose(t, cardPad, []choice{{"y", "forget"}, {"n", "keep"}}, 1)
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
	var failed []error
	for _, f := range match {
		msg, err := e.threadRestore(f, false)
		if err != nil {
			failed = append(failed, err)
			continue
		}
		fmt.Println(msg)
	}
	e.PushStatusAndLabels()
	return errors.Join(failed...)
}

// cardPad is a card's left margin, and cardText how wide its text may be:
// 64 columns in all, less the label's.
const (
	cardPad  = "  "
	cardText = 56
)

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
	fmt.Fprint(out, closeCard(cardPad, cs, takes))
	if !yes {
		fmt.Fprint(out, "\n")
		ch := []choice{{"y", "close"}, {"n", "keep"}}
		if offer {
			ch = []choice{{"y", "close"}, {"k", "close, keep the worktree" + plural(worktrees)}, {"n", "cancel"}}
		}
		// Enter takes the last: the one that closes nothing.
		switch k := choose(tty, cardPad, ch, len(ch)-1); {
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
		if err := e.outside(append([]string{"_close"}, last...)...); err != nil {
			return err
		}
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
	// Its worktree may go only if weaver made it, for this thread or another,
	// and nothing would be lost.
	th := c.thread
	if hasDir(e.worktreesMade(), th.Worktree) {
		tilde := formPath(th.Worktree)
		if why := e.worktreeRemovable(th.Worktree, agentPane, c.panel, e.MyPane); why != "" {
			c.keep = tilde + " " + CDim + "·" + COff + CGrey + " " + why
		} else {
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
		card += cardRow(pad, "", "and its worktree "+formPath(c.thread.Worktree)+" "+CGrey+"· branch "+cmp.Or(branchOf(c.thread), "?")+" stays"+COff)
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
func (e *Env) outside(args ...string) error {
	bestEffort(os.MkdirAll(e.StateDir, 0o755))
	signal.Ignore(syscall.SIGHUP, syscall.SIGTERM)
	c := exec.Command(e.Self, args...)
	c.Env = append(os.Environ(), "REX_BLOCK=")
	if f, err := os.OpenFile(e.StateDir+"/close.log", os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644); err == nil {
		c.Stdout, c.Stderr = f, f
	}
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return c.Start()
}

func (e *Env) endAgentPane(agent mux.PaneID, ends string) error {
	if ends != "" {
		if ends == e.RexHere {
			e.showHome()
		}
		return e.gone(agent, e.Mux().CloseSession(agent))
	}
	ps, _ := e.Mux().Panes()
	if ap, ok := session.PaneIn(ps, agent); ok {
		if _, cur, home := e.where(); cur.ID == ap.Window && home != ap.Window {
			e.selectHome(home)
		}
	}
	return e.gone(agent, e.Mux().Close(agent))
}

// gone is err, what ending pane p came to, or nil when Rex no longer lists
// p. A close that was killed can have ended it before this one.
func (e *Env) gone(p mux.PaneID, err error) error {
	if err == nil {
		return nil
	}
	ps, listErr := e.Mux().Panes()
	if _, listed := session.PaneIn(ps, p); listErr != nil || listed {
		return err
	}
	return nil
}

func waitForAgentExit(pid, start string) bool {
	for i := 0; i < 50 && pid != "" && process.StillRuns(pid, start, nil); i++ {
		time.Sleep(100 * time.Millisecond)
	}
	return pid == "" || !process.StillRuns(pid, start, nil)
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
	var rc error
	exited := false
	err := e.CloseAgent(sf, func() error {
		if err := e.endAgentPane(agent, ends); err != nil {
			return err
		}
		if ends == "" && nv != "" {
			rc = e.gone(nv, e.Mux().Close(nv))
		}
		return nil
	}, func() bool {
		exited = waitForAgentExit(pid, start)
		return exited
	})
	if err != nil {
		return fmt.Errorf("could not close agent in pane %s: %w", agent, err)
	}
	if cli.Digits(tok) {
		os.RemoveAll(e.opening(tok))
	}
	if !exited {
		fmt.Fprintf(os.Stderr, "weaver: the agent (pid %s) is still running; its worktree stays\n", pid)
	}
	if remove == "1" && exited && rc == nil {
		kept, err := e.removeWorktree(dir, repo, 5*time.Second, os.Stdout)
		if err != nil {
			rc = err
		} else {
			e.forgetWorktree(dir)
			fmt.Println("weaver: removed " + tildify(dir) + keptSays(kept))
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
	rows, now, known := e.QuitRows()
	if known && !yes {
		if err := e.askQuit(e.Session, rows, now); err != nil {
			return err
		}
		// An agent may have exited while the card was open.
		rows, _, known = e.QuitRows()
	}
	if !known {
		return errors.New("could not check the threads to keep before quitting")
	}
	return e.quitNow(rows)
}

// askQuit asks on the terminal whether to quit session name, showing what
// comes back (its threads) and what stops: cli.ErrCancelled unless you
// answer y.
func (e *Env) askQuit(name string, rows []session.Row, now int64) error {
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
	fmt.Fprint(t, cardRow(cardPad, "quit", CBold+name+COff+" "+CDim+"·"+COff+" "+CGrey+"every agent and review in it"+COff))
	if threads > 0 {
		fmt.Fprint(t, cardRow(cardPad, "kept", strconv.Itoa(threads)+" thread"+plural(threads)+" "+CDim+"·"+COff+" "+CGrey+back+COff))
	}
	if work > 0 {
		s := "s"
		if work != 1 {
			s = ""
		}
		fmt.Fprint(t, cardRow(cardPad, "", CGrey+strconv.Itoa(work)+" working: the turn"+plural(work)+" stop"+s+COff))
	}
	if bg > 0 {
		fmt.Fprint(t, cardRow(cardPad, "", CGrey+strconv.Itoa(bg)+" with work in the background: it stops"+COff))
	}
	if editing > 0 {
		fmt.Fprint(t, cardRow(cardPad, "", CRed+"nvim is open in "+strconv.Itoa(editing)+" review"+plural(editing)+": unsaved edits go"+COff))
	}
	fmt.Fprint(t, "\n")
	c := choose(t, cardPad, []choice{{"y", "quit"}, {"n", "keep"}}, 1)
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

// quitNow needs the session's current rows to keep exited threads.
func (e *Env) quitNow(rows []session.Row) error {
	// Quitting is not closing: a thread whose agent you exited comes back
	// with the rest, as the card says (unless the quit fails).
	undo, err := e.KeepExited(rows)
	if err != nil {
		return err
	}
	if err := e.Mux().Quit(); err != nil {
		undo()
		return errors.New("could not quit " + e.Session + " in Rex")
	}
	return nil
}
