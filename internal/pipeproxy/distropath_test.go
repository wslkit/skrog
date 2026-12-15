package pipeproxy_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wslkit/skrog/internal/pipeproxy"
)

const ubuntuRoot = "/mnt/wsl/skrog/mounts/Ubuntu"

// startDistroProxy serves the rewrite handler with origins on and a DistroRoot
// that answers for Ubuntu, counting how often it is asked.
func startDistroProxy(t *testing.T, d pipeproxy.Dialer, rootErr error) (string, *atomic.Int32) {
	t.Helper()
	var asked atomic.Int32
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	srv := &pipeproxy.Server{Dialer: d, Handler: pipeproxy.RewriteBinds, Origins: true,
		DistroRoot: func(distro string) (string, error) {
			asked.Add(1)
			if rootErr != nil {
				return "", rootErr
			}
			return "/mnt/wsl/skrog/mounts/" + distro, nil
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
	return l.Addr().String(), &asked
}

// createFrom sends a create, prefixed with an origin preamble when distro is
// set, and returns the raw response.
func createFrom(t *testing.T, addr, distro, body string) string {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if distro != "" {
		pre, err := pipeproxy.OriginPreamble(distro)
		if err != nil {
			t.Fatal(err)
		}
		c.Write(pre)
	}
	fmt.Fprintf(c, "POST /v1.55/containers/create HTTP/1.1\r\nHost: docker\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
		len(body), body)
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	resp, _ := io.ReadAll(c)
	return string(resp)
}

type created struct {
	HostConfig struct {
		Binds  []string
		Mounts []struct{ Type, Source, Target string }
	}
}

func engineBody(t *testing.T, e *fakeEngine) created {
	t.Helper()
	reqs := e.requests()
	if len(reqs) != 1 {
		t.Fatalf("engine saw %d requests, want 1", len(reqs))
	}
	var got created
	if err := json.Unmarshal([]byte(reqs[0].Body), &got); err != nil {
		t.Fatalf("engine got %q: %v", reqs[0].Body, err)
	}
	return got
}

const mixedCreate = `{"Image":"alpine","HostConfig":{
 "Binds":["/home/me/proj:/src","/home/me/../../etc:/e:ro","C:\\src:/w","/mnt/c/x:/x","/mnt/wsl/shared:/s",
          "/var/run/docker.sock:/var/run/docker.sock","/dev/kvm:/dev/kvm","vol:/data","/anon"],
 "Mounts":[{"Type":"bind","Source":"/home/me/cfg","Target":"/cfg"},
           {"Type":"volume","Source":"/notapath","Target":"/v"},
           {"Type":"bind","Source":"/proc/cpuinfo","Target":"/c"}]}}`

// A create from a distro gets its own paths rewritten into the distro's root
// as the engine sees it; everything that means the same in both places, or
// means the engine's, is left alone (#656).
func TestDistroBindsAreRewrittenIntoTheDistroRoot(t *testing.T) {
	engine := newFakeEngine(t, okJSON(`{"Id":"abc"}`))
	addr, asked := startDistroProxy(t, engine.dialer(), nil)
	createFrom(t, addr, "Ubuntu", mixedCreate)

	got := engineBody(t, engine)
	want := []string{
		ubuntuRoot + "/home/me/proj:/src",
		ubuntuRoot + "/etc:/e:ro", // cleaned: cannot climb out of the root
		"/mnt/c/src:/w",
		"/mnt/c/x:/x",
		"/mnt/wsl/shared:/s",
		"/var/run/docker.sock:/var/run/docker.sock",
		"/dev/kvm:/dev/kvm",
		"vol:/data",
		"/anon",
	}
	if strings.Join(got.HostConfig.Binds, "\n") != strings.Join(want, "\n") {
		t.Errorf("binds:\n got %q\nwant %q", got.HostConfig.Binds, want)
	}
	m := got.HostConfig.Mounts
	if len(m) != 3 || m[0].Source != ubuntuRoot+"/home/me/cfg" || m[1].Source != "/notapath" || m[2].Source != "/proc/cpuinfo" {
		t.Errorf("mounts = %+v", m)
	}
	if asked.Load() == 0 {
		t.Error("DistroRoot was never asked")
	}
}

// The same create from Windows is translated exactly as before, and never
// asks for a distro root.
func TestWindowsCreateIsUnchangedByDistroSupport(t *testing.T) {
	engine := newFakeEngine(t, okJSON(`{"Id":"abc"}`))
	addr, asked := startDistroProxy(t, engine.dialer(), nil)
	createFrom(t, addr, "", mixedCreate)

	got := engineBody(t, engine)
	if got.HostConfig.Binds[0] != "/home/me/proj:/src" || got.HostConfig.Mounts[0].Source != "/home/me/cfg" {
		t.Errorf("a Windows client's Linux paths were rewritten: %+v", got.HostConfig)
	}
	if asked.Load() != 0 {
		t.Errorf("DistroRoot asked %d times for a Windows client", asked.Load())
	}
}

// A create from a distro with no path of its own never makes the mount.
func TestDistroCreateWithoutOwnPathsDoesNotAskForTheRoot(t *testing.T) {
	engine := newFakeEngine(t, okJSON(`{"Id":"abc"}`))
	addr, asked := startDistroProxy(t, engine.dialer(), nil)
	createFrom(t, addr, "Ubuntu", `{"Image":"alpine","HostConfig":{"Binds":["vol:/data","/mnt/c/x:/x","/var/run/docker.sock:/var/run/docker.sock"]}}`)
	if asked.Load() != 0 {
		t.Errorf("DistroRoot asked %d times with nothing to rewrite", asked.Load())
	}
}

// When the root cannot be had, the create is refused with the reason rather
// than forwarded to mount an empty directory -- the bug this exists to fix.
func TestDistroRootFailureRefusesTheCreate(t *testing.T) {
	engine := newFakeEngine(t, okJSON(`{"Id":"abc"}`))
	addr, _ := startDistroProxy(t, engine.dialer(), errors.New("Ubuntu is not integrated"))
	resp := createFrom(t, addr, "Ubuntu", `{"Image":"alpine","HostConfig":{"Binds":["/home/me/proj:/src"]}}`)
	if !strings.Contains(resp, "400") || !strings.Contains(resp, "Ubuntu is not integrated") {
		t.Errorf("response = %q; want a 400 naming the reason", resp)
	}
	if n := len(engine.requests()); n != 0 {
		t.Errorf("engine saw %d requests", n)
	}
}
