package audit

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// errOpen stands in for "the audit file could not be created" -- a full disk,
// a read-only state dir, a permissions problem.
var errOpen = errors.New("cannot open the audit log")

// nopCloser makes a buffer a WriteCloser and records that it was closed, so a
// test can tell "auditing stopped" from "auditing stopped and let go of the
// file".
type nopCloser struct {
	bytes.Buffer
	closed int
}

func (n *nopCloser) Close() error { n.closed++; return nil }

// observe drives one auditable call through the switch.
func observe(s *Switch) {
	s.Observe(time.Now(), "POST", "/v1.45/containers/create", "name=x", 201, nil)
}

func TestSwitchStartsLoggingWhenTheSettingTurnsOn(t *testing.T) {
	// The bug: `skrog config set audit on` produced no log, because the
	// setting was read once when the supervisor started.
	var on bool
	buf := &nopCloser{}
	opens := 0
	s := &Switch{
		Enabled: func() bool { return on },
		Open:    func() (io.WriteCloser, error) { opens++; return buf, nil },
	}

	observe(s)
	if buf.Len() != 0 {
		t.Fatalf("wrote %q while auditing was off", buf.String())
	}
	if opens != 0 {
		t.Error("opened the log while auditing was off")
	}

	on = true
	observe(s)
	if !strings.Contains(buf.String(), `"action":"container-create"`) {
		t.Errorf("no event after the setting turned on; got %q", buf.String())
	}
	if opens != 1 {
		t.Errorf("opened the log %d times, want 1", opens)
	}
}

func TestSwitchStopsAndReleasesTheFileWhenTurnedOff(t *testing.T) {
	on := true
	buf := &nopCloser{}
	s := &Switch{
		Enabled: func() bool { return on },
		Open:    func() (io.WriteCloser, error) { return buf, nil },
	}
	observe(s)
	n := buf.Len()
	if n == 0 {
		t.Fatal("nothing written while auditing was on")
	}

	on = false
	observe(s)
	if buf.Len() != n {
		t.Error("kept writing after the setting turned off")
	}
	if buf.closed != 1 {
		t.Errorf("closed %d times, want 1 — a log turned off should not hold its handle", buf.closed)
	}
}

func TestSwitchReportsEveryTransitionOnce(t *testing.T) {
	on := false
	var got []bool
	s := &Switch{
		Enabled:  func() bool { return on },
		Open:     func() (io.WriteCloser, error) { return &nopCloser{}, nil },
		OnChange: func(enabled bool, err error) { got = append(got, enabled) },
	}
	observe(s)
	on = true
	observe(s)
	observe(s)
	observe(s)
	on = false
	observe(s)
	observe(s)

	want := []bool{true, false}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("transitions = %v, want %v — steady state must not log", got, want)
	}
}

func TestSwitchStaysOffWhenTheLogCannotBeOpened(t *testing.T) {
	// A sink that swallows events looks exactly like one with nothing to
	// record, so a failure to open has to be visible and must not be retried
	// on every single docker call.
	attempts := 0
	var errs []error
	s := &Switch{
		Enabled: func() bool { return true },
		Open: func() (io.WriteCloser, error) {
			attempts++
			return nil, errOpen
		},
		OnChange: func(enabled bool, err error) {
			if err != nil {
				errs = append(errs, err)
			}
		},
	}
	for i := 0; i < 5; i++ {
		observe(s)
	}
	if attempts != 1 {
		t.Errorf("tried to open %d times, want 1", attempts)
	}
	if len(errs) != 1 {
		t.Errorf("reported %d errors, want 1", len(errs))
	}
}

func TestSwitchRetriesAfterTheSettingIsCycled(t *testing.T) {
	on := true
	fail := true
	attempts := 0
	buf := &nopCloser{}
	s := &Switch{
		Enabled: func() bool { return on },
		Open: func() (io.WriteCloser, error) {
			attempts++
			if fail {
				return nil, errOpen
			}
			return buf, nil
		},
	}
	observe(s)
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1", attempts)
	}

	// Fix the cause, then turn it off and on again — the operator's obvious
	// next move, and it has to work.
	fail = false
	on = false
	observe(s)
	on = true
	observe(s)

	if attempts != 2 {
		t.Errorf("attempts = %d, want a second try after the setting was cycled", attempts)
	}
	if buf.Len() == 0 {
		t.Error("no event recorded after the log was fixed and re-enabled")
	}
}

func TestSwitchCloseIsSafeWhenOff(t *testing.T) {
	s := &Switch{Enabled: func() bool { return false }}
	if err := s.Close(); err != nil {
		t.Errorf("Close with auditing off: %v", err)
	}
}

func TestSwitchIsSafeUnderConcurrentCalls(t *testing.T) {
	// The bridge observes from one goroutine per connection, and the setting
	// can flip under them at any moment. Run this under -race.
	var on atomic.Bool
	on.Store(true)
	s := &Switch{
		Enabled: on.Load,
		Open:    func() (io.WriteCloser, error) { return &nopCloser{}, nil },
	}
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if i%7 == 0 {
				on.Store(i%14 == 0)
			}
			observe(s)
		}(i)
	}
	wg.Wait()
	s.Close()
}

// An open that failed is tried again after a wait that doubles, instead of
// staying off until the setting is cycled: one failure at logon used to leave
// the sink off for the whole session. Only the first failure is reported.
func TestSwitchRetriesTheOpenWithBackoff(t *testing.T) {
	clock := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	fail := true
	attempts := 0
	buf := &nopCloser{}
	var changes []string
	s := &Switch{
		Enabled: func() bool { return true },
		Open: func() (io.WriteCloser, error) {
			attempts++
			if fail {
				return nil, errOpen
			}
			return buf, nil
		},
		OnChange: func(enabled bool, err error) {
			switch {
			case err != nil:
				changes = append(changes, "error")
			case enabled:
				changes = append(changes, "on")
			default:
				changes = append(changes, "off")
			}
		},
		now: func() time.Time { return clock },
	}
	step := func(d time.Duration, wantAttempts int) {
		t.Helper()
		clock = clock.Add(d)
		observe(s)
		if attempts != wantAttempts {
			t.Fatalf("after %v: %d attempts, want %d", d, attempts, wantAttempts)
		}
	}
	step(0, 1)
	step(29*time.Second, 1) // still inside the first 30s
	step(2*time.Second, 2)  // 31s: retried, failed again; the wait is now 60s
	step(59*time.Second, 2) // inside 60s
	step(2*time.Second, 3)  // retried; the wait is now 120s
	fail = false
	step(121*time.Second, 4) // works
	step(0, 4)               // open now: no more attempts

	if buf.Len() == 0 {
		t.Error("nothing recorded after the open finally worked")
	}
	if len(changes) != 2 || changes[0] != "error" || changes[1] != "on" {
		t.Errorf("OnChange = %v, want [error on]: one report for the failure, one for the recovery", changes)
	}
}

// The wait stops growing at openRetryMax.
func TestSwitchOpenRetryIsCapped(t *testing.T) {
	clock := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	s := &Switch{
		Enabled: func() bool { return true },
		Open:    func() (io.WriteCloser, error) { return nil, errOpen },
		now:     func() time.Time { return clock },
	}
	for i := 0; i < 20; i++ {
		observe(s)
		clock = clock.Add(openRetryMax + time.Second)
	}
	if s.retry != openRetryMax {
		t.Errorf("retry = %v, want the cap %v", s.retry, openRetryMax)
	}
}

// failingWriter fails while fail is set.
type failingWriter struct {
	nopCloser
	fail bool
}

func (f *failingWriter) Write(p []byte) (int, error) {
	if f.fail {
		return 0, errors.New("the Event Log service is not running")
	}
	return f.nopCloser.Write(p)
}

// A record that can't be written used to vanish with nothing said. The
// first failure of a run is reported, and so is the recovery, once each.
func TestSwitchReportsWriteFailuresOnce(t *testing.T) {
	w := &failingWriter{}
	var got []string
	s := &Switch{
		Enabled: func() bool { return true },
		Open:    func() (io.WriteCloser, error) { return w, nil },
		OnWriteError: func(err error) {
			if err != nil {
				got = append(got, "failing")
			} else {
				got = append(got, "ok")
			}
		},
	}
	observe(s)
	w.fail = true
	observe(s)
	observe(s)
	observe(s)
	w.fail = false
	observe(s)
	observe(s)
	if len(got) != 2 || got[0] != "failing" || got[1] != "ok" {
		t.Errorf("OnWriteError = %v, want [failing ok]", got)
	}
}

// A call relayed from a WSL distro (#656) carries its origin through Sinks
// and Switch into the record, and a call from Windows has none.
func TestOriginReachesTheRecordThroughSinks(t *testing.T) {
	buf := &nopCloser{}
	ss := Sinks{&Switch{
		Enabled: func() bool { return true },
		Open:    func() (io.WriteCloser, error) { return buf, nil },
	}}
	ss.ObserveFrom("Ubuntu", time.Now(), "POST", "/v1.45/containers/create", "name=x", 201, nil)
	ss.Observe(time.Now(), "POST", "/v1.45/containers/create", "name=y", 201, nil)
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("got %d records: %q", len(lines), buf.String())
	}
	if !strings.Contains(lines[0], `"origin":"Ubuntu"`) {
		t.Errorf("relayed record lacks its origin: %s", lines[0])
	}
	if strings.Contains(lines[1], `"origin"`) {
		t.Errorf("Windows record has an origin: %s", lines[1])
	}
}
