package session

import (
	"os"
	"strconv"
	"strings"

	"github.com/robbowland/weaver/internal/cli"
	"github.com/robbowland/weaver/internal/mux"
	"github.com/robbowland/weaver/internal/process"
)

// PanelPane is the agent's review panel, while it runs (its record
// without a pid, when it has not recorded itself yet: its pane).
func (e *Env) PanelPane(pane mux.PaneID) mux.PaneID {
	b, err := os.ReadFile(e.PaneFile(pane, "panel"))
	if err != nil {
		return ""
	}
	ls := strings.SplitN(string(b), "\n", 3)
	nv, pid := ls[0], ""
	if len(ls) > 1 {
		pid = ls[1]
	}
	if !cli.Digits(nv) && nv != "" {
		return ""
	}
	if pid != "" && !cli.Digits(pid) {
		pid = ""
	}
	if pid != "" {
		if n, _ := strconv.Atoi(pid); !process.Alive(n) {
			return ""
		}
	}
	return mux.PaneID(nv)
}
