package wvr

import (
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/robbowland/weaver/internal/files"
	"github.com/robbowland/weaver/internal/rex"
	"github.com/robbowland/weaver/internal/session"
)

// The home board outlives installs of weaver: it runs for good, its keys
// bound to the weaver it started in, while what it shows is read by
// whichever weaver runs. So it starts again, in the same pane and
// process, in the weaver `wvr` resolves to now, as Rex's keys and the
// hooks run it: when that is another file than the one it started as (an
// upgrade, or Homebrew's swapped for install.sh's, either way), or that
// file changed since. Its born file says when it started (its time) and
// the file it started as (its real path, in it).

// sideWork is held, shared, while the board does work beside its
// rows, in a goroutine of its own, that may start a process (the home
// board's _boot, pushes and tending), and taken whole as
// it starts again in a newer weaver (startAgainIn): the new weaver never
// waits for what the old one started, which would be left unreaped. Work
// that comes once it is asked for waits, and goes with the old weaver.
var sideWork sync.RWMutex

// startAgainIn starts this process again as weaver next with args (the
// same process: syscall.Exec), once its side work is done (sideWork) and
// its Rex connection closed. When that fails, it says why, and the side
// work goes on.
func startAgainIn(next string, args ...string) error {
	sideWork.Lock()
	rex.Close()
	err := syscall.Exec(next, append([]string{next}, args...), os.Environ())
	sideWork.Unlock()
	return err
}

// markBorn marks a board started now, from this weaver, in born.
func (e *Env) markBorn(born string) {
	path, err := filepath.EvalSymlinks(e.Self)
	if err != nil {
		path = e.Self
	}
	bestEffort(os.WriteFile(born, []byte(path+"\n"), 0o600))
}

// successor is the weaver a board marked in born starts again in, if it is
// not the one it runs: $WEAVER_WVR, the weaver that started its pane (on
// Rex, whose login shells may put another wvr first on PATH), else, that
// one gone, the wvr on $PATH (else this binary), when that is another file
// than the one it started as, or changed since. A few stats, for chrome
// asks on every reload. An older weaver's born (empty) says only when.
func (e *Env) successor(born string) (string, bool) {
	b, err := os.Stat(born)
	if err != nil {
		return "", false
	}
	now := os.Getenv("WEAVER_WVR")
	if !filepath.IsAbs(now) || !files.Exists(now) {
		if now, err = exec.LookPath("wvr"); err != nil || !filepath.IsAbs(now) {
			now = e.Self
		}
	}
	path, err := filepath.EvalSymlinks(now)
	if err != nil {
		return "", false
	}
	if was, _ := files.FirstLine(born); was != "" && was != path {
		return now, true
	}
	if st, err := os.Stat(path); err == nil && st.ModTime().After(b.ModTime()) {
		return now, true
	}
	return "", false
}

// watchInstalls ends the fzf listening on sock once a board marked
// in born has a successor. Chrome ends it on a reload, but cannot once the
// file its keys run by has gone (that install removed): this asks from the
// board's own process, once nothing is being typed in its input line.
func (e *Env) watchInstalls(born, sock string) {
	go func() {
		for range time.Tick(5 * time.Second) {
			if _, ok := e.successor(born); ok {
				session.FzfPost(sock, `transform([ "$FZF_INPUT_STATE" = hidden ] && echo abort)`)
			}
		}
	}()
}
