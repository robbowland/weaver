package agent

import (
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
