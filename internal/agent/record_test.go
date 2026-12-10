package agent

import (
	"encoding/json"
	"reflect"
	"testing"
)

// What a resumed agent starts from: every field of a record is either the
// conversation's (carried on) or its process's and pane's (gone), and a new
// field must say which here, so none rides along by accident (as server
// once did, sending a resumed thread back to lost when its pane closed).
func TestResumed(t *testing.T) {
	carried := map[string]bool{"Agent": true, "SessionID": true, "Title": true, "Turn": true,
		"PromptID": true, "Transcript": true, "Cwd": true, "Root": true, "StartCwd": true, "ProjectRoot": true,
		"File": true, "Prompt": true, "LastMessage": true, "Tasks": true, "Files": true}
	renewed := map[string]bool{"State": true, "TS": true, "Since": true, "Seen": true, "Where": true, "Subagents": true}
	gone := map[string]bool{"Pane": true, "Pid": true, "ProcStart": true, "Waiting": true, "Pending": true,
		"MarkedRoot": true, "Marker": true, "Background": true, "BackgroundTasks": true, "Doing": true,
		"DoingID": true, "DoneIDs": true, "EndReason": true, "Forks": true}
	full := Record{Pane: 3, Agent: "claude", State: StateWorking, TS: 1, Since: "1", Seen: false, SessionID: "s",
		Pid: "9", ProcStart: "p", Title: "t", Turn: 4, PromptID: "q", Transcript: "tr", Cwd: "c",
		Root: "r", StartCwd: "sc", ProjectRoot: "pr", File: "f", Prompt: "pp", Waiting: "w", Pending: "pe",
		LastMessage: "lm", MarkedRoot: "mr", Marker: "m", Background: 2, BackgroundTasks: "b", Doing: "d",
		DoingID: "di", DoneIDs: "dd", Where: Where{Server: 1, Session: "session:a"}, EndReason: "e",
		Subagents: []Subagent{{ID: "a"}}, Tasks: []Task{{ID: "t"}}, Files: []string{"f"}, Forks: []Record{{SessionID: "bg"}}}
	w := Where{Server: 7, Session: "session:b"}
	got := full.Resumed(100, w)
	rt, gv, fv := reflect.TypeOf(got), reflect.ValueOf(got), reflect.ValueOf(full)
	for i := range rt.NumField() {
		name := rt.Field(i).Name
		switch {
		case carried[name]:
			if !reflect.DeepEqual(gv.Field(i).Interface(), fv.Field(i).Interface()) {
				t.Errorf("%s not carried on: %v", name, gv.Field(i).Interface())
			}
		case gone[name]:
			if !gv.Field(i).IsZero() {
				t.Errorf("%s carried from the old process: %v", name, gv.Field(i).Interface())
			}
		case !renewed[name]:
			t.Errorf("field %s: carried on a resume, or gone? Say so in Resumed and here", name)
		}
	}
	if got.State != StateIdle || got.TS != 100 || got.Since != "100" || !got.Seen || got.Where != w || len(got.Subagents) != 0 {
		t.Errorf("renewed: %+v", got)
	}
}

// The session whose state a thread shows: the one that needs you, else the
// one at work, else the one at rest whose state began last.
func TestLead(t *testing.T) {
	at := func(sid string, st State, since string) Record {
		return Record{SessionID: sid, State: st, Since: json.Number(since)}
	}
	for _, c := range []struct {
		name  string
		agent Record
		forks []Record
		want  string
	}{
		{"nothing in the background", at("c", StateDone, "5"), nil, "c"},
		{"at work in the background, the agent idle", at("c", StateIdle, "5"), []Record{at("bg", StateWorking, "5")}, "bg"},
		{"done in the background, the agent idle", at("c", StateIdle, "5"), []Record{at("bg", StateDone, "9")}, "bg"},
		{"moved at rest", at("c", StateDone, "5"), []Record{at("bg", StateDone, "5")}, "bg"},
		{"done in the background, the agent at work again", at("c", StateWorking, "7"), []Record{at("bg", StateDone, "9")}, "c"},
		{"done in the background, then the agent done", at("c", StateDone, "9"), []Record{at("bg", StateDone, "7")}, "c"},
		{"both at work, you last prompted the agent", at("c", StateWorking, "9"), []Record{at("bg", StateWorking, "7")}, "c"},
		{"both at work, you last prompted the background", at("c", StateWorking, "7"), []Record{at("bg", StateWorking, "9")}, "bg"},
		{"waiting in the background, the agent at work since", at("c", StateWorking, "9"), []Record{at("bg", StateNeedsYou, "7")}, "bg"},
		{"the agent waiting, at work in the background since", at("c", StateNeedsYou, "7"), []Record{at("bg", StateWorking, "9")}, "c"},
		{"moved twice", at("c", StateIdle, "5"), []Record{at("bg1", StateDone, "7"), at("bg2", StateWorking, "6")}, "bg2"},
	} {
		c.agent.Forks = c.forks
		if got := c.agent.Lead().SessionID; got != c.want {
			t.Errorf("%s: shows %s, want %s", c.name, got, c.want)
		}
	}
}
