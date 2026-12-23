package pipeproxy_test

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/wslkit/skrog/internal/pipeproxy"
	"github.com/wslkit/skrog/internal/policy"
)

// startLinkedProxy is a gated server for a distro where links maps a path to
// where it leads. resolved collects every path asked about.
func startLinkedProxy(t *testing.T, d pipeproxy.Dialer, gate pipeproxy.Gate, links map[string]string) (addr string, resolved *[]string) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	resolved = new([]string)
	srv := &pipeproxy.Server{Dialer: d, Handler: pipeproxy.RewriteBindsGuarded(nil, gate), Origins: true,
		Metrics:    &pipeproxy.Metrics{}, // wraps the connection, as in the supervisor
		DistroRoot: func(distro string) (string, error) { return "/mnt/wsl/skrog/mounts/" + distro, nil },
		DistroResolve: func(_ string, paths []string) ([]string, error) {
			*resolved = append(*resolved, paths...)
			out := make([]string, len(paths))
			for i, p := range paths {
				if out[i] = p; links[p] == "broken" {
					return nil, errors.New(p + " is a broken symlink")
				} else if links[p] != "" {
					out[i] = links[p]
				}
			}
			return out, nil
		}}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, l) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("Serve did not return")
		}
	})
	return l.Addr().String(), resolved
}

var ubuntuLinks = map[string]string{
	"/home/me/data": "/srv/data",
	"/home/me/win":  "/mnt/c/Users/me",
	"/home/me/sock": "/run/docker.sock",
	"/home/me/odd":  "/srv/a:b",
	"/home/me/gone": "broken",
}

func TestDistroSymlinksAreFollowedInTheDistro(t *testing.T) {
	engine := newFakeEngine(t, okJSON(`{"Id":"abc"}`))
	addr, resolved := startLinkedProxy(t, engine.dialer(), nil, ubuntuLinks)
	createFrom(t, addr, "Ubuntu", `{"Image":"alpine","HostConfig":{
		"Binds":["/home/me/data:/d:ro","/home/me/win:/w","/home/me/plain:/p","/mnt/c/x:/x","vol:/v"],
		"Mounts":[{"Type":"bind","Source":"/home/me/./data","Target":"/m"}]}}`)
	got := engineBody(t, engine).HostConfig
	want := []string{ubuntuRoot + "/srv/data:/d:ro", "/mnt/c/Users/me:/w", ubuntuRoot + "/home/me/plain:/p", "/mnt/c/x:/x", "vol:/v"}
	if strings.Join(got.Binds, " ") != strings.Join(want, " ") {
		t.Errorf("binds = %v\nwant    %v", got.Binds, want)
	}
	if got.Mounts[0].Source != ubuntuRoot+"/srv/data" {
		t.Errorf("mount source = %q", got.Mounts[0].Source)
	}
	if len(*resolved) != 4 {
		t.Errorf("asked about %v; want only the distro's own paths", *resolved)
	}
}

func TestDistroVolumeDeviceSymlinksAreFollowed(t *testing.T) {
	both(t, func(t *testing.T, path string, body func(driver, o, device string) string) {
		engine := newFakeEngine(t, okJSON(`{}`))
		addr, _ := startLinkedProxy(t, engine.dialer(), nil, ubuntuLinks)
		postFrom(t, addr, "Ubuntu", path, body("local", "bind", "/home/me/data"))
		if got := sentDevice(t, engine); got != ubuntuRoot+"/srv/data" {
			t.Errorf("device = %q", got)
		}
	})
}

// Policy judges where a link leads, or a link would walk around every rule
// about paths.
func TestPolicyJudgesWhereADistroSymlinkLeads(t *testing.T) {
	allow := policy.Rules{AllowBindSources: []string{`\\wsl.localhost\Ubuntu\home\me`}}
	for name, c := range map[string]struct {
		rules  policy.Rules
		src    string
		denied bool
	}{
		"plain path inside the rule": {allow, "/home/me/plain", false},
		"link out of the rule":       {allow, "/home/me/data", true},
		"link to a Windows folder":   {allow, "/home/me/win", true},
		"link to the engine socket":  {policy.Rules{DenyEngineSocket: true}, "/home/me/sock", true},
	} {
		t.Run(name, func(t *testing.T) {
			engine := newFakeEngine(t, okJSON(`{"Id":"abc"}`))
			addr, _ := startLinkedProxy(t, engine.dialer(), c.rules, ubuntuLinks)
			resp := createFrom(t, addr, "Ubuntu", `{"Image":"alpine","HostConfig":{"Binds":["`+c.src+`:/t"]}}`)
			if strings.Contains(resp, "403") != c.denied || (len(engine.requests()) == 0) != c.denied {
				t.Errorf("response %q, engine saw %d; want denied %v", resp, len(engine.requests()), c.denied)
			}
		})
	}
}

func TestDistroSymlinkThatCannotBeUsedRefusesTheCreate(t *testing.T) {
	for src, why := range map[string]string{"/home/me/gone": "broken symlink", "/home/me/odd": "colon"} {
		engine := newFakeEngine(t, okJSON(`{"Id":"abc"}`))
		addr, _ := startLinkedProxy(t, engine.dialer(), nil, ubuntuLinks)
		resp := createFrom(t, addr, "Ubuntu", `{"Image":"alpine","HostConfig":{"Binds":["`+src+`:/t"]}}`)
		if !strings.Contains(resp, "400") || !strings.Contains(resp, why) || len(engine.requests()) != 0 {
			t.Errorf("%s: response %q, engine saw %d", src, resp, len(engine.requests()))
		}
	}
}

func TestWindowsCreateResolvesNothing(t *testing.T) {
	engine := newFakeEngine(t, okJSON(`{"Id":"abc"}`))
	addr, resolved := startLinkedProxy(t, engine.dialer(), nil, ubuntuLinks)
	createFrom(t, addr, "", `{"Image":"alpine","HostConfig":{"Binds":["/home/me/data:/d"]}}`)
	if len(*resolved) != 0 {
		t.Errorf("asked about %v for a Windows client", *resolved)
	}
}
