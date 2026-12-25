// Package rextest is Rex for tests: none at all, or a server of a test's
// own, never the user's. It does not import rex, whose own tests use it.
package rextest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// NoRex clears what weaver and Rex read from the environment (all
// but where rex is, REX_BIN_DIR) and points rex at a server that is not
// there, in a runtime directory of the test's own: rex never falls back
// to the user's server, and no Rex answers. Its directory, under /tmp (a
// Unix socket's path has room for about 100 bytes: not $TMPDIR's).
func NoRex(t testing.TB) string {
	t.Helper()
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, "WEAVER_") ||
			strings.HasPrefix(k, "REX_") && k != "REX_BIN_DIR" {
			t.Setenv(k, "")
			_ = os.Unsetenv(k)
		}
	}
	d, err := os.MkdirTemp("/tmp", "wvr-rex")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	t.Setenv("REX_RUNTIME_DIR", filepath.Join(d, "run"))
	t.Setenv("REX_SERVER", "unix://"+filepath.Join(d, "s.sock"))
	return d
}

// stopWait is how long a server has to stop once told.
var stopWait = 10 * time.Second

// Need skips a test where there is no Rex (bin, as Server's). A test whose
// cases each start a server calls it first: Go passes one whose cases were
// all skipped.
func Need(t testing.TB, bin string) {
	t.Helper()
	if _, err := exec.LookPath(bin); err != nil {
		t.Skip("rex is not installed")
	}
}

// Server starts a Rex server of the test's own with bin, the rex command
// (rex.Bin; the test is skipped without it), as NoRex points rex. It stops
// as the test ends, or when stop is called (no Rex answers from then on):
// SIGTERM, then waited for, so that Rex removes its runtime file; one left
// is an error, and so is a server still running 10 s on, which is then
// killed.
func Server(t testing.TB, bin string) (stop func()) {
	t.Helper()
	return ServerAt(t, bin, "")
}

// ServerAt is Server in dir (empty: a directory of its own), its socket,
// runtime files and state there: one started again in the same dir is at
// the same endpoint, and finds the sessions the last one there saved as
// it stopped (Rex keeps them by endpoint). dir's path must be short, as a
// socket's is.
func ServerAt(t testing.TB, bin, dir string) (stop func()) {
	t.Helper()
	if d := NoRex(t); dir == "" {
		dir = d
	}
	for _, kv := range At(dir) {
		k, v, _ := strings.Cut(kv, "=")
		t.Setenv(k, v)
	}
	return Run(t, bin, dir, os.Environ())
}

// At is the environment that points rex at the server in dir.
func At(dir string) []string {
	return []string{"REX_RUNTIME_DIR=" + filepath.Join(dir, "run"), "REX_SERVER=unix://" + filepath.Join(dir, "s.sock")}
}

// Run is ServerAt for a test that gives what it runs an environment of its
// own, env (At's in it), which the server's blocks have too: it changes
// nothing of the test's process, so such tests run beside each other.
func Run(t testing.TB, bin, dir string, env []string) (stop func()) {
	t.Helper()
	Need(t, bin)
	// Its configuration: the test's own init.lua in dir, else none.
	conf := filepath.Join(dir, "init.lua")
	if _, err := os.Stat(conf); err != nil {
		if err := os.WriteFile(conf, []byte("-- nothing\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	srv := exec.Command(bin, "server", "run", "--listen", "unix://"+filepath.Join(dir, "s.sock"), "--state-dir", filepath.Join(dir, "state"), "--config", conf)
	srv.Env = env
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	left := func() []string {
		fs, _ := filepath.Glob(filepath.Join(dir, "run", "servers", "*", "runtime.json"))
		return fs
	}
	var once sync.Once
	stop = func() {
		once.Do(func() {
			done := make(chan struct{})
			go func() {
				_ = srv.Wait() // a server stopped by a signal: no failure
				close(done)
			}()
			_ = srv.Process.Signal(syscall.SIGTERM)
			select {
			case <-done:
			case <-time.After(stopWait):
				t.Errorf("the Rex server did not stop in %s", stopWait)
				_ = srv.Process.Kill()
				<-done
			}
			if fs := left(); len(fs) > 0 {
				t.Errorf("the Rex server left %q", fs)
			}
		})
	}
	t.Cleanup(stop)
	// Up once it answers and its runtime file is there, which Rex writes
	// just after it starts answering (a slow start answered first).
	for i := 0; ; i++ {
		up := exec.Command(bin, "--autostart=false", "api", "call", "server.status", "{}")
		up.Env = env
		if up.Run() == nil && len(left()) > 0 {
			return stop
		}
		if i == 50 {
			t.Fatal("the Rex server did not start")
		}
		time.Sleep(100 * time.Millisecond)
	}
}
