package session

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/robbowland/weaver/internal/agent"
	"github.com/robbowland/weaver/internal/files"
	"github.com/robbowland/weaver/internal/mux"
	"github.com/robbowland/weaver/internal/process"
	"github.com/robbowland/weaver/internal/store"
)

// ThreadFile is the record of the thread whose agent is in pane p.
func (e *Env) ThreadFile(p mux.PaneID) string {
	return e.PaneFile(p, "thread")
}

// LoseStaleThread keeps pane p's thread record as lost when it was written
// before this session was made: an earlier server's thread, whose agent
// never reported, that a new pane of its number p is not.
func (e *Env) LoseStaleThread(p mux.PaneID) {
	f := e.ThreadFile(p)
	fi, err := os.Stat(f)
	if err != nil || e.Session == "" {
		return
	}
	if made, ok := e.Mux().Made(); ok && made > fi.ModTime().Unix() {
		e.LoseThread(f)
	}
}

// ThreadLearns records conversation sid in pane p's thread record, when it
// has one that does not know it yet (Claude Code's changes with /clear):
// so it can be resumed whether or not
// its agent's state survives.
func (e *Env) ThreadLearns(p mux.PaneID, sid string) {
	f := e.ThreadFile(p)
	if sid == "" || !files.Exists(f) {
		return
	}
	if th, err := store.ReadThread(f); err != nil || th.SessionID == sid {
		return
	}
	store.UpdateThread(f, func(th *store.Thread) { th.SessionID = sid })
}

// ThreadRecord names both the checkout a thread started with and the
// directory it needs to resume. Only a thread in a pane has a PaneFile.
type ThreadRecord struct {
	Thread    store.Thread
	ResumeDir string
	PaneFile  string
	Lost      bool
}

// ThreadRecords lists the threads whose files a cleanup must keep.
// A record moves between a pane, lost/ and new/ by rename or by writing
// the destination first. Look twice to catch moves to a directory already
// read. If a listed file disappears or cannot be read, defer cleanup.
func (e *Env) ThreadRecords() ([]ThreadRecord, error) {
	var records []ThreadRecord
	seen := map[string]bool{}
	for range 2 {
		paths, err := e.threadRecordFiles()
		if err != nil {
			return nil, err
		}
		for _, f := range paths {
			if seen[f.path] {
				continue
			}
			r, err := f.read()
			if err != nil {
				return nil, err
			}
			records = append(records, r)
			seen[f.path] = true
		}
	}
	return records, nil
}

// RunningWithoutPane are the agents that still run after their pane closed.
// ps are the panes of every session.
func (e *Env) RunningWithoutPane(ps []mux.Pane) ([]agent.Record, error) {
	var out []agent.Record
	for _, f := range paneFiles(e.StateDir, "json") {
		if _, shown := PaneIn(ps, PaneOfFile(f)); shown {
			continue
		}
		st, err := store.ReadState(f)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if st.Pid != "" && process.StillRuns(string(st.Pid), st.ProcStart, nil) {
			out = append(out, st)
		}
	}
	return out, nil
}

// A lost record contains its state. Pane and opening records keep it
// beside the thread, once the agent has reported.
type threadFile struct {
	path, state string
	pane        bool
}

func (e *Env) threadRecordFiles() ([]threadFile, error) {
	var paths []threadFile
	opening := filepath.Join(e.StateDir, "new")
	for _, dir := range []string{e.StateDir, e.LostDir, opening} {
		entries, err := os.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			f := filepath.Join(dir, entry.Name())
			switch dir {
			case e.StateDir:
				if filepath.Ext(f) == ".thread" {
					state := strings.TrimSuffix(f, ".thread") + ".json"
					paths = append(paths, threadFile{path: f, state: state, pane: true})
				}
			case e.LostDir:
				if filepath.Ext(f) == ".json" {
					paths = append(paths, threadFile{path: f})
				}
			case opening:
				if !entry.IsDir() {
					continue
				}
				pending, err := os.ReadDir(f)
				if err != nil {
					return nil, err
				}
				for _, d := range pending {
					switch d.Name() {
					case "thread.json":
						paths = append(paths, threadFile{path: f + "/thread.json", state: f + "/state.json"})
					case "lost.json":
						paths = append(paths, threadFile{path: f + "/lost.json"})
					}
				}
			}
		}
	}
	return paths, nil
}

func (f threadFile) read() (ThreadRecord, error) {
	if f.state == "" {
		lo, err := store.ReadLost(f.path)
		return ThreadRecord{Thread: lo.Thread, ResumeDir: lo.Dir(), Lost: true}, err
	}
	var r ThreadRecord
	if f.pane {
		r.PaneFile = f.path
	}
	th, err := store.ReadThread(f.path)
	if err != nil {
		return r, err
	}
	st, err := store.ReadState(f.state)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return r, err
	}
	r.Thread, r.ResumeDir = th, st.StartCwd
	return r, nil
}
