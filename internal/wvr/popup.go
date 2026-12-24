package wvr

import (
	"errors"
	"os"
	"syscall"

	"github.com/robbowland/weaver/internal/cli"
	"github.com/robbowland/weaver/internal/files"
	"github.com/robbowland/weaver/internal/mux"
)

// Dialogs open as popups over where you are, each kind one size, so one
// looks and lands the same however it was asked for (a key, a
// click), and what you were looking at stays behind it.

// popupSize is how big a kind of dialog is on a terminal: a share of it,
// within bounds (the least it needs, the most worth reading).
type popupSize struct {
	share      float64
	minW, maxW int
	hShare     float64
	minH, maxH int
}

var (
	// The new-thread form and its pickers: wide where there is room (paths
	// are long), as tall as its rows and a task of some lines need, so its
	// keys stay near what they act on.
	formSize = popupSize{0.62, 96, 160, 0, 28, 28}
	// A card: closing a thread, forgetting a lost one.
	cardSize = popupSize{0.5, 80, 120, 0, 14, 14}
	// A thread's new name: one line to type it on, with what it does.
	nameSize = popupSize{0.5, 72, 120, 0, 8, 8}
	// The agent that helps tidy the board: room to read its suggestions.
	tidySize = popupSize{0.6, 96, 140, 0.7, 24, 50}
	// Alt y's popover over a thread: the board, most of the terminal, the
	// thread still there around it.
	peekSize = popupSize{0.9, 60, 1 << 16, 0.9, 16, 1 << 16}
)

// of is the size on a terminal cw x ch (never past its edges).
func (z popupSize) of(cw, ch int) (w, h int) {
	w = min(max(int(float64(cw)*z.share), z.minW), z.maxW)
	h = min(max(int(float64(ch)*z.hShare), z.minH), z.maxH)
	if cw > 4 {
		w = min(w, cw-4)
	}
	if ch > 4 {
		h = min(h, ch-2)
	}
	return w, h
}

// formPopup opens `wvr ARGS` (the form) in a popup, in dir.
func (e *Env) formPopup(dir string, args ...string) error {
	return e.popup("the form", formSize, dir, args)
}

// cardPopup opens `wvr ARGS` (a card) in a popup.
func (e *Env) cardPopup(args ...string) error {
	return e.popup("the card", cardSize, "", args)
}

// popup opens wvr with args (what it shows) in a popup of size z, in dir,
// over where you are, from a process of its own, so whatever asked (a
// list, waiting on its command) goes on at once.
func (e *Env) popup(what string, z popupSize, dir string, args []string) error {
	c, _ := e.Mux().Popup(z.of, mux.Spawn{Argv: append([]string{e.Self}, args...), Dir: dir})
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := c.Start(); err != nil {
		e.Mux().Say(2500, "weaver: could not open "+what)
		return cli.ErrSaid
	}
	return nil
}

// Popup is `wvr _popup new|close|forget ...`: the board's n, x on a thread,
// x on a lost one, as Alt N opens its dialog, and Rex's Ctrl q.
func (e *Env) Popup(args []string) error {
	switch arg(args, 0) {
	case "new":
		// The board's n: on a row with no agent (held, lost, a fold) the
		// thread starts from no agent's repository.
		if _, ok := e.parsePane(arg(args, 2)); !ok {
			args = args[:1]
		}
		dir, _ := os.Getwd()
		return e.formPopup(dir, args...)
	case "close":
		// A card for several is taller: two rows for each thread past the
		// first, its own and room for a worktree of its that stays.
		z := cardSize
		if n := len(args) - 1; n > 1 {
			z.minH += 2 * (n - 1)
			z.maxH = z.minH
		}
		return e.popup("the card", z, "", args)
	case "forget":
		return e.cardPopup(append([]string{"resume", "--forget"}, args[1:]...)...)
	case "tidy":
		dir, _ := os.Getwd()
		return e.popup("the agent", tidySize, dir, args)
	case "quit":
		// Ctrl q asks, in the card, only when quitting would cost
		// something, or what it would cost cannot be read (Rex does not
		// say what runs); else it quits at once: the threads come back,
		// and a question asked every time becomes a reflex
		// (docs/decisions.md).
		rows, now, known := e.QuitRows()
		if work, bg, editing := e.quitLoses(rows, now); !known || work+bg+editing > 0 {
			return e.cardPopup("quit")
		}
		if err := e.quitNow(rows); err != nil {
			e.Mux().Say(2500, "weaver: "+err.Error())
			return cli.ErrSaid
		}
		return nil
	case "adopt":
		// An agent you started by hand becomes a thread where it is, said on
		// the status line; anything else opens the picker of conversations.
		if p, ok := e.paneArg(arg(args, 1)); ok && files.Exists(e.StateFile(p)) && !files.Exists(e.ThreadFile(p)) {
			msg, err := e.adoptPane(p)
			if err != nil {
				msg = "weaver: " + err.Error()
			}
			e.Mux().Say(3000, msg)
			return nil
		}
		dir, _ := os.Getwd()
		return e.formPopup(dir, "adopt")
	case "rename":
		// Only a thread has a name to give it.
		p, ok := e.paneArg(arg(args, 1))
		if !ok || !files.Exists(e.ThreadFile(p)) {
			e.Mux().Say(3000, "weaver: only a thread can be renamed: adopt it first (a)")
			return nil
		}
		return e.popup("the prompt", nameSize, "", []string{"rename", string(p)})
	}
	return errors.New("usage: wvr _popup new [--from PANE] | close PANE... | forget THREAD | adopt [PANE] | rename PANE | tidy | quit")
}
