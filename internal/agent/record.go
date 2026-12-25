package agent

import (
	"encoding/json"
	"slices"

	"github.com/robbowland/weaver/internal/jsonx"
)

// Record is an agent's state file (docs/design.md, State file), as the
// hook writes it, in this order.
type Record struct {
	Pane            jsonx.Int   `json:"pane"`
	Agent           Kind        `json:"agent"`
	State           State       `json:"state"`
	TS              int64       `json:"ts"`
	Since           json.Number `json:"since"`
	Seen            bool        `json:"seen"`
	SessionID       string      `json:"session_id"`
	Pid             json.Number `json:"pid,omitempty"`
	ProcStart       string      `json:"proc_start"`
	Title           string      `json:"title"`
	Turn            int         `json:"turn"`
	PromptID        string      `json:"prompt_id"`
	Transcript      string      `json:"transcript"`
	Cwd             string      `json:"cwd"`
	Root            string      `json:"root"`
	StartCwd        string      `json:"start_cwd"`
	ProjectRoot     string      `json:"project_root"`
	File            string      `json:"file"`
	Prompt          string      `json:"prompt"`
	Waiting         string      `json:"waiting"`
	Pending         string      `json:"pending"`
	LastMessage     string      `json:"last_message"`
	MarkedRoot      string      `json:"marked_root"`
	Marker          string      `json:"marker"`
	Background      int         `json:"background"`
	BackgroundTasks string      `json:"background_tasks"`
	Doing           string      `json:"doing,omitempty"`
	DoingID         string      `json:"doing_id,omitempty"`
	DoneIDs         string      `json:"done_ids,omitempty"`
	EndReason       string      `json:"end_reason,omitempty"`
	Stood           *Rest       `json:"stood,omitempty"` // once it has ended
	Subagents       []Subagent  `json:"subagents"`
	Tasks           []Task      `json:"tasks"`
	Files           []string    `json:"files"`
	// Forks are the sessions the agent's conversation continues in, each in
	// another process (Claude Code's background session) and its thread's
	// work: a record of its own, without what is its thread's (the pane, the
	// files, the marker).
	Forks []Record `json:"forks,omitempty"`
}

// Task is one of an agent's tasks (TaskCreated, TaskCompleted).
type Task struct {
	ID      string `json:"id"`
	Subject string `json:"subject"`
	Done    bool   `json:"done"`
}

// Subagent is a subagent an agent runs now.
type Subagent struct {
	ID    string      `json:"id"`
	Type  string      `json:"type"`
	Since json.Number `json:"since"`
}

// For is r as the record of conversation sid (none said: the one it has)
// in the same pane: of another, only what is the pane's and its process's.
func (r Record) For(sid string) Record {
	if sid == "" || sid == r.SessionID {
		return r
	}
	return Record{Pane: r.Pane, Agent: r.Agent, Pid: r.Pid, ProcStart: r.ProcStart, Marker: r.Marker, MarkedRoot: r.MarkedRoot, Forks: r.Forks}
}

// Rest is how a session stood as it ended: its state, since when, and
// whether you had seen it.
type Rest struct {
	State State       `json:"state"`
	Since json.Number `json:"since"`
	Seen  bool        `json:"seen"`
}

// atRest is how r stands with its process gone, for its conversation to come
// back to: as it did, a turn under way interrupted then.
func (r Record) atRest(now int64) Rest {
	switch r.State {
	case StateDone, StateIdle, StateInterrupted:
		return Rest{r.State, r.Since, r.Seen}
	case StateWorking, StateNeedsYou:
		return Rest{StateInterrupted, numberOf(r.TS), true}
	case StateEnded:
		if r.Stood != nil {
			return *r.Stood
		}
	case StateStarting:
	}
	return Rest{StateIdle, numberOf(now), true}
}

// Resumed is r as its conversation carries on in another process, from now:
// what is the conversation's (its session, turns, title, where it works,
// its tasks and files, those it goes on in in the background) kept, what was
// its process's and pane's gone; standing as it did (atRest).
func (r Record) Resumed(now int64) Record {
	rest := r.atRest(now)
	return Record{Agent: r.Agent, State: rest.State, TS: now, Since: rest.Since, Seen: rest.Seen,
		SessionID: r.SessionID, Title: r.Title, Turn: r.Turn, PromptID: r.PromptID,
		Transcript: r.Transcript, Cwd: r.Cwd, Root: r.Root, StartCwd: r.StartCwd, ProjectRoot: r.ProjectRoot,
		File: r.File, Prompt: r.Prompt, LastMessage: r.LastMessage,
		Subagents: []Subagent{}, Tasks: r.Tasks, Files: r.Files, Forks: r.Forks}
}

// Continued is r, an agent's, as its conversation goes on in session sid,
// in another process from now on, and the record that session starts from:
// the conversation as it stood, with the turn under way, which goes on
// there and leaves the agent idle.
func (r Record) Continued(sid string, now int64) (rest, fork Record) {
	fork = r
	fork.SessionID = sid
	fork.Pane, fork.Pid, fork.ProcStart = 0, "", ""
	fork.Marker, fork.MarkedRoot, fork.Files, fork.Forks = "", "", nil, nil
	if r.State != StateWorking && r.State != StateNeedsYou {
		return r, fork
	}
	r.State, r.Since = StateIdle, numberOf(now)
	r.Waiting, r.Pending, r.Background, r.BackgroundTasks = "", "", 0, ""
	r.Doing, r.DoingID, r.DoneIDs, r.Subagents = "", "", "", []Subagent{}
	return r, fork
}

// Lead is the record of the session whose state the thread of r, an
// agent's, shows: the agent's own, or the one of a fork. One that needs you
// comes before one at work, and that before one at rest, done or not; of
// two alike, the one whose state began last is the one you went on with.
func (r Record) Lead() Record {
	began := func(s Record) float64 { return jsonx.NumberOr(s.Since, 0) }
	lead := r
	for _, f := range r.Forks {
		if a, b := f.State.rank(), lead.State.rank(); a < b || a == b && began(f) >= began(lead) {
			lead = f
		}
	}
	return lead
}

// AllSubagents are the subagents running now of the agent and of its
// forks: its thread's.
func (r Record) AllSubagents() []Subagent {
	out := slices.Clone(r.Subagents)
	for _, f := range r.Forks {
		out = append(out, f.Subagents...)
	}
	return out
}

// AllTasks are the tasks of the agent and of its forks, the agent's
// first: its thread's.
func (r Record) AllTasks() []Task {
	out := slices.Clone(r.Tasks)
	for _, f := range r.Forks {
		out = append(out, f.Tasks...)
	}
	return out
}
