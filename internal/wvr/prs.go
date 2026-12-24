package wvr

import (
	"cmp"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/robbowland/weaver/internal/git"
	"github.com/robbowland/weaver/internal/github"
	"github.com/robbowland/weaver/internal/items"
	"github.com/robbowland/weaver/internal/session"
	"github.com/robbowland/weaver/internal/store"
)

// A thread's pull request on the board: its item's, else the newest from its
// branch, as GitHub says; and, its branch merged into its remote's default
// branch as git says, merged. The home board's tender asks for them
// (notePRs) and keeps them in $STATE_DIR/<skey>.prs, a pane's each; the
// board's rows and cards read that file alone, so a redraw asks neither
// GitHub nor git.

// prsEvery is how often GitHub is asked again for the same pull request.
const prsEvery = 5 * time.Minute

// prState is how a thread's pull request stands.
type prState string

const (
	prOpen   prState = "open"
	prMerged prState = "merged"
	prClosed prState = "closed"
)

// prChecks is how a pull request's checks stand: failing when one fails,
// else running when one runs, else passing; checksNone for none.
type prChecks string

const (
	checksNone    prChecks = ""
	checksFailing prChecks = "failing"
	checksRunning prChecks = "running"
	checksPassing prChecks = "passing"
)

// prReview is where a pull request's review stands: changes requested,
// else approved, else asked for; reviewNone for none asked.
type prReview string

const (
	reviewNone      prReview = ""
	reviewChanges   prReview = "changes requested"
	reviewApproved  prReview = "approved"
	reviewRequested prReview = "requested"
)

// threadPR is a thread's pull request: its number (none when git alone
// says its branch merged), how it stands, whether it is a draft, its
// checks and its review. Into is the branch git says it merged into
// (origin/main), when git said so.
type threadPR struct {
	Num    int      `json:"num,omitempty"`
	State  prState  `json:"state"`
	Draft  bool     `json:"draft,omitempty"`
	Checks prChecks `json:"checks,omitempty"`
	Review prReview `json:"review,omitempty"`
	Into   string   `json:"into,omitempty"`
}

// prOf is pull request it as weaver reads it: what a thread's card
// (prLine) and its row (rowSignals) say of it.
func prOf(it github.PullRequest) threadPR {
	pr := threadPR{Num: it.Number, State: prOpen, Draft: it.Draft}
	switch it.State {
	case "MERGED":
		pr.State = prMerged
	case "CLOSED":
		pr.State = prClosed
	}
	switch {
	case it.Failing > 0:
		pr.Checks = checksFailing
	case it.Running > 0:
		pr.Checks = checksRunning
	case it.Passing > 0:
		pr.Checks = checksPassing
	}
	switch {
	case it.Review == "CHANGES_REQUESTED":
		pr.Review = reviewChanges
	case it.Review == "APPROVED":
		pr.Review = reviewApproved
	case it.Requested || it.Review == "REVIEW_REQUIRED":
		pr.Review = reviewRequested
	}
	return pr
}

// prSignal is the colour of what is said of a pull request whose checks
// and review stand so: red when a check fails or changes are requested,
// else green when it is approved, else grey.
func prSignal(c prChecks, r prReview) string {
	switch {
	case c == checksFailing || r == reviewChanges:
		return CRed
	case r == reviewApproved:
		return CGreen
	}
	return CGrey
}

// prsFile keeps each thread's pull request, by its agent's pane.
func (e *Env) prsFile() string { return e.StateDir + "/" + e.SKey + ".prs" }

// readPRs is each thread's pull request as the tender last read them, by
// pane; none when it has not.
func (e *Env) readPRs() map[string]threadPR {
	m := map[string]threadPR{}
	bestEffort(store.Read(e.prsFile(), &m))
	return m
}

// prMemo is what the tender keeps between its rounds: each repository's
// GitHub name, what GitHub said of each pull request (github.PullRequests)
// and when it was asked, and what git said of each worktree as it was then.
type prMemo struct {
	slugs  slugMemo
	said   map[github.Wanted]*github.PullRequest
	asked  map[github.Wanted]time.Time
	merged map[string]string // root, HEAD and the default's tip: what it merged into ("" not merged)
}

func newPRMemo() *prMemo {
	return &prMemo{slugs: slugMemo{}, said: map[github.Wanted]*github.PullRequest{}, asked: map[github.Wanted]time.Time{}, merged: map[string]string{}}
}

// threadKey is where a thread's work is: its checkout's repository on GitHub
// (owner/name; "" not known), and the branch its worktree is on.
type threadKey struct{ repo, branch string }

// slugMemo is each checkout's repository on GitHub (owner/name; "" for
// none), as items.GitHubRepo said it: one git command a checkout.
type slugMemo map[string]string

// slug is checkout dir's repository on GitHub.
func (m slugMemo) slug(dir string) string {
	if dir == "" {
		return ""
	}
	s, ok := m[dir]
	if !ok {
		s = items.GitHubRepo(dir)
		m[dir] = s
	}
	return s
}

// keyOf is where thread th's work is now: its branch read from its
// worktree's .git (no git command), else, that unread, the one it was made
// on. Now, not as made: its pull request is from the branch its work is on,
// which its agent may have made or switched to since.
func (m slugMemo) keyOf(th store.Thread) threadKey {
	return threadKey{m.slug(th.Repo), cmp.Or(git.WhereOf(th.Worktree).Branch, th.Branch)}
}

// ask asks GitHub for those of wanted it has not been asked for within
// prsEvery, all at once. One it does not answer for stays as it was said.
func (m *prMemo) ask(wanted []github.Wanted) {
	now := time.Now()
	var due []github.Wanted
	for _, w := range wanted {
		if w.Repo != "" && now.Sub(m.asked[w]) >= prsEvery {
			m.asked[w] = now
			due = append(due, w)
		}
	}
	if len(due) > 0 {
		maps.Copy(m.said, github.PullRequests(due))
	}
}

// wantedOf is thread th's pull request, as GitHub is asked for it: its
// item's, else its branch's; the zero Wanted when it has neither on GitHub.
func (m *prMemo) wantedOf(th store.Thread) github.Wanted {
	if th.Item != nil && th.Item.Kind == string(items.KindPR) {
		if ref, err := items.ParseRef(items.KindPR, th.Item.Ref); err == nil {
			if pr, ok := ref.(items.GitHubRef); ok && pr.Repo != "" {
				return github.Wanted{Repo: pr.Repo, Number: pr.Num}
			}
		}
	}
	if k := m.slugs.keyOf(th); k.repo != "" && k.branch != "" {
		return github.Wanted{Repo: k.repo, Branch: k.branch}
	}
	return github.Wanted{}
}

// mergedInto is the remote's default branch (origin/main) the branch the
// worktree at root is on has merged into, as git says: its HEAD is in it,
// and the branch made commits of its own (its reflog has one), which a
// branch never committed to, whose HEAD is in it from the start, has not.
// "" when it has not, or git cannot say (no remote default, no reflog,
// the default branch itself, a detached HEAD). One git call when nothing
// moved since the last round.
func (m *prMemo) mergedInto(root, branch string) string {
	if root == "" || branch == "" {
		return ""
	}
	if st, err := os.Stat(root); err != nil || !st.IsDir() {
		return ""
	}
	def := git.RemoteDefault(root, git.PreferredRemote(root))
	if def == "" || def[strings.IndexByte(def, '/')+1:] == branch {
		return ""
	}
	ref := "refs/remotes/" + def // a branch or tag of yours can be called origin/main
	out, err := exec.Command("git", "-C", root, "rev-parse", "HEAD", ref).Output()
	if err != nil {
		return ""
	}
	key := root + "\n" + strings.Join(strings.Fields(string(out)), " ")
	if into, ok := m.merged[key]; ok {
		return into
	}
	into := ""
	if git.OK(root, "merge-base", "--is-ancestor", "HEAD", ref) && committed(root, branch) {
		into = def
	}
	m.merged[key] = into
	return into
}

// committed: did branch take commits of its own in the repository at
// root, as its reflog says (a commit or cherry-pick made on it)?
func committed(root, branch string) bool {
	out, err := exec.Command("git", "-C", root, "log", "-g", "--format=%gs", "refs/heads/"+branch, "--").Output()
	if err != nil {
		return false
	}
	for l := range strings.SplitSeq(string(out), "\n") {
		if strings.HasPrefix(l, "commit") || strings.HasPrefix(l, "cherry-pick") {
			return true
		}
	}
	return false
}

// notePRs reads each thread's pull request (GitHub, then git) into prsFile,
// and has the boards show them when they changed. Until GitHub answers, a
// thread keeps the one it had.
func (e *Env) notePRs(m *prMemo) {
	threads := map[string]store.Thread{} // by its record
	wants := map[string]github.Wanted{}
	for _, f := range e.SessionFiles("thread") {
		if th, err := store.ReadThread(f); err == nil {
			threads[f], wants[f] = th, m.wantedOf(th)
		}
	}
	m.ask(slices.Collect(maps.Values(wants)))
	before, now := e.readPRs(), map[string]threadPR{}
	for f, th := range threads {
		pane, want := string(session.PaneOfFile(f)), wants[f]
		pr, ok := before[pane]
		if said, answered := m.said[want]; answered || want.Repo == "" || pr.Into != "" {
			pr, ok = threadPR{}, false
			if said != nil && (want.Number > 0 || said.State == "OPEN" || holds(th.Worktree, said.HeadCommit)) {
				pr, ok = prOf(*said), true
				followBase(f, th, *said)
			}
		}
		if into := m.mergedInto(th.Worktree, cmp.Or(want.Branch, m.slugs.keyOf(th).branch)); into != "" {
			pr, ok = threadPR{Num: pr.Num, State: prMerged, Into: into}, true
		}
		if ok {
			now[pane] = pr
		}
	}
	if maps.Equal(now, before) {
		return
	}
	bestEffort(os.MkdirAll(e.StateDir, 0o755))
	if store.Write(e.prsFile(), now) == nil {
		e.PushStatus()
	}
}

// holds: has the pull request whose head is commit all the worktree at root
// has? One closed or merged before the branch's name was used again, or
// before its latest commits, has not: it says nothing of the thread.
func holds(root, commit string) bool {
	return git.OK(root, "merge-base", "--is-ancestor", "HEAD", commit)
}

// followBase keeps the base of a pull request's thread (its record f) what
// pr merges into now: one retargeted on GitHub, a stacked one to main after
// its parent merged, say, is reviewed against its new base from the panel's
// next round.
func followBase(f string, th store.Thread, pr github.PullRequest) {
	if th.Item == nil || th.Item.Kind != string(items.KindPR) || pr.Base == "" {
		return
	}
	if want := prBaseRef(th.Repo, pr.Base); want != th.Base {
		store.UpdateThread(f, func(t *store.Thread) { t.Base = want })
	}
}
