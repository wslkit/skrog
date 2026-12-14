package main

import (
	"os"
	"path/filepath"
	"testing"

	tgt "github.com/wslkit/skrog/internal/target"
)

// newNamedEngineDir lays out what a named engine's directory holds once its
// distro is gone: settings and logs that are the engine's, and, when
// withUserData, the snapshots and audit log that are the user's.
func newNamedEngineDir(t *testing.T, base, name string, withUserData bool) string {
	t.Helper()
	dir := tgt.For(base, name).StateDir
	files := map[string]string{
		"config.json":    "{}",
		"supervisor.log": "log",
		"desired-state":  "running",
	}
	if withUserData {
		files[filepath.Join("snapshots", "before-upgrade.tar")] = "tar"
		files["audit.log"] = "record"
	}
	for rel, body := range files {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// Removing a named engine used to delete its snapshots and audit log with
// the rest of its directory, although uninstall's help says both are kept
// unless --purge, and `skrog uninstall` removes named engines this way too.
func TestRemovingANamedEngineKeepsItsSnapshotsAndAuditLog(t *testing.T) {
	base := t.TempDir()
	dir := newNamedEngineDir(t, base, "proj-a", true)

	keptAt, err := removeEngineDir(base, "proj-a", false)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(base, tgt.KeptEnginesDir, "proj-a")
	if keptAt != want {
		t.Fatalf("kept at %q, want %q", keptAt, want)
	}
	for _, rel := range []string{filepath.Join("snapshots", "before-upgrade.tar"), "audit.log"} {
		if _, err := os.Stat(filepath.Join(keptAt, rel)); err != nil {
			t.Errorf("%s was not kept: %v", rel, err)
		}
	}
	if _, err := os.Stat(filepath.Join(keptAt, "config.json")); !os.IsNotExist(err) {
		t.Errorf("the engine's settings were kept too: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the engine's directory is still there: %v", err)
	}
	if names, _ := tgt.List(base); len(names) != 0 {
		t.Errorf("a removed engine is still listed: %v", names)
	}
}

func TestRemovingANamedEngineTwiceKeepsBothCopies(t *testing.T) {
	base := t.TempDir()
	newNamedEngineDir(t, base, "proj-a", true)
	first, err := removeEngineDir(base, "proj-a", false)
	if err != nil {
		t.Fatal(err)
	}
	newNamedEngineDir(t, base, "proj-a", true)
	second, err := removeEngineDir(base, "proj-a", false)
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatalf("the second removal reused %s", first)
	}
	for _, d := range []string{first, second} {
		if _, err := os.Stat(filepath.Join(d, "audit.log")); err != nil {
			t.Errorf("%s lost its audit log: %v", d, err)
		}
	}
}

func TestPurgingANamedEngineDeletesEverything(t *testing.T) {
	base := t.TempDir()
	dir := newNamedEngineDir(t, base, "proj-a", true)

	keptAt, err := removeEngineDir(base, "proj-a", true)
	if err != nil || keptAt != "" {
		t.Fatalf("keptAt %q, err %v; want nothing kept", keptAt, err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the engine's directory survived --purge: %v", err)
	}
	if _, err := os.Stat(filepath.Join(base, tgt.KeptEnginesDir)); !os.IsNotExist(err) {
		t.Errorf("--purge created a kept directory: %v", err)
	}
}

func TestRemovingANamedEngineWithNothingToKeepLeavesNothing(t *testing.T) {
	base := t.TempDir()
	dir := newNamedEngineDir(t, base, "proj-a", false)

	keptAt, err := removeEngineDir(base, "proj-a", false)
	if err != nil || keptAt != "" {
		t.Fatalf("keptAt %q, err %v; want nothing kept", keptAt, err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the engine's directory is still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(base, tgt.KeptEnginesDir)); !os.IsNotExist(err) {
		t.Errorf("a kept directory appeared with nothing in it: %v", err)
	}
}
