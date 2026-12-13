//go:build windows

package audit

import (
	"io"
	"unsafe"

	"golang.org/x/sys/windows"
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
//
// Each record carries the SID of the account Skrog runs as, which Event
// Viewer shows as its User and a forwarder collects as Security/UserID.
// x/sys's eventlog passes none. Any process can write under the "Skrog"
// source without elevation, so the SID is what lets a SIEM rule tell a record
// Skrog wrote from one another account wrote. It doesn't help against a
// process running as the same user; docs/audit.md says so.
func OpenEventLog(source string) (io.WriteCloser, error) {
	l, err := eventlog.Open(source)
	if err != nil {
		return nil, err
	}
	r := &sidReporter{Log: l}
	// Without a SID the record is still written, as before; failing the
	// open over it would turn a missing User column into no record at all.
	if u, err := windows.GetCurrentProcessToken().GetTokenUser(); err == nil {
		if sid, err := u.User.Sid.Copy(); err == nil {
			r.sid = sid
		}
	}
	return &eventLogWriter{r: r}, nil
}

// sidReporter is eventlog.Log with the writer's SID on every record.
type sidReporter struct {
	*eventlog.Log
	sid *windows.SID
}

func (r *sidReporter) Info(eid uint32, msg string) error {
	return r.report(windows.EVENTLOG_INFORMATION_TYPE, eid, msg)
}

func (r *sidReporter) Warning(eid uint32, msg string) error {
	return r.report(windows.EVENTLOG_WARNING_TYPE, eid, msg)
}

func (r *sidReporter) report(etype uint16, eid uint32, msg string) error {
	if r.sid == nil {
		if etype == windows.EVENTLOG_WARNING_TYPE {
			return r.Log.Warning(eid, msg)
		}
		return r.Log.Info(eid, msg)
	}
	p, err := windows.UTF16PtrFromString(msg)
	if err != nil {
		return err
	}
	ss := []*uint16{p}
	return windows.ReportEvent(r.Log.Handle, etype, 0, eid, uintptr(unsafe.Pointer(r.sid)), 1, 0, &ss[0], nil)
}
