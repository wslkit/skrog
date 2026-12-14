package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/wslkit/skrog/internal/provision"
	"github.com/wslkit/skrog/internal/winproxy"
	"github.com/wslkit/skrog/internal/wslconfig"
)

// systemProxyTimeout bounds reading the Windows proxy at engine start. A PAC
// download or a WPAD lookup is normally well under a second; a network that
// swallows the lookup must not hold the start.
const systemProxyTimeout = 15 * time.Second

// resolveWindowsProxy and wslMirrored are variables so tests can stand in for
// the machine.
var (
	resolveWindowsProxy = func() (winproxy.Resolved, error) {
		ctx, cancel := context.WithTimeout(context.Background(), systemProxyTimeout)
		defer cancel()
		return winproxy.Resolve(ctx, winproxy.DefaultTarget)
	}
	wslMirrored = func() bool {
		p, err := wslconfig.Path()
		if err != nil {
			return false
		}
		f, err := wslconfig.Load(p)
		if err != nil {
			return false
		}
		v, _ := f.Get("networkingMode")
		return strings.EqualFold(strings.TrimSpace(v), "mirrored")
	}
)

// systemNetConfig is `network.proxy system` (#659): the proxy Windows uses
// now, with its bypass list in front of the user's own network.no-proxy.
//
// Two cases give the engine no proxy, and say why in the note. The Windows
// settings could not be read or resolved: a guess would be worse. And a proxy
// on Windows' own loopback, the usual shape of a VPN client's or a security
// agent's local proxy, under NAT networking: inside WSL, 127.0.0.1 is the
// distro itself, so every pull would fail against a port nothing listens on.
func systemNetConfig(userNoProxy string) provision.NetConfig {
	r, err := resolveWindowsProxy()
	if err != nil {
		return provision.NetConfig{NoProxy: userNoProxy,
			ProxyNote: fmt.Sprintf("network.proxy system: %v; the engine starts without a proxy", err)}
	}
	if r.Proxy != "" && winproxy.IsLoopback(r.Proxy) && !wslMirrored() {
		return provision.NetConfig{NoProxy: userNoProxy,
			ProxyNote: fmt.Sprintf("network.proxy system: Windows uses %s (%s), on its own loopback, which the "+
				"engine reaches only with mirrored networking (`skrog config set wsl.networking-mode mirrored`); "+
				"the engine starts without a proxy", r.Proxy, r.Source)}
	}
	note := "network.proxy system: " + describeResolved(r)
	if len(r.Dropped) > 0 {
		note += "; bypass entries NO_PROXY cannot express were left out: " + strings.Join(r.Dropped, ", ")
	}
	return provision.NetConfig{Proxy: r.Proxy, NoProxy: joinNoProxy(r.NoProxy, userNoProxy), ProxyNote: note}
}

func describeResolved(r winproxy.Resolved) string {
	if r.Proxy == "" {
		return "no proxy (" + r.Source + ")"
	}
	return r.Proxy + " (" + r.Source + ")"
}

// joinNoProxy merges bypass lists, keeping the first of any duplicate.
func joinNoProxy(lists ...string) string {
	var out []string
	seen := map[string]bool{}
	for _, l := range lists {
		for _, e := range strings.Split(l, ",") {
			if e = strings.TrimSpace(e); e != "" && !seen[strings.ToLower(e)] {
				seen[strings.ToLower(e)] = true
				out = append(out, e)
			}
		}
	}
	return strings.Join(out, ",")
}
