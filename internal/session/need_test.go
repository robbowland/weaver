package session

import (
	"slices"
	"testing"

	"github.com/robbowland/weaver/internal/agent"
)

// alt+1 goes first where the board's first row does: of a thread's agent and
// its helper both waiting on you, to the one that has waited longest.
func TestQueueStartsAtTheBoardsFirstRow(t *testing.T) {
	rows := []Row{
		{Pane: "1", Session: "a", Tnum: 1, State: agent.StateNeedsYou, Since: 100, Waiting: "Bash: rm"},
		{Pane: "2", Session: "b", Tnum: 2, State: agent.StateNeedsYou, Since: 75, Waiting: "Bash: ls"},
		{Pane: "3", Session: "a", State: agent.StateNeedsYou, Since: 50, WindowName: "tests", Waiting: "Bash: make"},
		{Pane: "4", Session: "c", Tnum: 3, State: agent.StateDone, Since: 10},
		{Pane: "5", Session: "c", State: agent.StateDone, Since: 5},
		{Pane: "6", Session: "d", Tnum: 4, State: agent.StateWorking, Since: 1},
	}
	rollUp(rows)
	board, q := Threads(rows), Queue(rows, 200)
	Order(board, 200)
	if len(board) != 4 || board[0].Tnum != 1 || board[0].Waiting != "tests: Bash: make" || board[1].Tnum != 2 || board[2].Tnum != 3 {
		t.Errorf("the board: %+v", board)
	}
	var to []string
	for _, r := range q {
		to = append(to, string(r.Pane))
	}
	if !slices.Equal(to, []string{"3", "2", "1", "4"}) {
		t.Errorf("alt+1 goes to %v, want 3 2 1 4", to)
	}
}
