// Command skrog-relay is the listener `skrog wsl-integrate` installs inside a
// user's WSL distro (#656). It serves a unix socket as the docker endpoint and
// carries each connection to the Windows side by starting
// `skrog.exe pipe-relay` through WSL interop, so a docker client in that
// distro goes through the supervisor's pipe: the policy gate, the audit log
// and idle wake all apply, as they do on Windows.
//
// One process per connection is the npiperelay shape. It costs about 70 ms a
// connection, measured; `wsl-integrate --raw-socket` is the opt-out.
//
// The relay logic is portable so it can be tested on the Windows CI runner,
// which has AF_UNIX; daemonizing and locking are Linux-only.
package main

import (
	"errors"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"sync"
	"time"
)

// serve accepts until l is closed, relaying each connection through a fresh
// run of command.
func serve(l net.Listener, command []string, logger *log.Logger) error {
	for {
		c, err := l.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go func() {
			if err := relayConn(c, command); err != nil {
				logger.Printf("connection: %v", err)
			}
		}()
	}
}

type halfCloser interface{ CloseWrite() error }

// relayConn runs command with the connection on its stdin and stdout.
//
// Half-close in both directions, because the docker CLI depends on it: the
// client ending its request (CloseWrite, for `docker run -i` with stdin
// closed, `docker cp`, a build upload) closes the child's stdin, which
// pipe-relay turns into a half-close on the pipe; the child's stdout ending
// means the response is complete, and becomes CloseWrite toward the client.
// A relay that closed the whole connection at the first EOF -- socat's
// default after half a second -- would cut those commands off.
func relayConn(c net.Conn, command []string) error {
	defer c.Close()
	cmd := exec.Command(command[0], command[1:]...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return err
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		io.Copy(stdin, c)
		stdin.Close()
	}()

	_, downErr := io.Copy(c, stdout)
	if hc, ok := c.(halfCloser); ok {
		hc.CloseWrite()
	}
	if downErr != nil {
		// The client is gone; nothing will read the rest.
		cmd.Process.Kill()
	}

	// The response is complete. The client normally closes now; if it does
	// not, do not hold the connection (or the child) open on its account.
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		c.Close()
		<-done
	}
	waitErr := cmd.Wait()
	if downErr != nil {
		return downErr
	}
	var exit *exec.ExitError
	if errors.As(waitErr, &exit) {
		return errors.New("pipe-relay exited with " + exit.String())
	}
	return waitErr
}
