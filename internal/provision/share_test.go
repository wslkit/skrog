package provision_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wslkit/skrog/internal/provision"
)

// shareScripts returns the share and unshare scripts SyncSocketShare ran.
func shareScripts(t *testing.T, records map[string]string) (shared, unshared bool) {
	t.Helper()
	dir := t.TempDir()
	for name, body := range records {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	w := bootedWSL()
	w.socketAlwaysUp = true
	p := &provision.Provisioner{WSL: w, Logger: quietLogger()}
	p.SyncSocketShare(context.Background(), provision.Options{StateDir: dir})
	for _, e := range w.execs {
		j := strings.Join(e, " ")
		if strings.Contains(j, "mount --bind") {
			shared = true
		}
		if strings.Contains(j, "chmod 0660") {
			unshared = true
		}
	}
	return shared, unshared
}

// No integration, or only gated ones: nothing needs the share, so it is
// withdrawn and the engine's socket gets its 0660 back (#656).
func TestShareWithdrawnWithoutARawIntegration(t *testing.T) {
	for name, records := range map[string]map[string]string{
		"none":       nil,
		"only gated": {"integrations.json": `["Ubuntu"]`, "integrations-gated.json": `["Ubuntu"]`},
	} {
		t.Run(name, func(t *testing.T) {
			shared, unshared := shareScripts(t, records)
			if shared || !unshared {
				t.Errorf("shared=%v unshared=%v; want withdrawn", shared, unshared)
			}
		})
	}
}

// A raw integration, including one recorded before transports were, keeps
// the share; so does a record that cannot be read.
func TestShareKeptForARawIntegration(t *testing.T) {
	for name, records := range map[string]map[string]string{
		"raw":        {"integrations.json": `["Ubuntu", "Debian"]`, "integrations-gated.json": `["Ubuntu"]`},
		"legacy":     {"integrations.json": `["Ubuntu"]`},
		"unreadable": {"integrations.json": `{not json`},
	} {
		t.Run(name, func(t *testing.T) {
			shared, unshared := shareScripts(t, records)
			if !shared || unshared {
				t.Errorf("shared=%v unshared=%v; want shared", shared, unshared)
			}
		})
	}
}

// A stopped engine is not booted to change the share (#82); its next start
// decides.
func TestSyncSocketShareLeavesAStoppedEngineAlone(t *testing.T) {
	w := healthyWSL()
	w.setState(provision.DefaultDistro, "Stopped")
	p := &provision.Provisioner{WSL: w, Logger: quietLogger()}
	p.SyncSocketShare(context.Background(), provision.Options{StateDir: t.TempDir()})
	if len(w.execs) != 0 {
		t.Errorf("ran %v against a stopped engine", w.execs)
	}
}
