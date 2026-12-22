package provision_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wslkit/skrog/internal/integrate"
	"github.com/wslkit/skrog/internal/provision"
)

// dockerd starts containers with a restart policy as it comes up, so a gated
// distro's files must be back before it is launched, and the guard for one
// that is not must run in the launch itself.
func TestDistroMountsAreRestoredBeforeDockerd(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "integrations-gated.json"), []byte(`["Ubuntu"]`), 0o644); err != nil {
		t.Fatal(err)
	}
	w := bootedWSL()
	p := &provision.Provisioner{WSL: w, Logger: quietLogger()}
	if err := p.StartEngine(context.Background(), provision.Options{StateDir: dir, StartTimeout: 5 * time.Second}); err != nil {
		t.Fatal(err)
	}
	scan, launch := -1, -1
	for i, e := range w.order {
		switch {
		case strings.HasPrefix(e, "start: ") && strings.Contains(e, "dockerd >>"):
			launch = i
			if g := strings.Index(e, integrate.GuardScript); g < 0 || g > strings.Index(e, "dockerd >>") {
				t.Errorf("the guard does not run before dockerd: %s", e)
			}
		case strings.HasPrefix(e, "exec: ") && strings.Contains(e, "hostconfig.json"):
			scan = i
		}
	}
	if scan < 0 || launch < scan {
		t.Errorf("scan at %d, launch at %d; want the scan first", scan, launch)
	}
}
