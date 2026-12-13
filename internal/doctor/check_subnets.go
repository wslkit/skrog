package doctor

import (
	"fmt"
	"net"
	"sort"
	"strings"
)

// DockerNetwork is one engine network's IPv4 subnet.
type DockerNetwork struct {
	Name   string `json:"name"`
	Subnet string `json:"subnet"`
}

// HostRoute is one IPv4 route on Windows: WSL's own NAT network, a VPN's
// routes, the LAN.
type HostRoute struct {
	Prefix    string `json:"prefix"`
	Interface string `json:"interface"`
}

// checkSubnets reports a docker network whose subnet overlaps a network
// Windows routes to (#540).
//
// dockerd puts the default bridge on 172.17.0.0/16 and carves compose
// networks out of 172.18-31 and 192.168. Corporate VPNs and LANs use the same
// private ranges, and WSL's NAT network can land there too. When they
// overlap, the engine routes traffic for those hosts to its own bridge: a
// container cannot reach the VPN host or the LAN printer, every docker
// command still works, and nothing says why. Docker Desktop users meet this
// as "it works off the VPN".
//
// Silent when nothing overlaps, and skipped when the engine is down: the
// networks come from the engine.
func checkSubnets() Check {
	c := Check{Name: "subnets", Title: "docker networks vs. Windows routes"}
	c.Run = func(f Facts) Result {
		if !f.EngineReachable {
			return result(c, Skip, "engine is not running")
		}
		if len(f.DockerNetworks) == 0 {
			return result(c, Skip, "no docker network subnets to compare")
		}
		if !f.HostRoutesRead {
			return result(c, Skip, "Windows' routes could not be read, so nothing was compared")
		}
		clashes := subnetClashes(f.DockerNetworks, f.HostRoutes)
		if len(clashes) == 0 {
			return result(c, OK, fmt.Sprintf("%d docker network(s), none overlapping a Windows route", len(f.DockerNetworks)))
		}

		r := result(c, Warn, fmt.Sprintf("%d docker network(s) overlap a network Windows routes to", len(clashes)))
		bridge := false
		for _, cl := range clashes {
			r.Detail = append(r.Detail, fmt.Sprintf("  %s (%s) overlaps %s on %q", cl.net.Name, cl.net.Subnet, cl.route.Prefix, cl.route.Interface))
			bridge = bridge || cl.net.Name == "bridge"
		}
		r.Detail = append(r.Detail,
			"containers on those networks cannot reach hosts in the overlapping range:",
			"the engine sends that traffic to its own bridge instead")

		pools := freePools(f.DockerNetworks, f.HostRoutes, 2)
		var fix strings.Builder
		if len(pools) == 2 {
			fix.WriteString(fmt.Sprintf("give new networks a range nothing else uses: `skrog config set engine.default-address-pools %s:24`", pools[0]))
			if bridge {
				_, n, _ := net.ParseCIDR(pools[1])
				ip := n.IP.To4()
				fix.WriteString(fmt.Sprintf("; for the default bridge, `skrog config set engine.bip %d.%d.%d.1/24`", ip[0], ip[1], ip[2]))
			}
		} else {
			fix.WriteString("move docker's networks to a range nothing else uses with `skrog config set engine.default-address-pools` (and `engine.bip` for the default bridge)")
		}
		fix.WriteString(".\n      `config set` restarts a running engine to apply it. A network that exists keeps its subnet until it is recreated (`docker compose down` and `up`).")
		r.Remedy = fix.String()
		return r
	}
	return c
}

type clash struct {
	net   DockerNetwork
	route HostRoute
}

// subnetClashes pairs each docker network with the first Windows route it
// overlaps. Routes that cannot clash meaningfully are ignored: the default
// route and its pieces, loopback, link-local, multicast, and an interface's
// own address (see comparableRoutes).
func subnetClashes(nets []DockerNetwork, routes []HostRoute) []clash {
	var out []clash
	usable := comparableRoutes(routes)
	for _, d := range nets {
		_, dn, err := net.ParseCIDR(d.Subnet)
		if err != nil || dn.IP.To4() == nil {
			continue
		}
		for _, r := range usable {
			if overlaps(dn, r.n) {
				out = append(out, clash{d, r.route})
				break
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].net.Name < out[j].net.Name })
	return out
}

// comparableRoutes keeps the routes that can meaningfully clash with a docker
// network.
//
// Dropped: anything shorter than /8, which is a default route in pieces (a
// full-tunnel VPN installs 0.0.0.0/1 and 128.0.0.0/1 instead of replacing
// 0.0.0.0/0, and those overlap everything); loopback, link-local, multicast
// and broadcast; and a /32 that lies inside a wider route on the same
// interface, which is that interface's own address or broadcast.
//
// Kept: any other /32. A split-tunnel VPN pushes those for single corporate
// hosts, a DNS server say, and a docker network over one cuts it off.
type routeNet struct {
	route HostRoute
	n     *net.IPNet
}

func comparableRoutes(routes []HostRoute) []routeNet {
	type parsed struct {
		n     *net.IPNet
		r     HostRoute
		ifc   string
		ones  int
		valid bool
	}
	all := make([]parsed, 0, len(routes))
	for _, r := range routes {
		_, n, err := net.ParseCIDR(r.Prefix)
		if err != nil || n.IP.To4() == nil {
			continue
		}
		ones, _ := n.Mask.Size()
		ip := n.IP.To4()
		ok := ones >= 8 && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() && !ip.IsMulticast() && ip[0] < 224
		all = append(all, parsed{n, r, r.Interface, ones, ok})
	}
	var out []routeNet
	for _, p := range all {
		if !p.valid {
			continue
		}
		if p.ones == 32 {
			covered := false
			for _, q := range all {
				if q.valid && q.ones < 32 && q.ifc == p.ifc && q.n.Contains(p.n.IP) {
					covered = true
					break
				}
			}
			if covered {
				continue
			}
		}
		out = append(out, routeNet{p.r, p.n})
	}
	return out
}

func overlaps(a, b *net.IPNet) bool {
	return a.Contains(b.IP) || b.Contains(a.IP)
}

// freePools returns up to n candidate ranges that overlap neither a docker
// network, a Windows route, nor each other, so the remedy names ranges that
// work here. 10.201-250.0.0/16 first; a corporate 10.0.0.0/8 route rules all
// of those out, so then /21s high in 192.168.
func freePools(nets []DockerNetwork, routes []HostRoute, n int) []string {
	var taken []*net.IPNet
	for _, d := range nets {
		if _, nn, err := net.ParseCIDR(d.Subnet); err == nil {
			taken = append(taken, nn)
		}
	}
	for _, r := range comparableRoutes(routes) {
		taken = append(taken, r.n)
	}
	var cands []string
	for second := 201; second <= 250; second++ {
		cands = append(cands, fmt.Sprintf("10.%d.0.0/16", second))
	}
	for third := 248; third >= 128; third -= 8 {
		cands = append(cands, fmt.Sprintf("192.168.%d.0/21", third))
	}
	var out []string
	for _, c := range cands {
		_, cand, _ := net.ParseCIDR(c)
		free := true
		for _, t := range taken {
			if overlaps(cand, t) {
				free = false
				break
			}
		}
		if free {
			out = append(out, cand.String())
			taken = append(taken, cand)
			if len(out) == n {
				break
			}
		}
	}
	return out
}
