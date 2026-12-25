package session

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/robbowland/weaver/internal/jsonx"
	"github.com/robbowland/weaver/internal/rex/rextest"
	"github.com/robbowland/weaver/internal/store"
)

// A socket nothing listens on goes once it is old; a live one, or a new
// one, stays.
func TestSweepSockets(t *testing.T) {
	rextest.NoRex(t)
	dir := t.TempDir()
	e := &Env{StateDir: dir + "/state", LostDir: dir + "/lost", SockDir: dir}
	listen := func(name string) *net.UnixListener {
		t.Helper()
		l, err := net.ListenUnix("unix", &net.UnixAddr{Name: dir + "/" + name, Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		l.SetUnlinkOnClose(false)
		return l
	}
	old := time.Now().Add(-48 * time.Hour)
	dead := listen("rex-s_1.sock")
	_ = dead.Close()
	_ = os.Chtimes(dir+"/rex-s_1.sock", old, old)
	live := listen("rex-s_2.sock")
	defer func() { _ = live.Close() }()
	_ = os.Chtimes(dir+"/rex-s_2.sock", old, old)
	young := listen("rex-s_3.sock")
	_ = young.Close()

	e.GC()
	for name, want := range map[string]bool{"rex-s_1.sock": false, "rex-s_2.sock": true, "rex-s_3.sock": true} {
		if _, err := os.Lstat(dir + "/" + name); (err == nil) != want {
			t.Errorf("%s there: %v, want %v", name, err == nil, want)
		}
	}
}

// A thread lost with its session is pruned a month on; one you put on
// hold waits until you resume it, however long.
func TestGCKeepsHeldThreads(t *testing.T) {
	rextest.NoRex(t)
	dir := t.TempDir()
	e := &Env{StateDir: dir + "/state", LostDir: dir + "/lost", SockDir: dir + "/sock"}
	for _, d := range []string{e.StateDir, e.LostDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-40 * 24 * time.Hour)
	for name, rec := range map[string]store.Lost{
		"rex-s_lost.json": {Lost: jsonx.Int(old.Unix()), SKey: "rex-s"},
		"rex-s_held.json": {Lost: jsonx.Int(old.Unix()), SKey: "rex-s", Held: jsonx.Int(old.Unix()), Note: "next: the docs"},
		"rex-s_new.json":  {Lost: jsonx.Int(time.Now().Unix()), SKey: "rex-s"},
	} {
		f := e.LostDir + "/" + name
		if err := store.Write(f, rec); err != nil {
			t.Fatal(err)
		}
		if name != "rex-s_new.json" {
			_ = os.Chtimes(f, old, old)
		}
	}
	e.GC()
	for name, want := range map[string]bool{"rex-s_lost.json": false, "rex-s_held.json": true, "rex-s_new.json": true} {
		if _, err := os.Stat(e.LostDir + "/" + name); (err == nil) != want {
			t.Errorf("%s kept: %v, want %v", name, err == nil, want)
		}
	}
}

// A thread that was still opening when everything stopped is lost, with its
// first prompt and context to start with; one opening now is left alone, as
// is one that was being resumed, whose record is elsewhere.
func TestGCKeepsThreadsNeverOpened(t *testing.T) {
	rextest.NoRex(t)
	dir := t.TempDir()
	e := &Env{StateDir: dir, LostDir: dir + "/lost"}
	th := store.Thread{ID: store.NewThreadID(), Num: 3, Task: "say hello", Worktree: dir}
	old := time.Now().Add(-time.Hour)
	for f, at := range map[string]time.Time{"rex-my_demo_11/task": old, "rex-s_12/task": time.Now(), "rex-s_13/resume": old} {
		d := dir + "/new/" + filepath.Dir(f)
		rec := store.Thread{ID: store.NewThreadID()}
		if at.Equal(old) && filepath.Base(f) == "task" {
			rec = th
		}
		if err := store.Write(d+"/thread.json", rec); err != nil {
			t.Fatal(err)
		}
		for name, text := range map[string]string{filepath.Base(f): "say hello, in full", "context": "o/r#45"} {
			if err := os.WriteFile(d+"/"+name, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
			_ = os.Chtimes(d+"/"+name, at, at)
		}
	}
	e.GC()
	rows := e.LostRows()
	if len(rows) != 1 || rows[0].Num != "3" || rows[0].Skey != "rex-my_demo" || rows[0].Task != "say hello" {
		t.Errorf("lost: %+v, want the one never opened", rows)
	}
	for f, want := range map[string]string{th.PromptFile(dir): "say hello, in full", th.ContextFile(dir): "o/r#45"} {
		if b, err := os.ReadFile(f); string(b) != want {
			t.Errorf("%s: %q (%v), want %q", filepath.Base(f), b, err, want)
		}
	}
	left, _ := filepath.Glob(dir + "/new/*")
	if want := []string{dir + "/new/rex-s_12", dir + "/new/rex-s_13"}; !slices.Equal(left, want) {
		t.Errorf("opening still: %v, want %v", left, want)
	}
}

// GC removes a thread's own directory once no record of its thread names
// it, and only once it has stood an hour unchanged (a thread being made
// writes it before its record); one named by a record anywhere a thread's
// is kept (open, being opened, lost, held) stays.
func TestGCThreadDirs(t *testing.T) {
	rextest.NoRex(t)
	dir := t.TempDir()
	e := &Env{StateDir: dir + "/state", LostDir: dir + "/state/lost"}
	th := func(n int) store.Thread {
		return store.Thread{Num: n, Worktree: "/w/t", Created: int64(1700000000 + n)}
	}
	for _, d := range []string{e.LostDir, e.StateDir + "/new/rex-s_11", e.StateDir + "/new/rex-s_12"} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for f, rec := range map[string]any{
		e.StateDir + "/rex-s_1.thread":           th(1),
		e.LostDir + "/rex-s_s2.json":             store.Lost{SKey: "rex-s", Thread: th(2)},
		e.LostDir + "/rex-s_s3.json":             store.Lost{SKey: "rex-s", Thread: th(3), Held: jsonx.Int(1)},
		e.StateDir + "/new/rex-s_11/thread.json": th(4),
	} {
		if err := store.Write(f, rec); err != nil {
			t.Fatal(err)
		}
	}
	stale := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(e.StateDir+"/new/rex-s_12", stale, stale); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	for n := 1; n <= 6; n++ {
		d := th(n).Dir(e.StateDir)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if n != 6 {
			_ = os.Chtimes(d, old, old)
		}
	}
	backup := e.StateDir + "/trash/w-1"
	if err := os.MkdirAll(backup+"/cache", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(backup+"/cache/mod.go", nil, 0o444); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(backup+"/cache", 0o555)
	aged, recent := time.Now().Add(-40*24*time.Hour), time.Now().Add(-20*24*time.Hour)
	_ = os.Chtimes(backup, aged, aged)
	kept := e.StateDir + "/trash/w-2"
	if err := errors.Join(os.Mkdir(kept, 0o755), os.Chtimes(kept, recent, recent)); err != nil {
		t.Fatal(err)
	}
	e.GC()
	if _, err := os.Stat(kept); err != nil {
		t.Errorf("a backup of less than a month: %v", err)
	}
	if _, err := os.Stat(backup); !errors.Is(err, os.ErrNotExist) {
		_ = os.Chmod(backup+"/cache", 0o755) // for the test's own clean-up
		t.Errorf("a backup with a read-only folder remains: %v", err)
	}
	if _, err := os.Stat(e.StateDir + "/new/rex-s_12"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("abandoned opening remains: %v", err)
	}
	// 5: named by none, an hour unchanged; 6: named by none, but new.
	for n := 1; n <= 6; n++ {
		_, err := os.Stat(th(n).Dir(e.StateDir))
		if want := n != 5; (err == nil) != want {
			t.Errorf("thread %d's directory kept: %v, want %v", n, err == nil, want)
		}
	}
}
