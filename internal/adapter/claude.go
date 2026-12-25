package adapter

import (
	"cmp"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/robbowland/weaver/internal/agent"
	"github.com/robbowland/weaver/internal/jsonx"
)

// ClaudeDir also holds live sessions, transcripts and the workflow skill.
func ClaudeDir() string { return filepath.Dir(claude().Settings) }

func claude() CLI {
	const profile = "CLAUDE_CONFIG_DIR"
	dir := os.Getenv("HOME") + "/.claude"
	return CLI{
		Kind: agent.Claude, Name: "Claude Code", Command: cmp.Or(os.Getenv("WEAVER_CLAUDE"), "claude"),
		ProfileVar: profile, DefaultDir: dir,
		Settings:   cmp.Or(os.Getenv(profile), dir) + "/settings.json",
		AfterSetup: "restart running Claude Code sessions to pick up the hooks",
		Launch:     launchClaude,
		Decode:     decodeClaude,
		Output:     claudeOutput,
		Saved:      claudeSaved,
	}
}

// claudeSaved: Claude Code writes a conversation down at its first prompt,
// not as it starts, and one /clear begins at once. It cannot resume one it
// has not written.
func claudeSaved(dir, id string) bool {
	fs, _ := filepath.Glob(filepath.Join(dir, "projects", "*", id+".jsonl"))
	return len(fs) > 0
}

// Claude Code also reports inter-agent messages and task notifications
// as prompts. Only a prompt from the user starts a turn.
var syntheticPrompt = regexp.MustCompile(`^\s*(<agent-message|<task-notification|<teammate-message|<cross-session-message|<channel|Another Claude session sent a message)`)

func decodeClaude(b []byte) (Hook, bool) {
	h := Hook{PID: os.Getenv("CLAUDE_PID"), ProjectDir: os.Getenv("CLAUDE_PROJECT_DIR")}
	err := jsonx.Decode(jsonx.First(b), &h.Input)
	h.UserPrompt = h.Event == "UserPromptSubmit" && (h.Source == "" || h.Source == "user") && !syntheticPrompt.MatchString(h.Prompt)
	return h, err == nil
}

func launchClaude(in Launch) Invocation {
	w := claudeCommand(in.Command, in.Mode)
	if len(w) == 0 {
		return Invocation{}
	}
	if in.Context != "" {
		w = append(w, "--append-system-prompt", in.Context)
	}
	if in.Resume != "" {
		return Invocation{Args: append(w, "--resume", in.Resume)}
	}
	sid := cmp.Or(in.SessionID, uuid())
	if sid != "" {
		w = append(w, "--session-id", sid)
	}
	if in.Name != "" {
		w = append(w, "-n", in.Name)
	}
	if strings.TrimSpace(in.Task) != "" {
		if strings.HasPrefix(in.Task, "-") {
			in.Task = " " + in.Task
		}
		w = append(w, in.Task)
	}
	return Invocation{Args: w, SessionID: sid, Name: in.Name}
}

func uuid() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// claudeCommand is the command line that runs the agent from base (the command
// its thread was given, WEAVER_CLAUDE's say) held to mode m. A review runs in
// auto mode whatever base says: what would loosen it goes, and auto mode is
// added. The one place a thread's agent gets its mode, so every start of it
// (new, resumed, restarted) keeps it.
func claudeCommand(base string, m agent.Mode) []string {
	w := strings.Fields(base)
	if m != agent.ModeReview || len(w) == 0 {
		return w
	}
	// Each loosening option of Claude Code's: its name, and whether a value
	// follows it (as the next word, unless given as name=value).
	loose := map[string]bool{"--permission-mode": true, "--dangerously-skip-permissions": false,
		"--allow-dangerously-skip-permissions": false}
	hold := []string{"--permission-mode", "auto"}
	out := []string{w[0]}
	for i := 1; i < len(w); i++ {
		name, _, hasValue := strings.Cut(w[i], "=")
		takes, ok := loose[name]
		if !ok {
			out = append(out, w[i])
			continue
		}
		if takes && !hasValue {
			i++
		}
	}
	return append(out, hold...)
}

func claudeOutput(_ string, ring bool, notes string) string {
	return hookOutput(ring, notes)
}

// hookOutput is a sync hook's output for Claude Code, one JSON object: the
// bell (its terminalSequence, which Claude Code writes to the agent's
// terminal) when ring, and notes, what a prompt carries to the agent
// (UserPromptSubmit's additionalContext). "" for neither.
func hookOutput(ring bool, notes string) string {
	type specific struct {
		Event   string `json:"hookEventName"`
		Context string `json:"additionalContext"`
	}
	var out struct {
		Specific *specific `json:"hookSpecificOutput,omitempty"`
		Bell     string    `json:"terminalSequence,omitempty"`
	}
	if notes != "" {
		out.Specific = &specific{"UserPromptSubmit", notes}
	}
	if ring {
		out.Bell = "\a"
	}
	if out.Specific == nil && out.Bell == "" {
		return ""
	}
	b, err := json.Marshal(out)
	if err != nil {
		return ""
	}
	return string(b)
}
