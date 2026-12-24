package wvr

import (
	"reflect"
	"testing"
)

// A key on a board other than home's is the wvr commands home's would run,
// for once that board has ended: Alt y's popover, or wvr ls in a terminal.
func TestKeyCommands(t *testing.T) {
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
		{"new", lost, [][]string{{"_popup", "new"}}},
		{"close", agent, [][]string{{"_popup", "close", "7"}}},
		{"close", agent + "\na9\t9\t4\ty", [][]string{{"_popup", "close", "7", "9"}}},
		{"close", lost, [][]string{{"_popup", "forget", "sid-1"}}},
		{"adopt", agent, [][]string{{"_popup", "adopt", "7"}}},
		{"adopt", lost, [][]string{{"_popup", "adopt"}}},
		{"alt-1", "", [][]string{{"next"}}},
		{"tidy", agent, [][]string{{"_popup", "tidy"}}},
		{"restart", agent, [][]string{{"restart", "7"}}},
		{"restart", lost, nil},
		{"ctrl-e", lost, nil},
	} {
		if cmds := keyCommands(c.key, c.sel); !reflect.DeepEqual(cmds, c.cmds) {
			t.Errorf("%s on %q: %q, want %q", c.key, c.sel, cmds, c.cmds)
		}
	}
}
