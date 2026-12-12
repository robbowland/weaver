package session

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/robbowland/weaver/internal/agent"
	"github.com/robbowland/weaver/internal/cli"
	"github.com/robbowland/weaver/internal/files"
	"github.com/robbowland/weaver/internal/process"
	"github.com/robbowland/weaver/internal/rex"
	"github.com/robbowland/weaver/internal/store"
)

// GC forgets agents that are gone: a dead agent is retired (its thread
// kept as lost when its session went), a state without a pid is retired an
// hour after its session went, or at once when its session was made since
// (an earlier server's, whose pane number a new pane takes), an ended one
// forgotten an hour after it ended; then old files and dead sockets.
func (e *Env) GC() {
	e.gcAgents()
	e.gcFiles()
	rex.Prune(e.RexDir())
}

// gcAgents is GC's agents, their panels' bindings and their threads: of
// every session, each multiplexer asked once a run (lives).
func (e *Env) gcAgents() {
	now := time.Now().Unix()
	l := e.newLives()
	for _, f := range paneFiles(e.StateDir, "json") {
		pk := Peek(f)
		pid, start, st, ts := pk.Pid, pk.Start, pk.State, pk.TS
		skey := KeyOfFile(f)
		switch {
		case pid != "":
			if !process.StillRuns(pid, start, nil) {
				if rec, err := store.ReadState(f); err == nil && l.kept(skey, rec) {
					continue
				}
				l.retire(f, pid)
				continue
			}
		case l.madeAfter(f, ts), !l.running(skey, ts) && now-ts > 3600:
			l.retire(f, "")
			continue
		}
		if st == agent.StateEnded && now-ts > 3600 {
			e.Forget(f, pid)
		}
	}
	for _, f := range paneFiles(e.StateDir, "panel") {
		if files.Exists(strings.TrimSuffix(f, ".panel") + ".json") {
			continue
		}
		b, _ := os.ReadFile(f)
		ls := strings.SplitN(string(b), "\n", 3)
		alive := false
		if len(ls) > 1 {
			if n, ok := cli.Atoi(ls[1]); ok {
				alive = process.Alive(n)
			}
		}
		if !alive {
			os.Remove(f)
		}
	}
	// A thread whose agent never reported (no state) is lost with its
	// session, or once its session is one made since it was written (an
	// earlier server's, whose pane number a new pane would take it for):
	// kept, to open again, never dropped.
	for _, f := range paneFiles(e.StateDir, "thread") {
		if files.Exists(strings.TrimSuffix(f, ".thread") + ".json") {
			continue
		}
		skey := KeyOfFile(f)
		fi, err := os.Stat(f)
		if err == nil && (!l.running(skey, fi.ModTime().Unix()) || l.madeAfter(f, fi.ModTime().Unix())) {
			e.LoseThread(f)
		}
	}
}

// gcFiles is GC's old files and dead sockets.
func (e *Env) gcFiles() {
	old := func(dir, pat string, age time.Duration, remove func(string, os.FileInfo)) {
		ms, _ := filepath.Glob(filepath.Join(dir, pat))
		for _, m := range ms {
			st, err := os.Lstat(m)
			if err != nil || time.Since(st.ModTime()) <= age {
				continue
			}
			remove(m, st)
		}
	}
	day, month := 24*time.Hour, 31*24*time.Hour
	old(e.StateDir+"/new", "*", day, func(dir string, _ os.FileInfo) {
		// An interrupted restore can leave the thread's only record here.
		if _, err := os.Lstat(dir + "/lost.json"); errors.Is(err, os.ErrNotExist) {
			os.RemoveAll(dir)
		}
	})
	removeFile := func(path string, st os.FileInfo) {
		if st.Mode().IsRegular() {
			os.Remove(path)
		}
	}
	old(e.StateDir, "form.*", day, removeFile)
	// An interrupted close can leave a marker beside the live record.
	old(e.StateDir, "*.closing", day, removeFile)
	old(e.StateDir+"/fetch", "*", day, removeFile)
	if st, err := os.Stat(e.StateDir + "/close.log"); err == nil && st.Size() > 100000 {
		os.Remove(e.StateDir + "/close.log")
	}
	// Threads lost with their session a month ago; never one you held,
	// which waits until you resume it.
	ls, _ := filepath.Glob(e.LostDir + "/*.json")
	for _, f := range ls {
		if st, err := os.Lstat(f); err != nil || !st.Mode().IsRegular() || time.Since(st.ModTime()) <= month {
			continue
		}
		if l, err := store.ReadLost(f); err != nil || l.Held > 0 {
			continue
		}
		os.Remove(f)
	}
	// A removed worktree's ignored files (wvr keepIgnored).
	old(e.StateDir+"/trash", "*", month, func(dir string, _ os.FileInfo) { os.RemoveAll(dir) })
	e.gcThreadDirs(time.Hour)
	e.sweepSockets(day)
}

// gcThreadDirs removes the threads' own directories (store.Thread.Dir: the
// context its agent is told, the review comments it was given) that no
// record of a thread names any more, once unchanged for age: a thread
// closed, or lost and forgotten. A directory lives as long as a record of
// its thread does, open or held, and only this removes it. A thread being
// made can write its directory before its record (age covers that).
func (e *Env) gcThreadDirs(age time.Duration) {
	ds, _ := filepath.Glob(e.StateDir + "/threads/*")
	if len(ds) == 0 {
		return
	}
	records, err := e.ThreadRecords()
	if err != nil {
		return
	}
	used := map[string]bool{}
	for _, r := range records {
		used[r.Thread.Dir(e.StateDir)] = true
	}
	for _, d := range ds {
		st, err := os.Lstat(d)
		if err != nil || !st.IsDir() || used[d] || time.Since(st.ModTime()) <= age {
			continue
		}
		os.RemoveAll(d)
	}
}

// sweepSockets removes sockets nothing listens on any more (a board or a
// view that was killed leaves its own) once they are older than age.
func (e *Env) sweepSockets(age time.Duration) {
	ms, _ := filepath.Glob(e.SockDir + "/*.sock")
	for _, m := range ms {
		st, err := os.Lstat(m)
		if err != nil || st.Mode()&os.ModeSocket == 0 || time.Since(st.ModTime()) <= age {
			continue
		}
		c, err := net.DialTimeout("unix", m, 200*time.Millisecond)
		if err != nil {
			os.Remove(m)
			continue
		}
		_ = c.Close()
	}
}

// paneFiles are dir's per-pane files with extension ext, of any session:
// <key>_<digits>.<ext>.
func paneFiles(dir, ext string) []string {
	ms, _ := filepath.Glob(dir + "/*_*." + ext)
	var out []string
	for _, m := range ms {
		b := strings.TrimSuffix(filepath.Base(m), "."+ext)
		if i := strings.LastIndexByte(b, '_'); i > 0 && cli.Digits(b[i+1:]) {
			out = append(out, m)
		}
	}
	return out
}
