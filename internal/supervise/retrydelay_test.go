package supervise

import (
	"testing"
	"time"
)

// Two writers waiting the same time after every collision collide again. The
// delays must grow, vary between callers, and still add up to little enough
// that the supervisor can afford the worst case.
func TestRetryDelayGrowsVariesAndIsBounded(t *testing.T) {
	var worst time.Duration
	ceiling := writeBackoff
	for attempt := 0; attempt < writeRetries-1; attempt++ {
		seen := map[time.Duration]bool{}
		for i := 0; i < 200; i++ {
			d := retryDelay(attempt)
			if d < ceiling/2 || d > ceiling {
				t.Fatalf("retryDelay(%d) = %v, want between %v and %v", attempt, d, ceiling/2, ceiling)
			}
			seen[d] = true
		}
		if len(seen) < 2 {
			t.Errorf("retryDelay(%d) never varies", attempt)
		}
		worst += ceiling
		ceiling = min(ceiling*2, maxWriteBackoff)
	}
	if limit := 1200 * time.Millisecond; worst > limit {
		t.Errorf("a write that never succeeds waits up to %v, want at most %v", worst, limit)
	}
}
