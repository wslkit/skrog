package wsl

import (
	"errors"
	"fmt"
	"strings"

	"golang.org/x/sys/windows/registry"
)

// lxssKey is where WSL registers each distro for the current user: one
// subkey per distro, named by its GUID, holding DistributionName and BasePath.
const lxssKey = `Software\Microsoft\Windows\CurrentVersion\Lxss`

// ErrDistroNotRegistered is DistroBasePath's answer for a name WSL does not
// know.
var ErrDistroNotRegistered = errors.New("distro not registered")

// DistroBasePath returns the folder holding a distro's ext4.vhdx, as WSL
// recorded it at import, without the \\?\ prefix WSL sometimes stores. It reads
// the registry rather than asking wsl.exe, which has no command for it.
//
// Uninstall uses it to tell its own engine from another install's that happens
// to share the default name (#610).
func DistroBasePath(name string) (string, error) {
	root, err := registry.OpenKey(registry.CURRENT_USER, lxssKey, registry.ENUMERATE_SUB_KEYS)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return "", ErrDistroNotRegistered
		}
		return "", fmt.Errorf("opening HKCU\\%s: %w", lxssKey, err)
	}
	defer root.Close()

	subkeys, err := root.ReadSubKeyNames(-1)
	if err != nil {
		return "", fmt.Errorf("listing HKCU\\%s: %w", lxssKey, err)
	}
	for _, sk := range subkeys {
		k, err := registry.OpenKey(root, sk, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		dn, _, err := k.GetStringValue("DistributionName")
		if err != nil || !strings.EqualFold(dn, name) {
			k.Close()
			continue
		}
		bp, _, err := k.GetStringValue("BasePath")
		k.Close()
		if err != nil {
			return "", fmt.Errorf("reading BasePath of %s: %w", name, err)
		}
		return strings.TrimPrefix(bp, `\\?\`), nil
	}
	return "", ErrDistroNotRegistered
}
