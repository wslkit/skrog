package integrate

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func restoreExecs(f *fakeWSL) (distros []string) {
	for _, e := range f.execs {
		if strings.Contains(strings.Join(e, " "), "mount --bind / ") {
			distros = append(distros, e[0])
		}
	}
	return distros
}

// Only a distro that is gated AND used is booted: the engine start must not
// wake every distro, nor bind one the user has unwired.
func TestRestoreBindsOnlyGatedDistrosInUse(t *testing.T) {
	for name, c := range map[string]struct {
		used string
		want string
	}{
		"used":              {MountRoot("Ubuntu") + "\n", "Ubuntu"},
		"not used":          {"", ""},
		"used, not gated":   {MountRoot("Debian") + "\n", ""},
		"one of each":       {MountRoot("Debian") + "\n" + MountRoot("Ubuntu") + "\n", "Ubuntu"},
		"not a mount point": {"/elsewhere/Ubuntu\n", ""},
	} {
		t.Run(name, func(t *testing.T) {
			mt, f, _ := gatedUbuntu(t)
			f.out = map[string]string{"sh": c.used}
			mt.Restore(context.Background(), "skrog-engine")
			if got := strings.Join(restoreExecs(f), " "); got != c.want {
				t.Errorf("bound %q, want %q", got, c.want)
			}
			if f.execs[0][0] != "skrog-engine" {
				t.Errorf("asked %s which roots are used", f.execs[0][0])
			}
		})
	}
}

// An install with no gated distro pays nothing at an engine start.
func TestRestoreWithoutAGatedDistroRunsNothing(t *testing.T) {
	m, f := manager(t, "Ubuntu", "skrog-engine")
	(&Mounts{Manager: m}).Restore(context.Background(), "skrog-engine")
	if len(f.execs) != 0 {
		t.Errorf("ran %v", f.execs)
	}
}

// The scripts themselves, against a scratch tree instead of the real paths.
func TestGuardScriptBlocksUnmountedRootsInUse(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	dir := filepath.ToSlash(t.TempDir())
	write := func(p, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mounts, docker := dir+"/m", dir+"/docker"
	write(docker+"/containers/a/hostconfig.json", `{"Binds":["`+mounts+`/Ubuntu-24.04/home/me:/t","/mnt/c/x:/x"]}`)
	write(docker+"/containers/b/hostconfig.json", `{"Binds":null}`)
	write(docker+"/volumes/v/opts.json", `{"MountType":"none","MountOpts":"bind","MountDevice":"`+mounts+`/Debian/srv"}`)
	write(docker+"/volumes/w/opts.json", `{"MountDevice":"`+mounts+`/Full/srv"}`)
	write(mounts+"/Full/keep", "data")
	if err := os.Mkdir(mounts+"/Debian", 0o755); err != nil { // left empty by an earlier bind
		t.Fatal(err)
	}

	script := strings.NewReplacer(MountsDir, mounts, "/var/lib/docker", docker).Replace(GuardScript)
	if out, err := exec.Command(sh, "-c", script+"; echo launched").CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "launched" {
		t.Fatalf("guard: %v\n%s", err, out)
	}
	for _, d := range []string{"Ubuntu-24.04", "Debian"} {
		if fi, err := os.Stat(mounts + "/" + d); err != nil || !fi.Mode().IsRegular() {
			t.Errorf("%s is not blocked by a file: %v", d, err)
		}
	}
	if b, _ := os.ReadFile(mounts + "/Full/keep"); string(b) != "data" {
		t.Error("a directory with contents was touched")
	}
	if es, _ := os.ReadDir(mounts); len(es) != 3 {
		t.Errorf("mounts dir holds %v", es)
	}
}
