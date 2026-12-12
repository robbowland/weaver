// Package agent is what weaver knows of a coding agent: the states it can
// be in, the record of its state file, and how each of its hook events
// changes that record.
package agent

import "cmp"

// The cells of the states (State.Cell).
const (
	CellNeedsYou    = "[!]"
	CellDone        = "[x]"
	CellWorking     = "[/]"
	CellIdle        = "[ ]"
	CellInterrupted = "[-]"
	CellEnded       = "[-]"
)

// State is what an agent is doing, as far as you are concerned
// (docs/design.md, State file).
type State string

const (
	StateWorking     State = "working"
	StateNeedsYou    State = "needs-you"
	StateDone        State = "done"
	StateIdle        State = "idle"
	StateInterrupted State = "interrupted"
	StateEnded       State = "ended"
	// StateStarting is a thread whose agent has not reported yet: on the
	// board only, never in a state file.
	StateStarting State = "starting"
)

// Kind identifies the CLI that owns a conversation, even when a wrapper runs it.
type Kind string

const (
	Claude Kind = "claude"
	Codex  Kind = "codex"
)

// Recorded takes the first known CLI from saved thread and session data.
// Records predating agent selection belong to Claude regardless of today's default.
func Recorded(kinds ...Kind) Kind {
	return cmp.Or(cmp.Or(kinds...), Claude)
}

// rank orders the states of one thread's sessions, the one it shows first
// (Record.Lead): needing you, under way, at rest.
func (s State) rank() int {
	switch s {
	case StateNeedsYou:
		return 0
	case StateWorking, StateStarting:
		return 1
	case StateDone, StateIdle, StateInterrupted, StateEnded:
	}
	return 2
}

// Cell is the state's cell: a mark between brackets, as the board, its
// counts and Worktrunk's branch markers show it.
func (s State) Cell() string {
	switch s {
	case StateNeedsYou:
		return CellNeedsYou
	case StateDone:
		return CellDone
	case StateWorking, StateStarting:
		return CellWorking
	case StateInterrupted:
		return CellInterrupted
	case StateEnded:
		return CellEnded
	case StateIdle:
		return CellIdle
	}
	return CellIdle
}
