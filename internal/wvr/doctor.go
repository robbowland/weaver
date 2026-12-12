package wvr

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/robbowland/weaver/internal/adapter"
	"github.com/robbowland/weaver/internal/agent"
	"github.com/robbowland/weaver/internal/cli"
	"github.com/robbowland/weaver/internal/rex"
	"github.com/robbowland/weaver/internal/setup"
	"golang.org/x/term"
)

// weight is how much weaver needs what a check checks.
type weight int

const (
	needed   weight = iota // weaver does not work without it
	optional               // a part of weaver does not
)

// check is one thing `wvr doctor` looks at: whether it is there and right,
// what it found, and what fixes it when it is not.
type check struct {
	name   string
	weight weight
	ok     bool
	found  string // its version, or what is wrong
	remedy remedy // nil when it is ok
}

// remedy is what fixes a check: Homebrew installing or upgrading a
// formula, a sign-in you take part in, a fix weaver makes itself, or one
// only you can make.
//
//sumtype:decl
type remedy interface{ text() string }

type (
	brewInstall struct{ formula string }
	brewUpgrade struct{ formula string }
	signIn      struct {
		view string // whose sign-in
		argv []string
	}
	selfFix struct {
		command string // how you would do it yourself
		do      func() error
	}
	byHand struct{ what string }
)

func (r brewInstall) text() string { return "brew install " + r.formula }
func (r brewUpgrade) text() string { return "brew upgrade " + r.formula }
func (r signIn) text() string      { return strings.Join(r.argv, " ") }
func (r selfFix) text() string     { return r.command }
func (r byHand) text() string      { return r.what }

var reVersion = regexp.MustCompile(`\d+(\.\d+)+`)

// version is the first version number cmd prints, and whether it ran.
func version(cmd ...string) (string, bool) {
	out, err := exec.Command(cmd[0], cmd[1:]...).Output()
	if err != nil {
		return "", false
	}
	return reVersion.FindString(string(out)), true
}

// atLeast is whether version v is at least the version least.
func atLeast(v string, least ...int) bool {
	ps := strings.Split(v, ".")
	for i, m := range least {
		n := 0
		if i < len(ps) {
			n, _ = strconv.Atoi(ps[i])
		}
		if n != m {
			return n > m
		}
	}
	return true
}

// tool checks a command Homebrew installs as formula: installed, and at
// least version least when given (asked with versionArg).
func tool(name, cmd, formula string, w weight, versionArg string, least ...int) check {
	c := check{name: name, weight: w}
	if !onPath(cmd) {
		c.found, c.remedy = "not installed", brewInstall{formula}
		return c
	}
	if versionArg == "" {
		c.ok = true
		return c
	}
	v, ran := version(cmd, versionArg)
	c.found = v
	if !ran {
		c.found, c.remedy = "does not run", brewUpgrade{formula}
		return c
	}
	if len(least) > 0 && !atLeast(v, least...) {
		parts := make([]string, len(least))
		for i, m := range least {
			parts[i] = strconv.Itoa(m)
		}
		c.found, c.remedy = v+", weaver needs "+strings.Join(parts, ".")+" or newer", brewUpgrade{formula}
		return c
	}
	c.ok = true
	return c
}

// tuicrFork is the formula of Rob's fork of tuicr, which the review panel
// needs: upstream's lets a merged base into a range's diff, and reviews a
// range with no commits against HEAD, so a commit made while it is open
// drops out of it.
const tuicrFork = "robbowland/kegs/tuicr"

// reTuicrFork is the fork's version, as tuicr --version says it: upstream's
// with -rbN after it (0.28.0-rb2).
var reTuicrFork = regexp.MustCompile(`(\d+(?:\.\d+)+)-rb(\d+)`)

// tuicrCheck is tuicr as the review panel needs it: Rob's fork, at
// 0.28.0-rb2 or later (one rebased onto a newer upstream starts at rb1
// again). Upstream's tuicr is replaced, by hand: the fork installs a tuicr
// of the same name.
func tuicrCheck() check {
	c := check{name: "tuicr", weight: needed}
	if !onPath("tuicr") {
		c.found, c.remedy = "not installed", brewInstall{tuicrFork}
		return c
	}
	out, err := exec.Command("tuicr", "--version").Output()
	if err != nil {
		c.found, c.remedy = "does not run", brewUpgrade{tuicrFork}
		return c
	}
	m := reTuicrFork.FindStringSubmatch(string(out))
	switch {
	case m == nil:
		c.found = reVersion.FindString(string(out)) + ", upstream's: weaver needs its fork"
		c.remedy = byHand{"brew uninstall tuicr && brew install " + tuicrFork}
	case atLeast(m[1], 0, 29), atLeast(m[1], 0, 28) && atLeast(m[2], 2):
		c.ok, c.found = true, m[0]
	default:
		c.found, c.remedy = m[0]+", weaver needs 0.28.0-rb2 or newer", brewUpgrade{tuicrFork}
	}
	return c
}

// rexCheck is Rex, which weaver runs on: its rex, where the Rex app keeps
// it or on PATH (rex.Bin).
func rexCheck() check {
	if d := rex.BinDir(); d != "" {
		return check{name: "Rex", weight: needed, ok: true, found: tildify(filepath.Join(d, "rex"))}
	}
	return check{name: "Rex", weight: needed, found: "not installed",
		remedy: byHand{"install Rex (superlogical.com/rex), weaver's terminal"}}
}

// rexKeysCheck is weaver's keys in Rex: the Rex server has read them (its
// keymap binds weaver.lua's), or, Rex not running, its init.lua loads
// them for when it starts. Without them no weaver key does anything, and
// wvr says so in one line Rex hides as it switches session. The fix
// (loadRexKeys) is --fix's alone: init.lua is yours, and plain wvr only
// says what it lacks.
func (e *Env) rexKeysCheck() check {
	c := check{name: "Rex's keys", weight: needed}
	init := rexInit()
	b, err := os.ReadFile(init)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		c.found, c.remedy = "cannot read "+tildify(init), byHand{"make " + tildify(init) + " readable"}
		return c
	}
	loaded, err := rex.KeysLoaded()
	answers := err == nil
	fix := func() error { return e.loadRexKeys(answers) }
	switch {
	case loaded:
		c.ok, c.found = true, "loaded"
	case !loadsWeaver(string(b)):
		c.found = tildify(init) + " does not load them: no weaver key works"
		c.remedy = selfFix{`add require("weaver") to ` + tildify(init), fix}
	case !answers:
		// Rex reads init.lua as it starts.
		c.ok, c.found = true, tildify(init)+" loads them (Rex is not running)"
	default:
		c.found, c.remedy = "Rex has not read them: no weaver key works", selfFix{"rex config reload", fix}
	}
	return c
}

// loadRexKeys has Rex load weaver's keys: weaver.lua written, a require
// of it added at the end of Rex's init.lua when that has none (the file
// backed up beside it first, as the hooks' is), and Rex, when it answers,
// told to read its configuration again.
func (e *Env) loadRexKeys(answers bool) error {
	loads, _, err := e.writeRexKeys()
	if err != nil {
		return err
	}
	if !loads {
		init := rexInit()
		ch, err := setup.AddLine("rex", init, `require("weaver")`)
		if err != nil {
			return err
		}
		backup, err := ch.Apply(setup.Timestamp())
		if err != nil {
			return err
		}
		msg := "wvr: " + tildify(init) + " loads weaver's keys now"
		if backup != "" {
			msg += " (the old one is " + tildify(backup) + ")"
		}
		fmt.Println(msg)
	}
	if !answers {
		return nil
	}
	return rex.ReloadConfig()
}

// remoteControlPref is the Rex app's Remote Control setting, in its
// preferences (rex.AppPrefs).
const remoteControlPref = "rex.client.remoteControl"

// remoteControlCheck is the Rex app's Remote Control, without which it
// shows nothing weaver opens (wvr leaves you to switch to it yourself):
// its setting, as the app keeps it; not ok when there is none to read (no
// app here, or one that never set it), as then weaver cannot tell.
func remoteControlCheck() (check, bool) {
	out, err := rex.AppPrefs(context.Background(), "read", remoteControlPref)
	if err != nil {
		return check{}, false
	}
	c := check{name: "Remote Control", weight: optional, found: "on"}
	switch strings.TrimSpace(string(out)) {
	case "1", "true", "YES":
		c.ok = true
	default:
		c.found = "off: Rex shows nothing weaver opens"
		c.remedy = byHand{"turn on Remote Control in Rex's settings (Rex Server)"}
	}
	return c, true
}

// broughtCheck is the files weaver brings to other programs (tuicr's
// settings and theme, the weaver skill): there as weaver writes them, or
// yours, left alone; tuicr's settings of yours said short of what the
// review panel leans on (panelSettings).
func broughtCheck() check {
	c := check{name: "theme and skill", weight: optional, ok: true, found: "as weaver writes them"}
	for _, f := range setup.BroughtFiles() {
		switch f.Fate() {
		case setup.ToWrite:
			c.ok, c.found = false, "not written: "+tildify(f.Path)
			c.remedy = selfFix{"wvr setup", func() error { _, err := setup.Bring(setup.BroughtFiles()); return err }}
			return c
		case setup.Yours:
			c.found = "yours: " + tildify(f.Path)
			if filepath.Base(f.Path) != "config.toml" {
				break
			}
			if lacks := panelSettings(f.Path); len(lacks) > 0 {
				c.ok, c.found = false, "yours, without "+strings.Join(lacks, " and ")+": "+tildify(f.Path)
				c.remedy = byHand{"add q_quits = true (q quits) and diff_watch_interval_ms = 500 (edits show as made) to " + tildify(f.Path)}
				return c
			}
		case setup.Current:
		}
	}
	return c
}

// panelSettings are the settings of tuicr's the review panel leans on that
// tuicr's config at f does not set: q_quits (q ends tuicr, for the panel
// to run it again on the branch as it is) and diff_watch_interval_ms
// (edits show as an agent makes them).
func panelSettings(f string) []string {
	b, _ := os.ReadFile(f)
	var lacks []string
	for _, k := range []string{"q_quits", "diff_watch_interval_ms"} {
		if !regexp.MustCompile(`(?m)^\s*` + k + `\s*=`).Match(b) {
			lacks = append(lacks, k)
		}
	}
	return lacks
}

// checks are what weaver works with, each checked.
func (e *Env) checks() []check {
	cs := []check{rexCheck()}
	if cs[0].ok {
		cs = append(cs, e.rexKeysCheck())
		if rc, ok := remoteControlCheck(); ok {
			cs = append(cs, rc)
		}
	}
	cs = append(cs,
		tool("git", "git", "git", needed, "--version"),
		tool("Neovim", "nvim", "neovim", optional, "--version"),
		tool("fzf", "fzf", "fzf", needed, "--version", 0, 62),
		tuicrCheck(),
		tool("Worktrunk", "wt", "worktrunk", needed, ""),
	)
	kind := defaultAgent()
	if _, ok := adapter.Lookup(kind); !ok {
		cs = append(cs, check{name: "WEAVER_AGENT", weight: needed, found: "choose " + agentChoices()})
	}
	for _, cf := range adapter.All() {
		if cf.Kind == kind || cf.Installed() {
			cs = append(cs, e.agentCheck(cf, kind))
		}
	}
	// The views, and what work items need.
	gh := tool("gh", "gh", "gh", optional, "")
	if gh.ok && !e.signedIn("github") {
		gh.ok, gh.found, gh.remedy = false, "not signed in, for the GITHUB view and --pr/--issue", signIn{"github", []string{"gh", "auth", "login"}}
	}
	cs = append(cs, gh)
	lin := check{name: "Linear", weight: optional, ok: e.signedIn("linear"), found: "signed in"}
	if !lin.ok {
		lin.found, lin.remedy = "no API key, for the LINEAR view and Linear issues", signIn{"linear", []string{"wvr", "linear", "login"}}
	}
	cs = append(cs, lin)
	cs = append(cs, broughtCheck())
	// weaver itself: the hooks run wvr from PATH.
	self := check{name: "wvr", weight: needed, ok: true, found: tildify(e.hookBin())}
	switch {
	case !onPath("wvr"):
		self.ok, self.found = false, "not on your PATH, which the agents' hooks run it from"
		self.remedy = byHand{"add " + tildify(filepath.Dir(e.Self)) + " to PATH"}
	case !e.installed():
		self.found += " (another build than this one)"
	}
	return append(cs, self)
}

func (e *Env) agentCheck(cf adapter.CLI, selected agent.Kind) check {
	c := check{name: cf.Name, weight: optional}
	if cf.Kind == selected {
		c.weight = needed
	}
	if !cf.Installed() {
		c.found, c.remedy = "not installed", byHand{"install " + c.name + " or change WEAVER_AGENT"}
		return c
	}
	ch, err := setup.Plan(cf, e.hookBin())
	switch {
	case err != nil:
		c.found, c.remedy = err.Error(), byHand{"fix " + tildify(cf.Settings) + ", then wvr setup"}
	case ch.Changed():
		c.found = "its hooks do not run weaver"
		c.remedy = selfFix{"wvr setup", func() error { return applyHooks(ch, cf) }}
	default:
		c.ok, c.found = true, "hooks in "+tildify(cf.Settings)
		if cf.TrustHint != "" {
			c.found += " (" + cf.TrustHint + ")"
		}
	}
	return c
}

// hookBin is the wvr the agents' hooks run: the one on PATH, else this.
func (e *Env) hookBin() string {
	if p, err := exec.LookPath("wvr"); err == nil {
		return p
	}
	return e.Self
}

// applyHooks writes the hooks change ch to the agent's file cf.
func applyHooks(ch setup.Change, cf adapter.CLI) error {
	backup, err := ch.Apply(setup.Timestamp())
	if err != nil {
		return err
	}
	msg := "wvr: " + tildify(cf.Settings) + " runs weaver's hooks now"
	if backup != "" {
		msg += " (the old one is " + tildify(backup) + ")"
	}
	fmt.Println(msg + ", " + cf.AfterSetup)
	return nil
}

// Doctor is `wvr doctor`: what weaver works with, whether each is there
// and set up, and what fixes what is not (`wvr doctor --fix` does it). It
// fails when weaver cannot work.
func (e *Env) Doctor(out io.Writer) error {
	return report(out, e.checks())
}

// Fix is `wvr doctor --fix`: what can be fixed, fixed. Homebrew installs
// and upgrades what is missing or too old, weaver sets up its hooks,
// brings its files and has Rex load its keys (a require of them added to
// Rex's init.lua, backed up first), and, at a terminal, each sign-in is
// offered. Then what is left.
func (e *Env) Fix(out io.Writer) error {
	cs := e.checks()
	var install, upgrade []string
	for _, c := range cs {
		switch r := c.remedy.(type) {
		case brewInstall:
			install = append(install, r.formula)
		case brewUpgrade:
			upgrade = append(upgrade, r.formula)
		case signIn, selfFix, byHand, nil:
		}
	}
	brewed := false
	for _, b := range []struct {
		verb     string
		formulae []string
	}{{"install", install}, {"upgrade", upgrade}} {
		if len(b.formulae) == 0 {
			continue
		}
		if !onPath("brew") {
			fmt.Fprintf(out, "wvr: Homebrew (https://brew.sh) would %s %s\n", b.verb, strings.Join(b.formulae, " "))
			continue
		}
		fmt.Fprintf(out, "wvr: brew %s %s\n", b.verb, strings.Join(b.formulae, " "))
		c := exec.Command("brew", append([]string{b.verb}, b.formulae...)...)
		c.Stdout, c.Stderr = os.Stdout, os.Stderr
		if err := c.Run(); err != nil {
			fmt.Fprintf(out, "wvr: brew %s: %v\n", b.verb, err)
		}
		brewed = true
	}
	if brewed {
		// What Homebrew brought may want fixing too.
		cs = e.checks()
	}
	for _, c := range cs {
		if r, ok := c.remedy.(selfFix); ok {
			if err := r.do(); err != nil {
				fmt.Fprintf(out, "wvr: %s: %v\n", c.name, err)
			}
		}
	}
	if term.IsTerminal(0) && term.IsTerminal(1) {
		for _, c := range cs {
			r, ok := c.remedy.(signIn)
			if !ok {
				continue
			}
			fmt.Fprintf(out, "\n%s is %s. Sign in now (%s)?\n", c.name, c.found, r.text())
			t, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
			if err != nil {
				continue
			}
			yes := choose(t, "", []choice{{"y", "sign in"}, {"n", "not now"}}, 0) == 0
			_ = t.Close()
			if !yes {
				continue
			}
			argv := append([]string{}, r.argv...)
			if argv[0] == "wvr" {
				argv[0] = e.Self
			}
			s := exec.Command(argv[0], argv[1:]...)
			s.Stdin, s.Stdout, s.Stderr = os.Stdin, os.Stdout, os.Stderr
			if err := s.Run(); err != nil {
				fmt.Fprintf(out, "wvr: %s: %v\n", r.text(), err)
			}
			os.Remove(e.authFile(r.view))
		}
	}
	fmt.Fprintln(out)
	return e.Doctor(out)
}

// report prints the checks, and fails when weaver cannot work.
func report(out io.Writer, cs []check) error {
	colour := term.IsTerminal(1)
	paintIf := func(cell, c string) string {
		if !colour {
			return cell
		}
		return paint(cell, c, CDim, COff)
	}
	dim := func(s string) string {
		if !colour || s == "" {
			return s
		}
		return CGrey + s + COff
	}
	failed, fixable := false, false
	for _, c := range cs {
		cell := paintIf(GDone, CGreen)
		switch {
		case !c.ok && c.weight == needed:
			cell, failed = paintIf(GNeed, CRed), true
		case !c.ok:
			cell = paintIf(GIdle, CGrey)
		}
		line := fmt.Sprintf("%s %-19s %s", cell, c.name, dim(c.found))
		if !c.ok && c.remedy != nil {
			line += dim(" · ") + c.remedy.text()
			switch c.remedy.(type) {
			case brewInstall, brewUpgrade, selfFix, signIn:
				fixable = true
			case byHand:
			}
		}
		fmt.Fprintln(out, strings.TrimRight(line, " "))
	}
	if fixable {
		fmt.Fprintln(out, "\n"+dim("wvr doctor --fix does what it can of that"))
	}
	if failed {
		return cli.ErrSaid
	}
	return nil
}
