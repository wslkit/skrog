package main

import "testing"

// docs/targets.md writes flags after the name (`target create proj-b
// --engine-version 29.7.2`); they used to fall through to the usage text.
// Removing a target that does not exist reaches the command and says so,
// which is exitNotFound rather than exitUsage, wherever the flags sit.
func TestTargetFlagsOnEitherSideOfTheVerb(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{
		{"--state-dir", dir, "--yes", "remove", "nosuch"},
		{"remove", "nosuch", "--yes", "--state-dir", dir},
		{"remove", "--yes", "nosuch", "--state-dir", dir},
	} {
		if got := runTarget(args); got != exitNotFound {
			t.Errorf("target %v = %d, want %d (no such target)", args, got, exitNotFound)
		}
	}
}
