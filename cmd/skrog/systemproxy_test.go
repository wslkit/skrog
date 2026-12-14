package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/wslkit/skrog/internal/config"
	"github.com/wslkit/skrog/internal/provision"
	"github.com/wslkit/skrog/internal/winproxy"
)

func withWindowsProxy(t *testing.T, r winproxy.Resolved, err error, mirrored bool) {
	t.Helper()
	prevR, prevM := resolveWindowsProxy, wslMirrored
	resolveWindowsProxy = func() (winproxy.Resolved, error) { return r, err }
	wslMirrored = func() bool { return mirrored }
	t.Cleanup(func() { resolveWindowsProxy, wslMirrored = prevR, prevM })
}

func TestSystemProxyFollowsWindows(t *testing.T) {
	withWindowsProxy(t, winproxy.Resolved{Proxy: "http://pac.corp:3128", NoProxy: ".corp,localhost",
		Source: "setup script http://wpad.corp/p.pac", Dropped: []string{"10.*.1.*"}}, nil, false)

	nc := systemNetConfig("git.internal,.corp")
	if nc.Proxy != "http://pac.corp:3128" {
		t.Errorf("proxy = %q", nc.Proxy)
	}
	if nc.NoProxy != ".corp,localhost,git.internal" {
		t.Errorf("no-proxy = %q, want Windows' list then the user's, without the duplicate", nc.NoProxy)
	}
	for _, want := range []string{"pac.corp:3128", "wpad.corp", "10.*.1.*"} {
		if !strings.Contains(nc.ProxyNote, want) {
			t.Errorf("note does not mention %q: %s", want, nc.ProxyNote)
		}
	}
}

// Under NAT the engine can't reach Windows' loopback: an unreachable proxy
// would fail every pull, so it gets none and the note says why.
func TestSystemProxyOnWindowsLoopbackNeedsMirrored(t *testing.T) {
	r := winproxy.Resolved{Proxy: "http://127.0.0.1:9000", Source: "setup script http://127.0.0.1:9000/x.pac"}

	withWindowsProxy(t, r, nil, false)
	nc := systemNetConfig("git.internal")
	if nc.Proxy != "" || nc.NoProxy != "git.internal" {
		t.Errorf("under NAT: proxy %q, no-proxy %q; want no proxy and the user's list", nc.Proxy, nc.NoProxy)
	}
	if !strings.Contains(nc.ProxyNote, "mirrored") {
		t.Errorf("note does not say what would make it work: %s", nc.ProxyNote)
	}

	withWindowsProxy(t, r, nil, true)
	if nc := systemNetConfig(""); nc.Proxy != "http://127.0.0.1:9000" {
		t.Errorf("under mirrored networking the loopback proxy is reachable; got %q", nc.Proxy)
	}
}

func TestSystemProxyThatCannotBeReadIsNoProxy(t *testing.T) {
	withWindowsProxy(t, winproxy.Resolved{}, errors.New("the setup script could not be downloaded"), false)
	nc := systemNetConfig("")
	if nc.Proxy != "" || !strings.Contains(nc.ProxyNote, "could not be downloaded") {
		t.Errorf("got %+v", nc)
	}
}

func TestStartSettingsResolveSystemAndKeepAFixedProxy(t *testing.T) {
	withWindowsProxy(t, winproxy.Resolved{Proxy: "http://pac.corp:3128", Source: "manual"}, nil, false)
	opts := withStartSettings(provision.Options{}, config.Config{Proxy: config.ProxySystem}, nil)
	if opts.Network.Proxy != "http://pac.corp:3128" {
		t.Errorf("system: engine proxy = %q", opts.Network.Proxy)
	}
	opts = withStartSettings(provision.Options{}, config.Config{Proxy: "http://fixed:8080", NoProxy: "a"}, nil)
	if opts.Network.Proxy != "http://fixed:8080" || opts.Network.NoProxy != "a" || opts.Network.ProxyNote != "" {
		t.Errorf("a fixed proxy changed: %+v", opts.Network)
	}
}
