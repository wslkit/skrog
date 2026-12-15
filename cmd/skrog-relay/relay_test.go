package main

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestMain doubles as the child command: with SKROG_RELAY_CHILD set, the test
// binary reads stdin to EOF and only then answers, the way the engine answers
// a request whose body ended with a half-close.
func TestMain(m *testing.M) {
	if os.Getenv("SKROG_RELAY_CHILD") == "1" {
		req, _ := io.ReadAll(os.Stdin)
		fmt.Printf("got %d bytes: %s", len(req), strings.ToUpper(string(req)))
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func startRelay(t *testing.T) string {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "r.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("no AF_UNIX here: %v", err)
	}
	t.Cleanup(func() { l.Close() })
	t.Setenv("SKROG_RELAY_CHILD", "1")
	self, _ := os.Executable()
	go serve(l, []string{self}, log.New(io.Discard, "", 0))
	return sock
}

func roundTrip(t *testing.T, sock, body string) string {
	t.Helper()
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(20 * time.Second))
	if _, err := io.WriteString(c, body); err != nil {
		t.Fatal(err)
	}
	if err := c.(*net.UnixConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if _, err := io.Copy(&out, c); err != nil {
		t.Fatalf("reading the response: %v (a relay that drops the half-close hangs here)", err)
	}
	return out.String()
}

func TestRelayCarriesHalfCloseBothWays(t *testing.T) {
	sock := startRelay(t)
	if got := roundTrip(t, sock, "ping"); got != "got 4 bytes: PING" {
		t.Errorf("response = %q", got)
	}
}

func TestRelayLargePayloadAndConcurrency(t *testing.T) {
	sock := startRelay(t)
	body := strings.Repeat("abcdefgh", 1<<17) // 1 MiB
	want := fmt.Sprintf("got %d bytes: %s", len(body), strings.ToUpper(body))
	errs := make(chan string, 4)
	for i := 0; i < 4; i++ {
		go func() {
			got := roundTrip(t, sock, body)
			if got != want {
				errs <- fmt.Sprintf("response length %d, want %d", len(got), len(want))
				return
			}
			errs <- ""
		}()
	}
	for i := 0; i < 4; i++ {
		if e := <-errs; e != "" {
			t.Error(e)
		}
	}
}
