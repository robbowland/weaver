// Package adapter translates between Weaver threads and native agent CLIs.
// A model selected inside a CLI keeps that CLI's conversation and hooks.
package adapter

import (
	"os/exec"
	"strings"

	"github.com/robbowland/weaver/internal/agent"
	"github.com/robbowland/weaver/internal/hooks"
)

// CLI owns both directions of the integration. Settings is the hook file
// into which setup merges config/<kind>-hooks.json.
type CLI struct {
	Kind                    agent.Kind
	Name, Command, Settings string
	AfterSetup, TrustHint   string
	Launch                  func(Launch) Invocation
	Decode                  func([]byte) (Hook, bool)
	Output                  func(event string, ring bool, notes string) string
}

// All is in preference order for a new thread with no explicit choice.
func All() []CLI { return []CLI{claude(), codex()} }

func Lookup(k agent.Kind) (CLI, bool) {
	for _, a := range All() {
		if a.Kind == k {
			return a, true
		}
	}
	return CLI{}, false
}

func (a CLI) Installed() bool {
	w := strings.Fields(a.Command)
	if len(w) == 0 {
		return false
	}
	_, err := exec.LookPath(w[0])
	return err == nil
}

// Launch starts a task or resumes one conversation by ID. A resume without
// a known ID opens an empty session, never the CLI's most recent one.
type Launch struct {
	Command, Name, Task, Context, Resume string
	Mode                                 agent.Mode
}

// Invocation includes the identity, if any, known before the first hook.
type Invocation struct {
	Args            []string
	SessionID, Name string
}

// Hook carries one normalized event and how the CLI delivered it.
type Hook struct {
	hooks.Input
	PID, ProjectDir string
	Async           bool
	RequiresThread  bool // never claim a pane the user started independently
	CurrentOnly     bool // a late event cannot switch conversations
	StartContext    bool // deliver the work item in the reply to this event
}
