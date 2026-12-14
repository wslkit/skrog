package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wslkit/skrog/internal/policy"
)

// withMachine replaces the machine layer for one test.
func withMachine(t *testing.T, l policy.ConfigLayer) {
	t.Helper()
	oldSrc, oldPath, oldReg := machineSource, machinePath, registryStamp
	machineSource = func() (policy.ConfigLayer, error) { return l, nil }
	machinePath = func() string { return `C:\ProgramData\skrog\policy.yaml` }
	registryStamp = func() string { return "" }
	t.Cleanup(func() { machineSource, machinePath, registryStamp = oldSrc, oldPath, oldReg })
}

func TestMachineLayerPrecedence(t *testing.T) {
	dir := t.TempDir()
	withMachine(t, policy.ConfigLayer{
		Defaults: map[string]string{KeyIdleTimeout: "20m", KeyPruneEvery: "24h"},
		Locked:   map[string]string{KeyPublishScope: "loopback", KeyVerifySignature: "on"},
	})
	// The user sets one machine-defaulted key and one locked key; the second
	// was written before the lock, straight into the file.
	if err := Set(dir, KeyPruneEvery, "48h"); err != nil {
		t.Fatal(err)
	}
	raw, _ := loadUser(dir)
	raw[KeyPublishScope] = "lan"
	writeRaw(t, dir, raw)

	for key, want := range map[string]string{
		KeyIdleTimeout:     "20m0s",    // machine default, user unset
		KeyPruneEvery:      "48h0m0s",  // user beats a machine default
		KeyPublishScope:    "loopback", // lock beats the user
		KeyVerifySignature: "on",       // lock beats the built-in default
		KeyAudit:           "off",      // untouched: the built-in default
	} {
		if got, err := Get(dir, key); err != nil || got != want {
			t.Errorf("Get(%s) = %q, %v; want %q", key, got, err, want)
		}
	}
	c, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if c.IdleTimeout != 20*time.Minute || c.PublishScope != PublishScopeLoopback || !c.VerifySignature {
		t.Errorf("Load = %+v", c)
	}

	o, err := Origins(dir)
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]Origin{
		KeyIdleTimeout:     OriginMachineDefault,
		KeyPruneEvery:      OriginUser,
		KeyPublishScope:    OriginLocked,
		KeyVerifySignature: OriginLocked,
		KeyAudit:           OriginBuiltin,
	} {
		if o[key] != want {
			t.Errorf("origin of %s = %q, want %q", key, o[key], want)
		}
	}

	// The user's own value for a locked key is kept, not deleted: lifting
	// the lock gives it back.
	if raw, _ := loadUser(dir); raw[KeyPublishScope] != "lan" {
		t.Errorf("the user's stored value was lost: %v", raw)
	}
	withMachine(t, policy.ConfigLayer{})
	if got, _ := Get(dir, KeyPublishScope); got != "lan" {
		t.Errorf("after lifting the lock, publish-scope = %q, want the user's lan", got)
	}
}

func TestSetRefusesALockedKey(t *testing.T) {
	dir := t.TempDir()
	withMachine(t, policy.ConfigLayer{Locked: map[string]string{KeyPublishScope: "loopback", KeyAudit: "on"}})

	err := Set(dir, KeyPublishScope, "lan")
	if !errors.Is(err, ErrLocked) {
		t.Fatalf("Set on a locked key = %v, want ErrLocked", err)
	}
	if !strings.Contains(err.Error(), `policy.yaml`) || !strings.Contains(err.Error(), `"loopback"`) {
		t.Errorf("the refusal should name the file and the locked value: %v", err)
	}
	// The same value, however it is spelled, is not a change.
	if err := Set(dir, KeyAudit, "ON"); err != nil {
		t.Errorf("setting a locked key to its locked value: %v", err)
	}
	// And an unlocked key is unaffected.
	if err := Set(dir, KeyIdleTimeout, "1h"); err != nil {
		t.Errorf("unlocked key: %v", err)
	}
}

func TestMachineLayerRefusesBadEntries(t *testing.T) {
	for name, l := range map[string]policy.ConfigLayer{
		"unknown key":   {Locked: map[string]string{"idle-timout": "5m"}},
		"bad value":     {Defaults: map[string]string{KeyIdleTimeout: "soon"}},
		"autostart":     {Locked: map[string]string{KeyAutostart: "on"}},
		"in both lists": {Defaults: map[string]string{KeyAudit: "on"}, Locked: map[string]string{KeyAudit: "on"}},
	} {
		t.Run(name, func(t *testing.T) {
			withMachine(t, l)
			if _, err := MachineLayer(); err == nil {
				t.Fatal("accepted")
			}
			// And everything that reads settings says so, rather than
			// running with the machine layer quietly missing.
			if _, err := Load(t.TempDir()); err == nil {
				t.Error("Load ignored a broken machine layer")
			}
		})
	}
}

// A machine layer with no user file at all still applies, and a change to the
// machine file reaches a running watcher.
func TestWatcherFollowsTheMachineFile(t *testing.T) {
	dir := t.TempDir()
	mfile := filepath.Join(t.TempDir(), "policy.yaml")
	if err := os.WriteFile(mfile, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	layer := policy.ConfigLayer{Locked: map[string]string{KeyAudit: "on"}}
	oldSrc, oldPath, oldReg := machineSource, machinePath, registryStamp
	machineSource = func() (policy.ConfigLayer, error) { return layer, nil }
	machinePath = func() string { return mfile }
	registryStamp = func() string { return "" }
	t.Cleanup(func() { machineSource, machinePath, registryStamp = oldSrc, oldPath, oldReg })

	w := NewWatcher(dir)
	if !w.Config().Audit {
		t.Fatal("a machine lock with no user config.json did not apply")
	}

	layer = policy.ConfigLayer{}
	// A different size is a different stamp, whatever the clock resolution.
	if err := os.WriteFile(mfile, []byte("xy"), 0o644); err != nil {
		t.Fatal(err)
	}
	if w.Config().Audit {
		t.Error("the watcher kept the lock after the machine file changed")
	}
}

func writeRaw(t *testing.T, dir string, raw map[string]string) {
	t.Helper()
	var b strings.Builder
	b.WriteString("{")
	first := true
	for k, v := range raw {
		if !first {
			b.WriteString(",")
		}
		first = false
		b.WriteString(`"` + k + `":"` + v + `"`)
	}
	b.WriteString("}")
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}
