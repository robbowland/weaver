package wvr

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
	"github.com/robbowland/weaver/internal/mux"
	"github.com/robbowland/weaver/internal/oneline"
	"github.com/robbowland/weaver/internal/process"
	"github.com/robbowland/weaver/internal/session"
	"github.com/robbowland/weaver/internal/store"
	"golang.org/x/term"
)

// The new-thread form (`wvr new`, n on the board, Alt N): the thread it
// would start (form), what its rows say of that, and the pickers that change
// it. Its screen is formbox.go's.

// form is the thread the form would start: its name as you edited it
// (empty: formName's), the repository (its main checkout; empty: not in
// one), Here (the checkout "this checkout" means), the branch as you edited
// it (empty: from the task), Where (worktree | here), the base (empty: the default), Mode (review: read-only; empty: work) and
// the work item it starts from.
type form struct {
	// ID is the thread's it makes, when that is known before (behindJob).
	ID     string     `json:"id,omitempty"`
	Agent  agent.Kind `json:"agent,omitempty"`
	Name   string     `json:"name,omitempty"`
	Repo   string     `json:"repo"`
	Here   string     `json:"here"`
	Branch string     `json:"branch"`
	Where  Where      `json:"where"`
	Base   string     `json:"base"`
	Mode   items.Mode `json:"mode,omitempty"`
	Item   *items.Box `json:"item,omitempty"`
	// Link is why a link in the task gives no item, shown in its place.
	Link string `json:"-"`
}

// formName is the name the thread starts with: the form's, else (one from
// an item) the item's, "#45 Add a flag", or read-only "review :: #45 Add a
// flag"; "" for its agent's title.
func formName(fm form) string {
	if fm.Name != "" || fm.Item == nil {
		return fm.Name
	}
	n := threadItem(fm.Item.Item).Name()
	if fm.Mode == items.ModeReview {
		n = "review :: " + n
	}
	return n
}

func tildify(p string) string {
	h := os.Getenv("HOME")
	switch {
	case p == h:
		return "~"
	case strings.HasPrefix(p, h+"/"):
		return "~" + p[len(h):]
	}
	return p
}

// formPath is a path as the form shows it: with ~, and only its last two
// parts when long.
func formPath(p string) string {
	t := tildify(p)
	if ansi.StringWidth(t) > 40 {
		d := p[:max(strings.LastIndexByte(p, '/'), 0)]
		t = "…/" + filepath.Base(d) + "/" + filepath.Base(p)
	}
	return t
}

// Only new threads take the default. Older records without an agent are Claude's.
func defaultAgent() agent.Kind {
	if k := os.Getenv("WEAVER_AGENT"); k != "" {
		return agent.Kind(k)
	}
	for _, a := range adapter.All() {
		if a.Installed() {
			return a.Kind
		}
	}
	return agent.Claude
}

func agentChoices() string {
	var names []string
	for _, a := range adapter.All() {
		names = append(names, string(a.Kind))
	}
	return strings.Join(names, " or ")
}

// fetchFile is where repo's fetch keeps its state: .pid while it runs, .rc
// (git's status, or "none") once done.
func (e *Env) fetchFile(repo string) string {
	return e.StateDir + "/fetch/" + strings.ReplaceAll(repo, "/", "%")
}

// fetchStart fetches repo's remote in the background, unless that is under
// way or succeeded in the last minute. Its own session, so ssh can never ask
// for a passphrase on the form's terminal.
func (e *Env) fetchStart(repo string) {
	if repo == "" {
		return
	}
	f := e.fetchFile(repo)
	if os.MkdirAll(filepath.Dir(f), 0o755) != nil {
		return
	}
	if _, ok := fetchRuns(f); ok {
		return
	}
	if rc, err := files.FirstLine(f + ".rc"); err == nil && rc == "0" {
		if st, err := os.Stat(f + ".rc"); err == nil && time.Since(st.ModTime()) < time.Minute {
			return
		}
	}
	os.Remove(f + ".rc")
	os.Remove(f + ".pid")
	rm := git.PreferredRemote(repo)
	if rm == "" {
		bestEffort(os.WriteFile(f+".rc", []byte("none\n"), 0o644))
		return
	}
	c := exec.Command(e.Self, "_fetch", repo, rm, f)
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if c.Start() == nil {
		// Its pid, and when it started: a pid taken again by another
		// process (this fetch killed, the machine shut down) is no fetch.
		pid := c.Process.Pid
		bestEffort(os.WriteFile(f+".pid", []byte(strconv.Itoa(pid)+"\n"+process.Starts([]int{pid})[pid]+"\n"), 0o644))
		bestEffort(c.Process.Release())
	}
}

// fetchRuns is the pid of the fetch whose files are f.*, while it runs:
// the process its .pid names, started when it says (process.StillRuns).
func fetchRuns(f string) (int, bool) {
	b, err := os.ReadFile(f + ".pid")
	if err != nil {
		return 0, false
	}
	pid, start, _ := strings.Cut(strings.TrimSpace(string(b)), "\n")
	n, ok := cli.Atoi(pid)
	return n, ok && n > 1 && process.StillRuns(pid, strings.TrimSpace(start), nil)
}

// Fetch is `wvr _fetch REPO REMOTE FETCHF`: the fetch itself.
func (e *Env) Fetch(repo, remote, f string) {
	c := exec.Command("git", "-C", repo, "fetch", "--prune", "--quiet", remote)
	c.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if ef, err := os.Create(f + ".err"); err == nil {
		c.Stderr = ef
		defer func() { _ = ef.Close() }()
	}
	rc := 0
	if err := c.Run(); err != nil {
		rc = 1
		if x, ok := err.(*exec.ExitError); ok {
			rc = x.ExitCode()
		}
	}
	bestEffort(files.WriteAtomic(f+".rc", []byte(strconv.Itoa(rc)+"\n")))
	os.Remove(f + ".pid")
}

// formField is one of the form's rows: its id (what enter and a click on it
// change), its label, and its value, coloured.
type formField struct{ id, label, col string }

// formFields are the choices of the thread fm would start, for the task
// typed so far.
func (e *Env) formFields(fm form, task string) []formField {
	var fs []formField
	add := func(id, l, c string) { fs = append(fs, formField{id, l, c}) }
	if n := formName(fm); n != "" {
		add("name", "name", ansi.Truncate(n, 56, "…"))
	} else {
		add("name", "name", CGrey+"its agent's title"+COff)
	}
	if fm.Item != nil {
		it := fm.Item.Item
		add("from", "from", CBold+it.Label()+COff+"  "+ansi.Truncate(it.Content().Title, 56, "…"))
		if fm.Mode == items.ModeReview {
			add("mode", "mode", "review  "+CGrey+"read-only"+COff)
		} else {
			add("mode", "mode", "work")
		}
	} else if fm.Link != "" {
		add("from", "from", CGrey+fm.Link+COff)
	}
	if fm.Repo != "" {
		t := formPath(fm.Repo)
		add("repo", "repo", CBold+filepath.Base(fm.Repo)+COff+"  "+CGrey+t+COff)
	} else {
		add("repo", "repo", CGrey+noRepo(fm)+COff)
	}
	if fm.Where == WhereHere {
		cur, _ := git.Line(fm.Here, "symbolic-ref", "--short", "-q", "HEAD")
		if cur == "" {
			cur = "this directory"
		}
		t := formPath(fm.Here)
		add("where", "where", cur+"  "+CGrey+t+COff)
		// The rows stay, so nothing below moves: they say why they do not
		// apply, and choosing one makes it a new worktree again.
		add("branch", "branch", cur+"  "+CGrey+"the checkout's"+COff)
		add("base", "base", CDim+"-"+COff+"  "+CGrey+"it works where it is"+COff)
	} else {
		add("where", "where", "new worktree")
		br := branchFor(fm, task)
		var m git.Refs
		if fm.Repo != "" {
			m = git.RefFacts(fm.Repo, br)
		}
		switch {
		case br == "":
			add("branch", "branch", CGrey+"from the task"+COff)
			e.baseRow(fm, m, add)
		case fm.Repo != "" && (m.HasBranch(br) ||
			func() bool {
				rm := git.PreferredRemote(fm.Repo)
				return rm != "" && m.HasRemoteBranch(rm, br)
			}()):
			add("branch", "branch", br+"  "+CGrey+"exists: continue on it"+COff)
			add("base", "base", CDim+"-"+COff+"  "+CGrey+"it carries on from the branch"+COff)
		default:
			add("branch", "branch", br)
			e.baseRow(fm, m, add)
		}
	}
	add("agent", "agent", string(fm.Agent))
	return fs
}

// formGhost is the task's placeholder: an item's thread may start with
// none.
func formGhost(fm form) string {
	if fm.Item != nil {
		return "what should the agent do? (nothing: it waits for you)"
	}
	return "what should the agent do?"
}

// formGroup is the group each row is in, a blank line between groups only:
// what the thread is, where it works, who works. Nearness says what belongs
// together, and a terminal's least gap is a whole line.
var formGroup = map[string]int{"name": 1, "from": 1, "mode": 1, "repo": 2, "where": 2, "branch": 2, "base": 2, "agent": 3}

// formKeys are the keys that change each row's choice from anywhere in the
// form.
var formKeys = map[string]string{"name": "alt+n", "repo": "ctrl+r", "where": "alt+w", "branch": "alt+b", "base": "alt+B", "from": "alt+l", "mode": "alt+m", "agent": "alt+c"}

// formGap is the room between the form's footer hints.
const formGap = 3

// baseRow is the form's base row: where the new branch starts, and how the
// fetch is going.
func (e *Env) baseRow(fm form, m git.Refs, add func(id, l, c string)) {
	if fm.Base != "" {
		note := ""
		switch fm.Base {
		case "@":
			note = "the HEAD of " + cmp.Or(atBranch(fm.Repo, fm.Here), "this checkout")
		case "^":
			note = "the local default branch"
		}
		c := fm.Base
		if note != "" {
			c += "  " + CGrey + note + COff
		}
		add("base", "base", c)
		return
	}
	if fm.Repo == "" {
		add("base", "base", CDim+"-"+COff+"  "+CGrey+"no repository"+COff)
		return
	}
	v, note := "", ""
	if rm := git.PreferredRemote(fm.Repo); rm == "" {
		v, note = m.LocalDefault(""), "local: no remote"
		if v == "" {
			v = "the default branch"
		}
	} else {
		v = m.RemoteDefault(rm)
		if v == "" {
			v = rm
		}
		f := e.fetchFile(fm.Repo)
		rc, _ := files.FirstLine(f + ".rc")
		_, fetching := fetchRuns(f)
		switch {
		case rc == "0":
			note = "fetched"
		case rc != "":
			v, note = m.LocalDefault(rm), "local: could not fetch "+rm
			if v == "" {
				v = "the default branch"
			}
		case fetching:
			note = "fetching…"
		}
	}
	c := v
	if note != "" {
		c += "  " + CGrey + note + COff
	}
	add("base", "base", c)
}

// newFormLabel is the new-thread form's label: a review says so.
func newFormLabel(fm form) string {
	if fm.Mode == items.ModeReview {
		return formLabel("REVIEW")
	}
	return formLabel("NEW THREAD")
}

// formLabel is a form's border label in the board's grammar:
// [ WEAVER :: WHAT ], the brackets and :: faint, WEAVER in ink, what grey.
func formLabel(what string) string {
	return " " + CDim + "[" + COff + " " + CBold + CInk + "WEAVER" + COff + " " + CDim + "::" + COff + " " + CGrey + what + COff +
		" " + CDim + "]" + COff + " "
}

var formFzf = []string{"--border", "sharp", "--border-label-pos", "3", "--footer-border", "none", "--pointer", " ", "--marker", " ", "--no-info", "--no-separator", "--ansi", "--height", "100%", "--highlight-line", "--scrollbar", "│"}

// pickHints are a picker's footer, pickFooter as it shows.
var (
	pickHints  = []choice{{"⏎", "PICK"}, {"↑↓", "MOVE"}, {"esc", "BACK"}}
	pickFooter = hintLine(pickHints, 3)
)

// branchFor is the branch of a thread in a worktree of its own: the one you
// named, or its item, else one named after what it is about, and new, so
// that threads whose tasks begin alike each have their own.
func branchFor(fm form, about string) string {
	if fm.Branch != "" {
		return fm.Branch
	}
	return git.FreeBranch(fm.Repo, items.Slugify(about))
}

// noRepo is why the form has no repository.
func noRepo(fm form) string {
	if fm.Item != nil {
		return "no checkout of " + fm.Item.Item.Label() + "'s repository known"
	}
	return "not in a git repository"
}

// checkThread: can a thread start from task and the form's fields? Why
// not, or "".
func checkThread(task string, fm form) string {
	if strings.TrimSpace(task) == "" && fm.Item == nil {
		return "say what the agent should do"
	}
	if a, ok := adapter.Lookup(fm.Agent); !ok || !a.Installed() {
		return string(fm.Agent) + " is not installed"
	}
	if fm.Where == WhereHere {
		if st, err := os.Stat(fm.Here); err != nil || !st.IsDir() {
			return "no such directory: " + fm.Here
		}
		return ""
	}
	if fm.Repo == "" {
		return noRepo(fm) + ": pick one (ctrl+r), or work in this directory (alt+w)"
	}
	br := branchFor(fm, task)
	switch {
	case br == "":
		return "name the branch (alt+b): the task has no letters to name it after"
	case exec.Command("git", "check-ref-format", "--branch", br).Run() != nil:
		return "not a valid branch name: " + br
	}
	switch {
	case fm.Base == "" || fm.Base == "@" || fm.Base == "^" || strings.HasPrefix(fm.Base, "pr:") || strings.HasPrefix(fm.Base, "mr:"):
	case !git.OK(fm.Repo, "rev-parse", "--verify", "--quiet", fm.Base+"^{commit}"):
		return "no such base: " + fm.Base
	}
	return ""
}

// New is `wvr new [options] [TASK]`: a thread for TASK (or, without
// one, the form's), its worktree and its session. Outside it, in the
// weaver session.
func (e *Env) New(args []string) error {
	var nameArg, repoArg, branch, base, itemArg string
	var from mux.PaneID
	var where Where
	var itemKind items.GitHubKind
	var task []string
	nofocus, edit := false, false
	mode := items.ModeWork
	kind := defaultAgent()
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "--agent", "--name", "--repo", "--from", "--branch", "-b", "--base", "--pr", "--issue":
			if i+1 >= len(args) {
				return errors.New(a + " needs a value")
			}
			v := args[i+1]
			switch a {
			case "--agent":
				kind = agent.Kind(v)
			case "--name":
				nameArg = oneline.Line(strings.TrimSpace(v))
			case "--repo":
				repoArg = v
			case "--from":
				p, ok := e.parsePane(v)
				if !ok {
					return errNoPane(v)
				}
				from = p
			case "--branch", "-b":
				branch = v
			case "--base":
				base = v
			case "--pr", "--issue":
				itemArg, itemKind = v, items.GitHubKind(strings.TrimPrefix(a, "--"))
			}
			i++
		case "--review":
			mode = items.ModeReview
		case "--here":
			where = WhereHere
		case "--worktree":
			where = WhereWorktree
		case "--no-focus":
			nofocus = true
		case "--edit", "-e":
			edit = true
		case "--":
			task = append(task, args[i+1:]...)
			i = len(args)
		case "-h", "--help":
			return cli.ErrHelp
		default:
			if strings.HasPrefix(a, "-") {
				return errors.New("unknown option: " + a + " (see wvr help)")
			}
			task = append(task, a)
		}
	}
	if _, ok := adapter.Lookup(kind); !ok {
		return fmt.Errorf("unknown agent %q, choose %s", kind, agentChoices())
	}
	// From a terminal outside it, into the weaver session.
	if err := e.toWeaverSession(); err != nil {
		return err
	}
	// Where it starts: --repo; the agent of --from's repository; else here.
	start, _ := os.Getwd()
	switch {
	case repoArg != "":
		start = repoArg
		if st, err := os.Stat(start); err != nil || !st.IsDir() {
			return errors.New("no such directory: " + repoArg)
		}
	case from != "":
		f := ""
		if s, err := store.ReadState(e.StateFile(from)); err == nil {
			f = s.Root
			if f == "" {
				f = s.Cwd
			}
		}
		if st, err := os.Stat(f); f == "" || err != nil || !st.IsDir() {
			f = ""
			if t, err := store.ReadThread(e.ThreadFile(from)); err == nil {
				f = t.Worktree
			}
		}
		if st, err := os.Stat(f); f != "" && err == nil && st.IsDir() {
			start = f
		}
	}
	if where == "" {
		where = WhereWorktree
	}
	fm := form{Agent: kind, Name: nameArg, Branch: branch, Where: where, Base: base}
	fm.Mode = mode
	if r, c, ok := git.RepoOf(start); ok {
		fm.Repo, fm.Here = r, c
	} else {
		if repoArg != "" {
			return errors.New("not a git repository: " + repoArg)
		}
		if d, err := filepath.EvalSymlinks(start); err == nil {
			fm.Here = d
		} else {
			fm.Here = start
		}
		// Not in a repository: the one you used last, for a new worktree.
		fm.Repo = e.lastRepo()
	}
	t := strings.Join(task, " ")
	// A work item: its repository's checkout, its branch, and the task for
	// it, read before the form opens.
	repoErr := ""
	if itemArg != "" {
		// In a popup, what went wrong stays on screen
		// until a key: the popup would close with it.
		dieItem := func(m string) error {
			if term.IsTerminal(0) && term.IsTerminal(2) && t == "" {
				fmt.Fprintf(os.Stderr, "%sweaver: %s%s\n\n%spress a key%s", CRed, m, COff, CGrey, COff)
				readKey()
				return cli.ErrSaid
			}
			return errors.New(m)
		}
		ref, err := items.ParseRef(itemKind, itemArg)
		if err != nil {
			return dieItem(err.Error())
		}
		if r, ok := ref.(items.GitHubRef); ok {
			ref, fm.Repo, fm.Here, repoErr = e.itemCheckout(r, start, fm.Repo, fm.Here)
		}
		x, err := fetchItem(ref, start)
		if err != nil {
			return dieItem(err.Error())
		}
		if branch == "" {
			fm.Branch = x.BranchName()
		}
		fm.Where = WhereWorktree
		fm.Item = &items.Box{Item: x}
		// Already a thread on its branch: go to it.
		if fm.Repo != "" {
			if a := e.threadOnBranch(fm.Repo, fm.Branch); a != "" {
				e.focus(a)
				e.MarkSeen(a)
				fmt.Printf("weaver: %s already has a thread (%s): went to it\n", x.Ref(), fm.Branch)
				return nil
			}
		}
	}
	if edit {
		f, err := os.CreateTemp("", "weaver-task.")
		if err != nil {
			return fmt.Errorf("cannot make a temporary file: %w", err)
		}
		defer os.Remove(f.Name())
		var werr error
		if t != "" {
			_, werr = f.WriteString(t + "\n")
		}
		if err := errors.Join(werr, f.Close()); err != nil {
			return fmt.Errorf("cannot write the task for the editor: %w", err)
		}
		editFile(f.Name())
		b, _ := files.ReadTrim(f.Name())
		if strings.TrimSpace(b) == "" {
			return cli.ErrCancelled
		}
		t = b
	}
	if t != "" {
		if repoErr != "" {
			return errors.New(repoErr + " (or --repo DIR)")
		}
		if m := e.checkForm(t, fm); m != "" {
			return errors.New(m)
		}
		_, err := e.threadCreate(t, fm, nofocus)
		return err
	}
	if !term.IsTerminal(0) || !term.IsTerminal(1) {
		return errors.New(`what should the agent do? weaver new "<task>" (the form needs a terminal)`)
	}
	// An item's form starts with no task, so its agent is told nothing
	// unless you say (WEAVER_ITEM_TASK=1: weaver's, "Implement ENG-42").
	if fm.Item != nil && os.Getenv("WEAVER_ITEM_TASK") == "1" {
		t = fm.Item.Item.DefaultTask(mode)
	}
	for {
		var behind bool
		var err error
		t, behind, err = e.askForm(&fm, t, repoErr)
		if err != nil {
			return err
		}
		repoErr = ""
		// Started in the background: made behind you by a process of its
		// own, the form closing at once; here when that cannot start.
		if behind && e.startBehind(t, fm) == nil {
			return nil
		}
		// The thread being made, framed as the form was.
		err = framed(newFormLabel(fm), func(f *frame) error {
			label, err := e.threadCreate(t, fm, nofocus || behind)
			if err == nil {
				// Started behind you: said where you are, as the form
				// closes.
				if behind {
					e.Mux().Say(3000, "weaver: started "+label+" in the background")
				}
				return nil
			}
			// It could not be made: say why, unless that is on screen.
			if !errors.Is(err, cli.ErrSaid) {
				fmt.Fprintln(os.Stderr, "weaver: "+err.Error())
			}
			fmt.Fprintf(os.Stderr, "\n%sweaver: no thread started.%s\n", CRed, COff)
			tt, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
			if err != nil {
				return cli.ErrCancelled
			}
			defer func() { _ = tt.Close() }()
			if f.choose(tt, []choice{{"⏎", "back to the form"}, {"esc", "cancel"}}, 0) != 0 {
				return cli.ErrCancelled
			}
			return errBackToForm
		})
		if !errors.Is(err, errBackToForm) {
			return err
		}
	}
}

// lastRepo is the repository you used last, for a new worktree started
// outside one: "" for none, or one no longer there.
func (e *Env) lastRepo() string {
	l, err := files.FirstLine(e.StateDir + "/repos")
	if err != nil || l == "" {
		return ""
	}
	if st, err := os.Stat(l); err != nil || !st.IsDir() {
		return ""
	}
	r, _, ok := git.RepoOf(l)
	if !ok {
		return ""
	}
	return r
}

// itemCheckout is where a form on repo, in here, works on item r: r, its
// repository the one start is in when it names none, with the form's
// repository and folder: its own when r names no repository or repo's,
// else a known checkout of r's (also when the form has none), else none
// and why.
func (e *Env) itemCheckout(r items.GitHubRef, start, repo, here string) (item items.GitHubRef, checkout, dir, why string) {
	if r.Repo == "" {
		r.Repo = items.GitHubRepo(start)
	}
	if r.Repo == "" || (repo != "" && items.SameRepo(items.GitHubRepo(repo), r.Repo)) {
		return r, repo, here, ""
	}
	if c := e.checkoutFor(r.Repo, repo); c != "" {
		return r, c, c, ""
	}
	return r, "", here, "no checkout of " + r.Repo + " known: pick it (ctrl+r)"
}

// fetchItem reads the work item ref names, from start, saying so on the
// terminal while it does.
func fetchItem(ref items.Ref, start string) (items.Item, error) {
	if term.IsTerminal(2) {
		fmt.Fprintf(os.Stderr, "%sweaver: reading %s…%s", CGrey, items.RefName(ref), COff)
	}
	x, err := items.Fetch(ref, start)
	if term.IsTerminal(2) {
		fmt.Fprint(os.Stderr, "\r\033[K")
	}
	return x, err
}

// behindJob is a thread the form starts in the background: its task and
// the form's fields, for `wvr _behind FILE`.
type behindJob struct {
	Task string `json:"task"`
	Form form   `json:"form"`
}

// behindLog is where threads started in the background say what they
// said making their worktrees.
func (e *Env) behindLog() string { return e.StateDir + "/behind.log" }

// startBehind starts making the thread for task and fm in a process of its
// own (`wvr _behind`), which outlives the form's popup and says how it
// went where you are.
func (e *Env) startBehind(task string, fm form) error {
	fm.ID = store.NewThreadID()
	f := fmt.Sprintf("%s/behind.%d.%d", e.StateDir, os.Getpid(), time.Now().UnixNano())
	if err := store.Write(f, behindJob{Task: task, Form: fm}); err != nil {
		return err
	}
	err := e.runBehind(f)
	if err != nil {
		os.Remove(f)
	}
	return err
}

// runBehind makes job f's thread in a process of its own.
func (e *Env) runBehind(f string) error {
	lg, err := os.OpenFile(e.behindLog(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer func() { _ = lg.Close() }()
	c := exec.Command(e.Self, "_behind", f)
	c.Stdout, c.Stderr = lg, lg
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := c.Start(); err != nil {
		return err
	}
	bestEffort(c.Process.Release())
	return nil
}

// behindAgain makes the threads whose making in the background was cut
// short, everything having stopped. One that got as far as a record is a
// thread already, lost or open.
func (e *Env) behindAgain() {
	records, err := e.ThreadRecords()
	if err != nil {
		return
	}
	jobs, _ := filepath.Glob(e.StateDir + "/behind.*.*[0-9]")
	for _, f := range jobs {
		var j behindJob
		if store.Read(f, &j) != nil {
			continue
		}
		if slices.ContainsFunc(records, func(r session.ThreadRecord) bool { return r.Thread.ID == j.Form.ID }) {
			os.Remove(f)
			continue
		}
		bestEffort(e.runBehind(f))
	}
}

// Behind is `wvr _behind FILE`: the thread the form started in the
// background (behindJob), made with --no-focus's behaviour, and said
// where you are: started, or why not. A task it could not make a thread
// of is kept whole in behind.log (else in FILE), which it names: the
// form that had it has gone.
func (e *Env) Behind(args []string) error {
	f := arg(args, 0)
	release, err := store.TryLock(f, 0)
	if err != nil {
		return nil // being made
	}
	defer func() {
		os.Remove(f + ".lock")
		release()
	}()
	var j behindJob
	if err := store.Read(f, &j); err != nil {
		os.Remove(f)
		e.Mux().Say(6000, "weaver: could not start the thread: its form's fields are gone")
		return cli.ErrSaid
	}
	label, err := e.threadCreate(j.Task, j.Form, true)
	if err == nil {
		os.Remove(f)
		e.Mux().Say(3000, "weaver: started "+label+" in the background")
		return nil
	}
	kept := f
	if e.keepBehind(j.Task, err) == nil {
		os.Remove(f)
		kept = e.behindLog()
	}
	what := oneline.Fit(oneline.Line(strings.SplitN(j.Task, "\n", 2)[0]), 30)
	why := err.Error()
	if errors.Is(err, cli.ErrSaid) {
		why = "see there"
	}
	e.Mux().Say(8000, "weaver: could not start "+strings.TrimRight(what, " ")+" (kept in "+tildify(kept)+"): "+why)
	return cli.ErrSaid
}

// keepBehind writes task, which could not be made a thread for err, whole
// into behind.log, after what was said making it.
func (e *Env) keepBehind(task string, err error) error {
	why := err.Error()
	if errors.Is(err, cli.ErrSaid) {
		why = "as said above"
	}
	lg, lerr := os.OpenFile(e.behindLog(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if lerr != nil {
		return lerr
	}
	_, lerr = fmt.Fprintf(lg, "%s weaver: could not start the thread (%s); its task, whole:\n%s\n\n",
		time.Now().Format(time.DateTime), why, strings.TrimRight(task, "\n"))
	return errors.Join(lerr, lg.Close())
}

// readKey is one key from the terminal, unechoed.
func readKey() byte {
	t, err := os.Open("/dev/tty")
	if err != nil {
		return 0x1b
	}
	defer func() { _ = t.Close() }()
	fd := int(t.Fd())
	if old, err := term.MakeRaw(fd); err == nil {
		defer func() { bestEffort(term.Restore(fd, old)) }()
	}
	b, err := bufio.NewReader(t).ReadByte()
	if err != nil {
		return 0x1b
	}
	return b
}

// errBackToForm: a thread that could not be made, and you asked for the
// form again.
var errBackToForm = errors.New("back to the form")

// formChoose changes fm's choice id for the task typed so far: a switch at
// once, any other in its picker, left as it was when you go back.
func (e *Env) formChoose(fm *form, id, task string) {
	switch id {
	case "where":
		if fm.Repo == "" {
			// Not a repository: only where it is.
			fm.Where = WhereHere
			return
		}
		out := e.pick(e.formWheres(*fm), formLabel("NEW THREAD › WHERE"), formPrompt("where"), "a new worktree, or a checkout that is there", whereValue(*fm))
		d := pickValue(out)
		switch d {
		case "":
			return
		case "new":
			fm.Where = WhereWorktree
			if fm.Base == "" {
				e.fetchStart(fm.Repo)
			}
		default:
			if strings.HasPrefix(d, "~/") {
				d = os.Getenv("HOME") + d[1:]
			}
			r, c, ok := git.RepoOf(d)
			if !ok || r != fm.Repo {
				return
			}
			fm.Where, fm.Here = WhereHere, c
		}
	case "agent":
		agents := adapter.All()
		for i, a := range agents {
			if fm.Agent == a.Kind {
				fm.Agent = agents[(i+1)%len(agents)].Kind
				break
			}
		}
	case "mode":
		if fm.Mode == items.ModeReview {
			fm.Mode = items.ModeWork
		} else {
			fm.Mode = items.ModeReview
		}
	case "base":
		// A base means a new worktree.
		if fm.Where == WhereHere {
			fm.Where = WhereWorktree
		}
		if fm.Repo == "" {
			return
		}
		out := e.pick(e.formBases(*fm), formLabel("NEW THREAD › BASE"), formPrompt("base"), "where the new branch starts", baseValue(*fm))
		if out == "" {
			return
		}
		d := pickValue(out)
		if d == "" {
			return
		}
		if d == "=" {
			d = ""
		}
		fm.Base = d
		if fm.Base == "" {
			e.fetchStart(fm.Repo)
		}
	case "name":
		// The name it would start with, to edit; the default left as it
		// is stays the default.
		def, empty := formName(form{Item: fm.Item, Mode: fm.Mode}), "the item's"
		if def == "" {
			empty = "its agent's title"
		}
		n, ok := askName(formLabel("NEW THREAD › NAME"), formName(*fm), cmp.Or(def, empty), empty,
			CGrey+"⏎"+COff+" "+CDim+"KEEP"+COff+"   "+CGrey+"esc"+COff+" "+CDim+"BACK"+COff)
		if !ok {
			return
		}
		if fm.Name = oneline.Line(strings.TrimSpace(n)); fm.Name == def {
			fm.Name = ""
		}
	case "branch":
		// A branch means a new worktree.
		if fm.Where == WhereHere {
			fm.Where = WhereWorktree
		}
		br := branchFor(*fm, task)
		args := append([]string{"--disabled", "--reverse"}, formFzf...)
		args = append(args, "--border-label", formLabel("NEW THREAD › BRANCH"), "--prompt", formPrompt("branch"), "--query", br, "--ghost", "branch name",
			"--color", FzfColors, "--header", "        "+CGrey+"names the branch and its worktree; an existing branch continues"+COff,
			"--footer", CGrey+"⏎"+COff+" "+CDim+"KEEP"+COff+"   "+CGrey+"esc"+COff+" "+CDim+"BACK"+COff, "--bind", "enter:print-query")
		args = append(args, roomy()...)
		c := fzfCmd(args, "SHELL=/bin/sh")
		c.Stderr = os.Stderr
		b, err := c.Output()
		if err != nil {
			return
		}
		out := strings.TrimRight(string(b), "\n")
		if out != "" && out != br && exec.Command("git", "check-ref-format", "--branch", out).Run() == nil {
			fm.Branch = out
		}
	case "repo":
		out := e.pick(e.recentRepos(fm.Repo), formLabel("NEW THREAD › REPOSITORY"), formPrompt("repo"), "a repository, or a path", fm.Repo)
		if out == "" {
			return
		}
		d := pickValue(out)
		switch {
		case d == "~":
			d = os.Getenv("HOME")
		case strings.HasPrefix(d, "~/"):
			d = os.Getenv("HOME") + d[1:]
		}
		if st, err := os.Stat(d); d == "" || err != nil || !st.IsDir() {
			return
		}
		if r, c, ok := git.RepoOf(d); ok {
			fm.Repo, fm.Here = r, c
		} else {
			fm.Repo = ""
			if p, err := filepath.EvalSymlinks(d); err == nil {
				fm.Here = p
			} else {
				fm.Here = d
			}
		}
		// Another repository's bases are its own.
		fm.Base = ""
		if fm.Where == WhereWorktree {
			e.fetchStart(fm.Repo)
		}
	}
}

// pick runs a picker over items ("value<TAB>display" lines): fzf's output
// (the query, then the pick). It keeps the form's grid (its prompt where
// the form's labels end, its rows under the form's values, a line between
// them as the form has) and opens on cur, the value chosen now.
func (e *Env) pick(items, label, prompt, ghost, cur string) string {
	var b strings.Builder
	at, n := 0, 0
	for l := range strings.SplitSeq(strings.TrimRight(items, "\n"), "\n") {
		v, d, _ := strings.Cut(l, "\t")
		n++
		if at == 0 && cur != "" && (v == cur || strings.HasPrefix(v, "~/") && os.Getenv("HOME")+v[1:] == cur) {
			at = n
		}
		b.WriteString(v + "\t" + formIndent + d + "\n")
	}
	args := append([]string{"--reverse", "--sync"}, formFzf...)
	args = append(args, "--border-label", label, "--delimiter", "\t", "--with-nth", "2", "--print-query", "--prompt", prompt,
		"--ghost", ghost, "--color", FzfColors, "--footer", pickFooter, "--header", "",
		// A menu: a click picks, as on the form's rows; the footer's hints
		// are buttons.
		"--bind", "left-click:accept", "--bind", "click-footer:transform("+session.Quote(e.Self)+" _click pick)")
	if at > 0 {
		args = append(args, "--bind", "start:pos("+strconv.Itoa(at)+")")
	}
	args = append(args, roomy()...)
	c := fzfCmd(args, "SHELL=/bin/sh")
	c.Stdin = strings.NewReader(b.String())
	c.Stderr = os.Stderr
	out, _ := c.Output()
	return strings.TrimRight(string(out), "\n")
}

// formIndent puts a picker's rows under the form's values (its labels'
// column, six wide, and two spaces).
const formIndent = "        "

// formPrompt is a prompt that ends where the form's labels do, so what is
// typed starts under the form's values.
func formPrompt(label string) string { return fmt.Sprintf("%8s  ", label) }

// whereValue is the where picker's value for what is chosen now.
func whereValue(fm form) string {
	if fm.Where == WhereHere {
		return fm.Here
	}
	return "new"
}

// baseValue is the base picker's value for what is chosen now ("=": the
// default branch).
func baseValue(fm form) string {
	if fm.Base == "" {
		return "="
	}
	return fm.Base
}

// roomy is fzf's layout for a dialog when the terminal has room: a margin
// inside its border. Rows stay dense (groups have their own gaps).
func roomy() []string {
	if lines, cols, ok := ttySize(); ok && lines >= 20 && cols >= 100 {
		return []string{"--padding", "1,2"}
	}
	return nil
}

// pickValue is a pick's value: the picked item's, else the query typed.
func pickValue(out string) string {
	q, sel, ok := strings.Cut(out, "\n")
	if ok && sel != "" {
		v, _, _ := strings.Cut(sel, "\t")
		return v
	}
	return q
}

// formWheres are where a thread can work, to offer: a new worktree, then
// the repository's checkouts (its main one, its worktrees), each by its
// branch.
func (e *Env) formWheres(fm form) string {
	var b strings.Builder
	b.WriteString("new\tnew worktree  " + CGrey + "a branch of its own, from the base" + COff + "\n")
	// The session's threads, by where they work: another agent there
	// shares its diffs.
	busy := map[string]int{}
	for _, f := range e.SessionFiles("thread") {
		if t, err := store.ReadThread(f); err == nil && t.Worktree != "" {
			busy[t.Worktree] = t.Num
		}
	}
	out, _ := exec.Command("git", "-C", fm.Repo, "worktree", "list", "--porcelain").Output()
	path, br := "", ""
	flush := func() {
		if path == "" {
			return
		}
		if st, err := os.Stat(path); err == nil && st.IsDir() {
			if br == "" {
				br = "detached"
			}
			note := ""
			if path == fm.Repo {
				note = "  " + CDim + "the main checkout" + COff
			}
			if n, ok := busy[path]; ok {
				note += "  " + CDim + fmt.Sprintf("thread %02d works here", n) + COff
			}
			b.WriteString(path + "\t" + br + "  " + CGrey + formPath(path) + COff + note + "\n")
		}
		path, br = "", ""
	}
	for l := range strings.SplitSeq(string(out), "\n") {
		switch {
		case strings.HasPrefix(l, "worktree "):
			flush()
			path = strings.TrimPrefix(l, "worktree ")
			if p, err := filepath.EvalSymlinks(path); err == nil {
				path = p
			}
		case strings.HasPrefix(l, "branch refs/heads/"):
			br = strings.TrimPrefix(l, "branch refs/heads/")
		}
	}
	flush()
	return b.String()
}

// formBases are the bases to offer ("=" is the default: the remote's
// default branch, fetched).
func (e *Env) formBases(fm form) string {
	var b strings.Builder
	if rm := git.PreferredRemote(fm.Repo); rm != "" && git.RemoteDefault(fm.Repo, rm) != "" {
		b.WriteString("=\t" + git.RemoteDefault(fm.Repo, rm) + "  " + CGrey + "the remote default, fetched" + COff + "\n")
	} else {
		d := git.LocalDefault(fm.Repo)
		if d == "" {
			d = "default"
		}
		b.WriteString("=\t" + d + "  " + CGrey + "the local default branch" + COff + "\n")
	}
	b.WriteString("@\t@  " + CGrey + "the HEAD of " + cmp.Or(atBranch(fm.Repo, fm.Here), "this checkout") + COff + "\n")
	out, _ := exec.Command("git", "-C", fm.Repo, "for-each-ref", "--format=%(refname:short)", "--sort=-committerdate", "refs/heads", "refs/remotes").Output()
	n := 0
	for r := range strings.SplitSeq(strings.TrimRight(string(out), "\n"), "\n") {
		if r == "" || strings.HasSuffix(r, "/HEAD") {
			continue
		}
		if n++; n > 100 {
			break
		}
		b.WriteString(r + "\t" + r + "\n")
	}
	return b.String()
}

// recentRepos are the repositories to offer: first's first, then those of
// recent threads and running agents, then git repositories zoxide knows.
func (e *Env) recentRepos(first string) string {
	var ds []string
	if first != "" {
		ds = append(ds, first)
	}
	if b, err := os.ReadFile(e.StateDir + "/repos"); err == nil {
		ds = append(ds, strings.Split(strings.TrimRight(string(b), "\n"), "\n")...)
	}
	fs, _ := filepath.Glob(e.StateDir + "/*_*.json")
	ts, _ := filepath.Glob(e.StateDir + "/*_*.thread")
	seen := map[string]bool{}
	for _, f := range append(fs, ts...) {
		d := ""
		if strings.HasSuffix(f, ".thread") {
			if t, err := store.ReadThread(f); err == nil {
				d = t.Repo
			}
		} else if s, err := store.ReadState(f); err == nil {
			d = s.Root
			if d == "" {
				d = s.Cwd
			}
		}
		if d == "" || seen[d] {
			continue
		}
		seen[d] = true
		if st, err := os.Stat(d); err == nil && st.IsDir() {
			if r, _, ok := git.RepoOf(d); ok {
				ds = append(ds, r)
			}
		}
	}
	if _, err := exec.LookPath("zoxide"); err == nil {
		out, _ := exec.Command("zoxide", "query", "-l").Output()
		for i, d := range strings.Split(strings.TrimRight(string(out), "\n"), "\n") {
			if i >= 100 {
				break
			}
			if st, err := os.Stat(d + "/.git"); err == nil && st.IsDir() {
				ds = append(ds, d)
			}
		}
	}
	var b strings.Builder
	done := map[string]bool{}
	for _, d := range ds {
		if d == "" || done[d] {
			continue
		}
		done[d] = true
		if st, err := os.Stat(d); err != nil || !st.IsDir() {
			continue
		}
		b.WriteString(d + "\t" + filepath.Base(d) + "  " + CGrey + formPath(d) + COff + "\n")
	}
	return b.String()
}

// editFile edits file f in your editor ($VISUAL, else $EDITOR, which may
// carry arguments, "code -w"; else vi) at the terminal, till it exits.
func editFile(f string) {
	w := strings.Fields(cmp.Or(os.Getenv("VISUAL"), os.Getenv("EDITOR"), "vi"))
	c := exec.Command(w[0], append(w[1:], f)...)
	if tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0); err == nil {
		c.Stdin, c.Stdout = tty, tty
		defer func() { _ = tty.Close() }()
	}
	c.Stderr = os.Stderr
	bestEffort(c.Run())
}
