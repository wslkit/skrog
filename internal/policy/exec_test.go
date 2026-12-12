package policy

import (
	"strings"
	"testing"
)

// deny-privileged reaches `docker exec --privileged` (#581): the exec endpoint
// grants per process what create grants per container.
func TestDenyExecJudgesPrivileged(t *testing.T) {
	r := Rules{DenyPrivileged: true}
	for _, body := range []string{
		`{"Cmd":["sh"],"Privileged":true}`,
		`{"Cmd":["sh"],"privileged":true}`, // dockerd's decoder ignores case
		`{"Cmd":["sh"],"Privileged":"true"}`,
	} {
		reason, denied := r.DenyExec(create(t, body))
		if !denied {
			t.Errorf("%s should be denied", body)
			continue
		}
		if !strings.Contains(reason, "exec --privileged") {
			t.Errorf("reason %q should name the flag", reason)
		}
	}
	for _, body := range []string{`{"Cmd":["sh"]}`, `{"Cmd":["sh"],"Privileged":false}`, `{"Cmd":["sh"],"User":"root"}`} {
		if reason, denied := r.DenyExec(create(t, body)); denied {
			t.Errorf("%s should pass: %s", body, reason)
		}
	}
	// No rule, no judgement: exec --privileged is allowed where run
	// --privileged is.
	if _, denied := (Rules{DenyHostNamespaces: true}).DenyExec(create(t, `{"Privileged":true}`)); denied {
		t.Error("exec --privileged was denied by a rule set without deny-privileged")
	}
}

// The Watcher is what the bridge installs, so the rule must work there too,
// including the refusal when the rule file cannot be read.
func TestWatcherDenyExec(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(MachineDirEnv, t.TempDir())
	writePolicy(t, dir, "deny-privileged: true\n")
	w := NewWatcher(dir)
	if _, denied := w.DenyExec(map[string]any{"Privileged": true}); !denied {
		t.Error("the Watcher allowed exec --privileged under deny-privileged")
	}

	writePolicy(t, dir, "deny-privileged: [not, a, bool\n")
	broken := NewWatcher(dir)
	if reason, denied := broken.DenyExec(map[string]any{"Cmd": []any{"sh"}}); !denied ||
		!strings.Contains(reason, "cannot be read") {
		t.Errorf("an unreadable rule file must refuse exec, got denied=%v reason=%q", denied, reason)
	}
}
