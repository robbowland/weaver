package rex

import (
	"errors"
	"os"
	"os/exec"
	"testing"
	"time"
)

// A session is found by its files' key, though the key turned its name's /
// into _: the latest weaver made of that name.
func TestKeyed(t *testing.T) {
	r := ids{t.TempDir()}
	for _, s := range []struct {
		id, name string
		made     int64
	}{{"session:old", "work/api", 1}, {"session:new", "work/api", 2}, {"session:other", "work_api2", 3}} {
		if err := r.made(s.id, s.name, time.Unix(s.made, 0), 0, ""); err != nil {
			t.Fatal(err)
		}
	}
	if id, name, ok := r.keyed(Key("work/api"), 0); !ok || id != "session:new" || name != "work/api" {
		t.Errorf("keyed: %q %q %v", id, name, ok)
	}
	if _, _, ok := r.keyed("rex-nothing", 0); ok {
		t.Error("a key no session has was found")
	}
}

// A block started in another's place (Respawn) takes its number, and the
// block it replaces, still ending, gets none: neither the number, nor a
// new one, for its program's last words (an agent's late hooks) or a look
// at the session before it has closed.
func TestReplaceRetires(t *testing.T) {
	r := ids{t.TempDir()}
	n, err := r.num("block:old", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.replace(n, func() (string, error) { return "block:new", nil }, func(string) { t.Error("dropped") }); err != nil {
		t.Fatal(err)
	}
	if got, err := r.num("block:new", ""); err != nil || got != n {
		t.Errorf("the new block: %q %v, want %q", got, err, n)
	}
	if id, _ := r.id(n); id != "block:new" {
		t.Errorf("%s names %q, want block:new", n, id)
	}
	if got, err := r.num("block:old", ""); !errors.Is(err, errRetired) {
		t.Errorf("the old block: %q %v, want none (retired)", got, err)
	}
	if _, ok := r.known("block:old"); ok {
		t.Error("the old block is known")
	}
	if next, _ := r.num("block:other", ""); next == n {
		t.Errorf("a new block took %q again", next)
	}
	// It did not close after all: it is a pane again, of a number of its
	// own; the number it gave up stays the new block's.
	r.unretire("block:old")
	if got, err := r.num("block:old", ""); err != nil || got == "" || got == n {
		t.Errorf("unretired: %q %v, want a number of its own", got, err)
	}
	if got, _ := r.num("block:new", ""); got != n {
		t.Errorf("the new block: %q, want %q", got, n)
	}
}

// A block whose number cannot be read (u/<id> there, unreadable) keeps it:
// asked its number, weaver says why it cannot tell, and gives it no other.
func TestNumKeptWhenUnreadable(t *testing.T) {
	r := ids{t.TempDir()}
	n, err := r.num("block:a", "")
	if err != nil {
		t.Fatal(err)
	}
	u := r.path("u", fileName("block:a"))
	if err := os.Chmod(u, 0); err != nil {
		t.Fatal(err)
	}
	got, err := r.num("block:a", "")
	if err == nil {
		t.Errorf("its number unreadable: given %q, want an error", got)
	}
	if err := os.Chmod(u, 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := r.num("block:a", ""); err != nil || got != n {
		t.Errorf("readable again: %q %v, want %q as before", got, err, n)
	}
}

// Of two sessions of a name made within one second, the later is found;
// a record from before weaver kept milliseconds still reads.
func TestLatestWithinASecond(t *testing.T) {
	r := ids{t.TempDir()}
	at := time.Unix(1700000000, 0)
	if err := r.made("session:first", "w", at.Add(100*time.Millisecond), 0, ""); err != nil {
		t.Fatal(err)
	}
	if err := r.made("session:second", "w", at.Add(900*time.Millisecond), 0, ""); err != nil {
		t.Fatal(err)
	}
	if id, ok := r.named("w"); !ok || id != "session:second" {
		t.Errorf("named: %q %v, want session:second", id, ok)
	}
	if err := r.write("sessions", fileName("session:old"), "o\n1700000000"); err != nil {
		t.Fatal(err)
	}
	if m, ok := r.session("session:old"); !ok || m.name != "o" || m.at != 1700000000 || m.server != 0 {
		t.Errorf("an older record: %+v %v", m, ok)
	}
}

// Weaver's records of the sessions it made go once Rex no longer runs
// them (a husk ended, an old home, a thread's closed): not one made in the
// last minute, which Rex may not list yet, nor one that runs.
func TestPrune(t *testing.T) {
	r := ids{t.TempDir()}
	old, young := time.Now().Add(-2*time.Minute), time.Now()
	for _, s := range []struct {
		id, home string
		at       time.Time
	}{{"session:live", "", old}, {"session:gone", "", old}, {"session:thread-gone", "session:gone", old}, {"session:new", "session:live", young}} {
		if err := r.made(s.id, "w", s.at, 0, s.home); err != nil {
			t.Fatal(err)
		}
	}
	// A note an older weaver kept of the label it gave a session, which
	// nothing reads now.
	if err := r.note("slabel", "session_live", "01 demo"); err != nil {
		t.Fatal(err)
	}
	r.prune(map[string]bool{"session:live": true})
	for id, kept := range map[string]bool{"session:live": true, "session:gone": false, "session:thread-gone": false, "session:new": true} {
		if _, ok := r.session(id); ok != kept {
			t.Errorf("%s kept %v, want %v", id, ok, kept)
		}
	}
	if _, err := os.Stat(r.path("slabel", "")); !os.IsNotExist(err) {
		t.Errorf("an older weaver's label notes are still there: %v", err)
	}
}

// A record being written (files.WriteAtomic's temporary file beside it)
// is no session: a pass over the records neither takes it for one nor
// prunes it from under its rename.
func TestIDsSkipRecordsBeingWritten(t *testing.T) {
	r := ids{t.TempDir()}
	if err := r.made("session:a", "demo", time.Now().Add(-time.Hour), 1, ""); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(r.path("sessions", "session_a"))
	if err != nil {
		t.Fatal(err)
	}
	tmp := r.path("sessions", "session_b.4242")
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := r.sessionIDs(); len(got) != 1 || got[0] != "session:a" {
		t.Errorf("sessionIDs: %q, want session:a alone", got)
	}
	r.prune(map[string]bool{"session:a": true})
	if _, err := os.Stat(tmp); err != nil {
		t.Errorf("a record being written, pruned: %v", err)
	}
}

// A session another Rex server runs (two sharing weaver's state) is that
// one's to say of: pruned by neither but the server it was made on, or
// once that server has gone.
func TestPruneLeavesAnotherServers(t *testing.T) {
	r := ids{t.TempDir()}
	// Made now and pruned later: a session made before the machine started
	// has no server left, and CI's machine may have started a minute ago.
	made := time.Now()
	later := made.Add(2 * time.Minute)
	gone := exec.Command("/usr/bin/true")
	if err := gone.Run(); err != nil {
		t.Fatal(err)
	}
	for id, server := range map[string]int{"session:other": os.Getpid(), "session:dead": gone.Process.Pid, "session:unknown": 0} {
		if err := r.made(id, "w", made, server, ""); err != nil {
			t.Fatal(err)
		}
	}
	// A server none of them was made on, pruning.
	r.pruneOn(map[string]bool{}, 1, later)
	for id, kept := range map[string]bool{"session:other": true, "session:dead": false, "session:unknown": false} {
		if _, ok := r.session(id); ok != kept {
			t.Errorf("%s kept %v, want %v", id, ok, kept)
		}
	}
	// The server it was made on, pruning: its own record goes.
	r.pruneOn(map[string]bool{}, os.Getpid(), later)
	if _, ok := r.session("session:other"); ok {
		t.Error("a server's own gone session kept")
	}
}

// A name's home is the one this server made (two sharing weaver's
// state): never a later one another server that runs made; one a server
// made that has gone still counts (Rex restarted, its husk).
func TestLatestIsThisServers(t *testing.T) {
	r := ids{t.TempDir()}
	gone := exec.Command("/usr/bin/true")
	if err := gone.Run(); err != nil {
		t.Fatal(err)
	}
	const this = 1 // the server asking (no process's pid: only != the others matters)
	now := time.Now()
	if err := r.made("session:mine", "demo", now.Add(-time.Hour), 0, ""); err != nil {
		t.Fatal(err)
	}
	if err := r.made("session:other", "demo", now, os.Getpid(), ""); err != nil {
		t.Fatal(err)
	}
	all := func(string) bool { return true }
	if id, _, _ := r.latestOn(all, this); id != "session:mine" {
		t.Errorf("latest: %s, want this server's home, not one another server that runs made later", id)
	}
	if err := r.made("session:husk", "demo", now.Add(time.Minute), gone.Process.Pid, ""); err != nil {
		t.Fatal(err)
	}
	if id, _, _ := r.latestOn(all, this); id != "session:husk" {
		t.Errorf("latest: %s, want the husk of a server gone", id)
	}
}
