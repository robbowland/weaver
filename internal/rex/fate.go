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
	// FateUnknown: Rex does not say. What it takes to know may be there at
	// a later look.
	FateUnknown Fate = iota
	// FateShown: Rex shows the pane, its program running or exited.
	FateShown
	// FateClosed: its session runs on without it: you closed it.
	FateClosed
	// FateEnded: its session has ended, on the server weaver made it on:
	// closed by hand, or quit.
	FateEnded
	// FateLost: its session went with its server or the machine (one Rex
	// brought back since is a husk: Restored), or weaver has no record of
	// the pane or of how its session went.
	FateLost
)

// Fate is what has become of pane p, from weaver's records of p's own
// session and what Rex says of it now. FateClosed, FateEnded and FateLost
// are for good: a number is never given to another pane.
func (f Fleet) Fate(p mux.PaneID) Fate {
	r := f.Home.ids()
	if _, err := files.FirstLine(r.path("n", string(p))); errors.Is(err, fs.ErrNotExist) {
		return FateLost
	}
	// Only a pane with no session recorded is home's (ids): one whose record
	// cannot be read would look closed there.
	in, err := files.FirstLine(r.path("in", string(p)))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return FateUnknown
	}
	s := f.in(in)
	if s.ID == "" {
		return FateUnknown
	}
	if s.Restored() {
		return FateLost
	}
	_, recorded := r.session(s.ID)
	live, err := sessions()
	switch {
	case err != nil:
		return FateUnknown
	case !live[s.ID] && recorded:
		return FateEnded
	case !live[s.ID]:
		return FateLost
	}
	for {
		b, err := s.block(p)
		if err != nil {
			return FateUnknown
		}
		v, err := s.view()
		if err != nil {
			return FateUnknown
		}
		if v.windowOf(b) != "" {
			return FateShown
		}
		// A pane started again (Respawn) has another block, and loses its old
		// one only once its number names that: not there under the name it
		// still has, it was closed.
		if now, err := s.block(p); err == nil && now == b {
			return FateClosed
		}
	}
}
