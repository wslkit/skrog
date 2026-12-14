//go:build windows

package policy

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/sys/windows/registry"
)

// RegistryPath is where Group Policy (and the ADMX, #657) puts Skrog's machine
// settings, under HKEY_LOCAL_MACHINE. Only administrators can write below
// Software\Policies, which is why this source needs no owner check: the ACL
// that the ProgramData file has to be checked for is the registry's default.
const RegistryPath = `Software\Policies\Skrog`

// registryRoot and registryPath are where readRegistryConfig looks. Tests
// point them at a scratch key under HKEY_CURRENT_USER, since writing HKLM needs
// elevation.
var (
	registryRoot = registry.LOCAL_MACHINE
	registryPath = RegistryPath
)

// readRegistryConfig reads Config\Defaults and Config\Locked: each value's
// name is a `skrog config` key and its data the value. A missing key is an
// empty layer. REG_SZ and REG_EXPAND_SZ are taken as written; a REG_DWORD is
// its decimal, for a policy tool that writes numbers. Anything else is an
// error rather than skipped, like every other malformed machine setting.
func readRegistryConfig() (ConfigLayer, error) {
	var l ConfigLayer
	for _, sec := range []struct {
		sub string
		out *map[string]string
	}{
		{`Config\Defaults`, &l.Defaults},
		{`Config\Locked`, &l.Locked},
	} {
		path := registryPath + `\` + sec.sub
		k, err := registry.OpenKey(registryRoot, path, registry.QUERY_VALUE|registry.WOW64_64KEY)
		if errors.Is(err, registry.ErrNotExist) {
			continue
		}
		if err != nil {
			return ConfigLayer{}, fmt.Errorf("policy: reading %s: %w", registryName(path), err)
		}
		names, err := k.ReadValueNames(-1)
		if err != nil {
			k.Close()
			return ConfigLayer{}, fmt.Errorf("policy: reading %s: %w", registryName(path), err)
		}
		for _, name := range names {
			v, err := readValue(k, name)
			if err != nil {
				k.Close()
				return ConfigLayer{}, fmt.Errorf("policy: %s\\%s: %w", registryName(path), name, err)
			}
			if *sec.out == nil {
				*sec.out = map[string]string{}
			}
			(*sec.out)[strings.TrimSpace(name)] = v
		}
		k.Close()
	}
	return l, nil
}

func readValue(k registry.Key, name string) (string, error) {
	_, typ, err := k.GetValue(name, nil)
	if err != nil {
		return "", err
	}
	switch typ {
	case registry.SZ, registry.EXPAND_SZ:
		v, _, err := k.GetStringValue(name)
		return v, err
	case registry.DWORD:
		v, _, err := k.GetIntegerValue(name)
		return strconv.FormatUint(v, 10), err
	}
	return "", fmt.Errorf("unsupported value type %d; use a string (REG_SZ)", typ)
}

// RegistrySource names the registry layer in messages.
func RegistrySource() string { return registryName(registryPath) }

func registryName(path string) string {
	root := "HKLM"
	if registryRoot == registry.CURRENT_USER {
		root = "HKCU"
	}
	return root + `\` + path
}

// RegistryStamp identifies the current version of the registry layer for a
// watcher: the last-write times of Config\Defaults and Config\Locked, or ""
// when neither exists. Cheap enough for the per-request path: two opens and
// two RegQueryInfoKey calls.
func RegistryStamp() string {
	var b strings.Builder
	for _, sub := range []string{`Config\Defaults`, `Config\Locked`} {
		k, err := registry.OpenKey(registryRoot, registryPath+`\`+sub, registry.QUERY_VALUE|registry.WOW64_64KEY)
		if err != nil {
			continue
		}
		if st, err := k.Stat(); err == nil {
			fmt.Fprintf(&b, "%s=%d;", sub, st.ModTime().UnixNano())
		}
		k.Close()
	}
	return b.String()
}
