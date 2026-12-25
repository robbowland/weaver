package engine

import (
	"encoding/json"
	"os"
	"os/exec"

	"github.com/robbowland/weaver/internal/session"
)

// behind is what an event leaves for its background run ($WEAVER_BG): in
// the session the hook acted on (its name, its home's Rex id and the one it
// ran in), not its environment's, which may be another.
type behind struct {
	Session, SKey, RexID, RexHere string
	Start                         bool   // a session began: clean up too
	Labels                        bool   // the thread's labels may have changed, not its row alone
	Unmark, Mark, Marker          string // the worktree whose marker goes, and the one that gets Marker
}

// hookBg is `wvr hook --bg`: everything a hook does besides writing the
// state, after it, so the agent never waits on Rex, git or Worktrunk.
func hookBg(e *session.Env) {
	var b behind
	if json.Unmarshal([]byte(os.Getenv("WEAVER_BG")), &b) != nil {
		return
	}
	bestEffort(os.Unsetenv("WEAVER_BG"))
	e.Session, e.SKey, e.RexID, e.RexHere = b.Session, b.SKey, b.RexID, b.RexHere
	if b.Labels {
		e.PushStatusAndLabels()
	} else {
		e.PushStatus()
	}
	if b.Unmark != "" {
		wtMarker(b.Unmark, "")
	}
	if b.Mark != "" {
		wtMarker(b.Mark, b.Marker)
	}
	if b.Start {
		e.GC()
	}
}

// wtMarker sets or clears a Worktrunk branch marker in dir.
func wtMarker(dir, m string) {
	args := []string{"-C", dir, "config", "state", "marker", "clear"}
	if m != "" {
		args = []string{"-C", dir, "config", "state", "marker", "set", m}
	}
	bestEffort(exec.Command("wt", args...).Run()) // a branch's mark, nothing more
}
