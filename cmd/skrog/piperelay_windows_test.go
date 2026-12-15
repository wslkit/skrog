//go:build windows

package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/wslkit/skrog/internal/pipeproxy"
	"github.com/wslkit/skrog/internal/supervise"
)

// testPipe serves a message-mode pipe like the supervisor's whose server reads
// the whole request -- until the client's half-close -- and only then answers.
// A relay that dropped the half-close would hang here, which is #57's bug.
func testPipe(t *testing.T) string {
	t.Helper()
	name := fmt.Sprintf(`\\.\pipe\skrog-relay-test-%d`, time.Now().UnixNano())
	l, err := pipeproxy.Listen(name, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				req, _ := io.ReadAll(c)
				fmt.Fprintf(c, "got %d bytes: %s", len(req), strings.ToUpper(string(req)))
			}()
		}
	}()
	return name
}

func TestPipeRelayCarriesHalfClose(t *testing.T) {
	name := testPipe(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, _, err := relayDial(ctx, t.TempDir(), name)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- relayStdio(conn, strings.NewReader("ping"), &out) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("relay hung: stdin EOF did not reach the pipe as a half-close")
	}
	if got := out.String(); got != "got 4 bytes: PING" {
		t.Errorf("response = %q", got)
	}
}

// Large enough to span many pipe messages in both directions.
func TestPipeRelayLargePayload(t *testing.T) {
	name := testPipe(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, _, err := relayDial(ctx, t.TempDir(), name)
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Repeat("abcdefgh", 1<<17) // 1 MiB
	var out bytes.Buffer
	if err := relayStdio(conn, strings.NewReader(body), &out); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("got %d bytes: %s", len(body), strings.ToUpper(body))
	if out.String() != want {
		t.Errorf("response length %d, want %d", out.Len(), len(want))
	}
}

// The recorded endpoint is how the relay finds the supervisor's pipe.
func TestPipeRelayUsesTheRecordedEndpoint(t *testing.T) {
	name := testPipe(t)
	dir := t.TempDir()
	if err := supervise.WriteEndpoint(dir, supervise.Endpoint{Pipe: name}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, originOK, err := relayDial(ctx, dir, "")
	if err != nil {
		t.Fatal(err)
	}
	// An endpoint record without the flag is an older supervisor's.
	if originOK {
		t.Error("origin preamble allowed by a record that does not advertise it")
	}
	var out bytes.Buffer
	if err := relayStdio(conn, strings.NewReader("x"), &out); err != nil || out.String() != "got 1 bytes: X" {
		t.Errorf("%q %v", out.String(), err)
	}
}

// A supervisor that advertises it gets the origin preamble; the relay writes
// it before the client's bytes, and a server that strips it sees the request
// intact.
func TestPipeRelayAdvertisedOrigin(t *testing.T) {
	name := testPipe(t)
	dir := t.TempDir()
	if err := supervise.WriteEndpoint(dir, supervise.Endpoint{Pipe: name, Origin: true}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, originOK, err := relayDial(ctx, dir, ""); err != nil || !originOK {
		t.Errorf("originOK = %v, err = %v; want true for an advertising supervisor", originOK, err)
	}
}
