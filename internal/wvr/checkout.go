package wvr

import (
	"cmp"
	"os"
	"path/filepath"
	"strings"

	"github.com/robbowland/weaver/internal/files"
	"github.com/robbowland/weaver/internal/git"
	"github.com/robbowland/weaver/internal/items"
	"github.com/robbowland/weaver/internal/mux"
	"github.com/robbowland/weaver/internal/session"
	"github.com/robbowland/weaver/internal/store"
)

// checkoutFor is the main checkout of GitHub repository owner/name, from
// those weaver knows: first (the one you are in), the repositories of
// recent threads and agents, and those zoxide knows of the same name. ""
// when none is.
func (e *Env) checkoutFor(repo, first string) string {
	name := strings.ToLower(repo[strings.IndexByte(repo, '/')+1:])
	var named, rest []string
	for l := range strings.SplitSeq(e.recentRepos(first), "\n") {
		d, _, _ := strings.Cut(l, "\t")
		if d == "" {
			continue
		}
		if strings.ToLower(filepath.Base(d)) == name {
			named = append(named, d)
		} else {
			rest = append(rest, d)
		}
	}
	if h := os.Getenv("HOME"); h != "" {
		for _, p := range []string{"code", "src", "dev", "projects"} {
			if d := filepath.Join(h, p, repo[strings.IndexByte(repo, '/')+1:]); files.Exists(d + "/.git") {
				named = append(named, d)
			}
		}
	}
	// zoxide's directories of another name are many: only weaver's own.
	for i, d := range append(named, rest...) {
		if i >= len(named) && i-len(named) >= 20 {
			break
		}
		if items.SameRepo(items.GitHubRepo(d), repo) {
			if r, _, ok := git.RepoOf(d); ok {
				return r
			}
		}
	}
	return ""
}

// branchOf is the branch thread th is on: its worktree's now, read from its
// .git (no git command), as its agent may have switched it; that unread, the
// one the thread was made on.
func branchOf(th store.Thread) string {
	return cmp.Or(git.WhereOf(th.Worktree).Branch, th.Branch)
}

// threadOnBranch is the agent pane of a running thread of this session on
// branch of repo, or "".
func (e *Env) threadOnBranch(repo, branch string) mux.PaneID {
	p, _ := e.runningThread(func(th store.Thread) bool { return th.Repo == repo && branchOf(th) == branch })
	return p
}

// runningThread is a thread of this session that is says yes to, and its
// agent's pane, "" for none.
func (e *Env) runningThread(is func(store.Thread) bool) (mux.PaneID, store.Thread) {
	ps, _ := e.Panes()
	for p, th := range e.liveThreads() {
		if at, ok := session.PaneIn(ps, p); ok && !at.Exited && is(th) {
			return p, th
		}
	}
	return "", store.Thread{}
}
