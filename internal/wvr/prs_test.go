package wvr

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/robbowland/weaver/internal/agent"
	"github.com/robbowland/weaver/internal/github"
	"github.com/robbowland/weaver/internal/jsonx"
	"github.com/robbowland/weaver/internal/session"
	"github.com/robbowland/weaver/internal/store"
)

// A thread is tied to its work item by the branch its worktree is on now,
// which its agent may have made or switched to since the thread was made;
// by the one it was made on when its worktree cannot be read.
func TestThreadKeyBranch(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	repo, wt := ghRepo(t)
	gitRun(t, wt, "switch", "-q", "-c", "fix-tests")
	th := store.Thread{Repo: repo, Branch: "feat", Worktree: wt, Item: &store.ThreadItem{Kind: "issue", Ref: "o/r#7"}}
	if got, want := (slugMemo{}).keyOf(th), (threadKey{ref: "o/r#7", repo: "o/r", branch: "fix-tests"}); got != want {
		t.Errorf("keyOf = %+v, want %+v", got, want)
	}
	th.Worktree = filepath.Join(t.TempDir(), "gone")
	if got := (slugMemo{}).keyOf(th).branch; got != "feat" {
		t.Errorf("its worktree gone: branch %q, want feat", got)
	}
	// The GITHUB view finds it by that branch, as the board does.
	it := ghItem(github.Item{Kind: github.PRs, Repo: "o/r", Number: 45, Head: "fix-tests"})
	th.Worktree = wt
	if v, ok := threadOf([]viewThread{{num: 7, key: (slugMemo{}).keyOf(th)}}, it); !ok || v.num != 7 {
		t.Errorf("the view's thread for its pull request: %v %v", v, ok)
	}
}

// The card's pr line: its number and how it stands, its signal coloured.
func TestPRLine(t *testing.T) {
	for _, c := range []struct {
		pr           threadPR
		line, colour string
	}{
		{threadPR{Num: 45, State: prOpen, Checks: "failing", Review: "requested"}, "#45 · checks failing · review requested", CRed},
		{threadPR{Num: 45, State: prOpen, Checks: "passing"}, "#45 · checks passing", CGrey},
		{threadPR{Num: 45, State: prOpen, Review: "requested"}, "#45 · review requested", CGrey},
		{threadPR{Num: 45, State: prOpen, Review: "approved"}, "#45 · approved", CGreen},
		{threadPR{Num: 45, State: prOpen, Draft: true}, "#45 · draft", CGrey},
		{threadPR{Num: 45, State: prOpen}, "#45 · open", CGrey},
		{threadPR{Num: 45, State: prMerged, Into: "origin/main"}, "#45 · merged", CGreen},
		{threadPR{State: prMerged, Into: "origin/main"}, "merged into origin/main", CGreen},
		{threadPR{Num: 45, State: prClosed}, "#45 · closed", CGrey},
		{threadPR{}, "", ""},
	} {
		if l, col := prLine(c.pr); l != c.line || col != c.colour {
			t.Errorf("prLine(%+v) = %q %q, want %q %q", c.pr, l, col, c.line, c.colour)
		}
	}
}

// A row says its pull request merged (x closes it) in place of the rest,
// unless it is mid-turn; its checks failing, while it rests.
func TestRowSignalsPR(t *testing.T) {
	now := int64(2_000_000_000)
	merged := threadPR{Num: 45, State: prMerged}
	failing := threadPR{Num: 45, State: prOpen, Checks: "failing"}
	for _, c := range []struct {
		r    session.Row
		fact string
		pr   threadPR
		want string
	}{
		{session.Row{State: agent.StateIdle, Turn: 1}, "", merged, "merged · x closes"},
		{session.Row{State: agent.StateDone}, "Pushed.", merged, "merged · x closes"},
		{session.Row{State: agent.StateIdle, Exited: true}, "exited · R starts it again, x closes it", merged, "merged · x closes"},
		{session.Row{State: agent.StateWorking}, "thinking", merged, "thinking"},
		{session.Row{State: agent.StateNeedsYou}, "input", merged, "input"},
		{session.Row{State: agent.StateIdle, Turn: 1}, "", failing, "checks failing"},
		{session.Row{State: agent.StateDone, Seen: true}, "Pushed.", failing, "checks failing · Pushed."},
		{session.Row{State: agent.StateDone}, "Pushed.", failing, "Pushed."},
		{session.Row{State: agent.StateWorking}, "thinking", failing, "thinking"},
		{session.Row{State: agent.StateIdle, Turn: 1}, "", threadPR{Num: 45, State: prOpen, Checks: "passing"}, ""},
	} {
		if got := rowSignals(c.fact, c.r, now, c.pr, false); got != c.want {
			t.Errorf("rowSignals(%q, %s, %+v) = %q, want %q", c.fact, c.r.State, c.pr, got, c.want)
		}
	}
	if got := rowSignals("", session.Row{Tnum: 1, State: agent.StateIdle, Turn: 1}, now, failing, true); got != "checks failing · update · R" {
		t.Errorf("failing and behind: %q", got)
	}
}

// gitRun runs git in dir, as a test's own author.
func gitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	c := exec.Command("git", append([]string{"-C", dir, "-c", "user.email=t@e", "-c", "user.name=t"}, args...)...)
	c.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null")
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// ghRepo is a repository on GitHub's o/r, its origin's main where its
// main is, and a worktree on branch feat from it; their paths.
func ghRepo(t *testing.T) (repo, wt string) {
	t.Helper()
	d := t.TempDir()
	repo, wt = filepath.Join(d, "r"), filepath.Join(d, "feat")
	if err := os.Mkdir(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	gitRun(t, repo, "init", "-q", "-b", "main")
	gitRun(t, repo, "commit", "-q", "--allow-empty", "-m", "init")
	gitRun(t, repo, "remote", "add", "origin", "https://github.com/o/r.git")
	gitRun(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	gitRun(t, repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	gitRun(t, repo, "worktree", "add", "-q", "-b", "feat", wt)
	return repo, wt
}

// Git says a thread's branch merged when its HEAD is in its remote's
// default branch and it took commits of its own: a branch never committed
// to, in it from the start, has not; nor has the default branch itself.
func TestMergedInto(t *testing.T) {
	repo, wt := ghRepo(t)
	m := newPRMemo()
	// Nothing of its own, and origin's main moved on: in it, not merged.
	gitRun(t, repo, "commit", "-q", "--allow-empty", "-m", "later")
	gitRun(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	if got := m.mergedInto(wt, "feat"); got != "" {
		t.Errorf("a branch never committed to: merged into %q", got)
	}
	gitRun(t, wt, "merge", "-q", "--ff-only", "origin/main")
	if got := m.mergedInto(wt, "feat"); got != "" {
		t.Errorf("a branch never committed to, brought up to main: merged into %q", got)
	}
	// Its own commit, not on main yet.
	gitRun(t, wt, "commit", "-q", "--allow-empty", "-m", "feat")
	if got := m.mergedInto(wt, "feat"); got != "" {
		t.Errorf("a commit not on main: merged into %q", got)
	}
	// Pushed to main.
	gitRun(t, wt, "update-ref", "refs/remotes/origin/main", "HEAD")
	if got := m.mergedInto(wt, "feat"); got != "origin/main" {
		t.Errorf("its commit on origin's main: merged into %q, want origin/main", got)
	}
	if got := m.mergedInto(repo, "main"); got != "" {
		t.Errorf("the default branch itself: merged into %q", got)
	}
	if got := m.mergedInto(wt, ""); got != "" {
		t.Errorf("no branch: merged into %q", got)
	}
}

// githubSays has gh answer as GitHub does for r0, the first pull request
// asked for: answer, as JSON ("" fails); and counts what it is asked in the
// file it returns, a line each time.
func githubSays(t *testing.T, answer string) (asked string) {
	t.Helper()
	d := t.TempDir()
	asked = filepath.Join(d, "asked")
	script := "#!/bin/sh\necho asked >>'" + asked + "'\n[ -s '" + d + "/answer' ] || exit 1\ncat '" + d + "/answer'\n"
	if answer != "" {
		answer = `{"data":{"r0":` + answer + `}}`
	}
	said := os.WriteFile(filepath.Join(d, "answer"), []byte(answer), 0o644)
	if err := errors.Join(said, os.WriteFile(filepath.Join(d, "gh"), []byte(script), 0o755)); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", d+string(os.PathListSeparator)+os.Getenv("PATH"))
	return asked
}

// The tender asks GitHub for each thread's pull request and keeps it in the
// session's file, which the board's rows and the card read: a thread at rest
// whose checks fail says so. One squashed into main, which git cannot see,
// is merged as GitHub says, while the thread has nothing since; one whose
// commit is on origin's main, as git says.
func TestNotePRs(t *testing.T) {
	t.Setenv("COLUMNS", "120")
	t.Setenv("COLOR", "")
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	repo, wt := ghRepo(t)
	e := &Env{&session.Env{StateDir: t.TempDir(), SKey: "rex-w", Session: "w"}}
	pane := jsonx.Int(17)
	if err := store.Write(e.ThreadFile("17"), store.Thread{Num: 7, Name: "feat", Repo: repo, Branch: "feat", Worktree: wt, Pane: &pane}); err != nil {
		t.Fatal(err)
	}
	row := session.Row{Pane: "17", Tnum: 7, Title: "feat", State: agent.StateIdle, Since: time.Now().Unix() - 60, Root: wt, Turn: 1}
	shows := func(when string, want threadPR, line, cardLine string) {
		t.Helper()
		if got := e.readPRs()["17"]; got != want {
			t.Fatalf("%s: read %+v, want %+v", when, got, want)
		}
		if b := e.board(true, []session.Row{row}, nil, time.Now().Unix()); !strings.Contains(spaced(b), line) {
			t.Errorf("%s: the board:\n%s", when, b)
		}
		if got := ansi.Strip(card(agent.Record{}, row, "", 80, "", "", 0, 0, 0, 0, e.readPRs()["17"])); !strings.Contains(got, cardLine) {
			t.Errorf("%s: the card:\n%s", when, got)
		}
	}
	gitRun(t, wt, "commit", "-q", "--allow-empty", "-m", "feat")
	head := gitRun(t, wt, "rev-parse", "HEAD")
	pr := func(state, more string) string {
		return `{"pullRequests":{"nodes":[{"number":45,"state":"` + state + `","headRefName":"feat","headRefOid":"` + head + `"` + more + `}]}}`
	}

	failing := threadPR{Num: 45, State: prOpen, Checks: "failing", Review: "requested"}
	asked := githubSays(t, pr("OPEN", `,"reviewRequests":{"nodes":[{"requestedReviewer":{"login":"amy"}}]},
		"last":{"nodes":[{"commit":{"statusCheckRollup":{"contexts":{"nodes":[{"__typename":"CheckRun","name":"ci","status":"COMPLETED","conclusion":"FAILURE"}]}}}}]}`))
	m := newPRMemo()
	e.notePRs(m)
	e.notePRs(m)
	shows("open", failing, "| feat | checks failing |", "pr         #45 · checks failing · review requested")
	if b, _ := os.ReadFile(asked); string(b) != "asked\n" {
		t.Errorf("two rounds in a row asked GitHub: %q, want once", b)
	}

	githubSays(t, "")
	e.notePRs(newPRMemo())
	shows("GitHub not answering", failing, "| feat | checks failing |", "pr         #45 · checks failing")

	githubSays(t, pr("MERGED", ""))
	e.notePRs(newPRMemo())
	shows("squashed", threadPR{Num: 45, State: prMerged}, "| feat | merged · x closes |", "pr         #45 · merged")

	gitRun(t, wt, "commit", "-q", "--allow-empty", "-m", "more")
	e.notePRs(newPRMemo())
	if got, ok := e.readPRs()["17"]; ok {
		t.Errorf("work since it merged: %+v, want no pull request", got)
	}

	gitRun(t, wt, "update-ref", "refs/remotes/origin/main", "HEAD")
	githubSays(t, `{"pullRequests":{"nodes":[]}}`)
	e.notePRs(newPRMemo())
	shows("pushed to main", threadPR{State: prMerged, Into: "origin/main"}, "| feat | merged · x closes |", "pr         merged into origin/main")
}

// A pull request's thread follows it by its number, whatever its branch,
// and is reviewed against what it merges into now.
func TestNotePRsItem(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	repo, wt := ghRepo(t)
	e := &Env{&session.Env{StateDir: t.TempDir(), SKey: "rex-w", Session: "w"}}
	pane := jsonx.Int(17)
	stacked := store.Thread{Num: 7, Name: "feat", Repo: repo, Branch: "feat", Worktree: wt, Pane: &pane,
		Base: "origin/parent", Item: &store.ThreadItem{Kind: "pr", Ref: "o/r#45"}}
	if err := store.Write(e.ThreadFile("17"), stacked); err != nil {
		t.Fatal(err)
	}
	githubSays(t, `{"pullRequest":{"number":45,"state":"OPEN","baseRefName":"main","isCrossRepository":true}}`)
	e.notePRs(newPRMemo())
	th, err := store.ReadThread(e.ThreadFile("17"))
	if got := e.readPRs()["17"]; err != nil || got != (threadPR{Num: 45, State: prOpen}) || th.Base != "origin/main" {
		t.Errorf("read %+v, base %q (%v); want #45 open, reviewed against origin/main", got, th.Base, err)
	}
}
