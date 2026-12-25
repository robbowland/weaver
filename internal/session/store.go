package session

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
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
	_ = store.UpdateThread(f, func(th *store.Thread) { th.SessionID = sid }) // the next hook tries again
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
// A record moves between a pane and lost/ (or from new/, a weaver's before
// 0.24) by writing the destination first. Look twice to catch moves to a
// directory already read. If a listed file disappears or cannot be read, defer
// cleanup.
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

// RunningAgents are the agents that run, those left when their pane closed
// too, but for those of this session's panes except.
func (e *Env) RunningAgents(except ...mux.PaneID) ([]agent.Record, error) {
	var out []agent.Record
	for _, f := range paneFiles(e.StateDir, "json") {
		if KeyOfFile(f) == e.SKey && slices.Contains(except, PaneOfFile(f)) {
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

// A lost record contains its state. The others keep it beside the thread,
// once the agent has reported.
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
				_, err := os.Stat(f + "/thread.json")
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				if err != nil {
					return nil, err
				}
				paths = append(paths, threadFile{path: f + "/thread.json", state: f + "/state.json"})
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
