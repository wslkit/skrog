package wsl

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

var errInvalidWSLExe = errors.New("invalid SKROG_WSL_EXE")

// Executable resolves the WSL launcher for both Local and callers that need
// to stream a child process's stdio. An explicit caller path takes precedence.
func Executable(override string) (string, error) {
	if override != "" {
		return override, nil
	}
	const name = "wsl.exe"
	if runtime.GOOS != "windows" {
		return name, nil
	}

	if path := os.Getenv("SKROG_WSL_EXE"); path != "" {
		if !filepath.IsAbs(path) || !strings.EqualFold(filepath.Base(path), name) {
			return "", fmt.Errorf("%w: expected an absolute path to %s", errInvalidWSLExe, name)
		}
		info, err := os.Stat(path)
		if err != nil {
			return "", fmt.Errorf("%w: %w", errInvalidWSLExe, err)
		}
		if info.IsDir() {
			return "", fmt.Errorf("%w: %q is a directory", errInvalidWSLExe, path)
		}
		return path, nil
	}

	// At logon the supervisor can start in System32 while PATH prefers
	// another wsl.exe. Looking up the bare name then trips exec.ErrDot.
	// Only consider absolute PATH entries, in order, never the implicit cwd.
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if !filepath.IsAbs(dir) {
			continue
		}
		path := filepath.Join(dir, name)
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			return path, nil
		}
	}
	return "", &exec.Error{Name: name, Err: exec.ErrNotFound}
}
