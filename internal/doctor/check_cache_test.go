package doctor

import (
	"strings"
	"testing"

	"github.com/wslkit/skrog/internal/regcache"
)

func TestCheckCache(t *testing.T) {
	good := regcache.Status{Enabled: true, Running: true, Wired: true,
		MirrorURL: "http://127.0.0.1:5000", ReachChecked: true, Reachable: true}
	with := func(edit func(*regcache.Status)) *regcache.Status {
		s := good
		edit(&s)
		return &s
	}
	cases := []struct {
		name  string
		cache *regcache.Status
		want  Status
	}{
		{"not asked", nil, Skip},
		{"off", &regcache.Status{}, Skip},
		{"all good", &good, OK},
		{"reach not checked", with(func(s *regcache.Status) { s.ReachChecked, s.Reachable = false, false }), OK},
		// The #576 case: running and wired, and dockerd cannot reach it.
		{"unreachable", with(func(s *regcache.Status) {
			s.Reachable, s.ReachError = false, "download timed out"
		}), Warn},
		{"not wired", with(func(s *regcache.Status) { s.Wired = false }), Warn},
		{"stopped", with(func(s *regcache.Status) { s.Running = false }), Warn},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := checkCache().Run(Facts{Cache: tc.cache})
			if r.Status != tc.want {
				t.Errorf("status = %v, want %v (%s)", r.Status, tc.want, r.Summary)
			}
			if r.Status == Warn && r.Remedy == "" {
				t.Error("a warning with no remedy leaves the user nowhere to go")
			}
		})
	}
}

// The unreachable warning has to say why, and that pulls still work: the
// failure is the bypass, not a broken pull, and a user who sees pulls
// succeeding needs to be told the two are consistent.
func TestCheckCacheUnreachableSaysWhy(t *testing.T) {
	r := checkCache().Run(Facts{Cache: &regcache.Status{Enabled: true, Running: true, Wired: true,
		MirrorURL: "http://127.0.0.1:5000", ReachChecked: true, ReachError: "download timed out"}})
	d := strings.Join(r.Detail, "\n")
	for _, want := range []string{"download timed out", "pulls work"} {
		if !strings.Contains(d, want) {
			t.Errorf("detail missing %q:\n%s", want, d)
		}
	}
}
