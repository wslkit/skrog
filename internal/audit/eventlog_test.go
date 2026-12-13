package audit

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
	"time"
)

type entry struct {
	id      uint32
	warning bool
	msg     string
}

type fakeReporter struct {
	got    []entry
	closed bool
}

func (f *fakeReporter) Info(id uint32, msg string) error {
	f.got = append(f.got, entry{id, false, msg})
	return nil
}
func (f *fakeReporter) Warning(id uint32, msg string) error {
	f.got = append(f.got, entry{id, true, msg})
	return nil
}
func (f *fakeReporter) Close() error { f.closed = true; return nil }

// The Logger feeding the Event Log writer, as Switch wires them: one entry
// per record, the right ID, the record itself as the message, and a denial
// at warning level under its own ID.
func TestEventLogEntries(t *testing.T) {
	rep := &fakeReporter{}
	l := New(&eventLogWriter{r: rep})
	l.now = func() time.Time { return time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC) }

	l.Observe(time.Time{}, "POST", "/v1.47/images/create", "fromImage=nginx&tag=1.27", 200, nil)
	l.Observe(time.Time{}, "POST", "/v1.47/containers/create", "name=web", 403,
		errors.New("policy: deny-privileged: --privileged is not allowed"))
	l.Observe(time.Time{}, "POST", "/v1.47/containers/create", "name=web", 403, nil)
	l.Observe(time.Time{}, "GET", "/_ping", "", 200, nil) // not audited at all

	want := []struct {
		id      uint32
		warning bool
	}{{100, false}, {510, true}, {110, false}}
	if len(rep.got) != len(want) {
		t.Fatalf("got %d entries, want %d: %+v", len(rep.got), len(want), rep.got)
	}
	for i, w := range want {
		if rep.got[i].id != w.id || rep.got[i].warning != w.warning {
			t.Errorf("entry %d: id=%d warning=%v, want id=%d warning=%v (%s)",
				i, rep.got[i].id, rep.got[i].warning, w.id, w.warning, rep.got[i].msg)
		}
	}
	if m := rep.got[0].msg; m != `{"time":"2026-12-12T00:00:00.000Z","action":"image-pull","method":"POST","path":"/v1.47/images/create","image":"nginx:1.27","status":200}` {
		t.Errorf("message is not the audit record:\n%s", m)
	}
}

func TestEventIDUnknownActionIsNotDropped(t *testing.T) {
	if id, _ := EventID(Event{Action: "something-new"}); id != EventIDOther {
		t.Errorf("unknown action got %d, want %d", id, EventIDOther)
	}
	if id, w := EventID(Event{Action: "something-new", Status: 403, Error: "denied"}); id != EventIDOther+EventIDDeniedOffset || !w {
		t.Errorf("denied unknown action got %d warning=%v", id, w)
	}
}

// Every ID is unique, in the range the EventCreate message file renders,
// clear of the denied range, and in docs/audit.md's table, and the table has
// no ID the code lacks. Published IDs are what forwarding rules select on.
func TestEventIDsAreTheDocumentedContract(t *testing.T) {
	seen := map[uint32]string{}
	for action, id := range EventIDs {
		if other, dup := seen[id]; dup {
			t.Errorf("%s and %s share ID %d", action, other, id)
		}
		seen[id] = action
		if id < 2 || id+EventIDDeniedOffset > 1000 || id >= EventIDDeniedOffset {
			t.Errorf("%s: ID %d (denied %d) is outside 2..1000 or overlaps the denied range", action, id, id+EventIDDeniedOffset)
		}
	}
	// Every action Classify can produce has its own ID.
	for _, a := range []string{"image-pull", "image-push", "image-build", "container-create",
		"container-start", "container-stop", "container-kill", "container-restart",
		"container-pause", "container-unpause", "container-remove", "exec-create",
		"exec-start", "volume-create", "network-create"} {
		if _, ok := EventIDs[a]; !ok {
			t.Errorf("action %s has no event ID", a)
		}
	}

	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "audit.md"))
	if err != nil {
		t.Fatal(err)
	}
	rows := regexp.MustCompile("(?m)^\\| `([a-z-]+)` \\| ([0-9]+) \\| ([0-9]+) \\|").FindAllStringSubmatch(string(doc), -1)
	documented := map[string]bool{}
	for _, r := range rows {
		id, _ := strconv.Atoi(r[2])
		denied, _ := strconv.Atoi(r[3])
		documented[r[1]] = true
		if want, ok := EventIDs[r[1]]; !ok || uint32(id) != want || uint32(denied) != want+EventIDDeniedOffset {
			t.Errorf("docs/audit.md lists %s as %d/%d; the code says %d/%d",
				r[1], id, denied, want, want+EventIDDeniedOffset)
		}
	}
	for a := range EventIDs {
		if !documented[a] {
			t.Errorf("docs/audit.md has no row for %s", a)
		}
	}
}
