package pipeproxy_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/wslkit/skrog/internal/pipeproxy"
	"github.com/wslkit/skrog/internal/policy"
)

// postFrom sends a POST, from distro when it is set, and returns the response.
func postFrom(t *testing.T, addr, distro, path, body string) string {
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
	fmt.Fprintf(c, "POST /v1.55%s HTTP/1.1\r\nHost: docker\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
		path, len(body), body)
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	resp, _ := io.ReadAll(c)
	return string(resp)
}

func volumeCreate(driver, o, device string) string {
	b, _ := json.Marshal(map[string]any{"Name": "v", "Driver": driver,
		"DriverOpts": map[string]string{"type": "none", "o": o, "device": device}})
	return string(b)
}

func inlineVolume(driver, o, device string) string {
	b, _ := json.Marshal(map[string]any{"Image": "alpine", "HostConfig": map[string]any{
		"Mounts": []any{map[string]any{"Type": "volume", "Source": "v", "Target": "/t",
			"VolumeOptions": map[string]any{"DriverConfig": map[string]any{"Name": driver,
				"Options": map[string]string{"type": "none", "o": o, "device": device}}}}}}})
	return string(b)
}

// sentDevice is the device in the one request the engine got.
func sentDevice(t *testing.T, e *fakeEngine) string {
	t.Helper()
	reqs := e.requests()
	if len(reqs) != 1 {
		t.Fatalf("engine saw %d requests, want 1", len(reqs))
	}
	var b struct {
		DriverOpts map[string]string
		HostConfig struct {
			Mounts []struct {
				VolumeOptions struct {
					DriverConfig struct{ Options map[string]string }
				}
			}
		}
	}
	if err := json.Unmarshal([]byte(reqs[0].Body), &b); err != nil {
		t.Fatalf("engine got %q: %v", reqs[0].Body, err)
	}
	if b.DriverOpts != nil {
		return b.DriverOpts["device"]
	}
	return b.HostConfig.Mounts[0].VolumeOptions.DriverConfig.Options["device"]
}

// both runs f for a volume create and for the same volume made inline by a
// container create.
func both(t *testing.T, f func(t *testing.T, path string, body func(driver, o, device string) string)) {
	t.Run("volume create", func(t *testing.T) { f(t, "/volumes/create", volumeCreate) })
	t.Run("inline", func(t *testing.T) { f(t, "/containers/create", inlineVolume) })
}

// A volume that binds the distro's own path is made on the path the engine
// sees; every other device is left alone.
func TestDistroVolumeDevices(t *testing.T) {
	cases := []struct{ name, distro, driver, o, device, want string }{
		{"own path", "Ubuntu", "local", "bind", "/home/me/data", ubuntuRoot + "/home/me/data"},
		{"default driver", "Ubuntu", "", "bind", "/home/me/data", ubuntuRoot + "/home/me/data"},
		{"among other options", "Ubuntu", "local", "ro,rbind", "/srv", ubuntuRoot + "/srv"},
		{"cannot climb out", "Ubuntu", "local", "bind", "/home/../../etc", ubuntuRoot + "/etc"},
		{"windows drive", "Ubuntu", "local", "bind", "/mnt/c/data", "/mnt/c/data"},
		{"device node", "Ubuntu", "local", "bind", "/dev/shm", "/dev/shm"},
		{"cifs share is not a path", "Ubuntu", "local", "username=x", "//server/share", "//server/share"},
		{"nfs export", "Ubuntu", "local", "addr=10.0.0.1,rw", ":/export", ":/export"},
		{"another driver", "Ubuntu", "rclone", "bind", "/home/me/data", "/home/me/data"},
		{"from Windows", "", "local", "bind", "/home/me/data", "/home/me/data"},
	}
	both(t, func(t *testing.T, path string, body func(driver, o, device string) string) {
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				engine := newFakeEngine(t, okJSON(`{}`))
				addr, asked := startDistroProxy(t, engine.dialer(), nil)
				postFrom(t, addr, c.distro, path, body(c.driver, c.o, c.device))
				if got := sentDevice(t, engine); got != c.want {
					t.Errorf("engine got device %q, want %q", got, c.want)
				}
				if rewritten := c.want != c.device; (asked.Load() > 0) != rewritten {
					t.Errorf("DistroRoot asked %d times; rewritten = %v", asked.Load(), rewritten)
				}
			})
		}
	})
}

// A volume keeps its device, so making one on a path the engine cannot see
// would leave it broken after the cause is fixed.
func TestDistroVolumeIsRefusedWhenTheRootFails(t *testing.T) {
	both(t, func(t *testing.T, path string, body func(driver, o, device string) string) {
		engine := newFakeEngine(t, okJSON(`{}`))
		addr, _ := startDistroProxy(t, engine.dialer(), errors.New("Ubuntu is not integrated"))
		resp := postFrom(t, addr, "Ubuntu", path, body("local", "bind", "/home/me/data"))
		if !strings.Contains(resp, "400") || !strings.Contains(resp, "Ubuntu is not integrated") {
			t.Errorf("response = %q; want a 400 naming the reason", resp)
		}
		if n := len(engine.requests()); n != 0 {
			t.Errorf("engine saw %d requests", n)
		}
	})
}

// The gate judges the distro's path in its Windows spelling, and the engine
// gets the real one.
func TestDistroVolumesAreJudgedAsWslLocalhostPaths(t *testing.T) {
	rules := policy.Rules{DenyEngineSocket: true,
		AllowBindSources: []string{`\\wsl.localhost\Ubuntu\home\me`}}
	both(t, func(t *testing.T, path string, body func(driver, o, device string) string) {
		engine := newFakeEngine(t, okJSON(`{}`))
		addr := startDistroGated(t, engine.dialer(), rules)
		for _, c := range []struct{ distro, device string }{
			{"Ubuntu", "/home/other"},
			{"Ubuntu", "/home/me/../other"},
			{"Ubuntu", "/mnt/c/secrets"},
			{"Ubuntu", "/mnt/wsl/skrog/mounts/Ubuntu/home/me"},
			{"Debian", "/home/me/data"},
			{"", "/home/me/data"},
			{"", "//wsl.localhost/Ubuntu/home/me"},
		} {
			if resp := postFrom(t, addr, c.distro, path, body("local", "bind", c.device)); !strings.Contains(resp, "403") {
				t.Errorf("%s from %q was allowed: %q", c.device, c.distro, resp)
			}
		}
		if n := len(engine.requests()); n != 0 {
			t.Fatalf("engine saw %d refused requests", n)
		}
		postFrom(t, addr, "Ubuntu", path, body("local", "bind", "/home/me/data"))
		if got := sentDevice(t, engine); got != ubuntuRoot+"/home/me/data" {
			t.Errorf("engine got device %q", got)
		}
	})
}

// dockerd merges two spellings of one field into one map, so the device in the
// second reached the engine without the gate seeing it.
func TestVolumeOptionsSpelledTwiceAreRefused(t *testing.T) {
	rules := policy.Rules{AllowBindSources: []string{`C:\work`}}
	for path, body := range map[string]string{
		"/volumes/create": `{"Name":"v","DriverOpts":{"type":"none","o":"bind"},"driveropts":{"device":"/mnt/c/secrets"}}`,
		"/containers/create": `{"Image":"alpine","HostConfig":{"Mounts":[{"Type":"volume","Target":"/t",
			"VolumeOptions":{"DriverConfig":{"Options":{"o":"bind"},"options":{"device":"/mnt/c/secrets"}}}}]}}`,
	} {
		engine := newFakeEngine(t, okJSON(`{}`))
		addr := startDistroGated(t, engine.dialer(), rules)
		if resp := postFrom(t, addr, "", path, body); !strings.Contains(resp, "403") || len(engine.requests()) != 0 {
			t.Errorf("%s: response %q, engine saw %d requests; want a 403 and none", path, resp, len(engine.requests()))
		}
	}
}

// The mount showing the distro's files to the engine does not outlive `wsl
// --shutdown`, but containers and volumes made on it do, so starting one from
// the distro puts it back. A start is never refused over it.
func TestStartFromADistroRestoresItsRoot(t *testing.T) {
	for _, c := range []struct {
		distro, path string
		rootErr      error
		want         bool
	}{
		{"Ubuntu", "/containers/abc/start", nil, true},
		{"Ubuntu", "/containers/abc/restart", nil, true},
		{"Ubuntu", "/containers/abc/start", errors.New("no"), true},
		{"Ubuntu", "/containers/abc/stop", nil, false},
		{"", "/containers/abc/start", nil, false},
	} {
		engine := newFakeEngine(t, okJSON(`{}`))
		addr, asked := startDistroProxy(t, engine.dialer(), c.rootErr)
		postFrom(t, addr, c.distro, c.path, "")
		if got := asked.Load() > 0; got != c.want {
			t.Errorf("%s from %q: asked for the root = %v, want %v", c.path, c.distro, got, c.want)
		}
		if n := len(engine.requests()); n != 1 {
			t.Errorf("%s from %q (root error %v): engine saw %d requests, want 1", c.path, c.distro, c.rootErr, n)
		}
	}
}
