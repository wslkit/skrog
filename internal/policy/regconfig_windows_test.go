//go:build windows

package policy

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows/registry"
)

// scratchRegistry points the registry layer at a throwaway key under HKCU,
// since HKLM needs elevation, and removes it afterwards.
func scratchRegistry(t *testing.T) string {
	t.Helper()
	base := fmt.Sprintf(`Software\SkrogTest\policy-%d`, time.Now().UnixNano())
	oldRoot, oldPath := registryRoot, registryPath
	registryRoot, registryPath = registry.CURRENT_USER, base
	t.Cleanup(func() {
		registryRoot, registryPath = oldRoot, oldPath
		for _, sub := range []string{`\Config\Defaults`, `\Config\Locked`, `\Config`, ``} {
			registry.DeleteKey(registry.CURRENT_USER, base+sub)
		}
		registry.DeleteKey(registry.CURRENT_USER, `Software\SkrogTest`)
	})
	return base
}

func setReg(t *testing.T, base, sub, name string, value any) {
	t.Helper()
	k, _, err := registry.CreateKey(registry.CURRENT_USER, base+`\Config\`+sub, registry.SET_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	switch v := value.(type) {
	case string:
		err = k.SetStringValue(name, v)
	case uint32:
		err = k.SetDWordValue(name, v)
	case []byte:
		err = k.SetBinaryValue(name, v)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// noMachineFile makes the file layer empty for a test.
func noMachineFile(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv(MachineDirEnv, dir)
	return dir
}

func TestRegistryConfigIsRead(t *testing.T) {
	noMachineFile(t)
	base := scratchRegistry(t)
	setReg(t, base, "Defaults", "idle-timeout", "20m")
	setReg(t, base, "Locked", "network.publish-scope", "loopback")
	setReg(t, base, "Locked", "disk.warn-below", uint32(10))

	c, err := MachineConfig()
	if err != nil {
		t.Fatal(err)
	}
	if c.Defaults["idle-timeout"] != "20m" || c.Locked["network.publish-scope"] != "loopback" || c.Locked["disk.warn-below"] != "10" {
		t.Errorf("registry layer = %+v", c)
	}
	if src := c.Sources["network.publish-scope"]; !strings.HasPrefix(src, `HKCU\Software\SkrogTest`) {
		t.Errorf("source = %q, want the registry key", src)
	}
}

func TestRegistryWinsOverTheFile(t *testing.T) {
	dir := noMachineFile(t)
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(`config:
  defaults:
    idle-timeout: 10m
    prune.every: 24h
  locked:
    audit: "on"
    gpu: "off"
`), 0o644); err != nil {
		t.Fatal(err)
	}
	base := scratchRegistry(t)
	setReg(t, base, "Defaults", "idle-timeout", "30m") // registry beats file default
	setReg(t, base, "Locked", "audit", "off")          // registry beats file lock
	setReg(t, base, "Locked", "prune.every", "48h")    // a registry lock beats a file default
	setReg(t, base, "Defaults", "gpu", "on")           // but a file lock beats a registry default

	c, err := MachineConfig()
	if err != nil {
		t.Fatal(err)
	}
	want := ConfigLayer{
		Defaults: map[string]string{"idle-timeout": "30m"},
		Locked:   map[string]string{"audit": "off", "prune.every": "48h", "gpu": "off"},
	}
	for k, v := range want.Defaults {
		if c.Defaults[k] != v {
			t.Errorf("default %s = %q, want %q", k, c.Defaults[k], v)
		}
	}
	for k, v := range want.Locked {
		if c.Locked[k] != v {
			t.Errorf("locked %s = %q, want %q", k, c.Locked[k], v)
		}
	}
	if len(c.Defaults) != len(want.Defaults) {
		t.Errorf("defaults = %v; a locked key must not also be a default", c.Defaults)
	}
	if !strings.HasPrefix(c.Sources["gpu"], dir) || !strings.HasPrefix(c.Sources["audit"], `HKCU\`) {
		t.Errorf("sources = %v", c.Sources)
	}
}

func TestRegistryRefusesOddValues(t *testing.T) {
	noMachineFile(t)
	base := scratchRegistry(t)
	setReg(t, base, "Locked", "audit", []byte{1})
	if _, err := MachineConfig(); err == nil || !strings.Contains(err.Error(), "REG_SZ") {
		t.Errorf("a binary value: %v", err)
	}
}

func TestRegistryBothDefaultAndLockedIsAnError(t *testing.T) {
	noMachineFile(t)
	base := scratchRegistry(t)
	setReg(t, base, "Defaults", "audit", "on")
	setReg(t, base, "Locked", "audit", "on")
	if _, err := MachineConfig(); err == nil {
		t.Error("the same key as a registry default and lock was accepted")
	}
}

func TestRegistryStampChanges(t *testing.T) {
	base := scratchRegistry(t)
	if s := RegistryStamp(); s != "" {
		t.Errorf("stamp with no key = %q", s)
	}
	setReg(t, base, "Locked", "audit", "on")
	first := RegistryStamp()
	if first == "" {
		t.Fatal("no stamp after writing the key")
	}
	time.Sleep(20 * time.Millisecond)
	setReg(t, base, "Locked", "audit", "off")
	if RegistryStamp() == first {
		t.Error("the stamp did not change when a value did")
	}
}
