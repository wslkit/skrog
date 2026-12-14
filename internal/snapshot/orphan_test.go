package snapshot

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// A snapshot whose sidecar write fails must not leave the tarball behind.
//
// Exists() keys on the sidecar, so the archive was invisible to List and
// Delete refused with "no such snapshot" before ever reaching it: a file the
// size of the whole engine with no CLI way to remove it. The usual way to get
// there is the volume filling up during the export, which is a common reason
// to be snapshotting a nearly-full disk in the first place (#246).
func TestSaveDiscardsTheArchiveWhenTheSidecarCannotBeWritten(t *testing.T) {
	w := &fakeWSL{}
	m := newManager(t, w)

	// Make the sidecar unwritable by putting a directory where it goes.
	if err := os.MkdirAll(filepath.Join(m.StateDir, "snapshots", "golden.json"), 0o755); err != nil {
		t.Fatal(err)
	}

	_, err := m.Save(context.Background(), "golden", "")
	if err == nil {
		t.Fatal("Save reported success despite the sidecar write failing")
	}
	tar := m.ArchivePath("golden")
	if _, statErr := os.Stat(tar); statErr == nil {
		t.Errorf("the archive was left behind at %s, invisible to list and undeletable", tar)
	} else if !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("unexpected error checking the archive: %v", statErr)
	}
}

// And an archive orphaned by a version that shipped before the fix must be
// removable, rather than answered with "no such snapshot".
func TestDeleteRemovesAnArchiveWhoseSidecarIsMissing(t *testing.T) {
	m := newManager(t, &fakeWSL{})
	dir := filepath.Join(m.StateDir, "snapshots")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	orphan := filepath.Join(dir, "stale.tar")
	if err := os.WriteFile(orphan, []byte("many gigabytes, pretend"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := m.Delete("stale"); err != nil {
		t.Fatalf("Delete refused an orphaned archive: %v", err)
	}
	if _, err := os.Stat(orphan); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the orphaned archive is still there: %v", err)
	}

	// A name with neither file is still an error, not a silent success.
	if err := m.Delete("never-existed"); err == nil {
		t.Error("Delete accepted a snapshot that does not exist at all")
	}
}

// Saving over an existing snapshot whose new sidecar cannot be written must
// leave the old snapshot whole. The old archive used to be replaced before
// the sidecar was written, so the failure lost both, and the old sidecar
// then described an archive that was gone.
func TestFailedOverwriteKeepsThePreviousSnapshot(t *testing.T) {
	w := &fakeWSL{content: []byte("the first export")}
	m := newManager(t, w)
	first, err := m.Save(context.Background(), "golden", "")
	if err != nil {
		t.Fatal(err)
	}

	// Block the new sidecar: a directory where its temp file goes.
	tmp := filepath.Join(m.StateDir, "snapshots", "golden.json.tmp")
	if err := os.MkdirAll(filepath.Join(tmp, "blocker"), 0o755); err != nil {
		t.Fatal(err)
	}
	w.content = []byte("the second export, which will not be recorded")
	if _, err := m.Save(context.Background(), "golden", ""); err == nil {
		t.Fatal("Save reported success despite the sidecar write failing")
	}

	got, err := m.Get("golden")
	if err != nil || got.SHA256 != first.SHA256 {
		t.Fatalf("the previous record changed: %+v, %v", got, err)
	}
	b, err := os.ReadFile(m.ArchivePath("golden"))
	if err != nil || string(b) != "the first export" {
		t.Fatalf("the previous archive is gone or replaced: %q, %v", b, err)
	}
	if _, err := os.Stat(m.ArchivePath("golden") + ".prev"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the set-aside copy was left behind: %v", err)
	}
}

func TestSuccessfulOverwriteLeavesNoSetAsideCopy(t *testing.T) {
	w := &fakeWSL{content: []byte("one")}
	m := newManager(t, w)
	if _, err := m.Save(context.Background(), "golden", ""); err != nil {
		t.Fatal(err)
	}
	w.content = []byte("two")
	if _, err := m.Save(context.Background(), "golden", ""); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(m.ArchivePath("golden")); string(b) != "two" {
		t.Errorf("archive = %q, want the new export", b)
	}
	if _, err := os.Stat(m.ArchivePath("golden") + ".prev"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the set-aside copy was left behind: %v", err)
	}
}

// A save that died with the previous archive set aside is repaired by the
// next save of that name, before it exports anything.
func TestASetAsideArchiveIsPutBack(t *testing.T) {
	w := &fakeWSL{content: []byte("original")}
	m := newManager(t, w)
	if _, err := m.Save(context.Background(), "golden", ""); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(m.ArchivePath("golden"), m.ArchivePath("golden")+".prev"); err != nil {
		t.Fatal(err)
	}
	// Block this save's sidecar so it fails, and check the original survived.
	if err := os.MkdirAll(filepath.Join(m.StateDir, "snapshots", "golden.json.tmp", "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	w.content = []byte("new")
	m.Save(context.Background(), "golden", "")
	if b, _ := os.ReadFile(m.ArchivePath("golden")); string(b) != "original" {
		t.Errorf("archive = %q, want the set-aside original back", b)
	}
}
