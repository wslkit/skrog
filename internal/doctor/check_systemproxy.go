package doctor

import (
	"strings"

	"github.com/wslkit/skrog/internal/config"
	"github.com/wslkit/skrog/internal/winproxy"
)

// checkSystemProxy compares the engine's proxy with the one Windows uses
// (#659). The failure it catches is the laptop whose proxy changes with the
// network, or comes from a PAC file: a fixed network.proxy, or none, is right
// in one place and makes every pull time out in the other.
func checkSystemProxy() Check {
	c := Check{Name: "system-proxy", Title: "Windows proxy"}
	c.Run = func(f Facts) Result {
		system := f.Proxy == config.ProxySystem
		if f.WindowsProxyErr != nil {
			if system {
				r := result(c, Warn, "network.proxy is system, but the Windows proxy settings could not be resolved")
				r.Detail = []string{"  " + f.WindowsProxyErr.Error()}
				r.Remedy = "the engine starts without a proxy until they can be. Check the setup script " +
					"address in Settings > Network & internet > Proxy, or set network.proxy to a URL."
				return r
			}
			return result(c, Skip, "the Windows proxy settings could not be read: "+f.WindowsProxyErr.Error())
		}

		w := f.WindowsProxy
		restartNote := "  read at every engine start; after moving networks, `skrog restart` picks up the change"
		switch {
		case w.Proxy == "" && system:
			r := result(c, OK, "the engine follows Windows, which uses no proxy now ("+w.Source+")")
			r.Detail = []string{restartNote}
			return r
		case w.Proxy == "":
			return result(c, Skip, "Windows uses no proxy")
		}

		// A local agent's proxy on Windows' loopback. Under NAT the engine
		// can't reach it, and its traffic leaves through Windows anyway, which
		// is where such agents do their work; not worth a warning.
		unreachable := winproxy.IsLoopback(w.Proxy) && f.WSLNetworkingMode != "mirrored"
		detail := []string{"  Windows: " + w.Proxy + " (" + w.Source + ")"}
		switch {
		case unreachable && system:
			r := result(c, OK, "Windows' proxy is on its own loopback, which the engine can't reach under NAT; it starts without one")
			r.Detail = detail
			r.Remedy = "if pulls fail, `skrog config set wsl.networking-mode mirrored`, `skrog wsl-config apply`, " +
				"then `wsl --shutdown` and `skrog start` let the engine use it."
			return r
		case unreachable:
			r := result(c, Skip, "Windows uses a local proxy on its loopback, which the engine can't reach under NAT")
			r.Detail = detail
			return r
		case system:
			r := result(c, OK, "the engine follows the Windows proxy: "+w.Proxy)
			r.Detail = append(detail, restartNote)
			return r
		case f.Proxy == "":
			r := result(c, Warn, "Windows uses a proxy and the engine has none")
			r.Detail = detail
			r.Remedy = "if pulls time out or fail, `skrog config set network.proxy system` then `skrog restart`: " +
				"the engine then follows Windows, setup script included."
			return r
		case sameProxy(f.Proxy, w.Proxy):
			return result(c, OK, "the engine's proxy matches Windows")
		default:
			r := result(c, Warn, "the engine's proxy differs from the one Windows uses now")
			r.Detail = append(detail, "  engine:  "+f.Proxy)
			r.Remedy = "if pulls fail on this network, `skrog config set network.proxy system` then " +
				"`skrog restart` makes the engine follow Windows."
			return r
		}
	}
	return c
}

func sameProxy(a, b string) bool {
	norm := func(s string) string { return strings.TrimRight(strings.ToLower(strings.TrimSpace(s)), "/") }
	return norm(a) == norm(b)
}
