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
		case strings.Contains(line, "iptables -t mangle -A "), strings.Contains(line, "iptables -t raw -I "):
			if !strings.Contains(line, " -C ") || !strings.Contains(line, " || ") {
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

// #597: Windows' localhost connections arrive on loopback0, and Docker's raw
// drop rule for 127.0.0.1-published ports catches them. The exemption must be
// limited to loopback0, inserted ahead of Docker's rules, and guarded.
func TestWindowsLoopbackExemption(t *testing.T) {
	s := loopbackRepliesScript()
	var line string
	for _, l := range strings.Split(s, "\n") {
		if strings.Contains(l, "skrog #597") {
			line = l
		}
	}
	if line == "" {
		t.Fatalf("no #597 rule in:\n%s", s)
	}
	for _, want := range []string{
		"iptables -t raw -C PREROUTING -i loopback0 -d 127.0.0.0/8", // guarded
		" || iptables -t raw -I PREROUTING 1 -i loopback0",          // inserted first
		"-j ACCEPT",
	} {
		if !strings.Contains(line, want) {
			t.Errorf("rule line lacks %q:\n%s", want, line)
		}
	}
	if strings.Contains(line, "-t raw -A") {
		t.Error("appended: an ACCEPT below Docker's drop rules never matches on a running engine")
	}
	// Only Windows' loopback link: packets from the network (eth0) must keep
	// hitting Docker's protection.
	if strings.Count(line, "-i loopback0") != 2 || strings.Contains(line, "eth0") {
		t.Errorf("the exemption must be loopback0 only:\n%s", line)
	}
}
