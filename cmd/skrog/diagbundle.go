package main

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/wslkit/skrog/internal/provision"
	"github.com/wslkit/skrog/internal/redact"
	"github.com/wslkit/skrog/internal/wsl"
	"github.com/wslkit/skrog/internal/wslconfig"
)

// bundleLogLines is how much of each log the bundle keeps: enough to cover a
// failed start and what led to it, small enough to attach to an issue.
const bundleLogLines = 1000

// bundleItemTimeout bounds each command the bundle runs. doctor is the slow
// one, at a few seconds; a wedged WSL must not hang the whole bundle.
const bundleItemTimeout = 2 * time.Minute

// bundleItem is one file in the bundle and how to produce it.
type bundleItem struct {
	name    string // path inside the zip
	what    string // the manifest's description
	collect func(ctx context.Context) (string, error)
}

// bundleLeftOut is what the bundle never reads, so the manifest can say so.
var bundleLeftOut = []string{
	"the audit log (it records docker commands, with their arguments)",
	"docker's config.json and registry credentials",
	"TLS keys and certificates (skrog serve and skrog remote)",
	"anything inside containers or images",
}

// diagnosticsItems is what `skrog doctor --bundle` collects. Every command runs
// as its own process: the bundle sees exactly what a user running it would.
func diagnosticsItems(exe, stateDir string) []bundleItem {
	self := func(args ...string) func(context.Context) (string, error) {
		if stateDir != "" {
			args = append(args, "--state-dir", stateDir)
		}
		return func(ctx context.Context) (string, error) { return runSelf(ctx, exe, args...) }
	}
	return []bundleItem{
		{"doctor.json", "skrog doctor --json", self("doctor", "--json")},
		{"doctor.md", "skrog doctor --report", self("doctor", "--report")},
		{"version.json", "skrog version --json", self("version", "--json")},
		{"status.json", "skrog status --json --stats", self("status", "--json", "--stats")},
		{"config.txt", "skrog config", self("config")},
		{"policy.txt", "skrog policy show", self("policy", "show")},
		{"logs/supervisor.log", fmt.Sprintf("the last %d lines of the supervisor log", bundleLogLines),
			self("logs", "--source", "supervisor", "-n", fmt.Sprint(bundleLogLines))},
		{"logs/dockerd.log", fmt.Sprintf("the last %d lines of the engine (dockerd) log", bundleLogLines),
			self("logs", "--source", "dockerd", "-n", fmt.Sprint(bundleLogLines))},
		{"logs/watchdog.log", fmt.Sprintf("the last %d lines of the watchdog log", bundleLogLines),
			func(context.Context) (string, error) {
				dir := optsWithResolvedStateDir(provision.Options{StateDir: stateDir}).StateDir
				lines, _, err := lastLines(filepath.Join(dir, "watchdog.log"), bundleLogLines)
				if errors.Is(err, os.ErrNotExist) {
					return "(no watchdog log: the watchdog has not run here)\n", nil
				}
				return strings.Join(lines, "\n") + "\n", err
			}},
		{"wslconfig.txt", "%UserProfile%\\.wslconfig", func(context.Context) (string, error) {
			p, err := wslconfig.Path()
			if err != nil {
				return "", err
			}
			b, err := os.ReadFile(p)
			if errors.Is(err, os.ErrNotExist) {
				return "(no .wslconfig)\n", nil
			}
			return string(b), err
		}},
		{"wsl-version.txt", "wsl --version", func(ctx context.Context) (string, error) {
			return (&wsl.Local{}).VersionText(ctx)
		}},
	}
}

// runSelf runs skrog with args and returns what it printed, stdout then
// stderr. A non-zero exit is not a failure here: doctor exits 1 when a check
// fails, and that run is the one a bug report needs.
func runSelf(ctx context.Context, exe string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, exe, args...)
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	out := stdout.String()
	if stderr.Len() > 0 {
		out += "\n--- stderr ---\n" + stderr.String()
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && ctx.Err() == nil {
		return out + fmt.Sprintf("\n--- exit code %d ---\n", exitErr.ExitCode()), nil
	}
	return out, err
}

// writeDiagnostics collects every item, redacts it, and writes the zip to w, with a
// manifest.txt listing what is in it, what failed, and what was redacted.
func writeDiagnostics(ctx context.Context, w io.Writer, items []bundleItem, r *redact.Redactor, version string, now time.Time) error {
	zw := zip.NewWriter(w)
	var contents, failed []string
	for _, it := range items {
		ictx, cancel := context.WithTimeout(ctx, bundleItemTimeout)
		text, err := it.collect(ictx)
		cancel()
		if err != nil {
			failed = append(failed, fmt.Sprintf("  %s (%s): %s", it.name, it.what, r.String(err.Error())))
			if text == "" {
				continue
			}
			text += "\n--- error ---\n" + err.Error() + "\n"
		}
		f, err := zw.CreateHeader(&zip.FileHeader{Name: it.name, Method: zip.Deflate, Modified: now})
		if err != nil {
			return err
		}
		if _, err := io.WriteString(f, r.String(text)); err != nil {
			return err
		}
		contents = append(contents, fmt.Sprintf("  %-22s %s", it.name, it.what))
	}

	var m strings.Builder
	fmt.Fprintf(&m, "Skrog diagnostics bundle\n\nskrog %s, made %s\n", version, now.UTC().Format(time.RFC3339))
	m.WriteString("Made on this machine and uploaded nowhere. Read it before you attach it to an issue.\n\n")
	m.WriteString("Contents:\n" + strings.Join(contents, "\n") + "\n")
	if len(failed) > 0 {
		m.WriteString("\nCould not be collected:\n" + strings.Join(failed, "\n") + "\n")
	}
	m.WriteString("\nNever collected:\n")
	for _, s := range bundleLeftOut {
		m.WriteString("  " + s + "\n")
	}
	m.WriteString("\nRedacted, replaced with " + redact.Mask + ":\n")
	m.WriteString("  passwords and tokens in proxy URLs, token-shaped values, values of\n")
	m.WriteString("  fields named like secrets, private key blocks")
	if r.KeepPaths {
		m.WriteString(";\n  Windows user names were kept (--keep-paths)\n")
	} else {
		m.WriteString(", and the Windows user name\n  in paths (--keep-paths keeps it)\n")
	}
	if counts := r.Counts(); len(counts) > 0 {
		m.WriteString("\nMasked in this bundle:\n  " + strings.Join(counts, "\n  ") + "\n")
	} else {
		m.WriteString("\nNothing needed masking in this bundle.\n")
	}
	f, err := zw.CreateHeader(&zip.FileHeader{Name: "manifest.txt", Method: zip.Deflate, Modified: now})
	if err != nil {
		return err
	}
	if _, err := io.WriteString(f, m.String()); err != nil {
		return err
	}
	return zw.Close()
}

// runDoctorBundle is `skrog doctor --bundle [out.zip]`.
func runDoctorBundle(stateDir, out string, keepPaths bool) int {
	now := time.Now()
	if out == "" {
		out = "skrog-diagnostics-" + now.Format("20060102-150405") + ".zip"
	}
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "skrog: %v\n", err)
		return exitError
	}
	// Written beside the target and renamed into place, so a failed run never
	// leaves a half-written zip under the name the user asked for.
	tmp, err := os.CreateTemp(filepath.Dir(out), filepath.Base(out)+".*.tmp")
	if err != nil {
		fmt.Fprintf(os.Stderr, "skrog: %v\n", err)
		return exitError
	}
	defer os.Remove(tmp.Name())

	fmt.Fprintln(os.Stderr, "  collecting diagnostics (doctor, status, logs, settings); this takes a few seconds")
	r := &redact.Redactor{KeepPaths: keepPaths}
	werr := writeDiagnostics(context.Background(), tmp, diagnosticsItems(exe, stateDir), r, buildVersion, now)
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmp.Name(), out)
	}
	if werr != nil {
		fmt.Fprintf(os.Stderr, "skrog: writing %s: %v\n", out, werr)
		return exitError
	}
	abs, _ := filepath.Abs(out)
	fmt.Printf("wrote %s\n", abs)
	fmt.Println("nothing was uploaded; read manifest.txt inside it before attaching it to an issue")
	return exitOK
}
