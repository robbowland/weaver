// Package adapter translates between Weaver threads and native agent CLIs.
// A model selected inside a CLI keeps that CLI's conversation and hooks.
package adapter

import (
	"cmp"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/robbowland/weaver/internal/agent"
	"github.com/robbowland/weaver/internal/hooks"
)

// CLI owns both directions of the integration. Settings is the hook file
// into which setup merges config/<kind>-hooks.json.
type CLI struct {
	Kind                    agent.Kind
	Name, Command, Settings string
	// ProfileVar is the variable that moves the CLI's settings out of DefaultDir.
	ProfileVar, DefaultDir string
	AfterSetup, TrustHint  string
	Launch                 func(Launch) Invocation
	Decode                 func([]byte) (Hook, bool)
	Output                 func(event string, ring bool, notes string) string
	// Saved reports whether conversation id is on disk under settings
	// directory dir. Nil for a CLI weaver does not know this of.
	Saved func(dir, id string) bool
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

// Profile is the settings directory the user chose with ProfileVar, "" when
// they left it unset. The path is absolute because a pane may start in
// another directory.
func (a CLI) Profile() string {
	if os.Getenv(a.ProfileVar) == "" {
		return ""
	}
	dir := filepath.Dir(a.Settings)
	if abs, err := filepath.Abs(dir); err == nil {
		return abs
	}
	return dir
}

// Dir is where the CLI keeps its settings under profile.
func (a CLI) Dir(profile string) string { return cmp.Or(profile, a.DefaultDir) }

// Environ is env for a CLI that runs under profile. The default profile
// leaves ProfileVar out. Claude Code skips ~/.claude.json and its saved login
// when the variable names even ~/.claude, and Codex stops when it names a
// directory that does not exist. A nil profile leaves env as it is.
func (a CLI) Environ(env []string, profile *string) []string {
	if profile == nil {
		return env
	}
	env = slices.DeleteFunc(env, func(kv string) bool { return strings.HasPrefix(kv, a.ProfileVar+"=") })
	if *profile == "" {
		return env
	}
	return append(env, a.ProfileVar+"="+*profile)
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
	// SessionID is the ID a new conversation gets, "" for one of its own.
	SessionID string
	Mode      agent.Mode
}

// Invocation includes the identity, if any, known before the first hook.
// Env is the CLI's whole environment.
type Invocation struct {
	Args, Env       []string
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
