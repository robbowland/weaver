package rex

import (
	"errors"
	"io/fs"

	"github.com/robbowland/weaver/internal/files"
	"github.com/robbowland/weaver/internal/mux"
)

// Fate is what has become of a pane weaver numbered.
type Fate int

const (
	// FateUnknown: it cannot be told now: Rex does not answer, or it is
	// another server's to say, which runs. A later look may.
	FateUnknown Fate = iota
	// FateShown: Rex has the pane, its program running or exited.
	FateShown
	// FateClosed: its session runs on without it: you closed it.
	FateClosed
	// FateEnded: its session has ended, on the server weaver made it on:
	// closed by hand, or quit.
	FateEnded
	// FateLost: its session went with its server or the machine (one Rex
	// brought back since is a husk: Restored), or weaver has no record of
	// the pane or of its session.
	FateLost
)

// FateOf is what has become of pane p (its number and records kept in dir).
// Rex says whether the pane is there, whichever session holds it now: you
// can move a window to another. Weaver's record of the session it started p
// in says how a pane that is not there went. FateClosed, FateEnded and
// FateLost hold for good, a number never being given to another pane, but
// for a close you undo in Rex, which it can for about a minute.
func FateOf(dir string, p mux.PaneID) Fate {
	r := ids{dir}
	for {
		block, err := files.FirstLine(r.path("n", string(p)))
		if errors.Is(err, fs.ErrNotExist) {
			return FateLost
		}
		in, inErr := files.FirstLine(r.path("in", string(p)))
		if err != nil || inErr != nil && !errors.Is(inErr, fs.ErrNotExist) {
			return FateUnknown
		}
		holder, err := sessionOf(block)
		if err != nil {
			return FateUnknown
		}
		live, err := sessions()
		if err != nil {
			return FateUnknown
		}
		// The server is asked for last: one that started meanwhile, whose
		// answers these may be, is then not the one p's session was made on.
		made, recorded := r.session(in)
		now, _ := r.id(string(p))
		switch {
		case made.elsewhere(serverPID()):
			return FateUnknown
		case Session{ID: in, Dir: dir}.Restored():
			return FateLost
		case holder != "":
			return FateShown
		case now != block:
			continue // started again meanwhile (Respawn), in another block
		}
		// For a moment no session holds it, as its window moves to another.
		if holder, err = sessionOf(block); holder != "" || err != nil {
			continue
		}
		switch {
		case live[in]:
			return FateClosed
		case recorded:
			return FateEnded
		}
		return FateLost
	}
}
