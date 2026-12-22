package supervise

import (
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"time"
)

// writeRetries, writeBackoff and maxWriteBackoff bound how long a commit keeps trying.
//
// Windows will not replace a file another process has open: os.Rename is
// MoveFileEx(REPLACE_EXISTING), and os.ReadFile opens without
// FILE_SHARE_DELETE. Readers of this package's state files are frequent and by
// design -- `skrog status` and `doctor` read all of them, the supervisor's
// reconcile loop reads the desired state every tick, and the VS Code extension
// polls status every few seconds -- so a single attempt loses writes to a race
// that is guaranteed to happen eventually (#288, #314).
//
// A reader holds a file for microseconds. A handful of tries over a fraction of
// a second covers that without being noticeable in any case that matters.
//
// Another WRITER is the harder case: two of them retrying on the same fixed
// delay stay in step and keep meeting, and on a slow machine one lost all ten
// tries. So the waits grow and are randomized (retryDelay). A file held open
// throughout fails after at most about 1.1 seconds.
const (
	writeRetries    = 10
	writeBackoff    = 20 * time.Millisecond
	maxWriteBackoff = 160 * time.Millisecond
)

// retryDelay is how long to wait after failed attempt number attempt, counted
// from 0: double the last ceiling, up to maxWriteBackoff, and a random point in
// its upper half.
func retryDelay(attempt int) time.Duration {
	d := writeBackoff
	for ; attempt > 0 && d < maxWriteBackoff; attempt-- {
		d *= 2
	}
	d = min(d, maxWriteBackoff)
	return d/2 + rand.N(d/2+1)
}

// commit writes body to path atomically, retrying the rename past a concurrent
// reader.
//
// Atomic so a reader sees a whole file or the previous one; retried so the
// *writer* is not the one defeated by the reader. The first half was always
// here; the second was missing from every file in this package except
// endpoint.json, which is what #314 found when `skrog stop` failed in CI.
//
// A commit that never lands removes its temp file rather than leaving it in the
// state directory a support bundle collects, where it looks like state.
//
// The temp file's name is unique to this call. A fixed path+".tmp" was shared
// by every writer of the same file: two of them (the supervisor and a CLI
// command both writing the desired state, say) truncated and renamed each
// other's temp file, so one wrote the other's body or failed to find its own.
// The name stays <file>.<digits>.tmp, which uninstall still classifies as
// that file's.
func commit(path string, body []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	for attempt := 0; ; attempt++ {
		if err = os.Rename(tmp, path); err == nil {
			return nil
		}
		if attempt >= writeRetries-1 {
			break
		}
		time.Sleep(retryDelay(attempt))
	}
	os.Remove(tmp)
	return fmt.Errorf("after %d attempts: %w", writeRetries, err)
}

// remove deletes path, retrying past a concurrent reader the same way.
// An absent file is success: the caller wanted it gone.
func remove(path string) error {
	var err error
	for attempt := 0; ; attempt++ {
		err = os.Remove(path)
		if err == nil || os.IsNotExist(err) {
			return nil
		}
		if attempt >= writeRetries-1 {
			return err
		}
		time.Sleep(retryDelay(attempt))
	}
}
