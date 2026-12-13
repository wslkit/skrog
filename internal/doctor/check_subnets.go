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
		fix.WriteString(".\n      Then `skrog restart`; a network that exists keeps its subnet until it is recreated (`docker compose down` and `up`).")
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
// route, host routes, loopback, link-local, multicast and broadcast.
func subnetClashes(nets []DockerNetwork, routes []HostRoute) []clash {
	var out []clash
	for _, d := range nets {
		_, dn, err := net.ParseCIDR(d.Subnet)
		if err != nil || dn.IP.To4() == nil {
			continue
		}
		for _, r := range routes {
			rn, ok := comparableRoute(r.Prefix)
			if ok && overlaps(dn, rn) {
				out = append(out, clash{d, r})
				break
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].net.Name < out[j].net.Name })
	return out
}

func comparableRoute(prefix string) (*net.IPNet, bool) {
	_, n, err := net.ParseCIDR(prefix)
	if err != nil || n.IP.To4() == nil {
		return nil, false
	}
	ones, _ := n.Mask.Size()
	if ones == 0 || ones == 32 {
		return nil, false
	}
	ip := n.IP.To4()
	if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsMulticast() || ip[0] >= 224 {
		return nil, false
	}
	return n, true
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
	for _, r := range routes {
		if nn, ok := comparableRoute(r.Prefix); ok {
			taken = append(taken, nn)
		}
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
