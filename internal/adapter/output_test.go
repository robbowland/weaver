package adapter

import (
	"encoding/json"
	"testing"
)

// The hook's output: the bell alone as ever, the notes as the prompt's
// additionalContext, both in one object.
func TestHookOutput(t *testing.T) {
	if got := hookOutput(false, ""); got != "" {
		t.Errorf("neither: %q", got)
	}
	if got := hookOutput(true, ""); got != `{"terminalSequence":"\u0007"}` {
		t.Errorf("the bell: %s", got)
	}
	for _, ring := range []bool{false, true} {
		var out struct {
			Specific struct {
				Event   string `json:"hookEventName"`
				Context string `json:"additionalContext"`
			} `json:"hookSpecificOutput"`
			Bell string `json:"terminalSequence"`
		}
		got := hookOutput(ring, "notes")
		if err := json.Unmarshal([]byte(got), &out); err != nil || out.Specific.Event != "UserPromptSubmit" ||
			out.Specific.Context != "notes" || (out.Bell == "\a") != ring {
			t.Errorf("ring %v: %s (%v)", ring, got, err)
		}
	}
}
