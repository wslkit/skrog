//go:build e2e

package e2e

import (
	"strings"
	"testing"
)

func TestUnexpectedFallback(t *testing.T) {
	const (
		down     = `level=WARN msg="engine is down; starting it" consecutiveFailures=0`
		up       = `level=INFO msg="engine recovered"`
		fallback = `level=WARN msg="engine fast path unavailable, using fallback transport" error="x"`
		fast     = `level=INFO msg="engine transport recovered to the fast path"`
	)
	for name, c := range map[string]struct {
		log  []string
		want string // a prefix; "" for no complaint
	}{
		"never used":                      {[]string{down, up}, ""},
		"during a start, recovered later": {[]string{down, fallback, up, down, up, fast}, ""},
		"during a start, never recovered": {[]string{down, fallback, up}, "never recovered"},
		"with the engine up":              {[]string{down, up, fallback, fast}, "not during"},
		"before any start":                {[]string{fallback, fast}, "not during"},
	} {
		got := unexpectedFallback(strings.Join(c.log, "\n"))
		if (c.want == "") != (got == "") || !strings.HasPrefix(got, c.want) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}
