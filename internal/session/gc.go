package session

import (
	"io/fs"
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

// GC retires agents that are gone, saving threads lost with their session.
// It also removes old files and dead sockets.
func (e *Env) GC() {
	e.gcAgents()
	e.gcOpening()
	e.gcFiles()
	rex.Prune(e.RexDir())
}

// gcAgents is GC's agents, their panels' bindings and their threads, of
// every session.
func (e *Env) gcAgents() {
	now := time.Now().Unix()
	for _, f := range paneFiles(e.StateDir, "json") {
		st, _ := store.ReadState(f)
		if st.Pid == "" || !process.StillRuns(string(st.Pid), st.ProcStart, nil) {
			e.Retire(f)
			continue
		}
		// It said it ended and runs on: a closed thread's agent, or one
		// between two conversations.
		if st.State == agent.StateEnded && now-st.TS > 3600 && !hasThread(f) {
			e.Forget(f, string(st.Pid))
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
	for _, f := range paneFiles(e.StateDir, "thread") {
		if !files.Exists(strings.TrimSuffix(f, ".thread") + ".json") {
			e.Retire(f) // its agent never reported
		}
	}
}

// gcOpening is GC's threads whose pane never came to take them from their
// meeting place, everything having stopped as they opened: lost, each to
// start with its first prompt. One that was being resumed or restarted has
// its record still.
func (e *Env) gcOpening() {
	tasks, _ := filepath.Glob(e.StateDir + "/new/*_*/task")
	for _, task := range tasks {
		st, err := os.Lstat(task)
		if err != nil || time.Since(st.ModTime()) < startWait*time.Second {
			continue
		}
		d := filepath.Dir(task)
		th, err := store.ReadThread(d + "/thread.json")
		if err != nil {
			continue
		}
		_ = os.MkdirAll(th.Dir(e.StateDir), 0o755)
		_ = os.Rename(d+"/context", th.ContextFile(e.StateDir)) // when it has one
		skey := filepath.Base(d)[:strings.LastIndexByte(filepath.Base(d), '_')]
		if e.keepLost(skey, agent.Record{}, th) && os.Rename(task, th.PromptFile(e.StateDir)) == nil {
			os.RemoveAll(d)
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
	removeDir := func(dir string, _ os.FileInfo) { os.RemoveAll(dir) }
	old(e.StateDir+"/new", "*", day, removeDir)
	removeFile := func(path string, st os.FileInfo) {
		if st.Mode().IsRegular() {
			os.Remove(path)
		}
	}
	old(e.StateDir, "form.*", day, removeFile)
	// Weaver 0.19 set a closing thread's record aside here.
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
	// What git did not have of a removed worktree (wvr keepIgnored).
	old(e.StateDir+"/trash", "*", month, func(dir string, _ os.FileInfo) {
		// A read-only folder (Go's module cache) keeps what is in it.
		_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, _ error) error {
			if d != nil && d.IsDir() {
				return os.Chmod(p, 0o700)
			}
			return nil
		})
		os.RemoveAll(dir)
	})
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

// sweepSockets removes sockets nothing listens on any more (a board
// that was killed leaves its own) once they are older than age.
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
