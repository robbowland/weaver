package rex

import (
	"os"
	"testing"
	"time"

	"github.com/robbowland/weaver/internal/mux"
	"github.com/robbowland/weaver/internal/process"
	"github.com/robbowland/weaver/internal/rex/rextest"
)

// What Rex and weaver's records say has become of a pane: each way it can
// go is told from the others, and from Rex not saying.
func TestFate(t *testing.T) {
	at, err := os.MkdirTemp("/tmp", "wvr-rex")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(at) })
	stop := rextest.ServerAt(t, Bin(), at)
	dir := t.TempDir()
	sleep := mux.Spawn{Argv: []string{"/bin/sleep", "600"}, Dir: "/"}
	home, err := Start(dir, "demo", "/", sleep.Argv)
	if err != nil {
		t.Fatal(err)
	}
	f := Fleet{Home: home}
	open := func(sp mux.Spawn) mux.PaneID {
		t.Helper()
		_, p, _, err := f.OpenSession("t", mux.NewWindow{Spawn: sp, Label: "t", Background: true})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	want := func(when string, p mux.PaneID, fate Fate) {
		t.Helper()
		if got := FateOf(dir, p); got != fate {
			t.Errorf("%s: fate %d, want %d", when, got, fate)
		}
	}

	shown := open(sleep)
	want("running", shown, FateShown)
	want("its program exited, its pane kept", open(mux.Spawn{Argv: []string{"/usr/bin/true"}, Dir: "/", Keep: true}), FateShown)
	if err := f.Respawn(shown, sleep); err != nil {
		t.Fatal(err)
	}
	want("started again", shown, FateShown)

	closed := open(sleep)
	if _, _, _, err := f.of(string(closed)).OpenWindow(mux.NewWindow{Spawn: sleep, Label: "helper", At: 5, Background: true}); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(closed); err != nil {
		t.Fatal(err)
	}
	want("closed, its session running on", closed, FateClosed)

	ended := open(sleep)
	if err := f.CloseSession(ended); err != nil {
		t.Fatal(err)
	}
	want("its session ended", ended, FateEnded)
	if err := os.Remove(f.Home.ids().path("sessions", fileName(f.of(string(ended)).ID))); err != nil {
		t.Fatal(err)
	}
	want("its session gone, and weaver's record of it", ended, FateLost)

	want("a number weaver has no record of", "88", FateLost)

	// What it takes to know cannot be had: never an answer.
	for _, kind := range []string{"n", "in"} {
		unread := f.Home.ids().path(kind, string(closed))
		if err := os.Chmod(unread, 0); err != nil {
			t.Fatal(err)
		}
		want("rex/"+kind+" unreadable", closed, FateUnknown)
		if err := os.Chmod(unread, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, method := range []string{"target.resolve", "session.list"} {
		t.Run(method+" fails", func(t *testing.T) {
			useRex(t, "#!/bin/sh\ncase \" $* \" in *\" "+method+" \"*) echo no >&2; exit 1; esac\nexec \"$WVR_TEST_REX\" \"$@\"\n")
			want("asked", closed, FateUnknown)
		})
	}

	// Another server that shares weaver's records cannot say.
	mine := os.Getenv("REX_SERVER")
	rextest.Server(t, Bin())
	for _, p := range []mux.PaneID{shown, closed} {
		want("asked of another server", p, FateUnknown)
	}
	t.Setenv("REX_SERVER", mine)

	// Its session made before the machine started, on a server whose pid
	// another program has now (this test's).
	before := time.Unix(process.BootTime()-60, 0)
	if err := f.Home.ids().made(f.of(string(closed)).ID, home.Name, before, os.Getpid(), home.ID); err != nil {
		t.Fatal(err)
	}
	want("made before the machine started", closed, FateLost)

	// Home gone, and its record: a thread's pane is its own session's.
	if err := home.Quit(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(f.Home.ids().path("sessions", fileName(home.ID))); err != nil {
		t.Fatal(err)
	}
	want("home closed and forgotten", shown, FateShown)

	stop()
	want("Rex not answering", shown, FateUnknown)
	rextest.ServerAt(t, Bin(), at)
	want("Rex started again", shown, FateLost)
}

// Rex moves a window to another session (rex window move --to) in two steps:
// for a moment no session holds its blocks. A pane asked for then is there.
func TestFateAsItsWindowMoves(t *testing.T) {
	server(t)
	sleep := mux.Spawn{Argv: []string{"/bin/sleep", "600"}, Dir: "/"}
	dir := t.TempDir()
	home, err := Start(dir, "demo", "/", sleep.Argv)
	if err != nil {
		t.Fatal(err)
	}
	_, p, _, err := Fleet{Home: home}.OpenSession("t", mux.NewWindow{Spawn: sleep, Label: "t", Background: true})
	if err != nil {
		t.Fatal(err)
	}
	useRex(t, `#!/bin/sh
case " $* " in *" target.resolve "*)
  mkdir "$WVR_TEST_DIR/asked" 2>/dev/null && echo '{"results":[{"status":"not_found"}]}' && exit 0
esac
exec "$WVR_TEST_REX" "$@"
`)
	t.Setenv("WVR_TEST_DIR", t.TempDir())
	if got := FateOf(dir, p); got != FateShown {
		t.Errorf("between two sessions: fate %d, want %d", got, FateShown)
	}
}

// lateRex is rex, asked for a block's session the first time only once
// $WVR_TEST_DIR/go is there ($WVR_TEST_DIR/looking says it is waiting).
const lateRex = `#!/bin/sh
case " $* " in *" target.resolve "*)
  if mkdir "$WVR_TEST_DIR/looking" 2>/dev/null; then
    i=0
    while [ ! -e "$WVR_TEST_DIR/go" ] && [ $i -lt 100 ]; do sleep 0.05; i=$((i+1)); done
  fi
esac
exec "$WVR_TEST_REX" "$@"
`

// A pane started again between Rex being asked and its answer is not taken
// for one closed: the block it had has gone, but its number names another.
func TestFateDuringRespawn(t *testing.T) {
	server(t)
	sleep := mux.Spawn{Argv: []string{"/bin/sleep", "600"}, Dir: "/"}
	dir := t.TempDir()
	home, err := Start(dir, "demo", "/", sleep.Argv)
	if err != nil {
		t.Fatal(err)
	}
	f := Fleet{Home: home}
	_, p, _, err := f.OpenSession("t", mux.NewWindow{Spawn: sleep, Label: "t", Background: true})
	if err != nil {
		t.Fatal(err)
	}
	td := t.TempDir()
	useRex(t, lateRex)
	t.Setenv("WVR_TEST_DIR", td)
	fate := make(chan Fate)
	go func() { fate <- FateOf(dir, p) }()
	for i := 0; ; i++ {
		if _, err := os.Stat(td + "/looking"); err == nil {
			break
		}
		if i == 100 {
			t.Fatal("Rex was not asked for the pane")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := f.Respawn(p, sleep); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(td+"/go", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := <-fate; got != FateShown {
		t.Errorf("fate %d as it was started again, want %d", got, FateShown)
	}
}
