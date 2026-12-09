package wvr

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/robbowland/weaver/internal/files"
	"github.com/robbowland/weaver/internal/rex"
	"github.com/robbowland/weaver/internal/session"
	"golang.org/x/term"
)

// FzfColors are the dashboards' fzf colours.
const FzfColors = "fg:-1,bg:-1,hl:-1:underline,fg+:#000000:strip,bg+:#ffffff,hl+:#000000:underline,gutter:-1," +
	"pointer:#000000,marker:#999999,header:-1,footer:#616161,border:#616161,preview-border:#616161,query:#ffffff," +
	"prompt:#999999,info:#616161,ghost:#616161,spinner:#616161,separator:#616161,label:#999999,scrollbar:#616161"

// fzfCmd is fzf with args and weaver's settings only: yours
// ($FZF_DEFAULT_OPTS, or its file) would change how weaver's lists look
// and what their keys do. env is more for its environment.
func fzfCmd(args []string, env ...string) *exec.Cmd {
	// No gutter column (fzf's draws a bar down the left).
	c := exec.Command("fzf", append([]string{"--gutter", " "}, args...)...)
	c.Env = append(os.Environ(), append([]string{"FZF_DEFAULT_OPTS=", "FZF_DEFAULT_OPTS_FILE="}, env...)...)
	return c
}

// lsKeys are the dashboard's keys while browsing; searching (/) unbinds
// them so they type.
const lsKeys = "j,k,g,G,n,x,space,h,a,r,R,m,v,e,s,q,?,/,1,2,3,4,5,6,7,8,9"

// Home is the home tab's board (`wvr home`): the dashboard, full-size and
// for good. What the session needs as it starts (old states swept, lost
// threads back, the counts and the threads' labels) runs behind
// it (`wvr _boot`), and reloads it when done.
func (e *Env) Home() error {
	if e.Session != "" {
		bestEffort(os.MkdirAll(e.StateDir, 0o755))
		sock := e.SockDir + "/" + e.SKey + ".fzf." + strconv.Itoa(os.Getpid()) + ".sock"
		c := exec.Command(e.Self, "_boot", sock)
		if log, err := os.OpenFile(e.StateDir+"/hook.log", os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644); err == nil {
			c.Stderr = log
		}
		c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		sideWork.RLock()
		if c.Start() == nil {
			go func() {
				bestEffort(c.Wait()) // what it says is in its log
				sideWork.RUnlock()
			}()
		} else {
			sideWork.RUnlock()
		}
	}
	os.Setenv("LS_HOME", "1")
	return e.Ls()
}

// follow has the home board, from its own process, follow what Rex says
// changed in weaver's sessions (rex.Fleet.Follow): a label given in Rex
// (a helper renaming the session its window is in, as Rex's SessionStart
// hook asks every agent to) is set back, and a window, block or session
// closed shows on every board at once (a thread whose window you closed
// ends with it). A change that comes while a push runs makes one more
// after it. Each time it follows again it pushes too: Rex replays nothing
// it sent while none followed. unfollow ends it, and returns once its rex
// events has ended and been waited for: the board calls it before it
// exits or starts again in a newer weaver, which would otherwise leave
// that running, or unreaped.
func (e *Env) follow() (unfollow func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	push := make(chan struct{}, 1)
	changed := func(string) {
		select {
		case push <- struct{}{}:
		default:
		}
	}
	go func() {
		for range push {
			sideWork.RLock()
			e.PushStatusAndLabels()
			sideWork.RUnlock()
		}
	}()
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			e.Mux().Follow(ctx, changed)
			select {
			case <-ctx.Done():
			case <-time.After(followAgain):
				changed("")
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// followAgain is how long follow waits to follow again once it stopped.
const followAgain = 5 * time.Second

// tendEvery is how often the home board tends the threads (tend).
const tendEvery = time.Minute

// tend is what the home board does now and then, from its own process,
// behind you and off the board's rows (which hooks redraw): the threads'
// pull requests read (notePRs), at once and then each round, and their
// agents an update of Claude Code left behind restarted once they rest
// (restartUpdated).
func (e *Env) tend() {
	go func() {
		m := newPRMemo()
		sideWork.RLock()
		e.notePRs(m)
		sideWork.RUnlock()
		for range time.Tick(tendEvery) {
			sideWork.RLock()
			e.notePRs(m)
			e.restartUpdated()
			sideWork.RUnlock()
		}
	}()
}

// Ls is the dashboard (`wvr ls`): fzf over the session's agents, which
// hooks reload through its socket as they change. Without fzf or a terminal,
// the board as text. The home board ($LS_HOME) stays: its keys act and it
// carries on; any other ends with a key, and acts.
func (e *Env) Ls() error {
	_, err := e.ls("", "")
	return err
}

// ls is the dashboard. In Alt y's popover (`wvr _peek`), peek is the file
// for what is chosen there (peekChoice) and at the pane whose row the
// cursor starts on; it ends with a key, and says which way tab and
// shift-tab went ("next", "prev"), else "".
func (e *Env) ls(peek, at string) (string, error) {
	home := os.Getenv("LS_HOME") != ""
	if _, err := exec.LookPath("fzf"); err != nil || !term.IsTerminal(1) {
		fmt.Print(e.PlainRows())
		return "", nil
	}
	q := session.Quote(e.Self)
	sh := "/bin/sh"
	if st, err := os.Stat("/bin/dash"); err == nil && st.Mode()&0o111 != 0 {
		sh = "/bin/dash"
	}
	var jumpAct, editAct, newAct, quitAct, resumeAct string
	// pick ends a board other than home's with key: fzf prints it, then
	// the row the cursor is on (the marks cleared first, or it would print
	// the rows marked instead).
	pick := func(key string) string { return "print(" + key + ")+clear-multi+accept" }
	if home {
		jumpAct = "execute-silent(" + q + " _goto {2} {3})"
		editAct = "execute-silent(" + q + " _goto {2} {3}; " + q + " review {2})"
		// The form in the popup Alt N opens, over the board (which the new
		// thread's status push reloads). fzf skips any action whose
		// template names a field, such as {2}, on an empty board: this one
		// prints the field for the action it returns.
		newAct = "transform:if [ \"$FZF_TOTAL_COUNT\" = 0 ]; then echo 'execute-silent(" + q + " _popup new)'; else printf '%s2})\\n' 'execute-silent(" + q + " _popup new --from {'; fi"
		// q and esc: back to the thread you came from, as Alt y's last
		// step does (not on to the views).
		quitAct = "execute-silent(" + q + " go back)"
		// In the background, as a jump is: you land on its window (or are
		// told why not), with no flash of the pane's own screen between.
		// Its error as a message (wvr _say).
		resumeAct = "execute-silent(o=$(" + q + " resume {2} 2>&1) || " + q + " _say \"$o\")+reload-sync(" + q + " _rows)"
	} else {
		jumpAct, editAct, newAct, quitAct, resumeAct = pick("jump"), pick("ctrl-e"), pick("new"), "abort", pick("resume")
	}
	// x, a and tab open dialogs or go to other windows: in
	// the popover, which is in the way of both, they end it and say so.
	// x closes the threads marked, when any are, else the row's.
	closeAct := "transform:if [ \"$FZF_SELECT_COUNT\" -gt 0 ]; then echo 'execute-silent(" + q + " _popup close {+2})'; " +
		"else case {1} in a*) echo 'execute-silent(" + q + " _popup close {2})' ;; l*) echo 'execute-silent(" + q + " _popup forget {2})' ;; esac; fi"
	// space marks the row's agent for x to close with the others marked,
	// and moves on; a right-click or a shift-click (fzf's other ways to
	// mark) marks the row clicked. Only an agent's row is marked: a
	// heading has nothing to close, and a lost thread is forgotten one at
	// a time.
	mark := func(then string) string {
		return "transform:case {1} in a*) echo 'toggle" + then + "+transform(" + q + " _hf)' ;; esac"
	}
	// An agent you started by hand, adopted; else the picker of
	// conversations (on an empty board too, as n's field is made).
	adoptAct := "transform:if [ \"$FZF_TOTAL_COUNT\" = 0 ]; then echo 'execute-silent(" + q + " _popup adopt)'; else printf '%s2})\\n' 'execute-silent(" + q + " _popup adopt {'; fi"
	// In place, on its own row (modes.go), in the popover too.
	renameAct := "transform:case {1} in a*) " + q + " _mode rename {2} ;; esac"
	holdAct := "transform:case {1} in a*) " + q + " _mode hold {2} ;; esac"
	restartAct := "transform:case {1} in a*) echo 'execute-silent(" + q + " restart {2})' ;; esac"
	// Under REVIEWS or back under its project, in the popover too. Where
	// it is filed now, or why not (a read-only thread), as a message (wvr
	// _say): a row under NEEDS YOU stays there either way.
	moveAct := "transform:case {1} in a*) echo 'execute-silent(o=$(" + q + " move {2} 2>&1); " + q + " _say \"$o\")' ;; esac"
	nextAct, prevAct := "execute-silent("+q+" go next)", "execute-silent("+q+" go prev)"
	if peek != "" {
		closeAct = "transform:if [ \"$FZF_SELECT_COUNT\" -gt 0 ]; then echo 'print(close)+accept'; else case {1} in a*|l*) echo 'print(close)+accept' ;; esac; fi"
		restartAct = "transform:case {1} in a*) echo '" + pick("restart") + "' ;; esac"
		adoptAct, nextAct, prevAct = pick("adopt"), pick("next"), pick("prev")
	}
	os.Setenv("LS_JUMP", jumpAct)
	if err := e.SockDirReady(); err != nil {
		return "", err
	}
	// Hooks reload this dashboard through its socket as agents change; its
	// files go with it, also when its pane is closed under it.
	base := e.SockDir + "/" + e.SKey + ".fzf." + strconv.Itoa(os.Getpid())
	if peek != "" {
		base = e.SockDir + "/" + e.SKey + ".fzf.p" + strconv.Itoa(os.Getpid())
	}
	sock := base + ".sock"
	side := session.BoardFiles(base)
	unfollow := func() {}
	if home {
		unfollow = e.follow()
	}
	clean := func() {
		unfollow()
		for _, f := range side {
			os.Remove(f)
		}
	}
	sig := make(chan os.Signal, 4)
	signal.Notify(sig, syscall.SIGHUP, syscall.SIGTERM, os.Interrupt)
	go func() {
		for s := range sig {
			switch s {
			case syscall.SIGHUP:
				clean()
				os.Remove(base + ".born")
				rex.Close()
				os.Exit(129)
			case syscall.SIGTERM:
				clean()
				os.Remove(base + ".born")
				rex.Close()
				os.Exit(143)
			}
			// ctrl-c is fzf's (it ends with 130); the board carries on.
		}
	}()
	defer func() {
		clean()
		os.Remove(base + ".born")
	}()
	// The home board outlives installs of weaver (installs.go): when it
	// started and from which, for _chrome to tell that a newer weaver is
	// installed under it.
	if home {
		e.markBorn(base + ".born")
		e.watchInstalls(base+".born", sock)
		e.tend()
		// The windows' labels as this weaver makes them: an install may
		// have changed that under a running session, whose home board then
		// starts again in it.
		e.PushStatusAndLabels()
	}
	for {
		for _, f := range side {
			if files.Exists(f) {
				os.Remove(f)
			}
		}
		os.Setenv("FZF_SOCK", sock)
		rows := e.Rows("")
		// The popover opens on its thread: shown, when it was folded away.
		if peek != "" && at != "" {
			if sec := foldedIn(base, at); sec != "" {
				Fold([]string{"m" + sec})
				rows = e.Rows("")
			}
		}
		items := strings.Count(rows, "\n")
		if items == 0 {
			os.Setenv("LS_EMPTY", "1")
		}
		foot := strings.TrimRight(e.Footer(), "\n")
		os.Unsetenv("LS_EMPTY")
		header := strings.TrimRight(Title(), "\n")
		os.Unsetenv("FZF_SOCK")
		pw, _ := files.FirstLine(base + ".room")
		label, _ := files.FirstLine(base + ".label")
		bestEffort(os.WriteFile(base+".shown", []byte(pw+"\n"), 0o644))
		if pw == "" {
			pw = "down,50%,border-top,wrap,hidden"
		}
		args := []string{"--listen", sock, "--with-shell", sh + " -c",
			"--multi", "--track", "--id-nth", "1", "--delimiter", "\t", "--with-nth", "7..", "--nth", "2", "--tabstop", "1",
			"--no-sort", "--ansi", "--layout", "reverse",
			"--no-input", "--header", header, "--header-first",
			"--border", "sharp", "--border-label", label, "--border-label-pos", "3",
			"--highlight-line", "--pointer", " ", "--marker", "•", "--ellipsis", "…",
			"--scrollbar", "│", "--footer", foot, "--footer-border", "none",
			"--color", FzfColors,
			"--prompt", "/ ", "--ghost", "search threads", "--info", "hidden", "--no-separator",
			"--preview", q + " _preview {2} {6} {1}", "--preview-window", pw,
			"--bind", "resize:reload-sync(LS_REMEASURE=1 " + q + " _rows)", "--bind", "load:transform(" + q + " _chrome)",
			"--bind", "focus:" + focusRefresh("transform(COLOR=1 "+q+" _refresh)") + `+transform:case {1} in a*) ;; *) case $FZF_ACTION in up|page-up|half-page-up|offset-up|scroll-up|up-match|prev-*) t={4}; [ -n "$t" ] || t={5} ;; *) t={5}; [ -n "$t" ] || t={4} ;; esac; [ -n "$t" ] && echo "pos($t)" ;; esac`,
			"--bind", "j:down,k:up,g,home:first,G,end:last,q:" + quitAct,
			// An edit open (modes.go) is done; else the row's thread.
			"--bind", "enter,double-click:transform:case \"$FZF_PROMPT\" in rename\\ *|hold\\ *) " + q + " _modedone \"$FZF_PROMPT\" \"$FZF_QUERY\" ;; " +
				"*) case {1} in a*) echo '" + jumpAct + "' ;; l*) echo '" + resumeAct + "' ;; m*) echo 'execute-silent(" + q + " _fold {1})+reload-sync(" + q + " _rows)' ;; esac ;; esac",
		}
		for _, r := range [][3]int{{1, 2, 3}, {4, 5, 6}, {7, 8, 9}} {
			var bs []string
			for _, n := range r {
				bs = append(bs, fmt.Sprintf("%d:transform(sed -n %dp '%s.keys')", n, n, base))
			}
			args = append(args, "--bind", strings.Join(bs, ","))
		}
		args = append(args,
			"--bind", "n:"+newAct,
			// Its card in a popup over the board.
			"--bind", "x:"+closeAct,
			"--bind", "space:"+mark("+down"), "--bind", "right-click,shift-left-click,shift-right-click:"+mark(""),
			"--bind", "a:"+adoptAct,
			"--bind", "r:"+renameAct,
			"--bind", "h:"+holdAct,
			"--bind", "R:"+restartAct,
			"--bind", "m:"+moveAct,
			"--bind", "v,e,ctrl-e:transform:case {1} in a*) echo '"+editAct+"' ;; esac",
			"--bind", "s:transform("+q+" _view screen)",
			// Tab and shift-tab: the next and previous view, as a tab bar.
			"--bind", "tab:"+nextAct, "--bind", "btab:"+prevAct,
			"--bind", "?:transform("+q+" _view help)",
			// The footer's hints are buttons.
			"--bind", "click-footer:transform("+q+" _click board)",
			"--bind", "click-header:transform("+q+" _click title)",
			"--bind", "ctrl-r:"+cardUnscrolled+"+reload-sync("+q+" _rows)+refresh-preview",
			"--bind", "/:show-input+unbind("+lsKeys+")+transform("+q+" _hf)",
			// Out of a search or an edit, the board as it was.
			"--bind", `esc:clear-query+transform{if [ "$FZF_INPUT_STATE" = hidden ]; then echo '`+quitAct+`'; else echo '`+browseActs(q)+`'; fi}`)
		args = append(args, cardScrollBinds...)
		if peek != "" {
			// Alt y again closes it, as a toggle; Alt N and Alt 1 work in it
			// as they do anywhere. It opens on the thread it is over.
			args = append(args, "--bind", "alt-y:abort", "--bind", "alt-N,alt-n:"+newAct, "--bind", "alt-1:"+pick("alt-1"))
			if i := rowOf(rows, "a"+at); at != "" && i > 0 {
				args = append(args, "--sync", "--bind", "start:pos("+strconv.Itoa(i)+")")
			}
		}
		c := fzfCmd(args)
		c.Stdin = strings.NewReader(rows)
		c.Stderr = os.Stderr
		outb, err := c.Output()
		rc := 0
		if x, ok := err.(*exec.ExitError); ok {
			rc = x.ExitCode()
		}
		out := strings.TrimRight(string(outb), "\n")
		clean()
		if home {
			// The home board does not end: ctrl-c starts it again. Not
			// without its terminal (the pane or the session closed).
			if rc == 2 {
				return "", nil
			}
			t, err := os.Open("/dev/tty")
			if err != nil {
				return "", nil
			}
			_ = t.Close() // opened only to see that there is one
			// A newer weaver is installed (_chrome ended the board for it):
			// the board starts again in it, whose keys know its rows.
			if next, ok := e.successor(base + ".born"); ok {
				unfollow()
				os.Remove(base + ".born")
				bestEffort(startAgainIn(next, "ls"))
			}
			time.Sleep(200 * time.Millisecond)
			continue
		}
		if out == "" {
			return "", nil
		}
		// A key fzf printed (print), then the item (x's: the items marked,
		// when any are); the key alone on an empty board; a bare item when
		// fzf accepted on its own.
		key, sel := "", ""
		if k, s, ok := strings.Cut(out, "\n"); ok {
			key, sel = k, s
		} else if slices.Contains(boardKeys, out) {
			key = out
		} else {
			key, sel = "jump", out
		}
		if peek != "" {
			step, cmds := peekChoice(key, sel)
			return step, writePeek(peek, cmds)
		}
		pane, tab := "", ""
		if sel != "" && (sel[0] == 'a' || sel[0] == 'l') {
			if sel[0] == 'l' {
				key = "resume"
			}
			f := strings.Split(sel, "\t")
			if len(f) > 2 {
				pane, tab = f[1], f[2]
			}
		}
		switch key {
		case "resume":
			// A lost thread: back in a session of its own (where you land).
			if pane != "" {
				bestEffort(exec.Command(e.Self, "resume", pane).Run())
			}
			return "", nil
		case "new":
			a := []string{"new"}
			if pane != "" {
				a = append(a, "--from", pane)
			}
			c := exec.Command(e.Self, a...)
			c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
			err := c.Run()
			rc := 0
			if x, ok := err.(*exec.ExitError); ok {
				rc = x.ExitCode()
			}
			if rc == 0 {
				return "", nil
			}
			if rc != 130 {
				time.Sleep(1500 * time.Millisecond)
			}
			continue
		}
		if pane == "" {
			return "", nil
		}
		bestEffort(exec.Command(e.Self, "_goto", pane, tab).Run())
		if key == "ctrl-e" {
			rex.Close()
			syscall.Exec(e.Self, []string{e.Self, "review", pane}, os.Environ())
		}
		return "", nil
	}
}

// boardKeys are the keys a board prints alone, on an empty board.
var boardKeys = []string{"new", "jump", "ctrl-e", "adopt", "next", "prev", "alt-1"}

// rowOf is the line (from 1) of the board's rows whose item id is id; 0
// when none is.
func rowOf(rows, id string) int {
	for i, l := range strings.Split(rows, "\n") {
		if f, _, _ := strings.Cut(l, "\t"); f == id {
			return i + 1
		}
	}
	return 0
}

// boardHelp is the board's ? card: first the views hidden (views: those
// you hid, h on a view's setup card), each with the command that shows it
// again, which no key on the board does; then the keys (Help).
func (e *Env) boardHelp() string {
	_, hidden := e.views()
	out := ""
	for _, n := range hidden {
		out += helpRow(strings.ToUpper(n), "wvr view "+n+" shows it again", "(in a shell)")
	}
	if out == "" {
		return Help()
	}
	return CGrey + "HIDDEN VIEWS" + COff + " " + CDim + "(you hid them: h on a view's setup)" + COff + "\n" + out + "\n" + Help()
}

// peekChoice is what key, pressed on the board's line sel ("" on an empty
// board; for x, the lines marked when any are) in Alt y's popover, asks
// for: tab and shift-tab's step to the views beside it ("next", "prev"),
// or the wvr commands to run once the popover has closed, which it would
// be in the way of.
func peekChoice(key, sel string) (string, [][]string) {
	kind, id, tab := "", "", ""
	first, _, _ := strings.Cut(sel, "\n")
	if f := strings.Split(first, "\t"); first != "" && len(f) > 2 {
		kind, id, tab = first[:1], f[1], f[2]
	}
	agentRow, lost := kind == "a", kind == "l"
	switch key {
	case "next", "prev":
		return key, nil
	case "alt-1":
		return "", [][]string{{"next"}}
	case "new":
		if agentRow {
			return "", [][]string{{"_popup", "new", "--from", id}}
		}
		return "", [][]string{{"_popup", "new"}}
	case "adopt":
		if agentRow {
			return "", [][]string{{"_popup", "adopt", id}}
		}
		return "", [][]string{{"_popup", "adopt"}}
	case "rename":
		if agentRow {
			return "", [][]string{{"_popup", "rename", id}}
		}
	case "restart":
		if agentRow {
			return "", [][]string{{"restart", id}}
		}
	case "close":
		switch {
		case agentRow:
			cmd := []string{"_popup", "close"}
			for l := range strings.Lines(sel) {
				if f := strings.Split(l, "\t"); len(f) > 1 {
					cmd = append(cmd, f[1])
				}
			}
			return "", [][]string{cmd}
		case lost:
			return "", [][]string{{"_popup", "forget", id}}
		}
	case "ctrl-e":
		if agentRow {
			return "", [][]string{{"_goto", id, tab}, {"review", id}}
		}
	case "jump", "resume":
		switch {
		case agentRow:
			return "", [][]string{{"_goto", id, tab}}
		case lost:
			return "", [][]string{{"resume", id}}
		}
	}
	return "", nil
}

// writePeek writes cmds to the popover's file f, one a line, its words
// tab-separated.
func writePeek(f string, cmds [][]string) error {
	var b strings.Builder
	for _, c := range cmds {
		b.WriteString(strings.Join(c, "\t") + "\n")
	}
	return os.WriteFile(f, []byte(b.String()), 0o600)
}
