package config

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"time"

	"github.com/wslkit/skrog/internal/policy"
)

// The machine layer for settings (#657).
//
// The machine policy file (policy.MachinePath, %ProgramData%\skrog\policy.yaml)
// may carry a config: section:
//
//	config:
//	  defaults:
//	    idle-timeout: 20m
//	  locked:
//	    network.publish-scope: loopback
//	    install.verify-signature: "on"
//
// A key resolves, lowest first: the built-in default, the machine default,
// the user's own value in config.json, the machine lock. \`skrog config set\`
// refuses to change a locked key, and the user's stored value for one is
// ignored rather than deleted, so lifting the lock gives them their own back.
//
// It is read through policy.LoadMachine, so it inherits that file's owner
// check (#418) and its honest limits: fleet configuration a standard user
// cannot change by accident, not a boundary against someone who sets out to.

// machineSource reads the machine file's config: section. Tests replace it.
var machineSource = policy.MachineConfig

// machinePath is the file machineSource reads, for messages and for the
// watcher's change check. Tests replace it with machineSource.
var machinePath = policy.MachinePath

// registryStamp is the registry layer's version, for the watcher. Tests
// replace it with machineSource.
var registryStamp = policy.RegistryStamp

// Layer is the machine layer after validation: every key known, every value
// normalized the way \`skrog config set\` would store it.
type Layer struct {
	Defaults map[string]string
	Locked   map[string]string
	// Sources names where each key came from: the machine file or the
	// registry key Group Policy writes.
	Sources map[string]string
}

// Source names where key's machine entry came from, for messages.
func (l Layer) Source(key string) string {
	if s := l.Sources[key]; s != "" {
		return s
	}
	return machinePath()
}

// notLockable are keys that are not a stored value at all. autostart is the
// per-user Run entry; \`skrog config set autostart\` writes the registry, and a
// machine "lock" here would only change what \`skrog config\` prints.
var notLockable = map[string]bool{KeyAutostart: true}

// MachineLayer reads and validates the machine layer. A missing or untrusted
// machine file is an empty layer. An invalid entry is an ERROR rather than
// skipped, for the reason the policy rules give: a typo in a fleet deployment
// must not quietly become an unenforced machine.
func MachineLayer() (Layer, error) {
	raw, err := machineSource()
	if err != nil {
		return Layer{}, err
	}
	l := Layer{Defaults: map[string]string{}, Locked: map[string]string{}, Sources: raw.Sources}
	for _, sec := range []struct {
		name string
		in   map[string]string
		out  map[string]string
	}{
		{"defaults", raw.Defaults, l.Defaults},
		{"locked", raw.Locked, l.Locked},
	} {
		for k, v := range sec.in {
			src := l.Source(k)
			validate, ok := validators[k]
			switch {
			case !ok:
				return Layer{}, fmt.Errorf("machine policy %s: %s: unknown config key %q", src, sec.name, k)
			case notLockable[k]:
				return Layer{}, fmt.Errorf("machine policy %s: %s: %s is not a stored setting and cannot be set here", src, sec.name, k)
			}
			n, err := validate(v)
			if err != nil {
				return Layer{}, fmt.Errorf("machine policy %s: %s %s: %w", src, sec.name, k, err)
			}
			sec.out[k] = n
		}
	}
	for k := range l.Locked {
		if _, both := l.Defaults[k]; both {
			return Layer{}, fmt.Errorf("machine policy %s: %s is under both config.defaults and config.locked; keep one", l.Source(k), k)
		}
	}
	return l, nil
}

// LockedKeys lists the keys the machine layer locks, sorted.
func (l Layer) LockedKeys() []string {
	ks := make([]string, 0, len(l.Locked))
	for k := range l.Locked {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// Origin says where a key's effective value comes from.
type Origin string

const (
	OriginBuiltin        Origin = "default"
	OriginMachineDefault Origin = "machine default"
	OriginUser           Origin = "set"
	OriginLocked         Origin = "locked by machine policy"
)

// Origins reports, for every known key, which layer its effective value came
// from, so \`skrog config\` can mark locked keys and machine defaults.
func Origins(stateDir string) (map[string]Origin, error) {
	m, err := MachineLayer()
	if err != nil {
		return nil, err
	}
	user, err := loadUser(stateDir)
	if err != nil {
		return nil, err
	}
	out := map[string]Origin{}
	for _, k := range Keys() {
		_, d := m.Defaults[k]
		_, u := user[k]
		_, l := m.Locked[k]
		switch {
		case l:
			out[k] = OriginLocked
		case u:
			out[k] = OriginUser
		case d:
			out[k] = OriginMachineDefault
		default:
			out[k] = OriginBuiltin
		}
	}
	return out, nil
}

// ErrLocked is what Set returns for a key the machine layer locks to a
// different value.
var ErrLocked = errors.New("locked by the machine policy")

// machineStamp identifies the machine file's current version for the watcher:
// its size and modification time, or "" when there is none.
func machineStamp() string {
	s := registryStamp()
	p := machinePath()
	if p == "" {
		return s
	}
	fi, err := os.Stat(p)
	if err != nil {
		return s
	}
	return s + fmt.Sprintf("file=%d/%s", fi.Size(), fi.ModTime().UTC().Format(time.RFC3339Nano))
}
