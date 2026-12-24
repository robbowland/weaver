// Package weaver holds what the weaver binary carries with it: Rex's keys,
// the agents' hook settings, its skill, and tuicr's theme and settings.
package weaver

import "embed"

//go:embed config
var Files embed.FS
