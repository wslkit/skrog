//go:build e2e

package e2e

import "testing"

// The split must be a partition: every stage runs in the whole suite, and in
// exactly the runs its part names.
func TestStagePartSelection(t *testing.T) {
	cases := []struct {
		part                  stagePart
		whole, main, shutdown bool
	}{
		{partMain, true, true, false},
		{partShutdown, true, false, true},
		{partBoth, true, true, true},
	}
	for _, c := range cases {
		if got := c.part.runsIn(""); got != c.whole {
			t.Errorf("part %d in the whole suite = %v", c.part, got)
		}
		if got := c.part.runsIn("main"); got != c.main {
			t.Errorf("part %d in main = %v", c.part, got)
		}
		if got := c.part.runsIn("shutdown"); got != c.shutdown {
			t.Errorf("part %d in shutdown = %v", c.part, got)
		}
	}
	for _, p := range []string{"", "main", "shutdown"} {
		if !validPart(p) {
			t.Errorf("validPart(%q) = false", p)
		}
	}
	if validPart("Main") || validPart("all") {
		t.Error("validPart accepts a value the suite would silently treat as the whole run")
	}
}
