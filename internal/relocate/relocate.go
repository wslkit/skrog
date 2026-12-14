// Package relocate moves the engine's data directory — the VHDX and every
// image, container and volume in it — to another drive (#64). "Move it off C:"
// is a top-3 request, and the only housekeeping lever that requires the
// engine's entire state to survive a round trip.
//
// The mechanics are snapshot.Save followed by snapshot.Restore with the data
// dir pointed at the new location, rather than a second implementation of the
// same dance: that path already verifies the archive's checksum BEFORE it
// unregisters anything, which is the property that matters here. `wsl
// --unregister` deletes the VHDX, so between unregister and a completed import
// the archive is the only copy of the user's data — it is therefore written
// first, checksummed, and removed only once the new distro is in place.
//
// The archive is staged on the TARGET volume, not in the state dir. The reason
// to relocate is usually that the current drive is full, so staging there would
// fail exactly when it is needed most.
package relocate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/wslkit/skrog/internal/snapshot"
	"github.com/wslkit/skrog/internal/wsl"
)

// DiskName is the file WSL creates for a distro's filesystem.
const DiskName = "ext4.vhdx"

// stagingDir is the transient directory created under the target to hold the
// archive. Removed on success; left in place, with the archive, on a failure
// that needs manual recovery.
const stagingDir = ".skrog-relocate"

// How a relocation moves the disk (Report.Method).
const (
	MethodMove   = "move"
	MethodExport = "export"
)

// DefaultMoveWait outlasts WSL's 60 s vmIdleTimeout: `wsl --manage --move`
// fails with ERROR_SHARING_VIOLATION until the utility VM releases the disk,
// which took about 63 s after the last distro stopped on WSL 3.1.0. The same
// wait as compact.DefaultWait, for the same reason.
const DefaultMoveWait = 90 * time.Second

// movePoll is how often a move is retried while WSL still holds the disk.
const movePoll = 5 * time.Second

// ErrSameDir is returned when the target resolves to the current data dir.
type ErrSameDir struct{ Path string }

func (e *ErrSameDir) Error() string {
	return fmt.Sprintf("the engine data already lives in %s", e.Path)
}

// ErrNested is returned when the target sits inside the current data dir,
// which `wsl --unregister` would delete out from under the import.
type ErrNested struct{ From, To string }

func (e *ErrNested) Error() string {
	return fmt.Sprintf("%s is inside the current data dir %s; pick a location outside it", e.To, e.From)
}

// ErrTargetNotEmpty is returned when the target already holds a distro disk.
// Overwriting one would destroy whatever engine it belongs to.
type ErrTargetNotEmpty struct{ Path string }

func (e *ErrTargetNotEmpty) Error() string {
	return fmt.Sprintf("%s already contains a %s; refusing to overwrite it", e.Path, DiskName)
}

// ErrNotEnoughSpace is returned before anything is touched. Need is the peak
// requirement — the archive and the imported disk exist at the same time.
type ErrNotEnoughSpace struct {
	Path       string
	Need, Free uint64
}

func (e *ErrNotEnoughSpace) Error() string {
	return fmt.Sprintf("%s has %s free, and the move needs about %s at its peak (the archive and the new disk exist at the same time)",
		e.Path, HumanBytes(e.Free), HumanBytes(e.Need))
}

// ErrOrphaned is the one failure worth its own type: the old distro is already
// unregistered — so its VHDX is gone — and the import did not finish. The data
// is intact in the archive, and the message is the recovery procedure.
type ErrOrphaned struct {
	Distro  string
	Archive string
	Dir     string
	Err     error
}

func (e *ErrOrphaned) Error() string {
	return fmt.Sprintf("the engine distro was removed but the import into %s failed: %v\n"+
		"  Your data is intact in %s.\n"+
		"  Recover with:  wsl --import %s %s %s",
		e.Dir, e.Err, e.Archive, e.Distro, e.Dir, e.Archive)
}

func (e *ErrOrphaned) Unwrap() error { return e.Err }

// ErrStopped is a failure after the engine was stopped but before anything
// else changed: the distro is still registered at the old data dir with its
// disk, and only needs starting again. Its own type so the command never says
// "nothing was changed" about an engine it left stopped.
type ErrStopped struct {
	// Dir is the data dir the engine is still in.
	Dir string
	// Archive, when set, is a staged export left behind. The engine does not
	// need it; it is named so the user can delete it.
	Archive string
	Err     error
}

func (e *ErrStopped) Error() string {
	msg := fmt.Sprintf("%v; the engine is unchanged at %s, and stopped", e.Err, e.Dir)
	if e.Archive != "" {
		msg += fmt.Sprintf("\n  The staged archive %s is not needed; delete it.", e.Archive)
	}
	return msg
}

func (e *ErrStopped) Unwrap() error { return e.Err }

// ErrStartFailed is a relocation that completed — the distro is registered
// at the new data dir and the manifest records it — but whose engine did not
// start there. The archive is kept, because starting is the only real test of
// the new disk, and the recovery replaces the registered distro from it.
type ErrStartFailed struct {
	Distro  string
	Dir     string
	Archive string
	Err     error
}

func (e *ErrStartFailed) Error() string {
	return fmt.Sprintf("the engine moved to %s, but starting it there failed: %v\n"+
		"  The export is kept at %s.\n"+
		"  Run `skrog doctor`. If the new disk is bad, re-create the engine from the export with:\n"+
		"    wsl --unregister %s\n"+
		"    wsl --import %s %s %s",
		e.Dir, e.Err, e.Archive, e.Distro, e.Distro, e.Dir, e.Archive)
}

func (e *ErrStartFailed) Unwrap() error { return e.Err }

// Volume is the seam onto the filesystem facts a relocation needs, so the
// planning half is testable without a real disk.
type Volume interface {
	// Free reports bytes available to this user on the volume that would hold
	// path. The path need not exist yet.
	Free(path string) (uint64, error)
	// SizeOnDisk reports how many bytes a file actually occupies.
	SizeOnDisk(path string) (uint64, error)
}

// Options describes one relocation.
type Options struct {
	// Distro is the engine distro to move.
	Distro string
	// From is the current data dir, To the requested one.
	From, To string
	// DryRun plans and validates but changes nothing.
	DryRun bool
	// Restart brings the engine back afterwards.
	Restart bool
	// KeepArchive leaves the staged tarball in place instead of deleting it
	// once the import is verified — for anyone who wants a second copy before
	// trusting the new location.
	KeepArchive bool
	// Fast moves the disk in place with `wsl --manage --move` instead of the
	// export and import, where WSL can do that safely (#613). It falls back to
	// the export path, and says why, whenever it cannot.
	Fast bool
}

// Report is what happened, and the pinned shape behind --json.
type Report struct {
	Distro      string   `json:"distro"`
	From        string   `json:"from"`
	To          string   `json:"to"`
	MovedBytes  int64    `json:"movedBytes"`
	SHA256      string   `json:"sha256,omitempty"`
	NeedBytes   uint64   `json:"needBytes"`
	FreeBytes   uint64   `json:"freeBytes"`
	Steps       []string `json:"steps"`
	DryRun      bool     `json:"dryRun"`
	Restarted   bool     `json:"restarted"`
	ArchiveKept string   `json:"archiveKept,omitempty"`
	// Method is how the disk was (or would be) moved: MethodMove or
	// MethodExport. FallbackReason says why --fast used the export path.
	Method         string `json:"method"`
	FallbackReason string `json:"fallbackReason,omitempty"`
}

// Runner performs relocations. Engine lifecycle and manifest persistence stay
// with the caller, which owns the supervisor and the install record.
type Runner struct {
	WSL    wsl.WSL
	Volume Volume
	// Stop and Start bracket the move. Stop must also record the desired state,
	// or a running supervisor restarts the engine mid-move.
	Stop  func(context.Context) error
	Start func(context.Context) error
	// Commit records the new data dir once the import is verified. A failure
	// here leaves a working engine in the new location with a stale manifest,
	// so it is reported but does not roll the move back.
	Commit func(newDataDir string) error

	// Move is `wsl --manage --move`, for Options.Fast, and BasePath reads where
	// WSL has a distro registered, to tell a move that happened from one that
	// did not. CanMove says the installed WSL moves disks safely (3.1.0+);
	// WSLVersion names it when it does not. Without all of them, Fast falls
	// back to the export path.
	Move       func(ctx context.Context, distro, dir string) error
	BasePath   func(distro string) (string, error)
	CanMove    bool
	WSLVersion string
	// MoveWait bounds the wait for WSL to release the disk before a move;
	// DefaultMoveWait when zero.
	MoveWait time.Duration
	// pause waits between move attempts; a test seam.
	pause func(context.Context, time.Duration) bool

	Logger *slog.Logger
}

func (r *Runner) log() *slog.Logger {
	if r.Logger != nil {
		return r.Logger
	}
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// Plan validates the request and works out what the move needs, without
// touching anything. Run calls it first; --dry-run stops after it.
func (r *Runner) Plan(opts Options) (Report, error) {
	rep := Report{Distro: opts.Distro, From: opts.From, To: opts.To, DryRun: opts.DryRun}

	if opts.To == "" {
		return rep, fmt.Errorf("relocate: no target directory")
	}
	if !filepath.IsAbs(opts.To) {
		return rep, fmt.Errorf("relocate: %s is not an absolute path", opts.To)
	}
	from := filepath.Clean(opts.From)
	to := filepath.Clean(opts.To)
	rep.From, rep.To = from, to

	if sameDir(from, to) {
		return rep, &ErrSameDir{Path: to}
	}
	if within(to, from) {
		return rep, &ErrNested{From: from, To: to}
	}
	if _, err := os.Stat(filepath.Join(to, DiskName)); err == nil {
		return rep, &ErrTargetNotEmpty{Path: to}
	}

	size, err := r.Volume.SizeOnDisk(filepath.Join(from, DiskName))
	if err != nil {
		return rep, fmt.Errorf("relocate: measuring the current disk: %w", err)
	}
	rep.Method = MethodExport
	if opts.Fast {
		switch {
		case r.Move == nil || r.BasePath == nil:
			rep.FallbackReason = "this build cannot move a distro in place"
		case !r.CanMove:
			v := r.WSLVersion
			if v == "" {
				v = "here (version unknown)"
			}
			rep.FallbackReason = fmt.Sprintf("WSL %s is older than 3.1.0, the first release that moves a disk to another drive safely", v)
		default:
			rep.Method = MethodMove
		}
	}

	// Peak usage on the target is the archive plus the freshly imported disk.
	// Both are bounded by the used bytes in the current one, and its size on
	// disk is the only figure available before the export runs — so this is
	// deliberately generous rather than precise. A move needs the disk once.
	rep.NeedBytes = 2 * size
	if rep.Method == MethodMove {
		rep.NeedBytes = size
	}
	free, err := r.Volume.Free(to)
	if err != nil {
		return rep, fmt.Errorf("relocate: checking free space on %s: %w", to, err)
	}
	rep.FreeBytes = free
	if free < rep.NeedBytes {
		return rep, &ErrNotEnoughSpace{Path: to, Need: rep.NeedBytes, Free: free}
	}

	if rep.Method == MethodMove {
		rep.Steps = []string{
			"stop the engine and terminate " + opts.Distro,
			fmt.Sprintf("wait up to %s for WSL to release %s", r.moveWait(), DiskName),
			fmt.Sprintf("move it to %s with `wsl --manage %s --move` (if WSL will not, export and import instead)", to, opts.Distro),
			"record the new data dir in the install manifest",
		}
		if opts.Restart {
			rep.Steps = append(rep.Steps, "start the engine")
		}
		return rep, nil
	}

	rep.Steps = []string{
		"stop the engine",
		fmt.Sprintf("export %s to a checksummed archive under %s", opts.Distro, filepath.Join(to, stagingDir)),
		fmt.Sprintf("unregister %s (this deletes the old %s)", opts.Distro, DiskName),
		fmt.Sprintf("import it into %s", to),
		"record the new data dir in the install manifest",
	}
	if !opts.KeepArchive {
		rep.Steps = append(rep.Steps, "delete the archive")
	}
	if opts.Restart {
		rep.Steps = append(rep.Steps, "start the engine")
	}
	return rep, nil
}

// Run performs the relocation.
func (r *Runner) Run(ctx context.Context, opts Options) (Report, error) {
	rep, err := r.Plan(opts)
	if err != nil {
		return rep, err
	}

	// A move needs WSL to release the disk, which it does only once every
	// distro has stopped. Skrog does not stop distros it does not own, so with
	// others running the move cannot happen; decide that before stopping
	// anything, so --dry-run and the real run agree.
	if rep.Method == MethodMove {
		holders, lerr := otherRunning(ctx, r.WSL, opts.Distro)
		switch {
		case lerr != nil:
			rep, err = r.fallBack(opts, "could not list the running distros: "+lerr.Error())
		case len(holders) > 0:
			rep, err = r.fallBack(opts, fmt.Sprintf(
				"%s %s running, and WSL keeps every disk open while any distro runs",
				strings.Join(holders, ", "), isAre(len(holders))))
		}
		if err != nil {
			return rep, err
		}
	}
	if opts.DryRun {
		return rep, nil
	}

	if err := r.Stop(ctx); err != nil {
		return rep, fmt.Errorf("stopping the engine: %w", err)
	}

	if rep.Method == MethodMove {
		moved, reason, err := r.move(ctx, &rep, opts)
		if err != nil {
			return rep, err
		}
		if moved {
			return r.finishMove(ctx, rep, opts)
		}
		// The distro is verifiably where it was: take the slow, safe path.
		r.log().Warn("falling back to export and import", "reason", reason)
		if rep, err = r.fallBack(opts, reason); err != nil {
			return rep, &ErrStopped{Dir: rep.From, Err: err}
		}
	}
	return r.exportImport(ctx, rep, opts)
}

// fallBack replans as the export path, recording why --fast could not move.
// The export needs twice the disk's size, so the space check can fail here
// where the move's would not have.
func (r *Runner) fallBack(opts Options, reason string) (Report, error) {
	opts.Fast = false
	rep, err := r.Plan(opts)
	rep.FallbackReason = reason
	return rep, err
}

// move runs `wsl --manage --move`, retrying while WSL still holds the disk.
// moved reports success, verified against where WSL now has the distro.
// A failure that left the distro exactly where it was returns the reason to
// fall back; one that leaves it anywhere else is an error, because then
// nothing can safely be assumed about either directory.
func (r *Runner) move(ctx context.Context, rep *Report, opts Options) (moved bool, reason string, err error) {
	if err := r.WSL.Terminate(ctx, opts.Distro); err != nil {
		r.log().Warn("terminating the distro before the move", "err", err)
	}
	wait := r.moveWait()
	var waited time.Duration
	for {
		r.log().Info("moving the engine's disk", "distro", opts.Distro, "to", rep.To)
		merr := r.Move(ctx, opts.Distro, rep.To)
		if merr == nil {
			break
		}
		held := strings.HasSuffix(wsl.ErrorCode(merr), "ERROR_SHARING_VIOLATION")
		if held && waited < wait && r.sleep(ctx, movePoll) {
			waited += movePoll
			continue
		}
		if !r.untouched(opts, rep) {
			return false, "", &ErrMoveUnclear{Distro: opts.Distro, From: rep.From, To: rep.To, Err: merr}
		}
		if ctx.Err() != nil {
			return false, "", &ErrStopped{Dir: rep.From,
				Err: fmt.Errorf("relocate: interrupted before the disk moved: %w", ctx.Err())}
		}
		if held {
			return false, fmt.Sprintf("WSL did not release %s within %s", DiskName, wait), nil
		}
		return false, "`wsl --manage --move` failed: " + firstLine(merr.Error()), nil
	}

	// WSL said it moved: check that it did, before the manifest says so.
	base, berr := r.BasePath(opts.Distro)
	if berr != nil || !sameDir(filepath.Clean(base), rep.To) {
		if berr == nil {
			berr = fmt.Errorf("WSL has it registered at %s", base)
		}
		return false, "", &ErrMoveUnclear{Distro: opts.Distro, From: rep.From, To: rep.To,
			Err: fmt.Errorf("the move reported success, but %w", berr)}
	}
	if _, serr := os.Stat(filepath.Join(rep.To, DiskName)); serr != nil {
		return false, "", &ErrMoveUnclear{Distro: opts.Distro, From: rep.From, To: rep.To,
			Err: fmt.Errorf("the move reported success, but no %s is at the target", DiskName)}
	}
	rep.Steps = append(rep.Steps, fmt.Sprintf("WSL released the disk after about %s and moved it", waited))
	return true, "", nil
}

// untouched reports whether the distro is still registered at the old data
// dir with its disk there, which is what makes falling back safe.
func (r *Runner) untouched(opts Options, rep *Report) bool {
	base, err := r.BasePath(opts.Distro)
	if err != nil || !sameDir(filepath.Clean(base), rep.From) {
		return false
	}
	_, err = os.Stat(filepath.Join(rep.From, DiskName))
	return err == nil
}

// finishMove records and, if asked, starts the moved engine. Unlike the
// export path there is no archive to keep or lose: the disk itself moved, so
// a failure from here on leaves a complete engine at the target.
func (r *Runner) finishMove(ctx context.Context, rep Report, opts Options) (Report, error) {
	rep.MovedBytes = sizeOf(filepath.Join(rep.To, DiskName))
	if r.Commit != nil {
		if err := r.Commit(rep.To); err != nil {
			return rep, fmt.Errorf("the engine moved to %s, but recording it in the manifest failed: %w", rep.To, err)
		}
	}
	if opts.Restart {
		if err := r.Start(ctx); err != nil {
			return rep, fmt.Errorf("the engine moved to %s, but starting it there failed: %w", rep.To, err)
		}
		rep.Restarted = true
	}
	if entries, err := os.ReadDir(rep.From); err == nil && len(entries) == 0 {
		os.Remove(rep.From)
	}
	return rep, nil
}

// exportImport is the export, checksum and import path: the default, and
// what --fast falls back to.
func (r *Runner) exportImport(ctx context.Context, rep Report, opts Options) (Report, error) {
	// The Manager's state dir is the staging root, which is what puts the
	// archive on the target volume; its DataDir is where the import lands.
	staging := filepath.Join(rep.To, stagingDir)
	mgr := &snapshot.Manager{
		WSL:      r.WSL,
		Distro:   opts.Distro,
		StateDir: staging,
		DataDir:  rep.To,
		Logger:   r.Logger,
	}
	name := "relocate-" + time.Now().UTC().Format("20060102-150405")

	r.log().Info("exporting the engine before the move", "distro", opts.Distro, "to", rep.To)
	meta, err := mgr.Save(ctx, name, "")
	if err != nil {
		return rep, &ErrStopped{Dir: rep.From, Err: fmt.Errorf("exporting the engine: %w", err)}
	}
	rep.MovedBytes, rep.SHA256 = meta.SizeBytes, meta.SHA256

	// Restore verifies the checksum before it unregisters anything, so a
	// corrupt archive fails with the old engine still registered.
	r.log().Info("importing the engine at its new location", "dir", rep.To)
	if err := mgr.Restore(ctx, name); err != nil {
		// The archive is never cleaned up on this path: if the unregister
		// happened and the import did not, it is the only copy of the data.
		var orphan *snapshot.ErrOrphaned
		if errors.As(err, &orphan) {
			// The recovery imports into the new dir, so record it now: a
			// user who follows it then has a manifest that agrees.
			if r.Commit != nil {
				if cerr := r.Commit(rep.To); cerr != nil {
					r.log().Warn("recording the new data dir after a failed import", "err", cerr)
				}
			}
			return rep, &ErrOrphaned{Distro: opts.Distro, Archive: mgr.ArchivePath(name), Dir: rep.To, Err: orphan.Err}
		}
		// Restore failed before it unregistered anything (a checksum that
		// does not match, an unregister WSL refused): the old engine is
		// still there. Say so only when its disk is, too.
		if _, serr := os.Stat(filepath.Join(rep.From, DiskName)); serr == nil {
			return rep, &ErrStopped{Dir: rep.From, Archive: mgr.ArchivePath(name),
				Err: fmt.Errorf("importing the engine into %s: %w", rep.To, err)}
		}
		return rep, fmt.Errorf("importing the engine into %s: %w\n"+
			"  The export is kept at %s; check `wsl -l -v` and `skrog doctor` before deleting it",
			rep.To, err, mgr.ArchivePath(name))
	}
	if _, err := os.Stat(filepath.Join(rep.To, DiskName)); err != nil {
		return rep, &ErrOrphaned{Distro: opts.Distro, Archive: mgr.ArchivePath(name), Dir: rep.To,
			Err: fmt.Errorf("no %s appeared at the target", DiskName)}
	}

	if r.Commit != nil {
		if err := r.Commit(rep.To); err != nil {
			// The engine is fine and in the right place; only the record is
			// stale. Say so precisely rather than implying the move failed.
			return rep, fmt.Errorf("the engine moved to %s, but recording it in the manifest failed: %w", rep.To, err)
		}
	}

	// Start before the archive is deleted, not after.
	//
	// This package promises the archive is "deleted once the new location is
	// proven", and what proved it was an os.Stat for the imported disk's
	// existence. Starting the engine is the only step that actually exercises
	// the relocated disk — a dockerd that will not come up on the new drive, a
	// permissions problem there, an import that produced a subtly bad disk —
	// and it used to run after the last copy of the data was already gone,
	// with the old VHDX destroyed by the unregister before that. So the one
	// check worth having happened when nothing could be done about the answer
	// (#242).
	//
	// Ordering it here costs nothing: on success the archive is deleted a few
	// lines later exactly as before, and on failure the user still has it.
	if opts.Restart {
		if err := r.Start(ctx); err != nil {
			return rep, &ErrStartFailed{Distro: opts.Distro, Dir: rep.To, Archive: mgr.ArchivePath(name), Err: err}
		}
		rep.Restarted = true
	}

	if opts.KeepArchive {
		rep.ArchiveKept = mgr.ArchivePath(name)
	} else {
		if err := mgr.Delete(name); err != nil {
			r.log().Warn("could not remove the staged archive", "err", err)
			rep.ArchiveKept = mgr.ArchivePath(name)
		}
		// Both removals are best-effort and only succeed while empty, so a
		// leftover file — something else living here — is never discarded.
		os.Remove(filepath.Join(staging, "snapshots"))
		os.Remove(staging)
	}

	// The old directory keeps whatever else lived beside the VHDX; remove it
	// only when the move left it empty, so nothing of the user's is discarded.
	if entries, err := os.ReadDir(rep.From); err == nil && len(entries) == 0 {
		os.Remove(rep.From)
	}

	return rep, nil
}

// sameDir compares two cleaned paths the way Windows resolves them.
func sameDir(a, b string) bool { return strings.EqualFold(a, b) }

// within reports whether child is inside parent, or is parent.
func within(child, parent string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel == "." || (!strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel))
}

// HumanBytes renders a size for messages that are read by people rather than
// parsed. Exported so the command layer prints the same units the errors do.
func HumanBytes(b uint64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := uint64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(b)/float64(div), "KMGTPE"[exp])
}

// ErrMoveUnclear reports a `wsl --manage --move` that left the distro neither
// where it was nor where it was sent. Nothing is deleted on this path and
// nothing is retried: the user checks both directories.
type ErrMoveUnclear struct {
	Distro, From, To string
	Err              error
}

func (e *ErrMoveUnclear) Error() string {
	return fmt.Sprintf("moving %s to %s: %v\n"+
		"  Skrog deleted nothing. Check where WSL has it (`wsl -l -v`, then `skrog doctor`)\n"+
		"  and which of %s and %s holds %s before running anything else.",
		e.Distro, e.To, e.Err, e.From, e.To, DiskName)
}

func (e *ErrMoveUnclear) Unwrap() error { return e.Err }

func (r *Runner) moveWait() time.Duration {
	if r.MoveWait > 0 {
		return r.MoveWait
	}
	return DefaultMoveWait
}

// sleep waits d, or until ctx ends; false means it ended.
func (r *Runner) sleep(ctx context.Context, d time.Duration) bool {
	if r.pause != nil {
		return r.pause(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// otherRunning lists the running distros that are not ours.
func otherRunning(ctx context.Context, w wsl.WSL, mine string) ([]string, error) {
	list, err := w.List(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, d := range list {
		if !strings.EqualFold(d.Name, mine) && d.Running() {
			out = append(out, d.Name)
		}
	}
	return out, nil
}

func isAre(n int) string {
	if n == 1 {
		return "is"
	}
	return "are"
}

func firstLine(s string) string {
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return s
}

func sizeOf(path string) int64 {
	if fi, err := os.Stat(path); err == nil {
		return fi.Size()
	}
	return 0
}
