package provision

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Every name the code joins onto a state dir must be classified, or uninstall
// leaves it behind as "unknown" -- the #577 leftover list growing back one
// feature at a time. This scans the source rather than trusting a list.
func TestEveryStateFileIsClassified(t *testing.T) {
	joinRe := regexp.MustCompile(`Join\(\s*[\w.]*[sS]tate[dD]ir(?:\(\))?\s*,\s*"([^"]+)"`)
	// Written through a named constant or a helper the pattern cannot see.
	indirect := []string{
		"policy.yaml",            // policy.FileName
		"image-provenance.jsonl", // provenance.FileName
		"supervisor.lock",        // supervise.lockPath
		"engines",                // target.EnginesDir
		"integrations.json",      // integrate.Manager
		"manifest.json",          // Provisioner.manifestPath
		"distro",                 // Options.DataDir default
		"rootfs",                 // rootfs cache dir
		"snapshots", "profiles", "active-profile", "remotes", "last-prune",
	}
	found := map[string]string{}
	for _, root := range []string{"../../internal", "../../cmd"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, m := range joinRe.FindAllStringSubmatch(string(b), -1) {
				found[m[1]] = path
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(found) < 10 {
		t.Fatalf("found only %d state-dir names; the scan pattern has stopped matching", len(found))
	}
	for _, n := range indirect {
		found[n] = "(indirect)"
	}
	for name, where := range found {
		if _, ok := stateEntryClass(name); !ok {
			t.Errorf("%q (written in %s) is not in stateEntries: uninstall would leave it behind", name, where)
		}
	}
}

func TestStateEntryClassSeesThroughSuffixes(t *testing.T) {
	for name, want := range map[string]stateClass{
		"supervisor-stats.json.tmp": stateRemove, // #577's leftover
		"manifest.json.tmp":         stateRemove,
		"supervisor.log.3":          stateRemove,
		"audit.log.1":               stateUserData,
		"rootfs":                    stateCache,
	} {
		if got, ok := stateEntryClass(name); !ok || got != want {
			t.Errorf("stateEntryClass(%q) = %v, %v; want %v", name, got, ok, want)
		}
	}
	for _, name := range []string{"notes.txt", "my-backup", ".tmp", "audit"} {
		if _, ok := stateEntryClass(name); ok {
			t.Errorf("%q should be unknown", name)
		}
	}
}

func writeState(t *testing.T, dir string, names ...string) {
	t.Helper()
	for _, n := range names {
		p := filepath.Join(dir, filepath.FromSlash(n))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// #577's own leftover list, plus the user's data beside it.
var issue577 = []string{
	"agent-secret", "config.json", "desired-state", "engine-staging/x", "engine-state",
	"image-provenance.jsonl", "rootfs/skrog-rootfs-29.10.0-1-amd64.tar.gz", "start-request",
	"supervisor-stats.json", "supervisor-stats.json.tmp", "supervisor.log", "supervisor.log.1",
	"tls/server-key.pem",
}

func TestRemoveStateKeepsUserDataByDefault(t *testing.T) {
	dir := t.TempDir()
	writeState(t, dir, issue577...)
	writeState(t, dir, "snapshots/web.tar", "audit.log", "audit.log.1", "bin/docker.exe", "notes.txt")

	res, err := RemoveState(dir, false, false)
	if err != nil {
		t.Fatal(err)
	}
	left, _ := os.ReadDir(dir)
	var names []string
	for _, e := range left {
		names = append(names, e.Name())
	}
	want := "audit.log audit.log.1 bin notes.txt snapshots"
	if got := strings.Join(names, " "); got != want {
		t.Errorf("left %q, want %q", got, want)
	}
	if strings.Join(res.Unknown, " ") != "notes.txt" {
		t.Errorf("Unknown = %v", res.Unknown)
	}
	if strings.Join(res.Kept, " ") != "audit.log audit.log.1 bin snapshots" {
		t.Errorf("Kept = %v", res.Kept)
	}
	if res.DirRemoved {
		t.Error("the state dir was removed with user data in it")
	}
}

func TestRemoveStateKeepCache(t *testing.T) {
	dir := t.TempDir()
	writeState(t, dir, issue577...)
	res, err := RemoveState(dir, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "rootfs", "skrog-rootfs-29.10.0-1-amd64.tar.gz")); err != nil {
		t.Errorf("--keep-cache lost the tarball: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "agent-secret")); !os.IsNotExist(err) {
		t.Error("agent-secret survived")
	}
	if strings.Join(res.Kept, " ") != "rootfs" {
		t.Errorf("Kept = %v", res.Kept)
	}
}

func TestRemoveStatePurgeEmptiesAndRemovesTheDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	writeState(t, dir, issue577...)
	writeState(t, dir, "snapshots/web.tar", "audit.log", "bin/docker.exe")
	res, err := RemoveState(dir, false, true)
	if err != nil {
		t.Fatal(err)
	}
	if !res.DirRemoved {
		t.Error("an emptied state dir should be removed")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("state dir still there: %v", err)
	}
}

func TestRemoveStateMissingDirIsFine(t *testing.T) {
	if _, err := RemoveState(filepath.Join(t.TempDir(), "never"), false, false); err != nil {
		t.Errorf("missing state dir: %v", err)
	}
}
