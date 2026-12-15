package provision

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// What `skrog uninstall` does with each entry of the state dir (#577).
//
// It used to remove only the distro's data dir and the install manifest, then
// print "Nothing else on the system was modified" over a state dir still
// holding the agent secret, both downloaded rootfs tarballs (~200 MB) and a
// dozen runtime records. The fix is an explicit list rather than RemoveAll on
// the directory: the state dir also holds things that are the user's rather
// than the engine's, and a path the user passed with --state-dir may hold
// things Skrog never wrote.
type stateClass int

const (
	// stateRemove: engine runtime state, credentials, caches, logs and
	// settings. Meaningless or dangerous without the engine.
	stateRemove stateClass = iota
	// stateCache: the rootfs download cache. Removed unless --keep-cache,
	// which makes a reinstall skip the download.
	stateCache
	// stateUserData: kept unless --purge, because losing it is not
	// recoverable and it is not the engine's to delete.
	stateUserData
)

// stateEntries classifies every name Skrog writes into its state dir. A test
// pins it against the code that writes them; add a new state file here, or
// uninstall leaves it behind and says it does not know what it is.
var stateEntries = map[string]stateClass{
	// The engine: its disk, record, staging and per-install secret (#81).
	"distro":         stateRemove,
	"manifest.json":  stateRemove,
	"engine-staging": stateRemove,
	"agent-secret":   stateRemove,
	"engines":        stateRemove, // named engines; removed one by one first
	// Supervisor records and requests (internal/supervise).
	"desired-state":         stateRemove,
	"engine-state":          stateRemove,
	"start-request":         stateRemove,
	"restart-request":       stateRemove,
	"maintenance-hold":      stateRemove,
	"served-pipe":           stateRemove,
	"endpoint.json":         stateRemove,
	"remote-serve.json":     stateRemove,
	"supervisor-stats.json": stateRemove,
	"start-failure.json":    stateRemove,
	"supervisor.lock":       stateRemove,
	"last-prune":            stateRemove,
	// Logs of an engine that no longer exists.
	"supervisor.log":        stateRemove,
	"supervisor-stderr.log": stateRemove,
	"watchdog.log":          stateRemove,
	// What was pulled into images that are gone with the distro.
	"image-provenance.jsonl": stateRemove,
	// `skrog serve` certificates: a private key, like agent-secret.
	"tls": stateRemove,
	// wsl-integrate's record; uninstall has already unwired every distro.
	"integrations.json": stateRemove,
	// Which of those use the gated relay (#656).
	"integrations-gated.json": stateRemove,
	// Settings. Removed: uninstall is the way back to a clean machine, and a
	// reinstall that silently inherited a proxy or a policy would be the
	// surprise. remotes/ can hold client credentials for remote engines.
	"config.json":    stateRemove,
	"policy.yaml":    stateRemove,
	"profiles":       stateRemove,
	"active-profile": stateRemove,
	"remotes":        stateRemove,
	// The docker CLI's download cache; the CLI itself is bin/.
	"cli": stateRemove,

	"rootfs": stateCache,

	// Exported images and volumes: the user's data.
	"snapshots": stateUserData,
	// The record of container-affecting API calls. Deleting a compliance
	// record as a side effect of uninstalling would defeat it.
	"audit.log": stateUserData,
	// The snapshots and audit logs of removed named engines (target.Retire).
	"kept-engines": stateUserData,
	// The docker CLI bundle. It is on the user PATH and may serve other
	// engines; `skrog cli uninstall` removes it and its PATH entry.
	"bin": stateUserData,
}

// stateEntryClass looks a directory entry up, seeing through the suffixes
// Skrog's writers add: an atomic write's ".tmp" and a rotated log's ".N".
func stateEntryClass(name string) (stateClass, bool) {
	base := strings.TrimSuffix(name, ".tmp")
	if i := strings.LastIndexByte(base, '.'); i > 0 {
		if _, err := strconv.Atoi(base[i+1:]); err == nil {
			base = base[:i]
		}
	}
	c, ok := stateEntries[base]
	return c, ok
}

// StateCleanup is what RemoveState did.
type StateCleanup struct {
	// Removed are the entries deleted.
	Removed []string
	// Kept are user data left on purpose (without --purge), and the cache
	// with --keep-cache.
	Kept []string
	// Unknown are entries Skrog did not write, left alone.
	Unknown []string
	// DirRemoved is true when the state dir itself was empty at the end and
	// was removed.
	DirRemoved bool
}

// RemoveState deletes Skrog's own entries from the state dir (#577), keeping
// user data unless purge, and the rootfs cache when keepCache. Entries it did
// not write are left and reported. The directory itself goes when nothing is
// left in it. A missing state dir is not an error.
func RemoveState(stateDir string, keepCache, purge bool) (StateCleanup, error) {
	var res StateCleanup
	entries, err := os.ReadDir(stateDir)
	if errors.Is(err, os.ErrNotExist) {
		return res, nil
	}
	if err != nil {
		return res, err
	}
	var errs []error
	for _, e := range entries {
		name := e.Name()
		class, known := stateEntryClass(name)
		switch {
		case !known:
			res.Unknown = append(res.Unknown, name)
			continue
		case class == stateUserData && !purge, class == stateCache && keepCache:
			res.Kept = append(res.Kept, name)
			continue
		}
		if err := os.RemoveAll(filepath.Join(stateDir, name)); err != nil {
			errs = append(errs, fmt.Errorf("removing %s: %w", name, err))
			continue
		}
		res.Removed = append(res.Removed, name)
	}
	sort.Strings(res.Removed)
	sort.Strings(res.Kept)
	sort.Strings(res.Unknown)
	if len(res.Kept) == 0 && len(res.Unknown) == 0 && len(errs) == 0 {
		if err := os.Remove(stateDir); err == nil {
			res.DirRemoved = true
		}
	}
	return res, errors.Join(errs...)
}
