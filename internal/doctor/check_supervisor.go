package doctor

import (
	"fmt"
	"strings"

	"github.com/wslkit/skrog/internal/supervise"
	"github.com/wslkit/skrog/internal/wsl"
)

// checkSupervisor cross-checks two independent signals of engine health: the
// single-instance lock (a supervisor is running) and whether the engine
// actually answers. Their disagreement is exactly the class the old named-mutex
// bug produced — `skrog status` reporting a running supervisor as stopped —
// which is why doctor derives the verdict from both rather than trusting either.
func checkSupervisor() Check {
	c := Check{Name: "supervisor", Title: "supervisor / engine agreement"}
	c.Run = func(f Facts) Result {
		if !f.Report.Engine.Installed {
			return result(c, Skip, "no engine installed")
		}

		held, reachable, idle := f.SupervisorHeld, f.EngineReachable, f.EngineIdle
		desiredStopped := f.Desired == string(supervise.DesiredStopped)

		if desiredStopped {
			if held {
				return result(c, OK, "supervisor running; engine stopped by request (`skrog start` to resume)")
			}
			return result(c, OK, "engine stopped by request; no supervisor running")
		}

		// Failing to start outranks "idle": before #609 an engine WSL could
		// not boot read as idle-stopped here, with the promise that a docker
		// command would wake it, while every wake failed.
		if held && !reachable && f.StartFailure != nil {
			sf := f.StartFailure
			r := result(c, Fail, fmt.Sprintf("the engine is failing to start (%d attempt(s))", sf.Attempts))
			if sf.Code != "" {
				r.Detail = append(r.Detail, "WSL error: "+sf.Code)
			}
			r.Detail = append(r.Detail, "last attempt "+sf.At.Local().Format("2006-01-02 15:04:05")+": "+firstLine(sf.Error))
			r.Remedy = wsl.Remedy(sf.Code)
			if r.Remedy == "" {
				r.Remedy = "supervisor.log in the state dir has the whole error; `skrog restart` tries again now."
			}
			return r
		}

		switch {
		case held && reachable:
			return result(c, OK, "supervisor running and engine reachable")
		case held && idle:
			return result(c, OK, "supervisor running; engine idle-stopped (a docker command wakes it)")
		case held && !reachable:
			r := result(c, Fail, "supervisor is running but the engine does not answer")
			r.Remedy = "run `skrog restart`; if it recurs, `skrog restart --supervisor` " +
				"replaces the supervisor process too, and supervisor.log in the state dir says why."
			return r
		case !held && reachable:
			r := result(c, Warn, "the engine answers but no supervisor lock is held")
			r.Detail = []string{"an engine reachable with no supervisor tracking it is orphaned or externally started"}
			r.Remedy = "run `skrog start` so the supervisor manages it (health checks, idle stop)."
			return r
		default: // !held && !reachable
			r := result(c, Warn, "no supervisor running and the engine is down")
			r.Remedy = "run `skrog start` (or `skrog autostart enable` to start it at logon)."
			return r
		}
	}
	return c
}

// firstLine is s up to its first line break: a failed start quotes dockerd's
// log after it, which belongs in supervisor.log, not in a doctor line.
func firstLine(s string) string {
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		return s[:i]
	}
	return s
}
