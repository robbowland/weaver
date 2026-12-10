// Package hooks reads what Claude Code's hooks are given: its hook input.
package hooks

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"

	"github.com/robbowland/weaver/internal/agent"
	"github.com/robbowland/weaver/internal/jsonx"
	"github.com/robbowland/weaver/internal/oneline"
)

// Claude Code's hook input, read once into the members weaver uses.

// Input is one hook event's input.
type Input struct {
	Event      string `json:"hook_event_name"`
	SessionID  string `json:"session_id"`
	Transcript string `json:"transcript_path"`
	Cwd        string `json:"cwd"`
	// A subagent's events: which, and what kind.
	AgentID   string `json:"agent_id"`
	AgentType string `json:"agent_type"`
	// SessionStart's startup, resume, clear or compact; for a prompt, "user"
	// or another (one not yours).
	Source   string `json:"source"`
	Prompt   string `json:"prompt"` // UserPromptSubmit
	PromptID string `json:"prompt_id"`
	Title    string `json:"session_title"`
	// A tool call's.
	ToolName     string          `json:"tool_name"`
	ToolInput    json.RawMessage `json:"tool_input"`
	ToolResponse json.RawMessage `json:"tool_response"` // PostToolUse
	ToolUseID    string          `json:"tool_use_id"`
	Interrupt    bool            `json:"is_interrupt"` // PostToolUseFailure
	// PostToolBatch's calls.
	ToolCalls []struct {
		ToolName  string          `json:"tool_name"`
		ToolInput json.RawMessage `json:"tool_input"`
		Response  jsonx.Text      `json:"tool_response"`
	} `json:"tool_calls"`
	// Notification's.
	Ntype   string `json:"notification_type"`
	Message string `json:"message"`
	// Stop's reply, and the background work still running; StopFailure's
	// error; SessionEnd's reason.
	LastMessage string `json:"last_assistant_message"`
	Background  []struct {
		Type        string `json:"type"`
		Description string `json:"description"`
	} `json:"background_tasks"`
	Error  jsonx.Text `json:"error"`
	Reason string     `json:"reason"`
	// TaskCreated's, TaskCompleted's.
	TaskID      jsonx.Text `json:"task_id"`
	TaskSubject string     `json:"task_subject"`
}

// ToolInput is what weaver reads of a tool call's input.
type ToolInput struct {
	FilePath     string `json:"file_path"`
	NotebookPath string `json:"notebook_path"`
	Command      string `json:"command"` // Bash
	Questions    []struct {
		Question string `json:"question"`
	} `json:"questions"` // AskUserQuestion
}

func (in Input) Tool() ToolInput {
	var t ToolInput
	_ = jsonx.Decode(in.ToolInput, &t) // none, or not an object: nothing
	return t
}

// path is the file the tool call names, if any.
func (t ToolInput) path() string {
	if t.FilePath != "" {
		return t.FilePath
	}
	return t.NotebookPath
}

// CallKey is a tool call as the state keys it (pending, a batch's calls):
// its name and its input, compacted, cut to 300 characters.
func CallKey(name string, input json.RawMessage) string {
	ti := "null"
	if len(input) > 0 {
		// The hook's input is JSON: the decoder that gave it read it.
		var c bytes.Buffer
		_ = json.Compact(&c, input)
		ti = c.String()
	}
	return oneline.Ctl(name + ":" + oneline.Cut(ti, 300))
}

// BatchKeys are PostToolBatch's calls, each as CallKey says it.
func (in Input) BatchKeys() []string {
	var ks []string
	for _, c := range in.ToolCalls {
		if c.ToolName != "" {
			ks = append(ks, CallKey(c.ToolName, c.ToolInput))
		}
	}
	return ks
}

// AsyncGate: the async hook runs after every tool call; most of them change
// nothing.
func AsyncGate(in Input, state agent.State) bool {
	switch in.Event {
	case "PostToolUse":
		t := in.ToolName
		switch t {
		case "Bash", "Edit", "Write", "MultiEdit", "NotebookEdit", "EnterWorktree", "ExitWorktree":
			return true
		case "Agent", "Task":
			// The subagent it started, and what it was asked to do.
			return true
		}
		return state != agent.StateWorking
	case "PostToolBatch":
		return state == agent.StateNeedsYou
	}
	return true
}

var (
	reYours    = regexp.MustCompile(`^\s*(<agent-message|<task-notification|<teammate-message|<channel|Another Claude session sent a message)`)
	reRejected = regexp.MustCompile(`doesn.t want to proceed with this tool use`)
)

// EditFile is the file an edit tool wrote (absolute), else "".
func (in Input) EditFile() string {
	switch in.ToolName {
	case "Edit", "Write", "MultiEdit", "NotebookEdit":
	default:
		return ""
	}
	if in.Event != "PostToolUse" {
		return ""
	}
	s := oneline.Line(in.Tool().path())
	if s == "" || strings.HasPrefix(s, "/") {
		return s
	}
	return in.Cwd + "/" + s
}

// Summary is what a permission dialog asks about.
func (in Input) Summary() string {
	t := in.Tool()
	switch {
	case in.ToolName == "Bash":
		return "Bash: " + t.Command
	case in.ToolName == "AskUserQuestion":
		q := ""
		if len(t.Questions) > 0 {
			q = t.Questions[0].Question
		}
		return "question: " + q
	case t.path() != "":
		p := strings.Split(t.path(), "/")
		return in.ToolName + ": " + p[len(p)-1]
	}
	return in.ToolName
}

// Yours is whether a prompt is yours, not another agent's message or a
// task's report.
func (in Input) Yours() bool {
	if in.Source != "" && in.Source != "user" {
		return false
	}
	return !reYours.MatchString(in.Prompt)
}

// BackgroundWork are the descriptions of the background subagents and
// workflows still running when the agent stops: it wakes when they report
// back.
func (in Input) BackgroundWork() []string {
	var out []string
	for _, b := range in.Background {
		if b.Type == "subagent" || b.Type == "workflow" {
			out = append(out, b.Description)
		}
	}
	return out
}

// Rejected is whether you said no to a call of the batch, without saying
// what to do instead.
func (in Input) Rejected() bool {
	if in.Event != "PostToolBatch" {
		return false
	}
	for _, c := range in.ToolCalls {
		r := string(c.Response)
		if reRejected.MatchString(r) && !strings.Contains(r, "the user said:") {
			return true
		}
	}
	return false
}

// Files is the files the agent edited, file last.
func Files(fs []string, file string) []string {
	if file == "" {
		return fs
	}
	out := []string{}
	for _, f := range fs {
		if f != file {
			out = append(out, f)
		}
	}
	out = append(out, file)
	if len(out) > 200 {
		out = out[len(out)-200:]
	}
	return out
}

// Subagents is the subagents running after the event (aid its subagent's).
func Subagents(subs []agent.Subagent, in Input, aid string, now int64) []agent.Subagent {
	without := func() []agent.Subagent {
		out := []agent.Subagent{}
		for _, s := range subs {
			if s.ID != aid {
				out = append(out, s)
			}
		}
		return out
	}
	switch in.Event {
	case "SubagentStart":
		if aid != "" {
			return append(without(), agent.Subagent{ID: aid, Type: oneline.Squash(in.AgentType, 40), Since: json.Number(strconv.FormatInt(now, 10))})
		}
	case "SubagentStop":
		return without()
	case "Stop":
		if len(in.BackgroundWork()) == 0 {
			return []agent.Subagent{}
		}
	case "SessionStart":
		// They go on with a conversation moved to the background (fork).
		if in.Source != "compact" && in.Source != "fork" {
			return []agent.Subagent{}
		}
	}
	return subs
}

// Tasks is the agent's tasks after the event: the last 30.
func Tasks(tasks []agent.Task, in Input) []agent.Task {
	id, subject := string(in.TaskID), oneline.Squash(in.TaskSubject, 80)
	last30 := func(a []agent.Task) []agent.Task {
		if len(a) > 30 {
			return a[len(a)-30:]
		}
		return a
	}
	switch in.Event {
	case "TaskCreated":
		out := []agent.Task{}
		for _, t := range tasks {
			if t.ID != id {
				out = append(out, t)
			}
		}
		return last30(append(out, agent.Task{ID: id, Subject: subject}))
	case "TaskCompleted":
		out := append([]agent.Task{}, tasks...)
		found := false
		for i := range out {
			if out[i].ID == id {
				out[i].Done, found = true, true
			}
		}
		if found {
			return out
		}
		return last30(append(out, agent.Task{ID: id, Subject: subject, Done: true}))
	case "SessionStart":
		if in.Source != "compact" && in.Source != "resume" {
			return []agent.Task{}
		}
	}
	return tasks
}
