package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"time"

	"github.com/wslkit/skrog/internal/supervise"
)

// runPipeRelay is `skrog pipe-relay`: one Docker API connection carried over
// this process's stdin and stdout to the supervisor's pipe (#656).
//
// Hidden, because people do not type it. `skrog wsl-integrate` runs it from
// inside a WSL distro, once per connection, through WSL interop -- the same
// shape as npiperelay. The point is that a client in an integrated distro
// then goes through the SAME pipe as a client on Windows: the policy gate, the
// audit log, and waking an idle-stopped engine all apply, where the raw engine
// socket shared at /mnt/wsl skipped all three.
//
// Nothing but protocol bytes may go to stdout. Errors go to stderr and the
// exit code.
func runPipeRelay(args []string) int {
	fs := flag.NewFlagSet("pipe-relay", flag.ContinueOnError)
	var (
		stateDir = fs.String("state-dir", "", "override Skrog's state directory")
		pipe     = fs.String("pipe", "", "pipe to connect to (default: the one the supervisor serves)")
		wait     = fs.Duration("wait", 30*time.Second, "how long to wait for a supervisor to come up")
	)
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	dir := stateDirFor(fs, *stateDir)

	ctx, cancel := context.WithTimeout(context.Background(), *wait)
	defer cancel()
	conn, err := relayDial(ctx, dir, *pipe)
	if err != nil {
		fmt.Fprintf(os.Stderr, "skrog pipe-relay: %v\n", err)
		return exitError
	}
	defer conn.Close()

	if err := relayStdio(conn, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "skrog pipe-relay: %v\n", err)
		return exitError
	}
	return exitOK
}

// relayDial connects to the pipe: the explicit one, else the one the
// supervisor recorded. With no supervisor, it starts one -- the same thing
// `skrog start` would do -- and waits for its record, so the first docker
// command in a distro after logon works rather than failing.
func relayDial(ctx context.Context, stateDir, pipe string) (net.Conn, error) {
	if pipe != "" {
		return dialPipe(ctx, pipe)
	}
	if e, ok := supervise.ReadEndpoint(stateDir); ok && e.Pipe != "" {
		if c, err := dialPipe(ctx, e.Pipe); err == nil {
			return c, nil
		}
		// A record left by a supervisor that died: fall through and start one.
	}
	if err := spawnSupervisor(stateDir, ""); err != nil {
		return nil, fmt.Errorf("no supervisor is serving the engine, and starting one failed: %w", err)
	}
	for {
		if e, ok := supervise.ReadEndpoint(stateDir); ok && e.Pipe != "" {
			if c, err := dialPipe(ctx, e.Pipe); err == nil {
				return c, nil
			}
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("started the supervisor, but it was not serving after %v; see `skrog logs`", relayWaitOf(ctx))
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func relayWaitOf(ctx context.Context) string {
	if d, ok := ctx.Deadline(); ok {
		return time.Until(d).Round(time.Second).String() + " left of the wait"
	}
	return "the wait"
}

// halfCloser is a connection that can end its write side alone.
type halfCloser interface{ CloseWrite() error }

// relayStdio copies in both directions until the pipe side ends.
//
// stdin EOF becomes CloseWrite on the pipe, not Close: the supervisor's pipe is
// message-mode precisely so a half-close survives (#57), and `docker run -i`,
// `docker cp` into a container and a build upload all end their request that
// way while still reading the response. The relay is done when the pipe stops
// sending, which is when the response is complete.
func relayStdio(conn net.Conn, in io.Reader, out io.Writer) error {
	var wg sync.WaitGroup
	var upErr error
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, err := io.Copy(conn, in)
		if err != nil && !relayIgnorable(err) {
			upErr = err
		}
		if hc, ok := conn.(halfCloser); ok {
			hc.CloseWrite()
		}
	}()
	_, err := io.Copy(out, conn)
	if err != nil && !relayIgnorable(err) {
		return err
	}
	// The response is complete. The request side may still be blocked
	// reading a stdin nobody will close; closing the connection ends it,
	// and the process exits either way.
	conn.Close()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
	}
	return upErr
}

func relayIgnorable(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) || errors.Is(err, os.ErrClosed) ||
		errors.Is(err, io.ErrClosedPipe)
}
