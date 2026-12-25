package rex

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"sync"

	"github.com/robbowland/weaver/internal/mux"
)

// Fleet is weaver's sessions on Rex as weaver acts on them: its home
// session (the board) and the sessions of its threads, one
// each (a thread's agent, its review panel, its helpers' windows).
// Rex finds a block or window only in its own session, so each call goes
// to the session weaver's numbers say the pane or window is in (in/<num>;
// one numbered before weaver kept that is home's). Here is the session wvr
// runs in, where what you see goes (a popup, a message); home's when it is
// none of them. Methods that steer what you see (focus, names, widths) are
// best-effort and say nothing of failing; a caller that needs to know
// reads the state after.
type Fleet struct {
	Home Session
	Here string
}

// in is the session of weaver's session id: home, or a thread's.
func (f Fleet) in(id string) Session {
	if id == "" {
		return f.Home
	}
	return f.Home.in(id)
}

// of is the session pane or window n is in.
func (f Fleet) of(n string) Session { return f.in(f.Home.ids().noted("in", n)) }

func (f Fleet) here() Session {
	if f.Here == "" {
		return f.Home
	}
	return f.in(f.Here)
}

// Has: is session id home's, or one of its threads'?
func (f Fleet) Has(id string) bool {
	if id == f.Home.ID {
		return true
	}
	m, ok := f.Home.ids().session(id)
	return ok && m.home == f.Home.ID
}

// Follow calls changed with the session, each time Rex says something
// weaver shows of the fleet's sessions (home's, and its threads') changed
// under it: a session's or window's label, a block closed (a window
// closed closes its blocks), a session gone. It follows `rex events`
// until that ends (the server gone, or it failed to start) or ctx is
// done, and returns once it has ended and been waited for. Rex sends
// nothing it missed in between: who follows again reads the state again.
func (f Fleet) Follow(ctx context.Context, changed func(session string)) {
	c := rexCmd("events", "--json")
	out, err := c.StdoutPipe()
	if err != nil || c.Start() != nil {
		return
	}
	// Its pipe closed too: the scan ends, whatever else holds rex's output.
	defer context.AfterFunc(ctx, func() {
		_ = c.Process.Kill()
		_ = out.Close()
	})()
	sc := bufio.NewScanner(out)
	sc.Buffer(nil, 4<<20) // an event is one message: 1 MiB on Rex's own server
	for sc.Scan() {
		if id, ok := shownChange(sc.Bytes()); ok && f.Has(id) {
			changed(id)
		}
	}
	// A line too long ends the scan, not rex: it would block writing.
	_ = c.Process.Kill()
	_ = c.Wait()
}

// shownEvents are the events of a session that change what weaver shows
// of it: its labels, and its blocks.
var shownEvents = map[string]bool{"session_label_changed": true, "window_label_changed": true, "block_closed": true}

// shownChange is the session a line of `rex events --json` says changed
// in a way weaver shows (shownEvents, or the session gone); false for any
// other event: Rex adds events.
func shownChange(line []byte) (string, bool) {
	var ev struct {
		Type    string `json:"type"`
		Payload struct {
			Session string `json:"session_id"`
			Event   struct {
				Type string `json:"type"`
			} `json:"event"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &ev) != nil {
		return "", false
	}
	shown := ev.Type == "session_destroyed" || (ev.Type == "session_event" && shownEvents[ev.Payload.Event.Type])
	return ev.Payload.Session, shown && ev.Payload.Session != ""
}

// threads are the sessions of the threads that run, as Rex lists them.
func (f Fleet) threads() ([]Session, error) {
	live, err := sessions()
	if err != nil {
		return nil, err
	}
	r := f.Home.ids()
	var out []Session
	for _, id := range r.threads(f.Home.ID) {
		if live[id] {
			out = append(out, f.in(id))
		}
	}
	return out, nil
}

// all is home and the sessions of the threads that run.
func (f Fleet) all() ([]Session, error) {
	ts, err := f.threads()
	return append([]Session{f.Home}, ts...), err
}

// each is what of does for every session of all, asked at once (a snapshot
// is a call each): their answers in order, or the first error.
func each[T any](ss []Session, of func(Session) ([]T, error)) ([]T, error) {
	got := make([][]T, len(ss))
	errs := make([]error, len(ss))
	var wg sync.WaitGroup
	for i, s := range ss {
		wg.Go(func() {
			got[i], errs[i] = of(s)
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	var out []T
	for _, g := range got {
		out = append(out, g...)
	}
	return out, nil
}

// Running: does home run?
func (f Fleet) Running() bool { return f.Home.Running() }

// Quit ends the threads' sessions, then home's, and last the one wvr runs
// in (Here: ctrl+q's card runs in a thread's), whose end is wvr's. When
// Rex will not list the threads, nothing: home's end would leave them
// running with no home.
func (f Fleet) Quit() error {
	ts, err := f.threads()
	if err != nil {
		return err
	}
	all := append(ts, f.Home)
	here := func(s Session) int {
		if s.ID == f.Here {
			return 1
		}
		return 0
	}
	slices.SortStableFunc(all, func(a, b Session) int { return here(a) - here(b) })
	for _, s := range all {
		if err := s.Quit(); err != nil {
			return err
		}
	}
	return nil
}

// look is a snapshot of home and of every thread's session that runs, in
// one rex do (fleetLua) rather than a call to list the sessions and one
// each to look at them: the sessions in order, home first, and their
// snapshots. A Rex without what that script uses (its error is the
// script's own, "-e:<line>: ...") is looked at session by session.
func (f Fleet) look(full bool) ([]Session, map[string]snapshot, error) {
	ts := f.Home.ids().threads(f.Home.ID)
	if wireReady() {
		return f.lookWire(ts, full)
	}
	var out struct {
		Live  list[string]        `json:"live"`
		Snaps map[string]snapshot `json:"snaps"`
	}
	err := do(f.Home.ID, fleetScript, map[string]any{"full": full, "threads": orNone(ts)}, &out)
	if err != nil && strings.Contains(err.Error(), "-e:") {
		return f.lookEach(full)
	}
	if err != nil {
		return nil, nil, err
	}
	ss := []Session{f.Home}
	for _, id := range ts {
		if _, ok := out.Snaps[id]; ok && id != f.Home.ID {
			ss = append(ss, f.in(id))
		}
	}
	return ss, out.Snaps, nil
}

// lookWire is look over the control connection: the sessions Rex runs,
// then home's and its running threads' snapshots (lookWire), a thread gone
// since the list left out.
func (f Fleet) lookWire(ts []string, full bool) ([]Session, map[string]snapshot, error) {
	live, err := sessions()
	if err != nil {
		return nil, nil, err
	}
	sids := []string{f.Home.ID}
	for _, id := range ts {
		if live[id] && id != f.Home.ID {
			sids = append(sids, id)
		}
	}
	m, err := lookWire(sids, full, func(sid string) bool { return sid != f.Home.ID })
	if err != nil {
		return nil, nil, err
	}
	ss := []Session{f.Home}
	for _, id := range sids[1:] {
		if _, ok := m[id]; ok {
			ss = append(ss, f.in(id))
		}
	}
	return ss, m, nil
}

// lookEach is look, a call for the sessions and one for each.
func (f Fleet) lookEach(full bool) ([]Session, map[string]snapshot, error) {
	ss, err := f.all()
	if err != nil {
		return nil, nil, err
	}
	sns, err := each(ss, func(s Session) ([]snapshot, error) {
		sn, err := s.snapshot(full)
		return []snapshot{sn}, err
	})
	if err != nil {
		return nil, nil, err
	}
	m := map[string]snapshot{}
	for i, s := range ss {
		m[s.ID] = sns[i]
	}
	return ss, m, nil
}

// fleetScript is the script look runs: fleetLua (a test's stand-in).
var fleetScript = fleetLua

// orNone is l, or an empty list for none: [] in JSON, which Lua reads as
// an empty table (null it reads as nil).
func orNone(l []string) []string {
	if l == nil {
		return []string{}
	}
	return l
}

// Panes are the panes of home and of every thread's session; an error
// when one of them did not answer (a pane not listed is one gone).
func (f Fleet) Panes() ([]mux.Pane, error) {
	ss, sns, err := f.look(true)
	if err != nil {
		return nil, err
	}
	var out []mux.Pane
	for _, s := range ss {
		out = append(out, s.panesOf(sns[s.ID])...)
	}
	return out, nil
}

// Windows are the windows of home and of every thread's session; the
// active one is Here's.
func (f Fleet) Windows() ([]mux.Window, error) {
	ss, sns, err := f.look(false)
	if err != nil {
		return nil, err
	}
	here := f.here().ID
	var out []mux.Window
	for _, s := range ss {
		ws := s.windowsOf(sns[s.ID])
		for i := range ws {
			ws[i].Active = ws[i].Active && s.ID == here
		}
		out = append(out, ws...)
	}
	return out, nil
}

// Active is the active pane where wvr runs.
func (f Fleet) Active() (mux.PaneID, bool) { return f.here().Active() }

// Screen is what pane p shows, with its colours.
func (f Fleet) Screen(p mux.PaneID) []byte { return f.of(string(p)).Screen(p) }

// OpenWindow opens a window in home: its id, its pane and its width.
func (f Fleet) OpenWindow(w mux.NewWindow) (mux.WindowID, mux.PaneID, int, error) {
	return f.Home.OpenWindow(w)
}

// PaneFor is the pane a thread's session is to open with (OpenSession), known
// before it is there: was, the one the thread was in, when Rex brought that
// back after its server restarted; else a new one.
func (f Fleet) PaneFor(was mux.PaneID) (mux.PaneID, error) {
	if _, _, ok := f.broughtBack(was); ok {
		return was, nil
	}
	n, err := f.Home.ids().reserve()
	return mux.PaneID(n), err
}

// OpenSession opens a thread's session, labelled label, w its first
// window with pane w.Pane (PaneFor; none given, a new one): the window, its
// pane and its width.
func (f Fleet) OpenSession(label string, w mux.NewWindow) (mux.WindowID, mux.PaneID, int, error) {
	if s, old, ok := f.broughtBack(w.Pane); ok && s.retake(f.Home, w.Pane, w.Spawn) == nil {
		return f.reopened(s, old, label, w)
	}
	if w.Pane == "" {
		p, err := f.PaneFor("")
		if err != nil {
			return "", "", 0, err
		}
		w.Pane = p
	}
	s, window, err := create(f.Home.Dir, label, madeSession{name: f.Home.Name, home: f.Home.ID}, w)
	if err != nil {
		return "", "", 0, err
	}
	wn, err := s.num(window)
	if err != nil {
		return "", "", 0, err
	}
	_ = s.ids().note("cmd", string(w.Pane), strings.Join(w.Argv, " "))
	if !w.Background {
		s.show(window)
	}
	return mux.WindowID(wn), w.Pane, s.drawnCols(w.Pane), nil
}

// reopened is OpenSession in session s, which Rex brought back after its
// server restarted: w's program has started in the place of the shell Rex
// left in its pane, in window old, and what else weaver started there, its
// review panel, closes. All that weaver did not start there stays as it is:
// Rex has started a helper's agent again in its window.
func (f Fleet) reopened(s Session, old window, label string, w mux.NewWindow) (mux.WindowID, mux.PaneID, int, error) {
	for _, l := range old.Layers {
		for _, b := range l.Blocks {
			if n, ok := s.ids().known(b.ID); ok && s.ids().noted("cmd", n) != "" {
				_ = s.callS("block.close", map[string]any{"block_id": b.ID}, nil)
			}
		}
	}
	wn, err := s.num(old.ID)
	if err != nil {
		return "", "", 0, err
	}
	s.SetLabel(label)
	s.Label(mux.WindowID(wn), w.Label)
	if !w.Background {
		s.show(old.ID)
	}
	return mux.WindowID(wn), w.Pane, s.drawnCols(w.Pane), nil
}

// broughtBack is the thread's session Rex brought back with pane p in it,
// and p's window there; false when there is none.
func (f Fleet) broughtBack(p mux.PaneID) (Session, window, bool) {
	s := f.of(string(p))
	if m, ok := s.ids().session(s.ID); !ok || m.home == "" || !s.Restored() {
		return Session{}, window{}, false
	}
	b, err := s.block(p)
	if err != nil {
		return Session{}, window{}, false
	}
	v, err := s.view() // an error when it no longer runs
	if err != nil {
		return Session{}, window{}, false
	}
	for _, w := range v.Windows {
		for _, l := range w.Layers {
			if slices.ContainsFunc(l.Blocks, func(x block) bool { return x.ID == b }) {
				return s, w, true
			}
		}
	}
	return Session{}, window{}, false
}

// EndRestoredHomes ends the home sessions Rex brought back that f's home was
// made in place of, a shell where each board was. One with another window or
// split in it is yours to close: weaver does not know what runs there.
func (f Fleet) EndRestoredHomes() {
	r := f.Home.ids()
	for _, id := range r.sessionIDs() {
		s := f.in(id)
		if m, ok := r.session(id); !ok || m.home != "" || m.name != f.Home.Name || id == f.Home.ID || !s.Restored() {
			continue
		}
		if ps, err := s.Panes(); err == nil && len(ps) == 1 {
			_ = s.Quit()
		}
	}
}

// CloseSession ends the session pane p is in, every pane in it with it;
// never home's.
func (f Fleet) CloseSession(p mux.PaneID) error {
	s := f.of(string(p))
	if s.ID == f.Home.ID {
		return errors.New("rex: no thread session for pane " + string(p))
	}
	return s.Quit()
}

// SplitLeft opens a pane on the left of pane of: the new pane (its
// program says its own pid: Rex starts it through the user's shell).
func (f Fleet) SplitLeft(of mux.PaneID, s mux.NewSplit) (mux.PaneID, error) {
	return f.of(string(of)).SplitLeft(of, s)
}

// Respawn starts s again in pane p, ending what runs there.
func (f Fleet) Respawn(p mux.PaneID, s mux.Spawn) error { return f.of(string(p)).Respawn(p, s) }

// Close ends pane p.
func (f Fleet) Close(p mux.PaneID) error { return f.of(string(p)).Close(p) }

// LabelSession labels the session window w is in, never home's.
func (f Fleet) LabelSession(w mux.WindowID, label string) {
	if s := f.of(string(w)); s.ID != f.Home.ID {
		s.SetLabel(label)
	}
}

// Label names window w, and Title pane p.
func (f Fleet) Label(w mux.WindowID, label string) { f.of(string(w)).Label(w, label) }
func (f Fleet) Title(p mux.PaneID, title string)   { f.of(string(p)).Title(p, title) }

// SetWidth makes pane p cols wide; Moved says whether someone else moved
// the split beside it; Zoom has it fill its window, or back.
func (f Fleet) SetWidth(p mux.PaneID, cols int) { f.of(string(p)).SetWidth(p, cols) }
func (f Fleet) Moved(p mux.PaneID) bool         { return f.of(string(p)).Moved(p) }
func (f Fleet) Zoom(p mux.PaneID)               { f.of(string(p)).Zoom(p) }

// Show shows window w; Focus pane p, its window first.
func (f Fleet) Show(w mux.WindowID) { f.of(string(w)).Show(w) }
func (f Fleet) Focus(p mux.PaneID)  { f.of(string(p)).Focus(p) }

// Say shows text for ms milliseconds where wvr runs; SayToSession in home,
// to everyone looking at it.
func (f Fleet) Say(ms int, text string)          { f.here().Say(ms, text) }
func (f Fleet) SayToSession(ms int, text string) { f.Home.Say(ms, text) }

// SayIn is Say in session id when it is the fleet's (home's, or a
// thread's): where you are, when that is not where wvr runs.
func (f Fleet) SayIn(id string, ms int, text string) {
	if f.Has(id) {
		f.Here = id
	}
	f.Say(ms, text)
}

// Popup is the command that shows sp over where wvr runs, sized by size
// from the terminal's columns and lines; it returns when the popup closes.
// False when no app shows the session.
func (f Fleet) Popup(size func(cols, lines int) (int, int), sp mux.Spawn) (*exec.Cmd, bool) {
	return f.here().Popup(size, sp)
}
