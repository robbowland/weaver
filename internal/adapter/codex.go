package adapter

import (
	"cmp"
	"encoding/json"
	"os"
	"strconv"
	"strings"

	"github.com/robbowland/weaver/internal/agent"
	"github.com/robbowland/weaver/internal/hooks"
)

func codex() CLI {
	const profile = "CODEX_HOME"
	dir := os.Getenv("HOME") + "/.codex"
	return CLI{
		Kind: agent.Codex, Name: "Codex", Command: cmp.Or(os.Getenv("WEAVER_CODEX"), "codex"),
		ProfileVar: profile, DefaultDir: dir,
		Settings:   cmp.Or(os.Getenv(profile), dir) + "/hooks.json",
		AfterSetup: "review and trust Weaver's hooks in Codex /hooks",
		TrustHint:  "check /hooks in Codex",
		Launch:     launchCodex,
		Decode:     decodeCodex,
		Output:     codexOutput,
	}
}

func launchCodex(in Launch) Invocation {
	// A shared app server can run every pane's hooks in the first pane's
	// environment. Keep the CLI, its hook parent and its Rex block together.
	w := append(strings.Fields(in.Command), "--no-daemon")
	if in.Mode == agent.ModeReview {
		w = append(w, "--sandbox", "read-only")
	}
	switch {
	case in.Resume != "":
		w = append(w, "resume", in.Resume)
	case strings.TrimSpace(in.Task) != "":
		w = append(w, "--", in.Task)
	}
	// Codex assigns the conversation ID. SessionStart reports it.
	return Invocation{Args: w}
}

func decodeCodex(b []byte) (Hook, bool) {
	var ev struct {
		hooks.Input
		TurnID string `json:"turn_id"`
	}
	if json.Unmarshal(b, &ev) != nil || ev.SessionID == "" {
		return Hook{}, false
	}
	ev.PromptID = ev.TurnID
	ev.UserPrompt = ev.Event == "UserPromptSubmit"
	if ev.Event == "Interrupt" {
		ev.Event, ev.Interrupt = "PostToolUseFailure", true
	}
	switch ev.ToolName {
	case "request_user_input":
		ev.ToolName = "AskUserQuestion"
	case "Bash":
		// A permission request adds its reason to the input. The state machine
		// matches it to the finished call, whose input is the command alone.
		ev.ToolInput, _ = json.Marshal(map[string]string{"command": ev.Tool().Command})
	case "apply_patch":
		ev.EditedPath = patchPath(ev.Tool().Command)
	}
	// The hook shell execs wvr, leaving the local CLI as its parent.
	return Hook{Input: ev.Input, PID: strconv.Itoa(os.Getppid()), RequiresThread: true,
		// An old SessionEnd can arrive after the next SessionStart.
		CurrentOnly:  ev.Event != "SessionStart" || ev.Source == "compact",
		StartContext: ev.Event == "SessionStart",
		Async:        ev.Event == "PreToolUse" && ev.ToolName == "Bash"}, true
}

// The board follows the last file named by a patch, including a rename.
func patchPath(patch string) string {
	var file string
	for line := range strings.SplitSeq(patch, "\n") {
		tag, path, _ := strings.Cut(line, ": ")
		switch tag {
		case "*** Update File", "*** Add File", "*** Delete File", "*** Move to":
			file = path
		}
	}
	return file
}

// SessionStart accepts plain developer context. A prompt accepts review
// comments as additionalContext. Codex has no terminalSequence.
func codexOutput(event string, _ bool, notes string) string {
	if event == "SessionStart" {
		return notes
	}
	return hookOutput(false, notes)
}
