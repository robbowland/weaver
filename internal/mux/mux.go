// Package mux is weaver's words for what its sessions on Rex hold: panes
// and windows by the ids weaver's files keep, and the programs it starts
// in them (rex.Fleet acts on them). weaver's own policy (thread numbers,
// state files, what counts as seen) stays out of it.
package mux

import (
	"strings"

	"github.com/robbowland/weaver/internal/cli"
)

// PaneID is a pane as weaver's file names and records keep it: the number
// weaver gave its Rex block, "3".
type PaneID string

// WindowID is a window as weaver's files keep it: the number weaver gave
// its Rex window, "12".
type WindowID string

// ParsePane is the pane s names (its number); false when it names none.
func ParsePane(s string) (PaneID, bool) {
	s = strings.TrimSpace(s)
	return PaneID(s), cli.Digits(s)
}

// ParseWindow is the window s names (its number); false when it names
// none.
func ParseWindow(s string) (WindowID, bool) {
	s = strings.TrimSpace(s)
	return WindowID(s), cli.Digits(s)
}

// Pane is one pane of weaver's sessions, in Session (the multiplexer's
// id for it).
type Pane struct {
	ID         PaneID
	Session    string
	Window     WindowID
	WindowName string
	// SessionName is the label of the session it is in, which Rex's
	// sidebar shows.
	SessionName string
	Exited      bool
	Pid         int    // its program's process; 0 once that has exited
	Cmd         string // what weaver started in it; "" when it did not
	Title       string
	Cwd         string
}

// Window is one window of a session: its place, its name and whether it is
// the one the session shows.
type Window struct {
	ID     WindowID
	Index  int
	Name   string
	Width  int
	Active bool
}

// Spawn is a program for a new pane: argv in Dir (empty: the
// multiplexer's choice), with Env (KEY=VALUE) added to its environment.
// Keep keeps the pane when the program exits, for what it said last to be
// read (Rex says how it exited); else the pane goes with it. Sh starts it
// through /bin/sh, not your login shell, whose startup can take most of a
// second: for a program that needs nothing your shell sets.
type Spawn struct {
	Argv []string
	Dir  string
	Env  []string
	Keep bool
	Sh   bool
}

// HomeName is the label weaver gives home's window, weaver's board (which
// weaver knows by the place it gave it, 0, not by its label).
const HomeName = "home"

// NewWindow is a window to open: Spawn in its one pane, named Label, at
// index At (an error when that index is taken; a thread's session's first
// window has none). Pane is the one a thread's session opens with, when it
// is known already. Background leaves the session where it is.
type NewWindow struct {
	Spawn
	Pane       PaneID
	Label      string
	At         int
	Background bool
}

// NewSplit is a pane to open on the left of another: Cols wide (0: most of
// the window), titled Title, of the Of columns the other has (0: asked of
// the multiplexer). Background keeps the focus where it is.
type NewSplit struct {
	Spawn
	Cols       int
	Of         int
	Title      string
	Background bool
}
