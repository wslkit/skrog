package audit

import (
	"io"
	"sync"
	"sync/atomic"
	"time"
)

// Switch is an AuditSink that turns the log on and off while the supervisor
// runs, so `skrog config set audit on` takes effect on the next docker call
// with nothing to restart (#202).
//
// Before this, the setting was read once when the supervisor started and the
// CLI told users to run `skrog restart`. That advice did not work: restart
// bounces the *engine*, and the supervisor holding the setting survives it.
// Turning the audit log on therefore did nothing, reported no error, and
// produced no log — the worst shape a security feature can fail in, because
// the operator believes it is on.
//
// Opening the destination is deferred until auditing is actually wanted, so a
// machine that never enables it never creates the file.
//
// The zero value is not useful; set Enabled and Open.
type Switch struct {
	// Enabled reports whether the audit log should be running right now. It
	// is called once per observed request, so it must be cheap — back it with
	// a config.Watcher, which stats before it reads.
	Enabled func() bool
	// Open creates the destination. Called each time auditing transitions
	// from off to on, and the writer is closed on the way back down, so a log
	// turned off releases its file handle rather than holding it forever.
	Open func() (io.WriteCloser, error)
	// OnChange reports each transition, and the first failure to open.
	// Optional.
	OnChange func(enabled bool, err error)
	// OnWriteError reports a record that could not be written, once per run of
	// failures, and nil when writing works again. Optional.
	//
	// Without it a failing destination -- a full disk, an Event Log service
	// that stopped -- dropped every record with nothing said anywhere, which
	// reads exactly like a machine with nothing to audit.
	OnWriteError func(err error)

	mu  sync.Mutex
	w   io.WriteCloser
	log *Logger
	// failedAt and retry pace the attempts to open after a failure. A
	// destination that cannot be created usually fails the same way on every
	// request, so it isn't retried per call; but it used to latch until the
	// setting was turned off, and then one failure at logon (the Event Log
	// service not up yet) left the sink off for the whole session.
	failedAt time.Time
	retry    time.Duration
	now      func() time.Time // for tests; nil means time.Now

	writeFailing atomic.Bool
}

// The wait before trying to open again after a failure doubles from
// openRetryMin up to openRetryMax.
const (
	openRetryMin = 30 * time.Second
	openRetryMax = 10 * time.Minute
)

// Observe implements the bridge's audit sink: it reconciles the log's state
// with the setting, then records the call if the log is on.
func (s *Switch) Observe(start time.Time, method, path, rawQuery string, status int, err error) {
	s.ObserveFrom("", start, method, path, rawQuery, status, err)
}

// ObserveFrom is Observe for a call relayed from a WSL distro (#656).
func (s *Switch) ObserveFrom(origin string, start time.Time, method, path, rawQuery string, status int, err error) {
	s.mu.Lock()
	log := s.reconcileLocked()
	s.mu.Unlock()

	if log == nil {
		return
	}
	log.ObserveFrom(origin, start, method, path, rawQuery, status, err)
}

// reconcileLocked brings the open writer into line with the setting and
// returns the logger to use, or nil when auditing is off.
func (s *Switch) reconcileLocked() *Logger {
	want := s.Enabled != nil && s.Enabled()

	switch {
	case want && s.log == nil:
		now := s.clock()
		if !s.failedAt.IsZero() && now.Sub(s.failedAt) < s.retry {
			return nil
		}
		w, err := s.Open()
		if err != nil {
			// Stay off rather than pretend: a sink that swallows events is
			// indistinguishable from one that has nothing to record. Only the
			// first failure is reported; a retry that fails the same way adds
			// nothing to the supervisor log.
			first := s.failedAt.IsZero()
			s.failedAt = now
			if first {
				s.retry = openRetryMin
			} else {
				s.retry = min(s.retry*2, openRetryMax)
			}
			if first && s.OnChange != nil {
				s.OnChange(false, err)
			}
			return nil
		}
		s.failedAt, s.retry = time.Time{}, 0
		s.writeFailing.Store(false)
		s.w, s.log = w, New(w)
		s.log.onWrite = s.writeResult
		if s.OnChange != nil {
			s.OnChange(true, nil)
		}
	case !want && s.log != nil:
		s.closeLocked()
		if s.OnChange != nil {
			s.OnChange(false, nil)
		}
	case !want:
		// Turning the setting off clears a previous open failure, so fixing
		// the cause and turning it back on gets a fresh attempt at once.
		s.failedAt, s.retry = time.Time{}, 0
	}
	return s.log
}

func (s *Switch) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// writeResult hears the outcome of every record written, and reports the
// edges: the first failure of a run, and the write that works again.
func (s *Switch) writeResult(err error) {
	if err != nil {
		if s.writeFailing.CompareAndSwap(false, true) && s.OnWriteError != nil {
			s.OnWriteError(err)
		}
		return
	}
	if s.writeFailing.CompareAndSwap(true, false) && s.OnWriteError != nil {
		s.OnWriteError(nil)
	}
}

// Close releases the destination. Safe to call when auditing is off.
func (s *Switch) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closeLocked()
}

func (s *Switch) closeLocked() error {
	if s.w == nil {
		s.log = nil
		return nil
	}
	err := s.w.Close()
	s.w, s.log = nil, nil
	return err
}

// Sinks fans each observation out to several sinks, for the bridge, which
// takes one: the file log and the Event Log (#585) are two Switches, each
// following its own setting.
type Sinks []*Switch

// Observe passes the call to every sink.
func (ss Sinks) Observe(start time.Time, method, path, rawQuery string, status int, err error) {
	ss.ObserveFrom("", start, method, path, rawQuery, status, err)
}

// ObserveFrom passes a call relayed from a WSL distro to every sink.
func (ss Sinks) ObserveFrom(origin string, start time.Time, method, path, rawQuery string, status int, err error) {
	for _, s := range ss {
		s.ObserveFrom(origin, start, method, path, rawQuery, status, err)
	}
}

// Close closes every sink and returns the first error.
func (ss Sinks) Close() error {
	var first error
	for _, s := range ss {
		if err := s.Close(); err != nil && first == nil {
			first = err
		}
	}
	return first
}
