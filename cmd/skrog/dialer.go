package main

import (
	"log/slog"
	"os"

	"github.com/wslkit/skrog/internal/pipeproxy"
	"github.com/wslkit/skrog/internal/provision"
)

// engineDialer builds the transport to the engine socket: the vsock agent
// (#40) first, the socat relay as automatic per-connection fallback — one
// dialer serves a new rootfs with the agent, an old rootfs without it, and an
// agent mid-restart, with no configuration.
//
// The per-install secret (#81), when present in the state dir, authenticates
// the agent: the vsock handshake then refuses any listener that cannot prove
// it (a squatting sibling distro), falling back to socat rather than trusting
// a stranger. Absent (an install that predates auth), the handshake is the
// pre-#81 identity-only form.
//
// The dialer reads the secret file on each dial rather than once here: the
// engine start that writes it can come after this dialer is built (#611).
//
// SKROG_NO_VSOCK=1 pins the socat path, as the support lever for a machine
// where the fast path misbehaves.
func engineDialer(distro, socketPath, stateDir string, log *slog.Logger) pipeproxy.Dialer {
	socat := &pipeproxy.WSLDialer{Distro: distro, SocketPath: socketPath}
	if os.Getenv("SKROG_NO_VSOCK") == "1" {
		log.Info("vsock transport disabled by SKROG_NO_VSOCK")
		return socat
	}
	vsock := &pipeproxy.VsockDialer{}
	if stateDir != "" {
		vsock.SecretFile = provision.AgentSecretPath(stateDir)
	}
	return &pipeproxy.FallbackDialer{
		Primary:   vsock,
		Secondary: socat,
		Logger:    log,
	}
}
