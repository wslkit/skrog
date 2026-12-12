//go:build windows

package pipeproxy

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Microsoft/go-winio/pkg/guid"
	"github.com/wslkit/skrog/internal/vsockproto"
)

// fakeHV lets tests script the transport without a VM.
func fakeHV(d *VsockDialer, fn func() (io.ReadWriteCloser, error)) *int {
	calls := new(int)
	d.dialHV = func(ctx context.Context, vmid guid.GUID) (io.ReadWriteCloser, error) {
		*calls++
		return fn()
	}
	return calls
}

func TestVsockDialerCoolsDownAfterFailure(t *testing.T) {
	d := &VsockDialer{Cooldown: time.Hour}
	calls := fakeHV(d, func() (io.ReadWriteCloser, error) {
		return nil, errors.New("no listener")
	})

	// First dial really probes (and fails; discovery may or may not find
	// VMs on the test machine, both are failures).
	if _, err := d.Dial(context.Background()); err == nil {
		t.Fatal("dial succeeded with a failing transport")
	}
	probed := *calls

	// While cooling down, dials fail instantly without touching the
	// transport — this is what keeps an agent-less rootfs from paying a
	// dial timeout per docker command.
	for i := 0; i < 5; i++ {
		_, err := d.Dial(context.Background())
		if !errors.Is(err, ErrCoolingDown) {
			t.Fatalf("dial %d during cooldown: err = %v, want ErrCoolingDown", i, err)
		}
	}
	if *calls != probed {
		t.Errorf("transport dialed %d times during cooldown", *calls-probed)
	}
}

func TestVsockDialerRetriesAfterCooldown(t *testing.T) {
	d := &VsockDialer{Cooldown: time.Millisecond}
	fakeHV(d, func() (io.ReadWriteCloser, error) {
		return nil, errors.New("no listener")
	})

	d.Dial(context.Background())
	time.Sleep(5 * time.Millisecond)
	if _, err := d.Dial(context.Background()); errors.Is(err, ErrCoolingDown) {
		t.Fatal("still cooling down after the window passed")
	}
}

func TestVsockDialerNegativeCooldownDisables(t *testing.T) {
	d := &VsockDialer{Cooldown: -1}
	fakeHV(d, func() (io.ReadWriteCloser, error) {
		return nil, errors.New("no listener")
	})

	d.Dial(context.Background())
	if _, err := d.Dial(context.Background()); errors.Is(err, ErrCoolingDown) {
		t.Fatal("cooldown applied despite being disabled")
	}
}

// #611: the host secret can be written after the dialer is built -- the
// engine start that writes it runs after the supervisor constructs its
// dialer. Read once, the empty secret refused the /2 agent until a restart.
// With SecretFile the next dial picks it up.
func TestVsockDialerReadsTheSecretFileOnEachDial(t *testing.T) {
	const secret = "0123456789abcdef"
	path := filepath.Join(t.TempDir(), "agent-secret")
	d := &VsockDialer{SecretFile: path}

	agentErrs := make(chan error, 2)
	fakeHV(d, func() (io.ReadWriteCloser, error) {
		client, agent := net.Pipe()
		go func() {
			agentErrs <- vsockproto.ServerHandshake(agent, "skrog-agent/2", secret)
			agent.Close()
		}()
		return client, nil
	})

	// No file yet: the client offers no secret and cannot complete the
	// agent's authenticated handshake.
	if conn, err := d.dialVM(context.Background(), guid.GUID{}); err == nil {
		conn.Close()
		t.Fatal("dial succeeded with no secret against an authenticating agent")
	}
	<-agentErrs

	// The engine start writes it.
	if err := os.WriteFile(path, []byte(secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	conn, err := d.dialVM(context.Background(), guid.GUID{})
	if err != nil {
		t.Fatalf("dial after the secret appeared: %v", err)
	}
	conn.Close()
	if err := <-agentErrs; err != nil {
		t.Errorf("agent side of the handshake: %v", err)
	}
}
