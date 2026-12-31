package pipeproxy

import (
	"strings"
	"testing"
)

func TestWSLDialerRejectsRelativeLauncher(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("PATH", "")
	t.Setenv("SKROG_WSL_EXE", `.\wsl.exe`)
	d := &WSLDialer{Distro: "example"}
	if _, err := d.Dial(t.Context()); err == nil || !strings.Contains(err.Error(), "SKROG_WSL_EXE") {
		t.Fatalf("Dial did not report the invalid override: %v", err)
	}
}
