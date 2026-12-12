package wsl

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// ExecError is a failed wsl.exe call. Its message is the same one-line form
// Local has always produced ("wsl <args>: <exit status>: <first line>"); the
// type adds the parts that line drops -- in particular WSL's own error code,
// which wsl.exe prints on a later line ("Error code: Wsl/Service/...") and in
// English whatever the display language, so it can be matched where the
// localized first line cannot (#609).
type ExecError struct {
	Args   []string
	Err    error  // the process error, usually *exec.ExitError
	Output string // decoded combined output
	Code   string // e.g. Wsl/Service/CreateInstance/CreateVm/HCS/ERROR_LOGON_TYPE_NOT_GRANTED; empty if none
}

func (e *ExecError) Error() string {
	if fl := firstLine(e.Output); fl != "" {
		return fmt.Sprintf("wsl %s: %v: %s", strings.Join(e.Args, " "), e.Err, fl)
	}
	return fmt.Sprintf("wsl %s: %v", strings.Join(e.Args, " "), e.Err)
}

func (e *ExecError) Unwrap() error { return e.Err }

var errorCodeRe = regexp.MustCompile(`\b(Wsl/[A-Za-z0-9_/.\-]+)`)

// errorCodeIn finds WSL's error code in wsl.exe output.
func errorCodeIn(output string) string {
	if m := errorCodeRe.FindStringSubmatch(output); m != nil {
		return m[1]
	}
	return ""
}

// ErrorCode returns the WSL error code carried by err, or "" when it has none:
// from an ExecError when there is one in the chain, otherwise from the text,
// so an error that only kept a wsl.exe message (a dockerd start failure that
// quotes the last log lines, say) is still recognized.
func ErrorCode(err error) string {
	if err == nil {
		return ""
	}
	var ee *ExecError
	if errors.As(err, &ee) && ee.Code != "" {
		return ee.Code
	}
	return errorCodeIn(err.Error())
}

// CannotRun reports whether a WSL error code means no command can run in the
// distro at all: WSL could not create its VM, or the distro is not registered.
// Retrying, or waiting for a daemon inside it, cannot succeed; the caller
// should stop and say why.
func CannotRun(code string) bool {
	return strings.Contains(code, "/CreateVm/") ||
		strings.HasSuffix(code, "WSL_E_DISTRO_NOT_FOUND")
}

// Remedy is what to tell a user about a known WSL error code, or "" for one
// without specific advice.
func Remedy(code string) string {
	switch {
	case strings.HasSuffix(code, "ERROR_LOGON_TYPE_NOT_GRANTED"):
		return "WSL cannot create its VM for this user. Check that `wsl -d <any distro>` works; " +
			"if it does not, restart the Hyper-V Host Compute Service (elevated: " +
			"`Restart-Service vmcompute`) or reboot. If it keeps coming back, machine policy is " +
			"denying the logon right Hyper-V VMs need (microsoft/WSL#13621)."
	case strings.HasSuffix(code, "WSL_E_DISTRO_NOT_FOUND"):
		return "the engine's WSL distro is not registered: it was unregistered outside Skrog. " +
			"`skrog install` provisions it again (images and volumes in the old one are gone)."
	case strings.Contains(code, "/CreateVm/"):
		return "WSL cannot create its VM. Check that `wsl -d <any distro>` works; a reboot clears " +
			"most of these, and `wsl --update` the rest."
	}
	return ""
}
