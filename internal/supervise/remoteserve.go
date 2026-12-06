package supervise

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// RemoteServe is what a running `skrog serve` publishes about its own
// traffic, so the supervisor's idle stop can see it.
//
// `skrog serve` is a separate process with its own listener: remote clients
// never cross the supervisor's pipe, so the pipe's connection count -- the
// only activity idle stop used to read -- says nothing about them. With the
// idle timeout on (5m by default since #520), that let the supervisor
// stop the engine under a remote client, even mid-build: a BuildKit build
// runs no containers, so "no containers running" did not save it either.
type RemoteServe struct {
	// At is when this was written. A heartbeat, not a lock: a `skrog serve`
	// killed hard cannot clean up, so staleness is what retires the record.
	At time.Time `json:"at"`
	// ActiveConns is how many remote connections are open right now.
	ActiveConns int `json:"activeConns"`
	// LastActivity is when a remote connection last opened or closed.
	LastActivity time.Time `json:"lastActivity,omitempty"`
}

// RemoteServeInterval is how often `skrog serve` rewrites the record.
const RemoteServeInterval = 5 * time.Second

// remoteServeStale is when a record stops counting: several missed heartbeats,
// so one slow write never lets an idle stop through, and a dead `skrog serve`
// stops holding the engine awake within half a minute.
const remoteServeStale = 30 * time.Second

func remoteServePath(stateDir string) string {
	return filepath.Join(stateDir, "remote-serve.json")
}

// WriteRemoteServe records serve's traffic, atomically.
func WriteRemoteServe(stateDir string, r RemoteServe) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return commit(remoteServePath(stateDir), append(b, '\n'))
}

// ReadRemoteServe returns a fresh record, or false when there is none, it will
// not parse, its heartbeat has stopped, or it cannot be read.
//
// The false answer folds "cannot be read" in with "none", which is fine for a
// caller that only reports. The idle stop must not fold them: it uses
// readRemoteServe, which keeps them apart (#589).
func ReadRemoteServe(stateDir string) (RemoteServe, bool) {
	r, state, _ := readRemoteServe(stateDir, time.Now())
	return r, state == remoteFresh
}

// remoteRead is what reading the record found.
type remoteRead int

const (
	// remoteNone: no record, a torn or foreign one, or a stale heartbeat.
	// All mean nobody is being served.
	remoteNone remoteRead = iota
	// remoteFresh: a live serve's record.
	remoteFresh
	// remoteUnreadable: a file is there but reading it failed, even after
	// retries. The record may well say a build is running.
	remoteUnreadable
)

// readFile is os.ReadFile; a variable so tests can make reads fail.
var readFile = os.ReadFile

// readRetries bounds how often a failed read is retried, writeBackoff apart.
// Fewer than a commit gets: this runs under the supervisor's mutex on every
// tick, and a read is the cheap side of the race -- a writer's rename only
// ever has to wait out readers, which hold the file for microseconds.
const readRetries = 5

// readRemoteServe reads the record and says which of the three cases it is.
// A missing file is remoteNone at once; any other read error -- on Windows,
// typically a sharing violation from a scanner or the writer's rename -- is
// retried before it is reported as remoteUnreadable, with the error.
func readRemoteServe(stateDir string, now time.Time) (RemoteServe, remoteRead, error) {
	path := remoteServePath(stateDir)
	var (
		b   []byte
		err error
	)
	for attempt := 0; ; attempt++ {
		b, err = readFile(path)
		if err == nil || errors.Is(err, fs.ErrNotExist) || attempt >= readRetries-1 {
			break
		}
		time.Sleep(writeBackoff)
	}
	if errors.Is(err, fs.ErrNotExist) {
		return RemoteServe{}, remoteNone, nil
	}
	if err != nil {
		return RemoteServe{}, remoteUnreadable, err
	}
	var r RemoteServe
	if err := json.Unmarshal(b, &r); err != nil {
		// Torn or foreign: commit is atomic, so this is not a write in
		// progress, and retrying would read the same bytes. No record.
		return RemoteServe{}, remoteNone, nil
	}
	if now.Sub(r.At) > remoteServeStale {
		return RemoteServe{}, remoteNone, nil
	}
	return r, remoteFresh, nil
}

// ClearRemoteServe removes the record, whether or not one is present.
func ClearRemoteServe(stateDir string) error { return remove(remoteServePath(stateDir)) }
