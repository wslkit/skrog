package pipeproxy_test

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/wslkit/skrog/internal/pipeproxy"
	"github.com/wslkit/skrog/internal/policy"
)

func startDistroGated(t *testing.T, d pipeproxy.Dialer, gate pipeproxy.Gate) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	srv := &pipeproxy.Server{Dialer: d, Handler: pipeproxy.RewriteBindsGuarded(nil, gate), Origins: true,
		DistroRoot: func(distro string) (string, error) { return "/mnt/wsl/skrog/mounts/" + distro, nil }}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, l) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
	})
	return l.Addr().String()
}

// A distro's own paths are judged in their Windows spelling, which is what a
// policy author writes, and the engine still gets the real path (#656).
func TestDistroBindsAreJudgedAsWslLocalhostPaths(t *testing.T) {
	rules := policy.Rules{AllowBindSources: []string{`\\wsl.localhost\Ubuntu\home\me`, `C:\src`}}
	engine := newFakeEngine(t, okJSON(`{"Id":"abc"}`))
	addr := startDistroGated(t, engine.dialer(), rules)

	createFrom(t, addr, "Ubuntu", `{"Image":"alpine","HostConfig":{"Binds":["/home/me/proj:/src"],
		"Mounts":[{"Type":"bind","Source":"/home/me/cfg","Target":"/cfg"}]}}`)
	got := engineBody(t, engine)
	if got.HostConfig.Binds[0] != ubuntuRoot+"/home/me/proj:/src" || got.HostConfig.Mounts[0].Source != ubuntuRoot+"/home/me/cfg" {
		t.Errorf("engine got %+v", got.HostConfig)
	}

	for _, body := range []string{
		`{"Image":"alpine","HostConfig":{"Binds":["/etc:/e"]}}`,
		`{"Image":"alpine","HostConfig":{"Mounts":[{"Type":"bind","Source":"/home/other","Target":"/o"}]}}`,
		`{"Image":"alpine","HostConfig":{"Binds":["/home/me/../other:/o"]}}`,
	} {
		resp := createFrom(t, addr, "Ubuntu", body)
		if !strings.Contains(resp, "403") || !strings.Contains(resp, `wsl.localhost`) {
			t.Errorf("%s: response = %q; want a 403 naming the UNC path", body, resp)
		}
	}
	// The same path from Debian is a different file, outside the rule.
	if resp := createFrom(t, addr, "Debian", `{"Image":"alpine","HostConfig":{"Binds":["/home/me/proj:/src"]}}`); !strings.Contains(resp, "403") {
		t.Errorf("Debian's /home/me was allowed by a rule naming Ubuntu's: %q", resp)
	}
}

// deny-engine-socket refuses "/" from Windows, the engine's root. From a
// distro "/" is that distro's root, which holds no engine socket; the docker
// socket by name is still the engine's and still refused.
func TestDistroRootIsNotTheEngineSocket(t *testing.T) {
	rules := policy.Rules{DenyEngineSocket: true}
	engine := newFakeEngine(t, okJSON(`{"Id":"abc"}`))
	addr := startDistroGated(t, engine.dialer(), rules)

	if resp := createFrom(t, addr, "Ubuntu", `{"Image":"alpine","HostConfig":{"Binds":["/:/host:ro"]}}`); strings.Contains(resp, "403") {
		t.Errorf("a distro's own root was refused as the engine socket: %q", resp)
	}
	for _, b := range []string{"/var/run/docker.sock:/var/run/docker.sock", "/mnt/wsl:/w"} {
		if resp := createFrom(t, addr, "Ubuntu", `{"Image":"alpine","HostConfig":{"Binds":["`+b+`"]}}`); !strings.Contains(resp, "403") {
			t.Errorf("%s from a distro was allowed: %q", b, resp)
		}
	}
	if resp := createFrom(t, addr, "", `{"Image":"alpine","HostConfig":{"Binds":["/:/host"]}}`); !strings.Contains(resp, "403") {
		t.Errorf("the engine's root from Windows was allowed: %q", resp)
	}
}
