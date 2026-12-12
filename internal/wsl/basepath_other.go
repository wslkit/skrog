//go:build !windows

package wsl

import "errors"

// ErrDistroNotRegistered is DistroBasePath's answer for a name WSL does not
// know.
var ErrDistroNotRegistered = errors.New("distro not registered")

// DistroBasePath has no registry to read off Windows. Callers treat an error
// as "cannot prove the distro is ours", which is the safe answer.
func DistroBasePath(string) (string, error) {
	return "", errors.New("distro locations are only known on Windows")
}
