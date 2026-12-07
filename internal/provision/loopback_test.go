package provision

import (
	"context"
	"strings"
	"testing"
)

// The script runs on every engine start and every re-apply, so each change it
// makes must be guarded by a check for itself, or rules pile up (#592).
func TestLoopbackRepliesScriptIsIdempotent(t *testing.T) {
	s := loopbackRepliesScript()
	for _, line := range strings.Split(s, "\n") {
		switch {
		case strings.Contains(line, "iptables -t mangle -A "):
			if !strings.Contains(line, "iptables -t mangle -C ") || !strings.Contains(line, " || ") {
				t.Errorf("unguarded iptables append: %s", line)
			}
		case strings.Contains(line, "ip rule add"):
			if !strings.Contains(line, "grep -q") || !strings.Contains(line, " || ") {
				t.Errorf("unguarded ip rule add: %s", line)
			}
		}
	}
}

// Keyed on who opened the connection, not on its addresses: Windows'
// localhost connections arrive with the same 127.0.0.1 source, and marking
// replies by original destination alone sent theirs to the wrong side (#592).
func TestLoopbackRepliesMarksLocallyOpenedConnections(t *testing.T) {
	s := loopbackRepliesScript()
	for _, want := range []string{
		"-A OUTPUT -d 127.0.0.0/8",         // opened here, before the DNAT
		"-j CONNMARK --set-xmark",          // remembered on the connection
		"--ctdir REPLY -m connmark --mark", // and only its replies
		"ip rule add pref 0 fwmark",        // ahead of WSL's pref 1
		"lookup local",
		`--comment "skrog #592"`, // findable by whoever lists the rules
	} {
		if !strings.Contains(s, want) {
			t.Errorf("script missing %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "--ctorigdst") {
		t.Error("matching replies by original destination also catches Windows' localhost connections")
	}
}

func TestStartAppliesLoopbackReplies(t *testing.T) {
	w := &capWSL{}
	p := &Provisioner{WSL: w}
	p.applyLoopbackReplies(context.Background(), Options{Distro: "skrog-engine"})
	if len(w.execs) != 1 || !strings.Contains(w.execs[0], "fwmark "+loopbackReplyMark) {
		t.Errorf("execs = %q", w.execs)
	}
}
