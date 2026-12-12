package session

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/robbowland/weaver/internal/files"
	"github.com/robbowland/weaver/internal/mux"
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
			if seen[f] {
				continue
			}
			r, err := e.readThreadRecord(f)
			if err != nil {
				return nil, err
			}
			records = append(records, r)
			seen[f] = true
		}
	}
	return records, nil
}

func (e *Env) threadRecordFiles() ([]string, error) {
	var paths []string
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
				orphan := filepath.Ext(f) == ".closing" && !files.Exists(strings.TrimSuffix(f, ".closing")+".thread")
				if filepath.Ext(f) == ".thread" || orphan {
					paths = append(paths, f)
				}
			case e.LostDir:
				if filepath.Ext(f) == ".json" {
					paths = append(paths, f)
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
					if d.Name() == "thread.json" || d.Name() == "lost.json" {
						paths = append(paths, filepath.Join(f, d.Name()))
					}
				}
			}
		}
	}
	return paths, nil
}

func (e *Env) readThreadRecord(f string) (ThreadRecord, error) {
	var r ThreadRecord
	var state string
	switch {
	case filepath.Dir(f) == e.StateDir:
		r.PaneFile = f
		state = strings.TrimSuffix(f, filepath.Ext(f)) + ".json"
	case filepath.Base(f) == "thread.json" && filepath.Dir(f) != e.LostDir:
		state = filepath.Join(filepath.Dir(f), "state.json")
	default:
		lo, err := store.ReadLost(f)
		return ThreadRecord{Thread: lo.Thread, ResumeDir: lo.Dir(), Lost: true}, err
	}
	th, err := store.ReadThread(f)
	if err != nil {
		return r, err
	}
	st, err := store.ReadState(state)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return r, err
	}
	r.Thread, r.ResumeDir = th, st.StartCwd
	return r, nil
}
