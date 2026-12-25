package wvr

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strings"

	"golang.org/x/term"

	"github.com/robbowland/weaver/internal/cli"
	"github.com/robbowland/weaver/internal/files"
	"github.com/robbowland/weaver/internal/items"
	"github.com/robbowland/weaver/internal/linear"
	"github.com/robbowland/weaver/internal/store"
)

// Linear: signing in to it, and the repository each team's threads work in.

// linearLogin is `wvr linear login`: a personal API key, asked for at the
// terminal (a dot a character) until Linear takes one or you go back, and
// kept in the macOS Keychain.
func (e *Env) linearLogin() error {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return errors.New("wvr linear login needs a terminal")
	}
	defer func() { _ = tty.Close() }()
	fmt.Fprint(tty, cardRow("", "sign in", CBold+"LINEAR"+COff+" "+CDim+"·"+COff+" "+CGrey+"with a personal API key"+COff))
	fmt.Fprint(tty, cardRow("", "make", "https://linear.app/settings/account/security"))
	fmt.Fprint(tty, cardRow("", "", CDim+"read access is enough; weaver keeps it in the Keychain"+COff))
	for {
		fmt.Fprint(tty, "\n"+formIndent+hintLine([]choice{{"⏎", "sign in"}, {"esc", "back"}}, formGap)+"\n\n")
		fmt.Fprint(tty, strings.TrimSuffix(cardRow("", "key", ""), "\n"))
		key, ok := readSecret(tty)
		key = strings.TrimSpace(key)
		if !ok || key == "" {
			return cli.ErrCancelled
		}
		name, org, err := linear.Viewer(key)
		if err != nil {
			fmt.Fprint(tty, "\n"+cardRow("", "", CRed+"that key did not sign in: "+strings.TrimPrefix(err.Error(), "linear: ")+COff))
			continue
		}
		if err := linear.SaveKey(key); err != nil {
			return err
		}
		fmt.Fprintf(tty, "signed in to %s as %s\n", org, name)
		return nil
	}
}

// readSecret is a line typed at tty, not shown (a dot a character): enter
// ends it; esc or ^c goes back (false).
func readSecret(t *os.File) (string, bool) {
	fd := int(t.Fd())
	old, err := term.MakeRaw(fd)
	if err != nil {
		l, err := bufio.NewReader(t).ReadString('\n')
		return l, err == nil || l != ""
	}
	defer func() { _ = term.Restore(fd, old) }()
	var b []rune
	buf := make([]byte, 256)
	for {
		n, err := t.Read(buf)
		if err != nil || n == 0 {
			return "", false
		}
		for _, c := range string(buf[:n]) {
			switch {
			case c == '\r' || c == '\n':
				fmt.Fprint(t, "\r\n")
				return string(b), true
			case c == 0x1b || c == 0x03:
				fmt.Fprint(t, "\r\n")
				return "", false
			case c == 0x7f || c == 0x08:
				if len(b) > 0 {
					b = b[:len(b)-1]
					fmt.Fprint(t, "\b \b")
				}
			case c >= 0x20:
				b = append(b, c)
				fmt.Fprint(t, "•")
			}
		}
	}
}

// Linear is `wvr linear login`.
func (e *Env) Linear(args []string) error {
	if arg(args, 0) == "login" {
		return e.linearLogin()
	}
	return errors.New("usage: wvr linear login")
}

// linearTeam is the key of Linear issue id's team: ENG of ENG-42.
func linearTeam(id string) string {
	k, _, _ := strings.Cut(id, "-")
	return strings.ToUpper(k)
}

// teamReposFile keeps, for each Linear team, the repository its issues'
// threads last started in: a line a team, its key and the repository
// tab-separated, the team used last first.
func (e *Env) teamReposFile() string { return e.StateDir + "/linear-repos" }

// teamRepos are the repositories of teamReposFile, by team key.
func (e *Env) teamRepos() map[string]string {
	m := map[string]string{}
	b, _ := os.ReadFile(e.teamReposFile())
	for l := range strings.SplitSeq(string(b), "\n") {
		if k, r, ok := strings.Cut(l, "\t"); ok && k != "" && r != "" {
			if _, seen := m[k]; !seen {
				m[k] = r
			}
		}
	}
	return m
}

// rememberTeamRepo keeps repo as the one for the team of a thread's Linear
// issue ti (none, or another kind of item: nothing), first, at most 50
// teams.
func (e *Env) rememberTeamRepo(ti *store.ThreadItem, repo string) {
	if ti == nil || ti.Kind != (items.LinearIssue{}).Kind() || repo == "" {
		return
	}
	team := linearTeam(ti.Ref)
	if team == "" {
		return
	}
	ls := []string{team + "\t" + repo}
	b, _ := os.ReadFile(e.teamReposFile())
	for l := range strings.SplitSeq(string(b), "\n") {
		if k, _, ok := strings.Cut(l, "\t"); ok && k != team && len(ls) < 50 {
			ls = append(ls, l)
		}
	}
	bestEffort(os.MkdirAll(e.StateDir, 0o755))
	bestEffort(files.WriteAtomic(e.teamReposFile(), []byte(strings.Join(ls, "\n")+"\n")))
}
