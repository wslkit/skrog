package main

import (
	"io"
	"log/slog"
	"path/filepath"

	"github.com/wslkit/skrog/internal/audit"
	"github.com/wslkit/skrog/internal/config"
	"github.com/wslkit/skrog/internal/logging"
)

// newAuditSinks builds the bridge's audit sinks: audit.log in the state dir
// (#121) and the Windows Event Log (#585), each following its own setting
// live. Every listener -- the supervisor, `skrog serve` and `skrog proxy` --
// builds them here, so a destination cannot reach one listener and not the
// others (#257).
//
// log, when non-nil, gets a line on each transition; an open that fails is
// an error there, because an operator who turned auditing on believes it is
// on.
func newAuditSinks(stateDir string, settings *config.Watcher, log *slog.Logger) audit.Sinks {
	auditPath := filepath.Join(stateDir, "audit.log")
	file := &audit.Switch{
		Enabled: func() bool { return settings.Config().Audit },
		Open: func() (io.WriteCloser, error) {
			return logging.NewRotatingWriter(auditPath, 0, 0)
		},
	}
	eventLog := &audit.Switch{
		Enabled: func() bool { return settings.Config().AuditEventLog },
		Open:    func() (io.WriteCloser, error) { return audit.OpenEventLog(logging.EventSource) },
	}
	if log != nil {
		file.OnChange = func(enabled bool, err error) {
			switch {
			case err != nil:
				log.Error("audit log could not be opened; auditing is OFF until a retry succeeds (first in 30s, then up to every 10m)",
					"path", auditPath, "error", err)
			case enabled:
				log.Info("audit log enabled", "path", auditPath)
			default:
				log.Info("audit log disabled")
			}
		}
		eventLog.OnChange = func(enabled bool, err error) {
			switch {
			case err != nil:
				log.Error("the Windows Event Log could not be opened; audit records are not going there until a retry succeeds (first in 30s, then up to every 10m)",
					"source", logging.EventSource, "error", err)
			case enabled:
				log.Info("audit records go to the Windows Event Log", "source", logging.EventSource)
			default:
				log.Info("audit records no longer go to the Windows Event Log")
			}
		}
		file.OnWriteError = func(err error) {
			if err != nil {
				log.Error("audit records are not reaching the audit log; they are being dropped", "path", auditPath, "error", err)
			} else {
				log.Info("audit records are reaching the audit log again", "path", auditPath)
			}
		}
		eventLog.OnWriteError = func(err error) {
			if err != nil {
				log.Error("audit records are not reaching the Windows Event Log; they are being dropped", "source", logging.EventSource, "error", err)
			} else {
				log.Info("audit records are reaching the Windows Event Log again", "source", logging.EventSource)
			}
		}
	}
	return audit.Sinks{file, eventLog}
}
