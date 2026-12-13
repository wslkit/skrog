package wslconfig_test

import (
	"strings"
	"testing"

	"github.com/wslkit/skrog/internal/wslconfig"
)

func TestNetworkingPreset(t *testing.T) {
	m := wslconfig.NetworkingPreset("Mirrored")
	if len(m) != 3 || m["networkingMode"] != "mirrored" || m["dnsTunneling"] != "true" || m["autoProxy"] != "true" {
		t.Errorf("mirrored preset = %v", m)
	}
	// nat restores the mode and leaves the other two alone: both work under NAT.
	if m := wslconfig.NetworkingPreset("nat"); len(m) != 1 || m["networkingMode"] != "nat" {
		t.Errorf("nat preset = %v", m)
	}
	if m := wslconfig.NetworkingPreset(""); m != nil {
		t.Errorf("unset preset = %v, want nothing", m)
	}
	// Every key a preset writes is managed and validates, or Plan would skip it.
	for k, v := range wslconfig.NetworkingPreset("mirrored") {
		if _, err := wslconfig.Validate(k, v); err != nil {
			t.Errorf("%s=%s: %v", k, v, err)
		}
		if wslconfig.SectionOf(k) != "wsl2" {
			t.Errorf("%s goes under [%s]; WSL 2.0.9+ reads it under [wsl2]", k, wslconfig.SectionOf(k))
		}
	}
}

func TestCheckNetworking(t *testing.T) {
	ok := []struct {
		mode, wsl string
		build     uint32
	}{
		{"mirrored", "2.0.9", 22621},
		{"mirrored", "3.0.5.0", 26200},
		{"mirrored", "", 22631},  // no version reported: not refused
		{"mirrored", "2.0.9", 0}, // build unknown: not refused
		{"nat", "1.0.0", 19045},  // nat is WSL's default; always fine
		{"", "", 19045},
	}
	for _, c := range ok {
		if err := wslconfig.CheckNetworking(c.mode, c.build, c.wsl); err != nil {
			t.Errorf("%s on build %d, WSL %q: %v", c.mode, c.build, c.wsl, err)
		}
	}
	if err := wslconfig.CheckNetworking("mirrored", 19045, "3.0.5.0"); err == nil || !strings.Contains(err.Error(), "Windows 11 22H2") {
		t.Errorf("Windows 10: %v, want a refusal naming Windows 11 22H2", err)
	}
	if err := wslconfig.CheckNetworking("mirrored", 22631, "2.0.8.0"); err == nil || !strings.Contains(err.Error(), "2.0.9") {
		t.Errorf("WSL 2.0.8: %v, want a refusal naming 2.0.9", err)
	}
	if err := wslconfig.CheckNetworking("mirrored", 22631, "2.0.14.0"); err != nil {
		t.Errorf("2.0.14 compared as older than 2.0.9: %v", err)
	}
}

// Applying the preset writes all three keys under [wsl2], leaves an unmanaged
// key alone, and a second plan is empty: --yes on a runner is idempotent.
func TestNetworkingPresetAppliesOnce(t *testing.T) {
	p := write(t, "[wsl2]\nmemory=4GB\nfirewall=false\n")
	f := load(t, p)
	plan := f.Plan(wslconfig.NetworkingPreset("mirrored"))
	if len(plan) != 3 {
		t.Fatalf("plan = %v, want 3 changes", plan)
	}
	if err := f.Apply(plan); err != nil {
		t.Fatal(err)
	}
	f = load(t, p)
	if again := f.Plan(wslconfig.NetworkingPreset("mirrored")); len(again) != 0 {
		t.Errorf("second plan = %v, want nothing", again)
	}
	if v, _ := f.GetIn("wsl2", "firewall"); v != "false" {
		t.Errorf("an unmanaged key moved: firewall=%q", v)
	}
}
