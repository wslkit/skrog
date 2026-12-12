package relocate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wslkit/skrog/internal/wsl"
)

// mover models `wsl --manage --move` as measured on WSL 3.1.0 (#613): it
// fails with ERROR_SHARING_VIOLATION while the VM holds the disk, refuses a
// target that already has a disk, and otherwise moves the file and updates
// the registration. A failure changes nothing.
type mover struct {
	base       string // where WSL has the distro registered
	heldFor    int    // attempts that see the disk still held
	attempts   int
	err        error  // fails every attempt, after heldFor
	misreg     string // on "success", registers here instead
	lieSuccess bool   // reports success without moving anything
}

func heldErr() error {
	return &wsl.ExecError{Args: []string{"--manage"}, Err: errors.New("exit status 0xffffffff"),
		Output: "The process cannot access the file because it is being used by another process.",
		Code:   "Wsl/Service/MoveDistro/ERROR_SHARING_VIOLATION"}
}

func (m *mover) move(_ context.Context, _, dir string) error {
	m.attempts++
	if m.attempts <= m.heldFor {
		return heldErr()
	}
	if m.err != nil {
		return m.err
	}
	if m.lieSuccess {
		return nil
	}
	if _, err := os.Stat(filepath.Join(dir, DiskName)); err == nil {
		return &wsl.ExecError{Err: errors.New("exit status 0xffffffff"), Code: "Wsl/Service/MoveDistro/ERROR_ALREADY_EXISTS"}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.Rename(filepath.Join(m.base, DiskName), filepath.Join(dir, DiskName)); err != nil {
		return err
	}
	m.base = dir
	if m.misreg != "" {
		m.base = m.misreg
	}
	return nil
}

// fast wires the harness for --fast on a WSL that can move.
func fast(h *harness) *mover {
	m := &mover{base: h.from}
	h.r.Move = m.move
	h.r.BasePath = func(string) (string, error) { return m.base, nil }
	h.r.CanMove = true
	h.r.WSLVersion = "3.1.0.0"
	h.r.pause = func(context.Context, time.Duration) bool { return true }
	return m
}

func fastOpts(h *harness) Options {
	o := h.opts()
	o.Fast = true
	return o
}

func TestFastMovesInPlace(t *testing.T) {
	h := newHarness(t, roomy)
	m := fast(h)
	m.heldFor = 3 // the VM takes a while to let go

	o := fastOpts(h)
	o.Restart = true
	rep, err := h.r.Run(context.Background(), o)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if rep.Method != MethodMove || rep.FallbackReason != "" {
		t.Errorf("method = %q (%q), want move", rep.Method, rep.FallbackReason)
	}
	if h.w.imported || h.w.unregistered {
		t.Error("the fast path exported or unregistered")
	}
	if _, err := os.Stat(filepath.Join(h.to, DiskName)); err != nil {
		t.Errorf("disk not at the target: %v", err)
	}
	if _, err := os.Stat(h.from); !os.IsNotExist(err) {
		t.Errorf("empty old dir left behind: %v", err)
	}
	if h.committed != h.to || !h.started || !rep.Restarted {
		t.Errorf("committed=%q started=%v restarted=%v", h.committed, h.started, rep.Restarted)
	}
	if rep.MovedBytes == 0 || rep.NeedBytes != roomy.size {
		t.Errorf("movedBytes=%d needBytes=%d, want >0 and the disk once", rep.MovedBytes, rep.NeedBytes)
	}
	if _, err := os.Stat(filepath.Join(h.to, stagingDir)); !os.IsNotExist(err) {
		t.Error("the fast path staged an archive")
	}
}

func TestFastNeedsOnlyOneDiskOfSpace(t *testing.T) {
	// Room for the disk once, not twice: only the move fits.
	vol := fakeVolume{free: 3 << 20, size: 2 << 20}
	h := newHarness(t, vol)
	fast(h)
	if _, err := h.r.Plan(fastOpts(h)); err != nil {
		t.Errorf("fast plan: %v", err)
	}
	var short *ErrNotEnoughSpace
	if _, err := h.r.Plan(h.opts()); !errors.As(err, &short) {
		t.Errorf("export plan: %v, want ErrNotEnoughSpace", err)
	}
}

func TestFastFallsBackBeforeTouchingAnything(t *testing.T) {
	cases := map[string]func(h *harness, m *mover){
		"old WSL": func(h *harness, _ *mover) { h.r.CanMove = false; h.r.WSLVersion = "3.0.5.0" },
		"others running": func(h *harness, _ *mover) {
			h.w.list = []wsl.Distro{{Name: "skrog-engine", State: "Stopped"}, {Name: "Ubuntu", State: "Running"}}
		},
		"no mover": func(h *harness, _ *mover) { h.r.Move = nil },
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, roomy)
			m := fast(h)
			setup(h, m)

			o := fastOpts(h)
			o.DryRun = true
			plan, err := h.r.Run(context.Background(), o)
			if err != nil {
				t.Fatalf("dry run: %v", err)
			}
			if plan.Method != MethodExport || plan.FallbackReason == "" {
				t.Errorf("dry run method = %q reason %q, want export with a reason", plan.Method, plan.FallbackReason)
			}

			rep, err := h.r.Run(context.Background(), fastOpts(h))
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if m.attempts != 0 {
				t.Errorf("tried to move %d time(s)", m.attempts)
			}
			if rep.Method != MethodExport || !h.w.imported || rep.FallbackReason != plan.FallbackReason {
				t.Errorf("method=%q imported=%v reason=%q", rep.Method, h.w.imported, rep.FallbackReason)
			}
		})
	}
	h := newHarness(t, roomy)
	fast(h)
	h.r.CanMove, h.r.WSLVersion = false, "3.0.5.0"
	rep, _ := h.r.Plan(fastOpts(h))
	if !strings.Contains(rep.FallbackReason, "3.0.5.0") {
		t.Errorf("reason does not name the WSL version: %q", rep.FallbackReason)
	}
}

func TestFastFallsBackWhenTheMoveFailsCleanly(t *testing.T) {
	for name, m0 := range map[string]mover{
		"disk never released": {heldFor: 1000},
		"move refused":        {err: errors.New("exit status 0xffffffff: Access is denied.")},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, roomy)
			m := fast(h)
			m.heldFor, m.err = m0.heldFor, m0.err

			rep, err := h.r.Run(context.Background(), fastOpts(h))
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if rep.Method != MethodExport || !h.w.imported || h.committed != h.to {
				t.Errorf("method=%q imported=%v committed=%q", rep.Method, h.w.imported, h.committed)
			}
			if rep.FallbackReason == "" {
				t.Error("no fallback reason")
			}
			// Bounded: 90 s at 5 s per retry is 18 waits, plus the first try.
			if m0.heldFor > 0 && m.attempts > int(DefaultMoveWait/movePoll)+1 {
				t.Errorf("%d attempts, want the wait bounded", m.attempts)
			}
		})
	}
}

func TestFastFallbackStillChecksSpace(t *testing.T) {
	// The move fits; its fallback does not. The engine must be left alone.
	vol := fakeVolume{free: 3 << 20, size: 2 << 20}
	h := newHarness(t, vol)
	m := fast(h)
	m.heldFor = 1000

	_, err := h.r.Run(context.Background(), fastOpts(h))
	var short *ErrNotEnoughSpace
	if !errors.As(err, &short) || !strings.Contains(err.Error(), "unchanged at") {
		t.Fatalf("err = %v, want not-enough-space saying the engine is unchanged", err)
	}
	if h.w.unregistered || h.committed != "" {
		t.Error("the engine was touched")
	}
	if _, err := os.Stat(filepath.Join(h.from, DiskName)); err != nil {
		t.Errorf("old disk gone: %v", err)
	}
}

func TestFastStopsWhenTheMoveLeavesAnUnclearState(t *testing.T) {
	cases := map[string]func(h *harness, m *mover){
		"registered elsewhere": func(h *harness, m *mover) { m.misreg = filepath.Join(filepath.Dir(h.to), "elsewhere") },
		"success without a disk": func(_ *harness, m *mover) {
			m.lieSuccess = true
		},
		"failed after moving": func(h *harness, m *mover) {
			m.err = errors.New("exit status 0xffffffff")
			m.base = h.to // as if WSL re-registered and then failed
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, roomy)
			m := fast(h)
			setup(h, m)
			if name == "success without a disk" {
				// Registered at the target, but nothing moved.
				h.r.BasePath = func(string) (string, error) { return h.to, nil }
			}

			_, err := h.r.Run(context.Background(), fastOpts(h))
			var unclear *ErrMoveUnclear
			if !errors.As(err, &unclear) {
				t.Fatalf("err = %v, want ErrMoveUnclear", err)
			}
			if h.w.imported || h.w.unregistered || h.committed != "" {
				t.Errorf("acted on an unclear state: imported=%v unregistered=%v committed=%q",
					h.w.imported, h.w.unregistered, h.committed)
			}
			if !strings.Contains(err.Error(), "deleted nothing") {
				t.Errorf("message does not reassure: %v", err)
			}
		})
	}
}

func TestFastInterruptedWhileWaiting(t *testing.T) {
	h := newHarness(t, roomy)
	m := fast(h)
	m.heldFor = 1000
	ctx, cancel := context.WithCancel(context.Background())
	h.r.pause = func(context.Context, time.Duration) bool { cancel(); return false }

	_, err := h.r.Run(ctx, fastOpts(h))
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "unchanged at") {
		t.Fatalf("err = %v, want an interruption that says nothing changed", err)
	}
	if h.w.imported || h.committed != "" {
		t.Error("fell back after an interrupt")
	}
}
