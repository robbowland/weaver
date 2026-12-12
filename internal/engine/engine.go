// Package engine updates the agent's state from hook events and refreshes
// Rex in the background.
package engine

// bestEffort marks an error left unhandled on purpose: what failed (a
// marker, a log line) costs nothing that matters.
func bestEffort(error) {}
