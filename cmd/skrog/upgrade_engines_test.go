package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tgt "github.com/wslkit/skrog/internal/target"
)

// upgrade --apply must restart every engine's supervisor, not just the one it
// was pointed at: a named engine's runs skrog.exe too.
func TestEngineStateDirsListsTheDefaultThenEachNamedEngine(t *testing.T) {
	base := t.TempDir()
	for _, n := range []string{"web", "api"} {
		if err := os.MkdirAll(tgt.For(base, n).StateDir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{base, tgt.For(base, "api").StateDir, tgt.For(base, "web").StateDir}

	for _, from := range []string{base, tgt.For(base, "web").StateDir} {
		got := engineStateDirs(from)
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("from %s:\n got %v\nwant %v", from, got, want)
		}
	}
}

func TestEngineStateDirsWithNoNamedEngines(t *testing.T) {
	base := t.TempDir()
	if got := engineStateDirs(base); len(got) != 1 || got[0] != base {
		t.Errorf("got %v, want just %s", got, base)
	}
}

// The commands a failure suggests must reach the engine that failed.
func TestStateDirFlagNamesOnlyNamedEngines(t *testing.T) {
	base := t.TempDir()
	if f := stateDirFlag(base); f != "" {
		t.Errorf("default engine got %q, want none", f)
	}
	dir := filepath.Join(base, tgt.EnginesDir, "web")
	if f := stateDirFlag(dir); !strings.Contains(f, "--state-dir") || !strings.Contains(f, "web") {
		t.Errorf("named engine got %q", f)
	}
}
