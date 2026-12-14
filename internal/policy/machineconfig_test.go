package policy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const machineWithConfig = `deny-privileged: true
config:
  defaults:
    idle-timeout: 20m
  locked:
    network.publish-scope: loopback
    install.verify-signature: "on"
`

func TestMachineFileCarriesConfig(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(MachineDirEnv, dir)
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(machineWithConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := LoadMachine()
	if err != nil || !r.DenyPrivileged {
		t.Fatalf("rules beside a config: section: %+v, %v", r, err)
	}
	c, err := MachineConfig()
	if err != nil {
		t.Fatal(err)
	}
	if c.Defaults["idle-timeout"] != "20m" || c.Locked["network.publish-scope"] != "loopback" || c.Locked["install.verify-signature"] != "on" {
		t.Errorf("config layer = %+v", c)
	}
}

func TestMachineConfigRefusesAnUntrustedFile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(MachineDirEnv, dir)
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(machineWithConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	old := trustMachineFile
	trustMachineFile = func(string) (bool, string) { return false, "owned by a standard user" }
	t.Cleanup(func() { trustMachineFile = old })
	if c, err := MachineConfig(); err != nil || len(c.Locked) != 0 || len(c.Defaults) != 0 {
		t.Errorf("an untrusted file's config was used: %+v, %v", c, err)
	}
}

func TestMachineConfigRefusesUnknownSections(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(MachineDirEnv, dir)
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte("config:\n  lockd:\n    audit: \"on\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := MachineConfig(); err == nil {
		t.Error("a misspelled config section was accepted")
	}
}

func TestUserFileMayNotCarryConfig(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(Path(dir), []byte(machineWithConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Load(dir)
	if err == nil || !strings.Contains(err.Error(), "machine policy file") {
		t.Errorf("a config: section in the per-install file: %v", err)
	}
}
