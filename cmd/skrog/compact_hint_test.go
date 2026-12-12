package main

import (
	"bytes"
	"strings"
	"testing"
)

// #613: a refusal says why waiting will not help when "Keep WSL VM alive" is
// on, and says nothing extra otherwise.
func TestKeepAliveHint(t *testing.T) {
	for v, want := range map[string]bool{"-1": true, " -5 ": true, "": false, "15000": false, "0": false, "never": false} {
		var b bytes.Buffer
		keepAliveHint(&b, v)
		if got := strings.Contains(b.String(), "Keep WSL VM alive"); got != want {
			t.Errorf("instanceIdleTimeout=%q: hint printed = %v, want %v (%q)", v, got, want, b.String())
		}
		if want && !strings.Contains(b.String(), "wsl --terminate") {
			t.Errorf("instanceIdleTimeout=%q: hint does not say what to do: %q", v, b.String())
		}
	}
}
