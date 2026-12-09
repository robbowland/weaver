// weaver keeps track of the coding agents in its Rex sessions, a thread
// each, with each thread's review beside its agent.
package main

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"runtime/debug"
	"slices"
	"strings"

	"github.com/robbowland/weaver/internal/cli"
	"github.com/robbowland/weaver/internal/engine"
	"github.com/robbowland/weaver/internal/rex"
	"github.com/robbowland/weaver/internal/setup"
	"github.com/robbowland/weaver/internal/wvr"
)

func main() {
	args := os.Args[1:]
	cmd := ""
	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	}
	switch cmd {
	case "help", "-h", "--help":
		fmt.Print(wvr.UsageHelp())
		return
	case "version", "--version":
		fmt.Println("weaver " + buildVersion())
		return
	case "setup":
		exit(nil, setup.Run(args, wvr.Load().Self, os.Stdout))
	}
	c, ok := commands[cmd]
	if !ok {
		fmt.Fprintf(os.Stderr, "weaver: unknown command: %s\n\n%s", cmd, wvr.Usage)
		os.Exit(2)
	}
	e := wvr.Load()
	if c.session && e.Session == "" {
		exit(e, noSession(e))
	}
	exit(e, c.run(e, args))
}

// exit ends wvr as err says: nothing, the usage, or what went wrong (said
// once, here, unless the command has said it already: cli.ErrSaid, and
// cli.ErrCancelled, which needs no word) on stderr. A key's wvr
// (WEAVER_KEY=1, as weaver.lua runs it), whose stderr goes only to Rex's
// log, says it as a message too, in e's session.
func exit(e *wvr.Env, err error) {
	code, msg := 0, ""
	var x *cli.ExitError
	switch {
	case err == nil:
	case errors.Is(err, cli.ErrHelp):
		fmt.Print(wvr.UsageHelp())
	case errors.As(err, &x):
		code = x.Code
		if x.Err != nil {
			msg = "weaver: " + x.Err.Error()
		}
	default:
		code, msg = 1, "weaver: "+err.Error()
	}
	if msg != "" {
		fmt.Fprintln(os.Stderr, msg)
		if e != nil && os.Getenv("WEAVER_KEY") == "1" {
			e.Mux().Say(4000, msg)
		}
	}
	rex.Close()
	os.Exit(code)
}

// noSession is why a command that acts on the session you are in cannot:
// you are in none of weaver's.
func noSession(*wvr.Env) error {
	return errors.New("not inside a weaver session on Rex (start one with `wvr`)")
}

// command is one of wvr's commands: whether it runs only inside a weaver
// session, and what it does with its arguments.
type command struct {
	session bool
	run     func(e *wvr.Env, args []string) error
}

// arg is argument i, or "".
func arg(args []string, i int) string {
	if i < len(args) {
		return args[i]
	}
	return ""
}

// done is a command that cannot fail.
func done(f func(e *wvr.Env, args []string)) func(*wvr.Env, []string) error {
	return func(e *wvr.Env, args []string) error {
		f(e, args)
		return nil
	}
}

// prints is a command that prints what f makes.
func prints(f func(e *wvr.Env, args []string) string) func(*wvr.Env, []string) error {
	return done(func(e *wvr.Env, args []string) { fmt.Print(f(e, args)) })
}

// helped is a command that shows the usage for -h or --help.
func helped(f func(e *wvr.Env, args []string) error) func(*wvr.Env, []string) error {
	return func(e *wvr.Env, args []string) error {
		if slices.Contains(args, "-h") || slices.Contains(args, "--help") {
			return cli.ErrHelp
		}
		return f(e, args)
	}
}

// The commands (wvr help, and the ones Rex's keys, fzf and the hooks run,
// named with a leading _).
var commands = map[string]command{
	// Outside a session it starts (or attaches to) one; inside, the board.
	"": {run: start}, "start": {run: start},
	"ls":   {session: true, run: func(e *wvr.Env, _ []string) error { return e.Ls() }},
	"home": {session: true, run: func(e *wvr.Env, _ []string) error { return e.Home() }},

	"new":     {run: (*wvr.Env).New},
	"review":  {session: true, run: (*wvr.Env).Review},
	"_panel":  {run: (*wvr.Env).Panel},
	"close":   {session: true, run: (*wvr.Env).Close},
	"view":    {session: true, run: (*wvr.Env).View},
	"resume":  {run: helped((*wvr.Env).Resume)},
	"adopt":   {run: helped((*wvr.Env).Adopt)},
	"rename":  {run: helped((*wvr.Env).Rename)},
	"branch":  {run: helped((*wvr.Env).RenameBranch)},
	"title":   {run: helped((*wvr.Env).AgentTitle)},
	"move":    {run: helped((*wvr.Env).Move)},
	"hold":    {run: helped((*wvr.Env).Hold)},
	"restart": {run: helped((*wvr.Env).Restart)},
	"quit":    {run: helped((*wvr.Env).Quit)},
	"next":    {session: true, run: done(func(e *wvr.Env, _ []string) { e.Next() })},
	"go": {run: func(e *wvr.Env, args []string) error {
		if e.Session == "" {
			return noSession(e)
		}
		switch arg(args, 0) {
		case "home":
			e.GoHome()
		case "local":
			e.GoLocal()
		case "back":
			e.GoBack()
		case "next":
			e.GoView(1)
		case "prev":
			e.GoView(-1)
		default:
			return errors.New("usage: wvr go home|local|back|next|prev")
		}
		return nil
	}},
	"status": {run: (*wvr.Env).Status},
	"gc":     {run: done(func(e *wvr.Env, _ []string) { e.Sweep() })},
	"doctor": {run: func(e *wvr.Env, args []string) error {
		switch arg(args, 0) {
		case "":
			return e.Doctor(os.Stdout)
		case "--fix":
			return e.Fix(os.Stdout)
		}
		return errors.New("usage: wvr doctor [--fix]")
	}},

	// The agents' hooks.
	"hook": {run: done(func(e *wvr.Env, args []string) { engine.HookMain(e.Env, args) })},

	// The board's fzf, its preview and views.
	"_rows": {session: true, run: prints(func(e *wvr.Env, args []string) string {
		if os.Getenv("LS_MODE") == "plain" {
			return e.PlainRows()
		}
		return e.Rows(arg(args, 0))
	})},
	"_refresh": {session: true, run: prints(func(e *wvr.Env, _ []string) string { return e.Refresh() })},
	"_preview": {session: true, run: prints((*wvr.Env).Preview)},
	"_view":    {run: prints(func(_ *wvr.Env, args []string) string { return wvr.View(arg(args, 0)) })},
	"_footer":  {run: prints(func(e *wvr.Env, _ []string) string { return e.Footer() })},
	"_hf":      {run: prints(func(e *wvr.Env, _ []string) string { return e.HF() + "\n" })},
	"_chrome":  {run: prints(func(e *wvr.Env, _ []string) string { return e.Chrome() })},
	"_goto":    {session: true, run: done(func(e *wvr.Env, args []string) { e.Goto(arg(args, 0), arg(args, 1)) })},
	"_pos":     {session: true, run: prints(func(e *wvr.Env, args []string) string { return e.Pos(arg(args, 0)) })},

	// The mouse: a click on a footer's hint.
	"_click": {run: done((*wvr.Env).Click)},
	"_popup": {session: true, run: (*wvr.Env).Popup},
	"_peek":  {session: true, run: (*wvr.Env).Peek},
	// What a board's action said, as a message (the multiplexer's own).
	"_say": {session: true, run: done(func(e *wvr.Env, args []string) { e.Mux().Say(4000, strings.Join(args, " ")) })},
	// The board's edits in place.
	"_mode":     {session: true, run: (*wvr.Env).EditMode},
	"_modedone": {session: true, run: (*wvr.Env).EditDone},
	"_fold":     {run: done(func(_ *wvr.Env, args []string) { wvr.Fold(args) })},

	// A thread's widths back once the Rex app has evened out its panes.
	"_width": {session: true, run: done(func(e *wvr.Env, args []string) { e.ThreadWidth(arg(args, 0)) })},
	"_boot":  {session: true, run: done(func(e *wvr.Env, args []string) { e.Boot(arg(args, 0)) })},

	// The new-thread form, and the threads it opens.
	"_from": {session: true, run: (*wvr.Env).From},
	// A thread the form started in the background, made behind you.
	"_behind": {session: true, run: (*wvr.Env).Behind},
	"_form": {run: func(e *wvr.Env, args []string) error {
		if len(args) < 2 {
			return &cli.ExitError{Code: 1}
		}
		e.Form(args[0], args[1], arg(args, 2))
		return nil
	}},
	"_fetch": {run: func(e *wvr.Env, args []string) error {
		if len(args) < 3 {
			return &cli.ExitError{Code: 1}
		}
		e.Fetch(args[0], args[1], args[2], arg(args, 3))
		return nil
	}},
	"_agent":     {session: true, run: func(e *wvr.Env, args []string) error { return e.AgentPane(arg(args, 0)) }},
	"_viewsetup": {session: true, run: func(e *wvr.Env, args []string) error { return e.ViewSetup(arg(args, 0)) }},
	"_items":     {session: true, run: (*wvr.Env).Items},
	"linear":     {run: (*wvr.Env).Linear},
	"_close":     {session: true, run: (*wvr.Env).CloseTail},
}

// start starts (or shows) a weaver session, named as given; inside one,
// the board. Every Rex terminal is in a Rex session, so the board is in
// place only in a session weaver made: from any other, wvr starts or shows
// weaver's (wvr ls is the board of the session you are in). One Rex
// brought back after a restart, its programs gone, is started again.
func start(e *wvr.Env, args []string) error {
	name := arg(args, 0)
	if e.Session != "" && e.RexRestored() {
		return e.Start(cmp.Or(name, e.Session))
	}
	if e.Session != "" {
		return e.Ls()
	}
	return e.Start(name)
}

// version is set at build time by a package (-ldflags "-X main.version=1.2.3").
var version string

// buildVersion is the version weaver was built as: the one a package set,
// else the module's (a tag, or go's pseudo-version from the commit, +dirty
// with changes), else "dev".
func buildVersion() string {
	if version != "" {
		return version
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return strings.TrimPrefix(bi.Main.Version, "v")
	}
	return "dev"
}
