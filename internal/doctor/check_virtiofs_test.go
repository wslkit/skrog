package doctor

import (
	"strings"
	"testing"
)

func TestCheckVirtiofs(t *testing.T) {
	run := func(transport string) Result {
		t.Helper()
		return checkVirtiofs().Run(Facts{MountTransport: transport})
	}

	// OK, not Warn (#641): on virtiofs a non-root container cannot write
	// files it creates in a bind mount, so 9p is the right default until WSL
	// fixes that. The switch is still described, as an option, with the
	// reason not to take it and all three steps.
	t.Run("9p is OK and names virtiofs as an option, with its catch", func(t *testing.T) {
		r := run("9p")
		if r.Status != OK {
			t.Errorf("status = %v, want OK: recommending virtiofs breaks non-root containers (#641)", r.Status)
		}
		if r.Remedy != "" {
			t.Errorf("nothing to fix on 9p, but got a remedy: %s", r.Remedy)
		}
		joined := strings.Join(r.Detail, "\n")
		for _, want := range []string{"3.3x", "microsoft/WSL#41991", "cannot", "runs as root",
			"wsl.virtiofs true", "wsl-config apply", "wsl --shutdown", "every WSL2 distro"} {
			if !strings.Contains(joined, want) {
				t.Errorf("detail omits %q:\n%s", want, joined)
			}
		}
	})

	t.Run("virtiofs is OK and does not nag", func(t *testing.T) {
		r := run("virtiofs")
		if r.Status != OK {
			t.Errorf("status = %v, want OK", r.Status)
		}
		if r.Remedy != "" {
			t.Errorf("nothing to remedy, but got: %s", r.Remedy)
		}
	})

	// Doctor never boots a stopped distro to answer (#82), so an unmeasured
	// transport must skip rather than guess. Guessing from ~/.wslconfig would
	// be wrong in exactly the cases someone runs doctor about: WSL below 2.9
	// ignores the key silently, and it needs a shutdown to take effect.
	t.Run("unknown skips rather than guessing", func(t *testing.T) {
		r := run("")
		if r.Status != Skip {
			t.Errorf("status = %v, want Skip", r.Status)
		}
	})
}
