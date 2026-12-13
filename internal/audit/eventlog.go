package audit

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
)

// Event IDs for the Windows Event Log (#585). They are a contract: a
// Windows Event Forwarding subscription or a SIEM rule selects by them, so an
// ID once published never changes meaning, and a new action gets a new ID.
// docs/audit.md lists them; TestEventIDsAreTheDocumentedContract pins both.
//
// All of them stay within 1..1000, the range the EventCreate message file the
// source is registered with can render (logging.RegisterEventSource).
// The supervisor's own warnings use 1.
var EventIDs = map[string]uint32{
	"image-pull":        100,
	"image-push":        101,
	"image-build":       102,
	"container-create":  110,
	"container-start":   111,
	"container-stop":    112,
	"container-kill":    113,
	"container-restart": 114,
	"container-pause":   115,
	"container-unpause": 116,
	"container-remove":  117,
	"exec-create":       120,
	"exec-start":        121,
	"volume-create":     130,
	"network-create":    131,
}

const (
	// EventIDOther is for an action newer than the table, so a record is
	// never dropped for want of an ID.
	EventIDOther uint32 = 199
	// EventIDDeniedOffset is added to an action's ID when the policy gate
	// refused the call: a denied container-create is 510. A denial is a
	// separate ID, not only a level, because "alert on any denial" is the
	// first rule a security team writes and an ID range is what WEF filters
	// on.
	EventIDDeniedOffset uint32 = 400
)

// EventID is the Event Log ID for ev, and whether it is a warning. Denials
// are: the gate answered 403 and said why. A 403 the engine returned on its
// own carries no reason and stays informational.
func EventID(ev Event) (id uint32, warning bool) {
	id, ok := EventIDs[ev.Action]
	if !ok {
		id = EventIDOther
	}
	if ev.Status == http.StatusForbidden && ev.Error != "" {
		return id + EventIDDeniedOffset, true
	}
	return id, false
}

// eventReporter is the part of an Event Log handle the writer uses.
type eventReporter interface {
	Info(eid uint32, msg string) error
	Warning(eid uint32, msg string) error
	Close() error
}

// eventLogWriter turns the Logger's JSON lines into Event Log entries, so
// the Event Log is one more destination for Switch rather than a second
// audit pipeline that could drift from the file.
//
// It relies on Logger writing exactly one record per Write, which Logger
// does under its lock. The message is the record itself: Event Viewer shows
// the JSON, and a SIEM parses it as it would a line of audit.log.
type eventLogWriter struct{ r eventReporter }

func (w *eventLogWriter) Write(p []byte) (int, error) {
	line := string(bytes.TrimSpace(p))
	var ev Event
	if json.Unmarshal([]byte(line), &ev) != nil {
		// Not expected from Logger; still recorded rather than lost.
		return len(p), w.r.Info(EventIDOther, line)
	}
	id, warning := EventID(ev)
	var err error
	if warning {
		err = w.r.Warning(id, line)
	} else {
		err = w.r.Info(id, line)
	}
	return len(p), err
}

func (w *eventLogWriter) Close() error { return w.r.Close() }

var _ io.WriteCloser = (*eventLogWriter)(nil)
