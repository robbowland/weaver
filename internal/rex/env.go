package rex

import (
	"errors"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/robbowland/weaver/internal/adapter"
	"github.com/robbowland/weaver/internal/agent"
	"github.com/robbowland/weaver/internal/mux"
	"github.com/robbowland/weaver/internal/process"
)

// LaunchSettings carries the caller's settings to both key commands and
// login shells. Rex may have started with different CLI profiles.
func LaunchSettings(yield func(string, string) bool) {
	for _, key := range []string{"XDG_STATE_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME",
		"WEAVER_AGENT_WIDTH", "WEAVER_AGENT_MIN_COLS", "WEAVER_VIEWS", "WEAVER_AGENT"} {
		value, set := os.LookupEnv(key)
		if (set || key == "XDG_STATE_HOME" || key == "WEAVER_AGENT") && !yield(key, value) {
			return
		}
	}
	for _, a := range adapter.All() {
		if dir := a.Profile(); dir != "" && !yield(a.ProfileVar, dir) {
			return
		}
	}
}

// Here is where weaver runs, as Rex tells it (sessionHere, $REX_BLOCK):
// the session, its home (itself, but for a thread's session), weaver's
// name for it, the pane and the session's life; outside Rex, nothing.
type Here struct {
	Inside bool
	ID     string
	Home   string
	Name   string
	Pane   mux.PaneID
	Where  agent.Where
}

// Chosen: does weaver act on the Rex session it runs in? Only in a session
// weaver made; elsewhere (a Rex terminal of another session, a terminal
// outside Rex) weaver is in no session.
func Chosen(dir string) bool {
	sid := sessionHere()
	if sid == "" {
		return false
	}
	_, ok := ids{dir}.here(sid)
	return ok
}

// sessionHere is the Rex session weaver runs in: $REX_SESSION (which
// weaver's keys and its own commands set), else the one holding
// $REX_BLOCK, as Rex says: Rex gives its terminals no $REX_SESSION. The
// session Rex names is set as $REX_SESSION for what this wvr runs (the
// board's fzf and its wvr), which then need not ask. "" outside Rex, or
// when Rex does not answer.
func sessionHere() string {
	if sid := os.Getenv("REX_SESSION"); sid != "" {
		return sid
	}
	b := os.Getenv("REX_BLOCK")
	if !IsBlock(b) {
		return ""
	}
	sid := sessionOf(b)
	if sid != "" {
		_ = os.Setenv("REX_SESSION", sid)
	}
	return sid
}

// sessionOf is the session that holds block, as Rex says; "" when none
// does or Rex does not answer.
func sessionOf(block string) string {
	var out struct {
		Results []struct {
			Status string `json:"status"`
			Target struct {
				Session string `json:"session_id"`
			} `json:"target"`
		} `json:"results"`
	}
	in := map[string]any{"kinds": []string{"session"}, "queries": []string{block}}
	if err := call("target.resolve", in, &out); err != nil || len(out.Results) != 1 || out.Results[0].Status != "resolved" {
		return ""
	}
	return out.Results[0].Target.Session
}

// FromEnv is where weaver runs on Rex, its numbers kept in dir. A session
// weaver did not make is called by its id.
func FromEnv(dir string) Here {
	sid := sessionHere()
	if sid == "" {
		return Here{}
	}
	r := ids{dir}
	h := Here{Inside: true, ID: sid, Home: sid, Where: agent.Where{Server: serverPID(), Session: sid}}
	if m, ok := r.here(sid); ok {
		h.Name = m.name
		if m.home != "" {
			h.Home = m.home
		}
	} else {
		h.Name = strings.TrimPrefix(sid, "session:")
	}
	if b := os.Getenv("REX_BLOCK"); b != "" {
		if n, err := r.num(b, sid); err == nil {
			h.Pane = mux.PaneID(n)
		}
	}
	return h
}

// IsBlock: is id a Rex block's id, as $REX_BLOCK is?
func IsBlock(id string) bool { return strings.HasPrefix(id, "block:") }

// PaneOf is the pane weaver numbered Rex's block id as (its numbers kept
// in dir); false when id is no block's, or one weaver gave no number.
func PaneOf(dir, id string) (mux.PaneID, bool) {
	if !IsBlock(id) {
		return "", false
	}
	n, ok := ids{dir}.known(id)
	return mux.PaneID(n), ok
}

// StillNames: does weaver's number pane still name Rex's block (its
// numbers kept in dir)? Not once a block took its place (Respawn: an agent
// started again in its pane), which a late hook of the old one must not
// write over.
func StillNames(dir string, pane mux.PaneID, block string) bool {
	id, ok := ids{dir}.id(string(pane))
	return ok && id == block
}

// Answer is what the Rex server $REX_SERVER names says of its sessions,
// each thing asked once, when first needed: its pid, then the sessions it
// runs. Every file one pass looks at (a gc run, the board's rows) is
// judged by one Answer. Its zero value has asked nothing yet.
type Answer struct {
	pidAsked, listAsked bool
	pid                 int
	live                map[string]bool // nil: not answered
}

func (a *Answer) serverPID() int {
	if !a.pidAsked {
		a.pid, a.pidAsked = serverPID(), true
	}
	return a.pid
}

func (a *Answer) sessions() map[string]bool {
	if !a.listAsked {
		a.live, _ = sessions()
		a.listAsked = true
	}
	return a.live
}

// Lost: has the session life w gone, and does Rex say? Gone when its
// server's process has ended (no call), when the server running is
// another, or when the session is no longer on it. Not known when Rex does
// not answer what that takes, whichever call fails: never gone for that.
// A life with no session: not lost.
func (a *Answer) Lost(w agent.Where) (lost, known bool) {
	switch {
	case w.Session == "":
		return false, true
	case w.Server > 1 && !process.Alive(w.Server):
		return true, true
	}
	pid := a.serverPID()
	switch {
	case pid == 0:
		return false, false
	case w.Server != 0 && pid != w.Server:
		return true, true
	}
	live := a.sessions()
	if live == nil {
		return false, false
	}
	return !live[w.Session], true
}

// ServerGone: has the server life w ran on gone (its process ended, or
// another server runs), and does Rex say? Lost without asking whether its
// session is still on it.
func (a *Answer) ServerGone(w agent.Where) (gone, known bool) {
	if w.Server > 1 && !process.Alive(w.Server) {
		return true, true
	}
	pid := a.serverPID()
	if pid == 0 {
		return false, false
	}
	return w.Server != 0 && pid != w.Server, true
}

// Keyed is the session whose files are keyed skey (Key of its name), with
// its threads' sessions: one weaver made of a name with that key, else the
// one whose id the key holds (a session weaver did not make is named by
// its id); whether it runs, and whether Rex answered at all. It runs while
// home or one of its threads' sessions does: home closed on its own leaves
// its threads running, for a home made again to take over. By key, not
// by a name taken back out of it: Key turns a name's / into _.
func (a *Answer) Keyed(dir, skey string) (f Fleet, running, answered bool) {
	live := a.sessions()
	if live == nil {
		return Fleet{}, false, false
	}
	r := ids{dir}
	id, name, ok := r.keyed(skey, a.serverPID())
	if !ok {
		name = strings.TrimPrefix(skey, "rex-")
		id = "session:" + name
	}
	running = live[id] || slices.ContainsFunc(r.threads(id), func(t string) bool { return live[t] })
	if running {
		return Fleet{Home: Session{ID: id, Name: name, Dir: dir}, live: live}, true, true
	}
	return Fleet{}, false, true
}

// WeaverPanes includes every registered home and thread, even a thread
// whose home closed. Cleanup needs a complete answer across sessions.
func WeaverPanes(dir string) ([]mux.Pane, error) {
	r := ids{dir}
	names, err := r.readSessionIDs()
	if err != nil || len(names) == 0 {
		return nil, err
	}
	live, err := sessions()
	if err != nil {
		return nil, err
	}
	var a Answer
	var running []Session
	for _, id := range names {
		if live[id] {
			running = append(running, Session{ID: id, Dir: dir})
			continue
		}
		m, ok := r.session(id)
		if !ok || m.server > 1 && m.server != a.serverPID() && process.Alive(m.server) {
			return nil, errors.New("cannot inspect Rex session " + id)
		}
	}
	return each(running, func(s Session) ([]mux.Pane, error) {
		sn, err := s.snapshot(true)
		if err != nil {
			return nil, err
		}
		ps := s.panesOf(sn)
		if len(ps) != len(sn.Blocks) {
			return nil, errors.New("incomplete Rex snapshot for " + s.ID)
		}
		return ps, nil
	})
}

// Prune forgets the sessions weaver made, in dir, that Rex no longer runs
// (ids.prune); nothing while Rex does not answer.
func Prune(dir string) {
	if live, err := sessions(); err == nil {
		ids{dir}.prune(live)
	}
}

// sessions are the ids of the sessions Rex runs.
func sessions() (map[string]bool, error) {
	var l struct {
		Sessions []struct {
			ID string `json:"session_id"`
		} `json:"sessions"`
	}
	if err := call("session.list", map[string]any{}, &l); err != nil {
		return nil, err
	}
	live := map[string]bool{}
	for _, x := range l.Sessions {
		live[x.ID] = true
	}
	return live, nil
}

// Named is the Rex session weaver made last of name, and whether it runs:
// false when weaver made none. An error when Rex does not answer: not
// known to run, nor known not to.
func Named(dir, name string) (Session, bool, error) {
	id, ok := ids{dir}.named(name)
	if !ok {
		return Session{}, false, nil
	}
	live, err := sessions()
	if err != nil {
		return Session{}, false, err
	}
	return Session{ID: id, Name: name, Dir: dir}, live[id], nil
}

// Ensure is weaver's Rex session name, running: the one weaver made, else
// one made now (prepare, then Start). One Rex restored after its server
// restarted (Restored) is made again, and the old one given back, a husk
// for the caller to end once the new one shows (the caller may be running
// in it). One weaver at a time asks and makes, so two started at once
// make one session; none is made while Rex does not answer whether one
// runs.
func Ensure(dir, name, here string, home []string, prepare func() error) (s Session, husk *Session, err error) {
	unlock, err := ids{dir}.lockOn("start")
	if err != nil {
		return Session{}, nil, err
	}
	defer unlock()
	s, running, err := Named(dir, name)
	switch {
	case err != nil:
		return Session{}, nil, err
	case running && !s.Restored():
		return s, nil, nil
	case running:
		old := s
		husk = &old
	}
	if err := prepare(); err != nil {
		return Session{}, nil, err
	}
	if s, err = Start(dir, name, here, home); err != nil {
		return s, nil, err
	}
	return s, husk, nil
}

// Start makes weaver's Rex session name, home (argv, in dir here) its
// first window; it is weaver's from then on (FromEnv, Named), and so are
// the threads' sessions of name that run on still with no home
// (takeOver). Ensure is how wvr starts it: Start makes one whether or not
// one runs.
func Start(dir, name, here string, home []string) (Session, error) {
	s, window, _, err := create(dir, name, madeSession{name: name},
		mux.NewWindow{Spawn: mux.Spawn{Argv: home, Dir: here}, Label: mux.HomeName})
	if err != nil {
		return Session{}, err
	}
	if n, err := s.num(window); err == nil {
		_ = s.ids().note("want", n, "0")
	}
	s.takeOver()
	return s, nil
}

// create makes a Rex session labelled label, w its first window, and
// records it as weaver's (as: its name and, for a thread's, its home): the
// session, its window and its block. The registry's lock is held from
// before Rex makes it till its record is written, so its programs, asking
// whose session they are in however soon (ids.here), find it there. One
// that cannot be recorded is ended: nothing would know it for weaver's.
func create(dir, label string, as madeSession, w mux.NewWindow) (s Session, window, block string, err error) {
	r := ids{dir}
	unlock, err := r.lock()
	if err != nil {
		return Session{}, "", "", err
	}
	defer unlock()
	var out struct {
		ID      string `json:"session_id"`
		Windows []struct {
			Window string   `json:"window_id"`
			Blocks []string `json:"block_ids"`
		} `json:"initial_windows"`
	}
	params := map[string]any{"label": cut(label), "initial_windows": []any{
		map[string]any{"window_label": cut(w.Label), "layout": layout(w.Spawn, "")},
	}}
	if err := call("session.create", params, &out); err != nil {
		return Session{}, "", "", err
	}
	if out.ID == "" || len(out.Windows) == 0 || len(out.Windows[0].Blocks) == 0 {
		return Session{}, "", "", errors.New("rex: no session made")
	}
	s = Session{ID: out.ID, Name: as.name, Dir: dir}
	if err := r.made(out.ID, as.name, time.Now(), serverPID(), as.home); err != nil {
		_ = s.Quit()
		return Session{}, "", "", err
	}
	return s, out.Windows[0].Window, out.Windows[0].Blocks[0], nil
}

// takeOver makes home s the home of the threads' sessions of its name
// that run on, their home gone (closed alone) or a husk (Restored), and s
// made in its place: not those Rex brought back with it, husks themselves,
// which go with the home they came back with.
func (s Session) takeOver() {
	live, err := sessions()
	if err != nil {
		return
	}
	r := s.ids()
	for _, id := range r.allThreads() {
		m, _ := r.session(id)
		homeGone := !live[m.home] || s.in(m.home).Restored()
		if m.name == s.Name && m.home != s.ID && live[id] && homeGone && !s.in(id).Restored() {
			_ = r.made(id, m.name, time.UnixMilli(int64(m.at*1000)), m.server, s.ID)
		}
	}
}

// in is session id, named as s is, its numbers in s's registry.
func (s Session) in(id string) Session { return Session{ID: id, Name: s.Name, Dir: s.Dir} }

// ShowInApp asks the Rex app to show the session: it can only when Remote
// Control is on in its settings.
func (s Session) ShowInApp() error { return s.showInApp("") }
