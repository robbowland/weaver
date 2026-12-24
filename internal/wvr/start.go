package wvr

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/robbowland/weaver/internal/files"

	"github.com/robbowland/weaver/internal/rex"
	"github.com/robbowland/weaver/internal/setup"
)

// Start is `wvr [start [session]]` outside a session: weaver's Rex
// session name ($WEAVER_SESSION, else weaver), made with home in its
// first window when it is not running, or runs only as Rex brought it back
// after a restart (rex.Ensure: one wvr at a time, none made while Rex does
// not answer; the husk ended), then shown in the Rex app, which it can be
// only with Remote Control on in Rex's settings (else wvr says where it
// is). Weaver's keys for Rex are written each time (weaver.lua beside
// Rex's init.lua) for init.lua to load, and Rex told to read its
// configuration again when they are new to it.
func (e *Env) Start(name string) error {
	if name == "" {
		name = os.Getenv("WEAVER_SESSION")
	}
	if name == "" {
		name = "weaver"
	}
	e.SelfSetup()
	loads, changed, err := e.writeRexKeys()
	switch {
	case err != nil:
		fmt.Fprintln(os.Stderr, "weaver: could not write weaver's keys for Rex: "+err.Error())
	case !loads:
		fmt.Fprintf(os.Stderr, "weaver: Rex does not load weaver's keys: wvr doctor --fix adds require(\"weaver\") to %s\n", tildify(rexInit()))
	default:
		// Rex reads its configuration only when told: one read before
		// weaver.lua was there (or was this) has none of its keys; told
		// too when Rex does not say.
		if !changed {
			if loaded, _ := rex.KeysLoaded(); loaded {
				break
			}
		}
		if err := rex.ReloadConfig(); err != nil {
			fmt.Fprintln(os.Stderr, "weaver: Rex did not read weaver's keys: run rex config reload ("+err.Error()+")")
		}
	}
	here, _ := os.Getwd()
	s, husk, err := rex.Ensure(e.RexDir(), name, here, []string{e.Self, "home"}, func() error {
		if err := os.MkdirAll(e.StateDir, 0o755); err != nil {
			return err
		}
		os.Remove(e.StateDir + "/" + rex.Key(name) + ".last")
		return nil
	})
	if err != nil {
		return fmt.Errorf("weaver could not start on Rex (is Rex running?): %w", err)
	}
	if s.ShowInApp() != nil {
		fmt.Printf("weaver: the %s session runs in Rex: switch to it there (with Remote Control on in Rex's settings, wvr shows it)\n", name)
	}
	if husk != nil {
		fmt.Printf("weaver: Rex restarted and brought the %s session back without what ran in it: started again, its threads with it\n", name)
		// Last: this wvr may be running in it, or in one of its threads'
		// sessions, which Rex brought back as empty.
		if err := (rex.Fleet{Home: *husk, Here: e.RexHere}).Quit(); err != nil {
			fmt.Fprintf(os.Stderr, "weaver: could not end what Rex brought back (%s): close it in Rex: %v\n", husk.ID, err)
		}
	}
	return nil
}

// writeRexKeys writes weaver's keys for Rex (config/rex.lua, run by this
// wvr) to weaver.lua beside the init.lua Rex reads ($REX_CONFIG, else
// rex/init.lua in the configuration directory): whether init.lua loads
// it, and whether it was not already as written.
func (e *Env) writeRexKeys() (loads, changed bool, err error) {
	dir, err := setup.Runtime()
	if err != nil {
		return false, false, err
	}
	src, err := os.ReadFile(dir + "/config/rex.lua")
	if err != nil {
		return false, false, err
	}
	init := rexInit()
	f := filepath.Join(filepath.Dir(init), "weaver.lua")
	if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
		return false, false, err
	}
	// Inside Lua strings: a path's \ and " escaped.
	lua := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace
	keys := strings.NewReplacer("@WVR@", lua(e.Self), "@SESSIONS@", lua(e.RexDir()+"/sessions"),
		"@REXBIN@", lua(rex.BinDir()), "--[[@SETTINGS@]]", luaSettings(lua)).Replace(string(src))
	if old, err := os.ReadFile(f); err != nil || string(old) != keys {
		if err := files.WriteAtomic(f, []byte(keys)); err != nil {
			return false, false, err
		}
		changed = true
	}
	b, _ := os.ReadFile(init)
	return loadsWeaver(string(b)), changed, nil
}

// rexInit is the init.lua Rex reads: $REX_CONFIG, else rex/init.lua in
// the configuration directory.
func rexInit() string {
	if f := os.Getenv("REX_CONFIG"); f != "" {
		return f
	}
	conf := os.Getenv("XDG_CONFIG_HOME")
	if conf == "" {
		conf = os.Getenv("HOME") + "/.config"
	}
	return filepath.Join(conf, "rex", "init.lua")
}

func luaSettings(lua func(string) string) string {
	var f []string
	for k, v := range rex.LaunchSettings {
		f = append(f, k+` = "`+lua(v)+`"`)
	}
	return strings.Join(f, ", ")
}

// reRequireWeaver is a Lua require of weaver: require("weaver"), require
// "weaver", pcall(require, "weaver"), with either quote.
var reRequireWeaver = regexp.MustCompile(`\brequire[\s(,]*["']weaver["']`)

// loadsWeaver: does init.lua (its text) load weaver.lua? Not in a comment.
func loadsWeaver(init string) bool {
	for l := range strings.SplitSeq(init, "\n") {
		if code, _, _ := strings.Cut(l, "--"); reRequireWeaver.MatchString(code) {
			return true
		}
	}
	return false
}

// Boot is `wvr _boot SOCKET`: what the weaver session needs as it starts,
// behind its home board (whose fzf listens on SOCKET): old states swept, the
// threads it lost back (unless WEAVER_RESTORE=0), the counts and the
// threads' labels, whose push reloads the board, and the worktrees
// weaver made that are done with. A message says which threads and
// worktrees did not go as they should.
func (e *Env) Boot(sock string) {
	e.GC()
	var said []string
	if os.Getenv("WEAVER_RESTORE") != "0" {
		if n := e.ResumeSession(); n > 0 {
			said = append(said, fmt.Sprintf("%d thread%s did not come back (see hook.log): wvr resume --all tries again", n, plural(n)))
		}
	}
	for range 20 {
		if st, err := os.Stat(sock); err == nil && st.Mode()&os.ModeSocket != 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	e.PushStatusAndLabels()
	var report strings.Builder
	removed, recoveries := e.SweepWorktrees(&report)
	logged := report.Len() > 0 && e.logSweep(report.String())
	if len(recoveries) > 0 {
		msg := "wt remove failed"
		if logged {
			msg += " (see hook.log)"
		}
		said = append(said, msg+", files in "+tildify(filepath.Dir(recoveries[0])))
	} else if n := len(removed); n > 0 {
		said = append(said, fmt.Sprintf("removed %d old worktree%s (branches stay; what git does not have, build folders aside, kept a month)", n, plural(n)))
	}
	if len(said) > 0 {
		e.Mux().SayToSession(6000, "weaver: "+strings.Join(said, "; "))
	}
}

func (e *Env) openHookLog() (*os.File, error) {
	return os.OpenFile(e.StateDir+"/hook.log", os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
}

// Rex clips long paths. Only point to the log if it has the full report.
func (e *Env) logSweep(report string) bool {
	log, err := e.openHookLog()
	if err != nil {
		return false
	}
	_, err = log.WriteString(report)
	closeErr := log.Close()
	return err == nil && closeErr == nil
}

// Sweep is `wvr gc`: what is gone or left behind (agents' states, old
// files, dead sockets), then the worktrees weaver made that are done with.
func (e *Env) Sweep() {
	e.GC()
	e.SweepWorktrees(os.Stdout)
}
