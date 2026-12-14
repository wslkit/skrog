package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	"github.com/wslkit/skrog/internal/autostart"
	"github.com/wslkit/skrog/internal/doctor"
	"github.com/wslkit/skrog/internal/logging"
	"github.com/wslkit/skrog/internal/provision"
	"github.com/wslkit/skrog/internal/prune"
	"github.com/wslkit/skrog/internal/redact"
	"github.com/wslkit/skrog/internal/regcache"
	"github.com/wslkit/skrog/internal/selfexe"
)

func runDoctor(args []string) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	var (
		stateDir = fs.String("state-dir", "", "override Skrog's state directory")
		asJSON   = fs.Bool("json", false, "emit machine-readable JSON")
		asReport = fs.Bool("report", false, "emit a Markdown report to paste into an issue")
		fix      = fs.Bool("fix", false, "apply the safely auto-remediable fixes, then re-check")
		bundle   = fs.Bool("bundle", false, "write a redacted diagnostics zip for a bug report (see below)")
		keep     = fs.Bool("keep-paths", false, "with --report or --bundle, keep the Windows user name in paths")
	)
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, `usage: skrog doctor [--fix] [--json | --report]
       skrog doctor --bundle [--keep-paths] [<out.zip>]

Diagnoses the host: WSL2, the docker CLI on PATH, credential helpers, the
engine install, the docker context, supervisor/engine agreement, disk space,
and unattended-startup readiness. Each check prints a remedy when it is not OK.

--fix applies only the changes that are safe without elevation (currently:
setting the default WSL version to 2); everything else prints its remedy.

--bundle writes one zip for a bug report, on this machine only: doctor,
version, status, settings, policy, the supervisor, engine and watchdog logs,
.wslconfig and wsl --version, with a manifest.txt saying what is inside. It
never reads the audit log, docker's config.json or TLS keys. Proxy passwords,
token-shaped values and the Windows user name in paths are masked; so is the
--report output. The default name is skrog-diagnostics-<time>.zip.

Exit codes: %d all checks passed or only warnings, %d one or more failed,
%d usage.

flags:
`, exitOK, exitError, exitUsage)
		fs.PrintDefaults()
	}
	pos, err := parseInterleaved(fs, args)
	if err != nil {
		return exitUsage
	}
	if *asJSON && *asReport {
		fmt.Fprintln(os.Stderr, "skrog: choose one of --json or --report, not both")
		return exitUsage
	}
	if *bundle {
		if *asJSON || *asReport || *fix {
			fmt.Fprintln(os.Stderr, "skrog: --bundle runs doctor itself; it does not combine with --json, --report or --fix")
			return exitUsage
		}
		if len(pos) > 1 {
			fmt.Fprintln(os.Stderr, "skrog: --bundle takes at most one output path")
			return exitUsage
		}
		out := ""
		if len(pos) == 1 {
			out = pos[0]
		}
		return runDoctorBundle(*stateDir, out, *keep)
	}
	if len(pos) > 0 {
		fmt.Fprintf(os.Stderr, "skrog: unexpected argument %q\n", pos[0])
		return exitUsage
	}

	opts := optsWithResolvedStateDir(provision.Options{StateDir: *stateDir})

	skrogBin := selfexe.Dir()
	autostartOn, _, _ := autostart.Status()

	ctx := context.Background()
	facts := doctor.Gather(ctx, doctor.GatherOptions{
		StateDir:            opts.StateDir,
		SkrogBin:            skrogBin,
		AppVersion:          buildVersion,
		AutostartConfigured: autostartOn,
		// For the audit.eventlog check (#585).
		EventSourceRegistered: logging.EventSourceRegistered(),
		// The recorded choice, and the one repair doctor may make with it (#515).
		AutostartIntent: readAutostart(opts.StateDir).Recorded,
		EnableAutostart: func() error {
			exe, err := os.Executable()
			if err != nil {
				return err
			}
			return autostart.Enable(exe)
		},
		// Listing published ports needs the engine transport, which doctor
		// deliberately does not know about (#507).
		PublishedPorts: publishedPorts(
			engineDialer(installedDistro(opts), "", opts.StateDir, slog.New(slog.DiscardHandler)), nil),
		// The engine's network subnets, for the overlap check (#540).
		DockerNetworks: dockerNetworks(
			engineDialer(installedDistro(opts), "", opts.StateDir, slog.New(slog.DiscardHandler)), nil),
		// Same reason: the cache probe drives the docker CLI (#576).
		RegistryCache: func(ctx context.Context) *regcache.Status {
			m, ok := engineManager(opts)
			if !ok {
				return nil
			}
			st, err := probeCache(ctx, prune.DockerRunner{}, opts, m)
			if err != nil {
				return nil
			}
			return &st
		},
	})

	reg := doctor.Registry()
	results := doctor.Run(reg, facts)
	if *fix {
		results = doctor.ApplyFixes(ctx, reg, facts, results)
	}

	switch {
	case *asJSON:
		err = doctor.WriteJSON(os.Stdout, buildVersion, results)
	case *asReport:
		// The report is pasted into public issues, so it goes through the
		// bundle's redactor (#658).
		var b strings.Builder
		if err = doctor.WriteMarkdownReport(&b, buildVersion, results); err == nil {
			_, err = io.WriteString(os.Stdout, (&redact.Redactor{KeepPaths: *keep}).String(b.String()))
		}
	default:
		err = doctor.WriteText(os.Stdout, buildVersion, results)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "skrog: %v\n", err)
		return exitError
	}

	if doctor.Worst(results) == doctor.Fail {
		return exitError
	}
	return exitOK
}
