package wsl

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestExecutableWindowsPath(t *testing.T) {
	// Reproduce a System32 working directory with a different launcher
	// first on PATH. These are empty files, never executed.
	root := t.TempDir()
	launcher := func(dir string) string {
		t.Helper()
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "wsl.exe")
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	system := launcher(filepath.Join(root, "System32"))
	store := launcher(filepath.Join(root, "Program Files", "WSL"))
	launcher(filepath.Join(filepath.Dir(system), "relative"))
	t.Chdir(filepath.Dir(system))
	t.Setenv("SKROG_WSL_EXE", "")
	t.Setenv("PATH", strings.Join([]string{"", ".", "relative", filepath.Dir(store), filepath.Dir(system)}, ";"))

	if got, err := NewLocal().exe(); err != nil || got != store {
		t.Fatalf("default launcher = %q, %v, want %q", got, err, store)
	}
	t.Setenv("SKROG_WSL_EXE", system)
	if got, err := Executable(""); err != nil || got != system {
		t.Fatalf("environment override = %q, %v, want %q", got, err, system)
	}
	if got, err := (&Local{Exe: store}).exe(); err != nil || got != store {
		t.Fatalf("caller override = %q, %v, want %q", got, err, store)
	}

	t.Setenv("SKROG_WSL_EXE", "")
	t.Setenv("PATH", ";.;relative;")
	if got, err := Executable(""); got != "" || !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("relative PATH alone returned %q, %v", got, err)
	}
}

func TestInvalidWSLExe(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "dir", "wsl.exe")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	t.Setenv("PATH", root)
	for _, path := range []string{
		"wsl.exe", `relative\wsl.exe`, `C:wsl.exe`, filepath.Join(root, "other.exe"),
		filepath.Join(root, "missing", "wsl.exe"), dir,
	} {
		t.Setenv("SKROG_WSL_EXE", path)
		if got, err := Executable(""); got != "" || !errors.Is(err, errInvalidWSLExe) {
			t.Errorf("override %q returned %q, %v", path, got, err)
		}
	}

	// Status normally treats a failed probe as a missing WSL installation.
	if _, err := NewLocal().Status(t.Context()); !errors.Is(err, errInvalidWSLExe) {
		t.Errorf("Status masked the invalid override: %v", err)
	}
	if _, err := NewLocal().Start(t.Context(), "example", "root", "dockerd"); !errors.Is(err, errInvalidWSLExe) {
		t.Errorf("Start did not report the invalid override: %v", err)
	}
}
