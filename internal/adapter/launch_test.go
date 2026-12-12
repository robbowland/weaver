package adapter

import (
	"slices"
	"strings"
	"testing"

	"github.com/robbowland/weaver/internal/agent"
)

// A review holds whatever command line runs the agent to auto mode: what
// would loosen it goes, auto mode is added once.
func TestCommand(t *testing.T) {
	for _, c := range []struct {
		base string
		m    agent.Mode
		want string
	}{
		{"claude", agent.ModeWork, "claude"},
		{"claude --model opus", agent.ModeWork, "claude --model opus"},
		{"claude", agent.ModeReview, "claude --permission-mode auto"},
		// A record from before Command: plan mode is in its command.
		{"claude --permission-mode plan", agent.ModeReview, "claude --permission-mode auto"},
		{"claude --model opus --dangerously-skip-permissions --permission-mode acceptEdits", agent.ModeReview,
			"claude --model opus --permission-mode auto"},
		{"claude --permission-mode=bypassPermissions", agent.ModeReview, "claude --permission-mode auto"},
	} {
		if got := strings.Join(claudeCommand(c.base, c.m), " "); got != c.want {
			t.Errorf("Command(%q, %q) = %q, want %q", c.base, c.m, got, c.want)
		}
	}
	if got := claudeCommand("", agent.ModeReview); len(got) != 0 {
		t.Errorf("empty base: %q", got)
	}
}

// Starting a thread gives its task to the CLI once, even if it looks like
// a subcommand. Resuming targets just that conversation, under the same mode.
func TestLaunch(t *testing.T) {
	for _, a := range All() {
		t.Run(string(a.Kind), func(t *testing.T) {
			in := Launch{Command: string(a.Kind), Mode: agent.ModeReview, Task: "resume", Context: "the item"}
			first := a.Launch(in)
			if len(first.Args) == 0 || first.Args[len(first.Args)-1] != "resume" {
				t.Fatalf("first task: %q", first.Args)
			}
			in.Task, in.Resume = "", "c1"
			again := a.Launch(in)
			switch a.Kind {
			case agent.Claude:
				if first.SessionID == "" || !slices.Contains(first.Args, first.SessionID) {
					t.Errorf("missing initial identity: %+v", first)
				}
				want := []string{"claude", "--permission-mode", "auto", "--append-system-prompt", "the item", "--resume", "c1"}
				if !slices.Equal(again.Args, want) {
					t.Errorf("resume: %q", again.Args)
				}
			case agent.Codex:
				base := []string{"codex", "--no-daemon", "--sandbox", "read-only"}
				if first.SessionID != "" || !slices.Equal(first.Args, append(base, "--", "resume")) || !slices.Equal(again.Args, append(base, "resume", "c1")) {
					t.Errorf("start: %+v, resume: %+v", first, again)
				}
			}
		})
	}
}
