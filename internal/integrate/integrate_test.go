package integrate

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/wslkit/skrog/internal/wsl"
)

// fakeWSL records Execs and serves a fixed distro list.
type fakeWSL struct {
	wsl.WSL // panic on anything not overridden

	mu      sync.Mutex
	distros []wsl.Distro
	execs   [][]string
	execErr error
	// out answers an exec by its first argument; failOn fails one.
	out    map[string]string
	failOn string
}

func (f *fakeWSL) List(context.Context) ([]wsl.Distro, error) {
	return f.distros, nil
}

func (f *fakeWSL) Exec(_ context.Context, distro, user string, args ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.execs = append(f.execs, append([]string{distro, user}, args...))
	if f.failOn != "" && args[0] == f.failOn {
		return "", errors.New("exit status 1")
	}
	return f.out[args[0]], f.execErr
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func manager(t *testing.T, distros ...string) (*Manager, *fakeWSL) {
	t.Helper()
	f := &fakeWSL{}
	for _, d := range distros {
		f.distros = append(f.distros, wsl.Distro{Name: d, Version: 2})
	}
	return &Manager{WSL: f, StateDir: t.TempDir(), Logger: quiet()}, f
}

func TestIntegrateWritesProfileAndRecords(t *testing.T) {
	m, f := manager(t, "Ubuntu", "skrog-engine")

	if err := m.Integrate(context.Background(), "Ubuntu", "skrog-engine",
		"/mnt/wsl/skrog-engine/docker.sock"); err != nil {
		t.Fatalf("Integrate: %v", err)
	}

	// The profile, then clearing any relay a gated integration left.
	if len(f.execs) != 2 {
		t.Fatalf("%d execs, want 2", len(f.execs))
	}
	joined := strings.Join(f.execs[0], " ")
	if f.execs[0][0] != "Ubuntu" || f.execs[0][1] != "root" {
		t.Errorf("exec targeted %s as %s", f.execs[0][0], f.execs[0][1])
	}
	if !strings.Contains(joined, ProfilePath) {
		t.Errorf("exec does not write %s: %s", ProfilePath, joined)
	}
	// The export travels as a positional parameter, not spliced into the
	// script — and names the socket.
	if !strings.Contains(joined, `DOCKER_HOST="unix:///mnt/wsl/skrog-engine/docker.sock"`) {
		t.Errorf("profile content missing the DOCKER_HOST export: %s", joined)
	}

	got, err := m.List()
	if err != nil || len(got) != 1 || got[0] != "Ubuntu" {
		t.Errorf("List = %v, %v; want [Ubuntu]", got, err)
	}
}

func TestIntegrateRefusesEngineDistro(t *testing.T) {
	m, f := manager(t, "skrog-engine")
	if err := m.Integrate(context.Background(), "skrog-engine", "skrog-engine", "/s"); err == nil {
		t.Fatal("integrated the engine distro into itself")
	}
	if len(f.execs) != 0 {
		t.Error("a refused integrate still ran commands")
	}
}

func TestIntegrateRefusesUnknownDistro(t *testing.T) {
	m, _ := manager(t, "Ubuntu")
	err := m.Integrate(context.Background(), "Debain", "skrog-engine", "/s")
	if err == nil {
		t.Fatal("integrated a distro that does not exist")
	}
	// The error should help with the typo.
	if !strings.Contains(err.Error(), "Ubuntu") {
		t.Errorf("error does not list existing distros: %v", err)
	}
}

func TestRemoveUnwiresAndUnrecords(t *testing.T) {
	m, f := manager(t, "Ubuntu", "skrog-engine")
	if err := m.Integrate(context.Background(), "Ubuntu", "skrog-engine", "/s"); err != nil {
		t.Fatal(err)
	}
	if err := m.Remove(context.Background(), "Ubuntu"); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	last := strings.Join(f.execs[len(f.execs)-1], " ")
	if !strings.Contains(last, "rm -f "+ProfilePath) {
		t.Errorf("remove did not delete the profile script: %s", last)
	}
	if got, _ := m.List(); len(got) != 0 {
		t.Errorf("List after Remove = %v, want empty", got)
	}
}

func TestRemoveVanishedDistroUnrecords(t *testing.T) {
	// The distro was integrated and later deleted by the user; uninstall must
	// still come clean instead of failing on it.
	m, f := manager(t, "Ubuntu", "skrog-engine")
	if err := m.Integrate(context.Background(), "Ubuntu", "skrog-engine", "/s"); err != nil {
		t.Fatal(err)
	}
	f.distros = f.distros[1:] // Ubuntu is gone

	if err := m.Remove(context.Background(), "Ubuntu"); err != nil {
		t.Fatalf("Remove of vanished distro: %v", err)
	}
	if got, _ := m.List(); len(got) != 0 {
		t.Errorf("List = %v, want empty", got)
	}
}

func TestRemoveAllBestEffort(t *testing.T) {
	m, f := manager(t, "Ubuntu", "Debian", "skrog-engine")
	m.Integrate(context.Background(), "Ubuntu", "skrog-engine", "/s")
	m.Integrate(context.Background(), "Debian", "skrog-engine", "/s")

	f.execErr = errors.New("distro broken")
	m.RemoveAll(context.Background()) // must not panic or stop at the first failure

	f.execErr = nil
	m.RemoveAll(context.Background())
	if got, _ := m.List(); len(got) != 0 {
		t.Errorf("List after RemoveAll = %v, want empty", got)
	}
}

func gatedRelay() Relay {
	return Relay{Binary: `C:\Skrog\skrog-relay`, Exe: `C:\Skrog\skrog.exe`, StateDir: `C:\Users\me's\Skrog`}
}

func TestIntegrateGatedChecksBeforeWiring(t *testing.T) {
	m, f := manager(t, "Ubuntu", "skrog-engine")
	f.out = map[string]string{"wslpath": "/mnt/c/Skrog/skrog.exe\n"}

	if err := m.IntegrateGated(context.Background(), "Ubuntu", "skrog-engine", gatedRelay()); err != nil {
		t.Fatalf("IntegrateGated: %v", err)
	}
	// install (root), relay runs (user), path, interop (user), profile (root)
	if len(f.execs) != 5 {
		t.Fatalf("%d execs, want 5: %v", len(f.execs), f.execs)
	}
	if f.execs[0][1] != "root" || !strings.Contains(strings.Join(f.execs[0], " "), `C:\Skrog\skrog-relay`) {
		t.Errorf("install step = %v", f.execs[0])
	}
	for i, want := range []string{RelayPath, "wslpath", "/mnt/c/Skrog/skrog.exe"} {
		e := f.execs[i+1]
		if e[1] != "" || e[2] != want {
			t.Errorf("check %d ran %v as %q; want %s as the default user", i, e[2:], e[1], want)
		}
	}
	profile := f.execs[4][len(f.execs[4])-1]
	for _, want := range []string{
		RelayPath + ` -socket "$_skrog_dir/skrog-docker.sock" -- '/mnt/c/Skrog/skrog.exe' pipe-relay`,
		`--state-dir 'C:\Users\me'\''s\Skrog'`, // quoted, apostrophe and all
		`export DOCKER_HOST="unix://$_skrog_dir/skrog-docker.sock"`,
		`[ -O "$_skrog_dir" ]`,
	} {
		if !strings.Contains(profile, want) {
			t.Errorf("profile lacks %q:\n%s", want, profile)
		}
	}
	if got, _ := m.List(); len(got) != 1 {
		t.Errorf("List = %v", got)
	}
}

// With interop off the relay could never reach Windows: refuse before the
// profile script exists, and say what to do.
func TestIntegrateGatedInteropOffWritesNothing(t *testing.T) {
	m, f := manager(t, "Ubuntu", "skrog-engine")
	f.out = map[string]string{"wslpath": "/mnt/c/Skrog/skrog.exe"}
	f.failOn = "/mnt/c/Skrog/skrog.exe"

	err := m.IntegrateGated(context.Background(), "Ubuntu", "skrog-engine", gatedRelay())
	if err == nil || !strings.Contains(err.Error(), "interop") || !strings.Contains(err.Error(), "--raw-socket") {
		t.Fatalf("err = %v; want the interop reason and the --raw-socket way out", err)
	}
	for _, e := range f.execs {
		if strings.Contains(strings.Join(e, " "), ProfilePath) {
			t.Errorf("profile written despite the failed check: %v", e)
		}
	}
	if got, _ := m.List(); len(got) != 0 {
		t.Errorf("recorded despite failing: %v", got)
	}
}

func TestIntegrateGatedWrongArchitecture(t *testing.T) {
	m, f := manager(t, "Ubuntu", "skrog-engine")
	f.failOn = RelayPath
	err := m.IntegrateGated(context.Background(), "Ubuntu", "skrog-engine", gatedRelay())
	if err == nil || !strings.Contains(err.Error(), "architecture") {
		t.Fatalf("err = %v", err)
	}
}

func TestRawProfileSaysItSkipsTheGate(t *testing.T) {
	m, f := manager(t, "Ubuntu", "skrog-engine")
	if err := m.Integrate(context.Background(), "Ubuntu", "skrog-engine", "/s"); err != nil {
		t.Fatal(err)
	}
	if p := strings.Join(f.execs[0], " "); !strings.Contains(p, "--raw-socket") || !strings.Contains(p, "do not apply") {
		t.Errorf("raw profile does not say what it skips: %s", p)
	}
}

// Remove must also stop and delete the relay, whichever transport was used.
func TestRemoveStopsAndDeletesTheRelay(t *testing.T) {
	m, f := manager(t, "Ubuntu", "skrog-engine")
	if err := m.Remove(context.Background(), "Ubuntu"); err != nil {
		t.Fatal(err)
	}
	last := strings.Join(f.execs[len(f.execs)-1], " ")
	for _, want := range []string{"kill", RelayPath, "rm -rf " + RelayDir} {
		if !strings.Contains(last, want) {
			t.Errorf("remove script lacks %q: %s", want, last)
		}
	}
}

// Idle accounting probes the engine socket only for raw integrations; a
// record written before the relay existed has no gated list and is raw.
func TestRawCountSeparatesTransports(t *testing.T) {
	m, f := manager(t, "Ubuntu", "Debian", "skrog-engine")
	f.out = map[string]string{"wslpath": "/mnt/c/Skrog/skrog.exe"}
	ctx := context.Background()
	if n, _ := m.RawCount(); n != 0 {
		t.Fatalf("empty RawCount = %d", n)
	}
	if err := m.IntegrateGated(ctx, "Ubuntu", "skrog-engine", gatedRelay()); err != nil {
		t.Fatal(err)
	}
	if n, _ := m.RawCount(); n != 0 || !m.Gated("Ubuntu") {
		t.Errorf("after gated: RawCount %d, Gated %v", n, m.Gated("Ubuntu"))
	}
	if err := m.Integrate(ctx, "Debian", "skrog-engine", "/s"); err != nil {
		t.Fatal(err)
	}
	if n, _ := m.RawCount(); n != 1 {
		t.Errorf("after one raw: RawCount %d", n)
	}
	// Re-wiring Ubuntu raw moves it across.
	if err := m.Integrate(ctx, "Ubuntu", "skrog-engine", "/s"); err != nil {
		t.Fatal(err)
	}
	if n, _ := m.RawCount(); n != 2 || m.Gated("Ubuntu") {
		t.Errorf("after rewiring raw: RawCount %d, Gated %v", n, m.Gated("Ubuntu"))
	}
	m.Remove(ctx, "Ubuntu")
	m.Remove(ctx, "Debian")
	if n, _ := m.RawCount(); n != 0 {
		t.Errorf("after removing all: RawCount %d", n)
	}
}

// Switching a gated distro to --raw-socket must not leave the relay behind.
func TestRawIntegrateStopsAGatedRelay(t *testing.T) {
	m, f := manager(t, "Ubuntu", "skrog-engine")
	if err := m.Integrate(context.Background(), "Ubuntu", "skrog-engine", "/s"); err != nil {
		t.Fatal(err)
	}
	last := strings.Join(f.execs[len(f.execs)-1], " ")
	if !strings.Contains(last, "kill") || !strings.Contains(last, "rm -rf "+RelayDir) {
		t.Errorf("raw integrate did not stop and delete the relay: %s", last)
	}
}
