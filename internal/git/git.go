// Package git reads what weaver needs of git: a directory's work tree and
// repository, its remotes and default branches, and git's output.
package git

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/robbowland/weaver/internal/files"
)

// Line runs git -C dir with args; its output's first line, and whether it
// succeeded.
func Line(dir string, args ...string) (string, bool) {
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	s := strings.TrimRight(string(out), "\n")
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return s, err == nil
}

func OK(dir string, args ...string) bool {
	return exec.Command("git", append([]string{"-C", dir}, args...)...).Run() == nil
}

// RepoOf is the repository holding directory d: its main checkout and the
// checkout d is in; ok false outside one.
func RepoOf(d string) (repo, checkout string, ok bool) {
	out, err := exec.Command("git", "-C", d, "rev-parse", "--show-toplevel", "--path-format=absolute", "--git-common-dir").Output()
	if err != nil {
		return "", "", false
	}
	ls := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	if len(ls) < 2 {
		return "", "", false
	}
	checkout, common := ls[0], ls[1]
	repo = checkout
	if parent, found := strings.CutSuffix(common, "/.git"); found {
		repo = parent
	}
	if st, err := os.Stat(repo); err != nil || !st.IsDir() {
		repo = checkout
	}
	return repo, checkout, true
}

var remotes sync.Map

// PreferredRemote is the remote to start from: origin, else the first. Asked
// once per repository (the header asks several times).
func PreferredRemote(repo string) string {
	if r, ok := remotes.Load(repo); ok {
		return r.(string)
	}
	r := remoteOf(repo)
	remotes.Store(repo, r)
	return r
}

func remoteOf(repo string) string {
	out, _ := exec.Command("git", "-C", repo, "remote").Output()
	first := ""
	for r := range strings.FieldsSeq(string(out)) {
		if first == "" {
			first = r
		}
		if r == "origin" {
			return r
		}
	}
	return first
}

// branchRef and remoteRef are git's names for branch b, here and on
// remote rm.
func branchRef(b string) string     { return "refs/heads/" + b }
func remoteRef(rm, b string) string { return "refs/remotes/" + rm + "/" + b }

// HasBranch: has repo a branch b? HasRemoteBranch: has it remote rm's?
func HasBranch(repo, b string) bool {
	return OK(repo, "show-ref", "--verify", "--quiet", branchRef(b))
}

func HasRemoteBranch(repo, rm, b string) bool {
	return OK(repo, "show-ref", "--verify", "--quiet", remoteRef(rm, b))
}

// FreeBranch is name, else name-2, name-3 and so on: the first that no
// branch of repo has, here or on a remote, nor any worktree's directory
// (its name, or what follows its last dot, as Worktrunk names them), which
// stays when its branch is renamed.
func FreeBranch(repo, name string) string {
	if repo == "" || name == "" {
		return name
	}
	taken := map[string]bool{}
	refs, _ := exec.Command("git", "-C", repo, "for-each-ref", "--format=%(refname)", branchRef(name)+"*", remoteRef("*", name)+"*").Output()
	for ref := range strings.Lines(string(refs)) {
		taken[filepath.Base(strings.TrimSpace(ref))] = true
	}
	worktrees, _ := exec.Command("git", "-C", repo, "worktree", "list", "--porcelain").Output()
	for l := range strings.Lines(string(worktrees)) {
		if dir, ok := strings.CutPrefix(strings.TrimSpace(l), "worktree "); ok {
			base := filepath.Base(dir)
			taken[base[strings.LastIndexByte(base, '.')+1:]] = true
		}
	}
	free := name
	for n := 2; taken[free]; n++ {
		free = name + "-" + strconv.Itoa(n)
	}
	return free
}

// Refs are what a repository's refs say for the form, from one git call:
// each ref that matched (its symref target, or "" for a plain ref).
type Refs map[string]string

// RefFacts reads the refs the form asks about for branch br: br, locally
// and on any remote, the remotes' HEADs, and main and master. git remote
// runs alongside (PreferredRemote is memoized).
func RefFacts(repo, br string) Refs {
	go PreferredRemote(repo)
	pats := []string{remoteRef("*", "HEAD"), branchRef("main"), branchRef("master"), remoteRef("*", "main"), remoteRef("*", "master")}
	if br != "" {
		pats = append(pats, branchRef(br), remoteRef("*", br))
	}
	out, _ := exec.Command("git", append([]string{"-C", repo, "for-each-ref", "--format=%(refname)%09%(symref)"}, pats...)...).Output()
	m := Refs{}
	for l := range strings.SplitSeq(strings.TrimRight(string(out), "\n"), "\n") {
		if r, sym, ok := strings.Cut(l, "\t"); ok {
			m[r] = sym
		}
	}
	return m
}

func (m Refs) HasBranch(b string) bool { _, ok := m[branchRef(b)]; return ok }

func (m Refs) HasRemoteBranch(rm, b string) bool { _, ok := m[remoteRef(rm, b)]; return ok }

// RemoteDefault is remote's default branch (origin/main) from the refs: its
// HEAD, else its main or master.
func (m Refs) RemoteDefault(remote string) string {
	if b, ok := strings.CutPrefix(m[remoteRef(remote, "HEAD")], remoteRef(remote, "")); ok {
		return remote + "/" + b
	}
	for _, b := range []string{"main", "master"} {
		if m.HasRemoteBranch(remote, b) {
			return remote + "/" + b
		}
	}
	return ""
}

// LocalDefault is the local default branch from the refs: the one the remote's
// HEAD names, else main or master.
func (m Refs) LocalDefault(remote string) string {
	r := ""
	if remote != "" {
		r, _ = strings.CutPrefix(m[remoteRef(remote, "HEAD")], remoteRef(remote, ""))
	}
	for _, b := range []string{r, "main", "master"} {
		if b != "" && m.HasBranch(b) {
			return b
		}
	}
	return ""
}

// RemoteDefault is remote's default branch in repo (origin/main), as
// Refs.RemoteDefault says it.
func RemoteDefault(repo, remote string) string { return RefFacts(repo, "").RemoteDefault(remote) }

// LocalDefault is the local default branch: the one the remote's HEAD
// names, else main or master; "" when there is none. (Not RefFacts': it
// reads main and master alone, and the branch the HEAD names may be
// another.)
func LocalDefault(repo string) string {
	r := ""
	if rm := PreferredRemote(repo); rm != "" {
		if h, ok := Line(repo, "symbolic-ref", "--quiet", "--short", remoteRef(rm, "HEAD")); ok {
			r = h[strings.IndexByte(h, '/')+1:]
		}
	}
	for _, b := range []string{r, "main", "master"} {
		if b != "" && HasBranch(repo, b) {
			return b
		}
	}
	return ""
}

// WorkTree is the work tree holding directory dir: the nearest ancestor with
// a .git, as a physical path like git's.
func WorkTree(dir string) (string, bool) {
	d, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", false
	}
	if !filepath.IsAbs(d) {
		if d, err = filepath.Abs(d); err != nil {
			return "", false
		}
	}
	if st, err := os.Stat(d); err != nil || !st.IsDir() {
		return "", false
	}
	if d == "/" {
		d = ""
	}
	for {
		if files.Exists(d + "/.git") {
			if d == "" {
				return "/", true
			}
			return d, true
		}
		if d == "" {
			return "", false
		}
		d = d[:strings.LastIndexByte(d, '/')]
	}
}

// gitDirs are the git directory of the work tree at root and its
// repository's (common) one, read from its .git without running git: one
// directory for a main checkout; a linked worktree's own, and the
// repository's its commondir names. False when root has no .git.
func gitDirs(root string) (gd, common string, ok bool) {
	st, err := os.Stat(root + "/.git")
	switch {
	case err != nil:
		return "", "", false
	case st.IsDir():
		return root + "/.git", root + "/.git", true
	case !st.Mode().IsRegular():
		return "", "", false
	}
	l, _ := files.FirstLine(root + "/.git")
	gd = strings.TrimPrefix(l, "gitdir: ")
	if !strings.HasPrefix(gd, "/") {
		gd = root + "/" + gd
	}
	common = gd
	if files.Exists(gd + "/commondir") {
		l, _ := files.FirstLine(gd + "/commondir")
		switch {
		case strings.HasPrefix(l, "/"):
			common = l
		case l != "":
			common = gd + "/" + l
		}
	}
	return gd, common, true
}

// IsMainCheckout: is dir in a repository's main checkout, the work tree
// that holds its .git directory? A linked worktree's .git is a file, and so
// is a submodule's. Read without running git. False outside a work tree.
func IsMainCheckout(dir string) bool {
	root, ok := WorkTree(dir)
	if !ok {
		return false
	}
	st, err := os.Stat(root + "/.git")
	return err == nil && st.IsDir()
}

// Stamp is what the range of the branch in dir is worked out from, as its
// git files say it without running git: its HEAD, the commit that names
// (a loose ref), the repository's packed refs, and the directories its
// branches' and remotes' refs are written in (git writes a ref by renaming
// a lock over it, which changes its directory). The same twice: its HEAD
// and those refs are as they were. A ref nested under a directory of its
// own (feature/x) shows only in that directory, so a caller looks again
// now and then all the same. "" outside a work tree.
func Stamp(dir string) string {
	root, ok := WorkTree(dir)
	if !ok {
		return ""
	}
	gd, common, ok := gitDirs(root)
	if !ok {
		return ""
	}
	var b strings.Builder
	stat := func(p string) {
		if st, err := os.Stat(p); err == nil {
			b.WriteString(strconv.FormatInt(st.ModTime().UnixNano(), 36) + ":" + strconv.FormatInt(st.Size(), 36))
		}
		b.WriteByte(';')
	}
	head, _ := files.FirstLine(gd + "/HEAD")
	b.WriteString(head + ";")
	if ref, ok := strings.CutPrefix(head, "ref: "); ok {
		sha, _ := files.FirstLine(common + "/" + ref)
		b.WriteString(sha + ";")
		stat(filepath.Dir(common + "/" + ref))
	}
	stat(common + "/packed-refs")
	stat(common + "/refs/heads")
	stat(common + "/refs/remotes")
	if ents, err := os.ReadDir(common + "/refs/remotes"); err == nil {
		for _, d := range ents {
			if d.IsDir() {
				stat(common + "/refs/remotes/" + d.Name())
			}
		}
	}
	return b.String()
}

// FileWorkTree is the work tree holding a file that may not exist yet, in
// directories that may not exist yet.
func FileWorkTree(f string) (string, bool) {
	d := f[:max(strings.LastIndexByte(f, '/'), 0)]
	for d != "" {
		if st, err := os.Stat(d); err == nil && st.IsDir() {
			break
		}
		d = d[:max(strings.LastIndexByte(d, '/'), 0)]
	}
	if d == "" {
		d = "/"
	}
	return WorkTree(d)
}

// Output runs git in dir; its output without the trailing newline.
func Output(dir string, env []string, stdin string, args ...string) (string, error) {
	c := exec.Command("git", append([]string{"-C", dir}, args...)...)
	if env != nil {
		c.Env = append(os.Environ(), env...)
	}
	if stdin != "" {
		c.Stdin = strings.NewReader(stdin)
	}
	var out bytes.Buffer
	c.Stdout = &out
	err := c.Run()
	return strings.TrimRight(out.String(), "\n"), err
}

// Where is a work tree as weaver names it: its repository's name, its
// branch (or short commit), and its git directory; and Home, the
// repository's folder, which tells two repositories of one name apart
// (the checkout its .git is in, a bare repository's own; outside a
// repository, the work tree itself).
type Where struct{ Repo, Branch, GitDir, Home string }

// Name is the work tree as a row or a label names it: repo/branch, or the
// repository alone when it has no branch to name.
func (w Where) Name() string {
	if w.Branch == "" {
		return w.Repo
	}
	return w.Repo + "/" + w.Branch
}

// WhereOf is the work tree at root, read from its .git without running
// git.
func WhereOf(root string) Where {
	w := Where{Repo: root[strings.LastIndexByte(root, '/')+1:], Home: root}
	gd, common, ok := gitDirs(root)
	if !ok {
		return w
	}
	up := 0
	for {
		switch {
		case strings.HasSuffix(common, "/.."):
			common = strings.TrimSuffix(common, "/..")
			up++
			continue
		case strings.HasSuffix(common, "/.") || strings.HasSuffix(common, "/"):
			common = strings.TrimSuffix(common, ".")
			common = strings.TrimSuffix(common, "/")
			continue
		}
		break
	}
	for ; up > 0; up-- {
		if i := strings.LastIndexByte(common, '/'); i >= 0 {
			common = common[:i]
		}
	}
	last := common[strings.LastIndexByte(common, '/')+1:]
	w.Home = common
	switch {
	case last == ".git" || last == ".bare":
		p := common[:max(strings.LastIndexByte(common, '/'), 0)]
		w.Repo, w.Home = p[strings.LastIndexByte(p, '/')+1:], p
	case strings.HasSuffix(last, ".git"):
		w.Repo = strings.TrimSuffix(last, ".git")
	}
	w.GitDir = gd
	head, _ := files.FirstLine(gd + "/HEAD")
	switch {
	case strings.HasPrefix(head, "ref: refs/heads/"):
		w.Branch = strings.TrimPrefix(head, "ref: refs/heads/")
	case head == "":
	default:
		r := []rune(head)
		w.Branch = string(r[:min(7, len(r))])
	}
	return w
}
