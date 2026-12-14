package supervise

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wslkit/skrog/internal/wsl"
)

// Engine is what the supervisor drives. The seam matches what the provisioner
// and wsl packages already offer, and lets the loop be tested without WSL.
type Engine interface {
	// Running reports whether the engine socket answers.
	//
	// The error is the third answer, and it is load-bearing (#437). Before it
	// existed, both implementations collapsed a failed probe into false — and
	// the reconciler's next move after false is to START the engine. So a
	// wedged wslservice, a WSL update mid-flight, or any transient probe
	// failure read as "the engine is down" and provoked a start of an engine
	// that was probably running fine.
	//
	// Return (false, nil) only for "definitely not running". Anything you
	// could not determine is an error, and the reconciler will do nothing at
	// all that tick rather than guess.
	Running(ctx context.Context) (bool, error)
	// Start brings the engine up (idempotent; provisioner.StartEngine).
	Start(ctx context.Context) error
	// Reapply re-applies the state a RUNNING engine does not own (#501): the
	// binfmt_misc handlers, the shared socket bind, the in-distro agent.
	//
	// Separate from Start on purpose. The reconciler's contract is that it
	// starts the engine only when the engine is DOWN, and several tests assert
	// exactly that by counting Start calls. Overloading Start to also mean
	// "repair a healthy engine" would make "the loop restarted the engine"
	// unanswerable -- from the tests and from the log alike.
	Reapply(ctx context.Context) error
	// Stop terminates the engine's own distro — and only that distro. Stopping
	// anything wider (another distro, wsl --shutdown) is off the table by
	// design: Skrog shares the machine (PLAN §02, the Docker Desktop incident
	// on #35).
	Stop(ctx context.Context) error
}

// DistroProber is implemented by an Engine that can tell whether its DISTRO is
// running, apart from whether dockerd answers (#518).
//
// Running collapses the two: a stopped distro and a dead dockerd in a running
// distro both read as (false, nil). They mean different things. A dead daemon
// in a live distro is a crash, and restarting it is the repair. A distro that
// stopped while the daemon was healthy was stopped from OUTSIDE -- `wsl
// --shutdown`, `wsl --terminate skrog-engine` -- and restarting it undoes what
// someone just did on purpose. An Engine without this method keeps the old
// behaviour: every down engine is restarted.
type DistroProber interface {
	DistroRunning(ctx context.Context) (bool, error)
}

// distroProbeTimeout bounds the distro-state question, which is asked under mu.
// It is a listing (the COM fast path, or `wsl --list`), not an exec, so it is
// quick when WSL is healthy; the bound is for when it is not, and an answer
// that does not come in time falls back to restarting, as before #518.
const distroProbeTimeout = 10 * time.Second

// Config tunes the loop. Zero values get defaults.
type Config struct {
	// StateDir is where the desired state is read from.
	StateDir string
	// Interval between health checks. Also bounds how quickly a CLI-written
	// desired-state change is noticed. Default 3s.
	Interval time.Duration
	// BackoffMax caps the restart backoff. Default 60s.
	BackoffMax time.Duration
}

func (c Config) interval() time.Duration {
	if c.Interval <= 0 {
		return 3 * time.Second
	}
	return c.Interval
}

func (c Config) backoffMax() time.Duration {
	if c.BackoffMax <= 0 {
		return 60 * time.Second
	}
	return c.BackoffMax
}

// Activity reports bridge traffic, for idle detection. pipeproxy.Server
// implements it.
type Activity interface {
	// ActiveConns is how many client connections are open right now.
	ActiveConns() int
	// LastActivity is when a connection last opened or closed; the zero time
	// if there has been none.
	LastActivity() time.Time
}

// Supervisor reconciles the engine with the desired state.
type Supervisor struct {
	Engine Engine
	Config Config
	Log    *slog.Logger

	// Activity feeds idle detection (#41). Nil disables idle stops.
	Activity Activity

	// IdleTimeout is read every tick, so `skrog config set idle-timeout`
	// takes effect without a restart. Nil or a zero return disables idle
	// stops.
	IdleTimeout func() time.Duration

	// Busy reports whether the engine has running containers. Idle stops
	// require a definite "no": nil, an error, or true all veto the stop,
	// because stopping the engine kills whatever runs in it.
	Busy func(ctx context.Context) (bool, error)

	// Hook fires a lifecycle event (#70). It must return promptly — the caller
	// runs the user's script time-bounded and off the reconciler — so it never
	// blocks a tick or the mutex. Nil disables hooks.
	Hook func(event string)

	// PrunePolicy is the automatic-prune settings, read every tick so
	// `skrog config set prune.every` takes effect without a restart. Nil, or
	// a zero Every, disables automatic pruning — which is the default.
	PrunePolicy func() PrunePolicy

	// Prune reclaims disk and reports what it freed. Nil disables automatic
	// pruning regardless of policy, so a caller that has not wired an engine
	// client cannot accidentally schedule deletions it cannot perform.
	Prune func(ctx context.Context, p PrunePolicy) (reclaimed uint64, err error)

	// pruning guards against a second prune starting while one is still
	// running. A prune runs OFF the reconciler (it can take minutes, and the
	// tick holds mu across a cold start), so the tick needs a way to see that
	// one is already in flight without taking a lock the prune also wants.
	pruning atomic.Bool
	// pruneWG lets shutdown wait for a prune in flight (#423). The guard above
	// answers "is one running" for the reconciler; this answers "has it
	// finished" for Run, which previously returned while a `docker system
	// prune -a` was still deleting.
	pruneWG sync.WaitGroup

	// lastUp is the engine health the reconciler saw on its most recent tick.
	// Atomic rather than guarded by mu on purpose: readers must never block on
	// the reconciler, which holds mu across a slow engine start (#192).
	lastUp atomic.Bool

	// mu serializes tick and Demand: a cold start must not race the
	// reconciler's own view of why the engine is down.
	mu sync.Mutex
	// startGen counts engine starts. tick probes OUTSIDE mu (#437), so a
	// Demand can cold-start the engine in the window between the probe and
	// the decision; the counter is how tick notices its reading went stale
	// and defers to the next one. Guarded by mu.
	startGen uint64
	// idleStopped mirrors the engine-state file; kept in memory so the tick
	// can tell "down because I idled it" from "down unexpectedly" without
	// re-reading, and re-adopted from the file after a supervisor restart.
	idleStopped bool
	// heldLogged keeps a maintenance hold (#486) from restating itself on
	// every tick. A hold lasts minutes and a tick is seconds; the events worth
	// a line are that it began and that it ended.
	heldLogged bool
	// lifecycle and startedAt feed `skrog status --stats` (#179): counters the
	// CLI cannot derive, because only this process sees the transitions.
	lifecycle Lifecycle
	startedAt time.Time
	// upSince anchors the idle clock: a freshly started engine with no
	// traffic yet must age past the timeout before it can be idled.
	upSince time.Time
	// clock is the idle clock's time source; nil is time.Now. Tests set it
	// so the quiet window is decided by the time they say, not by how long
	// a loaded CI runner took between two calls (#589).
	clock func() time.Time
	// remoteUnreadableSince is when the `skrog serve` record started failing
	// to read; zero while it reads fine or is absent (#589).
	remoteUnreadableSince time.Time

	// lastVeto dedupes the "idle stop deferred" log: one line per reason
	// streak, so a user asking "why is my engine not idling?" gets an answer
	// without the log drowning in per-tick repeats.
	lastVeto string

	// sawUp is true while THIS process has watched the engine run with desired
	// running, and nothing since has explained a stop (#518). It is what makes
	// "the distro stopped under us" a judgement about a CHANGE, never about a
	// state: a supervisor that just started (logon, `restart --supervisor`, the
	// watchdog), one that honoured a stop request, one that was held, and one
	// that has already decided a down engine was a crash all have it false --
	// and so all of them restart a down engine, exactly as before. Guarded by
	// mu.
	sawUp bool

	// startReq is the last start-request token this process has acted on. A
	// different one on disk is a `skrog start` it has not seen yet, and that
	// overrides any outside-stop verdict: the user asked for the engine to run
	// after whatever stopped it. Guarded by mu.
	startReq string

	// failures counts consecutive start failures, for backoff.
	failures int
	// failureRecorded is whether start-failure.json is on disk (#609), so the
	// healthy path removes it once rather than on every tick.
	failureRecorded bool
	// failureSwept is set once the first success has removed any record a
	// previous supervisor left (one that was failing before a reboot, say).
	failureSwept bool
	// nextTry is the earliest moment another start attempt is allowed.
	nextTry time.Time
}

// Lifecycle event names passed to Hook and used as the "hook.<event>" config
// suffix. Kept as plain strings so cmd and config agree without importing this
// package's constants across the boundary.
const (
	HookPostStart  = "post-start"
	HookPreStop    = "pre-stop"
	HookOnIdleStop = "on-idle-stop"
	HookOnWake     = "on-wake"
)

// fireHook dispatches a lifecycle event. Hook is expected to return promptly
// (it runs the actual script off-thread and time-bounded), so this is safe to
// call while holding s.mu.
func (s *Supervisor) fireHook(event string) {
	if s.Hook != nil {
		s.Hook(event)
	}
}

// veto records why an idle stop did not happen, logging only when the reason
// changes. Caller holds s.mu.
func (s *Supervisor) veto(reason string, kv ...any) {
	if s.lastVeto == reason {
		return
	}
	s.lastVeto = reason
	s.log().Info("idle stop deferred", append([]any{"reason", reason}, kv...)...)
}

// now is the idle clock's current time.
func (s *Supervisor) now() time.Time {
	if s.clock != nil {
		return s.clock()
	}
	return time.Now()
}

func (s *Supervisor) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

// Run reconciles until the context ends. It never returns an error for the
// engine being down — that is a condition to repair, not a reason to exit.
// A dockerd crash is restarted; a distro stopped from outside is left down
// until demand (#518). Whether a sleep/resume ever stops the distro is not
// measured: if it does, the next docker command wakes the engine, and
// containers with a restart policy wait for that rather than coming back on
// their own.
func (s *Supervisor) Run(ctx context.Context) {
	s.mu.Lock()
	s.startedAt = time.Now()
	// A request left from before this process has nothing to override: a
	// fresh supervisor never saw the engine run, so it starts a down one
	// anyway.
	s.startReq = readStartRequest(s.Config.StateDir)
	s.mu.Unlock()

	t := time.NewTicker(s.Config.interval())
	defer t.Stop()

	// A second, much faster ticker that only looks at the two state FILES
	// (#398).
	//
	// tick() is expensive: Engine.Running is a wsl exec, ~165 ms on a warm
	// distro and seconds on a cold one, so the health interval cannot simply
	// be shortened. But the cost of noticing `skrog start` is an os.ReadFile
	// of a few bytes, and paying the health interval to learn about it meant
	// the user waited up to a full interval before anything began — measured
	// as ~3 s of a 6.6-9.4 s start, spent doing nothing at all.
	//
	// So: poll the files often, reconcile only when they have CHANGED. A
	// steady machine does the same amount of engine probing as before.
	poke := time.NewTicker(pokeInterval)
	defer poke.Stop()

	// Reconcile immediately rather than waiting out the first tick: the
	// supervisor usually starts at logon, and the user is waiting.
	s.tick(ctx)
	seen := s.readIntent()
	for {
		select {
		case <-ctx.Done():
			s.log().Info("supervisor stopping", "reason", ctx.Err())
			s.waitForPrune()
			return
		case <-t.C:
			s.tick(ctx)
			seen = s.readIntent()
		case <-poke.C:
			// Only on a change, or this becomes the health loop it was
			// written to avoid becoming.
			if now := s.readIntent(); now != seen {
				seen = now
				s.tick(ctx)
			}
		}
	}
}

// pokeInterval is how often the supervisor checks whether the user has asked
// for something. Not configurable: it is two small file reads, and a knob here
// would only ever be turned the wrong way.
const pokeInterval = 250 * time.Millisecond

// intent is what the CLI has asked for, as the two files record it.
//
// Both matter, and watching only the first was the bug worth avoiding: `skrog
// start` on an IDLE-stopped engine leaves desired at "running" (idle never
// changed it) and instead deletes the engine-state marker. Watching desired
// alone would therefore see no change and make exactly the case that most
// needs waking wait out the full interval.
//
// The start-request token is the third, for the case where `skrog start`
// changes neither of the others: right after `wsl --shutdown`, before any tick
// has written the idle marker.
type intent struct {
	desired  Desired
	engine   EngineState
	startReq string
}

func (s *Supervisor) readIntent() intent {
	return intent{
		desired:  ReadDesired(s.Config.StateDir),
		engine:   ReadEngineState(s.Config.StateDir),
		startReq: readStartRequest(s.Config.StateDir),
	}
}

// consumeStartRequest reports whether a `skrog start` has happened since the
// last call, and marks it seen. Caller holds s.mu.
func (s *Supervisor) consumeStartRequest() bool {
	now := readStartRequest(s.Config.StateDir)
	if now == s.startReq {
		return false
	}
	s.startReq = now
	return true
}

// probeTimeout bounds one health probe. Generous: a cold `wsl.exe --list` on a
// loaded machine is not fast, and this is a ceiling for a probe that has
// stopped answering, not a latency target.
const probeTimeout = 60 * time.Second

func (s *Supervisor) tick(ctx context.Context) {
	// Someone else is driving (#486). Do nothing at all -- not even probe,
	// because the probe boots the distro it asks about, and booting the distro
	// is half of what the holder is trying to control.
	//
	// This is not a desired state and cannot be written as one. `skrog engine
	// upgrade` already sets desired=stopped, and honoring THAT is what made
	// the reconciler terminate the distro mid-copy, killing the exec doing the
	// copying. "Stop the engine" and "keep your hands off the distro" are
	// different instructions.
	//
	// Logged at most once per hold, because a hold lasts minutes and a tick is
	// seconds: the interesting events are that it started and that it ended,
	// not that it is still in force.
	if HoldActive(s.Config.StateDir) {
		if !s.heldLogged {
			s.heldLogged = true
			s.log().Info("maintenance hold in place; pausing reconciliation")
		}
		// Whatever the holder does to the distro is its business, so an engine
		// found down afterwards was not stopped from outside (#518): forget
		// having seen it up, and a down engine after the hold is restarted.
		s.mu.Lock()
		s.sawUp = false
		s.mu.Unlock()
		return
	}
	if s.heldLogged {
		s.heldLogged = false
		s.log().Info("maintenance hold released; resuming reconciliation")
	}

	// The probe runs OUTSIDE mu, and bounded (#437).
	//
	// It used to run under the lock with the supervisor's process-lifetime
	// context, so a wslservice that stopped answering parked the reconciler
	// forever WHILE HOLDING mu: every Demand() blocked, so every docker
	// command hung instead of failing, LifecycleSnapshot froze so the tray
	// could not even show the supervisor was stuck, and the poke loop never
	// ran again. The COM funnel made it worse, since every COM caller now
	// queues behind one thread.
	s.mu.Lock()
	gen := s.startGen
	s.mu.Unlock()

	probeCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	up, probeErr := s.Engine.Running(probeCtx)
	cancel()

	// The reconcile decision runs under mu; anything SLOW that falls out of it
	// runs after, with the lock released. See the adopted-engine branch.
	adopted := s.reconcileLocked(ctx, up, probeErr, gen)
	if !adopted {
		return
	}

	// Re-applying an adopted engine is four wsl round trips, and it must NOT
	// happen under mu (#437 all over again): a wslservice that stops answering
	// would park the reconciler while holding the lock, and every Demand --
	// every docker command -- would hang instead of failing. The probe above
	// is outside mu and bounded for exactly this reason; so is this.
	rctx, cancel := context.WithTimeout(ctx, reapplyTimeout)
	err := s.Engine.Reapply(rctx)
	cancel()
	if err != nil {
		s.log().Warn("could not re-apply settings to an adopted engine; "+
			"emulation handlers and the socket share may be missing", "error", err)
	}
}

// reapplyTimeout bounds the adopted-engine repair. Generous like probeTimeout,
// for the same reason -- a cold distro answers slowly -- but FINITE, which is
// the whole point.
const reapplyTimeout = 60 * time.Second

// reconcileLocked is the decision half of a tick. It reports whether the engine
// was ADOPTED on this tick, which is the one follow-up the caller must do with
// the lock released.
func (s *Supervisor) reconcileLocked(ctx context.Context, up bool, probeErr error, gen uint64) (adopted bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if probeErr != nil {
		// "Cannot tell" is not "down". Doing nothing leaves lastUp at the
		// last reading we trust, and the next tick asks again — which is
		// right, because the alternative is starting an engine that is
		// probably running.
		s.log().Warn("engine health probe failed; skipping this tick", "error", probeErr)
		return
	}
	if s.startGen != gen {
		// A Demand cold-started the engine while we were probing, so `up` is
		// describing a machine that no longer exists. Acting on it would log
		// "engine is down" about an engine somebody just started, and call
		// Start a second time. Start is idempotent, so this is a tidiness fix
		// rather than a correctness one -- but a spurious start in the log is
		// how an operator loses trust in the log.
		return
	}

	desired := ReadDesired(s.Config.StateDir)
	s.lastUp.Store(up)
	// Consumed on every reconcile, whatever the engine is doing, so a start
	// asked of a running engine is not saved up to wake a later idle stop.
	asked := s.consumeStartRequest()

	switch {
	case desired == DesiredRunning && !up:
		// Down on purpose? The file is the shared truth: this supervisor may
		// have idled the engine (idleStopped), or a previous incarnation did
		// (file says idle after a restart) — either way the engine stays down
		// until demand. Deleting the file is the wake-up poke (`skrog start`
		// does it), so a set flag with no file means someone asked.
		fileIdle := ReadEngineState(s.Config.StateDir) == EngineIdle
		if asked {
			// A `skrog start` is never an outside stop. And if it landed
			// while the verdict below was being reached, the idle marker was
			// written AFTER start cleared it, so clear it again here.
			s.sawUp = false
			if fileIdle {
				if err := WriteEngineState(s.Config.StateDir, EngineActive); err == nil {
					fileIdle = false
				}
			}
		}
		if fileIdle {
			s.idleStopped = true
			return // idle by design; Demand or a poke wakes it
		}
		if s.idleStopped {
			s.log().Info("idle marker removed; waking the engine")
			s.idleStopped = false
		}

		// Stopped from outside? Only asked about an engine this process saw
		// running, and only once: the verdict is latched, so a crash that sits
		// in backoff long enough for WSL to reap the idle distro is not later
		// mistaken for someone's `wsl --shutdown`.
		if s.sawUp {
			s.sawUp = false
			// The probe can take seconds; a `skrog start` arriving during it
			// wins.
			if s.distroStopped(ctx) && !s.consumeStartRequest() {
				// Treated as an idle stop, and written as one: the file is
				// what keeps the next tick from starting it, what `skrog
				// status` reports, and what Demand wakes from on the next
				// docker command.
				if err := WriteEngineState(s.Config.StateDir, EngineIdle); err != nil {
					s.log().Error("could not record the engine as idle; restarting it instead", "error", err)
				} else {
					s.idleStopped = true
					s.upSince = time.Time{}
					s.log().Info("the engine's WSL distro was stopped outside Skrog (wsl --shutdown or --terminate); " +
						"leaving it down until the next docker command")
					return
				}
			}
		}

		if time.Now().Before(s.nextTry) {
			return // still backing off
		}
		s.log().Warn("engine is down; starting it", "consecutiveFailures", s.failures)
		if err := s.startEngine(ctx); err != nil {
			s.failures++
			delay := s.backoff()
			s.nextTry = time.Now().Add(delay)
			s.log().Error("engine start failed",
				"error", err, "retryIn", delay, "consecutiveFailures", s.failures)
			s.noteStartFailed(err)
			return
		}
		s.failures = 0
		s.noteStartSucceeded()
		s.nextTry = time.Time{}
		s.startGen++ // #437: a concurrent probe's reading is now stale
		s.upSince = s.now()
		s.lifecycle.EngineStarts++
		if s.lifecycle.IdleStops > 0 && s.lifecycle.LastWakeAt.Before(s.lifecycle.LastIdleStopAt) {
			// Started after an idle stop: this is the wake half of the cycle,
			// and the gap between the two is what says whether idle-timeout is
			// set somewhere useful.
			s.lifecycle.LastWakeAt = time.Now()
		}
		s.log().Info("engine recovered")
		s.fireHook(HookPostStart)

	case desired == DesiredStopped && up:
		s.sawUp = false // the stop that follows is asked for, not from outside
		s.log().Info("desired state is stopped; stopping the engine")
		s.fireHook(HookPreStop)
		if err := s.stopEngine(ctx); err != nil {
			s.log().Error("engine stop failed", "error", err)
		}
		s.idleStopped = false
		WriteEngineState(s.Config.StateDir, EngineActive)

	case desired == DesiredStopped && !up:
		// Whatever brings the engine back from here -- `skrog start`, the end
		// of a restart, a daemon.json bounce, a snapshot restore -- is a start
		// request, not the aftermath of an outside stop (#518).
		s.sawUp = false
		// Stopped and down is the state the user asked for — but the path
		// into it may have gone through an idle stop, leaving the in-memory
		// flag set (#80: `skrog stop` clears the FILE, not this process's
		// memory). Clear it here, or a later Demand would treat the engine as
		// merely idle and resurrect what the user explicitly stopped.
		if s.idleStopped {
			s.idleStopped = false
			WriteEngineState(s.Config.StateDir, EngineActive)
		}

	case desired == DesiredRunning && up:
		// Healthy: a success observed by the loop also resets backoff, so one
		// bad patch (a WSL update mid-flight, say) does not tax the next.
		s.failures = 0
		s.noteStartSucceeded()
		s.nextTry = time.Time{}
		s.sawUp = true
		if s.upSince.IsZero() {
			// This supervisor did not start this engine -- it ADOPTED one that
			// was already running (#501). The watchdog restarting after a
			// crash, and logon autostart finding an engine still up, are both
			// this case.
			//
			// An adopted engine is healthy as a daemon and says nothing about
			// the state around it. binfmt_misc handlers are KERNEL state, the
			// socket share is a VM-level bind, and the agent is a separate
			// process: any of them can be gone while dockerd is perfectly
			// fine, and nothing else on this path would ever put them back.
			// The symptom is silent -- `emulation.platforms` still set, still
			// echoed by `skrog config get`, and `docker run --platform` still
			// failing with the exec format error it was turned on to remove.
			//
			// The repair itself happens in the CALLER, with mu released: it is
			// four wsl round trips, and a slow one must not park the
			// reconciler while holding the lock. Reporting it as a return
			// value rather than doing it here is the whole reason this
			// function was split out.
			//
			// upSince is set now, not after the repair, so a repair that hangs
			// cannot make the next tick try again -- once is the contract, and
			// paying four round trips at the health interval forever would be
			// a worse bug than the one this fixes. A table cleared later,
			// while this supervisor keeps running, is still only reported --
			// by `skrog doctor` (#480) -- not repaired.
			s.upSince = s.now()
			adopted = true
		}
		// A running engine can't be idle-stopped state; clear a stale marker
		// (someone started the engine by hand while the file said idle).
		if s.idleStopped || ReadEngineState(s.Config.StateDir) == EngineIdle {
			s.idleStopped = false
			WriteEngineState(s.Config.StateDir, EngineActive)
		}
		// Prune first: it only decides here and runs on its own goroutine, and
		// maybeIdleStop below refuses to stop an engine while that goroutine
		// is still working.
		s.maybePrune(ctx)
		s.maybeIdleStop(ctx)
	}
	return adopted
}

// distroStopped reports whether the engine's distro is definitely not running
// (#518). Anything short of a definite answer -- no DistroProber, a probe
// error, a timeout -- is false, which keeps the pre-#518 behaviour of
// restarting: guessing "stopped on purpose" wrongly leaves a crashed engine
// down, and that is the worse of the two mistakes. Caller holds s.mu.
func (s *Supervisor) distroStopped(ctx context.Context) bool {
	dp, ok := s.Engine.(DistroProber)
	if !ok {
		return false
	}
	pctx, cancel := context.WithTimeout(ctx, distroProbeTimeout)
	defer cancel()
	running, err := dp.DistroRunning(pctx)
	if err != nil {
		s.log().Warn("could not tell whether the engine's distro is running; treating the engine as crashed", "error", err)
		return false
	}
	return !running
}

// maybeIdleStop stops a healthy engine that nothing is using, returning its
// RAM to the machine (#41). Caller holds s.mu.
func (s *Supervisor) maybeIdleStop(ctx context.Context) {
	if s.Activity == nil || s.IdleTimeout == nil {
		return
	}
	timeout := s.IdleTimeout()
	if timeout <= 0 {
		s.lastVeto = ""
		return // idle stops are off (`idle-timeout off`)
	}
	if n := s.Activity.ActiveConns(); n > 0 {
		s.veto("open client connections", "conns", n)
		return
	}
	// Remote clients of `skrog serve` never cross this pipe, so its own
	// record is the only way to see them. Without it, an engine serving a
	// remote `docker build` -- which runs no containers -- was idle-stopped
	// mid-build.
	now := s.now()
	remote, state, err := readRemoteServe(s.Config.StateDir, now)
	if state == remoteUnreadable {
		// The record exists but could not be read, even after retries. That
		// is not "no remote clients": treating it so is how a transient
		// Windows sharing violation could idle-stop an engine under a remote
		// build (#589). A missed stop costs one tick; a wrong one kills the
		// build. So veto -- but only for as long as a record could still be
		// fresh. One unreadable for longer than that is retired the way a
		// stale heartbeat is, or a permanently unreadable file would keep
		// the engine up forever.
		if s.remoteUnreadableSince.IsZero() {
			s.remoteUnreadableSince = now
		}
		if now.Sub(s.remoteUnreadableSince) <= remoteServeStale {
			s.veto("the skrog serve record could not be read", "error", err)
			return
		}
	} else {
		s.remoteUnreadableSince = time.Time{}
	}
	serving := state == remoteFresh
	if serving && remote.ActiveConns > 0 {
		s.veto("remote clients connected through skrog serve", "conns", remote.ActiveConns)
		return
	}
	// An automatic prune runs off this goroutine and talks to the engine the
	// whole time (#393). Stopping it mid-sweep would fail the prune and leave
	// the reclaim half-done, and the bridge sees none of that traffic, so
	// nothing else here would notice.
	if s.pruning.Load() {
		s.veto("an automatic prune is running")
		return
	}
	// The idle clock starts at whichever is later: the last connection, or
	// the engine coming up — a fresh engine with no traffic yet still gets
	// its full timeout.
	quietSince := s.Activity.LastActivity()
	if s.upSince.After(quietSince) {
		quietSince = s.upSince
	}
	// A remote connection that just closed restarts the quiet window as a
	// local one does.
	if serving && remote.LastActivity.After(quietSince) {
		quietSince = remote.LastActivity
	}
	if quiet := now.Sub(quietSince); quiet < timeout {
		s.veto("waiting out the quiet window",
			"quiet", quiet.Round(time.Second), "idleTimeout", timeout)
		return
	}
	// Stopping the engine kills whatever runs in it, so idling requires a
	// definite "nothing is running": no probe, a probe error, or running
	// containers all veto.
	if s.Busy == nil {
		s.veto("no container probe wired")
		return
	}
	busy, err := s.busy(ctx)
	if err != nil {
		s.veto("container probe failed", "error", err)
		return
	}
	if busy {
		s.veto("containers are running")
		return
	}
	s.lastVeto = ""

	s.log().Info("bridge quiet and no containers running; stopping the engine until demand",
		"quiet", now.Sub(quietSince).Round(time.Second), "idleTimeout", timeout)
	if err := WriteEngineState(s.Config.StateDir, EngineIdle); err != nil {
		s.log().Error("could not record the idle state; leaving the engine running", "error", err)
		return
	}
	if err := s.stopEngine(ctx); err != nil {
		s.log().Error("idle stop failed", "error", err)
		WriteEngineState(s.Config.StateDir, EngineActive)
		return
	}
	s.idleStopped = true
	s.sawUp = false // this stop was ours
	s.lifecycle.IdleStops++
	s.lifecycle.LastIdleStopAt = time.Now()
	s.upSince = time.Time{}
	s.fireHook(HookOnIdleStop)
}

// Demand wakes an idle-stopped engine for an incoming connection, blocking
// until it is up; a no-op when the engine is not idle. The pipe server's
// dialer calls this before every engine dial, so the first `docker` command
// after an idle stop cold-starts the engine transparently.
//
// Two refusals, both from the v0.2.0 review: a stopped engine is the user's
// explicit intent and is never resurrected by traffic (#80 — background
// pollers like an IDE's Docker extension would otherwise flap it against the
// reconciler); and a failing engine is retried on the same backoff schedule
// the tick uses (#89 — without it, every queued connection serially paid a
// full failed StartTimeout while holding the lock).
func (s *Supervisor) Demand(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.idleStopped && ReadEngineState(s.Config.StateDir) != EngineIdle {
		return nil
	}
	if ReadDesired(s.Config.StateDir) == DesiredStopped {
		// Stopped beats idle: clear the leftover idle state so later ticks
		// and Demands agree, and refuse the wake.
		s.idleStopped = false
		WriteEngineState(s.Config.StateDir, EngineActive)
		return errors.New("engine is stopped; run `skrog start` to use it")
	}
	if time.Now().Before(s.nextTry) {
		return fmt.Errorf("engine start is backing off after %d failure(s); retrying by %s",
			s.failures, s.nextTry.Format("15:04:05"))
	}
	s.log().Info("connection while idle; cold-starting the engine")
	began := time.Now()
	if err := s.startEngine(ctx); err != nil {
		s.failures++
		delay := s.backoff()
		s.nextTry = time.Now().Add(delay)
		s.log().Error("cold start failed",
			"error", err, "retryIn", delay, "consecutiveFailures", s.failures)
		s.noteStartFailed(err)
		return err
	}
	s.failures = 0
	s.noteStartSucceeded()
	s.nextTry = time.Time{}
	s.startGen++ // #437: a tick probing right now is holding a stale reading
	// Cleared only after a successful start, so a second connection arriving
	// mid-start blocks on the mutex and then sees a running engine, rather
	// than racing ahead to dial an engine that is not up yet.
	s.idleStopped = false
	WriteEngineState(s.Config.StateDir, EngineActive)
	s.upSince = s.now()
	// Measured, not assumed: the issue asked for the real cold-start number.
	s.log().Info("engine cold-started on demand", "took", time.Since(began).Round(10*time.Millisecond))
	s.fireHook(HookOnWake)
	return nil
}

// backoff is exponential from 2s, capped: crash loops must not hammer WSL,
// but a transient failure (a sleep/resume race, a WSL update mid-flight) should
// be repaired in seconds, not minutes.
func (s *Supervisor) backoff() time.Duration {
	d := 2 * time.Second
	for i := 1; i < s.failures; i++ {
		d *= 2
		if d >= s.Config.backoffMax() {
			return s.Config.backoffMax()
		}
	}
	return d
}

// EngineStatus reports the engine state the reconciler last observed, in the
// same vocabulary `skrog status --json` uses: running, idle or stopped.
//
// The point is that it costs nothing. The reconciler probes the engine every
// tick regardless, so a reader -- the tray, through the published stats -- can
// have that answer instead of spawning a process to ask the same question
// again (#192). It reads an atomic and at most one small file, and never takes
// the reconciler's mutex.
func (s *Supervisor) EngineStatus() string {
	if s.lastUp.Load() {
		return "running"
	}
	if ReadEngineState(s.Config.StateDir) == EngineIdle {
		return "idle"
	}
	return "stopped"
}

// Serving reports whether a background reader may dial the engine right now
// without being the thing that boots it.
//
// Stricter than EngineStatus() == "running", on purpose. lastUp is what the
// reconciler saw on its LAST tick, so for up to one tick after an idle stop or
// a `skrog stop` it still says up -- and a background dial in that window goes
// to a stopped distro, where the socat fallback's wsl.exe boots it again (#82).
// The idle state is written before the engine is stopped and the desired state
// before the reconciler acts on it, so reading both closes that window from the
// side that matters. Two small file reads, and no mutex, like EngineStatus.
func (s *Supervisor) Serving() bool {
	if !s.lastUp.Load() {
		return false
	}
	if ReadEngineState(s.Config.StateDir) == EngineIdle {
		return false
	}
	return ReadDesired(s.Config.StateDir) != DesiredStopped
}

// startTimeout, stopTimeout and busyTimeout bound the engine calls the
// supervisor makes while holding s.mu.
//
// All three run wsl.exe, which has no deadline of its own. Under the lock, a
// wedged wslservice used to block the tick forever, and with it every pipe
// connection waiting in Demand. A stop is a `wsl --terminate` plus the
// emulation cleanup, normally a second or two; the container probe is one
// round trip.
//
// A start is a few seconds warm and rarely over half a minute cold, and its
// wait for dockerd's socket is already capped at
// provision.Options.StartTimeout (60s). Five minutes covers that cap plus a
// slow first boot many times over, and is still an end.
const (
	startTimeout = 5 * time.Minute
	stopTimeout  = 2 * time.Minute
	busyTimeout  = 30 * time.Second
)

// startEngine starts the engine under startTimeout.
//
// The deadline is on the start, not the engine. Engine.Start launches dockerd
// and the agent as wsl.exe processes tied to the context they are started
// with, so a plain deadline would kill the engine it had just started. They
// are tied to ctx, the supervisor's own lifetime, instead.
func (s *Supervisor) startEngine(ctx context.Context) error {
	sctx, cancel := context.WithTimeout(wsl.WithProcessLifetime(ctx, ctx), startTimeout)
	defer cancel()
	return s.Engine.Start(sctx)
}

func (s *Supervisor) stopEngine(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, stopTimeout)
	defer cancel()
	return s.Engine.Stop(ctx)
}

func (s *Supervisor) busy(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, busyTimeout)
	defer cancel()
	return s.Busy(ctx)
}
