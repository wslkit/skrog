package wsl_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/wslkit/skrog/internal/wsl"
)

const logonOutput = "Logon failure: the user has not been granted the requested logon type at this computer. \r\n" +
	"Error code: Wsl/Service/CreateInstance/CreateVm/HCS/ERROR_LOGON_TYPE_NOT_GRANTED\r\n" +
	"If this error was unexpected, please consider searching for existing issues or filing a new issue at https://github.com/microsoft/WSL/issues\r\n"

const logonCode = "Wsl/Service/CreateInstance/CreateVm/HCS/ERROR_LOGON_TYPE_NOT_GRANTED"

// #609: the code is on a later line than the one the message keeps, so it has
// to travel in the error itself.
func TestExecErrorCarriesWSLErrorCode(t *testing.T) {
	exit := errors.New("exit status 0xffffffff")
	r := newFakeRunner().onRaw("-d skrog-engine", []byte(logonOutput), exit)

	_, err := (&wsl.Local{Runner: r}).Exec(context.Background(), "skrog-engine", "root", "true")
	if err == nil {
		t.Fatal("Exec succeeded")
	}
	if got := wsl.ErrorCode(err); got != logonCode {
		t.Errorf("ErrorCode = %q, want %q", got, logonCode)
	}
	if !wsl.CannotRun(wsl.ErrorCode(err)) {
		t.Error("a CreateVm failure is not classified as CannotRun")
	}
	if !errors.Is(err, exit) {
		t.Error("the process error is no longer in the chain")
	}
	// The message is the one-line form it always was.
	want := "wsl -d skrog-engine -u root --exec true: exit status 0xffffffff: Logon failure: the user has not been granted the requested logon type at this computer."
	if err.Error() != want {
		t.Errorf("message changed:\n got %q\nwant %q", err.Error(), want)
	}
}

func TestErrorCodeFromText(t *testing.T) {
	// A start failure that only quotes wsl.exe's output, wrapped twice.
	inner := fmt.Errorf("dockerd did not create /var/run/docker.sock within 1m0s. Last log lines:\n%s", logonOutput)
	err := fmt.Errorf("waking the engine: %w", inner)
	if got := wsl.ErrorCode(err); got != logonCode {
		t.Errorf("ErrorCode = %q, want %q", got, logonCode)
	}
	if wsl.ErrorCode(nil) != "" || wsl.ErrorCode(errors.New("exit status 1")) != "" {
		t.Error("a code was found where there is none")
	}
}

func TestCannotRunAndRemedy(t *testing.T) {
	for _, tc := range []struct {
		code       string
		cannotRun  bool
		remedyHint string // "" means no specific remedy
	}{
		{logonCode, true, "vmcompute"},
		{"Wsl/Service/WSL_E_DISTRO_NOT_FOUND", true, "skrog install"},
		{"Wsl/Service/CreateInstance/CreateVm/HCS/E_SOMETHING_NEW", true, "reboot"},
		{"Wsl/Service/E_UNEXPECTED", false, ""},
		{"", false, ""},
	} {
		if got := wsl.CannotRun(tc.code); got != tc.cannotRun {
			t.Errorf("CannotRun(%q) = %v, want %v", tc.code, got, tc.cannotRun)
		}
		r := wsl.Remedy(tc.code)
		if (tc.remedyHint == "") != (r == "") || !strings.Contains(r, tc.remedyHint) {
			t.Errorf("Remedy(%q) = %q, want one mentioning %q", tc.code, r, tc.remedyHint)
		}
	}
}
