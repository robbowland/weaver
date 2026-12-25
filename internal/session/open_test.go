package session

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/robbowland/weaver/internal/agent"
	"github.com/robbowland/weaver/internal/files"
	"github.com/robbowland/weaver/internal/store"
)

// opens is an Env on dir, whose Rex has no panes, and a thread to open in it:
// one lost, held as next when note is that, or a new one.
func opens(dir string, lost bool, note string) (e *Env, lo store.Lost, from string) {
	e = &Env{StateDir: dir, LostDir: dir + "/lost", SKey: "rex-s"}
	lo = store.Lost{SKey: e.SKey, Lost: 1, Thread: store.Thread{ID: "0123456789abcdef", Num: 3, Name: "fix it", Created: 1700000000}}
	if !lost {
		return e, lo, ""
	}
	lo.State = agent.Record{Agent: agent.Claude, State: agent.StateDone, SessionID: "conv", Turn: 2}
	if note != "" {
		lo.Held, lo.Note = 1, note
	}
	return e, lo, e.LostDir + "/rex-s_thread-0123456789abcdef.json"
}

// A weaver killed as it opens a thread leaves it lost, or held as it was, once
// and with its conversation, wherever it had got to: Rex made no pane for it.
func TestOpenCutOff(t *testing.T) {
	for _, c := range []struct {
		name  string
		lost  bool
		note  string
		early bool // its lost record not removed yet
	}{
		{"new", false, "", false},
		{"lost", true, "", false},
		{"lost, its record there still", true, "", true},
		{"held", true, "next", false},
		{"held, its record there still", true, "next", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			e, lo, from := opens(dir, c.lost, c.note)
			if from != "" {
				if err := store.Write(from, lo); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command(os.Args[0], "-test.run=^TestOpenAsAChild$")
			cmd.Env = append(os.Environ(), "WVR_OPEN_IN="+dir, "WVR_OPEN_LOST="+from, "WVR_OPEN_NOTE="+c.note)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			if th, err := store.ReadThread(e.ThreadFile("7")); err != nil || th.Num != 3 || from != "" && files.Exists(from) {
				t.Fatalf("opening: %+v (%v), its lost record there %v", th, err, files.Exists(from))
			}
			if c.early {
				if err := store.Write(from, lo); err != nil {
					t.Fatal(err)
				}
			}
			if p := e.SettleThread(lo.Thread); p != "" {
				t.Errorf("open in pane %s", p)
			}
			rows := e.LostRows()
			if len(rows) != 1 || rows[0].Num != "3" || rows[0].Note != c.note || (rows[0].Held != "") != (c.note != "") || rows[0].Sid != lo.State.SessionID {
				t.Errorf("lost: %+v", rows)
			}
			if left, _ := filepath.Glob(dir + "/rex-s_7.*"); len(left) != 0 {
				t.Errorf("left: %v", left)
			}
		})
	}
}

// TestOpenAsAChild is no test of its own: TestOpenCutOff's weaver, which ends
// once the thread's files are written, before Rex makes its pane.
func TestOpenAsAChild(t *testing.T) {
	dir := os.Getenv("WVR_OPEN_IN")
	if dir == "" {
		t.Skip("TestOpenCutOff runs it")
	}
	e, lo, from := opens(dir, os.Getenv("WVR_OPEN_LOST") != "", os.Getenv("WVR_OPEN_NOTE"))
	if _, err := e.Open("7", lo, from); err != nil {
		t.Fatal(err)
	}
}

// Until Rex has made its pane, or has not, no one else settles a thread that is
// opening, though its pane is not there. Not made, it is lost or held as it was.
func TestOpenAlone(t *testing.T) {
	e, lo, from := opens(t.TempDir(), true, "next")
	if err := store.Write(from, lo); err != nil {
		t.Fatal(err)
	}
	opened, err := e.Open("7", lo, from)
	if err != nil {
		t.Fatal(err)
	}
	e.gcAgents()
	if p := e.SettleThread(lo.Thread); p != "7" || len(e.LostRows()) != 0 {
		t.Errorf("settled as it opened: pane %q, lost %+v", p, e.LostRows())
	}
	if _, err := e.Open("8", lo, from); !errors.Is(err, os.ErrNotExist) || files.Exists(e.ThreadFile("8")) || files.Exists(e.StateFile("8")) {
		t.Errorf("opened twice: %v", err)
	}
	opened(false)
	if rows := e.LostRows(); len(rows) != 1 || rows[0].Note != "next" || files.Exists(e.ThreadFile("7")) {
		t.Errorf("not opened: %+v", rows)
	}
}

// Two that resume a thread in the pane Rex brought back are given that pane
// both. The slower one, there once the first has opened it, leaves it be.
func TestOpenTwiceInOnePane(t *testing.T) {
	e, lo, from := opens(t.TempDir(), true, "")
	if err := store.Write(from, lo); err != nil {
		t.Fatal(err)
	}
	opened, err := e.Open("7", lo, from)
	if err != nil {
		t.Fatal(err)
	}
	opened(true)
	if _, err := e.Open("7", lo, from); err == nil || !files.Exists(e.ThreadFile("7")) || !files.Exists(e.StateFile("7")) {
		t.Errorf("opened again: %v; its record there %v, its state %v", err, files.Exists(e.ThreadFile("7")), files.Exists(e.StateFile("7")))
	}
}

// A new thread that Rex did not open is none: the form that has its task offers
// to start it again, and it would be started twice.
func TestOpenDropsANewThreadRexRefused(t *testing.T) {
	e, lo, _ := opens(t.TempDir(), false, "")
	opened, err := e.Open("7", lo, "")
	if err != nil {
		t.Fatal(err)
	}
	opened(false)
	if rows := e.LostRows(); len(rows) != 0 || files.Exists(e.ThreadFile("7")) {
		t.Errorf("kept: lost %+v, open %v", rows, files.Exists(e.ThreadFile("7")))
	}
}

// A thread whose records cannot be written stays where it was.
func TestOpenKeepsTheRecordUntilItsOwnAreSaved(t *testing.T) {
	e, lo, from := opens(t.TempDir(), true, "next")
	if err := store.Write(from, lo); err != nil {
		t.Fatal(err)
	}
	// Its lock is there already, and nothing else can be made beside it.
	release, err := ending(strings.TrimSuffix(e.ThreadFile("7"), ".thread"), 0)
	if err != nil {
		t.Fatal(err)
	}
	release()
	if err := os.Chmod(e.StateDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(e.StateDir, 0o755) })
	if _, err := e.Open("7", lo, from); err == nil || !files.Exists(from) || files.Exists(e.ThreadFile("7")) {
		t.Errorf("a failed write took the hold: %v", err)
	}
	if err := os.Chmod(e.StateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	e.gcAgents()
	if rows := e.LostRows(); len(rows) != 1 || rows[0].Note != "next" {
		t.Errorf("held: %+v", rows)
	}
}

// As weaver starts its board settles the panes that went, among them the one
// that a thread Rex brought back opens in.
func TestOpenWaitsForItsPaneToBeSettled(t *testing.T) {
	e, lo, from := opens(t.TempDir(), true, "")
	if err := store.Write(from, lo); err != nil {
		t.Fatal(err)
	}
	settled, err := ending(strings.TrimSuffix(e.ThreadFile("7"), ".thread"), 0)
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(100*time.Millisecond, settled)
	opened, err := e.Open("7", lo, from)
	if err != nil {
		t.Fatal(err)
	}
	opened(true)
}
