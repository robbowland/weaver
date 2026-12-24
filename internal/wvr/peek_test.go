package wvr

import (
	"reflect"
	"testing"
)

// In Alt y's popover, what would open a dialog or go elsewhere is left for once the
// popover has closed, as the wvr commands the board would have run.
func TestPeekChoice(t *testing.T) {
	agent := "a7\t7\t3\tx"
	lost := "lsid-1\tsid-1\t\tx"
	for _, c := range []struct {
		key, sel string
		cmds     [][]string
	}{
		{"jump", agent, [][]string{{"_goto", "7", "3"}}},
		{"resume", lost, [][]string{{"resume", "sid-1"}}},
		{"jump", lost, [][]string{{"resume", "sid-1"}}},
		{"ctrl-e", agent, [][]string{{"_goto", "7", "3"}, {"review", "7"}}},
		{"new", agent, [][]string{{"_popup", "new", "--from", "7"}}},
		{"new", "", [][]string{{"_popup", "new"}}},
		{"close", agent, [][]string{{"_popup", "close", "7"}}},
		{"close", agent + "\na9\t9\t4\ty", [][]string{{"_popup", "close", "7", "9"}}},
		{"close", lost, [][]string{{"_popup", "forget", "sid-1"}}},
		{"adopt", agent, [][]string{{"_popup", "adopt", "7"}}},
		{"adopt", lost, [][]string{{"_popup", "adopt"}}},
		{"alt-1", "", [][]string{{"next"}}},
		{"tidy", agent, [][]string{{"_popup", "tidy"}}},
		{"rename", agent, [][]string{{"_popup", "rename", "7"}}},
		{"rename", lost, nil},
		{"restart", agent, [][]string{{"restart", "7"}}},
		{"restart", lost, nil},
		{"ctrl-e", lost, nil},
	} {
		if cmds := peekChoice(c.key, c.sel); !reflect.DeepEqual(cmds, c.cmds) {
			t.Errorf("%s on %q: %q, want %q", c.key, c.sel, cmds, c.cmds)
		}
	}
}
