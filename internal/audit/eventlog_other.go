//go:build !windows

package audit

import (
	"errors"
	"io"
)

// OpenEventLog is Windows-only; see eventlog_windows.go.
func OpenEventLog(source string) (io.WriteCloser, error) {
	return nil, errors.New("the Windows Event Log is not available on this platform")
}
