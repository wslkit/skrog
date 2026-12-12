package supervise

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/wslkit/skrog/internal/wsl"
)

// StartFailure records that the engine is failing to start, for readers
// outside the supervisor process. The supervisor keeps its failure count in
// memory; before #609 `skrog status` reported such an engine as "idle" and
// `skrog doctor` said a docker command would wake it, while every wake failed.
//
// Present only while starts are failing: the first successful start removes
// it, so absence is the normal case, as with engine-state.
type StartFailure struct {
	Error    string    `json:"error"`
	Code     string    `json:"code,omitempty"` // WSL's error code, when the failure carried one
	At       time.Time `json:"at"`
	Attempts int       `json:"attempts"`
}

// StartFailureFile is the record's name in the state directory.
const StartFailureFile = "start-failure.json"

func startFailurePath(stateDir string) string {
	return filepath.Join(stateDir, StartFailureFile)
}

// ReadStartFailure returns the recorded failure, or nil when starts are not
// failing (or the record cannot be read, which readers treat the same way).
func ReadStartFailure(stateDir string) *StartFailure {
	b, err := os.ReadFile(startFailurePath(stateDir))
	if err != nil {
		return nil
	}
	var f StartFailure
	if json.Unmarshal(b, &f) != nil || f.Attempts == 0 {
		return nil
	}
	return &f
}

// writeStartFailure records a failed start, atomically.
func writeStartFailure(stateDir string, err error, attempts int, at time.Time) error {
	b, jerr := json.MarshalIndent(StartFailure{
		Error: err.Error(), Code: wsl.ErrorCode(err), At: at, Attempts: attempts,
	}, "", "  ")
	if jerr != nil {
		return jerr
	}
	if mkErr := os.MkdirAll(stateDir, 0o755); mkErr != nil {
		return fmt.Errorf("creating state dir: %w", mkErr)
	}
	return commit(startFailurePath(stateDir), append(b, '\n'))
}

// clearStartFailure removes the record after a successful start.
func clearStartFailure(stateDir string) error {
	return remove(startFailurePath(stateDir))
}

// noteStartFailed records a failed start for status and doctor. Best-effort:
// a record that cannot be written costs a less helpful status, never a start.
func (s *Supervisor) noteStartFailed(err error) {
	if s.Config.StateDir == "" {
		return
	}
	if werr := writeStartFailure(s.Config.StateDir, err, s.failures, time.Now()); werr != nil {
		s.log().Warn("could not record the failed start for status and doctor", "error", werr)
		return
	}
	s.failureRecorded = true
}

// noteStartSucceeded removes the record. It runs on every healthy tick, so it
// touches the file only when this process wrote it or has not yet swept away a
// predecessor's.
func (s *Supervisor) noteStartSucceeded() {
	if s.Config.StateDir == "" || (!s.failureRecorded && s.failureSwept) {
		return
	}
	if err := clearStartFailure(s.Config.StateDir); err != nil {
		s.log().Warn("could not clear the start-failure record", "error", err)
		return
	}
	s.failureRecorded, s.failureSwept = false, true
}
