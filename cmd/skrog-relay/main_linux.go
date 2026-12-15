//go:build linux

package main

import (
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"
)

// version is what `skrog wsl-integrate` checks after installing the binary:
// that it runs at all here, which catches a wrong-architecture copy.
const version = "skrog-relay/1"

func main() {
	var (
		socket     = flag.String("socket", "", "unix socket to serve (required)")
		foreground = flag.Bool("foreground", false, "serve in this process instead of detaching")
		showVer    = flag.Bool("version", false, "print the version and exit")
	)
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: skrog-relay -socket <path> [-foreground] -- <command> [args...]\n\n"+
			"Serves <path> and runs <command> once per connection with the connection\n"+
			"on its stdin and stdout. Installed and started by `skrog wsl-integrate`.\n\n")
		flag.PrintDefaults()
	}
	flag.Parse()
	if *showVer {
		fmt.Println(version)
		return
	}
	command := flag.Args()
	if *socket == "" || len(command) == 0 {
		flag.Usage()
		os.Exit(2)
	}

	if !*foreground {
		os.Exit(detach(*socket))
	}

	lock, ok := acquire(*socket)
	if !ok {
		return // another relay serves this socket
	}
	defer lock.Close()

	// A socket file left by a relay that was killed: the lock proves nothing
	// is serving it.
	os.Remove(*socket)
	old := syscall.Umask(0o177)
	l, err := net.Listen("unix", *socket)
	syscall.Umask(old)
	if err != nil {
		fmt.Fprintf(os.Stderr, "skrog-relay: %v\n", err)
		os.Exit(1)
	}

	// Started from a login shell: closing that terminal must not end it.
	signal.Ignore(syscall.SIGHUP)
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	go func() { <-stop; l.Close() }()

	logger := log.New(os.Stderr, "skrog-relay: ", log.LstdFlags)
	if err := serve(l, command, logger); err != nil {
		logger.Print(err)
		os.Exit(1)
	}
	os.Remove(*socket)
}

// acquire takes the per-socket lock, held for the relay's lifetime, so two
// login shells starting at once cannot both serve.
func acquire(socket string) (*os.File, bool) {
	f, err := os.OpenFile(socket+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		fmt.Fprintf(os.Stderr, "skrog-relay: %v\n", err)
		os.Exit(1)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, false
	}
	return f, true
}

// detach is what the profile script runs on every login shell. It returns at
// once when a relay already serves the socket; otherwise it starts one in its
// own session and waits for the socket to answer, so the first docker command
// in the new shell does not race it.
func detach(socket string) int {
	if alive(socket) {
		return 0
	}
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "skrog-relay: %v\n", err)
		return 1
	}
	args := append([]string{"-socket", socket, "-foreground", "--"}, flag.Args()...)
	cmd := exec.Command(self, args...)
	// Never the shell's stdin or stdout: a daemon holding the terminal open
	// keeps `wsl -d <distro> -- <cmd>` from ever returning. Stderr is
	// whatever the profile script pointed it at, the relay's log.
	cmd.Stderr = os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "skrog-relay: %v\n", err)
		return 1
	}
	cmd.Process.Release()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if alive(socket) {
			return 0
		}
	}
	fmt.Fprintf(os.Stderr, "skrog-relay: started, but %s is not answering yet\n", socket)
	return 1
}

func alive(socket string) bool {
	c, err := net.DialTimeout("unix", socket, 200*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()
	return true
}
