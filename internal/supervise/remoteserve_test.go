package supervise_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wslkit/skrog/internal/supervise"
)

// Remote clients of `skrog serve` never cross the supervisor's pipe, so the
// pipe says the engine is quiet while a remote build is running (#520). The
// serve record is what vetoes the stop.
func TestIdleStopWaitsForRemoteClients(t *testing.T) {
	s, e, _, dir := idleSup(t)
	if err := supervise.WriteRemoteServe(dir, supervise.RemoteServe{At: time.Now(), ActiveConns: 1}); err != nil {
		t.Fatal(err)
	}
	runTicks(s, 3, 60*time.Millisecond)
	if _, stops := e.counts(); stops != 0 {
		t.Fatalf("idle-stopped %d times with a remote client connected, want 0", stops)
	}
}

// fakeClock is the idle clock under a test's control (#589): the quiet window
// is decided by the time the test says has passed, not by how long a loaded
// runner took between two calls.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock { return &fakeClock{t: time.Now()} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// clockedIdleSup is idleSup on a fake clock with a realistic 5m timeout,
// with the engine already up and aged past it -- so the only thing that can
// keep it running is what the test sets up next.
func clockedIdleSup(t *testing.T) (*supervise.Supervisor, *fakeEngine, string, *fakeClock) {
	t.Helper()
	s, e, _, dir := idleSup(t)
	clk := newFakeClock()
	s.SetClockForTest(clk.Now)
	s.IdleTimeout = func() time.Duration { return 5 * time.Minute }
	s.TickForTest(context.Background()) // up; upSince = clk.Now()
	clk.Advance(6 * time.Minute)
	return s, e, dir, clk
}

// When the last remote connection closes, the quiet window starts then --
// not at the last LOCAL activity, which may be an hour ago.
//
// On the fake clock (#589). The real-time version flaked on a loaded arm64
// runner: it needed a write and a tick to land inside a 300 ms window.
func TestRemoteActivityRestartsTheQuietWindow(t *testing.T) {
	s, e, dir, clk := clockedIdleSup(t)
	closedAt := clk.Now()
	// serve rewrites its record every RemoteServeInterval; At is that
	// heartbeat, LastActivity is when the connection closed.
	beat := func() {
		t.Helper()
		if err := supervise.WriteRemoteServe(dir, supervise.RemoteServe{At: clk.Now(), LastActivity: closedAt}); err != nil {
			t.Fatal(err)
		}
	}

	beat()
	s.TickForTest(context.Background())
	if _, stops := e.counts(); stops != 0 {
		t.Fatal("idle-stopped right after a remote connection closed")
	}

	clk.Advance(4 * time.Minute)
	beat()
	s.TickForTest(context.Background())
	if _, stops := e.counts(); stops != 0 {
		t.Fatal("idle-stopped 4m after the last remote activity, inside a 5m timeout")
	}

	clk.Advance(2 * time.Minute)
	beat()
	s.TickForTest(context.Background())
	if _, stops := e.counts(); stops != 1 {
		t.Errorf("stopped %d times one full timeout after the last remote activity, want 1", stops)
	}
}

// A record that exists but cannot be read is not "no remote clients" (#589).
// On Windows a read can fail for a moment -- a scanner, or the writer's own
// rename -- and treating that as an empty record would idle-stop the engine
// under a remote build. It must veto instead; but only while a record could
// still be fresh, or an unreadable file would keep the engine up forever.
func TestUnreadableRemoteServeRecordVetoesIdleStop(t *testing.T) {
	s, e, dir, clk := clockedIdleSup(t)
	if err := supervise.WriteRemoteServe(dir, supervise.RemoteServe{At: clk.Now(), ActiveConns: 1}); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	defer supervise.SetReadFileForTest(func(string) ([]byte, error) {
		calls.Add(1)
		return nil, errors.New("The process cannot access the file because it is being used by another process.")
	})()

	s.TickForTest(context.Background())
	if _, stops := e.counts(); stops != 0 {
		t.Fatal("idle-stopped while the serve record could not be read")
	}
	if got := calls.Load(); got != supervise.ReadRetriesForTest {
		t.Errorf("read %d times before giving up, want %d", got, supervise.ReadRetriesForTest)
	}

	clk.Advance(25 * time.Second)
	s.TickForTest(context.Background())
	if _, stops := e.counts(); stops != 0 {
		t.Fatal("idle-stopped 25s into an unreadable record; a fresh one is good for 30s")
	}

	clk.Advance(10 * time.Second)
	s.TickForTest(context.Background())
	if _, stops := e.counts(); stops != 1 {
		t.Errorf("stopped %d times with the record unreadable for 35s, want 1: "+
			"an unreadable file must not hold the engine up forever", stops)
	}
}

// A read that fails and then succeeds is the transient case retries are for:
// the record is used, not vetoed on. The record says the last remote client
// left long ago, so reading it means a stop, and failing to means a veto.
func TestRemoteServeReadRetriesPastATransientFailure(t *testing.T) {
	s, e, dir, clk := clockedIdleSup(t)
	if err := supervise.WriteRemoteServe(dir, supervise.RemoteServe{
		At: clk.Now(), LastActivity: clk.Now().Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	defer supervise.SetReadFileForTest(func(name string) ([]byte, error) {
		if calls.Add(1) <= 2 {
			return nil, errors.New("sharing violation")
		}
		return os.ReadFile(name)
	})()

	s.TickForTest(context.Background())
	if _, stops := e.counts(); stops != 1 {
		t.Errorf("stopped %d times; the third read succeeded and the record says idle, want 1", stops)
	}
	if got := calls.Load(); got != 3 {
		t.Errorf("read %d times, want 3", got)
	}
}

// No record is the normal state -- nothing is being served -- and must cost
// one read, not a round of retries under the supervisor's mutex every tick.
func TestMissingRemoteServeRecordIsNotRetried(t *testing.T) {
	s, e, _, _ := clockedIdleSup(t)
	var calls atomic.Int32
	defer supervise.SetReadFileForTest(func(name string) ([]byte, error) {
		calls.Add(1)
		return os.ReadFile(name)
	})()

	s.TickForTest(context.Background())
	if got := calls.Load(); got != 1 {
		t.Errorf("read %d times with no record, want 1", got)
	}
	if _, stops := e.counts(); stops != 1 {
		t.Errorf("stopped %d times with no record and an idle engine, want 1", stops)
	}
}

// A `skrog serve` killed hard cannot withdraw its record; the heartbeat
// stopping is what retires it, so a dead serve does not hold the engine awake
// forever.
func TestStaleRemoteServeRecordIsIgnored(t *testing.T) {
	s, e, _, dir := idleSup(t)
	if err := supervise.WriteRemoteServe(dir, supervise.RemoteServe{
		At: time.Now().Add(-time.Minute), ActiveConns: 3,
	}); err != nil {
		t.Fatal(err)
	}
	runTicks(s, 3, 60*time.Millisecond)
	if _, stops := e.counts(); stops != 1 {
		t.Errorf("stopped %d times with only a stale serve record, want 1", stops)
	}
}

func TestRemoteServeRecordRoundTripAndClear(t *testing.T) {
	dir := t.TempDir()
	if _, ok := supervise.ReadRemoteServe(dir); ok {
		t.Fatal("a record with nothing written")
	}
	now := time.Now()
	if err := supervise.WriteRemoteServe(dir, supervise.RemoteServe{At: now, ActiveConns: 2}); err != nil {
		t.Fatal(err)
	}
	r, ok := supervise.ReadRemoteServe(dir)
	if !ok || r.ActiveConns != 2 {
		t.Errorf("read back %+v, %v", r, ok)
	}
	if err := supervise.ClearRemoteServe(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "remote-serve.json")); !os.IsNotExist(err) {
		t.Errorf("record still present after clear: %v", err)
	}
	// A torn or foreign file is "no record", never a panic or a veto.
	os.WriteFile(filepath.Join(dir, "remote-serve.json"), []byte("{not json"), 0o644)
	if _, ok := supervise.ReadRemoteServe(dir); ok {
		t.Error("an unparsable record counted")
	}
}
