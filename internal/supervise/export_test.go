package supervise

import (
	"context"
	"time"
)

// SetClockForTest makes the idle clock read now instead of the wall clock, so
// a test decides how much time has passed rather than sleeping and hoping a
// loaded runner keeps up (#589).
func (s *Supervisor) SetClockForTest(now func() time.Time) { s.clock = now }

// SetReadFileForTest swaps the reader the serve record goes through, so a
// test can make it fail; the returned func restores os.ReadFile.
func SetReadFileForTest(f func(string) ([]byte, error)) (restore func()) {
	old := readFile
	readFile = f
	return func() { readFile = old }
}

// ReadRetriesForTest is how many reads a failing record gets.
const ReadRetriesForTest = readRetries

// TickForTest runs one reconcile pass; the idle tests drive ticks directly
// instead of racing a real ticker.
func (s *Supervisor) TickForTest(ctx context.Context) { s.tick(ctx) }

// PruningForTest reports whether an automatic prune is in flight, so the
// shutdown tests (#423) can wait for one to start rather than sleeping and
// hoping.
func (s *Supervisor) PruningForTest() bool { return s.pruning.Load() }
