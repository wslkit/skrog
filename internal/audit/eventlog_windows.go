//go:build windows

package audit

import (
	"io"

	"golang.org/x/sys/windows/svc/eventlog"
)

// OpenEventLog returns a destination for Switch that writes each record to
// the Windows Event Log under source (#585).
//
// Opening needs no elevation and works whether or not the source is
// registered. Unregistered, Event Viewer prefixes each entry with "the
// description for Event ID ... cannot be found", but the record is still
// there in full and forwarders still collect it; `skrog doctor` says when
// the registration is missing.
func OpenEventLog(source string) (io.WriteCloser, error) {
	l, err := eventlog.Open(source)
	if err != nil {
		return nil, err
	}
	return &eventLogWriter{r: l}, nil
}
